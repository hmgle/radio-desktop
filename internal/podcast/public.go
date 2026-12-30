package podcast

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"radio-desktop/internal/network"
)

var ErrPublicTarget = errors.New("public podcast destination required")

type publicDialSpec struct {
	ips    []netip.Addr
	reqCtx context.Context
}
type publicDialKey struct{}

type publicTransport struct {
	base     *http.Transport
	lookup   func(context.Context, string, string) ([]netip.Addr, error)
	mu       sync.Mutex
	directTr *http.Transport
	proxyTrs map[string]*http.Transport
}

func publicAddress(ip netip.Addr) bool { return network.IsPublicIP(ip) }
func publicHost(host string) bool {
	return host != "" && host != "localhost" && !strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".internal")
}
func DirectoryShowURL(id, country string) string {
	if id != "" && isASCIIAllDigits(id) {
		return canonicalApplePodcastURL(id, country)
	}
	return ""
}

func (c *Client) PublicClient() *Client {
	if _, ok := c.transport.(*publicTransport); ok {
		return c
	}
	base, _ := c.transport.(*http.Transport)
	pc := NewClient(&publicTransport{base: base, lookup: net.DefaultResolver.LookupNetIP})
	pc.directoryHTTP, pc.dirCache, pc.appleBase = c.directoryHTTP, c.dirCache, c.appleBase
	return pc
}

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
	return err != nil || network.IsPublicIP(ip)
}

func (p *publicTransport) getDirectTransport() *http.Transport {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.directTr != nil {
		return p.directTr
	}
	tr := p.base.Clone()
	baseDial := tr.DialContext
	if baseDial == nil {
		baseDial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	tr.Proxy, tr.DialTLSContext, tr.DialTLS, tr.ResponseHeaderTimeout = nil, nil, nil, feedResponseHeaderTimeout
	tr.DialContext = func(ctx context.Context, netw, address string) (net.Conn, error) {
		spec, ok := ctx.Value(publicDialKey{}).(publicDialSpec)
		if !ok || len(spec.ips) == 0 {
			return nil, ErrPublicTarget
		}
		_, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		if spec.reqCtx != nil {
			defer context.AfterFunc(spec.reqCtx, cancel)()
		}
		for i, ip := range spec.ips {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			target := net.JoinHostPort(ip.Unmap().String(), port)
			if i == len(spec.ips)-1 {
				return baseDial(ctx, netw, target)
			}
			attempt, finish := context.WithTimeout(ctx, 2*time.Second)
			conn, err := baseDial(attempt, netw, target)
			finish()
			if err == nil {
				return conn, nil
			}
		}
		return nil, ErrPublicTarget
	}
	p.directTr = tr
	return tr
}

func (p *publicTransport) getProxyTransport(proxy *url.URL, host string) *http.Transport {
	key := proxy.String() + "\x00" + host
	p.mu.Lock()
	defer p.mu.Unlock()
	if tr, ok := p.proxyTrs[key]; ok {
		return tr
	}
	if len(p.proxyTrs) >= 32 {
		for _, old := range p.proxyTrs {
			old.CloseIdleConnections()
		}
		clear(p.proxyTrs)
	}
	if p.proxyTrs == nil {
		p.proxyTrs = make(map[string]*http.Transport)
	}
	tr := p.base.Clone()
	tr.Proxy, tr.ResponseHeaderTimeout = http.ProxyURL(proxy), feedResponseHeaderTimeout
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.ServerName = host
	p.proxyTrs[key] = tr
	return tr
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
	if ip, perr := netip.ParseAddr(host); perr == nil {
		ips = []netip.Addr{ip}
	} else if ips, err = p.lookup(req.Context(), "ip", host); err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errors.New("no podcast addresses resolved")
	}
	for _, ip := range ips {
		if !network.IsPublicIP(ip) {
			return nil, ErrPublicTarget
		}
	}
	var proxy *url.URL
	if p.base.Proxy != nil {
		if proxy, err = p.base.Proxy(req); err != nil {
			return nil, err
		}
		if proxy != nil && (proxy.Scheme == "http" || proxy.Scheme == "https") && u.Scheme == "http" {
			return nil, ErrPublicTarget
		}
	}
	var resp *http.Response
	if proxy == nil {
		resp, err = p.getDirectTransport().RoundTrip(req.WithContext(context.WithValue(req.Context(), publicDialKey{}, publicDialSpec{ips, req.Context()})))
	} else {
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
		pinned.URL.Host, pinned.Host = dst, u.Host
		resp, err = p.getProxyTransport(proxy, host).RoundTrip(pinned)
	}
	if resp != nil {
		resp.Request = req
	}
	return resp, err
}
