package network

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRelayPlaylistRangesUseRewrittenRepresentation(t *testing.T) {
	const playlist = "#EXTM3U\n#EXTINF:6,\nsegment.ts\n#EXT-X-ENDLIST\n"
	for _, target := range []string{"http://station.invalid/live.m3u8", "http://station.invalid/redirect"} {
		t.Run(target, func(t *testing.T) {
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/redirect" {
					http.Redirect(w, req, "http://station.invalid/base/playlist", http.StatusFound)
					return
				}
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				w.Header().Set("ETag", `"upstream"`)
				http.ServeContent(w, req, "playlist", time.Unix(1, 0), strings.NewReader(playlist))
			}))
			defer proxy.Close()
			s := session(t, "manual", proxy.URL)
			raw := s.MediaURL(target)
			baseURL, _ := http.NewRequest(http.MethodGet, target, nil)
			if strings.HasSuffix(target, "/redirect") {
				baseURL, _ = http.NewRequest(http.MethodGet, "http://station.invalid/base/playlist", nil)
			}
			want, err := s.relay.rewritePlaylist([]byte(playlist), baseURL.URL)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				rangeValue string
				start, end int
			}{
				{"bytes=0-1", 0, 2},
				{"bytes=24-50", 24, 51},
				{"bytes=-10", len(want) - 10, len(want)},
				{fmt.Sprintf("bytes=%d-", len(want)-5), len(want) - 5, len(want)},
			} {
				t.Run(tc.rangeValue, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodGet, raw, nil)
					req.Header.Set("Range", tc.rangeValue)
					w := httptest.NewRecorder()
					s.relay.ServeHTTP(w, req)
					if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), want[tc.start:tc.end]) {
						t.Fatalf("range response: %d %q; want 206 %q", w.Code, w.Body.Bytes(), want[tc.start:tc.end])
					}
					if got, expected := w.Header().Get("Content-Range"), fmt.Sprintf("bytes %d-%d/%d", tc.start, tc.end-1, len(want)); got != expected {
						t.Fatalf("Content-Range = %q; want %q", got, expected)
					}
					if w.Header().Get("Content-Length") != strconv.Itoa(tc.end-tc.start) {
						t.Fatal("incorrect range content length")
					}
					if w.Header().Get("Last-Modified") != "" || w.Header().Get("ETag") == `"upstream"` {
						t.Fatal("rewritten playlist retained upstream validators")
					}
				})
			}
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				req := httptest.NewRequest(method, raw, nil)
				w := httptest.NewRecorder()
				s.relay.ServeHTTP(w, req)
				if w.Code != http.StatusOK || w.Header().Get("Content-Length") != strconv.Itoa(len(want)) {
					t.Fatalf("%s does not describe rewritten playlist: %d %v", method, w.Code, w.Header())
				}
				if method == http.MethodHead && w.Body.Len() != 0 {
					t.Fatal("HEAD returned a body")
				}
			}
			for _, validator := range []string{`"upstream"`, `"stale"`} {
				req := httptest.NewRequest(http.MethodGet, raw, nil)
				req.Header.Set("Range", "bytes=0-1")
				req.Header.Set("If-Range", validator)
				w := httptest.NewRecorder()
				s.relay.ServeHTTP(w, req)
				if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), want) {
					t.Fatal("If-Range for an upstream representation must return the complete rewritten playlist")
				}
			}
			full := httptest.NewRecorder()
			s.relay.ServeHTTP(full, httptest.NewRequest(http.MethodGet, raw, nil))
			matching := httptest.NewRequest(http.MethodGet, raw, nil)
			matching.Header.Set("Range", "bytes=0-1")
			matching.Header.Set("If-Range", full.Header().Get("ETag"))
			partial := httptest.NewRecorder()
			s.relay.ServeHTTP(partial, matching)
			if full.Header().Get("ETag") == "" || partial.Code != http.StatusPartialContent || partial.Body.String() != "#E" {
				t.Fatal("If-Range did not recognize the rewritten representation")
			}
			req := httptest.NewRequest(http.MethodGet, raw, nil)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", len(want)))
			w := httptest.NewRecorder()
			s.relay.ServeHTTP(w, req)
			if w.Code != http.StatusRequestedRangeNotSatisfiable || w.Header().Get("Content-Range") != fmt.Sprintf("bytes */%d", len(want)) {
				t.Fatalf("unsatisfiable range: %d %v", w.Code, w.Header())
			}
			req.Header.Set("Range", "bytes=0-1,24-30")
			w = httptest.NewRecorder()
			s.relay.ServeHTTP(w, req)
			_, params, err := mime.ParseMediaType(w.Header().Get("Content-Type"))
			if w.Code != http.StatusPartialContent || err != nil || params["boundary"] == "" {
				t.Fatalf("multiple ranges: %d %v", w.Code, w.Header())
			}
			parts := multipart.NewReader(w.Body, params["boundary"])
			for _, expected := range [][]byte{want[:2], want[24:31]} {
				part, err := parts.NextPart()
				if err != nil {
					t.Fatal(err)
				}
				data, _ := io.ReadAll(part)
				if !bytes.Equal(data, expected) {
					t.Fatalf("multipart range = %q; want %q", data, expected)
				}
			}
		})
	}
}

