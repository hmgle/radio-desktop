package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"radio-desktop/internal/directory"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func TestCloseCancelsOwnedRequestsBeforeStoreCloses(t *testing.T) {
	started, cancelled := make(chan string, 32), make(chan string, 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- r.URL.Path
		if r.URL.Path == "/stream" {
			w.Header().Set("icy-metaint", "1024")
			w.(http.Flusher).Flush()
		}
		<-r.Context().Done()
		cancelled <- r.URL.Path
	}))
	defer srv.Close()
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	station := model.Station{StationUUID: "aaaaaaaa-1111-2222-3333-444444444444", Name: "Test FM", URL: srv.URL + "/stream", Favicon: srv.URL + "/cover.png"}
	if err := st.PublishCatalog([]model.Station{station}); err != nil {
		t.Fatal(err)
	}
	s := New(st, directory.New(directory.Options{APIURL: srv.URL}))
	defer Close(s)
	info, err := s.PlayStation(station.StationUUID)
	if err != nil {
		t.Fatal(err)
	}
	s.ReportPlaybackSource(info.SessionID, 1, 0)
	s.SyncNow()
	if err := s.ReportStarted(station.StationUUID); err != nil {
		t.Fatal(err)
	}
	timer, err := s.SetSleepTimer(15)
	if err != nil {
		t.Fatal(err)
	}
	awaitPaths := func(ch <-chan string) {
		t.Helper()
		want := map[string]bool{"/stream": true, "/cover.png": true, "/json/stations/search": true, "/json/url/" + station.StationUUID: true}
		deadline := time.After(2 * time.Second)
		for len(want) > 0 {
			select {
			case path := <-ch:
				delete(want, path)
			case <-deadline:
				t.Fatalf("requests missing: %v", want)
			}
		}
	}
	awaitPaths(started)
	BeginShutdown(s)
	done := make(chan struct{})
	go func() { Close(s); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not wait for cancelled tasks promptly")
	}
	awaitPaths(cancelled)
	Close(s)
	if s.sidecar != nil || s.syncing || s.np.publishing {
		t.Fatal("owned work remained after Close")
	}
	s.checkSleepTimer(timer.Generation, time.Now().Add(3*time.Hour))
	if s.GetSleepTimer().Deadline != 0 || s.GetSleepTimer().Expired {
		t.Fatal("queued timer callback survived shutdown")
	}
	if _, err := s.SetSleepTimer(15); !errors.Is(err, context.Canceled) {
		t.Fatalf("timer restarted after shutdown: %v", err)
	}
	if _, err := s.PlayURL(srv.URL); !errors.Is(err, context.Canceled) {
		t.Fatalf("playback restarted after shutdown: %v", err)
	}
	s.SyncNow()
	StartupSync(s)
	if s.syncing || s.runJob(func(context.Context) { t.Error("job admitted after Close") }) {
		t.Fatal("shutdown accepted new work")
	}
	if count, err := st.CatalogSize(); err != nil || count != 1 {
		t.Fatalf("cancelled sync changed catalog: %d, %v", count, err)
	}
}

func TestConcurrentJobRegistrationAndClose(t *testing.T) {
	s := New(nil, nil)
	var callers sync.WaitGroup
	for range 100 {
		callers.Go(func() {
			s.runJob(func(ctx context.Context) { <-ctx.Done() })
		})
	}
	callers.Go(func() { Close(s) })
	callers.Wait()
	Close(s)
}

func TestCloseIsNotExportedMethodOnService(t *testing.T) {
	if _, ok := reflect.TypeFor[*Service]().MethodByName("Close"); ok {
		t.Fatal("Close must remain a package function outside the bound *Service API")
	}
}
