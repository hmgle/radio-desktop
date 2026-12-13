package app

import (
	"context"
	"path/filepath"
	"testing"

	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
)

func strPtr(v string) *string { return &v }
func intPtr(v int) *int       { return &v }
func boolPtr(v bool) *bool    { return &v }

func TestSubtitleSettingsValidationAndDefaults(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, nil)
	defer Close(svc)

	got := svc.GetSettings()
	if got.SubtitleModel != speech.DefaultModelID || got.SubtitleLanguage != "auto" || got.SubtitleMaxSegmentSecs != 8 || got.SubtitleShowBar {
		t.Fatalf("unexpected subtitle defaults: %+v", got)
	}

	// Valid SenseVoice language & bar toggle.
	updated, err := svc.UpdateSettings(SettingsPatch{
		SubtitleLanguage:       strPtr("zh"),
		SubtitleThreads:        intPtr(2),
		SubtitleMaxSegmentSecs: intPtr(12),
		SubtitleModelMirror:    strPtr("https://mirror.example.com/models"),
		SubtitleShowBar:        boolPtr(true),
	})
	if err != nil {
		t.Fatalf("UpdateSettings valid: %v", err)
	}
	if updated.SubtitleLanguage != "zh" || updated.SubtitleThreads != 2 || !updated.SubtitleShowBar {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}

	// Switching to Qwen3 without specifying language auto-resets language to "auto".
	updated, err = svc.UpdateSettings(SettingsPatch{
		SubtitleModel: strPtr("qwen3-asr-0.6b-int8"),
	})
	if err != nil {
		t.Fatalf("UpdateSettings switch to qwen3: %v", err)
	}
	if updated.SubtitleLanguage != "auto" {
		t.Fatalf("expected language auto-reset to auto for qwen3, got %q", updated.SubtitleLanguage)
	}

	// Explicit non-auto language for Qwen3 must be rejected.
	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleLanguage: strPtr("zh"),
	}); err == nil {
		t.Fatal("expected error when setting non-auto language on qwen3")
	}

	// Invalid mirror, model, threads, segment secs must be rejected.
	for _, patch := range []SettingsPatch{
		{SubtitleModel: strPtr("nonexistent-model")},
		{SubtitleThreads: intPtr(64)},
		{SubtitleMaxSegmentSecs: intPtr(1)},
		{SubtitleMaxSegmentSecs: intPtr(25)},
		{SubtitleModelMirror: strPtr("https://mirror.example.com/?bad=1")},
	} {
		if _, err := svc.UpdateSettings(patch); err == nil {
			t.Fatalf("expected invalid patch %+v to fail", patch)
		}
	}
}

func TestShouldKeepRunningAndDownloadProtectionDuringSubtitleWork(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.test/feed.xml", Title: "Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep-1", Title: "Ep 1", URL: "https://example.test/ep1.mp3"},
		},
	}, "https://example.test/feed.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("QueryPodcastLibrary: %v (%d)", err, len(page.Items))
	}
	ep := page.Items[0]

	if ShouldKeepRunning(svc) {
		t.Fatal("expected ShouldKeepRunning false while idle")
	}

	ctrl := svc.ensureSubtitles()
	ctrl.mu.Lock()
	ctrl.active = true
	ctrl.episodeID = ep.ID
	ctrl.media = ep.Media()
	ctrl.follower = podcast.NewProgressiveFollower(ep.PodcastEpisode, 1000)
	ctrl.mu.Unlock()

	if !ShouldKeepRunning(svc) {
		t.Fatal("expected ShouldKeepRunning true during active transcription")
	}
	if _, err := svc.PodcastDownloadEnqueue(ep.ID); err != podcast.ErrSubtitleBusy {
		t.Fatalf("expected ErrSubtitleBusy when downloading active subtitle episode, got %v", err)
	}

	svc.PodcastSubtitleFollow(ep.ID, 42_000)
	if got := ctrl.follower.PositionMs(); got != 42_000 {
		t.Fatalf("expected follower position 42000, got %d", got)
	}

	ctrl.mu.Lock()
	ctrl.active = false
	ctrl.episodeID = ""
	ctrl.follower = nil
	ctrl.mu.Unlock()

	if ShouldKeepRunning(svc) {
		t.Fatal("expected ShouldKeepRunning false after transcription finishes")
	}
}
