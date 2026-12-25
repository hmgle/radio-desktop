package liveaudio

import (
	"errors"
	"sync"
	"time"

	"github.com/egoist/mygo/audio"
)

// PlaybackBackend abstracts mygo/audio.Player so delayed live playback logic
// can be thoroughly tested without requiring an OS audio device.
type PlaybackBackend interface {
	Play()
	Pause()
	Playing() bool
	Position() time.Duration
	SetVolume(float64)
	Close()
}

type mygoAudioBackend struct {
	p *audio.Player
}

var setPlaybackLatencyOnce sync.Once

// NewMyGoBackend wraps a RingDecoder in a mygo/audio.Player configured with
// LatencyPlayback (250 ms) for glitch-resistant long-running radio playback.
func NewMyGoBackend(dec audio.Decoder) PlaybackBackend {
	setPlaybackLatencyOnce.Do(func() {
		audio.SetLatency(audio.LatencyPlayback)
	})
	return &mygoAudioBackend{p: audio.NewPlayer(dec)}
}

func (b *mygoAudioBackend) Play()                   { b.p.Play() }
func (b *mygoAudioBackend) Pause()                  { b.p.Pause() }
func (b *mygoAudioBackend) Playing() bool           { return b.p.Playing() }
func (b *mygoAudioBackend) Position() time.Duration { return b.p.Position() }
func (b *mygoAudioBackend) SetVolume(v float64)     { b.p.SetVolume(v) }
func (b *mygoAudioBackend) Close()                  { b.p.Close() }

// PlayerState summarizes delayed live playback status.
type PlayerState struct {
	Buffering     bool
	Playing       bool
	Paused        bool
	Closed        bool
	BufferedMs    int64
	TargetDelayMs int64
	PlaybackFrame int64
	PlaybackMs    int64
	WrittenFrame  int64
	LagMs         int64
	OverflowCount uint64
}

// DelayedPlayer coordinates initial delay prebuffering, native playback,
// pause/resume timeshifting, live-edge catch-up, and frame-accurate clocks.
type DelayedPlayer struct {
	ring       *SharedRing
	tuning     Tuning
	newBackend func(audio.Decoder) PlaybackBackend
	onOverflow func(oldestFrame, newCursor int64)

	mu            sync.Mutex
	decoder       *RingDecoder
	backend       PlaybackBackend
	started       bool // true once initial delay buffer filled and backend started
	paused        bool
	closed        bool
	volume        float64 // [0, 1]
	muted         bool
	originFrame   int64
	lastRingFrame int64
}

