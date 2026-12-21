package network

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"radio-desktop/internal/buildinfo"
)

func TestPlaybackFallbackStreamsAfterTwoRedirects(t *testing.T) {
	const data = "ID3streamed audio for seeking"
	var probes, ranges atomic.Int32
	cancelled := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != buildinfo.UserAgent() {
			http.Error(w, "<html>Forbidden</html>", 403)
			return
		}
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("unexpected content encoding")
		}
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/next", 302)
		case "/next":
			http.Redirect(w, r, "/audio?sig=a%2Bb&sig=b", 307)
		case "/audio":
			if r.URL.RawQuery != "sig=a%2Bb&sig=b" {
				t.Error("lost signed query")
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("ETag", `"rev"`)
			if r.Header.Get("Range") == "" {
				probes.Add(1)
				fmt.Fprint(w, data)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			ranges.Add(1)
			if r.Header.Get("If-Range") != `"rev"` {
				t.Error("lost If-Range")
			}
			if r.Header.Get("Range") == "bytes=10-" {
				w.Header().Set("Content-Range", "bytes 10-28/29")
				w.WriteHeader(206)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				close(cancelled)
				return
			}
			http.ServeContent(w, r, "file.mp3", time.Unix(123456, 0), strings.NewReader(data))
		}
	}))
	defer srv.Close()
	s := session(t, "auto", "")
	raw := srv.URL + "/start"
	if code, _ := readResponse(t, raw, http.Header{"User-Agent": {"Mozilla/5.0"}}); code != 403 {
		t.Fatal(code)
	}
	result := s.ResolvePlaybackFallback(t.Context(), raw)
	if result.Kind != "media" || !s.fallbackRelay.isSignedURL(result.RelayURL, resourceUnknown) {
		t.Fatal(result)
	}
	if s.MediaURL(raw) != raw || s.StreamURL(raw, true) != raw || s.ResourceURL(raw) != raw || s.relay != nil {
		t.Fatal("auto routing changed")
	}
	for _, value := range []string{"bytes=0-1", "bytes=5-8", "bytes=300-", "bytes=10-"} {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", result.RelayURL, nil)
		req.Header.Set("Range", value)
		req.Header.Set("If-Range", `"rev"`)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if value == "bytes=10-" {
			resp.Body.Close()
			select {
			case <-cancelled:
			case <-time.After(3 * time.Second):
				t.Fatal("stream not cancelled")
			}
			continue
		}
		got, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if value == "bytes=300-" {
			if resp.StatusCode != 416 || resp.Header.Get("Content-Range") != "bytes */29" {
				t.Fatal(resp)
			}
			continue
		}
		if resp.StatusCode != 206 || resp.Header.Get("Accept-Ranges") != "bytes" || resp.Header.Get("ETag") != `"rev"` || resp.Header.Get("Last-Modified") == "" ||
			"bytes "+strings.TrimPrefix(value, "bytes=")+"/29" != resp.Header.Get("Content-Range") ||
			(value == "bytes=0-1" && string(got) != "ID") || (value == "bytes=5-8" && string(got) != data[5:9]) {
			t.Fatalf("%v %q", resp, got)
		}
	}
	if probes.Load() != 1 || ranges.Load() != 4 {
		t.Fatalf("GETs %d ranges %d", probes.Load(), ranges.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestFallbackSplitAudioHeader(t *testing.T) {
	const first = "\x00\x00\x00\x1cfty"
	for _, tc := range []struct{ name, mime, prefix, rest, want string }{
		{"M4A", "application/octet-stream", first, "pM4A ", "media"},
		{"binary", "Binary/Octet-Stream; charset=binary", first, "pM4A ", "media"},
		{"missing MIME", "", first, "pM4A ", "media"},
		{"different box", "application/octet-stream", first, "x", "non-media"},
		{"short body", "application/octet-stream", first, "", "non-media"},
		{"live MP3", "application/octet-stream", "ID3live", "", "media"},
		{"audio MIME", "audio/mpeg", first, "", "media"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := session(t, "direct", "")
			s.relay.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				// Force a read boundary after seven bytes, independent of TCP buffering.
				var tail io.Reader = strings.NewReader(tc.rest)
				if tc.want == "media" && tc.rest == "" {
					tail = iotest.ErrReader(io.ErrUnexpectedEOF)
				}
				return &http.Response{
					Request: req, StatusCode: http.StatusOK,
					Header: http.Header{"Content-Type": {tc.mime}},
					Body:   io.NopCloser(io.MultiReader(strings.NewReader(tc.prefix), tail)),
				}, nil
			})
			got := s.ResolvePlaybackFallback(t.Context(), "https://station.invalid/stream")
			if got.Kind != tc.want {
				t.Fatalf("got %q, want %q", got.Kind, tc.want)
			}
		})
	}
}

