package translate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"radio-desktop/internal/model"
)

func TestManifestMatchesPinnedMozillaBaseMemoryFullVocab(t *testing.T) {
	specs := Manifest()
	if len(specs) != 2 {
		t.Fatalf("len(specs) = %d, want 2", len(specs))
	}
	byID := map[string]ModelSpec{}
	for _, s := range specs {
		byID[s.ID] = s
		if s.License != "MPL-2.0" || s.VocabMode != VocabModeFull || s.Architecture != "base-memory" {
			t.Fatalf("unexpected metadata for %s: %+v", s.ID, s)
		}
		for _, f := range s.Files {
			if strings.Contains(f.Path, "lex.") {
				t.Fatalf("full-vocab pack %s must not include shortlist file %s", s.ID, f.Path)
			}
			if !strings.Contains(f.URL, "XXNEO/firefox-translations-models-v2/resolve/cefc51395452c9040c64ac25a9f0e31a2a8719ed/") {
				t.Fatalf("unexpected model URL: %s", f.URL)
			}
			if len(f.SHA256) != 64 || len(f.CompressedSHA256) != 64 {
				t.Fatalf("invalid sha256 in %s/%s", s.ID, f.Path)
			}
		}
	}
	if len(byID[PackEnZh].Files) != 3 {
		t.Fatalf("en-zh files = %d, want 3 (model + srcvocab + trgvocab)", len(byID[PackEnZh].Files))
	}
	if len(byID[PackZhEn].Files) != 2 {
		t.Fatalf("zh-en files = %d, want 2 (model + shared vocab)", len(byID[PackZhEn].Files))
	}
}

func makeZstdFixture(t *testing.T, payload []byte) (compressed []byte, compSHA, rawSHA string) {
	t.Helper()
	var buf bytes.Buffer
	enc, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enc.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	compressed = buf.Bytes()
	cs := sha256.Sum256(compressed)
	rs := sha256.Sum256(payload)
	return compressed, hex.EncodeToString(cs[:]), hex.EncodeToString(rs[:])
}

