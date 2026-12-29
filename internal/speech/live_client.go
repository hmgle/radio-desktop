package speech

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"radio-desktop/internal/model"
)

const (
	liveFeedQueueSize    = 160 // ~5.1s of 512-sample (32ms) frames for smooth cold-start catch-up
	liveWriteTimeoutHint = 2 * time.Second
)

// LiveEventType identifies an asynchronous event emitted by LiveRecognizer.
type LiveEventType string

const (
	LiveEventReady     LiveEventType = "ready"
	LiveEventListening LiveEventType = "listening"
	LiveEventDecoding  LiveEventType = "decoding"
	LiveEventSegment   LiveEventType = "segment"
	LiveEventGap       LiveEventType = "gap"
	LiveEventDone      LiveEventType = "done"
	LiveEventError     LiveEventType = "error"
)

// LiveEvent is pushed from the streaming speech worker to the live controller.
type LiveEvent struct {
	Type    LiveEventType
	Segment Segment
	LagMs   int64
	Err     error
}

type liveFeedPacket struct {
	startSample uint64
	samples     []float32
}

// LiveRecognizer manages a long-running isolated `--live` sherpa-onnx worker.
// Feed() is non-blocking, while FeedContext() provides bounded backpressure on
// a dedicated ASR goroutine and unblocks immediately on cancellation, writer
// failure, or Close().
type LiveRecognizer struct {
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	lock        *ResourceLock
	epoch       uint64
	feedCh      chan liveFeedPacket
	events      chan LiveEvent
	stderrCh    <-chan []byte
	closedCh    chan struct{}
	readerDone  chan struct{}
	dropped     atomic.Uint64
	closed      atomic.Bool
	finishing   atomic.Bool
	feedMu      sync.Mutex
	feedClosed  bool
	closeChOnce sync.Once
	closeOnce   sync.Once
	reapOnce    sync.Once
	stderrOnce  sync.Once
	stderrText  string
	wg          sync.WaitGroup
}

// LiveStartOptions configures a streaming live ASR worker session.
type LiveStartOptions struct {
	Epoch            uint64
	DelaySecs        int
	ForceSegmentSecs int
	OverlapMs        int
}

// OpenLiveRecognizer verifies runtime and model integrity under a shared
// resource lock, spawns the isolated `--live` worker, waits for readiness, and
// starts PCM forwarding.
func (m *Manager) OpenLiveRecognizer(ctx context.Context, cfg Config, opts LiveStartOptions) (*LiveRecognizer, error) {
	cfg = cfg.normalized()
	if m == nil {
		m = NewManager()
	}
	lock, err := m.PrepareRuntime(ctx, cfg)
	if err != nil {
		return nil, err
	}
	forceSecs := opts.ForceSegmentSecs
	if forceSecs <= 0 {
		forceSecs = LiveForceSegmentSecs(opts.DelaySecs, cfg.MaxSegmentSecs)
	}
	overlapMs := opts.OverlapMs
	if overlapMs <= 0 {
		overlapMs = defaultLiveOverlapMs
	}
	payload := nativeWorkerConfig{
		Epoch:            opts.Epoch,
		RuntimeDir:       RuntimeDir(cfg.DataDir),
		Model:            cfg.Model,
		ModelDir:         ModelDir(cfg.DataDir, cfg.Model),
		VAD:              modelFilePath(cfg.DataDir, VADModelID, "silero_vad.onnx"),
		Language:         cfg.Language,
		Threads:          EffectiveThreads(cfg.Threads),
		MaxSegmentSecs:   cfg.MaxSegmentSecs,
		VADProfile:       cfg.VADProfile,
		ForceSegmentSecs: forceSecs,
		OverlapMs:        overlapMs,
	}
	rawArgs, err := json.Marshal(payload)
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	cmd, err := workerCommandFactory("--live", string(rawArgs))
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	return spawnLiveRecognizer(ctx, cmd, lock, opts.Epoch)
}

