package main

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo"

	"radio-desktop/internal/app"
	"radio-desktop/internal/store"
	"radio-desktop/locales"
)

func TestBindSettingsRunsOnceAtStartupAndDispatchesUpdatesOnMain(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := app.New(st, nil)
	defer app.Close(svc)

	var applied []app.Settings
	var queued []func()
	bindSettings(svc, func(v app.Settings) {
		applied = append(applied, v)
	}, func(fn func()) {
		queued = append(queued, fn)
	})

	if len(applied) != 1 {
		t.Fatalf("expected 1 startup apply call, got %d", len(applied))
	}
	if len(queued) != 0 {
		t.Fatalf("startup apply should run directly on main, queued=%d", len(queued))
	}

	// Overlapping updates must dispatch via runOnMain and read the latest committed settings.
	dark := "dark"
	zh := "zh-CN"
	if _, err := svc.UpdateSettings(app.SettingsPatch{Appearance: &dark}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateSettings(app.SettingsPatch{Language: &zh}); err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 {
		t.Fatalf("updates must not run apply off main thread; applied=%d", len(applied))
	}
	if len(queued) != 2 {
		t.Fatalf("expected 2 queued main-thread callbacks, got %d", len(queued))
	}
	for _, fn := range queued {
		fn()
	}
	if last := applied[len(applied)-1]; last.Appearance != "dark" || last.Language != "zh-CN" {
		t.Fatalf("unexpected final applied settings: %+v", last)
	}
}

func TestShowWebViewError(t *testing.T) {
	for _, tc := range []struct {
		name, goos, lang string
		button           int
		err              error
		wantDownload     bool
	}{
		{"download", "windows", "en", 0, nil, true},
		{"cancel", "windows", "zh-CN", 1, nil, false},
		{"dismissed", "windows", "en", -1, nil, false},
		{"dialog error", "windows", "en", 0, errors.New("no dialog"), false},
		{"linux", "linux", "zh-CN", 0, nil, false},
		{"macOS", "darwin", "en", 0, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := locales.In(tc.lang)
			var opts mygo.MessageOptions
			download := showWebViewError(tc.goos, msgs, func(o mygo.MessageOptions) (mygo.MessageResult, error) {
				opts = o
				return mygo.MessageResult{Button: tc.button}, tc.err
			})
			if download != tc.wantDownload {
				t.Errorf("download = %v, want %v", download, tc.wantDownload)
			}
			if opts.Type != mygo.MessageError || opts.Message != msgs.WebViewMissingTitle() || opts.Detail == "" {
				t.Errorf("unexpected dialog: %+v", opts)
			}
			buttons := []string{msgs.Quit()}
			switch tc.goos {
			case "windows":
				buttons = []string{msgs.WebViewMissingDownload(), msgs.Quit()}
				if !strings.Contains(opts.Detail, "WebView2") || !strings.Contains(opts.Detail, webView2DownloadURL) {
					t.Errorf("missing runtime or download URL: %q", opts.Detail)
				}
			case "linux":
				if !strings.Contains(opts.Detail, "WebKitGTK") {
					t.Errorf("missing WebKitGTK hint: %q", opts.Detail)
				}
			}
			if !slices.Equal(opts.Buttons, buttons) || opts.CancelButton != len(buttons)-1 {
				t.Errorf("buttons = %v, cancel = %d, want %v with Quit as cancel", opts.Buttons, opts.CancelButton, buttons)
			}
		})
	}
}

type fakeWindow struct {
	shown     int
	focused   int
	restored  int
	minimized bool
	destroyed bool
	order     []string
}

func (f *fakeWindow) Show() {
	f.shown++
	f.order = append(f.order, "show")
}

func (f *fakeWindow) Focus() {
	f.focused++
	f.order = append(f.order, "focus")
}

func (f *fakeWindow) Restore() {
	f.restored++
	f.minimized = false
	f.order = append(f.order, "restore")
}

func (f *fakeWindow) IsMinimized() bool { return f.minimized }
func (f *fakeWindow) IsDestroyed() bool { return f.destroyed }

