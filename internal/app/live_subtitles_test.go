package app

import (
	"context"
	"errors"
	"path/filepath"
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
	defer func() { _ = svc.StopLiveSubtitlePlayback() }()

	// Verify speech resource lock marks live ASR as active to block concurrent model removal.
	if err := svc.ensureSubtitles().speechWriteConflict(); err == nil {
		t.Fatalf("expected speechWriteConflict while live subtitle session is active")
	}

	// Wait until delayed player enters playing state.
	deadline := time.Now().Add(3 * time.Second)
	for {
		snap := svc.GetLiveSubtitleSnapshot()
		if snap.State.State == livePlaybackStatePlay {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for playing state, got %+v", snap.State)
		}
		time.Sleep(25 * time.Millisecond)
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
	pausedState, err := svc.ToggleLiveSubtitlePause()
	if err != nil || pausedState.State != livePlaybackStatePause {
		t.Fatalf("expected paused state, got %+v err=%v", pausedState, err)
	}
	resumedState, err := svc.ToggleLiveSubtitlePause()
	if err != nil || resumedState.State != livePlaybackStatePlay {
		t.Fatalf("expected resumed playing state, got %+v err=%v", resumedState, err)
	}

	// Pump playback past frame 0 and stop cleanly.
	if backend != nil {
		backend.pump(liveaudio.PlaybackRate)
	}
	if err := svc.StopLiveSubtitlePlayback(); err != nil {
		t.Fatalf("StopLiveSubtitlePlayback: %v", err)
	}
	if err := svc.ensureSubtitles().speechWriteConflict(); err != nil {
		t.Fatalf("expected speechWriteConflict cleared after stop, got %v", err)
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
	defer func() { _ = svc.StopLiveSubtitlePlayback() }()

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
}
