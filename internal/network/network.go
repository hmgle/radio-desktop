package network

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/netproxy"
)

type IPClass int

const (
	IPPublic IPClass = iota
	IPPrivate
	IPLoopback
)

var excludedPublicPrefixes = [...]netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func ClassifyIP(ip netip.Addr) IPClass {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() {
		return IPLoopback
	}
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() || (ip.Is6() && ip.As16()[0]&0xe0 != 0x20) {
		return IPPrivate
	}
	for _, p := range excludedPublicPrefixes {
		if p.Contains(ip) {
			return IPPrivate
		}
	}
	return IPPublic
}

func IsPublicIP(ip netip.Addr) bool { return ClassifyIP(ip) == IPPublic }

type Config struct{ Mode, URL string }

func (c Config) Validate() error {
	inv := errors.New("radio:invalidSettings")
	if c.Mode != "auto" && c.Mode != "manual" && c.Mode != "direct" {
		return inv
	}
	if c.URL == "" && c.Mode != "manual" {
		return nil
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") ||
		(u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") || strings.TrimSpace(c.URL) != c.URL {
		return inv
	}
	if port, err := strconv.Atoi(u.Port()); err != nil || port < 1 || port > 65535 {
		return inv
	}
	return nil
}

type Session struct {
	Transport     *http.Transport
	relay         *relay
	localMu       sync.Mutex
	fallbackRelay *relay
	lifetime      context.Context
	cancel        context.CancelFunc
	localClosed   bool
	local         *localFileServer
}

func New(c Config) (*Session, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	t := netproxy.Transport().Clone()
	if c.Mode == "direct" {
		t.Proxy = nil
	} else if c.Mode == "manual" {
		u, _ := url.Parse(c.URL)
		t.Proxy = http.ProxyURL(u)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{Transport: t, lifetime: ctx, cancel: cancel}
	if c.Mode != "auto" {
		var err error
		if s.relay, err = s.newRelay(); err != nil {
			cancel()
			t.CloseIdleConnections()
			return nil, err
		}
	}
	return s, nil
}

func (s *Session) localPlaybackURL(raw string) bool {
	if !strings.HasPrefix(raw, "http://127.0.0.1:") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	s.localMu.Lock()
	defer s.localMu.Unlock()
	return s.ownListenerLocked(u)
}

func (s *Session) canRelayMedia(raw string) bool {
	return s != nil && s.relay != nil && raw != "" && !s.localPlaybackURL(raw)
}

func (s *Session) MediaURL(raw string) string {
	if !s.canRelayMedia(raw) {
		return raw
	}
	return s.relay.mediaURL(raw)
}

func (s *Session) StreamURL(raw string, hls bool) string {
	if !hls {
		return s.MediaURL(raw)
	}
	if !s.canRelayMedia(raw) {
		return raw
	}
	return s.relay.typedURL(raw, resourcePlaylist)
}

func (s *Session) ResourceURL(raw string) string {
	if s == nil || s.relay == nil || raw == "" || s.relay.isSignedURL(raw, resourceBinary) {
		return raw
	}
	return s.relay.typedURL(raw, resourceBinary)
}

func (s *Session) OriginalResourceURL(raw string) string {
	if s != nil && s.relay != nil && raw != "" {
		if orig, ok := s.relay.decodeSignedURL(raw, resourceBinary); ok {
			return orig
		}
	}
	return raw
}

func (s *Session) localFileSrv() (*localFileServer, error) {
	if s == nil {
		return nil, errors.New("network session unavailable")
	}
	s.localMu.Lock()
	defer s.localMu.Unlock()
	if s.localClosed {
		return nil, errors.New("network session closed")
	}
	if s.local == nil {
		srv, err := newLocalFileServer()
		if err != nil {
			return nil, err
		}
		s.local = srv
	}
	return s.local, nil
}

func (s *Session) LocalFileURL(rootDir, filePath, contentType string) (string, error) {
	srv, err := s.localFileSrv()
	if err != nil {
		return "", err
	}
	return srv.fileURL(rootDir, filePath, contentType)
}

func (s *Session) RegisterApprovedLocalFile(itemID, filePath, contentType string, expectedSize, expectedMtimeNs int64) (string, error) {
	srv, err := s.localFileSrv()
	if err != nil {
		return "", err
	}
	return srv.registerApprovedFile(itemID, filePath, contentType, expectedSize, expectedMtimeNs)
}

func (s *Session) RevokeApprovedLocalFile(itemID string) {
	if s == nil {
		return
	}
	s.localMu.Lock()
	srv := s.local
	s.localMu.Unlock()
	if srv != nil {
		srv.revokeApprovedFile(itemID)
	}
}

func (s *Session) Close() {
	s.localMu.Lock()
	s.localClosed = true
	fallback, local := s.fallbackRelay, s.local
	s.fallbackRelay, s.local = nil, nil
	s.localMu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	for _, r := range [2]*relay{fallback, s.relay} {
		if r != nil {
			r.server.Close()
			r.client.CloseIdleConnections()
		}
	}
	if local != nil {
		local.Close()
	}
	s.Transport.CloseIdleConnections()
}
