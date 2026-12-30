package app

import (
	"context"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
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

func TestControlExtendedHandlerDownloadsIdempotencyBusyStaleAndSanitization(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	secretFeedURL := "https://secret-feed.example/rss.xml?key=feedsecret"
	secretAudio1 := "https://secret-cdn.example/private/ep17.mp3?token=tok17"
	secretAudio2 := "https://secret-cdn.example/private/ep18.mp3?token=tok18"
	secretAudio3 := "https://secret-cdn.example/private/ep19.mp3?token=tok19"

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: secretFeedURL, Title: "九叔公"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g17", Title: "張悅楷-17小李飞刀", URL: secretAudio1, Bytes: 4096},
			{GUID: "g18", Title: "張悅楷-18小李飞刀", URL: secretAudio2, Bytes: 4096},
			{GUID: "g19", Title: "張悅楷-19小李飞刀", URL: secretAudio3, Bytes: 4096},
		},
	}, secretFeedURL)
	if err != nil {
		t.Fatal(err)
	}
	epPage, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 10})
	if err != nil || len(epPage.Items) != 3 {
		t.Fatalf("seed episodes: len=%d err=%v", len(epPage.Items), err)
	}
	epByGUID := map[string]model.PodcastEpisodeDetail{}
	for _, it := range epPage.Items {
		epByGUID[it.GUID] = it
	}
	ep17 := epByGUID["g17"]
	ep18 := epByGUID["g18"]
	ep19 := epByGUID["g19"]

	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)
	// Frontend deliberately NOT ready: downloads control runs directly in Go.
	svc.SetControlFrontendReady(false)
	handler := ControlExtendedHandler(svc)

	assertNoLeaks := func(label string, v any) {
		t.Helper()
		raw, _ := json.Marshal(v)
		s := string(raw)
		for _, needle := range []string{"secret-feed.example", "secret-cdn.example", "tok17", "tok18", "tok19", "feedsecret", dir, ".staging", ".audio", ".part", "/home/alice"} {
			if strings.Contains(s, needle) {
				t.Fatalf("%s leaked sensitive substring %q in payload: %s", label, needle, s)
			}
		}
	}

	// 1. Never-downloaded episode reports state="none", offlineAvailable=false; missing episode returns not_found.
	statusData, handled, err := handler(context.Background(), "downloads.status", []byte(`{"episodeId":"`+ep17.ID+`"}`))
	if !handled || err != nil {
		t.Fatalf("downloads.status failed: handled=%v err=%v", handled, err)
	}
	st17 := statusData.(control.DownloadSummary)
	if st17.State != "none" || st17.OfflineAvailable {
		t.Fatalf("unexpected initial status: %+v", st17)
	}
	assertNoLeaks("initial status", st17)

	if _, _, err := handler(context.Background(), "downloads.status", []byte(`{"episodeId":"does-not-exist"}`)); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatalf("expected not_found for missing episode, got %v", err)
	}

	// 2. Enqueue is idempotent when already queued; pause and cancel are idempotent.
	enq1Data, _, err := handler(context.Background(), "downloads.enqueue", []byte(`{"episodeId":"`+ep17.ID+`"}`))
	if err != nil {
		t.Fatalf("first enqueue failed: %v", err)
	}
	enq1 := enq1Data.(control.DownloadMutationResult)
	if enq1.Action != "enqueued" || !enq1.Changed || enq1.Download.State != "queued" {
		t.Fatalf("unexpected first enqueue: %+v", enq1)
	}
	assertNoLeaks("first enqueue", enq1)

	enq2Data, _, err := handler(context.Background(), "downloads.enqueue", []byte(`{"episodeId":"`+ep17.ID+`"}`))
	if err != nil {
		t.Fatalf("repeat enqueue failed: %v", err)
	}
	enq2 := enq2Data.(control.DownloadMutationResult)
	if enq2.Action != "already_queued" || enq2.Changed || enq2.Download.State != "queued" {
		t.Fatalf("repeat enqueue while queued must be idempotent: %+v", enq2)
	}

	// 3. Simulate active downloading state -> repeat enqueue returns already_downloading without restarting.
	cur17, _, _ := st.GetPodcastDownload(ep17.ID)
	claimed17, ok, err := st.ClaimPodcastDownload(cur17)
	if err != nil || !ok {
		t.Fatalf("ClaimPodcastDownload: ok=%v err=%v", ok, err)
	}
	enqActiveData, _, err := handler(context.Background(), "downloads.enqueue", []byte(`{"episodeId":"`+ep17.ID+`"}`))
	if err != nil {
		t.Fatalf("enqueue while downloading failed: %v", err)
	}
	enqActive := enqActiveData.(control.DownloadMutationResult)
	if enqActive.Action != "already_downloading" || enqActive.Changed || enqActive.Download.State != "downloading" {
		t.Fatalf("enqueue while downloading must be idempotent: %+v", enqActive)
	}
	afterActive, _, _ := st.GetPodcastDownload(ep17.ID)
	if afterActive.Generation != claimed17.Generation || afterActive.State != model.DownloadDownloading {
		t.Fatalf("enqueue while downloading mutated state: got=%+v want gen=%d", afterActive, claimed17.Generation)
	}

	// 4. Pause & cancel transitions on ep17.
	pauseData, _, err := handler(context.Background(), "downloads.pause", []byte(`{"episodeId":"`+ep17.ID+`"}`))
	if err != nil {
		t.Fatalf("pause failed: %v", err)
	}
	if p := pauseData.(control.DownloadMutationResult); p.Action != "paused" || !p.Changed || p.Download.State != "paused" {
		t.Fatalf("unexpected pause result: %+v", p)
	}
	cancelData, _, err := handler(context.Background(), "downloads.cancel", []byte(`{"episodeId":"`+ep17.ID+`"}`))
	if err != nil {
		t.Fatalf("cancel failed: %v", err)
	}
	if c := cancelData.(control.DownloadMutationResult); c.Action != "cancelled" || !c.Changed || c.Download.State != "cancelled" {
		t.Fatalf("unexpected cancel result: %+v", c)
	}

	// 5. Valid completed file on ep18: enqueue/pause/cancel report already_complete & preserve file;
	// deleting the file turns status into stale and allows re-enqueue.
	dlDir := svc.podcastMgr.DownloadDir()
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep18Path := podcast.DownloadPath(dlDir, ep18.ID)
	if err := os.WriteFile(ep18Path, []byte("ID3\x03\x00\x00\x00\x00\x00\x00audio-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep18.ID,
		State:      model.DownloadComplete,
		URL:        ep18.URL,
		Media:      ep18.Media(),
		Bytes:      21,
		TotalBytes: 21,
		Path:       ep18Path,
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"downloads.enqueue", "downloads.pause", "downloads.cancel"} {
		resData, _, err := handler(context.Background(), m, []byte(`{"episodeId":"`+ep18.ID+`"}`))
		if err != nil {
			t.Fatalf("%s on valid complete failed: %v", m, err)
		}
		res := resData.(control.DownloadMutationResult)
		if res.Action != "already_complete" || res.Changed || !res.Download.OfflineAvailable || res.Download.State != "complete" {
			t.Fatalf("%s on valid complete unexpected: %+v", m, res)
		}
		assertNoLeaks(m+" complete", res)
	}
	if _, err := os.Stat(ep18Path); err != nil {
		t.Fatalf("completed file was unexpectedly removed: %v", err)
	}

	// Remove file on disk -> status and episodes.search report stale; enqueue re-queues it.
	if err := os.Remove(ep18Path); err != nil {
		t.Fatal(err)
	}
	staleData, _, err := handler(context.Background(), "downloads.status", []byte(`{"episodeId":"`+ep18.ID+`"}`))
	if err != nil {
		t.Fatalf("stale status failed: %v", err)
	}
	staleSum := staleData.(control.DownloadSummary)
	if staleSum.State != "stale" || staleSum.OfflineAvailable {
		t.Fatalf("expected stale status after deleting file, got %+v", staleSum)
	}
	searchData, _, err := handler(context.Background(), "episodes.search", []byte(`{"query":"18小李飞刀"}`))
	if err != nil {
		t.Fatalf("episodes.search failed: %v", err)
	}
	searchPage := searchData.(control.EpisodePage)
	if len(searchPage.Items) != 1 || searchPage.Items[0].DownloadState != "stale" || searchPage.Items[0].OfflineAvailable {
		t.Fatalf("episodes.search should expose stale downloadState: %+v", searchPage)
	}
	assertNoLeaks("episodes.search", searchPage)

	requeueData, _, err := handler(context.Background(), "downloads.enqueue", []byte(`{"episodeId":"`+ep18.ID+`"}`))
	if err != nil {
		t.Fatalf("re-enqueue stale failed: %v", err)
	}
	if rq := requeueData.(control.DownloadMutationResult); rq.Action != "enqueued" || !rq.Changed || rq.Download.State != "queued" {
		t.Fatalf("expected stale file re-enqueue, got %+v", rq)
	}

	// 6. Seed failed download with raw URL & local path in dl.Error -> list & status must sanitize it.
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep19.ID,
		State:      model.DownloadFailed,
		URL:        ep19.URL,
		Media:      ep19.Media(),
		Path:       filepath.Join(dlDir, "ep19.audio"),
		Error:      `Get "` + secretAudio3 + `": open /home/alice/.local/share/radio-desktop/podcasts/.staging/ep19.part: permission denied`,
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}
	listData, _, err := handler(context.Background(), "downloads.list", []byte(`{"state":"failed","limit":10,"offset":0}`))
	if err != nil {
		t.Fatalf("downloads.list failed: %v", err)
	}
	listPage := listData.(control.DownloadPage)
	if listPage.Total != 1 || len(listPage.Items) != 1 || listPage.Items[0].EpisodeID != ep19.ID {
		t.Fatalf("unexpected failed downloads.list: %+v", listPage)
	}
	if listPage.Items[0].Error != "local storage permission denied" {
		t.Fatalf("expected sanitized error message, got %q", listPage.Items[0].Error)
	}
	assertNoLeaks("downloads.list failed", listPage)

	// 7. Transcription busy returns busy_transcribing without leaking paths or URLs.
	if err := svc.ensureEpisodeCoordinator().TryAcquire(ep19.ID, podcast.OpTranscription); err != nil {
		t.Fatal(err)
	}
	defer svc.ensureEpisodeCoordinator().Release(ep19.ID, podcast.OpTranscription)
	for _, m := range []string{"downloads.enqueue", "downloads.pause", "downloads.cancel"} {
		_, _, err := handler(context.Background(), m, []byte(`{"episodeId":"`+ep19.ID+`"}`))
		if control.ErrorCode(err) != control.CodeBusyTranscribing {
			t.Fatalf("%s during transcription: expected %s, got %v", m, control.CodeBusyTranscribing, err)
		}
		assertNoLeaks(m+" busy_transcribing", err.Error())
	}
}

