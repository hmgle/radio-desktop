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
	tr := s.translation
	s.mu.Unlock()
	if closing {
		return false
	}
	activeDownloads := mgr != nil && mgr.ActiveDownloadCount() > 0
	activeSubtitles := sub != nil && sub.hasActiveWork()
	activeTranslation := tr != nil && tr.hasActiveWork()
	return syncing || activeDownloads || activeSubtitles || activeTranslation || PlayingNow(s)
}

func (s *Service) powerChanged() {
	if s.OnPowerStateChange != nil {
		s.OnPowerStateChange()
	}
}

const keepDisplayAwakeReason = "Viewing Zen Mode podcast captions"

// KeepDisplayAwakeController manages at most one display-awake lease while Zen
// Mode is visible and actively playing. Call Sync on the main thread.
type KeepDisplayAwakeController struct {
	acquire func(reason string, display bool) func()
	release func()
}

// NewKeepDisplayAwakeController wraps mygo.Power.KeepAwake.
func NewKeepDisplayAwakeController(acquire func(reason string, display bool) func()) *KeepDisplayAwakeController {
	return &KeepDisplayAwakeController{acquire: acquire}
}

// Sync acquires or releases the display-awake lease.
func (c *KeepDisplayAwakeController) Sync(active bool) {
	if c == nil {
		return
	}
	if active {
		if c.release == nil && c.acquire != nil {
			c.release = c.acquire(keepDisplayAwakeReason, true)
		}
		return
	}
	if c.release != nil {
		rel := c.release
		c.release = nil
		rel()
	}
}

// SetZenKeepAwake requests or releases display keep-awake while Zen Mode is active.
func (s *Service) SetZenKeepAwake(active bool) {
	s.mu.Lock()
	if s.closing {
		active = false
	}
	s.zenKeepAwakeActive = active
	cb := s.OnZenKeepAwakeChange
	s.mu.Unlock()
	if cb != nil {
		cb(active)
	}
}

// ShouldKeepDisplayAwake reports whether Zen Mode currently holds a display-awake request.
func ShouldKeepDisplayAwake(s *Service) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closing && s.zenKeepAwakeActive
}
