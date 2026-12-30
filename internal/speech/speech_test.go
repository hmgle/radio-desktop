package speech

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"radio-desktop/internal/media"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestManifestAndValidation(t *testing.T) {
	m := Manifest()
	if len(m) < 3 {
		t.Fatalf("expected at least 3 manifest entries, got %d", len(m))
	}
	if err := ValidateModel(DefaultModelID); err != nil {
		t.Fatalf("ValidateModel default: %v", err)
	}
	if err := ValidateModel("sensevoice-small-yue-int8"); !errors.Is(err, ErrModel) {
		t.Fatalf("expected ErrModel for removed sensevoice-small-yue-int8, got %v", err)
	}
	if err := ValidateModel(VADModelID); !errors.Is(err, ErrModel) {
		t.Fatalf("expected ErrModel for vad-only id, got %v", err)
	}
	if err := ValidateModel("unknown-model"); !errors.Is(err, ErrModel) {
		t.Fatalf("expected ErrModel for unknown id, got %v", err)
	}
	if err := ValidateLanguage("qwen3-asr-0.6b-int8", "zh"); !errors.Is(err, ErrSettings) {
		t.Fatalf("qwen3 should reject non-auto language, got %v", err)
	}
	if err := ValidateLanguage("qwen3-asr-0.6b-int8", "auto"); err != nil {
		t.Fatalf("qwen3 should accept auto, got %v", err)
	}
	if err := ValidateLanguage(DefaultModelID, "yue"); err != nil {
		t.Fatalf("sensevoice should accept yue, got %v", err)
	}
	if MaxSegmentSecs != 8 {
		t.Fatalf("expected MaxSegmentSecs == 8, got %d", MaxSegmentSecs)
	}
	cfg := Config{Model: DefaultModelID, Language: "zh", MaxSegmentSecs: 6}
	if got := cfg.SourceKey(); got != "sensevoice-small-int8:zh:6:clip3:vad-high-recall" {
		t.Fatalf("unexpected default SourceKey: %q", got)
	}
	stdCfg := Config{Model: DefaultModelID, Language: "zh", MaxSegmentSecs: 6, VADProfile: VADProfileStandard}
	if got := stdCfg.SourceKey(); got != "sensevoice-small-int8:zh:6:clip3" {
		t.Fatalf("unexpected standard SourceKey: %q", got)
	}
	highRecallCfg := Config{Model: DefaultModelID, Language: "zh", MaxSegmentSecs: 6, VADProfile: VADProfileHighRecall}
	if got := highRecallCfg.SourceKey(); got != "sensevoice-small-int8:zh:6:clip3:vad-high-recall" {
		t.Fatalf("unexpected high-recall SourceKey: %q", got)
	}
	if !supportsVADContextPadding(DefaultModelID) || !supportsVADContextPadding("") {
		t.Fatalf("expected official SenseVoice to enable VAD context padding")
	}
	if supportsVADContextPadding("qwen3-asr-0.6b-int8") {
		t.Fatalf("expected non-default models to keep VAD context padding disabled")
	}
	qwenCfg := Config{Model: "qwen3-asr-0.6b-int8", Language: "auto", MaxSegmentSecs: 8, VADProfile: VADProfileHighRecall}
	if got := qwenCfg.SourceKey(); got != "qwen3-asr-0.6b-int8:auto:8:clip1" {
		t.Fatalf("unexpected Qwen3 SourceKey (must ignore high-recall): %q", got)
	}
	if err := ValidateVADProfile(""); err != nil {
		t.Fatalf("empty VADProfile should be valid: %v", err)
	}
	if err := ValidateVADProfile(VADProfileStandard); err != nil {
		t.Fatalf("standard VADProfile should be valid: %v", err)
	}
	if err := ValidateVADProfile(VADProfileHighRecall); err != nil {
		t.Fatalf("high-recall VADProfile should be valid: %v", err)
	}
	if err := ValidateVADProfile("aggressive"); !errors.Is(err, ErrSettings) {
		t.Fatalf("expected ErrSettings for unknown VADProfile, got %v", err)
	}
	for _, profile := range []string{"", VADProfileHighRecall} {
		if th, msil, msp := sileroVADParams(DefaultModelID, profile); th != 0.30 || msil != 0.5 || msp != 0.12 {
			t.Fatalf("official SenseVoice (%q) VAD params = (%v, %v, %v), want (0.30, 0.5, 0.12)", profile, th, msil, msp)
		}
	}
	for _, tc := range []struct {
		model, profile string
	}{
		{DefaultModelID, VADProfileStandard},
		{"qwen3-asr-0.6b-int8", ""},
		{"qwen3-asr-0.6b-int8", VADProfileHighRecall},
	} {
		if th, msil, msp := sileroVADParams(tc.model, tc.profile); th != 0.5 || msil != 0.5 || msp != 0.25 {
			t.Fatalf("sileroVADParams(%q, %q) = (%v, %v, %v), want conservative (0.5, 0.5, 0.25)", tc.model, tc.profile, th, msil, msp)
		}
	}
	for _, secs := range []int{2, 3, 5, 8} {
		if got := sileroMaxSpeechDuration(DefaultModelID, secs); got != float32(DefaultMaxSegmentSecs) {
			t.Fatalf("sileroMaxSpeechDuration(%q, %d) = %v, want %v", DefaultModelID, secs, got, float32(DefaultMaxSegmentSecs))
		}
		if got := sileroMaxSpeechDuration("qwen3-asr-0.6b-int8", secs); got != float32(secs) {
			t.Fatalf("sileroMaxSpeechDuration(qwen3, %d) = %v, want %v", secs, got, float32(secs))
		}
	}
	if err := ValidateMirrorURL("https://mirror.example.com/models/"); err != nil {
		t.Fatalf("valid mirror rejected: %v", err)
	}
	for _, bad := range []string{"ftp://example.com", "https://example.com/m?q=1", "https://example.com/m#frag", "https://user:pass@example.com/m"} {
		if err := ValidateMirrorURL(bad); !errors.Is(err, ErrSettings) {
			t.Fatalf("expected ErrSettings for mirror %q, got %v", bad, err)
		}
	}
}

