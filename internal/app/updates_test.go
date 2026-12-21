package app

import (
	"path/filepath"
	"testing"
	"time"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/store"
)

type fakeUpdater struct {
	version       string
	enabled       bool
	autoChecks    bool
	autoDownloads bool
	lastCheck     time.Time
	available     string
	checkCalls    int
	onChange      func()
	onInstalled   func()
	unsubscribed  int
}

func (f *fakeUpdater) Version() string           { return f.version }
func (f *fakeUpdater) Enabled() bool             { return f.enabled }
func (f *fakeUpdater) AutomaticChecks() bool     { return f.autoChecks }
func (f *fakeUpdater) SetAutomaticChecks(v bool) { f.autoChecks = v }
func (f *fakeUpdater) AutomaticDownloads() bool  { return f.autoDownloads }
func (f *fakeUpdater) SetAutomaticDownloads(v bool) {
	f.autoDownloads = v
}
func (f *fakeUpdater) LastCheck() time.Time     { return f.lastCheck }
func (f *fakeUpdater) AvailableVersion() string { return f.available }
func (f *fakeUpdater) CheckForUpdates()         { f.checkCalls++ }
func (f *fakeUpdater) OnChange(fn func()) func() {
	f.onChange = fn
	return func() { f.unsubscribed++ }
}
func (f *fakeUpdater) OnInstalled(fn func()) func() {
	f.onInstalled = fn
	return func() { f.unsubscribed++ }
}

func TestUpdaterStateAndLifecycle(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)

	// Without a configured updater, GetUpdateState returns the fallback version and disabled state.
	initial := svc.GetUpdateState()
	if initial.Version != buildinfo.Version() || initial.Enabled || initial.Installed {
		t.Fatalf("unexpected default update state: %+v", initial)
	}

	checkedAt := time.Date(2026, 12, 12, 10, 30, 0, 0, time.UTC)
	fake := &fakeUpdater{
		version:    "0.3.0",
		enabled:    true,
		autoChecks: true,
		lastCheck:  checkedAt,
		available:  "0.4.0",
	}
	ConfigureUpdater(svc, fake)

	got := svc.GetUpdateState()
	if got.Version != "0.3.0" || !got.Enabled || !got.AutomaticChecks || got.AutomaticDownloads ||
		got.LastCheckAt != checkedAt.Unix() || got.AvailableVersion != "0.4.0" || got.Installed {
		t.Fatalf("unexpected configured update state: %+v", got)
	}

	got = svc.SetUpdateAutomaticChecks(false)
	if got.AutomaticChecks || fake.autoChecks {
		t.Fatalf("expected automatic checks disabled, got %+v", got)
	}

	got = svc.SetUpdateAutomaticDownloads(true)
	if !got.AutomaticDownloads || !fake.autoDownloads {
		t.Fatalf("expected automatic downloads enabled, got %+v", got)
	}

	svc.CheckForUpdates()
	if fake.checkCalls != 1 {
		t.Fatalf("expected 1 check call, got %d", fake.checkCalls)
	}

	fake.onInstalled()
	if !svc.GetUpdateState().Installed {
		t.Fatal("expected Installed=true after OnInstalled callback")
	}

	Close(svc)
	if fake.unsubscribed != 2 {
		t.Fatalf("expected 2 listener cleanups on Close, got %d", fake.unsubscribed)
	}
}
