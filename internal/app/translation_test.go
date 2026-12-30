package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

func TestTranslationEmptyMissingAndWrongKeyBoundedNoBusyLoop(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(items []translate.BatchItem) []translate.BatchItem
	}{
		{"empty_text", func(items []translate.BatchItem) []translate.BatchItem {
			return []translate.BatchItem{{Key: items[0].Key, Text: "   "}}
		}},
		{"missing_items", func(_ []translate.BatchItem) []translate.BatchItem { return nil }},
		{"wrong_key", func(_ []translate.BatchItem) []translate.BatchItem {
			return []translate.BatchItem{{Key: "bogus-key", Text: "ignored"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			svc := New(st, nil)
			ConfigurePodcasts(svc, t.TempDir())
			defer Close(svc)

			ep := seedPodcastEpisodeForTranslation(t, svc, "ep-"+tc.name, "https://cdn.example.test/"+tc.name+".mp3", []model.PodcastTranscriptCue{
				{StartMs: 0, EndMs: 2000, Text: "Hello world sentence."},
			})

			var calls atomic.Int64
			svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
				calls.Add(1)
				return tc.fn(items), nil
			}

			if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
				t.Fatal(err)
			}
			got := waitTranslationStatus(t, svc, "failed", 2*time.Second)
			if got.TranslatedCount != 0 {
				t.Fatalf("expected 0 translated, got %+v", got)
			}
			if n := calls.Load(); n > int64(maxCueTranslationAttempts) {
				t.Fatalf("expected <= %d calls, got %d (busy loop!)", maxCueTranslationAttempts, n)
			}
		})
	}
}

func TestTranslationPartialBadCueSkipsAndFinishesRemaining(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	ConfigurePodcasts(svc, t.TempDir())
	defer Close(svc)

	cues := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Bad cue that returns blank"},
		{StartMs: 2000, EndMs: 4000, Text: "Good cue that translates fine"},
	}
	ep := seedPodcastEpisodeForTranslation(t, svc, "ep-partial-bad", "https://cdn.example.test/pb.mp3", cues)
	badKey := translate.CueKey(cues[0])
	goodKey := translate.CueKey(cues[1])

	var calls atomic.Int64
	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		calls.Add(1)
		out := make([]translate.BatchItem, 0, len(items))
		for _, it := range items {
			if it.Key == badKey {
				out = append(out, translate.BatchItem{Key: it.Key, Text: ""})
			} else {
				out = append(out, translate.BatchItem{Key: it.Key, Text: "翻译成功"})
			}
		}
		return out, nil
	}

	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatal(err)
	}
	done := waitTranslationStatus(t, svc, "done", 2*time.Second)
	if done.TranslatedCount != 1 || done.TotalCount != 2 {
		t.Fatalf("expected 1/2 translated, got %+v", done)
	}
	if calls.Load() > 3 {
		t.Fatalf("too many batch calls: %d", calls.Load())
	}
	snap, err := svc.PodcastLoadTranslationSnapshot(ep.ID, translate.DirectionEnZh)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Entries[goodKey] != "翻译成功" || snap.Entries[badKey] != "" {
		t.Fatalf("unexpected entries: %+v", snap.Entries)
	}
}

func TestTranslationIdempotentCoalescingGenerationIsolationAndSameLengthReimport(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	ConfigurePodcasts(svc, t.TempDir())
	defer Close(svc)

	cues1 := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Original line one"},
		{StartMs: 2000, EndMs: 4000, Text: "Original line two"},
	}
	ep := seedPodcastEpisodeForTranslation(t, svc, "ep-gen", "https://cdn.example.test/gen.mp3", cues1)

	started := make(chan struct{}, 4)
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	defer release()
	var batchNum atomic.Int32

	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		n := batchNum.Add(1)
		started <- struct{}{}
		if n == 1 {
			// Ignore ctx cancellation briefly to simulate a cancelling old loop
			// trying to return stale output after a newer same-episode/same-direction job started!
			<-releaseFirst
			out := make([]translate.BatchItem, 0, len(items))
			for _, it := range items {
				out = append(out, translate.BatchItem{Key: it.Key, Text: "STALE_OLD_GEN"})
			}
			return out, nil
		}
		out := make([]translate.BatchItem, 0, len(items))
		for _, it := range items {
			out = append(out, translate.BatchItem{Key: it.Key, Text: "FRESH:" + it.Text})
		}
		return out, nil
	}

	// Start 1, then duplicate identical start must coalesce (same Generation, no extra worker batch).
	st1, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	stDup, err := svc.PodcastStartTranslation(ep.ID, 1000, translate.DirectionEnZh)
	if err != nil {
		t.Fatal(err)
	}
	if stDup.Generation != st1.Generation {
		t.Fatalf("duplicate identical start should coalesce: gen1=%d genDup=%d", st1.Generation, stDup.Generation)
	}

	// Replace transcript with SAME length (2 cues) but different text: must bump generation & restart.
	cues2 := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Replaced line one"},
		{StartMs: 2000, EndMs: 4000, Text: "Replaced line two"},
	}
	vtt2 := filepath.Join(t.TempDir(), "replaced.vtt")
	if err := os.WriteFile(vtt2, []byte(podcast.FormatWebVTT(cues2)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(ep.ID, vtt2); err != nil {
		t.Fatal(err)
	}
	st2, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Generation <= st1.Generation {
		t.Fatalf("same-length replacement must advance generation: gen1=%d gen2=%d", st1.Generation, st2.Generation)
	}
	waitTranslationStatus(t, svc, "done", 3*time.Second)

	// Now release the old cancelling loop: it must NOT overwrite gen2's entries or state!
	release()
	time.Sleep(80 * time.Millisecond)

	snap, err := svc.PodcastLoadTranslationSnapshot(ep.ID, translate.DirectionEnZh)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Entries[translate.CueKey(cues2[0])] != "FRESH:Replaced line one" {
		t.Fatalf("expected fresh translation intact, got %+v", snap.Entries)
	}
	for k, v := range snap.Entries {
		if v == "STALE_OLD_GEN" {
			t.Fatalf("old cancelling loop leaked stale entry %s into new generation!", k)
		}
	}
}

func TestTranslationCancelsOnStopAndTransientPreviewAndHandlesLargeTranscript(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	ConfigurePodcasts(svc, t.TempDir())
	defer Close(svc)

	// 1. Stop playback (ReportPlaybackState("idle")) cancels active translation.
	ep := seedPodcastEpisodeForTranslation(t, svc, "ep-stop", "https://cdn.example.test/stop.mp3", []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Hello from episode."},
	})
	entered := make(chan struct{}, 2)
	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	svc.mu.Lock()
	svc.sessionID = 42
	svc.currentEpisodeID = ep.ID
	svc.playbackState = "playing"
	svc.mu.Unlock()
	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatal(err)
	}
	<-entered
	svc.ReportPlaybackState("idle", 42)
	waitTranslationStatus(t, svc, "cancelled", 2*time.Second)

	// 2. Switching to transient episode cancels active translation.
	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatal(err)
	}
	<-entered
	if _, err := svc.PodcastPlayTransient(model.PodcastTransientEpisode{
		URL:   "https://cdn.example.test/transient.mp3",
		Title: "Transient Preview",
	}); err != nil {
		t.Fatal(err)
	}
	waitTranslationStatus(t, svc, "cancelled", 2*time.Second)

	// 3. Large transcript (1000 cues) translates linearly and completes quickly.
	large := make([]model.PodcastTranscriptCue, 1000)
	for i := range large {
		large[i] = model.PodcastTranscriptCue{
			StartMs: int64(i * 1000),
			EndMs:   int64(i*1000 + 800),
			Text:    fmt.Sprintf("Transcript cue number %d in a long episode.", i),
		}
	}
	epLarge := seedPodcastEpisodeForTranslation(t, svc, "ep-large", "https://cdn.example.test/large.mp3", large)
	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "译:" + it.Key}
		}
		return out, nil
	}
	t0 := time.Now()
	if _, err := svc.PodcastStartTranslation(epLarge.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatal(err)
	}
	done := waitTranslationStatus(t, svc, "done", 5*time.Second)
	if done.TranslatedCount != 1000 || done.TotalCount != 1000 {
		t.Fatalf("expected 1000/1000, got %+v", done)
	}
	if time.Since(t0) > 3*time.Second {
		t.Fatalf("large transcript translation unexpectedly slow: %v", time.Since(t0))
	}
}

