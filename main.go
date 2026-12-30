// radio-desktop is an internet radio and podcast player for the desktop.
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

func runMainApp() error { return run() }

// dispatchEarly intercepts non-GUI subcommands before single-instance lock or GUI init.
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
		return nil
	}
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
	defer app.Close(svc)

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
	mygo.Use(fetch.New(fetch.Options{Client: &http.Client{Transport: network.Transport}}))
	mygo.Updater.SetHTTPClient(&http.Client{Transport: network.Transport})
	mygo.Use(updater.Plugin)
	app.ConfigureUpdater(svc, pluginUpdater{})

	mygo.App.OnOpenURL(func(rawURL string) {
		if app.EnqueueDeepLink(svc, rawURL) {
			mygo.RunOnMain(showMainWindow)
		}
	})

	mygo.App.WhenReady(func() {
		applyAppPrefs := func(v app.Settings) {
			lang := v.Language
			if lang == "system" {
				lang = ""
			}
			mygo.App.SetLocale(lang)
			mygo.Theme.SetSource(mygo.ThemeSource(v.Appearance))
		}
		applyAppPrefs(svc.GetSettings())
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
		keepRunning := app.NewKeepRunningController(mygo.Power.KeepRunning)
		keepAwake := app.NewKeepDisplayAwakeController(mygo.Power.KeepAwake)
		overlayCtrl := app.NewCaptionOverlayController(showMainWindow, func() error {
			return svc.CaptionOverlayCommand("close", 0)
		})
		shortcutMgr := app.NewOverlayShortcutManager(mygo.GlobalShortcut.Register, mygo.GlobalShortcut.Unregister)
		app.ConfigureCaptionOverlay(svc, overlayCtrl)

		tray := newTray()
		syncKeepRunning := func() { keepRunning.Sync(app.ShouldKeepRunning(svc)) }
		syncMenus := func() {
			syncTray(tray, svc)
			syncDockMenu(svc)
		}
		syncOverlay := func(v app.Settings) {
			overlayCtrl.Sync(v.CaptionOverlayEnabled, v.CaptionOverlayLocked)
			shortcutMgr.Sync(
				v.CaptionOverlayToggleShortcut, v.CaptionOverlayLockShortcut,
				func() { _ = svc.CaptionOverlayCommand("toggleOverlay", 0) },
				func() { _ = svc.CaptionOverlayCommand("toggleLock", 0) },
			)
		}

		type menuKey struct {
			lang         string
			open, locked bool
		}
		toMenuKey := func(v app.Settings) menuKey {
			return menuKey{v.Language, v.CaptionOverlayEnabled, v.CaptionOverlayLocked}
		}
		initial := svc.GetSettings()
		lastMenu := toMenuKey(initial)

		menuRebuilt := false
		svc.OnPowerStateChange = func() { mygo.RunOnMain(syncKeepRunning) }
		svc.OnZenKeepAwakeChange = func(active bool) { mygo.RunOnMain(func() { keepAwake.Sync(active) }) }
		svc.OnUIStateChange = func() { mygo.RunOnMain(syncMenus) }
		mygo.App.OnLocaleChanged(func(string) { menuRebuilt = true; setMenuBar(svc); syncMenus() })
		mygo.Screen.OnDisplaysChanged(func() { mygo.RunOnMain(overlayCtrl.ClampToDisplays) })

		svc.OnSettingsChange = func(app.Settings) {
			mygo.RunOnMain(func() {
				latest := svc.GetSettings()
				menuRebuilt = false
				applyAppPrefs(latest)
				syncOverlay(latest)
				if cur := toMenuKey(latest); cur != lastMenu {
					lastMenu = cur
					if !menuRebuilt {
						setMenuBar(svc)
						syncMenus()
					}
				}
			})
		}

		setMenuBar(svc)
		syncMenus()
		syncOverlay(initial)

		win := mygo.NewWindow(mygo.WindowOptions{
			Title: "Radio Desktop", Width: 1000, Height: 680, MinWidth: 840, MinHeight: 560,
			TitleBarStyle: mygo.TitleBarHidden, TitleBarHeight: 40,
			BackgroundColor: "light-dark(#f6f7f9, #0f1115)", StateKey: "main", URL: "/",
			Page: mygo.PageOptions{Autoplay: mygo.AutoplayAllow, BackgroundThrottling: mygo.ThrottlingOff},
		})
		mainWindow.Set(win)
		win.OnClosed(func() { mainWindow.Clear(win) })

		quitting, sessionEnding := false, false
		stopPower := func() { keepRunning.Sync(false); keepAwake.Sync(false) }
		mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
			quitting = true
			shortcutMgr.UnregisterAll()
			overlayCtrl.Destroy()
			if e != nil && e.SessionEnding {
				sessionEnding = true
				stopPower()
				app.BeginShutdown(svc)
			}
		})
		mygo.App.OnQuitCanceled(func() { quitting = false })
		mygo.App.OnWillQuit(func(e *mygo.QuitEvent) {
			if e != nil && e.SessionEnding {
				sessionEnding = true
			}
			stopPower()
			if ctlServer != nil {
				ctlServer.Close()
			}
			app.BeginShutdown(svc)
		})
		mygo.App.OnQuit(func() {
			stopPower()
			if sessionEnding {
				app.Close(svc)
			}
		})
		win.OnClose(func(e *mygo.CloseEvent) {
			if quitting {
				return
			}
			e.PreventDefault()
			if svc.GetSettings().CloseBehavior == "quit" || tray == nil {
				mygo.App.Quit()
				return
			}
			win.Hide()
		})
		if runtime.GOOS == "darwin" {
			mygo.App.OnActivate(func(_ bool) { mainWindow.activateWith(quitting, mygo.App.Focus) })
		}
		mygo.App.OnSecondInstance(func([]string, string) { showMainWindow() })
		syncKeepRunning()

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

