package app

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/audio"

	"radio-desktop/internal/icy"
	"radio-desktop/internal/liveaudio"
	"radio-desktop/internal/model"
	"radio-desktop/internal/speech"
)

func testStereoPCM(secs int, val float32) []float32 {
	out := make([]float32, secs*liveaudio.PlaybackRate*liveaudio.PlaybackChannels)
	for i := range out {
		out[i] = val
	}
	return out
}

func TestRecordingPreRollPlaybackIsolationPowerLeaseAndOriginSeparation(t *testing.T) {
	svc := newLiveTestService(t)
	recDir := t.TempDir()
	svc.recordingDirOverride = recDir

	rc := svc.ensureRecorder()
	rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
	rc.writerFn = func(_ context.Context, dir, stationName, _ string, _ liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error) {
		p, err := liveaudio.BuildRecordingPath(dir, stationName, liveaudio.RecordingFormatWAV, now)
		if err != nil {
			return nil, err
		}
		return liveaudio.NewWAVWriter(p)
	}

	info, err := svc.PlayURL("https://example.test/rec.mp3")
	if err != nil {
		t.Fatalf("PlayURL: %v", err)
	}

	var ring *liveaudio.SharedRing
	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring = liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushMeta(icy.Meta{Name: "Jazz FM", Title: "Midnight Blue"})
		ring.PushStereoFloat32(testStereoPCM(10, 0.2))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}

	if _, err := svc.StartLiveTimeshiftPlayback(info.SessionID); err != nil {
		t.Fatalf("StartLiveTimeshiftPlayback: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for svc.GetLiveSubtitleSnapshot().State.State != livePlaybackStatePlay {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for live playback")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Start recording with 5s pre-roll.
	st, err := svc.StartRadioRecording(info.SessionID, "preroll", 5)
	if err != nil {
		t.Fatalf("StartRadioRecording: %v", err)
	}
	if !st.Active || st.Status != recordingStateRecording || st.TemporaryLive {
		t.Fatalf("unexpected recording state: %+v", st)
	}

	// Pause playback and rewind 5s: recording must keep running and keep power lease alive!
	if _, err := svc.ToggleLiveSubtitlePause(info.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SeekLivePlaybackByMs(info.SessionID, -5_000); err != nil {
		t.Fatal(err)
	}
	if !ShouldKeepRunning(svc) {
		t.Fatalf("ShouldKeepRunning must stay true while recording even when playback is paused")
	}

	// Push 2s more live audio while playback is paused.
	ring.PushStereoFloat32(testStereoPCM(2, 0.3))
	time.Sleep(150 * time.Millisecond)

	res, err := svc.StopRadioRecording()
	if err != nil {
		t.Fatalf("StopRadioRecording: %v", err)
	}
	if res.Item == nil || res.Item.Origin != model.LocalAudioOriginRecording {
		t.Fatalf("expected registered recording item with origin=recording, got %+v", res.Item)
	}
	// 5s pre-roll + 2s live = 7s recorded regardless of playback pause/rewind.
	if res.DurationMs != 7000 {
		t.Fatalf("expected 7000ms recorded, got %dms", res.DurationMs)
	}

	// Recording must appear in RecordingsList, NOT pollute LocalAudioList (imported).
	imported, err := svc.LocalAudioList(context.Background(), "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(imported) != 0 {
		t.Fatalf("recordings must not pollute imported local audio list, got %d", len(imported))
	}
	recs, err := svc.RecordingsList(context.Background(), "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].ID != res.Item.ID {
		t.Fatalf("expected 1 recording in RecordingsList, got %+v", recs)
	}

	// Save a second clip anchored at the rewound PlaybackFrame (which is at 3s after -5s seek from 8s).
	clipRes, err := svc.SaveRadioClip(info.SessionID, 5)
	if err != nil {
		t.Fatalf("SaveRadioClip: %v", err)
	}
	// PlaybackFrame is at 3s, so requesting 5s before 3s clamps cleanly to [0s, 3s) => 3000ms (NOT 5000ms from live head 12s).
	if clipRes.DurationMs != 3000 || clipRes.Item == nil {
		t.Fatalf("expected clip anchored at rewound playback (3000ms), got %+v", clipRes)
	}

	// Remove from list only -> file stays on disk.
	if err := svc.RecordingRemove(res.Item.ID, false); err != nil {
		t.Fatalf("RecordingRemove(deleteFile=false): %v", err)
	}
	if _, err := os.Stat(res.Path); err != nil {
		t.Fatalf("file should remain on disk when deleteFile=false: %v", err)
	}

	// Remove with deleteFile=true -> both DB row and file removed.
	if err := svc.RecordingRemove(clipRes.Item.ID, true); err != nil {
		t.Fatalf("RecordingRemove(deleteFile=true): %v", err)
	}
	if _, err := os.Stat(clipRes.Path); !os.IsNotExist(err) {
		t.Fatalf("file should be deleted when deleteFile=true, err=%v", err)
	}
}

func TestRecordingTemporaryTakeoverAndGracefulShutdownFinalize(t *testing.T) {
	svc := newLiveTestService(t)
	recDir := t.TempDir()
	svc.recordingDirOverride = recDir

	rc := svc.ensureRecorder()
	rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
	rc.writerFn = func(_ context.Context, dir, stationName, _ string, _ liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error) {
		p, err := liveaudio.BuildRecordingPath(dir, stationName, liveaudio.RecordingFormatWAV, now)
		if err != nil {
			return nil, err
		}
		return liveaudio.NewWAVWriter(p)
	}

	// PlayURL selects radio session, simulating WebView playback (Go live engine NOT started yet).
	info, err := svc.PlayURL("https://example.test/takeover.mp3")
	if err != nil {
		t.Fatalf("PlayURL: %v", err)
	}
	var ring *liveaudio.SharedRing
	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring = liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(testStereoPCM(3, 0.1))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}

	// Start recording without timeshift enabled -> temporary takeover onto Go engine.
	st, err := svc.StartRadioRecording(info.SessionID, "now", 0)
	if err != nil {
		t.Fatalf("StartRadioRecording takeover: %v", err)
	}
	if !st.TemporaryLive || !st.Active || svc.GetSettings().TimeshiftEnabled {
		t.Fatalf("expected temporary takeover without mutating global TimeshiftEnabled, got st=%+v global=%v", st, svc.GetSettings().TimeshiftEnabled)
	}

	// Push 2s live audio then trigger BeginShutdown directly: recording must finalize before ctx cancel.
	ring.PushStereoFloat32(testStereoPCM(2, 0.2))
	time.Sleep(150 * time.Millisecond)

	BeginShutdown(svc)

	entries, err := os.ReadDir(recDir)
	if err != nil {
		t.Fatal(err)
	}
	foundWav := false
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".wav" {
			foundWav = true
		}
	}
	if !foundWav {
		t.Fatalf("expected BeginShutdown to finalize active recording into .wav file, dir entries=%v", entries)
	}
}

