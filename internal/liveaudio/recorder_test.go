package liveaudio

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/audio"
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

func TestRecoveryProtectsThirdPartyFilesInvalidWAVAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	sdir := stagingDirFor(dir)
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Third-party files directly in output dir (empty .part, browser .wav.part, random .part).
	tpEmpty := filepath.Join(dir, "other_download.part")
	tpWav := filepath.Join(dir, "browser_audio.wav.part")
	tpWavBytes := []byte("NOT A WAV FILE - third party download bytes")
	if err := os.WriteFile(tpEmpty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tpWav, tpWavBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. Owned staging WAV with corrupt header must be preserved untouched, not overwritten.
	badStaged := filepath.Join(sdir, "bad-wav.wav.part")
	badPayload := bytes.Repeat([]byte("Z"), wavHeaderBytes+4096)
	if err := os.WriteFile(badStaged, badPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeStagingManifest(badStaged, "bad-wav", RecordingFormatWAV, "Test FM", time.Now()); err != nil {
		t.Fatal(err)
	}

	// 3. Symlink inside staging dir pointing outside must be rejected and target preserved.
	outsideTarget := filepath.Join(t.TempDir(), "victim.wav")
	outsideBytes := make([]byte, wavHeaderBytes+PlaybackRate*PlaybackChannels*2)
	fillWAVHeader(outsideBytes[:wavHeaderBytes], 0)
	if err := os.WriteFile(outsideTarget, outsideBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		linkPart := filepath.Join(sdir, "symlink.wav.part")
		if err := os.Symlink(outsideTarget, linkPart); err != nil {
			t.Fatal(err)
		}
		if err := writeStagingManifest(linkPart, "symlink", RecordingFormatWAV, "Symlink FM", time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	// 4. Legitimate owned staged WAV with valid header -> should recover cleanly.
	goodPart := filepath.Join(sdir, "good-wav.wav.part")
	goodRaw := make([]byte, wavHeaderBytes+PlaybackRate*PlaybackChannels*2)
	fillWAVHeader(goodRaw[:wavHeaderBytes], 0)
	if err := os.WriteFile(goodPart, goodRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeStagingManifest(goodPart, "good-wav", RecordingFormatWAV, "Good FM", time.Date(2026, 12, 31, 10, 0, 0, 0, time.Local)); err != nil {
		t.Fatal(err)
	}

	rep, err := RecoverInterruptedRecordings(context.Background(), dir, "", "")
	if err != nil {
		t.Fatalf("RecoverInterruptedRecordings: %v", err)
	}
	if len(rep.Recovered) != 1 || !strings.Contains(filepath.Base(rep.Recovered[0]), "Good_FM.wav") {
		t.Fatalf("expected only Good_FM.wav recovered, got %+v", rep)
	}
	if len(rep.Failed) != 1 {
		t.Fatalf("expected 1 failed (bad header wav), got %+v", rep)
	}

	// Assert ALL third-party / bad / symlink-target files are byte-for-byte untouched!
	if _, err := os.Stat(tpEmpty); err != nil {
		t.Fatalf("third-party empty .part must NOT be deleted: %v", err)
	}
	if got, err := os.ReadFile(tpWav); err != nil || !bytes.Equal(got, tpWavBytes) {
		t.Fatalf("third-party .wav.part must NOT be modified: err=%v", err)
	}
	if got, err := os.ReadFile(badStaged); err != nil || !bytes.Equal(got, badPayload) {
		t.Fatalf("invalid staged wav must be preserved untouched: err=%v", err)
	}
	if got, err := os.ReadFile(outsideTarget); err != nil || !bytes.Equal(got, outsideBytes) {
		t.Fatalf("symlink target outside staging must NOT be modified: err=%v", err)
	}
}

func TestFFmpegM4AWriterFragmentedRecoveryAndFailurePreservation(t *testing.T) {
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

	// Simulate an abrupt crash mid-recording after 5s (>2s frag_duration).
	cw, err := OpenRecordingWriter(context.Background(), dir, "Crash FM", ffmpegPath, AudioMetadata{StationName: "Crash FM"}, time.Now())
	if err != nil {
		t.Fatalf("OpenRecordingWriter: %v", err)
	}
	for range 5 {
		if err := cw.WriteStereoFloat32(makeSineStereo(1.0, 520)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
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
	fw.ForceTerminateKeepPart()

	// 1. Recovery with missing/broken ffmpeg MUST preserve the original .part + manifest!
	badRep, err := RecoverInterruptedRecordings(context.Background(), dir, "/nonexistent-ffmpeg-binary", "")
	if err != nil {
		t.Fatalf("RecoverInterruptedRecordings(bad ffmpeg): %v", err)
	}
	if len(badRep.Recovered) != 0 || len(badRep.Failed) != 1 {
		t.Fatalf("expected 0 recovered and 1 failed with missing ffmpeg, got %+v", badRep)
	}
	if _, err := os.Stat(fw.partPath); err != nil {
		t.Fatalf("original .m4a.part MUST be preserved after failed recovery: %v", err)
	}

	// 2. Retrying with valid ffmpeg MUST succeed and recover decodable audio!
	okRep, err := RecoverInterruptedRecordings(context.Background(), dir, ffmpegPath, "")
	if err != nil {
		t.Fatalf("RecoverInterruptedRecordings(valid ffmpeg): %v", err)
	}
	if len(okRep.Recovered) != 1 || !strings.Contains(filepath.Base(okRep.Recovered[0]), "Crash_FM.m4a") {
		t.Fatalf("expected Crash_FM.m4a recovered on retry, got %+v", okRep)
	}
	if !verifyDecodableAudio(context.Background(), ffmpegPath, okRep.Recovered[0]) {
		t.Fatalf("recovered m4a failed decodable audio check")
	}
	// Mark indexed just as app layer does after DB registration so manifest is cleaned up.
	MarkRecordingIndexed(okRep.ManifestPaths[okRep.Recovered[0]])

	// 3. Init-only empty/corrupt M4A .part (no audio frames) must NOT report recovered and must be preserved.
	sdir := stagingDirFor(dir)
	stubPart := filepath.Join(sdir, "init-stub.m4a.part")
	if err := os.WriteFile(stubPart, []byte("ftypisom\x00\x00\x02\x00isom"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeStagingManifest(stubPart, "init-stub", RecordingFormatM4A, "Stub FM", time.Now()); err != nil {
		t.Fatal(err)
	}
	stubRep, _ := RecoverInterruptedRecordings(context.Background(), dir, ffmpegPath, "")
	if len(stubRep.Recovered) != 0 || len(stubRep.Failed) != 1 {
		t.Fatalf("init-only stub must fail recovery, got %+v", stubRep)
	}
	if _, err := os.Stat(stubPart); err != nil {
		t.Fatalf("failed stub .part must be preserved rather than deleted")
	}
}

type mockControllableWriter struct {
	mu          sync.Mutex
	failAfterN  int
	writeDelay  time.Duration
	writeCalls  int
	frames      atomic.Int64
	bytes       atomic.Int64
	aborted     bool
	finished    bool
	terminated  bool
	finalPath   string
	partPath    string
	finishErr   error
	finishDelay time.Duration
}

func (m *mockControllableWriter) Format() string       { return RecordingFormatWAV }
func (m *mockControllableWriter) PartPath() string     { return m.partPath }
func (m *mockControllableWriter) FinalPath() string    { return m.finalPath }
func (m *mockControllableWriter) FramesWritten() int64 { return m.frames.Load() }
func (m *mockControllableWriter) BytesWritten() int64  { return m.bytes.Load() }
func (m *mockControllableWriter) WriteStereoFloat32(samples []float32) error {
	if m.writeDelay > 0 {
		time.Sleep(m.writeDelay)
	}
	m.mu.Lock()
	m.writeCalls++
	shouldFail := m.failAfterN > 0 && m.writeCalls >= m.failAfterN
	m.mu.Unlock()
	if shouldFail {
		return errors.New("simulated disk write error")
	}
	f := int64(len(samples) / PlaybackChannels)
	m.frames.Add(f)
	m.bytes.Add(f * PlaybackChannels * 2)
	return nil
}
func (m *mockControllableWriter) Finish() (RecordingFileInfo, error) {
	return m.FinishWithTimeout(defaultFinalizeTimeout)
}
func (m *mockControllableWriter) FinishWithTimeout(_ time.Duration) (RecordingFileInfo, error) {
	if m.finishDelay > 0 {
		time.Sleep(m.finishDelay)
	}
	m.mu.Lock()
	m.finished = true
	m.mu.Unlock()
	if m.finishErr != nil {
		return RecordingFileInfo{}, m.finishErr
	}
	return RecordingFileInfo{Path: m.finalPath, Format: RecordingFormatWAV, DurationMs: FramesToMs(m.frames.Load()), SizeBytes: m.bytes.Load()}, nil
}
func (m *mockControllableWriter) ForceTerminateKeepPart() {
	m.mu.Lock()
	m.terminated = true
	m.mu.Unlock()
}
func (m *mockControllableWriter) Abort() {
	m.mu.Lock()
	m.aborted = true
	m.mu.Unlock()
}

func TestLiveRecorderWriteFailureStopsImmediately(t *testing.T) {
	ring := NewSharedRing(SecsToFrames(10))
	mw := &mockControllableWriter{failAfterN: 3, finalPath: filepath.Join(t.TempDir(), "fail.wav")}
	rec, err := StartLiveRecorder(LiveRecorderConfig{
		Writer:        mw,
		InitialRing:   ring,
		DiskSpaceFunc: func(string) (uint64, error) { return 10 << 30, nil },
	})
	if err != nil {
		t.Fatalf("StartLiveRecorder: %v", err)
	}

	// Feed 10 chunks of 100ms; writer fails on the 3rd chunk and recorder must exit on its own immediately!
	doneFeeding := make(chan struct{})
	go func() {
		defer close(doneFeeding)
		for range 10 {
			ring.PushStereoFloat32(makeSineStereo(0.1, 440))
			time.Sleep(15 * time.Millisecond)
		}
	}()

	select {
	case <-rec.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("recorder did not stop promptly after writer error")
	}
	<-doneFeeding

	res := rec.Result()
	if res.Warning != ErrRecordingWriteFailed.Error() {
		t.Fatalf("expected ErrRecordingWriteFailed warning, got %+v", res)
	}
	// Only 2 chunks (200ms) succeeded before the 3rd failed.
	if res.File.DurationMs != 200 {
		t.Fatalf("expected 200ms saved before write failure, got %dms", res.File.DurationMs)
	}
}

func TestLiveRecorderSlowEncoderWithSmall20msChunksAndLargePreRollNoFalseOverflow(t *testing.T) {
	// Simulates FFmpeg 20ms (~960 frame) real-time chunks arriving while a slow writer drains a 15s pre-roll.
	ring := NewSharedRing(SecsToFrames(20))
	ring.PushStereoFloat32(makeSineStereo(15.0, 440))
	s, e, pre := ring.CopyRange(0, ring.WrittenFrames()) // 150 pre-roll chunks

	// 2ms per 100ms chunk => 300ms to drain pre-roll while 20ms live chunks arrive every 20ms (~15 pushes).
	mw := &mockControllableWriter{writeDelay: 2 * time.Millisecond, finalPath: filepath.Join(t.TempDir(), "slow.wav")}
	rec, err := StartLiveRecorder(LiveRecorderConfig{
		Writer:          mw,
		InitialRing:     ring,
		StartFrame:      s,
		SnapshotEnd:     e,
		PreRollSnapshot: pre,
		DiskSpaceFunc:   func(string) (uint64, error) { return 10 << 30, nil },
	})
	if err != nil {
		t.Fatalf("StartLiveRecorder: %v", err)
	}

	// Push 1s of live audio in realistic 20ms packets (50 pushes).
	packet := makeSineStereo(0.02, 440)
	for range 50 {
		ring.PushStereoFloat32(packet)
		time.Sleep(10 * time.Millisecond)
	}
	res := rec.Stop()
	if res.Err != nil || res.Warning != "" {
		t.Fatalf("unexpected error/warning on slow writer + 20ms chunks: %+v", res)
	}
	if res.File.DurationMs != 16_000 {
		t.Fatalf("expected exact 16000ms recorded, got %dms", res.File.DurationMs)
	}
}

func TestLiveRecorderSilentStallTimeoutSavesAutomatically(t *testing.T) {
	ring := NewSharedRing(SecsToFrames(10))
	ring.PushStereoFloat32(makeSineStereo(1.0, 440))
	s, e, pre := ring.CopyRange(0, ring.WrittenFrames())

	mw := &mockControllableWriter{finalPath: filepath.Join(t.TempDir(), "stall.wav")}
	rec, err := StartLiveRecorder(LiveRecorderConfig{
		Writer:          mw,
		InitialRing:     ring,
		StartFrame:      s,
		SnapshotEnd:     e,
		PreRollSnapshot: pre,
		ReconnectGrace:  250 * time.Millisecond,
		DiskSpaceFunc:   func(string) (uint64, error) { return 10 << 30, nil },
	})
	if err != nil {
		t.Fatalf("StartLiveRecorder: %v", err)
	}
	// Never push more data and never EOF the ring (simulates half-open stalled connection while paused).
	select {
	case <-rec.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("recorder hung on silent stalled ring instead of timing out")
	}
	res := rec.Result()
	if res.Err != nil || res.Warning != ErrRecordingDisconnected.Error() || res.File.DurationMs != 1000 {
		t.Fatalf("expected clean save with ErrRecordingDisconnected after stall, got %+v", res)
	}
}

func TestConcurrentSameSecondClipsNeverOverwriteEachOther(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.Local)
	pcm := makeSineStereo(0.5, 440)

	const n = 5
	paths := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w, err := newStagedWAVWriter(dir, "Same Station", "", now)
			if err != nil {
				errs[idx] = err
				return
			}
			if err := w.WriteStereoFloat32(pcm); err != nil {
				w.Abort()
				errs[idx] = err
				return
			}
			info, err := w.Finish()
			if err != nil {
				errs[idx] = err
				return
			}
			paths[idx] = info.Path
		}(i)
	}
	wg.Wait()

	seen := map[string]bool{}
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("concurrent writer %d failed: %v", i, errs[i])
		}
		if seen[paths[i]] {
			t.Fatalf("duplicate path allocated concurrently: %s", paths[i])
		}
		seen[paths[i]] = true
		if st, err := os.Stat(paths[i]); err != nil || st.Size() <= wavHeaderBytes {
			t.Fatalf("missing or empty committed file %s: err=%v", paths[i], err)
		}
	}
}

func TestLiveRecorderPreRollReconnectAndDiskGuard(t *testing.T) {
	dir := t.TempDir()
	ring1 := NewSharedRing(SecsToFrames(10))
	ring1.PushStereoFloat32(makeSineStereo(3.0, 440))
	startF, snapEnd, preRoll := ring1.CopyRange(SecsToFrames(1), ring1.WrittenFrames()) // 2s pre-roll

	w, err := newStagedWAVWriter(dir, "Rec FM", "", time.Now())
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

	ring1.PushStereoFloat32(makeSineStereo(1.0, 440))
	time.Sleep(80 * time.Millisecond)
	ring1.Finish("")

	ring2 := NewSharedRing(SecsToFrames(10))
	ring2.PushStereoFloat32(makeSineStereo(1.0, 660))
	rec.AttachRing(ring2)
	rec.AttachRing(ring2) // idempotent repeat attach must not double-trigger
	time.Sleep(120 * time.Millisecond)

	res := rec.Stop()
	if res.Err != nil {
		t.Fatalf("Stop: %v", res.Err)
	}
	if !res.HadGap {
		t.Fatalf("expected HadGap=true after reconnect")
	}
	if res.File.DurationMs != 4000 {
		t.Fatalf("expected 4000ms recorded, got %dms", res.File.DurationMs)
	}

	// Verify disk space guard rejects start when free space is below threshold.
	w2, err := newStagedWAVWriter(dir, "Low Disk", "", time.Now())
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
}

func TestFFmpegForceTerminateUnblocksStuckStdinWriteAndPreservesPart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock uses sh")
	}
	dir := t.TempDir()
	// Create a fake "ffmpeg" script that writes non-empty bytes to the output part file
	// and then sleeps forever WITHOUT reading stdin, so stdin.Write blocks once pipe buffer fills.
	script := filepath.Join(dir, "hung-ffmpeg.sh")
	body := "#!/bin/sh\n" +
		"for last do :; done\n" +
		"printf 'PARTIAL-MOOF-DATA' > \"$last\"\n" +
		"sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	w, err := newStagedFFmpegM4AWriter(script, "aac", dir, "Hung FM", "", AudioMetadata{StationName: "Hung FM"}, time.Now(), nil)
	if err != nil {
		t.Fatalf("newStagedFFmpegM4AWriter: %v", err)
	}
	partPath := w.PartPath()
	metaPath := manifestPathFor(partPath)

	// Start a LiveRecorder with 5s of pre-roll (>1 MiB s16le PCM, far larger than 64 KiB Linux pipe buffer)
	// so the writer goroutine blocks inside w.stdin.Write while holding writeMu.
	ring := NewSharedRing(SecsToFrames(10))
	ring.PushStereoFloat32(makeSineStereo(5.0, 440))
	s, e, pre := ring.CopyRange(0, ring.WrittenFrames())

	rec, err := StartLiveRecorder(LiveRecorderConfig{
		Writer:          w,
		OutputDir:       dir,
		InitialRing:     ring,
		StartFrame:      s,
		SnapshotEnd:     e,
		PreRollSnapshot: pre,
		DiskSpaceFunc:   func(string) (uint64, error) { return 10 << 30, nil },
	})
	if err != nil {
		t.Fatalf("StartLiveRecorder: %v", err)
	}
	// Give writer goroutine time to fill the OS pipe buffer and block in stdin.Write.
	time.Sleep(150 * time.Millisecond)

	start := time.Now()
	rec.RequestStopWithDeadline(time.Now().Add(350 * time.Millisecond))
	select {
	case <-rec.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("RequestStopWithDeadline deadlocked on stuck stdin.Write")
	}
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("expected bounded stop within ~350ms, took %v", elapsed)
	}
	res := rec.Result()
	if !errors.Is(res.Err, ErrRecordingFinalizeSlow) {
		t.Fatalf("expected ErrRecordingFinalizeSlow, got %+v", res)
	}
	if raw, err := os.ReadFile(partPath); err != nil || string(raw) != "PARTIAL-MOOF-DATA" {
		t.Fatalf("expected .part payload preserved for crash recovery: raw=%q err=%v", string(raw), err)
	}
	if _, err := os.Stat(metaPath); err != nil {
		t.Fatalf("expected .meta.json manifest to be preserved for crash recovery: %v", err)
	}
}

