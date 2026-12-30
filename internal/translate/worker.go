package translate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/media"
)

const (
	portableWorkerBaseName = "radio-translate-worker"
	simdWorkerBaseName     = "radio-translate-worker-simd"
	workerProbeTimeout     = 4 * time.Second
	workerLoadTimeout      = 15 * time.Second
	workerTranslateTimeout = 30 * time.Second
	defaultIdleTimeout     = 5 * time.Minute
	maxWorkerLineBytes     = 4 * 1024 * 1024
)

type workerSelection struct {
	path, backend string
	simd          bool
}

type workerResponse struct {
	OK           bool        `json:"ok"`
	Version      string      `json:"version,omitempty"`
	Backend      string      `json:"backend,omitempty"`
	SimdCompiled bool        `json:"simdCompiled,omitempty"`
	VocabMode    string      `json:"vocabMode,omitempty"`
	PackID       string      `json:"packId,omitempty"`
	ReqID        string      `json:"reqId,omitempty"`
	Items        []BatchItem `json:"items,omitempty"`
	Error        string      `json:"error,omitempty"`
}

type probeCacheKey struct {
	path          string
	size, modNsec int64
}

var (
	probeCacheMu sync.Mutex
	probeCache   = map[probeCacheKey]workerResponse{}
)

func workerBinaryName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func workerSearchDirs() []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		if clean := filepath.Clean(d); d != "" && !seen[clean] {
			seen[clean] = true
			dirs = append(dirs, clean)
		}
	}
	if resDir, err := mygo.App.Path(mygo.PathResources); err == nil && resDir != "" {
		add(filepath.Join(resDir, "bin"))
		add(filepath.Join(resDir, runtime.GOOS+"-"+runtime.GOARCH, "bin"))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		addExe := func(p string) {
			d := filepath.Dir(p)
			add(filepath.Join(d, "bin"))
			add(d)
			if runtime.GOOS == "darwin" {
				add(filepath.Join(d, "..", "Resources", "bin"))
			}
		}
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil && resolved != "" {
			addExe(resolved)
		}
		addExe(exe)
	}
	if devDir := strings.TrimSpace(os.Getenv("RADIO_TRANSLATE_DEV_WORKER_DIR")); devDir != "" {
		if abs, err := filepath.Abs(devDir); err == nil {
			add(abs)
		}
	}
	return dirs
}

func findExecutable(base string) string {
	name := workerBinaryName(base)
	for _, dir := range workerSearchDirs() {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0) {
			return p
		}
	}
	return ""
}

func probeWorkerBinary(ctx context.Context, path string) (workerResponse, error) {
	var key probeCacheKey
	hasKey := false
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		key, hasKey = probeCacheKey{path, info.Size(), info.ModTime().UnixNano()}, true
		probeCacheMu.Lock()
		cached, ok := probeCache[key]
		probeCacheMu.Unlock()
		if ok {
			return cached, nil
		}
	}
	pctx, cancel := context.WithTimeout(ctx, workerProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(pctx, path, "--probe")
	cmd.Env = minimalWorkerEnv()
	out, err := cmd.Output()
	if err != nil {
		return workerResponse{}, err
	}
	var resp workerResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return workerResponse{}, err
	}
	if !resp.OK {
		return resp, errors.New("probe returned not ok")
	}
	if hasKey {
		probeCacheMu.Lock()
		probeCache[key] = resp
		probeCacheMu.Unlock()
	}
	return resp, nil
}

