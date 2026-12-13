package speech

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const testRuntimeTarBz2Base64 = "QlpoOTFBWSZTWbTjdlIAAPXfgsrAQAP+oL/v3mB+595AAAMICDAA2WwhTCCaNGmTQeozUbUaD9UMmIBg1TJG9UzRqeo9Rppo0GE0AaaaYIBFKJkQfqjIaaHqAPU0NA2poyemp6l/2aN9nIY5iAXNSgpx5KdbO7o4MtEmHCokAwHP11VTzaCOH328QfOqyy1gqcb3EK5GBXxrrwCIoFmiZTDnwIMhRxMk4tg6IEQUBvIO6QWgWlhL1IO3b8E4qEUPNG6B4JnDbGWLytAI6jhsl0sjAFHIjGBxkYstDDW50mz/unYFLTtDFamyiEo1lt1xuHBpnkH0GLGGqn+uvylLJkMmUr2YzIh/i7kinChIWnG7KQA="

func testRuntimeFixture(t *testing.T, url string) ([]byte, RuntimeSpec) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(testRuntimeTarBz2Base64)
	if err != nil {
		t.Fatalf("decode test fixture: %v", err)
	}
	spec := RuntimeSpec{
		Archive: "sherpa-test.tar.bz2",
		URL:     url,
		Size:    int64(len(raw)),
		SHA256:  sha256Hex(raw),
		Files: []RuntimeLibFile{
			{
				Name:   "libonnxruntime.so",
				Size:   31,
				SHA256: "d0f586d69e632d6d8d5b0b5ae7ebcd54eee2b28d19f9906660d833017fdb2e62",
			},
			{
				Name:   "libsherpa-onnx-c-api.so",
				Size:   32,
				SHA256: "2f389a53def0a61f6c10cfa20ff5bcb8dfd4e70120a3f473256622354180f003",
			},
		},
	}
	return raw, spec
}

func TestRuntimeManifestIntegrity(t *testing.T) {
	m := RuntimeManifest()
	expectedPlatforms := []string{
		"darwin-amd64",
		"darwin-arm64",
		"linux-amd64",
		"linux-arm64",
		"windows-amd64",
		"windows-arm64",
	}
	for _, plat := range expectedPlatforms {
		spec, ok := m[plat]
		if !ok {
			t.Fatalf("missing platform %s in runtime manifest", plat)
		}
		if spec.Archive == "" || !strings.HasPrefix(spec.URL, "https://github.com/k2-fsa/sherpa-onnx/releases/download/v"+NativeRuntimeVersion+"/") {
			t.Fatalf("platform %s has unexpected URL %q", plat, spec.URL)
		}
		if spec.Size <= 0 || len(spec.SHA256) != 64 {
			t.Fatalf("platform %s has invalid archive metadata: size=%d sha256=%q", plat, spec.Size, spec.SHA256)
		}
		if len(spec.Files) < 2 {
			t.Fatalf("platform %s expected at least 2 library files, got %d", plat, len(spec.Files))
		}
		for _, f := range spec.Files {
			if f.Name == "" || f.Size <= 0 || len(f.SHA256) != 64 {
				t.Fatalf("platform %s invalid lib file %+v", plat, f)
			}
		}
	}
}

