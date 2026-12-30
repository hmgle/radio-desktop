package app

import (
	"log"
	"sync"

	"github.com/egoist/mygo"

	"radio-desktop/internal/model"
)

type CaptionClock struct {
	PositionMs int64   `json:"positionMs"`
	Rate       float64 `json:"rate"`
	Playing    bool    `json:"playing"`
	Advancing  *bool   `json:"advancing,omitempty"`
}

type CaptionFrame struct {
	PublisherID     uint64                       `json:"publisherId"`
	Seq             uint64                       `json:"seq"`
	EpisodeID       string                       `json:"episodeId"`
	Title           string                       `json:"title"`
	Status          string                       `json:"status"`
	ProgressPct     *int                         `json:"progressPct,omitempty"`
	Clock           CaptionClock                 `json:"clock"`
	Cues            []model.PodcastTranscriptCue `json:"cues"`
	TranslationMode string                       `json:"translationMode,omitempty"`
	TranslatedCues  []string                     `json:"translatedCues,omitempty"`
}

type OverlayStateEvent struct {
	Open   bool `json:"open"`
	Locked bool `json:"locked"`
}

type OverlayRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

var (
	EventCaptionFrame = mygo.NewEvent[CaptionFrame]("captionFrame")
	EventOverlayState = mygo.NewEvent[OverlayStateEvent]("overlayState")
)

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

type mygoOverlayWindow struct{ win *mygo.Window }

func (w mygoOverlayWindow) ShowInactive()                     { w.win.ShowInactive() }
func (w mygoOverlayWindow) Hide()                             { w.win.Hide() }
func (w mygoOverlayWindow) Destroy()                          { w.win.Destroy() }
func (w mygoOverlayWindow) IsDestroyed() bool                 { return w.win.IsDestroyed() }
func (w mygoOverlayWindow) Bounds() mygo.Rectangle            { return w.win.Bounds() }
func (w mygoOverlayWindow) SetBounds(r mygo.Rectangle)        { w.win.SetBounds(r) }
func (w mygoOverlayWindow) SetIgnoreMouseEvents(v bool)       { w.win.SetIgnoreMouseEvents(v) }
func (w mygoOverlayWindow) SetInputRegion(r []mygo.Rectangle) { w.win.SetInputRegion(r) }
func (w mygoOverlayWindow) EmitFrame(f CaptionFrame) error    { return EventCaptionFrame.Emit(w.win, f) }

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

func NewCaptionOverlayController(onOpenMain func(), onUserClose func() error) *CaptionOverlayController {
	c := &CaptionOverlayController{
		displaysFn:  mygo.Screen.Displays,
		primaryFn:   mygo.Screen.PrimaryDisplay,
		broadcastSt: func(ev OverlayStateEvent) { _ = EventOverlayState.Broadcast(ev) },
		onOpenMain:  onOpenMain,
		onUserClose: onUserClose,
	}
	c.createWin = func(b mygo.Rectangle) OverlayWindowHandle {
		w := mygo.NewWindow(mygo.WindowOptions{
			Title: "Radio Desktop Captions", URL: "/overlay.html",
			Width: b.Width, Height: b.Height, X: b.X, Y: b.Y,
			MinWidth: 320, MinHeight: 72,
			Hidden: true, Frameless: true, Transparent: true,
			AlwaysOnTop: true, SkipTaskbar: true, DisableShadow: true,
			StateKey: "caption-overlay",
		})
		handle := mygoOverlayWindow{win: w}
		w.OnReadyToShow(func() { c.HandleReadyToShow(handle) })
		w.OnClose(func(e *mygo.CloseEvent) {
			if c.HandleCloseRequest() {
				e.PreventDefault()
			}
		})
		w.OnClosed(func() { c.HandleWindowClosed(handle) })
		return handle
	}
	return c
}

func centeredBottomBounds(wa mygo.Rectangle, w, h int) mygo.Rectangle {
	if wa.Width > 0 && w > wa.Width-32 {
		w = max(320, wa.Width-32)
	}
	if wa.Height > 0 && h > wa.Height-32 {
		h = max(72, wa.Height-32)
	}
	return mygo.Rectangle{
		X:      wa.X + (wa.Width-w)/2,
		Y:      max(wa.Y, wa.Y+wa.Height-h-48),
		Width:  w,
		Height: h,
	}
}

func DefaultOverlayBounds(workArea mygo.Rectangle) mygo.Rectangle {
	w := min(960, max(420, int(float64(workArea.Width)*0.6)))
	return centeredBottomBounds(workArea, w, 148)
}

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
	return centeredBottomBounds(displays[0].WorkArea, max(320, bounds.Width), max(72, bounds.Height)), true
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
	c.open, c.locked = open, locked
	if open {
		if c.win == nil || c.win.IsDestroyed() {
			var wa mygo.Rectangle
			if c.primaryFn != nil {
				wa = c.primaryFn().WorkArea
			}
			if wa.Width <= 0 || wa.Height <= 0 {
				wa = mygo.Rectangle{Width: 1280, Height: 720}
			}
			c.win = c.createWin(DefaultOverlayBounds(wa))
		} else {
			c.win.ShowInactive()
		}
		c.applyLockLocked()
		if c.lastFrame.Seq != 0 && c.win != nil && !c.win.IsDestroyed() {
			_ = c.win.EmitFrame(c.lastFrame)
		}
	} else if c.win != nil && !c.win.IsDestroyed() {
		c.win.Hide()
	}
	st, broadcast := OverlayStateEvent{Open: c.open, Locked: c.locked}, c.broadcastSt
	c.mu.Unlock()
	if changed && broadcast != nil {
		broadcast(st)
	}
}