func selectWorkerBinary(ctx context.Context) (workerSelection, error) {
	if override := strings.TrimSpace(os.Getenv("RADIO_TRANSLATE_WORKER")); override != "" {
		resp, err := probeWorkerBinary(ctx, override)
		if err != nil {
			return workerSelection{}, fmt.Errorf("%w: %v", ErrWorkerFailed, err)
		}
		return workerSelection{override, resp.Backend, resp.SimdCompiled}, nil
	}
	if cpuSupportsWorkerSIMD() {
		if p := findExecutable(simdWorkerBaseName); p != "" {
			if resp, err := probeWorkerBinary(ctx, p); err == nil && resp.SimdCompiled && resp.Backend != "" && resp.Backend != "scalar" {
				return workerSelection{p, resp.Backend, true}, nil
			}
		}
	}
	if p := findExecutable(portableWorkerBaseName); p != "" {
		resp, err := probeWorkerBinary(ctx, p)
		if err != nil {
			return workerSelection{}, fmt.Errorf("%w: %v", ErrWorkerFailed, err)
		}
		if resp.Backend == "" {
			resp.Backend = "scalar"
		}
		return workerSelection{p, resp.Backend, resp.SimdCompiled}, nil
	}
	return workerSelection{}, ErrWorkerMissing
}

func minimalWorkerEnv() (env []string) {
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	return env
}

type Worker struct {
	mu                  sync.Mutex
	cmd                 *exec.Cmd
	proc                *media.LineProcess
	loadedPack, backend string
	simd                bool
	idleTimeout         time.Duration
	idleTimer           *time.Timer
	reqSeq              atomic.Uint64
	memo                *textMemoCache
	selectFn            func(context.Context) (workerSelection, error)
}

func NewWorker() *Worker {
	return &Worker{idleTimeout: defaultIdleTimeout, memo: newTextMemoCache(maxTextMemoEntries)}
}

func (w *Worker) stopLocked() {
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	if w.proc != nil {
		w.proc.Reap("{\"op\":\"shutdown\"}\n", 1500*time.Millisecond, false)
		w.proc, w.cmd = nil, nil
	}
	w.loadedPack = ""
}

func (w *Worker) killLocked() {
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	if w.proc != nil {
		w.proc.Reap("", 0, false)
		w.proc, w.cmd = nil, nil
	}
	w.loadedPack = ""
}

func (w *Worker) resetIdleLocked() {
	if w.idleTimeout <= 0 {
		return
	}
	if w.idleTimer != nil {
		w.idleTimer.Stop()
	}
	w.idleTimer = time.AfterFunc(w.idleTimeout, w.Close)
}

func (w *Worker) ensureStartedLocked(ctx context.Context) error {
	if w.proc != nil {
		return nil
	}
	selectFn := selectWorkerBinary
	if w.selectFn != nil {
		selectFn = w.selectFn
	}
	sel, err := selectFn(ctx)
	if err != nil {
		return err
	}
	cmd := exec.Command(sel.path)
	cmd.Env = minimalWorkerEnv()
	proc, err := media.StartLineProcess(cmd, maxWorkerLineBytes, 64*1024, 1, 0, false)
	if err != nil {
		return fmt.Errorf("%w: start: %v", ErrWorkerFailed, err)
	}
	w.proc, w.cmd, w.backend, w.simd, w.loadedPack = proc, cmd, sel.backend, sel.simd, ""
	return nil
}

func (w *Worker) roundTripLocked(ctx context.Context, payload any, timeout time.Duration) (workerResponse, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return workerResponse{}, err
	}
	if _, err := w.proc.WriteStdin(append(raw, '\n')); err != nil {
		w.killLocked()
		return workerResponse{}, fmt.Errorf("%w: write: %v", ErrWorkerFailed, err)
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res, ok := <-w.proc.Lines:
		if !ok || res.Err != nil {
			rerr := res.Err
			if rerr == nil {
				rerr = io.EOF
			}
			w.killLocked()
			return workerResponse{}, fmt.Errorf("%w: read: %v", ErrWorkerFailed, rerr)
		}
		var resp workerResponse
		if err := json.Unmarshal(res.Line, &resp); err != nil {
			w.killLocked()
			return workerResponse{}, fmt.Errorf("%w: decode: %v", ErrWorkerFailed, err)
		}
		if !resp.OK {
			return resp, fmt.Errorf("%w: %s", ErrWorkerFailed, resp.Error)
		}
		return resp, nil
	case <-ctx.Done():
		w.killLocked()
		return workerResponse{}, ctx.Err()
	case <-timer.C:
		w.killLocked()
		return workerResponse{}, ErrTimeout
	}
}

