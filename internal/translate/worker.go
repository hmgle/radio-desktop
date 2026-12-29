package translate

import (
	"bufio"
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
	path    string
	backend string
	simd    bool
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
	path    string
	size    int64
	modNsec int64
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

// workerSearchDirs returns candidate directories where bundled workers live.
// Production builds strictly trust the app's packaged resource and executable
// directories and never auto-probe os.Getwd() or parent directories.
// Local dev/test runs may explicitly opt in via RADIO_TRANSLATE_DEV_WORKER_DIR.
func workerSearchDirs() []string {
	var dirs []string
	seen := make(map[string]bool)
	add := func(d string) {
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		if !seen[clean] {
			seen[clean] = true
			dirs = append(dirs, clean)
		}
	}

	if resDir, err := mygo.App.Path(mygo.PathResources); err == nil && resDir != "" {
		add(filepath.Join(resDir, "bin"))
		add(filepath.Join(resDir, runtime.GOOS+"-"+runtime.GOARCH, "bin"))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		addExeDir := func(p string) {
			exeDir := filepath.Dir(p)
			add(filepath.Join(exeDir, "bin"))
			add(exeDir)
			if runtime.GOOS == "darwin" {
				add(filepath.Join(exeDir, "..", "Resources", "bin"))
			}
		}
		if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil && resolved != "" {
			addExeDir(resolved)
		}
		addExeDir(exe)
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
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			continue
		}
		return p
	}
	return ""
}

func probeWorkerBinary(ctx context.Context, path string) (workerResponse, error) {
	var key probeCacheKey
	hasKey := false
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		key = probeCacheKey{path: path, size: info.Size(), modNsec: info.ModTime().UnixNano()}
		hasKey = true
		probeCacheMu.Lock()
		if cached, ok := probeCache[key]; ok {
			probeCacheMu.Unlock()
			return cached, nil
		}
		probeCacheMu.Unlock()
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

// selectWorkerBinary chooses the fastest safe worker binary for the current CPU.
// SIMD binary is only chosen when the CPU genuinely reports the required ISA
// feature AND the SIMD binary passes --probe; otherwise it falls back cleanly
// to the portable scalar binary without crashing.
func selectWorkerBinary(ctx context.Context) (workerSelection, error) {
	if override := strings.TrimSpace(os.Getenv("RADIO_TRANSLATE_WORKER")); override != "" {
		resp, err := probeWorkerBinary(ctx, override)
		if err != nil {
			return workerSelection{}, fmt.Errorf("%w: %v", ErrWorkerFailed, err)
		}
		return workerSelection{path: override, backend: resp.Backend, simd: resp.SimdCompiled}, nil
	}

	if cpuSupportsWorkerSIMD() {
		if simdPath := findExecutable(simdWorkerBaseName); simdPath != "" {
			if resp, err := probeWorkerBinary(ctx, simdPath); err == nil && resp.SimdCompiled && resp.Backend != "" && resp.Backend != "scalar" {
				return workerSelection{path: simdPath, backend: resp.Backend, simd: true}, nil
			}
		}
	}
	if portablePath := findExecutable(portableWorkerBaseName); portablePath != "" {
		resp, err := probeWorkerBinary(ctx, portablePath)
		if err != nil {
			return workerSelection{}, fmt.Errorf("%w: %v", ErrWorkerFailed, err)
		}
		backend := resp.Backend
		if backend == "" {
			backend = "scalar"
		}
		return workerSelection{path: portablePath, backend: backend, simd: resp.SimdCompiled}, nil
	}
	return workerSelection{}, ErrWorkerMissing
}

func minimalWorkerEnv() []string {
	var env []string
	for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	return env
}

type workerLineResult struct {
	line []byte
	err  error
}

// Worker manages a single lazy, idle-reclaimed native translation subprocess.
type Worker struct {
	mu          sync.Mutex
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	lines       <-chan workerLineResult
	readerStop  chan struct{}
	readerDone  <-chan struct{}
	loadedPack  string
	backend     string
	simd        bool
	idleTimeout time.Duration
	idleTimer   *time.Timer
	reqSeq      atomic.Uint64
	memo        *textMemoCache
	selectFn    func(context.Context) (workerSelection, error) // test hook
}

// NewWorker creates a lazy translation worker with default idle reclamation.
func NewWorker() *Worker {
	return &Worker{
		idleTimeout: defaultIdleTimeout,
		memo:        newTextMemoCache(maxTextMemoEntries),
	}
}

func (w *Worker) selectBinary(ctx context.Context) (workerSelection, error) {
	if w.selectFn != nil {
		return w.selectFn(ctx)
	}
	return selectWorkerBinary(ctx)
}

func (w *Worker) stopLocked() {
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	if w.stdin != nil {
		_, _ = io.WriteString(w.stdin, "{\"op\":\"shutdown\"}\n")
		_ = w.stdin.Close()
		w.stdin = nil
	}
	if w.cmd != nil {
		done := make(chan struct{})
		cmd := w.cmd
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-done
		}
		w.cmd = nil
	}
	if w.readerStop != nil {
		close(w.readerStop)
		w.readerStop = nil
	}
	if w.readerDone != nil {
		// Process is already reaped and readerStop is closed, so reader exits promptly.
		<-w.readerDone
		w.readerDone = nil
	}
	w.lines = nil
	w.loadedPack = ""
}

