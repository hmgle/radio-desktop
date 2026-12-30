package speech

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
)

const liveFeedQueueSize = 160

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

var liveFeedBufPool = sync.Pool{New: func() any { b := make([]float32, nativeVADWindow); return &b }}

func makeFeedPacket(startSample uint64, samples []float32) liveFeedPacket {
	if len(samples) <= nativeVADWindow {
		bp := liveFeedBufPool.Get().(*[]float32)
		buf := (*bp)[:len(samples)]
		copy(buf, samples)
		return liveFeedPacket{startSample, buf, true}
	}
	return liveFeedPacket{startSample: startSample, samples: append([]float32(nil), samples...)}
}

func releaseFeedPacket(pkt liveFeedPacket) {
	if pkt.pooled && cap(pkt.samples) == nativeVADWindow {
		b := pkt.samples[:nativeVADWindow]
		liveFeedBufPool.Put(&b)
	}
}

type LiveRecognizer struct {
	workerProcess
	epoch                     uint64
	feedCh                    chan liveFeedPacket
	events                    chan LiveEvent
	closedCh, finishCh, rDone chan struct{}
	dropped                   atomic.Uint64
	closed, finishing         atomic.Bool
	closeChOnce, finishChOnce sync.Once
	closeOnce                 sync.Once
	wg                        sync.WaitGroup
}

type LiveStartOptions struct {
	Epoch            uint64
	DelaySecs        int
	ForceSegmentSecs int
	OverlapMs        int
}

func (m *Manager) OpenLiveRecognizer(ctx context.Context, cfg Config, opts LiveStartOptions) (*LiveRecognizer, error) {
	cfg = cfg.normalized()
	if m == nil {
		m = NewManager()
	}
	lock, err := m.PrepareRuntime(ctx, cfg)
	if err != nil {
		return nil, err
	}
	forceSecs, overlapMs := opts.ForceSegmentSecs, opts.OverlapMs
	if forceSecs <= 0 {
		forceSecs = LiveForceSegmentSecs(opts.DelaySecs, cfg.MaxSegmentSecs)
	}
	if overlapMs <= 0 {
		overlapMs = defaultLiveOverlapMs
	}
	cmd, err := buildWorkerCmd(cfg, "--live", opts.Epoch, forceSecs, overlapMs)
	if err != nil {
		lock.Unlock()
		return nil, err
	}
	return spawnLiveRecognizer(ctx, cmd, lock, opts.Epoch)
}

func spawnLiveRecognizer(ctx context.Context, cmd *exec.Cmd, lock *ResourceLock, epoch uint64) (*LiveRecognizer, error) {
	rec := &LiveRecognizer{
		epoch: epoch, feedCh: make(chan liveFeedPacket, liveFeedQueueSize), events: make(chan LiveEvent, 64),
		closedCh: make(chan struct{}), finishCh: make(chan struct{}), rDone: make(chan struct{}),
	}
	if _, err := rec.startReady(ctx, cmd, lock, epoch, "live speech worker closed before ready"); err != nil {
		_ = rec.Close()
		return nil, err
	}
	rec.wg.Add(2)
	go rec.writerLoop()
	go rec.readerLoop()
	return rec, nil
}

func (r *LiveRecognizer) signalClosed() { r.closeChOnce.Do(func() { close(r.closedCh) }) }
func (r *LiveRecognizer) signalFinish() { r.finishChOnce.Do(func() { close(r.finishCh) }) }

func (r *LiveRecognizer) FeedContext(ctx context.Context, startSample16k uint64, samples []float32) bool {
	if r == nil || r.closed.Load() || r.finishing.Load() || len(samples) == 0 {
		return false
	}
	pkt := makeFeedPacket(startSample16k, samples)
	select {
	case r.feedCh <- pkt:
		return true
	case <-r.closedCh:
	case <-r.finishCh:
	case <-ctx.Done():
	}
	releaseFeedPacket(pkt)
	return false
}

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

func (r *LiveRecognizer) Finish(ctx context.Context) error {
	if r == nil || r.closed.Load() {
		return nil
	}
	r.finishing.Store(true)
	r.signalFinish()
	select {
	case <-r.rDone:
		return nil
	case <-ctx.Done():
		_ = r.Close()
		return ctx.Err()
	}
}

func (r *LiveRecognizer) DroppedPackets() uint64 {
	if r == nil {
		return 0
	}
	return r.dropped.Load()
}

func (r *LiveRecognizer) Events() <-chan LiveEvent { return r.events }

func (r *LiveRecognizer) writerLoop() {
	defer r.wg.Done()
	var buf []byte
	draining := false
	for {
		var pkt liveFeedPacket
		if draining {
			select {
			case <-r.closedCh:
				return
			case pkt = <-r.feedCh:
			default:
				if !r.closed.Load() {
					var eof [framedHeaderSize]byte
					_, _ = r.proc.WriteStdin(eof[:])
					_ = r.proc.CloseStdin()
				}
				return
			}
		} else {
			select {
			case <-r.closedCh:
				return
			case <-r.finishCh:
				draining = true
				continue
			case pkt = <-r.feedCh:
			}
		}
		buf = EncodeFramedPCM(pkt.startSample, pkt.samples, buf)
		releaseFeedPacket(pkt)
		if r.closed.Load() {
			return
		}
		if _, err := r.proc.WriteStdin(buf); err != nil {
			r.signalClosed()
			return
		}
	}
}

func (r *LiveRecognizer) readerLoop() {
	defer r.wg.Done()
	defer close(r.rDone)
	defer close(r.events)
	defer r.signalClosed()
	for res := range r.proc.Lines {
		if errors.Is(res.Err, io.EOF) {
			break
		}
		if res.Err != nil {
			r.sendEvent(LiveEvent{Type: LiveEventError, Err: res.Err})
			return
		}
		ev, err := parseWorkerLine(res.Line, r.epoch)
		if err != nil {
			r.sendEvent(LiveEvent{Type: LiveEventError, Err: err})
			return
		}
		switch ev.Type {
		case "listening", "decoding", "gap":
			r.sendEvent(LiveEvent{Type: LiveEventType(ev.Type)})
		case "segment":
			if seg, ok := eventSegment(ev, 0, 0); ok {
				r.sendEvent(LiveEvent{Type: LiveEventSegment, Segment: seg, LagMs: ev.LagMs})
			}
		case "done":
			r.sendEvent(LiveEvent{Type: LiveEventDone})
			return
		}
	}
	if !r.closed.Load() && !r.finishing.Load() {
		msg := "live speech worker exited unexpectedly"
		if diag := r.collectStderr(); diag != "" {
			msg = "live speech worker exited: " + diag
		}
		r.sendEvent(LiveEvent{Type: LiveEventError, Err: errors.New(msg)})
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

func (r *LiveRecognizer) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		r.closed.Store(true)
		r.signalClosed()
		r.signalFinish()
		if r.proc != nil {
			_ = r.proc.CloseStdin()
			r.proc.Kill(true)
			r.proc.StopReader()
		}
		r.wg.Wait()
		r.collectStderr()
		r.releaseLock()
	})
	return nil
}
