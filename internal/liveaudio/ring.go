// Package liveaudio provides single-connection live radio ingest, a bounded
// 48 kHz stereo PCM ring buffer, frame-accurate ICY metadata synchronization,
// anti-aliased 16 kHz mono downsampling for ASR, and delayed native playback.
package liveaudio

import (
	"sync"
	"time"

	"radio-desktop/internal/icy"
)

const (
	// PlaybackRate is the canonical sample rate for delayed live playback.
	PlaybackRate = 48_000
	// PlaybackChannels is stereo interleaved PCM.
	PlaybackChannels = 2
	// ASRRate is the canonical sample rate for sherpa-onnx ASR and Silero VAD.
	ASRRate = 16_000
	// DecimationFactor is the exact integer ratio between PlaybackRate and ASRRate.
	DecimationFactor = PlaybackRate / ASRRate // 3

	DefaultDelaySecs       = 8
	MinDelaySecs           = 4
	MaxDelaySecs           = 20
	DefaultPauseBufferSecs = 60
	MinPauseBufferSecs     = 15
	MaxPauseBufferSecs     = 120

	ringExtraSecs    = 2
	maxMetaHistory   = 256
	playbackChunkLen = 960 // 20 ms at 48 kHz
)

// FramesToMs converts 48 kHz frames into milliseconds.
func FramesToMs(frames int64) int64 {
	if frames <= 0 {
		return 0
	}
	return frames * 1000 / PlaybackRate
}

// SecsToFrames converts whole seconds into 48 kHz frames.
func SecsToFrames(secs int) int64 {
	if secs <= 0 {
		return 0
	}
	return int64(secs) * PlaybackRate
}

// ClampDelaySecs clamps the configured delay to the supported [4, 20]s range.
func ClampDelaySecs(secs int) int {
	if secs < MinDelaySecs {
		return MinDelaySecs
	}
	if secs > MaxDelaySecs {
		return MaxDelaySecs
	}
	return secs
}

// ClampPauseBufferSecs clamps the pause buffer to the supported [15, 120]s range.
func ClampPauseBufferSecs(secs int) int {
	if secs < MinPauseBufferSecs {
		return MinPauseBufferSecs
	}
	if secs > MaxPauseBufferSecs {
		return MaxPauseBufferSecs
	}
	return secs
}

// Tuning defines ring sizing and pacing parameters for a live session.
type Tuning struct {
	DelaySecs       int
	PauseBufferSecs int
	PaceReadrate    bool
}

// DefaultTuning returns the recommended live subtitle buffering tuning.
func DefaultTuning(delaySecs, pauseBufferSecs int) Tuning {
	return Tuning{
		DelaySecs:       ClampDelaySecs(delaySecs),
		PauseBufferSecs: ClampPauseBufferSecs(pauseBufferSecs),
		PaceReadrate:    true,
	}
}

// DelayFrames returns the target playback delay in 48 kHz frames.
func (t Tuning) DelayFrames() int64 {
	return SecsToFrames(ClampDelaySecs(t.DelaySecs))
}

// PauseBufferFrames returns the extra pause buffer capacity in 48 kHz frames.
func (t Tuning) PauseBufferFrames() int64 {
	return SecsToFrames(ClampPauseBufferSecs(t.PauseBufferSecs))
}

// RingCapacityFrames returns the total ring buffer capacity in 48 kHz frames.
func (t Tuning) RingCapacityFrames() int64 {
	capFrames := t.PauseBufferFrames() + t.DelayFrames() + SecsToFrames(ringExtraSecs)
	minCap := int64(playbackChunkLen * 4)
	if capFrames < minCap {
		return minCap
	}
	return capFrames
}

// RingSnapshot is a point-in-time summary of the shared PCM ring buffer.
type RingSnapshot struct {
	WrittenFrames int64
	OldestFrame   int64
	FirstAudioAt  time.Time
	LastAudioAt   time.Time
	EOF           bool
	Cancelled     bool
	Error         string
}

// ReadStatus describes the outcome of reading frames from SharedRing.
type ReadStatus int

const (
	ReadData ReadStatus = iota
	ReadOverflow
	ReadEOF
	ReadCancelled
	ReadTimeout
)

// ReadResult is returned by SharedRing.ReadFrames.
type ReadResult struct {
	Status        ReadStatus
	Frames        int
	OldestFrame   int64
	WrittenFrames int64
}

type metaEntry struct {
	frame int64
	meta  icy.Meta
}

