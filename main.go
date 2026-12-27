// radio-desktop is an internet radio player for the desktop, the mygo
// sibling of radio-cli: Go manages the catalog (Radio Browser sync into
// SQLite), favorites, history, the ICY metadata sidecar and the system's
// Now Playing, while the webview frontend plays the stream with an
// <audio> element.
package main

import (
	_ "embed"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/fetch"
	"github.com/egoist/mygo/plugins/updater"

	"radio-desktop/internal/app"
	"radio-desktop/internal/audio"
	"radio-desktop/internal/control"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
	"radio-desktop/locales"
)

//go:embed resources/tray.png
var trayIconPNG []byte

//go:embed resources/tray-template.png
var trayTemplatePNG []byte

func main() {
	if code, handled := dispatchEarly(os.Args, runMainApp); handled {
		os.Exit(code)
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func runMainApp() error {
	return run()
}

// dispatchEarly intercepts non-GUI subcommands (speech worker, ctl, mcp, and
// radioctl symlink invocations) before RequestSingleInstanceLock(), audio
// isolation, SQLite open, or WebView initialization.
func dispatchEarly(args []string, _ func() error) (int, bool) {
	if len(args) >= 2 && args[1] == speech.WorkerFlag {
		return speech.RunWorkerMain(args[2:]), true
	}
	mode, rest := control.ShouldDispatch(args)
	switch mode {
	case control.DispatchCTL:
		return control.RunCLI(rest, control.CLIOptions{}), true
	case control.DispatchMCP:
		return control.RunMCP(rest, control.MCPOptions{}), true
	default:
		return 0, false
	}
}

func controlIdentity() control.Identity {
	id := control.DefaultIdentity()
	if name := mygo.App.Name(); name != "" {
		id.Name = name
	}
	if !mygo.App.IsPackaged() && os.Getenv("MYGO_DEV") != "" {
		id.Identifier += ".dev"
	}
	return id
}

func run() error {
	if !mygo.App.RequestSingleInstanceLock() {
		return nil // a second launch forwarded to the running instance
	}
	// Binding generation runs main without opening a WebView and must work
	// on build machines that have no native audio libraries installed.
	if os.Getenv("MYGO_GENERATE") == "" {
		if err := audio.Prepare(); err != nil {
			log.Printf("audio isolation disabled: %v", err)
		}
	}

	dataDir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	svc := app.New(st, nil)
	network, err := app.StartNetwork(svc)
	if err != nil {
		app.Close(svc)
		return err
	}
	app.ConfigurePodcasts(svc, dataDir)
	defer network.Close()
	defer app.Close(svc) // wait before closing network and SQLite

	var ctlServer *control.Server
	if os.Getenv("MYGO_GENERATE") == "" {
		if tr, err := control.ResolveDefaultTransport(controlIdentity(), os.Stderr); err != nil {
			log.Printf("control ipc resolve: %v", err)
		} else {
			srv := control.NewServer(tr, app.ControlBackend(svc), app.ControlExtendedHandler(svc))
			if err := srv.Start(); err != nil {
				log.Printf("control ipc start: %v", err)
			} else {
				ctlServer = srv
				defer ctlServer.Close()
			}
		}
	}
	mygo.Bind(svc)
	// HLS manifests, segments and keys use Go's HTTP client, including
	// streams whose servers do not provide browser CORS headers.
	mygo.Use(fetch.New(fetch.Options{Client: &http.Client{Transport: network.Transport}}))
	// Route auto-update manifest and archive requests through the app's proxy policy.
	mygo.Updater.SetHTTPClient(&http.Client{Transport: network.Transport})
	mygo.Use(updater.Plugin)
	app.ConfigureUpdater(svc, pluginUpdater{})

	// Register OnOpenURL before App.Run() (not inside WhenReady) so MyGo
	// delivers cold-start launch-argument URLs, and reveal the main window
	// directly because macOS Apple Events do not fire OnSecondInstance.
	mygo.App.OnOpenURL(func(rawURL string) {
		if app.EnqueueDeepLink(svc, rawURL) {
			mygo.RunOnMain(showMainWindow)
		}
	})

	mygo.App.WhenReady(func() {
		applySettings := func(v app.Settings) {
			language := v.Language
			if language == "system" {
				language = ""
			}
			mygo.App.SetLocale(language)
			mygo.Theme.SetSource(mygo.ThemeSource(v.Appearance))
		}
		bindSettings(svc, applySettings, mygo.RunOnMain)
		// NewWindow panics without a WebView. Use a native dialog before
		// starting any UI that would keep the app running.
		if !mygo.WebViewAvailable() {
			if showWebViewError(runtime.GOOS, locales.In(mygo.App.Locale()), mygo.Dialog.Message) {
				if err := mygo.Shell.OpenExternal(webView2DownloadURL); err != nil {
					log.Printf("open WebView2 download page: %v", err)
				}
			}
			mygo.App.Quit()
			return
		}
		app.WatchPlaybackRecovery()
		var tray *mygo.Tray
		keepRunning := app.NewKeepRunningController(mygo.Power.KeepRunning)
		keepAwake := app.NewKeepDisplayAwakeController(mygo.Power.KeepAwake)
		overlayCtrl := app.NewCaptionOverlayController(showMainWindow, func() error {
			return svc.CaptionOverlayCommand("close", 0)
		})
		shortcutMgr := app.NewOverlayShortcutManager(mygo.GlobalShortcut.Register, mygo.GlobalShortcut.Unregister)
		app.ConfigureCaptionOverlay(svc, overlayCtrl)
		syncKeepRunning := func() { keepRunning.Sync(app.ShouldKeepRunning(svc)) }
		syncOverlay := func(v app.Settings) {
			overlayCtrl.Sync(v.CaptionOverlayEnabled, v.CaptionOverlayLocked)
			shortcutMgr.Sync(
				v.CaptionOverlayToggleShortcut,
				v.CaptionOverlayLockShortcut,
				func() { _ = svc.CaptionOverlayCommand("toggleOverlay", 0) },
				func() { _ = svc.CaptionOverlayCommand("toggleLock", 0) },
			)
		}
		// Wire host callbacks and tray before creating the window so bound
		// service goroutines never race on callback fields.
		setMenuBar(svc)
		tray = newTray(svc)
		syncMenus := func() {
			syncTray(tray, svc)
			syncDockMenu(svc)
		}
		svc.OnPowerStateChange = func() { mygo.RunOnMain(syncKeepRunning) }
		svc.OnZenKeepAwakeChange = func(active bool) { mygo.RunOnMain(func() { keepAwake.Sync(active) }) }
		svc.OnUIStateChange = func() { mygo.RunOnMain(syncMenus) }
		mygo.App.OnLocaleChanged(func(string) { setMenuBar(svc); syncMenus() })
		mygo.Screen.OnDisplaysChanged(func() { mygo.RunOnMain(overlayCtrl.ClampToDisplays) })
		prevSettingsChange := svc.OnSettingsChange
		svc.OnSettingsChange = func(v app.Settings) {
			if prevSettingsChange != nil {
				prevSettingsChange(v)
			}
			mygo.RunOnMain(func() {
				latest := svc.GetSettings()
				syncOverlay(latest)
				setMenuBar(svc)
				syncMenus()
			})
		}
		syncOverlay(svc.GetSettings())

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "Radio Desktop",
			Width:     1000,
			Height:    680,
			MinWidth:  840,
			MinHeight: 560,
			// Keep native controls even when the window manager draws no title bar.
			TitleBarStyle:   mygo.TitleBarHidden,
			TitleBarHeight:  40,
			BackgroundColor: "light-dark(#f6f7f9, #0f1115)",
			StateKey:        "main",
			URL:             "/",
			Page: mygo.PageOptions{
				Autoplay:             mygo.AutoplayAllow,
				BackgroundThrottling: mygo.ThrottlingOff,
			},
		})
		mainWindow.Set(win)
		win.OnClosed(func() { mainWindow.Clear(win) })

		// Closing the window keeps the radio playing from the tray — but
		// a quit (tray 退出, Cmd+Q, OS logout/shutdown) must not be vetoed
		// by that handler, or the app can never exit. OnBeforeQuit arms
		// the escape hatch; OnQuitCanceled disarms it if a quit is
		// canceled; OnWillQuit begins shutting down once windows have
		// closed. When the OS ends the session (SessionEnding), cancel
		// background work immediately and flush shutdown synchronously in
		// OnQuit before the OS terminates the process.
		quitting := false
		sessionEnding := false
		mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
			quitting = true
			shortcutMgr.UnregisterAll()
			overlayCtrl.Destroy()
			if e != nil && e.SessionEnding {
				sessionEnding = true
				keepRunning.Sync(false)
				keepAwake.Sync(false)
				app.BeginShutdown(svc)
			}
		})
		mygo.App.OnQuitCanceled(func() {
			quitting = false
		})
		mygo.App.OnWillQuit(func(e *mygo.QuitEvent) {
			if e != nil && e.SessionEnding {
				sessionEnding = true
			}
			keepRunning.Sync(false)
			keepAwake.Sync(false)
			if ctlServer != nil {
				ctlServer.Close()
			}
			app.BeginShutdown(svc)
		})
		mygo.App.OnQuit(func() {
			keepRunning.Sync(false)
			keepAwake.Sync(false)
			if sessionEnding {
				app.Close(svc)
			}
		})
		win.OnClose(func(e *mygo.CloseEvent) {
			if quitting {
				return
			}
			if svc.GetSettings().CloseBehavior == "quit" || tray == nil {
				e.PreventDefault()
				mygo.App.Quit()
				return
			}
			e.PreventDefault()
			win.Hide()
		})

		if runtime.GOOS == "darwin" {
			// Ignore hasVisibleWindows: a visible desktop caption overlay or
			// minimized main window counts as visible in AppKit, so always
			// check the explicit mainWindow handle instead.
			mygo.App.OnActivate(func(_ bool) {
				mainWindow.activateWith(quitting, mygo.App.Focus)
			})
		}
		mygo.App.OnSecondInstance(func([]string, string) { showMainWindow() })
		syncKeepRunning()
		syncMenus()

		app.StartPodcasts(svc)
		app.StartStationSources(svc)
		app.StartupSync(svc)
	})

	return mygo.App.Run()
}