// NewDelayedPlayer creates a DelayedPlayer backed by ring. Call Poll()
// periodically (or StartWhenReady) until initial buffering finishes.
func NewDelayedPlayer(ring *SharedRing, tuning Tuning, opts ...PlayerOption) *DelayedPlayer {
	p := &DelayedPlayer{
		ring:       ring,
		tuning:     tuning,
		newBackend: NewMyGoBackend,
		volume:     0.8,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

// PlayerOption customizes DelayedPlayer creation.
type PlayerOption func(*DelayedPlayer)

// WithBackendFactory overrides the audio output backend (e.g. for unit tests).
func WithBackendFactory(fn func(audio.Decoder) PlaybackBackend) PlayerOption {
	return func(p *DelayedPlayer) {
		if fn != nil {
			p.newBackend = fn
		}
	}
}

// WithOverflowCallback registers a notification invoked when pause/underrun
// exceeds ring capacity and playback jumps forward to the live delay window.
func WithOverflowCallback(fn func(oldestFrame, newCursor int64)) PlayerOption {
	return func(p *DelayedPlayer) {
		p.onOverflow = fn
	}
}

// WithInitialVolume sets the initial linear volume [0, 1] and mute state.
func WithInitialVolume(vol float64, muted bool) PlayerOption {
	return func(p *DelayedPlayer) {
		p.volume = clampUnit(vol)
		p.muted = muted
	}
}

// WithInitialPaused starts the player in the paused state so reconnects or
// candidate failovers never auto-unpause audio while the user is paused.
func WithInitialPaused(paused bool) PlayerOption {
	return func(p *DelayedPlayer) {
		p.paused = paused
	}
}

func clampUnit(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// SetVolume updates playback gain [0, 1] and mute state.
func (p *DelayedPlayer) SetVolume(vol float64, muted bool) {
	p.mu.Lock()
	p.volume = clampUnit(vol)
	p.muted = muted
	b := p.backend
	eff := p.effectiveVolumeLocked()
	p.mu.Unlock()
	if b != nil {
		b.SetVolume(eff)
	}
}

func (p *DelayedPlayer) effectiveVolumeLocked() float64 {
	if p.muted {
		return 0
	}
	return p.volume
}

// Poll advances buffering state and starts playback as soon as the ring holds
// the configured delayFrames (or reaches EOF with audio available).
// Returns the current PlayerState snapshot.
func (p *DelayedPlayer) Poll() PlayerState {
	snap := p.ring.Snapshot()
	targetDelayFrames := p.tuning.DelayFrames()

	p.mu.Lock()
	if p.closed {
		st := p.stateLocked(snap)
		p.mu.Unlock()
		return st
	}
	if !p.started && !p.paused {
		ready := snap.WrittenFrames >= targetDelayFrames || (snap.EOF && snap.WrittenFrames > 0)
		if ready {
			startFrame := max(snap.OldestFrame, snap.WrittenFrames-targetDelayFrames)
			if snap.WrittenFrames < targetDelayFrames {
				startFrame = snap.OldestFrame
			}
			dec := NewRingDecoder(p.ring, startFrame, targetDelayFrames, p.onOverflow)
			backend := p.newBackend(dec)
			backend.SetVolume(p.effectiveVolumeLocked())
			backend.Play()
			p.decoder = dec
			p.backend = backend
			p.originFrame = startFrame
			p.lastRingFrame = startFrame
			p.started = true
		}
	}
	st := p.stateLocked(snap)
	p.mu.Unlock()
	return st
}

// Pause pauses playback while keeping the ingest ring accumulating up to the
// pause buffer window.
func (p *DelayedPlayer) Pause() {
	p.mu.Lock()
	if p.closed || p.paused {
		p.mu.Unlock()
		return
	}
	p.paused = true
	b := p.backend
	p.mu.Unlock()
	if b != nil {
		b.Pause()
	}
}

// Resume resumes paused playback from its buffered position (or jumps forward
// cleanly if the ring overflowed while paused).
func (p *DelayedPlayer) Resume() {
	p.mu.Lock()
	if p.closed || !p.paused {
		p.mu.Unlock()
		return
	}
	p.paused = false
	b := p.backend
	p.mu.Unlock()
	if b != nil {
		b.Play()
	}
}

// JumpToLive catches playback up to targetDelaySecs behind the live edge by
// rebuilding the audio backend and decoder at the target ring frame so mygo's
// ~1s internal prebuffer of stale audio is discarded immediately and the
// subtitle clock matches what is actually heard.
func (p *DelayedPlayer) JumpToLive() error {
	snap := p.ring.Snapshot()
	targetDelayFrames := p.tuning.DelayFrames()
	target := max(snap.OldestFrame, snap.WrittenFrames-targetDelayFrames)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return errors.New("liveaudio: player closed")
	}
	oldDec := p.decoder
	oldBackend := p.backend
	if !p.started {
		p.paused = false
		p.mu.Unlock()
		return nil
	}
	newDec := NewRingDecoder(p.ring, target, targetDelayFrames, p.onOverflow)
	newBackend := p.newBackend(newDec)
	newBackend.SetVolume(p.effectiveVolumeLocked())
	newBackend.Play()
	p.decoder = newDec
	p.backend = newBackend
	p.paused = false
	p.originFrame = target
	p.lastRingFrame = target
	p.mu.Unlock()

	if oldDec != nil {
		_ = oldDec.Close()
	}
	if oldBackend != nil {
		oldBackend.Close()
	}
	return nil
}

// Close stops audio output and closes the underlying decoder.
func (p *DelayedPlayer) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	dec := p.decoder
	b := p.backend
	p.decoder = nil
	p.backend = nil
	p.mu.Unlock()

	if dec != nil {
		_ = dec.Close()
	}
	if b != nil {
		b.Close()
	}
}

func (p *DelayedPlayer) stateLocked(snap RingSnapshot) PlayerState {
	targetFrames := p.tuning.DelayFrames()
	targetMs := FramesToMs(targetFrames)
	st := PlayerState{
		Buffering:     !p.started && !p.closed && !p.paused,
		Playing:       p.started && !p.paused && !p.closed,
		Paused:        p.paused && !p.closed,
		Closed:        p.closed,
		TargetDelayMs: targetMs,
		WrittenFrame:  snap.WrittenFrames,
	}
	if !p.started {
		st.BufferedMs = min(targetMs, FramesToMs(snap.WrittenFrames))
		st.PlaybackFrame = 0
		st.PlaybackMs = 0
		st.LagMs = FramesToMs(snap.WrittenFrames)
		return st
	}
	st.BufferedMs = targetMs
	if p.decoder != nil && p.backend != nil {
		pos := p.backend.Position()
		decFrame := int64(pos.Seconds() * float64(PlaybackRate))
		ringFrame := p.decoder.RingFrameForDecoderFrame(decFrame)
		if ringFrame > snap.WrittenFrames {
			ringFrame = snap.WrittenFrames
		}
		if ringFrame > p.lastRingFrame {
			p.lastRingFrame = ringFrame
		}
		st.OverflowCount = p.decoder.OverflowCount()
	}
	st.PlaybackFrame = p.lastRingFrame
	st.PlaybackMs = FramesToMs(p.lastRingFrame)
	if snap.WrittenFrames > p.lastRingFrame {
		st.LagMs = FramesToMs(snap.WrittenFrames - p.lastRingFrame)
	}
	return st
}