func TestShowWindowExplicitHandle(t *testing.T) {
	appFocus := 0
	live := &fakeWindow{}
	showWindow(live, func() { appFocus++ })
	if live.restored != 0 || live.shown != 1 || live.focused != 1 || appFocus != 1 {
		t.Fatalf("live window = %+v, appFocus=%d", live, appFocus)
	}

	minimized := &fakeWindow{minimized: true}
	showWindow(minimized, func() { appFocus++ })
	if minimized.restored != 1 || minimized.shown != 1 || minimized.focused != 1 || appFocus != 2 {
		t.Fatalf("minimized window = %+v, appFocus=%d", minimized, appFocus)
	}
	if wantOrder := []string{"restore", "show", "focus"}; !slices.Equal(minimized.order, wantOrder) {
		t.Fatalf("minimized restore order = %v, want %v", minimized.order, wantOrder)
	}

	destroyed := &fakeWindow{destroyed: true, minimized: true}
	showWindow(destroyed, func() { appFocus++ })
	if destroyed.restored != 0 || destroyed.shown != 0 || destroyed.focused != 0 || appFocus != 3 {
		t.Fatalf("destroyed window should not be shown/focused/restored: %+v, appFocus=%d", destroyed, appFocus)
	}

	showWindow(nil, func() { appFocus++ })
	if appFocus != 4 {
		t.Fatalf("nil window should still invoke appFocus, got %d", appFocus)
	}

	// Empty mainWindowSlot returns typed (*mygo.Window)(nil); showWith must not panic.
	var emptySlot mainWindowSlot
	emptySlot.showWith(func() { appFocus++ })
	if appFocus != 5 {
		t.Fatalf("empty mainWindowSlot should invoke appFocus without panic, got %d", appFocus)
	}
}

func TestActivateWindow(t *testing.T) {
	appFocus := 0
	focusApp := func() { appFocus++ }

	hiddenOrMinimized := &fakeWindow{minimized: true}
	activateWindow(false, hiddenOrMinimized, focusApp)
	if hiddenOrMinimized.restored != 1 || hiddenOrMinimized.shown != 1 || hiddenOrMinimized.focused != 1 || appFocus != 1 {
		t.Fatalf("activate should restore+show+focus main window: %+v, appFocus=%d", hiddenOrMinimized, appFocus)
	}

	// Quitting must never resurrect the main window or focus the app.
	quittingWin := &fakeWindow{}
	activateWindow(true, quittingWin, focusApp)
	if quittingWin.shown != 0 || quittingWin.focused != 0 || appFocus != 1 {
		t.Fatalf("activate during quit must be a no-op: %+v, appFocus=%d", quittingWin, appFocus)
	}

	// Destroyed or empty mainWindowSlot must be a safe no-op without focusing.
	destroyed := &fakeWindow{destroyed: true}
	activateWindow(false, destroyed, focusApp)
	var emptySlot mainWindowSlot
	emptySlot.activateWith(false, focusApp)
	if destroyed.shown != 0 || appFocus != 1 {
		t.Fatalf("activate with destroyed/nil window must not focus: %+v, appFocus=%d", destroyed, appFocus)
	}
}

