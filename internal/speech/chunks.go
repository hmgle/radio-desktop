package speech

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"radio-desktop/internal/media"
	"radio-desktop/internal/model"
)

const (
	maxWindowDecodeMs         = 32_000
	workerReadyTimeout        = 90 * time.Second
	maxProtocolLineBytes      = 65536
	ffmpegWindowMinTimout     = 30 * time.Second
	ffmpegShortWindowMarginMs = 1_000
	ffmpegEOFProbeOffsetMs    = 250
	ffmpegEOFProbeDurationMs  = 2_000
)

var workerEventTimeout = 60 * time.Second

type DecodedChunk struct {
	Path        string
	Samples     []float32
	StartMs     int64
	DurationMs  int64
	ClipStartMs int64
	ClipEndMs   int64
	ReachedEOF  bool
}

func (c *DecodedChunk) Close() {
	if c == nil {
		return
	}
	c.Samples = nil
	if c.Path != "" {
		_ = os.Remove(c.Path)
		c.Path = ""
	}
}

func CleanupTempChunks(dataDir string) {
	dir := TempDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if n := e.Name(); !e.IsDir() && ((strings.HasPrefix(n, "captions-") && strings.HasSuffix(n, ".pcm")) ||
			(strings.HasPrefix(n, "captions-spool-") && strings.HasSuffix(n, ".audio"))) {
			_ = os.Remove(filepath.Join(dir, n))
		}
	}
}

func DecodeChunk(ctx context.Context, cfg Config, input string, startMs, durationMs int64) (*DecodedChunk, error) {
	dec, err := OpenWindowDecoder(ctx, cfg, input)
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	return dec.DecodeWindow(ctx, startMs, durationMs)
}

func ffmpegWindowCmd(cfg Config, input string, startMs, durationMs int64, output string, overwrite bool) *exec.Cmd {
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-xerror"}
	if overwrite {
		args = append(args, "-y")
	}
	if isHTTPURL(input) {
		args = append(args, "-rw_timeout", strconv.FormatInt(int64(20*time.Second/time.Microsecond), 10), "-user_agent", cfg.UserAgent)
	}
	if startMs > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", float64(startMs)/1000.0))
	}
	args = append(args, "-i", input, "-t", fmt.Sprintf("%.3f", float64(durationMs)/1000.0),
		"-map", "0:a:0", "-vn", "-ac", "1", "-ar", "16000", "-f", "f32le", output)
	cmd := exec.Command(cfg.ResolvedFFmpegPath(), args...)
	cmd.Stdin = nil
	if env := ffmpegSubprocessEnv(cfg, input); env != nil {
		cmd.Env = env
	}
	return cmd
}

func decodeChunkFFmpeg(ctx context.Context, cfg Config, input string, startMs, durationMs int64) (*DecodedChunk, error) {
	cfg = cfg.normalized()
	if durationMs <= 0 || durationMs > maxWindowDecodeMs || startMs < 0 {
		return nil, errors.New("invalid audio window")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tmpDir := TempDir(cfg.DataDir)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, err
	}
	pcmPath := filepath.Join(tmpDir, "captions-"+uuid.NewString()+".pcm")
	reserved, err := os.OpenFile(pcmPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_ = reserved.Close()

	chunk := &DecodedChunk{Path: pcmPath, StartMs: startMs}
	keep := false
	defer func() {
		if !keep {
			chunk.Close()
		}
	}()

	if _, err := runCommandBounded(ctx, ffmpegWindowCmd(cfg, input, startMs, durationMs, pcmPath, true), ffmpegWindowMinTimout, 16384); err != nil {
		return nil, ctxErr(ctx, err)
	}
	info, err := os.Stat(pcmPath)
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		chunk.Close()
		return &DecodedChunk{StartMs: startMs, ReachedEOF: true}, nil
	}
	if size < 0 || size%4 != 0 || size > durationMs*64+2048 {
		return nil, errors.New("invalid decoded audio window")
	}
	chunk.DurationMs = max(int64(1), size/64)
	if durationMs-chunk.DurationMs > min(int64(ffmpegShortWindowMarginMs), durationMs/2) {
		out, _, perr := runCommandBoundedSplit(ctx, ffmpegWindowCmd(cfg, input, max(int64(0), startMs+chunk.DurationMs+ffmpegEOFProbeOffsetMs), ffmpegEOFProbeDurationMs, "pipe:1", false), ffmpegWindowMinTimout, 4096)
		if perr != nil {
			return nil, ctxErr(ctx, perr)
		}
		chunk.ReachedEOF = len(out) == 0
	}
	keep = true
	return chunk, nil
}

