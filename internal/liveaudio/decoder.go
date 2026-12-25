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
	underrunFadeSamples = 256 // ~5.3ms fade-out into silence on underrun
)

// timelineAnchor maps a monotonic decoder-emitted frame index to the
// corresponding absolute ring frame (or frozen=true while emitting silence
// during a network underrun so the subtitle clock does not drift forward).
type timelineAnchor struct {
	decoderFrame int64
	ringFrame    int64
	frozen       bool
}

// RingDecoder implements mygo/audio.Decoder over SharedRing.
//
// Important mygo/audio contract: mygo/audio.NewPlayer runs a background stream
// goroutine that pre-reads ~1 second ahead and permanently terminates the stream
// (atEOF=true) if Decoder.Read ever returns (0, nil) or any error. RingDecoder
// therefore NEVER returns (0, nil): while waiting for network jitter it waits
// briefly and then emits fade-to-silence frames with frozen timeline anchors,
// only returning io.EOF when closed or when the underlying ring reaches EOF and
// has been drained.
type RingDecoder struct {
	ring        *SharedRing
	delayFrames int64
	onOverflow  func(oldestFrame, newCursor int64)

	mu            sync.Mutex
	ringCursor    int64
	decoderFrames int64
	closed        bool
	overflowCount uint64
	underrun      bool
	lastL, lastR  float32
	anchors       []timelineAnchor
}

// NewRingDecoder creates a streaming decoder reading from ring starting at
// startFrame.
func NewRingDecoder(ring *SharedRing, startFrame, delayFrames int64, onOverflow func(oldestFrame, newCursor int64)) *RingDecoder {
	if startFrame < 0 {
		startFrame = 0
	}
	return &RingDecoder{
		ring:        ring,
		delayFrames: max(int64(0), delayFrames),
		onOverflow:  onOverflow,
		ringCursor:  startFrame,
		anchors: []timelineAnchor{
			{decoderFrame: 0, ringFrame: startFrame, frozen: false},
		},
	}
}

func (d *RingDecoder) SampleRate() int { return PlaybackRate }
func (d *RingDecoder) Channels() int   { return PlaybackChannels }
func (d *RingDecoder) Len() int64      { return -1 }

// SetPosition is unsupported for live ring streams; returns nil for frame 0
// resets triggered by mygo/audio.Stop.
func (d *RingDecoder) SetPosition(frame int64) error {
	if frame == 0 {
		return nil
	}
	return errors.New("liveaudio: seek not supported on live ring decoder")
}

// Close signals Read to stop and return io.EOF.
func (d *RingDecoder) Close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	return nil
}

// JumpToLive repositions the ring read cursor to writtenFrames - delayFrames
// (clamped to oldestFrame) so playback catches up to the target live delay.
// Returns the new ring cursor frame.
func (d *RingDecoder) JumpToLive() int64 {
	snap := d.ring.Snapshot()
	target := max(snap.OldestFrame, snap.WrittenFrames-d.delayFrames)
	d.mu.Lock()
	d.ringCursor = target
	d.underrun = false
	d.appendAnchorLocked(timelineAnchor{
		decoderFrame: d.decoderFrames,
		ringFrame:    target,
		frozen:       false,
	})
	d.mu.Unlock()
	return target
}

// RingCursor returns the current read cursor in the ring buffer (ahead of heard
// audio by mygo's prebuffer + output latency).
func (d *RingDecoder) RingCursor() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ringCursor
}

// OverflowCount returns how many times pause/underrun caused the ring cursor
// to skip forward because unread frames were overwritten.
func (d *RingDecoder) OverflowCount() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.overflowCount
}

// RingFrameForDecoderFrame translates a heard decoder frame (from
// mygo/audio.Player.Position()) into the exact absolute ring frame.
func (d *RingDecoder) RingFrameForDecoderFrame(decoderFrame int64) int64 {
	if decoderFrame < 0 {
		decoderFrame = 0
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.anchors) == 0 {
		return 0
	}
	anchor := d.anchors[0]
	for i := 1; i < len(d.anchors); i++ {
		if d.anchors[i].decoderFrame <= decoderFrame {
			anchor = d.anchors[i]
		} else {
			break
		}
	}
	if anchor.frozen {
		return anchor.ringFrame
	}
	delta := decoderFrame - anchor.decoderFrame
	if delta < 0 {
		delta = 0
	}
	return anchor.ringFrame + delta
}