func TestWAVWriterSyncFailurePreservesPartAndDoesNotCommit(t *testing.T) {
	dir := t.TempDir()
	w, err := newStagedWAVWriter(dir, "Sync Fail FM", "", time.Now())
	if err != nil {
		t.Fatalf("newStagedWAVWriter: %v", err)
	}
	ww := w.(*wavWriter)
	ww.syncFn = func(*os.File) error { return errors.New("simulated EIO on fsync") }

	if err := w.WriteStereoFloat32(makeSineStereo(0.5, 440)); err != nil {
		t.Fatalf("WriteStereoFloat32: %v", err)
	}
	info, err := w.Finish()
	if err == nil || !strings.Contains(err.Error(), "EIO") {
		t.Fatalf("expected sync error from Finish, got info=%+v err=%v", info, err)
	}
	// Staging .part + manifest must remain preserved and no final .wav should be committed in outputDir.
	if _, err := os.Stat(ww.partPath); err != nil {
		t.Fatalf("expected .part preserved on sync error: %v", err)
	}
	if _, err := os.Stat(manifestPathFor(ww.partPath)); err != nil {
		t.Fatalf("expected .meta.json preserved on sync error: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wav") {
			t.Fatalf("final wav must NOT be committed when Sync fails, found %s", e.Name())
		}
	}
}

