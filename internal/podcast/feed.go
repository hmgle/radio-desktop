// Package podcast implements public RSS 2.0 / Atom podcast feed fetching,
// Apple Podcasts directory search/charts, OPML import/export, chapters,
// timed VTT/SRT transcripts, offline downloads, and background auto-refresh.
package podcast

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/netproxy"
	"golang.org/x/net/html"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
)

const (
	maxFeedBytes              = 10 << 20 // 10 MiB for metadata, directory JSON, chapters, and OPML
	maxRSSFeedBytes           = 50 << 20 // 50 MiB decompressed RSS/Atom safety cap (stream-parsed)
	maxDiscoverHTMLBytes      = 4 << 20  // 4 MiB for HTML <head> feed auto-discovery
	maxXMLDepth               = 64
	maxEpisodes               = 10_000
	maxRedirects              = 5
	requestTimeout            = 25 * time.Second
	feedRequestTimeout        = 60 * time.Second
	feedResponseHeaderTimeout = 20 * time.Second
	DefaultPreviewEpisodes    = 8
	DefaultBrowseEpisodes     = 50
	podcastNS                 = "https://podcastindex.org/namespace/1.0"
	podloveChapterNS          = "http://podlove.org/simple-chapters"
)

var (
	ErrInvalidURL   = errors.New("radio:podcastInvalidURL")
	ErrInvalidFeed  = errors.New("radio:podcastInvalidFeed")
	ErrLimit        = errors.New("radio:podcastLimit")
	ErrRateLimited  = errors.New("radio:podcastRateLimited")
	ErrNoPublicFeed = errors.New("radio:podcastNoPublicFeed")
)

type parsedFeedError struct {
	err error
}

func (e parsedFeedError) Error() string { return e.err.Error() }
func (e parsedFeedError) Unwrap() error { return e.err }

// IsInvalidFeedDocument reports whether err came from a document already
// recognized as an RSS/Atom feed root (so HTML auto-discovery should not run).
func IsInvalidFeedDocument(err error) bool {
	var pe parsedFeedError
	return errors.As(err, &pe)
}

// Client wraps outbound HTTP transport and directory caches for podcast calls.
type Client struct {
	transport     http.RoundTripper
	http          *http.Client // follows safe redirects up to maxRedirects
	noRedir       *http.Client // manual redirect loop for canonical URL tracking
	directoryHTTP *http.Client // fixed Apple APIs only, shared with PublicClient
	dirCache      *directoryCache
	appleBase     string // overridable in tests; default https://itunes.apple.com
}

// NewClient constructs a podcast HTTP client honoring the app's transport policy.
func NewClient(transport http.RoundTripper) *Client {
	if transport == nil {
		transport = netproxy.Transport()
	}
	feedTransport := transport
	if ht, ok := transport.(*http.Transport); ok && ht.ResponseHeaderTimeout == 0 {
		cloned := ht.Clone()
		cloned.ResponseHeaderTimeout = feedResponseHeaderTimeout
		feedTransport = cloned
	}
	return &Client{
		transport: transport,
		http: &http.Client{
			Transport:     transport,
			Timeout:       requestTimeout,
			CheckRedirect: safeRedirectPolicy,
		},
		directoryHTTP: &http.Client{
			Transport: transport,
			Timeout:   requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		noRedir: &http.Client{
			Transport: feedTransport,
			Timeout:   feedRequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		dirCache:  newDirectoryCache(),
		appleBase: "https://itunes.apple.com",
	}
}

func safeRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return ErrLimit
	}
	if _, err := ValidateURL(req.URL.String(), nil); err != nil {
		return err
	}
	return nil
}

// ValidateURL parses and resolves raw against optional base, enforcing http(s),
// non-empty host, no credentials, and stripped fragment.
func ValidateURL(raw string, base *url.URL) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ErrInvalidURL
	}
	var u *url.URL
	var err error
	if base != nil {
		u, err = base.Parse(raw)
	} else {
		u, err = url.Parse(raw)
	}
	if err != nil {
		return nil, ErrInvalidURL
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, ErrInvalidURL
	}
	u.Fragment = ""
	return u, nil
}

// IsApplePodcastURL reports whether raw points to podcasts.apple.com or itunes.apple.com.
func IsApplePodcastURL(raw string) bool {
	u, err := ValidateURL(raw, nil)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "podcasts.apple.com" || host == "itunes.apple.com"
}

func readBoundedBody(resp *http.Response, limit int64) ([]byte, error) {
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("radio:podcastHTTP: %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, ErrLimit
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrLimit
	}
	return data, nil
}

