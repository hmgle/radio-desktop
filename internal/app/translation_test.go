package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/store"
	"radio-desktop/internal/translate"
)

func seedPodcastEpisodeForTranslation(t *testing.T, svc *Service, epID, url string, cues []model.PodcastTranscriptCue) model.PodcastEpisode {
	t.Helper()
	feedURL := "https://example.test/feed-" + epID + ".xml"
	ep := model.PodcastEpisode{
		GUID:       "guid-" + epID,
		Title:      "Episode " + epID,
		URL:        url,
		Bytes:      4096,
		DurationMs: 120_000,
	}
	feed, err := svc.store.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: feedURL, Title: "Test Show"},
		Episodes: []model.PodcastEpisode{ep},
	}, feedURL)
	if err != nil {
		t.Fatalf("SubscribePodcast: %v", err)
	}
	page, err := svc.store.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{
		View:   "all",
		FeedID: feed.ID,
		Limit:  10,
	})
	if err != nil || len(page.Items) == 0 {
		t.Fatalf("QueryPodcastLibrary: items=%d err=%v", len(page.Items), err)
	}
	got := page.Items[0].PodcastEpisode
	if len(cues) > 0 {
		vtt := podcast.FormatWebVTT(cues)
		vttPath := filepath.Join(t.TempDir(), epID+".vtt")
		if err := os.WriteFile(vttPath, []byte(vtt), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := podcast.ImportTranscript(svc.podcastDataDir(), got, vttPath); err != nil {
			t.Fatalf("ImportTranscript: %v", err)
		}
	}
	return got
}

func waitTranslationStatus(t *testing.T, svc *Service, wantStatus string, timeout time.Duration) PodcastTranslationState {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := svc.PodcastGetTranslationState()
		if st.Status == wantStatus {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for translation status %q; got %+v", wantStatus, svc.PodcastGetTranslationState())
	return PodcastTranslationState{}
}

func TestTranslationStartsWithoutASRAndPrioritizesSeek(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	ConfigurePodcasts(svc, t.TempDir())
	defer Close(svc)

	var cues []model.PodcastTranscriptCue
	for i := 0; i < 12; i++ {
		cues = append(cues, model.PodcastTranscriptCue{
			StartMs: int64(i * 5000),
			EndMs:   int64((i + 1) * 5000),
			Text:    "Welcome back to the show segment " + string(rune('A'+i)),
		})
	}
	ep := seedPodcastEpisodeForTranslation(t, svc, "ep-seek", "https://cdn.example.test/seek.mp3", cues)

	var mu sync.Mutex
	var batchOrder []string
	gate := make(chan struct{})
	firstStarted := make(chan struct{})
	once := sync.Once{}

	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, packID string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		mu.Lock()
		for _, it := range items {
			batchOrder = append(batchOrder, it.Text)
		}
		mu.Unlock()
		once.Do(func() {
			close(firstStarted)
			select {
			case <-gate:
			case <-ctx.Done():
			}
		})
		out := make([]translate.BatchItem, 0, len(items))
		for _, it := range items {
			out = append(out, translate.BatchItem{Key: it.Key, Text: "[" + packID + "] " + it.Text})
		}
		return out, nil
	}

	// Start with no ASR active, starting at 0ms.
	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatalf("PodcastStartTranslation: %v", err)
	}
	<-firstStarted
	// Seek to cue index 10 (50s) while first batch is in flight; next batch must prioritize index 10.
	svc.PodcastSubtitleFollow(ep.ID, 50_000)
	close(gate)

	done := waitTranslationStatus(t, svc, "done", 3*time.Second)
	if done.TranslatedCount != len(cues) || done.TotalCount != len(cues) {
		t.Fatalf("unexpected coverage: %+v", done)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(batchOrder) < 6 {
		t.Fatalf("expected all cues translated, got %d", len(batchOrder))
	}
	// First batch starts at segment A (0ms); second batch must jump to segment K (50s).
	if !strings.HasSuffix(batchOrder[0], "A") {
		t.Fatalf("expected first translated cue A, got %q", batchOrder[0])
	}
	if !strings.HasSuffix(batchOrder[translationBatchSize], "K") {
		t.Fatalf("expected seek-prioritized batch to start with K, got %q (order=%v)", batchOrder[translationBatchSize], batchOrder)
	}
}

