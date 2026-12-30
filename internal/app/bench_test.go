package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/store"
	"radio-desktop/internal/translate"
)

func BenchmarkGetSettings(b *testing.B) {
	st, err := store.Open(filepath.Join(b.TempDir(), "radio.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if svc.GetSettings().PodcastSpeed <= 0 {
				b.Fatal("invalid speed")
			}
		}
	})
}

func BenchmarkTranscriptSearch(b *testing.B) {
	dir := b.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)
	svc.dataDir = dir

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.com/bench-feed.xml", Title: "Bench Show"},
		Episodes: []model.PodcastEpisode{{
			GUID: "bench-ep-1", Title: "Episode 1", URL: "https://example.com/ep1.mp3",
			DurationMs: 3_600_000, Published: "2026-01-01T00:00:00Z",
		}},
	}, "")
	if err != nil {
		b.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{FeedID: feed.ID, Limit: 1})
	if err != nil || len(page.Items) != 1 {
		b.Fatalf("load ep: %v (%d)", err, len(page.Items))
	}
	ep := page.Items[0].PodcastEpisode

	var vtt strings.Builder
	vtt.WriteString("WEBVTT\n\n")
	for i := 0; i < 1000; i++ {
		s0, s1 := i*3, i*3+2
		txt := fmt.Sprintf("Segment %d discussing distributed systems and local audio playback performance.", i)
		if i%250 == 0 {
			txt = fmt.Sprintf("Special milestone %d with keyword quantum-benchmark and link https://secret.example/token=abc", i)
		}
		fmt.Fprintf(&vtt, "%02d:%02d:%02d.000 --> %02d:%02d:%02d.800\n%s\n\n", s0/3600, (s0%3600)/60, s0%60, s1/3600, (s1%3600)/60, s1%60, txt)
	}
	vttPath := filepath.Join(dir, "bench.vtt")
	if err := os.WriteFile(vttPath, []byte(vtt.String()), 0o600); err != nil {
		b.Fatal(err)
	}
	if _, err := podcast.ImportTranscript(dir, ep, vttPath); err != nil {
		b.Fatal(err)
	}

	ctx := context.Background()
	params := control.TranscriptSearchParams{SearchParams: control.SearchParams{Query: "quantum-benchmark", Limit: 20}, MaxEpisodes: 25}

	b.ResetTimer()
	for b.Loop() {
		res, err := svc.searchTranscripts(ctx, params)
		if err != nil || res.Total != 4 {
			b.Fatalf("searchTranscripts: total=%d err=%v", res.Total, err)
		}
	}
}

func BenchmarkNextTranslationBatch(b *testing.B) {
	cues := make([]model.PodcastTranscriptCue, 1000)
	for i := range cues {
		cues[i] = model.PodcastTranscriptCue{StartMs: int64(i * 3000), EndMs: int64(i*3000 + 2500), Text: fmt.Sprintf("Hello sentence number %d", i)}
	}
	prepared, digest, total := prepareCues(cues)

	b.ResetTimer()
	for b.Loop() {
		ctrl := &translationController{
			cues: prepared, cuesDigest: digest, translatableTotal: total,
			entries: make(map[string]string, 1000), failedKeys: map[string]bool{}, lastAnchor: -1,
		}
		// Simulate steady playback across 100 cues where prefix is already translated.
		for i := 0; i < 600; i++ {
			ctrl.entries[prepared[i].key] = "已翻译"
		}
		ctrl.backfillCursor = 600
		for step := 600; step < 700; step++ {
			batch := nextTranslationBatchLocked(ctrl, int64(step*3000), translationBatchSize, translationBgBatchSize)
			if len(batch) == 0 {
				b.Fatal("expected batch")
			}
		}
	}
}

func BenchmarkNowPlayingAnnounceCached(b *testing.B) {
	np := newNowPlaying()
	np.setEpisode("Ep", "Show", "Author", "https://example.com/art.png", 3_600_000, 0, 1.0, mygo.PlaybackPlaying)
	np.rememberArt("https://example.com/art.png", []byte("\x89PNG\r\n\x1a\n"))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		np.updateTimeline(mygo.PlaybackPlaying, int64(i*1000), 3_600_000, 1.0)
		np.announce()
	}
}

func TestLiveSubtitleAppendCueHysteresisAndBatchTranslate(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, nil)
	defer Close(svc)

	mode := translate.ModeBilingual
	dir := translate.DirectionEnZh
	if _, err := svc.UpdateSettings(SettingsPatch{SubtitleTranslationMode: &mode, SubtitleTranslationDirection: &dir}); err != nil {
		t.Fatal(err)
	}

	ctrl := svc.ensureLiveSubtitles()
	ctrl.mu.Lock()
	ctrl.active, ctrl.runID, ctrl.timelineGen = true, 1, 1
	ctrl.mu.Unlock()

	var resets, appends int
	ctrl.mu.Lock()
	ctrl.cuesHook = func(ev LiveSubtitleCuesEvent) {
		if ev.Reset {
			resets++
		} else {
			appends++
		}
	}
	ctrl.mu.Unlock()

	// Append liveMaxCues + liveCueTrimHysteresisCount cues: zero full resets should occur yet.
	for i := 0; i < liveMaxCues+liveCueTrimHysteresisCount; i++ {
		ctrl.appendCue(1, 1, model.PodcastTranscriptCue{
			StartMs: int64(i * 100), EndMs: int64(i*100 + 80), Text: fmt.Sprintf("cue %d", i),
		}, nil)
	}
	if resets != 0 || appends != liveMaxCues+liveCueTrimHysteresisCount {
		t.Fatalf("expected 0 resets before hysteresis threshold, got resets=%d appends=%d", resets, appends)
	}
	// One more cue triggers exactly one hysteresis trim down to liveMaxCues.
	ctrl.appendCue(1, 1, model.PodcastTranscriptCue{StartMs: 100000, EndMs: 100080, Text: "trigger"}, nil)
	if resets != 1 {
		t.Fatalf("expected 1 reset at hysteresis threshold, got %d", resets)
	}
	ctrl.mu.Lock()
	gotLen := len(ctrl.cues)
	ctrl.mu.Unlock()
	if gotLen != liveMaxCues {
		t.Fatalf("expected trimmed cue len %d, got %d", liveMaxCues, gotLen)
	}

	// Verify runTranslationLoop drains multiple queued cues into a single TranslateBatch call.
	var mu sync.Mutex
	var batchSizes []int
	done := make(chan struct{})
	svc.translateBatchFn = func(_ context.Context, _ translate.Config, _ string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		mu.Lock()
		batchSizes = append(batchSizes, len(items))
		mu.Unlock()
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "译:" + it.Text}
		}
		select {
		case <-done:
		default:
			close(done)
		}
		return out, nil
	}

	trCh := make(chan liveTranslateJob, 16)
	for i := 0; i < 5; i++ {
		trCh <- liveTranslateJob{gen: 1, cue: model.PodcastTranscriptCue{StartMs: int64(i * 1000), EndMs: int64(i*1000 + 500), Text: fmt.Sprintf("hello %d", i)}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		ctrl.runTranslationLoop(ctx, 1, 1, trCh)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for batched live translation")
	}
	cancel()
	<-loopDone

	mu.Lock()
	defer mu.Unlock()
	if len(batchSizes) != 1 || batchSizes[0] != 5 {
		t.Fatalf("expected 1 coalesced TranslateBatch of 5 cues, got %v", batchSizes)
	}
}