type boundedReader struct {
	r         io.Reader
	remaining int64
	exceeded  bool
	readErr   error
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.exceeded {
		return 0, ErrLimit
	}
	if len(p) == 0 {
		return 0, nil
	}
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, err := b.r.Read(p)
	if int64(n) > b.remaining {
		b.remaining = 0
		b.exceeded = true
		return 0, ErrLimit
	}
	b.remaining -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		b.readErr = err
	}
	return n, err
}

type captureReader struct {
	r         io.Reader
	buf       bytes.Buffer
	limit     int64
	truncated bool
	disabled  bool
	readErr   error
	eof       bool
}

func (c *captureReader) disable() {
	c.disabled = true
	c.buf = bytes.Buffer{}
}

func (c *captureReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 && !c.disabled && !c.truncated {
		remain := c.limit - int64(c.buf.Len())
		if remain <= 0 {
			c.truncated = true
		} else if int64(n) > remain {
			c.buf.Write(p[:remain])
			c.truncated = true
		} else {
			c.buf.Write(p[:n])
		}
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			c.eof = true
		} else if c.readErr == nil {
			c.readErr = err
		}
	}
	return n, err
}

func drainAndDiscoverHTML(capR *captureReader, body io.Reader, base *url.URL) ([]string, error) {
	if capR.readErr != nil {
		return nil, capR.readErr
	}
	if !capR.truncated && !capR.eof {
		remain := capR.limit - int64(capR.buf.Len())
		if remain > 0 {
			if _, err := io.CopyN(&capR.buf, body, remain); err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
		}
	}
	return discoverHTMLFeeds(capR.buf.Bytes(), base), nil
}

type parseOptions struct {
	maxBytes            int64
	previewEpisodeLimit int
	skipEpisodeDetails  bool
	allowHTMLDiscovery  bool
	onFeedRoot          func()
}

// Fetch retrieves and stream-parses a full feed URL with conditional GET and
// safe canonical redirect handling (301/308 & <itunes:new-feed-url>). Returns
// (nil, true, nil) on HTTP 304 Not Modified.
func (c *Client) Fetch(ctx context.Context, rawURL string, old *model.PodcastFeed) (*model.PodcastPreview, bool, error) {
	// Preview validators describe the full HTTP response, even when only
	// the first few episodes were parsed. A 304 cannot fill that gap.
	if old != nil && old.InitialSyncPending {
		old = nil
	}
	return c.fetch(ctx, rawURL, old, parseOptions{
		maxBytes: maxRSSFeedBytes,
	})
}

// FetchWithDiscovery retrieves and stream-parses a full feed URL, falling back
// to HTML <link rel="alternate|feed"> discovery on the same response when the
// document is not an RSS/Atom feed. When HTML discovery succeeds, the returned
// PodcastPreview carries CandidateURLs.
func (c *Client) FetchWithDiscovery(ctx context.Context, rawURL string) (*model.PodcastPreview, bool, error) {
	return c.fetch(ctx, rawURL, nil, parseOptions{
		maxBytes:           maxRSSFeedBytes,
		allowHTMLDiscovery: true,
	})
}

// FetchPreview retrieves and stream-parses a lightweight preview of a feed URL,
// stopping early once show metadata and up to maxPreviewEpisodes episodes have
// been read (and skipping episode show notes / chapters / transcripts).
func (c *Client) FetchPreview(ctx context.Context, rawURL string, maxPreviewEpisodes int) (*model.PodcastPreview, bool, error) {
	if maxPreviewEpisodes <= 0 {
		maxPreviewEpisodes = DefaultPreviewEpisodes
	}
	return c.fetch(ctx, rawURL, nil, parseOptions{
		maxBytes:            maxRSSFeedBytes,
		previewEpisodeLimit: maxPreviewEpisodes,
		skipEpisodeDetails:  true,
	})
}

// FetchPreviewWithDiscovery retrieves a lightweight preview of a feed URL,
// falling back to HTML <link rel="alternate|feed"> discovery on the same
// response when the document is not an RSS/Atom feed.
func (c *Client) FetchPreviewWithDiscovery(ctx context.Context, rawURL string, maxPreviewEpisodes int) (*model.PodcastPreview, bool, error) {
	if maxPreviewEpisodes <= 0 {
		maxPreviewEpisodes = DefaultPreviewEpisodes
	}
	return c.fetch(ctx, rawURL, nil, parseOptions{
		maxBytes:            maxRSSFeedBytes,
		previewEpisodeLimit: maxPreviewEpisodes,
		skipEpisodeDetails:  true,
		allowHTMLDiscovery:  true,
	})
}

// FetchBrowse retrieves a browsable feed snapshot with episode descriptions and
// chapters intact. When maxEpisodes > 0, streaming stops early after maxEpisodes
// items; when maxEpisodes == 0, all episodes up to the parser limit are read.
func (c *Client) FetchBrowse(ctx context.Context, rawURL string, maxEpisodes int) (*model.PodcastPreview, bool, error) {
	if maxEpisodes < 0 {
		maxEpisodes = DefaultBrowseEpisodes
	}
	return c.fetch(ctx, rawURL, nil, parseOptions{
		maxBytes:            maxRSSFeedBytes,
		previewEpisodeLimit: maxEpisodes,
	})
}

