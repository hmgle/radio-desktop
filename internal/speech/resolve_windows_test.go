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
	cargoBin := filepath.Join(tmpHome, ".cargo", "bin")
	if err := os.MkdirAll(localBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cargoBin, 0o755); err != nil {
		t.Fatal(err)
	}

	// An extensionless file in an earlier fallback dir must not shadow a valid .cmd/.exe later.
	if err := os.WriteFile(filepath.Join(localBin, "uv"), []byte("not-a-windows-exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(cargoBin, "uv.cmd")
	if err := os.WriteFile(want, []byte("@echo off\r\necho uv 0.11.6\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("PATHEXT", ".EXE;.CMD")
	t.Setenv("CARGO_HOME", "")

	got := resolveToolPath("uv")
	if !strings.EqualFold(got, want) {
		t.Fatalf("resolveToolPath(uv) = %q, want %q", got, want)
	}
}
