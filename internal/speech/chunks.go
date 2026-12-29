package speech

import (
	"bufio"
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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"radio-desktop/internal/model"
)

const (
	maxWindowDecodeMs         = 32_000
	workerReadyTimeout        = 90 * time.Second
	workerEventTimeout        = 60 * time.Second
	maxProtocolLineBytes      = 65536
	ffmpegWindowMinTimout     = 30 * time.Second
	ffmpegShortWindowMarginMs = 1_000
	ffmpegEOFProbeOffsetMs    = 250
	ffmpegEOFProbeDurationMs  = 2_000
)

// DecodedChunk holds a temporary 16 kHz mono float32le PCM window.
// When ClipEndMs > ClipStartMs, only PCM samples within [ClipStartMs, ClipEndMs)
// (relative to chunk start 0) are decoded by ASR while VAD still observes the full chunk.
// ReachedEOF is true only when the underlying decoder observed genuine end-of-media.
type DecodedChunk struct {
	Path        string
	StartMs     int64
	DurationMs  int64
	ClipStartMs int64
	ClipEndMs   int64
	ReachedEOF  bool
}

// Close removes the temporary PCM file from disk.
func (c *DecodedChunk) Close() {
	if c == nil || c.Path == "" {
		return
	}
	_ = os.Remove(c.Path)
	c.Path = ""
}

// CleanupTempChunks sweeps any leftover captions-*.pcm and captions-spool-*.audio files from previous runs.
func CleanupTempChunks(dataDir string) {
	dir := TempDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			continue
		}
		if (strings.HasPrefix(name, "captions-") && strings.HasSuffix(name, ".pcm")) ||
			(strings.HasPrefix(name, "captions-spool-") && strings.HasSuffix(name, ".audio")) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// DecodeChunk decodes [startMs, startMs+durationMs) of input into a 16 kHz mono
// float32le PCM file using the built-in decoder with automatic FFmpeg fallback.
func DecodeChunk(ctx context.Context, cfg Config, input string, startMs, durationMs int64) (*DecodedChunk, error) {
	dec, err := OpenWindowDecoder(ctx, cfg, input)
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	return dec.DecodeWindow(ctx, startMs, durationMs)
}

// decodeChunkFFmpeg uses external FFmpeg to decode only [startMs, startMs+durationMs)
// of input into a 16 kHz mono float32le PCM file.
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
	// Reserve the unique path before invoking FFmpeg.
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

	args := []string{
		"-hide_banner",
		"-nostdin",
		"-loglevel", "error",
		"-xerror",
		"-y",
	}
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		args = append(args,
			"-rw_timeout", strconv.FormatInt(int64(20*time.Second/time.Microsecond), 10),
			"-user_agent", cfg.UserAgent,
		)
	}
	if startMs > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", float64(startMs)/1000.0))
	}
	args = append(args,
		"-i", input,
		"-t", fmt.Sprintf("%.3f", float64(durationMs)/1000.0),
		"-map", "0:a:0",
		"-vn",
		"-ac", "1",
		"-ar", "16000",
		"-f", "f32le",
		pcmPath,
	)

	cmd := exec.Command(cfg.ResolvedFFmpegPath(), args...)
	cmd.Stdin = nil
	if env := ffmpegSubprocessEnv(cfg, input); env != nil {
		cmd.Env = env
	}
	if _, err := runCommandBounded(ctx, cmd, ffmpegWindowMinTimout, 16384); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	info, err := os.Stat(pcmPath)
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if size == 0 {
		chunk.Close()
		return &DecodedChunk{StartMs: startMs, DurationMs: 0, ReachedEOF: true}, nil
	}
	if size < 0 || size%4 != 0 || size > durationMs*64+2048 {
		return nil, errors.New("invalid decoded audio window")
	}
	chunk.DurationMs = size / 64
	if chunk.DurationMs == 0 && size > 0 {
		chunk.DurationMs = 1
	}
	// FFmpeg fast-seeking (-ss before -i) on codecs such as HE-AAC (SBR) can
	// legitimately decode tens of milliseconds to ~1s less than -t in the middle
	// of a long file. Never infer EOF from small shortfalls; only confirm EOF
	// via a follow-up probe when a window is substantially short.
	shortfall := durationMs - chunk.DurationMs
	probeThreshold := min(int64(ffmpegShortWindowMarginMs), durationMs/2)
	if shortfall > probeThreshold {
		hasMore, perr := probeFFmpegHasAudio(ctx, cfg, input, startMs+chunk.DurationMs+ffmpegEOFProbeOffsetMs)
		if perr != nil {
			return nil, perr
		}
		chunk.ReachedEOF = !hasMore
	}
	keep = true
	return chunk, nil
}