func TestControlRedactsURLFallbackEpisodeTitlesFromParseFeed(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	signedAudioURL := "https://signed-cdn.example/private/untitled.mp3?sig=secret999&exp=123456"
	normalTitle := "Episode 2: Talking about [redacted]"
	rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Private Feed</title>
    <item>
      <guid>untitled-1</guid>
      <enclosure url="https://signed-cdn.example/private/untitled.mp3?sig=secret999&amp;exp=123456" length="2048" type="audio/mpeg" />
    </item>
    <item>
      <guid>normal-2</guid>
      <title>Episode 2: Talking about https://example.org</title>
      <enclosure url="https://signed-cdn.example/private/normal.mp3?sig=other888" length="2048" type="audio/mpeg" />
    </item>
  </channel>
</rss>`

	feedURL := "https://signed-cdn.example/feed.xml?feedkey=hidden"
	parsedFeedURL, err := url.Parse(feedURL)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := podcast.ParseFeed([]byte(rss), parsedFeedURL)
	if err != nil {
		t.Fatalf("ParseFeed: %v", err)
	}
	if len(preview.Episodes) != 2 || preview.Episodes[0].Title != signedAudioURL {
		t.Fatalf("expected ParseFeed fallback title=URL for untitled item, got %+v", preview.Episodes)
	}
	feed, err := st.SubscribePodcast(preview, feedURL)
	if err != nil {
		t.Fatalf("SubscribePodcast: %v", err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 10})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("QueryPodcastLibrary: len=%d err=%v", len(page.Items), err)
	}
	var untitledID, normalID string
	for _, it := range page.Items {
		if it.GUID == "untitled-1" {
			untitledID = it.ID
		} else if it.GUID == "normal-2" {
			normalID = it.ID
		}
	}
	if err := st.PodcastQueueAdd(untitledID); err != nil {
		t.Fatal(err)
	}
	if err := st.PodcastQueueAdd(normalID); err != nil {
		t.Fatal(err)
	}

	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)
	svc.SetControlFrontendReady(false)
	handler := ControlExtendedHandler(svc)

	assertNoSignedURL := func(label string, payload any) {
		t.Helper()
		raw, _ := json.Marshal(payload)
		s := string(raw)
		for _, bad := range []string{"signed-cdn.example", "secret999", "other888", "feedkey=hidden"} {
			if strings.Contains(s, bad) {
				t.Fatalf("%s leaked %q in %s", label, bad, s)
			}
		}
	}

	// episodes.search & queue.list
	for _, method := range []string{"episodes.search", "queue.list"} {
		data, _, err := handler(context.Background(), method, []byte(`{"limit":10}`))
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		assertNoSignedURL(method, data)
		epPage := data.(control.EpisodePage)
		var sawUntitled, sawNormal bool
		for _, it := range epPage.Items {
			if it.ID == untitledID {
				sawUntitled = true
				if it.Title != "" {
					t.Fatalf("%s untitled episode Title = %q, want empty", method, it.Title)
				}
			}
			if it.ID == normalID {
				sawNormal = true
				if it.Title != normalTitle {
					t.Fatalf("%s normal episode Title = %q, want %q", method, it.Title, normalTitle)
				}
			}
		}
		if !sawUntitled || !sawNormal {
			t.Fatalf("%s missing expected episodes: %+v", method, epPage.Items)
		}
	}

	// downloads.status / enqueue / list / pause / cancel
	for _, call := range []struct {
		method string
		params string
	}{
		{"downloads.status", `{"episodeId":"` + untitledID + `"}`},
		{"downloads.enqueue", `{"episodeId":"` + untitledID + `"}`},
		{"downloads.enqueue", `{"episodeId":"` + normalID + `"}`},
		{"downloads.list", `{"limit":10}`},
		{"downloads.pause", `{"episodeId":"` + untitledID + `"}`},
		{"downloads.cancel", `{"episodeId":"` + untitledID + `"}`},
	} {
		data, _, err := handler(context.Background(), call.method, []byte(call.params))
		if err != nil {
			t.Fatalf("%s: %v", call.method, err)
		}
		assertNoSignedURL(call.method, data)
		if call.method == "downloads.list" {
			dlPage := data.(control.DownloadPage)
			for _, it := range dlPage.Items {
				if it.EpisodeID == untitledID && it.Title != "" {
					t.Fatalf("downloads.list untitled Title = %q, want empty", it.Title)
				}
				if it.EpisodeID == normalID && it.Title != normalTitle {
					t.Fatalf("downloads.list normal Title = %q, want %q", it.Title, normalTitle)
				}
			}
		}
	}
}

func TestControlDownloadCancelCleanupFailureSanitizedAndRetryable(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://dl.example/rss.xml", Title: "Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Ep 1", URL: "https://dl.example/ep1.mp3", Bytes: 2048},
		},
	}, "https://dl.example/rss.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("QueryPodcastLibrary: len=%d err=%v", len(page.Items), err)
	}
	ep := page.Items[0]

	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)
	svc.SetControlFrontendReady(false)
	handler := ControlExtendedHandler(svc)

	// Enqueue then pause so a download row exists.
	if _, _, err := handler(context.Background(), "downloads.enqueue", []byte(`{"episodeId":"`+ep.ID+`"}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := handler(context.Background(), "downloads.pause", []byte(`{"episodeId":"`+ep.ID+`"}`)); err != nil {
		t.Fatal(err)
	}

	dlDir := svc.podcastMgr.DownloadDir()
	partPath := filepath.Join(dlDir, ".staging", ep.ID+".part")
	if err := os.MkdirAll(partPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partPath, "lock"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// First and second cancel fail with sanitized error (no local path disclosed).
	for attempt := 1; attempt <= 2; attempt++ {
		_, _, err := handler(context.Background(), "downloads.cancel", []byte(`{"episodeId":"`+ep.ID+`"}`))
		if err == nil {
			t.Fatalf("attempt %d: expected cancel error while non-empty staging dir exists", attempt)
		}
		if control.ErrorCode(err) != control.CodeInternalError {
			t.Fatalf("attempt %d: expected internal_error, got %v", attempt, err)
		}
		for _, bad := range []string{dir, dlDir, ".staging", ".part", "lock"} {
			if strings.Contains(err.Error(), bad) {
				t.Fatalf("attempt %d: cancel error leaked path token %q in %q", attempt, bad, err.Error())
			}
		}
	}

	// Replace non-empty dir with residual file -> retry cancel succeeds and removes it.
	if err := os.RemoveAll(partPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partPath, []byte("residual"), 0o600); err != nil {
		t.Fatal(err)
	}
	resData, _, err := handler(context.Background(), "downloads.cancel", []byte(`{"episodeId":"`+ep.ID+`"}`))
	if err != nil {
		t.Fatalf("retry cancel after recovery failed: %v", err)
	}
	res := resData.(control.DownloadMutationResult)
	if res.Action != "cancelled" || !res.Changed || res.Download.State != "cancelled" {
		t.Fatalf("unexpected retry cancel result: %+v", res)
	}
	if _, statErr := os.Stat(partPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected residual .part removed, statErr=%v", statErr)
	}

	// Final repeat cancel is idempotent already_cancelled.
	res2Data, _, err := handler(context.Background(), "downloads.cancel", []byte(`{"episodeId":"`+ep.ID+`"}`))
	if err != nil {
		t.Fatalf("idempotent repeat cancel failed: %v", err)
	}
	if res2 := res2Data.(control.DownloadMutationResult); res2.Action != "already_cancelled" || res2.Changed {
		t.Fatalf("unexpected idempotent repeat cancel: %+v", res2)
	}
}

func TestControlDownloadsListRespectsContextAndPagination(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)
	svc.SetControlFrontendReady(false)
	handler := ControlExtendedHandler(svc)

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := handler(canceledCtx, "downloads.list", []byte(`{"limit":1}`)); err == nil {
		t.Fatal("expected error for canceled context on downloads.list")
	} else {
		if control.ErrorCode(err) != control.CodeTimeout {
			t.Fatalf("canceled downloads.list error code = %q, want %q (err=%v)", control.ErrorCode(err), control.CodeTimeout, err)
		}
		if strings.Contains(err.Error(), dir) {
			t.Fatalf("canceled downloads.list error leaked dir: %q", err.Error())
		}
	}
}

