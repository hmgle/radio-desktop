package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/model"
	"radio-desktop/internal/network"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/store"
)

func TestPodcastServiceEndToEnd(t *testing.T) {
	audioPayload := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 2048)...)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed.xml":
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd" xmlns:podcast="https://podcastindex.org/namespace/1.0">
  <channel>
    <title>Desktop Pod</title>
    <itunes:author>Host A</itunes:author>
    <item>
      <guid>g1</guid>
      <title>First Episode</title>
      <itunes:duration>10:00</itunes:duration>
      <enclosure url="%s/ep1.mp3" type="audio/mpeg" length="%d"/>
      <podcast:chapters url="%s/chapters.json" type="application/json+chapters"/>
      <podcast:transcript url="%s/ep1.vtt" type="text/vtt" language="en"/>
    </item>
  </channel>
</rss>`, srv.URL, len(audioPayload), srv.URL, srv.URL)
		case "/ep1.mp3":
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("ETag", `"e1"`)
			http.ServeContent(w, r, "ep1.mp3", time.Unix(1700000000, 0), strings.NewReader(string(audioPayload)))
		case "/chapters.json":
			fmt.Fprint(w, `{"chapters":[{"startTime":0,"title":"Intro"},{"startTime":120,"title":"Main"}]}`)
		case "/ep1.vtt":
			w.Header().Set("Content-Type", "text/vtt")
			fmt.Fprint(w, "WEBVTT\n\n00:00.000 --> 00:02.000\nWelcome\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, nil)
	netSess, err := StartNetwork(svc)
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()
	ConfigurePodcasts(svc, dir)
	StartPodcasts(svc)
	defer Close(svc)

	ctx := context.Background()

	// Preview & subscribe.
	preview, err := svc.PodcastPreview(ctx, srv.URL+"/feed.xml")
	if err != nil || preview.Feed.Title != "Desktop Pod" || len(preview.Episodes) != 1 {
		t.Fatalf("PodcastPreview: %+v, %v", preview, err)
	}
	feed, err := svc.PodcastSubscribe(ctx, srv.URL+"/feed.xml")
	if err != nil || !feed.Subscribed {
		t.Fatalf("PodcastSubscribe: %+v, %v", feed, err)
	}
	feeds, err := svc.PodcastListFeeds(ctx, "")
	if err != nil || len(feeds) != 1 || feeds[0].UnplayedCount != 1 {
		t.Fatalf("PodcastListFeeds: %+v, %v", feeds, err)
	}

	page, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("PodcastLibrary: %+v, %v", page, err)
	}
	ep := page.Items[0]

	// Per-show settings affect PlayEpisode output.
	if _, err := svc.PodcastUpdateShowSettings(feed.ID, model.PodcastShowSettings{
		Speed:       1.5,
		SkipBack:    10,
		SkipForward: 30,
		SkipIntro:   20,
	}); err != nil {
		t.Fatal(err)
	}

	playInfo, err := svc.PodcastPlayEpisode(ep.ID, false)
	if err != nil {
		t.Fatalf("PodcastPlayEpisode: %v", err)
	}
	if playInfo.Offline || playInfo.Rate != 1.5 || playInfo.SkipBack != 10 || playInfo.SkipForward != 30 || playInfo.StartMs != 20_000 {
		t.Fatalf("unexpected playInfo: %+v", playInfo)
	}

	// Verify OS NowPlaying received podcast metadata & seek/next/prev commands.
	npInfo := svc.np.buildInfo(nil)
	if npInfo.Title != "First Episode" || npInfo.Artist != "Desktop Pod" || npInfo.Rate != 1.5 || npInfo.Commands&mygo.MediaSeek == 0 {
		t.Fatalf("unexpected podcast NowPlayingInfo: %+v", npInfo)
	}

	// Report progress and verify persisted status.
	if err := svc.PodcastReportProgress(playInfo.SessionID, ep.ID, 45_000, 600_000, false, 1.5); err != nil {
		t.Fatal(err)
	}
	stSnap, err := svc.GetStatus()
	if err != nil || stSnap.LastMediaKind != "podcast" || stSnap.LastEpisodeID != ep.ID {
		t.Fatalf("unexpected status snapshot: %+v, %v", stSnap, err)
	}

	// Sleep timer end-of-episode mode arms & clears on StopPlayback.
	timer, err := svc.SetSleepTimerEnd()
	if err != nil || timer.Mode != "end" {
		t.Fatalf("SetSleepTimerEnd: %+v, %v", timer, err)
	}
	StopPlayback(svc)
	if got := svc.GetSleepTimer(); got.Mode != "" {
		t.Fatalf("expected sleep end cleared on StopPlayback, got %+v", got)
	}

	// Chapters, bookmarks, and transcript.
	chs, err := svc.PodcastChapters(ctx, ep.ID)
	if err != nil || len(chs) != 2 || chs[1].PositionMs != 120_000 {
		t.Fatalf("PodcastChapters: %+v, %v", chs, err)
	}
	bm, err := svc.PodcastAddBookmark(ep.ID, 30_000, "Nice insight")
	if err != nil {
		t.Fatal(err)
	}
	bms, err := svc.PodcastListBookmarks(ep.ID)
	if err != nil || len(bms) != 1 || bms[0].ID != bm.ID {
		t.Fatalf("PodcastListBookmarks: %+v, %v", bms, err)
	}
	cues, err := svc.PodcastLoadTranscript(ctx, ep.ID)
	if err != nil || len(cues) != 1 || cues[0].Text != "Welcome" {
		t.Fatalf("PodcastLoadTranscript: %+v, %v", cues, err)
	}

	// Enqueue offline download -> wait for complete -> PodcastPlayEpisode uses loopback Range URL.
	if _, err := svc.PodcastDownloadEnqueue(ep.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		gotEp, _ := svc.PodcastGetEpisode(ep.ID)
		if gotEp.OfflineAvailable {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	offlinePlay, err := svc.PodcastPlayEpisode(ep.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if !offlinePlay.Offline || !strings.HasPrefix(offlinePlay.PlayURL, "http://127.0.0.1:") || offlinePlay.StartMs != 0 {
		t.Fatalf("expected offline loopback playback from start, got %+v", offlinePlay)
	}
	// Verify Range request works against the returned offline PlayURL.
	req, _ := http.NewRequest(http.MethodGet, offlinePlay.PlayURL, nil)
	req.Header.Set("Range", "bytes=0-2")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("offline PlayURL Range status = %d, want 206", resp.StatusCode)
	}
}

func TestPodcastReportProgressSessionGuardAndStopGrace(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.test/feed.xml", Title: "Guard Pod"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Ep 1", URL: "https://example.test/ep1.mp3", Bytes: 1000, DurationMs: 600_000},
			{GUID: "g2", Title: "Ep 2", URL: "https://example.test/ep2.mp3", Bytes: 2000, DurationMs: 600_000},
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePodcastShowSettings(feed.ID, model.PodcastShowSettings{SkipIntro: 25}); err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("list: %+v, %v", page, err)
	}
	ep1 := page.Items[0]
	ep2 := page.Items[1]

	svc := New(st, nil)
	defer Close(svc)

	// Start session 1 on ep1.
	play1, err := svc.PodcastPlayEpisode(ep1.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.PodcastReportProgress(play1.SessionID, ep1.ID, 120_000, 600_000, false, 1.0); err != nil {
		t.Fatal(err)
	}

	// Zero session ID must be ignored (cannot overwrite breakpoint with 0).
	if err := svc.PodcastReportProgress(0, ep1.ID, 0, 600_000, false, 1.0); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.PodcastGetEpisode(ep1.ID)
	if got.PositionMs != 120_000 {
		t.Fatalf("sessionID=0 overwrote progress: pos=%d", got.PositionMs)
	}

	// Transition to idle (as player.finishVod / stop does) BEFORE final report arrives:
	// the immediately stopped session's final report must still be accepted.
	svc.ReportPlaybackState("idle", play1.SessionID)
	if err := svc.PodcastReportProgress(play1.SessionID, ep1.ID, 600_000, 600_000, true, 1.0); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.PodcastGetEpisode(ep1.ID)
	if !got.Completed || got.PositionMs != 600_000 {
		t.Fatalf("expected stopped-session final report persisted, got completed=%v pos=%d", got.Completed, got.PositionMs)
	}

	// Even after idle, a late report with completed=false cannot un-complete ep1.
	if err := svc.PodcastReportProgress(play1.SessionID, ep1.ID, 595_000, 600_000, false, 1.0); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.PodcastGetEpisode(ep1.ID)
	if !got.Completed {
		t.Fatalf("late completed=false cleared completed flag")
	}

	// Starting a new session on ep2 invalidates session 1's stopped grace slot.
	play2, err := svc.PodcastPlayEpisode(ep2.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.PodcastReportProgress(play1.SessionID, ep1.ID, 10_000, 600_000, false, 1.0); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.PodcastGetEpisode(ep1.ID)
	if got.PositionMs == 10_000 {
		t.Fatalf("superseded session 1 overwrote ep1 progress after session 2 started")
	}

	// Stopped-session grace slot still enforces media snapshot: if feed refresh
	// changes ep2's media before session 2's post-stop report lands, it is ignored.
	svc.ReportPlaybackState("idle", play2.SessionID)
	if _, err := st.RefreshMergePodcast(feed, &model.PodcastPreview{
		Feed: feed,
		Episodes: []model.PodcastEpisode{
			{GUID: ep1.GUID, Title: ep1.Title, URL: ep1.URL, Bytes: ep1.Bytes, DurationMs: ep1.DurationMs},
			{GUID: ep2.GUID, Title: ep2.Title, URL: ep2.URL, Bytes: ep2.Bytes + 500, DurationMs: ep2.DurationMs},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.PodcastReportProgress(play2.SessionID, ep2.ID, 333_000, 600_000, true, 1.0); err != nil {
		t.Fatal(err)
	}
	got2, _ := svc.PodcastGetEpisode(ep2.ID)
	if got2.Completed || got2.PositionMs == 333_000 {
		t.Fatalf("stopped session bypassed media snapshot guard: %+v", got2)
	}

	// Replaying completed ep1 starts at SkipIntro (25s) and resets completed=false.
	replay1, err := svc.PodcastPlayEpisode(ep1.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if replay1.StartMs != 25_000 || replay1.Episode.Completed || replay1.Episode.PositionMs != 25_000 {
		t.Fatalf("unexpected replay info: startMs=%d completed=%v pos=%d", replay1.StartMs, replay1.Episode.Completed, replay1.Episode.PositionMs)
	}
	got, _ = svc.PodcastGetEpisode(ep1.ID)
	if got.Completed || got.PositionMs != 25_000 {
		t.Fatalf("replay did not reset stored progress: completed=%v pos=%d", got.Completed, got.PositionMs)
	}
}

func TestPodcastDownloadPowerLeaseAndStartupOrdering(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		fmt.Fprint(w, "ID3sample-audio-payload")
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := st.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: srv.URL + "/rss.xml", Title: "Power Pod"},
		Episodes: []model.PodcastEpisode{{GUID: "ep1", Title: "Ep 1", URL: srv.URL + "/audio.mp3", Mime: "audio/mpeg"}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all"})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("list: %+v, %v", page, err)
	}
	ep := page.Items[0]

	// Pre-seed a queued download BEFORE startup to verify ConfigurePodcasts does not
	// launch workers before OnPowerStateChange is wired (race-free under -race).
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID: ep.ID,
		State:     model.DownloadQueued,
	}); err != nil {
		t.Fatal(err)
	}

	svc := New(st, nil)
	defer Close(svc)
	ConfigurePodcasts(svc, dir)

	// ConfigurePodcasts alone must not start downloading queued jobs.
	time.Sleep(50 * time.Millisecond)
	if dl, _, _ := st.GetPodcastDownload(ep.ID); dl.State != model.DownloadQueued {
		t.Fatalf("expected queued download idle before StartPodcasts, got %+v", dl)
	}

	var lastKeepRunning atomic.Bool
	var sawHeld atomic.Bool
	svc.OnPowerStateChange = func() {
		keep := ShouldKeepRunning(svc)
		if keep {
			sawHeld.Store(true)
		}
		lastKeepRunning.Store(keep)
	}
	StartPodcasts(svc)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := svc.PodcastGetEpisode(ep.ID)
		if got.OfflineAvailable && !ShouldKeepRunning(svc) && !lastKeepRunning.Load() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	got, _ := svc.PodcastGetEpisode(ep.ID)
	if !got.OfflineAvailable {
		t.Fatalf("expected download completed after StartPodcasts")
	}
	if !sawHeld.Load() {
		t.Fatalf("expected power lease to be requested while download was active")
	}
	if ShouldKeepRunning(svc) || lastKeepRunning.Load() {
		t.Fatalf("expected power lease released after download exited active map")
	}
}

func TestPodcastWebpageAutoDiscoveryPreviewAndSubscribe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/feed.xml" {
			fmt.Fprint(w, `<rss version="2.0"><channel><title>Discovered Show</title><item><guid>1</guid><title>Ep 1</title><enclosure url="https://example.com/audio.mp3" type="audio/mpeg"/></item></channel></rss>`)
			return
		}
		fmt.Fprint(w, `<html><head><link rel="alternate" type="application/rss+xml" href="/feed.xml"></head><body>Hello</body></html>`)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)

	ctx := context.Background()
	preview, err := svc.PodcastPreview(ctx, srv.URL)
	if err != nil {
		t.Fatalf("PodcastPreview(webpage): %v", err)
	}
	if preview.SubscriptionURL != srv.URL+"/feed.xml" {
		t.Fatalf("expected discovered SubscriptionURL=%q, got %q", srv.URL+"/feed.xml", preview.SubscriptionURL)
	}
	feed, err := svc.PodcastSubscribe(ctx, preview.SubscriptionURL)
	if err != nil || feed.Title != "Discovered Show" {
		t.Fatalf("PodcastSubscribe(preview.SubscriptionURL): %+v, %v", feed, err)
	}
	// Direct webpage subscribe also succeeds via HTML discovery fallback.
	feed2, err := svc.PodcastSubscribe(ctx, srv.URL)
	if err != nil || feed2.ID != feed.ID {
		t.Fatalf("PodcastSubscribe(webpage): %+v, %v", feed2, err)
	}
}

func TestCurrentFavoriteSyncsForActivePodcastEpisode(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: "https://example.test/rss.xml", Title: "Fav Pod"},
		Episodes: []model.PodcastEpisode{{GUID: "g1", Title: "Ep 1", URL: "https://example.test/1.mp3"}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	page, _ := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all"})
	ep := page.Items[0]

	svc := New(st, nil)
	defer Close(svc)

	var uiUpdates atomic.Int32
	svc.OnUIStateChange = func() { uiUpdates.Add(1) }

	// SetSleepTimerEnd requires an active podcast session (rejected when idle/ready).
	if _, err := svc.SetSleepTimerEnd(); err == nil {
		t.Fatal("expected SetSleepTimerEnd error when no podcast session is active")
	}

	if _, err := svc.PodcastPlayEpisode(ep.ID, false); err != nil {
		t.Fatal(err)
	}
	if CurrentFavorite(svc) {
		t.Fatal("expected CurrentFavorite false before saving episode")
	}

	uiUpdates.Store(0)
	if err := svc.PodcastSaveEpisode(ep.ID, true); err != nil {
		t.Fatal(err)
	}
	if !CurrentFavorite(svc) || uiUpdates.Load() == 0 {
		t.Fatalf("expected CurrentFavorite true and UI update, fav=%v updates=%d", CurrentFavorite(svc), uiUpdates.Load())
	}

	uiUpdates.Store(0)
	if err := svc.PodcastSaveEpisode(ep.ID, false); err != nil {
		t.Fatal(err)
	}
	if CurrentFavorite(svc) || uiUpdates.Load() == 0 {
		t.Fatalf("expected CurrentFavorite false and UI update after unsave, fav=%v updates=%d", CurrentFavorite(svc), uiUpdates.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPodcastDirectoryAnnotatesSubscriptionsAfterNetworkFetch(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Pre-subscribe show B so we can unsubscribe it while lookup/search is in flight.
	feedB, err := st.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: "https://example.test/b.xml", Title: "Show B"},
		Episodes: []model.PodcastEpisode{{GUID: "gb", Title: "Ep B", URL: "https://example.test/b.mp3"}},
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	inFlight := make(chan struct{})
	release := make(chan struct{})
	var signalled atomic.Bool
	var releaseOnce sync.Once
	closeRelease := func() { releaseOnce.Do(func() { close(release) }) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if signalled.CompareAndSwap(false, true) {
			close(inFlight)
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		switch r.URL.Path {
		case "/lookup":
			fmt.Fprint(w, `{"results":[
				{"wrapperType":"artist","artistId":125443881,"artistName":"NPR"},
				{"wrapperType":"track","kind":"podcast","collectionId":1,"collectionName":"Show A","artistId":125443881,"artistName":"NPR","feedUrl":"https://example.test/a.xml"},
				{"wrapperType":"track","kind":"podcast","collectionId":2,"collectionName":"Show B","artistId":125443881,"artistName":"NPR","feedUrl":"https://example.test/b.xml"}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer func() {
		closeRelease()
		cancel()
		srv.Close()
	}()

	targetURL, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = targetURL.URL.Scheme
		clone.URL.Host = targetURL.URL.Host
		return srv.Client().Transport.RoundTrip(clone)
	})

	svc := New(st, nil)
	defer Close(svc)
	svc.podcastClient = podcast.NewClient(rt)

	type lookupRes struct {
		items []model.PodcastDirectoryItem
		err   error
	}
	done := make(chan lookupRes, 1)
	go func() {
		items, lerr := svc.PodcastChannelShows(ctx, "125443881", "US", 50)
		done <- lookupRes{items: items, err: lerr}
	}()

	select {
	case <-inFlight:
	case res := <-done:
		t.Fatalf("PodcastChannelShows exited before reaching server: items=%+v err=%v", res.items, res.err)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for PodcastChannelShows to reach server: %v", ctx.Err())
	}

	// Mutate subscriptions while the HTTP lookup is still in flight:
	// subscribe to Show A and unsubscribe from Show B.
	feedA, err := st.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: "https://example.test/a.xml", Title: "Show A"},
		Episodes: []model.PodcastEpisode{{GUID: "ga", Title: "Ep A", URL: "https://example.test/a.mp3"}},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UnsubscribePodcast(feedB.ID); err != nil {
		t.Fatal(err)
	}
	closeRelease()

	var res lookupRes
	select {
	case res = <-done:
	case <-ctx.Done():
		t.Fatalf("timed out waiting for PodcastChannelShows result: %v", ctx.Err())
	}
	if res.err != nil || len(res.items) != 2 {
		t.Fatalf("PodcastChannelShows: %+v, %v", res.items, res.err)
	}
	if res.items[0].LocalFeedID != feedA.ID {
		t.Fatalf("expected Show A annotated with %q after in-flight subscribe, got %q", feedA.ID, res.items[0].LocalFeedID)
	}
	if res.items[1].LocalFeedID != "" {
		t.Fatalf("expected Show B unannotated after in-flight unsubscribe, got %q", res.items[1].LocalFeedID)
	}
}

