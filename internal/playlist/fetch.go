package playlist

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
)

const (
	MaxRedirects          = 5
	DefaultFetchTimeout   = 20 * time.Second
	responseHeaderTimeout = 15 * time.Second
)

// Fetcher downloads and parses remote extended M3U playlists using the app's
// configured HTTP transport/proxy policy with redirect, timeout, size, and
// entry-count safeguards.
type Fetcher struct {
	transport *http.Transport
	userAgent string
	timeout   time.Duration
	lookup    func(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// NewFetcher constructs a playlist fetcher wrapping base (which may be nil for
// http.DefaultTransport).
func NewFetcher(base *http.Transport) *Fetcher {
	var tr *http.Transport
	if base != nil {
		tr = base.Clone()
	} else if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.ResponseHeaderTimeout = responseHeaderTimeout
	return &Fetcher{
		transport: tr,
		userAgent: buildinfo.UserAgent(),
		timeout:   DefaultFetchTimeout,
		lookup:    net.DefaultResolver.LookupNetIP,
	}
}

// ValidatePlaylistURL trims and validates a remote HTTP(S) playlist URL.
func ValidatePlaylistURL(raw string) (string, *url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > MaxURLBytes {
		return "", nil, ErrInvalidURL
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", nil, ErrInvalidURL
	}
	return trimmed, u, nil
}

// Fetch downloads and parses a remote M3U playlist. It does not prefetch any
// stream URLs, logos, or EPG resources referenced inside the playlist.
func (f *Fetcher) Fetch(ctx context.Context, rawURL string) ([]model.Station, error) {
	trimmed, initialURL, err := ValidatePlaylistURL(rawURL)
	if err != nil {
		return nil, err
	}

	fetchCtx := ctx
	if f.timeout > 0 {
		var cancel context.CancelFunc
		fetchCtx, cancel = context.WithTimeout(ctx, f.timeout)
		defer cancel()
	}

	initialClass := f.classifyTarget(fetchCtx, initialURL)

	client := &http.Client{
		Transport: f.transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= MaxRedirects {
				return ErrTooManyRedirect
			}
			if req.URL == nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || req.URL.Hostname() == "" {
				return ErrInvalidURL
			}
			hopClass := f.classifyTarget(req.Context(), req.URL)
			// Public initial URLs must never redirect to private/loopback targets.
			if initialClass == targetPublic && hopClass != targetPublic {
				return ErrRedirectBlocked
			}
			// Non-loopback initial URLs must never redirect to loopback targets.
			if initialClass != targetLoopback && hopClass == targetLoopback {
				return ErrRedirectBlocked
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, trimmed, nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("User-Agent", f.userAgent)
	req.Header.Set("Accept", "audio/x-mpegurl, application/vnd.apple.mpegurl, text/plain;q=0.9, */*;q=0.1")

	resp, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && urlErr.Err != nil {
			if errors.Is(urlErr.Err, ErrRedirectBlocked) || errors.Is(urlErr.Err, ErrTooManyRedirect) || errors.Is(urlErr.Err, ErrInvalidURL) {
				return nil, urlErr.Err
			}
		}
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxPlaylistBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxPlaylistBytes {
		return nil, ErrTooLarge
	}

	base := initialURL
	if resp.Request != nil && resp.Request.URL != nil {
		base = resp.Request.URL
	}
	return ParseM3U(data, base)
}

type targetClass int

const (
	targetPublic targetClass = iota
	targetPrivate
	targetLoopback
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

func (f *Fetcher) classifyTarget(ctx context.Context, u *url.URL) targetClass {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return targetLoopback
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return classifyIP(ip)
	}
	if strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return targetPrivate
	}
	if f.lookup == nil {
		return targetPublic
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := f.lookup(lookupCtx, "ip", host)
	if err != nil || len(ips) == 0 {
		// When proxied or offline, DNS resolution may fail locally; treat
		// non-literal public-looking hostnames conservatively as public for
		// initial classification, and non-public if lookup fails on a redirect.
		return targetPublic
	}
	worst := targetPublic
	for _, ip := range ips {
		c := classifyIP(ip)
		if c == targetLoopback {
			return targetLoopback
		}
		if c == targetPrivate {
			worst = targetPrivate
		}
	}
	return worst
}

func classifyIP(ip netip.Addr) targetClass {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() {
		return targetLoopback
	}
	if ip.Zone() != "" || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return targetPrivate
	}
	if ip.Is6() && ip.As16()[0]&0xe0 != 0x20 {
		return targetPrivate
	}
	for _, prefix := range excludedPublicPrefixes {
		if prefix.Contains(ip) {
			return targetPrivate
		}
	}
	return targetPublic
}