func TestFallbackClassification(t *testing.T) {
	for _, tc := range []struct{ mime, body, kind string }{
		{"audio/mpeg", "ID3stream", "media"},
		{"audio/ogg", "OggSstream", "media"},
		{"application/octet-stream", "ID3stream", "media"},
		{"application/octet-stream", "plain text", "non-media"},
		{"audio/mpeg", "\xef\xbb\xbf#EXTM3U\n", "hls"},
		{"audio/x-mpegurl", "stream", "hls"},
		{"application/vnd.apple.mpegurl", "stream", "hls"},
		{"text/html", "<html>", "non-media"},
		{"audio/mpeg", "\xef\xbb\xbf  <HTML>", "non-media"},
		{"audio/mpeg", "<?xml><Error/>", "non-media"},
		{"audio/mpeg", "<!DOCTYPE html>", "non-media"},
		{"audio/mpeg", "<!DoCtY", "non-media"},
		{"audio/mpeg", "<Error>denied</Error>", "non-media"},
		{"audio/mpeg", "[{\"error\":true}]", "non-media"},
		{"audio/mpeg", "{\"message", "non-media"},
		{"audio/mpeg", "  {\"error\":42}", "non-media"},
		{"audio/mpeg", "[]", "non-media"},
		{"audio/mpeg", "", "non-media"},
		{"image/jpeg", "ID3stream", "non-media"},
		{"video/mp4", "ID3stream", "non-media"},
	} {
		t.Run(tc.mime+"/"+tc.body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.mime)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			s := session(t, "auto", "")
			got := s.ResolvePlaybackFallback(t.Context(), srv.URL)
			if got.Kind != tc.kind || (got.RelayURL != "") != (tc.kind == "media") {
				t.Fatal(got)
			}
		})
	}
}

func TestFallbackRecoveryAndIsolation(t *testing.T) {
	for _, mode := range []string{"manual", "direct", "auto"} {
		t.Run(mode, func(t *testing.T) {
			var step atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "manual" && r.URL.Host != "media.invalid" {
					t.Errorf("unexpected proxy target %q", r.URL.Host)
				}
				switch step.Add(1) {
				case 1:
					w.WriteHeader(403)
				case 2:
					w.Header().Set("Content-Type", "audio/mpeg")
					fmt.Fprint(w, "ID3audio")
				default:
					w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
					fmt.Fprint(w, "#EXTM3U\n#EXTINF:3,\nsegment.ts\n")
				}
			}))
			defer srv.Close()
			raw, proxy := srv.URL, ""
			if mode == "manual" {
				raw, proxy = "http://media.invalid/audio", srv.URL
			}
			s := session(t, mode, proxy)
			if got := s.ResolvePlaybackFallback(t.Context(), raw); got.Kind != "http-error" || got.Status != 403 {
				t.Fatal(got)
			}
			got := s.ResolvePlaybackFallback(t.Context(), raw)
			if got.Kind != "media" {
				t.Fatal(got)
			}
			if mode != "auto" && (got.RelayURL != s.MediaURL(raw) || s.fallbackRelay != nil) {
				t.Fatal("double relay")
			}
			root := t.TempDir()
			path := filepath.Join(root, "audio")
			if err := os.WriteFile(path, []byte("audio"), 0600); err != nil {
				t.Fatal(err)
			}
			local, err := s.LocalFileURL(root, path, "audio/mpeg")
			if err != nil {
				t.Fatal(err)
			}
			for _, target := range []string{got.RelayURL, local} {
				if s.MediaURL(target) != target || s.StreamURL(target, true) != target {
					t.Fatal("wrapped a local playback address")
				}
			}
			for _, target := range []string{got.RelayURL, local, "file:///audio"} {
				if result := s.ResolvePlaybackFallback(t.Context(), target); result.Kind != "network-error" {
					t.Fatal(result)
				}
			}
			if code, body := readResponse(t, got.RelayURL, nil); code != 200 || !strings.Contains(body, "http://127.0.0.1:") {
				t.Fatalf("lost playlist reclassification: %d %q", code, body)
			}
		})
	}
}