func TestVerificationCacheTimestampAgingAndRehash(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "model.onnx")
	content := []byte("abcdef")
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	spec := ModelFile{Path: "model.onnx", Size: int64(len(content)), SHA256: sha256Hex(content)}
	stamp, ok, err := readFileStamp(p)
	if err != nil || !ok {
		t.Fatalf("readFileStamp: ok=%v err=%v", ok, err)
	}

	// Recent timestamp should not be cached.
	cache := NewVerificationCache()
	valid, err := cache.validAt(context.Background(), p, spec, time.Unix(stamp.changeSec, 0))
	if err != nil || !valid {
		t.Fatalf("validAt recent: valid=%v err=%v", valid, err)
	}
	if len(cache.files) != 0 {
		t.Fatalf("expected recent timestamp not cached, got %d entries", len(cache.files))
	}

	// Aged timestamp (>1s later) should cache and avoid re-hashing.
	agedNow := time.Unix(stamp.changeSec+3, 0)
	valid, err = cache.validAt(context.Background(), p, spec, agedNow)
	if err != nil || !valid {
		t.Fatalf("validAt aged: valid=%v err=%v", valid, err)
	}
	if cache.hashes != 2 {
		t.Fatalf("expected 2 hashes so far, got %d", cache.hashes)
	}
	valid, err = cache.validAt(context.Background(), p, spec, agedNow)
	if err != nil || !valid {
		t.Fatalf("validAt cached hit: valid=%v err=%v", valid, err)
	}
	if cache.hashes != 2 {
		t.Fatalf("expected cache hit with no extra hash, got %d", cache.hashes)
	}

	// Manifest hash mismatch invalidates cache and rehashes.
	other := spec
	other.SHA256 = sha256Hex([]byte("xxxxxx"))
	valid, err = cache.validAt(context.Background(), p, other, agedNow)
	if err != nil || valid {
		t.Fatalf("expected mismatch invalid, got valid=%v err=%v", valid, err)
	}
	if cache.hashes != 3 {
		t.Fatalf("expected 3 hashes after mismatch, got %d", cache.hashes)
	}
}

func TestInstallModelResumesAndFallsBackFromCorruptMirror(t *testing.T) {
	modelPayload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	vadPayload := []byte("silero-vad-fixture")
	var canonicalHits atomic.Int32
	var mirrorHits atomic.Int32

	canonical := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		canonicalHits.Add(1)
		var data []byte
		switch r.URL.Path {
		case "/model.onnx":
			data = modelPayload
		case "/vad.onnx":
			data = vadPayload
		default:
			http.NotFound(w, r)
			return
		}
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			startStr := strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-")
			start, err := strconv.ParseInt(startStr, 10, 64)
			if err == nil && start >= 0 && start < int64(len(data)) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(data[start:])
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}))
	defer canonical.Close()

	// Mirror serves corrupt bytes for model.onnx to verify fallback + clean canonical retry.
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		if strings.HasSuffix(r.URL.Path, "model.onnx") {
			w.WriteHeader(http.StatusOK)
			corrupt := make([]byte, len(modelPayload))
			for i := range corrupt {
				corrupt[i] = 'X'
			}
			_, _ = w.Write(corrupt)
			return
		}
		http.NotFound(w, r)
	}))
	defer mirror.Close()

	dataDir := t.TempDir()
	mgr := &Manager{
		cache: NewVerificationCache(),
		manifest: []ModelSpec{
			{
				ID:      "test-model",
				License: "MIT",
				Files: []ModelFile{
					{Path: "model.onnx", URL: canonical.URL + "/model.onnx", Size: int64(len(modelPayload)), SHA256: sha256Hex(modelPayload)},
				},
			},
			{
				ID:      VADModelID,
				License: "MIT",
				Files: []ModelFile{
					{Path: "silero_vad.onnx", URL: canonical.URL + "/vad.onnx", Size: int64(len(vadPayload)), SHA256: sha256Hex(vadPayload)},
				},
			},
		},
	}

	// Pre-seed a valid partial prefix for vad.onnx to test HTTP 206 resume.
	vadDest := modelFilePath(dataDir, VADModelID, "silero_vad.onnx")
	if err := os.MkdirAll(filepath.Dir(vadDest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partialPath(vadDest), vadPayload[:6], 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		DataDir:     dataDir,
		Model:       "test-model",
		ModelMirror: mirror.URL + "/base",
	}

	// InstallModel calls ensurePlatform(); test installModelFile + verifyModelFiles directly so
	// this test runs identically on Windows CI as well as Linux/macOS.
	client := media.DownloadHTTPClient(nil)
	for _, spec := range mgr.manifest {
		for _, f := range spec.Files {
			if err := installModelFile(context.Background(), cfg, client, spec.ID, f, nil); err != nil {
				t.Fatalf("installModelFile %s/%s: %v", spec.ID, f.Path, err)
			}
		}
	}
	if err := mgr.verifyModelFiles(context.Background(), dataDir, "test-model", false); err != nil {
		t.Fatalf("verifyModelFiles: %v", err)
	}
	if err := mgr.VerifyModel(t.Context(), cfg, cfg.Model); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireLock(RootDir(dataDir), false)
	if err != nil {
		t.Fatal(err)
	}
	changed, err := mgr.RemoveModelWithOutcome(cfg, cfg.Model)
	lock.Unlock()
	if changed || !errors.Is(err, ErrBusy) {
		t.Fatal(changed, err)
	}
	if err := mgr.RemoveModel(cfg, VADModelID); !errors.Is(err, ErrModel) {
		t.Fatal(err)
	}
	if changed, err := mgr.RemoveModelWithOutcome(cfg, cfg.Model); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, err := mgr.RemoveModelWithOutcome(cfg, cfg.Model); err != nil || changed {
		t.Fatal(changed, err)
	}
	if _, err := os.Stat(vadDest); err != nil {
		t.Fatal(err)
	}
	if err := mgr.VerifyModel(t.Context(), cfg, cfg.Model); !errors.Is(err, ErrIntegrity) {
		t.Fatal(err)
	}
	if mirrorHits.Load() < 2 || canonicalHits.Load() < 2 {
		t.Fatalf("expected mirror fallback to canonical, mirror=%d canonical=%d", mirrorHits.Load(), canonicalHits.Load())
	}
}

func TestChunkRecognizerWarmStreamAndCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh fake worker test")
	}
	dataDir := t.TempDir()
	lock, err := acquireLock(RootDir(dataDir), false)
	if err != nil {
		t.Fatal(err)
	}
	// Capture JSON request written to worker stdin to verify clip bounds forwarding.
	reqFile := filepath.Join(dataDir, "req.jsonl")
	script := fmt.Sprintf(`printf '%%s\n' '{"v":1,"epoch":0,"type":"ready"}'; while read -r req; do printf '%%s\n' "$req" >> %q; printf '%%s\n' '{"v":1,"epoch":0,"type":"decoding"}'; printf '%%s\n' '{"v":1,"epoch":0,"type":"segment","start_ms":10,"end_ms":100,"text":" hello  world "}'; printf '%%s\n' '{"v":1,"epoch":0,"type":"done"}'; done`, reqFile)
	cmd := exec.Command("sh", "-c", script)
	rec, err := spawnChunkRecognizer(context.Background(), cmd, lock)
	if err != nil {
		t.Fatalf("spawnChunkRecognizer: %v", err)
	}
	defer rec.Close()

	var starts []int64
	var texts []string
	for _, startMs := range []int64{60_000, 15_000} {
		chunk := &DecodedChunk{Path: filepath.Join(dataDir, "unused.pcm"), StartMs: startMs, DurationMs: 200, ClipStartMs: 1000, ClipEndMs: 16_000}
		err := rec.Recognize(context.Background(), chunk, func(seg Segment) error {
			starts = append(starts, seg.StartMs)
			texts = append(texts, seg.Text)
			return nil
		})
		if err != nil {
			t.Fatalf("Recognize(%d): %v", startMs, err)
		}
	}
	if len(starts) != 2 || starts[0] != 60_010 || starts[1] != 15_010 {
		t.Fatalf("unexpected segment starts: %v", starts)
	}
	if texts[0] != "hello world" {
		t.Fatalf("expected cleaned text, got %q", texts[0])
	}
	reqBytes, err := os.ReadFile(reqFile)
	if err != nil {
		t.Fatalf("read captured requests: %v", err)
	}
	if !strings.Contains(string(reqBytes), `"clip_start_ms":1000`) || !strings.Contains(string(reqBytes), `"clip_end_ms":16000`) {
		t.Fatalf("expected clip bounds forwarded to worker, got: %s", string(reqBytes))
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Exclusive lock must succeed immediately after recognizer closes.
	exLock, err := acquireLock(RootDir(dataDir), true)
	if err != nil {
		t.Fatalf("expected lock released after Close: %v", err)
	}
	exLock.Unlock()
}

func TestDecodeChunkWithLocalWav(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	dataDir := t.TempDir()
	wavPath := filepath.Join(dataDir, "tone.wav")
	gen := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=16000", "-t", "2", "-ac", "1", "-c:a", "pcm_s16le", wavPath)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate wav fixture: %v (%s)", err, string(out))
	}
	cfg := Config{DataDir: dataDir, FfmpegPath: ffmpeg}
	chunk, err := DecodeChunk(context.Background(), cfg, wavPath, 200, 500)
	if err != nil {
		t.Fatalf("DecodeChunk: %v", err)
	}
	if chunk.StartMs != 200 || chunk.DurationMs < 490 || chunk.DurationMs > 510 {
		t.Fatalf("unexpected decoded chunk bounds: %+v", chunk)
	}
	if chunk.Path != "" || len(chunk.Samples) == 0 {
		t.Fatalf("expected in-memory PCM samples with no temp file, got path=%q samples=%d", chunk.Path, len(chunk.Samples))
	}
	chunk.Close()
	if chunk.Samples != nil {
		t.Fatalf("expected samples cleared on Close")
	}
}

func TestListModelsDoesNotBlockOnExclusiveLock(t *testing.T) {
	dataDir := t.TempDir()
	lock, err := acquireLock(RootDir(dataDir), true)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	defer lock.Unlock()

	mgr := NewManager()
	models, err := mgr.ListModels(Config{DataDir: dataDir})
	if err != nil {
		t.Fatalf("ListModels should not fail while exclusive lock is held: %v", err)
	}
	if len(models) == 0 {
		t.Fatal("expected manifest models")
	}
}

func TestCheckAvailableDoesNotBlockOnMissingFfmpeg(t *testing.T) {
	if err := ensurePlatform(); err != nil {
		t.Skipf("platform unsupported: %v", err)
	}
	dataDir := t.TempDir()
	mgr := NewManager()
	cfg := Config{
		DataDir:    dataDir,
		Model:      DefaultModelID,
		Language:   "auto",
		FfmpegPath: filepath.Join(dataDir, "definitely-missing-ffmpeg"),
	}
	// Missing FFmpeg must NOT block preflight; CheckAvailable proceeds directly to runtime check.
	if err := mgr.CheckAvailable(context.Background(), cfg); !errors.Is(err, ErrRuntime) {
		t.Fatalf("expected ErrRuntime (not ErrFfmpeg) when only ffmpeg is missing, got %v", err)
	}
}

func TestFfmpegSubprocessEnvAndDirectLoopback(t *testing.T) {
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("https_proxy", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:1")
	t.Setenv("no_proxy", "")
	t.Setenv("NO_PROXY", "")

	hasProxy := func(env []string) bool {
		for _, kv := range env {
			k := strings.ToLower(strings.SplitN(kv, "=", 2)[0])
			if k == "http_proxy" || k == "https_proxy" || k == "all_proxy" {
				return true
			}
		}
		return false
	}

	// Loopback URLs strip proxy env even in manual/system modes.
	loopbackEnv := ffmpegSubprocessEnv(Config{ProxyMode: "manual", ProxyURL: "http://127.0.0.1:9999"}, "http://127.0.0.1:12345/audio")
	if hasProxy(loopbackEnv) {
		t.Fatalf("expected proxy vars stripped for loopback URL, got %v", loopbackEnv)
	}
	// Direct mode strips proxy env for remote URLs too.
	directEnv := ffmpegSubprocessEnv(Config{ProxyMode: "direct"}, "https://example.test/audio.mp3")
	if hasProxy(directEnv) {
		t.Fatalf("expected proxy vars stripped for direct mode, got %v", directEnv)
	}
	// Manual mode sets configured proxy for non-loopback URLs.
	manualEnv := ffmpegSubprocessEnv(Config{ProxyMode: "manual", ProxyURL: "http://proxy.example:8080"}, "https://example.test/audio.mp3")
	if !hasProxy(manualEnv) {
		t.Fatalf("expected manual proxy preserved for non-loopback URL, got %v", manualEnv)
	}

	// Real FFmpeg loopback test under hostile http_proxy + empty no_proxy.
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	dataDir := t.TempDir()
	wavPath := filepath.Join(dataDir, "tone.wav")
	gen := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=16000", "-t", "1", "-ac", "1", "-c:a", "pcm_s16le", wavPath)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate wav fixture: %v (%s)", err, string(out))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, wavPath)
	}))
	defer srv.Close()

	chunk, err := DecodeChunk(context.Background(), Config{DataDir: dataDir, FfmpegPath: ffmpeg, ProxyMode: "direct"}, srv.URL+"/tone.wav", 0, 500)
	if err != nil {
		t.Fatalf("DecodeChunk loopback with http_proxy set: %v", err)
	}
	chunk.Close()
}

