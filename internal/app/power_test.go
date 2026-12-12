package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"radio-desktop/internal/directory"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func TestKeepRunningController(t *testing.T) {
	var acquires, releases int
	var gotReason string
	ctrl := NewKeepRunningController(func(reason string) func() {
		acquires++
		gotReason = reason
		released := false
		return func() {
			if released {
				t.Fatal("release called more than once")
			}
			released = true
			releases++
		}
	})

	ctrl.Sync(false)
	if acquires != 0 || releases != 0 {
		t.Fatalf("unexpected calls when inactive: acquires=%d releases=%d", acquires, releases)
	}

	ctrl.Sync(true)
	ctrl.Sync(true)
	if acquires != 1 || releases != 0 {
		t.Fatalf("expected single acquire, got acquires=%d releases=%d", acquires, releases)
	}
	if gotReason == "" {
		t.Fatal("expected non-empty KeepRunning reason")
	}

	ctrl.Sync(false)
	ctrl.Sync(false)
	if acquires != 1 || releases != 1 {
		t.Fatalf("expected single release, got acquires=%d releases=%d", acquires, releases)
	}

	// Re-acquiring after release acquires a fresh lease.
	ctrl.Sync(true)
	ctrl.Sync(false)
	if acquires != 2 || releases != 2 {
		t.Fatalf("expected 2 cycles, got acquires=%d releases=%d", acquires, releases)
	}
}

func TestKeepRunningFollowsPlaybackSyncAndShutdown(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PublishCatalog([]model.Station{{
		StationUUID: "11111111-1111-4111-8111-111111111111",
		Name:        "Test Radio",
		URL:         "https://stream.example/live.mp3",
	}}); err != nil {
		t.Fatal(err)
	}

	syncBlock := make(chan struct{})
	syncStarted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-syncStarted:
		default:
			close(syncStarted)
		}
		select {
		case <-syncBlock:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"stationuuid":"11111111-1111-4111-8111-111111111111","name":"Test Radio","url":"https://stream.example/live.mp3"}]`))
	}))
	defer srv.Close()

	svc := New(st, directory.New(directory.Options{APIURL: srv.URL}))
	t.Cleanup(func() { Close(svc) })

	var acquires, releases int
	ctrl := NewKeepRunningController(func(string) func() {
		acquires++
		return func() { releases++ }
	})
	svc.OnPowerStateChange = func() { ctrl.Sync(ShouldKeepRunning(svc)) }

	if ShouldKeepRunning(svc) {
		t.Fatal("idle service should not keep running")
	}

	// Playback acquires a single lease; pausing releases it.
	info, err := svc.PlayStation("11111111-1111-4111-8111-111111111111")
	if err != nil {
		t.Fatal(err)
	}
	if !ShouldKeepRunning(svc) || acquires != 1 || releases != 0 {
		t.Fatalf("after PlayStation: active=%v acquires=%d releases=%d", ShouldKeepRunning(svc), acquires, releases)
	}

	svc.ReportPlaybackState("playing", info.SessionID)
	if acquires != 1 || releases != 0 {
		t.Fatalf("playing should reuse lease: acquires=%d releases=%d", acquires, releases)
	}

	svc.ReportPlaybackState("paused", info.SessionID)
	if ShouldKeepRunning(svc) || acquires != 1 || releases != 1 {
		t.Fatalf("paused should release lease: active=%v acquires=%d releases=%d", ShouldKeepRunning(svc), acquires, releases)
	}

	// Sync acquires while paused, and stays held while playback resumes and sync finishes.
	syncDone := make(chan SyncResult, 1)
	svc.startSync(true, func(res SyncResult) { syncDone <- res })
	<-syncStarted
	if !ShouldKeepRunning(svc) || acquires != 2 || releases != 1 {
		t.Fatalf("sync should acquire lease: active=%v acquires=%d releases=%d", ShouldKeepRunning(svc), acquires, releases)
	}

	svc.ReportPlaybackState("playing", info.SessionID)
	close(syncBlock)
	<-syncDone
	if !ShouldKeepRunning(svc) || acquires != 2 || releases != 1 {
		t.Fatalf("lease must stay held while still playing: active=%v acquires=%d releases=%d", ShouldKeepRunning(svc), acquires, releases)
	}

	// Shutdown releases the lease immediately.
	BeginShutdown(svc)
	if ShouldKeepRunning(svc) || acquires != 2 || releases != 2 {
		t.Fatalf("shutdown should release lease: active=%v acquires=%d releases=%d", ShouldKeepRunning(svc), acquires, releases)
	}
	if err := svc.ctx.Err(); err != context.Canceled {
		t.Fatalf("expected canceled service context, got %v", err)
	}
}
