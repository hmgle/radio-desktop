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
	destroyed bool
}

func (f *fakeWindow) Show()             { f.shown++ }
func (f *fakeWindow) Focus()            { f.focused++ }
func (f *fakeWindow) IsDestroyed() bool { return f.destroyed }

func TestShowWindowExplicitHandle(t *testing.T) {
	appFocus := 0
	live := &fakeWindow{}
	showWindow(live, func() { appFocus++ })
	if live.shown != 1 || live.focused != 1 || appFocus != 1 {
		t.Fatalf("live window = %+v, appFocus=%d", live, appFocus)
	}

	destroyed := &fakeWindow{destroyed: true}
	showWindow(destroyed, func() { appFocus++ })
	if destroyed.shown != 0 || destroyed.focused != 0 || appFocus != 2 {
		t.Fatalf("destroyed window should not be shown/focused: %+v, appFocus=%d", destroyed, appFocus)
	}

	showWindow(nil, func() { appFocus++ })
	if appFocus != 3 {
		t.Fatalf("nil window should still invoke appFocus, got %d", appFocus)
	}

	// Empty mainWindowSlot returns typed (*mygo.Window)(nil); showWith must not panic.
	var emptySlot mainWindowSlot
	emptySlot.showWith(func() { appFocus++ })
	if appFocus != 4 {
		t.Fatalf("empty mainWindowSlot should invoke appFocus without panic, got %d", appFocus)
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
