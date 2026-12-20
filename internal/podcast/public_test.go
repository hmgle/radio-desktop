package podcast

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"testing"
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
