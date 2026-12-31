package liveaudio

import (
	"errors"
	"sync"
	"time"

	"github.com/egoist/mygo/audio"
)

type PlaybackBackend interface {
	Play()
	Pause()
	Playing() bool
	Position() time.Duration
	SetVolume(float64)
	Close()
}

type mygoAudioBackend struct{ p *audio.Player }

var setPlaybackLatencyOnce sync.Once

func NewMyGoBackend(dec audio.Decoder) PlaybackBackend {
	setPlaybackLatencyOnce.Do(func() { audio.SetLatency(audio.LatencyPlayback) })
	return &mygoAudioBackend{audio.NewPlayer(dec)}
}

func (b *mygoAudioBackend) Play()                   { b.p.Play() }
func (b *mygoAudioBackend) Pause()                  { b.p.Pause() }
func (b *mygoAudioBackend) Playing() bool           { return b.p.Playing() }
func (b *mygoAudioBackend) Position() time.Duration { return b.p.Position() }
func (b *mygoAudioBackend) SetVolume(v float64)     { b.p.SetVolume(v) }
func (b *mygoAudioBackend) Close()                  { b.p.Close() }

type PlayerState struct {
	Buffering, Playing, Paused, Closed bool
	BufferedMs, TargetDelayMs          int64
	OldestFrame, OldestMs              int64
	PlaybackFrame, PlaybackMs          int64
	WrittenFrame, WrittenMs, LagMs     int64
	OverflowCount                      uint64
}

type DelayedPlayer struct {
	ring                 *SharedRing
	tuning               Tuning
	newBackend           func(audio.Decoder) PlaybackBackend
	onOverflow           func(oldestFrame, newCursor int64)
	overflowToOldest     bool
	overflowOldestMargin int64

	mu                         sync.Mutex
	decoder                    *RingDecoder
	backend                    PlaybackBackend
	started, paused, closed    bool
	holdOutput                 bool
	volume                     float64
	muted                      bool
	originFrame, lastRingFrame int64
	totalOverflowCount         uint64
}

type PlayerOption func(*DelayedPlayer)

func NewDelayedPlayer(ring *SharedRing, tuning Tuning, opts ...PlayerOption) *DelayedPlayer {
	p := &DelayedPlayer{ring: ring, tuning: tuning, newBackend: NewMyGoBackend, volume: 0.8}
	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}
	return p
}

func WithBackendFactory(fn func(audio.Decoder) PlaybackBackend) PlayerOption {
	return func(p *DelayedPlayer) {
		if fn != nil {
			p.newBackend = fn
		}
	}
}
func WithOverflowCallback(fn func(oldestFrame, newCursor int64)) PlayerOption {
	return func(p *DelayedPlayer) { p.onOverflow = fn }
}
func WithInitialVolume(vol float64, muted bool) PlayerOption {
	return func(p *DelayedPlayer) { p.volume, p.muted = min(1.0, max(0.0, vol)), muted }
}
func WithInitialPaused(paused bool) PlayerOption {
	return func(p *DelayedPlayer) { p.paused = paused }
}
func WithOverflowToOldest(marginFrames int64) PlayerOption {
	return func(p *DelayedPlayer) {
		p.overflowToOldest = true
		p.overflowOldestMargin = max(int64(0), marginFrames)
	}
}
func WithHoldOutput(hold bool) PlayerOption {
	return func(p *DelayedPlayer) { p.holdOutput = hold }
}

func (p *DelayedPlayer) effectiveVolumeLocked() float64 {
	if p.muted {
		return 0
	}
	return p.volume
}

func (p *DelayedPlayer) startBackendLocked(startFrame, delayFrames int64, playNow, fadeIn bool) {
	opts := RingDecoderOptions{
		OverflowToOldest:     p.overflowToOldest,
		OverflowOldestMargin: p.overflowOldestMargin,
	}
	if fadeIn {
		opts.FadeInFrames = seekFadeSamples
	}
	dec := NewRingDecoderWithOptions(p.ring, startFrame, delayFrames, p.onOverflow, opts)
	b := p.newBackend(dec)
	b.SetVolume(p.effectiveVolumeLocked())
	if playNow {
		b.Play()
	}
	p.decoder, p.backend, p.originFrame, p.lastRingFrame, p.started = dec, b, startFrame, startFrame, true
}

func closeBackend(dec *RingDecoder, b PlaybackBackend) {
	if b != nil {
		b.SetVolume(0)
		b.Pause()
	}
	if dec != nil {
		_ = dec.Close()
	}
	if b != nil {
		b.Close()
	}
}

