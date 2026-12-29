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
	if got.SubtitleModel != speech.DefaultModelID || got.SubtitleLanguage != "auto" || got.SubtitleMaxSegmentSecs != 8 || got.SubtitleVADProfile != speech.VADProfileHighRecall || got.SubtitleShowBar {
		t.Fatalf("unexpected subtitle defaults: %+v", got)
	}

	updated, err := svc.UpdateSettings(SettingsPatch{
		SubtitleLanguage:       strPtr("en"),
		SubtitleThreads:        intPtr(2),
		SubtitleMaxSegmentSecs: intPtr(6),
		SubtitleVADProfile:     strPtr(speech.VADProfileStandard),
		SubtitleModelMirror:    strPtr("https://mirror.example.com/models"),
		SubtitleShowBar:        boolPtr(true),
		SubtitleWordHighlight:  boolPtr(true),
	})
	if err != nil {
		t.Fatalf("UpdateSettings valid: %v", err)
	}
	if updated.SubtitleLanguage != "en" || updated.SubtitleThreads != 2 || updated.SubtitleMaxSegmentSecs != 6 || updated.SubtitleVADProfile != speech.VADProfileStandard || !updated.SubtitleShowBar || !updated.SubtitleWordHighlight {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}
	if gotCfg := svc.speechConfig(); gotCfg.VADProfile != speech.VADProfileStandard {
		t.Fatalf("speechConfig().VADProfile = %q, want %q", gotCfg.VADProfile, speech.VADProfileStandard)
	}

	// Removed sensevoice-small-yue-int8 must be rejected on updates.
	if _, err := svc.UpdateSettings(SettingsPatch{
		SubtitleModel: strPtr("sensevoice-small-yue-int8"),
	}); err == nil {
		t.Fatal("expected error when setting removed sensevoice-small-yue-int8")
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
		{SubtitleMaxSegmentSecs: intPtr(9)},
		{SubtitleMaxSegmentSecs: intPtr(25)},
		{SubtitleVADProfile: strPtr("ultra")},
		{SubtitleModelMirror: strPtr("https://mirror.example.com/?bad=1")},
	} {
		if _, err := svc.UpdateSettings(patch); err == nil {
			t.Fatalf("expected invalid patch %+v to fail", patch)
		}
	}

	// Legacy persisted settings (max segment > 8 and removed yue-only model with invalid "en"
	// language, plus global Qwen3 + live yue-only model) migrate cleanly on load.
	if err := st.SetMeta("pref_settings", `{"version":1,"subtitleModel":"sensevoice-small-yue-int8","liveSubtitleModel":"sensevoice-small-yue-int8","subtitleLanguage":"en","subtitleMaxSegmentSecs":12}`); err != nil {
		t.Fatal(err)
	}
	loaded := loadSettings(st)
	if loaded.SubtitleModel != speech.DefaultModelID {
		t.Fatalf("expected removed yue-only model migrated to %q, got %q", speech.DefaultModelID, loaded.SubtitleModel)
	}
	if loaded.LiveSubtitleModel != speech.DefaultModelID {
		t.Fatalf("expected removed live yue-only model migrated to %q, got %q", speech.DefaultModelID, loaded.LiveSubtitleModel)
	}
	if loaded.SubtitleMaxSegmentSecs != speech.MaxSegmentSecs {
		t.Fatalf("expected legacy maxSegmentSecs 12 normalized to %d, got %d", speech.MaxSegmentSecs, loaded.SubtitleMaxSegmentSecs)
	}
	if loaded.SubtitleLanguage != "yue" {
		t.Fatalf("expected legacy yue-only model language normalized to yue, got %q", loaded.SubtitleLanguage)
	}
	// Global Qwen3 + legacy live yue-only model must keep live on SenseVoice instead of falling back to slow Qwen3.
	if err := st.SetMeta("pref_settings", `{"version":1,"subtitleModel":"qwen3-asr-0.6b-int8","subtitleLanguage":"auto","liveSubtitleModel":"sensevoice-small-yue-int8"}`); err != nil {
		t.Fatal(err)
	}
	loadedQwenLive := loadSettings(st)
	if loadedQwenLive.SubtitleModel != "qwen3-asr-0.6b-int8" || loadedQwenLive.LiveSubtitleModel != speech.DefaultModelID {
		t.Fatalf("expected global qwen3 + live sensevoice migration, got %+v", loadedQwenLive)
	}
	if loaded.SubtitleVADProfile != speech.DefaultVADProfile {
		t.Fatalf("expected missing legacy subtitleVADProfile defaulted to %q, got %q", speech.DefaultVADProfile, loaded.SubtitleVADProfile)
	}
	// Explicit persisted "standard" preference must be preserved on load.
	if err := st.SetMeta("pref_settings", `{"version":1,"subtitleModel":"sensevoice-small-int8","subtitleLanguage":"auto","subtitleVADProfile":"standard"}`); err != nil {
		t.Fatal(err)
	}
	if preserved := loadSettings(st); preserved.SubtitleVADProfile != speech.VADProfileStandard {
		t.Fatalf("expected explicit persisted standard profile preserved, got %q", preserved.SubtitleVADProfile)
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
	if _, err := svc.runSpeechTask("setup", "", func(context.Context, func(speech.TaskProgress)) error {
		t.Fatal("work must not execute after Close")
		return nil
	}, false); !errors.Is(err, context.Canceled) {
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

func TestStartTranscriptionExplicitZeroPrioritizesBeginning(t *testing.T) {
	svc, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep-pos", Title: "Ep Pos", URL: "https://example.test/pos.mp3", DurationMs: 300_000},
	})
	ep := eps[0]
	if err := svc.store.SavePodcastProgress(ep.ID, ep.Media(), 120_000, 300_000, false); err != nil {
		t.Fatalf("save progress: %v", err)
	}

	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }

	runAndCaptureStartPos := func(startArg int64) int64 {
		t.Helper()
		var gotPos int64 = -1
		done := make(chan struct{})
		svc.subtitleStateHook = func(st PodcastSubtitleState) {
			if st.Status == "done" {
				close(done)
			}
		}
		svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
			gotPos = params.Follower.PositionMs()
			return []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "ok"}}, nil
		}
		if _, err := svc.PodcastStartTranscription(ep.ID, startArg); err != nil {
			t.Fatalf("PodcastStartTranscription(%d): %v", startArg, err)
		}
		<-done
		return gotPos
	}

	if got := runAndCaptureStartPos(0); got != 0 {
		t.Fatalf("explicit startPositionMs=0 must prioritize 0, got %d", got)
	}
	if got := runAndCaptureStartPos(-1); got != 120_000 {
		t.Fatalf("startPositionMs=-1 must fall back to saved position 120000, got %d", got)
	}
}