func TestPodcastPreviewAndSubscribeDoNotRefetchOnLimitOrHTTPError(t *testing.T) {
	var limitHits atomic.Int32
	var err500Hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/huge.xml":
			limitHits.Add(1)
			w.Header().Set("Content-Length", strconv.FormatInt(60<<20, 10))
			w.WriteHeader(http.StatusOK)
		case "/broken.xml":
			err500Hits.Add(1)
			http.Error(w, "upstream down", http.StatusInternalServerError)
		case "/page-to-huge":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><head><link rel="alternate" type="application/rss+xml" href="/huge.xml"></head><body>Hi</body></html>`)
		case "/many.xml":
			var b strings.Builder
			b.WriteString(`<rss version="2.0"><channel><title>Many Episodes</title>`)
			for i := 1; i <= 15; i++ {
				fmt.Fprintf(&b, `<item><guid>e-%d</guid><title>Ep %d</title><enclosure url="https://example.com/%d.mp3" type="audio/mpeg"/></item>`, i, i, i)
			}
			b.WriteString(`</channel></rss>`)
			fmt.Fprint(w, b.String())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	ctx := context.Background()

	// Preview on oversized feed must NOT trigger fallback Discover re-fetch.
	if _, err := svc.PodcastPreview(ctx, srv.URL+"/huge.xml"); !errors.Is(err, podcast.ErrLimit) {
		t.Fatalf("expected ErrLimit from PodcastPreview, got %v", err)
	}
	if got := limitHits.Load(); got != 1 {
		t.Fatalf("expected 1 HTTP request for oversized preview, got %d", got)
	}

	// Subscribe on oversized feed must NOT trigger fallback Discover re-fetch.
	if _, err := svc.PodcastSubscribe(ctx, srv.URL+"/huge.xml"); !errors.Is(err, podcast.ErrLimit) {
		t.Fatalf("expected ErrLimit from PodcastSubscribe, got %v", err)
	}
	if got := limitHits.Load(); got != 2 {
		t.Fatalf("expected 2 total HTTP requests (1 preview + 1 subscribe), got %d", got)
	}

	// HTTP 500 must NOT trigger fallback Discover re-fetch.
	if _, err := svc.PodcastPreview(ctx, srv.URL+"/broken.xml"); err == nil || !strings.Contains(err.Error(), "radio:podcastHTTP: 500") {
		t.Fatalf("expected HTTP 500 error, got %v", err)
	}
	if got := err500Hits.Load(); got != 1 {
		t.Fatalf("expected 1 HTTP request for 500 preview, got %d", got)
	}

	// HTML discovery pointing to an oversized feed should propagate ErrLimit rather than ErrInvalidFeed.
	if _, err := svc.PodcastPreview(ctx, srv.URL+"/page-to-huge"); !errors.Is(err, podcast.ErrLimit) {
		t.Fatalf("expected ErrLimit from discovered oversized feed preview, got %v", err)
	}
	if _, err := svc.PodcastSubscribe(ctx, srv.URL+"/page-to-huge"); !errors.Is(err, podcast.ErrLimit) {
		t.Fatalf("expected ErrLimit from discovered oversized feed subscribe, got %v", err)
	}

	// Preview truncates at DefaultPreviewEpisodes while Subscribe saves all episodes.
	preview, err := svc.PodcastPreview(ctx, srv.URL+"/many.xml")
	if err != nil {
		t.Fatalf("PodcastPreview(many.xml): %v", err)
	}
	if len(preview.Episodes) != podcast.DefaultPreviewEpisodes || !preview.EpisodesTruncated {
		t.Fatalf("expected %d truncated preview episodes, got len=%d truncated=%v", podcast.DefaultPreviewEpisodes, len(preview.Episodes), preview.EpisodesTruncated)
	}
	feed, err := svc.PodcastSubscribe(ctx, srv.URL+"/many.xml")
	if err != nil {
		t.Fatalf("PodcastSubscribe(many.xml): %v", err)
	}
	page, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 50})
	if err != nil || page.Total != 15 {
		t.Fatalf("expected all 15 episodes subscribed, got total=%d err=%v", page.Total, err)
	}
}

type errAfterPrefixReader struct {
	prefix []byte
	offset int
	err    error
}

func (r *errAfterPrefixReader) Read(p []byte) (int, error) {
	if r.offset < len(r.prefix) {
		n := copy(p, r.prefix[r.offset:])
		r.offset += n
		return n, nil
	}
	return 0, r.err
}

func TestPodcastInvalidFeedNoRefetchAndSinglePassHTMLDiscovery(t *testing.T) {
	var noEnclRSS strings.Builder
	noEnclRSS.WriteString(`<rss version="2.0"><channel><title>Show</title>`)
	pad := strings.Repeat("z", 11*1024)
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&noEnclRSS, `<item><guid>x-%d</guid><title>Item %d</title><description>%s</description></item>`, i, i, pad)
	}
	noEnclRSS.WriteString(`</channel></rss>`)
	noEnclPayload := noEnclRSS.String()

	var noEnclHits, tailBrokenHits, htmlPageHits, multiPageHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/no-enclosure.xml":
			noEnclHits.Add(1)
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, noEnclPayload)
		case "/tail-broken.xml":
			tailBrokenHits.Add(1)
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, `<rss version="2.0"><channel><title>Show</title><item><guid>1</guid><title>Ep 1</title><enclosure url="https://example.com/1.mp3" type="audio/mpeg"/></item><broken`)
		case "/single-html":
			htmlPageHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<!DOCTYPE html><html><head><link rel="alternate" type="application/rss+xml" href="/ok.xml"></head><body>Page</body></html>`)
		case "/single-html-503":
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<!DOCTYPE html><html><head><link rel="alternate" type="application/rss+xml" href="/feed-503.xml"></head><body>Page</body></html>`)
		case "/feed-503.xml":
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		case "/multi-html":
			multiPageHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head><link rel="alternate" type="application/rss+xml" href="/ok.xml"><link rel="alternate" type="application/atom+xml" href="/ok2.xml"></head><body>Multi</body></html>`)
		case "/ok.xml":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, `<rss version="2.0"><channel><title>Discovered OK</title><item><guid>1</guid><title>Ep 1</title><enclosure url="https://example.com/1.mp3" type="audio/mpeg"/></item></channel></rss>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	ctx := context.Background()

	// 1. ~11 MiB RSS with recognized <rss> root and 0 enclosures must NOT be fetched twice.
	if _, err := svc.PodcastPreview(ctx, srv.URL+"/no-enclosure.xml"); !errors.Is(err, podcast.ErrInvalidFeed) || err.Error() != podcast.ErrInvalidFeed.Error() {
		t.Fatalf("PodcastPreview(no-enclosure.xml): got %v", err)
	}
	if _, err := svc.PodcastSubscribe(ctx, srv.URL+"/no-enclosure.xml"); !errors.Is(err, podcast.ErrInvalidFeed) || err.Error() != podcast.ErrInvalidFeed.Error() {
		t.Fatalf("PodcastSubscribe(no-enclosure.xml): got %v", err)
	}
	if got := noEnclHits.Load(); got != 2 {
		t.Fatalf("expected 2 total hits (1 preview + 1 subscribe) for no-enclosure RSS, got %d", got)
	}

	// 2. Tail-corrupted RSS must NOT be fetched twice.
	if _, err := svc.PodcastPreview(ctx, srv.URL+"/tail-broken.xml"); !errors.Is(err, podcast.ErrInvalidFeed) || err.Error() != podcast.ErrInvalidFeed.Error() {
		t.Fatalf("PodcastPreview(tail-broken.xml): got %v", err)
	}
	if _, err := svc.PodcastSubscribe(ctx, srv.URL+"/tail-broken.xml"); !errors.Is(err, podcast.ErrInvalidFeed) || err.Error() != podcast.ErrInvalidFeed.Error() {
		t.Fatalf("PodcastSubscribe(tail-broken.xml): got %v", err)
	}
	if got := tailBrokenHits.Load(); got != 2 {
		t.Fatalf("expected 2 total hits (1 preview + 1 subscribe) for tail-broken RSS, got %d", got)
	}

	// 3. HTML webpage discovery reuses the first HTTP response (only 1 GET to HTML page per call).
	prev, err := svc.PodcastPreview(ctx, srv.URL+"/single-html")
	if err != nil || prev.Feed.Title != "Discovered OK" || prev.SubscriptionURL != srv.URL+"/ok.xml" {
		t.Fatalf("PodcastPreview(single-html): prev=%+v err=%v", prev, err)
	}
	if got := htmlPageHits.Load(); got != 1 {
		t.Fatalf("expected 1 GET to single-html on preview, got %d", got)
	}
	feed, err := svc.PodcastSubscribe(ctx, srv.URL+"/single-html")
	if err != nil || feed.Title != "Discovered OK" {
		t.Fatalf("PodcastSubscribe(single-html): feed=%+v err=%v", feed, err)
	}
	if got := htmlPageHits.Load(); got != 2 {
		t.Fatalf("expected 2 total GETs to single-html (1 preview + 1 subscribe), got %d", got)
	}

	// 4. Multi-candidate HTML returns candidates on preview and ErrInvalidFeed on subscribe, 1 GET each.
	multiPrev, err := svc.PodcastPreview(ctx, srv.URL+"/multi-html")
	if err != nil || len(multiPrev.CandidateURLs) != 2 {
		t.Fatalf("PodcastPreview(multi-html): prev=%+v err=%v", multiPrev, err)
	}
	if _, err := svc.PodcastSubscribe(ctx, srv.URL+"/multi-html"); !errors.Is(err, podcast.ErrInvalidFeed) {
		t.Fatalf("PodcastSubscribe(multi-html): expected ErrInvalidFeed, got %v", err)
	}
	if got := multiPageHits.Load(); got != 2 {
		t.Fatalf("expected 2 total GETs to multi-html (1 preview + 1 subscribe), got %d", got)
	}

	// 5. Follow-up HTTP 503 on discovered feed is propagated (not masked as ErrInvalidFeed).
	if _, err := svc.PodcastPreview(ctx, srv.URL+"/single-html-503"); err == nil || !strings.Contains(err.Error(), "radio:podcastHTTP: 503") {
		t.Fatalf("PodcastPreview(single-html-503): expected 503 error, got %v", err)
	}
	if _, err := svc.PodcastSubscribe(ctx, srv.URL+"/single-html-503"); err == nil || !strings.Contains(err.Error(), "radio:podcastHTTP: 503") {
		t.Fatalf("PodcastSubscribe(single-html-503): expected 503 error, got %v", err)
	}

	// 6. Read failure during HTML discovery body drain is propagated (not masked as ErrInvalidFeed).
	readBoom := errors.New("html-body-read-failed")
	svc.podcastClient = podcast.NewClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/html"}},
			Body: io.NopCloser(&errAfterPrefixReader{
				prefix: []byte(`<!DOCTYPE html><html><head><link rel="alternate" type="application/rss+xml" href="/ok.xml"></head>`),
				err:    readBoom,
			}),
			Request: req,
		}, nil
	}))
	if _, err := svc.PodcastPreview(ctx, "https://broken-html.test/"); !errors.Is(err, readBoom) {
		t.Fatalf("PodcastPreview(broken-html): expected %v, got %v", readBoom, err)
	}
	if _, err := svc.PodcastSubscribe(ctx, "https://broken-html.test/"); !errors.Is(err, readBoom) {
		t.Fatalf("PodcastSubscribe(broken-html): expected %v, got %v", readBoom, err)
	}
}

func TestPodcastBrowseShowAndTransientPlayback(t *testing.T) {
	var feedHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/feed.xml" {
			feedHits.Add(1)
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd" xmlns:psc="http://podlove.org/simple-chapters">
  <channel>
    <title>Browse Show</title>
    <itunes:author>Browse Host</itunes:author>
    <description>Show overview</description>
    <itunes:image href="http://`+r.Host+`/cover.png"/>
    <item>
      <guid>ep-1</guid>
      <title>Episode One</title>
      <description>Full show notes for episode one.</description>
      <pubDate>Tue, 10 Dec 2026 10:00:00 GMT</pubDate>
      <enclosure url="http://`+r.Host+`/ep1.mp3" type="audio/mpeg" length="12345"/>
      <itunes:duration>10:00</itunes:duration>
      <psc:chapters version="1.2">
        <psc:chapter start="00:00:00" title="Intro"/>
        <psc:chapter start="00:02:30" title="Main Topic"/>
      </psc:chapters>
    </item>
    <item>
      <guid>ep-2</guid>
      <title>Episode Two</title>
      <description>Full show notes for episode two.</description>
      <pubDate>Mon, 09 Dec 2026 10:00:00 GMT</pubDate>
      <enclosure url="http://`+r.Host+`/ep2.mp3" type="audio/mpeg" length="23456"/>
      <itunes:duration>20:00</itunes:duration>
    </item>
    <item>
      <guid>ep-3</guid>
      <title>Episode Three</title>
      <description>Full show notes for episode three.</description>
      <pubDate>Sun, 08 Dec 2026 10:00:00 GMT</pubDate>
      <enclosure url="http://`+r.Host+`/ep3.mp3" type="audio/mpeg" length="34567"/>
      <itunes:duration>30:00</itunes:duration>
    </item>
  </channel>
</rss>`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	ConfigurePodcasts(svc, t.TempDir())

	ctx := context.Background()
	feedURL := srv.URL + "/feed.xml"

	// 1. PodcastBrowseShow with limit=2 stops early while preserving full show notes & chapters.
	browsed, err := svc.PodcastBrowseShow(ctx, feedURL, "", 2)
	if err != nil {
		t.Fatalf("PodcastBrowseShow(2): %v", err)
	}
	if len(browsed.Episodes) != 2 || !browsed.EpisodesTruncated {
		t.Fatalf("expected 2 truncated browse episodes, got len=%d truncated=%v", len(browsed.Episodes), browsed.EpisodesTruncated)
	}
	if browsed.Episodes[0].Description != "Full show notes for episode one." {
		t.Fatalf("expected full description in browse mode, got %q", browsed.Episodes[0].Description)
	}
	if len(browsed.Episodes[0].Chapters) != 2 {
		t.Fatalf("expected embedded chapters in browse mode, got %+v", browsed.Episodes[0].Chapters)
	}
	if browsed.Feed.Subscribed {
		t.Fatal("expected unsubscribed feed before subscribing")
	}

	// Repeat with limit <= cached limit hits memory cache (no extra HTTP fetch).
	if _, err := svc.PodcastBrowseShow(ctx, feedURL, "", 2); err != nil {
		t.Fatalf("PodcastBrowseShow(cached): %v", err)
	}
	if got := feedHits.Load(); got != 1 {
		t.Fatalf("expected 1 HTTP hit after cached browse, got %d", got)
	}

	// Requesting limit=0 loads all episodes and populates full cache.
	fullBrowse, err := svc.PodcastBrowseShow(ctx, feedURL, "", 0)
	if err != nil {
		t.Fatalf("PodcastBrowseShow(0): %v", err)
	}
	if len(fullBrowse.Episodes) != 3 || fullBrowse.EpisodesTruncated {
		t.Fatalf("expected 3 full browse episodes, got len=%d truncated=%v", len(fullBrowse.Episodes), fullBrowse.EpisodesTruncated)
	}
	if got := feedHits.Load(); got != 2 {
		t.Fatalf("expected 2 HTTP hits after full browse, got %d", got)
	}

	// 2. Transient playback does not persist feeds, episodes, history, progress, or last-episode pref.
	ep0 := fullBrowse.Episodes[0]
	playInfo, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{
		Title:           ep0.Title,
		FeedTitle:       fullBrowse.Feed.Title,
		FeedAuthor:      fullBrowse.Feed.Author,
		FeedImage:       fullBrowse.Feed.Image,
		FeedURL:         fullBrowse.Feed.URL,
		SubscriptionURL: fullBrowse.SubscriptionURL,
		GUID:            ep0.GUID,
		Published:       ep0.Published,
		Description:     ep0.Description,
		URL:             ep0.URL,
		Mime:            ep0.Mime,
		Bytes:           ep0.Bytes,
		DurationMs:      ep0.DurationMs,
		Chapters:        ep0.Chapters,
	})
	if err != nil {
		t.Fatalf("PodcastPlayTransient: %v", err)
	}
	if !playInfo.Ephemeral || playInfo.SessionID == 0 || playInfo.PlayURL != ep0.URL {
		t.Fatalf("unexpected transient play info: %+v", playInfo)
	}
	if playInfo.SubscriptionURL != feedURL {
		t.Fatalf("expected subscriptionUrl=%q, got %q", feedURL, playInfo.SubscriptionURL)
	}
	if CurrentFavorite(svc) {
		t.Fatal("transient episode must not report favorite/saved")
	}

	// Sleep timer "end of episode" works during transient playback.
	timer, err := svc.SetSleepTimerEnd()
	if err != nil || timer.Mode != "end" {
		t.Fatalf("SetSleepTimerEnd during transient playback: timer=%+v err=%v", timer, err)
	}

	// Chapters resolve from in-memory transient episode.
	chaps, err := svc.PodcastChapters(ctx, playInfo.Episode.ID)
	if err != nil || len(chaps) != 2 || chaps[1].Title != "Main Topic" {
		t.Fatalf("PodcastChapters for transient episode: %+v, %v", chaps, err)
	}

	// Reporting progress updates timeline without writing SQLite.
	if err := svc.PodcastReportProgress(playInfo.SessionID, playInfo.Episode.ID, 45_000, 600_000, false, 1.0); err != nil {
		t.Fatalf("PodcastReportProgress(transient): %v", err)
	}
	feeds, err := svc.PodcastListFeeds(ctx, "")
	if err != nil || len(feeds) != 0 {
		t.Fatalf("transient playback must not create feeds: %+v, %v", feeds, err)
	}
	hist, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "history"})
	if err != nil || hist.Total != 0 {
		t.Fatalf("transient playback must not create history: %+v, %v", hist, err)
	}
	cont, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "continue"})
	if err != nil || cont.Total != 0 {
		t.Fatalf("transient playback must not create continue progress: %+v, %v", cont, err)
	}
	if lastEp, ok, _ := st.GetMeta("pref_last_episode"); ok && lastEp != "" {
		t.Fatalf("transient playback must not persist pref_last_episode, got %q", lastEp)
	}

	// 3. Invalid audio URL is rejected.
	if _, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{Title: "Bad", URL: "file:///etc/passwd"}); !errors.Is(err, podcast.ErrInvalidURL) {
		t.Fatalf("expected ErrInvalidURL for non-http transient URL, got %v", err)
	}

	// 4. After subscribing, PodcastPlayTransient automatically resolves to the persisted local episode.
	subFeed, err := svc.PodcastSubscribe(ctx, feedURL)
	if err != nil {
		t.Fatalf("PodcastSubscribe: %v", err)
	}
	// Cached browse now reflects subscribed state dynamically.
	afterSubBrowse, err := svc.PodcastBrowseShow(ctx, feedURL, "", 2)
	if err != nil || !afterSubBrowse.Feed.Subscribed || afterSubBrowse.Feed.ID != subFeed.ID {
		t.Fatalf("expected cached browse to report subscribed feed %q, got %+v err=%v", subFeed.ID, afterSubBrowse.Feed, err)
	}
	resolvedPlay, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{
		Title:   ep0.Title,
		FeedURL: feedURL,
		URL:     ep0.URL,
	})
	if err != nil {
		t.Fatalf("PodcastPlayTransient(subscribed show): %v", err)
	}
	if resolvedPlay.Ephemeral {
		t.Fatalf("expected subscribed show episode to resolve to local playback, got ephemeral: %+v", resolvedPlay)
	}
	if resolvedPlay.Episode.FeedID != subFeed.ID {
		t.Fatalf("expected resolved local feedId=%q, got %q", subFeed.ID, resolvedPlay.Episode.FeedID)
	}
	histAfter, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "history"})
	if err != nil || histAfter.Total != 1 {
		t.Fatalf("expected local playback to record history, got %+v, %v", histAfter, err)
	}
}