func TestInstallVerifyResumeAndCorruptReject(t *testing.T) {
	modelRaw := bytes.Repeat([]byte("M"), 2048)
	vocabRaw := bytes.Repeat([]byte("V"), 512)
	modelZst, modelZstSHA, modelRawSHA := makeZstdFixture(t, modelRaw)
	vocabZst, vocabZstSHA, vocabRawSHA := makeZstdFixture(t, vocabRaw)

	var rangeRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		switch {
		case strings.HasSuffix(r.URL.Path, "model.zhen.intgemm.alphas.bin.zst"):
			body = modelZst
		case strings.HasSuffix(r.URL.Path, "vocab.zhen.spm.zst"):
			body = vocabZst
		default:
			http.NotFound(w, r)
			return
		}
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			rangeRequests.Add(1)
			var start int
			_, _ = fmt.Sscanf(rng, "bytes=%d-", &start)
			if start >= 0 && start < len(body) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(body)-1, len(body)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(body[start:])
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	spec := ModelSpec{
		ID:             PackZhEn,
		Version:        "3.1",
		Architecture:   "base-memory",
		SourceLanguage: "zh-Hans",
		TargetLanguage: "en",
		VocabMode:      VocabModeFull,
		License:        "MPL-2.0",
		Files: []ModelFile{
			{
				Role:             "model",
				Path:             "model.zhen.intgemm.alphas.bin",
				URL:              srv.URL + "/zh-Hans_en/model.zhen.intgemm.alphas.bin.zst",
				CompressedSize:   int64(len(modelZst)),
				CompressedSHA256: modelZstSHA,
				Size:             int64(len(modelRaw)),
				SHA256:           modelRawSHA,
			},
			{
				Role:             "vocab",
				Path:             "vocab.zhen.spm",
				URL:              srv.URL + "/zh-Hans_en/vocab.zhen.spm.zst",
				CompressedSize:   int64(len(vocabZst)),
				CompressedSHA256: vocabZstSHA,
				Size:             int64(len(vocabRaw)),
				SHA256:           vocabRawSHA,
			},
		},
	}

	mgr := NewManager()
	mgr.specsFn = func() []ModelSpec { return []ModelSpec{spec} }
	dataDir := t.TempDir()
	cfg := Config{DataDir: dataDir, Transport: srv.Client().Transport}

	// Seed a partial .zst file to exercise HTTP Range resume.
	stageDir := filepath.Join(StagingDir(dataDir), PackZhEn)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, "model.zhen.intgemm.alphas.bin.zst.part"), modelZst[:len(modelZst)/2], 0o644); err != nil {
		t.Fatal(err)
	}

	if err := mgr.InstallModel(context.Background(), cfg, PackZhEn, nil); err != nil {
		t.Fatalf("InstallModel: %v", err)
	}
	if rangeRequests.Load() == 0 {
		t.Fatalf("expected HTTP Range resume request")
	}
	if !mgr.ModelPresent(cfg, PackZhEn) {
		t.Fatalf("expected ModelPresent=true")
	}
	if err := mgr.VerifyModel(context.Background(), cfg, PackZhEn); err != nil {
		t.Fatalf("VerifyModel: %v", err)
	}
	mp, sv, tv, err := mgr.ModelPaths(cfg, PackZhEn)
	if err != nil || mp == "" || sv == "" || sv != tv {
		t.Fatalf("ModelPaths unexpected: mp=%q sv=%q tv=%q err=%v", mp, sv, tv, err)
	}

	// Corrupt 1 byte on disk and verify integrity check fails.
	rawPath := modelFilePath(dataDir, PackZhEn, "vocab.zhen.spm")
	b, _ := os.ReadFile(rawPath)
	b[0] ^= 0xff
	if err := os.WriteFile(rawPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.VerifyModel(context.Background(), cfg, PackZhEn); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("expected ErrIntegrity on corrupted file, got %v", err)
	}

	// Reject bad compressed hash during install (after removing existing).
	if _, err := mgr.RemoveModel(cfg, PackZhEn); err != nil {
		t.Fatal(err)
	}
	badSpec := spec
	badSpec.Files = append([]ModelFile(nil), spec.Files...)
	badSpec.Files[0].CompressedSHA256 = strings.Repeat("0", 64)
	mgr.specsFn = func() []ModelSpec { return []ModelSpec{badSpec} }
	if err := mgr.InstallModel(context.Background(), cfg, PackZhEn, nil); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("expected ErrIntegrity for bad compressed hash, got %v", err)
	}
	if mgr.ModelPresent(cfg, PackZhEn) {
		t.Fatalf("corrupt install must not leave model present")
	}
}

func TestDetectDirectionAndSkip(t *testing.T) {
	enCues := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "Welcome back to the show. I'm your host, Sarah."},
		{StartMs: 2000, EndMs: 4000, Text: "Inflation fell from 3.2 percent to 2.8 percent in May."},
	}
	if got := DetectDirection(enCues, ""); got != DirectionEnZh {
		t.Fatalf("enCues direction = %q, want %q", got, DirectionEnZh)
	}

	zhCues := []model.PodcastTranscriptCue{
		{StartMs: 0, EndMs: 2000, Text: "欢迎回到今天的节目，我们聊聊 AI 和 API 设计。"},
		{StartMs: 2000, EndMs: 4000, Text: "五月份通胀率从百分之三点二降到了百分之二点八。"},
	}
	if got := DetectDirection(zhCues, ""); got != DirectionZhEn {
		t.Fatalf("zhCues direction = %q, want %q", got, DirectionZhEn)
	}

	if !ShouldSkipTranslation("  12345 ... ! ") {
		t.Fatalf("punctuation/digits should be skipped")
	}
	if ShouldSkipTranslation("Hello!") {
		t.Fatalf("lexical cue must not be skipped")
	}
}