func probeFFmpegHasAudio(ctx context.Context, cfg Config, input string, startMs int64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if startMs < 0 {
		startMs = 0
	}
	args := []string{
		"-hide_banner",
		"-nostdin",
		"-loglevel", "error",
		"-xerror",
	}
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		args = append(args,
			"-rw_timeout", strconv.FormatInt(int64(20*time.Second/time.Microsecond), 10),
			"-user_agent", cfg.UserAgent,
		)
	}
	if startMs > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", float64(startMs)/1000.0))
	}
	args = append(args,
		"-i", input,
		"-t", fmt.Sprintf("%.3f", float64(ffmpegEOFProbeDurationMs)/1000.0),
		"-map", "0:a:0",
		"-vn",
		"-ac", "1",
		"-ar", "16000",
		"-f", "f32le",
		"pipe:1",
	)
	cmd := exec.Command(cfg.ResolvedFFmpegPath(), args...)
	cmd.Stdin = nil
	if env := ffmpegSubprocessEnv(cfg, input); env != nil {
		cmd.Env = env
	}
	out, _, err := runCommandBoundedSplit(ctx, cmd, ffmpegWindowMinTimout, 4096)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, err
	}
	return len(out) > 0, nil
}

type workerEvent struct {
	V       int            `json:"v"`
	Epoch   uint64         `json:"epoch"`
	Type    string         `json:"type"`
	StartMs int64          `json:"start_ms"`
	EndMs   int64          `json:"end_ms"`
	LagMs   int64          `json:"lag_ms"`
	Text    string         `json:"text"`
	Words   model.CueWords `json:"words,omitempty"`
}

type eventResult struct {
	event workerEvent
	err   error
}

// ChunkRecognizer keeps a warm native sherpa-onnx worker subprocess alive
// across bounded seekable audio windows, streaming segments as soon as each
// utterance decodes.
type ChunkRecognizer struct {
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	events     <-chan eventResult
	stderrCh   <-chan []byte
	stderrOnce sync.Once
	stderrText string
	poisoned   bool
	lock       *ResourceLock
	closeOnce  sync.Once
	reapOnce   sync.Once
}

// StartChunkRecognizer prepares the speech runtime, verifies the model, and
// spawns the warm chunk worker until it emits "ready".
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
	return spawnChunkRecognizer(ctx, cmd, lock)
}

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
	// Loopback relay URLs must never be sent through an environment proxy even
	// when http_proxy is set and no_proxy is empty.
	if isLoopbackHTTPURL(input) || cfg.ProxyMode == "direct" {
		return buildSubprocessEnv(Config{ProxyMode: "direct"})
	}
	if cfg.ProxyMode == "manual" && cfg.ProxyURL != "" {
		return buildSubprocessEnv(cfg)
	}
	return nil
}

func workerCommand(cfg Config) (*exec.Cmd, error) {
	cfg = cfg.normalized()
	payload := nativeWorkerConfig{
		Epoch:          0,
		RuntimeDir:     RuntimeDir(cfg.DataDir),
		Model:          cfg.Model,
		ModelDir:       ModelDir(cfg.DataDir, cfg.Model),
		VAD:            modelFilePath(cfg.DataDir, VADModelID, "silero_vad.onnx"),
		Language:       cfg.Language,
		Threads:        EffectiveThreads(cfg.Threads),
		MaxSegmentSecs: cfg.MaxSegmentSecs,
		VADProfile:     cfg.VADProfile,
	}
	rawArgs, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return workerCommandFactory("--chunks", string(rawArgs))
}

func spawnChunkRecognizer(ctx context.Context, cmd *exec.Cmd, lock *ResourceLock) (*ChunkRecognizer, error) {
	configureProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		lock.Unlock()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		lock.Unlock()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		lock.Unlock()
		return nil, err
	}

	stderrCh := drainBounded(stderr, 16384)
	events := startEventReader(stdout)
	rec := &ChunkRecognizer{
		cmd:      cmd,
		stdin:    stdin,
		events:   events,
		stderrCh: stderrCh,
		lock:     lock,
	}
	ev, err := rec.nextEvent(ctx, workerReadyTimeout)
	if err != nil {
		_ = rec.Close()
		return nil, err
	}
	if ev.Type != "ready" {
		_ = rec.Close()
		return nil, fmt.Errorf("speech worker is not ready: got %q", ev.Type)
	}
	return rec, nil
}

