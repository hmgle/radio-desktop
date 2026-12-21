package podcast

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// PublicClient shares directory throttling and the configured proxy policy.
// Every external feed hop, including HTML candidates, redirects and feed migrations,
// goes through the same destination check. GUI-only feeds retain LAN support.
func (c *Client) PublicClient() *Client {
	if _, ok := c.transport.(*publicTransport); ok {
		return c
	}
	base, _ := c.transport.(*http.Transport)
	pc := NewClient(&publicTransport{base: base, lookup: net.DefaultResolver.LookupNetIP})
	pc.directoryHTTP = c.directoryHTTP
	pc.dirCache = c.dirCache
	pc.appleBase = c.appleBase
	return pc
}

type publicTransport struct {
	base   *http.Transport
	lookup func(context.Context, string, string) ([]netip.Addr, error)
}

// ErrPublicTarget indicates that the public-only destination policy refused a request.
var ErrPublicTarget = errors.New("public podcast destination required")
var excludedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}

func publicAddress(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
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

// PublicCandidate screens untrusted links without fetching them or resolving
// arbitrary names from a page. The transport still verifies DNS on every hop.
func PublicCandidate(raw string) bool {
	u, err := ValidateURL(raw, nil)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if !publicHost(host) {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err != nil || publicAddress(ip)
}

func publicHost(host string) bool {
	return host != "" && host != "localhost" && !strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".internal")
}

func (p *publicTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := ValidateURL(req.URL.String(), nil)
	if err != nil || p.base == nil {
		return nil, ErrPublicTarget
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if !publicHost(host) {
		return nil, ErrPublicTarget
	}
	var ips []netip.Addr
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		ips = []netip.Addr{ip}
	} else {
		ips, err = p.lookup(req.Context(), "ip", host)
		if err != nil {
			return nil, err
		}
	}
	if len(ips) == 0 {
		return nil, errors.New("no podcast addresses resolved")
	}
	for _, ip := range ips {
		if !publicAddress(ip) {
			return nil, ErrPublicTarget
		}
	}

	// Resolve proxy selection against the original URL. Pin the transport target
	// (also the CONNECT/SOCKS destination) while retaining TLS and HTTP identity.
	tr := p.base.Clone()
	proxied := false
	if tr.Proxy != nil {
		proxy, err := tr.Proxy(req)
		if err != nil {
			return nil, err
		}
		proxied = proxy != nil
		tr.Proxy = http.ProxyURL(proxy)
		// HTTP forward proxies can route using the unpinned Host header.
		if proxy != nil && (proxy.Scheme == "http" || proxy.Scheme == "https") && u.Scheme == "http" {
			return nil, ErrPublicTarget
		}
	}
	tr.DisableKeepAlives = true
	tr.ResponseHeaderTimeout = feedResponseHeaderTimeout
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.ServerName = host
	if !proxied {
		// Keep the hostname for HTTP and TLS. Only the dialer sees IP literals.
		dial := tr.DialContext
		if dial == nil {
			dial = (&net.Dialer{}).DialContext
		}
		tr.DialTLSContext = nil
		tr.DialTLS = nil
		tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			// Transport may detach the dial from the request's cancellation.
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(req.Context(), cancel)
			defer stop()
			for i, ip := range ips {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				target := net.JoinHostPort(ip.Unmap().String(), port)
				if i == len(ips)-1 {
					return dial(ctx, network, target)
				}
				// A blackholed route must leave time for the next address.
				attempt, finish := context.WithTimeout(ctx, 2*time.Second)
				conn, err := dial(attempt, network, target)
				finish()
				if err == nil {
					return conn, nil
				}
			}
			return nil, ErrPublicTarget
		}
		return tr.RoundTrip(req)
	}
	// The proxy resolves no destination names. Prefer IPv4 for tunnels
	// when both families are available, without replaying HTTP requests.
	dst := ips[0].Unmap().String()
	for _, ip := range ips {
		if ip.Unmap().Is4() {
			dst = ip.Unmap().String()
			break
		}
	}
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