func TestTranslationEarlyCueInsertReimportSwitchDirectionAndEpisode(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	ConfigurePodcasts(svc, t.TempDir())
	defer Close(svc)

	lateCue := model.PodcastTranscriptCue{StartMs: 30_000, EndMs: 35_000, Text: "Late English sentence."}
	earlyCue := model.PodcastTranscriptCue{StartMs: 0, EndMs: 4_000, Text: "Early backfilled English sentence."}
	ep := seedPodcastEpisodeForTranslation(t, svc, "ep-inc", "https://cdn.example.test/inc.mp3", []model.PodcastTranscriptCue{lateCue})

	svc.translateBatchFn = func(_ context.Context, _ translate.Config, packID string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		out := make([]translate.BatchItem, 0, len(items))
		for _, it := range items {
			out = append(out, translate.BatchItem{Key: it.Key, Text: packID + ":" + it.Text})
		}
		return out, nil
	}

	// Simulate active ASR so translation loop waits for incremental cues.
	subCtrl := svc.ensureSubtitles()
	subCtrl.mu.Lock()
	subCtrl.active = true
	subCtrl.episodeID = ep.ID
	subCtrl.inFlightCues = []model.PodcastTranscriptCue{lateCue}
	subCtrl.mu.Unlock()

	if _, err := svc.PodcastStartTranslation(ep.ID, 30_000, translate.DirectionEnZh); err != nil {
		t.Fatalf("PodcastStartTranslation: %v", err)
	}

	// Insert earlier cue mid-run (as progressive ASR backfills window 0).
	time.Sleep(50 * time.Millisecond)
	svc.notifyTranslationCues(ep.ID, ep.Media(), false, []model.PodcastTranscriptCue{earlyCue})

	// Finish ASR so translation loop finishes.
	time.Sleep(80 * time.Millisecond)
	subCtrl.mu.Lock()
	subCtrl.active = false
	subCtrl.episodeID = ""
	subCtrl.mu.Unlock()
	svc.notifyTranslationCues(ep.ID, ep.Media(), true, []model.PodcastTranscriptCue{earlyCue, lateCue})

	done := waitTranslationStatus(t, svc, "done", 3*time.Second)
	if done.TranslatedCount != 2 {
		t.Fatalf("expected both early and late cues translated, got %+v", done)
	}

	// Re-importing a brand new transcript must invalidate stale cue keys and translate new cues.
	newCue := model.PodcastTranscriptCue{StartMs: 0, EndMs: 5_000, Text: "Brand new imported caption."}
	vttPath := filepath.Join(t.TempDir(), "reimport.vtt")
	if err := os.WriteFile(vttPath, []byte(podcast.FormatWebVTT([]model.PodcastTranscriptCue{newCue})), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(ep.ID, vttPath); err != nil {
		t.Fatalf("importTranscriptFile: %v", err)
	}
	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatalf("PodcastStartTranslation after reimport: %v", err)
	}
	waitTranslationStatus(t, svc, "done", 3*time.Second)
	snap, err := svc.PodcastLoadTranslationSnapshot(ep.ID, translate.DirectionEnZh)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Entries[translate.CueKey(newCue)] != "en-zh:Brand new imported caption." {
		t.Fatalf("reimported cue missing translation: %+v", snap.Entries)
	}
	if _, staleExists := snap.Entries[translate.CueKey(lateCue)]; staleExists {
		t.Fatalf("stale cue key should have been pruned after reimport")
	}

	// Switching direction keeps separate per-pack cache without clobbering en-zh.
	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionZhEn); err != nil {
		t.Fatalf("switch direction: %v", err)
	}
	waitTranslationStatus(t, svc, "done", 3*time.Second)
	snapZhEn, _ := svc.PodcastLoadTranslationSnapshot(ep.ID, translate.DirectionZhEn)
	snapEnZh, _ := svc.PodcastLoadTranslationSnapshot(ep.ID, translate.DirectionEnZh)
	if !strings.HasPrefix(snapZhEn.Entries[translate.CueKey(newCue)], "zh-en:") {
		t.Fatalf("expected zh-en translation, got %+v", snapZhEn.Entries)
	}
	if !strings.HasPrefix(snapEnZh.Entries[translate.CueKey(newCue)], "en-zh:") {
		t.Fatalf("en-zh cache must stay intact after direction switch, got %+v", snapEnZh.Entries)
	}

	// Reject ephemeral transient episode.
	if _, err := svc.PodcastStartTranslation("ephemeral:abc123", 0, ""); err == nil {
		t.Fatalf("expected ephemeral episode to be rejected")
	}
}

func TestExportBilingualAndTranslatedNeverDropsUntranslatedCues(t *testing.T) {
	cues := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Hello world."},
		{StartMs: 2000, EndMs: 4000, Text: "Untranslated second line."},
	}
	tr := map[string]string{
		translate.CueKey(cues[0]): "你好世界。",
	}

	biPath := filepath.Join(t.TempDir(), "out.bilingual.vtt")
	if err := podcast.ExportTranscriptWithTranslations(cues, tr, translate.CueKey, "bilingual", biPath); err != nil {
		t.Fatalf("Export bilingual: %v", err)
	}
	rawBi, _ := os.ReadFile(biPath)
	biStr := string(rawBi)
	if !strings.Contains(biStr, "Hello world.\n你好世界。") || !strings.Contains(biStr, "Untranslated second line.") {
		t.Fatalf("unexpected bilingual VTT:\n%s", biStr)
	}

	trPath := filepath.Join(t.TempDir(), "out.translated.srt")
	if err := podcast.ExportTranscriptWithTranslations(cues, tr, translate.CueKey, "translated", trPath); err != nil {
		t.Fatalf("Export translated: %v", err)
	}
	rawTr, _ := os.ReadFile(trPath)
	trStr := string(rawTr)
	if !strings.Contains(trStr, "你好世界。") || !strings.Contains(trStr, "Untranslated second line.") {
		t.Fatalf("translated SRT must preserve untranslated cues as original fallback:\n%s", trStr)
	}
}