func spawnLiveRecognizer(ctx context.Context, cmd *exec.Cmd, lock *ResourceLock, epoch uint64) (*LiveRecognizer, error) {
	configureProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		if lock != nil {
			lock.Unlock()
		}
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		if lock != nil {
			lock.Unlock()
		}
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		if lock != nil {
			lock.Unlock()
		}
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		if lock != nil {
			lock.Unlock()
		}
		return nil, err
	}

	stderrCh := drainBounded(stderr, 16384)
	rawEvents := startEventReader(stdout)
	rec := &LiveRecognizer{
		cmd:        cmd,
		stdin:      stdin,
		lock:       lock,
		epoch:      epoch,
		feedCh:     make(chan liveFeedPacket, liveFeedQueueSize),
		events:     make(chan LiveEvent, 64),
		stderrCh:   stderrCh,
		closedCh:   make(chan struct{}),
		readerDone: make(chan struct{}),
	}

	// Wait for worker "ready" before starting the steady-state reader/writer loops.
	timer := time.NewTimer(workerReadyTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		_ = rec.Close()
		return nil, ctx.Err()
	case <-timer.C:
		_ = rec.Close()
		return nil, ErrTimeout
	case res, ok := <-rawEvents:
		if !ok {
			diag := rec.collectStderr()
			_ = rec.Close()
			if diag != "" {
				return nil, fmt.Errorf("live speech worker closed before ready: %s", diag)
			}
			return nil, errors.New("live speech worker closed before ready")
		}
		if res.err != nil {
			_ = rec.Close()
			return nil, res.err
		}
		if res.event.V != 1 || res.event.Epoch != epoch || res.event.Type != "ready" {
			_ = rec.Close()
			return nil, fmt.Errorf("live speech worker unexpected handshake: %+v", res.event)
		}
	}

	rec.wg.Add(2)
	go rec.writerLoop()
	go rec.readerLoop(rawEvents)
	return rec, nil
}

func (r *LiveRecognizer) signalClosed() {
	r.closeChOnce.Do(func() {
		close(r.closedCh)
	})
}

func (r *LiveRecognizer) closeFeed() {
	r.feedMu.Lock()
	if !r.feedClosed {
		r.feedClosed = true
		close(r.feedCh)
	}
	r.feedMu.Unlock()
}