// SharedRing stores interleaved 48 kHz stereo float32 PCM written by a single
// ingest source and read independently by playback and ASR consumers.
// Writers are never backpressured by slow readers.
type SharedRing struct {
	mu                 sync.Mutex
	cond               *sync.Cond
	buf                []float32 // capacityFrames * PlaybackChannels
	capacityFrames     int64
	writtenFrames      int64
	firstAudioAt       time.Time
	lastAudioAt        time.Time
	eof                bool
	cancelled          bool
	errMsg             string
	metas              []metaEntry
	baseMeta           *metaEntry
	probeMetaAmbiguous bool
	waiters            int
	notifyCh           chan struct{}
}

// NewSharedRing allocates a ring holding capacityFrames of 48 kHz stereo float32 PCM.
func NewSharedRing(capacityFrames int64) *SharedRing {
	if capacityFrames < 1 {
		capacityFrames = 1
	}
	r := &SharedRing{
		buf:            make([]float32, capacityFrames*PlaybackChannels),
		capacityFrames: capacityFrames,
		notifyCh:       make(chan struct{}),
	}
	r.cond = sync.NewCond(&r.mu)
	return r
}

func (r *SharedRing) broadcastLocked() {
	r.cond.Broadcast()
	// Allocate a fresh notification channel only when at least one reader is
	// actually waiting, avoiding per-write channel churn on steady-state pushes.
	if r.waiters > 0 {
		close(r.notifyCh)
		r.notifyCh = make(chan struct{})
	}
}

// PushStereoFloat32 appends complete interleaved stereo frames to the ring.
func (r *SharedRing) PushStereoFloat32(samples []float32) {
	frames := int64(len(samples) / PlaybackChannels)
	if frames <= 0 {
		return
	}
	sampleCount := int(frames) * PlaybackChannels
	r.mu.Lock()
	if r.cancelled || r.eof {
		r.mu.Unlock()
		return
	}
	capSamples := len(r.buf)
	if sampleCount >= capSamples {
		tail := samples[sampleCount-capSamples : sampleCount]
		newWritten := r.writtenFrames + frames
		endOff := int(newWritten%r.capacityFrames) * PlaybackChannels
		tailFirst := capSamples - endOff
		copy(r.buf[endOff:], tail[:tailFirst])
		copy(r.buf[:endOff], tail[tailFirst:])
		r.writtenFrames = newWritten
	} else {
		startOff := int(r.writtenFrames%r.capacityFrames) * PlaybackChannels
		first := min(capSamples-startOff, sampleCount)
		copy(r.buf[startOff:startOff+first], samples[:first])
		if rest := sampleCount - first; rest > 0 {
			copy(r.buf[:rest], samples[first:sampleCount])
		}
		r.writtenFrames += frames
	}
	now := time.Now()
	if r.firstAudioAt.IsZero() {
		r.firstAudioAt = now
	}
	r.lastAudioAt = now
	r.broadcastLocked()
	r.mu.Unlock()
}

// PushMeta records ICY metadata at the current write frame.
// Multiple distinct titles arriving before frame 0 (during probing) are treated
// as ambiguous so a later title is never shown prematurely at frame 0.
func (r *SharedRing) PushMeta(meta icy.Meta) {
	r.mu.Lock()
	defer r.mu.Unlock()
	frame := r.writtenFrames
	if frame == 0 {
		if r.probeMetaAmbiguous {
			return
		}
		if n := len(r.metas); n > 0 && r.metas[n-1].frame == 0 {
			if r.metas[n-1].meta.Title != meta.Title {
				r.metas[n-1].meta.Title = ""
				r.probeMetaAmbiguous = true
			}
			return
		}
		r.metas = append(r.metas, metaEntry{frame: 0, meta: meta})
		return
	}
	if n := len(r.metas); n > 0 {
		last := &r.metas[n-1]
		if last.meta == meta {
			return
		}
		if last.frame == frame {
			last.meta = meta
			return
		}
	}
	r.metas = append(r.metas, metaEntry{frame: frame, meta: meta})
	if len(r.metas) > maxMetaHistory {
		evicted := r.metas[0]
		r.baseMeta = &evicted
		copy(r.metas, r.metas[1:])
		r.metas = r.metas[:len(r.metas)-1]
	}
}

// PushTitle is a convenience helper recording a StreamTitle update while
// preserving previously known header fields (name, genre, artwork).
func (r *SharedRing) PushTitle(title string) {
	r.mu.Lock()
	var base icy.Meta
	if n := len(r.metas); n > 0 {
		base = r.metas[n-1].meta
	} else if r.baseMeta != nil {
		base = r.baseMeta.meta
	}
	r.mu.Unlock()
	base.Title = title
	r.PushMeta(base)
}

