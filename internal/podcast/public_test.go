package podcast

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"

	"radio-desktop/internal/model"
)

func TestPublicTransportChecksEveryDestination(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "::ffff:192.168.0.1", "::1", "169.254.1.1", "100.64.1.1", "fc00::1", "0.0.0.0", "2001:db8::2"} {
		if publicAddress(netip.MustParseAddr(addr)) {
			t.Fatal(addr)
		}
	}
	var dial string
	tr := &http.Transport{DialContext: func(_ context.Context, _, addr string) (net.Conn, error) { dial = addr; return nil, errors.New("test") }}
	pc := NewClient(tr).PublicClient()
	rt := pc.transport.(*publicTransport)
	addr := netip.MustParseAddr("8.8.8.8")
	rt.lookup = func(context.Context, string, string) ([]netip.Addr, error) { return []netip.Addr{addr}, nil }
	req, _ := http.NewRequest("GET", "https://public.example/rss", nil)
	rt.RoundTrip(req)
	if dial != "8.8.8.8:443" || req.Host != "public.example" {
		t.Fatal(dial, req.Host)
	}
	addr = netip.MustParseAddr("10.0.0.1")
	dial = ""
	if _, err := rt.RoundTrip(req); !errors.Is(err, ErrPublicTarget) || dial != "" {
		t.Fatal(err, dial)
	}
}

func TestPublicClientRechecksRedirectDiscoveryAndRefresh(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Host != "public.example" {
			t.Errorf("original HTTP identity lost: %s", r.Host)
		}
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "http://blocked.example/rss", http.StatusFound)
		case "/html":
			w.Write([]byte(`<html><head><link rel="alternate" type="application/rss+xml" href="http://blocked.example/rss"></head></html>`))
		case "/migration":
			w.Write([]byte(`<rss xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"><channel><title>show</title><itunes:new-feed-url>http://blocked.example/rss</itunes:new-feed-url><item><title>one</title><enclosure url="https://public.example/one.mp3" type="audio/mpeg"/></item></channel></rss>`))
		default:
			t.Errorf("unexpected HTTP request %s", r.URL)
		}
	}))
	defer server.Close()
	base := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != "8.8.8.8:80" {
				t.Errorf("unexpected destination %s", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	c := NewClient(base).PublicClient()
	for _, blocked := range []string{"127.0.0.1", "198.18.0.98", "fc00::5"} {
		t.Run(blocked, func(t *testing.T) {
			before := requests.Load()
			c.transport.(*publicTransport).lookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
				if host == "public.example" {
					return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
				}
				return []netip.Addr{netip.MustParseAddr(blocked)}, nil
			}
			if _, _, err := c.FetchPreview(t.Context(), "http://public.example/redirect", 8); !errors.Is(err, ErrPublicTarget) {
				t.Fatal(err)
			}
			preview, _, err := c.FetchPreviewWithDiscovery(t.Context(), "http://public.example/html", 8)
			if err != nil || len(preview.CandidateURLs) != 1 {
				t.Fatal(err, preview)
			}
			if _, _, err := c.FetchPreview(t.Context(), preview.CandidateURLs[0], 8); !errors.Is(err, ErrPublicTarget) {
				t.Fatal(err)
			}
			urls, err := c.Discover(t.Context(), "http://public.example/html")
			if err != nil || len(urls) != 1 {
				t.Fatal(err, urls)
			}
			if _, _, err := c.FetchPreview(t.Context(), urls[0], 8); !errors.Is(err, ErrPublicTarget) {
				t.Fatal(err)
			}
			if _, _, err := c.RefreshFeed(t.Context(), model.PodcastFeed{URL: "http://public.example/migration", PublicOnly: true}); !errors.Is(err, ErrPublicTarget) {
				t.Fatal(err)
			}
			if requests.Load()-before != 4 {
				t.Fatal(requests.Load())
			}
		})
	}
}

func TestPublicClientUsesConfiguredProxy(t *testing.T) {
	var dial string
	tr := &http.Transport{
		Proxy: func(r *http.Request) (*url.URL, error) {
			if r.URL.Host != "public.example" {
				t.Fatal(r.URL.Host)
			}
			return url.Parse("http://proxy.example:8888")
		},
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) { dial = addr; return nil, errors.New("test") },
	}
	c := NewClient(tr).PublicClient()
	c.transport.(*publicTransport).lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
	}
	if _, _, err := c.FetchPreview(t.Context(), "https://public.example/rss", 8); err == nil || dial != "proxy.example:8888" {
		t.Fatal(err, dial)
	}
}

