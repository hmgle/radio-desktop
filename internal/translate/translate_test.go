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

	// SanitizeCacheMedia strips loopback relay URLs.
	san := SanitizeCacheMedia(model.PodcastEpisodeMedia{URL: "http://127.0.0.1:44555/relay/sig/x"}, nil)
	if san.URL != "" {
		t.Fatalf("loopback URL should be stripped, got %q", san.URL)
	}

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
	sel, err := selectWorkerBinary(context.Background())
	if errors.Is(err, ErrWorkerMissing) {
		t.Skip("bundled radio-translate-worker not built in this environment")
	}
	if err != nil {
		t.Fatalf("selectWorkerBinary failed: %v", err)
	}
	if sel.backend == "" {
		t.Fatalf("expected non-empty backend from --probe")
	}
}