func TestTranslationAutoResumesAfterModelInstallWithoutTogglingMode(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	ConfigurePodcasts(svc, t.TempDir())
	defer Close(svc)

	ep := seedPodcastEpisodeForTranslation(t, svc, "ep-resume-model", "https://cdn.example.test/m.mp3", []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Hello after model install."},
	})
	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleTranslationMode:      strPtr("bilingual"),
		SubtitleTranslationDirection: strPtr(translate.DirectionEnZh),
	}); err != nil {
		t.Fatal(err)
	}
	// First start without translateBatchFn -> model_missing (no model files installed in temp dir).
	stMissing, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh)
	if err != nil {
		t.Fatal(err)
	}
	if stMissing.Status != "model_missing" {
		t.Fatalf("expected model_missing, got %+v", stMissing)
	}
	// Simulate model becoming available + install completion hook while mode stays "bilingual".
	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "安装后自动译文"}
		}
		return out, nil
	}
	svc.autoResumeTranslationAfterModelInstall(translate.PackEnZh)

	done := waitTranslationStatus(t, svc, "done", 3*time.Second)
	if done.TranslatedCount != 1 || done.EpisodeID != ep.ID {
		t.Fatalf("expected auto-resumed translation done, got %+v", done)
	}
}

func seedSparseTranslationModel(t *testing.T, dataDir, packID string) {
	t.Helper()
	spec, err := translate.LookupSpec(packID)
	if err != nil {
		t.Fatal(err)
	}
	modelDir := translate.ModelDir(dataDir, packID)
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range spec.Files {
		p := filepath.Join(modelDir, f.Path)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, f.Size); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTranslationCancelDuringPendingDoctorProbeDoesNotPublishWorkerMissing(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	defer Close(svc)

	epA := seedPodcastEpisodeForTranslation(t, svc, "ep-pending-a", "https://cdn.example.test/pa.mp3", []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Hello pending episode A."},
	})
	epB := seedPodcastEpisodeForTranslation(t, svc, "ep-pending-b", "https://cdn.example.test/pb.mp3", []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Hello pending episode B."},
	})

	// 1. Historical episode A ends in model_missing (sets historical state.EpisodeID = epA.ID).
	stA, err := svc.PodcastStartTranslation(epA.ID, 0, translate.DirectionEnZh)
	if err != nil || stA.Status != "model_missing" {
		t.Fatalf("expected epA model_missing, got %+v err=%v", stA, err)
	}

	// Now seed sparse model files so Doctor() is invoked deterministically without OS shell scripts.
	seedSparseTranslationModel(t, dir, translate.PackEnZh)

	probeEntered := make(chan struct{}, 2)
	releaseProbe := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseProbe) }) }
	defer release()

	svc.translateDoctorFn = func(ctx context.Context, _ translate.Config) translate.DoctorReport {
		probeEntered <- struct{}{}
		select {
		case <-releaseProbe:
		case <-ctx.Done():
		}
		return translate.DoctorReport{WorkerOK: false, WorkerDetail: translate.ErrWorkerMissing.Error()}
	}

	// 2. Start epB (pending in Doctor), then send a STALE cancel(epA.ID).
	// Stale cancel(epA) must NOT interrupt epB, must NOT bump gen, and must NOT leave pending stuck.
	doneB := make(chan PodcastTranslationState, 1)
	go func() {
		res, _ := svc.PodcastStartTranslation(epB.ID, 0, translate.DirectionEnZh)
		doneB <- res
	}()
	<-probeEntered

	// While epB is pending on PackEnZh, TranslateRemoveModel(PackEnZh) must report ErrBusy.
	if err := svc.TranslateRemoveModel(translate.PackEnZh); err != translate.ErrBusy {
		t.Fatalf("TranslateRemoveModel while pending should return ErrBusy, got %v", err)
	}

	// Stale cancel for historical epA must be a no-op while epB is pending.
	svc.PodcastCancelTranslation(epA.ID)
	if got := svc.ensureTranslation().activeEpisodeID(); got != epB.ID {
		t.Fatalf("stale cancel(epA) cleared pending epB: activeEpisodeID=%q", got)
	}
	release()
	resB := <-doneB
	if resB.EpisodeID != epB.ID || resB.Status != "worker_missing" {
		t.Fatalf("epB should complete its own probe unaffected by stale cancel(epA), got %+v", resB)
	}
	if svc.ensureTranslation().hasActiveWork() {
		t.Fatalf("expected hasActiveWork() == false after epB finished")
	}

	// 3. Matching cancel(epB) during pending Doctor probe aborts probe and publishes cancelled (never worker_missing).
	blockAgain := make(chan struct{})
	svc.translateDoctorFn = func(ctx context.Context, _ translate.Config) translate.DoctorReport {
		probeEntered <- struct{}{}
		<-ctx.Done()
		close(blockAgain)
		return translate.DoctorReport{WorkerOK: false, WorkerDetail: translate.ErrWorkerMissing.Error()}
	}
	doneB2 := make(chan PodcastTranslationState, 1)
	go func() {
		res, _ := svc.PodcastStartTranslation(epB.ID, 0, translate.DirectionEnZh)
		doneB2 <- res
	}()
	<-probeEntered
	svc.PodcastCancelTranslation(epB.ID)
	<-blockAgain
	<-doneB2
	gotAfterCancel := svc.PodcastGetTranslationState()
	if gotAfterCancel.Status != "cancelled" || svc.ensureTranslation().hasActiveWork() {
		t.Fatalf("expected cancelled and idle after matching pending cancel, got %+v active=%v", gotAfterCancel, svc.ensureTranslation().hasActiveWork())
	}

	// 4. Global cancel("") during pending probe also cancels cleanly.
	blockGlobal := make(chan struct{})
	svc.translateDoctorFn = func(ctx context.Context, _ translate.Config) translate.DoctorReport {
		probeEntered <- struct{}{}
		<-ctx.Done()
		close(blockGlobal)
		return translate.DoctorReport{WorkerOK: false, WorkerDetail: translate.ErrWorkerMissing.Error()}
	}
	doneGlobal := make(chan PodcastTranslationState, 1)
	go func() {
		res, _ := svc.PodcastStartTranslation(epB.ID, 0, translate.DirectionEnZh)
		doneGlobal <- res
	}()
	<-probeEntered
	svc.PodcastCancelTranslation("")
	<-blockGlobal
	<-doneGlobal
	gotGlobal := svc.PodcastGetTranslationState()
	if gotGlobal.Status != "cancelled" || svc.ensureTranslation().hasActiveWork() {
		t.Fatalf("expected cancelled and idle after global pending cancel, got %+v active=%v", gotGlobal, svc.ensureTranslation().hasActiveWork())
	}
}