func TestFallbackConcurrentClose(t *testing.T) {
	started := make(chan struct{}, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	s := session(t, "auto", "")
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			raw := fmt.Sprintf("%s/%d", srv.URL, i)
			if got := s.ResolvePlaybackFallback(t.Context(), raw); got.Kind != "network-error" {
				t.Error(got)
			}
			if s.MediaURL(raw) != raw {
				t.Error("auto changed")
			}
		})
	}
	<-started
	s.Close()
	wg.Wait()
	if got := s.ResolvePlaybackFallback(t.Context(), srv.URL); got.Kind != "network-error" || s.fallbackRelay != nil {
		t.Fatal(got)
	}
}

func TestFallbackRedirectCannotReenterRelay(t *testing.T) {
	s := session(t, "direct", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.MediaURL("http://example.invalid/audio"), 302)
	}))
	defer srv.Close()
	if got := s.ResolvePlaybackFallback(t.Context(), srv.URL); got.Kind != "network-error" {
		t.Fatal(got)
	}
}

func TestRelayFailureBelongsToOneLoad(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio" || r.URL.RawQuery != "" {
			t.Error("local correlation leaked")
		}
		if r.Header.Get("Range") != "" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		fmt.Fprint(w, "ID3stream")
	}))
	defer srv.Close()
	s := session(t, "auto", "")
	raw := srv.URL + "/audio"
	url := s.ResolvePlaybackFallback(t.Context(), raw).RelayURL
	base := s.fallbackRelay.base
	route := base + "/play/2/4" + strings.TrimPrefix(url, base)
	if code, _ := readResponse(t, route, http.Header{"Range": {"bytes=0-1"}}); code != 403 {
		t.Fatal(code)
	}
	// A successful parallel GET must not erase a failed range.
	if code, _ := readResponse(t, route, nil); code != 200 {
		t.Fatal(code)
	}
	if got := s.RelayFailure(raw, 2, 4); got.Kind != "http-error" || got.Status != 403 {
		t.Fatal(got)
	}
	if s.RelayFailure(raw, 3, 4).Kind != "" || s.RelayFailure(raw, 2, 5).Kind != "" || s.RelayFailure(raw+"2", 2, 4).Kind != "" {
		t.Fatal("stale failure")
	}
}

func TestRelayRetainsDisguisedErrorDiagnosticAcrossShortRange(t *testing.T) {
	var ready atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		body := "<html>refused</html>"
		if ready.Load() {
			body = recoveredPlaylist
		}
		http.ServeContent(w, r, "file", time.Time{}, strings.NewReader(body))
	}))
	defer srv.Close()
	s := session(t, "direct", "")
	signed := s.MediaURL(srv.URL)
	route := s.relay.base + "/play/1/2" + strings.TrimPrefix(signed, s.relay.base)
	if code, body := readResponse(t, route, http.Header{"Range": {"bytes=0-1"}}); code != 206 || body != "<h" {
		t.Fatalf("%d %q", code, body)
	}
	if got := s.RelayFailure(srv.URL, 1, 2); got.Kind != "non-media" {
		t.Fatal(got)
	}
	ready.Store(true)
	if code, body := readResponse(t, signed, nil); code != 200 || !strings.Contains(body, s.relay.base) {
		t.Fatalf("disguised error polluted cache: %d %q", code, body)
	}
}