func TestPodcastAppleDirectoryFallbackWhenRSSBlocked(t *testing.T) {
	var releaseNewEpisode atomic.Bool
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Hostname() {
		case "feed.xyzfm.space":
			// Simulate IP ACL redirecting to a 200 OK HTML 403 error page.
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {"https://other-qiniu.jellow.site/403.html"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		case "other-qiniu.jellow.site":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
				Body:       io.NopCloser(strings.NewReader(`<!doctype html><html><head><title>403</title></head><body>403 Forbidden</body></html>`)),
				Request:    req,
			}, nil
		case "itunes.apple.com":
			q := req.URL.Query()
			if q.Get("id") != "1559695855" {
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			if q.Get("entity") == "podcastEpisode" {
				extra := ""
				if releaseNewEpisode.Load() {
					extra = `,{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":20002,"trackName":"E263 Fresh","episodeGuid":"guid-263","episodeUrl":"https://media.xyzcdn.net/ep263.m4a","episodeFileExtension":"m4a","releaseDate":"2026-12-14T10:00:00Z","trackTimeMillis":1800000}`
				}
				body := `{"resultCount":2,"results":[
					{"wrapperType":"track","kind":"podcast","collectionId":1559695855,"collectionName":"知行小酒馆","artistName":"有知有行","artworkUrl600":"https://art.example.test/cover.jpg","feedUrl":"https://feed.xyzfm.space/j8yp8gxkmgqr","collectionViewUrl":"https://podcasts.apple.com/cn/podcast/show/id1559695855?uo=4","trackCount":262},
					{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":20001,"trackName":"E262 Episode","episodeGuid":"guid-262","episodeUrl":"https://media.xyzcdn.net/ep262.m4a","episodeFileExtension":"m4a","releaseDate":"2026-12-11T12:00:00Z","trackTimeMillis":4093000,"description":"Full episode notes"}` + extra + `]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			}
			// Base lookup (Discover).
			body := `{"resultCount":1,"results":[{"wrapperType":"track","kind":"podcast","collectionId":1559695855,"collectionName":"知行小酒馆","feedUrl":"https://feed.xyzfm.space/j8yp8gxkmgqr"}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	dataDir := t.TempDir()
	ConfigurePodcasts(svc, dataDir)
	client := podcast.NewClient(rt)
	svc.podcastClient = client
	svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{
		Store:   st,
		Client:  client,
		DataDir: dataDir,
	})

	ctx := context.Background()
	chartAppleURL := "https://podcasts.apple.com/cn/podcast/id1559695855"
	searchAppleURL := "https://podcasts.apple.com/cn/podcast/show/id1559695855?uo=4"
	blockedRSSURL := "https://feed.xyzfm.space/j8yp8gxkmgqr"

	// 1. Browsing from Top Charts (Apple URL) falls back to Apple Directory when RSS returns 403 HTML.
	chartBrowse, err := svc.PodcastBrowseShow(ctx, chartAppleURL, "", 50)
	if err != nil {
		t.Fatalf("PodcastBrowseShow(chart Apple URL): %v", err)
	}
	if chartBrowse.Feed.Title != "知行小酒馆" || len(chartBrowse.Episodes) != 1 || chartBrowse.Episodes[0].URL != "https://media.xyzcdn.net/ep262.m4a" {
		t.Fatalf("unexpected chart browse result: %+v", chartBrowse)
	}

	// 2. Browsing from Search (blocked RSS URL + Apple fallback URL) also succeeds via Apple fallback.
	searchBrowse, err := svc.PodcastBrowseShow(ctx, blockedRSSURL, searchAppleURL, 50)
	if err != nil {
		t.Fatalf("PodcastBrowseShow(search RSS + Apple fallback): %v", err)
	}
	if searchBrowse.Feed.Title != "知行小酒馆" || searchBrowse.SubscriptionURL != searchAppleURL {
		t.Fatalf("unexpected search browse result: %+v", searchBrowse)
	}

	// 3. PodcastPreview on the Apple URL also falls back gracefully.
	prev, err := svc.PodcastPreview(ctx, chartAppleURL)
	if err != nil || prev.Feed.Title != "知行小酒馆" || len(prev.Episodes) != 1 {
		t.Fatalf("PodcastPreview(blocked RSS Apple URL): prev=%+v err=%v", prev, err)
	}

	// 4. PodcastSubscribe persists the show and aliases BOTH Apple URL and blocked RSS URL.
	subFeed, err := svc.PodcastSubscribe(ctx, chartAppleURL)
	if err != nil {
		t.Fatalf("PodcastSubscribe(blocked RSS Apple URL): %v", err)
	}
	if subFeed.Title != "知行小酒馆" || !subFeed.Subscribed {
		t.Fatalf("unexpected subscribed feed: %+v", subFeed)
	}
	subMap, err := st.SubscribedPodcastURLMap()
	if err != nil {
		t.Fatal(err)
	}
	if subMap[chartAppleURL] != subFeed.ID || subMap[blockedRSSURL] != subFeed.ID || subMap[searchAppleURL] != subFeed.ID {
		t.Fatalf("expected all show URLs aliased to %q, got %+v", subFeed.ID, subMap)
	}

	// 5. Refreshing the subscribed show picks up new episodes via Apple Directory fallback.
	releaseNewEpisode.Store(true)
	// Use a fresh client with empty directory cache to simulate a later refresh.
	freshClient := podcast.NewClient(rt)
	svc.podcastClient = freshClient
	svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{
		Store:   st,
		Client:  freshClient,
		DataDir: dataDir,
	})
	results, err := svc.PodcastRefresh(ctx, subFeed.ID)
	if err != nil || len(results) != 1 || !results[0].OK || results[0].NewEpisodes != 1 {
		t.Fatalf("PodcastRefresh(Apple fallback show): results=%+v err=%v", results, err)
	}
}

func TestPodcastPlayTransientIdentityAndSubscriptionGuards(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	ConfigurePodcasts(svc, t.TempDir())

	ctx := context.Background()
	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:   "https://example.test/daily.xml",
			Title: "Daily Brief",
		},
		Episodes: []model.PodcastEpisode{
			{
				GUID:      "guid-old",
				Title:     "Morning Update",
				Published: "2026-12-01T08:00:00Z",
				URL:       "https://cdn.example.test/old-audio.mp3",
			},
			{
				GUID:      "guid-unplayed",
				Title:     "Evening Wrap",
				Published: "2026-12-02T08:00:00Z",
				URL:       "https://cdn.example.test/evening-audio.mp3",
			},
		},
	}, "https://example.test/daily.xml")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Unsynced new episode reusing the same title ("Morning Update") with new GUID/URL/date
	// MUST play transiently with the new audio and MUST NOT alias onto the old episode or record history.
	newEpPlay, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{
		Title:       "Morning Update",
		FeedTitle:   feed.Title,
		FeedURL:     feed.URL,
		LocalFeedID: feed.ID,
		GUID:        "guid-new",
		Published:   "2026-12-14T08:00:00Z",
		URL:         "https://cdn.example.test/new-audio.mp3",
	})
	if err != nil {
		t.Fatalf("PodcastPlayTransient(same-title new episode): %v", err)
	}
	if !newEpPlay.Ephemeral {
		t.Fatalf("expected unsynced same-title episode to play ephemerally, got %+v", newEpPlay)
	}
	if newEpPlay.PlayURL != "https://cdn.example.test/new-audio.mp3" {
		t.Fatalf("expected new audio URL, got %q", newEpPlay.PlayURL)
	}
	if hist, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "history"}); err != nil || hist.Total != 0 {
		t.Fatalf("same-title transient play must not record history on old episode: %+v, %v", hist, err)
	}

	// 2. Directory episode with matching episodeGuid and a different redirect/proxy URL
	// resolves to the local episode on the currently subscribed show.
	matchedPlay, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{
		Title:       "Morning Update",
		FeedTitle:   feed.Title,
		FeedURL:     feed.URL,
		LocalFeedID: feed.ID,
		GUID:        "guid-old",
		URL:         "https://apple-proxy.example.test/redirect-old.mp3",
	})
	if err != nil {
		t.Fatalf("PodcastPlayTransient(matching guid): %v", err)
	}
	if matchedPlay.Ephemeral || matchedPlay.Episode.FeedID != feed.ID {
		t.Fatalf("expected matching GUID to resolve to local episode, got %+v", matchedPlay)
	}
	if hist, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "history"}); err != nil || hist.Total != 1 {
		t.Fatalf("expected local play to record 1 history entry, got %+v, %v", hist, err)
	}

	// 3. After unsubscribing, a stale LocalFeedID must NOT resolve to the local episode or write history.
	if err := svc.PodcastUnsubscribe(feed.ID); err != nil {
		t.Fatalf("PodcastUnsubscribe: %v", err)
	}
	afterUnsubPlay, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{
		Title:       "Evening Wrap",
		FeedTitle:   feed.Title,
		FeedURL:     feed.URL,
		LocalFeedID: feed.ID, // stale LocalFeedID from cached Discover state
		GUID:        "guid-unplayed",
		URL:         "https://cdn.example.test/evening-audio.mp3",
	})
	if err != nil {
		t.Fatalf("PodcastPlayTransient(after unsubscribe): %v", err)
	}
	if !afterUnsubPlay.Ephemeral {
		t.Fatalf("stale LocalFeedID after unsubscribe must play ephemerally, got %+v", afterUnsubPlay)
	}
	if hist, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "history"}); err != nil || hist.Total != 1 {
		t.Fatalf("ephemeral play after unsubscribe must not add history entries, got %+v, %v", hist, err)
	}
}