// ReleaseHold lifts initial output holding (used by two-phase live takeover)
// and applies the caller's desired paused state.
func (p *DelayedPlayer) ReleaseHold(paused bool) PlayerState {
	snap := p.ring.Snapshot()
	p.mu.Lock()
	if p.closed {
		st := p.stateLocked(snap)
		p.mu.Unlock()
		return st
	}
	p.holdOutput = false
	p.paused = paused
	targetDelayFrames := p.tuning.DelayFrames()
	if !p.started && snap.WrittenFrames > 0 && (!paused || snap.WrittenFrames >= targetDelayFrames || snap.EOF) {
		startFrame := max(snap.OldestFrame, snap.WrittenFrames-targetDelayFrames)
		p.startBackendLocked(startFrame, targetDelayFrames, !paused, false)
	}
	st := p.stateLocked(snap)
	p.mu.Unlock()
	return st
}

// SetTargetDelaySecs updates playback delay and overflow behavior on an active player.
// When adjustIfTooClose is true and the player is actively playing closer to live head than
// the new target delay, it seeks back to establish the requested headroom (or re-enters
// buffering when total captured audio is still shorter than the new delay), while preserving
// paused or already-rewound positions. Returns the resulting target/current playback frame.
func (p *DelayedPlayer) SetTargetDelaySecs(secs int, overflowToOldest bool, overflowMarginFrames int64, adjustIfTooClose bool) int64 {
	snap := p.ring.Snapshot()
	var oldDec *RingDecoder
	var oldBackend PlaybackBackend
	var effectiveFrame int64

	p.mu.Lock()
	p.tuning.DelaySecs = ClampPlaybackDelaySecs(secs)
	p.overflowToOldest = overflowToOldest
	p.overflowOldestMargin = max(int64(0), overflowMarginFrames)
	newDelayFrames := p.tuning.DelayFrames()
	if p.decoder != nil {
		p.decoder.UpdateDelayConfig(newDelayFrames, p.overflowToOldest, p.overflowOldestMargin)
	}
	cur := p.stateLocked(snap)
	effectiveFrame = cur.PlaybackFrame
	if adjustIfTooClose && !p.closed && p.started && !p.paused && !p.holdOutput && snap.WrittenFrames > 0 {
		if snap.WrittenFrames-cur.PlaybackFrame < newDelayFrames-PlaybackRate/2 {
			if snap.WrittenFrames < newDelayFrames && !snap.EOF {
				// Not enough history buffered yet for the new delay: re-enter buffering until headroom builds.
				oldDec, oldBackend = p.decoder, p.backend
				if oldBackend != nil {
					oldBackend.SetVolume(0)
					oldBackend.Pause()
				}
				p.decoder, p.backend, p.started = nil, nil, false
				p.originFrame, p.lastRingFrame = snap.OldestFrame, snap.OldestFrame
				effectiveFrame = snap.OldestFrame
			} else {
				target := max(snap.OldestFrame, snap.WrittenFrames-newDelayFrames)
				oldDec, oldBackend, _, _ = p.seekLocked(snap, target, false)
				effectiveFrame = target
			}
		}
	}
	p.mu.Unlock()
	closeBackend(oldDec, oldBackend)
	return effectiveFrame
}

func (p *DelayedPlayer) SetVolume(vol float64, muted bool) {
	p.mu.Lock()
	p.volume, p.muted = min(1.0, max(0.0, vol)), muted
	b, eff := p.backend, p.effectiveVolumeLocked()
	p.mu.Unlock()
	if b != nil {
		b.SetVolume(eff)
	}
}

func (p *DelayedPlayer) Poll() PlayerState {
	snap := p.ring.Snapshot()
	p.mu.Lock()
	targetDelayFrames := p.tuning.DelayFrames()
	if !p.closed && !p.started && !p.paused && !p.holdOutput &&
		(snap.WrittenFrames >= targetDelayFrames || (snap.EOF && snap.WrittenFrames > 0)) {
		startFrame := snap.OldestFrame
		if snap.WrittenFrames >= targetDelayFrames {
			startFrame = max(snap.OldestFrame, snap.WrittenFrames-targetDelayFrames)
		}
		p.startBackendLocked(startFrame, targetDelayFrames, true, false)
	}
	st := p.stateLocked(snap)
	p.mu.Unlock()
	return st
}

func (p *DelayedPlayer) setPaused(pause bool) {
	p.mu.Lock()
	if p.closed || p.paused == pause {
		p.mu.Unlock()
		return
	}
	p.paused = pause
	b := p.backend
	p.mu.Unlock()
	if b != nil {
		if pause {
			b.Pause()
		} else {
			b.Play()
		}
	}
}

