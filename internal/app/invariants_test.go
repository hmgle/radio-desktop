package app

import (
	"strings"
	"sync"
	"testing"
	"time"

	"radio-desktop/internal/model"
)

// TestInvariantC3_PodcastNowPlayingUsesCanonicalArtURL reproduces counterexample C3:
// PodcastPlayEpisode and PodcastPlayTransient must pass the canonical upstream FeedImage
// (not a loopback relay URL) to nowPlaying, so manual proxy mode never sends 127.0.0.1 to a proxy.
func TestInvariantC3_PodcastNowPlayingUsesCanonicalArtURL(t *testing.T) {
	canonicalArt := "https://cdn.example/show-art.jpg"
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep1", Title: "Episode 1", URL: "https://cdn.example/ep1.mp3", DurationMs: 60000},
	})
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
	// UI still receives the rewritten relay URL (when network relay is active),
	// while OS Now Playing receives the canonical upstream URL.
	if s.network != nil && !strings.HasPrefix(info.Episode.FeedImage, "http://127.0.0.1:") {
		t.Fatalf("expected rewritten UI artwork URL, got %q", info.Episode.FeedImage)
	}
	s.np.mu.Lock()
	gotArt := s.np.artURL
	s.np.mu.Unlock()
	if gotArt != canonicalArt {
		t.Fatalf("C3 violated on PodcastPlayEpisode: np.artURL = %q, want %q", gotArt, canonicalArt)
	}

	// Same invariant for transient playback.
	transientArt := "https://cdn.example/transient-art.jpg"
	_, err = s.PodcastPlayTransient(model.PodcastTransientEpisode{
		Title:     "Transient Ep",
		FeedTitle: "Transient Show",
		FeedImage: transientArt,
		URL:       "https://cdn.example/transient.mp3",
	})
	if err != nil {
		t.Fatal(err)
	}
	s.np.mu.Lock()
	gotArt = s.np.artURL
	s.np.mu.Unlock()
	if gotArt != transientArt {
		t.Fatalf("C3 violated on PodcastPlayTransient: np.artURL = %q, want %q", gotArt, transientArt)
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