func TestSilentASRRestoresExistingCacheAndMatchesDisk(t *testing.T) {
	svc, dir, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "ep-with-cache", Title: "With Cache", URL: "https://example.test/c1.mp3"},
		{GUID: "ep-no-cache", Title: "No Cache", URL: "https://example.test/c2.mp3"},
	})
	var epCached, epEmpty model.PodcastEpisodeDetail
	for _, ep := range eps {
		if ep.GUID == "ep-with-cache" {
			epCached = ep
		} else {
			epEmpty = ep
		}
	}

	// Seed epCached with an existing complete import transcript.
	vttFile := filepath.Join(dir, "seed.vtt")
	if err := os.WriteFile(vttFile, []byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nExisting import\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(epCached.ID, vttFile); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var events []PodcastSubtitleCuesEvent
	done := make(chan struct{}, 2)
	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }
	svc.subtitleCuesHook = func(ev PodcastSubtitleCuesEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}
	svc.subtitleStateHook = func(st PodcastSubtitleState) {
		if st.Status == "done" {
			done <- struct{}{}
		}
	}
	svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		params.OnCues(true, []model.PodcastTranscriptCue{})
		return nil, nil // All-silent audio: 0 recognized cues
	}

	// Case 1: existing complete import cache must be restored in UI and intact on disk.
	if _, err := svc.PodcastStartTranscription(epCached.ID, 0); err != nil {
		t.Fatal(err)
	}
	<-done

	mu.Lock()
	last1 := events[len(events)-1]
	events = nil
	mu.Unlock()
	if !last1.Reset || !last1.Complete || last1.Source != "import" || len(last1.Cues) != 1 || last1.Cues[0].Text != "Existing import" {
		t.Fatalf("silent ASR with existing import must restore import cache, got %+v", last1)
	}
	snap1, err := svc.PodcastLoadTranscriptDetailed(context.Background(), epCached.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !snap1.Complete || snap1.Source != "import" || len(snap1.Cues) != 1 {
		t.Fatalf("disk cache must match restored UI state, got %+v", snap1)
	}

	// Case 2: no existing cache -> UI receives empty non-complete reset (not local-asr complete).
	if _, err := svc.PodcastStartTranscription(epEmpty.ID, 0); err != nil {
		t.Fatal(err)
	}
	<-done

	mu.Lock()
	last2 := events[len(events)-1]
	mu.Unlock()
	if !last2.Reset || last2.Complete || last2.Source != "" || len(last2.Cues) != 0 {
		t.Fatalf("silent ASR with no cache must emit empty non-complete reset, got %+v", last2)
	}
}