func TestDelayedPlayerSetTargetDelayReentersBufferingWhenShort(t *testing.T) {
	ring := NewSharedRing(SecsToFrames(30))
	ring.PushStereoFloat32(makeSineStereo(3.0, 440)) // 3s buffered
	tuning := TimeshiftTuning(30)                    // 2s delay
	p := NewDelayedPlayer(ring, tuning, WithBackendFactory(func(dec audio.Decoder) PlaybackBackend {
		return &fakeBackend{dec: dec}
	}))
	defer p.Close()

	st := p.Poll()
	if !st.Playing || st.Buffering {
		t.Fatalf("expected playing at 2s delay with 3s buffered, got %+v", st)
	}
	// Hot-enable ASR (8s target delay) when only 3s has been captured: must re-enter buffering.
	eff := p.SetTargetDelaySecs(8, true, SecsToFrames(2), true)
	if eff != 0 {
		t.Fatalf("expected effectiveFrame=0 when re-entering buffering, got %d", eff)
	}
	st2 := p.Poll()
	if !st2.Buffering || st2.Playing {
		t.Fatalf("expected buffering state until 8s captured, got %+v", st2)
	}
	// Once 6 more seconds arrive (total 9s >= 8s), Poll should resume playing automatically.
	ring.PushStereoFloat32(makeSineStereo(6.0, 440))
	st3 := p.Poll()
	if !st3.Playing || st3.Buffering {
		t.Fatalf("expected playback to start once 8s headroom exists, got %+v", st3)
	}
}

