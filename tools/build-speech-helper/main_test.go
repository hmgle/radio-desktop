package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildHelperPreservesUnrelatedFilesOnSuccessAndFailure(t *testing.T) {
	root := t.TempDir()

	// Seed unrelated files under both darwin-arm64 and darwin-amd64 plus an old amd64 helper.
	armExisting := filepath.Join(root, "resources", "darwin-arm64", "existing")
	amdExisting := filepath.Join(root, "resources", "darwin-amd64", "existing")
	amdBinOther := filepath.Join(root, "resources", "darwin-amd64", "bin", "other-tool")
	oldAmdHelper := helperPath(root, "amd64")
	for _, p := range []string{armExisting, amdExisting, amdBinOther, oldAmdHelper} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("keep:"+filepath.Base(p)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Failed build must leave unrelated files AND existing helper untouched and clean up .tmp.
	err := buildHelper(root, "darwin", "arm64", func(tmpOut, arch string) error {
		if err := os.WriteFile(tmpOut, []byte("partial"), 0o755); err != nil {
			return err
		}
		return errors.New("compile failed")
	})
	if err == nil {
		t.Fatalf("expected compile error")
	}
	for _, p := range []string{armExisting, amdExisting, amdBinOther, oldAmdHelper} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("failed build must preserve %s: %v", p, statErr)
		}
	}
	if _, statErr := os.Stat(helperPath(root, "arm64") + ".tmp"); !os.IsNotExist(statErr) {
		t.Fatalf("expected .tmp cleaned up on failure, got err=%v", statErr)
	}

	// 2. Successful arm64 build writes arm64 helper, removes ONLY old amd64 helper, and preserves unrelated files.
	err = buildHelper(root, "darwin", "arm64", func(tmpOut, arch string) error {
		if arch != "arm64" {
			t.Fatalf("unexpected arch %q", arch)
		}
		return os.WriteFile(tmpOut, []byte("arm64-helper"), 0o755)
	})
	if err != nil {
		t.Fatalf("buildHelper success failed: %v", err)
	}
	if got, err := os.ReadFile(helperPath(root, "arm64")); err != nil || string(got) != "arm64-helper" {
		t.Fatalf("expected installed arm64 helper, got %q err=%v", string(got), err)
	}
	if _, statErr := os.Stat(oldAmdHelper); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale amd64 helper removed, got err=%v", statErr)
	}
	for _, p := range []string{armExisting, amdExisting, amdBinOther} {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("successful build must preserve unrelated file %s: %v", p, statErr)
		}
	}

	// 3. Non-darwin GOOS is a no-op.
	if err := buildHelper(root, "linux", "amd64", func(string, string) error {
		return errors.New("should not compile on linux")
	}); err != nil {
		t.Fatalf("expected no-op on linux, got %v", err)
	}
}