func TestRegisteredApplicationHandlers(t *testing.T) {
	s := agentService(t)
	// Pin the v1 client contract independently of the registry, including
	// group names, behavior flags, and the transcript.get alias.
	want := []string{
		"playback", "playback.volume", "playback.mute", "status.follow", "guards.session", "guards.ifIdle", "sleep",
		"stations.get", "stations.countries", "stations.languages", "stations.tags", "catalog.status", "catalog.sync", "stations.custom.add", "stations.custom.remove", "history.remove", "history.clear",
		"podcasts.categories", "podcasts.charts", "podcasts.channel_shows", "podcasts.discover",
		"stations.play_url", "episodes.play_transient",
		"links.resolve", "stations.search", "stations.play", "favorites",
		"episodes.search", "episodes.query", "episodes.get", "episodes.play",
		"episodes.save", "episodes.mark", "episodes.dismiss_inbox",
		"feeds.refresh", "feeds.unsubscribe", "feeds.settings.get", "feeds.settings.update",
		"feeds.list", "feeds.get", "podcasts.search", "podcasts.preview", "podcasts.subscribe",
		"settings.get", "settings.update",
		"speech.task.status", "speech.task.cancel", "speech.runtime.setup", "speech.model.prepare", "speech.model.install", "speech.model.verify", "speech.model.remove",
		"downloads.stats", "downloads.remove",
		"queue", "queue.clear", "downloads", "speech.doctor", "speech.models",
		"transcription.status", "transcription.fetch", "transcription.start", "transcription.cancel",
		"transcript.read", "transcript.search",
		"bookmarks.list", "bookmarks.add", "bookmarks.edit", "bookmarks.delete",
	}
	slices.Sort(want)
	if got := ControlBackend(s).Capabilities(); !slices.Equal(got, want) {
		t.Fatalf("advertised capabilities %v, want %v", got, want)
	}
	h := ControlExtendedHandler(s)
	for _, method := range control.RegisteredMethods() {
		// The transport handles the handshake, playback commands and status.
		if method == "hello" || method == "status" || method == "status.follow" || strings.HasPrefix(method, "playback.") {
			continue
		}
		// Invalid params exercise routing without making network calls or writes.
		if _, handled, _ := h(t.Context(), method, []byte("[]")); !handled {
			t.Errorf("no application handler for %s", method)
		}
	}
}

