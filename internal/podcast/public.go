package podcast

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// PublicClient shares directory throttling and the configured proxy policy.
// Every HTTP hop, including HTML candidates, redirects and feed migrations,
// goes through the same destination check. GUI-only feeds retain LAN support.
func (c *Client) PublicClient() *Client {
	if _, ok := c.transport.(*publicTransport); ok {
		return c
	}
	base, _ := c.transport.(*http.Transport)
	pc := NewClient(&publicTransport{base: base, lookup: net.DefaultResolver.LookupNetIP})
	pc.dirCache = c.dirCache
	pc.appleBase = c.appleBase
	return pc
}

type publicTransport struct {
	base   *http.Transport
	lookup func(context.Context, string, string) ([]netip.Addr, error)
}

var errPublicTarget = errors.New("public podcast destination required")
var excludedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return false
	}
	if ip.Is6() && ip.As16()[0]&0xe0 != 0x20 {
		return false
	}
	for _, prefix := range excludedNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

func (p *publicTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := ValidateURL(req.URL.String(), nil)
	if err != nil || p.base == nil {
		return nil, errPublicTarget
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return nil, errPublicTarget
	}
	ips, err := p.lookup(req.Context(), "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, errPublicTarget
	}
	for _, ip := range ips {
		if !publicAddress(ip) {
			return nil, errPublicTarget
		}
	}

	// Resolve proxy selection against the original URL. Pin the transport target
	// (also the CONNECT/SOCKS destination) while retaining TLS and HTTP identity.
	tr := p.base.Clone()
	if tr.Proxy != nil {
		proxy, err := tr.Proxy(req)
		if err != nil {
			return nil, errPublicTarget
		}
		tr.Proxy = http.ProxyURL(proxy)
		// HTTP forward proxies can route using the unpinned Host header.
		if proxy != nil && (proxy.Scheme == "http" || proxy.Scheme == "https") && u.Scheme == "http" {
			return nil, errPublicTarget
		}
	}
	tr.DisableKeepAlives = true
	tr.ResponseHeaderTimeout = feedResponseHeaderTimeout
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.ServerName = host
	dst := ips[0].Unmap().String()
	if u.Port() != "" {
		dst = net.JoinHostPort(dst, u.Port())
	} else if strings.Contains(dst, ":") {
		dst = "[" + dst + "]"
	}
	pinned := req.Clone(req.Context())
	pinned.URL.Host = dst
	pinned.Host = u.Host
	resp, err := tr.RoundTrip(pinned)
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}

// DirectoryShowURL builds a stable Apple identity without retaining directory
// query parameters. Ignore malformed collection identifiers.
func DirectoryShowURL(id, country string) string {
	if id == "" || !isASCIIAllDigits(id) {
		return ""
	}
	return canonicalApplePodcastURL(id, country)
}
