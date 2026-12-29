package app

import (
	"log"
	"sync"

	"github.com/egoist/mygo"

	"radio-desktop/internal/model"
)

// CaptionClock carries playback timeline state for local overlay interpolation.
// Playing reflects playback intent (for UI controls); Advancing indicates
// whether media time is actively progressing (false while buffering or seeking).
type CaptionClock struct {
	PositionMs int64   `json:"positionMs"`
	Rate       float64 `json:"rate"`
	Playing    bool    `json:"playing"`
	Advancing  *bool   `json:"advancing,omitempty"`
}

// CaptionFrame is pushed from the main window to the overlay window via Go.
type CaptionFrame struct {
	PublisherID     uint64                       `json:"publisherId"`
	Seq             uint64                       `json:"seq"`
	EpisodeID       string                       `json:"episodeId"`
	Title           string                       `json:"title"`
	Status          string                       `json:"status"` // idle|loading|noSubtitles|loadingModel|generating|waiting|ready|error
	ProgressPct     *int                         `json:"progressPct,omitempty"`
	Clock           CaptionClock                 `json:"clock"`
	Cues            []model.PodcastTranscriptCue `json:"cues"`
	TranslationMode string                       `json:"translationMode,omitempty"` // off|bilingual|translated
	TranslatedCues  []string                     `json:"translatedCues,omitempty"`
}

// OverlayStateEvent notifies pages whether the desktop caption overlay is open and locked.
type OverlayStateEvent struct {
	Open   bool `json:"open"`
	Locked bool `json:"locked"`
}

// OverlayRect describes an interactive input-region rectangle in overlay DIPs.
type OverlayRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

var (
	// EventCaptionFrame pushes caption frames exclusively to the overlay window.
	EventCaptionFrame = mygo.NewEvent[CaptionFrame]("captionFrame")
	// EventOverlayState notifies the main page and overlay of open/lock changes.
	EventOverlayState = mygo.NewEvent[OverlayStateEvent]("overlayState")
)

// OverlayWindowHandle abstracts *mygo.Window for deterministic Go tests.
type OverlayWindowHandle interface {
	ShowInactive()
	Hide()
	Destroy()
	IsDestroyed() bool
	Bounds() mygo.Rectangle
	SetBounds(mygo.Rectangle)
	SetIgnoreMouseEvents(bool)
	SetInputRegion([]mygo.Rectangle)
	EmitFrame(CaptionFrame) error
}

type mygoOverlayWindow struct {
	win *mygo.Window
}

func (w mygoOverlayWindow) ShowInactive()                     { w.win.ShowInactive() }
func (w mygoOverlayWindow) Hide()                             { w.win.Hide() }
func (w mygoOverlayWindow) Destroy()                          { w.win.Destroy() }
func (w mygoOverlayWindow) IsDestroyed() bool                 { return w.win.IsDestroyed() }
func (w mygoOverlayWindow) Bounds() mygo.Rectangle            { return w.win.Bounds() }
func (w mygoOverlayWindow) SetBounds(r mygo.Rectangle)        { w.win.SetBounds(r) }
func (w mygoOverlayWindow) SetIgnoreMouseEvents(v bool)       { w.win.SetIgnoreMouseEvents(v) }
func (w mygoOverlayWindow) SetInputRegion(r []mygo.Rectangle) { w.win.SetInputRegion(r) }
func (w mygoOverlayWindow) EmitFrame(f CaptionFrame) error    { return EventCaptionFrame.Emit(w.win, f) }

// CaptionOverlayController owns the lazy always-on-top caption overlay window,
// its click-through lock state, input region, display clamping, and last frame.
type CaptionOverlayController struct {
	mu          sync.Mutex
	open        bool
	locked      bool
	destroyed   bool
	win         OverlayWindowHandle
	lastFrame   CaptionFrame
	unlockRect  *OverlayRect
	createWin   func(initialBounds mygo.Rectangle) OverlayWindowHandle
	displaysFn  func() []mygo.Display
	primaryFn   func() mygo.Display
	broadcastSt func(OverlayStateEvent)
	onOpenMain  func()
	onUserClose func() error
}

