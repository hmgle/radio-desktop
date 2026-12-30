package app

const (
	keepRunningReason      = "Playing internet radio or syncing station catalog"
	keepDisplayAwakeReason = "Viewing Zen Mode podcast captions"
)

type leaseController struct {
	acquire func() func()
	release func()
}

func (c *leaseController) Sync(active bool) {
	if c == nil {
		return
	}
	if active {
		if c.release == nil && c.acquire != nil {
			c.release = c.acquire()
		}
		return
	}
	if c.release != nil {
		rel := c.release
		c.release = nil
		rel()
	}
}

// KeepRunningController holds at most one OS background-execution lease.
type KeepRunningController struct{ leaseController }

func NewKeepRunningController(acquire func(reason string) func()) *KeepRunningController {
	var fn func() func()
	if acquire != nil {
		fn = func() func() { return acquire(keepRunningReason) }
	}
	return &KeepRunningController{leaseController{acquire: fn}}
}

// KeepDisplayAwakeController manages at most one display-awake lease while Zen Mode is active.
type KeepDisplayAwakeController struct{ leaseController }

func NewKeepDisplayAwakeController(acquire func(reason string, display bool) func()) *KeepDisplayAwakeController {
	var fn func() func()
	if acquire != nil {
		fn = func() func() { return acquire(keepDisplayAwakeReason, true) }
	}
	return &KeepDisplayAwakeController{leaseController{acquire: fn}}
}

// ShouldKeepRunning reports whether background playback or catalog sync needs
// full background execution while the window is hidden.
func ShouldKeepRunning(s *Service) bool {
	s.mu.Lock()
	closing, syncing, mgr, sub, tr := s.closing, s.syncing, s.podcastMgr, s.subtitles, s.translation
	s.mu.Unlock()
	if closing {
		return false
	}
	return syncing ||
		(mgr != nil && mgr.ActiveDownloadCount() > 0) ||
		(sub != nil && sub.hasActiveWork()) ||
		(tr != nil && tr.hasActiveWork()) ||
		PlayingNow(s)
}

func (s *Service) powerChanged() {
	if s.OnPowerStateChange != nil {
		s.OnPowerStateChange()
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