func (w *Worker) resetIdleLocked() {
	if w.idleTimeout <= 0 {
		return
	}
	if w.idleTimer != nil {
		w.idleTimer.Stop()
	}
	w.idleTimer = time.AfterFunc(w.idleTimeout, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.stopLocked()
	})
}

func (w *Worker) ensureStartedLocked(ctx context.Context) error {
	if w.cmd != nil {
		return nil
	}
	sel, err := w.selectBinary(ctx)
	if err != nil {
		return err
	}
	cmd := exec.Command(sel.path)
	cmd.Env = minimalWorkerEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("%w: stdin pipe: %v", ErrWorkerFailed, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("%w: stdout pipe: %v", ErrWorkerFailed, err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("%w: start: %v", ErrWorkerFailed, err)
	}

	lines := make(chan workerLineResult, 1)
	readerStop := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(lines)
		br := bufio.NewReaderSize(stdout, 64*1024)
		for {
			line, rerr := media.ReadLineBounded(br, maxWorkerLineBytes, false)
			select {
			case lines <- workerLineResult{line: line, err: rerr}:
			case <-readerStop:
				return
			}
			if rerr != nil {
				return
			}
		}
	}()

	w.cmd = cmd
	w.stdin = stdin
	w.lines = lines
	w.readerStop = readerStop
	w.readerDone = readerDone
	w.backend = sel.backend
	w.simd = sel.simd
	w.loadedPack = ""
	return nil
}

func (w *Worker) roundTripLocked(ctx context.Context, payload any, timeout time.Duration) (workerResponse, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return workerResponse{}, err
	}
	raw = append(raw, '\n')
	if _, err := w.stdin.Write(raw); err != nil {
		w.stopLocked()
		return workerResponse{}, fmt.Errorf("%w: write: %v", ErrWorkerFailed, err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res, ok := <-w.lines:
		if !ok || res.err != nil {
			rerr := res.err
			if rerr == nil {
				rerr = io.EOF
			}
			w.stopLocked()
			return workerResponse{}, fmt.Errorf("%w: read: %v", ErrWorkerFailed, rerr)
		}
		var resp workerResponse
		if err := json.Unmarshal(res.line, &resp); err != nil {
			w.stopLocked()
			return workerResponse{}, fmt.Errorf("%w: decode: %v", ErrWorkerFailed, err)
		}
		if !resp.OK {
			return resp, fmt.Errorf("%w: %s", ErrWorkerFailed, resp.Error)
		}
		return resp, nil
	case <-ctx.Done():
		w.stopLocked()
		return workerResponse{}, ctx.Err()
	case <-timer.C:
		w.stopLocked()
		return workerResponse{}, ErrTimeout
	}
}