func TestPodcastAppleFallbackRecoveryBackfillAndOPMLRoundtrip(t *testing.T) {
	var rssAvailable atomic.Bool
	var appleHasEp12 atomic.Bool

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Hostname() {
		case "feed.xyzfm.space":
			if !rssAvailable.Load() {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://other-qiniu.jellow.site/403.html"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}
			rssBody := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd">
  <channel>
    <title>Recovery Show</title>
    <itunes:author>Recovery Host</itunes:author>
    <item>
      <guid>guid-11</guid>
      <title>Ep 11 Brand New</title>
      <pubDate>Mon, 14 Dec 2026 10:00:00 GMT</pubDate>
      <enclosure url="https://media.example.test/ep11.m4a" type="audio/mp4" length="1100"/>
    </item>
    <item>
      <guid>guid-10</guid>
      <title>Ep 10 Existing</title>
      <pubDate>Thu, 10 Dec 2026 10:00:00 GMT</pubDate>
      <enclosure url="https://media.example.test/ep10.m4a" type="audio/mp4" length="1000"/>
    </item>
    <item>
      <guid>guid-9</guid>
      <title>Ep 9 Existing</title>
      <pubDate>Tue, 01 Dec 2026 10:00:00 GMT</pubDate>
      <enclosure url="https://media.example.test/ep9.m4a" type="audio/mp4" length="900"/>
    </item>
    <item>
      <guid>guid-8</guid>
      <title>Ep 8 Historical Backfill</title>
      <pubDate>Fri, 20 Nov 2026 10:00:00 GMT</pubDate>
      <enclosure url="https://media.example.test/ep8.m4a" type="audio/mp4" length="800"/>
    </item>
    <item>
      <guid>guid-7</guid>
      <title>Ep 7 Historical Backfill</title>
      <pubDate>Tue, 10 Nov 2026 10:00:00 GMT</pubDate>
      <enclosure url="https://media.example.test/ep7.m4a" type="audio/mp4" length="700"/>
    </item>
  </channel>
</rss>`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/rss+xml"}},
				Body:       io.NopCloser(strings.NewReader(rssBody)),
				Request:    req,
			}, nil
		case "other-qiniu.jellow.site":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/html"}},
				Body:       io.NopCloser(strings.NewReader(`<!doctype html><html><body>403</body></html>`)),
				Request:    req,
			}, nil
		case "itunes.apple.com":
			q := req.URL.Query()
			if q.Get("id") != "1559695855" {
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
			}
			if q.Get("entity") == "podcastEpisode" {
				ep12 := ""
				if appleHasEp12.Load() {
					ep12 = `{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":30012,"trackName":"Ep 12 After Reblock","episodeGuid":"guid-12","episodeUrl":"https://media.example.test/ep12.m4a","episodeFileExtension":"m4a","releaseDate":"2026-12-15T10:00:00Z","trackTimeMillis":1200000},`
				}
				body := `{"resultCount":3,"results":[
					{"wrapperType":"track","kind":"podcast","collectionId":1559695855,"collectionName":"Recovery Show","artistName":"Recovery Host","feedUrl":"https://feed.xyzfm.space/recovery","collectionViewUrl":"https://podcasts.apple.com/cn/podcast/recovery/id1559695855?uo=4","trackCount":12},
					` + ep12 + `
					{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":30010,"trackName":"Ep 10 Existing","episodeGuid":"guid-10","episodeUrl":"https://media.example.test/ep10.m4a","episodeFileExtension":"m4a","releaseDate":"2026-12-10T10:00:00Z","trackTimeMillis":1000000},
					{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":30009,"trackName":"Ep 9 Existing","episodeGuid":"guid-9","episodeUrl":"https://media.example.test/ep9.m4a","episodeFileExtension":"m4a","releaseDate":"2026-12-01T10:00:00Z","trackTimeMillis":900000}
				]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			}
			body := `{"resultCount":1,"results":[{"wrapperType":"track","kind":"podcast","collectionId":1559695855,"collectionName":"Recovery Show","feedUrl":"https://feed.xyzfm.space/recovery"}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	dataDir := t.TempDir()
	ConfigurePodcasts(svc, dataDir)
	makeClient := func() *podcast.Client {
		c := podcast.NewClient(rt)
		svc.podcastClient = c
		svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{Store: st, Client: c, DataDir: dataDir})
		return c
	}
	makeClient()

	ctx := context.Background()
	appleURL := "https://podcasts.apple.com/cn/podcast/id1559695855"

	// Subscribe while RSS is blocked -> lands on Apple fallback with Ep 10 & Ep 9.
	subFeed, err := svc.PodcastSubscribe(ctx, appleURL)
	if err != nil {
		t.Fatalf("PodcastSubscribe(blocked): %v", err)
	}
	if _, err := svc.PodcastUpdateShowSettings(subFeed.ID, model.PodcastShowSettings{AutoDownload: true}); err != nil {
		t.Fatalf("PodcastUpdateShowSettings: %v", err)
	}

	// 1. RSS temporarily recovers with 1 genuinely new episode (Ep 11) + 2 older historical episodes (Ep 8, Ep 7).
	rssAvailable.Store(true)
	makeClient()
	res1, err := svc.PodcastRefresh(ctx, subFeed.ID)
	if err != nil || len(res1) != 1 || !res1[0].OK || res1[0].NewEpisodes != 1 {
		t.Fatalf("refresh during RSS recovery: res=%+v err=%v", res1, err)
	}
	allEps, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: subFeed.ID})
	if err != nil || allEps.Total != 5 {
		t.Fatalf("expected all 5 episodes stored (including backfill), got total=%d err=%v", allEps.Total, err)
	}
	inbox, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inbox.Total != 1 || inbox.Items[0].GUID != "guid-11" {
		t.Fatalf("expected ONLY genuinely new Ep 11 in inbox (not historical backfill), got %+v err=%v", inbox.Items, err)
	}
	dls, err := svc.PodcastListDownloads()
	if err != nil || len(dls) != 1 || dls[0].GUID != "guid-11" {
		t.Fatalf("expected AutoDownload ONLY for genuinely new Ep 11, got %+v err=%v", dls, err)
	}
	afterRecFeed, err := st.GetPodcastFeed(subFeed.ID)
	if err != nil || !podcast.IsApplePodcastURL(afterRecFeed.URL) {
		t.Fatalf("expected feed.URL to preserve Apple fallback URL, got %+v err=%v", afterRecFeed, err)
	}

	// 2. RSS becomes blocked AGAIN; Apple Lookup publishes Ep 12 -> refresh still works via Apple fallback.
	rssAvailable.Store(false)
	appleHasEp12.Store(true)
	makeClient()
	res2, err := svc.PodcastRefresh(ctx, subFeed.ID)
	if err != nil || len(res2) != 1 || !res2[0].OK || res2[0].NewEpisodes != 1 {
		t.Fatalf("refresh after RSS re-blocked: res=%+v err=%v", res2, err)
	}
	inbox2, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inbox2.Total != 2 {
		t.Fatalf("expected Ep 12 added to inbox after re-block, got total=%d err=%v", inbox2.Total, err)
	}

	// 3. OPML export + re-import into a fresh store while RSS is blocked succeeds cleanly.
	opmlPath := filepath.Join(t.TempDir(), "export.opml")
	exportedCount, err := podcast.ExportOPML(st, opmlPath)
	if err != nil || exportedCount != 1 {
		t.Fatalf("ExportOPML: count=%d err=%v", exportedCount, err)
	}
	opmlBytes, err := os.ReadFile(opmlPath)
	if err != nil {
		t.Fatal(err)
	}
	freshStore, err := store.Open(filepath.Join(t.TempDir(), "fresh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer freshStore.Close()
	importClient := podcast.NewClient(rt)
	report, err := importClient.ImportOPML(ctx, freshStore, opmlBytes)
	if err != nil || report.Total != 1 || report.Imported != 1 || report.Failed != 0 {
		t.Fatalf("ImportOPML roundtrip for Apple-fallback feed failed: report=%+v err=%v", report, err)
	}
	reimportedFeeds, err := freshStore.ListPodcastFeeds(ctx, "")
	if err != nil || len(reimportedFeeds) != 1 || reimportedFeeds[0].Title != "Recovery Show" {
		t.Fatalf("unexpected reimported feeds: %+v err=%v", reimportedFeeds, err)
	}
}

func TestPodcastSubscribeWithFallbackPersistsAppleAliasWithoutExtraNetworkCall(t *testing.T) {
	var appleHits atomic.Int32
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Hostname(), "apple.com") {
			appleHits.Add(1)
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		if req.URL.Hostname() == "rss.example.test" && req.URL.Path == "/feed.xml" {
			rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Search Direct RSS Show</title>
  <item><guid>g1</guid><title>Ep 1</title><pubDate>Mon, 14 Dec 2026 10:00:00 GMT</pubDate><enclosure url="https://media.example.test/1.mp3" type="audio/mpeg" length="100"/></item>
</channel></rss>`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/rss+xml"}},
				Body:       io.NopCloser(strings.NewReader(rss)),
				Request:    req,
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	dataDir := t.TempDir()
	ConfigurePodcasts(svc, dataDir)
	client := podcast.NewClient(rt)
	svc.podcastClient = client
	svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{Store: st, Client: client, DataDir: dataDir})

	ctx := context.Background()
	rssURL := "https://rss.example.test/feed.xml"
	searchAppleURL := "https://podcasts.apple.com/cn/podcast/direct-show/id1800001234?uo=4"

	feed, err := svc.PodcastSubscribeWithFallback(ctx, rssURL, searchAppleURL)
	if err != nil {
		t.Fatalf("PodcastSubscribeWithFallback: %v", err)
	}
	if got := appleHits.Load(); got != 0 {
		t.Fatalf("expected 0 Apple network calls when direct RSS succeeds, got %d", got)
	}
	if feed.URL != rssURL || !feed.Subscribed {
		t.Fatalf("unexpected subscribed feed: %+v", feed)
	}

	// Simulate app restart / charts refresh: Charts only have /cn/podcast/id1800001234 (no feedUrl, no slug).
	subMap, err := st.SubscribedPodcastURLMap()
	if err != nil {
		t.Fatal(err)
	}
	chartItems := []model.PodcastDirectoryItem{
		{
			CollectionID:      "1800001234",
			CollectionName:    "Search Direct RSS Show",
			CollectionViewURL: "https://podcasts.apple.com/cn/podcast/id1800001234",
		},
		{
			CollectionID:      "1800001234",
			CollectionName:    "Search Direct RSS Show (US)",
			CollectionViewURL: "https://podcasts.apple.com/us/podcast/id1800001234",
		},
	}
	podcast.AnnotateDirectoryItems(chartItems, subMap)
	if chartItems[0].LocalFeedID != feed.ID || chartItems[1].LocalFeedID != feed.ID {
		t.Fatalf("expected Charts items to match subscribed feed %q after restart, got %+v (subMap=%+v)", feed.ID, chartItems, subMap)
	}
}

func TestPodcastRefreshAppleOnlyWithoutFeedURL(t *testing.T) {
	var hasEp2 atomic.Bool
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() != "itunes.apple.com" {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		q := req.URL.Query()
		if q.Get("id") != "1900001234" {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
		if q.Get("entity") == "podcastEpisode" {
			ep2 := ""
			if hasEp2.Load() {
				ep2 = `{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":40002,"trackName":"Ep 2 New","episodeGuid":"apple-only-2","episodeUrl":"https://media.example.test/ao2.m4a","episodeFileExtension":"m4a","releaseDate":"2026-12-14T12:00:00Z","trackTimeMillis":900000},`
			}
			body := `{"resultCount":2,"results":[
				{"wrapperType":"track","kind":"podcast","collectionId":1900001234,"collectionName":"Apple Only Show","artistName":"Host","collectionViewUrl":"https://podcasts.apple.com/cn/podcast/apple-only/id1900001234?uo=4","trackCount":2},
				` + ep2 + `
				{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":40001,"trackName":"Ep 1 Initial","episodeGuid":"apple-only-1","episodeUrl":"https://media.example.test/ao1.m4a","episodeFileExtension":"m4a","releaseDate":"2026-12-10T12:00:00Z","trackTimeMillis":800000}
			]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}
		// Base lookup omits feedUrl so Discover returns empty urls and nil error.
		body := `{"resultCount":1,"results":[{"wrapperType":"track","kind":"podcast","collectionId":1900001234,"collectionName":"Apple Only Show"}]}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	})

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	dataDir := t.TempDir()
	ConfigurePodcasts(svc, dataDir)
	makeClient := func() {
		c := podcast.NewClient(rt)
		svc.podcastClient = c
		svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{Store: st, Client: c, DataDir: dataDir})
	}
	makeClient()

	ctx := context.Background()
	appleURL := "https://podcasts.apple.com/cn/podcast/id1900001234"
	subFeed, err := svc.PodcastSubscribe(ctx, appleURL)
	if err != nil {
		t.Fatalf("PodcastSubscribe(apple-only): %v", err)
	}
	if subFeed.Title != "Apple Only Show" {
		t.Fatalf("unexpected subscribed feed: %+v", subFeed)
	}

	// Publish a second episode and refresh with a fresh client; must fall back to
	// FetchAppleShow instead of returning a fake no-op success when Discover returns empty urls.
	hasEp2.Store(true)
	makeClient()
	res, err := svc.PodcastRefresh(ctx, subFeed.ID)
	if err != nil || len(res) != 1 || !res[0].OK || res[0].NewEpisodes != 1 {
		t.Fatalf("PodcastRefresh(apple-only): res=%+v err=%v", res, err)
	}
	allEps, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: subFeed.ID})
	if err != nil || allEps.Total != 2 {
		t.Fatalf("expected 2 episodes after Apple-only refresh, got total=%d err=%v", allEps.Total, err)
	}
}