func TestResolveToolPathAcrossPlatforms(t *testing.T) {
	lookupFrom := func(hits map[string]string) func(string) (string, error) {
		return func(name string) (string, error) {
			if p, ok := hits[name]; ok {
				return p, nil
			}
			return "", exec.ErrNotFound
		}
	}

	// macOS restricted PATH: finds ffmpeg in /usr/local/bin.
	macLookup := lookupFrom(map[string]string{
		"/usr/local/bin/ffmpeg": "/usr/local/bin/ffmpeg",
	})
	if got := resolveToolPathWith("ffmpeg", "darwin", "/Users/alice", nil, macLookup); got != "/usr/local/bin/ffmpeg" {
		t.Fatalf("darwin ffmpeg fallback = %q, want /usr/local/bin/ffmpeg", got)
	}

	// macOS priority: /opt/homebrew/bin beats /usr/local/bin.
	macBoth := lookupFrom(map[string]string{
		"/opt/homebrew/bin/ffmpeg": "/opt/homebrew/bin/ffmpeg",
		"/usr/local/bin/ffmpeg":    "/usr/local/bin/ffmpeg",
	})
	if got := resolveToolPathWith("ffmpeg", "darwin", "/Users/alice", nil, macBoth); got != "/opt/homebrew/bin/ffmpeg" {
		t.Fatalf("expected /opt/homebrew/bin priority over /usr/local/bin, got %q", got)
	}

	// PATH hit takes precedence over fallback dirs.
	pathHit := lookupFrom(map[string]string{
		"ffmpeg":                         "/custom/path/ffmpeg",
		"/Users/alice/.local/bin/ffmpeg": "/Users/alice/.local/bin/ffmpeg",
	})
	if got := resolveToolPathWith("ffmpeg", "darwin", "/Users/alice", nil, pathHit); got != "/custom/path/ffmpeg" {
		t.Fatalf("expected PATH hit to win over fallback, got %q", got)
	}

	// Absolute XDG_BIN_HOME is honored; relative values are ignored.
	envWithDirs := map[string]string{
		"XDG_BIN_HOME": "relative/bin",
	}
	envLookup := lookupFrom(map[string]string{
		"relative/bin/ffmpeg":            "relative/bin/ffmpeg",
		"/Users/alice/.local/bin/ffmpeg": "/Users/alice/.local/bin/ffmpeg",
	})
	if got := resolveToolPathWith("ffmpeg", "darwin", "/Users/alice", func(k string) string { return envWithDirs[k] }, envLookup); got != "/Users/alice/.local/bin/ffmpeg" {
		t.Fatalf("expected relative XDG_BIN_HOME ignored and .local/bin honored, got %q", got)
	}

	// Explicit paths and ~/ paths do not fall back to common directories.
	if got := resolveToolPathWith("/nonexistent/ffmpeg", "darwin", "/Users/alice", nil, macBoth); got != "/nonexistent/ffmpeg" {
		t.Fatalf("explicit path should not fall back, got %q", got)
	}
	if got := resolveToolPathWith("~/.local/bin/ffmpeg", "darwin", "/Users/alice", nil, lookupFrom(nil)); got != "/Users/alice/.local/bin/ffmpeg" {
		t.Fatalf("expected ~/ expansion, got %q", got)
	}

	// Relative HOME (e.g. ".") must NOT collapse "~/ffmpeg" into bare "ffmpeg" or fall back to PATH/common dirs.
	called := false
	failIfCalled := func(string) (string, error) {
		called = true
		return "/unexpected/ffmpeg", nil
	}
	if got := resolveToolPathWith("~/ffmpeg", "darwin", ".", nil, failIfCalled); got != "~/ffmpeg" || called {
		t.Fatalf("relative HOME must preserve ~/ffmpeg without fallback, got=%q called=%v", got, called)
	}

	// Unknown tool returns original bare name when not found anywhere.
	if got := resolveToolPathWith("ffmpeg", "darwin", "/Users/alice", nil, lookupFrom(nil)); got != "ffmpeg" {
		t.Fatalf("missing tool should return original bare name, got %q", got)
	}

	// Linux fallback directories.
	linuxLookup := lookupFrom(map[string]string{
		"/snap/bin/ffmpeg": "/snap/bin/ffmpeg",
	})
	if got := resolveToolPathWith("ffmpeg", "linux", "/home/bob", nil, linuxLookup); got != "/snap/bin/ffmpeg" {
		t.Fatalf("linux snap fallback = %q, want /snap/bin/ffmpeg", got)
	}

	// Windows candidate lookup delegates extension resolution to LookPath and uses its returned path.
	var winOrder []string
	winLookup := func(candidate string) (string, error) {
		winOrder = append(winOrder, candidate)
		if candidate == `C:\Users\bob\scoop\shims\ffmpeg` {
			return `C:\Users\bob\scoop\shims\ffmpeg.exe`, nil
		}
		return "", exec.ErrNotFound
	}
	if got := resolveToolPathWith("ffmpeg", "windows", `C:\Users\bob`, nil, winLookup); got != `C:\Users\bob\scoop\shims\ffmpeg.exe` {
		t.Fatalf("windows ffmpeg fallback = %q, want C:\\Users\\bob\\scoop\\shims\\ffmpeg.exe", got)
	}
	if len(winOrder) < 3 || winOrder[0] != "ffmpeg" || winOrder[1] != `C:\Users\bob\.local\bin\ffmpeg` || winOrder[2] != `C:\Users\bob\scoop\shims\ffmpeg` {
		t.Fatalf("unexpected windows lookup order: %v", winOrder)
	}

	// Windows ~\ expansion and explicit drive-path preservation.
	if got := resolveToolPathWith(`~\.local\bin\ffmpeg.exe`, "windows", `C:\Users\bob`, nil, lookupFrom(nil)); got != `C:\Users\bob\.local\bin\ffmpeg.exe` {
		t.Fatalf("windows ~\\ expansion = %q", got)
	}
	if got := resolveToolPathWith(`C:\custom\missing\ffmpeg.exe`, "windows", `C:\Users\bob`, nil, winLookup); got != `C:\custom\missing\ffmpeg.exe` {
		t.Fatalf("windows explicit path should not fall back, got %q", got)
	}
}

