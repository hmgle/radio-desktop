package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBuildWorkersInstallsPortableAndOptionalSIMDAndPrunesSiblingArch(t *testing.T) {
	root := t.TempDir()
	otherPortable := workerPath(root, "darwin", "amd64", portableBaseName)
	otherSIMD := workerPath(root, "darwin", "amd64", simdBaseName)
	otherUnrelated := filepath.Join(root, "resources", "darwin-amd64", "bin", "radio-speech-worker")
	if err := os.MkdirAll(filepath.Dir(otherPortable), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{otherPortable, otherSIMD, otherUnrelated} {
		if err := os.WriteFile(p, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	compile := func(_ string, _ string, _ string, feature, outPath string) error {
		return os.WriteFile(outPath, []byte("bin-"+feature), 0o755)
	}
	probe := func(_ string) (probeResult, error) {
		return probeResult{OK: true, Backend: "i8mm+neon64", SimdCompiled: true}, nil
	}

	if err := buildWorkers(root, "darwin", "arm64", false, compile, probe); err != nil {
		t.Fatalf("buildWorkers: %v", err)
	}
	for _, base := range []string{portableBaseName, simdBaseName} {
		if _, err := os.Stat(workerPath(root, "darwin", "arm64", base)); err != nil {
			t.Fatalf("missing arm64 %s: %v", base, err)
		}
		if _, err := os.Stat(workerPath(root, "darwin", "amd64", base)); !os.IsNotExist(err) {
			t.Fatalf("stale amd64 %s should have been removed", base)
		}
	}
	if _, err := os.Stat(otherUnrelated); err != nil {
		t.Fatalf("unrelated helper must be preserved: %v", err)
	}
}

func TestBuildWorkersFallsBackToPortableWhenSIMDFailsOrDegrades(t *testing.T) {
	root := t.TempDir()
	// Pre-seed stale SIMD binary to verify failure cleans it up.
	staleSIMD := workerPath(root, runtime.GOOS, runtime.GOARCH, simdBaseName)
	if err := os.MkdirAll(filepath.Dir(staleSIMD), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staleSIMD, []byte("stale"), 0o755); err != nil {
		t.Fatal(err)
	}

	compile := func(_ string, _ string, _ string, feature, outPath string) error {
		if feature == "simd" {
			return errors.New("msvc flag unsupported")
		}
		return os.WriteFile(outPath, []byte("portable"), 0o755)
	}
	if err := buildWorkers(root, runtime.GOOS, runtime.GOARCH, false, compile, nil); err != nil {
		t.Fatalf("expected portable fallback to succeed, got %v", err)
	}
	if _, err := os.Stat(workerPath(root, runtime.GOOS, runtime.GOARCH, portableBaseName)); err != nil {
		t.Fatalf("portable binary missing: %v", err)
	}
	if _, err := os.Stat(staleSIMD); !os.IsNotExist(err) {
		t.Fatalf("stale SIMD binary should be removed on SIMD build failure")
	}

	// Now simulate SIMD compiling but probing as scalar: should also drop SIMD binary.
	compileOK := func(_ string, _ string, _ string, feature, outPath string) error {
		return os.WriteFile(outPath, []byte(feature), 0o755)
	}
	degradedProbe := func(_ string) (probeResult, error) {
		return probeResult{OK: true, Backend: "scalar", SimdCompiled: false}, nil
	}
	if err := buildWorkers(root, runtime.GOOS, runtime.GOARCH, false, compileOK, degradedProbe); err != nil {
		t.Fatalf("degraded probe should fall back cleanly: %v", err)
	}
	if _, err := os.Stat(staleSIMD); !os.IsNotExist(err) {
		t.Fatalf("degraded scalar SIMD binary should not be installed")
	}
}
