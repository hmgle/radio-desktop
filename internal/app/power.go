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
	rel := c.release
	c.release = nil
	callIf(rel)
}

type KeepRunningController struct{ leaseController }
type KeepDisplayAwakeController struct{ leaseController }

func NewKeepRunningController(acquire func(reason string) func()) *KeepRunningController {
	var fn func() func()
	if acquire != nil {
		fn = func() func() { return acquire(keepRunningReason) }
	}
	return &KeepRunningController{leaseController{acquire: fn}}
}
func NewKeepDisplayAwakeController(acquire func(reason string, display bool) func()) *KeepDisplayAwakeController {
	var fn func() func()
	if acquire != nil {
		fn = func() func() { return acquire(keepDisplayAwakeReason, true) }
	}
	return &KeepDisplayAwakeController{leaseController{acquire: fn}}
}

func ShouldKeepRunning(s *Service) bool {
	s.mu.Lock()
	closing, syncing, mgr, sub, tr := s.closing, s.syncing, s.podcastMgr, s.subtitles, s.translation
	s.mu.Unlock()
	return !closing && (syncing || (mgr != nil && mgr.ActiveDownloadCount() > 0) || sub.hasActiveWork() || tr.hasActiveWork() || s.hasActiveRecording() || PlayingNow(s))
}
func (s *Service) powerChanged() { callIf(s.OnPowerStateChange) }
func (s *Service) SetZenKeepAwake(active bool) {
	s.mu.Lock()
	active = active && !s.closing
	s.zenKeepAwakeActive = active
	cb := s.OnZenKeepAwakeChange
	s.mu.Unlock()
	if cb != nil {
		cb(active)
	}
}
func ShouldKeepDisplayAwake(s *Service) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closing && s.zenKeepAwakeActive
}
