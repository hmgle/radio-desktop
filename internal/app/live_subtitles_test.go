package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/audio"

	"radio-desktop/internal/icy"
	"radio-desktop/internal/liveaudio"
	"radio-desktop/internal/model"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
	"radio-desktop/internal/translate"
)

func newLiveTestService(t *testing.T) *Service {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	svc := New(st, nil)
	svc.dataDir = t.TempDir()
	t.Cleanup(func() {
		Close(svc)
		_ = st.Close()
	})
	return svc
}

type fakeLiveIngest struct {
	ring    *liveaudio.SharedRing
	started time.Time
	closed  bool
	mu      sync.Mutex
}

func (f *fakeLiveIngest) Kind() liveaudio.IngestKind { return liveaudio.IngestFFmpeg }
func (f *fakeLiveIngest) Ring() *liveaudio.SharedRing {
	return f.ring
}
func (f *fakeLiveIngest) StartedAt() time.Time { return f.started }
func (f *fakeLiveIngest) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	f.ring.Cancel()
	return nil
}

type fakeLiveBackend struct {
	mu      sync.Mutex
	dec     audio.Decoder
	playing bool
	volume  float64
	frames  int64
}

func (b *fakeLiveBackend) Play()  { b.mu.Lock(); b.playing = true; b.mu.Unlock() }
func (b *fakeLiveBackend) Pause() { b.mu.Lock(); b.playing = false; b.mu.Unlock() }
func (b *fakeLiveBackend) Playing() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.playing
}
func (b *fakeLiveBackend) Position() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return time.Duration(float64(b.frames) * float64(time.Second) / float64(liveaudio.PlaybackRate))
}
func (b *fakeLiveBackend) SetVolume(v float64) {
	b.mu.Lock()
	b.volume = v
	b.mu.Unlock()
}
func (b *fakeLiveBackend) Close() { b.Pause() }
func (b *fakeLiveBackend) pump(frames int) {
	buf := make([]float32, frames*liveaudio.PlaybackChannels)
	n, _ := b.dec.Read(buf)
	if n > 0 {
		b.mu.Lock()
		b.frames += int64(n / liveaudio.PlaybackChannels)
		b.mu.Unlock()
	}
}

type fakeLiveRecognizer struct {
	events chan speech.LiveEvent
	once   sync.Once
}

func (r *fakeLiveRecognizer) Feed(uint64, []float32) bool     { return true }
func (r *fakeLiveRecognizer) Events() <-chan speech.LiveEvent { return r.events }
func (r *fakeLiveRecognizer) Close() error {
	r.once.Do(func() { close(r.events) })
	return nil
}

func TestLiveSubtitlesSettingsDefaultsAndUpgradeNormalization(t *testing.T) {
	svc := newLiveTestService(t)
	st := svc.GetSettings()
	if st.LiveSubtitleEnabled || st.LiveSubtitleDelaySecs != 8 || st.LiveSubtitlePauseBufferSecs != 60 || st.LiveSubtitleModel != "" {
		t.Fatalf("unexpected defaults: %+v", st)
	}

	delay := 12
	pauseBuf := 90
	enabled := true
	modelID := "sensevoice-small-int8"
	updated, err := svc.UpdateSettings(SettingsPatch{
		LiveSubtitleEnabled:         &enabled,
		LiveSubtitleDelaySecs:       &delay,
		LiveSubtitlePauseBufferSecs: &pauseBuf,
		LiveSubtitleModel:           &modelID,
	})
	if err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}
	if !updated.LiveSubtitleEnabled || updated.LiveSubtitleDelaySecs != 12 || updated.LiveSubtitlePauseBufferSecs != 90 || updated.LiveSubtitleModel != modelID {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}

	// Out-of-range delay must fail validation.
	badDelay := 2
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &badDelay}); err == nil {
		t.Fatalf("expected invalid delay error")
	}

	// Simulate an older persisted JSON without live subtitle keys: loadSettings must normalize defaults.
	if err := svc.store.SetMeta("pref_settings", `{"version":1,"language":"en"}`); err != nil {
		t.Fatal(err)
	}
	reloaded := loadSettings(svc.store)
	if reloaded.Language != "en" || reloaded.LiveSubtitleDelaySecs != 8 || reloaded.LiveSubtitlePauseBufferSecs != 60 {
		t.Fatalf("expected upgraded settings to preserve language and normalize live defaults, got %+v", reloaded)
	}
}