// NewCaptionOverlayController creates a controller wired to real MyGo window APIs.
func NewCaptionOverlayController(onOpenMain func(), onUserClose func() error) *CaptionOverlayController {
	c := &CaptionOverlayController{
		displaysFn: mygo.Screen.Displays,
		primaryFn:  mygo.Screen.PrimaryDisplay,
		broadcastSt: func(ev OverlayStateEvent) {
			_ = EventOverlayState.Broadcast(ev)
		},
		onOpenMain:  onOpenMain,
		onUserClose: onUserClose,
	}
	c.createWin = func(initialBounds mygo.Rectangle) OverlayWindowHandle {
		opts := mygo.WindowOptions{
			Title:         "Radio Desktop Captions",
			URL:           "/overlay.html",
			Width:         initialBounds.Width,
			Height:        initialBounds.Height,
			X:             initialBounds.X,
			Y:             initialBounds.Y,
			MinWidth:      320,
			MinHeight:     72,
			Hidden:        true,
			Frameless:     true,
			Transparent:   true,
			AlwaysOnTop:   true,
			SkipTaskbar:   true,
			DisableShadow: true,
			StateKey:      "caption-overlay",
		}
		w := mygo.NewWindow(opts)
		handle := mygoOverlayWindow{win: w}
		w.OnReadyToShow(func() {
			c.HandleReadyToShow(handle)
		})
		w.OnClose(func(e *mygo.CloseEvent) {
			if c.HandleCloseRequest() {
				e.PreventDefault()
			}
		})
		w.OnClosed(func() {
			c.HandleWindowClosed(handle)
		})
		return handle
	}
	return c
}

// DefaultOverlayBounds computes a centered bottom strip (~60% width) on the
// primary display work area.
func DefaultOverlayBounds(workArea mygo.Rectangle) mygo.Rectangle {
	w := int(float64(workArea.Width) * 0.6)
	if w < 420 {
		w = 420
	}
	if w > 960 {
		w = 960
	}
	if workArea.Width > 0 && w > workArea.Width-32 {
		w = max(320, workArea.Width-32)
	}
	h := 148
	if workArea.Height > 0 && h > workArea.Height-32 {
		h = max(72, workArea.Height-32)
	}
	x := workArea.X + (workArea.Width-w)/2
	y := workArea.Y + workArea.Height - h - 48
	if y < workArea.Y {
		y = workArea.Y
	}
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
}

// ClampOverlayBounds ensures bounds intersect at least one connected display's
// work area; otherwise moves the overlay onto the first visible display.
func ClampOverlayBounds(bounds mygo.Rectangle, displays []mygo.Display) (mygo.Rectangle, bool) {
	if len(displays) == 0 {
		return bounds, false
	}
	for _, d := range displays {
		wa := d.WorkArea
		if bounds.X+bounds.Width > wa.X+24 && bounds.X < wa.X+wa.Width-24 &&
			bounds.Y+bounds.Height > wa.Y+24 && bounds.Y < wa.Y+wa.Height-24 {
			return bounds, false
		}
	}
	wa := displays[0].WorkArea
	w := min(max(320, bounds.Width), max(320, wa.Width-32))
	h := min(max(72, bounds.Height), max(72, wa.Height-32))
	x := wa.X + (wa.Width-w)/2
	y := wa.Y + wa.Height - h - 48
	if y < wa.Y {
		y = wa.Y
	}
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}, true
}

