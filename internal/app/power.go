package app

const keepRunningReason = "Playing internet radio or syncing station catalog"

// KeepRunningController holds at most one OS background-execution lease at a
// time so macOS App Nap and Windows background throttling do not stall hidden
// playback, ICY metadata, media relay, or catalog sync. Call Sync on the main
// thread.
type KeepRunningController struct {
	acquire func(reason string) func()
	release func()
}

// NewKeepRunningController creates a controller backed by mygo.Power.KeepRunning.
func NewKeepRunningController(acquire func(reason string) func()) *KeepRunningController {
	return &KeepRunningController{acquire: acquire}
}

// Sync acquires or releases the lease to match active.
func (c *KeepRunningController) Sync(active bool) {
	if c == nil {
		return
	}
	if active {
		if c.release == nil && c.acquire != nil {
			c.release = c.acquire(keepRunningReason)
		}
		return
	}
	if c.release != nil {
		rel := c.release
		c.release = nil
		rel()
	}
}

// ShouldKeepRunning reports whether background playback or catalog sync needs
// full background execution while the window is hidden.
func ShouldKeepRunning(s *Service) bool {
	s.mu.Lock()
	closing := s.closing
	syncing := s.syncing
	mgr := s.podcastMgr
	sub := s.subtitles
	s.mu.Unlock()
	if closing {
		return false
	}
	activeDownloads := mgr != nil && mgr.ActiveDownloadCount() > 0
	activeSubtitles := sub != nil && sub.hasActiveWork()
	return syncing || activeDownloads || activeSubtitles || PlayingNow(s)
}

func (s *Service) powerChanged() {
	if s.OnPowerStateChange != nil {
		s.OnPowerStateChange()
	}
}