func TestLiveSubtitleSessionPlaybackCuesTranslationAndResourceLock(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	trMode := translate.ModeBilingual
	trDir := translate.DirectionEnZh
	if _, err := svc.UpdateSettings(SettingsPatch{
		LiveSubtitleDelaySecs:        &delay,
		SubtitleTranslationMode:      &trMode,
		SubtitleTranslationDirection: &trDir,
	}); err != nil {
		t.Fatal(err)
	}

	svc.translateBatchFn = func(_ context.Context, _ translate.Config, packID string, items []translate.BatchItem) ([]translate.BatchItem, error) {
		out := make([]translate.BatchItem, len(items))
		for i, it := range items {
			out[i] = translate.BatchItem{Key: it.Key, Text: "[" + packID + "] " + it.Text}
		}
		return out, nil
	}

	info, err := svc.PlayURL("https://example.test/live.mp3")
	if err != nil {
		t.Fatalf("PlayURL: %v", err)
	}

	var ing *fakeLiveIngest
	var backend *fakeLiveBackend
	rec := &fakeLiveRecognizer{events: make(chan speech.LiveEvent, 16)}

	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*5*liveaudio.PlaybackChannels))
		ring.PushMeta(icy.Meta{Name: "BBC Test", Title: "News Hour"})
		ing = &fakeLiveIngest{ring: ring, started: time.Now()}
		return ing, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		backend = &fakeLiveBackend{dec: dec}
		return backend
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return rec, nil
	}

	var trMu sync.Mutex
	translatedEvents := map[string]string{}
	ctrl.translationHook = func(ev LiveSubtitleTranslationEvent) {
		trMu.Lock()
		for k, v := range ev.Entries {
			translatedEvents[k] = v
		}
		trMu.Unlock()
	}

	if _, err := svc.StartLiveSubtitlePlayback(info.SessionID); err != nil {
		t.Fatalf("StartLiveSubtitlePlayback: %v", err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	// Wait until delayed player enters playing state and ASR is listening.
	deadline := time.Now().Add(3 * time.Second)
	for {
		snap := svc.GetLiveSubtitleSnapshot()
		if snap.State.State == livePlaybackStatePlay && snap.State.ASRStatus == "listening" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for playing+listening state, got %+v", snap.State)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify speech resource lock marks live ASR as active to block concurrent model removal.
	subCtrl := svc.ensureSubtitles()
	subCtrl.mu.Lock()
	conflict := subCtrl.speechWriteConflict()
	subCtrl.mu.Unlock()
	if conflict == nil {
		t.Fatalf("expected speechWriteConflict while live subtitle ASR is active")
	}

	// Emit a live ASR segment and verify cue + real-time single-item translation arrive.
	cue := model.PodcastTranscriptCue{StartMs: 1000, EndMs: 4200, Text: "Breaking news from London"}
	rec.events <- speech.LiveEvent{
		Type:    speech.LiveEventSegment,
		Segment: speech.Segment{StartMs: cue.StartMs, EndMs: cue.EndMs, Text: cue.Text},
	}

	wantKey := translate.CueKey(cue)
	deadline = time.Now().Add(3 * time.Second)
	for {
		trMu.Lock()
		got := translatedEvents[wantKey]
		trMu.Unlock()
		if got == "[en-zh] Breaking news from London" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for live translation, got %v", translatedEvents)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Verify pause/resume works cleanly.
	pausedState, err := svc.ToggleLiveSubtitlePause(info.SessionID)
	if err != nil || pausedState.State != livePlaybackStatePause {
		t.Fatalf("expected paused state, got %+v err=%v", pausedState, err)
	}
	resumedState, err := svc.ToggleLiveSubtitlePause(info.SessionID)
	if err != nil || resumedState.State != livePlaybackStatePlay {
		t.Fatalf("expected resumed playing state, got %+v err=%v", resumedState, err)
	}

	// Pump playback past frame 0 and stop cleanly.
	if backend != nil {
		backend.pump(liveaudio.PlaybackRate)
	}
	if err := svc.StopLiveSubtitlePlayback(info.SessionID); err != nil {
		t.Fatalf("StopLiveSubtitlePlayback: %v", err)
	}
	subCtrl.mu.Lock()
	conflictAfter := subCtrl.speechWriteConflict()
	subCtrl.mu.Unlock()
	if conflictAfter != nil {
		t.Fatalf("expected speechWriteConflict cleared after stop, got %v", conflictAfter)
	}
}

func TestLiveSubtitleASRFailureDoesNotBlockPlayback(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.PlayURL("https://example.test/news.mp3")
	if err != nil {
		t.Fatal(err)
	}

	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*5*liveaudio.PlaybackChannels))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return nil, errors.New("radio:subtitleModel")
	}

	if _, err := svc.StartLiveSubtitlePlayback(info.SessionID); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	deadline := time.Now().Add(3 * time.Second)
	for {
		snap := svc.GetLiveSubtitleSnapshot()
		if snap.State.State == livePlaybackStatePlay && snap.State.ASRStatus == "failed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected playback to continue even when ASR fails, got %+v", snap.State)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Once ASR fails (e.g. missing model), speech write lock must be released so
	// the user can install the missing model in Settings while still listening.
	subCtrl := svc.ensureSubtitles()
	subCtrl.mu.Lock()
	conflict := subCtrl.speechWriteConflict()
	subCtrl.mu.Unlock()
	if conflict != nil {
		t.Fatalf("expected speechWriteConflict released after ASR failure, got %v", conflict)
	}
}

