// Command build-speech-helper builds the dedicated macOS speech worker helper
// into resources/darwin-<arch>/bin/radio-speech-worker before `mygo build`
// packages and signs the macOS app bundle. On Linux and Windows it is a no-op
// because the main binary self-executes in isolated worker mode.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const helperBinaryName = "radio-speech-worker"

func main() {
	goos := flag.String("goos", "", "target GOOS (defaults to go env GOOS)")
	goarch := flag.String("goarch", "", "target GOARCH (defaults to go env GOARCH)")
	flag.Parse()

	targetOS := strings.TrimSpace(*goos)
	if targetOS == "" {
		targetOS = goEnv("GOOS", runtime.GOOS)
	}
	targetArch := strings.TrimSpace(*goarch)
	if targetArch == "" {
		targetArch = goEnv("GOARCH", runtime.GOARCH)
	}

	if err := buildHelper(".", targetOS, targetArch, compileGoHelper); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

func helperPath(rootDir, arch string) string {
	return filepath.Join(rootDir, "resources", "darwin-"+arch, "bin", helperBinaryName)
}

func buildHelper(rootDir, targetOS, targetArch string, compile func(tmpOut, targetArch string) error) error {
	if targetOS != "darwin" {
		return nil
	}
	if targetArch != "arm64" && targetArch != "amd64" {
		return fmt.Errorf("unsupported macOS helper architecture: %s", targetArch)
	}

	outPath := helperPath(rootDir, targetArch)
	outDir := filepath.Dir(outPath)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", outDir, err)
	}

	tmpPath := outPath + ".tmp"
	_ = os.Remove(tmpPath)
	if err := compile(tmpPath, targetArch); err != nil {
		_ = os.Remove(tmpPath)
		pruneEmptyHelperDirs(rootDir, targetArch)
		return fmt.Errorf("build macOS speech helper (%s): %w", targetArch, err)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("install macOS speech helper (%s): %w", targetArch, err)
	}

	// Only after the target binary succeeds, remove the opposite architecture's
	// managed helper binary (leaving any unrelated files in resources/darwin-* intact).
	otherArch := "amd64"
	if targetArch == "amd64" {
		otherArch = "arm64"
	}
	otherPath := helperPath(rootDir, otherArch)
	_ = os.Remove(otherPath)
	_ = os.Remove(otherPath + ".tmp")
	pruneEmptyHelperDirs(rootDir, otherArch)
	return nil
}

// pruneEmptyHelperDirs removes only empty bin/ and darwin-<arch>/ directories
// created for the helper; os.Remove refuses non-empty directories, preserving
// any unrelated files.
func pruneEmptyHelperDirs(rootDir, arch string) {
	archDir := filepath.Join(rootDir, "resources", "darwin-"+arch)
	binDir := filepath.Join(archDir, "bin")
	_ = os.Remove(binDir)
	_ = os.Remove(archDir)
}

func compileGoHelper(tmpOut, targetArch string) error {
	cmd := exec.Command("go", "build", "-trimpath", "-o", tmpOut, "./cmd/radio-speech-worker")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(),
		"CGO_ENABLED=0",
		"GOOS=darwin",
		"GOARCH="+targetArch,
	)
	return cmd.Run()
}

func goEnv(key, fallback string) string {
	out, err := exec.Command("go", "env", key).Output()
	if err != nil {
		return fallback
	}
	if v := strings.TrimSpace(string(out)); v != "" {
		return v
	}
	return fallback
}
