package app

import "context"

// beginJob registers work before shutdown can start waiting. Callers must
// always finish with workers.Done, even when they do not start a goroutine.
func (s *Service) beginJob() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.workers.Add(1)
	return true
}

func (s *Service) runJob(work func(context.Context)) bool {
	if !s.beginJob() {
		return false
	}
	go func() {
		defer s.workers.Done()
		work(s.ctx)
	}()
	return true
}

// BeginShutdown cancels owned work without waiting on the native UI thread.
// These package functions intentionally stay outside the bound service API.
func BeginShutdown(s *Service) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.closing = true
	s.cancel()
	sub := s.subtitles
	s.mu.Unlock()

	if sub != nil {
		sub.cancelAll()
	}

	s.sleepMu.Lock()
	if s.sleepTimer != nil {
		s.sleepTimer.Stop()
		s.sleepTimer = nil
	}
	s.sleepState = SleepTimer{Generation: s.sleepState.Generation + 1}
	s.sleepMu.Unlock()
	s.powerChanged()
}

// Close waits for background work before the caller closes network and store.
// It is safe to call concurrently and more than once, after the event loop.
func Close(s *Service) {
	s.closeOnce.Do(func() {
		BeginShutdown(s)
		if s.podcastMgr != nil {
			s.podcastMgr.Close()
		}
		if s.subtitles != nil {
			s.subtitles.close()
		}
		s.mu.Lock()
		sc := s.stopPlaybackLocked()
		s.mu.Unlock()
		stopSidecar(sc)
		s.np.close()
		s.workers.Wait()
		if s.mediaOff != nil {
			s.mediaOff()
		}
		s.closeUpdater()
	})
}