func TestRecordingDeleteRejectsRelocatedAndReplacedFiles(t *testing.T) {
	svc := newLiveTestService(t)
	recDir := t.TempDir()
	svc.recordingDirOverride = recDir

	// Create a valid WAV recording file and register as managed recording.
	recPath := filepath.Join(recDir, "show_a.wav")
	w, err := liveaudio.NewWAVWriter(recPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteStereoFloat32(testStereoPCM(1, 0.2)); err != nil {
		t.Fatal(err)
	}
	infoA, err := w.Finish()
	if err != nil {
		t.Fatal(err)
	}
	item, err := svc.ensureRecorder().registerRecordingItem(recPath, "Show A", infoA.Identity)
	if err != nil || item == nil || !item.Managed {
		t.Fatalf("registerRecordingItem: item=%+v err=%v", item, err)
	}

	// Case 1: Relocate recording to an unrelated user file B -> must revoke Managed and refuse deletion of B!
	userFileB := filepath.Join(t.TempDir(), "important_user_audio.wav")
	wB, err := liveaudio.NewWAVWriter(userFileB)
	if err != nil {
		t.Fatal(err)
	}
	_ = wB.WriteStereoFloat32(testStereoPCM(1, 0.1))
	if _, err := wB.Finish(); err != nil {
		t.Fatal(err)
	}
	relocated, err := svc.relocateLocalAudioFile(item.ID, userFileB)
	if err != nil {
		t.Fatalf("relocateLocalAudioFile: %v", err)
	}
	if relocated.Managed {
		t.Fatalf("relocating a recording must clear Managed ownership")
	}
	if err := svc.RecordingRemove(item.ID, true); err != ErrRecordingNotManaged {
		t.Fatalf("expected ErrRecordingNotManaged after relocate, got %v", err)
	}
	if _, err := os.Stat(userFileB); err != nil {
		t.Fatalf("relocated user file B MUST NOT be deleted: %v", err)
	}

	// Case 2: Managed recording whose file on disk was replaced/modified -> refuse deletion & preserve DB row.
	recPath2 := filepath.Join(recDir, "show_c.wav")
	wC, err := liveaudio.NewWAVWriter(recPath2)
	if err != nil {
		t.Fatal(err)
	}
	_ = wC.WriteStereoFloat32(testStereoPCM(1, 0.2))
	infoC, err := wC.Finish()
	if err != nil {
		t.Fatal(err)
	}
	item2, err := svc.ensureRecorder().registerRecordingItem(recPath2, "Show C", infoC.Identity)
	if err != nil {
		t.Fatal(err)
	}
	// External process overwrites recPath2 with different content.
	if err := os.WriteFile(recPath2, []byte("different user content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordingRemove(item2.ID, true); err != ErrLocalAudioChanged {
		t.Fatalf("expected ErrLocalAudioChanged when file replaced on disk, got %v", err)
	}
	if _, err := os.Stat(recPath2); err != nil {
		t.Fatalf("replaced file must NOT be deleted: %v", err)
	}
	if _, err := svc.store.GetLocalAudio(item2.ID); err != nil {
		t.Fatalf("DB row must be preserved when physical delete is refused/fails: %v", err)
	}
}

func TestRecordingStartingCancelledOnStationSwitchAndNoShutdownMainThreadDeadlock(t *testing.T) {
	svc := newLiveTestService(t)
	recDir := t.TempDir()
	svc.recordingDirOverride = recDir

	info, err := svc.PlayURL("https://example.test/start-cancel.mp3")
	if err != nil {
		t.Fatal(err)
	}
	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(testStereoPCM(4, 0.1))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}

	writerEntered := make(chan struct{})
	writerRelease := make(chan struct{})
	rc := svc.ensureRecorder()
	rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
	rc.writerFn = func(ctx context.Context, dir, stationName, _ string, _ liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error) {
		close(writerEntered)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-writerRelease:
			p, err := liveaudio.BuildRecordingPath(dir, stationName, liveaudio.RecordingFormatWAV, now)
			if err != nil {
				return nil, err
			}
			return liveaudio.NewWAVWriter(p)
		}
	}

	startErrCh := make(chan error, 1)
	go func() {
		_, serr := svc.StartRadioRecording(info.SessionID, "now", 0)
		startErrCh <- serr
	}()

	<-writerEntered
	// Switch station while recording is still in starting/openWriter phase.
	if _, err := svc.PlayURL("https://example.test/other.mp3"); err != nil {
		t.Fatal(err)
	}
	close(writerRelease)

	select {
	case serr := <-startErrCh:
		if serr == nil {
			t.Fatalf("expected cancelled/stale error when switching station during starting")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("StartRadioRecording did not exit after station switch")
	}
	if svc.hasActiveRecording() {
		t.Fatalf("no stale recording task may remain active after starting cancellation")
	}

	// Verify BeginShutdown does not invoke OnPowerStateChange (which would deadlock MyGo RunOnMain)
	// and completes cleanly even while a recording is active.
	rc.writerFn = func(_ context.Context, dir, stationName, _ string, _ liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error) {
		p, err := liveaudio.BuildRecordingPath(dir, stationName, liveaudio.RecordingFormatWAV, now)
		if err != nil {
			return nil, err
		}
		return liveaudio.NewWAVWriter(p)
	}
	info2, err := svc.PlayURL("https://example.test/shutdown-safe.mp3")
	if err != nil {
		t.Fatal(err)
	}
	st, err := svc.StartRadioRecording(info2.SessionID, "now", 0)
	if err != nil || !st.Active {
		t.Fatalf("StartRadioRecording: st=%+v err=%v", st, err)
	}

	// Simulate OnWillQuit holding the main thread: any call to OnPowerStateChange during BeginShutdown
	// before it finishes recording stop would deadlock!
	var shutdownEntered atomic.Bool
	svc.OnPowerStateChange = func() {
		if shutdownEntered.Load() && svc.hasActiveRecording() {
			t.Errorf("OnPowerStateChange must NOT be called synchronously from recording shutdown path")
		}
	}
	shutdownEntered.Store(true)
	done := make(chan struct{})
	go func() {
		BeginShutdown(svc)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("BeginShutdown deadlocked or timed out")
	}
}

func TestTwoPhaseTakeoverPreservesPausedStateAndValidSourceRecordings(t *testing.T) {
	svc := newLiveTestService(t)
	svc.recordingDirOverride = t.TempDir()

	// P2-1: "recordings" must be a valid persisted source.
	if err := svc.SetLastSource("recordings"); err != nil {
		t.Fatalf("SetLastSource(recordings) failed: %v", err)
	}

	rc := svc.ensureRecorder()
	rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
	rc.writerFn = func(_ context.Context, dir, stationName, _ string, _ liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error) {
		p, err := liveaudio.BuildRecordingPath(dir, stationName, liveaudio.RecordingFormatWAV, now)
		if err != nil {
			return nil, err
		}
		return liveaudio.NewWAVWriter(p)
	}

	info, err := svc.PlayURL("https://example.test/paused-takeover.mp3")
	if err != nil {
		t.Fatal(err)
	}
	var lastBackend *fakeLiveBackend
	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(testStereoPCM(5, 0.1))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		b := &fakeLiveBackend{dec: dec}
		lastBackend = b
		return b
	}

	// Phase 1 of takeover: Go engine pre-warms with HoldOutput=true -> backend must NOT play yet!
	st, err := svc.StartRadioRecording(info.SessionID, "now", 0)
	if err != nil || !st.TemporaryLive || !st.Active {
		t.Fatalf("StartRadioRecording takeover: st=%+v err=%v", st, err)
	}
	if lastBackend != nil && lastBackend.Playing() {
		t.Fatalf("two-phase takeover must NOT start Go audio output before ConfirmLiveTakeover")
	}

	// Phase 2 of takeover with paused=true: Go engine lifts hold in PAUSED state, never auto-playing!
	if st.TakeoverRunID == 0 {
		t.Fatalf("expected non-zero TakeoverRunID on temporary takeover, got %+v", st)
	}
	// Wrong runID and zero runID must be rejected explicitly.
	if _, err := svc.ConfirmLiveTakeover(info.SessionID, 0, true); err == nil {
		t.Fatalf("expected staleTakeover error for zero runID")
	}
	if _, err := svc.ConfirmLiveTakeover(info.SessionID, st.TakeoverRunID+999, true); err == nil {
		t.Fatalf("expected staleTakeover error for mismatched runID")
	}
	liveSt, err := svc.ConfirmLiveTakeover(info.SessionID, st.TakeoverRunID, true)
	if err != nil {
		t.Fatalf("ConfirmLiveTakeover(paused=true): %v", err)
	}
	// Repeat confirm for the same (sessionID, runID) must be idempotent.
	if _, err := svc.ConfirmLiveTakeover(info.SessionID, st.TakeoverRunID, true); err != nil {
		t.Fatalf("idempotent ConfirmLiveTakeover failed: %v", err)
	}
	if liveSt.PendingTakeover || liveSt.State != livePlaybackStatePause {
		t.Fatalf("expected paused state after ConfirmLiveTakeover(true), got %+v", liveSt)
	}
	if lastBackend != nil && lastBackend.Playing() {
		t.Fatalf("ConfirmLiveTakeover(paused=true) must keep backend paused")
	}
	_, _ = svc.StopRadioRecording()
}