func (w *Worker) TranslateBatch(ctx context.Context, packID, modelPath, srcVocabPath, trgVocabPath string, items []BatchItem) ([]BatchItem, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]BatchItem, len(items))
	var pending []BatchItem
	pendingNorms := make([]string, 0, len(items))
	pendingIdx := make(map[string][]int, len(items))

	for i, it := range items {
		out[i].Key = it.Key
		norm := normalizeCueText(it.Text)
		if norm == "" {
			continue
		}
		if w.memo != nil {
			if cached, ok := w.memo.get(textMemoKey{packID, modelPath, norm}); ok {
				out[i].Text = cached
				continue
			}
		}
		if _, dup := pendingIdx[norm]; !dup {
			pending = append(pending, it)
			pendingNorms = append(pendingNorms, norm)
		}
		pendingIdx[norm] = append(pendingIdx[norm], i)
	}
	if len(pending) == 0 {
		return out, nil
	}
	translated, err := w.translateUncached(ctx, packID, modelPath, srcVocabPath, trgVocabPath, pending)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]string, len(translated))
	for _, r := range translated {
		byKey[r.Key] = r.Text
	}
	for i, reqItem := range pending {
		text, ok := byKey[reqItem.Key]
		if !ok {
			continue
		}
		norm := pendingNorms[i]
		if w.memo != nil && text != "" {
			w.memo.put(textMemoKey{packID, modelPath, norm}, text)
		}
		for _, outIdx := range pendingIdx[norm] {
			out[outIdx].Text = text
		}
	}
	return out, nil
}

func (w *Worker) translateUncached(ctx context.Context, packID, modelPath, srcVocabPath, trgVocabPath string, items []BatchItem) ([]BatchItem, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.idleTimer != nil {
		w.idleTimer.Stop()
	}
	defer w.resetIdleLocked()

	var lastErr error
	for range 2 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := w.ensureStartedLocked(ctx); err != nil {
			return nil, err
		}
		if w.loadedPack != packID {
			resp, err := w.roundTripLocked(ctx, map[string]string{
				"op": "load", "packId": packID, "modelPath": modelPath,
				"srcVocabPath": srcVocabPath, "trgVocabPath": trgVocabPath,
			}, workerLoadTimeout)
			if err != nil {
				lastErr = err
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return nil, err
				}
				continue
			}
			w.loadedPack = packID
			if resp.Backend != "" {
				w.backend = resp.Backend
			}
		}
		resp, err := w.roundTripLocked(ctx, map[string]any{
			"op": "translate", "reqId": fmt.Sprintf("t-%d", w.reqSeq.Add(1)), "items": items,
		}, workerTranslateTimeout)
		if err != nil {
			lastErr = err
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			continue
		}
		return resp.Items, nil
	}
	return nil, lastErr
}

func (w *Worker) UnloadIfLoaded(packID string) {
	if w.memo != nil {
		w.memo.clearPack(packID)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.proc != nil && (packID == "" || w.loadedPack == packID) {
		w.stopLocked()
	}
}

func (w *Worker) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopLocked()
}

func (m *Manager) TranslateBatch(ctx context.Context, cfg Config, packID string, items []BatchItem) ([]BatchItem, error) {
	modelPath, srcVocabPath, trgVocabPath, err := m.ModelPaths(cfg, packID)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if m.worker == nil {
		m.worker = NewWorker()
	}
	w := m.worker
	m.mu.Unlock()
	return w.TranslateBatch(ctx, packID, modelPath, srcVocabPath, trgVocabPath, items)
}

func (m *Manager) UnloadIfLoaded(packID string) {
	m.mu.Lock()
	w := m.worker
	m.mu.Unlock()
	if w != nil {
		w.UnloadIfLoaded(packID)
	}
}

func (m *Manager) Close() {
	m.mu.Lock()
	w := m.worker
	m.worker = nil
	m.mu.Unlock()
	if w != nil {
		w.Close()
	}
}
