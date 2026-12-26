package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func TestStationSourcesPreviewSubscribeRefreshAndLateUnsubscribe(t *testing.T) {
	var (
		mu       sync.Mutex
		payload  string
		status   = http.StatusOK
		blockCh  chan struct{}
		started  chan struct{}
		requests atomic.Int32
	)
	payload = "#EXTM3U url-tvg=\"https://cooltv.top/epg.xml.gz\"\n" +
		"#EXTINF:-1 tvg-id=\"\" tvg-logo=\"https://cooltv.top/logo/voc.webp\" group-title=\"国家台\",中国之声\n" +
		"https://satellitepull.cnr.cn/live/wxzgzs/playlist.m3u8\n" +
		"#EXTINF:-1 tvg-id=\"cnr-music\" tvg-logo=\"https://cooltv.top/logo/cnrmusic.webp\" group-title=\"国家台\",音乐之声\n" +
		"https://satellitepull.cnr.cn/live/wxyyzs/playlist.m3u8\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hls.m3u8" {
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:6\n#EXTINF:6.0,\nseg0.ts\n"))
			return
		}
		requests.Add(1)
		mu.Lock()
		bch := blockCh
		sch := started
		mu.Unlock()
		if sch != nil {
			select {
			case sch <- struct{}{}:
			default:
			}
		}
		if bch != nil {
			select {
			case <-bch:
			case <-r.Context().Done():
				return
			}
		}
		mu.Lock()
		st := status
		body := payload
		mu.Unlock()
		w.WriteHeader(st)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	svc := New(st, nil)
	t.Cleanup(func() { Close(svc) })

	// Single-station HLS manifest rejected clearly.
	if _, err := svc.PreviewStationSource(context.Background(), srv.URL+"/hls.m3u8"); err == nil || !strings.Contains(err.Error(), "radio:playlistIsHLS") {
		t.Fatalf("Preview HLS err = %v, want radio:playlistIsHLS", err)
	}

	// Preview valid M3U served on a .txt path with query parameters.
	listURL := srv.URL + "/radio.txt?v=1"
	preview, err := svc.PreviewStationSource(context.Background(), "  "+listURL+"  ")
	if err != nil {
		t.Fatalf("PreviewStationSource: %v", err)
	}
	if preview.StationCount != 2 || preview.ExistingSource != nil || preview.SuggestedName != "radio" {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	// Subscribe and verify duplicate preview locates existing without network hit.
	src, err := svc.SubscribeStationSource(context.Background(), "National", listURL, true)
	if err != nil {
		t.Fatalf("SubscribeStationSource: %v", err)
	}
	reqBeforeDup := requests.Load()
	dupPreview, err := svc.PreviewStationSource(context.Background(), listURL)
	if err != nil || dupPreview.ExistingSource == nil || dupPreview.ExistingSource.ID != src.ID {
		t.Fatalf("duplicate preview = (%+v, %v)", dupPreview, err)
	}
	if requests.Load() != reqBeforeDup {
		t.Fatalf("duplicate preview unexpectedly made HTTP request")
	}

	// Favorite first station (matched by (group,name) when URL changes).
	res, err := svc.Search(context.Background(), store.SearchRequest{Source: "subscriptions", SourceID: src.ID, Limit: 20})
	if err != nil || res.Total != 2 {
		t.Fatalf("subscriptions search = (%+v, %v)", res, err)
	}
	firstUUID := res.Items[0].StationUUID
	if err := svc.AddFavorite(firstUUID); err != nil {
		t.Fatal(err)
	}

	// Refresh with rotated URL for first station (same group+name) and verify UUID + favorite preserved.
	mu.Lock()
	payload = "#EXTM3U\n" +
		"#EXTINF:-1 tvg-id=\"\" tvg-logo=\"https://cooltv.top/logo/voc2.webp\" group-title=\"国家台\",中国之声\n" +
		"https://satellitepull.cnr.cn/live/wxzgzs-v2/playlist.m3u8\n"
	mu.Unlock()

	refreshed, err := svc.RefreshStationSource(context.Background(), src.ID)
	if err != nil || refreshed.StationCount != 1 {
		t.Fatalf("RefreshStationSource = (%+v, %v)", refreshed, err)
	}
	gotFav, err := svc.GetStation(firstUUID)
	if err != nil || gotFav.Inactive || !gotFav.Favorite || gotFav.URL != "https://satellitepull.cnr.cn/live/wxzgzs-v2/playlist.m3u8" {
		t.Fatalf("favorited station after refresh = (%+v, %v)", gotFav, err)
	}

	// Error / empty list retains previous station and records LastError.
	mu.Lock()
	payload = "#EXTM3U\n"
	mu.Unlock()
	if _, err := svc.RefreshStationSource(context.Background(), src.ID); err == nil || !strings.Contains(err.Error(), "radio:playlistEmpty") {
		t.Fatalf("empty refresh err = %v, want radio:playlistEmpty", err)
	}
	resAfterErr, err := svc.Search(context.Background(), store.SearchRequest{Source: "subscriptions", SourceID: src.ID, Limit: 20})
	if err != nil || resAfterErr.Total != 1 {
		t.Fatalf("empty refresh wiped stations: %+v, %v", resAfterErr, err)
	}
	sources, err := svc.ListStationSources()
	if err != nil || len(sources) != 1 || sources[0].LastError == "" {
		t.Fatalf("expected LastError recorded: %+v, %v", sources, err)
	}

	// Late in-flight refresh response must not restore an unsubscribed source.
	mu.Lock()
	payload = "#EXTM3U\n#EXTINF:-1 group-title=\"国家台\",中国之声\nhttps://satellitepull.cnr.cn/live/wxzgzs-v3/playlist.m3u8\n"
	blockCh = make(chan struct{})
	started = make(chan struct{}, 1)
	mu.Unlock()

	refreshDone := make(chan error, 1)
	go func() {
		_, rErr := svc.RefreshStationSource(context.Background(), src.ID)
		refreshDone <- rErr
	}()
	<-started
	if err := svc.UnsubscribeStationSource(src.ID); err != nil {
		t.Fatalf("UnsubscribeStationSource: %v", err)
	}
	close(blockCh)
	<-refreshDone

	sources, err = svc.ListStationSources()
	if err != nil || len(sources) != 0 {
		t.Fatalf("late refresh restored source: %+v, %v", sources, err)
	}
	// Favorite remains archived & playable.
	archived, err := svc.GetStation(firstUUID)
	if err != nil || !archived.Inactive || !archived.Favorite {
		t.Fatalf("archived favorite after unsubscribe = (%+v, %v)", archived, err)
	}
}

func TestStationSourcesDueCheckRespectsAutoRefreshToggle(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:-1,Auto Station\nhttps://auto.example/live.mp3\n"))
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	// Seed two stale (>24h) sources: one with auto_refresh=true, one false.
	staleAt := time.Now().Add(-25 * time.Hour).Unix()
	srcOn := &model.StationSource{Name: "Auto On", URL: srv.URL + "/on.m3u", AutoRefresh: true, LastSyncedAt: staleAt, CreatedAt: staleAt}
	srcOff := &model.StationSource{Name: "Auto Off", URL: srv.URL + "/off.m3u", AutoRefresh: false, LastSyncedAt: staleAt, CreatedAt: staleAt}
	seed := []model.Station{{Name: "Old", URL: "https://old.example/live.mp3"}}
	if err := st.CreateStationSource(srcOn, seed); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateStationSource(srcOff, seed); err != nil {
		t.Fatal(err)
	}

	svc := New(st, nil)
	svc.sourceInitDelay = 20 * time.Millisecond
	svc.sourceTickInterval = time.Hour
	StartStationSources(svc)

	deadline := time.Now().Add(5 * time.Second)
	var gotOn model.StationSource
	for time.Now().Before(deadline) {
		var found bool
		gotOn, found, err = st.GetStationSource(srcOn.ID)
		if err != nil {
			Close(svc)
			t.Fatalf("GetStationSource(srcOn): %v", err)
		}
		if found && gotOn.LastSyncedAt > staleAt {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	Close(svc)

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 auto-refresh hit (only auto_refresh=true source), got %d", got)
	}
	gotOn, foundOn, err := st.GetStationSource(srcOn.ID)
	if err != nil || !foundOn {
		t.Fatalf("GetStationSource(srcOn) = (%+v, %v, %v)", gotOn, foundOn, err)
	}
	gotOff, foundOff, err := st.GetStationSource(srcOff.ID)
	if err != nil || !foundOff {
		t.Fatalf("GetStationSource(srcOff) = (%+v, %v, %v)", gotOff, foundOff, err)
	}
	if gotOn.LastSyncedAt <= staleAt {
		t.Fatalf("expected srcOn LastSyncedAt updated, got %d <= %d", gotOn.LastSyncedAt, staleAt)
	}
	if gotOff.LastSyncedAt != staleAt {
		t.Fatalf("expected srcOff untouched, got %d != %d", gotOff.LastSyncedAt, staleAt)
	}
}

func TestStationSourcesDueCheckReverifiesBeforeNextSource(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	svc := New(st, nil)
	t.Cleanup(func() { Close(svc) })

	var hitsB atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/A":
			if _, err := svc.SetStationSourceAutoRefresh("src-b", false); err != nil {
				t.Errorf("disable src-b during A refresh: %v", err)
			}
		case "/B":
			hitsB.Add(1)
		}
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:-1,Fresh\nhttps://example.com/live\n"))
	}))
	defer srv.Close()

	staleAt := time.Now().Add(-48 * time.Hour).Unix()
	for i, spec := range []struct {
		id   string
		path string
	}{
		{"src-a", "/A"},
		{"src-b", "/B"},
	} {
		src := model.StationSource{
			ID:           spec.id,
			Name:         spec.id,
			URL:          srv.URL + spec.path,
			AutoRefresh:  true,
			CreatedAt:    int64(i + 1),
			LastSyncedAt: staleAt,
		}
		if err := st.CreateStationSource(&src, []model.Station{{Name: "Old", URL: "https://example.com/live"}}); err != nil {
			t.Fatal(err)
		}
	}

	svc.checkDueStationSources(context.Background())
	if got := hitsB.Load(); got != 0 {
		t.Fatalf("disabled src-b during src-a refresh, but src-b was still fetched %d time(s)", got)
	}

	// Manual refresh still works independently even when auto-refresh is disabled.
	if _, err := svc.RefreshStationSource(context.Background(), "src-b"); err != nil {
		t.Fatalf("manual RefreshStationSource on disabled auto-refresh source: %v", err)
	}
	if got := hitsB.Load(); got != 1 {
		t.Fatalf("manual refresh hits = %d, want 1", got)
	}
}

