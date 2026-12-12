package network

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalFileServerRangeAndSecurity(t *testing.T) {
	sess, err := New(Config{Mode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	root := t.TempDir()
	audioPath := filepath.Join(root, "ep1.audio")
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	if err := os.WriteFile(audioPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	u, err := sess.LocalFileURL(root, audioPath, "audio/mpeg")
	if err != nil {
		t.Fatalf("LocalFileURL: %v", err)
	}

	// Range request must return 206 Partial Content with exact slice.
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Range", "bytes=10-19")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", resp.StatusCode)
	}
	if string(body) != "abcdefghij" {
		t.Fatalf("body = %q, want abcdefghij", string(body))
	}
	if resp.Header.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("content-type = %q", resp.Header.Get("Content-Type"))
	}

	// Tampered signature must be rejected with 403.
	bad := strings.Replace(u, "/local/", "/local/bad", 1)
	resp, err = http.Get(bad)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("tampered status = %d, want 403", resp.StatusCode)
	}

	// File outside root directory must be rejected.
	outside := filepath.Join(t.TempDir(), "secret.txt")
	_ = os.WriteFile(outside, []byte("secret"), 0o644)
	if _, err := sess.LocalFileURL(root, outside, "audio/mpeg"); err == nil {
		t.Fatal("expected error for file outside rootDir")
	}
}
