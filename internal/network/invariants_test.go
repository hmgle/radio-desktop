package network

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
	n.relay.typesMu.Lock()
	for k, v := range n.relay.types {
		n.relay.typesMu.Unlock()
		t.Fatalf("C11 violated: failed probe polluted classification cache: %v -> %+v", k, v)
	}
	n.relay.typesMu.Unlock()
}

func TestInvariantN1_HLSQuotedURIAndEXTINFTitleNotRejected(t *testing.T) {
	r := &relay{}
	r.base = "http://127.0.0.1:9999"
	base, _ := url.Parse("https://cdn.example/live/master.m3u8")
	playlist := "#EXTM3U\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",NAME=\"Track URI=1\",URI=\"audio.m3u8\"\n" +
		"#EXTINF:10.0,Song Title URI=foo\n" +
		"seg0.ts\n"
	out, err := r.rewritePlaylist([]byte(playlist), base)
	if err != nil {
		t.Fatalf("valid playlist with URI= inside quoted attr / EXTINF rejected: %v", err)
	}
	if !strings.Contains(string(out), `NAME="Track URI=1"`) {
		t.Fatalf("quoted NAME corrupted: %s", out)
	}
	if !strings.Contains(string(out), `URI="http://127.0.0.1:9999/`) {
		t.Fatalf("audio URI not rewritten: %s", out)
	}
	// Unquoted URI attribute must still be rejected.
	bad := "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=https://evil.example/k\nseg0.ts\n"
	if _, err := r.rewritePlaylist([]byte(bad), base); err == nil {
		t.Fatal("malformed unquoted URI attribute was not rejected")
	}
}
