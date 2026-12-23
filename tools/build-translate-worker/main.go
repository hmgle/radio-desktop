// Command build-translate-worker builds the isolated native Rust translation
// worker(s) into resources/<goos>-<goarch>/bin/ before `mygo build` packages
// the desktop app.
//
// Always builds the portable scalar worker (`radio-translate-worker[.exe]`)
// using the upstream fxtranslate crate without C++ SIMD assumptions, so all
// CPUs (including older x86_64 without AVX2, Apple M1 without i8mm, and
// Windows MSVC) have a safe fallback that can never SIGILL.
//
// On amd64 and arm64 hosts where the SIMD C++ shim builds cleanly, it also
// builds `radio-translate-worker-simd[.exe]`. If the SIMD build fails or
// degrades to scalar, it logs a notice and leaves only the portable worker
// installed rather than breaking the build.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	portableBaseName = "radio-translate-worker"
	simdBaseName     = "radio-translate-worker-simd"
)

type probeResult struct {
	OK           bool   `json:"ok"`
	Backend      string `json:"backend"`
	SimdCompiled bool   `json:"simdCompiled"`
}

func main() {
	goos := flag.String("goos", "", "target GOOS (defaults to go env GOOS)")
	goarch := flag.String("goarch", "", "target GOARCH (defaults to go env GOARCH)")
	skipSIMD := flag.Bool("skip-simd", false, "only build the portable worker")
	flag.Parse()

	if strings.TrimSpace(os.Getenv("RADIO_SKIP_TRANSLATE_WORKER")) == "1" {
		return
	}

	targetOS := strings.TrimSpace(*goos)
	if targetOS == "" {
		targetOS = goEnv("GOOS", runtime.GOOS)
	}
	targetArch := strings.TrimSpace(*goarch)
	if targetArch == "" {
		targetArch = goEnv("GOARCH", runtime.GOARCH)
	}

	if err := buildWorkers(".", targetOS, targetArch, *skipSIMD, compileRustWorker, probeBinary); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

func binaryFileName(base, targetOS string) string {
	if targetOS == "windows" {
		return base + ".exe"
	}
	return base
}

func workerPath(rootDir, targetOS, targetArch, base string) string {
	return filepath.Join(rootDir, "resources", targetOS+"-"+targetArch, "bin", binaryFileName(base, targetOS))
}

func rustTargetTriple(targetOS, targetArch string) (string, error) {
	switch targetOS + "/" + targetArch {
	case "linux/amd64":
		return "x86_64-unknown-linux-gnu", nil
	case "linux/arm64":
		return "aarch64-unknown-linux-gnu", nil
	case "darwin/amd64":
		return "x86_64-apple-darwin", nil
	case "darwin/arm64":
		return "aarch64-apple-darwin", nil
	case "windows/amd64":
		return "x86_64-pc-windows-msvc", nil
	case "windows/arm64":
		return "aarch64-pc-windows-msvc", nil
	default:
		return "", fmt.Errorf("unsupported translate worker target: %s/%s", targetOS, targetArch)
	}
}

func buildWorkers(
	rootDir, targetOS, targetArch string,
	skipSIMD bool,
	compile func(rootDir, targetOS, targetArch, feature, outPath string) error,
	probe func(binPath string) (probeResult, error),
) error {
	if _, err := rustTargetTriple(targetOS, targetArch); err != nil {
		return err
	}

	outDir := filepath.Join(rootDir, "resources", targetOS+"-"+targetArch, "bin")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", outDir, err)
	}

	portableOut := workerPath(rootDir, targetOS, targetArch, portableBaseName)
	portableTmp := portableOut + ".tmp"
	_ = os.Remove(portableTmp)
	if err := compile(rootDir, targetOS, targetArch, "portable", portableTmp); err != nil {
		_ = os.Remove(portableTmp)
		pruneEmptyTargetDirs(rootDir, targetOS, targetArch)
		return fmt.Errorf("build portable translate worker (%s/%s): %w", targetOS, targetArch, err)
	}
	if err := os.Rename(portableTmp, portableOut); err != nil {
		_ = os.Remove(portableTmp)
		return fmt.Errorf("install portable translate worker (%s/%s): %w", targetOS, targetArch, err)
	}

	simdOut := workerPath(rootDir, targetOS, targetArch, simdBaseName)
	simdTmp := simdOut + ".tmp"
	_ = os.Remove(simdTmp)
	if skipSIMD {
		_ = os.Remove(simdOut)
	} else if err := compile(rootDir, targetOS, targetArch, "simd", simdTmp); err != nil {
		fmt.Fprintf(os.Stderr, "note: optional SIMD translate worker skipped for %s/%s: %v\n", targetOS, targetArch, err)
		_ = os.Remove(simdTmp)
		_ = os.Remove(simdOut)
	} else {
		keepSIMD := true
		if targetOS == runtime.GOOS && targetArch == runtime.GOARCH && probe != nil {
			res, perr := probe(simdTmp)
			if perr != nil || !res.OK || !res.SimdCompiled || res.Backend == "" || res.Backend == "scalar" {
				fmt.Fprintf(os.Stderr, "note: SIMD translate worker degraded or failed probe for %s/%s (backend=%q, err=%v); keeping portable worker only\n", targetOS, targetArch, res.Backend, perr)
				keepSIMD = false
			}
		}
		if keepSIMD {
			if err := os.Rename(simdTmp, simdOut); err != nil {
				_ = os.Remove(simdTmp)
				return fmt.Errorf("install SIMD translate worker (%s/%s): %w", targetOS, targetArch, err)
			}
		} else {
			_ = os.Remove(simdTmp)
			_ = os.Remove(simdOut)
		}
	}

	// Remove managed translate workers from sibling architectures of the same OS
	// so MyGo packaging never sees stale cross-arch resources.
	for _, otherArch := range []string{"amd64", "arm64"} {
		if otherArch == targetArch {
			continue
		}
		for _, base := range []string{portableBaseName, simdBaseName} {
			p := workerPath(rootDir, targetOS, otherArch, base)
			_ = os.Remove(p)
			_ = os.Remove(p + ".tmp")
		}
		pruneEmptyTargetDirs(rootDir, targetOS, otherArch)
	}
	return nil
}

