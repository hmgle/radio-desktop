package liveaudio

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeSineStereo(secs float64, freq float64) []float32 {
	frames := int(math.Round(secs * float64(PlaybackRate)))
	out := make([]float32, frames*PlaybackChannels)
	for i := range frames {
		v := float32(0.25 * math.Sin(2*math.Pi*freq*float64(i)/float64(PlaybackRate)))
		out[i*2] = v
		out[i*2+1] = v
	}
	return out
}

func TestBuildRecordingPathSanitizationAndCollision(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 20, 30, 15, 0, time.Local)
	p1, err := BuildRecordingPath(dir, `BBC: World / News * 24?`, "m4a", now)
	if err != nil {
		t.Fatalf("BuildRecordingPath: %v", err)
	}
	if !strings.HasSuffix(p1, "2026-12-31_203015_BBC_World_News_24.m4a") {
		t.Fatalf("unexpected filename: %s", p1)
	}
	if err := os.WriteFile(p1, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	p2, err := BuildRecordingPath(dir, `BBC: World / News * 24?`, "m4a", now)
	if err != nil {
		t.Fatalf("BuildRecordingPath collision: %v", err)
	}
	if !strings.HasSuffix(p2, "_2.m4a") {
		t.Fatalf("expected _2 suffix on collision, got %s", p2)
	}
}

func TestWAVWriterClipAndCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	finalPath := filepath.Join(dir, "clip.wav")
	w, err := NewWAVWriter(finalPath)
	if err != nil {
		t.Fatalf("NewWAVWriter: %v", err)
	}
	sine := makeSineStereo(1.0, 440)
	if err := w.WriteStereoFloat32(sine); err != nil {
		t.Fatalf("WriteStereoFloat32: %v", err)
	}
	info, err := w.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if info.Format != RecordingFormatWAV || info.DurationMs != 1000 || info.SizeBytes != wavHeaderBytes+int64(PlaybackRate*PlaybackChannels*2) {
		t.Fatalf("unexpected wav info: %+v", info)
	}

	// Simulate crash leaving a .wav.part with zeroed header lengths.
	partPath := filepath.Join(dir, "crashed.wav.part")
	raw := make([]byte, wavHeaderBytes+PlaybackRate*PlaybackChannels*2)
	fillWAVHeader(raw[:wavHeaderBytes], 0)
	if err := os.WriteFile(partPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	recovered, err := RecoverInterruptedRecordings(context.Background(), dir, "", "")
	if err != nil {
		t.Fatalf("RecoverInterruptedRecordings: %v", err)
	}
	if len(recovered) != 1 || filepath.Base(recovered[0]) != "crashed.wav" {
		t.Fatalf("expected crashed.wav recovered, got %v", recovered)
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatalf("part file should be moved after recovery")
	}
}

