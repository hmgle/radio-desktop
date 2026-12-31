package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/audio"

	"radio-desktop/internal/icy"
	"radio-desktop/internal/liveaudio"
	"radio-desktop/internal/model"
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