type workerEvent struct {
	V            int            `json:"v"`
	Epoch        uint64         `json:"epoch"`
	Type         string         `json:"type"`
	Capabilities []string       `json:"capabilities,omitempty"`
	StartMs      int64          `json:"start_ms"`
	EndMs        int64          `json:"end_ms"`
	LagMs        int64          `json:"lag_ms"`
	Text         string         `json:"text"`
	Words        model.CueWords `json:"words,omitempty"`
}

type workerProcess struct {
	proc *media.LineProcess
	lock *ResourceLock
}

func (p *workerProcess) startReady(ctx context.Context, cmd *exec.Cmd, lock *ResourceLock, epoch uint64, closedMsg string) (workerEvent, error) {
	proc, err := media.StartLineProcess(cmd, maxProtocolLineBytes, 8192, 64, 16384, true)
	if err != nil {
		if lock != nil {
			lock.Unlock()
		}
		return workerEvent{}, err
	}
	p.proc, p.lock = proc, lock
	ev, err := p.readEvent(ctx, workerReadyTimeout, epoch, closedMsg)
	if err != nil {
		return workerEvent{}, err
	}
	if ev.Type != "ready" {
		return workerEvent{}, fmt.Errorf("speech worker unexpected handshake: got %q", ev.Type)
	}
	return ev, nil
}

func (p *workerProcess) collectStderr() string {
	if p.proc == nil {
		return ""
	}
	return CleanText(RedactURLs(string(p.proc.Stderr())))
}

func (p *workerProcess) releaseLock() {
	if p.lock != nil {
		p.lock.Unlock()
		p.lock = nil
	}
}

func parseWorkerLine(line []byte, epoch uint64) (workerEvent, error) {
	var ev workerEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return workerEvent{}, err
	}
	if ev.V != 1 || ev.Epoch != epoch {
		return workerEvent{}, errors.New("invalid speech protocol version or epoch")
	}
	return ev, nil
}

func (p *workerProcess) readEvent(ctx context.Context, timeout time.Duration, epoch uint64, closedMsg string) (workerEvent, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return workerEvent{}, ctx.Err()
	case <-timer.C:
		return workerEvent{}, ErrTimeout
	case res, ok := <-p.proc.Lines:
		if !ok || errors.Is(res.Err, io.EOF) {
			if diag := p.collectStderr(); diag != "" {
				return workerEvent{}, fmt.Errorf("%s: %s", closedMsg, diag)
			}
			return workerEvent{}, errors.New(closedMsg)
		}
		if res.Err != nil {
			return workerEvent{}, res.Err
		}
		return parseWorkerLine(res.Line, epoch)
	}
}

func eventSegment(ev workerEvent, baseMs, maxEndMs int64) (Segment, bool) {
	text := CleanText(ev.Text)
	if !HasSpeechContent(text) || ev.EndMs <= ev.StartMs || (maxEndMs > 0 && ev.StartMs >= maxEndMs) {
		return Segment{}, false
	}
	endMs := ev.EndMs
	if maxEndMs > 0 {
		endMs = min(endMs, maxEndMs)
	}
	var words model.CueWords
	if text == ev.Text && len(ev.Words) > 0 {
		words = model.SanitizeCueWords(text, endMs-ev.StartMs, ev.Words)
	}
	return Segment{baseMs + ev.StartMs, baseMs + endMs, text, words}, true
}

func buildWorkerCmd(cfg Config, mode string, epoch uint64, forceSecs, overlapMs int) (*exec.Cmd, error) {
	cfg = cfg.normalized()
	rawArgs, err := json.Marshal(nativeWorkerConfig{
		Epoch: epoch, RuntimeDir: RuntimeDir(cfg.DataDir), Model: cfg.Model,
		ModelDir: ModelDir(cfg.DataDir, cfg.Model), VAD: modelFilePath(cfg.DataDir, VADModelID, "silero_vad.onnx"),
		Language: cfg.Language, Threads: EffectiveThreads(cfg.Threads),
		MaxSegmentSecs: cfg.MaxSegmentSecs, VADProfile: cfg.VADProfile,
		ForceSegmentSecs: forceSecs, OverlapMs: overlapMs,
	})
	if err != nil {
		return nil, err
	}
	return workerCommandFactory(mode, string(rawArgs))
}

func workerCommand(cfg Config) (*exec.Cmd, error) { return buildWorkerCmd(cfg, "--chunks", 0, 0, 0) }

func isLoopbackHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func ffmpegSubprocessEnv(cfg Config, input string) []string {
	if isLoopbackHTTPURL(input) || cfg.ProxyMode == "direct" {
		return buildSubprocessEnv(Config{ProxyMode: "direct"})
	}
	if cfg.ProxyMode == "manual" && cfg.ProxyURL != "" {
		return buildSubprocessEnv(cfg)
	}
	return nil
}

type ChunkRecognizer struct {
	workerProcess
	tempDir           string
	supportsInlinePCM bool
	poisoned          bool
	closeOnce         sync.Once
}

