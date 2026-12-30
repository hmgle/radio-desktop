package app

import (
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo"
)

type SleepTimer struct {
	Deadline   int64  `json:"deadline"`
	Mode       string `json:"mode,omitempty"`
	Generation uint64 `json:"generation"`
	Expired    bool   `json:"expired"`
}

type SleepTimerConsumeResult struct {
	Timer    SleepTimer `json:"timer"`
	Consumed bool       `json:"consumed"`
}

var (
	EventSleepTimerChanged = mygo.NewEvent[SleepTimer]("sleepTimerChanged")
	errSleepNoPodcast      = errors.New("no active podcast playback")
	errSleepStaleSession   = errors.New("sleep timer session mismatch")
)

func (s *Service) GetSleepTimer() SleepTimer {
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	return s.sleepState
}

func (s *Service) stopSleepTimerLocked() {
	if s.sleepTimer != nil {
		s.sleepTimer.Stop()
		s.sleepTimer = nil
	}
}

func (s *Service) SetSleepTimer(minutes int) (SleepTimer, error) {
	if minutes != 0 && (minutes < 1 || minutes > 1440) {
		return SleepTimer{}, errors.New("radio:invalidSettings")
	}
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	if s.ctx.Err() != nil {
		return SleepTimer{}, context.Canceled
	}
	s.stopSleepTimerLocked()
	s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
	s.sleepEndSessionID, s.consumedSleepEndSessionID = 0, 0
	if minutes > 0 {
		now := time.Now()
		s.sleepState.Mode = "timer"
		s.sleepState.Deadline = now.Add(time.Duration(minutes) * time.Minute).UnixMilli()
		s.scheduleSleepCheck(s.sleepState.Generation, now)
	}
	_ = EventSleepTimerChanged.Broadcast(s.sleepState)
	return s.sleepState, nil
}

func (s *Service) SetSleepTimerEnd() (SleepTimer, error) { return s.setSleepTimerEndChecked(nil) }

func (s *Service) setSleepTimerEndChecked(expectedSessionID *uint64) (SleepTimer, error) {
	// Acquire sleepMu before s.mu to prevent interleaving with StopPlayback/PlayStation.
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
	s.stopSleepTimerLocked()
	s.sleepState = SleepTimer{Mode: "end", Generation: s.sleepState.Generation + 1}
	s.sleepEndSessionID, s.consumedSleepEndSessionID = sessionID, 0
	_ = EventSleepTimerChanged.Broadcast(s.sleepState)
	return s.sleepState, nil
}

func (s *Service) ConsumeSleepTimerEnd(sessionID uint64) (SleepTimerConsumeResult, error) {
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	if s.ctx.Err() != nil {
		return SleepTimerConsumeResult{}, context.Canceled
	}
	if s.sleepState.Mode == "end" && (s.sleepEndSessionID == 0 || s.sleepEndSessionID == sessionID) {
		s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
		s.sleepEndSessionID, s.consumedSleepEndSessionID = 0, 0
		_ = EventSleepTimerChanged.Broadcast(s.sleepState)
		return SleepTimerConsumeResult{Timer: s.sleepState, Consumed: true}, nil
	}
	if sessionID != 0 && s.consumedSleepEndSessionID == sessionID {
		s.consumedSleepEndSessionID = 0
		return SleepTimerConsumeResult{Timer: s.sleepState, Consumed: true}, nil
	}
	return SleepTimerConsumeResult{Timer: s.sleepState}, nil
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
	s.stopSleepTimerLocked()
	s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
	s.sleepEndSessionID, s.consumedSleepEndSessionID = 0, 0
	_ = EventSleepTimerChanged.Broadcast(s.sleepState)
	return s.sleepState, true, nil
}

func (s *Service) clearSleepEnd() { s.clearSleepEndForSession(0) }

func (s *Service) clearSleepEndForSession(keepSessionID uint64) {
	s.sleepMu.Lock()
	if s.sleepState.Mode != "end" || (keepSessionID != 0 && s.sleepEndSessionID == keepSessionID) {
		s.sleepMu.Unlock()
		return
	}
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
	s.sleepTimer = time.AfterFunc(sleepCheckDelay(s.sleepState.Deadline, now), func() {
		s.runJob(func(context.Context) { s.checkSleepTimer(generation, time.Now()) })
	})
}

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
	s.sleepState.Deadline, s.sleepState.Mode, s.sleepState.Expired = 0, "", true
	s.sleepTimer = nil
	state := s.sleepState
	s.sleepMu.Unlock()
	_ = EventSleepTimerChanged.Broadcast(state)
	StopPlayback(s)
}
