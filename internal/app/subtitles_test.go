package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
)

func strPtr(v string) *string { return &v }
func intPtr(v int) *int       { return &v }
func boolPtr(v bool) *bool    { return &v }

func setupPodcastTestService(t *testing.T, episodes []model.PodcastEpisode) (*Service, string, []model.PodcastEpisodeDetail) {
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

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: "https://example.test/feed.xml", Title: "Show"},
		Episodes: episodes,
	}, "https://example.test/feed.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{
		View:   "all",
		FeedID: feed.ID,
		Limit:  50,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc, dir, page.Items
}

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

	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleLanguage: strPtr("zh"),
	}); err == nil {
		t.Fatal("expected error when setting non-auto language on qwen3")
	}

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

func TestSubtitlePreflightReservationMutualExclusionAndRollback(t *testing.T) {
	svc, dir, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep-1", Title: "Ep 1", URL: "https://example.test/ep1.mp3"},
	})
	ep := eps[0]

	// Seed an existing complete imported transcript.
	vttFile := filepath.Join(dir, "existing.vtt")
	if err := os.WriteFile(vttFile, []byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nImported cue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(ep.ID, vttFile); err != nil {
		t.Fatalf("seed import: %v", err)
	}

	inPreflight := make(chan struct{})
	releasePreflight := make(chan struct{})
	svc.subtitleCheckFn = func(ctx context.Context, _ speech.Config) error {
		close(inPreflight)
		select {
		case <-releasePreflight:
			return speech.ErrRuntime
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	startErrCh := make(chan error, 1)
	go func() {
		_, err := svc.PodcastStartTranscription(ep.ID, 0)
		startErrCh <- err
	}()

	<-inPreflight

	// During CheckAvailable preflight, downloads, removals, imports, and duplicate
	// transcriptions on the same episode must all be rejected cleanly.
	if _, err := svc.PodcastDownloadEnqueue(ep.ID); !errors.Is(err, podcast.ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy for download enqueue during preflight, got %v", err)
	}
	if err := svc.PodcastDownloadRemove(ep.ID); !errors.Is(err, podcast.ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy for download remove during preflight, got %v", err)
	}
	if _, err := svc.importTranscriptFile(ep.ID, vttFile); !errors.Is(err, podcast.ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy for import during preflight, got %v", err)
	}
	if _, err := svc.PodcastStartTranscription(ep.ID, 0); !errors.Is(err, podcast.ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy for concurrent start during preflight, got %v", err)
	}

	// Preflight fails -> reservation released, existing complete transcript intact.
	close(releasePreflight)
	if err := <-startErrCh; !errors.Is(err, speech.ErrRuntime) {
		t.Fatalf("expected ErrRuntime from preflight, got %v", err)
	}

	snap, err := svc.PodcastLoadTranscriptDetailed(context.Background(), ep.ID)
	if err != nil {
		t.Fatalf("PodcastLoadTranscriptDetailed after preflight failure: %v", err)
	}
	if !snap.Complete || snap.Source != "import" || len(snap.Cues) != 1 || snap.Cues[0].Text != "Imported cue" {
		t.Fatalf("expected existing complete imported transcript preserved, got %+v", snap)
	}
	if _, err := svc.importTranscriptFile(ep.ID, vttFile); err != nil {
		t.Fatalf("expected import allowed again after preflight rollback, got %v", err)
	}
}

func TestSubtitleResetAndRestoreOnCancelWithExistingCompleteAndPartial(t *testing.T) {
	svc, dir, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep-1", Title: "Ep 1", URL: "https://example.test/ep1.mp3"},
		{GUID: "ep-2", Title: "Ep 2", URL: "https://example.test/ep2.mp3"},
	})
	ep1, ep2 := eps[0], eps[1]

	// Seed ep1 with a complete imported transcript.
	vttFile := filepath.Join(dir, "ep1.vtt")
	if err := os.WriteFile(vttFile, []byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nOriginal import\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(ep1.ID, vttFile); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var cueEvents []PodcastSubtitleCuesEvent
	var stateEvents []PodcastSubtitleState
	doneCh := make(chan struct{}, 2)

	svc.subtitleCuesHook = func(ev PodcastSubtitleCuesEvent) {
		mu.Lock()
		cueEvents = append(cueEvents, ev)
		mu.Unlock()
	}
	svc.subtitleStateHook = func(st PodcastSubtitleState) {
		mu.Lock()
		stateEvents = append(stateEvents, st)
		mu.Unlock()
		if st.Status == "cancelled" || st.Status == "failed" || st.Status == "done" {
			doneCh <- struct{}{}
		}
	}
	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }

	// Case 1: Existing complete import -> explicit empty reset -> uncommitted cue -> cancel -> restores original import.
	cueEmitted := make(chan struct{})
	svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		params.OnCues(true, []model.PodcastTranscriptCue{})
		params.OnCues(false, []model.PodcastTranscriptCue{{StartMs: 1000, EndMs: 2000, Text: "Uncommitted ASR"}})
		close(cueEmitted)
		<-ctx.Done()
		return nil, ctx.Err()
	}

	if _, err := svc.PodcastStartTranscription(ep1.ID, 0); err != nil {
		t.Fatalf("start ep1: %v", err)
	}
	<-cueEmitted

	// While ep1 is transcribing, importing on ep1 (e.g. after file dialog closes) must be rejected.
	if _, err := svc.importTranscriptFile(ep1.ID, vttFile); !errors.Is(err, podcast.ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy for import during active ASR, got %v", err)
	}

	if err := svc.PodcastCancelTranscription(ep1.ID); err != nil {
		t.Fatal(err)
	}
	<-doneCh

	mu.Lock()
	evCopy := append([]PodcastSubtitleCuesEvent(nil), cueEvents...)
	cueEvents = nil
	mu.Unlock()

	if len(evCopy) < 3 {
		t.Fatalf("expected reset + incremental + restore cue events, got %+v", evCopy)
	}
	if !evCopy[0].Reset || len(evCopy[0].Cues) != 0 {
		t.Fatalf("expected first event to be explicit empty reset, got %+v", evCopy[0])
	}
	last := evCopy[len(evCopy)-1]
	if !last.Reset || !last.Complete || last.Source != "import" || len(last.Cues) != 1 || last.Cues[0].Text != "Original import" {
		t.Fatalf("expected cancel to restore original complete import, got %+v", last)
	}

	// Case 2: No complete cache -> commit window 0 via real progressive runner -> cancel mid-window 1 -> restores only committed window 0 cues.
	win1Mid := make(chan struct{})
	svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		params.DecodeChunkFn = func(ctx context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			if startMs == 0 {
				return &speech.DecodedChunk{StartMs: 0, DurationMs: durationMs}, nil
			}
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: durationMs}, nil
		}
		params.StartRecognizerFn = func(context.Context, speech.Config, *speech.Manager) (podcast.ChunkRecognizerIface, error) {
			return &blockingWindowRecognizer{win1Mid: win1Mid}, nil
		}
		return podcast.GenerateProgressiveTranscript(ctx, params)
	}

	if _, err := svc.PodcastStartTranscription(ep2.ID, 0); err != nil {
		t.Fatalf("start ep2: %v", err)
	}
	<-win1Mid
	if err := svc.PodcastCancelTranscription(ep2.ID); err != nil {
		t.Fatal(err)
	}
	<-doneCh

	mu.Lock()
	ev2 := append([]PodcastSubtitleCuesEvent(nil), cueEvents...)
	mu.Unlock()

	last2 := ev2[len(ev2)-1]
	if !last2.Reset || last2.Complete || last2.Source != "partial" || len(last2.Cues) != 1 || last2.Cues[0].Text != "Committed win0" {
		t.Fatalf("expected cancel mid-window-1 to restore only committed win0 cue, got %+v", last2)
	}
	snap2, err := svc.PodcastLoadTranscriptDetailed(context.Background(), ep2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snap2.Complete || snap2.Source != "partial" || len(snap2.Cues) != 1 || snap2.Cues[0].Text != "Committed win0" {
		t.Fatalf("expected persisted load to match restored UI state, got %+v", snap2)
	}
}

