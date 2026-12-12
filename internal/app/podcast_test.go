package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/model"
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
