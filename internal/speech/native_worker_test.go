package speech

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == WorkerFlag {
		os.Exit(RunWorkerMain(os.Args[2:]))
	}
	if len(os.Args) >= 2 && os.Args[1] == "--test-fake-worker" {
		switch os.Args[2] {
		case "ok-version":
			_, _ = os.Stdout.WriteString(NativeRuntimeVersion + "\n")
			os.Exit(0)
		case "noisy-ok-version":
			_, _ = os.Stderr.WriteString("mygo: automation: another app listens on /tmp/fake/automation.sock\nwarning: benign stderr\n")
			_, _ = os.Stdout.WriteString(NativeRuntimeVersion + "\n")
			os.Exit(0)
		case "bad-version":
			_, _ = os.Stderr.WriteString("stderr diagnostic detail\n")
			_, _ = os.Stdout.WriteString("1.9.9\n")
			os.Exit(0)
		case "crash":
			_, _ = os.Stderr.WriteString("simulated native SIGABRT in onnxruntime\n")
			os.Exit(134)
		}
	}
	os.Exit(m.Run())
}

func TestSherpaCABIStructLayout(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("64-bit ABI layout assertions")
	}
	if got := unsafe.Sizeof(cSherpaFeatureConfig{}); got != 8 {
		t.Fatalf("cSherpaFeatureConfig size = %d, want 8", got)
	}
	if got := unsafe.Sizeof(cSherpaOfflineSenseVoiceConfig{}); got != 24 {
		t.Fatalf("cSherpaOfflineSenseVoiceConfig size = %d, want 24", got)
	}
	if got := unsafe.Sizeof(cSherpaOfflineQwen3ASRConfig{}); got != 64 {
		t.Fatalf("cSherpaOfflineQwen3ASRConfig size = %d, want 64", got)
	}
	if got := unsafe.Sizeof(cSherpaSileroVadConfig{}); got != 32 {
		t.Fatalf("cSherpaSileroVadConfig size = %d, want 32", got)
	}
	if got := unsafe.Sizeof(cSherpaSpeechSegment{}); got != 24 {
		t.Fatalf("cSherpaSpeechSegment size = %d, want 24", got)
	}
	if got := unsafe.Sizeof(cSherpaOfflineRecognizerResult{}); got != 128 {
		t.Fatalf("cSherpaOfflineRecognizerResult size = %d, want 128", got)
	}
	var rr cSherpaOfflineRecognizerResult
	if got := unsafe.Offsetof(rr.timestamps); got != 8 {
		t.Fatalf("cSherpaOfflineRecognizerResult.timestamps offset = %d, want 8", got)
	}
	if got := unsafe.Offsetof(rr.count); got != 16 {
		t.Fatalf("cSherpaOfflineRecognizerResult.count offset = %d, want 16", got)
	}
	if got := unsafe.Offsetof(rr.tokensArr); got != 32 {
		t.Fatalf("cSherpaOfflineRecognizerResult.tokensArr offset = %d, want 32", got)
	}
	if got := unsafe.Offsetof(rr.event); got != 64 {
		t.Fatalf("cSherpaOfflineRecognizerResult.event offset = %d, want 64", got)
	}
	if got := unsafe.Offsetof(rr.segmentCount); got != 120 {
		t.Fatalf("cSherpaOfflineRecognizerResult.segmentCount offset = %d, want 120", got)
	}
	// Verify field ordering within cSherpaOfflineModelConfig.
	var mc cSherpaOfflineModelConfig
	if unsafe.Offsetof(mc.senseVoice) >= unsafe.Offsetof(mc.qwen3ASR) {
		t.Fatalf("expected senseVoice before qwen3ASR")
	}
	if unsafe.Offsetof(mc.qwen3ASR) >= unsafe.Offsetof(mc.cohereTranscribe) {
		t.Fatalf("expected qwen3ASR before cohereTranscribe")
	}
	if unsafe.Offsetof(mc.tokens) >= unsafe.Offsetof(mc.senseVoice) {
		t.Fatalf("expected tokens before senseVoice")
	}
}