type blockingWindowRecognizer struct {
	win1Mid chan struct{}
}

func (b *blockingWindowRecognizer) Recognize(ctx context.Context, chunk *speech.DecodedChunk, onSegment func(speech.Segment) error) error {
	if chunk.StartMs == 0 {
		return onSegment(speech.Segment{StartMs: 1000, EndMs: 3000, Text: "Committed win0"})
	}
	if err := onSegment(speech.Segment{StartMs: 16_000, EndMs: 18_000, Text: "Uncommitted win1"}); err != nil {
		return err
	}
	close(b.win1Mid)
	<-ctx.Done()
	return ctx.Err()
}

func (b *blockingWindowRecognizer) Close() error { return nil }

func TestPodcastLoadTranscriptDetailedReturnsFreshJobAfterSlowFetch(t *testing.T) {
	inFetch := make(chan struct{})
	releaseFetch := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inFetch)
		<-releaseFetch
		w.Header().Set("Content-Type", "text/vtt")
		_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nEpisode B caption\n"))
	}))
	defer srv.Close()

	svc, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep-a", Title: "Ep A", URL: "https://example.test/a.mp3"},
		{
			GUID:  "ep-b",
			Title: "Ep B",
			URL:   "https://example.test/b.mp3",
			Transcripts: []model.PodcastTranscriptRef{
				{URL: srv.URL + "/b.vtt", Mime: "text/vtt"},
			},
		},
	})
	var epA, epB model.PodcastEpisodeDetail
	for _, ep := range eps {
		if ep.GUID == "ep-a" {
			epA = ep
		} else {
			epB = ep
		}
	}

	releaseA := make(chan struct{})
	aDone := make(chan struct{})
	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }
	svc.subtitleStateHook = func(st PodcastSubtitleState) {
		if st.EpisodeID == epA.ID && st.Status == "done" {
			close(aDone)
		}
	}
	svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		params.OnProgress(podcast.ProgressiveProgress{PositionMs: 15_000, CoveredWindows: 1, TotalWindows: 2})
		<-releaseA
		return []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "A done"}}, nil
	}

	if _, err := svc.PodcastStartTranscription(epA.ID, 0); err != nil {
		t.Fatal(err)
	}

	// Start slow RSS load for epB while epA is generating.
	type snapRes struct {
		snap PodcastTranscriptSnapshot
		err  error
	}
	resCh := make(chan snapRes, 1)
	go func() {
		snap, err := svc.PodcastLoadTranscriptDetailed(context.Background(), epB.ID)
		resCh <- snapRes{snap, err}
	}()
	<-inFetch

	// Complete epA while epB's RSS request is still in flight.
	close(releaseA)
	<-aDone

	// Now let epB's RSS response finish.
	close(releaseFetch)
	res := <-resCh
	if res.err != nil {
		t.Fatalf("PodcastLoadTranscriptDetailed(epB): %v", res.err)
	}
	if res.snap.Job.Status != "done" || res.snap.Job.EpisodeID != epA.ID {
		t.Fatalf("expected fresh post-fetch job status=done for epA, got %+v", res.snap.Job)
	}
}

