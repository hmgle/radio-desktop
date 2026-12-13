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

func main() {
	goos := flag.String("goos", "", "target GOOS (defaults to go env GOOS)")
	goarch := flag.String("goarch", "", "target GOARCH (defaults to go env GOARCH)")
	flag.Parse()

	targetOS := strings.TrimSpace(*goos)
	if targetOS == "" {
		targetOS = goEnv("GOOS", runtime.GOOS)
	}
	if targetOS != "darwin" {
		return
	}
	targetArch := strings.TrimSpace(*goarch)
	if targetArch == "" {
		targetArch = goEnv("GOARCH", runtime.GOARCH)
	}
	if targetArch != "arm64" && targetArch != "amd64" {
		fmt.Fprintf(os.Stderr, "unsupported macOS helper architecture: %s\n", targetArch)
		os.Exit(1)
	}

	// Remove stale darwin-* helper outputs so only the target architecture ships.
	for _, arch := range []string{"arm64", "amd64"} {
		_ = os.RemoveAll(filepath.Join("resources", "darwin-"+arch))
	}

	outPath := filepath.Join("resources", "darwin-"+targetArch, "bin", "radio-speech-worker")
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", filepath.Dir(outPath), err)
		os.Exit(1)
	}

	cmd := exec.Command("go", "build", "-trimpath", "-o", outPath, "./cmd/radio-speech-worker")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(),
		"CGO_ENABLED=0",
		"GOOS=darwin",
		"GOARCH="+targetArch,
	)
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "build macOS speech helper (%s): %v\n", targetArch, err)
		os.Exit(1)
	}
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