func TestBuildWorkerCommandForMacOSBundleAndFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions test")
	}
	tmp := t.TempDir()
	if real, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = real
	}
	appDir := filepath.Join(tmp, "radio-desktop.app")
	macOSDir := filepath.Join(appDir, "Contents", "MacOS")
	helperDir := filepath.Join(appDir, "Contents", "Resources", "bin")
	if err := os.MkdirAll(macOSDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(helperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainExe := filepath.Join(macOSDir, "radio-desktop")
	if err := os.WriteFile(mainExe, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Without helper binary, macOS falls back to self-exec with WorkerFlag.
	cmd, err := buildWorkerCommandFor("darwin", mainExe, "--check-runtime", "/rt")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != mainExe || len(cmd.Args) != 4 || cmd.Args[1] != WorkerFlag || cmd.Args[2] != "--check-runtime" {
		t.Fatalf("unexpected fallback cmd: path=%q args=%q", cmd.Path, cmd.Args)
	}

	// Non-executable helper must NOT be used.
	helperPath := filepath.Join(helperDir, "radio-speech-worker")
	if err := os.WriteFile(helperPath, []byte("helper"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd, err = buildWorkerCommandFor("darwin", mainExe, "--check-runtime", "/rt")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != mainExe {
		t.Fatalf("non-executable helper must not be selected, got %q", cmd.Path)
	}

	// Executable regular helper inside Contents/Resources/bin MUST be selected on darwin.
	if err := os.Chmod(helperPath, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd, err = buildWorkerCommandFor("darwin", mainExe, "--check-runtime", "/rt")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != helperPath || len(cmd.Args) != 3 || cmd.Args[1] != "--check-runtime" {
		t.Fatalf("expected macOS helper selected, got path=%q args=%q", cmd.Path, cmd.Args)
	}

	// Symlink helper must be rejected (must be regular file sealed inside bundle).
	if err := os.Remove(helperPath); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(tmp, "outside-helper")
	if err := os.WriteFile(outside, []byte("evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, helperPath); err != nil {
		t.Fatal(err)
	}
	cmd, err = buildWorkerCommandFor("darwin", mainExe, "--check-runtime", "/rt")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != mainExe {
		t.Fatalf("symlink helper must be rejected, got %q", cmd.Path)
	}

	// Linux/Windows always use self-exec even if a sibling Resources/bin helper exists.
	cmd, err = buildWorkerCommandFor("linux", mainExe, "--check-runtime", "/rt")
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Path != mainExe || cmd.Args[1] != WorkerFlag {
		t.Fatalf("expected linux self-exec, got path=%q args=%q", cmd.Path, cmd.Args)
	}
}

func TestSetupRuntimeAndPrepareAllAndCrashIsolation(t *testing.T) {
	if err := ensurePlatform(); err != nil {
		t.Skipf("platform unsupported: %v", err)
	}

	modelPayload := []byte("fake-sensevoice-model-bytes")
	vadPayload := []byte("fake-silero-vad-bytes")
	var rawArchive []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sherpa-test.tar.bz2":
			_, _ = w.Write(rawArchive)
		case "/model.onnx":
			_, _ = w.Write(modelPayload)
		case "/vad.onnx":
			_, _ = w.Write(vadPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rawArchive, rtSpec := testRuntimeFixture(t, srv.URL+"/sherpa-test.tar.bz2")

	// Override worker probe subprocess to return NativeRuntimeVersion without loading fake .so bytes.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prevFactory := workerCommandFactory
	t.Cleanup(func() { workerCommandFactory = prevFactory })

	probeMode := "ok-version"
	workerCommandFactory = func(args ...string) (*exec.Cmd, error) {
		return exec.Command(exe, "--test-fake-worker", probeMode), nil
	}

	mgr := NewManager()
	mgr.runtimeManifest = map[string]RuntimeSpec{
		CurrentPlatformLabel(): rtSpec,
	}
	mgr.manifest = []ModelSpec{
		{
			ID:      DefaultModelID,
			License: "MIT",
			Files: []ModelFile{
				{Path: "model.int8.onnx", URL: srv.URL + "/model.onnx", Size: int64(len(modelPayload)), SHA256: sha256Hex(modelPayload)},
			},
		},
		{
			ID:      VADModelID,
			License: "MIT",
			Files: []ModelFile{
				{Path: "silero_vad.onnx", URL: srv.URL + "/vad.onnx", Size: int64(len(vadPayload)), SHA256: sha256Hex(vadPayload)},
			},
		},
	}

	dataDir := t.TempDir()
	// Leave a pre-existing legacy Python venv directory untouched to prove L1 preserves it.
	legacyDir := filepath.Join(RootDir(dataDir), "runtime-2.0.1-v1")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyMarker := filepath.Join(legacyDir, "keep-me")
	if err := os.WriteFile(legacyMarker, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := Config{DataDir: dataDir, Model: DefaultModelID}
	var progressEvents []TaskProgress
	if err := mgr.PrepareAll(context.Background(), cfg, DefaultModelID, func(p TaskProgress) {
		progressEvents = append(progressEvents, p)
	}); err != nil {
		t.Fatalf("PrepareAll: %v", err)
	}
	if len(progressEvents) == 0 {
		t.Fatalf("expected progress events from PrepareAll")
	}
	for _, p := range progressEvents {
		if p.Kind != "prepare" {
			t.Fatalf("expected Kind=prepare, got %q", p.Kind)
		}
	}
	// Legacy venv must still exist untouched.
	if _, err := os.Stat(legacyMarker); err != nil {
		t.Fatalf("expected legacy runtime-2.0.1-v1 preserved, got %v", err)
	}

	// Verify Doctor sees both RuntimeOK and ModelOK.
	doc := mgr.Doctor(context.Background(), cfg)
	if !doc.RuntimeOK || !doc.ModelOK {
		t.Fatalf("expected RuntimeOK and ModelOK after PrepareAll, got %+v", doc)
	}

	// Simulated native crash during probe must NOT crash parent and must report ErrRuntime with stderr.
	probeMode = "crash"
	docCrash := mgr.Doctor(context.Background(), cfg)
	if docCrash.RuntimeOK || !strings.Contains(docCrash.RuntimeDetail, "simulated native SIGABRT") {
		t.Fatalf("expected isolated crash diagnostic, got %+v", docCrash)
	}
	if err := mgr.checkRuntime(context.Background(), cfg, false); !errors.Is(err, ErrRuntime) {
		t.Fatalf("expected ErrRuntime on worker crash, got %v", err)
	}

	// Simulated unexpected version from worker must fail with ErrRuntime and preserve stderr detail.
	probeMode = "bad-version"
	if err := mgr.checkRuntime(context.Background(), cfg, false); !errors.Is(err, ErrRuntime) || !strings.Contains(err.Error(), "stderr diagnostic detail") {
		t.Fatalf("expected ErrRuntime with stderr detail on version mismatch, got %v", err)
	}

	// Benign third-party warnings on stderr must NOT break version check when stdout is valid.
	probeMode = "noisy-ok-version"
	if err := mgr.checkRuntime(context.Background(), cfg, false); err != nil {
		t.Fatalf("expected stderr warnings to be ignored when stdout version matches, got %v", err)
	}
}

func TestBuildWorkerCommandFiltersMygoAutomationEnv(t *testing.T) {
	t.Setenv("MYGO_AUTOMATION", "/tmp/radio-e2e/automation.sock")
	t.Setenv("RADIO_WORKER_ENV_KEEP", "preserved")

	cmd, err := buildWorkerCommandFor("linux", "/usr/bin/radio-desktop", "--check-runtime", "/rt")
	if err != nil {
		t.Fatal(err)
	}
	var sawKeep bool
	for _, kv := range cmd.Env {
		if strings.HasPrefix(strings.ToUpper(kv), "MYGO_AUTOMATION=") {
			t.Fatalf("expected MYGO_AUTOMATION filtered from worker env, found %q", kv)
		}
		if kv == "RADIO_WORKER_ENV_KEEP=preserved" {
			sawKeep = true
		}
	}
	if !sawKeep {
		t.Fatalf("expected unrelated env vars preserved in worker env")
	}

	// Also verify chunks command inherits sanitized env.
	prevFactory := workerCommandFactory
	t.Cleanup(func() { workerCommandFactory = prevFactory })
	workerCommandFactory = func(args ...string) (*exec.Cmd, error) {
		return buildWorkerCommandFor("linux", "/usr/bin/radio-desktop", args...)
	}
	chunksCmd, err := workerCommand(Config{DataDir: t.TempDir(), Model: DefaultModelID})
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range chunksCmd.Env {
		if strings.HasPrefix(strings.ToUpper(kv), "MYGO_AUTOMATION=") {
			t.Fatalf("expected MYGO_AUTOMATION filtered from chunks worker env, found %q", kv)
		}
	}
}

// TestLiveNativeModelsEndToEnd verifies real sherpa-onnx v2.0.1 C API loading
// and inference across SenseVoice, SenseVoice-Yue, Qwen3-ASR, and Silero VAD
// when RADIO_SPEECH_E2E_AUDIO and RADIO_SPEECH_E2E_MODELS_DIR are set.
func TestLiveNativeModelsEndToEnd(t *testing.T) {
	audioPath := os.Getenv("RADIO_SPEECH_E2E_AUDIO")
	modelsSrc := os.Getenv("RADIO_SPEECH_E2E_MODELS_DIR")
	if audioPath == "" || modelsSrc == "" {
		t.Skip("set RADIO_SPEECH_E2E_AUDIO and RADIO_SPEECH_E2E_MODELS_DIR to run live native model test")
	}

	dataDir := t.TempDir()
	speechRoot := RootDir(dataDir)
	if err := os.MkdirAll(speechRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(modelsSrc, filepath.Join(speechRoot, "models")); err != nil {
		t.Fatal(err)
	}
	rtSrc := os.Getenv("RADIO_SPEECH_E2E_RUNTIME_DIR")
	if rtSrc != "" {
		if err := os.Symlink(rtSrc, RuntimeDir(dataDir)); err != nil {
			t.Fatal(err)
		}
	}

	ctx := context.Background()
	mgr := NewManager()
	if rtSrc != "" {
		// External runtime symlink must be read-only verified; never invoke
		// SetupRuntime which could write into or mutate the caller's directory.
		if err := mgr.checkRuntime(ctx, Config{DataDir: dataDir}, false); err != nil {
			t.Fatalf("verify external runtime %q: %v", rtSrc, err)
		}
	} else {
		if err := mgr.SetupRuntime(ctx, Config{DataDir: dataDir}, nil); err != nil {
			t.Fatalf("SetupRuntime live: %v", err)
		}
	}

	cases := []struct {
		model string
		lang  string
	}{
		{"sensevoice-small-int8", "en"},
		{"sensevoice-small-yue-int8", "yue"},
		{"qwen3-asr-0.6b-int8", "auto"},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			cfg := Config{
				DataDir:        dataDir,
				Model:          tc.model,
				Language:       tc.lang,
				Threads:        4,
				MaxSegmentSecs: 8,
			}
			doc := mgr.Doctor(ctx, cfg)
			if !doc.Ready {
				t.Fatalf("Doctor not ready for %s: %+v", tc.model, doc)
			}
			chunk, err := DecodeChunk(ctx, cfg, audioPath, 0, 8000)
			if err != nil {
				t.Fatalf("DecodeChunk: %v", err)
			}
			defer chunk.Close()

			rec, err := StartChunkRecognizer(ctx, cfg, mgr)
			if err != nil {
				t.Fatalf("StartChunkRecognizer: %v", err)
			}
			defer rec.Close()

			var segs []Segment
			if err := rec.Recognize(ctx, chunk, func(s Segment) error {
				segs = append(segs, s)
				return nil
			}); err != nil {
				t.Fatalf("Recognize: %v", err)
			}
			if len(segs) == 0 {
				t.Fatalf("expected at least 1 recognized segment for %s", tc.model)
			}
			for _, s := range segs {
				t.Logf("%s [%d..%d ms] %s", tc.model, s.StartMs, s.EndMs, s.Text)
			}
		})
	}
}

func TestNativeDecodeSamplesReturnsErrorOnNilStreamOrResult(t *testing.T) {
	samples := []float32{0.1, -0.1, 0.2, -0.2}

	// Zero stream pointer must return an error, never silent empty text.
	engZeroStream := &nativeEngine{
		recognizer: 1,
		api: &sherpaNativeAPI{
			createOfflineStream: func(uintptr) uintptr { return 0 },
		},
	}
	if _, err := engZeroStream.decodeSamples(samples); err == nil {
		t.Fatalf("expected error when createOfflineStream returns 0")
	}

	// Nil recognizer result must return an error and still destroy the stream.
	destroyedStream := false
	engNilResult := &nativeEngine{
		recognizer: 1,
		api: &sherpaNativeAPI{
			createOfflineStream:    func(uintptr) uintptr { return 42 },
			destroyOfflineStream:   func(s uintptr) { destroyedStream = (s == 42) },
			acceptWaveformOffline:  func(uintptr, int32, *float32, int32) {},
			decodeOfflineStream:    func(uintptr, uintptr) {},
			getOfflineStreamResult: func(uintptr) *cSherpaOfflineRecognizerResult { return nil },
		},
	}
	if _, err := engNilResult.decodeSamples(samples); err == nil {
		t.Fatalf("expected error when getOfflineStreamResult returns nil")
	}
	if !destroyedStream {
		t.Fatalf("expected offline stream destroyed on nil result error")
	}

	// Valid result returns trimmed text and cleans up both stream and result.
	rawText := append([]byte("  hello world \n"), 0)
	destroyedStream = false
	destroyedResult := false
	engOK := &nativeEngine{
		recognizer: 1,
		api: &sherpaNativeAPI{
			createOfflineStream:   func(uintptr) uintptr { return 77 },
			destroyOfflineStream:  func(s uintptr) { destroyedStream = (s == 77) },
			acceptWaveformOffline: func(uintptr, int32, *float32, int32) {},
			decodeOfflineStream:   func(uintptr, uintptr) {},
			getOfflineStreamResult: func(uintptr) *cSherpaOfflineRecognizerResult {
				return &cSherpaOfflineRecognizerResult{text: &rawText[0]}
			},
			destroyOfflineRecognizerResult: func(*cSherpaOfflineRecognizerResult) { destroyedResult = true },
		},
	}
	got, err := engOK.decodeSamples(samples)
	if err != nil {
		t.Fatalf("unexpected decodeSamples error: %v", err)
	}
	if got.text != "hello world" {
		t.Fatalf("decodeSamples text = %q, want %q", got.text, "hello world")
	}
	if !destroyedStream || !destroyedResult {
		t.Fatalf("expected cleanup: stream=%v result=%v", destroyedStream, destroyedResult)
	}
}

func writeFloat32PCM(t *testing.T, samples []float32) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "chunk.pcm")
	buf := make([]byte, len(samples)*4)
	for i, v := range samples {
		binary.LittleEndian.PutUint32(buf[i*4:i*4+4], math.Float32bits(v))
	}
	if err := os.WriteFile(p, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProcessPCMFileFiltersPunctuationSkipsAllZeroAndHandlesShortTail(t *testing.T) {
	// 16000 samples (1.0s) + 100 samples (<32ms short tail) to also cover tail padding.
	pcm := make([]float32, nativeSampleRate+100)
	pcm[100] = 0.25

	zeroSeg := make([]float32, 3200) // 200ms pure silence
	punctSeg := make([]float32, 3200)
	punctSeg[0] = 0.2
	shortSpeechSeg := make([]float32, 3200)
	shortSpeechSeg[0] = 0.3

	type fakeSeg struct {
		start   int64
		samples []float32
	}
	queued := []fakeSeg{
		{start: 0, samples: zeroSeg},
		{start: 3200, samples: punctSeg},
		{start: 6400, samples: shortSpeechSeg},
	}
	flushed := false
	decodeCalls := 0
	outputs := []string{"。？！", "嗯"}
	var cStrs [][]byte

	eng := &nativeEngine{
		recognizer: 1,
		vad:        1,
		api: &sherpaNativeAPI{
			vadAcceptWaveform: func(uintptr, *float32, int32) {},
			vadFlush:          func(uintptr) { flushed = true },
			vadEmpty: func(uintptr) int32 {
				if !flushed || len(queued) == 0 {
					return 1
				}
				return 0
			},
			vadFront: func(uintptr) *cSherpaSpeechSegment {
				q := queued[0]
				return &cSherpaSpeechSegment{
					start:   q.start,
					samples: &q.samples[0],
					n:       int32(len(q.samples)),
				}
			},
			vadPop:               func(uintptr) { queued = queued[1:] },
			destroySpeechSegment: func(*cSherpaSpeechSegment) {},
			createOfflineStream:  func(uintptr) uintptr { return 1 },
			destroyOfflineStream: func(uintptr) {},
			acceptWaveformOffline: func(uintptr, int32, *float32, int32) {
				decodeCalls++
			},
			decodeOfflineStream: func(uintptr, uintptr) {},
			getOfflineStreamResult: func(uintptr) *cSherpaOfflineRecognizerResult {
				txt := outputs[decodeCalls-1]
				b := append([]byte(txt), 0)
				cStrs = append(cStrs, b)
				return &cSherpaOfflineRecognizerResult{text: &b[0]}
			},
			destroyOfflineRecognizerResult: func(*cSherpaOfflineRecognizerResult) {},
		},
	}

	var events []workerEvent
	err := processPCMFile(eng, writeFloat32PCM(t, pcm), nil, nil, func(ev workerEvent) error {
		events = append(events, ev)
		return nil
	})
	if err != nil {
		t.Fatalf("processPCMFile: %v", err)
	}
	_ = cStrs
	// All-zero segment must not invoke offline recognizer at all.
	if decodeCalls != 2 {
		t.Fatalf("decodeCalls = %d, want 2 (all-zero slice must be skipped)", decodeCalls)
	}
	var segs []workerEvent
	for _, ev := range events {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
	}
	if len(segs) != 1 || segs[0].Text != "嗯" || segs[0].StartMs != 400 || segs[0].EndMs != 600 {
		t.Fatalf("unexpected emitted segments: %+v", segs)
	}
}

func TestProcessPCMFileSplitsLongSegmentByTokenTimestamps(t *testing.T) {
	// 12s single VAD segment inside a 12s PCM chunk with maxSegSecs=6.
	pcm := make([]float32, 12*nativeSampleRate)
	pcm[0] = 0.2

	longSeg := make([]float32, 12*nativeSampleRate)
	longSeg[0] = 0.25

	tokStrings := []string{"First", " part", ".", " Second", " part", "."}
	tokBytes := make([][]byte, len(tokStrings))
	tokPtrs := make([]*byte, len(tokStrings))
	for i, s := range tokStrings {
		b := append([]byte(s), 0)
		tokBytes[i] = b
		tokPtrs[i] = &b[0]
	}
	fullText := append([]byte("First part. Second part."), 0)
	ts := []float32{0.2, 2.0, 4.5, 6.2, 8.5, 11.4}

	flushed := false
	emittedVAD := false
	eng := &nativeEngine{
		recognizer: 1,
		vad:        1,
		maxSegSecs: 6,
		api: &sherpaNativeAPI{
			vadAcceptWaveform: func(uintptr, *float32, int32) {},
			vadFlush:          func(uintptr) { flushed = true },
			vadEmpty: func(uintptr) int32 {
				if !flushed || emittedVAD {
					return 1
				}
				return 0
			},
			vadFront: func(uintptr) *cSherpaSpeechSegment {
				return &cSherpaSpeechSegment{
					start:   0,
					samples: &longSeg[0],
					n:       int32(len(longSeg)),
				}
			},
			vadPop:                func(uintptr) { emittedVAD = true },
			destroySpeechSegment:  func(*cSherpaSpeechSegment) {},
			createOfflineStream:   func(uintptr) uintptr { return 1 },
			destroyOfflineStream:  func(uintptr) {},
			acceptWaveformOffline: func(uintptr, int32, *float32, int32) {},
			decodeOfflineStream:   func(uintptr, uintptr) {},
			getOfflineStreamResult: func(uintptr) *cSherpaOfflineRecognizerResult {
				return &cSherpaOfflineRecognizerResult{
					text:       &fullText[0],
					timestamps: &ts[0],
					count:      int32(len(tokStrings)),
					tokensArr:  &tokPtrs[0],
				}
			},
			destroyOfflineRecognizerResult: func(*cSherpaOfflineRecognizerResult) {},
		},
	}

	var segs []workerEvent
	err := processPCMFile(eng, writeFloat32PCM(t, pcm), nil, nil, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("processPCMFile: %v", err)
	}
	if len(segs) != 2 || segs[0].Text != "First part." || segs[1].Text != "Second part." {
		t.Fatalf("expected 2 split segments, got %+v", segs)
	}
	for i, s := range segs {
		if s.EndMs-s.StartMs > 6_000 {
			t.Fatalf("seg[%d] duration %dms exceeds 6000ms: %+v", i, s.EndMs-s.StartMs, s)
		}
	}
}

func TestProcessPCMFileAppliesVADContextPaddingWithoutOverlapOrClipLeak(t *testing.T) {
	// 8s PCM (+100 samples to also test 512-frame EOF zero-pad clamping) filled
	// with distinct position-coded samples, except [5.0s..5.5s] set to all-zero.
	pcm := make([]float32, 8*nativeSampleRate+100)
	for i := range pcm {
		pcm[i] = float32(i+1) * 1e-6
	}
	// Make [5.0s..5.5s] genuinely all-zero inside pcm so post-clip zero check skips it.
	for i := 80000; i < 88000; i++ {
		pcm[i] = 0
	}

	makeCore := func(start, length int) []float32 {
		out := make([]float32, length)
		for i := range out {
			if start+i < len(pcm) {
				out[i] = pcm[start+i]
			}
		}
		return out
	}

	type fakeSeg struct {
		start   int64
		samples []float32
	}
	// 1) Before clipLo [0.1s..0.8s] -> excluded (never pulled in by padding).
	// 2) Inside clip [2.0s..3.0s] (32000..48000) followed by a SHORT 76ms gap (< 250ms pad!)
	//    to seg 3 [3.076s..3.8s] (49216..60800): midpoint = 48000 + (49216-48000)/2 = 48608 (3038ms).
	//    Seg 2 -> [28000..48608) (1750..3038ms), Seg 3 -> [48608..64800) (3038..4050ms). ZERO overlap!
	// 4) All-zero segment [5.0s..5.5s] (80000..88000) -> skipped!
	// 5) Straddles clipHi=6.0s [5.9s..6.2s] -> clipped to [5.9s..6.0s], left padded to 5.65s (90400), right clamped at clipHi (96000).
	queued := []fakeSeg{
		{start: 1600, samples: makeCore(1600, 11200)},
		{start: 32000, samples: makeCore(32000, 16000)},
		{start: 49216, samples: makeCore(49216, 11584)},
		{start: 80000, samples: make([]float32, 8000)},
		{start: 94400, samples: makeCore(94400, 4800)},
	}

	flushed := false
	var decodedLens []int
	var decodedFirsts []float32
	var cStrs [][]byte

	eng := &nativeEngine{
		recognizer:    1,
		vad:           1,
		maxSegSecs:    8,
		vadPadSamples: nativeVADContextPadSamples, // 4000 samples (250ms)
		api: &sherpaNativeAPI{
			vadAcceptWaveform: func(uintptr, *float32, int32) {},
			vadFlush:          func(uintptr) { flushed = true },
			vadEmpty: func(uintptr) int32 {
				if !flushed || len(queued) == 0 {
					return 1
				}
				return 0
			},
			vadFront: func(uintptr) *cSherpaSpeechSegment {
				q := queued[0]
				return &cSherpaSpeechSegment{
					start:   q.start,
					samples: &q.samples[0],
					n:       int32(len(q.samples)),
				}
			},
			vadPop:               func(uintptr) { queued = queued[1:] },
			destroySpeechSegment: func(*cSherpaSpeechSegment) {},
			createOfflineStream:  func(uintptr) uintptr { return 1 },
			destroyOfflineStream: func(uintptr) {},
			acceptWaveformOffline: func(_ uintptr, _ int32, samples *float32, n int32) {
				sl := unsafe.Slice(samples, int(n))
				decodedLens = append(decodedLens, int(n))
				decodedFirsts = append(decodedFirsts, sl[0])
			},
			decodeOfflineStream: func(uintptr, uintptr) {},
			getOfflineStreamResult: func(uintptr) *cSherpaOfflineRecognizerResult {
				b := append([]byte("ok"), 0)
				cStrs = append(cStrs, b)
				return &cSherpaOfflineRecognizerResult{text: &b[0]}
			},
			destroyOfflineRecognizerResult: func(*cSherpaOfflineRecognizerResult) {},
		},
	}

	clipStart := int64(1000) // 1.0s (16000)
	clipEnd := int64(6000)   // 6.0s (96000)
	var segs []workerEvent
	err := processPCMFile(eng, writeFloat32PCM(t, pcm), &clipStart, &clipEnd, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("processPCMFile: %v", err)
	}
	_ = cStrs

	if len(segs) != 3 {
		t.Fatalf("expected 3 segments (out-of-clip and all-zero skipped), got %d: %+v", len(segs), segs)
	}
	// Seg 1: [1750ms..3038ms] (28000..48608 = 20608 samples), midpoint-clamped against 76ms gap!
	if segs[0].StartMs != 1750 || segs[0].EndMs != 3038 || decodedLens[0] != 20608 || decodedFirsts[0] != pcm[28000] {
		t.Fatalf("seg[0] mismatch: ev=%+v len=%d first=%v wantStart=1750 end=3038 len=20608 first=%v",
			segs[0], decodedLens[0], decodedFirsts[0], pcm[28000])
	}
	// Seg 2: [3038ms..4050ms] (48608..64800 = 16192 samples), ZERO overlap with seg[0]!
	if segs[1].StartMs != 3038 || segs[1].EndMs != 4050 || decodedLens[1] != 16192 || decodedFirsts[1] != pcm[48608] {
		t.Fatalf("seg[1] mismatch: ev=%+v len=%d first=%v wantStart=3038 end=4050 len=16192 first=%v",
			segs[1], decodedLens[1], decodedFirsts[1], pcm[48608])
	}
	// Seg 3: [5650ms..6000ms] (90400..96000 = 5600 samples), clamped at clipHi 6000ms
	if segs[2].StartMs != 5650 || segs[2].EndMs != 6000 || decodedLens[2] != 5600 || decodedFirsts[2] != pcm[90400] {
		t.Fatalf("seg[2] mismatch: ev=%+v len=%d first=%v wantStart=5650 end=6000 len=5600 first=%v",
			segs[2], decodedLens[2], decodedFirsts[2], pcm[90400])
	}

	// Verify 512-frame EOF zero-pad overrun (segEnd > len(pcm)) is clamped to len(pcm).
	shortPCM := make([]float32, nativeSampleRate+100) // 16100 samples = 1006ms
	for i := range shortPCM {
		shortPCM[i] = 0.1
	}
	overrunSeg := make([]float32, 16384-8000) // ends at 16384 > 16100
	for i := range overrunSeg {
		overrunSeg[i] = 0.1
	}
	queued = []fakeSeg{{start: 8000, samples: overrunSeg}}
	flushed = false
	decodedLens = nil
	segs = nil
	if err := processPCMSamples(eng, shortPCM, nil, nil, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	}); err != nil {
		t.Fatalf("processPCMSamples EOF overrun: %v", err)
	}
	// Core [8000..16100) padded left by 4000 -> [4000..16100) = 12100 samples, end_ms = 1006ms (never > len(shortPCM)).
	if len(segs) != 1 || segs[0].StartMs != 250 || segs[0].EndMs != 1006 || decodedLens[0] != 12100 {
		t.Fatalf("EOF overrun clamp mismatch: segs=%+v lens=%v", segs, decodedLens)
	}
}