type focusableWindow interface {
	Show()
	Focus()
	Restore()
	IsMinimized() bool
	IsDestroyed() bool
}

type mainWindowSlot struct {
	mu  sync.RWMutex
	win *mygo.Window
}

func (m *mainWindowSlot) Set(w *mygo.Window) {
	m.mu.Lock()
	m.win = w
	m.mu.Unlock()
}

func (m *mainWindowSlot) Clear(w *mygo.Window) {
	m.mu.Lock()
	if m.win == w {
		m.win = nil
	}
	m.mu.Unlock()
}

func (m *mainWindowSlot) Get() *mygo.Window {
	m.mu.RLock()
	w := m.win
	m.mu.RUnlock()
	if w == nil || w.IsDestroyed() {
		return nil
	}
	return w
}

func (m *mainWindowSlot) showWith(focusApp func()) {
	var w focusableWindow
	if win := m.Get(); win != nil {
		w = win
	}
	showWindow(w, focusApp)
}

func (m *mainWindowSlot) activateWith(quitting bool, focusApp func()) {
	var w focusableWindow
	if win := m.Get(); win != nil {
		w = win
	}
	activateWindow(quitting, w, focusApp)
}

func activateWindow(quitting bool, w focusableWindow, focusApp func()) {
	if quitting || w == nil || w.IsDestroyed() {
		return
	}
	showWindow(w, focusApp)
}

