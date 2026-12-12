package main

import (
	"path/filepath"
	"testing"

	"radio-desktop/internal/app"
	"radio-desktop/internal/store"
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
