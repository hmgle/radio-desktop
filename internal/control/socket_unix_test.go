//go:build unix

package control

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// shortTempDir creates a short temporary directory under /tmp so Unix socket
// paths stay well under macOS's 104-byte sun_path limit (where t.TempDir()
// under /var/folders/... can exceed 96 bytes).
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rdc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func newTestTransport(t *testing.T, name string) Transport {
	t.Helper()
	tr, err := NewUnixTransport(filepath.Join(shortTempDir(t), name), &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestIdentityHashAndSocketSafety(t *testing.T) {
	prod := Identity{Identifier: "com.hmgle.radio-desktop", Name: "radio-desktop"}.Hash()
	dev := Identity{Identifier: "com.hmgle.radio-desktop.dev", Name: "radio-desktop"}.Hash()
	if prod == dev {
		t.Fatalf("dev and prod identity hashes collided: %s", prod)
	}

	// XDG fallback warns on stderr and keeps path within sun_path limit.
	t.Setenv(EnvSocketPath, "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	var stderr bytes.Buffer
	tr, err := ResolveDefaultTransport(DefaultIdentity(), &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Endpoint()) > maxUnixSocketPath {
		t.Fatalf("socket path too long: %d (%s)", len(tr.Endpoint()), tr.Endpoint())
	}

	// Symlink directory must be rejected.
	base := shortTempDir(t)
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	symTr, err := NewUnixTransport(filepath.Join(linkDir, "c.sock"), &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := symTr.Listen(); err == nil {
		t.Fatal("expected Listen to reject symlink directory")
	}

	// Non-private directory must be rejected on Dial.
	pubDir := filepath.Join(base, "pub")
	if err := os.MkdirAll(pubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(pubDir, 0o755)
	pubTr, err := NewUnixTransport(filepath.Join(pubDir, "c.sock"), &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pubTr.Dial(context.Background()); err == nil {
		t.Fatal("expected Dial to reject non-private directory")
	}

	// Closing a started server removes the Unix socket file cleanly.
	sock := filepath.Join(base, "rm.sock")
	rmTr, err := NewUnixTransport(sock, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(rmTr, newFakeBackend(), nil)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("expected socket to be removed on Close, stat err=%v", err)
	}
}