func TestRelayPreservesBinaryRangeResponses(t *testing.T) {
	const data = "0123456789abcdef"
	var fullGETs atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Range") == "" {
			fullGETs.Add(1)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("ETag", `"binary"`)
		http.ServeContent(w, req, "segment", time.Time{}, strings.NewReader(data))
	}))
	defer proxy.Close()
	s := session(t, "manual", proxy.URL)
	for _, value := range []string{"bytes=2-3", "bytes=0-1,4-5", "bytes=1000-", "bytes=2-3"} {
		req := httptest.NewRequest(http.MethodGet, s.MediaURL("http://station.invalid/segment"), nil)
		req.Header.Set("Range", value)
		got := httptest.NewRecorder()
		s.relay.ServeHTTP(got, req)
		want := httptest.NewRecorder()
		wreq := httptest.NewRequest(http.MethodGet, "http://station.invalid/segment", nil)
		wreq.Header.Set("Range", value)
		proxy.Config.Handler.ServeHTTP(want, wreq)
		if got.Code != want.Code || got.Header().Get("Content-Range") != want.Header().Get("Content-Range") || got.Header().Get("ETag") != want.Header().Get("ETag") {
			t.Fatalf("binary range response changed: %d %v; want %d %v", got.Code, got.Header(), want.Code, want.Header())
		}
		if value == "bytes=0-1,4-5" {
			_, params, _ := mime.ParseMediaType(got.Header().Get("Content-Type"))
			parts := multipart.NewReader(got.Body, params["boundary"])
			for _, expected := range []string{"01", "45"} {
				part, err := parts.NextPart()
				if err != nil {
					t.Fatal(err)
				}
				content, _ := io.ReadAll(part)
				if string(content) != expected {
					t.Fatalf("binary range body changed: %q", content)
				}
			}
		} else if got.Body.String() != want.Body.String() {
			t.Fatal("binary range body changed")
		}
	}
	if fullGETs.Load() != 1 {
		t.Fatalf("binary classification was lost after multipart or 416: %d probes", fullGETs.Load())
	}
}

func TestRelayRejectsIncompletePlaylistProbe(t *testing.T) {
	for _, status := range []int{http.StatusPartialContent, http.StatusBadGateway} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var requests atomic.Int32
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				w.Header().Set("Content-Length", "2")
				if req.Header.Get("Range") != "" {
					w.Header().Set("Content-Range", "bytes 0-1/200")
					w.WriteHeader(http.StatusPartialContent)
				} else {
					w.WriteHeader(status)
				}
				fmt.Fprint(w, "#E")
			}))
			defer proxy.Close()
			s := session(t, "manual", proxy.URL)
			req := httptest.NewRequest(http.MethodGet, s.MediaURL("http://station.invalid/playlist"), nil)
			req.Header.Set("Range", "bytes=0-1")
			w := httptest.NewRecorder()
			s.relay.ServeHTTP(w, req)
			if w.Code != http.StatusBadGateway || w.Header().Get("Content-Range") != "" || requests.Load() != 1 {
				t.Fatalf("partial playlist probe: %d %v, requests=%d", w.Code, w.Header(), requests.Load())
			}
		})
	}
}

func TestRelayStripsBOMBeforeRewritingPlaylist(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "\ufeff#EXTM3U\n#EXTINF:1,\nclip.aac\n")
	}))
	defer srv.Close()

	s, err := New(Config{Mode: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	resp, err := http.Get(s.MediaURL(srv.URL + "/stream"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 3 || lines[0] != "#EXTM3U" {
		t.Fatalf("unexpected rewritten BOM playlist header: %q", lines)
	}
	if !strings.HasPrefix(lines[2], "http://127.0.0.1:") {
		t.Fatalf("expected rewritten segment URL, got %q", lines[2])
	}
}

func TestResourceURLIdempotentForSignedArtwork(t *testing.T) {
	s, err := New(Config{Mode: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	first := s.ResourceURL("https://cdn.example.test/cover.jpg")
	if first == "" || first == "https://cdn.example.test/cover.jpg" {
		t.Fatalf("expected signed relay URL, got %q", first)
	}
	second := s.ResourceURL(first)
	if second != first {
		t.Fatalf("ResourceURL double-wrapped own signed URL:\nfirst:  %s\nsecond: %s", first, second)
	}
	tampered := first + "x"
	if got := s.ResourceURL(tampered); got == tampered {
		t.Fatalf("expected tampered loopback URL not to pass signature check verbatim")
	}
}

func TestUnsolicitedPartialResponseRequiresCompleteObject(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int
	}{
		{"bytes 0-7/8", 200},
		{"bytes 0-7/9", 502},
		{"bytes 1-8/9", 502},
		{"bytes 0-6/7", 502},
		{"bytes 0-7/*", 502},
		{"", 502},
	} {
		t.Run(tc.value, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Range", tc.value)
				w.Header().Set("Content-Type", "audio/mpeg")
				w.WriteHeader(206)
				w.Write([]byte("ID3audio"))
			}))
			defer srv.Close()
			raw := session(t, "direct", "").MediaURL(srv.URL)
			for range 2 { // first probe and cached GET
				resp, err := http.Get(raw)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != tc.want || resp.Header.Get("Content-Range") != "" || (tc.want == 200 && string(data) != "ID3audio") {
					t.Fatalf("response: %d %v %q %v", resp.StatusCode, resp.Header, data, err)
				}
			}
		})
	}
}