func (m *mainWindowSlot) Set(w *mygo.Window) { m.mu.Lock(); m.win = w; m.mu.Unlock() }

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

func (m *mainWindowSlot) focusable() focusableWindow {
	if w := m.Get(); w != nil {
		return w
	}
	return nil
}

func (m *mainWindowSlot) showWith(focusApp func()) { showWindow(m.focusable(), focusApp) }
func (m *mainWindowSlot) activateWith(quitting bool, focusApp func()) {
	activateWindow(quitting, m.focusable(), focusApp)
}

func activateWindow(quitting bool, w focusableWindow, focusApp func()) {
	if !quitting && w != nil && !w.IsDestroyed() {
		showWindow(w, focusApp)
	}
}

var mainWindow mainWindowSlot

func showMainWindow() { mainWindow.showWith(mygo.App.Focus) }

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

func ui(action string) func(*mygo.MenuItem, *mygo.Window) {
	return func(*mygo.MenuItem, *mygo.Window) {
		switch action {
		case "settings", "add", "playURL", "zen", "openSubtitles":
			showMainWindow()
		}
		if err := app.EventUICommand.Broadcast(action); err != nil {
			log.Printf("ui command: %v", err)
		}
	}
}

func setMenuBar(svc *app.Service) {
	mygo.App.SetMenu(mygo.NewMenu(buildMenuBarItems(runtime.GOOS, mygo.App.Name(), updater.MenuItem(), svc, showMainWindow)))
}

func overlayMenuClick(svc *app.Service, cmd string) func(*mygo.MenuItem, *mygo.Window) {
	return func(*mygo.MenuItem, *mygo.Window) { _ = svc.CaptionOverlayCommand(cmd, 0) }
}

func buildMenuBarItems(goos, name string, updateItem *mygo.MenuItem, svc *app.Service, onShowMain func()) []*mygo.MenuItem {
	appSub := []*mygo.MenuItem{{Role: mygo.RoleAbout}}
	if updateItem != nil {
		appSub = append(appSub, updateItem)
	}
	appSub = append(appSub, mygo.Separator(), &mygo.MenuItem{Label: locales.Settings(), Accelerator: "CmdOrCtrl+,", Click: ui("settings")})
	if goos == "darwin" {
		appSub = append(appSub, mygo.Separator(), &mygo.MenuItem{Role: mygo.RoleHide}, &mygo.MenuItem{Role: mygo.RoleHideOthers}, &mygo.MenuItem{Role: mygo.RoleUnhide})
	}
	appSub = append(appSub, mygo.Separator(), &mygo.MenuItem{Role: mygo.RoleQuit})

	winMenu := []*mygo.MenuItem{{Role: mygo.RoleMinimize}}
	if goos == "darwin" {
		winMenu = []*mygo.MenuItem{
			{Role: mygo.RoleMinimize}, {Role: mygo.RoleZoom}, mygo.Separator(),
			{Label: locales.ShowWindow(), Accelerator: "Cmd+0", Click: func(*mygo.MenuItem, *mygo.Window) { onShowMain() }},
			mygo.Separator(), {Role: mygo.RoleFront},
		}
	}
	return []*mygo.MenuItem{
		{Label: name, Submenu: appSub},
		{Label: locales.MenuFile(), Submenu: []*mygo.MenuItem{
			{Label: locales.MenuAdd(), Accelerator: "CmdOrCtrl+N", Click: ui("add")},
			{Label: locales.MenuURL(), Accelerator: "CmdOrCtrl+L", Click: ui("playURL")},
			mygo.Separator(), {Role: mygo.RoleClose},
		}},
		{Label: locales.MenuEdit(), Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleUndo}, {Role: mygo.RoleRedo}, mygo.Separator(),
			{Role: mygo.RoleCut}, {Role: mygo.RoleCopy}, {Role: mygo.RolePaste}, {Role: mygo.RoleSelectAll},
		}},
		{Label: locales.MenuControl(), Submenu: []*mygo.MenuItem{
			{Label: locales.Toggle(), Click: ui("toggle")},
			{Label: locales.Random(), Click: ui("random")},
			{Label: locales.ToggleFavorite(), Click: ui("favorite")},
			mygo.Separator(), {Label: locales.Stop(), Click: ui("stop")},
		}},
		{Label: locales.MenuView(), Submenu: []*mygo.MenuItem{
			{Label: locales.ZenMode(), Click: ui("zen")}, mygo.Separator(),
			{Label: locales.DesktopCaptions(), Click: overlayMenuClick(svc, "toggleOverlay")},
			{Label: locales.DesktopCaptionsLock(), Click: overlayMenuClick(svc, "toggleLock")},
		}},
		{Label: locales.MenuWindow(), Submenu: winMenu},
	}
}

