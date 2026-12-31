package liveaudio

import (
	"sync"
	"time"

	"radio-desktop/internal/icy"
)

const (
	PlaybackRate               = 48_000
	PlaybackChannels           = 2
	ASRRate                    = 16_000
	DecimationFactor           = PlaybackRate / ASRRate
	DefaultDelaySecs           = 8
	MinDelaySecs               = 4
	MaxDelaySecs               = 20
	DefaultTimeshiftDelaySecs  = 2
	MinTimeshiftDelaySecs      = 1
	DefaultTimeshiftBufferSecs = 60
	MinTimeshiftBufferSecs     = 30
	MaxTimeshiftBufferSecs     = 120
	DefaultPauseBufferSecs     = 60
	MinPauseBufferSecs         = 15
	MaxPauseBufferSecs         = 120
	ringExtraSecs              = 2
	maxMetaHistory             = 256
	playbackChunkLen           = 960
)

func FramesToMs(frames int64) int64 { return max(int64(0), frames) * 1000 / PlaybackRate }
func SecsToFrames(secs int) int64   { return int64(max(0, secs)) * PlaybackRate }
func MsToFrames(ms int64) int64     { return ms * PlaybackRate / 1000 }
func ClampDelaySecs(secs int) int   { return min(MaxDelaySecs, max(MinDelaySecs, secs)) }
func ClampPlaybackDelaySecs(secs int) int {
	if secs <= 0 {
		return DefaultDelaySecs
	}
	return min(MaxDelaySecs, max(MinTimeshiftDelaySecs, secs))
}
func ClampPauseBufferSecs(secs int) int {
	return min(MaxPauseBufferSecs, max(MinPauseBufferSecs, secs))
}
func ClampTimeshiftBufferSecs(secs int) int {
	return min(MaxTimeshiftBufferSecs, max(MinTimeshiftBufferSecs, secs))
}

type Tuning struct {
	DelaySecs       int
	PauseBufferSecs int
	PaceReadrate    bool
}

func DefaultTuning(delaySecs, pauseBufferSecs int) Tuning {
	return Tuning{ClampDelaySecs(delaySecs), ClampPauseBufferSecs(pauseBufferSecs), true}
}

func TimeshiftTuning(bufferSecs int) Tuning {
	return Tuning{DefaultTimeshiftDelaySecs, ClampTimeshiftBufferSecs(bufferSecs), true}
}

func (t Tuning) DelayFrames() int64 { return SecsToFrames(ClampPlaybackDelaySecs(t.DelaySecs)) }
func (t Tuning) PauseBufferFrames() int64 {
	return SecsToFrames(ClampPauseBufferSecs(t.PauseBufferSecs))
}
func (t Tuning) RingCapacityFrames() int64 {
	return max(int64(playbackChunkLen*4), t.PauseBufferFrames()+t.DelayFrames()+SecsToFrames(ringExtraSecs))
}

type RingSnapshot struct {
	WrittenFrames  int64
	OldestFrame    int64
	FirstAudioAt   time.Time
	LastAudioAt    time.Time
	EOF, Cancelled bool
	Error          string
}

type ReadStatus int

const (
	ReadData ReadStatus = iota
	ReadOverflow
	ReadEOF
	ReadCancelled
	ReadTimeout
)

type ReadResult struct {
	Status                     ReadStatus
	Frames                     int
	OldestFrame, WrittenFrames int64
}

type metaEntry struct {
	frame int64
	meta  icy.Meta
}

type SharedRing struct {
	mu                        sync.Mutex
	buf                       []float32
	capacityFrames            int64
	writtenFrames             int64
	firstAudioAt, lastAudioAt time.Time
	eof, cancelled            bool
	errMsg                    string
	metas                     []metaEntry
	baseMeta                  *metaEntry
	probeMetaAmbiguous        bool
	waiters                   int
	notifyCh                  chan struct{}
}

func NewSharedRing(capacityFrames int64) *SharedRing {
	capacityFrames = max(int64(1), capacityFrames)
	return &SharedRing{buf: make([]float32, capacityFrames*PlaybackChannels), capacityFrames: capacityFrames, notifyCh: make(chan struct{})}
}