func TestHotToggleASREstablishesDelayAndRestoresTimeshiftDelayOnReconnect(t *testing.T) {
	svc := newLiveTestService(t)
	delay := 8
	if _, err := svc.UpdateSettings(SettingsPatch{LiveSubtitleDelaySecs: &delay}); err != nil {
		t.Fatal(err)
	}
	info, err := svc.PlayURL("https://example.test/hot-asr-delay.mp3")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var rings []*liveaudio.SharedRing
	var tunings []liveaudio.Tuning
	ctrl := svc.ensureLiveSubtitles()
	ctrl.retryBackoffs = []time.Duration{10 * time.Millisecond}
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(testStereoPCM(15, 0.1))
		mu.Lock()
		tunings = append(tunings, req.Tuning)
		rings = append(rings, ring)
		mu.Unlock()
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		return &fakeLiveRecognizer{events: make(chan speech.LiveEvent, 4)}, nil
	}

	if _, err := svc.StartLiveTimeshiftPlayback(info.SessionID); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	deadline := time.Now().Add(3 * time.Second)
	for svc.GetLiveSubtitleSnapshot().State.State != livePlaybackStatePlay {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for timeshift playback")
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Starts at 2s behind 15s = 13s.
	before := svc.GetLiveSubtitleSnapshot().State
	if before.LagMs > 3000 {
		t.Fatalf("expected initial ~2s timeshift lag, got %dms", before.LagMs)
	}

	// Hot-enable ASR (8s target delay): playback must establish >= 7.5s headroom!
	afterOn, err := svc.SetLiveASREnabled(info.SessionID, true)
	if err != nil {
		t.Fatal(err)
	}
	if afterOn.TargetDelayMs != 8000 || afterOn.LagMs < 7500 {
		t.Fatalf("hot-enabling ASR must establish 8s delay headroom, got %+v", afterOn)
	}

	// Hot-disable ASR: delay returns to 2s and a subsequent reconnect must open with 2s tuning (NOT 8s!).
	afterOff, err := svc.SetLiveASREnabled(info.SessionID, false)
	if err != nil {
		t.Fatal(err)
	}
	if afterOff.TargetDelayMs != 2000 {
		t.Fatalf("expected 2000ms target delay after hot-disabling ASR, got %+v", afterOff)
	}

	// Pause so EOF does not wait 8s to drain synthetic tail, then trigger EOF on first ring to force reconnect.
	if _, err := svc.ToggleLiveSubtitlePause(info.SessionID); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	firstRing := rings[0]
	mu.Unlock()
	firstRing.Finish("reconnect")
	deadline = time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(tunings)
		var secondDelay int
		if n >= 2 {
			secondDelay = tunings[1].DelaySecs
		}
		mu.Unlock()
		if n >= 2 {
			if secondDelay != liveaudio.DefaultTimeshiftDelaySecs {
				t.Fatalf("expected reconnect after disabling ASR to use %ds delay, got %ds", liveaudio.DefaultTimeshiftDelaySecs, secondDelay)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for reconnect, len=%d", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFailedTakeoverPreservesWebViewPlaybackAndCleansHeldSession(t *testing.T) {
	svc := newLiveTestService(t)
	svc.recordingDirOverride = t.TempDir()

	info, err := svc.PlayURL("https://example.test/webview-playing.mp3")
	if err != nil {
		t.Fatal(err)
	}
	// WebView reports active playback before recording is attempted.
	svc.ReportPlaybackState("playing", info.SessionID)
	if !PlayingNow(svc) {
		t.Fatalf("expected PlayingNow(svc) == true before recording attempt")
	}

	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(testStereoPCM(3, 0.1))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}

	rc := svc.ensureRecorder()
	rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
	// Fail during openWriter AFTER Go pre-warm has already started.
	rc.writerFn = func(_ context.Context, _, _, _ string, _ liveaudio.AudioMetadata, _ time.Time) (liveaudio.RecordingWriter, error) {
		return nil, errors.New("simulated writer open failure")
	}

	if _, err := svc.StartRadioRecording(info.SessionID, "now", 0); err == nil {
		t.Fatalf("expected StartRadioRecording to fail on writer open error")
	}

	// WebView playback state & Now Playing MUST remain playing (NOT reset to idle)!
	if !PlayingNow(svc) {
		t.Fatalf("PlayingNow(svc) must stay true after failed pending takeover rollback")
	}
	svc.mu.Lock()
	pbState := svc.playbackState
	svc.mu.Unlock()
	if pbState != "playing" {
		t.Fatalf("expected svc.playbackState == playing, got %q", pbState)
	}
	// Held Go session must be completely torn down.
	if ctrl.snapshot().State.Active {
		t.Fatalf("held Go session leaked after failed takeover: %+v", ctrl.snapshot().State)
	}
}

func TestUnconfirmedTakeoverCleanedUpOnStopWithoutTouchingWebView(t *testing.T) {
	svc := newLiveTestService(t)
	svc.recordingDirOverride = t.TempDir()

	info, err := svc.PlayURL("https://example.test/unconfirmed-takeover.mp3")
	if err != nil {
		t.Fatal(err)
	}
	svc.ReportPlaybackState("playing", info.SessionID)

	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(testStereoPCM(3, 0.1))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}

	rc := svc.ensureRecorder()
	rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
	rc.writerFn = func(_ context.Context, dir, stationName, _ string, _ liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error) {
		p, err := liveaudio.BuildRecordingPath(dir, stationName, liveaudio.RecordingFormatWAV, now)
		if err != nil {
			return nil, err
		}
		return liveaudio.NewWAVWriter(p)
	}

	st, err := svc.StartRadioRecording(info.SessionID, "now", 0)
	if err != nil || !st.TemporaryLive || !st.Active {
		t.Fatalf("StartRadioRecording: st=%+v err=%v", st, err)
	}

	// Stop recording WITHOUT ever calling ConfirmLiveTakeover (simulating frontend confirm abort/failure).
	_, _ = svc.StopRadioRecording()

	if ctrl.snapshot().State.Active {
		t.Fatalf("unconfirmed held Go session must be aborted when recording ends")
	}
	if !PlayingNow(svc) {
		t.Fatalf("WebView playback state must remain playing when unconfirmed takeover is aborted")
	}
}

