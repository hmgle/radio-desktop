package liveaudio

import (
	"errors"
	"io"
	"sync"
	"time"
)

const (
	decoderReadWait     = 20 * time.Millisecond
	maxTimelineAnchors  = 128
	underrunFadeSamples = 256
	seekFadeSamples     = 240 // ~5ms fade-in on seek/jump transitions
)

type timelineAnchor struct {
	decoderFrame, ringFrame int64
	frozen                  bool
}

type RingDecoder struct {
	ring                 *SharedRing
	delayFrames          int64
	overflowToOldest     bool
	overflowOldestMargin int64
	onOverflow           func(oldestFrame, newCursor int64)

	mu                        sync.Mutex
	ringCursor, decoderFrames int64
	closed, underrun          bool
	fadeInTotal               int
	fadeInDone                int
	overflowCount             uint64
	lastL, lastR              float32
	anchors                   []timelineAnchor
}

type RingDecoderOptions struct {
	FadeInFrames         int
	OverflowToOldest     bool
	OverflowOldestMargin int64
}

func NewRingDecoder(ring *SharedRing, startFrame, delayFrames int64, onOverflow func(oldestFrame, newCursor int64)) *RingDecoder {
	return NewRingDecoderWithOptions(ring, startFrame, delayFrames, onOverflow, RingDecoderOptions{})
}

func NewRingDecoderWithOptions(ring *SharedRing, startFrame, delayFrames int64, onOverflow func(oldestFrame, newCursor int64), opts RingDecoderOptions) *RingDecoder {
	startFrame = max(int64(0), startFrame)
	return &RingDecoder{
		ring: ring, delayFrames: max(int64(0), delayFrames),
		overflowToOldest:     opts.OverflowToOldest,
		overflowOldestMargin: max(int64(0), opts.OverflowOldestMargin),
		onOverflow:           onOverflow,
		ringCursor:           startFrame,
		fadeInTotal:          max(0, opts.FadeInFrames),
		anchors:              []timelineAnchor{{ringFrame: startFrame}},
	}
}

func (d *RingDecoder) SampleRate() int { return PlaybackRate }
func (d *RingDecoder) Channels() int   { return PlaybackChannels }
func (d *RingDecoder) Len() int64      { return -1 }

func (d *RingDecoder) SetPosition(frame int64) error {
	if frame == 0 {
		return nil
	}
	return errors.New("liveaudio: seek not supported on live ring decoder")
}

func (d *RingDecoder) Close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	return nil
}

func (d *RingDecoder) RingCursor() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ringCursor
}

func (d *RingDecoder) OverflowCount() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.overflowCount
}

func (d *RingDecoder) UpdateDelayConfig(delayFrames int64, overflowToOldest bool, overflowOldestMargin int64) {
	d.mu.Lock()
	d.delayFrames = max(int64(0), delayFrames)
	d.overflowToOldest = overflowToOldest
	d.overflowOldestMargin = max(int64(0), overflowOldestMargin)
	d.mu.Unlock()
}

func (d *RingDecoder) RingFrameForDecoderFrame(decoderFrame int64) int64 {
	decoderFrame = max(int64(0), decoderFrame)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.anchors) == 0 {
		return 0
	}
	anchor := d.anchors[0]
	for _, a := range d.anchors[1:] {
		if a.decoderFrame > decoderFrame {
			break
		}
		anchor = a
	}
	if anchor.frozen {
		return anchor.ringFrame
	}
	return anchor.ringFrame + max(int64(0), decoderFrame-anchor.decoderFrame)
}

func (d *RingDecoder) appendAnchorLocked(ringFrame int64, frozen bool) {
	a := timelineAnchor{d.decoderFrames, ringFrame, frozen}
	if n := len(d.anchors); n > 0 {
		last := &d.anchors[n-1]
		if last.decoderFrame == a.decoderFrame {
			*last = a
			return
		}
		if (!last.frozen && !frozen && last.ringFrame+(a.decoderFrame-last.decoderFrame) == ringFrame) ||
			(last.frozen && frozen && last.ringFrame == ringFrame) {
			return
		}
	}
	d.anchors = append(d.anchors, a)
	if len(d.anchors) > maxTimelineAnchors {
		d.anchors = d.anchors[:copy(d.anchors, d.anchors[len(d.anchors)-maxTimelineAnchors:])]
	}
}

func (d *RingDecoder) Read(buf []float32) (int, error) {
	maxFrames := len(buf) / PlaybackChannels
	if maxFrames <= 0 {
		return 0, nil
	}
	for {
		d.mu.Lock()
		closed, cursor := d.closed, d.ringCursor
		d.mu.Unlock()
		if closed {
			return 0, io.EOF
		}
		res := d.ring.ReadFrames(cursor, buf, maxFrames, decoderReadWait)
		if res.Status == ReadEOF || res.Status == ReadCancelled {
			return 0, io.EOF
		}
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return 0, io.EOF
		}
		switch res.Status {
		case ReadData:
			if d.underrun {
				d.underrun = false
				d.appendAnchorLocked(cursor, false)
				fade := min(res.Frames, underrunFadeSamples)
				for i := range fade {
					g := float32(i+1) / float32(fade)
					buf[i*2], buf[i*2+1] = buf[i*2]*g, buf[i*2+1]*g
				}
			} else if d.fadeInDone < d.fadeInTotal {
				rem := min(res.Frames, d.fadeInTotal-d.fadeInDone)
				for i := range rem {
					g := float32(d.fadeInDone+i+1) / float32(d.fadeInTotal)
					buf[i*2], buf[i*2+1] = buf[i*2]*g, buf[i*2+1]*g
				}
				d.fadeInDone += rem
			}
			samples := res.Frames * PlaybackChannels
			if samples >= 2 {
				d.lastL, d.lastR = buf[samples-2], buf[samples-1]
			}
			d.ringCursor += int64(res.Frames)
			d.decoderFrames += int64(res.Frames)
			d.mu.Unlock()
			return samples, nil
		case ReadOverflow:
			liveTarget := max(res.OldestFrame, res.WrittenFrames-d.delayFrames)
			target := liveTarget
			if d.overflowToOldest {
				target = min(liveTarget, res.OldestFrame+d.overflowOldestMargin)
			}
			d.ringCursor, d.overflowCount, d.underrun = target, d.overflowCount+1, false
			d.appendAnchorLocked(target, false)
			cb := d.onOverflow
			d.mu.Unlock()
			if cb != nil {
				cb(res.OldestFrame, target)
			}
		case ReadTimeout:
			silenceFrames := min(maxFrames, playbackChunkLen)
			samples := silenceFrames * PlaybackChannels
			if !d.underrun {
				d.underrun = true
				d.appendAnchorLocked(d.ringCursor, true)
				fade := min(silenceFrames, underrunFadeSamples)
				for i := range fade {
					g := 1.0 - float32(i+1)/float32(fade)
					buf[i*2], buf[i*2+1] = d.lastL*g, d.lastR*g
				}
				clear(buf[fade*2 : samples])
				d.lastL, d.lastR = 0, 0
			} else {
				clear(buf[:samples])
			}
			d.decoderFrames += int64(silenceFrames)
			d.mu.Unlock()
			return samples, nil
		}
	}
}