func TestSpeechConfigUsesStartupProxyPolicy(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, nil)
	defer Close(svc)
	if _, err := svc.UpdateSettings(SettingsPatch{ProxyMode: strPtr("direct")}); err != nil {
		t.Fatal(err)
	}
	netSess, err := StartNetwork(svc)
	if err != nil {
		t.Fatal(err)
	}
	defer netSess.Close()

	// Editing proxy settings after startup must not change speechConfig until restart.
	if _, err := svc.UpdateSettings(SettingsPatch{
		ProxyMode: strPtr("manual"),
		ProxyURL:  strPtr("http://127.0.0.1:8888"),
	}); err != nil {
		t.Fatal(err)
	}

	cfg := svc.speechConfig()
	if cfg.ProxyMode != "direct" || cfg.ProxyURL != "" {
		t.Fatalf("expected startup proxy policy direct/'', got mode=%q url=%q", cfg.ProxyMode, cfg.ProxyURL)
	}
}

func TestPodcastLoadFeedTranscriptBypassesPartialAndProtectsComplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/vtt")
		_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nRSS transcript\n"))
	}))
	defer srv.Close()

	svc, dir, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{
			GUID:  "ep-partial",
			Title: "Partial",
			URL:   "https://example.test/p.mp3",
			Transcripts: []model.PodcastTranscriptRef{
				{URL: srv.URL + "/p.vtt", Mime: "text/vtt"},
			},
		},
		{
			GUID:  "ep-import",
			Title: "Import",
			URL:   "https://example.test/i.mp3",
			Transcripts: []model.PodcastTranscriptRef{
				{URL: srv.URL + "/i.vtt", Mime: "text/vtt"},
			},
		},
	})

	var epPartial, epImport model.PodcastEpisodeDetail
	for _, ep := range eps {
		if ep.GUID == "ep-partial" {
			epPartial = ep
		} else {
			epImport = ep
		}
	}

	// Create a non-empty partial transcript for epPartial via a one-window cancelled run.
	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }
	win1 := make(chan struct{})
	done := make(chan struct{})
	svc.subtitleStateHook = func(st PodcastSubtitleState) {
		if st.Status == "cancelled" {
			close(done)
		}
	}
	svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		params.DecodeChunkFn = func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: durationMs}, nil
		}
		params.StartRecognizerFn = func(context.Context, speech.Config, *speech.Manager) (podcast.ChunkRecognizerIface, error) {
			return &blockingWindowRecognizer{win1Mid: win1}, nil
		}
		return podcast.GenerateProgressiveTranscript(ctx, params)
	}
	if _, err := svc.PodcastStartTranscription(epPartial.ID, 0); err != nil {
		t.Fatal(err)
	}
	<-win1
	if err := svc.PodcastCancelTranscription(epPartial.ID); err != nil {
		t.Fatal(err)
	}
	<-done

	// Normal load returns partial; explicit PodcastLoadFeedTranscript fetches RSS.
	snapPartial, err := svc.PodcastLoadTranscriptDetailed(context.Background(), epPartial.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snapPartial.Source != "partial" {
		t.Fatalf("expected partial before feed reload, got %+v", snapPartial)
	}
	snapFeed, err := svc.PodcastLoadFeedTranscript(context.Background(), epPartial.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !snapFeed.Complete || snapFeed.Source != "feed" || len(snapFeed.Cues) != 1 || snapFeed.Cues[0].Text != "RSS transcript" {
		t.Fatalf("expected RSS transcript from PodcastLoadFeedTranscript, got %+v", snapFeed)
	}

	// Complete import cache on epImport is protected even on PodcastLoadFeedTranscript.
	vttFile := filepath.Join(dir, "imp.vtt")
	if err := os.WriteFile(vttFile, []byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nKeep import\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.importTranscriptFile(epImport.ID, vttFile); err != nil {
		t.Fatal(err)
	}
	snapProtected, err := svc.PodcastLoadFeedTranscript(context.Background(), epImport.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !snapProtected.Complete || snapProtected.Source != "import" || len(snapProtected.Cues) != 1 || snapProtected.Cues[0].Text != "Keep import" {
		t.Fatalf("expected complete import protected, got %+v", snapProtected)
	}
}

func TestInvariantC7_DoneStateReadableRestartableAndFinalResetOrdered(t *testing.T) {
	svc, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "c7-ep1", Title: "Ep 1", URL: "https://cdn.example/c7-1.mp3", DurationMs: 15000},
		{GUID: "c7-ep2", Title: "Ep 2", URL: "https://cdn.example/c7-2.mp3", DurationMs: 15000},
	})
	ep1, ep2 := eps[0], eps[1]
	svc.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }

	var (
		mu             sync.Mutex
		events         []string
		ep1FinalReset  bool
		ep2Started     bool
		snapOnDone     PodcastTranscriptSnapshot
		snapOnDoneErr  error
		startOnDoneErr error
	)
	ep1HookDone := make(chan struct{})
	ep2Done := make(chan struct{}, 1)

	svc.subtitleCuesHook = func(ev PodcastSubtitleCuesEvent) {
		mu.Lock()
		if ev.EpisodeID == ep1.ID && ev.Reset && ev.Complete {
			ep1FinalReset = true
			events = append(events, "ep1:final-reset")
			// While emitting ep1's final Reset:true, the slot must still be held so
			// a second job cannot slip in and get clobbered by this Reset:true.
			mu.Unlock()
			if _, err := svc.PodcastStartTranscription(ep2.ID, 0); !errors.Is(err, podcast.ErrSubtitleBusy) {
				t.Errorf("expected ErrSubtitleBusy during ep1 final Reset emission, got %v", err)
			}
			return
		}
		if ev.EpisodeID == ep2.ID && ev.Reset && ev.Complete {
			events = append(events, "ep2:final-reset")
		}
		mu.Unlock()
	}

	svc.subtitleStateHook = func(st PodcastSubtitleState) {
		if st.EpisodeID == ep1.ID && st.Status == "done" {
			mu.Lock()
			events = append(events, "ep1:done")
			mu.Unlock()
			// Immediately upon seeing Status=="done", persisted transcript must be
			// readable AND starting a new transcription job must succeed (not busy).
			snap, err := svc.PodcastLoadTranscriptDetailed(context.Background(), ep1.ID)
			_, startErr := svc.PodcastStartTranscription(ep2.ID, 0)
			mu.Lock()
			snapOnDone = snap
			snapOnDoneErr = err
			startOnDoneErr = startErr
			ep2Started = startErr == nil
			mu.Unlock()
			close(ep1HookDone)
		} else if st.EpisodeID == ep2.ID && st.Status == "done" {
			select {
			case ep2Done <- struct{}{}:
			default:
			}
		}
	}

	svc.subtitleGenerateFn = func(ctx context.Context, params podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		cue := model.PodcastTranscriptCue{StartMs: 0, EndMs: 1000, Text: "Cue for " + params.Episode.Title}
		if params.OnCues != nil {
			params.OnCues(false, []model.PodcastTranscriptCue{cue})
		}
		// Persist complete cache just like real GenerateProgressiveTranscript.
		vtt := filepath.Join(t.TempDir(), params.Episode.ID+".vtt")
		if err := os.WriteFile(vtt, []byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\n"+cue.Text+"\n"), 0o644); err != nil {
			return nil, err
		}
		if _, err := podcast.ImportTranscript(params.DataDir, params.Episode, vtt); err != nil {
			return nil, err
		}
		return []model.PodcastTranscriptCue{cue}, nil
	}

	if _, err := svc.PodcastStartTranscription(ep1.ID, 0); err != nil {
		t.Fatalf("start ep1: %v", err)
	}
	select {
	case <-ep1HookDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ep1 done hook")
	}
	select {
	case <-ep2Done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ep2 completion")
	}

	mu.Lock()
	defer mu.Unlock()
	if !ep1FinalReset {
		t.Fatal("missing ep1 final Reset:true event")
	}
	if snapOnDoneErr != nil || !snapOnDone.Complete || len(snapOnDone.Cues) != 1 || snapOnDone.Job.Status != "done" {
		t.Fatalf("unexpected snapshot on done: %+v err=%v", snapOnDone, snapOnDoneErr)
	}
	if startOnDoneErr != nil || !ep2Started {
		t.Fatalf("failed to immediately start ep2 on ep1 done: err=%v", startOnDoneErr)
	}
	if len(events) < 3 || events[0] != "ep1:final-reset" || events[1] != "ep1:done" || events[2] != "ep2:final-reset" {
		t.Fatalf("unexpected event order: %v", events)
	}
}