// FetchBrowseWithDiscovery retrieves a browsable feed snapshot, falling back to
// HTML feed discovery when the document is a webpage.
func (c *Client) FetchBrowseWithDiscovery(ctx context.Context, rawURL string, maxEpisodes int) (*model.PodcastPreview, bool, error) {
	if maxEpisodes < 0 {
		maxEpisodes = DefaultBrowseEpisodes
	}
	return c.fetch(ctx, rawURL, nil, parseOptions{
		maxBytes:            maxRSSFeedBytes,
		previewEpisodeLimit: maxEpisodes,
		allowHTMLDiscovery:  true,
	})
}

func (c *Client) fetch(ctx context.Context, rawURL string, old *model.PodcastFeed, opts parseOptions) (*model.PodcastPreview, bool, error) {
	current, err := ValidateURL(rawURL, nil)
	if err != nil {
		return nil, false, err
	}
	canonical := current
	visited := make(map[string]struct{})

	for step := 0; step <= maxRedirects; step++ {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		curStr := current.String()
		if _, seen := visited[curStr]; seen {
			return nil, false, ErrInvalidURL
		}
		visited[curStr] = struct{}{}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, curStr, nil)
		if err != nil {
			return nil, false, ErrInvalidURL
		}
		req.Header.Set("User-Agent", buildinfo.UserAgent())
		req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml;q=0.9, */*;q=0.1")
		if old != nil && old.URL == curStr {
			if old.ETag != "" {
				req.Header.Set("If-None-Match", old.ETag)
			}
			if old.Modified != "" {
				req.Header.Set("If-Modified-Since", old.Modified)
			}
		}

		resp, err := c.noRedir.Do(req)
		if err != nil {
			return nil, false, err
		}
		if resp.StatusCode == http.StatusNotModified && old != nil {
			resp.Body.Close()
			return nil, true, nil
		}
		if resp.StatusCode == http.StatusMovedPermanently ||
			resp.StatusCode == http.StatusFound ||
			resp.StatusCode == http.StatusSeeOther ||
			resp.StatusCode == http.StatusTemporaryRedirect ||
			resp.StatusCode == http.StatusPermanentRedirect {
			loc := resp.Header.Get("Location")
			resp.Body.Close()
			next, err := ValidateURL(loc, current)
			if err != nil {
				return nil, false, err
			}
			// Only persist a permanent redirect reached along an unbroken canonical chain.
			if (resp.StatusCode == http.StatusMovedPermanently || resp.StatusCode == http.StatusPermanentRedirect) && canonical.String() == curStr {
				canonical = next
			}
			current = next
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			return nil, false, fmt.Errorf("radio:podcastHTTP: %d", resp.StatusCode)
		}
		if opts.maxBytes > 0 && resp.ContentLength > opts.maxBytes {
			resp.Body.Close()
			return nil, false, ErrLimit
		}

		etag := strings.TrimSpace(resp.Header.Get("ETag"))
		modified := strings.TrimSpace(resp.Header.Get("Last-Modified"))

		var bodyReader io.Reader = resp.Body
		var capR *captureReader
		stepOpts := opts
		if opts.allowHTMLDiscovery {
			capR = &captureReader{r: resp.Body, limit: maxDiscoverHTMLBytes}
			bodyReader = capR
			stepOpts.onFeedRoot = capR.disable
		}
		preview, err := parseFeedReader(bodyReader, current, stepOpts)
		if err != nil {
			if capR != nil && errors.Is(err, ErrInvalidFeed) && !IsInvalidFeedDocument(err) {
				urls, derr := drainAndDiscoverHTML(capR, resp.Body, current)
				resp.Body.Close()
				if derr != nil {
					return nil, false, derr
				}
				if len(urls) == 1 && (urls[0] == curStr || urls[0] == rawURL) {
					return nil, false, err
				}
				if len(urls) > 0 {
					return &model.PodcastPreview{
						SubscriptionURL: rawURL,
						CandidateURLs:   urls,
					}, false, nil
				}
				return nil, false, err
			}
			resp.Body.Close()
			return nil, false, err
		}
		resp.Body.Close()
		if preview.Feed.NewFeedURL != "" {
			if next, err := ValidateURL(preview.Feed.NewFeedURL, current); err == nil && next.String() != curStr {
				canonical = next
				current = next
				continue
			}
		}
		preview.Feed.URL = canonical.String()
		if canonical.String() == curStr {
			preview.Feed.ETag = etag
			preview.Feed.Modified = modified
		}
		preview.Feed.RefreshedAt = time.Now().UTC().Format(time.RFC3339Nano)
		preview.SubscriptionURL = rawURL
		return &preview, false, nil
	}
	return nil, false, ErrLimit
}

// Discover finds public RSS/Atom feed URLs from a direct feed URL, an Apple
// Podcasts URL, or an HTML webpage with <link rel="alternate|feed">.
func (c *Client) Discover(ctx context.Context, rawURL string) ([]string, error) {
	u, err := ValidateURL(rawURL, nil)
	if err != nil {
		return nil, err
	}
	if IsApplePodcastURL(u.String()) {
		return c.discoverApple(ctx, u)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("radio:podcastHTTP: %d", resp.StatusCode)
	}
	finalURL := resp.Request.URL
	if finalURL == nil {
		finalURL = u
	}
	capR := &captureReader{r: resp.Body, limit: maxDiscoverHTMLBytes}
	if _, err := parseFeedReader(capR, finalURL, parseOptions{
		maxBytes:            maxRSSFeedBytes,
		previewEpisodeLimit: 1,
		skipEpisodeDetails:  true,
		onFeedRoot:          capR.disable,
	}); err == nil {
		return []string{u.String()}, nil
	} else if IsInvalidFeedDocument(err) {
		return nil, nil
	} else if !errors.Is(err, ErrInvalidFeed) {
		return nil, err
	}
	return drainAndDiscoverHTML(capR, resp.Body, finalURL)
}

func parseApplePodcastURL(u *url.URL) (id, country string) {
	if u == nil {
		return "", ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	id = model.ApplePodcastID(u.String())
	if len(parts) > 0 && len(parts[0]) == 2 && isASCIIAlpha(parts[0]) {
		country = strings.ToLower(parts[0])
	}
	return id, country
}

func canonicalApplePodcastURL(id, country string) string {
	if country != "" {
		return fmt.Sprintf("https://podcasts.apple.com/%s/podcast/id%s", strings.ToLower(country), id)
	}
	return fmt.Sprintf("https://podcasts.apple.com/podcast/id%s", id)
}

// ApplePodcastIDKey returns a region- and slug-independent identity key
// ("apple-id:<digits>") for Apple Podcasts URLs, or "" for other URLs.
func ApplePodcastIDKey(raw string) string {
	id := model.ApplePodcastID(raw)
	if id == "" {
		return ""
	}
	return "apple-id:" + id
}

// CanonicalApplePodcastURL returns the normalized Apple Podcasts show URL
// (without slug or query string) if raw is a valid Apple Podcasts show URL.
func CanonicalApplePodcastURL(raw string) string {
	u, err := ValidateURL(raw, nil)
	if err != nil || !IsApplePodcastURL(u.String()) {
		return ""
	}
	id, cc := parseApplePodcastURL(u)
	if id == "" {
		return ""
	}
	return canonicalApplePodcastURL(id, cc)
}

func (c *Client) discoverApple(ctx context.Context, u *url.URL) ([]string, error) {
	id, country := parseApplePodcastURL(u)
	if id == "" {
		return nil, ErrNoPublicFeed
	}
	params := url.Values{"id": {id}}
	if country != "" {
		params.Set("country", country)
	}
	rows, err := c.appleJSON(ctx, "lookup", params)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	seen := make(map[string]struct{})
	for _, row := range rows {
		rawFeed, _ := row["feedUrl"].(string)
		if valid, err := ValidateURL(rawFeed, nil); err == nil {
			s := valid.String()
			if _, dup := seen[s]; !dup {
				seen[s] = struct{}{}
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func discoverHTMLFeeds(data []byte, base *url.URL) []string {
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	resolvedBase := base
	var found []string
	seen := make(map[string]struct{})

	var walk func(*html.Node, bool)
	walk = func(n *html.Node, inHead bool) {
		if n.Type == html.ElementNode {
			switch strings.ToLower(n.Data) {
			case "head":
				inHead = true
			case "base":
				if inHead {
					for _, a := range n.Attr {
						if strings.EqualFold(a.Key, "href") {
							if b, err := ValidateURL(a.Val, base); err == nil {
								resolvedBase = b
							}
						}
					}
				}
			case "link":
				if inHead {
					var rel, typ, href string
					for _, a := range n.Attr {
						switch strings.ToLower(a.Key) {
						case "rel":
							rel = a.Val
						case "type":
							typ = strings.ToLower(strings.TrimSpace(strings.Split(a.Val, ";")[0]))
						case "href":
							href = a.Val
						}
					}
					relOK := false
					for _, tok := range strings.Fields(rel) {
						if strings.EqualFold(tok, "alternate") || strings.EqualFold(tok, "feed") {
							relOK = true
							break
						}
					}
					if relOK && (typ == "application/rss+xml" || typ == "application/atom+xml") {
						if u, err := ValidateURL(href, resolvedBase); err == nil {
							s := u.String()
							if _, dup := seen[s]; !dup {
								seen[s] = struct{}{}
								found = append(found, s)
							}
						}
					}
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, inHead)
		}
	}
	walk(doc, false)
	return found
}

// ---- RSS 2.0 & Atom XML Parser ----

type xmlNode struct {
	name           string
	space          string
	text           strings.Builder
	base           *url.URL
	isHTML         bool
	skipText       bool
	updated        string
	rawDescription string
	rawDescHTML    bool
	hasRawDesc     bool
}

type feedScope int

const (
	scopeOther feedScope = iota
	scopeFeed
	scopeEpisode
)

func computeScope(stack []*xmlNode) feedScope {
	switch len(stack) {
	case 1:
		if stack[0].name == "feed" {
			return scopeFeed
		}
	case 2:
		if stack[0].name == "rss" && stack[1].name == "channel" {
			return scopeFeed
		}
		if stack[0].name == "feed" && stack[1].name == "entry" {
			return scopeEpisode
		}
	case 3:
		if stack[0].name == "rss" && stack[1].name == "channel" && stack[2].name == "item" {
			return scopeEpisode
		}
	}
	return scopeOther
}

// ParseFeed parses RSS 2.0 or Atom XML bytes into a PodcastPreview.
func ParseFeed(data []byte, base *url.URL) (model.PodcastPreview, error) {
	return parseFeedReader(bytes.NewReader(data), base, parseOptions{
		maxBytes: maxRSSFeedBytes,
	})
}

func parseFeedReader(r io.Reader, base *url.URL, opts parseOptions) (model.PodcastPreview, error) {
	limit := opts.maxBytes
	if limit <= 0 {
		limit = maxRSSFeedBytes
	}
	bounded := &boundedReader{r: r, remaining: limit}
	br := bufio.NewReaderSize(bounded, 32*1024)

	// Reject UTF-16 BOMs like radio-cli; strip UTF-8 BOM.
	peek, err := br.Peek(3)
	if err != nil && !errors.Is(err, io.EOF) {
		if bounded.exceeded {
			return model.PodcastPreview{}, ErrLimit
		}
		if bounded.readErr != nil {
			return model.PodcastPreview{}, bounded.readErr
		}
		return model.PodcastPreview{}, ErrInvalidFeed
	}
	if len(peek) >= 2 && ((peek[0] == 0xff && peek[1] == 0xfe) || (peek[0] == 0xfe && peek[1] == 0xff)) {
		return model.PodcastPreview{}, ErrInvalidFeed
	}
	if len(peek) >= 3 && peek[0] == 0xef && peek[1] == 0xbb && peek[2] == 0xbf {
		_, _ = br.Discard(3)
	}

	dec := xml.NewDecoder(br)
	dec.Strict = true
	dec.Entity = xml.HTMLEntity

	var stack []*xmlNode
	feed := model.PodcastFeed{URL: base.String()}
	var episodes []model.PodcastEpisode
	var current *model.PodcastEpisode
	root := ""
	itemCount := 0
	truncated := false
	earlyStopped := false

	invalidFeedErr := func() error {
		if root != "" {
			return parsedFeedError{err: ErrInvalidFeed}
		}
		return ErrInvalidFeed
	}

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if bounded.exceeded {
				return model.PodcastPreview{}, ErrLimit
			}
			if bounded.readErr != nil {
				return model.PodcastPreview{}, bounded.readErr
			}
			return model.PodcastPreview{}, invalidFeedErr()
		}
		switch t := tok.(type) {
		case xml.Directive:
			// Reject <!DOCTYPE ...> to prevent XXE / billion-laughs style inputs.
			if bytes.Contains(bytes.ToUpper(t), []byte("DOCTYPE")) || bytes.Contains(bytes.ToUpper(t), []byte("ENTITY")) {
				return model.PodcastPreview{}, invalidFeedErr()
			}
		case xml.StartElement:
			name := t.Name.Local
			space := t.Name.Space
			if len(stack) == 0 {
				if root != "" || (name != "rss" && name != "feed") {
					return model.PodcastPreview{}, invalidFeedErr()
				}
				root = name
				if opts.onFeedRoot != nil {
					opts.onFeedRoot()
				}
			}
			if len(stack) >= maxXMLDepth {
				return model.PodcastPreview{}, ErrLimit
			}
			parentBase := base
			parentSkipText := false
			if len(stack) > 0 {
				parentBase = stack[len(stack)-1].base
				parentSkipText = stack[len(stack)-1].skipText
			}
			nodeBase := parentBase
			for _, a := range t.Attr {
				if a.Name.Local == "base" && (a.Name.Space == "xml" || a.Name.Space == "http://www.w3.org/XML/1998/namespace") {
					nb, err := ValidateURL(a.Value, parentBase)
					if err != nil {
						return model.PodcastPreview{}, err
					}
					nodeBase = nb
					break
				}
			}
			attrVal := func(key string) string {
				for _, a := range t.Attr {
					if a.Name.Local == key {
						return a.Value
					}
				}
				return ""
			}
			attrURL := func(key string) string {
				if v := attrVal(key); v != "" {
					if u, err := ValidateURL(v, nodeBase); err == nil {
						return u.String()
					}
				}
				return ""
			}

			parentScope := computeScope(stack)
			if parentScope == scopeFeed && ((root == "feed" && name == "entry") || (root == "rss" && name == "item")) {
				itemCount++
				if itemCount > maxEpisodes || current != nil {
					return model.PodcastPreview{}, ErrLimit
				}
				current = &model.PodcastEpisode{}
			}

			if current != nil && !opts.skipEpisodeDetails {
				if name == "chapters" && parentScope == scopeEpisode && space == podcastNS {
					if u := attrURL("url"); u != "" {
						current.ChaptersURL = u
					}
				} else if name == "chapter" && space == podloveChapterNS {
					if posMs, ok := parseDurationMs(attrVal("start")); ok {
						current.Chapters = append(current.Chapters, model.PodcastChapter{
							Title:      cleanPlainText(attrVal("title")),
							PositionMs: posMs,
						})
					}
				} else if name == "transcript" && parentScope == scopeEpisode && space == podcastNS {
					if u := attrURL("url"); u != "" {
						current.Transcripts = append(current.Transcripts, model.PodcastTranscriptRef{
							URL:      u,
							Mime:     strings.TrimSpace(attrVal("type")),
							Language: strings.TrimSpace(attrVal("language")),
						})
					}
				}
			}

			if parentScope == scopeEpisode && (name == "enclosure" || (name == "link" && attrVal("rel") == "enclosure")) {
				if current != nil && current.URL == "" {
					mimeType := strings.ToLower(strings.TrimSpace(strings.Split(attrVal("type"), ";")[0]))
					if mimeType == "" || strings.HasPrefix(mimeType, "audio/") || mimeType == "application/octet-stream" || mimeType == "application/ogg" {
						uKey := "url"
						if name == "link" {
							uKey = "href"
						}
						if u := attrURL(uKey); u != "" {
							current.URL = u
							current.Mime = mimeType
							if n, err := strconv.ParseInt(strings.TrimSpace(attrVal("length")), 10, 64); err == nil && n > 0 {
								current.Bytes = n
							}
						}
					}
				}
			} else if parentScope == scopeFeed && name == "image" {
				if u := attrURL("href"); u != "" {
					feed.Image = u
				}
			} else if (parentScope == scopeFeed || parentScope == scopeEpisode) && name == "link" {
				rel := attrVal("rel")
				// In RSS channels, <atom:link href="..."/> without rel often points to
				// the feed XML itself; only allow omitted rel for Atom feeds or when
				// Website is not yet populated.
				if rel == "alternate" || (rel == "" && (root == "feed" || (current == nil && feed.Website == "") || (current != nil && current.Website == ""))) {
					if u := attrURL("href"); u != "" {
						if current != nil {
							current.Website = u
						} else {
							feed.Website = u
						}
					}
				}
			}

			typ := strings.ToLower(strings.TrimSpace(attrVal("type")))
			isHTML := root != "feed" || typ == "html" || typ == "text/html"
			skipText := parentSkipText ||
				(opts.skipEpisodeDetails && current != nil && parentScope == scopeEpisode &&
					(name == "description" || name == "summary" || name == "content" || name == "encoded"))
			stack = append(stack, &xmlNode{
				name:     name,
				space:    space,
				base:     nodeBase,
				isHTML:   isHTML,
				skipText: skipText,
			})

		case xml.CharData:
			if len(stack) > 0 {
				n := stack[len(stack)-1]
				if !n.skipText {
					switch n.name {
					case "rss", "channel", "feed", "item", "entry":
					default:
						if n.text.Len()+len(t) <= 1<<20 {
							n.text.Write(t)
						}
					}
				}
			}

		case xml.EndElement:
			if len(stack) == 0 {
				return model.PodcastPreview{}, invalidFeedErr()
			}
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			finishXMLNode(n, stack, &feed, &current, &episodes, opts, &truncated)
			if opts.previewEpisodeLimit > 0 && truncated && current == nil && strings.TrimSpace(feed.Title) != "" {
				earlyStopped = true
			}
		}
		if earlyStopped {
			break
		}
	}

	if (!earlyStopped && len(stack) != 0) || root == "" || strings.TrimSpace(feed.Title) == "" || len(episodes) == 0 {
		return model.PodcastPreview{}, invalidFeedErr()
	}
	return model.PodcastPreview{
		Feed:              feed,
		Episodes:          episodes,
		EpisodesTruncated: truncated,
	}, nil
}

func finishXMLNode(
	n *xmlNode,
	stack []*xmlNode,
	feed *model.PodcastFeed,
	current **model.PodcastEpisode,
	episodes *[]model.PodcastEpisode,
	opts parseOptions,
	truncated *bool,
) {
	text := strings.TrimSpace(n.text.String())
	displayText := func() string {
		if n.isHTML {
			return htmlToPlain(text)
		}
		return collapseWhitespace(text)
	}
	resolvedURL := func() string {
		if u, err := ValidateURL(text, n.base); err == nil {
			return u.String()
		}
		return ""
	}

	parentName := ""
	if len(stack) > 0 {
		parentName = stack[len(stack)-1].name
	}
	parentScope := computeScope(stack)

	if ep := *current; ep != nil {
		if parentScope == scopeEpisode {
			switch n.name {
			case "title":
				ep.Title = displayText()
			case "guid", "id":
				if text != "" {
					ep.GUID = text
				}
			case "description", "summary", "content", "encoded":
				if !opts.skipEpisodeDetails && len(stack) > 0 && text != "" {
					// Prefer content:encoded / richer body over brief summary when present.
					if !stack[len(stack)-1].hasRawDesc || n.name == "encoded" || n.name == "content" {
						stack[len(stack)-1].rawDescription = text
						stack[len(stack)-1].rawDescHTML = n.isHTML
						stack[len(stack)-1].hasRawDesc = true
					}
				}
			case "pubDate", "published":
				if ts := parsePublished(text); ts != "" {
					ep.Published = ts
				}
			case "updated":
				if len(stack) > 0 {
					if ts := parsePublished(text); ts != "" {
						stack[len(stack)-1].updated = ts
					}
				}
			case "link":
				if text != "" {
					if u := resolvedURL(); u != "" {
						ep.Website = u
					}
				}
			case "duration":
				if ms, ok := parseDurationMs(text); ok {
					ep.DurationMs = ms
				}
			}
		}
		if parentScope == scopeFeed && (n.name == "item" || n.name == "entry") {
			*current = nil
			if ep.Published == "" {
				ep.Published = n.updated
			}
			if ep.URL != "" {
				if opts.previewEpisodeLimit > 0 && len(*episodes) >= opts.previewEpisodeLimit {
					*truncated = true
					return
				}
				if !opts.skipEpisodeDetails && n.hasRawDesc {
					if n.rawDescHTML {
						ep.Description = htmlToShowNotes(n.rawDescription)
					} else {
						ep.Description = cleanMultilineText(n.rawDescription)
					}
				}
				if ep.Title == "" {
					ep.Title = ep.URL
				}
				ep.SourceOrder = int64(len(*episodes))
				*episodes = append(*episodes, *ep)
			}
		}
	} else {
		nestedFeed := len(stack) >= 2 && computeScope(stack[:len(stack)-1]) == scopeFeed
		switch n.name {
		case "new-feed-url":
			if parentScope == scopeFeed {
				if u := resolvedURL(); u != "" {
					feed.NewFeedURL = u
				}
			}
		case "title":
			if parentScope == scopeFeed {
				feed.Title = displayText()
			}
		case "author", "managingEditor":
			if parentScope == scopeFeed && text != "" {
				feed.Author = displayText()
			}
		case "name":
			if parentName == "author" && nestedFeed && text != "" {
				feed.Author = displayText()
			}
		case "description", "subtitle":
			if parentScope == scopeFeed && text != "" {
				if n.isHTML {
					feed.Description = htmlToShowNotes(text)
				} else {
					feed.Description = cleanMultilineText(text)
				}
			}
		case "link":
			if parentScope == scopeFeed && text != "" {
				if u := resolvedURL(); u != "" {
					feed.Website = u
				}
			}
		case "url":
			if parentName == "image" && nestedFeed && feed.Image == "" {
				if u := resolvedURL(); u != "" {
					feed.Image = u
				}
			}
		case "logo", "icon":
			if parentScope == scopeFeed && feed.Image == "" {
				if u := resolvedURL(); u != "" {
					feed.Image = u
				}
			}
		}
	}

	if len(stack) > 0 {
		parent := stack[len(stack)-1]
		if !parent.skipText {
			switch parent.name {
			case "rss", "channel", "feed", "item", "entry":
			default:
				if parent.text.Len()+n.text.Len() <= 1<<20 {
					parent.text.WriteString(n.text.String())
				}
			}
		}
	}
}

// ---- text, HTML, duration, and date helpers ----

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(cleanPlainText(s)), " ")
}

func cleanPlainText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func cleanMultilineText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(cleanPlainText(line))
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return strings.Join(out, "\n\n")
}

func isPlainText(s string) bool {
	return !strings.ContainsAny(s, "<&\x00\r")
}

func htmlToPlain(s string) string {
	if isPlainText(s) {
		return collapseWhitespace(s)
	}
	doc, err := html.Parse(strings.NewReader("<div>" + s + "</div>"))
	if err != nil {
		return collapseWhitespace(s)
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && (n.Data == "script" || n.Data == "style") {
			return
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return collapseWhitespace(b.String())
}

func htmlToShowNotes(s string) string {
	if isPlainText(s) {
		return cleanMultilineText(s)
	}
	doc, err := html.Parse(strings.NewReader("<div>" + s + "</div>"))
	if err != nil {
		return cleanMultilineText(s)
	}
	var out strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			name := strings.ToLower(n.Data)
			if name == "script" || name == "style" {
				return
			}
			block := name == "p" || name == "div" || name == "li" || name == "ul" || name == "ol" ||
				name == "h1" || name == "h2" || name == "h3" || name == "h4" || name == "br"
			if block && out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
				out.WriteByte('\n')
			}
			if name == "li" {
				out.WriteString("• ")
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
			if name == "a" {
				for _, a := range n.Attr {
					if strings.EqualFold(a.Key, "href") && (strings.HasPrefix(a.Val, "https://") || strings.HasPrefix(a.Val, "http://")) {
						out.WriteString(" (")
						out.WriteString(a.Val)
						out.WriteString(") ")
						break
					}
				}
			}
			if block && out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
				out.WriteByte('\n')
			}
			return
		}
		if n.Type == html.TextNode {
			txt := strings.Join(strings.Fields(n.Data), " ")
			if txt != "" {
				out.WriteString(txt)
				out.WriteByte(' ')
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return cleanMultilineText(out.String())
}

func parseDurationMs(value string) (int64, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	parts := strings.Split(value, ":")
	if len(parts) > 3 {
		return 0, false
	}
	seconds := 0.0
	for _, p := range parts {
		n, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
			return 0, false
		}
		seconds = seconds*60 + n
	}
	ms := seconds * 1000
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 || ms > float64(math.MaxInt64/2) {
		return 0, false
	}
	return int64(ms), true
}

var (
	dateLayoutsISO = []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02 15:04:05",
		"2006-01-02",
		"2 Jan 2006 15:04:05 -0700",
		"2 Jan 2006 15:04:05 MST",
		time.RFC822Z,
		time.RFC822,
	}
	dateLayoutsRFC = []string{
		time.RFC1123Z,
		"Mon, 2 Jan 2006 15:04:05 -0700",
		time.RFC1123,
		"Mon, 2 Jan 2006 15:04:05 MST",
		"Mon, 02 Jan 2006 15:04:05 -07:00",
		time.RFC822Z,
		time.RFC822,
		"2 Jan 2006 15:04:05 -0700",
		"2 Jan 2006 15:04:05 MST",
		time.RFC3339,
		time.RFC3339Nano,
	}
)

func parsePublished(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	tryParse := func(candidate string) (time.Time, bool) {
		layouts := dateLayoutsRFC
		if len(candidate) > 0 && candidate[0] >= '0' && candidate[0] <= '9' {
			layouts = dateLayoutsISO
		}
		for _, layout := range layouts {
			if t, err := time.Parse(layout, candidate); err == nil {
				return t.UTC(), true
			}
		}
		return time.Time{}, false
	}
	if t, ok := tryParse(s); ok {
		return t.Format(time.RFC3339)
	}
	// Normalize common non-standard zones like UTC, CEST, or +08:00 in RFC2822.
	if idx := strings.IndexByte(s, ','); idx >= 0 {
		s = strings.TrimSpace(s[idx+1:])
	}
	fields := strings.Fields(s)
	if len(fields) > 0 {
		last := fields[len(fields)-1]
		switch {
		case last == "UTC" || last == "GMT":
			fields[len(fields)-1] = "+0000"
		case last == "CEST":
			fields[len(fields)-1] = "+0200"
		case (strings.HasPrefix(last, "+") || strings.HasPrefix(last, "-")) && len(last) == 6 && last[3] == ':':
			fields[len(fields)-1] = strings.ReplaceAll(last, ":", "")
		}
	}
	if t, ok := tryParse(strings.Join(fields, " ")); ok {
		return t.Format(time.RFC3339)
	}
	return ""
}

func isASCIIAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isASCIIAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func decodeJSON(data []byte, out any) error {
	if err := json.Unmarshal(data, out); err != nil {
		return ErrInvalidFeed
	}
	return nil
}
