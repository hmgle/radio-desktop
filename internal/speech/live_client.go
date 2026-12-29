package speech

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"radio-desktop/internal/model"
)

const liveFeedQueueSize = 160 // ~5.1s of 512-sample (32ms) frames for smooth cold-start catch-up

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
	pooled      bool
}

var liveFeedBufPool = sync.Pool{
	New: func() any {
		b := make([]float32, nativeVADWindow)
		return &b
	},
}

func makeFeedPacket(startSample uint64, samples []float32) liveFeedPacket {
	if len(samples) <= nativeVADWindow {
		bp := liveFeedBufPool.Get().(*[]float32)
		buf := (*bp)[:len(samples)]
		copy(buf, samples)
		return liveFeedPacket{startSample: startSample, samples: buf, pooled: true}
	}
	cp := make([]float32, len(samples))
	copy(cp, samples)
	return liveFeedPacket{startSample: startSample, samples: cp}
}

func releaseFeedPacket(pkt liveFeedPacket) {
	if pkt.pooled && cap(pkt.samples) == nativeVADWindow {
		b := pkt.samples[:nativeVADWindow]
		liveFeedBufPool.Put(&b)
	}
}

// LiveRecognizer manages a long-running isolated `--live` sherpa-onnx worker.
// Feed() is non-blocking, while FeedContext() provides bounded backpressure on
// a dedicated ASR goroutine and unblocks immediately on cancellation, writer
// failure, Finish(), or Close().
type LiveRecognizer struct {
	workerProcess
	epoch        uint64
	feedCh       chan liveFeedPacket
	events       chan LiveEvent
	closedCh     chan struct{}
	finishCh     chan struct{}
	readerDone   chan struct{}
	dropped      atomic.Uint64
	closed       atomic.Bool
	finishing    atomic.Bool
	closeChOnce  sync.Once
	finishChOnce sync.Once
	closeOnce    sync.Once
	wg           sync.WaitGroup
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
	rec := &LiveRecognizer{
		epoch:      epoch,
		feedCh:     make(chan liveFeedPacket, liveFeedQueueSize),
		events:     make(chan LiveEvent, 64),
		closedCh:   make(chan struct{}),
		finishCh:   make(chan struct{}),
		readerDone: make(chan struct{}),
	}
	rawEvents, err := rec.workerProcess.start(cmd, lock)
	if err != nil {
		return nil, err
	}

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
	r.closeChOnce.Do(func() { close(r.closedCh) })
}

func (r *LiveRecognizer) signalFinish() {
	r.finishChOnce.Do(func() { close(r.finishCh) })
}

// FeedContext enqueues 16 kHz mono float32 samples with event-driven bounded
// backpressure (no polling timers). Returns false immediately on cancellation,
// writer failure, Finish(), or Close().
func (r *LiveRecognizer) FeedContext(ctx context.Context, startSample16k uint64, samples []float32) bool {
	if r == nil || r.closed.Load() || r.finishing.Load() || len(samples) == 0 {
		return false
	}
	pkt := makeFeedPacket(startSample16k, samples)
	select {
	case r.feedCh <- pkt:
		return true
	case <-r.closedCh:
		releaseFeedPacket(pkt)
		return false
	case <-r.finishCh:
		releaseFeedPacket(pkt)
		return false
	case <-ctx.Done():
		releaseFeedPacket(pkt)
		return false
	}
}

// Feed enqueues 16 kHz mono float32 samples without blocking. If the queue is
// full, drops the oldest queued packet so recent speech is prioritized.
func (r *LiveRecognizer) Feed(startSample16k uint64, samples []float32) bool {
	if r == nil || r.closed.Load() || r.finishing.Load() || len(samples) == 0 {
		return false
	}
	pkt := makeFeedPacket(startSample16k, samples)
	for {
		select {
		case r.feedCh <- pkt:
			return true
		case <-r.closedCh:
			releaseFeedPacket(pkt)
			return false
		case <-r.finishCh:
			releaseFeedPacket(pkt)
			return false
		default:
			select {
			case old := <-r.feedCh:
				releaseFeedPacket(old)
				r.dropped.Add(1)
			default:
			}
			if r.closed.Load() || r.finishing.Load() {
				releaseFeedPacket(pkt)
				return false
			}
		}
	}
}

// Finish signals graceful EOF to the live worker and waits up to ctx's deadline
// for final flushed segments before returning.
func (r *LiveRecognizer) Finish(ctx context.Context) error {
	if r == nil || r.closed.Load() {
		return nil
	}
	r.finishing.Store(true)
	r.signalFinish()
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
func (r *LiveRecognizer) Events() <-chan LiveEvent { return r.events }

func (r *LiveRecognizer) writerLoop() {
	defer r.wg.Done()
	var buf []byte
	writePacket := func(pkt liveFeedPacket) bool {
		buf = EncodeFramedPCM(pkt.startSample, pkt.samples, buf)
		releaseFeedPacket(pkt)
		if _, err := r.stdin.Write(buf); err != nil {
			r.signalClosed()
			return false
		}
		return true
	}

	for {
		select {
		case <-r.closedCh:
			return
		case pkt := <-r.feedCh:
			if r.closed.Load() || !writePacket(pkt) {
				return
			}
		case <-r.finishCh:
			for {
				select {
				case <-r.closedCh:
					return
				case pkt := <-r.feedCh:
					if r.closed.Load() || !writePacket(pkt) {
						return
					}
				default:
					if !r.closed.Load() {
						var eofSentinel [framedHeaderSize]byte
						_, _ = r.stdin.Write(eofSentinel[:])
						_ = r.stdin.Close()
					}
					return
				}
			}
		}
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
					Type:    LiveEventSegment,
					Segment: Segment{StartMs: ev.StartMs, EndMs: ev.EndMs, Text: text, Words: words},
					LagMs:   ev.LagMs,
				})
			}
		case "done":
			r.sendEvent(LiveEvent{Type: LiveEventDone})
			return
		}
	}
	if !r.closed.Load() && !r.finishing.Load() {
		if diag := r.collectStderr(); diag != "" {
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

// Close terminates the live worker process group and releases its resource lock.
func (r *LiveRecognizer) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		r.closed.Store(true)
		r.signalClosed()
		r.signalFinish()
		if r.stdin != nil {
			_ = r.stdin.Close()
		}
		r.collectStderr()
		r.wg.Wait()
		r.releaseLock()
	})
	return nil
}