func newTranslationTestService(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(st, nil)
	ConfigurePodcasts(svc, dir)
	t.Cleanup(func() { Close(svc) })
	return svc, dir
}

func TestTranslationGlobalCancelBeforeRegistrationAbortsStart(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	ep := seedPodcastEpisodeForTranslation(t, svc, "late-start", "https://example.test/late.mp3", []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 1000, Text: "First sentence."},
		{StartMs: 1000, EndMs: 2000, Text: "Second sentence."},
		{StartMs: 2000, EndMs: 3000, Text: "Third sentence."},
	})

	var calls atomic.Int32
	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		calls.Add(1)
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "ZH:" + it.Text}
		}
		return out, nil
	}

	req := svc.reserveTranslationStart(ep.ID)
	svc.PodcastCancelTranslation("")
	st, err := svc.startTranslation(req, 0, translate.DirectionEnZh)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 || st.TranslatedCount != 0 || svc.ensureTranslation().hasActiveWork() {
		t.Fatalf("late start should abort after global cancel: calls=%d state=%+v active=%v", calls.Load(), st, svc.ensureTranslation().hasActiveWork())
	}
}

func TestTranslationLateLookupCannotReplaceNewerSelection(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	cues := []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "Hello"}}
	a := seedPodcastEpisodeForTranslation(t, svc, "first", "https://example.test/a.mp3", cues)
	b := seedPodcastEpisodeForTranslation(t, svc, "second", "https://example.test/b.mp3", cues)

	// A playback switch must invalidate A even if B has no subtitles.
	stale := svc.reserveTranslationStart(a.ID)
	if _, err := svc.PodcastPlayEpisode(b.ID, false); err != nil {
		t.Fatal(err)
	}
	if st, err := svc.startTranslation(stale, 0, translate.PackEnZh); err != nil || st.Status != "idle" {
		t.Fatalf("late lookup survived playback switch: %+v, %v", st, err)
	}

	// Two translation requests may also overlap without a playback switch.
	stale = svc.reserveTranslationStart(a.ID)
	latest, err := svc.PodcastStartTranslation(b.ID, 0, translate.PackEnZh)
	if err != nil || latest.EpisodeID != b.ID {
		t.Fatalf("newer request: %+v, %v", latest, err)
	}
	if st, err := svc.startTranslation(stale, 0, translate.PackEnZh); err != nil || st != latest || svc.PodcastGetTranslationState() != latest {
		t.Fatalf("late lookup replaced newer request: %+v, %v", st, err)
	}
}

func TestTranslationNormalCancelPreservesCachedEntries(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	cues := make([]model.PodcastTranscriptCue, 10)
	for i := range cues {
		cues[i] = model.PodcastTranscriptCue{
			StartMs: int64(i * 1000),
			EndMs:   int64(i*1000 + 800),
			Text:    fmt.Sprintf("Cue number %d to translate.", i),
		}
	}
	ep := seedPodcastEpisodeForTranslation(t, svc, "cancel-cache", "https://example.test/cancel.mp3", cues)

	firstDone := make(chan struct{})
	secondEntered := make(chan struct{})
	var batchNum atomic.Int32
	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		n := batchNum.Add(1)
		if n == 2 {
			close(secondEntered)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "译文:" + it.Text}
		}
		if n == 1 {
			defer close(firstDone)
		}
		return out, nil
	}

	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatalf("PodcastStartTranslation: %v", err)
	}
	<-firstDone
	<-secondEntered

	svc.PodcastCancelTranslation(ep.ID)
	st := svc.PodcastGetTranslationState()
	if st.Status != "cancelled" || st.TranslatedCount != 4 {
		t.Fatalf("expected cancelled with TranslatedCount=4, got %+v", st)
	}

	snap, err := svc.PodcastLoadTranslationSnapshot(ep.ID, translate.DirectionEnZh)
	if err != nil {
		t.Fatalf("PodcastLoadTranslationSnapshot: %v", err)
	}
	if len(snap.Entries) != st.TranslatedCount {
		t.Fatalf("normal cancel lost persisted cache: status TranslatedCount=%d but snapshot has %d entries", st.TranslatedCount, len(snap.Entries))
	}
}