func TestInstallNativeRuntimeResumesFallsBackAndVerifies(t *testing.T) {
	var canonicalHits atomic.Int32
	var mirrorHits atomic.Int32
	var rawArchive []byte

	canonical := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		canonicalHits.Add(1)
		if r.URL.Path != "/sherpa-test.tar.bz2" {
			http.NotFound(w, r)
			return
		}
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			startStr := strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-")
			start, err := strconv.ParseInt(startStr, 10, 64)
			if err == nil && start >= 0 && start < int64(len(rawArchive)) {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(rawArchive)-1, len(rawArchive)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(rawArchive[start:])
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rawArchive)
	}))
	defer canonical.Close()

	rawArchive, spec := testRuntimeFixture(t, canonical.URL+"/sherpa-test.tar.bz2")

	// Corrupt mirror should fail integrity and fall back cleanly to canonical.
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		if r.URL.Path != "/mirror/runtime/sherpa-test.tar.bz2" {
			http.NotFound(w, r)
			return
		}
		bad := make([]byte, len(rawArchive))
		for i := range bad {
			bad[i] = 'X'
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bad)
	}))
	defer mirror.Close()

	dataDir := t.TempDir()
	// Seed a partial download prefix to exercise Range resume on canonical fallback.
	rtDir := NativeRuntimeDir(dataDir)
	if err := os.MkdirAll(rtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partialPath(filepath.Join(rtDir, spec.Archive)), rawArchive[:40], 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		DataDir:     dataDir,
		ModelMirror: mirror.URL + "/mirror",
	}
	var sawDownloading, sawExtracting bool
	err := installNativeRuntime(context.Background(), cfg, spec, func(p TaskProgress) {
		if p.Stage == "downloading" {
			sawDownloading = true
		}
		if p.Stage == "extracting" {
			sawExtracting = true
		}
	})
	if err != nil {
		t.Fatalf("installNativeRuntime: %v", err)
	}
	if !sawDownloading || !sawExtracting {
		t.Fatalf("expected downloading & extracting stages, got downloading=%v extracting=%v", sawDownloading, sawExtracting)
	}
	if mirrorHits.Load() == 0 || canonicalHits.Load() == 0 {
		t.Fatalf("expected both mirror (%d) and canonical (%d) hits", mirrorHits.Load(), canonicalHits.Load())
	}

	// Extracted libs must verify cleanly and archive must be cleaned up.
	if err := verifyNativeRuntimeFiles(context.Background(), rtDir, spec, NewVerificationCache()); err != nil {
		t.Fatalf("verifyNativeRuntimeFiles: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rtDir, spec.Archive)); !os.IsNotExist(err) {
		t.Fatalf("expected archive removed after extraction, stat err=%v", err)
	}
	// Ignored static archive entry must NOT be extracted.
	if _, err := os.Stat(filepath.Join(rtDir, "ignored.a")); !os.IsNotExist(err) {
		t.Fatalf("expected ignored.a not extracted, stat err=%v", err)
	}

	// Second install must be a fast no-op without hitting network.
	prevCanonical := canonicalHits.Load()
	if err := installNativeRuntime(context.Background(), cfg, spec, nil); err != nil {
		t.Fatalf("second installNativeRuntime: %v", err)
	}
	if canonicalHits.Load() != prevCanonical {
		t.Fatalf("expected verified runtime not to re-download")
	}

	// Tampering with an extracted library must fail verification.
	libPath := nativeRuntimeLibPath(dataDir, "libonnxruntime.so")
	if err := os.WriteFile(libPath, []byte("TAMPERED-ONNXRUNTIME-BINARY-PAY"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := verifyNativeRuntimeFiles(context.Background(), rtDir, spec, nil); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("expected ErrIntegrity on tampered lib, got %v", err)
	}
}

func TestInstallNativeRuntimeRejectsExtractedDigestMismatch(t *testing.T) {
	var rawArchive []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(rawArchive)
	}))
	defer srv.Close()

	rawArchive, spec := testRuntimeFixture(t, srv.URL+"/sherpa-test.tar.bz2")
	spec.Files[1].SHA256 = strings.Repeat("0", 64)

	dataDir := t.TempDir()
	err := installNativeRuntime(context.Background(), Config{DataDir: dataDir}, spec, nil)
	if !errors.Is(err, ErrIntegrity) {
		t.Fatalf("expected ErrIntegrity for extracted lib digest mismatch, got %v", err)
	}
	// Staged files must not be promoted into final destinations.
	for _, f := range spec.Files {
		if _, serr := os.Stat(nativeRuntimeLibPath(dataDir, f.Name)); !os.IsNotExist(serr) {
			t.Fatalf("expected %s not committed on integrity error", f.Name)
		}
	}
}