func TestSpeechTaskReservationAndShutdown(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{GUID: "test", URL: "https://example.org/ep.mp3"}})
	started := make(chan struct{})
	cleanup := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(cleanup) }) }
	defer release()
	first, err := s.runSpeechTask("setup", "", func(ctx context.Context, emit func(speech.TaskProgress)) error {
		emit(speech.TaskProgress{Kind: "setup", Running: true, Stage: "downloading", DoneBytes: 42})
		close(started)
		<-ctx.Done()
		<-cleanup
		return ctx.Err()
	}, true)
	if err != nil || !first.Running || first.Stage != "starting" || first.TaskID == 0 {
		t.Fatal(first, err)
	}
	<-started
	p, _, requested := s.speechTaskSnapshot(true)
	if !requested || p.TaskID != first.TaskID || p.Revision <= first.Revision || p.DoneBytes != 42 {
		t.Fatal(p)
	}
	if _, _, again := s.speechTaskSnapshot(true); again {
		t.Fatal("duplicate cancellation")
	}
	if !ShouldKeepRunning(s) {
		t.Fatal("released reservation before cleanup")
	}
	if _, err := s.PodcastStartTranscription(eps[0].ID, 0); !errors.Is(err, speech.ErrBusy) {
		t.Fatal(err)
	}
	for _, err := range []error{s.SpeechInstallModel(speech.DefaultModelID), s.SpeechSetupRuntime(), s.SpeechPrepare(""), s.SpeechRemoveModel(speech.DefaultModelID), s.SpeechVerifyModel(t.Context(), speech.DefaultModelID)} {
		if !errors.Is(err, speech.ErrBusy) {
			t.Fatal(err)
		}
	}
	release()
	Close(s)
	if p := s.SpeechGetTaskProgress(); p.Running || p.Stage != "cancelled" || p.TaskID != first.TaskID {
		t.Fatal(p)
	}
}

func TestSpeechWritesRejectTranscriptionPreflight(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{GUID: "test", URL: "https://example.org/ep.mp3"}})
	s.subtitleCheckFn = func(context.Context, speech.Config) error {
		if err := s.SpeechRemoveModel(speech.DefaultModelID); !errors.Is(err, podcast.ErrSubtitleBusy) {
			t.Fatal(err)
		}
		if err := s.SpeechSetupRuntime(); !errors.Is(err, podcast.ErrSubtitleBusy) {
			t.Fatal(err)
		}
		return speech.ErrRuntime
	}
	if _, err := s.PodcastStartTranscription(eps[0].ID, 0); !errors.Is(err, speech.ErrRuntime) {
		t.Fatal(err)
	}
	if err := s.SpeechRemoveModel(speech.DefaultModelID); err != nil {
		t.Fatal(err)
	}
}
