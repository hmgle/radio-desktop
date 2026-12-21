package app

import (
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo"
)

// SleepTimer describes a timer for this process only. Generation orders
// replies and events, including callbacks already queued before cancellation.
type SleepTimer struct {
	Deadline   int64  `json:"deadline"` // Unix milliseconds; zero means disabled or mode=="end"
	Mode       string `json:"mode,omitempty"`
	Generation uint64 `json:"generation"`
	Expired    bool   `json:"expired"`
}

// SleepTimerConsumeResult reports whether an end-of-episode sleep timer was
// consumed for the finished podcast session.
type SleepTimerConsumeResult struct {
	Timer    SleepTimer `json:"timer"`
	Consumed bool       `json:"consumed"`
}

var EventSleepTimerChanged = mygo.NewEvent[SleepTimer]("sleepTimerChanged")

// GetSleepTimer returns the active timer or its most recent expiration.
func (s *Service) GetSleepTimer() SleepTimer {
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	return s.sleepState
}

// SetSleepTimer replaces the countdown (1..1440 minutes). Zero cancels it.
func (s *Service) SetSleepTimer(minutes int) (SleepTimer, error) {
	if minutes != 0 && (minutes < 1 || minutes > 1440) {
		return SleepTimer{}, errors.New("radio:invalidSettings")
	}
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	if s.ctx.Err() != nil {
		return SleepTimer{}, context.Canceled
	}
	if s.sleepTimer != nil {
		s.sleepTimer.Stop()
		s.sleepTimer = nil
	}
	s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
	s.sleepEndSessionID = 0
	s.consumedSleepEndSessionID = 0
	if minutes > 0 {
		now := time.Now()
		s.sleepState.Mode = "timer"
		s.sleepState.Deadline = now.Add(time.Duration(minutes) * time.Minute).UnixMilli()
		s.scheduleSleepCheck(s.sleepState.Generation, now)
	}
	_ = EventSleepTimerChanged.Broadcast(s.sleepState)
	return s.sleepState, nil
}

// SetSleepTimerEnd arms the sleep timer to stop playback at the end of the
// current podcast episode (blocking queue auto-next). Requires an active
// podcast session so armed/ready states are never silently cleared on start.
func (s *Service) SetSleepTimerEnd() (SleepTimer, error) {
	return s.setSleepTimerEndChecked(nil)
}

func (s *Service) setSleepTimerEndChecked(expectedSessionID *uint64) (SleepTimer, error) {
	// Acquire sleepMu before checking s.mu so a concurrent StopPlayback/PlayStation
	// (which clears currentEpisodeID under s.mu, then calls clearSleepEnd under sleepMu)
	// can never interleave and leave Mode=="end" armed after playback stops.
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	if s.ctx.Err() != nil {
		return SleepTimer{}, context.Canceled
	}
	s.mu.Lock()
	activePodcast := s.currentEpisodeID != "" || s.transientEpisode != nil
	sessionID := s.sessionID
	s.mu.Unlock()
	if expectedSessionID != nil && sessionID != *expectedSessionID {
		return s.sleepState, errSleepStaleSession
	}
	if !activePodcast {
		return s.sleepState, errSleepNoPodcast
	}
	if s.sleepTimer != nil {
		s.sleepTimer.Stop()
		s.sleepTimer = nil
	}
	s.sleepState = SleepTimer{
		Mode:       "end",
		Generation: s.sleepState.Generation + 1,
	}
	s.sleepEndSessionID = sessionID
	s.consumedSleepEndSessionID = 0
	_ = EventSleepTimerChanged.Broadcast(s.sleepState)
	return s.sleepState, nil
}

// ConsumeSleepTimerEnd authoritatively consumes an end-of-episode sleep timer
// for sessionID (including one just cleared by the session's idle report),
// without affecting newer countdowns or timers belonging to other sessions.
func (s *Service) ConsumeSleepTimerEnd(sessionID uint64) (SleepTimerConsumeResult, error) {
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	if s.ctx.Err() != nil {
		return SleepTimerConsumeResult{}, context.Canceled
	}
	if s.sleepState.Mode == "end" && (s.sleepEndSessionID == 0 || s.sleepEndSessionID == sessionID) {
		s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
		s.sleepEndSessionID = 0
		s.consumedSleepEndSessionID = 0
		_ = EventSleepTimerChanged.Broadcast(s.sleepState)
		return SleepTimerConsumeResult{Timer: s.sleepState, Consumed: true}, nil
	}
	if sessionID != 0 && s.consumedSleepEndSessionID == sessionID {
		s.consumedSleepEndSessionID = 0
		return SleepTimerConsumeResult{Timer: s.sleepState, Consumed: true}, nil
	}
	return SleepTimerConsumeResult{Timer: s.sleepState, Consumed: false}, nil
}

