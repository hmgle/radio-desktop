package app

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

type fakeOverlayWin struct {
	shownInactive int
	hidden        int
	destroyed     bool
	bounds        mygo.Rectangle
	ignoreMouse   bool
	inputRegions  []mygo.Rectangle
	frames        []CaptionFrame
	emitErr       error
}

func (f *fakeOverlayWin) ShowInactive()                     { f.shownInactive++ }
func (f *fakeOverlayWin) Hide()                             { f.hidden++ }
func (f *fakeOverlayWin) Destroy()                          { f.destroyed = true }
func (f *fakeOverlayWin) IsDestroyed() bool                 { return f.destroyed }
func (f *fakeOverlayWin) Bounds() mygo.Rectangle            { return f.bounds }
func (f *fakeOverlayWin) SetBounds(r mygo.Rectangle)        { f.bounds = r }
func (f *fakeOverlayWin) SetIgnoreMouseEvents(v bool)       { f.ignoreMouse = v }
func (f *fakeOverlayWin) SetInputRegion(r []mygo.Rectangle) { f.inputRegions = r }

// acceptsMouseAt mirrors MyGo v0.11.1 window.go semantics: SetIgnoreMouseEvents(true)
// wins over SetInputRegion; otherwise nil inputRegions accepts the full window,
// empty slice accepts nothing, and non-empty slices accept points inside rects.
func (f *fakeOverlayWin) acceptsMouseAt(x, y int) bool {
	if f.ignoreMouse {
		return false
	}
	if f.inputRegions == nil {
		return true
	}
	for _, r := range f.inputRegions {
		if x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height {
			return true
		}
	}
	return false
}
func (f *fakeOverlayWin) EmitFrame(fr CaptionFrame) error {
	if f.emitErr != nil {
		return f.emitErr
	}
	f.frames = append(f.frames, fr)
	return nil
}

func TestCaptionOverlayControllerLifecycleLockClampAndEmitAfterClose(t *testing.T) {
	var created []*fakeOverlayWin
	var broadcasts []OverlayStateEvent
	displays := []mygo.Display{{WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1080}}}

	ctrl := &CaptionOverlayController{
		createWin: func(r mygo.Rectangle) OverlayWindowHandle {
			w := &fakeOverlayWin{bounds: r}
			created = append(created, w)
			return w
		},
		displaysFn: func() []mygo.Display { return displays },
		primaryFn:  func() mygo.Display { return displays[0] },
		broadcastSt: func(ev OverlayStateEvent) {
			broadcasts = append(broadcasts, ev)
		},
	}

	// Publishing while closed caches frame without creating a window.
	frame1 := CaptionFrame{
		Seq:       1,
		EpisodeID: "ep-1",
		Status:    "ready",
		Cues:      []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 2000, Text: "Hello"}},
	}
	ctrl.PublishFrame(frame1)
	if len(created) != 0 {
		t.Fatalf("expected lazy creation, got %d windows", len(created))
	}

	// Opening creates window and replays cached frame immediately.
	ctrl.Sync(true, false)
	if len(created) != 1 || len(created[0].frames) != 1 || created[0].frames[0].Seq != 1 {
		t.Fatalf("expected lazy window with replayed frame: created=%d", len(created))
	}
	if len(broadcasts) != 1 || !broadcasts[0].Open || broadcasts[0].Locked {
		t.Fatalf("unexpected broadcast: %+v", broadcasts)
	}

	// Locking before unlock rect is reported makes the whole overlay click-through.
	ctrl.Sync(true, true)
	if created[0].ignoreMouse {
		t.Fatal("locked overlay must not set full-window ignoreMouse, which overrides SetInputRegion")
	}
	if created[0].acceptsMouseAt(20, 20) || created[0].acceptsMouseAt(300, 50) {
		t.Fatal("locked overlay without unlock rect should pass through all clicks")
	}

	// Reporting unlock handle rect keeps ONLY the unlock handle clickable while
	// clicks outside pass through to underlying apps.
	ctrl.SetInputRegion(OverlayRect{X: 10, Y: 12, Width: 80, Height: 28})
	if !created[0].acceptsMouseAt(20, 20) {
		t.Fatal("expected unlock handle region to remain clickable while locked")
	}
	if created[0].acceptsMouseAt(300, 50) {
		t.Fatal("expected area outside unlock handle to pass clicks through while locked")
	}

	// Unlocking restores full-window mouse interaction.
	ctrl.Sync(true, false)
	if !created[0].acceptsMouseAt(300, 50) {
		t.Fatal("expected unlocked overlay to accept mouse events everywhere")
	}
	ctrl.Sync(true, true)

	// Disconnected monitor moves overlay back into visible display work area.
	created[0].bounds = mygo.Rectangle{X: 3000, Y: 200, Width: 600, Height: 100}
	ctrl.ClampToDisplays()
	if created[0].bounds.X >= 1920 || created[0].bounds.X < 0 {
		t.Fatalf("expected overlay clamped onto primary display, got %+v", created[0].bounds)
	}

	// Emit error after window destruction is handled gracefully without panic.
	created[0].destroyed = true
	created[0].emitErr = errors.New("window destroyed")
	ctrl.PublishFrame(CaptionFrame{Seq: 2, EpisodeID: "ep-1", Status: "ready"})

	// Destroy clears state cleanly.
	ctrl.Destroy()
	if ctrl.State().Open {
		t.Fatal("expected overlay closed after Destroy")
	}
}