func TestBinaryAudioPunctuationPrefix(t *testing.T) {
	for _, first := range []byte{'<', '[', '{'} {
		t.Run(string(first), func(t *testing.T) {
			data := string(first) + "\x80\xff\x00\x98\x81\x04\x99"
			var probes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") == "" {
					probes.Add(1)
				}
				w.Header().Set("Content-Type", "audio/mpeg")
				http.ServeContent(w, r, "audio", time.Time{}, strings.NewReader(data))
			}))
			defer srv.Close()
			auto := session(t, "auto", "")
			if got := auto.ResolvePlaybackFallback(t.Context(), srv.URL); got.Kind != "media" {
				t.Errorf("probe = %+v", got)
			}
			direct := session(t, "direct", "")
			for range 2 {
				if code, body := readResponse(t, direct.MediaURL(srv.URL), http.Header{"Range": {"bytes=0-1"}}); code != 206 || body != data[:2] {
					t.Fatalf("%d %q", code, body)
				}
			}
			if probes.Load() != 2 {
				t.Errorf("got %d full GETs, want one per session", probes.Load())
			}
		})
	}
}

func TestRelayHeadFailurePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name string
		head int
		get  int
		want int
	}{
		{"head only forbidden", 403, 0, 403},
		{"head only missing", 404, 0, 404},
		{"get overrides unsupported head", 405, 200, 0},
		{"range overrides forbidden head", 403, 206, 0},
		{"unsatisfied range is inconclusive", 403, 416, 403},
		{"malformed range is inconclusive", 404, 206, 404},
		{"get failure wins", 405, 503, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					w.WriteHeader(tc.head)
					return
				}
				if r.Header.Get("Range") != "" && tc.get == 206 && tc.want != 0 {
					w.Header().Set("Content-Type", "audio/mpeg")
					w.WriteHeader(206)
					fmt.Fprint(w, "ID")
					return
				}
				if r.Header.Get("Range") != "" && tc.get == 503 {
					w.WriteHeader(503)
					return
				}
				w.Header().Set("Content-Type", "audio/mpeg")
				http.ServeContent(w, r, "audio", time.Time{}, strings.NewReader("ID3audio"))
			}))
			defer srv.Close()
			s := session(t, "direct", "")
			// Warm classification so the WebView HEAD reaches the origin as HEAD.
			signed := s.ResolvePlaybackFallback(t.Context(), srv.URL).RelayURL
			route := s.relay.base + "/play/2/4" + strings.TrimPrefix(signed, s.relay.base)
			resp, err := http.Head(route)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.head {
				t.Fatalf("HEAD = %d", resp.StatusCode)
			}
			if got := s.RelayFailure(srv.URL, 2, 4); got.Kind != "http-error" || got.Status != tc.head {
				t.Errorf("HEAD diagnostic = %+v", got)
			}
			if tc.get != 0 {
				headers := http.Header{}
				if tc.get != 200 {
					headers.Set("Range", "bytes=0-1")
				}
				if tc.get == 416 {
					headers.Set("Range", "bytes=100-")
				}
				if code, _ := readResponse(t, route, headers); code != tc.get {
					t.Fatalf("GET = %d", code)
				}
			}
			want := PlaybackFallback{}
			if tc.want != 0 {
				want = PlaybackFallback{Kind: "http-error", Status: tc.want}
			}
			if got := s.RelayFailure(srv.URL, 2, 4); got != want {
				t.Fatalf("diagnostic = %+v, want %+v", got, want)
			}
		})
	}
}

func TestRelayLateHeadCannotOverwriteGet(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			close(entered)
			<-release
			w.WriteHeader(405)
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		fmt.Fprint(w, "ID3audio")
	}))
	defer srv.Close()
	s := session(t, "direct", "")
	signed := s.ResolvePlaybackFallback(t.Context(), srv.URL).RelayURL
	route := s.relay.base + "/play/2/4" + strings.TrimPrefix(signed, s.relay.base)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.relay.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodHead, route, nil))
	}()
	<-entered
	w := httptest.NewRecorder()
	s.relay.ServeHTTP(w, httptest.NewRequest(http.MethodGet, route, nil))
	close(release)
	<-done
	if got := s.RelayFailure(srv.URL, 2, 4); w.Code != 200 || got.Kind != "" {
		t.Fatalf("GET = %d, diagnostic = %+v", w.Code, got)
	}
}