func (d *RingDecoder) appendAnchorLocked(a timelineAnchor) {
	if n := len(d.anchors); n > 0 {
		last := &d.anchors[n-1]
		if last.decoderFrame == a.decoderFrame {
			*last = a
			return
		}
		// Skip redundant contiguous anchor.
		if !last.frozen && !a.frozen && last.ringFrame+(a.decoderFrame-last.decoderFrame) == a.ringFrame {
			return
		}
		if last.frozen && a.frozen && last.ringFrame == a.ringFrame {
			return
		}
	}
	d.anchors = append(d.anchors, a)
	if len(d.anchors) > maxTimelineAnchors {
		drop := len(d.anchors) - maxTimelineAnchors
		copy(d.anchors, d.anchors[drop:])
		d.anchors = d.anchors[:maxTimelineAnchors]
	}
}

// Read fills buf with interleaved 48 kHz stereo float32 samples.
func (d *RingDecoder) Read(buf []float32) (int, error) {
	maxFrames := len(buf) / PlaybackChannels
	if maxFrames <= 0 {
		return 0, nil
	}
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return 0, io.EOF
		}
		cursor := d.ringCursor
		d.mu.Unlock()

		res := d.ring.ReadFrames(cursor, buf, maxFrames, decoderReadWait)
		switch res.Status {
		case ReadData:
			d.mu.Lock()
			if d.closed {
				d.mu.Unlock()
				return 0, io.EOF
			}
			// If a JumpToLive happened concurrently, ignore the stale read and retry.
			if d.ringCursor != cursor {
				d.mu.Unlock()
				continue
			}
			if d.underrun {
				d.underrun = false
				d.appendAnchorLocked(timelineAnchor{
					decoderFrame: d.decoderFrames,
					ringFrame:    cursor,
					frozen:       false,
				})
				// Gentle fade-in after silence to prevent clicks.
				fadeFrames := min(res.Frames, underrunFadeSamples)
				for i := 0; i < fadeFrames; i++ {
					gain := float32(i+1) / float32(fadeFrames)
					buf[i*2] *= gain
					buf[i*2+1] *= gain
				}
			}
			samples := res.Frames * PlaybackChannels
			if samples >= 2 {
				d.lastL = buf[samples-2]
				d.lastR = buf[samples-1]
			}
			d.ringCursor += int64(res.Frames)
			d.decoderFrames += int64(res.Frames)
			d.mu.Unlock()
			return samples, nil

		case ReadOverflow:
			// Unread frames were overwritten (e.g. paused longer than pause buffer).
			// Jump to target delay behind live edge and notify listeners.
			target := max(res.OldestFrame, res.WrittenFrames-d.delayFrames)
			d.mu.Lock()
			if d.closed {
				d.mu.Unlock()
				return 0, io.EOF
			}
			d.ringCursor = target
			d.overflowCount++
			d.underrun = false
			d.appendAnchorLocked(timelineAnchor{
				decoderFrame: d.decoderFrames,
				ringFrame:    target,
				frozen:       false,
			})
			cb := d.onOverflow
			d.mu.Unlock()
			if cb != nil {
				cb(res.OldestFrame, target)
			}
			continue

		case ReadTimeout:
			// Network stall: never return (0, nil) to mygo/audio.
			// Emit a short slice of faded silence and freeze the ring timeline.
			silenceFrames := min(maxFrames, playbackChunkLen)
			samples := silenceFrames * PlaybackChannels
			d.mu.Lock()
			if d.closed {
				d.mu.Unlock()
				return 0, io.EOF
			}
			if !d.underrun {
				d.underrun = true
				d.appendAnchorLocked(timelineAnchor{
					decoderFrame: d.decoderFrames,
					ringFrame:    d.ringCursor,
					frozen:       true,
				})
				fadeFrames := min(silenceFrames, underrunFadeSamples)
				for i := 0; i < fadeFrames; i++ {
					gain := 1.0 - float32(i+1)/float32(fadeFrames)
					buf[i*2] = d.lastL * gain
					buf[i*2+1] = d.lastR * gain
				}
				clear(buf[fadeFrames*2 : samples])
				d.lastL, d.lastR = 0, 0
			} else {
				clear(buf[:samples])
			}
			d.decoderFrames += int64(silenceFrames)
			d.mu.Unlock()
			return samples, nil

		case ReadEOF, ReadCancelled:
			return 0, io.EOF
		}
	}
}