func TestCaptionOverlaySettingsPersistenceAndShortcuts(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)

	if err := svc.CaptionOverlayCommand("show", 0); err != nil {
		t.Fatal(err)
	}
	if err := svc.CaptionOverlayCommand("lock", 0); err != nil {
		t.Fatal(err)
	}
	got := svc.GetSettings()
	if !got.CaptionOverlayEnabled || !got.CaptionOverlayLocked {
		t.Fatalf("expected overlay enabled+locked persisted, got %+v", got)
	}

	// Global shortcuts register/unregister cleanly.
	registered := map[string]bool{}
	mgr := NewOverlayShortcutManager(
		func(acc string, _ func()) error { registered[acc] = true; return nil },
		func(acc string) { delete(registered, acc) },
	)
	mgr.Sync("CmdOrCtrl+Alt+L", "CmdOrCtrl+Alt+Shift+L", func() {}, func() {})
	if !registered["CmdOrCtrl+Alt+L"] || !registered["CmdOrCtrl+Alt+Shift+L"] {
		t.Fatalf("shortcuts not registered: %+v", registered)
	}
	mgr.Sync("", "CmdOrCtrl+Alt+Shift+L", func() {}, func() {})
	if registered["CmdOrCtrl+Alt+L"] || !registered["CmdOrCtrl+Alt+Shift+L"] {
		t.Fatalf("toggle shortcut should be unregistered: %+v", registered)
	}
	mgr.UnregisterAll()
	if len(registered) != 0 {
		t.Fatalf("expected all shortcuts unregistered, got %+v", registered)
	}
}

func TestCaptionPublisherOrderAcrossEpisodesAndRemounts(t *testing.T) {
	win := &fakeOverlayWin{}
	ctrl := &CaptionOverlayController{open: true, win: win}
	s := &Service{overlay: ctrl}
	first := s.NextCaptionPublisher()
	s.PublishCaptionFrame(CaptionFrame{PublisherID: first, Seq: 101, EpisodeID: "B"})
	s.PublishCaptionFrame(CaptionFrame{PublisherID: first, Seq: 100, EpisodeID: "A"})
	if got := ctrl.LastFrame(); got.EpisodeID != "B" || len(win.frames) != 1 {
		t.Fatalf("late frame replaced B: %+v", got)
	}
	second := s.NextCaptionPublisher()
	s.PublishCaptionFrame(CaptionFrame{PublisherID: second, Seq: 1, EpisodeID: "C"})
	s.PublishCaptionFrame(CaptionFrame{PublisherID: first, Seq: 102, EpisodeID: "B"})
	s.PublishCaptionFrame(CaptionFrame{PublisherID: second, Seq: 1, EpisodeID: "duplicate"})
	if got := ctrl.LastFrame(); got.EpisodeID != "C" || len(win.frames) != 2 {
		t.Fatalf("late frame replaced C: %+v", got)
	}
}