func TestRelayStreamURLAndICYHeaders(t *testing.T) {
	var gotICYReq, gotInternalReq string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotICYReq = req.Header.Get("Icy-MetaData")
		gotInternalReq = req.Header.Get("X-Radio-Inline-Icy")
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("icy-metaint", "8192")
		w.Header().Set("icy-name", "Test Radio")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ID3audio"))
	}))
	defer srv.Close()

	// Works even in auto proxy mode via lazy fallbackRelay.
	sess := session(t, "auto", "")
	relayed, err := sess.RelayStreamURL(srv.URL+"/live.mp3", false)
	if err != nil {
		t.Fatalf("RelayStreamURL failed: %v", err)
	}

	// Ordinary WebView/GStreamer request sending Icy-MetaData: 1 without the
	// explicit inline-ICY opt-in must NOT forward Icy-MetaData upstream.
	plainReq, err := http.NewRequest(http.MethodGet, relayed, nil)
	if err != nil {
		t.Fatal(err)
	}
	plainReq.Header.Set("Icy-MetaData", "1")
	plainResp, err := http.DefaultClient.Do(plainReq)
	if err != nil {
		t.Fatalf("GET relayed stream (plain): %v", err)
	}
	_ = plainResp.Body.Close()
	if gotICYReq != "" {
		t.Fatalf("expected plain Icy-MetaData not forwarded upstream, got %q", gotICYReq)
	}

	// Explicit inline-ICY opt-in (used by Go native MP3 ingest) forwards
	// Icy-MetaData: 1 upstream without leaking the internal opt-in header.
	req, err := http.NewRequest(http.MethodGet, relayed, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Icy-MetaData", "1")
	req.Header.Set("X-Radio-Inline-Icy", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET relayed stream: %v", err)
	}
	defer resp.Body.Close()
	if gotICYReq != "1" {
		t.Fatalf("expected Icy-MetaData=1 forwarded upstream, got %q", gotICYReq)
	}
	if gotInternalReq != "" {
		t.Fatalf("expected internal opt-in header stripped upstream, got %q", gotInternalReq)
	}
	if resp.Header.Get("Icy-Metaint") != "8192" || resp.Header.Get("Icy-Name") != "Test Radio" {
		t.Fatalf("expected ICY headers forwarded downstream, got %v", resp.Header)
	}
}

func TestRelayPreservesSignedSafeExtensionsAndRejectsTampering(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/live/index.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\nseg0.ts\n#EXT-X-ENDLIST\n"))
		case "/live/seg0.ts":
			w.Header().Set("Content-Type", "video/mp2t")
			_, _ = w.Write([]byte("G\x40\x11\x10segment-payload"))
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()

	sess := session(t, "auto", "")
	relayed, err := sess.RelayStreamURL(srv.URL+"/live/index.m3u8", true)
	if err != nil {
		t.Fatalf("RelayStreamURL: %v", err)
	}
	if !strings.HasSuffix(relayed, "/playlist.m3u8") {
		t.Fatalf("expected .m3u8 suffix on relayed playlist URL, got %q", relayed)
	}

	resp, err := http.Get(relayed)
	if err != nil {
		t.Fatalf("GET relayed playlist: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("playlist status=%d body=%q", resp.StatusCode, body)
	}

	var segURL string
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "http://127.0.0.1:") {
			segURL = strings.TrimSpace(line)
			break
		}
	}
	if !strings.HasSuffix(segURL, "/resource.ts") {
		t.Fatalf("expected rewritten HLS segment to keep .ts suffix, got %q", segURL)
	}

	// Valid signed segment URL succeeds.
	segResp, err := http.Get(segURL)
	if err != nil {
		t.Fatalf("GET relayed segment: %v", err)
	}
	segResp.Body.Close()
	if segResp.StatusCode != http.StatusOK {
		t.Fatalf("segment status=%d, want 200", segResp.StatusCode)
	}

	// Tampering with the extension must fail signature verification.
	tampered := strings.TrimSuffix(segURL, ".ts") + ".mp3"
	tResp, err := http.Get(tampered)
	if err != nil {
		t.Fatalf("GET tampered segment: %v", err)
	}
	tResp.Body.Close()
	if tResp.StatusCode != http.StatusForbidden {
		t.Fatalf("tampered extension status=%d, want 403", tResp.StatusCode)
	}
}
