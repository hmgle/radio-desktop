package app

import (
	"strings"
	"sync"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/network"
)

// TestInvariantC3_PodcastNowPlayingUsesCanonicalArtURL reproduces counterexample C3
// with a real loopback relay enabled:
//   - PodcastPlayEpisode passes the canonical upstream FeedImage to nowPlaying while
//     serving a single-wrapped relay URL to the UI.
//   - PodcastPlayTransient unwraps a relay-rewritten FeedImage (returned by
//     PodcastPreview / PodcastBrowseShow) via originalMediaURL so nowPlaying gets
//     the canonical upstream URL and the UI does not receive a double-wrapped relay URL.
func TestInvariantC3_PodcastNowPlayingUsesCanonicalArtURL(t *testing.T) {
	canonicalArt := "https://cdn.example/show-art.jpg"
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep1", Title: "Episode 1", URL: "https://cdn.example/ep1.mp3", DurationMs: 60000},
	})
	netSess, err := network.New(network.Config{Mode: "direct"})
	if err != nil {
		t.Fatalf("network.New: %v", err)
	}
	t.Cleanup(func() { netSess.Close() })
	s.network = netSess

	// Set canonical artwork on the subscribed feed.
	feeds, err := s.store.ListPodcastFeeds(t.Context(), "")
	if err != nil || len(feeds) == 0 {
		t.Fatalf("ListPodcastFeeds: %v", err)
	}
	feeds[0].Image = canonicalArt
	if _, err := s.store.SubscribePodcast(model.PodcastPreview{Feed: feeds[0]}, feeds[0].URL); err != nil {
		t.Fatal(err)
	}

	info, err := s.PodcastPlayEpisode(eps[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(info.Episode.FeedImage, "http://127.0.0.1:") {
		t.Fatalf("expected rewritten UI artwork URL, got %q", info.Episode.FeedImage)
	}
	if unwrapped := s.originalMediaURL(info.Episode.FeedImage); unwrapped != canonicalArt {
		t.Fatalf("UI artwork URL was not single-wrapped: originalMediaURL(%q) = %q, want %q", info.Episode.FeedImage, unwrapped, canonicalArt)
	}
	s.np.mu.Lock()
	gotArt := s.np.artURL
	s.np.mu.Unlock()
	if gotArt != canonicalArt {
		t.Fatalf("C3 violated on PodcastPlayEpisode: np.artURL = %q, want %q", gotArt, canonicalArt)
	}

	// Round-trip: simulate frontend passing relay-rewritten feed.image from
	// PodcastBrowseShow / PodcastPreview back into PodcastPlayTransient.
	transientArt := "https://cdn.example/transient-art.jpg"
	rewrittenArt := s.rewriteFeedImage(transientArt)
	if !strings.HasPrefix(rewrittenArt, "http://127.0.0.1:") {
		t.Fatalf("expected relay-rewritten preview artwork URL, got %q", rewrittenArt)
	}
	tInfo, err := s.PodcastPlayTransient(model.PodcastTransientEpisode{
		Title:     "Transient Ep",
		FeedTitle: "Transient Show",
		FeedImage: rewrittenArt,
		URL:       "https://cdn.example/transient.mp3",
	})
	if err != nil {
		t.Fatal(err)
	}
	s.np.mu.Lock()
	gotArt = s.np.artURL
	s.np.mu.Unlock()
	if gotArt != transientArt {
		t.Fatalf("C3 violated on PodcastPlayTransient round-trip: np.artURL = %q, want %q", gotArt, transientArt)
	}
	if tInfo.Episode.FeedImage != rewrittenArt {
		t.Fatalf("PodcastPlayTransient double-wrapped UI artwork URL: got %q, want %q", tInfo.Episode.FeedImage, rewrittenArt)
	}
	if unwrapped := s.originalMediaURL(tInfo.Episode.FeedImage); unwrapped != transientArt {
		t.Fatalf("PodcastPlayTransient UI artwork unwrap mismatch: got %q, want %q", unwrapped, transientArt)
	}
}

// TestInvariantC8_StaleProgressDoesNotOverwriteNewSessionTimeline reproduces C8.
func TestInvariantC8_StaleProgressDoesNotOverwriteNewSessionTimeline(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "a", Title: "Ep A", URL: "https://cdn.example/a.mp3", DurationMs: 3600000},
		{GUID: "b", Title: "Ep B", URL: "https://cdn.example/b.mp3", DurationMs: 1800000},
	})
	epA, epB := eps[0].ID, eps[1].ID

	infoA, err := s.PodcastPlayEpisode(epA, false)
	if err != nil {
		t.Fatal(err)
	}
	infoB, err := s.PodcastPlayEpisode(epB, false)
	if err != nil {
		t.Fatal(err)
	}
	// Report stale progress from session A after session B is active.
	if err := s.PodcastReportProgress(infoA.SessionID, epA, 50000, 3600000, false, 1.5); err != nil {
		t.Fatal(err)
	}
	s.np.mu.Lock()
	pos, dur := s.np.position, s.np.duration
	s.np.mu.Unlock()
	if pos != 0 || dur != 1800*time.Second {
		t.Fatalf("C8 violated: stale session %d overwrote session %d timeline: pos=%v dur=%v", infoA.SessionID, infoB.SessionID, pos, dur)
	}
}