func TestCaptionOverlayCloseRequestAndUnexpectedClosed(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)

	var created []*fakeOverlayWin
	var broadcasts []OverlayStateEvent
	userCloseCalls := 0
	displays := []mygo.Display{{WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1080}}}

	ctrl := &CaptionOverlayController{
		createWin: func(r mygo.Rectangle) OverlayWindowHandle {
			w := &fakeOverlayWin{bounds: r}
			created = append(created, w)
			return w
		},
		displaysFn: func() []mygo.Display { return displays },
		primaryFn:  func() mygo.Display { return displays[0] },
		broadcastSt: func(ev OverlayStateEvent) {
			broadcasts = append(broadcasts, ev)
		},
		onUserClose: func() error {
			userCloseCalls++
			return svc.CaptionOverlayCommand("close", 0)
		},
	}
	ConfigureCaptionOverlay(svc, ctrl)
	svc.OnSettingsChange = func(v Settings) {
		ctrl.Sync(v.CaptionOverlayEnabled, v.CaptionOverlayLocked)
	}

	if err := svc.CaptionOverlayCommand("show", 0); err != nil {
		t.Fatal(err)
	}
	if !ctrl.State().Open || len(created) != 1 {
		t.Fatalf("expected overlay open with 1 window, state=%+v created=%d", ctrl.State(), len(created))
	}

	// Ready callback while open shows the current window; an unrelated live
	// window must not be shown (exercises the c.win == ready identity check).
	ctrl.HandleReadyToShow(created[0])
	if created[0].shownInactive != 1 {
		t.Fatalf("expected HandleReadyToShow to show open overlay once, got %d", created[0].shownInactive)
	}
	unrelatedWin := &fakeOverlayWin{}
	ctrl.HandleReadyToShow(unrelatedWin)
	if unrelatedWin.shownInactive != 0 {
		t.Fatalf("HandleReadyToShow for non-owned live window must be ignored, got %d", unrelatedWin.shownInactive)
	}

	// User-initiated close (e.g. Cmd+W on focused overlay) must prevent native
	// destruction, hide via settings sync, and persist CaptionOverlayEnabled=false.
	if prevented := ctrl.HandleCloseRequest(); !prevented {
		t.Fatal("expected HandleCloseRequest to prevent default close while running")
	}
	if created[0].destroyed {
		t.Fatal("overlay window should be hidden, not destroyed on user close")
	}
	if created[0].hidden == 0 {
		t.Fatal("expected overlay window to hide on close request")
	}
	if svc.GetSettings().CaptionOverlayEnabled {
		t.Fatal("expected persisted CaptionOverlayEnabled=false after user close")
	}
	if ctrl.State().Open {
		t.Fatal("expected controller state closed after user close")
	}
	if last := broadcasts[len(broadcasts)-1]; last.Open {
		t.Fatalf("expected closed overlay broadcast, got %+v", last)
	}

	// Late OnReadyToShow after close must NOT re-show the overlay window.
	ctrl.HandleReadyToShow(created[0])
	if created[0].shownInactive != 1 {
		t.Fatalf("late HandleReadyToShow after close must not show window, got %d", created[0].shownInactive)
	}

	// Re-open, then simulate unexpected native window closure outside Destroy().
	if err := svc.CaptionOverlayCommand("show", 0); err != nil {
		t.Fatal(err)
	}
	win1 := created[0]
	win1.destroyed = true
	ctrl.HandleWindowClosed(win1)
	if svc.GetSettings().CaptionOverlayEnabled || ctrl.State().Open {
		t.Fatalf("unexpected native close must sync settings and state: settings=%v state=%+v", svc.GetSettings().CaptionOverlayEnabled, ctrl.State())
	}

	// Re-open (creating win2), then verify a stale close/ready callback from win1
	// does NOT affect win2 or persisted settings.
	if err := svc.CaptionOverlayCommand("show", 0); err != nil {
		t.Fatal(err)
	}
	if len(created) != 2 {
		t.Fatalf("expected new overlay window after previous destruction, got %d", len(created))
	}
	win2 := created[1]
	ctrl.HandleWindowClosed(win1)
	ctrl.HandleReadyToShow(win1)
	if !svc.GetSettings().CaptionOverlayEnabled || !ctrl.State().Open || win2.hidden != 0 {
		t.Fatalf("stale callback from old window must not close active overlay: settings=%v state=%+v hidden=%d", svc.GetSettings().CaptionOverlayEnabled, ctrl.State(), win2.hidden)
	}

	// Tear down for app quit while SQLite is still live: Destroy() + subsequent
	// close/closed callbacks must NOT invoke onUserClose and must preserve
	// CaptionOverlayEnabled=true for next launch.
	callsBeforeQuit := userCloseCalls
	ctrl.Destroy()
	if prevented := ctrl.HandleCloseRequest(); prevented {
		t.Fatal("HandleCloseRequest during/after Destroy must allow native close")
	}
	ctrl.HandleWindowClosed(win2)
	if userCloseCalls != callsBeforeQuit {
		t.Fatalf("quit teardown must not invoke onUserClose: before=%d after=%d", callsBeforeQuit, userCloseCalls)
	}
	if !svc.GetSettings().CaptionOverlayEnabled {
		t.Fatal("quit teardown must preserve persisted CaptionOverlayEnabled=true")
	}
}

