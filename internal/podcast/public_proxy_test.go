package podcast

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestDirectoryProxyConnectUsesHostname(t *testing.T) {
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			var connects atomic.Int32
			proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				connects.Add(1)
				if r.Method != "CONNECT" || r.Host != "itunes.apple.com:443" {
					t.Errorf("unexpected proxy request %s %s", r.Method, r.Host)
				}
				w.WriteHeader(http.StatusBadGateway)
			}))
			if scheme == "https" {
				proxy.StartTLS()
			} else {
				proxy.Start()
			}
			defer proxy.Close()
			u, _ := url.Parse(proxy.URL)
			tr := proxy.Client().Transport.(*http.Transport).Clone()
			tr.Proxy = http.ProxyURL(u)
			c := NewClient(tr).PublicClient()
			if _, err := c.Search(t.Context(), "story", "US", 1, nil); !errors.Is(err, ErrDirectoryRequest) || connects.Load() != 1 {
				t.Fatal(err, connects.Load())
			}
			if _, _, err := c.FetchPreview(t.Context(), "http://8.8.8.8/rss", 8); !errors.Is(err, ErrPublicTarget) || connects.Load() != 1 {
				t.Fatal(err, connects.Load())
			}
		})
	}
}

func TestSOCKSDirectoryAndPublicFeedTargets(t *testing.T) {
	for _, scheme := range []string{"socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			// Inspect the SOCKS CONNECT address type and destination, then close
			// without forwarding any traffic. The directory keeps its DNS name.
			for _, tc := range []struct {
				feed string
				want []byte
			}{
				{"", append([]byte{3, 16}, []byte("itunes.apple.com\x01\xbb")...)},
				{"https://rss.example/feed", []byte{1, 8, 8, 8, 8, 1, 187}},
				{"http://rss.example/feed", []byte{1, 8, 8, 8, 8, 0, 80}},
			} {
				proxy, _ := url.Parse(scheme + "://proxy.example:1080")
				client, server := net.Pipe()
				deadline := time.Now().Add(3 * time.Second)
				client.SetDeadline(deadline)
				server.SetDeadline(deadline)
				tr := &http.Transport{Proxy: http.ProxyURL(proxy), DialContext: func(_ context.Context, _, addr string) (net.Conn, error) {
					if addr != proxy.Host {
						t.Errorf("dial %s", addr)
					}
					return client, nil
				}}
				c := NewClient(tr).PublicClient()
				c.transport.(*publicTransport).lookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
					if host != "rss.example" {
						t.Errorf("lookup %s", host)
					}
					return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					defer server.Close()
					greeting := make([]byte, 3)
					if _, err := io.ReadFull(server, greeting); err != nil || !bytes.Equal(greeting, []byte{5, 1, 0}) {
						t.Errorf("SOCKS greeting %v: %v", greeting, err)
						return
					}
					if _, err := server.Write([]byte{5, 0}); err != nil {
						t.Error(err)
						return
					}
					want := append([]byte{5, 1, 0}, tc.want...)
					got := make([]byte, len(want))
					if _, err := io.ReadFull(server, got); err != nil || !bytes.Equal(got, want) {
						t.Errorf("SOCKS target %v, want %v: %v", got, want, err)
					}
				}()
				if tc.feed == "" {
					_, _ = c.Search(t.Context(), "story", "US", 1, nil)
				} else {
					_, _, _ = c.FetchPreview(t.Context(), tc.feed, 8)
				}
				<-done
				client.Close()
			}
		})
	}
}
