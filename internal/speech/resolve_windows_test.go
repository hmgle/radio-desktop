//go:build windows

package speech

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveToolPathWindowsNativeLookPath(t *testing.T) {
	tmpHome := t.TempDir()
	localBin := filepath.Join(tmpHome, ".local", "bin")
	scoopShims := filepath.Join(tmpHome, "scoop", "shims")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scoopShims, 0o755); err != nil {
		t.Fatal(err)
	}

	// An extensionless file in an earlier fallback dir must not shadow a valid .cmd/.exe later.
	if err := os.WriteFile(filepath.Join(localBin, "ffmpeg"), []byte("not-a-windows-exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(scoopShims, "ffmpeg.cmd")
	if err := os.WriteFile(want, []byte("@echo off\r\necho ffmpeg version 7.0\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("PATHEXT", ".EXE;.CMD")

	got := Config{FfmpegPath: "ffmpeg"}.ResolvedFFmpegPath()
	if !strings.EqualFold(got, want) {
		t.Fatalf("ResolvedFFmpegPath(ffmpeg) = %q, want %q", got, want)
	}
}