func (c *CaptionOverlayController) State() OverlayStateEvent {
	if c == nil {
		return OverlayStateEvent{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return OverlayStateEvent{Open: c.open, Locked: c.locked}
}

func (c *CaptionOverlayController) LastFrame() CaptionFrame {
	if c == nil {
		return CaptionFrame{Status: "idle"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastFrame.Seq == 0 {
		return CaptionFrame{Status: "idle"}
	}
	return c.lastFrame
}

// Sync applies desired visibility and lock state on the main thread.
func (c *CaptionOverlayController) Sync(open, locked bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.destroyed {
		c.mu.Unlock()
		return
	}
	changed := c.open != open || c.locked != locked
	c.open = open
	c.locked = locked

	if open {
		if c.win == nil || c.win.IsDestroyed() {
			var wa mygo.Rectangle
			if c.primaryFn != nil {
				wa = c.primaryFn().WorkArea
			}
			if wa.Width <= 0 || wa.Height <= 0 {
				wa = mygo.Rectangle{X: 0, Y: 0, Width: 1280, Height: 720}
			}
			c.win = c.createWin(DefaultOverlayBounds(wa))
		} else {
			c.win.ShowInactive()
		}
		c.applyLockLocked()
		if c.lastFrame.Seq != 0 && c.win != nil && !c.win.IsDestroyed() {
			_ = c.win.EmitFrame(c.lastFrame)
		}
	} else {
		if c.win != nil && !c.win.IsDestroyed() {
			c.win.Hide()
		}
	}
	st := OverlayStateEvent{Open: c.open, Locked: c.locked}
	broadcast := c.broadcastSt
	c.mu.Unlock()

	if changed && broadcast != nil {
		broadcast(st)
	}
}

func (c *CaptionOverlayController) applyLockLocked() {
	if c.win == nil || c.win.IsDestroyed() {
		return
	}
	// In MyGo v0.11.1, SetIgnoreMouseEvents(true) overrides SetInputRegion and
	// would make the unlock handle click-through too. Keep ignoreMouse=false and
	// drive click-through solely via SetInputRegion (empty slice = full
	// click-through until the unlock handle reports its rect; nil = full window).
	c.win.SetIgnoreMouseEvents(false)
	if c.locked {
		if c.unlockRect != nil && c.unlockRect.Width > 0 && c.unlockRect.Height > 0 {
			r := *c.unlockRect
			c.win.SetInputRegion([]mygo.Rectangle{{X: r.X, Y: r.Y, Width: r.Width, Height: r.Height}})
		} else {
			c.win.SetInputRegion([]mygo.Rectangle{})
		}
	} else {
		c.win.SetInputRegion(nil)
	}
}

// SetInputRegion updates the clickable unlock handle region when locked.
func (c *CaptionOverlayController) SetInputRegion(rect OverlayRect) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if rect.Width > 0 && rect.Height > 0 {
		cp := rect
		c.unlockRect = &cp
	} else {
		c.unlockRect = nil
	}
	if c.open {
		c.applyLockLocked()
	}
	c.mu.Unlock()
}

// ClampToDisplays moves the overlay back onto a visible display if its monitor disconnected.
func (c *CaptionOverlayController) ClampToDisplays() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.open || c.win == nil || c.win.IsDestroyed() || c.displaysFn == nil {
		return
	}
	if next, moved := ClampOverlayBounds(c.win.Bounds(), c.displaysFn()); moved {
		c.win.SetBounds(next)
	}
}

// PublishFrame caches the latest frame and emits it solely to the overlay window.
// Drops frames cleanly while the overlay is closed or destroyed.
func (c *CaptionOverlayController) PublishFrame(frame CaptionFrame) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if frame.Seq == 0 || frame.PublisherID < c.lastFrame.PublisherID ||
		(frame.PublisherID == c.lastFrame.PublisherID && frame.Seq <= c.lastFrame.Seq) {
		c.mu.Unlock()
		return
	}
	c.lastFrame = frame
	if !c.open || c.destroyed || c.win == nil || c.win.IsDestroyed() {
		c.mu.Unlock()
		return
	}
	win := c.win
	c.mu.Unlock()

	if err := win.EmitFrame(frame); err != nil {
		// Window may have been destroyed asynchronously; clean up quietly.
		c.mu.Lock()
		if c.win == win && win.IsDestroyed() {
			c.win = nil
		}
		c.mu.Unlock()
	}
}

// HandleReadyToShow reveals the overlay window once its WebView finishes
// loading, only if the controller is still open and still owns that window.
func (c *CaptionOverlayController) HandleReadyToShow(ready OverlayWindowHandle) {
	if c == nil || ready == nil {
		return
	}
	c.mu.Lock()
	shouldShow := !c.destroyed && c.open && c.win == ready
	c.mu.Unlock()
	if shouldShow && !ready.IsDestroyed() {
		ready.ShowInactive()
	}
}

// HandleCloseRequest intercepts a user-initiated close on the overlay window
// (such as Cmd+W / Ctrl+W / Alt+F4 while focused). When the controller is not
// being torn down for quit, it prevents native destruction and delegates
// hiding/state updates through onUserClose so persisted settings and window
// visibility stay consistent even if persistence fails.
func (c *CaptionOverlayController) HandleCloseRequest() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	if c.destroyed {
		c.mu.Unlock()
		return false
	}
	onUserClose := c.onUserClose
	c.mu.Unlock()

	if onUserClose != nil {
		if err := onUserClose(); err != nil {
			log.Printf("caption overlay close: %v", err)
		}
	} else {
		c.Sync(false, c.State().Locked)
	}
	return true
}