// FeedContext enqueues 16 kHz mono float32 samples with bounded backpressure
// on the caller's dedicated ASR goroutine (never called from playback). Returns
// false immediately on cancellation, writer failure, Finish(), or Close().
func (r *LiveRecognizer) FeedContext(ctx context.Context, startSample16k uint64, samples []float32) bool {
	if r == nil || r.closed.Load() || r.finishing.Load() || len(samples) == 0 {
		return false
	}
	cp := make([]float32, len(samples))
	copy(cp, samples)
	pkt := liveFeedPacket{startSample: startSample16k, samples: cp}

	r.feedMu.Lock()
	if r.feedClosed {
		r.feedMu.Unlock()
		return false
	}
	// Fast non-blocking path under feedMu so Close/Finish cannot race close(feedCh).
	select {
	case r.feedCh <- pkt:
		r.feedMu.Unlock()
		return true
	default:
	}
	r.feedMu.Unlock()

	for {
		select {
		case <-r.closedCh:
			return false
		case <-ctx.Done():
			return false
		default:
		}
		r.feedMu.Lock()
		if r.feedClosed {
			r.feedMu.Unlock()
			return false
		}
		select {
		case r.feedCh <- pkt:
			r.feedMu.Unlock()
			return true
		default:
			r.feedMu.Unlock()
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-r.closedCh:
			timer.Stop()
			return false
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

// Feed enqueues 16 kHz mono float32 samples without blocking. If the queue is
// full, drops the oldest queued packet so recent speech is prioritized.
func (r *LiveRecognizer) Feed(startSample16k uint64, samples []float32) bool {
	if r == nil || r.closed.Load() || r.finishing.Load() || len(samples) == 0 {
		return false
	}
	cp := make([]float32, len(samples))
	copy(cp, samples)
	pkt := liveFeedPacket{startSample: startSample16k, samples: cp}
	r.feedMu.Lock()
	defer r.feedMu.Unlock()
	if r.feedClosed {
		return false
	}
	for {
		select {
		case r.feedCh <- pkt:
			return true
		default:
			select {
			case <-r.feedCh:
				r.dropped.Add(1)
			default:
			}
			if r.closed.Load() || r.feedClosed {
				return false
			}
		}
	}
}

// Finish signals graceful EOF to the live worker (draining queued frames,
// sending the count=0 EOF sentinel, and closing stdin) and waits up to ctx's
// deadline for final flushed segments before returning. Always closes the
// worker afterward if ctx expires.
func (r *LiveRecognizer) Finish(ctx context.Context) error {
	if r == nil || r.closed.Load() {
		return nil
	}
	r.finishing.Store(true)
	r.closeFeed()
	select {
	case <-r.readerDone:
		return nil
	case <-ctx.Done():
		_ = r.Close()
		return ctx.Err()
	}
}

// DroppedPackets returns how many PCM packets were shed due to ASR overload.
func (r *LiveRecognizer) DroppedPackets() uint64 {
	if r == nil {
		return 0
	}
	return r.dropped.Load()
}

// Events returns the read-only stream of live ASR events. Closed when the worker exits.
func (r *LiveRecognizer) Events() <-chan LiveEvent {
	return r.events
}

func (r *LiveRecognizer) writerLoop() {
	defer r.wg.Done()
	var buf []byte
	for pkt := range r.feedCh {
		if r.closed.Load() {
			return
		}
		buf = EncodeFramedPCM(pkt.startSample, pkt.samples, buf)
		if _, err := r.stdin.Write(buf); err != nil {
			r.signalClosed()
			return
		}
	}
	// Graceful Finish(): write count=0 EOF sentinel and close stdin so the
	// worker flushes remaining VAD/speech audio before exiting cleanly.
	if r.finishing.Load() && !r.closed.Load() {
		var eofSentinel [framedHeaderSize]byte
		_, _ = r.stdin.Write(eofSentinel[:])
		_ = r.stdin.Close()
	}
}

func (r *LiveRecognizer) readerLoop(rawEvents <-chan eventResult) {
	defer r.wg.Done()
	defer close(r.readerDone)
	defer close(r.events)
	defer r.signalClosed()
	for res := range rawEvents {
		if res.err != nil {
			r.sendEvent(LiveEvent{Type: LiveEventError, Err: res.err})
			return
		}
		ev := res.event
		if ev.V != 1 || ev.Epoch != r.epoch {
			r.sendEvent(LiveEvent{Type: LiveEventError, Err: errors.New("invalid live speech protocol version or epoch")})
			return
		}
		switch ev.Type {
		case "listening":
			r.sendEvent(LiveEvent{Type: LiveEventListening})
		case "decoding":
			r.sendEvent(LiveEvent{Type: LiveEventDecoding})
		case "gap":
			r.sendEvent(LiveEvent{Type: LiveEventGap})
		case "segment":
			text := CleanText(ev.Text)
			if HasSpeechContent(text) && ev.EndMs > ev.StartMs {
				var words model.CueWords
				if text == ev.Text && len(ev.Words) > 0 {
					words = model.SanitizeCueWords(text, ev.EndMs-ev.StartMs, ev.Words)
				}
				r.sendEvent(LiveEvent{
					Type: LiveEventSegment,
					Segment: Segment{
						StartMs: ev.StartMs,
						EndMs:   ev.EndMs,
						Text:    text,
						Words:   words,
					},
					LagMs: ev.LagMs,
				})
			}
		case "done":
			r.sendEvent(LiveEvent{Type: LiveEventDone})
			return
		}
	}
	if !r.closed.Load() && !r.finishing.Load() {
		diag := r.collectStderr()
		if diag != "" {
			r.sendEvent(LiveEvent{Type: LiveEventError, Err: fmt.Errorf("live speech worker exited: %s", diag)})
		} else {
			r.sendEvent(LiveEvent{Type: LiveEventError, Err: errors.New("live speech worker exited unexpectedly")})
		}
	}
}

func (r *LiveRecognizer) sendEvent(ev LiveEvent) {
	if r.closed.Load() {
		return
	}
	select {
	case r.events <- ev:
	default:
		if ev.Type == LiveEventSegment || ev.Type == LiveEventError || ev.Type == LiveEventDone {
			select {
			case <-r.events:
			default:
			}
			select {
			case r.events <- ev:
			default:
			}
		}
	}
}

func (r *LiveRecognizer) reapProcess() {
	r.reapOnce.Do(func() {
		if r.cmd != nil {
			killProcessGroup(r.cmd)
			_ = r.cmd.Wait()
		}
	})
}

func (r *LiveRecognizer) collectStderr() string {
	r.reapProcess()
	r.stderrOnce.Do(func() {
		if r.stderrCh != nil {
			data := <-r.stderrCh
			r.stderrText = CleanText(RedactURLs(string(data)))
		}
	})
	return r.stderrText
}

// Close terminates the live worker process group and releases its resource lock.
func (r *LiveRecognizer) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		r.closed.Store(true)
		r.signalClosed()
		r.closeFeed()
		if r.stdin != nil {
			_ = r.stdin.Close()
		}
		r.collectStderr()
		r.wg.Wait()
		if r.lock != nil {
			r.lock.Unlock()
			r.lock = nil
		}
	})
	return nil
}