func TestBuildMenuBarItems(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := app.New(st, nil)
	defer app.Close(svc)

	hasRole := func(items []*mygo.MenuItem, role mygo.MenuRole) bool {
		for _, it := range items {
			if it.Role == role {
				return true
			}
		}
		return false
	}

	showCalls := 0
	darwinMenus := buildMenuBarItems("darwin", "Radio Desktop", &mygo.MenuItem{Label: "Check for Updates"}, svc, func() { showCalls++ })
	appSub := darwinMenus[0].Submenu
	for _, role := range []mygo.MenuRole{mygo.RoleAbout, mygo.RoleHide, mygo.RoleHideOthers, mygo.RoleUnhide, mygo.RoleQuit} {
		if !hasRole(appSub, role) {
			t.Errorf("darwin app menu missing role %q", role)
		}
	}
	fileSub := darwinMenus[1].Submenu
	if !hasRole(fileSub, mygo.RoleClose) {
		t.Errorf("darwin file menu missing RoleClose")
	}
	winSub := darwinMenus[len(darwinMenus)-1].Submenu
	for _, role := range []mygo.MenuRole{mygo.RoleMinimize, mygo.RoleZoom, mygo.RoleFront} {
		if !hasRole(winSub, role) {
			t.Errorf("darwin window menu missing role %q", role)
		}
	}
	var showItem *mygo.MenuItem
	for _, it := range winSub {
		if it.Label == locales.ShowWindow() {
			showItem = it
			break
		}
	}
	if showItem == nil || showItem.Accelerator != "Cmd+0" || showItem.Click == nil {
		t.Fatalf("darwin window menu missing ShowWindow Cmd+0 item: %+v", showItem)
	}
	showItem.Click(showItem, nil)
	if showCalls != 1 {
		t.Fatalf("ShowWindow menu click calls = %d, want 1", showCalls)
	}

	linuxMenus := buildMenuBarItems("linux", "Radio Desktop", &mygo.MenuItem{Label: "Check for Updates"}, svc, func() {})
	linuxAppSub := linuxMenus[0].Submenu
	for _, role := range []mygo.MenuRole{mygo.RoleHide, mygo.RoleHideOthers, mygo.RoleUnhide} {
		if hasRole(linuxAppSub, role) {
			t.Errorf("linux app menu should not include macOS-only role %q", role)
		}
	}
	if !hasRole(linuxMenus[1].Submenu, mygo.RoleClose) {
		t.Errorf("linux file menu missing RoleClose")
	}
	linuxWinSub := linuxMenus[len(linuxMenus)-1].Submenu
	if hasRole(linuxWinSub, mygo.RoleFront) {
		t.Errorf("linux window menu should not include macOS RoleFront")
	}
}

func TestBuildTrayAndDockMenuItems(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := app.New(st, nil)
	defer app.Close(svc)

	trayShowCalls := 0
	trayItems := buildTrayMenuItems(svc, func() { trayShowCalls++ })
	if len(trayItems) < 3 {
		t.Fatalf("expected tray items, got %d", len(trayItems))
	}
	if trayItems[0].Label != locales.ShowWindow() || trayItems[1].Label != locales.Settings() {
		t.Fatalf("tray menu should put ShowWindow first then Settings, got %q, %q", trayItems[0].Label, trayItems[1].Label)
	}
	trayItems[0].Click(trayItems[0], nil)
	if trayShowCalls != 1 {
		t.Fatalf("tray ShowWindow click calls = %d, want 1", trayShowCalls)
	}
	if last := trayItems[len(trayItems)-1]; last.Label != locales.Quit() {
		t.Fatalf("tray menu should end with Quit, got %q", last.Label)
	}

	dockShowCalls := 0
	dockItems := buildDockMenuItems(svc, func() { dockShowCalls++ })
	if len(dockItems) == 0 || dockItems[0].Label != locales.ShowWindow() {
		t.Fatalf("dock menu should put ShowWindow first, got %+v", dockItems)
	}
	dockItems[0].Click(dockItems[0], nil)
	if dockShowCalls != 1 {
		t.Fatalf("dock ShowWindow click calls = %d, want 1", dockShowCalls)
	}
	for _, it := range dockItems {
		if it.Label == locales.Quit() || it.Role == mygo.RoleQuit {
			t.Fatalf("dock menu must not duplicate macOS standard Quit item: %+v", it)
		}
	}
}

func TestDispatchEarlyBypassesSingleInstanceLock(t *testing.T) {
	guiCalls := 0
	fakeGUI := func() error {
		guiCalls++
		return nil
	}

	for _, args := range [][]string{
		{"radio-desktop", "ctl", "--help"},
		{"/usr/bin/radioctl", "--help"},
		{"radio-desktop", "mcp", "--help"},
	} {
		code, handled := dispatchEarly(args, fakeGUI)
		if !handled || code != 0 {
			t.Fatalf("dispatchEarly(%v) = (%d, %v), want (0, true)", args, code, handled)
		}
	}
	if guiCalls != 0 {
		t.Fatalf("expected 0 GUI/lock invocations, got %d", guiCalls)
	}

	if _, handled := dispatchEarly([]string{"radio-desktop"}, fakeGUI); handled {
		t.Fatal("normal GUI launch must not be intercepted by dispatchEarly")
	}
}