type blockingCloseIngest struct {
	ring      *liveaudio.SharedRing
	started   time.Time
	closeGate chan struct{}
	closing   chan struct{}
	once      sync.Once
}

func (b *blockingCloseIngest) Kind() liveaudio.IngestKind  { return liveaudio.IngestFFmpeg }
func (b *blockingCloseIngest) Ring() *liveaudio.SharedRing { return b.ring }
func (b *blockingCloseIngest) StartedAt() time.Time        { return b.started }
func (b *blockingCloseIngest) Close() error {
	b.once.Do(func() { close(b.closing) })
	<-b.closeGate
	b.ring.Cancel()
	return nil
}

func TestLiveSubtitleSlowStopCannotOverwriteNewStart(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}
	infoA, err := svc.PlayURL("https://example.test/a.mp3")
	if err != nil {
		t.Fatal(err)
	}

	gateA := make(chan struct{})
	closingA := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		mu.Lock()
		calls++
		callNum := calls
		mu.Unlock()
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*5*liveaudio.PlaybackChannels))
		if callNum == 1 {
			return &blockingCloseIngest{ring: ring, started: time.Now(), closeGate: gateA, closing: closingA}, nil
		}
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return &fakeLiveRecognizer{events: make(chan speech.LiveEvent, 4)}, nil
	}

	if _, err := svc.StartLiveSubtitlePlayback(infoA.SessionID); err != nil {
		t.Fatal(err)
	}
	// Wait for A's ingest to be active.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if svc.GetLiveSubtitleSnapshot().State.State == livePlaybackStatePlay {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for A playing")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Start stopping A in background; once A enters Close(), select & start B concurrently.
	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		_ = svc.StopLiveSubtitlePlayback(infoA.SessionID)
	}()
	select {
	case <-closingA:
	case <-time.After(3 * time.Second):
		t.Fatal("A never entered ingest.Close")
	}

	startBDone := make(chan uint64, 1)
	go func() {
		infoB, err := svc.PlayURL("https://example.test/b.mp3")
		if err != nil {
			t.Errorf("PlayURL B: %v", err)
			startBDone <- 0
			return
		}
		if _, err := svc.StartLiveSubtitlePlayback(infoB.SessionID); err != nil {
			t.Errorf("Start B: %v", err)
			startBDone <- 0
			return
		}
		startBDone <- infoB.SessionID
	}()

	time.Sleep(50 * time.Millisecond)
	close(gateA)
	<-stopDone
	sessionB := <-startBDone
	if sessionB == 0 {
		t.Fatal("B failed to start")
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	deadline = time.Now().Add(3 * time.Second)
	for {
		snap := svc.GetLiveSubtitleSnapshot()
		if snap.State.Active && snap.State.SessionID == sessionB && snap.State.State == livePlaybackStatePlay {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected B (session %d) active & playing, got %+v", sessionB, snap.State)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !svc.ensureSubtitles().hasActiveWork() {
		t.Fatalf("expected liveActive true for session B")
	}
}

func TestLiveSubtitlePausePreservedAcrossReconnect(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.PlayURL("https://example.test/reconnect.mp3")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var firstIngest *fakeLiveIngest
	var secondBackend *fakeLiveBackend
	ingestCount := 0

	ctrl := svc.ensureLiveSubtitles()
	ctrl.retryBackoffs = []time.Duration{10 * time.Millisecond}
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		mu.Lock()
		ingestCount++
		n := ingestCount
		mu.Unlock()
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*5*liveaudio.PlaybackChannels))
		ing := &fakeLiveIngest{ring: ring, started: time.Now()}
		if n == 1 {
			mu.Lock()
			firstIngest = ing
			mu.Unlock()
		}
		return ing, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		b := &fakeLiveBackend{dec: dec}
		mu.Lock()
		if ingestCount >= 2 {
			secondBackend = b
		}
		mu.Unlock()
		return b
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return &fakeLiveRecognizer{events: make(chan speech.LiveEvent, 4)}, nil
	}

	if _, err := svc.StartLiveSubtitlePlayback(info.SessionID); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	deadline := time.Now().Add(3 * time.Second)
	for {
		if svc.GetLiveSubtitleSnapshot().State.State == livePlaybackStatePlay {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for initial play")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// User pauses playback, then upstream sends EOF triggering reconnect.
	if st, err := svc.ToggleLiveSubtitlePause(info.SessionID); err != nil || st.State != livePlaybackStatePause {
		t.Fatalf("expected paused, got %+v err=%v", st, err)
	}
	mu.Lock()
	firstIngest.ring.Finish("upstream closed")
	mu.Unlock()

	// Wait for reconnect to open second ingest; playback MUST remain paused.
	deadline = time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := ingestCount
		b2 := secondBackend
		mu.Unlock()
		if n >= 2 {
			if b2 != nil && b2.Playing() {
				t.Fatalf("reconnected backend auto-played while user was paused")
			}
			time.Sleep(300 * time.Millisecond)
			snap := svc.GetLiveSubtitleSnapshot()
			if snap.State.State != livePlaybackStatePause {
				t.Fatalf("expected paused state preserved across reconnect, got %+v", snap.State)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for reconnect ingest")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLiveSubtitleFailureExhaustionReleasesResourcesAndPower(t *testing.T) {
	svc := newLiveTestService(t)
	info, err := svc.PlayURL("https://example.test/broken.mp3")
	if err != nil {
		t.Fatal(err)
	}

	ctrl := svc.ensureLiveSubtitles()
	ctrl.retryBackoffs = []time.Duration{5 * time.Millisecond}
	ctrl.ingestFactory = func(_ context.Context, _ liveIngestRequest) (liveaudio.Ingest, error) {
		return nil, errors.New("connection refused")
	}

	if _, err := svc.StartLiveSubtitlePlayback(info.SessionID); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		snap := svc.GetLiveSubtitleSnapshot()
		if snap.State.State == livePlaybackStateFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for failed state, got %+v", snap.State)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Wait briefly for runSession defer cleanup to complete.
	deadline = time.Now().Add(2 * time.Second)
	for svc.ensureSubtitles().hasActiveWork() || ShouldKeepRunning(svc) {
		if time.Now().After(deadline) {
			t.Fatalf("resources leaked after failure exhaustion: hasActiveWork=%v ShouldKeepRunning=%v",
				svc.ensureSubtitles().hasActiveWork(), ShouldKeepRunning(svc))
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestLiveSubtitleStaleStartCannotOverrideNewerSession(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}

	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*5*liveaudio.PlaybackChannels))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return &fakeLiveRecognizer{events: make(chan speech.LiveEvent, 4)}, nil
	}

	// Select A, then before A's StartLiveSubtitlePlayback runs, select & start B.
	infoA, err := svc.PlayURL("https://example.test/stale-a.mp3")
	if err != nil {
		t.Fatal(err)
	}
	infoB, err := svc.PlayURL("https://example.test/fresh-b.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartLiveSubtitlePlayback(infoB.SessionID); err != nil {
		t.Fatalf("Start B: %v", err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	deadline := time.Now().Add(3 * time.Second)
	for svc.GetLiveSubtitleSnapshot().State.State != livePlaybackStatePlay {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for B playing")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Stale start for A must fail with staleSession and leave B untouched.
	if _, err := svc.StartLiveSubtitlePlayback(infoA.SessionID); err == nil {
		t.Fatalf("expected stale start A to be rejected")
	}
	snap := svc.GetLiveSubtitleSnapshot()
	if !snap.State.Active || snap.State.SessionID != infoB.SessionID || snap.State.State != livePlaybackStatePlay {
		t.Fatalf("stale start A disturbed active session B: got %+v", snap.State)
	}

	// Out-of-order public RPCs targeting session A must NOT disturb active session B.
	if err := svc.StopLiveSubtitlePlayback(infoA.SessionID); err != nil {
		t.Fatalf("StopLiveSubtitlePlayback(A): %v", err)
	}
	if st, err := svc.ToggleLiveSubtitlePause(infoA.SessionID); err != nil || st.State != livePlaybackStatePlay {
		t.Fatalf("stale ToggleLiveSubtitlePause(A) disturbed B: st=%+v err=%v", st, err)
	}
	if st, err := svc.JumpLiveSubtitleToLive(infoA.SessionID); err != nil || st.State != livePlaybackStatePlay {
		t.Fatalf("stale JumpLiveSubtitleToLive(A) disturbed B: st=%+v err=%v", st, err)
	}
	snap = svc.GetLiveSubtitleSnapshot()
	if !snap.State.Active || snap.State.SessionID != infoB.SessionID || snap.State.State != livePlaybackStatePlay {
		t.Fatalf("out-of-order RPCs for A disturbed session B: got %+v", snap.State)
	}
}

type blockingFeedErrorRecognizer struct {
	events   chan speech.LiveEvent
	once     sync.Once
	feedHit  chan struct{}
	hitOnce  sync.Once
	finished bool
	mu       sync.Mutex
}

func (r *blockingFeedErrorRecognizer) Feed(uint64, []float32) bool { return true }
func (r *blockingFeedErrorRecognizer) FeedContext(ctx context.Context, _ uint64, _ []float32) bool {
	r.hitOnce.Do(func() { close(r.feedHit) })
	<-ctx.Done()
	return false
}
func (r *blockingFeedErrorRecognizer) Events() <-chan speech.LiveEvent { return r.events }
func (r *blockingFeedErrorRecognizer) Close() error {
	r.once.Do(func() { close(r.events) })
	return nil
}

func TestLiveSubtitleRunningWorkerErrorReleasesActiveWorkAndKeepsPlaying(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.PlayURL("https://example.test/asr-crash.mp3")
	if err != nil {
		t.Fatal(err)
	}

	rec := &blockingFeedErrorRecognizer{
		events:  make(chan speech.LiveEvent, 4),
		feedHit: make(chan struct{}),
	}
	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*5*liveaudio.PlaybackChannels))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return rec, nil
	}

	if _, err := svc.StartLiveSubtitlePlayback(info.SessionID); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	// Wait until feeder is actively blocked inside FeedContext AND playback is playing.
	select {
	case <-rec.feedHit:
	case <-time.After(3 * time.Second):
		t.Fatal("feeder never entered FeedContext")
	}
	deadline := time.Now().Add(3 * time.Second)
	for svc.GetLiveSubtitleSnapshot().State.State != livePlaybackStatePlay {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for playing state")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Running worker emits a runtime error while feeder is blocked in FeedContext.
	rec.events <- speech.LiveEvent{Type: speech.LiveEventError, Err: errors.New("worker crashed")}

	deadline = time.Now().Add(3 * time.Second)
	for {
		snap := svc.GetLiveSubtitleSnapshot()
		if snap.State.ASRStatus == "failed" && !svc.ensureSubtitles().hasActiveWork() {
			if snap.State.State != livePlaybackStatePlay {
				t.Fatalf("expected playback to remain playing after ASR error, got %+v", snap.State)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected ASR error to unblock FeedContext and release hasActiveWork; state=%+v hasActiveWork=%v",
				snap.State, svc.ensureSubtitles().hasActiveWork())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type gracefulEOFRecognizer struct {
	events       chan speech.LiveEvent
	once         sync.Once
	finishCalled chan struct{}
	finishOnce   sync.Once
}

func (r *gracefulEOFRecognizer) Feed(uint64, []float32) bool { return true }
func (r *gracefulEOFRecognizer) FeedContext(_ context.Context, _ uint64, _ []float32) bool {
	return true
}
func (r *gracefulEOFRecognizer) Finish(_ context.Context) error {
	r.finishOnce.Do(func() {
		r.events <- speech.LiveEvent{
			Type:    speech.LiveEventSegment,
			Segment: speech.Segment{StartMs: 4200, EndMs: 5000, Text: "Final flushed sentence."},
		}
		r.events <- speech.LiveEvent{Type: speech.LiveEventDone}
		close(r.finishCalled)
	})
	return nil
}
func (r *gracefulEOFRecognizer) Events() <-chan speech.LiveEvent { return r.events }
func (r *gracefulEOFRecognizer) Close() error {
	r.once.Do(func() { close(r.events) })
	return nil
}

func TestLiveSubtitleNormalEOFFlushesFinalSegment(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.PlayURL("https://example.test/eof-flush.mp3")
	if err != nil {
		t.Fatal(err)
	}

	rec := &gracefulEOFRecognizer{
		events:       make(chan speech.LiveEvent, 8),
		finishCalled: make(chan struct{}),
	}
	var gotFinalCue chan string = make(chan string, 4)

	ctrl := svc.ensureLiveSubtitles()
	ctrl.retryBackoffs = []time.Duration{5 * time.Second}
	ctrl.cuesHook = func(ev LiveSubtitleCuesEvent) {
		for _, c := range ev.Cues {
			if c.Text == "Final flushed sentence." {
				select {
				case gotFinalCue <- c.Text:
				default:
				}
			}
		}
	}
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		// Include 2 trailing frames not divisible by 3 to exercise remainder padding.
		ring.PushStereoFloat32(make([]float32, (liveaudio.PlaybackRate*5+2)*liveaudio.PlaybackChannels))
		ring.Finish("")
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return rec, nil
	}

	if _, err := svc.StartLiveSubtitlePlayback(info.SessionID); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	select {
	case <-rec.finishCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected graceful Finish() called on normal ring EOF")
	}
	select {
	case txt := <-gotFinalCue:
		if txt != "Final flushed sentence." {
			t.Fatalf("unexpected final cue: %q", txt)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("final flushed segment was dropped before delivery")
	}
}

func TestLiveSubtitleReportIdleStopsLateStartedSession(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}
	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*5*liveaudio.PlaybackChannels))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return &fakeLiveRecognizer{events: make(chan speech.LiveEvent)}, nil
	}

	infoB, err := svc.PlayURL("https://example.test/b.mp3")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate MyGo goroutine reordering on Stop: StopLiveSubtitlePlayback(B)
	// runs before StartLiveSubtitlePlayback(B), followed by ReportPlaybackState("idle", B).
	if err := svc.StopLiveSubtitlePlayback(infoB.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartLiveSubtitlePlayback(infoB.SessionID); err != nil {
		t.Fatal(err)
	}
	svc.ReportPlaybackState("idle", infoB.SessionID)

	snap := svc.GetLiveSubtitleSnapshot()
	if snap.State.Active || snap.State.State != livePlaybackStateIdle {
		t.Fatalf("expected ReportPlaybackState(idle, B) to stop late-started live session B, got %+v", snap.State)
	}
	if ShouldKeepRunning(svc) {
		t.Fatalf("expected ShouldKeepRunning=false after stopping late-started session B")
	}
}

func TestDefaultOpenIngestResolvesFFmpegOnRestrictedPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script shim test is unix-only")
	}
	tmpHome := t.TempDir()
	localBin := filepath.Join(tmpHome, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(tmpHome, "ffmpeg-started")
	script := "#!/bin/sh\n: > \"$HOME/ffmpeg-started\"\n"
	if err := os.WriteFile(filepath.Join(localBin, "ffmpeg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tmpHome)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_BIN_HOME", "")

	svc := newLiveTestService(t)
	ctrl := svc.ensureLiveSubtitles()

	for _, rawFfmpegPath := range []string{"", "  ", "ffmpeg", " ~/.local/bin/ffmpeg "} {
		_ = os.Remove(marker)
		ing, err := ctrl.defaultOpenIngest(context.Background(), liveIngestRequest{
			CandidateURL: "https://example.test/live.m3u8",
			IsHLS:        true,
			Tuning:       liveaudio.DefaultTuning(4, 20),
			SpeechCfg:    speech.Config{FfmpegPath: rawFfmpegPath},
		})
		if err != nil {
			t.Fatalf("defaultOpenIngest(FfmpegPath=%q) failed on restricted PATH: %v", rawFfmpegPath, err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			if _, err := os.Stat(marker); err == nil {
				break
			}
			if time.Now().After(deadline) {
				_ = ing.Close()
				t.Fatalf("expected resolved ffmpeg shim to run for FfmpegPath=%q", rawFfmpegPath)
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = ing.Close()
	}
}

func TestTimeshiftSettingsValidationAndUpgradeInheritance(t *testing.T) {
	svc := newLiveTestService(t)
	st := svc.GetSettings()
	if st.TimeshiftEnabled || st.TimeshiftBufferSecs != 60 {
		t.Fatalf("unexpected timeshift defaults: enabled=%v buf=%d", st.TimeshiftEnabled, st.TimeshiftBufferSecs)
	}

	on := true
	buf := 120
	updated, err := svc.UpdateSettings(SettingsPatch{TimeshiftEnabled: &on, TimeshiftBufferSecs: &buf})
	if err != nil {
		t.Fatalf("UpdateSettings timeshift: %v", err)
	}
	if !updated.TimeshiftEnabled || updated.TimeshiftBufferSecs != 120 {
		t.Fatalf("unexpected updated timeshift settings: %+v", updated)
	}

	for _, bad := range []int{10, 29, 121, 300} {
		v := bad
		if _, err := svc.UpdateSettings(SettingsPatch{TimeshiftBufferSecs: &v}); err == nil {
			t.Fatalf("expected error for invalid TimeshiftBufferSecs=%d", bad)
		}
	}

	// Upgrade from pre-timeshift settings with custom LiveSubtitlePauseBufferSecs=90 inherits 90s.
	if err := svc.store.SetMeta("pref_settings", `{"version":1,"liveSubtitlePauseBufferSecs":90}`); err != nil {
		t.Fatal(err)
	}
	if reloaded := loadSettings(svc.store); reloaded.TimeshiftBufferSecs != 90 || reloaded.TimeshiftEnabled {
		t.Fatalf("expected upgrade to inherit 90s buffer and default off, got %+v", reloaded)
	}
}

func TestLiveTimeshiftPurePlaybackSeekHotToggleASRAndResourceLock(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 4
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.PlayURL("https://example.test/timeshift.mp3")
	if err != nil {
		t.Fatalf("PlayURL: %v", err)
	}

	var ingestCalls int
	var ring *liveaudio.SharedRing
	var recStarts int
	var firstFeedSample uint64
	var feedMu sync.Mutex
	var activeRec *fakeLiveRecognizer

	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ingestCalls++
		ring = liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		// 20 seconds of audio with two distinct ICY titles at 0s and 12s.
		ring.PushMeta(icy.Meta{Name: "Radio One", Title: "Early Song"})
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*12*liveaudio.PlaybackChannels))
		ring.PushTitle("Latest News")
		ring.PushStereoFloat32(make([]float32, liveaudio.PlaybackRate*8*liveaudio.PlaybackChannels))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		recStarts++
		rec := &fakeLiveRecognizer{events: make(chan speech.LiveEvent, 16)}
		activeRec = rec
		return &trackingRecognizer{
			fakeLiveRecognizer: rec,
			onFeed: func(start uint64) {
				feedMu.Lock()
				if firstFeedSample == 0 && start > 0 {
					firstFeedSample = start
				}
				feedMu.Unlock()
			},
		}, nil
	}

	snap, err := svc.StartLiveTimeshiftPlayback(info.SessionID)
	if err != nil {
		t.Fatalf("StartLiveTimeshiftPlayback: %v", err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()
	if snap.State.ASREnabled || !snap.State.TimeshiftEnabled || snap.State.TargetDelayMs != 2000 {
		t.Fatalf("unexpected initial timeshift state: %+v", snap.State)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		s := svc.GetLiveSubtitleSnapshot().State
		if s.State == livePlaybackStatePlay {
			if s.PositionMs != 18000 || s.WrittenMs != 20000 || s.OldestMs != 0 {
				t.Fatalf("expected started at 18s/20s, got %+v", s)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for timeshift playing, got %+v", s)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Pure timeshift must NOT start ASR or hold the subtitle resource lock.
	if recStarts != 0 || svc.ensureSubtitles().hasActiveWork() {
		t.Fatalf("pure timeshift must not launch ASR or hold liveActive lock: recStarts=%d activeWork=%v", recStarts, svc.ensureSubtitles().hasActiveWork())
	}

	// Seek back 15s -> position moves to 3s and remains playing.
	seeked, err := svc.SeekLivePlaybackByMs(info.SessionID, -15_000)
	if err != nil {
		t.Fatalf("SeekLivePlaybackByMs: %v", err)
	}
	if seeked.PositionMs != 3000 || seeked.LagMs != 17000 || seeked.State != livePlaybackStatePlay {
		t.Fatalf("unexpected seeked state: %+v", seeked)
	}

	// Pause, then seek to 8s -> must remain paused.
	if st, err := svc.ToggleLiveSubtitlePause(info.SessionID); err != nil || st.State != livePlaybackStatePause {
		t.Fatalf("ToggleLiveSubtitlePause: st=%+v err=%v", st, err)
	}
	seekedPaused, err := svc.SeekLivePlaybackToMs(info.SessionID, 8_000)
	if err != nil {
		t.Fatalf("SeekLivePlaybackToMs while paused: %v", err)
	}
	if seekedPaused.State != livePlaybackStatePause || seekedPaused.PositionMs != 8000 {
		t.Fatalf("seek while paused should stay paused at 8000ms, got %+v", seekedPaused)
	}

	// Hot-enable ASR on the same session: must NOT reopen ingest and must start feeding
	// from the listener's current playback frame (8s = 128,000 samples at 16kHz), not 0s and not skipping ahead of playback.
	hotOn, err := svc.SetLiveASREnabled(info.SessionID, true)
	if err != nil || !hotOn.ASREnabled {
		t.Fatalf("SetLiveASREnabled(true): st=%+v err=%v", hotOn, err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		feedMu.Lock()
		fs := firstFeedSample
		feedMu.Unlock()
		if fs > 0 {
			if fs < 7*liveaudio.ASRRate || fs > 9*liveaudio.ASRRate {
				t.Fatalf("hot-started ASR should align with playback frame (~8s = 128000), got startSample16k=%d", fs)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for hot-started ASR feed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ingestCalls != 1 || recStarts != 1 {
		t.Fatalf("hot-enable ASR must reuse ingest: ingestCalls=%d recStarts=%d", ingestCalls, recStarts)
	}

	// Emit a cue, then hot-disable ASR: must clear cues, release liveActive lock, and keep timeshift alive without reopening ingest.
	activeRec.events <- speech.LiveEvent{Type: speech.LiveEventSegment, Segment: speech.Segment{StartMs: 18000, EndMs: 19500, Text: "Live line"}}
	deadline = time.Now().Add(2 * time.Second)
	for len(svc.GetLiveSubtitleSnapshot().Cues) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for hot-started cue")
		}
		time.Sleep(20 * time.Millisecond)
	}

	hotOff, err := svc.SetLiveASREnabled(info.SessionID, false)
	if err != nil || hotOff.ASREnabled || !hotOff.Active || !hotOff.TimeshiftEnabled {
		t.Fatalf("SetLiveASREnabled(false): st=%+v err=%v", hotOff, err)
	}
	if ingestCalls != 1 {
		t.Fatalf("hot-disable ASR must not reopen ingest, got %d", ingestCalls)
	}
	if svc.ensureSubtitles().hasActiveWork() {
		t.Fatalf("hot-disable ASR must release liveActive lock")
	}
	if got := svc.GetLiveSubtitleSnapshot(); len(got.Cues) != 0 || got.State.ASRStatus != "idle" {
		t.Fatalf("hot-disable ASR must clear cues and reset ASR status, got %+v", got)
	}
}

type trackingRecognizer struct {
	*fakeLiveRecognizer
	onFeed func(startSample16k uint64)
}

func (r *trackingRecognizer) Feed(start uint64, samples []float32) bool {
	if r.onFeed != nil {
		r.onFeed(start)
	}
	return r.fakeLiveRecognizer.Feed(start, samples)
}

func TestLiveTimeshiftFailsFastWithoutFFmpegForHLS(t *testing.T) {
	svc := newLiveTestService(t)
	info, err := svc.PlayURL("https://example.test/live.m3u8")
	if err != nil {
		t.Fatalf("PlayURL: %v", err)
	}
	ctrl := svc.ensureLiveSubtitles()
	attempts := 0
	ctrl.ingestFactory = func(_ context.Context, _ liveIngestRequest) (liveaudio.Ingest, error) {
		attempts++
		return nil, ErrTimeshiftRequiresFFmpeg
	}
	start := time.Now()
	if _, err := svc.StartLiveTimeshiftPlayback(info.SessionID); err != nil {
		t.Fatalf("StartLiveTimeshiftPlayback: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		st := svc.GetLiveSubtitleSnapshot().State
		if st.State == livePlaybackStateFailed {
			if st.Error != ErrTimeshiftRequiresFFmpeg.Error() {
				t.Fatalf("expected error %q, got %q", ErrTimeshiftRequiresFFmpeg.Error(), st.Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for fast ffmpeg failure, got %+v", st)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if attempts != 1 || time.Since(start) > 1500*time.Millisecond {
		t.Fatalf("expected fast fail without backoff retries: attempts=%d elapsed=%v", attempts, time.Since(start))
	}
}