// TestInvariantC13_SetSleepTimerEndNeverArmedWithoutPodcast stress-tests C13 under -race.
func TestInvariantC13_SetSleepTimerEndNeverArmedWithoutPodcast(t *testing.T) {
	s, _, _ := setupPodcastTestService(t, nil)
	for range 30 {
		info, err := s.PodcastPlayTransient(model.PodcastTransientEpisode{
			Title: "Ep",
			URL:   "https://cdn.example/c13.mp3",
		})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = s.SetSleepTimerEnd()
		}()
		go func() {
			defer wg.Done()
			s.ReportPlaybackState("idle", info.SessionID)
		}()
		wg.Wait()

		// After ReportPlaybackState("idle") completes, no podcast is active, so Mode must NEVER be "end".
		if st := s.GetSleepTimer(); st.Mode == "end" {
			t.Fatalf("C13 violated: sleep timer Mode==%q after idle", st.Mode)
		}
	}
}

func TestInsertSortedCuesPreservesExistingBeforeIncomingOnTie(t *testing.T) {
	dst := []model.PodcastTranscriptCue{{StartMs: 3, EndMs: 4, Text: "A"}}
	got := insertSortedCues(dst, []model.PodcastTranscriptCue{
		{StartMs: 1, EndMs: 2, Text: "B"},
		{StartMs: 3, EndMs: 4, Text: "C"},
	})
	want := []string{"B", "A", "C"}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %v", got, want)
	}
	for i, w := range want {
		if got[i].Text != w {
			t.Fatalf("got %+v, want %v", got, want)
		}
	}
}

func TestInvariantA1_NewSessionResetsIdlePlaybackStateAndRedactsFeedTitle(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep1", Title: "Episode 1", URL: "https://cdn.example/ep1.mp3", DurationMs: 60000},
	})
	info1, err := s.PodcastPlayEpisode(eps[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	// Stop playback (sets s.playbackState = "idle").
	s.ReportPlaybackState("idle", info1.SessionID)
	// Start a new session -> backendStatusSnapshot must NOT stay "idle" with nil SessionID.
	info2, err := s.PodcastPlayEpisode(eps[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	snap := s.backendStatusSnapshot()
	if snap.State == "idle" || snap.SessionID == nil || *snap.SessionID != info2.SessionID {
		t.Fatalf("new session after idle reported stale snapshot: state=%q sessionID=%v want=%d", snap.State, snap.SessionID, info2.SessionID)
	}
	// Download summaries must redact URL tokens in FeedTitle just like episode summaries.
	sum := toDownloadSummaryFromDetail(model.PodcastEpisodeDetail{
		PodcastEpisode: eps[0].PodcastEpisode,
		FeedTitle:      "Show https://feed.example/rss?token=supersecret",
	})
	if strings.Contains(sum.FeedTitle, "supersecret") {
		t.Fatalf("FeedTitle leaked secret token in download summary: %q", sum.FeedTitle)
	}
}

func TestInvariantA2_EnsurePodcastClientConcurrentRaceFree(t *testing.T) {
	s := New(nil, nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if c := s.ensurePodcastClient(); c == nil {
				t.Error("ensurePodcastClient returned nil")
			}
		})
	}
	wg.Wait()
}

func TestPodcastResetPrecedesProgressAndSameEpisodeResume(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "a", Title: "Ep A", URL: "https://cdn.example/a.mp3", DurationMs: 3600000},
	})
	id := eps[0].ID
	s.OnUIStateChange = func() {
		s.mu.Lock()
		session := s.sessionID
		s.mu.Unlock()
		if err := s.PodcastReportProgress(session, id, 42000, 3600000, false, 1); err != nil {
			t.Error(err)
		}
	}
	first, err := s.PodcastPlayEpisodeAt(id, 30000)
	if err != nil {
		t.Fatal(err)
	}
	s.OnUIStateChange = nil
	next, err := s.PodcastPlayEpisode(id, false)
	if err != nil || next.StartMs != 42000 {
		t.Fatalf("resume after immediate progress = %d, %v", next.StartMs, err)
	}
	if err := s.PodcastReportProgress(first.SessionID, id, 1000, 3600000, false, 1); err != nil {
		t.Fatal(err)
	}
	got, err := s.store.GetPodcastEpisode(id)
	if err != nil || got.PositionMs != 42000 {
		t.Fatalf("late report changed position to %d, %v", got.PositionMs, err)
	}
}