func startEventReader(stdout io.Reader) <-chan eventResult {
	ch := make(chan eventResult, 64)
	go func() {
		defer close(ch)
		br := bufio.NewReaderSize(stdout, 8192)
		for {
			line, err := readBoundedLine(br, maxProtocolLineBytes)
			if err != nil {
				if !errors.Is(err, io.EOF) {
					ch <- eventResult{err: err}
				}
				return
			}
			var ev workerEvent
			if jerr := json.Unmarshal(line, &ev); jerr != nil {
				ch <- eventResult{err: jerr}
				return
			}
			ch <- eventResult{event: ev}
		}
	}()
	return ch
}

func readBoundedLine(br *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		frag, err := br.ReadSlice('\n')
		out = append(out, frag...)
		if len(out) > limit {
			return nil, errors.New("invalid speech protocol line: exceeds 64 KiB")
		}
		if err == nil {
			return out, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(out) > 0 {
			return out, nil
		}
		return nil, err
	}
}

func (r *ChunkRecognizer) nextEvent(ctx context.Context, timeout time.Duration) (workerEvent, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return workerEvent{}, ctx.Err()
	case <-timer.C:
		return workerEvent{}, ErrTimeout
	case res, ok := <-r.events:
		if !ok {
			diag := r.collectStderr()
			if diag != "" {
				return workerEvent{}, fmt.Errorf("speech worker closed its output: %s", diag)
			}
			return workerEvent{}, errors.New("speech worker closed its output")
		}
		if res.err != nil {
			return workerEvent{}, res.err
		}
		if res.event.V != 1 || res.event.Epoch != 0 {
			return workerEvent{}, errors.New("invalid speech protocol version or epoch")
		}
		return res.event, nil
	}
}

func (r *ChunkRecognizer) reapProcess() {
	r.reapOnce.Do(func() {
		if r.cmd != nil {
			killProcessGroup(r.cmd)
			_ = r.cmd.Wait()
		}
	})
}

func (r *ChunkRecognizer) collectStderr() string {
	r.reapProcess()
	r.stderrOnce.Do(func() {
		if r.stderrCh != nil {
			data := <-r.stderrCh
			r.stderrText = CleanText(RedactURLs(string(data)))
		}
	})
	return r.stderrText
}

// Recognize sends one decoded PCM window to the warm worker and invokes onSegment
// for every non-empty recognized utterance before the window completes.
func (r *ChunkRecognizer) Recognize(ctx context.Context, chunk *DecodedChunk, onSegment func(Segment) error) (retErr error) {
	if r.poisoned {
		return errors.New("speech worker desynchronized after prior error")
	}
	defer func() {
		if retErr != nil {
			r.poisoned = true
		}
	}()
	if chunk == nil || chunk.Path == "" {
		return errors.New("missing decoded audio chunk")
	}
	reqPayload := map[string]any{"path": chunk.Path}
	if chunk.ClipEndMs > chunk.ClipStartMs {
		reqPayload["clip_start_ms"] = chunk.ClipStartMs
		reqPayload["clip_end_ms"] = chunk.ClipEndMs
	}
	reqLine, err := json.Marshal(reqPayload)
	if err != nil {
		return err
	}
	reqLine = append(reqLine, '\n')
	if _, err := r.stdin.Write(reqLine); err != nil {
		return err
	}

	for {
		ev, err := r.nextEvent(ctx, workerEventTimeout)
		if err != nil {
			return err
		}
		switch ev.Type {
		case "decoding", "listening":
			continue
		case "segment":
			if ev.EndMs <= ev.StartMs || ev.EndMs > chunk.DurationMs+33 {
				return errors.New("invalid speech segment time range")
			}
			text := CleanText(ev.Text)
			if HasSpeechContent(text) && ev.StartMs < chunk.DurationMs {
				endMs := ev.EndMs
				if endMs > chunk.DurationMs {
					endMs = chunk.DurationMs
				}
				var words model.CueWords
				if text == ev.Text && len(ev.Words) > 0 {
					words = model.SanitizeCueWords(text, endMs-ev.StartMs, ev.Words)
				}
				seg := Segment{
					StartMs: chunk.StartMs + ev.StartMs,
					EndMs:   chunk.StartMs + endMs,
					Text:    text,
					Words:   words,
				}
				if onSegment != nil {
					if err := onSegment(seg); err != nil {
						return err
					}
				}
			}
		case "done":
			return nil
		default:
			return fmt.Errorf("unexpected speech protocol event: %q", ev.Type)
		}
	}
}

// Close terminates the worker process group and releases the shared resource lock.
func (r *ChunkRecognizer) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		if r.stdin != nil {
			_ = r.stdin.Close()
		}
		r.collectStderr()
		if r.lock != nil {
			r.lock.Unlock()
			r.lock = nil
		}
	})
	return nil
}