func TestDoctorFindsFfmpegOnRestrictedPath(t *testing.T) {
	if err := ensurePlatform(); err != nil {
		t.Skipf("platform unsupported: %v", err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script fixture test")
	}

	tmpHome := t.TempDir()
	emptyPathDir := t.TempDir()
	dataDir := t.TempDir()

	localBin := filepath.Join(tmpHome, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed a non-executable dummy ffmpeg in ~/.cargo/bin so fallback skips it.
	cargoBin := filepath.Join(tmpHome, ".cargo", "bin")
	if err := os.MkdirAll(cargoBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cargoBin, "ffmpeg"), []byte("#!/bin/sh\necho bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Real target + symlink for ffmpeg (mirrors Homebrew symlink layout).
	ffReal := filepath.Join(tmpHome, "cellar-ffmpeg")
	if err := os.WriteFile(ffReal, []byte("#!/bin/sh\necho 'ffmpeg version 7.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ffPath := filepath.Join(localBin, "ffmpeg")
	if err := os.Symlink(ffReal, ffPath); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", tmpHome)
	t.Setenv("PATH", emptyPathDir)
	t.Setenv("XDG_BIN_HOME", "")
	t.Setenv("CARGO_HOME", "")

	mgr := NewManager()
	cfg := Config{DataDir: dataDir} // Default FfmpegPath="ffmpeg"

	doc := mgr.Doctor(context.Background(), cfg)
	if !doc.FfmpegOK || !strings.Contains(doc.FfmpegDetail, "ffmpeg version 7.0") || !strings.Contains(doc.FfmpegDetail, ffPath) {
		t.Fatalf("expected ffmpeg auto-detected from symlinked ~/.local/bin/ffmpeg, got ok=%v detail=%q", doc.FfmpegOK, doc.FfmpegDetail)
	}
	if doc.RuntimeOK {
		t.Fatalf("expected runtime not yet installed, got %+v", doc)
	}
	if doc.RuntimeBytes <= 0 {
		t.Fatalf("expected positive RuntimeBytes, got %d", doc.RuntimeBytes)
	}

	// ~/ path expansion works when explicitly configured.
	docTilde := mgr.Doctor(context.Background(), Config{DataDir: dataDir, FfmpegPath: "~/.local/bin/ffmpeg"})
	if !docTilde.FfmpegOK {
		t.Fatalf("expected ~/ path accepted, got %+v", docTilde)
	}

	// Explicit missing path must NOT fall back and must not duplicate its path in the error.
	missingFf := filepath.Join(tmpHome, "nope", "ffmpeg")
	docMissing := mgr.Doctor(context.Background(), Config{DataDir: dataDir, FfmpegPath: missingFf})
	if docMissing.FfmpegOK {
		t.Fatalf("explicit missing ffmpeg path must fail, got %+v", docMissing)
	}
	if strings.Count(docMissing.FfmpegDetail, missingFf) != 1 {
		t.Fatalf("expected missing ffmpeg path once in detail, got %q", docMissing.FfmpegDetail)
	}

	// Bare name missing everywhere keeps the original LookPath error without extra prefix.
	docBareMiss := mgr.Doctor(context.Background(), Config{DataDir: dataDir, FfmpegPath: "definitely-missing-ffmpeg-bin"})
	if docBareMiss.FfmpegOK || !strings.Contains(docBareMiss.FfmpegDetail, "definitely-missing-ffmpeg-bin") || strings.Contains(docBareMiss.FfmpegDetail, "definitely-missing-ffmpeg-bin: exec:") {
		t.Fatalf("unexpected bare-name miss detail: %q", docBareMiss.FfmpegDetail)
	}

	// Broken resolved binary (exits non-zero) includes the resolved path in diagnostic detail.
	if err := os.WriteFile(ffReal, []byte("#!/bin/sh\necho 'broken tool'\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	docBroken := mgr.Doctor(context.Background(), cfg)
	if docBroken.FfmpegOK {
		t.Fatalf("expected broken ffmpeg to fail Doctor, got %+v", docBroken)
	}
	if !strings.Contains(docBroken.FfmpegDetail, ffPath) || !strings.Contains(docBroken.FfmpegDetail, "exit status 42") || !strings.Contains(docBroken.FfmpegDetail, "broken tool") {
		t.Fatalf("expected resolved path and exit detail for broken ffmpeg, got %q", docBroken.FfmpegDetail)
	}

	// Exclusive lock held -> Doctor returns early with RuntimeUnchecked=true and radio:subtitleBusy.
	exLock, err := acquireLock(RootDir(dataDir), true)
	if err != nil {
		t.Fatalf("acquireLock exclusive: %v", err)
	}
	defer exLock.Unlock()
	docBusy := mgr.Doctor(context.Background(), cfg)
	if docBusy.RuntimeOK || !docBusy.RuntimeUnchecked || docBusy.RuntimeDetail != ErrBusy.Error() {
		t.Fatalf("expected RuntimeUnchecked=true and ErrBusy when locked, got %+v", docBusy)
	}
}

func TestDecodeChunkFindsFfmpegOnRestrictedPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	realFfmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}

	dataDir := t.TempDir()
	// Use Ogg Opus so DecodeChunk exercises the optional FFmpeg fallback path on restricted PATH.
	opusPath := filepath.Join(dataDir, "tone.opus")
	gen := exec.Command(realFfmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "1", "-ac", "1", "-c:a", "libopus", opusPath)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate opus fixture: %v (%s)", err, string(out))
	}

	tmpHome := t.TempDir()
	localBin := filepath.Join(tmpHome, ".local", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realFfmpeg, filepath.Join(localBin, "ffmpeg")); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", tmpHome)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_BIN_HOME", "")

	// Default FfmpegPath ("") normalizes to "ffmpeg" and must resolve via fallback.
	chunk, err := DecodeChunk(context.Background(), Config{DataDir: dataDir}, opusPath, 100, 400)
	if err != nil {
		t.Fatalf("DecodeChunk on restricted PATH: %v", err)
	}
	chunk.Close()
}

func TestDecodeChunkFFmpegShortFramesVsGenuineEOF(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh fake ffmpeg test")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "ffmpeg-calls.log")
	failProbeFlag := filepath.Join(dir, "fail-probe")

	// Deterministic fake ffmpeg simulating a 60s HE-AAC(SBR) file where:
	//   -ss 14.000 -t 17.000 -> 16974ms (26ms short, like macOS FFmpeg 9.0.2)
	//   -ss 29.000 -t 17.000 -> 16000ms (1000ms short, right at 1s right-context margin -> no probe)
	//   -ss 20.000 -t 17.000 -> 15500ms (1500ms short middle window -> triggers probe, audio exists -> NOT EOF)
	//   -ss 44.500 -t 17.000 -> 15500ms (1500ms short genuine tail ending at 60s -> triggers probe, 0 bytes -> EOF)
	//   -ss 40.000 -t 17.000 -> 14000ms (3000ms short -> triggers EOF probe; probe at 54.250s has audio!)
	//   -ss 54.000 -t 17.000 -> 6000ms  (real tail ending at 60s -> probe at 60.250s returns 0 bytes!)
	//   -ss 65.000 -t 17.000 -> 0 bytes (past EOF)
	fakeFfmpeg := filepath.Join(dir, "fake-ffmpeg")
	script := fmt.Sprintf(`#!/bin/sh
ss="0"
dur="0"
out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    -ss) ss="$2"; shift 2 ;;
    -t) dur="$2"; shift 2 ;;
    *) out="$1"; shift ;;
  esac
done
printf '%%s %%s %%s\n' "$ss" "$dur" "$out" >> %q
if [ "$out" = "pipe:1" ]; then
  if [ -f %q ]; then
    echo "simulated network drop during probe" >&2
    exit 1
  fi
  # Audio exists up to 60.000s; probe past 60s yields 0 bytes.
  awk -v s="$ss" 'BEGIN { exit (s+0 < 60.0 ? 0 : 1) }' && dd if=/dev/zero bs=64 count=500 2>/dev/null
  exit 0
fi
ms=0
case "$ss" in
  14.000) ms=16974 ;;
  29.000) ms=16000 ;;
  20.000) ms=15500 ;;
  44.500) ms=15500 ;;
  40.000) ms=14000 ;;
  54.000) ms=6000 ;;
  65.000) ms=0 ;;
  *) ms=17000 ;;
esac
if [ "$ms" -gt 0 ]; then
  dd if=/dev/zero of="$out" bs=64 count="$ms" 2>/dev/null
else
  : > "$out"
fi
`, logPath, failProbeFlag)
	if err := os.WriteFile(fakeFfmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{DataDir: dir, FfmpegPath: fakeFfmpeg}
	countCalls := func() int {
		raw, err := os.ReadFile(logPath)
		if err != nil {
			return 0
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" {
			return 0
		}
		return len(strings.Split(trimmed, "\n"))
	}

	// 1. 26ms short middle window: NOT EOF and zero extra probe calls.
	c1, err := decodeChunkFFmpeg(context.Background(), cfg, "dummy.m4a", 14_000, 17_000)
	if err != nil {
		t.Fatalf("decode 14s: %v", err)
	}
	defer c1.Close()
	if c1.DurationMs != 16_974 || c1.ReachedEOF {
		t.Fatalf("expected 16974ms non-EOF, got dur=%d eof=%v", c1.DurationMs, c1.ReachedEOF)
	}
	if calls := countCalls(); calls != 1 {
		t.Fatalf("expected 1 ffmpeg call (no probe) for 26ms shortfall, got %d", calls)
	}

	// 2. 1000ms short middle window: NOT EOF and zero extra probe calls.
	c2, err := decodeChunkFFmpeg(context.Background(), cfg, "dummy.m4a", 29_000, 17_000)
	if err != nil {
		t.Fatalf("decode 29s: %v", err)
	}
	defer c2.Close()
	if c2.DurationMs != 16_000 || c2.ReachedEOF {
		t.Fatalf("expected 16000ms non-EOF, got dur=%d eof=%v", c2.DurationMs, c2.ReachedEOF)
	}
	if calls := countCalls(); calls != 2 {
		t.Fatalf("expected 2 total ffmpeg calls (no probe for 1s shortfall), got %d", calls)
	}

	// 3. 1500ms short (>1s right-context margin) distinguishes broken middle window vs genuine tail.
	cMid15, err := decodeChunkFFmpeg(context.Background(), cfg, "dummy.m4a", 20_000, 17_000)
	if err != nil {
		t.Fatalf("decode 20s 1.5s-short mid: %v", err)
	}
	defer cMid15.Close()
	if cMid15.DurationMs != 15_500 || cMid15.ReachedEOF {
		t.Fatalf("expected 15500ms mid-file window non-EOF after positive probe, got dur=%d eof=%v", cMid15.DurationMs, cMid15.ReachedEOF)
	}
	cTail15, err := decodeChunkFFmpeg(context.Background(), cfg, "dummy.m4a", 44_500, 17_000)
	if err != nil {
		t.Fatalf("decode 44.5s 1.5s-short tail: %v", err)
	}
	defer cTail15.Close()
	if cTail15.DurationMs != 15_500 || !cTail15.ReachedEOF {
		t.Fatalf("expected 15500ms real tail window ReachedEOF=true after 0-byte probe, got dur=%d eof=%v", cTail15.DurationMs, cTail15.ReachedEOF)
	}

	// 4. 3000ms short middle window (>1s margin): probes ahead at 54.250s, sees audio -> NOT EOF.
	callsBefore40 := countCalls()
	c3, err := decodeChunkFFmpeg(context.Background(), cfg, "dummy.m4a", 40_000, 17_000)
	if err != nil {
		t.Fatalf("decode 40s: %v", err)
	}
	defer c3.Close()
	if c3.DurationMs != 14_000 || c3.ReachedEOF {
		t.Fatalf("expected 14000ms non-EOF after positive probe, got dur=%d eof=%v", c3.DurationMs, c3.ReachedEOF)
	}
	if calls := countCalls(); calls != callsBefore40+2 {
		t.Fatalf("expected 2 ffmpeg calls (1 decode + 1 probe), got %d", calls-callsBefore40)
	}

	// 4. Genuine tail window (6000ms ending at 60s): probes at 60.250s, 0 bytes -> ReachedEOF=true.
	c4, err := decodeChunkFFmpeg(context.Background(), cfg, "dummy.m4a", 54_000, 17_000)
	if err != nil {
		t.Fatalf("decode 54s tail: %v", err)
	}
	defer c4.Close()
	if c4.DurationMs != 6_000 || !c4.ReachedEOF {
		t.Fatalf("expected 6000ms genuine EOF tail, got dur=%d eof=%v", c4.DurationMs, c4.ReachedEOF)
	}

	// 5. Past-EOF 0-byte window: immediate ReachedEOF=true with no extra probe.
	callsBeforePast := countCalls()
	c5, err := decodeChunkFFmpeg(context.Background(), cfg, "dummy.m4a", 65_000, 17_000)
	if err != nil {
		t.Fatalf("decode 65s past-eof: %v", err)
	}
	defer c5.Close()
	if c5.DurationMs != 0 || !c5.ReachedEOF || countCalls() != callsBeforePast+1 {
		t.Fatalf("expected immediate 0ms EOF without probe, got dur=%d eof=%v calls=%d", c5.DurationMs, c5.ReachedEOF, countCalls()-callsBeforePast)
	}

	// 6. Probe error must propagate (never silently fake EOF).
	if err := os.WriteFile(failProbeFlag, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeChunkFFmpeg(context.Background(), cfg, "dummy.m4a", 54_000, 17_000); err == nil {
		t.Fatal("expected probe error to propagate, got nil")
	}
}

func TestHasSpeechContent(t *testing.T) {
	kept := []string{
		"嗯",
		"对",
		"啊。",
		"OK",
		"A",
		"1",
		"3.14",
		"こんにちは",
		"네",
		"hello world",
		"...嗯...",
	}
	for _, s := range kept {
		if !HasSpeechContent(s) {
			t.Errorf("HasSpeechContent(%q) = false, want true", s)
		}
	}
	dropped := []string{
		"",
		"   \t\n ",
		".",
		"。",
		"...",
		"？！",
		"，。；：",
		"——",
		"♪",
		"()",
		" - ",
	}
	for _, s := range dropped {
		if HasSpeechContent(s) {
			t.Errorf("HasSpeechContent(%q) = true, want false", s)
		}
	}
}

func TestChunkRecognizerFiltersPunctuationOnlySegments(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh fake worker test")
	}
	dataDir := t.TempDir()
	lock, err := acquireLock(RootDir(dataDir), false)
	if err != nil {
		t.Fatal(err)
	}
	script := `printf '%s\n' '{"v":1,"epoch":0,"type":"ready"}'; while read -r _req; do
		printf '%s\n' '{"v":1,"epoch":0,"type":"segment","start_ms":0,"end_ms":500,"text":"..."}'
		printf '%s\n' '{"v":1,"epoch":0,"type":"segment","start_ms":500,"end_ms":900,"text":"。？！"}'
		printf '%s\n' '{"v":1,"epoch":0,"type":"segment","start_ms":1000,"end_ms":1500,"text":"嗯"}'
		printf '%s\n' '{"v":1,"epoch":0,"type":"segment","start_ms":1600,"end_ms":2000,"text":"对。"}'
		printf '%s\n' '{"v":1,"epoch":0,"type":"done"}'
	done`
	cmd := exec.Command("sh", "-c", script)
	rec, err := spawnChunkRecognizer(context.Background(), cmd, lock)
	if err != nil {
		t.Fatalf("spawnChunkRecognizer: %v", err)
	}
	defer rec.Close()

	var got []Segment
	chunk := &DecodedChunk{Path: filepath.Join(dataDir, "unused.pcm"), StartMs: 10_000, DurationMs: 3_000}
	if err := rec.Recognize(context.Background(), chunk, func(seg Segment) error {
		got = append(got, seg)
		return nil
	}); err != nil {
		t.Fatalf("Recognize: %v", err)
	}
	if len(got) != 2 || got[0].Text != "嗯" || got[1].Text != "对。" {
		t.Fatalf("unexpected filtered segments: %+v", got)
	}
}

func TestChunkRecognizerInlineBinaryPCMHandoff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh fake worker test")
	}
	dataDir := t.TempDir()
	lock, err := acquireLock(RootDir(dataDir), false)
	if err != nil {
		t.Fatal(err)
	}
	captureFile := filepath.Join(dataDir, "capture.bin")
	// Fake worker advertises pcm_samples capability, reads JSON header + exact 4*N binary bytes, and emits a segment.
	script := fmt.Sprintf(`printf '%%s\n' '{"v":1,"epoch":0,"type":"ready","capabilities":["pcm_samples"]}'
IFS= read -r hdr
printf '%%s\n' "$hdr" > %q
dd bs=1 count=16 >> %q 2>/dev/null
printf '%%s\n' '{"v":1,"epoch":0,"type":"segment","start_ms":0,"end_ms":50,"text":"inline ok"}'
printf '%%s\n' '{"v":1,"epoch":0,"type":"done"}'
`, captureFile, captureFile)
	cmd := exec.Command("sh", "-c", script)
	rec, err := spawnChunkRecognizer(context.Background(), cmd, lock)
	if err != nil {
		t.Fatalf("spawnChunkRecognizer: %v", err)
	}
	rec.tempDir = TempDir(dataDir)
	defer rec.Close()
	if !rec.supportsInlinePCM {
		t.Fatalf("expected supportsInlinePCM=true when worker advertises pcm_samples")
	}

	chunk := &DecodedChunk{
		Samples:    []float32{0.25, -0.5, 0.75, 1.0},
		StartMs:    1000,
		DurationMs: 100,
	}
	var got []Segment
	if err := rec.Recognize(context.Background(), chunk, func(seg Segment) error {
		got = append(got, seg)
		return nil
	}); err != nil {
		t.Fatalf("Recognize inline PCM: %v", err)
	}
	if len(got) != 1 || got[0].Text != "inline ok" || got[0].StartMs != 1000 {
		t.Fatalf("unexpected inline segments: %+v", got)
	}
	raw, err := os.ReadFile(captureFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"pcm_samples":4`) {
		t.Fatalf("expected pcm_samples header, got %q", string(raw))
	}
	// Verify no temp .pcm files were created on disk.
	entries, _ := os.ReadDir(TempDir(dataDir))
	if len(entries) != 0 {
		t.Fatalf("expected 0 temp files in speech/tmp, found %d", len(entries))
	}
}

func TestChunkRecognizerLegacyWorkerFallsBackToTempPCMPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh fake worker test")
	}
	dataDir := t.TempDir()
	lock, err := acquireLock(RootDir(dataDir), false)
	if err != nil {
		t.Fatal(err)
	}
	reqFile := filepath.Join(dataDir, "legacy-req.jsonl")
	sizeFile := filepath.Join(dataDir, "legacy-size.txt")
	// Fake legacy worker emits ready WITHOUT capabilities; expects {"path":"..."} pointing to an existing .pcm file.
	script := fmt.Sprintf(`printf '%%s\n' '{"v":1,"epoch":0,"type":"ready"}'
IFS= read -r req
printf '%%s\n' "$req" > %q
p=$(printf '%%s\n' "$req" | sed -n 's/.*"path":"\([^"]*\)".*/\1/p')
if [ -n "$p" ] && [ -f "$p" ]; then
  wc -c < "$p" > %q
else
  echo "MISSING" > %q
fi
printf '%%s\n' '{"v":1,"epoch":0,"type":"segment","start_ms":0,"end_ms":50,"text":"legacy path ok"}'
printf '%%s\n' '{"v":1,"epoch":0,"type":"done"}'
`, reqFile, sizeFile, sizeFile)
	cmd := exec.Command("sh", "-c", script)
	rec, err := spawnChunkRecognizer(context.Background(), cmd, lock)
	if err != nil {
		t.Fatalf("spawnChunkRecognizer: %v", err)
	}
	rec.tempDir = TempDir(dataDir)
	defer rec.Close()
	if rec.supportsInlinePCM {
		t.Fatalf("expected supportsInlinePCM=false for legacy worker without capabilities")
	}

	chunk := &DecodedChunk{
		Samples:    []float32{0.25, -0.5, 0.75, 1.0, 0.125},
		StartMs:    2000,
		DurationMs: 100,
	}
	var got []Segment
	if err := rec.Recognize(context.Background(), chunk, func(seg Segment) error {
		got = append(got, seg)
		return nil
	}); err != nil {
		t.Fatalf("Recognize legacy fallback: %v", err)
	}
	if len(got) != 1 || got[0].Text != "legacy path ok" || got[0].StartMs != 2000 {
		t.Fatalf("unexpected legacy segments: %+v", got)
	}
	reqRaw, err := os.ReadFile(reqFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(reqRaw), "pcm_samples") || !strings.Contains(string(reqRaw), `"path":`) {
		t.Fatalf("expected legacy worker to receive path fallback, got %q", string(reqRaw))
	}
	sizeRaw, err := os.ReadFile(sizeFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(sizeRaw)) != "20" {
		t.Fatalf("expected temp PCM file of 20 bytes while worker read it, got %q", strings.TrimSpace(string(sizeRaw)))
	}
	// Temp .pcm file must be cleaned up immediately after Recognize returns.
	entries, _ := os.ReadDir(TempDir(dataDir))
	if len(entries) != 0 {
		t.Fatalf("expected temp fallback .pcm removed after Recognize, found %d files", len(entries))
	}
}

func TestChunkRecognizerInlinePCMWriteCancelAndTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh fake worker test")
	}
	// >1 MiB inline PCM payload (300,000 float32 = 1.2 MB) exceeds OS pipe buffer so write blocks if worker sleeps.
	bigSamples := make([]float32, 300_000)
	for i := range bigSamples {
		bigSamples[i] = 0.1
	}

	t.Run("cancel-unblocks-blocked-write", func(t *testing.T) {
		dataDir := t.TempDir()
		lock, err := acquireLock(RootDir(dataDir), false)
		if err != nil {
			t.Fatal(err)
		}
		script := `printf '%s\n' '{"v":1,"epoch":0,"type":"ready","capabilities":["pcm_samples"]}'; sleep 30`
		rec, err := spawnChunkRecognizer(context.Background(), exec.Command("sh", "-c", script), lock)
		if err != nil {
			t.Fatalf("spawnChunkRecognizer: %v", err)
		}
		defer rec.Close()

		beforeG := runtime.NumGoroutine()
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		started := time.Now()
		err = rec.Recognize(ctx, &DecodedChunk{Samples: bigSamples, StartMs: 0, DurationMs: 20_000}, nil)
		elapsed := time.Since(started)
		if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context cancel error, got %v (elapsed=%v)", err, elapsed)
		}
		if elapsed > time.Second {
			t.Fatalf("Recognize cancel took too long: %v", elapsed)
		}
		if !rec.poisoned {
			t.Fatalf("expected recognizer marked poisoned after canceled write")
		}
		_ = rec.Close()
		// Allow brief scheduler settling and confirm no leaked writer goroutine.
		deadline := time.Now().Add(time.Second)
		for runtime.NumGoroutine() > beforeG+1 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if afterG := runtime.NumGoroutine(); afterG > beforeG+1 {
			t.Fatalf("goroutine leak detected: before=%d after=%d", beforeG, afterG)
		}
	})

	t.Run("worker-event-timeout-unblocks-blocked-write", func(t *testing.T) {
		prevTimeout := workerEventTimeout
		workerEventTimeout = 150 * time.Millisecond
		t.Cleanup(func() { workerEventTimeout = prevTimeout })

		dataDir := t.TempDir()
		lock, err := acquireLock(RootDir(dataDir), false)
		if err != nil {
			t.Fatal(err)
		}
		script := `printf '%s\n' '{"v":1,"epoch":0,"type":"ready","capabilities":["pcm_samples"]}'; sleep 30`
		rec, err := spawnChunkRecognizer(context.Background(), exec.Command("sh", "-c", script), lock)
		if err != nil {
			t.Fatalf("spawnChunkRecognizer: %v", err)
		}
		defer rec.Close()

		started := time.Now()
		err = rec.Recognize(context.Background(), &DecodedChunk{Samples: bigSamples, StartMs: 0, DurationMs: 20_000}, nil)
		elapsed := time.Since(started)
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("expected ErrTimeout on stalled stdin write, got %v (elapsed=%v)", err, elapsed)
		}
		if elapsed > time.Second {
			t.Fatalf("Recognize timeout took too long: %v", elapsed)
		}
		if !rec.poisoned {
			t.Fatalf("expected recognizer marked poisoned after write timeout")
		}
	})
}