func TestDownloadStatsAndCompletedRemoval(t *testing.T) {
	s, dir, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "Test", URL: "https://private.test/secret"}})
	ep := eps[0]
	h := ControlExtendedHandler(s)
	remove := func(want string) control.DownloadMutationResult {
		t.Helper()
		out, _, err := h(t.Context(), "downloads.remove", []byte(`{"episodeId":"`+ep.ID+`"}`))
		if want != "" {
			if control.ErrorCode(err) != want {
				t.Fatal(want, err)
			}
			return control.DownloadMutationResult{}
		}
		if err != nil {
			t.Fatal(err)
		}
		return out.(control.DownloadMutationResult)
	}
	stats := func() map[string]any {
		t.Helper()
		out, _, err := h(t.Context(), "downloads.stats", nil)
		raw, _ := json.Marshal(out)
		if err != nil || strings.Contains(string(raw), dir) || strings.Contains(string(raw), "directory") {
			t.Fatal(out, err)
		}
		return out.(map[string]any)
	}
	if remove("").Changed {
		t.Fatal("missing download")
	}
	path := filepath.Join(dir, "completed.audio")
	if err := os.WriteFile(path, []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	seed := func(state string) {
		if err := s.store.SavePodcastDownload(model.PodcastDownload{EpisodeID: ep.ID, State: state, Path: path, URL: ep.URL, Media: ep.Media(), Generation: 1}); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []string{model.DownloadQueued, model.DownloadDownloading} {
		seed(state)
		remove(control.CodeBusyDownloading)
		if st := stats(); st["active"] != 1 || st["activeBytes"] != int64(5) {
			t.Fatal(st)
		}
	}
	seed(model.DownloadPaused)
	if remove("").Changed {
		t.Fatal("paused download removed")
	}
	seed(model.DownloadComplete)
	if err := s.store.SavePodcastProgress(ep.ID, ep.Media(), 1000, 1000, true); err != nil {
		t.Fatal(err)
	}
	release := s.podcastMgr.ReservePlayback(ep.ID)
	remove(control.CodeBusyPlaying)
	release()
	s.mu.Lock()
	s.currentEpisodeID = ep.ID
	s.mu.Unlock()
	remove(control.CodeBusyPlaying)
	if st := stats(); st["playedReclaimable"] != 0 {
		t.Fatal(st)
	}
	s.mu.Lock()
	s.currentEpisodeID = ""
	s.mu.Unlock()
	if err := s.podcastCoord.TryAcquire(ep.ID, podcast.OpTranscription); err != nil {
		t.Fatal(err)
	}
	remove(control.CodeBusyTranscribing)
	s.podcastCoord.Release(ep.ID, podcast.OpTranscription)
	if st := stats(); st["playedReclaimable"] != 1 || st["playedReclaimableBytes"] != int64(5) || st["completed"] != 1 || st["completedBytes"] != int64(5) {
		t.Fatal(st)
	}
	if r := remove(""); !r.Changed || r.Action != "removed" || r.Download.State != "none" {
		t.Fatal(r)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if r := remove(""); r.Changed || r.Action != "no_completed_download" {
		t.Fatal(r)
	}
	if st := stats(); st["downloads"] != 0 || st["bytes"] != int64(0) {
		t.Fatal(st)
	}
	seed(model.DownloadComplete)
	if !remove("").Changed || remove("").Changed {
		t.Fatal("stale completion not cleared once")
	}
	if _, _, err := h(t.Context(), "downloads.remove", []byte(`{"episodeId":"missing"}`)); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatal(err)
	}
}

func TestControlReadResponsesOmitLocalPaths(t *testing.T) {
	// Recurring failure-mode guardrail: non-exempt read-only control responses
	// must never expose local filesystem paths or raw StorageSummary directory fields.
	const sentinel = "radio-desktop-private-path-sentinel"
	dir := filepath.Join(t.TempDir(), sentinel)
	if err := os.MkdirAll(filepath.Join(dir, "podcasts", "transcripts"), 0700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)
	svc.SetControlFrontendReady(false)

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{Title: "Privacy Show", URL: "https://private-feed.example/rss?token=secret"},
		Episodes: []model.PodcastEpisode{{GUID: "p1", URL: "https://private-cdn.example/p1.mp3?sig=secret", Title: "Episode One", DurationMs: 60_000}},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	epPage, err := svc.PodcastLibrary(t.Context(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 1})
	if err != nil || len(epPage.Items) != 1 {
		t.Fatalf("seed episode: %v %+v", err, epPage)
	}
	ep := epPage.Items[0]
	audioPath := filepath.Join(dir, "podcasts", "ep1.mp3")
	if err := os.WriteFile(audioPath, []byte("audio-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID: ep.ID, State: model.DownloadComplete, Path: audioPath, URL: ep.URL, Media: ep.Media(),
	}); err != nil {
		t.Fatal(err)
	}

	h := ControlExtendedHandler(svc)
	checks := []struct {
		method string
		params string
	}{
		{"catalog.status", `{}`},
		{"stations.search", `{}`},
		{"favorites.list", `{}`},
		{"feeds.list", `{}`},
		{"feeds.get", `{"feedId":"` + feed.ID + `"}`},
		{"feeds.settings.get", `{"feedId":"` + feed.ID + `"}`},
		{"episodes.search", `{}`},
		{"episodes.get", `{"episodeId":"` + ep.ID + `"}`},
		{"queue.list", `{}`},
		{"downloads.list", `{}`},
		{"downloads.status", `{"episodeId":"` + ep.ID + `"}`},
		{"downloads.stats", `{}`},
		{"speech.models", `{}`},
		{"speech.task.status", `{}`},
		{"transcription.status", `{"episodeId":"` + ep.ID + `"}`},
		{"sleep.get", `{}`},
	}
	for _, tc := range checks {
		out, handled, err := h(t.Context(), tc.method, []byte(tc.params))
		if !handled || err != nil {
			t.Errorf("%s failed: handled=%v err=%v", tc.method, handled, err)
			continue
		}
		if _, isRawStorage := out.(model.StorageSummary); isRawStorage {
			t.Errorf("%s returned raw model.StorageSummary containing local directory fields", tc.method)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Errorf("%s marshal: %v", tc.method, err)
			continue
		}
		text := string(raw)
		if strings.Contains(text, sentinel) {
			t.Errorf("%s leaked local filesystem path: %s", tc.method, text)
		}
		lower := strings.ToLower(text)
		if strings.Contains(lower, `"downloaddir"`) || strings.Contains(lower, `"datadir"`) {
			t.Errorf("%s exposed forbidden directory field: %s", tc.method, text)
		}
	}

	// Ensure no control*.go file directly returns model.StorageSummary without sanitizing paths.
	matches, err := filepath.Glob("control*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range matches {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "return s.StorageGetSummary(") {
			t.Errorf("%s directly returns raw Service.StorageGetSummary() without stripping local paths", name)
		}
	}
}

type tcpTestTransport struct{ addr string }

func (t *tcpTestTransport) Endpoint() string { return t.addr }
func (t *tcpTestTransport) Listen() (net.Listener, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, func() {}, err
	}
	t.addr = ln.Addr().String()
	return ln, func() { _ = ln.Close() }, nil
}
func (t *tcpTestTransport) Dial(ctx context.Context) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", t.addr)
}