func TestTranslationIncrementalAppendAndOutOfOrderMerge(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	ctrl := svc.ensureTranslation()

	ctrl.mu.Lock()
	ctrl.active = true
	ctrl.episodeID = "ep-inc"
	ctrl.packID = translate.PackEnZh
	ctrl.entries = map[string]string{}
	ctrl.attempts = map[string]int{}
	ctrl.failedKeys = map[string]bool{}
	ctrl.lastAnchor = 0
	ctrl.forwardCursor = 0
	ctrl.backfillCursor = 0
	ctrl.mu.Unlock()

	// 1. Sequential tail appends.
	var expected []model.PodcastTranscriptCue
	for i := 0; i < 20; i++ {
		c := model.PodcastTranscriptCue{
			StartMs: int64((i + 1) * 2000),
			EndMs:   int64((i+1)*2000 + 1000),
			Text:    fmt.Sprintf("Line %d", i+1),
		}
		expected = append(expected, c)
		svc.notifyTranslationCues("ep-inc", model.PodcastEpisodeMedia{}, false, []model.PodcastTranscriptCue{c})
	}

	// Simulate forwardCursor advancing after translating the first 10 cues.
	ctrl.mu.Lock()
	ctrl.forwardCursor = 10
	ctrl.backfillCursor = 5
	ctrl.lastAnchor = 2
	ctrl.mu.Unlock()

	// 2. Append another tail cue: cursors must NOT be reset!
	tail := model.PodcastTranscriptCue{StartMs: 50000, EndMs: 51000, Text: "Tail cue"}
	expected = append(expected, tail)
	svc.notifyTranslationCues("ep-inc", model.PodcastEpisodeMedia{}, false, []model.PodcastTranscriptCue{tail})

	ctrl.mu.Lock()
	if ctrl.forwardCursor != 10 || ctrl.backfillCursor != 5 || ctrl.lastAnchor != 2 {
		ctrl.mu.Unlock()
		t.Fatalf("tail append unexpectedly reset cursors: fwd=%d back=%d anchor=%d", ctrl.forwardCursor, ctrl.backfillCursor, ctrl.lastAnchor)
	}
	ctrl.mu.Unlock()

	// 3. Backfill an earlier cue (0..1000ms) + a duplicate of Line 1:
	// duplicate must be ignored, earlier cue must be inserted at index 0 and rewind cursors.
	early := model.PodcastTranscriptCue{StartMs: 0, EndMs: 1000, Text: "Early backfill"}
	dup := expected[0]
	svc.notifyTranslationCues("ep-inc", model.PodcastEpisodeMedia{}, false, []model.PodcastTranscriptCue{dup, early})

	expected = append([]model.PodcastTranscriptCue{early}, expected...)
	_, wantDigest, wantTotal := prepareCues(expected)

	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if len(ctrl.cues) != len(expected) {
		t.Fatalf("merged cue len = %d, want %d", len(ctrl.cues), len(expected))
	}
	for i := range expected {
		if ctrl.cues[i].cue.StartMs != expected[i].StartMs || ctrl.cues[i].cue.EndMs != expected[i].EndMs || ctrl.cues[i].cue.Text != expected[i].Text {
			t.Fatalf("cue[%d] = %+v, want %+v", i, ctrl.cues[i].cue, expected[i])
		}
		if ctrl.cues[i].key != translate.CueKey(expected[i]) {
			t.Fatalf("cue[%d] key mismatch", i)
		}
	}
	if ctrl.cuesDigest != wantDigest {
		t.Fatalf("incremental digest %+v != full prepareCues digest %+v", ctrl.cuesDigest, wantDigest)
	}
	if ctrl.translatableTotal != wantTotal {
		t.Fatalf("translatableTotal = %d, want %d", ctrl.translatableTotal, wantTotal)
	}
	if ctrl.forwardCursor != 0 || ctrl.backfillCursor != 0 || ctrl.lastAnchor != -1 {
		t.Fatalf("out-of-order insert at 0 must rewind cursors, got fwd=%d back=%d anchor=%d", ctrl.forwardCursor, ctrl.backfillCursor, ctrl.lastAnchor)
	}
}

func TestTranslationScheduleDoesNotClobberExplicitStart(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	cues := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 1000, Text: "Hello world."},
		{StartMs: 1000, EndMs: 2000, Text: "Second English sentence."},
	}
	ep := seedPodcastEpisodeForTranslation(t, svc, "no-clobber", "https://example.test/nc.mp3", cues)
	mode := translate.ModeBilingual
	dirAuto := translate.DirectionAuto
	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleTranslationMode:      &mode,
		SubtitleTranslationDirection: &dirAuto,
	}); err != nil {
		t.Fatal(err)
	}

	svc.mu.Lock()
	svc.currentEpisodeID = ep.ID
	svc.mu.Unlock()

	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "TR:" + it.Text}
		}
		return out, nil
	}

	userReq := svc.reserveTranslationStart(ep.ID)
	// Concurrent incremental ASR cue batch while explicit start is in lookup.
	svc.notifyTranslationCues(ep.ID, ep.Media(), false, []model.PodcastTranscriptCue{
		{StartMs: 2000, EndMs: 3000, Text: "Third English sentence."},
	})

	if _, err := svc.startTranslation(userReq, 50_000, translate.DirectionZhEn); err != nil {
		t.Fatalf("startTranslation: %v", err)
	}
	final := waitTranslationStatus(t, svc, "done", 2*time.Second)
	if final.PackID != translate.DirectionZhEn {
		t.Fatalf("explicit direction %q was clobbered by scheduleTranslation: %+v", translate.DirectionZhEn, final)
	}
}