func (s *Service) cancelSleepTimer(expectedGeneration *uint64) (SleepTimer, bool, error) {
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	if s.ctx.Err() != nil {
		return SleepTimer{}, false, context.Canceled
	}
	if expectedGeneration != nil && s.sleepState.Generation != *expectedGeneration {
		return s.sleepState, false, errSleepStaleSession
	}
	if s.sleepState.Mode == "" && s.sleepState.Deadline == 0 {
		s.consumedSleepEndSessionID = 0
		return s.sleepState, false, nil
	}
	if s.sleepTimer != nil {
		s.sleepTimer.Stop()
		s.sleepTimer = nil
	}
	s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
	s.sleepEndSessionID = 0
	s.consumedSleepEndSessionID = 0
	_ = EventSleepTimerChanged.Broadcast(s.sleepState)
	return s.sleepState, true, nil
}

var (
	errSleepNoPodcast    = errors.New("no active podcast playback")
	errSleepStaleSession = errors.New("sleep timer session mismatch")
)

func (s *Service) clearSleepEnd() {
	s.clearSleepEndForSession(0)
}

func (s *Service) clearSleepEndForSession(keepSessionID uint64) {
	s.sleepMu.Lock()
	if s.sleepState.Mode != "end" {
		s.sleepMu.Unlock()
		return
	}
	if keepSessionID != 0 && s.sleepEndSessionID == keepSessionID {
		s.sleepMu.Unlock()
		return
	}
	// Under sleepMu -> s.mu, never clear an end timer still owned by the live
	// active podcast session (guards against late cleanup from an older session).
	s.mu.Lock()
	liveActivePodcast := s.currentEpisodeID != "" || s.transientEpisode != nil
	liveSessionID := s.sessionID
	s.mu.Unlock()
	if liveActivePodcast && s.sleepEndSessionID != 0 && s.sleepEndSessionID == liveSessionID {
		s.sleepMu.Unlock()
		return
	}
	clearedSession := s.sleepEndSessionID
	s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
	s.sleepEndSessionID = 0
	if !liveActivePodcast && clearedSession != 0 {
		s.consumedSleepEndSessionID = clearedSession
	} else {
		s.consumedSleepEndSessionID = 0
	}
	state := s.sleepState
	s.sleepMu.Unlock()
	_ = EventSleepTimerChanged.Broadcast(state)
}

func sleepCheckDelay(deadline int64, now time.Time) time.Duration {
	return min(30*time.Second, max(0, time.UnixMilli(deadline).Sub(now)))
}

func (s *Service) scheduleSleepCheck(generation uint64, now time.Time) {
	delay := sleepCheckDelay(s.sleepState.Deadline, now)
	s.sleepTimer = time.AfterFunc(delay, func() {
		s.runJob(func(ctx context.Context) { s.checkSleepTimer(generation, time.Now()) })
	})
}

// Recheck wall time at most every 30 seconds to limit wakeups. The final
// check uses the remaining time so normal expiry is not rounded up. After
// suspend, systems whose monotonic clock paused may take up to 30 seconds
// to notice an elapsed deadline.
func (s *Service) checkSleepTimer(generation uint64, now time.Time) {
	s.sleepMu.Lock()
	if s.ctx.Err() != nil || generation != s.sleepState.Generation || s.sleepState.Deadline == 0 {
		s.sleepMu.Unlock()
		return
	}
	if now.UnixMilli() < s.sleepState.Deadline {
		s.scheduleSleepCheck(generation, now)
		s.sleepMu.Unlock()
		return
	}
	s.sleepState.Deadline = 0
	s.sleepState.Mode = ""
	s.sleepState.Expired = true
	s.sleepTimer = nil
	state := s.sleepState
	s.sleepMu.Unlock()
	_ = EventSleepTimerChanged.Broadcast(state)
	// Enforce backend stop immediately rather than waiting for frontend round-trip.
	StopPlayback(s)
	return
}