func readWAVSampleAtSec(t *testing.T, wavPath string, sec float64) float32 {
	t.Helper()
	raw, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", wavPath, err)
	}
	frameIdx := int(sec * float64(liveaudio.PlaybackRate))
	byteOff := 44 + frameIdx*liveaudio.PlaybackChannels*2
	if byteOff+2 > len(raw) {
		t.Fatalf("wav %s too short (%d bytes) for %.2fs", wavPath, len(raw), sec)
	}
	v := int16(binary.LittleEndian.Uint16(raw[byteOff : byteOff+2]))
	return float32(v) / 32767.0
}

func TestSlowOpenWriterReconnectPreservesOldRingTailAcrossAllModes(t *testing.T) {
	modes := []struct {
		name         string
		mode         string
		preRollSecs  int
		wantMs       int64
		checkSamples []struct {
			sec  float64
			want float32
		}
	}{
		{
			name:        "preroll",
			mode:        "preroll",
			preRollSecs: 4,
			// 4s pre-click (0.15) + 2s post-click old ring tail (0.35) + 2s new ring (0.55) = 8s
			wantMs: 8000,
			checkSamples: []struct {
				sec  float64
				want float32
			}{
				{0.5, 0.15}, {3.5, 0.15}, {4.5, 0.35}, {5.5, 0.35}, {6.5, 0.55}, {7.5, 0.55},
			},
		},
		{
			name:        "now",
			mode:        "now",
			preRollSecs: 0,
			// 0s pre-click + 2s post-click old ring tail (0.35) + 2s new ring (0.55) = 4s
			wantMs: 4000,
			checkSamples: []struct {
				sec  float64
				want float32
			}{
				{0.5, 0.35}, {1.5, 0.35}, {2.5, 0.55}, {3.5, 0.55},
			},
		},
		{
			name:        "playback",
			mode:        "playback",
			preRollSecs: 0,
			// playback is at 6s (2s behind 8s written) => 2s pre-click (0.15) + 2s tail (0.35) + 2s new ring (0.55) = 6s
			wantMs: 6000,
			checkSamples: []struct {
				sec  float64
				want float32
			}{
				{0.5, 0.15}, {1.5, 0.15}, {2.5, 0.35}, {3.5, 0.35}, {4.5, 0.55}, {5.5, 0.55},
			},
		},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			svc := newLiveTestService(t)
			svc.recordingDirOverride = t.TempDir()

			info, err := svc.PlayURL("https://example.test/slow-writer-reconnect-" + tc.name + ".mp3")
			if err != nil {
				t.Fatal(err)
			}

			var mu sync.Mutex
			var rings []*liveaudio.SharedRing
			ctrl := svc.ensureLiveSubtitles()
			ctrl.retryBackoffs = []time.Duration{10 * time.Millisecond}
			ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
				ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
				mu.Lock()
				idx := len(rings)
				rings = append(rings, ring)
				mu.Unlock()
				if idx == 0 {
					ring.PushStereoFloat32(testStereoPCM(8, 0.15)) // 8s pre-click history (amp 0.15)
				} else {
					ring.PushStereoFloat32(testStereoPCM(2, 0.55)) // 2s post-reconnect audio (amp 0.55)
				}
				return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
			}
			ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
				return &fakeLiveBackend{dec: dec}
			}

			if _, err := svc.StartLiveTimeshiftPlayback(info.SessionID); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

			deadline := time.Now().Add(3 * time.Second)
			for svc.GetLiveSubtitleSnapshot().State.State != livePlaybackStatePlay {
				if time.Now().After(deadline) {
					t.Fatal("timed out waiting for timeshift playback")
				}
				time.Sleep(15 * time.Millisecond)
			}
			// Pause so ring0 EOF triggers immediate reconnect without tail drain wait, keeping PlaybackFrame at 6s.
			if _, err := svc.ToggleLiveSubtitlePause(info.SessionID); err != nil {
				t.Fatal(err)
			}

			rc := svc.ensureRecorder()
			rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
			rc.writerFn = func(_ context.Context, dir, stationName, _ string, _ liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error) {
				// Push 2s of post-click tail PCM (amp 0.35) to ring0 BEFORE disconnecting and completing reconnect!
				mu.Lock()
				r0 := rings[0]
				mu.Unlock()
				r0.PushStereoFloat32(testStereoPCM(2, 0.35))
				r0.Finish("network drop during openWriter")
				dl := time.Now().Add(3 * time.Second)
				for {
					mu.Lock()
					n := len(rings)
					mu.Unlock()
					if n >= 2 {
						break
					}
					if time.Now().After(dl) {
						return nil, errors.New("timed out waiting for reconnect ring")
					}
					time.Sleep(15 * time.Millisecond)
				}
				p, err := liveaudio.BuildRecordingPath(dir, stationName, liveaudio.RecordingFormatWAV, now)
				if err != nil {
					return nil, err
				}
				return liveaudio.NewWAVWriter(p)
			}

			st, err := svc.StartRadioRecording(info.SessionID, tc.mode, tc.preRollSecs)
			if err != nil {
				t.Fatalf("StartRadioRecording(%s): %v", tc.mode, err)
			}
			if st.DurationMs != 0 {
				t.Fatalf("initial DurationMs must be 0, got %d", st.DurationMs)
			}
			if !st.HadGap {
				t.Fatalf("expected HadGap=true when reconnect occurred during openWriter()")
			}

			time.Sleep(200 * time.Millisecond)
			res, err := svc.StopRadioRecording()
			if err != nil {
				t.Fatalf("StopRadioRecording: %v", err)
			}
			if !res.HadGap {
				t.Fatalf("expected final RecordingResult.HadGap=true")
			}
			if res.DurationMs != tc.wantMs {
				t.Fatalf("mode %s: expected %dms recorded, got %dms", tc.mode, tc.wantMs, res.DurationMs)
			}
			for _, chk := range tc.checkSamples {
				got := readWAVSampleAtSec(t, res.Path, chk.sec)
				if math.Abs(float64(got-chk.want)) > 0.02 {
					t.Fatalf("mode %s at %.1fs: got PCM %.3f, want %.3f", tc.mode, chk.sec, got, chk.want)
				}
			}
		})
	}
}