func (r *SharedRing) broadcastLocked() {
	if r.waiters > 0 {
		close(r.notifyCh)
		r.notifyCh = make(chan struct{})
	}
}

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
	if capSamples := len(r.buf); sampleCount > capSamples {
		dropFrames := frames - r.capacityFrames
		samples = samples[int(dropFrames)*PlaybackChannels : sampleCount]
		r.writtenFrames += dropFrames
		frames, sampleCount = r.capacityFrames, capSamples
	}
	startOff := int(r.writtenFrames%r.capacityFrames) * PlaybackChannels
	first := min(len(r.buf)-startOff, sampleCount)
	copy(r.buf[startOff:startOff+first], samples[:first])
	copy(r.buf[:sampleCount-first], samples[first:sampleCount])
	r.writtenFrames += frames
	now := time.Now()
	if r.firstAudioAt.IsZero() {
		r.firstAudioAt = now
	}
	r.lastAudioAt = now
	r.broadcastLocked()
	r.mu.Unlock()
}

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
				r.metas[n-1].meta.Title, r.probeMetaAmbiguous = "", true
			}
			return
		}
		r.metas = append(r.metas, metaEntry{0, meta})
		return
	}
	if n := len(r.metas); n > 0 {
		if last := &r.metas[n-1]; last.meta == meta {
			return
		} else if last.frame == frame {
			last.meta = meta
			return
		}
	}
	r.metas = append(r.metas, metaEntry{frame, meta})
	if len(r.metas) > maxMetaHistory {
		evicted := r.metas[0]
		r.baseMeta = &evicted
		r.metas = r.metas[:copy(r.metas, r.metas[1:])]
	}
}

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

func (r *SharedRing) MetaAtFrame(frame int64) (resolved icy.Meta, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.baseMeta != nil && r.baseMeta.frame <= frame {
		resolved, ok = r.baseMeta.meta, true
	}
	for _, entry := range r.metas {
		if entry.frame > frame {
			break
		}
		resolved, ok = entry.meta, true
	}
	return resolved, ok
}

func (r *SharedRing) Finish(errMsg string) {
	r.mu.Lock()
	r.eof = true
	if errMsg != "" && r.errMsg == "" {
		r.errMsg = errMsg
	}
	r.broadcastLocked()
	r.mu.Unlock()
}

func (r *SharedRing) Cancel() {
	r.mu.Lock()
	if !r.cancelled {
		r.cancelled = true
		r.broadcastLocked()
	}
	r.mu.Unlock()
}

func (r *SharedRing) CapacityFrames() int64 { return r.capacityFrames }
func (r *SharedRing) WrittenFrames() int64  { return r.Snapshot().WrittenFrames }
func (r *SharedRing) OldestFrame() int64    { return r.Snapshot().OldestFrame }

func (r *SharedRing) Snapshot() RingSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return RingSnapshot{
		r.writtenFrames, max(int64(0), r.writtenFrames-r.capacityFrames),
		r.firstAudioAt, r.lastAudioAt, r.eof, r.cancelled, r.errMsg,
	}
}

// CopyRange snapshots frames in [startFrame, endFrame) clamped to the current ring window.
// Returns the actual copied [actualStart, actualEnd) frame bounds and stereo float32 samples.
func (r *SharedRing) CopyRange(startFrame, endFrame int64) (actualStart, actualEnd int64, samples []float32) {
	r.mu.Lock()
	defer r.mu.Unlock()
	oldest := max(int64(0), r.writtenFrames-r.capacityFrames)
	actualStart = max(oldest, startFrame)
	actualEnd = min(r.writtenFrames, endFrame)
	if actualEnd <= actualStart {
		return actualStart, actualStart, nil
	}
	frames := int(actualEnd - actualStart)
	sc := frames * PlaybackChannels
	out := make([]float32, sc)
	startOff := int(actualStart%r.capacityFrames) * PlaybackChannels
	first := min(len(r.buf)-startOff, sc)
	copy(out[:first], r.buf[startOff:startOff+first])
	copy(out[first:sc], r.buf[:sc-first])
	return actualStart, actualEnd, out
}

func (r *SharedRing) ReadFrames(cursor int64, dst []float32, maxFrames int, wait time.Duration) ReadResult {
	limit := min(maxFrames, len(dst)/PlaybackChannels)
	if limit <= 0 {
		return ReadResult{Status: ReadData}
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
			w := r.writtenFrames
			r.mu.Unlock()
			return ReadResult{Status: ReadOverflow, OldestFrame: oldest, WrittenFrames: w}
		}
		if cursor < r.writtenFrames {
			avail := int(min(r.writtenFrames-cursor, int64(limit)))
			sc := avail * PlaybackChannels
			startOff := int(cursor%r.capacityFrames) * PlaybackChannels
			first := min(len(r.buf)-startOff, sc)
			copy(dst[:first], r.buf[startOff:startOff+first])
			copy(dst[first:sc], r.buf[:sc-first])
			r.mu.Unlock()
			return ReadResult{Status: ReadData, Frames: avail}
		}
		remaining := time.Until(deadline)
		if r.eof || wait <= 0 || remaining <= 0 {
			st := ReadTimeout
			if r.eof {
				st = ReadEOF
			}
			r.mu.Unlock()
			return ReadResult{Status: st}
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
