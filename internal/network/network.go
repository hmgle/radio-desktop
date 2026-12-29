// Package network supplies one outbound policy for API and media requests.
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

// IPClass categorizes an IP address for SSRF and redirect-safety checks.
type IPClass int

const (
	IPPublic IPClass = iota
	IPPrivate
	IPLoopback
)

var excludedPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// ClassifyIP classifies ip as public, private/special-use, or loopback/unspecified.
func ClassifyIP(ip netip.Addr) IPClass {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() {
		return IPLoopback
	}
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return IPPrivate
	}
	if ip.Is6() && ip.As16()[0]&0xe0 != 0x20 {
		return IPPrivate
	}
	for _, prefix := range excludedPublicPrefixes {
		if prefix.Contains(ip) {
			return IPPrivate
		}
	}
	return IPPublic
}

// IsPublicIP reports whether ip is a globally routable public unicast address.
func IsPublicIP(ip netip.Addr) bool {
	return ClassifyIP(ip) == IPPublic
}

// Config is fixed for a process so a saved change cannot split an active
// playback session across two different network policies.
type Config struct {
	Mode string
	URL  string
}

func (c Config) Validate() error {
	if c.Mode != "auto" && c.Mode != "manual" && c.Mode != "direct" {
		return errors.New("radio:invalidSettings")
	}
	if c.URL == "" && c.Mode != "manual" {
		return nil
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("radio:invalidSettings")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return errors.New("radio:invalidSettings")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 || strings.TrimSpace(c.URL) != c.URL {
		return errors.New("radio:invalidSettings")
	}
	return nil
}

// Session owns its transport and, when overriding system settings, a
// loopback relay for media components with no configurable proxy API.
type Session struct {
	Transport *http.Transport
	relay     *relay

	// Protect the two lazy servers and their shared shutdown boundary.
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
	switch c.Mode {
	case "direct":
		t.Proxy = nil
	case "manual":
		u, _ := url.Parse(c.URL)
		t.Proxy = http.ProxyURL(u)
	}
	s := &Session{Transport: t}
	s.lifetime, s.cancel = context.WithCancel(context.Background())
	if c.Mode != "auto" {
		var err error
		s.relay, err = s.newRelay()
		if err != nil {
			s.cancel()
			t.CloseIdleConnections()
			return nil, err
		}
	}
	return s, nil
}

// A playback address may already refer to a local file or relay. Keep it
// on that listener so even a fixed forward proxy never receives the token.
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

// MediaURL keeps the original URL for automatic platform networking, or
// signs a relay URL when all media must follow an explicit policy.
func (s *Session) MediaURL(raw string) string {
	if s == nil || s.relay == nil || raw == "" || s.localPlaybackURL(raw) {
		return raw
	}
	return s.relay.mediaURL(raw)
}

// StreamURL carries the directory's HLS hint even for extensionless URLs.
func (s *Session) StreamURL(raw string, hls bool) string {
	if !hls {
		return s.MediaURL(raw)
	}
	if s == nil || s.relay == nil || raw == "" || s.localPlaybackURL(raw) {
		return raw
	}
	return s.relay.typedURL(raw, resourcePlaylist)
}

// ResourceURL signs artwork as binary so HEAD and ranges need no body probe.
func (s *Session) ResourceURL(raw string) string {
	if s == nil || s.relay == nil || raw == "" {
		return raw
	}
	if s.relay.isSignedURL(raw, resourceBinary) {
		return raw
	}
	return s.relay.typedURL(raw, resourceBinary)
}

// OriginalResourceURL unwraps a signed loopback binary resource URL back to
// its canonical upstream HTTP(S) URL before persisting it across restarts.
func (s *Session) OriginalResourceURL(raw string) string {
	if s == nil || s.relay == nil || raw == "" {
		return raw
	}
	if orig, ok := s.relay.decodeSignedURL(raw, resourceBinary); ok {
		return orig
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

// LocalFileURL returns a loopback HTTP URL with Range support for a verified
// local audio file inside rootDir, available in all proxy modes.
func (s *Session) LocalFileURL(rootDir, filePath, contentType string) (string, error) {
	srv, err := s.localFileSrv()
	if err != nil {
		return "", err
	}
	return srv.fileURL(rootDir, filePath, contentType)
}

// RegisterApprovedLocalFile binds one explicitly user-selected regular audio
// file to an authenticated loopback Range URL tied to (itemID, size, mtime).
func (s *Session) RegisterApprovedLocalFile(itemID, filePath, contentType string, expectedSize, expectedMtimeNs int64) (string, error) {
	srv, err := s.localFileSrv()
	if err != nil {
		return "", err
	}
	return srv.registerApprovedFile(itemID, filePath, contentType, expectedSize, expectedMtimeNs)
}

// RevokeApprovedLocalFile invalidates any active loopback token for itemID.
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
	fallback := s.fallbackRelay
	s.fallbackRelay = nil
	local := s.local
	s.local = nil
	s.localMu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	if fallback != nil {
		fallback.server.Close()
		fallback.client.CloseIdleConnections()
	}
	if local != nil {
		local.Close()
	}
	if s.relay != nil {
		s.relay.server.Close()
		s.relay.client.CloseIdleConnections()
	}
	s.Transport.CloseIdleConnections()
}
