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
	if _, err := rt.RoundTrip(req); !errors.Is(err, errPublicTarget) || dial != "" {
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
	c.transport.(*publicTransport).lookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "public.example" {
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	if _, _, err := c.FetchPreview(t.Context(), "http://public.example/redirect", 8); !errors.Is(err, errPublicTarget) {
		t.Fatal(err)
	}
	urls, err := c.Discover(t.Context(), "http://public.example/html")
	if err != nil || len(urls) != 1 {
		t.Fatal(err, urls)
	}
	if _, _, err := c.FetchPreview(t.Context(), urls[0], 8); !errors.Is(err, errPublicTarget) {
		t.Fatal(err)
	}
	if _, _, err := c.RefreshFeed(t.Context(), model.PodcastFeed{URL: "http://public.example/migration", PublicOnly: true}); !errors.Is(err, errPublicTarget) {
		t.Fatal(err)
	}
	if requests.Load() != 3 {
		t.Fatal(requests.Load())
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
