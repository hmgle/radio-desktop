package podcast

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"radio-desktop/internal/buildinfo"
)

func TestPublicDirectoryWithFakeDNS(t *testing.T) {
	for _, fake := range []string{"198.18.0.98", "fc00::123"} {
		t.Run(fake, func(t *testing.T) {
			var searches atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/search":
					searches.Add(1)
					if r.URL.Query().Get("term") != "评书" {
						t.Errorf("unexpected query %s", r.URL)
					}
					io.WriteString(w, `{"results":[{"collectionId":123,"collectionName":"Story","trackName":"Chapter"}]}`)
				case "/lookup":
					io.WriteString(w, `{"results":[{"kind":"podcast","collectionName":"Story","feedUrl":"https://rss.example/feed"},{"kind":"podcast-episode","episodeUrl":"https://rss.example/audio"}]}`)
				case "/cn/rss/toppodcasts/limit=100/json":
					io.WriteString(w, `{"feed":{}}`)
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			}))
			defer srv.Close()
			base := NewClient(srv.Client().Transport)
			base.appleBase = srv.URL
			pc := base.PublicClient()
			if pc.PublicClient() != pc || pc.directoryHTTP != base.directoryHTTP || pc.dirCache != base.dirCache {
				t.Fatal("public client lost shared directory state")
			}
			var lookups atomic.Int32
			pc.transport.(*publicTransport).lookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
				lookups.Add(1)
				if host != "rss.example" {
					t.Errorf("unexpected public lookup %s", host)
				}
				return []netip.Addr{netip.MustParseAddr(fake)}, nil
			}
			ctx := t.Context()
			for _, c := range []*Client{pc, base} {
				result, err := c.SearchGrouped(ctx, "评书", "CN", 20, nil)
				if err != nil || len(result.Shows) != 1 || len(result.Episodes) != 1 || len(result.Warnings) != 0 {
					t.Fatal(result, err)
				}
			}
			if searches.Load() != 2 {
				t.Fatalf("expected two cold requests and two cache hits, got %d requests", searches.Load())
			}
			// Use a fresh token bucket for the lookup pair.
			base = NewClient(srv.Client().Transport)
			base.appleBase = srv.URL
			lookupClient := base.PublicClient()
			lookupClient.transport.(*publicTransport).lookup = pc.transport.(*publicTransport).lookup
			apple := DirectoryShowURL("123", "CN")
			urls, err := lookupClient.Discover(ctx, apple)
			if err != nil || len(urls) != 1 {
				t.Fatal(urls, err)
			}
			if _, _, err := lookupClient.FetchAppleShow(ctx, apple, 8); err != nil {
				t.Fatal(err)
			}
			if _, err := pc.Charts(ctx, "CN", "", 10, false, nil); err != nil || lookups.Load() != 0 {
				t.Fatal(err, lookups.Load())
			}
			if _, _, err := lookupClient.FetchPreview(ctx, urls[0], 8); !errors.Is(err, ErrPublicTarget) || lookups.Load() != 1 {
				t.Fatal(err, lookups.Load())
			}
		})
	}
}

func TestPublicDirectoryCustomTransport(t *testing.T) {
	calls := 0
	c := NewClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Scheme != "https" || r.URL.Host != "itunes.apple.com" || r.URL.Path != "/lookup" || r.Header.Get("User-Agent") != buildinfo.UserAgent() {
			t.Errorf("unexpected directory request %v", r)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"results":[]}`))}, nil
	})).PublicClient()
	if _, err := c.LookupArtistShows(t.Context(), "123", "US", 10, nil); err != nil {
		t.Fatal(err)
	}
	// A custom round tripper cannot pin external feed addresses.
	if _, _, err := c.FetchPreview(t.Context(), "https://itunes.apple.com/feed", 8); !errors.Is(err, ErrPublicTarget) || calls != 1 {
		t.Fatal(err, calls)
	}
}

type directoryBody struct {
	io.Reader
	closed bool
}

func (b *directoryBody) Close() error { b.closed = true; return nil }

func TestDirectoryRejectsRedirects(t *testing.T) {
	for _, tc := range []struct {
		status   int
		location string
	}{
		{301, "/lookup"},
		{302, "https://itunes.apple.com/search"},
		{303, "https://podcasts.apple.com/private"},
		{307, "http://itunes.apple.com/search"},
		{308, "https://itunes.apple.com:8443/"},
		{302, "https://127.0.0.1/private"},
		{302, "https://[fc00::1]/private"},
		{302, "https://user:private@other.example/"},
		{302, ""},
		{302, "https://other.example/%zz"},
		{304, ""},
	} {
		body := &directoryBody{Reader: strings.NewReader("private")}
		calls := 0
		c := NewClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": {tc.location}}, Body: body, Request: r}, nil
		}))
		_, err := c.Search(t.Context(), "secret", "US", 1, nil)
		want := ErrDirectoryRedirect
		if strings.Contains(tc.location, "%zz") {
			// net/http parses Location before invoking CheckRedirect.
			want = ErrDirectoryRequest
		}
		if err != want || !body.closed || calls != 1 {
			t.Errorf("%+v: err=%v closed=%t requests=%d", tc, err, body.closed, calls)
		}
	}
}

func TestDirectoryInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		body   string
		length int64
	}{
		{"{", 1},
		{`{"feed":{},"results":[]}`, maxFeedBytes + 1},
	} {
		c := NewClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, ContentLength: tc.length, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})).PublicClient()
		if _, err := c.Discover(t.Context(), DirectoryShowURL("123", "US")); err != ErrDirectoryResponse {
			t.Fatal(err)
		}
		if _, err := c.Charts(t.Context(), "US", "", 10, false, nil); err != ErrDirectoryResponse {
			t.Fatal(err)
		}
	}
}