func (p *DelayedPlayer) Pause()  { p.setPaused(true) }
func (p *DelayedPlayer) Resume() { p.setPaused(false) }

func (p *DelayedPlayer) seekLocked(snap RingSnapshot, targetFrame int64, resumeIfPaused bool) (oldDec *RingDecoder, oldBackend PlaybackBackend, st PlayerState, err error) {
	if p.closed {
		return nil, nil, PlayerState{Closed: true}, errors.New("liveaudio: player closed")
	}
	targetDelayFrames := p.tuning.DelayFrames()
	liveTarget := max(snap.OldestFrame, snap.WrittenFrames-targetDelayFrames)
	target := min(liveTarget, max(snap.OldestFrame, targetFrame))
	if resumeIfPaused {
		p.paused = false
	}
	oldDec, oldBackend = p.decoder, p.backend
	if oldDec != nil {
		p.totalOverflowCount += oldDec.OverflowCount()
	}
	if p.started || snap.WrittenFrames > 0 {
		if oldBackend != nil {
			oldBackend.SetVolume(0)
			oldBackend.Pause()
		}
		p.startBackendLocked(target, targetDelayFrames, !p.paused, true)
	}
	st = p.stateLocked(snap)
	return oldDec, oldBackend, st, nil
}

func (p *DelayedPlayer) SeekToFrame(targetFrame int64) (PlayerState, error) {
	snap := p.ring.Snapshot()
	p.mu.Lock()
	oldDec, oldBackend, st, err := p.seekLocked(snap, targetFrame, false)
	p.mu.Unlock()
	closeBackend(oldDec, oldBackend)
	return st, err
}

func (p *DelayedPlayer) SeekByMs(deltaMs int64) (PlayerState, error) {
	snap := p.ring.Snapshot()
	p.mu.Lock()
	cur := p.stateLocked(snap)
	baseFrame := cur.PlaybackFrame
	if !p.started {
		baseFrame = max(snap.OldestFrame, snap.WrittenFrames-p.tuning.DelayFrames())
	}
	targetFrame := baseFrame + MsToFrames(deltaMs)
	oldDec, oldBackend, st, err := p.seekLocked(snap, targetFrame, false)
	p.mu.Unlock()
	closeBackend(oldDec, oldBackend)
	return st, err
}

func (p *DelayedPlayer) JumpToLive() error {
	snap := p.ring.Snapshot()
	p.mu.Lock()
	targetDelayFrames := p.tuning.DelayFrames()
	target := max(snap.OldestFrame, snap.WrittenFrames-targetDelayFrames)
	if p.closed {
		p.mu.Unlock()
		return errors.New("liveaudio: player closed")
	}
	if !p.started {
		p.paused = false
		p.mu.Unlock()
		return nil
	}
	oldDec, oldBackend, _, err := p.seekLocked(snap, target, true)
	p.mu.Unlock()
	closeBackend(oldDec, oldBackend)
	return err
}

func (p *DelayedPlayer) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	dec, b := p.decoder, p.backend
	p.decoder, p.backend = nil, nil
	p.mu.Unlock()
	closeBackend(dec, b)
}

func (p *DelayedPlayer) stateLocked(snap RingSnapshot) PlayerState {
	targetMs := FramesToMs(p.tuning.DelayFrames())
	st := PlayerState{
		Buffering: !p.started && !p.closed && !p.paused, Playing: p.started && !p.paused && !p.closed,
		Paused: p.paused && !p.closed, Closed: p.closed, TargetDelayMs: targetMs,
		OldestFrame: snap.OldestFrame, OldestMs: FramesToMs(snap.OldestFrame),
		WrittenFrame: snap.WrittenFrames, WrittenMs: FramesToMs(snap.WrittenFrames),
	}
	if !p.started {
		st.BufferedMs, st.LagMs = min(targetMs, FramesToMs(snap.WrittenFrames)), FramesToMs(snap.WrittenFrames)
		return st
	}
	st.BufferedMs = targetMs
	if p.decoder != nil && p.backend != nil {
		decFrame := int64(p.backend.Position().Seconds() * float64(PlaybackRate))
		p.lastRingFrame = max(p.lastRingFrame, min(snap.WrittenFrames, p.decoder.RingFrameForDecoderFrame(decFrame)))
		st.OverflowCount = p.totalOverflowCount + p.decoder.OverflowCount()
	} else {
		st.OverflowCount = p.totalOverflowCount
	}
	st.PlaybackFrame, st.PlaybackMs = p.lastRingFrame, FramesToMs(p.lastRingFrame)
	st.LagMs = FramesToMs(snap.WrittenFrames - p.lastRingFrame)
	return st
}