func TestCaptionOverlayClosePersistenceFailureAndReentrantReopen(t *testing.T) {
	t.Run("persistence failure keeps window and settings consistent", func(t *testing.T) {
		st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
		if err != nil {
			t.Fatal(err)
		}
		svc := New(st, nil)
		defer Close(svc)

		var win *fakeOverlayWin
		displays := []mygo.Display{{WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1080}}}
		ctrl := &CaptionOverlayController{
			createWin: func(r mygo.Rectangle) OverlayWindowHandle {
				win = &fakeOverlayWin{bounds: r}
				return win
			},
			displaysFn:  func() []mygo.Display { return displays },
			primaryFn:   func() mygo.Display { return displays[0] },
			onUserClose: func() error { return svc.CaptionOverlayCommand("close", 0) },
		}
		ConfigureCaptionOverlay(svc, ctrl)
		svc.OnSettingsChange = func(v Settings) {
			ctrl.Sync(v.CaptionOverlayEnabled, v.CaptionOverlayLocked)
		}

		if err := svc.CaptionOverlayCommand("show", 0); err != nil {
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if prevented := ctrl.HandleCloseRequest(); !prevented {
			t.Fatal("expected HandleCloseRequest to prevent default close on persistence error")
		}
		if win.hidden != 0 || !ctrl.State().Open || !svc.GetSettings().CaptionOverlayEnabled {
			t.Fatalf("persistence failure must keep overlay window and state consistent: hidden=%d state=%+v settings=%v", win.hidden, ctrl.State(), svc.GetSettings().CaptionOverlayEnabled)
		}
	})

	t.Run("newer reopen request during close wins", func(t *testing.T) {
		st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		svc := New(st, nil)
		defer Close(svc)

		var win *fakeOverlayWin
		displays := []mygo.Display{{WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1080}}}
		ctrl := &CaptionOverlayController{
			createWin: func(r mygo.Rectangle) OverlayWindowHandle {
				win = &fakeOverlayWin{bounds: r}
				return win
			},
			displaysFn:  func() []mygo.Display { return displays },
			primaryFn:   func() mygo.Display { return displays[0] },
			onUserClose: func() error { return svc.CaptionOverlayCommand("close", 0) },
		}
		ConfigureCaptionOverlay(svc, ctrl)

		reopen := true
		svc.OnSettingsChange = func(v Settings) {
			ctrl.Sync(v.CaptionOverlayEnabled, v.CaptionOverlayLocked)
			if reopen && !v.CaptionOverlayEnabled {
				reopen = false
				if err := svc.CaptionOverlayCommand("show", 0); err != nil {
					t.Errorf("reentrant show: %v", err)
				}
			}
		}

		if err := svc.CaptionOverlayCommand("show", 0); err != nil {
			t.Fatal(err)
		}
		if prevented := ctrl.HandleCloseRequest(); !prevented {
			t.Fatal("expected HandleCloseRequest to prevent default close")
		}
		if !svc.GetSettings().CaptionOverlayEnabled || !ctrl.State().Open {
			t.Fatalf("a newer reopen request must win over the older close: settings=%v state=%+v", svc.GetSettings().CaptionOverlayEnabled, ctrl.State())
		}
		if win.shownInactive == 0 {
			t.Fatalf("expected reopened overlay window to be shown again, got %+v", win)
		}
	})
}