func TestCancelPendingTakeoverNeverStopsNewSessionAndWatchdogCleansUnconfirmed(t *testing.T) {
	svc := newLiveTestService(t)
	svc.recordingDirOverride = t.TempDir()

	rc := svc.ensureRecorder()
	rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
	rc.confirmTimeout = 150 * time.Millisecond
	rc.writerFn = func(_ context.Context, dir, stationName, _ string, _ liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error) {
		p, err := liveaudio.BuildRecordingPath(dir, stationName, liveaudio.RecordingFormatWAV, now)
		if err != nil {
			return nil, err
		}
		return liveaudio.NewWAVWriter(p)
	}

	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(testStereoPCM(3, 0.2))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}

	// 1. Unconfirmed takeover auto-cleans via confirmTimeout watchdog without disturbing WebView.
	infoA, err := svc.PlayURL("https://example.test/watchdog-a.mp3")
	if err != nil {
		t.Fatal(err)
	}
	svc.ReportPlaybackState("playing", infoA.SessionID)
	stA, err := svc.StartRadioRecording(infoA.SessionID, "now", 0)
	if err != nil || !stA.TemporaryLive {
		t.Fatalf("StartRadioRecording A: st=%+v err=%v", stA, err)
	}
	dl := time.Now().Add(2 * time.Second)
	for svc.hasActiveRecording() || ctrl.snapshot().State.Active {
		if time.Now().After(dl) {
			t.Fatalf("watchdog failed to clean up unconfirmed takeover (rec=%v live=%v)", svc.hasActiveRecording(), ctrl.snapshot().State.Active)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !PlayingNow(svc) {
		t.Fatalf("WebView PlayingNow must remain true after unconfirmed takeover watchdog cleanup")
	}

	// 2. Switch to station B, start confirmed recording, then invoke late CancelPendingTakeoverRecording for A:
	// B's active recording MUST NOT be affected!
	rc.confirmTimeout = 10 * time.Second
	infoB, err := svc.PlayURL("https://example.test/station-b.mp3")
	if err != nil {
		t.Fatal(err)
	}
	stB, err := svc.StartRadioRecording(infoB.SessionID, "now", 0)
	if err != nil || !stB.Active {
		t.Fatalf("StartRadioRecording B: st=%+v err=%v", stB, err)
	}
	if _, err := svc.ConfirmLiveTakeover(infoB.SessionID, stB.TakeoverRunID, false); err != nil {
		t.Fatalf("ConfirmLiveTakeover B: %v", err)
	}
	// Stale cancel for session A must be "gone" and not touch B.
	if status, err := svc.CancelPendingTakeoverRecording(infoA.SessionID, stA.TakeoverRunID); err != nil || status != "gone" {
		t.Fatalf("CancelPendingTakeoverRecording stale A: status=%q err=%v", status, err)
	}
	// Cancel for ALREADY-CONFIRMED session B must return "confirmed" (no-op) and NOT stop B's recording!
	if status, err := svc.CancelPendingTakeoverRecording(infoB.SessionID, stB.TakeoverRunID); err != nil || status != "confirmed" {
		t.Fatalf("CancelPendingTakeoverRecording on confirmed B must return confirmed, got status=%q err=%v", status, err)
	}
	if !svc.hasActiveRecording() || svc.GetRecordingState().SessionID != infoB.SessionID {
		t.Fatalf("confirmed B recording must remain active: %+v", svc.GetRecordingState())
	}
	_, _ = svc.StopRadioRecording()

	// 3. Concurrent Confirm vs Cancel on same (sessionID, runID): strictly mutually exclusive under -race.
	infoC, err := svc.PlayURL("https://example.test/station-c.mp3")
	if err != nil {
		t.Fatal(err)
	}
	stC, err := svc.StartRadioRecording(infoC.SessionID, "now", 0)
	if err != nil || !stC.TemporaryLive {
		t.Fatalf("StartRadioRecording C: st=%+v err=%v", stC, err)
	}
	var confirmErr error
	var cancelStatus string
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, confirmErr = svc.ConfirmLiveTakeover(infoC.SessionID, stC.TakeoverRunID, false)
	}()
	go func() {
		defer wg.Done()
		cancelStatus, _ = svc.CancelPendingTakeoverRecording(infoC.SessionID, stC.TakeoverRunID)
	}()
	wg.Wait()
	if confirmErr == nil {
		if cancelStatus != "confirmed" {
			t.Fatalf("when confirm wins, cancel must see confirmed, got %q", cancelStatus)
		}
		if !svc.hasActiveRecording() {
			t.Fatalf("when confirm wins, recording must remain active")
		}
		_, _ = svc.StopRadioRecording()
	} else {
		if cancelStatus != "cancelled" {
			t.Fatalf("when cancel wins, cancel must return cancelled, got %q (confirmErr=%v)", cancelStatus, confirmErr)
		}
		if svc.hasActiveRecording() || ctrl.snapshot().State.Active {
			t.Fatalf("when cancel wins, both recording and held Go session must be stopped")
		}
	}
}