func TestPodcastSubscribeWithSeedInstantAndBackgroundSync(t *testing.T) {
	releaseRSS := make(chan struct{})
	var rssHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rssHits.Add(1)
		select {
		case <-releaseRSS:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Instant Show</title><description>Full Show Description</description>
  <item><guid>ep-2</guid><title>Episode 2</title><pubDate>Mon, 14 Dec 2026 10:00:00 GMT</pubDate><enclosure url="https://media.example.test/2.mp3" type="audio/mpeg"/></item>
  <item><guid>ep-1</guid><title>Episode 1</title><pubDate>Sun, 13 Dec 2026 10:00:00 GMT</pubDate><enclosure url="https://media.example.test/1.mp3" type="audio/mpeg"/></item>
</channel></rss>`)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	// Use direct proxy mode so mediaURL signs artwork through the loopback relay.
	netSess, err := network.New(network.Config{Mode: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()
	svc.network = netSess

	dataDir := t.TempDir()
	ConfigurePodcasts(svc, dataDir)
	syncDone := make(chan struct{}, 4)
	client := podcast.NewClient(srv.Client().Transport)
	svc.podcastClient = client
	svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{
		Store:        st,
		Client:       client,
		DataDir:      dataDir,
		RefreshHours: func() int { return 0 },
		OnChanged: func(reason string) {
			if reason == "feeds" {
				select {
				case syncDone <- struct{}{}:
				default:
				}
			}
		},
	})
	StartPodcasts(svc)

	ctx := context.Background()
	rawArt := "https://cdn.example.test/cover.jpg"
	signedArt := svc.mediaURL(rawArt)
	if signedArt == rawArt {
		t.Fatalf("expected direct mode to sign artwork URL")
	}

	// Subscribing from Discover seed must return immediately even while RSS is blocked.
	start := time.Now()
	feed, err := svc.PodcastSubscribeWithSeed(ctx, model.PodcastSubscribeSeed{
		URL:         srv.URL + "/feed.xml",
		FallbackURL: "https://podcasts.apple.com/cn/podcast/instant/id777777?uo=4",
		Title:       "Instant Show",
		Author:      "Host",
		Image:       signedArt,
	})
	if err != nil {
		t.Fatalf("PodcastSubscribeWithSeed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("expected instant subscribe without blocking on RSS, took %v", elapsed)
	}
	if !feed.Subscribed || !feed.InitialSyncPending {
		t.Fatalf("expected subscribed feed with InitialSyncPending=true, got %+v", feed)
	}
	// Stored image in SQLite must be the canonical upstream URL, not the ephemeral loopback relay URL.
	stored, err := st.GetPodcastFeed(feed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Image != rawArt {
		t.Fatalf("expected unwrapped canonical artwork URL %q in SQLite, got %q", rawArt, stored.Image)
	}

	// Unblock RSS and wait for background sync to populate episodes without flooding Inbox.
	close(releaseRSS)
	select {
	case <-syncDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for background sync after instant subscribe")
	}

	afterSync, err := st.GetPodcastFeed(feed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterSync.InitialSyncPending {
		t.Fatalf("expected InitialSyncPending cleared after background sync, got %+v", afterSync)
	}
	allEps, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || allEps.Total != 2 {
		t.Fatalf("expected 2 synced episodes, got total=%d err=%v", allEps.Total, err)
	}
	inbox, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inbox.Total != 0 {
		t.Fatalf("initial background sync must not flood inbox, got total=%d err=%v", inbox.Total, err)
	}

	// Unsubscribe and re-subscribe locally: must return immediately and keep local episodes.
	if err := svc.PodcastUnsubscribe(feed.ID); err != nil {
		t.Fatal(err)
	}
	resub, err := svc.PodcastSubscribeWithSeed(ctx, model.PodcastSubscribeSeed{
		URL:   srv.URL + "/feed.xml",
		Title: "Instant Show",
	})
	if err != nil {
		t.Fatalf("PodcastSubscribeWithSeed(resub): %v", err)
	}
	if resub.ID != feed.ID || !resub.Subscribed {
		t.Fatalf("expected same feed re-subscribed locally, got %+v", resub)
	}
	allAfterResub, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || allAfterResub.Total != 2 {
		t.Fatalf("expected local episodes preserved on re-subscribe, got total=%d err=%v", allAfterResub.Total, err)
	}
}

func TestPodcastSubscribeReusesBrowseAndPreviewCaches(t *testing.T) {
	var smallHits, largeHits, previewHits atomic.Int32
	var largeBuf strings.Builder
	largeBuf.WriteString(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Large Cached Show</title>`)
	for i := 60; i >= 1; i-- {
		fmt.Fprintf(&largeBuf, `<item><guid>lg-%d</guid><title>Ep %d</title><pubDate>Mon, 01 Dec 2026 %02d:00:00 GMT</pubDate><enclosure url="https://media.example.test/lg-%d.mp3" type="audio/mpeg"/></item>`, i, i, i%24, i)
	}
	largeBuf.WriteString(`</channel></rss>`)
	largeXML := largeBuf.String()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The feed hasn't changed since preview. Its validators are only
		// usable once we have actually stored the complete document.
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Mon, 14 Dec 2026 00:00:00 GMT")
		if r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		switch r.URL.Path {
		case "/small.xml":
			smallHits.Add(1)
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Small Show</title><item><guid>s1</guid><title>Ep 1</title><enclosure url="https://media.example.test/s1.mp3" type="audio/mpeg"/></item></channel></rss>`)
		case "/large.xml":
			largeHits.Add(1)
			_, _ = io.WriteString(w, largeXML)
		case "/preview.xml":
			previewHits.Add(1)
			_, _ = io.WriteString(w, largeXML)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	dataDir := t.TempDir()
	ConfigurePodcasts(svc, dataDir)
	client := podcast.NewClient(srv.Client().Transport)
	svc.podcastClient = client
	syncDone := make(chan string, 4)
	svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{
		Store:        st,
		Client:       client,
		DataDir:      dataDir,
		RefreshHours: func() int { return 0 },
		OnChanged: func(reason string) {
			syncDone <- reason
		},
	})
	StartPodcasts(svc)
	ctx := context.Background()

	// 1. Complete browse cache (<=50 eps): subscribe makes ZERO extra network requests.
	if _, err := svc.PodcastBrowseShow(ctx, srv.URL+"/small.xml", "", 50); err != nil {
		t.Fatal(err)
	}
	smallFeed, err := svc.PodcastSubscribeWithSeed(ctx, model.PodcastSubscribeSeed{URL: srv.URL + "/small.xml"})
	if err != nil {
		t.Fatal(err)
	}
	if smallFeed.InitialSyncPending {
		t.Fatalf("expected complete browse cache subscribe not to require background sync")
	}
	if got := smallHits.Load(); got != 1 {
		t.Fatalf("expected 1 total HTTP fetch for complete browse+subscribe, got %d", got)
	}

	// 2. Partial browse cache (50 of 60 eps): subscribe saves 50 immediately and backfills 60 asynchronously.
	browsedLarge, err := svc.PodcastBrowseShow(ctx, srv.URL+"/large.xml", "", 50)
	if err != nil || len(browsedLarge.Episodes) != 50 || !browsedLarge.EpisodesTruncated {
		t.Fatalf("unexpected truncated browse: len=%d trunc=%v err=%v", len(browsedLarge.Episodes), browsedLarge.EpisodesTruncated, err)
	}
	largeFeed, err := svc.PodcastSubscribeWithSeed(ctx, model.PodcastSubscribeSeed{URL: srv.URL + "/large.xml"})
	if err != nil {
		t.Fatal(err)
	}
	if !largeFeed.InitialSyncPending {
		t.Fatalf("expected truncated browse subscribe to set InitialSyncPending=true")
	}
	// Wait for background backfill to bring all 60 episodes.
	select {
	case <-syncDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for large feed background backfill")
	}
	allLarge, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: largeFeed.ID, Limit: 100})
	if err != nil || allLarge.Total != 60 {
		t.Fatalf("expected all 60 episodes after background backfill, got total=%d err=%v", allLarge.Total, err)
	}
	inbox, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "inbox"})
	if err != nil || inbox.Total != 0 {
		t.Fatalf("backfill from truncated browse must not flood inbox, got total=%d err=%v", inbox.Total, err)
	}

	// 3. Preview cache (8 of 60 eps): confirmSubscribe reuses preview cache and backfills asynchronously.
	prev, err := svc.PodcastPreview(ctx, srv.URL+"/preview.xml")
	if err != nil || len(prev.Episodes) != podcast.DefaultPreviewEpisodes {
		t.Fatalf("PodcastPreview: len=%d err=%v", len(prev.Episodes), err)
	}
	prevFeed, err := svc.PodcastSubscribeWithSeed(ctx, model.PodcastSubscribeSeed{URL: srv.URL + "/preview.xml"})
	if err != nil {
		t.Fatal(err)
	}
	if !prevFeed.InitialSyncPending {
		t.Fatalf("expected preview-cached subscribe to set InitialSyncPending=true")
	}
	select {
	case <-syncDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for preview feed background backfill")
	}
	allPrev, err := svc.PodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: prevFeed.ID, Limit: 100})
	if err != nil || allPrev.Total != 60 {
		t.Fatalf("expected all 60 episodes after preview backfill, got total=%d err=%v", allPrev.Total, err)
	}
	if got := previewHits.Load(); got != 2 {
		t.Fatalf("expected 2 total fetches (1 preview + 1 async backfill), got %d", got)
	}
	synced, err := st.GetPodcastFeed(prevFeed.ID)
	if err != nil || synced.InitialSyncPending {
		t.Fatalf("expected completed initial sync, got %+v err=%v", synced, err)
	}
	if _, notModified, err := client.RefreshFeed(ctx, synced); err != nil || !notModified {
		t.Fatalf("expected conditional GET after backfill, got notModified=%v err=%v", notModified, err)
	}
}

func TestPodcastResubscribePreservesStoredEpisodeDetails(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	const rss = "https://example.test/rss"
	const apple = "https://podcasts.apple.com/us/podcast/show/id1234"
	snapshot := model.PodcastPreview{
		Feed: model.PodcastFeed{URL: rss, Title: "Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "1", URL: "https://example.test/1.mp3", Title: "One", Description: "Notes"},
		},
	}
	feed, err := st.SubscribePodcast(snapshot, rss)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.PodcastUnsubscribe(feed.ID); err != nil {
		t.Fatal(err)
	}
	// The Apple preview resolves to the stored RSS feed but omits show notes.
	snapshot.Episodes[0].Description = ""
	svc.putBrowseCache(apple, podcast.DefaultPreviewEpisodes, true, snapshot, []string{rss})
	resub, err := svc.PodcastSubscribeWithSeed(t.Context(), model.PodcastSubscribeSeed{URL: apple})
	if err != nil || resub.ID != feed.ID {
		t.Fatalf("resubscribe = %+v, err=%v", resub, err)
	}
	page, err := st.QueryPodcastLibrary(t.Context(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || len(page.Items) != 1 || page.Items[0].Description != "Notes" {
		t.Fatalf("preview overwrote stored episode details: %+v, err=%v", page.Items, err)
	}
}

func TestPodcastDirectRSSTimeoutFallsBackToAppleWithoutDoubleFetch(t *testing.T) {
	var rssHits, appleHits atomic.Int32
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Hostname() {
		case "stalled-rss.example.test":
			rssHits.Add(1)
			// Simulate per-request HTTP timeout (net/http wraps context.DeadlineExceeded) while caller ctx is still live.
			return nil, fmt.Errorf("Get %q: %w", req.URL.String(), context.DeadlineExceeded)
		case "itunes.apple.com":
			appleHits.Add(1)
			body := `{"resultCount":2,"results":[
				{"wrapperType":"track","kind":"podcast","collectionId":2100001234,"collectionName":"Timed-out RSS Show","artistName":"Host","feedUrl":"https://stalled-rss.example.test/feed.xml","collectionViewUrl":"https://podcasts.apple.com/cn/podcast/show/id2100001234?uo=4","trackCount":1},
				{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":9101,"collectionId":2100001234,"collectionName":"Timed-out RSS Show","trackName":"Fallback Ep 1","episodeGuid":"fb-1","releaseDate":"2026-12-12T10:00:00Z","episodeUrl":"https://media.example.test/fb1.mp3","episodeFileExtension":"mp3","trackTimeMillis":600000}
			]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}
	})

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	dataDir := t.TempDir()
	ConfigurePodcasts(svc, dataDir)
	client := podcast.NewClient(rt)
	svc.podcastClient = client
	svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{Store: st, Client: client, DataDir: dataDir})

	ctx := context.Background()
	stalledRSS := "https://stalled-rss.example.test/feed.xml"
	appleURL := "https://podcasts.apple.com/cn/podcast/show/id2100001234?uo=4"

	// 1. PodcastSubscribeWithFallback must fall back directly to Apple Lookup without retrying the stalled RSS a second time.
	feed, err := svc.PodcastSubscribeWithFallback(ctx, stalledRSS, appleURL)
	if err != nil {
		t.Fatalf("PodcastSubscribeWithFallback(timed-out RSS): %v", err)
	}
	if feed.Title != "Timed-out RSS Show" {
		t.Fatalf("unexpected feed: %+v", feed)
	}
	if got := rssHits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 stalled RSS attempt before Apple fallback (no double-fetch), got %d", got)
	}
	if got := appleHits.Load(); got != 1 {
		t.Fatalf("expected 1 Apple Lookup call, got %d", got)
	}

	// 2. Refresh on a feed whose RSS times out also falls back to Apple Lookup cleanly.
	rssHits.Store(0)
	appleHits.Store(0)
	freshClient := podcast.NewClient(rt)
	svc.podcastClient = freshClient
	svc.podcastMgr = podcast.NewManager(podcast.ManagerConfig{Store: st, Client: freshClient, DataDir: dataDir})
	res, err := svc.PodcastRefresh(ctx, feed.ID)
	if err != nil || len(res) != 1 || !res[0].OK {
		t.Fatalf("PodcastRefresh(timed-out RSS): res=%+v err=%v", res, err)
	}
	if got := appleHits.Load(); got < 1 {
		t.Fatalf("expected Apple Lookup fallback during refresh, got %d hits", got)
	}
}

