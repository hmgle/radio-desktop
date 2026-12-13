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
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestManifestAndValidation(t *testing.T) {
	m := Manifest()
	if len(m) < 4 {
		t.Fatalf("expected at least 4 manifest entries, got %d", len(m))
	}
	if err := ValidateModel(DefaultModelID); err != nil {
		t.Fatalf("ValidateModel default: %v", err)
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
	if err := ValidateLanguage("sensevoice-small-yue-int8", "yue"); err != nil {
		t.Fatalf("sensevoice-yue should accept yue, got %v", err)
	}
	if err := ValidateLanguage("sensevoice-small-yue-int8", "en"); !errors.Is(err, ErrSettings) {
		t.Fatalf("sensevoice-yue should reject en, got %v", err)
	}
	if MaxSegmentSecs != 8 {
		t.Fatalf("expected MaxSegmentSecs == 8, got %d", MaxSegmentSecs)
	}
	cfg := Config{Model: DefaultModelID, Language: "zh", MaxSegmentSecs: 6}
	if got := cfg.SourceKey(); got != "sensevoice-small-int8:zh:6:clip1" {
		t.Fatalf("unexpected SourceKey: %q", got)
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
	client := newDownloadHTTPClient(nil)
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
	p := chunk.Path
	chunk.Close()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("expected temporary PCM removed on Close, err=%v", err)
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

func TestCheckAvailableDetectsMissingFfmpeg(t *testing.T) {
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
	if err := mgr.CheckAvailable(context.Background(), cfg); !errors.Is(err, ErrFfmpeg) {
		t.Fatalf("expected ErrFfmpeg for missing ffmpeg binary, got %v", err)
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