func TestStationSourcesRefreshRetentionEdgeCases(t *testing.T) {
	for _, tc := range []string{"errorProseBody", "conflictingTvgIDAfterBlank", "identicalDuplicates"} {
		t.Run(tc, func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })

			svc := New(st, nil)
			t.Cleanup(func() { Close(svc) })

			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := hits.Add(1)
				entry := "#EXTINF:-1 tvg-id=\"A\",Radio\nhttps://example.com/live\n"
				switch tc {
				case "errorProseBody":
					if n > 1 {
						entry = "Service temporarily unavailable\n"
					}
				case "conflictingTvgIDAfterBlank":
					if n == 2 {
						entry = "#EXTINF:-1,Radio\nhttps://example.com/live\n"
					} else if n == 3 {
						entry = "#EXTINF:-1 tvg-id=\"B\",Radio\nhttps://example.com/live\n"
					}
				case "identicalDuplicates":
					entry += entry
				}
				_, _ = w.Write([]byte("#EXTM3U\n" + entry))
			}))
			defer srv.Close()

			ctx := context.Background()
			src, err := svc.SubscribeStationSource(ctx, "Test", srv.URL, true)
			if err != nil {
				t.Fatalf("SubscribeStationSource: %v", err)
			}
			rows, err := st.ListSourceStations(src.ID)
			if err != nil || len(rows) == 0 {
				t.Fatalf("ListSourceStations = (%+v, %v)", rows, err)
			}
			firstUUID := rows[0].StationUUID
			if err := svc.AddFavorite(firstUUID); err != nil {
				t.Fatalf("AddFavorite: %v", err)
			}

			for i := 0; i < 2; i++ {
				_, rErr := svc.RefreshStationSource(ctx, src.ID)
				if tc == "errorProseBody" {
					if rErr == nil {
						t.Fatalf("refresh %d on error prose unexpectedly succeeded", i+1)
					}
				} else if rErr != nil {
					t.Fatalf("refresh %d unexpected error: %v", i+1, rErr)
				}
			}

			rows, err = st.ListSourceStations(src.ID)
			if err != nil {
				t.Fatalf("ListSourceStations after refreshes: %v", err)
			}
			orig, err := svc.GetStation(firstUUID)
			if err != nil {
				t.Fatalf("GetStation: %v", err)
			}

			switch tc {
			case "errorProseBody":
				if orig.Inactive {
					t.Fatalf("error prose archived previous station: rows=%+v", rows)
				}
			case "conflictingTvgIDAfterBlank":
				if !orig.Inactive || orig.SourceTvgID != "A" {
					t.Fatalf("expected original A station archived with tvg-id A, got %+v", orig)
				}
			case "identicalDuplicates":
				if len(rows) != 1 || orig.Inactive {
					t.Fatalf("identical duplicates grew or archived favorite: len=%d orig=%+v", len(rows), orig)
				}
			}
		})
	}
}