func newTray() *mygo.Tray {
	icon, tmpl := trayIconPNG, false
	if runtime.GOOS == "darwin" {
		icon, tmpl = trayTemplatePNG, true
	}
	tray, err := mygo.NewTray(mygo.TrayOptions{ID: "main", Icon: icon, IconIsTemplate: tmpl, ToolTip: "Radio Desktop"})
	if err != nil {
		log.Printf("tray: %v", err)
		return nil
	}
	return tray
}

func buildPlaybackMenuItems(svc *app.Service) []*mygo.MenuItem {
	if station := app.CurrentStationName(svc); station != "" {
		playPause, fav := locales.Play(), locales.FavoriteCurrent()
		if app.PlayingNow(svc) {
			playPause = locales.Pause()
		}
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

func buildStatusMenuItems(svc *app.Service, onShowMain func(), isTray bool) []*mygo.MenuItem {
	items := []*mygo.MenuItem{{Label: locales.ShowWindow(), Click: func(*mygo.MenuItem, *mygo.Window) { onShowMain() }}}
	if isTray {
		items = append(items, &mygo.MenuItem{Label: locales.Settings(), Click: ui("settings")})
	}
	items = append(items, mygo.Separator())
	items = append(items, buildPlaybackMenuItems(svc)...)
	st := svc.GetSettings()
	overlayLabel := locales.DesktopCaptionsShow()
	if st.CaptionOverlayEnabled {
		overlayLabel = locales.DesktopCaptionsHide()
	}
	items = append(items, mygo.Separator(), &mygo.MenuItem{Label: overlayLabel, Click: overlayMenuClick(svc, "toggleOverlay")})
	if isTray {
		lockLabel := locales.DesktopCaptionsLock()
		if st.CaptionOverlayLocked {
			lockLabel = locales.DesktopCaptionsUnlock()
		}
		items = append(items,
			&mygo.MenuItem{Label: lockLabel, Click: overlayMenuClick(svc, "toggleLock")},
			mygo.Separator(),
			&mygo.MenuItem{Label: locales.Quit(), Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
		)
	}
	return items
}

func buildTrayMenuItems(svc *app.Service, onShowMain func()) []*mygo.MenuItem {
	return buildStatusMenuItems(svc, onShowMain, true)
}

func buildDockMenuItems(svc *app.Service, onShowMain func()) []*mygo.MenuItem {
	return buildStatusMenuItems(svc, onShowMain, false)
}

func syncDockMenu(svc *app.Service) {
	if runtime.GOOS == "darwin" {
		mygo.App.Dock.SetMenu(mygo.NewMenu(buildDockMenuItems(svc, showMainWindow)))
	}
}

func syncTray(tray *mygo.Tray, svc *app.Service) {
	if tray == nil {
		return
	}
	tray.SetMenu(mygo.NewMenu(buildTrayMenuItems(svc, showMainWindow)))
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

func showWebViewError(goos string, msgs locales.Messages, show func(mygo.MessageOptions) (mygo.MessageResult, error)) bool {
	opts := mygo.MessageOptions{
		Type: mygo.MessageError, Title: "Radio Desktop",
		Message: msgs.WebViewMissingTitle(), Buttons: []string{msgs.Quit()},
	}
	switch goos {
	case "windows":
		opts.Detail = msgs.WebViewMissingWindowsDetail(webView2DownloadURL)
		opts.Buttons = []string{msgs.WebViewMissingDownload(), msgs.Quit()}
		opts.CancelButton = 1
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

func (pluginUpdater) Version() string              { return mygo.App.Version() }
func (pluginUpdater) Enabled() bool                { return mygo.Updater.Enabled() }
func (pluginUpdater) AutomaticChecks() bool        { return updater.AutomaticChecks() }
func (pluginUpdater) SetAutomaticChecks(v bool)    { updater.SetAutomaticChecks(v) }
func (pluginUpdater) AutomaticDownloads() bool     { return updater.AutomaticDownloads() }
func (pluginUpdater) SetAutomaticDownloads(v bool) { updater.SetAutomaticDownloads(v) }
func (pluginUpdater) LastCheck() time.Time         { return updater.LastCheck() }
func (pluginUpdater) AvailableVersion() string     { return updater.AvailableVersion() }
func (pluginUpdater) CheckForUpdates()             { updater.CheckForUpdates() }
func (pluginUpdater) OnChange(fn func()) func()    { return updater.OnChange(fn) }
func (pluginUpdater) OnInstalled(fn func()) func() { return updater.OnInstalled(fn) }