func TestPublicDirectFallbackUsesOnlyValidatedAddresses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "show.example:8080" {
			t.Errorf("Host = %q", r.Host)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	var attempts []string
	base := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		attempts = append(attempts, addr)
		if addr != "8.8.8.8:8080" {
			return nil, errors.New("no route")
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	rt := NewClient(base).PublicClient().transport.(*publicTransport)
	ips := []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("8.8.8.8")}
	lookups := 0
	rt.lookup = func(context.Context, string, string) ([]netip.Addr, error) { lookups++; return ips, nil }
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "http://show.example:8080/feed", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if lookups != 1 || len(attempts) != 2 || attempts[0] != "[2606:4700:4700::1111]:8080" {
		t.Fatal(lookups, attempts)
	}
	ips = append(ips, netip.MustParseAddr("127.0.0.1"))
	if _, err := rt.RoundTrip(req); !errors.Is(err, ErrPublicTarget) || len(attempts) != 2 {
		t.Fatal(err, attempts)
	}
}

func TestPublicProxyPrefersValidatedIPv4(t *testing.T) {
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connects.Add(1)
		if r.Method != "CONNECT" || r.Host != "8.8.8.8:443" {
			t.Errorf("%s %s", r.Method, r.Host)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	u, _ := url.Parse(proxy.URL)
	rt := NewClient(&http.Transport{Proxy: http.ProxyURL(u)}).PublicClient().transport.(*publicTransport)
	rt.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("8.8.8.8")}, nil
	}
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://show.example/rss", nil)
	if _, err := rt.RoundTrip(req); err == nil || connects.Load() != 1 {
		t.Fatal(err, connects.Load())
	}
}

func TestPublicFeedLiteralsSkipResolver(t *testing.T) {
	var dial string
	rt := NewClient(&http.Transport{
		DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			dial = addr
			return nil, errors.New("test dial")
		},
	}).PublicClient().transport.(*publicTransport)
	rt.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		t.Fatal("resolver called for IP literal")
		return nil, nil
	}
	for _, host := range []string{
		"198.18.0.0", "198.18.0.98", "198.19.255.255", "[::ffff:198.18.0.98]",
		"[fc00::1]", "[fc00:3fff::1]", "[fd00::1]", "[::ffff:192.168.1.1]",
		"127.0.0.1", "[::1]", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"[fe80::1%25en0]", "169.254.1.1", "100.64.0.1", "0.0.0.0", "[::]", "224.0.0.1",
	} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "https://"+host+"/feed", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.RoundTrip(req); !errors.Is(err, ErrPublicTarget) || dial != "" {
			t.Fatalf("%s: err=%v dial=%q", host, err, dial)
		}
	}
	for _, host := range []string{"8.8.8.8", "[2606:4700:4700::1111]", "198.17.255.255", "198.20.0.0"} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", "https://"+host+":8443/feed", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.RoundTrip(req); err == nil || dial != host+":8443" {
			t.Fatalf("%s: err=%v dial=%q", host, err, dial)
		}
	}
}

func TestPublicFeedRejectsMixedAnswersBeforeProxySelection(t *testing.T) {
	rt := NewClient(&http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) { t.Fatal("proxy selected"); return nil, nil },
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			t.Error("unexpected dial")
			return nil, errors.New("dial")
		},
	}).PublicClient().transport.(*publicTransport)
	for _, pair := range [][2]string{
		{"8.8.8.8", "fc00::1"}, {"198.18.0.98", "2606:4700:4700::1111"},
		{"8.8.8.8", "::ffff:198.19.1.1"}, {"8.8.8.8", "10.0.0.1"},
	} {
		rt.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(pair[0]), netip.MustParseAddr(pair[1])}, nil
		}
		req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://feed.example/rss", nil)
		if _, err := rt.RoundTrip(req); !errors.Is(err, ErrPublicTarget) {
			t.Fatal(pair, err)
		}
	}
}

func TestPublicRefreshRechecksDNSAfterPreview(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Write([]byte(`<rss><channel><title>Story</title><item><title>One</title><enclosure url="https://example.org/one.mp3" type="audio/mpeg"/></item></channel></rss>`))
	}))
	defer srv.Close()
	c := NewClient(&http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "8.8.8.8:80" {
			t.Errorf("unexpected dial %s", addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}}).PublicClient()
	ip := netip.MustParseAddr("8.8.8.8")
	c.transport.(*publicTransport).lookup = func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{ip}, nil
	}
	ctx := t.Context()
	preview, _, err := c.FetchPreview(ctx, "http://rss.example/feed", 8)
	if err != nil {
		t.Fatal(err)
	}
	f := preview.Feed
	f.PublicOnly = true
	ip = netip.MustParseAddr("198.18.0.98")
	if _, _, err := c.RefreshFeed(ctx, f); !errors.Is(err, ErrPublicTarget) || hits.Load() != 1 {
		t.Fatal(err, hits.Load())
	}
	ip = netip.MustParseAddr("8.8.8.8")
	if _, notModified, err := c.RefreshFeed(ctx, f); err != nil || !notModified || hits.Load() != 2 {
		t.Fatal(err, notModified, hits.Load())
	}
}