// HandleWindowClosed cleans up controller state if the native overlay window
// is destroyed outside Destroy(), keeping overlay visibility in sync while
// ignoring stale close notifications from superseded windows.
func (c *CaptionOverlayController) HandleWindowClosed(closed OverlayWindowHandle) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.win != nil && c.win != closed {
		c.mu.Unlock()
		return
	}
	if c.win == closed {
		c.win = nil
	}
	if c.destroyed || !c.open {
		c.mu.Unlock()
		return
	}
	c.open = false
	st := OverlayStateEvent{Open: false, Locked: c.locked}
	broadcast := c.broadcastSt
	onUserClose := c.onUserClose
	c.mu.Unlock()

	if broadcast != nil {
		broadcast(st)
	}
	if onUserClose != nil {
		if err := onUserClose(); err != nil {
			log.Printf("caption overlay closed sync: %v", err)
		}
	}
}

// Destroy tears down the overlay window during app quit so it never blocks exit.
func (c *CaptionOverlayController) Destroy() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.destroyed = true
	c.open = false
	win := c.win
	c.win = nil
	c.mu.Unlock()
	if win != nil && !win.IsDestroyed() {
		win.Destroy()
	}
}

// ConfigureCaptionOverlay attaches the desktop caption overlay controller to Service.
// Kept outside the bound IPC surface via package-level helper.
func ConfigureCaptionOverlay(s *Service, ctrl *CaptionOverlayController) {
	s.mu.Lock()
	s.overlay = ctrl
	s.mu.Unlock()
}

// NextCaptionPublisher allocates a new generation for each main page mount.
func (s *Service) NextCaptionPublisher() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captionPublisherID++
	return s.captionPublisherID
}

// PublishCaptionFrame receives a frame from the main page and forwards it only
// to the overlay window.
func (s *Service) PublishCaptionFrame(frame CaptionFrame) {
	s.mu.Lock()
	ctrl := s.overlay
	issued := frame.PublisherID > 0 && frame.PublisherID <= s.captionPublisherID
	s.mu.Unlock()
	if ctrl != nil && issued {
		ctrl.PublishFrame(frame)
	}
}

// GetCaptionOverlayState returns the current open/locked overlay state.
func (s *Service) GetCaptionOverlayState() OverlayStateEvent {
	s.mu.Lock()
	ctrl := s.overlay
	s.mu.Unlock()
	if ctrl != nil {
		return ctrl.State()
	}
	st := s.GetSettings()
	return OverlayStateEvent{Open: st.CaptionOverlayEnabled, Locked: st.CaptionOverlayLocked}
}

// GetCaptionOverlayFrame returns the most recently cached caption frame so a
// freshly opened or reloaded overlay renders immediately.
func (s *Service) GetCaptionOverlayFrame() CaptionFrame {
	s.mu.Lock()
	ctrl := s.overlay
	s.mu.Unlock()
	if ctrl == nil {
		return CaptionFrame{Status: "idle"}
	}
	return ctrl.LastFrame()
}