func TestTranslationReimportRestartsNonCurrentEpisode(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	cues1 := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 1000, Text: "Line 1."},
		{StartMs: 1000, EndMs: 2000, Text: "Line 2."},
		{StartMs: 2000, EndMs: 3000, Text: "Line 3."},
		{StartMs: 3000, EndMs: 4000, Text: "Line 4."},
		{StartMs: 4000, EndMs: 5000, Text: "Line 5."},
	}
	ep := seedPodcastEpisodeForTranslation(t, svc, "reimport-stopped", "https://example.test/rs.mp3", cues1)
	mode := translate.ModeBilingual
	dirEnZh := translate.DirectionEnZh
	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleTranslationMode:      &mode,
		SubtitleTranslationDirection: &dirEnZh,
	}); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{}, 2)
	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		if len(items) > 0 && strings.HasPrefix(items[0].Text, "Line ") {
			// Hold the original transcript's active job open until importTranscriptFile cancels it.
			select {
			case entered <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "ZH:" + it.Text}
		}
		return out, nil
	}

	// Start translation while episode is NOT currently playing.
	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial translation batch")
	}

	cues2 := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 1000, Text: "Updated line A."},
		{StartMs: 1000, EndMs: 2000, Text: "Updated line B."},
	}
	vtt := filepath.Join(t.TempDir(), "updated.vtt")
	if err := os.WriteFile(vtt, []byte(podcast.FormatWebVTT(cues2)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(ep.ID, vtt); err != nil {
		t.Fatal(err)
	}

	final := waitTranslationStatus(t, svc, "done", 2*time.Second)
	if final.TotalCount != 2 || final.TranslatedCount != 2 {
		t.Fatalf("expected restarted translation for 2 updated cues, got %+v", final)
	}
}

func TestTranslationFailedStartDoesNotAbortInFlightValidStart(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	cues := []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "Keep me alive."}}
	epA := seedPodcastEpisodeForTranslation(t, svc, "valid-a", "https://example.test/va.mp3", cues)

	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "ZH:" + it.Text}
		}
		return out, nil
	}

	reqA := svc.reserveTranslationStart(epA.ID)
	if _, err := svc.PodcastStartTranslation("nonexistent-episode", 0, translate.DirectionEnZh); err == nil {
		t.Fatal("expected nonexistent episode start to fail")
	}
	if _, err := svc.startTranslation(reqA, 0, translate.DirectionEnZh); err != nil {
		t.Fatalf("startTranslation(A): %v", err)
	}
	final := waitTranslationStatus(t, svc, "done", 2*time.Second)
	if final.EpisodeID != epA.ID || final.TranslatedCount != 1 {
		t.Fatalf("valid start was aborted by failed concurrent start: %+v", final)
	}
}

func TestTranslationRadioSwitchAndStopCancelBehavior(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	cues := []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "Radio switch check."}}
	ep := seedPodcastEpisodeForTranslation(t, svc, "radio-switch", "https://example.test/rad.mp3", cues)

	entered := make(chan struct{}, 2)
	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}

	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial translation batch")
	}

	// Failed PlayStation (unknown UUID) must NOT cancel active podcast translation.
	if _, err := svc.PlayStation("00000000-0000-4000-8000-000000000000"); err == nil {
		t.Fatal("expected missing station to fail")
	}
	if !svc.ensureTranslation().hasActiveWork() {
		t.Fatal("failed PlayStation unexpectedly cancelled active podcast translation")
	}

	// Successful PlayURL cancels active podcast translation after session activation.
	if _, err := svc.PlayURL("https://stream.example.test/live.mp3"); err != nil {
		t.Fatalf("PlayURL: %v", err)
	}
	if svc.ensureTranslation().hasActiveWork() {
		t.Fatal("PlayURL did not cancel active podcast translation")
	}

	// StopPlayback cancels active podcast translation too.
	if _, err := svc.PodcastStartTranslation(ep.ID, 0, translate.DirectionEnZh); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for restarted translation batch")
	}
	StopPlayback(svc)
	if svc.ensureTranslation().hasActiveWork() {
		t.Fatal("StopPlayback did not cancel active podcast translation")
	}
}

func TestTranslationReimportDoesNotHijackSwitchedEpisodeOrModelResume(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	mode := translate.ModeBilingual
	if _, err := svc.UpdateSettings(SettingsPatch{SubtitleTranslationMode: &mode}); err != nil {
		t.Fatal(err)
	}
	cues := []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 900, Text: "Hello."}}
	epA := seedPodcastEpisodeForTranslation(t, svc, "switch-a", "https://example.test/sa.mp3", cues)
	epB := seedPodcastEpisodeForTranslation(t, svc, "switch-b", "https://example.test/sb.mp3", cues)

	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, _ []translate.BatchItem) ([]translate.BatchItem, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	if _, err := svc.PodcastPlayEpisode(epA.ID, false); err != nil {
		t.Fatal(err)
	}
	switched := false
	svc.translationStateHook = func(st PodcastTranslationState) {
		if st.Status == "cancelled" && st.EpisodeID == epA.ID && !switched {
			switched = true
			if _, err := svc.PodcastPlayEpisode(epB.ID, false); err != nil {
				t.Errorf("PodcastPlayEpisode(B): %v", err)
			}
			if _, err := svc.PodcastStartTranslation(epB.ID, 0, translate.PackEnZh); err != nil {
				t.Errorf("PodcastStartTranslation(B): %v", err)
			}
		}
	}
	if _, err := svc.PodcastStartTranslation(epA.ID, 0, translate.PackEnZh); err != nil {
		t.Fatal(err)
	}

	vtt := filepath.Join(t.TempDir(), "updated-a.vtt")
	if err := os.WriteFile(vtt, []byte(podcast.FormatWebVTT([]model.PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "Updated A."}})), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(epA.ID, vtt); err != nil {
		t.Fatal(err)
	}
	if !switched {
		t.Fatal("expected cancel hook to trigger playback switch to B")
	}
	time.Sleep(150 * time.Millisecond)
	if st := svc.PodcastGetTranslationState(); st.EpisodeID != epB.ID {
		t.Fatalf("A's stale re-import restart hijacked B: %+v", st)
	}

	// Model install auto-resume must not hijack active episode B or active radio playback.
	svc.autoResumeTranslationAfterModelInstall(translate.PackEnZh)
	time.Sleep(60 * time.Millisecond)
	if st := svc.PodcastGetTranslationState(); st.EpisodeID != epB.ID {
		t.Fatalf("model install resume hijacked active B: %+v", st)
	}

	// After switching to radio with a historical model_missing state for epA,
	// autoResumeTranslationAfterModelInstall must NOT resume epA.
	svc.PodcastCancelTranslation("")
	ctrl := svc.ensureTranslation()
	ctrl.mu.Lock()
	ctrl.state = PodcastTranslationState{EpisodeID: epA.ID, PackID: translate.PackEnZh, Status: "model_missing"}
	ctrl.mu.Unlock()
	if _, err := svc.PlayURL("https://stream.example.test/radio.mp3"); err != nil {
		t.Fatal(err)
	}
	svc.autoResumeTranslationAfterModelInstall(translate.PackEnZh)
	time.Sleep(60 * time.Millisecond)
	if svc.ensureTranslation().hasActiveWork() {
		t.Fatalf("model install resume hijacked active radio playback: %+v", svc.PodcastGetTranslationState())
	}
}