func TestHotEnableASRDuringConnectingAttachesSingleRecognizerAndSeekICYRestores(t *testing.T) {
	svc := newLiveTestService(t)
	info, err := svc.PlayURL("https://example.test/asr-race-icy.mp3")
	if err != nil {
		t.Fatal(err)
	}

	ingestEntered := make(chan struct{})
	ingestRelease := make(chan struct{})
	var recCount atomic.Int32
	var ring *liveaudio.SharedRing
	var lastBackend *fakeLiveBackend

	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		close(ingestEntered)
		<-ingestRelease
		ring = liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		// First 5s have NO ICY metadata; at 5s Track A appears.
		ring.PushStereoFloat32(testStereoPCM(5, 0.1))
		ring.PushTitle("Track A")
		ring.PushStereoFloat32(testStereoPCM(10, 0.1))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		b := &fakeLiveBackend{dec: dec}
		lastBackend = b
		return b
	}
	ctrl.recognizerFactory = func(_ context.Context, _ speech.Config, _ speech.LiveStartOptions) (liveRecognizerHandle, error) {
		recCount.Add(1)
		return &fakeLiveRecognizer{events: make(chan speech.LiveEvent, 4)}, nil
	}

	if _, err := svc.StartLiveTimeshiftPlayback(info.SessionID); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.StopLiveSubtitlePlayback(0) }()

	<-ingestEntered
	// Hot-enable ASR WHILE openIngest is still connecting!
	if _, err := svc.SetLiveASREnabled(info.SessionID, true); err != nil {
		t.Fatalf("SetLiveASREnabled during connecting: %v", err)
	}
	close(ingestRelease)

	dl := time.Now().Add(3 * time.Second)
	for svc.GetLiveSubtitleSnapshot().State.State != livePlaybackStatePlay || recCount.Load() == 0 {
		if time.Now().After(dl) {
			t.Fatalf("timed out waiting for playback+ASR: st=%+v recCount=%d", svc.GetLiveSubtitleSnapshot().State, recCount.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if got := recCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 ASR recognizer attached, got %d", got)
	}

	// Verify ICY title cache clears on seek before 5s and restores "Track A" when playing back into >= 5s.
	if _, err := svc.SeekLivePlaybackToMs(info.SessionID, 7_000); err != nil {
		t.Fatal(err)
	}
	ctrl.mu.Lock()
	titleAt7s := ctrl.lastPublishedMeta.Title
	ctrl.mu.Unlock()
	if titleAt7s != "Track A" {
		t.Fatalf("expected Track A at 7s, got %q", titleAt7s)
	}

	// Seek back to 2s (before first ICY title at 5s): title must clear to "".
	if _, err := svc.SeekLivePlaybackToMs(info.SessionID, 2_000); err != nil {
		t.Fatal(err)
	}
	ctrl.mu.Lock()
	titleAt2s := ctrl.lastPublishedMeta.Title
	ctrl.mu.Unlock()
	if titleAt2s != "" {
		t.Fatalf("expected cleared empty title at 2s, got %q", titleAt2s)
	}

	// Advance playback forward past 5s via Poll (simulating normal playback reaching 5s again):
	// Track A MUST be re-published!
	if lastBackend != nil {
		lastBackend.mu.Lock()
		lastBackend.frames += 4 * liveaudio.PlaybackRate
		lastBackend.mu.Unlock()
	}
	dl = time.Now().Add(2 * time.Second)
	for {
		ctrl.mu.Lock()
		curTitle := ctrl.lastPublishedMeta.Title
		ctrl.mu.Unlock()
		if curTitle == "Track A" {
			break
		}
		if time.Now().After(dl) {
			t.Fatalf("expected Track A to re-publish after playing past 5s, got %q", curTitle)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

type hungTestWriter struct {
	partPath   string
	terminated atomic.Bool
	unblock    chan struct{}
	once       sync.Once
}

func (h *hungTestWriter) Format() string       { return liveaudio.RecordingFormatWAV }
func (h *hungTestWriter) PartPath() string     { return h.partPath }
func (h *hungTestWriter) FinalPath() string    { return "" }
func (h *hungTestWriter) FramesWritten() int64 { return liveaudio.PlaybackRate }
func (h *hungTestWriter) BytesWritten() int64  { return 1024 }
func (h *hungTestWriter) WriteStereoFloat32([]float32) error {
	<-h.unblock
	return liveaudio.ErrRecordingFinalizeSlow
}
func (h *hungTestWriter) Finish() (liveaudio.RecordingFileInfo, error) {
	return h.FinishWithTimeout(15 * time.Second)
}
func (h *hungTestWriter) FinishWithTimeout(_ time.Duration) (liveaudio.RecordingFileInfo, error) {
	<-h.unblock
	return liveaudio.RecordingFileInfo{}, liveaudio.ErrRecordingFinalizeSlow
}
func (h *hungTestWriter) ForceTerminateKeepPart() {
	h.terminated.Store(true)
	h.once.Do(func() { close(h.unblock) })
}
func (h *hungTestWriter) Abort() { h.ForceTerminateKeepPart() }

func TestBeginShutdownBoundedOnHungWriter(t *testing.T) {
	svc := newLiveTestService(t)
	svc.recordingDirOverride = t.TempDir()

	info, err := svc.PlayURL("https://example.test/hung-shutdown.mp3")
	if err != nil {
		t.Fatal(err)
	}
	ctrl := svc.ensureLiveSubtitles()
	ctrl.ingestFactory = func(_ context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
		ring := liveaudio.NewSharedRing(req.Tuning.RingCapacityFrames())
		ring.PushStereoFloat32(testStereoPCM(3, 0.2))
		return &fakeLiveIngest{ring: ring, started: time.Now()}, nil
	}
	ctrl.backendFactory = func(dec audio.Decoder) liveaudio.PlaybackBackend {
		return &fakeLiveBackend{dec: dec}
	}

	hw := &hungTestWriter{partPath: filepath.Join(t.TempDir(), "hung.wav.part"), unblock: make(chan struct{})}
	rc := svc.ensureRecorder()
	rc.diskFn = func(string) (uint64, error) { return 10 << 30, nil }
	rc.shutdownTimeout = 250 * time.Millisecond
	rc.writerFn = func(_ context.Context, _, _, _ string, _ liveaudio.AudioMetadata, _ time.Time) (liveaudio.RecordingWriter, error) {
		return hw, nil
	}

	if _, err := svc.StartRadioRecording(info.SessionID, "now", 0); err != nil {
		t.Fatal(err)
	}
	// Time the FULL BeginShutdown(svc) path end-to-end on a hung encoder.
	start := time.Now()
	BeginShutdown(svc)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("BeginShutdown hung too long on stuck writer: %v", elapsed)
	}
	if !hw.terminated.Load() {
		t.Fatalf("expected ForceTerminateKeepPart to be invoked during BeginShutdown")
	}
}

func TestRegisterRecordingRejectsReplacedOrSymlinkedFileBeforeDBIndex(t *testing.T) {
	svc := newLiveTestService(t)
	recDir := t.TempDir()
	svc.recordingDirOverride = recDir

	// 1. Produce a valid committed WAV recording + identity (simulating scan passed, before DB index).
	recPath := filepath.Join(recDir, "verified_orig.wav")
	w1, err := liveaudio.NewWAVWriter(recPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := w1.WriteStereoFloat32(testStereoPCM(1, 0.2)); err != nil {
		t.Fatal(err)
	}
	info1, err := w1.Finish()
	if err != nil || info1.Identity.SHA256 == "" {
		t.Fatalf("Finish: info=%+v err=%v", info1, err)
	}

	// Replace the file BEFORE registerRecordingItem runs with a different same-size WAV!
	otherPath := filepath.Join(t.TempDir(), "swap_target.wav")
	wOther, err := liveaudio.NewWAVWriter(otherPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := wOther.WriteStereoFloat32(testStereoPCM(1, 0.6)); err != nil {
		t.Fatal(err)
	}
	if _, err := wOther.Finish(); err != nil {
		t.Fatal(err)
	}
	otherRaw, err := os.ReadFile(otherPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recPath, otherRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	if item, err := svc.ensureRecorder().registerRecordingItem(recPath, "Swap FM", info1.Identity); err == nil || item != nil {
		t.Fatalf("expected registerRecordingItem to reject replaced file before DB index, got item=%+v err=%v", item, err)
	}
	recs, err := svc.RecordingsList(context.Background(), "", "", "")
	if err != nil || len(recs) != 0 {
		t.Fatalf("replaced file must NOT be registered in DB: recs=%+v err=%v", recs, err)
	}

	// 2. Replace with a symlink pointing to another valid WAV -> MUST be rejected (no EvalSymlinks bypass)!
	if runtime.GOOS != "windows" {
		_ = os.Remove(recPath)
		if err := os.Symlink(otherPath, recPath); err != nil {
			t.Fatal(err)
		}
		if item, err := svc.ensureRecorder().registerRecordingItem(recPath, "Link FM", info1.Identity); err == nil || item != nil {
			t.Fatalf("expected registerRecordingItem to reject symlinked file, got item=%+v err=%v", item, err)
		}
		recs, err := svc.RecordingsList(context.Background(), "", "", "")
		if err != nil || len(recs) != 0 {
			t.Fatalf("symlinked file must NOT be registered in DB: recs=%+v err=%v", recs, err)
		}
	}

	// 3. Same-size AND SAME-MTIME file swapped BETWEEN VerifyRegularFileIdentity and probeLocalAudioFile:
	// MUST be caught via os.SameFile inode check!
	recPath3 := filepath.Join(recDir, "swap_mid_probe.wav")
	w3, err := liveaudio.NewWAVWriter(recPath3)
	if err != nil {
		t.Fatal(err)
	}
	if err := w3.WriteStereoFloat32(testStereoPCM(1, 0.25)); err != nil {
		t.Fatal(err)
	}
	info3, err := w3.Finish()
	if err != nil {
		t.Fatal(err)
	}
	origStat, err := os.Lstat(recPath3)
	if err != nil {
		t.Fatal(err)
	}
	swapCandidate := filepath.Join(recDir, "swap_same_mtime.tmp")
	if err := os.WriteFile(swapCandidate, otherRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(swapCandidate, origStat.ModTime(), origStat.ModTime()); err != nil {
		t.Fatal(err)
	}
	rc := svc.ensureRecorder()
	rc.afterVerifyHook = func(p string) {
		_ = os.Rename(swapCandidate, p)
	}
	defer func() { rc.afterVerifyHook = nil }()

	if item, err := rc.registerRecordingItem(recPath3, "MidSwap FM", info3.Identity); err == nil || item != nil {
		t.Fatalf("expected os.SameFile to reject same-size+same-mtime swap between verify and probe, got item=%+v err=%v", item, err)
	}
	rc.afterVerifyHook = nil

	// 4. Missing expected SHA must NEVER be granted Managed=true.
	if item, err := rc.registerRecordingItem(otherPath, "NoSHA FM", liveaudio.RecordingIdentity{}); err == nil || item != nil {
		t.Fatalf("expected missing expected SHA to be rejected, got item=%+v err=%v", item, err)
	}
}