// MetaAtFrame returns the active ICY metadata at or before the given 48 kHz frame.
func (r *SharedRing) MetaAtFrame(frame int64) (icy.Meta, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var resolved icy.Meta
	var ok bool
	if r.baseMeta != nil && r.baseMeta.frame <= frame {
		resolved = r.baseMeta.meta
		ok = true
	}
	for _, entry := range r.metas {
		if entry.frame <= frame {
			resolved = entry.meta
			ok = true
		} else {
			break
		}
	}
	return resolved, ok
}

// Finish marks EOF (with optional error message) and wakes all waiting readers.
func (r *SharedRing) Finish(errMsg string) {
	r.mu.Lock()
	r.eof = true
	if errMsg != "" && r.errMsg == "" {
		r.errMsg = errMsg
	}
	r.broadcastLocked()
	r.mu.Unlock()
}

// Cancel marks the ring cancelled and wakes all waiting readers immediately.
func (r *SharedRing) Cancel() {
	r.mu.Lock()
	if !r.cancelled {
		r.cancelled = true
		r.broadcastLocked()
	}
	r.mu.Unlock()
}

// CapacityFrames returns the fixed frame capacity of the ring.
func (r *SharedRing) CapacityFrames() int64 {
	return r.capacityFrames
}

// WrittenFrames returns the total number of frames ever written to the ring.
func (r *SharedRing) WrittenFrames() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writtenFrames
}

// OldestFrame returns the earliest frame still retained in the ring.
func (r *SharedRing) OldestFrame() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return max(int64(0), r.writtenFrames-r.capacityFrames)
}

// Snapshot returns a consistent point-in-time snapshot of ring state.
func (r *SharedRing) Snapshot() RingSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return RingSnapshot{
		WrittenFrames: r.writtenFrames,
		OldestFrame:   max(int64(0), r.writtenFrames-r.capacityFrames),
		FirstAudioAt:  r.firstAudioAt,
		LastAudioAt:   r.lastAudioAt,
		EOF:           r.eof,
		Cancelled:     r.cancelled,
		Error:         r.errMsg,
	}
}

// ReadFrames copies up to maxFrames starting at absolute frame cursor into dst
// (interleaved stereo float32). If cursor is caught up to writtenFrames, it
// waits up to wait before returning ReadTimeout.
func (r *SharedRing) ReadFrames(cursor int64, dst []float32, maxFrames int, wait time.Duration) ReadResult {
	limit := min(maxFrames, len(dst)/PlaybackChannels)
	if limit <= 0 {
		return ReadResult{Status: ReadData, Frames: 0}
	}
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	deadline := time.Now().Add(wait)
	for {
		r.mu.Lock()
		if r.cancelled {
			r.mu.Unlock()
			return ReadResult{Status: ReadCancelled}
		}
		oldest := max(int64(0), r.writtenFrames-r.capacityFrames)
		if cursor < oldest {
			written := r.writtenFrames
			r.mu.Unlock()
			return ReadResult{
				Status:        ReadOverflow,
				OldestFrame:   oldest,
				WrittenFrames: written,
			}
		}
		if cursor < r.writtenFrames {
			avail := int(min(r.writtenFrames-cursor, int64(limit)))
			sampleCount := avail * PlaybackChannels
			capSamples := len(r.buf)
			startOff := int(cursor%r.capacityFrames) * PlaybackChannels
			first := min(capSamples-startOff, sampleCount)
			copy(dst[:first], r.buf[startOff:startOff+first])
			if rest := sampleCount - first; rest > 0 {
				copy(dst[first:sampleCount], r.buf[:rest])
			}
			r.mu.Unlock()
			return ReadResult{Status: ReadData, Frames: avail}
		}
		if r.eof {
			r.mu.Unlock()
			return ReadResult{Status: ReadEOF}
		}
		remaining := time.Until(deadline)
		if wait <= 0 || remaining <= 0 {
			r.mu.Unlock()
			return ReadResult{Status: ReadTimeout}
		}
		r.waiters++
		ch := r.notifyCh
		r.mu.Unlock()

		if timer == nil {
			timer = time.NewTimer(remaining)
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(remaining)
		}
		select {
		case <-ch:
		case <-timer.C:
		}
		r.mu.Lock()
		r.waiters--
		r.mu.Unlock()
	}
}