func TestTranslationSupersededStartDoesNotBlockReimportRestart(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	mode := translate.ModeBilingual
	if _, err := svc.UpdateSettings(SettingsPatch{SubtitleTranslationMode: &mode}); err != nil {
		t.Fatal(err)
	}
	cues := []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 900, Text: "Initial."}}
	epA := seedPodcastEpisodeForTranslation(t, svc, "sup-a", "https://example.test/supa.mp3", cues)
	epB := seedPodcastEpisodeForTranslation(t, svc, "sup-b", "https://example.test/supb.mp3", cues)

	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, _ []translate.BatchItem) ([]translate.BatchItem, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	if _, err := svc.PodcastPlayEpisode(epA.ID, false); err != nil {
		t.Fatal(err)
	}
	staleB := svc.reserveTranslationStart(epB.ID)
	if _, err := svc.PodcastStartTranslation(epA.ID, 0, translate.PackEnZh); err != nil {
		t.Fatal(err)
	}

	vtt := filepath.Join(t.TempDir(), "sup-a.vtt")
	if err := os.WriteFile(vtt, []byte(podcast.FormatWebVTT([]model.PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "Updated."}})), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(epA.ID, vtt); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.startTranslation(staleB, 0, translate.PackEnZh); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := svc.PodcastGetTranslationState()
		if st.EpisodeID == epA.ID && st.Status != "cancelled" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("superseded start B blocked A's re-import restart: %+v", svc.PodcastGetTranslationState())
}

func TestTranslationBusyPackStartDoesNotSuppressValidStart(t *testing.T) {
	svc, _ := newTranslationTestService(t)
	cues := []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 900, Text: "Valid."}}
	epA := seedPodcastEpisodeForTranslation(t, svc, "busy-a", "https://example.test/ba.mp3", cues)
	epB := seedPodcastEpisodeForTranslation(t, svc, "busy-b", "https://example.test/bb.mp3", cues)

	svc.translateBatchFn = func(ctx context.Context, _ translate.Config, _ string, _ []translate.BatchItem) ([]translate.BatchItem, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}

	reqA := svc.reserveTranslationStart(epA.ID)
	ctrl := svc.ensureTranslation()
	ctrl.mu.Lock()
	ctrl.removingPack = translate.PackZhEn
	ctrl.mu.Unlock()

	if _, err := svc.PodcastStartTranslation(epB.ID, 0, translate.PackZhEn); err != translate.ErrBusy {
		t.Fatalf("expected ErrBusy for removingPack, got %v", err)
	}
	st, err := svc.startTranslation(reqA, 0, translate.PackEnZh)
	if err != nil || st.EpisodeID != epA.ID {
		t.Fatalf("busy start B suppressed valid start A: st=%+v err=%v", st, err)
	}
}