func TestSubtitleBusyRaceAndShutdownWaitsForCleanup(t *testing.T) {
	svc, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep-1", Title: "Ep 1", URL: "https://example.test/ep1.mp3"},
	})
	ep := eps[0]

	var powerAfterCleanup atomic.Bool
	var cleanupDone atomic.Bool
	svc.OnPowerStateChange = func() {
		if cleanupDone.Load() {
			powerAfterCleanup.Store(true)
		}
	}

	started := make(chan struct{})
	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }
	svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		close(started)
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		var pos int64
		for {
			select {
			case <-ctx.Done():
				time.Sleep(15 * time.Millisecond)
				cleanupDone.Store(true)
				return nil, ctx.Err()
			case <-tick.C:
				pos += 1000
				params.OnProgress(podcast.ProgressiveProgress{PositionMs: pos, CoveredWindows: 1, TotalWindows: 10})
			}
		}
	}

	if _, err := svc.PodcastStartTranscription(ep.ID, 0); err != nil {
		t.Fatal(err)
	}
	<-started

	if !ShouldKeepRunning(svc) {
		t.Fatal("expected ShouldKeepRunning true during active transcription")
	}
	svc.PodcastSubtitleFollow(ep.ID, 42_000)

	// Hammer the busy branch concurrently with OnProgress writes (verified under -race).
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				st, err := svc.PodcastStartTranscription(ep.ID, 0)
				if !errors.Is(err, podcast.ErrSubtitleBusy) {
					t.Errorf("expected ErrSubtitleBusy, got %v", err)
					return
				}
				if st.EpisodeID != ep.ID {
					t.Errorf("unexpected busy state episodeId: %+v", st)
					return
				}
			}
		}()
	}
	wg.Wait()

	// Close must wait until the transcription worker completes cleanup AND powerChanged.
	Close(svc)
	if !cleanupDone.Load() || !powerAfterCleanup.Load() {
		t.Fatalf("expected Close to wait for full worker cleanup & powerChanged (cleanup=%v power=%v)", cleanupDone.Load(), powerAfterCleanup.Load())
	}

	// Late starts after shutdown must be rejected immediately via beginJob.
	if _, err := svc.PodcastStartTranscription(ep.ID, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled after Close, got %v", err)
	}
	if err := svc.runSpeechTask("setup", "", func(context.Context, func(speech.TaskProgress)) error {
		t.Fatal("work must not execute after Close")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for runSpeechTask after Close, got %v", err)
	}
}

func TestDownloadAndImportCoordinateWithTranscription(t *testing.T) {
	svc, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep-1", Title: "Ep 1", URL: "https://example.test/ep1.mp3"},
	})
	ep := eps[0]
	coord := svc.ensureEpisodeCoordinator()

	// Active download blocks transcription, while allowing concurrent download control ops (e.g. pause/remove).
	if err := coord.TryAcquire(ep.ID, podcast.OpDownload); err != nil {
		t.Fatal(err)
	}
	if err := coord.TryAcquire(ep.ID, podcast.OpDownload); err != nil {
		t.Fatalf("expected overlapping OpDownload allowed, got %v", err)
	}
	if _, err := svc.PodcastStartTranscription(ep.ID, 0); !errors.Is(err, podcast.ErrSubtitleDownloadBusy) {
		t.Fatalf("expected ErrSubtitleDownloadBusy while download active, got %v", err)
	}
	coord.Release(ep.ID, podcast.OpDownload)
	coord.Release(ep.ID, podcast.OpDownload)

	// Active import blocks transcription.
	if err := coord.TryAcquire(ep.ID, podcast.OpImport); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PodcastStartTranscription(ep.ID, 0); !errors.Is(err, podcast.ErrSubtitleBusy) {
		t.Fatalf("expected ErrSubtitleBusy while import active, got %v", err)
	}
	coord.Release(ep.ID, podcast.OpImport)
}