func TestControlStatusFollowReceivesVolumeMutedWithoutPolling(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)

	var statusDispatches atomic.Int32
	cb := svc.ensureControl()
	cb.dispatchFn = func(req ControlFrontendRequest) error {
		if req.Method == "status" {
			statusDispatches.Add(1)
			go func() {
				vol := 80
				muted := false
				svc.RespondControlRequest(ControlFrontendResponse{
					RequestID: req.RequestID,
					OK:        true,
					Status: &control.PlaybackStatus{
						State:     "paused",
						Volume:    &vol,
						Muted:     &muted,
						SampledAt: time.Now().UTC().Format(time.RFC3339Nano),
						Source:    "frontend",
					},
				})
			}()
		}
		return nil
	}
	svc.SetControlFrontendReady(true)

	tr := &tcpTestTransport{}
	srv := control.NewServer(tr, ControlBackend(svc), ControlExtendedHandler(svc))
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	client := control.NewClient(tr)
	defer client.Close()

	followCtx, cancelFollow := context.WithCancel(context.Background())
	defer cancelFollow()
	events := make(chan control.PlaybackStatus, 16)
	followDone := make(chan error, 1)
	go func() {
		followDone <- client.FollowStatus(followCtx, func(s control.PlaybackStatus) error {
			events <- s
			return nil
		})
	}()

	waitEvent := func(desc string, match func(control.PlaybackStatus) bool) control.PlaybackStatus {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case ev := <-events:
				if match(ev) {
					return ev
				}
			case err := <-followDone:
				t.Fatalf("FollowStatus ended early while waiting for %s: %v", desc, err)
			case <-deadline:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}

	// 1. Initial paused status arrives (only 1 frontend status dispatch).
	initEv := waitEvent("initial paused status", func(s control.PlaybackStatus) bool {
		return s.State == "paused" && s.Volume != nil && *s.Volume == 80 && s.Muted != nil && !*s.Muted
	})
	_ = initEv

	// 2. SetVolume pushes updated volume to paused/idle status.follow with zero polling.
	if err := svc.SetVolume(42); err != nil {
		t.Fatal(err)
	}
	waitEvent("SetVolume(42)", func(s control.PlaybackStatus) bool {
		return s.Volume != nil && *s.Volume == 42 && s.Muted != nil && !*s.Muted
	})

	// 3. SetLiveSubtitleVolume pushes updated volume + muted to status.follow.
	if err := svc.SetLiveSubtitleVolume(65, true); err != nil {
		t.Fatal(err)
	}
	waitEvent("SetLiveSubtitleVolume(65, true)", func(s control.PlaybackStatus) bool {
		return s.Volume != nil && *s.Volume == 65 && s.Muted != nil && *s.Muted
	})

	// 4. Unsolicited frontend push (RequestID == "") broadcasts to status.follow and updates cached snapshot.
	pushVol, pushMuted := 30, false
	svc.RespondControlRequest(ControlFrontendResponse{
		RequestID: "",
		OK:        true,
		Status: &control.PlaybackStatus{
			State:     "paused",
			Volume:    &pushVol,
			Muted:     &pushMuted,
			SampledAt: time.Now().UTC().Format(time.RFC3339Nano),
			Source:    "frontend",
		},
	})
	waitEvent("unsolicited frontend push (vol=30, muted=false)", func(s control.PlaybackStatus) bool {
		return s.Volume != nil && *s.Volume == 30 && s.Muted != nil && !*s.Muted
	})

	snap := svc.backendStatusSnapshot()
	if snap.Volume == nil || *snap.Volume != 30 || snap.Muted == nil || *snap.Muted {
		t.Fatalf("backendStatusSnapshot did not cache volume/muted: %+v", snap)
	}

	// A rapid volume drag should deliver only the last value.
	for _, volume := range []int{60, 50, 42} {
		if err := svc.SetLiveSubtitleVolume(volume, false); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case ev := <-events:
		if ev.Volume == nil || *ev.Volume != 42 {
			t.Fatalf("expected final volume 42, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for coalesced volume")
	}

	// The next event should be the paused UI seek, without resuming playback.
	vol, pos, kind := 42, int64(60_000), "podcast"
	svc.RespondControlRequest(ControlFrontendResponse{
		OK: true,
		Status: &control.PlaybackStatus{
			MediaKind: &kind, State: "paused", PositionMs: &pos,
			Volume: &vol, Muted: &pushMuted, Source: "frontend",
		},
	})
	select {
	case ev := <-events:
		if ev.State != "paused" || ev.PositionMs == nil || *ev.PositionMs != pos {
			t.Fatalf("expected paused seek to 60000ms, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for paused seek")
	}

	// Verify zero polling happened while paused/idle (only the single initial status request).
	if got := statusDispatches.Load(); got != 1 {
		t.Fatalf("expected exactly 1 frontend status dispatch (zero polling while paused), got %d", got)
	}
	cancelFollow()
	<-followDone
}