var mainWindow mainWindowSlot

// showMainWindow also reveals a hidden or natively minimized window:
// App.Focus alone only activates a visible window on some platforms, and
// Show on macOS does not deminiaturize a minimized window. Using an explicit
// main-window handle avoids relying on mygo.Windows()[0] when secondary
// windows (such as the caption overlay) exist.
func showMainWindow() {
	mainWindow.showWith(mygo.App.Focus)
}

func showWindow(w focusableWindow, focusApp func()) {
	if w != nil && !w.IsDestroyed() {
		if w.IsMinimized() {
			w.Restore()
		}
		w.Show()
		w.Focus()
	}
	if focusApp != nil {
		focusApp()
	}
}

// ui sends an app action to the frontend, which owns the audio element
// and the dialogs.
func ui(action string) func(*mygo.MenuItem, *mygo.Window) {
	return func(*mygo.MenuItem, *mygo.Window) {
		if action == "settings" || action == "add" || action == "playURL" || action == "zen" || action == "openSubtitles" {
			showMainWindow()
		}
		if err := app.EventUICommand.Broadcast(action); err != nil {
			log.Printf("ui command: %v", err)
		}
	}
}

// setMenuBar gives the app its menu bar with the edit roles
// WebKit's text fields need for their keyboard shortcuts.
func setMenuBar(svc *app.Service) {
	mygo.App.SetMenu(mygo.NewMenu(buildMenuBarItems(runtime.GOOS, mygo.App.Name(), updater.MenuItem(), svc, showMainWindow)))
}

