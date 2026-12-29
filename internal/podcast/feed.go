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
	maxFeedBytes              = 10 << 20
	maxRSSFeedBytes           = 50 << 20
	maxDiscoverHTMLBytes      = 4 << 20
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

type parsedFeedError struct{ err error }

func (e parsedFeedError) Error() string { return e.err.Error() }
func (e parsedFeedError) Unwrap() error { return e.err }

// IsInvalidFeedDocument reports whether err came from a recognized RSS/Atom root.
func IsInvalidFeedDocument(err error) bool {
	var pe parsedFeedError
	return errors.As(err, &pe)
}

// Client wraps outbound HTTP transport and directory caches for podcast calls.
type Client struct {
	transport                    http.RoundTripper
	http, noRedir, directoryHTTP *http.Client
	dirCache                     *directoryCache
	appleBase                    string
}

func noRedirectPolicy(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func safeRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return ErrLimit
	}
	_, err := ValidateURL(req.URL.String(), nil)
	return err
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
		transport:     transport,
		http:          &http.Client{Transport: transport, Timeout: requestTimeout, CheckRedirect: safeRedirectPolicy},
		directoryHTTP: &http.Client{Transport: transport, Timeout: requestTimeout, CheckRedirect: noRedirectPolicy},
		noRedir:       &http.Client{Transport: feedTransport, Timeout: feedRequestTimeout, CheckRedirect: noRedirectPolicy},
		dirCache:      newDirectoryCache(),
		appleBase:     "https://itunes.apple.com",
	}
}

func newPodcastRequest(ctx context.Context, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	return req, nil
}

// ValidateURL parses and resolves raw against optional base, enforcing http(s),
// non-empty host, no credentials, and stripped fragment.
func ValidateURL(raw string, base *url.URL) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ErrInvalidURL
	}
	var (
		u   *url.URL
		err error
	)
	if base != nil && !((strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://")) && !strings.Contains(raw, "/.")) {
		u, err = base.Parse(raw)
	} else {
		u, err = url.Parse(raw)
	}
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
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
	if int64(len(p)) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, err := b.r.Read(p)
	if int64(n) > b.remaining {
		b.remaining, b.exceeded = 0, true
		return 0, ErrLimit
	}
	b.remaining -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		b.readErr = err
	}
	return n, err
}

type captureReader struct {
	r                   io.Reader
	buf                 bytes.Buffer
	limit               int64
	truncated, disabled bool
	eof                 bool
	readErr             error
}

func (c *captureReader) disable() { c.disabled = true; c.buf = bytes.Buffer{} }

func (c *captureReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 && !c.disabled && !c.truncated {
		if remain := c.limit - int64(c.buf.Len()); remain <= 0 {
			c.truncated = true
		} else if int64(n) > remain {
			c.buf.Write(p[:remain])
			c.truncated = true
		} else {
			c.buf.Write(p[:n])
		}
	}
	if errors.Is(err, io.EOF) {
		c.eof = true
	} else if err != nil && c.readErr == nil {
		c.readErr = err
	}
	return n, err
}