func TestDesktopBookmarkNotifications(t *testing.T) {
	s, _, episodes := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "A", URL: "https://example.org/audio"}})
	id := episodes[0].ID
	var events []string
	s.bookmarkChangeHook = func(ev PodcastBookmarksChanged) {
		if ev.EpisodeID != id {
			t.Fatal(ev)
		}
		rows, err := s.PodcastListBookmarks(id)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			events = append(events, "deleted")
		} else {
			events = append(events, rows[0].Note)
		}
	}
	b, err := s.PodcastAddBookmark(id, 0, "one")
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range []string{" one ", "two"} {
		if err := s.PodcastEditBookmark(b.ID, note); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PodcastDeleteBookmark(b.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PodcastDeleteBookmark(b.ID); err == nil {
		t.Fatal("missing bookmark deleted")
	}
	if len(events) != 3 || events[0] != "one" || events[1] != "two" || events[2] != "deleted" {
		t.Fatal(events)
	}
}

func TestServicePodcastQueueRemoveWakesAutoCleanupEndToEnd(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	dataDir := t.TempDir()
	ConfigurePodcasts(svc, dataDir)
	StartPodcasts(svc)

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.org/svc-wake.xml", Title: "Wake Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-w1", Title: "Queued Played", URL: "https://example.org/ep-w1.mp3", Bytes: 16, DurationMs: 60_000},
		},
	}, "https://example.org/svc-wake.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePodcastShowSettings(feed.ID, model.PodcastShowSettings{AutoCleanup: true}); err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 5})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("seed episode: %v", err)
	}
	ep := page.Items[0]
	if err := st.SavePodcastProgress(ep.ID, ep.Media(), 60_000, 60_000, true); err != nil {
		t.Fatal(err)
	}
	if err := st.PodcastQueueAdd(ep.ID); err != nil {
		t.Fatal(err)
	}
	dlDir := svc.podcastMgr.DownloadDir()
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	filePath := podcast.DownloadPath(dlDir, ep.ID)
	if err := os.WriteFile(filePath, []byte("audio-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  ep.ID,
		State:      model.DownloadComplete,
		URL:        ep.URL,
		Media:      ep.Media(),
		Bytes:      11,
		TotalBytes: 11,
		Path:       filePath,
		Generation: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// Give scheduler a moment to pass initial check while still queued.
	svc.podcastMgr.Wake()
	time.Sleep(60 * time.Millisecond)
	if _, err := os.Stat(filePath); err != nil {
		t.Fatalf("queued download should stay on disk: %v", err)
	}

	// Calling Service.PodcastQueueRemove directly (without manual mgr.Wake()) must trigger auto-cleanup.
	if err := svc.PodcastQueueRemove(ep.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filePath); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("Service.PodcastQueueRemove did not wake auto-cleanup for %s", filePath)
}