func buildMenuBarItems(goos, name string, updateItem *mygo.MenuItem, svc *app.Service, onShowMain func()) []*mygo.MenuItem {
	appSubmenu := []*mygo.MenuItem{
		{Role: mygo.RoleAbout},
	}
	if updateItem != nil {
		appSubmenu = append(appSubmenu, updateItem)
	}
	appSubmenu = append(appSubmenu,
		mygo.Separator(),
		&mygo.MenuItem{Label: locales.Settings(), Accelerator: "CmdOrCtrl+,", Click: ui("settings")},
	)
	if goos == "darwin" {
		appSubmenu = append(appSubmenu,
			mygo.Separator(),
			&mygo.MenuItem{Role: mygo.RoleHide},
			&mygo.MenuItem{Role: mygo.RoleHideOthers},
			&mygo.MenuItem{Role: mygo.RoleUnhide},
		)
	}
	appSubmenu = append(appSubmenu,
		mygo.Separator(),
		&mygo.MenuItem{Role: mygo.RoleQuit},
	)

	var windowMenu []*mygo.MenuItem
	if goos == "darwin" {
		windowMenu = []*mygo.MenuItem{
			{Role: mygo.RoleMinimize},
			{Role: mygo.RoleZoom},
			mygo.Separator(),
			{Label: locales.ShowWindow(), Accelerator: "Cmd+0", Click: func(*mygo.MenuItem, *mygo.Window) { onShowMain() }},
			mygo.Separator(),
			{Role: mygo.RoleFront},
		}
	} else {
		windowMenu = []*mygo.MenuItem{{Role: mygo.RoleMinimize}}
	}
	return []*mygo.MenuItem{
		{Label: name, Submenu: appSubmenu},
		{Label: locales.MenuFile(), Submenu: []*mygo.MenuItem{
			{Label: locales.MenuAdd(), Accelerator: "CmdOrCtrl+N", Click: ui("add")},
			{Label: locales.MenuURL(), Accelerator: "CmdOrCtrl+L", Click: ui("playURL")},
			mygo.Separator(),
			{Role: mygo.RoleClose},
		}},
		{Label: locales.MenuEdit(), Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleUndo},
			{Role: mygo.RoleRedo},
			mygo.Separator(),
			{Role: mygo.RoleCut},
			{Role: mygo.RoleCopy},
			{Role: mygo.RolePaste},
			{Role: mygo.RoleSelectAll},
		}},
		{Label: locales.MenuControl(), Submenu: []*mygo.MenuItem{
			{Label: locales.Toggle(), Click: ui("toggle")},
			{Label: locales.Random(), Click: ui("random")},
			{Label: locales.ToggleFavorite(), Click: ui("favorite")},
			mygo.Separator(),
			{Label: locales.Stop(), Click: ui("stop")},
		}},
		{Label: locales.MenuView(), Submenu: []*mygo.MenuItem{
			{Label: locales.ZenMode(), Click: ui("zen")},
			mygo.Separator(),
			{
				Label: locales.DesktopCaptions(),
				Click: func(*mygo.MenuItem, *mygo.Window) { _ = svc.CaptionOverlayCommand("toggleOverlay", 0) },
			},
			{
				Label: locales.DesktopCaptionsLock(),
				Click: func(*mygo.MenuItem, *mygo.Window) { _ = svc.CaptionOverlayCommand("toggleLock", 0) },
			},
		}},
		{Label: locales.MenuWindow(), Submenu: windowMenu},
	}
}