// TranslateBatch ensures packID is loaded and translates items in one worker call.
// Repeated normalized texts are served from an in-memory bounded LRU cache without
// invoking the NMT subprocess. Retries once on transient worker crash.
func (w *Worker) TranslateBatch(ctx context.Context, packID, modelPath, srcVocabPath, trgVocabPath string, items []BatchItem) ([]BatchItem, error) {
	if len(items) == 0 {
		return nil, nil
	}

	out := make([]BatchItem, len(items))
	var pending []BatchItem
	pendingNorms := make([]string, 0, len(items))
	pendingIdxByNorm := make(map[string][]int, len(items))

	for i, it := range items {
		out[i].Key = it.Key
		norm := normalizeCueText(it.Text)
		if norm == "" {
			continue
		}
		if w.memo != nil {
			if cached, ok := w.memo.get(textMemoKey{packID: packID, modelPath: modelPath, text: norm}); ok {
				out[i].Text = cached
				continue
			}
		}
		if _, dup := pendingIdxByNorm[norm]; !dup {
			pending = append(pending, it)
			pendingNorms = append(pendingNorms, norm)
		}
		pendingIdxByNorm[norm] = append(pendingIdxByNorm[norm], i)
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
		if !ok && i < len(translated) {
			text = translated[i].Text
		}
		norm := pendingNorms[i]
		if w.memo != nil && text != "" {
			w.memo.put(textMemoKey{packID: packID, modelPath: modelPath, text: norm}, text)
		}
		for _, outIdx := range pendingIdxByNorm[norm] {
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
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := w.ensureStartedLocked(ctx); err != nil {
			return nil, err
		}
		if w.loadedPack != packID {
			req := map[string]string{
				"op":           "load",
				"packId":       packID,
				"modelPath":    modelPath,
				"srcVocabPath": srcVocabPath,
				"trgVocabPath": trgVocabPath,
			}
			resp, err := w.roundTripLocked(ctx, req, workerLoadTimeout)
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
		reqID := fmt.Sprintf("t-%d", w.reqSeq.Add(1))
		resp, err := w.roundTripLocked(ctx, map[string]any{
			"op":    "translate",
			"reqId": reqID,
			"items": items,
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

// UnloadIfLoaded releases the loaded model when packID matches (or packID == "").
func (w *Worker) UnloadIfLoaded(packID string) {
	if w.memo != nil {
		w.memo.clearPack(packID)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cmd == nil {
		return
	}
	if packID != "" && w.loadedPack != packID {
		return
	}
	w.stopLocked()
}

// Close shuts down any running worker process immediately.
func (w *Worker) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopLocked()
}

func (m *Manager) ensureWorker() *Worker {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.worker == nil {
		m.worker = NewWorker()
	}
	return m.worker
}

// TranslateBatch translates a batch of cues using the installed packID.
func (m *Manager) TranslateBatch(ctx context.Context, cfg Config, packID string, items []BatchItem) ([]BatchItem, error) {
	modelPath, srcVocabPath, trgVocabPath, err := m.ModelPaths(cfg, packID)
	if err != nil {
		return nil, err
	}
	return m.ensureWorker().TranslateBatch(ctx, packID, modelPath, srcVocabPath, trgVocabPath, items)
}

// UnloadIfLoaded stops the worker if packID is currently loaded.
func (m *Manager) UnloadIfLoaded(packID string) {
	m.mu.Lock()
	w := m.worker
	m.mu.Unlock()
	if w != nil {
		w.UnloadIfLoaded(packID)
	}
}

// Close shuts down the translation worker if running.
func (m *Manager) Close() {
	m.mu.Lock()
	w := m.worker
	m.worker = nil
	m.mu.Unlock()
	if w != nil {
		w.Close()
	}
}