func (c *CaptionOverlayController) applyLockLocked() {
	if c.win == nil || c.win.IsDestroyed() {
		return
	}
	// Keep ignoreMouse=false and drive click-through solely via SetInputRegion.
	c.win.SetIgnoreMouseEvents(false)
	if !c.locked {
		c.win.SetInputRegion(nil)
		return
	}
	if r := c.unlockRect; r != nil && r.Width > 0 && r.Height > 0 {
		c.win.SetInputRegion([]mygo.Rectangle{{X: r.X, Y: r.Y, Width: r.Width, Height: r.Height}})
	} else {
		c.win.SetInputRegion([]mygo.Rectangle{})
	}
}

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
		c.mu.Lock()
		if c.win == win && win.IsDestroyed() {
			c.win = nil
		}
		c.mu.Unlock()
	}
}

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
	st, broadcast, onUserClose := OverlayStateEvent{Open: false, Locked: c.locked}, c.broadcastSt, c.onUserClose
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

func (c *CaptionOverlayController) Destroy() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.destroyed, c.open = true, false
	win := c.win
	c.win = nil
	c.mu.Unlock()
	if win != nil && !win.IsDestroyed() {
		win.Destroy()
	}
}

func ConfigureCaptionOverlay(s *Service, ctrl *CaptionOverlayController) {
	s.mu.Lock()
	s.overlay = ctrl
	s.mu.Unlock()
}

func (s *Service) overlayCtrl() *CaptionOverlayController {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.overlay
}

func (s *Service) NextCaptionPublisher() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captionPublisherID++
	return s.captionPublisherID
}

func (s *Service) PublishCaptionFrame(frame CaptionFrame) {
	s.mu.Lock()
	ctrl := s.overlay
	issued := frame.PublisherID > 0 && frame.PublisherID <= s.captionPublisherID
	s.mu.Unlock()
	if ctrl != nil && issued {
		ctrl.PublishFrame(frame)
	}
}

func (s *Service) GetCaptionOverlayState() OverlayStateEvent {
	if ctrl := s.overlayCtrl(); ctrl != nil {
		return ctrl.State()
	}
	st := s.GetSettings()
	return OverlayStateEvent{Open: st.CaptionOverlayEnabled, Locked: st.CaptionOverlayLocked}
}

func (s *Service) GetCaptionOverlayFrame() CaptionFrame {
	if ctrl := s.overlayCtrl(); ctrl != nil {
		return ctrl.LastFrame()
	}
	return CaptionFrame{Status: "idle"}
}

func (s *Service) SetCaptionOverlayInputRegion(rect OverlayRect) {
	if ctrl := s.overlayCtrl(); ctrl != nil {
		mygo.RunOnMain(func() { ctrl.SetInputRegion(rect) })
	}
}

func (s *Service) CaptionOverlayCommand(cmd string, arg int64) error {
	patchBool := func(fn func(*SettingsPatch, *bool), v bool) error {
		var p SettingsPatch
		fn(&p, &v)
		_, err := s.UpdateSettings(p)
		return err
	}
	switch cmd {
	case "play", "pause", "stop", "next", "previous":
		return EventMediaCommand.Broadcast(cmd)
	case "toggle":
		return EventUICommand.Broadcast("toggle")
	case "seek":
		return EventMediaSeek.Broadcast(max(int64(0), arg))
	case "openMain":
		if ctrl := s.overlayCtrl(); ctrl != nil && ctrl.onOpenMain != nil {
			mygo.RunOnMain(ctrl.onOpenMain)
		}
		return EventUICommand.Broadcast("openSubtitles")
	case "lock", "unlock", "toggleLock":
		v := cmd == "lock" || (cmd == "toggleLock" && !s.GetSettings().CaptionOverlayLocked)
		return patchBool(func(p *SettingsPatch, b *bool) { p.CaptionOverlayLocked = b }, v)
	case "show", "hide", "close", "toggleOverlay":
		v := cmd == "show" || (cmd == "toggleOverlay" && !s.GetSettings().CaptionOverlayEnabled)
		return patchBool(func(p *SettingsPatch, b *bool) { p.CaptionOverlayEnabled = b }, v)
	default:
		log.Printf("unknown caption overlay command: %q", cmd)
		return nil
	}
}

type OverlayShortcutManager struct {
	mu           sync.Mutex
	toggleAcc    string
	lockAcc      string
	registerFn   func(acc string, fn func()) error
	unregisterFn func(acc string)
}

func NewOverlayShortcutManager(registerFn func(string, func()) error, unregisterFn func(string)) *OverlayShortcutManager {
	return &OverlayShortcutManager{registerFn: registerFn, unregisterFn: unregisterFn}
}

func (m *OverlayShortcutManager) syncOneLocked(cur *string, next string, fn func()) {
	if *cur == next {
		return
	}
	if *cur != "" && m.unregisterFn != nil {
		m.unregisterFn(*cur)
	}
	*cur = ""
	if next != "" && m.registerFn != nil {
		if err := m.registerFn(next, fn); err != nil {
			log.Printf("global shortcut %q: %v", next, err)
		} else {
			*cur = next
		}
	}
}

func (m *OverlayShortcutManager) Sync(toggleAcc, lockAcc string, onToggle, onLock func()) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncOneLocked(&m.toggleAcc, toggleAcc, onToggle)
	m.syncOneLocked(&m.lockAcc, lockAcc, onLock)
}

func (m *OverlayShortcutManager) UnregisterAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncOneLocked(&m.toggleAcc, "", nil)
	m.syncOneLocked(&m.lockAcc, "", nil)
}