func TestCacheLifecycleInvalidationAndProtection(t *testing.T) {
	dataDir := t.TempDir()
	media := model.PodcastEpisodeMedia{URL: "https://cdn.example/ep1.mp3", Bytes: 1000, DurationMs: 60000}
	cue := model.PodcastTranscriptCue{StartMs: 0, EndMs: 2500, Text: "Hello world."}
	key := CueKey(cue)

	if err := SaveCache(dataDir, "ep-1", PackEnZh, media, map[string]string{key: "你好世界。"}); err != nil {
		t.Fatalf("SaveCache: %v", err)
	}
	if err := SaveCache(dataDir, "ep-2", PackEnZh, media, map[string]string{key: "你好世界。"}); err != nil {
		t.Fatalf("SaveCache ep-2: %v", err)
	}

	got, ok, err := LoadCache(dataDir, "ep-1", PackEnZh, media)
	if err != nil || !ok || got[key] != "你好世界。" {
		t.Fatalf("LoadCache mismatch: got=%v ok=%v err=%v", got, ok, err)
	}

	// Changed media invalidates cache.
	otherMedia := media
	otherMedia.Bytes = 2000
	if _, ok, err := LoadCache(dataDir, "ep-1", PackEnZh, otherMedia); err != nil || ok {
		t.Fatalf("expected stale cache miss on media change: ok=%v err=%v", ok, err)
	}

	// SanitizeCacheMedia strips loopback relay URLs and digests remote signed URLs.
	san := SanitizeCacheMedia(model.PodcastEpisodeMedia{URL: "http://127.0.0.1:44555/relay/sig/x"}, nil)
	if san.URL != "" {
		t.Fatalf("loopback URL should be stripped, got %q", san.URL)
	}
	signedMedia := model.PodcastEpisodeMedia{URL: "https://cdn.example/private.mp3?token=SUPERSECRET_SIG&exp=999", Bytes: 1234}
	if err := SaveCache(dataDir, "ep-signed", PackEnZh, signedMedia, map[string]string{key: "你好"}); err != nil {
		t.Fatalf("SaveCache signed: %v", err)
	}
	rawDisk, err := os.ReadFile(CachePath(dataDir, "ep-signed", PackEnZh))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawDisk), "SUPERSECRET_SIG") || strings.Contains(string(rawDisk), "cdn.example") {
		t.Fatalf("cache persisted plaintext remote signed URL: %s", string(rawDisk))
	}
	if !strings.Contains(string(rawDisk), `"modelVersion":"3.0"`) {
		t.Fatalf("cache missing bound modelVersion: %s", string(rawDisk))
	}
	if gotSigned, ok, err := LoadCache(dataDir, "ep-signed", PackEnZh, signedMedia); err != nil || !ok || gotSigned[key] != "你好" {
		t.Fatalf("LoadCache signed failed: got=%v ok=%v err=%v", gotSigned, ok, err)
	}
	// Mutating modelVersion on disk invalidates cache cleanly.
	tampered := strings.Replace(string(rawDisk), `"modelVersion":"3.0"`, `"modelVersion":"2.9"`, 1)
	if err := os.WriteFile(CachePath(dataDir, "ep-signed", PackEnZh), []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := LoadCache(dataDir, "ep-signed", PackEnZh, signedMedia); err != nil || ok {
		t.Fatalf("stale modelVersion should miss cache: ok=%v err=%v", ok, err)
	}
	_ = RemoveItemCaches(dataDir, "ep-signed")

	// Cleanup protects active ep-1 and removes ep-2, ignoring unrelated JSON files.
	unrelated := filepath.Join(CacheDir(dataDir), "notes.json")
	if err := os.WriteFile(unrelated, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	total, _, reclaim, _ := CacheStats(dataDir, "ep-1")
	if total != 2 || reclaim != 1 {
		t.Fatalf("CacheStats total=%d reclaim=%d, want 2/1", total, reclaim)
	}
	removed, _, skipped, err := CleanupCache(dataDir, "ep-1")
	if err != nil || removed != 1 || skipped != 1 {
		t.Fatalf("CleanupCache removed=%d skipped=%d err=%v", removed, skipped, err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated file must remain untouched")
	}
}

func TestWorkerSubprocessProtocolIdleReclaimAndCrashRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell mock worker test is unix-only")
	}
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "mock-worker.sh")
	script := `#!/bin/sh
if [ "$1" = "--probe" ]; then
  echo '{"ok":true,"version":"1","backend":"scalar","simdCompiled":false,"vocabMode":"full"}'
  exit 0
fi
while IFS= read -r line; do
  case "$line" in
    *'"op":"load"'*)
      echo '{"ok":true,"backend":"scalar","packId":"en-zh"}'
      ;;
    *'"op":"translate"'*)
      if echo "$line" | grep -q 'CRASH_ONCE'; then
        if [ ! -f "` + filepath.Join(dir, "crashed") + `" ]; then
          touch "` + filepath.Join(dir, "crashed") + `"
          exit 1
        fi
      fi
      req=$(echo "$line" | sed -n 's/.*"reqId":"\([^"]*\)".*/\1/p')
      echo "{\"ok\":true,\"reqId\":\"$req\",\"packId\":\"en-zh\",\"items\":[{\"key\":\"k1\",\"text\":\"译文\"}]}"
      ;;
    *'"op":"shutdown"'*)
      echo '{"ok":true}'
      exit 0
      ;;
  esac
done
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	w := NewWorker()
	w.idleTimeout = 120 * time.Millisecond
	w.selectFn = func(context.Context) (workerSelection, error) {
		return workerSelection{path: mockBin, backend: "scalar", simd: false}, nil
	}
	defer w.Close()

	// Crash once on first attempt, then recover transparently on retry.
	out, err := w.TranslateBatch(context.Background(), PackEnZh, "m", "s", "t", []BatchItem{{Key: "k1", Text: "CRASH_ONCE"}})
	if err != nil {
		t.Fatalf("TranslateBatch after crash restart: %v", err)
	}
	if len(out) != 1 || out[0].Text != "译文" {
		t.Fatalf("unexpected output: %+v", out)
	}

	// Wait for idle timeout and confirm worker reclaims process.
	time.Sleep(220 * time.Millisecond)
	w.mu.Lock()
	alive := w.cmd != nil
	w.mu.Unlock()
	if alive {
		t.Fatalf("expected idle worker to be reclaimed")
	}
}

func TestBundledWorkerProbeWhenPresent(t *testing.T) {
	// Production workerSearchDirs must never auto-probe os.Getwd() or parent dirs.
	wd, _ := os.Getwd()
	devBinDir := filepath.Join(wd, "..", "..", "resources", runtime.GOOS+"-"+runtime.GOARCH, "bin")
	for _, d := range workerSearchDirs() {
		if d == filepath.Clean(devBinDir) {
			t.Fatalf("workerSearchDirs must not auto-probe cwd/repo dir %q without explicit opt-in", d)
		}
	}
	if _, err := os.Stat(filepath.Join(devBinDir, workerBinaryName(portableWorkerBaseName))); err != nil {
		t.Skip("bundled radio-translate-worker not built in this environment")
	}
	t.Setenv("RADIO_TRANSLATE_DEV_WORKER_DIR", devBinDir)
	sel, err := selectWorkerBinary(context.Background())
	if err != nil {
		t.Fatalf("selectWorkerBinary with opt-in dev dir failed: %v", err)
	}
	if sel.backend == "" {
		t.Fatalf("expected non-empty backend from --probe")
	}
}

func TestDownloadWithResume416RangeValidationAndRetry(t *testing.T) {
	payload := bytes.Repeat([]byte("A"), 200)

	// 1. Continuous 416 with NO Range header must fail immediately after 1 request (no recursion/loop).
	t.Run("416_without_range_fails_once", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		}))
		defer srv.Close()

		part := filepath.Join(t.TempDir(), "f.zst.part")
		err := downloadWithResume(context.Background(), srv.Client(), "test-ua", srv.URL+"/m.zst", part, int64(len(payload)), nil)
		if err == nil {
			t.Fatalf("expected error on 416 without Range")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("416 without Range made %d requests, want 1", got)
		}
	})

	// 2. 416 with existing partial file resets partial ONCE; if server still returns 416, stops at 2 requests.
	t.Run("416_with_range_resets_once_then_stops", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		}))
		defer srv.Close()

		part := filepath.Join(t.TempDir(), "f.zst.part")
		if err := os.WriteFile(part, payload[:50], 0o644); err != nil {
			t.Fatal(err)
		}
		err := downloadWithResume(context.Background(), srv.Client(), "test-ua", srv.URL+"/m.zst", part, int64(len(payload)), nil)
		if err == nil {
			t.Fatalf("expected error on persistent 416")
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("persistent 416 with partial made %d requests, want 2", got)
		}
	})

	// 3. 416 with existing partial file resets once and succeeds on 200.
	t.Run("416_with_range_recovers_on_200", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if n == 1 && r.Header.Get("Range") != "" {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		part := filepath.Join(t.TempDir(), "f.zst.part")
		if err := os.WriteFile(part, payload[:50], 0o644); err != nil {
			t.Fatal(err)
		}
		if err := downloadWithResume(context.Background(), srv.Client(), "test-ua", srv.URL+"/m.zst", part, int64(len(payload)), nil); err != nil {
			t.Fatalf("expected recovery on 200 after 416 reset, got %v", err)
		}
		got, _ := os.ReadFile(part)
		if !bytes.Equal(got, payload) {
			t.Fatalf("downloaded payload mismatch: len=%d", len(got))
		}
	})

	// 4. 206 with mismatched Content-Range start is rejected and retried cleanly from 0.
	t.Run("206_mismatched_content_range_rejected", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if n == 1 {
				// Bogus start=0 when Range asked for bytes=50-
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		part := filepath.Join(t.TempDir(), "f.zst.part")
		if err := os.WriteFile(part, payload[:50], 0o644); err != nil {
			t.Fatal(err)
		}
		if err := downloadWithResume(context.Background(), srv.Client(), "test-ua", srv.URL+"/m.zst", part, int64(len(payload)), nil); err != nil {
			t.Fatalf("expected clean fallback after bad 206 Content-Range, got %v", err)
		}
		got, _ := os.ReadFile(part)
		if !bytes.Equal(got, payload) {
			t.Fatalf("payload corrupted after bad 206: len=%d", len(got))
		}
	})

	// 5. Transient 503 then truncated body then valid 206 resume completes cleanly.
	t.Run("transient_503_and_truncated_resume", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch calls.Add(1) {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
			case 2:
				// Return first half only (truncated).
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload[:80])
			default:
				if r.Header.Get("Range") != "bytes=80-" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 80-%d/%d", len(payload)-1, len(payload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[80:])
			}
		}))
		defer srv.Close()

		part := filepath.Join(t.TempDir(), "f.zst.part")
		if err := downloadWithResume(context.Background(), srv.Client(), "test-ua", srv.URL+"/m.zst", part, int64(len(payload)), nil); err != nil {
			t.Fatalf("expected retry + resume to succeed, got %v", err)
		}
		got, _ := os.ReadFile(part)
		if !bytes.Equal(got, payload) {
			t.Fatalf("resumed payload mismatch: len=%d", len(got))
		}
	})
}

func TestSelectWorkerBinaryProbeCacheAndMemoization(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh mock worker test")
	}
	dir := t.TempDir()
	probeCountFile := filepath.Join(dir, "probe.count")
	translateCountFile := filepath.Join(dir, "translate.count")
	mockBin := filepath.Join(dir, "mock-worker.sh")
	script := `#!/bin/sh