func TestMediaRedirectSchemes(t *testing.T) {
	s := session(t, "auto", "")
	for _, scheme := range []string{"http", "https", "ftp", "file", "data"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, scheme+"://media.invalid/audio", nil)
		if err != nil {
			t.Fatal(err)
		}
		allowed := scheme == "http" || scheme == "https"
		if err := s.checkMediaRedirect(req, nil); (err == nil) != allowed {
			t.Errorf("scheme %s: allowed=%t, got %v", scheme, allowed, err)
		}
	}
}

func TestRelayPlaylistRewriteFallback(t *testing.T) {
	const playlist = "#EXTM3U\n#EXT-X-DEFINE:NAME=\"path\",VALUE=\"jazz\"\n#EXT-X-STREAM-INF:BANDWIDTH=64000\n{$path}/index.m3u8\n"
	for _, tc := range []struct{ name, method, body, want string }{
		{"variable", http.MethodGet, playlist, "hls"},
		{"variable HEAD", http.MethodHead, playlist, "hls"},
		{"invalid", http.MethodGet, playlist + "\x00", "network-error"},
		{"oversized", http.MethodGet, playlist + strings.Repeat("#", 2<<20), "network-error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Host != "station.invalid" || r.Method != "GET" || r.Header.Get("Range") != "" {
					t.Errorf("unexpected upstream request: %v", r)
				}
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				fmt.Fprint(w, tc.body)
			}))
			defer proxy.Close()
			s := session(t, "manual", proxy.URL)
			const original = "http://station.invalid/entry"
			route := s.relay.base + "/play/2/4" + strings.TrimPrefix(s.MediaURL(original), s.relay.base)
			req := httptest.NewRequest(tc.method, route, nil)
			if tc.method == http.MethodGet {
				req.Header.Set("Range", "bytes=0-1")
			}
			w := httptest.NewRecorder()
			s.relay.ServeHTTP(w, req)
			if w.Code != 502 || strings.Contains(w.Body.String(), "#EXTM3U") || strings.Contains(w.Body.String(), "{$path}") {
				t.Fatalf("unsafe response %d: %.100q", w.Code, w.Body.String())
			}
			if got := s.RelayFailure(original, 2, 4); got.Kind != tc.want {
				t.Fatalf("diagnostic = %+v, want %s", got, tc.want)
			}
		})
	}
}

func TestRelayNonMediaOctetStreamRetriesAndRecovery(t *testing.T) {
	var ready atomic.Bool
	var probes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "" {
			probes.Add(1)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		body := "temporary upstream error"
		if ready.Load() {
			body = "ID3stream"
		}
		http.ServeContent(w, r, "entry", time.Time{}, strings.NewReader(body))
	}))
	defer srv.Close()
	s := session(t, "direct", "")
	path := strings.TrimPrefix(s.MediaURL(srv.URL), s.relay.base)
	for load := uint64(1); load <= 5; load++ {
		wantBody, wantKind := "te", "non-media"
		if load >= 4 {
			ready.Store(true)
			wantBody, wantKind = "ID", ""
		}
		route := fmt.Sprintf("%s/play/7/%d%s", s.relay.base, load, path)
		for range 2 {
			code, body := readResponse(t, route, http.Header{"Range": {"bytes=0-1"}})
			if code != 206 || body != wantBody {
				t.Fatalf("load %d: %d %q", load, code, body)
			}
			if got := s.RelayFailure(srv.URL, 7, load); got.Kind != wantKind {
				t.Errorf("load %d: got %+v, want %q", load, got, wantKind)
			}
		}
	}
	if got := probes.Load(); got != 4 {
		t.Fatalf("full probes = %d, want one per non-media load and one on recovery", got)
	}
}
