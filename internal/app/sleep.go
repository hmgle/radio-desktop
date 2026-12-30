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
func (s *Service) resetSleepLocked(mode string, deadline int64, endSession uint64) {
	s.stopSleepTimerLocked()
	s.sleepState = SleepTimer{Deadline: deadline, Mode: mode, Generation: s.sleepState.Generation + 1}
	s.sleepEndSessionID, s.consumedSleepEndSessionID = endSession, 0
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
	if minutes > 0 {
		now := time.Now()
		s.resetSleepLocked("timer", now.Add(time.Duration(minutes)*time.Minute).UnixMilli(), 0)
		s.scheduleSleepCheck(s.sleepState.Generation, now)
	} else {
		s.resetSleepLocked("", 0, 0)
	}
	_ = EventSleepTimerChanged.Broadcast(s.sleepState)
	return s.sleepState, nil
}

func (s *Service) SetSleepTimerEnd() (SleepTimer, error) { return s.setSleepTimerEndChecked(nil) }

func (s *Service) setSleepTimerEndChecked(expectedSessionID *uint64) (SleepTimer, error) {
	s.sleepMu.Lock()
	defer s.sleepMu.Unlock()
	if s.ctx.Err() != nil {
		return SleepTimer{}, context.Canceled
	}
	s.mu.Lock()
	activePodcast, sessionID := s.currentEpisodeID != "" || s.transientEpisode != nil, s.sessionID
	s.mu.Unlock()
	if expectedSessionID != nil && sessionID != *expectedSessionID {
		return s.sleepState, errSleepStaleSession
	}
	if !activePodcast {
		return s.sleepState, errSleepNoPodcast
	}
	s.resetSleepLocked("end", 0, sessionID)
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
		s.resetSleepLocked("", 0, 0)
		_ = EventSleepTimerChanged.Broadcast(s.sleepState)
		return SleepTimerConsumeResult{s.sleepState, true}, nil
	}
	if sessionID != 0 && s.consumedSleepEndSessionID == sessionID {
		s.consumedSleepEndSessionID = 0
		return SleepTimerConsumeResult{s.sleepState, true}, nil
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
	s.resetSleepLocked("", 0, 0)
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
	liveActivePodcast, liveSessionID := s.currentEpisodeID != "" || s.transientEpisode != nil, s.sessionID
	s.mu.Unlock()
	if liveActivePodcast && s.sleepEndSessionID != 0 && s.sleepEndSessionID == liveSessionID {
		s.sleepMu.Unlock()
		return
	}
	clearedSession := s.sleepEndSessionID
	s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
	s.sleepEndSessionID, s.consumedSleepEndSessionID = 0, pick(!liveActivePodcast && clearedSession != 0, clearedSession, uint64(0))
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
	s.sleepState.Deadline, s.sleepState.Mode, s.sleepState.Expired, s.sleepTimer = 0, "", true, nil
	state := s.sleepState
	s.sleepMu.Unlock()
	_ = EventSleepTimerChanged.Broadcast(state)
	StopPlayback(s)
}