func TestTranslationPendingDirectionPreservesIntentAndBuffersNewCues(t *testing.T) {
	svc, dir := newTranslationTestService(t)
	mode := translate.ModeBilingual
	dirEnZh := translate.PackEnZh
	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleTranslationMode:      &mode,
		SubtitleTranslationDirection: &dirEnZh,
	}); err != nil {
		t.Fatal(err)
	}
	ep := seedPodcastEpisodeForTranslation(t, svc, "pend-dir", "https://example.test/pd.mp3", []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 900, Text: "Hello."},
	})
	if _, err := svc.PodcastPlayEpisode(ep.ID, false); err != nil {
		t.Fatal(err)
	}
	// Only zh-en is installed; settings default en-zh is missing.
	seedSparseTranslationModel(t, dir, translate.PackZhEn)

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	svc.translateDoctorFn = func(ctx context.Context, _ translate.Config) translate.DoctorReport {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
		case <-release:
		}
		return translate.DoctorReport{WorkerOK: false, WorkerDetail: translate.ErrWorkerMissing.Error()}
	}

	resCh := make(chan PodcastTranslationState, 1)
	go func() {
		st, _ := svc.PodcastStartTranslation(ep.ID, 50_000, translate.PackZhEn)
		resCh <- st
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Doctor probe")
	}

	// New cue arrives during pending Doctor probe: must NOT clobber explicit zh-en
	// with settings default en-zh, AND must be merged (TotalCount == 2) when probe finishes.
	svc.notifyTranslationCues(ep.ID, ep.Media(), false, []model.PodcastTranscriptCue{
		{StartMs: 1000, EndMs: 1900, Text: "World."},
	})

	select {
	case st := <-resCh:
		t.Fatalf("auto-start cancelled explicit zh-en probe while pending: %+v", st)
	case <-time.After(150 * time.Millisecond):
	}

	close(release)
	select {
	case st := <-resCh:
		if st.PackID != translate.PackZhEn || st.Status != "worker_missing" || st.TotalCount != 2 {
			t.Fatalf("expected zh-en worker_missing with 2 merged cues, got %+v", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pending start to finish")
	}
}

func TestTranslationPendingRestoresMatchingCachedEntriesWithoutLeakingUnrelatedKeys(t *testing.T) {
	svc, dir := newTranslationTestService(t)
	mode := translate.ModeBilingual
	dirEnZh := translate.PackEnZh
	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleTranslationMode:      &mode,
		SubtitleTranslationDirection: &dirEnZh,
	}); err != nil {
		t.Fatal(err)
	}
	cues := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 900, Text: "Hello."},
		{StartMs: 1000, EndMs: 1900, Text: "World."},
	}
	ep := seedPodcastEpisodeForTranslation(t, svc, "pend-cache", "https://example.test/pc.mp3", cues[:1])
	if _, err := svc.PodcastPlayEpisode(ep.ID, false); err != nil {
		t.Fatal(err)
	}
	seedSparseTranslationModel(t, dir, translate.PackZhEn)

	k0 := translate.CueKey(cues[0])
	k1 := translate.CueKey(cues[1])
	if err := svc.saveTranslationCache(ep.ID, translate.PackZhEn, svc.sanitizedMediaForCache(ep.Media()), map[string]string{
		k0:              "one",
		k1:              "two",
		"unrelated-key": "should-not-leak",
	}); err != nil {
		t.Fatal(err)
	}

	sub := svc.ensureSubtitles()
	sub.mu.Lock()
	sub.active = true
	sub.episodeID = ep.ID
	sub.inFlightCues = append([]model.PodcastTranscriptCue(nil), cues[:1]...)
	sub.mu.Unlock()
	defer func() {
		sub.mu.Lock()
		sub.active = false
		sub.mu.Unlock()
		svc.PodcastCancelTranslation(ep.ID)
	}()

	var resetMu sync.Mutex
	var resetEntries map[string]string
	svc.translationUpdateHook = func(ev PodcastTranslationUpdateEvent) {
		if ev.Reset {
			resetMu.Lock()
			resetEntries = cloneStringMap(ev.Entries)
			resetMu.Unlock()
		}
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	svc.translateDoctorFn = func(ctx context.Context, _ translate.Config) translate.DoctorReport {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-ctx.Done():
		case <-release:
		}
		return translate.DoctorReport{WorkerOK: true}
	}

	go func() {
		_, _ = svc.PodcastStartTranslation(ep.ID, 50_000, translate.PackZhEn)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Doctor probe")
	}

	// Second cue arrives while Doctor probe is pending; its cached translation
	// must be restored without invoking the worker or leaking unrelated keys.
	sub.mu.Lock()
	sub.inFlightCues = append([]model.PodcastTranscriptCue(nil), cues...)
	sub.mu.Unlock()
	svc.notifyTranslationCues(ep.ID, ep.Media(), false, cues[1:])
	releaseOnce.Do(func() { close(release) })

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := svc.PodcastGetTranslationState()
		if st.PackID == translate.PackZhEn && st.TotalCount == 2 && st.TranslatedCount == 2 {
			resetMu.Lock()
			gotReset := cloneStringMap(resetEntries)
			resetMu.Unlock()
			if gotReset[k0] != "one" || gotReset[k1] != "two" {
				t.Fatalf("reset event missing restored cached cues: %+v", gotReset)
			}
			if _, leaked := gotReset["unrelated-key"]; leaked {
				t.Fatalf("unrelated cached key leaked to frontend: %+v", gotReset)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected both cached cues restored with explicit zh-en, got %+v", svc.PodcastGetTranslationState())
}

func TestNextTranslationBatchLockedScenariosAndLinearScaling(t *testing.T) {
	makeCues := func(start, count int) []model.PodcastTranscriptCue {
		cues := make([]model.PodcastTranscriptCue, count)
		for i := range count {
			idx := start + i
			cues[i] = model.PodcastTranscriptCue{
				StartMs: int64(idx * 1000),
				EndMs:   int64(idx*1000 + 800),
				Text:    fmt.Sprintf("Cue sentence number %d.", idx),
			}
		}
		return cues
	}
	newCtrl := func(cues []model.PodcastTranscriptCue) *translationController {
		prepared, digest, total := prepareCues(cues)
		return &translationController{
			cues:              prepared,
			cuesDigest:        digest,
			entries:           make(map[string]string, len(cues)),
			attempts:          make(map[string]int),
			failedKeys:        make(map[string]bool),
			translatableTotal: total,
			lastAnchor:        -1,
		}
	}
	applyBatch := func(ctrl *translationController, batch []translate.BatchItem) {
		for _, it := range batch {
			if ctrl.entries[it.Key] == "" {
				ctrl.entries[it.Key] = "zh:" + it.Key
				ctrl.translatedCount++
			}
		}
	}
	drainAll := func(t *testing.T, ctrl *translationController, posFn func(step int) int64) int {
		t.Helper()
		steps := 0
		for {
			pos := int64(0)
			if posFn != nil {
				pos = posFn(steps)
			}
			batch := nextTranslationBatchLocked(ctrl, pos, translationBatchSize, translationBgBatchSize)
			if len(batch) == 0 {
				return steps
			}
			applyBatch(ctrl, batch)
			steps++
			if steps > len(ctrl.cues)+100 {
				t.Fatalf("drainAll exceeded step bound: steps=%d translated=%d/%d", steps, ctrl.translatedCount, ctrl.translatableTotal)
			}
		}
	}

	t.Run("append", func(t *testing.T) {
		ctrl := newCtrl(makeCues(0, 80))
		drainAll(t, ctrl, nil)
		if ctrl.translatedCount != 80 {
			t.Fatalf("initial translated = %d, want 80", ctrl.translatedCount)
		}
		beforeInspect := ctrl.batchInspectCount
		appendOrMergePreparedCuesWithCacheLocked(ctrl, makeCues(80, 40), nil)
		drainAll(t, ctrl, nil)
		if ctrl.translatedCount != 120 {
			t.Fatalf("post-append translated = %d, want 120", ctrl.translatedCount)
		}
		// Appended cues must be picked up without rescanning all 80 prior cues on every batch.
		if delta := ctrl.batchInspectCount - beforeInspect; delta > 300 {
			t.Fatalf("append inspection overhead too high: delta=%d", delta)
		}
	})

	t.Run("out_of_order_insert", func(t *testing.T) {
		ctrl := newCtrl(makeCues(10, 80))
		drainAll(t, ctrl, nil)
		if ctrl.translatedCount != 80 {
			t.Fatalf("initial translated = %d, want 80", ctrl.translatedCount)
		}
		// Insert cues earlier than existing start (forces merge + cursor reset).
		inserted := []model.PodcastTranscriptCue{
			{StartMs: 500, EndMs: 900, Text: "Inserted early intro cue."},
			{StartMs: 25_500, EndMs: 25_900, Text: "Inserted mid-episode cue."},
		}
		appendOrMergePreparedCuesWithCacheLocked(ctrl, inserted, nil)
		drainAll(t, ctrl, nil)
		if ctrl.translatedCount != 82 {
			t.Fatalf("post-merge translated = %d, want 82", ctrl.translatedCount)
		}
		for _, c := range inserted {
			if ctrl.entries[translate.CueKey(c)] == "" {
				t.Fatalf("inserted cue %q was missed", c.Text)
			}
		}
	})

	t.Run("seek_forward", func(t *testing.T) {
		ctrl := newCtrl(makeCues(0, 300))
		// Translate a couple batches at start, then seek forward to cue 180.
		for range 3 {
			applyBatch(ctrl, nextTranslationBatchLocked(ctrl, 0, translationBatchSize, translationBgBatchSize))
		}
		seekBatch := nextTranslationBatchLocked(ctrl, 180_000, translationBatchSize, translationBgBatchSize)
		if len(seekBatch) == 0 || seekBatch[0].Key != ctrl.cues[180].key {
			t.Fatalf("seek forward did not prioritize anchor cue 180 first: got %+v", seekBatch)
		}
		applyBatch(ctrl, seekBatch)
		drainAll(t, ctrl, func(int) int64 { return 180_000 })
		if ctrl.translatedCount != 300 {
			t.Fatalf("seek_forward translated = %d, want 300 (gap missed)", ctrl.translatedCount)
		}
	})

	t.Run("seek_backward", func(t *testing.T) {
		ctrl := newCtrl(makeCues(0, 300))
		// Start at cue 200 and translate forward past 250, then seek backward to cue 60.
		for range 4 {
			applyBatch(ctrl, nextTranslationBatchLocked(ctrl, 200_000, translationBatchSize, translationBgBatchSize))
		}
		seekBatch := nextTranslationBatchLocked(ctrl, 60_000, translationBatchSize, translationBgBatchSize)
		if len(seekBatch) == 0 || seekBatch[0].Key != ctrl.cues[60].key {
			t.Fatalf("seek backward did not prioritize anchor cue 60 first: got %+v", seekBatch)
		}
		applyBatch(ctrl, seekBatch)
		drainAll(t, ctrl, func(int) int64 { return 60_000 })
		if ctrl.translatedCount != 300 {
			t.Fatalf("seek_backward translated = %d, want 300 (gap missed)", ctrl.translatedCount)
		}
	})

	t.Run("failed_key_retry", func(t *testing.T) {
		ctrl := newCtrl(makeCues(0, 60))
		retryKey := ctrl.cues[30].key
		permFailKey := ctrl.cues[35].key
		var retryAttempts, permAttempts int
		for step := 0; step < 200; step++ {
			batch := nextTranslationBatchLocked(ctrl, 0, translationBatchSize, translationBgBatchSize)
			if len(batch) == 0 {
				break
			}
			for _, it := range batch {
				switch it.Key {
				case retryKey:
					retryAttempts++
					if retryAttempts == 1 {
						ctrl.attempts[it.Key]++
						continue // Fails attempt 1, must be retried.
					}
				case permFailKey:
					permAttempts++
					ctrl.attempts[it.Key]++
					if ctrl.attempts[it.Key] >= maxCueTranslationAttempts {
						ctrl.failedKeys[it.Key] = true
					}
					continue // Fails permanently after maxCueTranslationAttempts.
				}
				ctrl.entries[it.Key] = "zh:" + it.Key
				ctrl.translatedCount++
			}
		}
		if retryAttempts != 2 || ctrl.entries[retryKey] == "" {
			t.Fatalf("retryKey attempts=%d translated=%q, want 2 and non-empty", retryAttempts, ctrl.entries[retryKey])
		}
		if permAttempts != maxCueTranslationAttempts || !ctrl.failedKeys[permFailKey] {
			t.Fatalf("permFailKey attempts=%d failed=%v, want %d and true", permAttempts, ctrl.failedKeys[permFailKey], maxCueTranslationAttempts)
		}
		if ctrl.translatedCount != 59 {
			t.Fatalf("translatedCount = %d, want 59 (all except permanently failed key)", ctrl.translatedCount)
		}
	})

	t.Run("linear_inspection_10000_cues", func(t *testing.T) {
		const N = 10_000
		// Static anchor at 0.
		ctrl := newCtrl(makeCues(0, N))
		drainAll(t, ctrl, nil)
		if ctrl.translatedCount != N {
			t.Fatalf("static 10k translated = %d, want %d", ctrl.translatedCount, N)
		}
		if ctrl.batchInspectCount > 5*N {
			t.Fatalf("static 10k batchInspectCount = %d, exceeds linear budget %d (O(N^2) regression)", ctrl.batchInspectCount, 5*N)
		}

		// Advancing playback anchor (simulating normal forward playback through 10k cues).
		ctrlAdv := newCtrl(makeCues(0, N))
		drainAll(t, ctrlAdv, func(step int) int64 { return int64(min(step*10, N-1)) * 1000 })
		if ctrlAdv.translatedCount != N {
			t.Fatalf("advancing 10k translated = %d, want %d", ctrlAdv.translatedCount, N)
		}
		if ctrlAdv.batchInspectCount > 6*N {
			t.Fatalf("advancing 10k batchInspectCount = %d, exceeds linear budget %d (O(N^2) regression)", ctrlAdv.batchInspectCount, 6*N)
		}
	})
}
