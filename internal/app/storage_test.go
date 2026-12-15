package app

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
)

func seedStoragePodcastEpisodes(t *testing.T, st *store.Store, eps []model.PodcastEpisode) map[string]model.PodcastEpisode {
	t.Helper()
	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{
			URL:   "https://example.test/feed.xml",
			Title: "Storage Test Show",
		},
		Episodes: eps,
	}, "https://example.test/feed.xml")
	if err != nil {
		t.Fatalf("SubscribePodcast: %v", err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{
		View:   "all",
		FeedID: feed.ID,
		Limit:  len(eps) + 10,
	})
	if err != nil || len(page.Items) != len(eps) {
		t.Fatalf("QueryPodcastLibrary: got %d items, err=%v", len(page.Items), err)
	}
	byGUID := make(map[string]model.PodcastEpisode, len(page.Items))
	for _, item := range page.Items {
		byGUID[item.GUID] = item.PodcastEpisode
	}
	return byGUID
}

func TestStorageSummaryAndCleanupRules(t *testing.T) {
	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, nil)
	ConfigurePodcasts(svc, dataDir)
	defer Close(svc)

	byGUID := seedStoragePodcastEpisodes(t, st, []model.PodcastEpisode{
		{GUID: "g1", Title: "Played Episode", URL: "https://example.test/1.mp3", Bytes: 4096, DurationMs: 60_000},
		{GUID: "g2", Title: "Unplayed Episode", URL: "https://example.test/2.mp3", Bytes: 2048, DurationMs: 60_000},
		{GUID: "g3", Title: "Playing Played Episode", URL: "https://example.test/3.mp3", Bytes: 1024, DurationMs: 60_000},
		{GUID: "g4", Title: "Failed Partial Episode", URL: "https://example.test/4.mp3", Bytes: 3000, DurationMs: 60_000},
	})
	epPlayed := byGUID["g1"]
	epUnplayed := byGUID["g2"]
	epPlaying := byGUID["g3"]
	epFailed := byGUID["g4"]

	// Mark epPlayed and epPlaying as completed.
	if _, err := st.MarkPodcastEpisodesBatch([]string{epPlayed.ID, epPlaying.ID}, true); err != nil {
		t.Fatal(err)
	}

	dlDir := svc.podcastMgr.DownloadDir()
	if err := os.MkdirAll(filepath.Join(dlDir, ".staging"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeDownload := func(ep model.PodcastEpisode, state string, size int, enqueuedAt string) {
		t.Helper()
		dl := model.PodcastDownload{
			EpisodeID:  ep.ID,
			State:      state,
			URL:        ep.URL,
			Media:      ep.Media(),
			Bytes:      int64(size),
			TotalBytes: ep.Bytes,
			EnqueuedAt: enqueuedAt,
			Generation: 1,
		}
		if state == model.DownloadComplete {
			p := podcast.DownloadPath(dlDir, ep.ID)
			if err := os.WriteFile(p, bytes.Repeat([]byte("A"), size), 0o644); err != nil {
				t.Fatal(err)
			}
			dl.Path = p
		} else {
			p := filepath.Join(dlDir, ".staging", ep.ID+".part")
			if err := os.WriteFile(p, bytes.Repeat([]byte("P"), size), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.SavePodcastDownload(dl); err != nil {
			t.Fatal(err)
		}
	}

	writeDownload(epPlayed, model.DownloadComplete, 4096, "2026-01-01T00:00:00Z")
	writeDownload(epUnplayed, model.DownloadComplete, 2048, "2026-01-02T00:00:00Z")
	writeDownload(epPlaying, model.DownloadComplete, 1024, "2026-01-03T00:00:00Z")
	writeDownload(epFailed, model.DownloadFailed, 512, "2026-01-04T00:00:00Z")

	// Mark epPlaying as actively playing so cleanup protects it.
	svc.mu.Lock()
	svc.currentEpisodeID = epPlaying.ID
	svc.mu.Unlock()

	// Seed speech model & runtime files.
	modelFile := filepath.Join(speech.ModelDir(dataDir, "sensevoice-small-int8"), "model.int8.onnx")
	if err := os.MkdirAll(filepath.Dir(modelFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelFile, bytes.Repeat([]byte("M"), 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	rtFile := filepath.Join(speech.RuntimeDir(dataDir), "libsherpa-onnx-c-api.so")
	if err := os.MkdirAll(filepath.Dir(rtFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rtFile, bytes.Repeat([]byte("R"), 4000), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed three managed transcript cache files (inactive epPlayed, playing epPlaying,
	// actively transcribing epUnplayed) plus an unrelated JSON file that must be ignored.
	vttPath := filepath.Join(t.TempDir(), "sample.vtt")
	vtt := "WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nHello world\n"
	if err := os.WriteFile(vttPath, []byte(vtt), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := podcast.ImportTranscript(dataDir, epPlayed, vttPath); err != nil {
		t.Fatal(err)
	}
	if _, err := podcast.ImportTranscript(dataDir, epPlaying, vttPath); err != nil {
		t.Fatal(err)
	}
	if _, err := podcast.ImportTranscript(dataDir, epUnplayed, vttPath); err != nil {
		t.Fatal(err)
	}
	unrelatedPath := filepath.Join(dataDir, "podcasts", "transcripts", "unrelated-notes.json")
	if err := os.WriteFile(unrelatedPath, []byte(`{"keep":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctrl := svc.ensureSubtitles()
	ctrl.mu.Lock()
	ctrl.active = true
	ctrl.episodeID = epUnplayed.ID
	ctrl.mu.Unlock()

	limitMB := 1024
	if _, err := svc.UpdateSettings(SettingsPatch{PodcastMaxStorageMB: &limitMB}); err != nil {
		t.Fatal(err)
	}

	summary, err := svc.StorageGetSummary()
	if err != nil {
		t.Fatalf("StorageGetSummary: %v", err)
	}
	if summary.AudioCompletedCount != 3 || summary.AudioCompletedBytes != 4096+2048+1024 {
		t.Fatalf("completed audio = (%d, %d), want (3, %d)", summary.AudioCompletedCount, summary.AudioCompletedBytes, 4096+2048+1024)
	}
	if summary.AudioPartialBytes != 512 || summary.PartialReclaimCount != 1 || summary.PartialReclaimBytes != 512 {
		t.Fatalf("partial audio = %+v", summary)
	}
	if summary.PlayedAudioCount != 1 || summary.PlayedAudioBytes != 4096 {
		t.Fatalf("played reclaimable = (%d, %d), want (1, 4096)", summary.PlayedAudioCount, summary.PlayedAudioBytes)
	}
	if summary.SpeechModelsBytes != 8192 || summary.SpeechRuntimeBytes != 4000 {
		t.Fatalf("speech bytes = (models=%d, runtime=%d), want (8192, 4000)", summary.SpeechModelsBytes, summary.SpeechRuntimeBytes)
	}
	// Only the 3 managed SHA-256 transcript files are counted (unrelated-notes.json ignored);
	// only epPlayed (1 file) is reclaimable because epPlaying and epUnplayed are protected.
	if summary.TranscriptCacheCount != 3 || summary.TranscriptReclaimCount != 1 || summary.TranscriptCacheBytes <= 0 || summary.TranscriptReclaimBytes <= 0 {
		t.Fatalf("transcript cache = (total=%d/%d, reclaim=%d/%d)", summary.TranscriptCacheCount, summary.TranscriptCacheBytes, summary.TranscriptReclaimCount, summary.TranscriptReclaimBytes)
	}
	if summary.MaxStorageBytes != int64(limitMB)<<20 {
		t.Fatalf("maxStorageBytes = %d, want %d", summary.MaxStorageBytes, int64(limitMB)<<20)
	}

	// 1. Clean played episodes: removes epPlayed, skips active epPlaying, keeps epUnplayed.
	res, err := svc.StorageCleanup("played")
	if err != nil {
		t.Fatalf("StorageCleanup(played): %v", err)
	}
	if res.RemovedCount != 1 || res.FreedBytes != 4096 || res.SkippedActive != 1 {
		t.Fatalf("played cleanup = %+v, want removed=1 freed=4096 skipped=1", res)
	}
	if _, err := os.Stat(podcast.DownloadPath(dlDir, epPlayed.ID)); !os.IsNotExist(err) {
		t.Fatalf("expected epPlayed audio removed")
	}
	if _, err := os.Stat(podcast.DownloadPath(dlDir, epPlaying.ID)); err != nil {
		t.Fatalf("expected epPlaying audio kept: %v", err)
	}
	if _, err := os.Stat(podcast.DownloadPath(dlDir, epUnplayed.ID)); err != nil {
		t.Fatalf("expected epUnplayed audio kept: %v", err)
	}

	// 2. Clean stale partials: removes ep-failed .part file.
	res, err = svc.StorageCleanup("stale_partials")
	if err != nil {
		t.Fatalf("StorageCleanup(stale_partials): %v", err)
	}
	if res.RemovedCount != 1 || res.FreedBytes != 512 {
		t.Fatalf("stale_partials cleanup = %+v", res)
	}

	// 3. Clean transcript cache: removes epPlayed transcript, protects BOTH actively
	// playing epPlaying AND actively transcribing epUnplayed, and leaves unrelated JSON untouched.
	res, err = svc.StorageCleanup("transcript_cache")
	if err != nil {
		t.Fatalf("StorageCleanup(transcript_cache): %v", err)
	}
	if res.RemovedCount != 1 || res.SkippedActive != 2 || res.FreedBytes <= 0 {
		t.Fatalf("transcript_cache cleanup = %+v, want removed=1 skipped=2", res)
	}
	if _, err := os.Stat(unrelatedPath); err != nil {
		t.Fatalf("unrelated JSON file must not be removed: %v", err)
	}
	if _, ok := podcast.LoadCachedOrPartialTranscript(dataDir, epPlaying); !ok {
		t.Fatalf("playing episode transcript must be preserved")
	}
	if _, ok := podcast.LoadCachedOrPartialTranscript(dataDir, epUnplayed); !ok {
		t.Fatalf("transcribing episode transcript must be preserved")
	}

	// 4. Clear transcription lock and test all_downloads (still protects active ep-playing).
	ctrl.mu.Lock()
	ctrl.active = false
	ctrl.episodeID = ""
	ctrl.mu.Unlock()

	res, err = svc.StorageCleanup("all_downloads")
	if err != nil {
		t.Fatalf("StorageCleanup(all_downloads): %v", err)
	}
	if res.RemovedCount != 1 || res.FreedBytes != 2048 || res.SkippedActive != 1 {
		t.Fatalf("all_downloads cleanup = %+v, want removed=1 freed=2048 skipped=1", res)
	}

	// 5. Invalid cleanup rule is rejected.
	if _, err := svc.StorageCleanup("unknown_rule"); err == nil {
		t.Fatal("expected error for unknown cleanup rule")
	}
}

func TestStorageLimitAutoEvictsPlayedAndProtectsUnplayed(t *testing.T) {
	audioPayload := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), bytes.Repeat([]byte{0x55}, 5990)...) // 6000 bytes
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(audioPayload)
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	byGUID := seedStoragePodcastEpisodes(t, st, []model.PodcastEpisode{
		{GUID: "g1", Title: "Old Played", URL: srv.URL + "/1.mp3", Bytes: 6000, DurationMs: 60_000},
		{GUID: "g2", Title: "Unplayed Keep", URL: srv.URL + "/2.mp3", Bytes: 6000, DurationMs: 60_000},
		{GUID: "g3", Title: "New One", URL: srv.URL + "/3.mp3", Bytes: 6000, DurationMs: 60_000},
		{GUID: "g4", Title: "New Two", URL: srv.URL + "/4.mp3", Bytes: 6000, DurationMs: 60_000},
	})
	epOldPlayed := byGUID["g1"]
	epUnplayed := byGUID["g2"]
	epNew1 := byGUID["g3"]
	epNew2 := byGUID["g4"]

	if _, err := st.MarkPodcastEpisodesBatch([]string{epOldPlayed.ID}, true); err != nil {
		t.Fatal(err)
	}

	// Cap at 13,000 bytes: room for 2 episodes (12,000 bytes), not 3 (18,000 bytes).
	mgr := podcast.NewManager(podcast.ManagerConfig{
		Store:           st,
		Client:          podcast.NewClient(srv.Client().Transport),
		DataDir:         dataDir,
		MaxStorageBytes: func() int64 { return 13_000 },
	})
	dlDir := mgr.DownloadDir()
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, ep := range []model.PodcastEpisode{epOldPlayed, epUnplayed} {
		p := podcast.DownloadPath(dlDir, ep.ID)
		if err := os.WriteFile(p, audioPayload, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := st.SavePodcastDownload(model.PodcastDownload{
			EpisodeID:  ep.ID,
			State:      model.DownloadComplete,
			URL:        ep.URL,
			Media:      ep.Media(),
			Bytes:      int64(len(audioPayload)),
			TotalBytes: int64(len(audioPayload)),
			Path:       p,
			EnqueuedAt: time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano),
			Generation: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	waitState := func(epID, want string) model.PodcastDownload {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			dl, ok, err := st.GetPodcastDownload(epID)
			if err == nil && ok && dl.State == want {
				return dl
			}
			time.Sleep(25 * time.Millisecond)
		}
		dl, _, _ := st.GetPodcastDownload(epID)
		t.Fatalf("episode %s state = %q (err=%q), want %q", epID, dl.State, dl.Error, want)
		return dl
	}

	// 1. Downloading epNew1 should auto-evict epOldPlayed and succeed.
	if _, err := mgr.EnqueueDownload(epNew1.ID); err != nil {
		t.Fatal(err)
	}
	waitState(epNew1.ID, model.DownloadComplete)
	if old, ok, _ := st.GetPodcastDownload(epOldPlayed.ID); !ok || old.State != model.DownloadRemoved {
		t.Fatalf("expected epOldPlayed evicted, got %+v", old)
	}
	if keep, ok, _ := st.GetPodcastDownload(epUnplayed.ID); !ok || keep.State != model.DownloadComplete {
		t.Fatalf("expected epUnplayed retained, got %+v", keep)
	}

	// 2. Now 2 unplayed episodes occupy 12,000 bytes (cap 13,000).
	// Downloading epNew2 must NOT evict unplayed episodes; it should fail with ErrStorageLimitExceeded.
	if _, err := mgr.EnqueueDownload(epNew2.ID); err != nil {
		t.Fatal(err)
	}
	failed := waitState(epNew2.ID, model.DownloadFailed)
	if failed.Error != podcast.ErrStorageLimitExceeded.Error() {
		t.Fatalf("epNew2 error = %q, want %q", failed.Error, podcast.ErrStorageLimitExceeded.Error())
	}
	if keep, ok, _ := st.GetPodcastDownload(epUnplayed.ID); !ok || keep.State != model.DownloadComplete {
		t.Fatalf("expected epUnplayed still retained, got %+v", keep)
	}
}