// SetCaptionOverlayInputRegion updates the interactive unlock-handle rectangle
// while the overlay is in click-through locked mode.
func (s *Service) SetCaptionOverlayInputRegion(rect OverlayRect) {
	s.mu.Lock()
	ctrl := s.overlay
	s.mu.Unlock()
	if ctrl != nil {
		mygo.RunOnMain(func() { ctrl.SetInputRegion(rect) })
	}
}

// CaptionOverlayCommand routes overlay toolbar commands back to existing main
// playback / UI paths or updates persisted overlay settings.
func (s *Service) CaptionOverlayCommand(cmd string, arg int64) error {
	switch cmd {
	case "play", "pause", "stop", "next", "previous":
		return EventMediaCommand.Broadcast(cmd)
	case "toggle":
		return EventUICommand.Broadcast("toggle")
	case "seek":
		return EventMediaSeek.Broadcast(max(int64(0), arg))
	case "openMain":
		s.mu.Lock()
		ctrl := s.overlay
		s.mu.Unlock()
		if ctrl != nil && ctrl.onOpenMain != nil {
			mygo.RunOnMain(ctrl.onOpenMain)
		}
		return EventUICommand.Broadcast("openSubtitles")
	case "lock":
		v := true
		_, err := s.UpdateSettings(SettingsPatch{CaptionOverlayLocked: &v})
		return err
	case "unlock":
		v := false
		_, err := s.UpdateSettings(SettingsPatch{CaptionOverlayLocked: &v})
		return err
	case "toggleLock":
		v := !s.GetSettings().CaptionOverlayLocked
		_, err := s.UpdateSettings(SettingsPatch{CaptionOverlayLocked: &v})
		return err
	case "show":
		v := true
		_, err := s.UpdateSettings(SettingsPatch{CaptionOverlayEnabled: &v})
		return err
	case "hide", "close":
		v := false
		_, err := s.UpdateSettings(SettingsPatch{CaptionOverlayEnabled: &v})
		return err
	case "toggleOverlay":
		v := !s.GetSettings().CaptionOverlayEnabled
		_, err := s.UpdateSettings(SettingsPatch{CaptionOverlayEnabled: &v})
		return err
	default:
		log.Printf("unknown caption overlay command: %q", cmd)
		return nil
	}
}

// OverlayShortcutManager registers optional global shortcuts for toggling and
// locking the desktop caption overlay and cleans them up when changed or on quit.
type OverlayShortcutManager struct {
	mu           sync.Mutex
	toggleAcc    string
	lockAcc      string
	registerFn   func(acc string, fn func()) error
	unregisterFn func(acc string)
}

func NewOverlayShortcutManager(registerFn func(string, func()) error, unregisterFn func(string)) *OverlayShortcutManager {
	return &OverlayShortcutManager{
		registerFn:   registerFn,
		unregisterFn: unregisterFn,
	}
}

func (m *OverlayShortcutManager) Sync(toggleAcc, lockAcc string, onToggle, onLock func()) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.toggleAcc != toggleAcc {
		if m.toggleAcc != "" && m.unregisterFn != nil {
			m.unregisterFn(m.toggleAcc)
		}
		m.toggleAcc = ""
		if toggleAcc != "" && m.registerFn != nil {
			if err := m.registerFn(toggleAcc, onToggle); err != nil {
				log.Printf("global shortcut %q: %v", toggleAcc, err)
			} else {
				m.toggleAcc = toggleAcc
			}
		}
	}
	if m.lockAcc != lockAcc {
		if m.lockAcc != "" && m.unregisterFn != nil {
			m.unregisterFn(m.lockAcc)
		}
		m.lockAcc = ""
		if lockAcc != "" && m.registerFn != nil {
			if err := m.registerFn(lockAcc, onLock); err != nil {
				log.Printf("global shortcut %q: %v", lockAcc, err)
			} else {
				m.lockAcc = lockAcc
			}
		}
	}
}

func (m *OverlayShortcutManager) UnregisterAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.toggleAcc != "" && m.unregisterFn != nil {
		m.unregisterFn(m.toggleAcc)
		m.toggleAcc = ""
	}
	if m.lockAcc != "" && m.unregisterFn != nil {
		m.unregisterFn(m.lockAcc)
		m.lockAcc = ""
	}
}