// newTray adds the menu-bar icon whose menu mirrors what plays.
func newTray(svc *app.Service) *mygo.Tray {
	icon, template := trayIconPNG, false
	if runtime.GOOS == "darwin" {
		icon, template = trayTemplatePNG, true
	}
	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:             "main",
		Icon:           icon,
		IconIsTemplate: template,
		ToolTip:        "Radio Desktop",
	})
	if err != nil {
		log.Printf("tray: %v", err)
		return nil
	}
	return tray
}

func buildPlaybackMenuItems(svc *app.Service) []*mygo.MenuItem {
	if station := app.CurrentStationName(svc); station != "" {
		playPause := locales.Play()
		if app.PlayingNow(svc) {
			playPause = locales.Pause()
		}
		fav := locales.FavoriteCurrent()
		if app.CurrentFavorite(svc) {
			fav = locales.UnfavoriteCurrent()
		}
		return []*mygo.MenuItem{
			{Label: playPause + " · " + station, Click: ui("toggle")},
			{Label: locales.Random(), Click: ui("random")},
			{Label: fav, Click: ui("favorite")},
		}
	}
	return []*mygo.MenuItem{{Label: locales.RandomStart(), Click: ui("random")}}
}

func buildTrayMenuItems(svc *app.Service, onShowMain func()) []*mygo.MenuItem {
	items := []*mygo.MenuItem{
		{Label: locales.ShowWindow(), Click: func(*mygo.MenuItem, *mygo.Window) { onShowMain() }},
		{Label: locales.Settings(), Click: ui("settings")},
		mygo.Separator(),
	}
	items = append(items, buildPlaybackMenuItems(svc)...)
	st := svc.GetSettings()
	overlayLabel := locales.DesktopCaptionsShow()
	if st.CaptionOverlayEnabled {
		overlayLabel = locales.DesktopCaptionsHide()
	}
	lockLabel := locales.DesktopCaptionsLock()
	if st.CaptionOverlayLocked {
		lockLabel = locales.DesktopCaptionsUnlock()
	}
	return append(items,
		mygo.Separator(),
		&mygo.MenuItem{Label: overlayLabel, Click: func(*mygo.MenuItem, *mygo.Window) { _ = svc.CaptionOverlayCommand("toggleOverlay", 0) }},
		&mygo.MenuItem{Label: lockLabel, Click: func(*mygo.MenuItem, *mygo.Window) { _ = svc.CaptionOverlayCommand("toggleLock", 0) }},
		mygo.Separator(),
		&mygo.MenuItem{Label: locales.Quit(), Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	)
}

func buildDockMenuItems(svc *app.Service, onShowMain func()) []*mygo.MenuItem {
	items := []*mygo.MenuItem{
		{Label: locales.ShowWindow(), Click: func(*mygo.MenuItem, *mygo.Window) { onShowMain() }},
		mygo.Separator(),
	}
	items = append(items, buildPlaybackMenuItems(svc)...)
	overlayLabel := locales.DesktopCaptionsShow()
	if svc.GetSettings().CaptionOverlayEnabled {
		overlayLabel = locales.DesktopCaptionsHide()
	}
	return append(items,
		mygo.Separator(),
		&mygo.MenuItem{Label: overlayLabel, Click: func(*mygo.MenuItem, *mygo.Window) { _ = svc.CaptionOverlayCommand("toggleOverlay", 0) }},
	)
}

// syncDockMenu keeps the macOS Dock icon context menu aligned with playback
// and locale changes. macOS appends standard items (including Quit) itself.
func syncDockMenu(svc *app.Service) {
	if runtime.GOOS != "darwin" {
		return
	}
	mygo.App.Dock.SetMenu(mygo.NewMenu(buildDockMenuItems(svc, showMainWindow)))
}

// syncTray rebuilds the tray's menu and title as playback changes.
func syncTray(tray *mygo.Tray, svc *app.Service) {
	if tray == nil {
		return
	}
	tray.SetMenu(mygo.NewMenu(buildTrayMenuItems(svc, showMainWindow)))

	// The station's name rides next to the icon on macOS.
	title := ""
	if app.PlayingNow(svc) {
		title = app.CurrentStationName(svc)
	}
	tray.SetTitle(title)
}

func bindSettings(svc *app.Service, apply func(app.Settings), runOnMain func(func())) {
	apply(svc.GetSettings())
	svc.OnSettingsChange = func(app.Settings) {
		runOnMain(func() { apply(svc.GetSettings()) })
	}
}

const webView2DownloadURL = "https://developer.microsoft.com/microsoft-edge/webview2/"

// showWebViewError reports whether the user requested the download page.
func showWebViewError(goos string, msgs locales.Messages, show func(mygo.MessageOptions) (mygo.MessageResult, error)) bool {
	opts := mygo.MessageOptions{
		Type:    mygo.MessageError,
		Title:   "Radio Desktop",
		Message: msgs.WebViewMissingTitle(),
		Buttons: []string{msgs.Quit()},
	}
	switch goos {
	case "windows":
		opts.Detail = msgs.WebViewMissingWindowsDetail(webView2DownloadURL)
		opts.Buttons = []string{msgs.WebViewMissingDownload(), msgs.Quit()}
		opts.CancelButton = 1 // Escape and closing the dialog must never open a browser.
	case "linux":
		opts.Detail = msgs.WebViewMissingLinuxDetail()
	default:
		opts.Detail = msgs.WebViewMissingOtherDetail()
	}
	result, err := show(opts)
	if err != nil {
		log.Printf("show WebView error: %v", err)
		return false
	}
	return goos == "windows" && result.Button == 0
}

type pluginUpdater struct{}

func (pluginUpdater) Version() string           { return mygo.App.Version() }
func (pluginUpdater) Enabled() bool             { return mygo.Updater.Enabled() }
func (pluginUpdater) AutomaticChecks() bool     { return updater.AutomaticChecks() }
func (pluginUpdater) SetAutomaticChecks(v bool) { updater.SetAutomaticChecks(v) }
func (pluginUpdater) AutomaticDownloads() bool  { return updater.AutomaticDownloads() }
func (pluginUpdater) SetAutomaticDownloads(v bool) {
	updater.SetAutomaticDownloads(v)
}
func (pluginUpdater) LastCheck() time.Time         { return updater.LastCheck() }
func (pluginUpdater) AvailableVersion() string     { return updater.AvailableVersion() }
func (pluginUpdater) CheckForUpdates()             { updater.CheckForUpdates() }
func (pluginUpdater) OnChange(fn func()) func()    { return updater.OnChange(fn) }
func (pluginUpdater) OnInstalled(fn func()) func() { return updater.OnInstalled(fn) }