func TestWAVWriterBlockingSyncTimesOutAndPreservesPart(t *testing.T) {
	dir := t.TempDir()
	w, err := newStagedWAVWriter(dir, "Slow Disk FM", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ww := w.(*wavWriter)
	unblockSync := make(chan struct{})
	ww.syncFn = func(*os.File) error {
		<-unblockSync
		return nil
	}
	defer func() {
		close(unblockSync)
		dl := time.Now().Add(2 * time.Second)
		for isStagingPathTracked(ww.partPath) && time.Now().Before(dl) {
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if err := w.WriteStereoFloat32(makeSineStereo(0.5, 440)); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	_, err = w.FinishWithTimeout(150 * time.Millisecond)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrRecordingFinalizeSlow) {
		t.Fatalf("expected ErrRecordingFinalizeSlow on hung Sync, got %v", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("FinishWithTimeout blocked too long: %v", elapsed)
	}
	// Calling ForceTerminateKeepPart directly must also return immediately without blocking.
	fStart := time.Now()
	w.ForceTerminateKeepPart()
	if time.Since(fStart) > 200*time.Millisecond {
		t.Fatalf("ForceTerminateKeepPart blocked: %v", time.Since(fStart))
	}
	if _, err := os.Stat(ww.partPath); err != nil {
		t.Fatalf("expected .part preserved on wav sync timeout: %v", err)
	}
	if _, err := os.Stat(manifestPathFor(ww.partPath)); err != nil {
		t.Fatalf("expected .meta.json preserved on wav sync timeout: %v", err)
	}
}

func TestWriteClipTimesOutOnHungFFmpeg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script mock uses sh")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "hung-clip-ffmpeg.sh")
	body := "#!/bin/sh\n" +
		"for last do :; done\n" +
		"printf 'PARTIAL' > \"$last\"\n" +
		"sleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := newStagedFFmpegM4AWriter(script, "aac", dir, "Hung Clip FM", "", AudioMetadata{StationName: "Hung Clip FM"}, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	partPath := w.PartPath()

	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = WriteClipWithWriter(ctx, w, makeSineStereo(5.0, 440))
	elapsed := time.Since(start)
	if !errors.Is(err, ErrRecordingFinalizeSlow) {
		t.Fatalf("expected ErrRecordingFinalizeSlow on hung clip encoder, got %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("WriteClipWithWriter blocked too long on hung ffmpeg: %v", elapsed)
	}
	dl := time.Now().Add(1 * time.Second)
	for {
		if _, err := os.Stat(partPath); os.IsNotExist(err) {
			break
		}
		if time.Now().After(dl) {
			t.Fatalf("aborted clip staging part should be cleaned up asynchronously")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestWAVWriterCommitLockTimeoutNeverCommitsLate(t *testing.T) {
	dir := t.TempDir()
	w, err := newStagedWAVWriter(dir, "Commit Lock FM", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ww := w.(*wavWriter)
	ww.syncFn = func(*os.File) error { return nil }
	if err := w.WriteStereoFloat32(makeSineStereo(0.5, 440)); err != nil {
		t.Fatal(err)
	}

	// Hold commitFileMu so FinishWithTimeout reaches the commit step and blocks until timeout!
	commitFileMu.Lock()
	_, finErr := w.FinishWithTimeout(120 * time.Millisecond)
	if !errors.Is(finErr, ErrRecordingFinalizeSlow) {
		commitFileMu.Unlock()
		t.Fatalf("expected ErrRecordingFinalizeSlow while commitFileMu held, got %v", finErr)
	}
	// While the background finalize goroutine is still blocked on commitFileMu, staging path stays tracked.
	if !isStagingPathTracked(ww.partPath) {
		commitFileMu.Unlock()
		t.Fatalf("staging path must remain tracked while background finalize goroutine is still alive")
	}
	// Release commitFileMu and allow the late goroutine to unwind.
	commitFileMu.Unlock()

	dl := time.Now().Add(2 * time.Second)
	for isStagingPathTracked(ww.partPath) {
		if time.Now().After(dl) {
			t.Fatalf("staging path should untrack once background finalize goroutine exits")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Verify NO late final .wav was committed AND both .part + .meta.json remain intact for recovery!
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wav") {
			t.Fatalf("timed-out WAV writer committed a late unindexed file: %s", e.Name())
		}
	}
	if _, err := os.Stat(ww.partPath); err != nil {
		t.Fatalf(".part must be preserved after commit timeout: %v", err)
	}
	if _, err := os.Stat(manifestPathFor(ww.partPath)); err != nil {
		t.Fatalf(".meta.json must be preserved after commit timeout: %v", err)
	}

	// Verify startup recovery can cleanly recover the preserved .part!
	rep, err := RecoverInterruptedRecordings(context.Background(), dir, "", "")
	if err != nil || len(rep.Recovered) != 1 {
		t.Fatalf("expected preserved .part to recover cleanly, rep=%+v err=%v", rep, err)
	}
	MarkRecordingIndexed(rep.ManifestPaths[rep.Recovered[0]])
}

func TestWAVWriterPostCASCommitBlockLeavesRecoverablePendingIndex(t *testing.T) {
	dir := t.TempDir()
	w, err := newStagedWAVWriter(dir, "PostCAS Slow FM", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ww := w.(*wavWriter)
	ww.syncFn = func(*os.File) error { return nil }
	if err := w.WriteStereoFloat32(makeSineStereo(0.5, 440)); err != nil {
		t.Fatal(err)
	}

	// Inject a post-CAS commit delay that exceeds FinishWithTimeout's timeout + 250ms grace.
	// Use a 500ms timeout so slower filesystems (e.g. Windows NTFS FlushFileBuffers) reliably
	// complete Sync + SHA-256 and enter testCommitHook before the timeout fires.
	hookEntered := make(chan struct{})
	releaseHook := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseHook) }) }
	defer release()
	testCommitHook = func() {
		close(hookEntered)
		<-releaseHook
	}
	defer func() { testCommitHook = nil }()

	finCh := make(chan error, 1)
	go func() {
		_, ferr := w.FinishWithTimeout(500 * time.Millisecond)
		finCh <- ferr
	}()
	select {
	case <-hookEntered:
	case ferr := <-finCh:
		t.Fatalf("FinishWithTimeout exited before entering post-CAS commit hook: %v", ferr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for post-CAS commit hook")
	}

	// Wait until FinishWithTimeout returns ErrRecordingFinalizeSlow while Link/Rename is still blocked post-CAS.
	select {
	case ferr := <-finCh:
		if !errors.Is(ferr, ErrRecordingFinalizeSlow) {
			t.Fatalf("expected ErrRecordingFinalizeSlow on post-CAS block, got %v", ferr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("FinishWithTimeout did not return within bounded grace")
	}

	// Release slow disk operation: background goroutine completes commit and writes CommittedPath to manifest!
	release()
	dl := time.Now().Add(5 * time.Second)
	for isStagingPathTracked(ww.partPath) {
		if time.Now().After(dl) {
			t.Fatal("background commit goroutine did not exit")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Startup recovery MUST discover the committed file via its pending-index manifest!
	rep, err := RecoverInterruptedRecordings(context.Background(), dir, "", "")
	if err != nil || len(rep.Recovered) != 1 || !strings.Contains(filepath.Base(rep.Recovered[0]), "PostCAS_Slow_FM.wav") {
		t.Fatalf("expected post-CAS committed file to be discoverable via pending-index recovery, rep=%+v err=%v", rep, err)
	}
	metaPath := rep.ManifestPaths[rep.Recovered[0]]
	if metaPath == "" {
		t.Fatalf("expected ManifestPath to be returned for pending-index cleanup")
	}
	// Once DB registration completes, MarkRecordingIndexed cleans up the manifest so subsequent scans are clean.
	MarkRecordingIndexed(metaPath)
	rep2, err := RecoverInterruptedRecordings(context.Background(), dir, "", "")
	if err != nil || len(rep2.Recovered) != 0 || len(rep2.Failed) != 0 {
		t.Fatalf("expected clean recovery scan after MarkRecordingIndexed, rep2=%+v err=%v", rep2, err)
	}
}

func TestManifestWriteFailurePreservesRecoverablePart(t *testing.T) {
	dir := t.TempDir()
	w, err := newStagedWAVWriter(dir, "Manifest Fail FM", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ww := w.(*wavWriter)
	if err := w.WriteStereoFloat32(makeSineStereo(0.5, 440)); err != nil {
		t.Fatal(err)
	}

	testManifestWriteHook = func(string) error {
		return errors.New("simulated ENOSPC on manifest write")
	}
	_, finErr := w.Finish()
	testManifestWriteHook = nil
	if finErr == nil || !strings.Contains(finErr.Error(), "ENOSPC") {
		t.Fatalf("expected manifest write error to propagate from Finish, got %v", finErr)
	}

	// No final .wav should exist in dir, and original .part + manifest must stay intact.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wav") {
			t.Fatalf("unexpected final .wav left after manifest failure: %s", e.Name())
		}
	}
	if _, err := os.Stat(ww.partPath); err != nil {
		t.Fatalf("staging .part must be preserved on manifest failure: %v", err)
	}
	if _, err := os.Stat(manifestPathFor(ww.partPath)); err != nil {
		t.Fatalf("staging .meta.json must be preserved on manifest failure: %v", err)
	}

	// Once disk space recovers, startup recovery cleanly salvages the recording.
	rep, err := RecoverInterruptedRecordings(context.Background(), dir, "", "")
	if err != nil || len(rep.Recovered) != 1 || !strings.Contains(filepath.Base(rep.Recovered[0]), "Manifest_Fail_FM.wav") {
		t.Fatalf("expected recovery after manifest failure, rep=%+v err=%v", rep, err)
	}
	MarkRecordingIndexed(rep.ManifestPaths[rep.Recovered[0]])
}

func TestWALCrashBeforeRenameAndReplacedFileIdentityRejection(t *testing.T) {
	// Case 1: Crash AFTER WAL manifest was written with 0-byte reserved destination, BEFORE os.Rename.
	dir1 := t.TempDir()
	w1, err := newStagedWAVWriter(dir1, "Crash Before Rename", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ww1 := w1.(*wavWriter)
	if err := w1.WriteStereoFloat32(makeSineStereo(0.5, 440)); err != nil {
		t.Fatal(err)
	}
	// Flush WAV header + close without committing so .part is a valid staged WAV.
	ww1.mu.Lock()
	_ = ww1.updateHeaderLocked()
	_ = ww1.closeFile()
	ww1.closed = true
	ww1.mu.Unlock()
	untrackStagingPath(ww1.partPath)

	sz, sha, err := fileSizeAndSHA256(ww1.partPath)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an unrelated 0-byte third-party file sitting at the WAL's intended target path while .part is intact:
	// Recovery MUST preserve the third-party file untouched and recover .part under a new unique filename!
	thirdPartyDest := filepath.Join(dir1, "2026-12-31_120000_Crash_Before_Rename.wav")
	if err := os.WriteFile(thirdPartyDest, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := persistCommitIntentManifest(ww1.partPath, thirdPartyDest, sz, sha); err != nil {
		t.Fatal(err)
	}

	rep1, err := RecoverInterruptedRecordings(context.Background(), dir1, "", "")
	if err != nil || len(rep1.Recovered) != 1 {
		t.Fatalf("expected crash-before-link to recover .part cleanly, rep=%+v err=%v", rep1, err)
	}
	if rep1.Recovered[0] == thirdPartyDest {
		t.Fatalf("recovery must NOT overwrite third-party file %s", thirdPartyDest)
	}
	if stTP, serr := os.Stat(thirdPartyDest); serr != nil || stTP.Size() != 0 {
		t.Fatalf("third-party file must be preserved untouched: st=%v err=%v", stTP, serr)
	}
	if info, serr := os.Stat(rep1.Recovered[0]); serr != nil || info.Size() != sz {
		t.Fatalf("recovered file size mismatch: info=%v err=%v want=%d", info, serr, sz)
	}
	MarkRecordingIndexed(rep1.ManifestPaths[rep1.Recovered[0]])

	// Case 2: Pending-index file is replaced on disk with a DIFFERENT valid WAV of the EXACT SAME SIZE!
	// Recovery MUST reject the tampered file via SHA-256 mismatch and never grant managed ownership.
	dir2 := t.TempDir()
	w2, err := newStagedWAVWriter(dir2, "Original FM", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := w2.WriteStereoFloat32(makeSineStereo(0.5, 440)); err != nil {
		t.Fatal(err)
	}
	info2, err := w2.Finish()
	if err != nil || info2.ManifestPath == "" {
		t.Fatalf("Finish: info=%+v err=%v", info2, err)
	}

	// Build a second valid WAV of identical duration & byte size (880 Hz instead of 440 Hz) and swap it in!
	otherPath := filepath.Join(t.TempDir(), "user_other.wav")
	wOther, err := NewWAVWriter(otherPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := wOther.WriteStereoFloat32(makeSineStereo(0.5, 880)); err != nil {
		t.Fatal(err)
	}
	if _, err := wOther.Finish(); err != nil {
		t.Fatal(err)
	}
	otherBytes, err := os.ReadFile(otherPath)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(otherBytes)) != info2.SizeBytes {
		t.Fatalf("expected identical byte length for strict SHA-256 test: got %d vs %d", len(otherBytes), info2.SizeBytes)
	}
	if err := os.WriteFile(info2.Path, otherBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	rep2, err := RecoverInterruptedRecordings(context.Background(), dir2, "", "")
	if err != nil {
		t.Fatalf("RecoverInterruptedRecordings(replaced): %v", err)
	}
	if len(rep2.Recovered) != 0 || len(rep2.Failed) != 1 {
		t.Fatalf("replaced same-size audio file MUST be rejected by SHA-256 check, got rep=%+v", rep2)
	}
	// Manifest must be preserved (reporting anomaly) and replaced user file untouched.
	if _, err := os.Stat(info2.ManifestPath); err != nil {
		t.Fatalf("pending manifest should be preserved on identity mismatch: %v", err)
	}
	if got, err := os.ReadFile(info2.Path); err != nil || !bytes.Equal(got, otherBytes) {
		t.Fatalf("replaced user file must remain untouched")
	}
}

func TestCommitUniqueFileWALDoesNotFallbackOnLinkError(t *testing.T) {
	dir := t.TempDir()
	w, err := newStagedWAVWriter(dir, "Link Fail FM", "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ww := w.(*wavWriter)
	if err := w.WriteStereoFloat32(makeSineStereo(0.5, 440)); err != nil {
		t.Fatal(err)
	}

	origLink := linkFileFn
	linkFileFn = func(oldname, newname string) error {
		return errors.New("hard link not supported on filesystem")
	}
	_, finErr := w.Finish()
	linkFileFn = origLink

	if finErr == nil || !strings.Contains(finErr.Error(), "hard link not supported") {
		t.Fatalf("expected link error without unsafe fallback, got %v", finErr)
	}
	// No final .wav should exist in dir, and .part + WAL manifest must stay intact.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wav") {
			t.Fatalf("unsafe fallback committed file %s on link error", e.Name())
		}
	}
	if _, err := os.Stat(ww.partPath); err != nil {
		t.Fatalf("staging .part must remain intact on link error: %v", err)
	}
	if _, err := os.Stat(manifestPathFor(ww.partPath)); err != nil {
		t.Fatalf("WAL manifest must remain intact on link error: %v", err)
	}
	// Once os.Link is available again, recovery salvages the recording cleanly.
	rep, err := RecoverInterruptedRecordings(context.Background(), dir, "", "")
	if err != nil || len(rep.Recovered) != 1 {
		t.Fatalf("expected recovery after link error, rep=%+v err=%v", rep, err)
	}
	MarkRecordingIndexed(rep.ManifestPaths[rep.Recovered[0]])
}