func TestFFmpegM4AWriterAndFragmentedCrashRecovery(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil || !HasFFmpegAACEncoder(context.Background(), ffmpegPath) {
		t.Skip("ffmpeg with aac encoder not installed")
	}
	dir := t.TempDir()
	finalPath := filepath.Join(dir, "show.m4a")
	w, err := NewFFmpegM4AWriter(ffmpegPath, finalPath, AudioMetadata{Title: "Morning News", StationName: "Test FM"}, nil)
	if err != nil {
		t.Fatalf("NewFFmpegM4AWriter: %v", err)
	}
	if err := w.WriteStereoFloat32(makeSineStereo(2.0, 440)); err != nil {
		t.Fatalf("WriteStereoFloat32: %v", err)
	}
	info, err := w.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if info.Format != RecordingFormatM4A || info.DurationMs != 2000 || info.SizeBytes <= 0 {
		t.Fatalf("unexpected m4a info: %+v", info)
	}

	// Simulate an abrupt crash mid-recording after 5s (>2s frag_duration): .m4a.part must recover playable audio.
	crashFinal := filepath.Join(dir, "interrupted.m4a")
	cw, err := NewFFmpegM4AWriter(ffmpegPath, crashFinal, AudioMetadata{StationName: "Crash FM"}, nil)
	if err != nil {
		t.Fatalf("NewFFmpegM4AWriter crash: %v", err)
	}
	for range 5 {
		if err := cw.WriteStereoFloat32(makeSineStereo(1.0, 520)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	// Kill encoder directly (without closing stdin) to simulate process crash, preserving .part file.
	fw := cw.(*ffmpegM4AWriter)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if st, err := os.Stat(fw.partPath); err == nil && st.Size() >= 4096 {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = fw.cmd.Process.Kill()
	_ = fw.cmd.Wait()
	<-fw.stderrDone

	if st, err := os.Stat(fw.partPath); err != nil || st.Size() == 0 {
		t.Fatalf("expected non-empty fragmented .m4a.part after kill, err=%v", err)
	}
	recovered, err := RecoverInterruptedRecordings(context.Background(), dir, ffmpegPath, "")
	if err != nil {
		t.Fatalf("RecoverInterruptedRecordings: %v", err)
	}
	if len(recovered) != 1 || filepath.Base(recovered[0]) != "interrupted.m4a" {
		t.Fatalf("expected interrupted.m4a recovered, got %v", recovered)
	}
}

func TestLiveRecorderPreRollReconnectOverflowAndDiskGuard(t *testing.T) {
	dir := t.TempDir()
	ring1 := NewSharedRing(SecsToFrames(10))
	// Pre-populate 3s of history before recording starts.
	ring1.PushStereoFloat32(makeSineStereo(3.0, 440))
	startF, snapEnd, preRoll := ring1.CopyRange(SecsToFrames(1), ring1.WrittenFrames()) // 2s pre-roll

	w, err := NewWAVWriter(filepath.Join(dir, "rec.wav"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := StartLiveRecorder(LiveRecorderConfig{
		Writer:          w,
		OutputDir:       dir,
		InitialRing:     ring1,
		StartFrame:      startF,
		SnapshotEnd:     snapEnd,
		PreRollSnapshot: preRoll,
		ReconnectGrace:  2 * time.Second,
		DiskSpaceFunc:   func(string) (uint64, error) { return 10 << 30, nil },
	})
	if err != nil {
		t.Fatalf("StartLiveRecorder: %v", err)
	}

	// Push 1s live, then EOF ring1 and attach ring2 with 1s more audio.
	ring1.PushStereoFloat32(makeSineStereo(1.0, 440))
	time.Sleep(80 * time.Millisecond)
	ring1.Finish("")

	ring2 := NewSharedRing(SecsToFrames(10))
	ring2.PushStereoFloat32(makeSineStereo(1.0, 660))
	rec.AttachRing(ring2)
	time.Sleep(120 * time.Millisecond)

	res := rec.Stop()
	if res.Err != nil {
		t.Fatalf("Stop: %v", res.Err)
	}
	if !res.HadGap {
		t.Fatalf("expected HadGap=true after reconnect")
	}
	// 2s pre-roll + 1s ring1 + 1s ring2 = 4s
	if res.File.DurationMs != 4000 {
		t.Fatalf("expected 4000ms recorded, got %dms", res.File.DurationMs)
	}

	// Verify disk space guard rejects start when free space is below threshold.
	w2, err := NewWAVWriter(filepath.Join(dir, "lowdisk.wav"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartLiveRecorder(LiveRecorderConfig{
		Writer:        w2,
		OutputDir:     dir,
		InitialRing:   ring2,
		MinFreeBytes:  512 << 20,
		DiskSpaceFunc: func(string) (uint64, error) { return 100 << 20, nil },
	}); err != ErrRecordingDiskFull {
		t.Fatalf("expected ErrRecordingDiskFull, got %v", err)
	}

	// Verify large pre-roll (> recorderQueueCap chunks) drains cleanly without false ErrRecordingOverflow.
	ringBig := NewSharedRing(SecsToFrames(12))
	ringBig.PushStereoFloat32(makeSineStereo(10.0, 440))
	sBig, eBig, preBig := ringBig.CopyRange(0, ringBig.WrittenFrames()) // 100 chunks > recorderQueueCap(64)
	wBig, err := NewWAVWriter(filepath.Join(dir, "bigpreroll.wav"))
	if err != nil {
		t.Fatal(err)
	}
	recBig, err := StartLiveRecorder(LiveRecorderConfig{
		Writer:          wBig,
		OutputDir:       dir,
		InitialRing:     ringBig,
		StartFrame:      sBig,
		SnapshotEnd:     eBig,
		PreRollSnapshot: preBig,
		DiskSpaceFunc:   func(string) (uint64, error) { return 10 << 30, nil },
	})
	if err != nil {
		t.Fatalf("StartLiveRecorder big pre-roll: %v", err)
	}
	ringBig.PushStereoFloat32(makeSineStereo(1.0, 440))
	time.Sleep(80 * time.Millisecond)
	resBig := recBig.Stop()
	if resBig.Err != nil || resBig.Warning != "" || resBig.File.DurationMs != 11_000 {
		t.Fatalf("large pre-roll must not false-overflow: res=%+v", resBig)
	}
}