func drainAndDiscoverHTML(capR *captureReader, body io.Reader, base *url.URL) ([]string, error) {
	if capR.readErr != nil {
		return nil, capR.readErr
	}
	if !capR.truncated && !capR.eof {
		if remain := capR.limit - int64(capR.buf.Len()); remain > 0 {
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

func (c *Client) Fetch(ctx context.Context, rawURL string, old *model.PodcastFeed) (*model.PodcastPreview, bool, error) {
	if old != nil && old.InitialSyncPending {
		old = nil
	}
	return c.fetch(ctx, rawURL, old, parseOptions{maxBytes: maxRSSFeedBytes})
}

func (c *Client) FetchWithDiscovery(ctx context.Context, rawURL string) (*model.PodcastPreview, bool, error) {
	return c.fetch(ctx, rawURL, nil, parseOptions{maxBytes: maxRSSFeedBytes, allowHTMLDiscovery: true})
}

func (c *Client) FetchPreview(ctx context.Context, rawURL string, maxPreviewEpisodes int) (*model.PodcastPreview, bool, error) {
	return c.fetchPreviewOpt(ctx, rawURL, maxPreviewEpisodes, true, false)
}

func (c *Client) FetchPreviewWithDiscovery(ctx context.Context, rawURL string, maxPreviewEpisodes int) (*model.PodcastPreview, bool, error) {
	return c.fetchPreviewOpt(ctx, rawURL, maxPreviewEpisodes, true, true)
}

func (c *Client) FetchBrowse(ctx context.Context, rawURL string, maxEpisodes int) (*model.PodcastPreview, bool, error) {
	return c.fetchPreviewOpt(ctx, rawURL, maxEpisodes, false, false)
}

func (c *Client) FetchBrowseWithDiscovery(ctx context.Context, rawURL string, maxEpisodes int) (*model.PodcastPreview, bool, error) {
	return c.fetchPreviewOpt(ctx, rawURL, maxEpisodes, false, true)
}

func (c *Client) fetchPreviewOpt(ctx context.Context, rawURL string, limit int, skipDetails, discover bool) (*model.PodcastPreview, bool, error) {
	if skipDetails && limit <= 0 {
		limit = DefaultPreviewEpisodes
	} else if !skipDetails && limit < 0 {
		limit = DefaultBrowseEpisodes
	}
	return c.fetch(ctx, rawURL, nil, parseOptions{
		maxBytes: maxRSSFeedBytes, previewEpisodeLimit: limit, skipEpisodeDetails: skipDetails, allowHTMLDiscovery: discover,
	})
}

func (c *Client) fetch(ctx context.Context, rawURL string, old *model.PodcastFeed, opts parseOptions) (*model.PodcastPreview, bool, error) {
	current, err := ValidateURL(rawURL, nil)
	if err != nil {
		return nil, false, err
	}
	canonical := current
	visited := make(map[string]struct{}, 4)

	for step := 0; step <= maxRedirects; step++ {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		curStr := current.String()
		if hasKey(visited, curStr) {
			return nil, false, ErrInvalidURL
		}
		visited[curStr] = struct{}{}

		req, err := newPodcastRequest(ctx, curStr)
		if err != nil {
			return nil, false, err
		}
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
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			loc := resp.Header.Get("Location")
			resp.Body.Close()
			next, err := ValidateURL(loc, current)
			if err != nil {
				return nil, false, err
			}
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

		etag, modified := strings.TrimSpace(resp.Header.Get("ETag")), strings.TrimSpace(resp.Header.Get("Last-Modified"))
		var bodyReader io.Reader = resp.Body
		var capR *captureReader
		stepOpts := opts
		if opts.allowHTMLDiscovery {
			capR = &captureReader{r: resp.Body, limit: maxDiscoverHTMLBytes}
			bodyReader, stepOpts.onFeedRoot = capR, capR.disable
		}
		preview, err := parseFeedReader(bodyReader, current, stepOpts)
		if err != nil {
			if capR != nil && errors.Is(err, ErrInvalidFeed) && !IsInvalidFeedDocument(err) {
				urls, derr := drainAndDiscoverHTML(capR, resp.Body, current)
				resp.Body.Close()
				if derr != nil {
					return nil, false, derr
				}
				if len(urls) > 0 && !(len(urls) == 1 && (urls[0] == curStr || urls[0] == rawURL)) {
					return &model.PodcastPreview{SubscriptionURL: rawURL, CandidateURLs: urls}, false, nil
				}
				return nil, false, err
			}
			resp.Body.Close()
			return nil, false, err
		}
		resp.Body.Close()
		if preview.Feed.NewFeedURL != "" {
			if next, err := ValidateURL(preview.Feed.NewFeedURL, current); err == nil && next.String() != curStr {
				canonical, current = next, next
				continue
			}
		}
		preview.Feed.URL = canonical.String()
		if canonical.String() == curStr {
			preview.Feed.ETag, preview.Feed.Modified = etag, modified
		}
		preview.Feed.RefreshedAt = time.Now().UTC().Format(time.RFC3339Nano)
		preview.SubscriptionURL = rawURL
		return &preview, false, nil
	}
	return nil, false, ErrLimit
}

// Discover finds public RSS/Atom feed URLs from a feed, Apple Podcasts URL, or webpage.
func (c *Client) Discover(ctx context.Context, rawURL string) ([]string, error) {
	u, err := ValidateURL(rawURL, nil)
	if err != nil {
		return nil, err
	}
	if IsApplePodcastURL(u.String()) {
		return c.discoverApple(ctx, u)
	}
	req, err := newPodcastRequest(ctx, u.String())
	if err != nil {
		return nil, err
	}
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
	_, err = parseFeedReader(capR, finalURL, parseOptions{
		maxBytes: maxRSSFeedBytes, previewEpisodeLimit: 1, skipEpisodeDetails: true, onFeedRoot: capR.disable,
	})
	if err == nil {
		return []string{u.String()}, nil
	}
	if IsInvalidFeedDocument(err) {
		return nil, nil
	}
	if !errors.Is(err, ErrInvalidFeed) {
		return nil, err
	}
	return drainAndDiscoverHTML(capR, resp.Body, finalURL)
}

func parseApplePodcastURL(u *url.URL) (id, country string) {
	if u == nil {
		return "", ""
	}
	id = model.ApplePodcastID(u.String())
	if seg, _, _ := strings.Cut(strings.Trim(u.Path, "/"), "/"); len(seg) == 2 && isASCIIAlpha(seg) {
		country = strings.ToLower(seg)
	}
	return id, country
}

func canonicalApplePodcastURL(id, country string) string {
	if country != "" {
		return "https://podcasts.apple.com/" + strings.ToLower(country) + "/podcast/id" + id
	}
	return "https://podcasts.apple.com/podcast/id" + id
}

func ApplePodcastIDKey(raw string) string {
	if id := model.ApplePodcastID(raw); id != "" {
		return "apple-id:" + id
	}
	return ""
}

func CanonicalApplePodcastURL(raw string) string {
	u, err := ValidateURL(raw, nil)
	if err != nil || !IsApplePodcastURL(u.String()) {
		return ""
	}
	if id, cc := parseApplePodcastURL(u); id != "" {
		return canonicalApplePodcastURL(id, cc)
	}
	return ""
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
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if valid, err := ValidateURL(row.FeedURL, nil); err == nil {
			if s := valid.String(); !hasKey(seen, s) {
				seen[s] = struct{}{}
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func discoverHTMLFeeds(data []byte, base *url.URL) []string {
	z := html.NewTokenizer(bytes.NewReader(data))
	resolvedBase := base
	var found []string
	seen := make(map[string]struct{})
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken && tt != html.EndTagToken {
			continue
		}
		name, hasAttr := z.TagName()
		if tt == html.EndTagToken {
			if bytes.EqualFold(name, []byte("head")) {
				break
			}
			continue
		}
		if bytes.EqualFold(name, []byte("body")) {
			break
		}
		if !hasAttr {
			continue
		}
		var rel, typ, href string
		for hasAttr {
			var k, v []byte
			k, v, hasAttr = z.TagAttr()
			switch {
			case bytes.EqualFold(k, []byte("href")):
				href = string(v)
			case bytes.EqualFold(k, []byte("rel")):
				rel = string(v)
			case bytes.EqualFold(k, []byte("type")):
				t, _, _ := strings.Cut(string(v), ";")
				typ = strings.ToLower(strings.TrimSpace(t))
			}
		}
		if bytes.EqualFold(name, []byte("base")) {
			if b, err := ValidateURL(href, base); err == nil {
				resolvedBase = b
			}
			continue
		}
		if !bytes.EqualFold(name, []byte("link")) || (typ != "application/rss+xml" && typ != "application/atom+xml") {
			continue
		}
		for _, tok := range strings.Fields(rel) {
			if strings.EqualFold(tok, "alternate") || strings.EqualFold(tok, "feed") {
				if u, err := ValidateURL(href, resolvedBase); err == nil {
					if s := u.String(); !hasKey(seen, s) {
						seen[s] = struct{}{}
						found = append(found, s)
					}
				}
				break
			}
		}
	}
	return found
}

// ---- RSS 2.0 & Atom XML Parser ----

type xmlNode struct {
	name, space, updated, rawDescription string
	text                                 bytes.Buffer
	base                                 *url.URL
	isHTML, skipText, rawDescHTML        bool
	hasRawDesc                           bool
}

type feedScope int

const (
	scopeOther feedScope = iota
	scopeFeed
	scopeEpisode
)

func computeScope(stack []xmlNode) feedScope {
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

func xmlAttrVal(attrs []xml.Attr, key string) string {
	for _, a := range attrs {
		if a.Name.Local == key {
			return a.Value
		}
	}
	return ""
}

func xmlAttrURL(attrs []xml.Attr, key string, base *url.URL) string {
	if v := xmlAttrVal(attrs, key); v != "" {
		if u, err := ValidateURL(v, base); err == nil {
			return u.String()
		}
	}
	return ""
}

func isContainerTag(name string) bool {
	return name == "rss" || name == "channel" || name == "feed" || name == "item" || name == "entry"
}

// ParseFeed parses RSS 2.0 or Atom XML bytes into a PodcastPreview.
func ParseFeed(data []byte, base *url.URL) (model.PodcastPreview, error) {
	return parseFeedReader(bytes.NewReader(data), base, parseOptions{maxBytes: maxRSSFeedBytes})
}

func parseFeedReader(r io.Reader, base *url.URL, opts parseOptions) (model.PodcastPreview, error) {
	limit := opts.maxBytes
	if limit <= 0 {
		limit = maxRSSFeedBytes
	}
	bounded := &boundedReader{r: r, remaining: limit}
	br := bufio.NewReaderSize(bounded, 32*1024)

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
	dec.Strict, dec.Entity = true, xml.HTMLEntity

	pool := make([]xmlNode, 0, 16)
	depth, itemCount := 0, 0
	feed := model.PodcastFeed{URL: base.String()}
	var episodes []model.PodcastEpisode
	var current *model.PodcastEpisode
	root := ""
	truncated, earlyStopped := false, false
	invalidErr := func() error {
		if root != "" {
			return parsedFeedError{err: ErrInvalidFeed}
		}
		return ErrInvalidFeed
	}

	for !earlyStopped {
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
			return model.PodcastPreview{}, invalidErr()
		}
		switch t := tok.(type) {
		case xml.Directive:
			if bytes.Contains(bytes.ToUpper(t), []byte("DOCTYPE")) || bytes.Contains(bytes.ToUpper(t), []byte("ENTITY")) {
				return model.PodcastPreview{}, invalidErr()
			}
		case xml.StartElement:
			name, space := t.Name.Local, t.Name.Space
			if depth == 0 {
				if root != "" || (name != "rss" && name != "feed") {
					return model.PodcastPreview{}, invalidErr()
				}
				root = name
				if opts.onFeedRoot != nil {
					opts.onFeedRoot()
				}
			}
			if depth >= maxXMLDepth {
				return model.PodcastPreview{}, ErrLimit
			}
			parentBase, parentSkipText := base, false
			if depth > 0 {
				parentBase, parentSkipText = pool[depth-1].base, pool[depth-1].skipText
			}
			nodeBase := parentBase
			for _, a := range t.Attr {
				if a.Name.Local == "base" && (a.Name.Space == "xml" || a.Name.Space == "http://www.w3.org/XML/1998/namespace") {
					if nodeBase, err = ValidateURL(a.Value, parentBase); err != nil {
						return model.PodcastPreview{}, err
					}
					break
				}
			}

			parentScope := computeScope(pool[:depth])
			if parentScope == scopeFeed && ((root == "feed" && name == "entry") || (root == "rss" && name == "item")) {
				if itemCount++; itemCount > maxEpisodes || current != nil {
					return model.PodcastPreview{}, ErrLimit
				}
				current = &model.PodcastEpisode{}
			}
			if current != nil && !opts.skipEpisodeDetails {
				switch {
				case name == "chapters" && parentScope == scopeEpisode && space == podcastNS:
					if u := xmlAttrURL(t.Attr, "url", nodeBase); u != "" {
						current.ChaptersURL = u
					}
				case name == "chapter" && space == podloveChapterNS:
					if posMs, ok := parseDurationMs(xmlAttrVal(t.Attr, "start")); ok {
						current.Chapters = append(current.Chapters, model.PodcastChapter{Title: cleanPlainText(xmlAttrVal(t.Attr, "title")), PositionMs: posMs})
					}
				case name == "transcript" && parentScope == scopeEpisode && space == podcastNS:
					if u := xmlAttrURL(t.Attr, "url", nodeBase); u != "" {
						current.Transcripts = append(current.Transcripts, model.PodcastTranscriptRef{
							URL: u, Mime: strings.TrimSpace(xmlAttrVal(t.Attr, "type")), Language: strings.TrimSpace(xmlAttrVal(t.Attr, "language")),
						})
					}
				}
			}
			if parentScope == scopeEpisode && (name == "enclosure" || (name == "link" && xmlAttrVal(t.Attr, "rel") == "enclosure")) {
				if current != nil && current.URL == "" {
					mt, _, _ := strings.Cut(xmlAttrVal(t.Attr, "type"), ";")
					mimeType := strings.ToLower(strings.TrimSpace(mt))
					if mimeType == "" || strings.HasPrefix(mimeType, "audio/") || mimeType == "application/octet-stream" || mimeType == "application/ogg" {
						uKey := "url"
						if name == "link" {
							uKey = "href"
						}
						if u := xmlAttrURL(t.Attr, uKey, nodeBase); u != "" {
							current.URL, current.Mime = u, mimeType
							if n, err := strconv.ParseInt(strings.TrimSpace(xmlAttrVal(t.Attr, "length")), 10, 64); err == nil && n > 0 {
								current.Bytes = n
							}
						}
					}
				}
			} else if parentScope == scopeFeed && name == "image" {
				if u := xmlAttrURL(t.Attr, "href", nodeBase); u != "" {
					feed.Image = u
				}
			} else if (parentScope == scopeFeed || parentScope == scopeEpisode) && name == "link" {
				rel := xmlAttrVal(t.Attr, "rel")
				if rel == "alternate" || (rel == "" && (root == "feed" || (current == nil && feed.Website == "") || (current != nil && current.Website == ""))) {
					if u := xmlAttrURL(t.Attr, "href", nodeBase); u != "" {
						if current != nil {
							current.Website = u
						} else {
							feed.Website = u
						}
					}
				}
			}

			typ := strings.ToLower(strings.TrimSpace(xmlAttrVal(t.Attr, "type")))
			isHTML := root != "feed" || typ == "html" || typ == "text/html"
			skipText := parentSkipText || (opts.skipEpisodeDetails && current != nil && parentScope == scopeEpisode &&
				(name == "description" || name == "summary" || name == "content" || name == "encoded"))
			if depth == len(pool) {
				pool = append(pool, xmlNode{})
			}
			n := &pool[depth]
			n.name, n.space, n.base, n.isHTML, n.skipText = name, space, nodeBase, isHTML, skipText
			n.updated, n.rawDescription, n.rawDescHTML, n.hasRawDesc = "", "", false, false
			n.text.Reset()
			depth++

		case xml.CharData:
			if depth > 0 {
				if n := &pool[depth-1]; !n.skipText && !isContainerTag(n.name) && n.text.Len()+len(t) <= 1<<20 {
					n.text.Write(t)
				}
			}

		case xml.EndElement:
			if depth == 0 {
				return model.PodcastPreview{}, invalidErr()
			}
			depth--
			finishXMLNode(&pool[depth], pool[:depth], &feed, &current, &episodes, opts, &truncated)
			if opts.previewEpisodeLimit > 0 && truncated && current == nil && strings.TrimSpace(feed.Title) != "" {
				earlyStopped = true
			}
		}
	}

	if (!earlyStopped && depth != 0) || root == "" || strings.TrimSpace(feed.Title) == "" || len(episodes) == 0 {
		return model.PodcastPreview{}, invalidErr()
	}
	return model.PodcastPreview{Feed: feed, Episodes: episodes, EpisodesTruncated: truncated}, nil
}

func xmlNodeDisplay(n *xmlNode, text string) string {
	if n.isHTML {
		return htmlToPlain(text)
	}
	return collapseWhitespace(text)
}

func xmlNodeURL(n *xmlNode, text string) string {
	if u, err := ValidateURL(text, n.base); err == nil {
		return u.String()
	}
	return ""
}

func finishXMLNode(n *xmlNode, stack []xmlNode, feed *model.PodcastFeed, current **model.PodcastEpisode, episodes *[]model.PodcastEpisode, opts parseOptions, truncated *bool) {
	rawBytes := n.text.Bytes()
	trimmedBytes := bytes.TrimSpace(rawBytes)
	text := ""
	if len(trimmedBytes) > 0 {
		text = string(trimmedBytes)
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
				ep.Title = xmlNodeDisplay(n, text)
			case "guid", "id":
				if text != "" {
					ep.GUID = text
				}
			case "description", "summary", "content", "encoded":
				if !opts.skipEpisodeDetails && len(stack) > 0 && text != "" {
					if p := &stack[len(stack)-1]; !p.hasRawDesc || n.name == "encoded" || n.name == "content" {
						p.rawDescription, p.rawDescHTML, p.hasRawDesc = text, n.isHTML, true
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
				if u := xmlNodeURL(n, text); u != "" {
					ep.Website = u
				}
			case "duration":
				if ms, ok := parseDurationMs(text); ok {
					ep.DurationMs = ms
				}
			}
		}
		if parentScope == scopeFeed && (n.name == "item" || n.name == "entry") {
			*current = nil
			ep.Published = firstNonEmpty(ep.Published, n.updated)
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
				ep.Title = firstNonEmpty(ep.Title, ep.URL)
				ep.SourceOrder = int64(len(*episodes))
				*episodes = append(*episodes, *ep)
			}
		}
	} else {
		nestedFeed := len(stack) >= 2 && computeScope(stack[:len(stack)-1]) == scopeFeed
		switch {
		case n.name == "new-feed-url" && parentScope == scopeFeed:
			if u := xmlNodeURL(n, text); u != "" {
				feed.NewFeedURL = u
			}
		case n.name == "title" && parentScope == scopeFeed:
			feed.Title = xmlNodeDisplay(n, text)
		case ((n.name == "author" || n.name == "managingEditor") && parentScope == scopeFeed || (n.name == "name" && parentName == "author" && nestedFeed)) && text != "":
			feed.Author = xmlNodeDisplay(n, text)
		case (n.name == "description" || n.name == "subtitle") && parentScope == scopeFeed && text != "":
			if n.isHTML {
				feed.Description = htmlToShowNotes(text)
			} else {
				feed.Description = cleanMultilineText(text)
			}
		case n.name == "link" && parentScope == scopeFeed && text != "":
			if u := xmlNodeURL(n, text); u != "" {
				feed.Website = u
			}
		case ((n.name == "url" && parentName == "image" && nestedFeed) || ((n.name == "logo" || n.name == "icon") && parentScope == scopeFeed)) && feed.Image == "":
			if u := xmlNodeURL(n, text); u != "" {
				feed.Image = u
			}
		}
	}
	if len(stack) > 0 && len(rawBytes) > 0 {
		if parent := &stack[len(stack)-1]; !parent.skipText && !isContainerTag(parent.name) && parent.text.Len()+len(rawBytes) <= 1<<20 {
			parent.text.Write(rawBytes)
		}
	}
}

// ---- text, HTML, duration, and date helpers ----

func isCleanCollapsedText(s string) bool {
	if s == "" || s[0] == ' ' || s[len(s)-1] == ' ' {
		return false
	}
	prevSpace := false
	for i := 0; i < len(s); {
		if b := s[i]; b < 0x80 {
			if b < 0x20 || b == 0x7f || (b == ' ' && prevSpace) {
				return false
			}
			prevSpace = b == ' '
			i++
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && w == 1) || unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
		prevSpace = false
		i += w
	}
	return true
}

func collapseWhitespace(s string) string {
	if isCleanCollapsedText(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	inSpace := true
	for _, r := range s {
		if r == utf8.RuneError || unicode.IsControl(r) {
			if (r == '\r' || r == '\n' || r == '\t') && !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		b.WriteRune(r)
		inSpace = false
	}
	return strings.TrimSuffix(b.String(), " ")
}

func cleanPlainText(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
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
	}
	return s
}

func cleanMultilineText(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for len(s) > 0 {
		line, rest := nextSubtitleLine(s)
		s = rest
		if trimmed := strings.TrimSpace(cleanPlainText(line)); trimmed != "" {
			if out.Len() > 0 {
				out.WriteString("\n\n")
			}
			out.WriteString(trimmed)
		}
	}
	return out.String()
}

func isPlainText(s string) bool { return !strings.ContainsAny(s, "<&\x00\r") }

func isHTMLBlockTag(b []byte) bool {
	switch len(b) {
	case 1:
		return b[0]|0x20 == 'p'
	case 2:
		c0, c1 := b[0]|0x20, b[1]|0x20
		return (c0 == 'l' && c1 == 'i') || (c0 == 'u' && c1 == 'l') || (c0 == 'o' && c1 == 'l') ||
			(c0 == 'b' && c1 == 'r') || (c0 == 'h' && c1 >= '1' && c1 <= '4')
	case 3:
		return b[0]|0x20 == 'd' && b[1]|0x20 == 'i' && b[2]|0x20 == 'v'
	}
	return false
}

func writeCollapsedBytes(out *strings.Builder, raw []byte) bool {
	wrote, inSpace := false, true
	for i := 0; i < len(raw); {
		if b := raw[i]; b < 0x80 {
			if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v' {
				if !inSpace {
					out.WriteByte(' ')
					inSpace = true
				}
			} else {
				out.WriteByte(b)
				inSpace, wrote = false, true
			}
			i++
			continue
		}
		r, w := utf8.DecodeRune(raw[i:])
		if unicode.IsSpace(r) {
			if !inSpace {
				out.WriteByte(' ')
				inSpace = true
			}
		} else {
			out.Write(raw[i : i+w])
			inSpace, wrote = false, true
		}
		i += w
	}
	return wrote
}

func stripHTML(s string, showNotes bool) string {
	finish := collapseWhitespace
	if showNotes {
		finish = cleanMultilineText
	}
	if isPlainText(s) {
		return finish(s)
	}
	if strings.IndexByte(s, '<') < 0 {
		return finish(html.UnescapeString(s))
	}

	z := html.NewTokenizer(strings.NewReader(s))
	var out strings.Builder
	out.Grow(len(s))
	lastByte := byte(0)
	emitNL := func() {
		if out.Len() > 0 && lastByte != '\n' {
			out.WriteByte('\n')
			lastByte = '\n'
		}
	}
	skipDepth := 0
	var hrefStack []string
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			if bytes.EqualFold(name, []byte("script")) || bytes.EqualFold(name, []byte("style")) {
				if tt == html.StartTagToken {
					skipDepth++
				}
				continue
			}
			if skipDepth > 0 || !showNotes {
				continue
			}
			if isHTMLBlockTag(name) {
				emitNL()
			}
			if len(name) == 2 && name[0]|0x20 == 'l' && name[1]|0x20 == 'i' {
				out.WriteString("• ")
				lastByte = ' '
			} else if len(name) == 1 && name[0]|0x20 == 'a' && tt == html.StartTagToken {
				href := ""
				for hasAttr {
					var k, v []byte
					k, v, hasAttr = z.TagAttr()
					if bytes.EqualFold(k, []byte("href")) {
						if bytes.HasPrefix(v, []byte("https://")) || bytes.HasPrefix(v, []byte("http://")) {
							href = string(v)
						}
						break
					}
				}
				hrefStack = append(hrefStack, href)
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			if bytes.EqualFold(name, []byte("script")) || bytes.EqualFold(name, []byte("style")) {
				if skipDepth > 0 {
					skipDepth--
				}
				continue
			}
			if skipDepth > 0 || !showNotes {
				continue
			}
			if len(name) == 1 && name[0]|0x20 == 'a' && len(hrefStack) > 0 {
				href := hrefStack[len(hrefStack)-1]
				hrefStack = hrefStack[:len(hrefStack)-1]
				if href != "" {
					out.WriteString(" (" + href + ") ")
					lastByte = ' '
				}
			}
			if isHTMLBlockTag(name) {
				emitNL()
			}
		case html.TextToken:
			if skipDepth > 0 {
				continue
			}
			if raw := z.Text(); !showNotes {
				if len(raw) > 0 {
					out.Write(raw)
					out.WriteByte(' ')
					lastByte = ' '
				}
			} else if writeCollapsedBytes(&out, raw) {
				out.WriteByte(' ')
				lastByte = ' '
			}
		}
	}
	return finish(out.String())
}

func htmlToPlain(s string) string     { return stripHTML(s, false) }
func htmlToShowNotes(s string) string { return stripHTML(s, true) }

func parseDurationMs(value string) (int64, bool) {
	if value = strings.TrimSpace(value); value == "" {
		return 0, false
	}
	seconds := 0.0
	for parts := 1; ; parts++ {
		if parts > 3 {
			return 0, false
		}
		seg, rest, found := strings.Cut(value, ":")
		n, err := strconv.ParseFloat(strings.TrimSpace(seg), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
			return 0, false
		}
		seconds = seconds*60 + n
		if !found {
			break
		}
		value = rest
	}
	if ms := seconds * 1000; !math.IsNaN(ms) && !math.IsInf(ms, 0) && ms >= 0 && ms <= float64(math.MaxInt64/2) {
		return int64(ms), true
	}
	return 0, false
}

var (
	dateLayoutsISO = []string{time.RFC3339, time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02", "2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 MST", time.RFC822Z, time.RFC822}
	dateLayoutsRFC = []string{time.RFC1123Z, "Mon, 2 Jan 2006 15:04:05 -0700", time.RFC1123, "Mon, 2 Jan 2006 15:04:05 MST", "Mon, 02 Jan 2006 15:04:05 -07:00", time.RFC822Z, time.RFC822, "2 Jan 2006 15:04:05 -0700", "2 Jan 2006 15:04:05 MST", time.RFC3339, time.RFC3339Nano}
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
	if idx := strings.IndexByte(s, ','); idx >= 0 {
		s = strings.TrimSpace(s[idx+1:])
	}
	if fields := strings.Fields(s); len(fields) > 0 {
		last := fields[len(fields)-1]
		switch {
		case last == "UTC" || last == "GMT":
			fields[len(fields)-1] = "+0000"
		case last == "CEST":
			fields[len(fields)-1] = "+0200"
		case (strings.HasPrefix(last, "+") || strings.HasPrefix(last, "-")) && len(last) == 6 && last[3] == ':':
			fields[len(fields)-1] = strings.ReplaceAll(last, ":", "")
		}
		if t, ok := tryParse(strings.Join(fields, " ")); ok {
			return t.Format(time.RFC3339)
		}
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
		if c := s[i] | 0x20; c < 'a' || c > 'z' {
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
