package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func TestControlBackendStatusFallbackAndFrontendRoundTrip(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)

	backend := ControlBackend(svc)

	// Without frontend readiness, Status returns backend_snapshot without blocking.
	snap, err := backend.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Source != "backend_snapshot" || snap.State != "idle" || snap.SampledAt == "" {
		t.Fatalf("unexpected idle fallback snapshot: %+v", snap)
	}

	// Playback command when frontend is not ready fails fast with not_ready.
	_, err = backend.PlaybackCommand(context.Background(), "playback.pause", control.PlaybackCommandParams{})
	if control.ErrorCode(err) != control.CodeNotReady {
		t.Fatalf("expected not_ready, got %v", err)
	}

	// Wire fake frontend dispatcher and verify correlated request/reply.
	cb := svc.ensureControl()
	var seenReq ControlFrontendRequest
	cb.dispatchFn = func(req ControlFrontendRequest) error {
		seenReq = req
		go func() {
			mk := "podcast"
			pos := int64(45_000)
			svc.RespondControlRequest(ControlFrontendResponse{
				RequestID: req.RequestID,
				OK:        true,
				Accepted:  true,
				Status: &control.PlaybackStatus{
					MediaKind:  &mk,
					State:      "playing",
					PositionMs: &pos,
					SampledAt:  time.Now().UTC().Format(time.RFC3339Nano),
				},
			})
		}()
		return nil
	}
	svc.SetControlFrontendReady(true)

	delta := int64(-15_000)
	res, err := backend.PlaybackCommand(context.Background(), "playback.seek", control.PlaybackCommandParams{DeltaMs: &delta})
	if err != nil {
		t.Fatal(err)
	}
	if seenReq.Method != "playback.seek" || seenReq.DeltaMs == nil || *seenReq.DeltaMs != -15_000 {
		t.Fatalf("unexpected dispatched request: %+v", seenReq)
	}
	if !res.Accepted || res.Status == nil || res.Status.PositionMs == nil || *res.Status.PositionMs != 45_000 {
		t.Fatalf("unexpected playback result: %+v", res)
	}

	// Read-only Status() calls must NOT broadcast to follow subscribers.
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()
	subCh, unsub := backend.SubscribeStatus(subCtx)
	defer unsub()

	if _, err := backend.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case unexpected := <-subCh:
		t.Fatalf("read-only Status() should not broadcast to follow subscribers, got %+v", unexpected)
	case <-time.After(40 * time.Millisecond):
	}
}

func TestNowPlayingSeekPositionUpdatesImmediatelyForDoublePress(t *testing.T) {
	np := newNowPlaying()
	np.setEpisode("Ep 1", "Show", "Author", "", 300_000, 60_000, 1.0, mygo.PlaybackPlaying)

	np.seekPosition(45_000)
	info1 := np.buildInfo(nil)
	if info1.Position != 45*time.Second {
		t.Fatalf("first seek position = %v, want 45s", info1.Position)
	}

	// Second back-to-back seek starts from 45s -> 30s without waiting for DB flush.
	np.seekPosition(info1.Position.Milliseconds() - 15_000)
	info2 := np.buildInfo(nil)
	if info2.Position != 30*time.Second {
		t.Fatalf("second seek position = %v, want 30s", info2.Position)
	}

	// Clamps at 0 and duration.
	np.seekPosition(-5_000)
	if got := np.buildInfo(nil).Position; got != 0 {
		t.Fatalf("negative seek clamped to %v, want 0", got)
	}
	np.seekPosition(500_000)
	if got := np.buildInfo(nil).Position; got != 300*time.Second {
		t.Fatalf("past-duration seek clamped to %v, want 300s", got)
	}
}

func TestControlExtendedHandlerReadOnlyOffWebViewAndBounded(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed stations & favorites.
	if err := st.PublishCatalog([]model.Station{
		{StationUUID: "11111111-1111-1111-1111-111111111111", Name: "Jazz Alpha", URL: "https://secret.example/stream1?token=abc", Country: "US", ClickCount: 50},
		{StationUUID: "22222222-2222-2222-2222-222222222222", Name: "Jazz Beta", URL: "https://secret.example/stream2?token=def", Country: "UK", ClickCount: 40},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddFavorite("11111111-1111-1111-1111-111111111111"); err != nil {
		t.Fatal(err)
	}

	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)
	// Frontend deliberately NOT ready: all read-only queries must run directly in Go.
	svc.SetControlFrontendReady(false)

	handler := ControlExtendedHandler(svc)

	data, handled, err := handler(context.Background(), "stations.search", []byte(`{"query":"Jazz","limit":1,"offset":0}`))
	if !handled || err != nil {
		t.Fatalf("stations.search failed: handled=%v err=%v", handled, err)
	}
	page := data.(control.StationPage)
	if page.Total != 2 || len(page.Items) != 1 || !page.HasMore || page.Limit != 1 {
		t.Fatalf("unexpected station page: %+v", page)
	}
	raw, _ := json.Marshal(page)
	if strings.Contains(string(raw), "secret.example") || strings.Contains(string(raw), "token=abc") {
		t.Fatalf("private stream URL leaked in stations.search: %s", string(raw))
	}

	favData, handled, err := handler(context.Background(), "favorites.list", []byte(`{"limit":10}`))
	if !handled || err != nil {
		t.Fatalf("favorites.list failed: %v", err)
	}
	favPage := favData.(control.StationPage)
	if favPage.Total != 1 || len(favPage.Items) != 1 || favPage.Items[0].StationUUID != "11111111-1111-1111-1111-111111111111" {
		t.Fatalf("unexpected favorites page: %+v", favPage)
	}

	// Queue list works off WebView.
	qData, handled, err := handler(context.Background(), "queue.list", nil)
	if !handled || err != nil {
		t.Fatalf("queue.list failed: %v", err)
	}
	qPage := qData.(control.EpisodePage)
	if qPage.Total != 0 || len(qPage.Items) != 0 || qPage.HasMore {
		t.Fatalf("unexpected empty queue page: %+v", qPage)
	}
}