func pruneEmptyTargetDirs(rootDir, targetOS, targetArch string) {
	archDir := filepath.Join(rootDir, "resources", targetOS+"-"+targetArch)
	binDir := filepath.Join(archDir, "bin")
	_ = os.Remove(binDir)
	_ = os.Remove(archDir)
}

func compileRustWorker(rootDir, targetOS, targetArch, feature, outPath string) error {
	manifest := filepath.Join(rootDir, "rust", "radio-translate-worker", "Cargo.toml")
	targetDir := filepath.Join(rootDir, "rust", "radio-translate-worker", "target", feature)
	triple, err := rustTargetTriple(targetOS, targetArch)
	if err != nil {
		return err
	}

	native := targetOS == runtime.GOOS && targetArch == runtime.GOARCH
	args := []string{
		"build",
		"--release",
		"--locked",
		"--manifest-path", manifest,
		"--target-dir", targetDir,
		"--no-default-features",
		"--features", feature,
	}
	if !native {
		args = append(args, "--target", triple)
	}

	cmd := exec.Command("cargo", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	env := append([]string(nil), os.Environ()...)
	if feature == "simd" {
		// Make SIMD build fail explicitly rather than silently producing a duplicate scalar binary.
		env = append(env, "FXTRANSLATE_REQUIRE_SIMD=1")
	}
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		return err
	}

	binName := binaryFileName(portableBaseName, targetOS)
	var built string
	if native {
		built = filepath.Join(targetDir, "release", binName)
	} else {
		built = filepath.Join(targetDir, triple, "release", binName)
	}
	data, err := os.ReadFile(built)
	if err != nil {
		return fmt.Errorf("read built worker %s: %w", built, err)
	}
	mode := os.FileMode(0o755)
	if targetOS == "windows" {
		mode = 0o644
	}
	return os.WriteFile(outPath, data, mode)
}

func probeBinary(binPath string) (probeResult, error) {
	out, err := exec.Command(binPath, "--probe").Output()
	if err != nil {
		return probeResult{}, err
	}
	var res probeResult
	if err := json.Unmarshal(out, &res); err != nil {
		return probeResult{}, err
	}
	return res, nil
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