if [ "$1" = "--probe" ]; then
  echo x >> "` + probeCountFile + `"
  echo '{"ok":true,"version":"1","backend":"scalar","simdCompiled":false,"vocabMode":"full"}'
  exit 0
fi
while IFS= read -r line; do
  case "$line" in
    *'"op":"load"'*)
      echo '{"ok":true,"backend":"scalar","packId":"en-zh"}'
      ;;
    *'"op":"translate"'*)
      echo x >> "` + translateCountFile + `"
      req=$(echo "$line" | sed -n 's/.*"reqId":"\([^"]*\)".*/\1/p')
      echo "{\"ok\":true,\"reqId\":\"$req\",\"packId\":\"en-zh\",\"items\":[{\"key\":\"k1\",\"text\":\"好的\"}]}"
      ;;
    *'"op":"shutdown"'*)
      echo '{"ok":true}'
      exit 0
      ;;
  esac
done
`
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RADIO_TRANSLATE_WORKER", mockBin)

	// 1. selectWorkerBinary caches --probe across repeated calls.
	for range 5 {
		sel, err := selectWorkerBinary(context.Background())
		if err != nil || sel.path != mockBin || sel.backend != "scalar" {
			t.Fatalf("selectWorkerBinary unexpected: sel=%+v err=%v", sel, err)
		}
	}
	rawCount, err := os.ReadFile(probeCountFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(strings.Split(strings.TrimSpace(string(rawCount)), "\n")); got != 1 {
		t.Fatalf("expected 1 --probe execution across 5 calls, got %d", got)
	}

	// 2. Worker.TranslateBatch deduplicates in-batch and serves repeats from LRU memo cache.
	w := NewWorker()
	defer w.Close()
	out1, err := w.TranslateBatch(context.Background(), PackEnZh, "m1", "s1", "t1", []BatchItem{
		{Key: "k1", Text: "Yeah."},
		{Key: "k2", Text: "  Yeah.  "},
	})
	if err != nil || len(out1) != 2 || out1[0].Text != "好的" || out1[1].Text != "好的" {
		t.Fatalf("first batch unexpected: out=%+v err=%v", out1, err)
	}
	out2, err := w.TranslateBatch(context.Background(), PackEnZh, "m1", "s1", "t1", []BatchItem{
		{Key: "k3", Text: "Yeah."},
	})
	if err != nil || len(out2) != 1 || out2[0].Text != "好的" {
		t.Fatalf("second memoized batch unexpected: out=%+v err=%v", out2, err)
	}
	tCountRaw, err := os.ReadFile(translateCountFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(strings.Split(strings.TrimSpace(string(tCountRaw)), "\n")); got != 1 {
		t.Fatalf("expected 1 worker translate call across duplicate+repeat batches, got %d", got)
	}
}

func BenchmarkSelectWorkerBinaryCached(b *testing.B) {
	if runtime.GOOS == "windows" {
		b.Skip("POSIX sh mock worker")
	}
	mockBin := filepath.Join(b.TempDir(), "mock-worker.sh")
	script := "#!/bin/sh\necho '{\"ok\":true,\"version\":\"1\",\"backend\":\"scalar\",\"simdCompiled\":false,\"vocabMode\":\"full\"}'\n"
	if err := os.WriteFile(mockBin, []byte(script), 0o755); err != nil {
		b.Fatal(err)
	}
	b.Setenv("RADIO_TRANSLATE_WORKER", mockBin)
	if _, err := selectWorkerBinary(context.Background()); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := selectWorkerBinary(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTranslateBatchMemoHit(b *testing.B) {
	w := NewWorker()
	defer w.Close()
	w.memo.put(textMemoKey{packID: PackEnZh, modelPath: "m", text: "Thank you."}, "谢谢。")
	items := []BatchItem{
		{Key: "k1", Text: "Thank you."},
		{Key: "k2", Text: "  Thank  you. "},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, err := w.TranslateBatch(context.Background(), PackEnZh, "m", "s", "t", items)
		if err != nil || len(out) != 2 || out[0].Text != "谢谢。" {
			b.Fatalf("unexpected: out=%+v err=%v", out, err)
		}
	}
}