func StartChunkRecognizer(ctx context.Context, cfg Config, mgr *Manager) (*ChunkRecognizer, error) {
	cfg = cfg.normalized()
	if mgr == nil {
		mgr = NewManager()
	}
	lock, err := mgr.PrepareRuntime(ctx, cfg)
	if err != nil {
		return nil, err
	}
	cmd, err := workerCommand(cfg)
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	rec, err := spawnChunkRecognizer(ctx, cmd, lock)
	if err != nil {
		return nil, err
	}
	rec.tempDir = TempDir(cfg.DataDir)
	return rec, nil
}

func spawnChunkRecognizer(ctx context.Context, cmd *exec.Cmd, lock *ResourceLock) (*ChunkRecognizer, error) {
	rec := &ChunkRecognizer{}
	ev, err := rec.startReady(ctx, cmd, lock, 0, "speech worker closed its output")
	if err != nil {
		_ = rec.Close()
		return nil, err
	}
	rec.supportsInlinePCM = slices.Contains(ev.Capabilities, "pcm_samples")
	return rec, nil
}

func (r *ChunkRecognizer) abortProcess() {
	if r.proc == nil {
		return
	}
	_ = r.proc.CloseStdin()
	r.proc.Kill(true)
	r.proc.StopReader()
	r.proc.Reap("", 0, true)
}

func (r *ChunkRecognizer) writeTempPCM(samples []float32) (string, error) {
	dir := r.tempDir
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
	}
	f, err := os.CreateTemp(dir, "captions-*.pcm")
	if err != nil {
		return "", err
	}
	tmpPath := f.Name()
	if _, err := f.Write(media.Float32sAsLEBytes(samples)); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return tmpPath, nil
}

func (r *ChunkRecognizer) writeRequest(ctx context.Context, headerLine, pcmBytes []byte, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	writeDone := make(chan error, 1)
	go func() {
		if _, err := r.proc.WriteStdin(headerLine); err != nil {
			writeDone <- err
			return
		}
		if len(pcmBytes) > 0 {
			if _, err := r.proc.WriteStdin(pcmBytes); err != nil {
				writeDone <- err
				return
			}
		}
		writeDone <- nil
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-writeDone:
		if err != nil {
			return ctxErr(ctx, err)
		}
		return nil
	case <-ctx.Done():
		r.abortProcess()
		<-writeDone
		return ctx.Err()
	case <-timer.C:
		r.abortProcess()
		<-writeDone
		return ErrTimeout
	}
}

func (r *ChunkRecognizer) Recognize(ctx context.Context, chunk *DecodedChunk, onSegment func(Segment) error) (retErr error) {
	if r.poisoned {
		return errors.New("speech worker desynchronized after prior error")
	}
	defer func() {
		if retErr != nil {
			r.poisoned = true
		}
	}()
	if chunk == nil || (len(chunk.Samples) == 0 && chunk.Path == "") {
		return errors.New("missing decoded audio chunk")
	}
	reqPayload := map[string]any{}
	var pcmBytes []byte
	if len(chunk.Samples) > 0 {
		if r.supportsInlinePCM {
			reqPayload["pcm_samples"] = len(chunk.Samples)
			pcmBytes = media.Float32sAsLEBytes(chunk.Samples)
		} else if chunk.Path != "" {
			reqPayload["path"] = chunk.Path
		} else {
			tmpPath, err := r.writeTempPCM(chunk.Samples)
			if err != nil {
				return err
			}
			defer os.Remove(tmpPath)
			reqPayload["path"] = tmpPath
		}
	} else {
		reqPayload["path"] = chunk.Path
	}
	if chunk.ClipEndMs > chunk.ClipStartMs {
		reqPayload["clip_start_ms"], reqPayload["clip_end_ms"] = chunk.ClipStartMs, chunk.ClipEndMs
	}
	reqLine, err := json.Marshal(reqPayload)
	if err != nil {
		return err
	}
	if err := r.writeRequest(ctx, append(reqLine, '\n'), pcmBytes, workerEventTimeout); err != nil {
		return err
	}

	for {
		ev, err := r.readEvent(ctx, workerEventTimeout, 0, "speech worker closed its output")
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTimeout) {
				r.abortProcess()
			}
			return err
		}
		switch ev.Type {
		case "decoding", "listening":
		case "segment":
			if ev.EndMs <= ev.StartMs || ev.EndMs > chunk.DurationMs+33 {
				return errors.New("invalid speech segment time range")
			}
			if seg, ok := eventSegment(ev, chunk.StartMs, chunk.DurationMs); ok && onSegment != nil {
				if err := onSegment(seg); err != nil {
					return err
				}
			}
		case "done":
			return nil
		default:
			return fmt.Errorf("unexpected speech protocol event: %q", ev.Type)
		}
	}
}

func (r *ChunkRecognizer) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		r.collectStderr()
		r.releaseLock()
	})
	return nil
}
