package network

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// TestInvariantC11_BOMPeekErrorDoesNotClassifyAsBinary reproduces counterexample C11:
// if an upstream sends a 7-byte UTF-8 BOM + partial "#EXT" header and then drops
// the connection during the second Peek(10), relay.probe must return a probe error
// and must NEVER cache the URL as resourceBinary.
func TestInvariantC11_BOMPeekErrorDoesNotClassifyAsBinary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("ResponseWriter does not implement http.Hijacker")
			return
		}
		conn, bufrw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		// Advertise Content-Length: 100 but abruptly close after 7 bytes (\xef\xbb\xbf#EXT),
		// causing bufio.Reader.Peek(10) to fail with io.ErrUnexpectedEOF.
		_, _ = bufrw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\nContent-Length: 100\r\n\r\n")
		_, _ = bufrw.Write([]byte{0xef, 0xbb, 0xbf, '#', 'E', 'X', 'T'})
		_ = bufrw.Flush()
	}))
	defer srv.Close()

	n, err := New(Config{Mode: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()

	targetURL := srv.URL + "/stream"
	parsed, err := url.Parse(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, targetURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	kind, resp, probeErr := n.relay.probe(req, parsed, 5*time.Second)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if probeErr == nil {
		t.Fatalf("C11 violated: expected probe error on truncated BOM read, got kind=%v err=nil", kind)
	}
	if kind != resourceUnknown {
		t.Fatalf("C11 violated: expected resourceUnknown on failed probe, got %v", kind)
	}
	n.relay.types.Range(func(k, v any) bool {
		t.Fatalf("C11 violated: failed probe polluted classification cache: %v -> %+v", k, v)
		return false
	})
}
