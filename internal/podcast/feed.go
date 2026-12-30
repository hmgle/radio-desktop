// Package podcast implements RSS 2.0/Atom feeds, Apple Podcasts directory,
// OPML import/export, chapters, VTT/SRT transcripts, offline downloads, and auto-refresh.
package podcast

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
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

func (e parsedFeedError) Error() string    { return e.err.Error() }
func (e parsedFeedError) Unwrap() error    { return e.err }
func IsInvalidFeedDocument(err error) bool { var pe parsedFeedError; return errors.As(err, &pe) }
func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func noRedirectPolicy(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
func decodeJSON(data []byte, out any) error {
	return pick[error](json.Unmarshal(data, out) != nil, ErrInvalidFeed, nil)
}
func isASCIIAllDigits(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' })
}
func isASCIIAlpha(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { c := r | 0x20; return c < 'a' || c > 'z' })
}
func markSeen[K comparable](m map[K]struct{}, k K) bool {
	if _, ok := m[k]; ok {
		return false
	}
	m[k] = struct{}{}
	return true
}

type Client struct {
	transport                    http.RoundTripper
	http, noRedir, directoryHTTP *http.Client
	dirCache                     *directoryCache
	appleBase                    string
}

func safeRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return ErrLimit
	}
	_, err := ValidateURL(req.URL.String(), nil)
	return err
}

func NewClient(transport http.RoundTripper) *Client {
	if transport == nil {
		transport = netproxy.Transport()
	}
	feedTr := transport
	if ht, ok := transport.(*http.Transport); ok && ht.ResponseHeaderTimeout == 0 {
		cloned := ht.Clone()
		cloned.ResponseHeaderTimeout = feedResponseHeaderTimeout
		feedTr = cloned
	}
	return &Client{
		transport: transport, dirCache: newDirectoryCache(), appleBase: "https://itunes.apple.com",
		http:          &http.Client{Transport: transport, Timeout: requestTimeout, CheckRedirect: safeRedirectPolicy},
		directoryHTTP: &http.Client{Transport: transport, Timeout: requestTimeout, CheckRedirect: noRedirectPolicy},
		noRedir:       &http.Client{Transport: feedTr, Timeout: feedRequestTimeout, CheckRedirect: noRedirectPolicy},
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

func (c *Client) getBounded(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	u, err := ValidateURL(rawURL, nil)
	if err != nil {
		return nil, err
	}
	req, err := newPodcastRequest(ctx, u.String())
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	return readBoundedBody(resp, limit)
}

func ValidateURL(raw string, base *url.URL) (*url.URL, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return nil, ErrInvalidURL
	}
	var u *url.URL
	var err error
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

func IsApplePodcastURL(raw string) bool {
	u, err := ValidateURL(raw, nil)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "podcasts.apple.com" || h == "itunes.apple.com"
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
	return data, pick[error](int64(len(data)) > limit, ErrLimit, nil)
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
	r                        io.Reader
	buf                      bytes.Buffer
	limit                    int64
	truncated, disabled, eof bool
	readErr                  error
}

func (c *captureReader) disable() { c.disabled = true; c.buf = bytes.Buffer{} }

func (c *captureReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 && !c.disabled && !c.truncated {
		if remain := c.limit - int64(c.buf.Len()); remain <= 0 {
			c.truncated = true
		} else {
			c.buf.Write(p[:min(int64(n), remain)])
			c.truncated = int64(n) > remain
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
	if remain := capR.limit - int64(capR.buf.Len()); !capR.truncated && !capR.eof && remain > 0 {
		if _, err := io.CopyN(&capR.buf, body, remain); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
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
	return c.fetch(ctx, rawURL, pick(old != nil && old.InitialSyncPending, nil, old), parseOptions{maxBytes: maxRSSFeedBytes})
}
func (c *Client) FetchWithDiscovery(ctx context.Context, rawURL string) (*model.PodcastPreview, bool, error) {
	return c.fetch(ctx, rawURL, nil, parseOptions{maxBytes: maxRSSFeedBytes, allowHTMLDiscovery: true})
}
func (c *Client) FetchPreview(ctx context.Context, rawURL string, n int) (*model.PodcastPreview, bool, error) {
	return c.fetch(ctx, rawURL, nil, parseOptions{maxBytes: maxRSSFeedBytes, previewEpisodeLimit: pick(n <= 0, DefaultPreviewEpisodes, n), skipEpisodeDetails: true})
}
func (c *Client) FetchPreviewWithDiscovery(ctx context.Context, rawURL string, n int) (*model.PodcastPreview, bool, error) {
	return c.fetch(ctx, rawURL, nil, parseOptions{maxBytes: maxRSSFeedBytes, previewEpisodeLimit: pick(n <= 0, DefaultPreviewEpisodes, n), skipEpisodeDetails: true, allowHTMLDiscovery: true})
}
func (c *Client) FetchBrowse(ctx context.Context, rawURL string, n int) (*model.PodcastPreview, bool, error) {
	return c.fetch(ctx, rawURL, nil, parseOptions{maxBytes: maxRSSFeedBytes, previewEpisodeLimit: pick(n < 0, DefaultBrowseEpisodes, n)})
}
func (c *Client) FetchBrowseWithDiscovery(ctx context.Context, rawURL string, n int) (*model.PodcastPreview, bool, error) {
	return c.fetch(ctx, rawURL, nil, parseOptions{maxBytes: maxRSSFeedBytes, previewEpisodeLimit: pick(n < 0, DefaultBrowseEpisodes, n), allowHTMLDiscovery: true})
}

func (c *Client) fetch(ctx context.Context, rawURL string, old *model.PodcastFeed, opts parseOptions) (*model.PodcastPreview, bool, error) {
	current, err := ValidateURL(rawURL, nil)
	if err != nil {
		return nil, false, err
	}
	canonical, visited := current, make(map[string]struct{}, 4)
	for range maxRedirects + 1 {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		curStr := current.String()
		if !markSeen(visited, curStr) {
			return nil, false, ErrInvalidURL
		}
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
		st := resp.StatusCode
		if st == http.StatusNotModified && old != nil {
			resp.Body.Close()
			return nil, true, nil
		}
		if st == 301 || st == 302 || st == 303 || st == 307 || st == 308 {
			loc := resp.Header.Get("Location")
			resp.Body.Close()
			next, verr := ValidateURL(loc, current)
			if verr != nil {
				return nil, false, verr
			}
			if (st == 301 || st == 308) && canonical.String() == curStr {
				canonical = next
			}
			current = next
			continue
		}
		if st < 200 || st >= 300 {
			resp.Body.Close()
			return nil, false, fmt.Errorf("radio:podcastHTTP: %d", st)
		}
		if opts.maxBytes > 0 && resp.ContentLength > opts.maxBytes {
			resp.Body.Close()
			return nil, false, ErrLimit
		}
		var bodyReader io.Reader = resp.Body
		var capR *captureReader
		stepOpts := opts
		if opts.allowHTMLDiscovery {
			capR = &captureReader{r: resp.Body, limit: maxDiscoverHTMLBytes}
			bodyReader, stepOpts.onFeedRoot = capR, capR.disable
		}
		p, perr := parseFeedReader(bodyReader, current, stepOpts)
		if perr != nil {
			var urls []string
			var derr error
			if capR != nil && errors.Is(perr, ErrInvalidFeed) && !IsInvalidFeedDocument(perr) {
				urls, derr = drainAndDiscoverHTML(capR, resp.Body, current)
			}
			resp.Body.Close()
			if derr != nil {
				return nil, false, derr
			}
			if len(urls) > 0 && !(len(urls) == 1 && (urls[0] == curStr || urls[0] == rawURL)) {
				return &model.PodcastPreview{SubscriptionURL: rawURL, CandidateURLs: urls}, false, nil
			}
			return nil, false, perr
		}
		etag, modified := strings.TrimSpace(resp.Header.Get("ETag")), strings.TrimSpace(resp.Header.Get("Last-Modified"))
		resp.Body.Close()
		if p.Feed.NewFeedURL != "" {
			if next, verr := ValidateURL(p.Feed.NewFeedURL, current); verr == nil && next.String() != curStr {
				canonical, current = next, next
				continue
			}
		}
		p.Feed.URL, p.Feed.RefreshedAt, p.SubscriptionURL = canonical.String(), time.Now().UTC().Format(time.RFC3339Nano), rawURL
		if canonical.String() == curStr {
			p.Feed.ETag, p.Feed.Modified = etag, modified
		}
		return &p, false, nil
	}
	return nil, false, ErrLimit
}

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
	finalURL := cmp.Or(resp.Request.URL, u)
	capR := &captureReader{r: resp.Body, limit: maxDiscoverHTMLBytes}
	_, err = parseFeedReader(capR, finalURL, parseOptions{maxBytes: maxRSSFeedBytes, previewEpisodeLimit: 1, skipEpisodeDetails: true, onFeedRoot: capR.disable})
	switch {
	case err == nil:
		return []string{u.String()}, nil
	case IsInvalidFeedDocument(err):
		return nil, nil
	case !errors.Is(err, ErrInvalidFeed):
		return nil, err
	}
	return drainAndDiscoverHTML(capR, resp.Body, finalURL)
}

func discoverHTMLFeeds(data []byte, base *url.URL) []string {
	z, resolvedBase, seen := html.NewTokenizer(bytes.NewReader(data)), base, make(map[string]struct{})
	var found []string
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return found
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken && tt != html.EndTagToken {
			continue
		}
		name, hasAttr := z.TagName()
		tag := strings.ToLower(string(name))
		if (tt == html.EndTagToken && tag == "head") || (tt != html.EndTagToken && tag == "body") {
			return found
		}
		if tt == html.EndTagToken || !hasAttr || (tag != "base" && tag != "link") {
			continue
		}
		var rel, typ, href string
		for hasAttr {
			var k, v []byte
			k, v, hasAttr = z.TagAttr()
			switch strings.ToLower(string(k)) {
			case "href":
				href = string(v)
			case "rel":
				rel = string(v)
			case "type":
				t, _, _ := strings.Cut(string(v), ";")
				typ = strings.ToLower(strings.TrimSpace(t))
			}
		}
		if tag == "base" {
			if b, err := ValidateURL(href, base); err == nil {
				resolvedBase = b
			}
		} else if (typ == "application/rss+xml" || typ == "application/atom+xml") &&
			slices.ContainsFunc(strings.Fields(rel), func(tok string) bool { return strings.EqualFold(tok, "alternate") || strings.EqualFold(tok, "feed") }) {
			if u, err := ValidateURL(href, resolvedBase); err == nil && markSeen(seen, u.String()) {
				found = append(found, u.String())
			}
		}
	}
}

func (c *Client) LoadChapters(ctx context.Context, ep model.PodcastEpisode) ([]model.PodcastChapter, error) {
	chapters := slices.Clone(ep.Chapters)
	if ep.ChaptersURL != "" {
		data, err := c.getBounded(ctx, ep.ChaptersURL, maxFeedBytes)
		var payload struct {
			Chapters []struct {
				StartTime *float64 `json:"startTime"`
				Title     string   `json:"title"`
			} `json:"chapters"`
		}
		if err == nil {
			err = decodeJSON(data, &payload)
		}
		if err == nil && len(payload.Chapters) > maxEpisodes {
			err = ErrLimit
		}
		if err != nil {
			if len(chapters) == 0 {
				return nil, err
			}
		} else {
			var remote []model.PodcastChapter
			for _, row := range payload.Chapters {
				if row.StartTime != nil {
					if secs := *row.StartTime; !math.IsNaN(secs) && !math.IsInf(secs, 0) && secs >= 0 && secs <= float64(math.MaxInt64/2000) {
						remote = append(remote, model.PodcastChapter{Title: cleanPlainText(row.Title), PositionMs: int64(secs * 1000)})
					}
				}
			}
			if len(remote) > 0 {
				chapters = remote
			}
		}
	}
	slices.SortFunc(chapters, func(a, b model.PodcastChapter) int { return cmp.Compare(a.PositionMs, b.PositionMs) })
	return slices.CompactFunc(chapters, func(a, b model.PodcastChapter) bool { return a.PositionMs == b.PositionMs }), nil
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
		return pick(stack[0].name == "feed", scopeFeed, scopeOther)
	case 2:
		if stack[0].name == "rss" && stack[1].name == "channel" {
			return scopeFeed
		}
		return pick(stack[0].name == "feed" && stack[1].name == "entry", scopeEpisode, scopeOther)
	case 3:
		return pick(stack[0].name == "rss" && stack[1].name == "channel" && stack[2].name == "item", scopeEpisode, scopeOther)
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
	if u, err := ValidateURL(xmlAttrVal(attrs, key), base); err == nil {
		return u.String()
	}
	return ""
}

func xmlNodeURL(n *xmlNode, text string) string {
	if u, err := ValidateURL(text, n.base); err == nil {
		return u.String()
	}
	return ""
}

func isContainerTag(name string) bool {
	return name == "rss" || name == "channel" || name == "feed" || name == "item" || name == "entry"
}
func ParseFeed(data []byte, base *url.URL) (model.PodcastPreview, error) {
	return parseFeedReader(bytes.NewReader(data), base, parseOptions{maxBytes: maxRSSFeedBytes})
}

func parseFeedReader(r io.Reader, base *url.URL, opts parseOptions) (model.PodcastPreview, error) {
	bounded := &boundedReader{r: r, remaining: cmp.Or(opts.maxBytes, int64(maxRSSFeedBytes))}
	br := bufio.NewReaderSize(bounded, 32*1024)
	root := ""
	invalidErr := func() error {
		if root != "" {
			return parsedFeedError{ErrInvalidFeed}
		}
		return ErrInvalidFeed
	}
	streamErr := func() error {
		if bounded.exceeded {
			return ErrLimit
		}
		if bounded.readErr != nil {
			return bounded.readErr
		}
		return invalidErr()
	}

	if peek, err := br.Peek(3); err != nil && !errors.Is(err, io.EOF) {
		return model.PodcastPreview{}, streamErr()
	} else if len(peek) >= 2 && ((peek[0] == 0xff && peek[1] == 0xfe) || (peek[0] == 0xfe && peek[1] == 0xff)) {
		return model.PodcastPreview{}, ErrInvalidFeed
	} else if len(peek) >= 3 && peek[0] == 0xef && peek[1] == 0xbb && peek[2] == 0xbf {
		_, _ = br.Discard(3)
	}

	dec := xml.NewDecoder(br)
	dec.Strict, dec.Entity = true, xml.HTMLEntity
	pool, depth, itemCount := make([]xmlNode, 0, 16), 0, 0
	feed := model.PodcastFeed{URL: base.String()}
	var episodes []model.PodcastEpisode
	var current *model.PodcastEpisode
	truncated, earlyStopped := false, false

	for !earlyStopped {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return model.PodcastPreview{}, streamErr()
		}
		switch t := tok.(type) {
		case xml.Directive:
			if isDisallowedXMLDirective(t) {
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
			switch name {
			case "chapters":
				if current != nil && !opts.skipEpisodeDetails && parentScope == scopeEpisode && space == podcastNS {
					current.ChaptersURL = cmp.Or(xmlAttrURL(t.Attr, "url", nodeBase), current.ChaptersURL)
				}
			case "chapter":
				if current != nil && !opts.skipEpisodeDetails && space == podloveChapterNS {
					if posMs, ok := parseDurationMs(xmlAttrVal(t.Attr, "start")); ok {
						current.Chapters = append(current.Chapters, model.PodcastChapter{Title: cleanPlainText(xmlAttrVal(t.Attr, "title")), PositionMs: posMs})
					}
				}
			case "transcript":
				if current != nil && !opts.skipEpisodeDetails && parentScope == scopeEpisode && space == podcastNS {
					if u := xmlAttrURL(t.Attr, "url", nodeBase); u != "" {
						current.Transcripts = append(current.Transcripts, model.PodcastTranscriptRef{URL: u, Mime: strings.TrimSpace(xmlAttrVal(t.Attr, "type")), Language: strings.TrimSpace(xmlAttrVal(t.Attr, "language"))})
					}
				}
			case "image":
				if parentScope == scopeFeed {
					feed.Image = cmp.Or(xmlAttrURL(t.Attr, "href", nodeBase), feed.Image)
				}
			case "enclosure", "link":
				rel := ""
				if name == "link" {
					rel = xmlAttrVal(t.Attr, "rel")
				}
				if parentScope == scopeEpisode && (name == "enclosure" || rel == "enclosure") {
					if current != nil && current.URL == "" {
						mt, _, _ := strings.Cut(xmlAttrVal(t.Attr, "type"), ";")
						mimeType := strings.ToLower(strings.TrimSpace(mt))
						if mimeType == "" || strings.HasPrefix(mimeType, "audio/") || mimeType == "application/octet-stream" || mimeType == "application/ogg" {
							if u := xmlAttrURL(t.Attr, pick(name == "link", "href", "url"), nodeBase); u != "" {
								current.URL, current.Mime = u, mimeType
								if n, perr := strconv.ParseInt(strings.TrimSpace(xmlAttrVal(t.Attr, "length")), 10, 64); perr == nil && n > 0 {
									current.Bytes = n
								}
							}
						}
					}
				} else if name == "link" && (parentScope == scopeFeed || parentScope == scopeEpisode) &&
					(rel == "alternate" || (rel == "" && (root == "feed" || (current == nil && feed.Website == "") || (current != nil && current.Website == "")))) {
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
			skipText := parentSkipText || (opts.skipEpisodeDetails && current != nil && parentScope == scopeEpisode &&
				(name == "description" || name == "summary" || name == "content" || name == "encoded"))
			if depth == len(pool) {
				pool = append(pool, xmlNode{})
			}
			n := &pool[depth]
			n.name, n.space, n.base, n.isHTML, n.skipText = name, space, nodeBase, root != "feed" || typ == "html" || typ == "text/html", skipText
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
			earlyStopped = opts.previewEpisodeLimit > 0 && truncated && current == nil && strings.TrimSpace(feed.Title) != ""
		}
	}
	if (!earlyStopped && depth != 0) || root == "" || strings.TrimSpace(feed.Title) == "" || len(episodes) == 0 {
		return model.PodcastPreview{}, invalidErr()
	}
	return model.PodcastPreview{Feed: feed, Episodes: episodes, EpisodesTruncated: truncated}, nil
}

func finishXMLNode(n *xmlNode, stack []xmlNode, feed *model.PodcastFeed, current **model.PodcastEpisode, episodes *[]model.PodcastEpisode, opts parseOptions, truncated *bool) {
	rawBytes, text, parentName := n.text.Bytes(), "", ""
	if trimmed := bytes.TrimSpace(rawBytes); len(trimmed) > 0 {
		text = string(trimmed)
	}
	if len(stack) > 0 {
		parentName = stack[len(stack)-1].name
	}
	parentScope := computeScope(stack)
	display := func(s string) string { return pick(n.isHTML, htmlToPlain, collapseWhitespace)(s) }

	if ep := *current; ep != nil {
		if parentScope == scopeEpisode {
			switch n.name {
			case "title":
				ep.Title = display(text)
			case "guid", "id":
				ep.GUID = cmp.Or(text, ep.GUID)
			case "description", "summary", "content", "encoded":
				if !opts.skipEpisodeDetails && len(stack) > 0 && text != "" {
					if p := &stack[len(stack)-1]; !p.hasRawDesc || n.name == "encoded" || n.name == "content" {
						p.rawDescription, p.rawDescHTML, p.hasRawDesc = text, n.isHTML, true
					}
				}
			case "pubDate", "published":
				ep.Published = cmp.Or(parsePublished(text), ep.Published)
			case "updated":
				if len(stack) > 0 {
					stack[len(stack)-1].updated = cmp.Or(parsePublished(text), stack[len(stack)-1].updated)
				}
			case "link":
				ep.Website = cmp.Or(xmlNodeURL(n, text), ep.Website)
			case "duration":
				if ms, ok := parseDurationMs(text); ok {
					ep.DurationMs = ms
				}
			}
		} else if parentScope == scopeFeed && (n.name == "item" || n.name == "entry") {
			*current = nil
			ep.Published = cmp.Or(ep.Published, n.updated)
			if ep.URL != "" {
				if opts.previewEpisodeLimit > 0 && len(*episodes) >= opts.previewEpisodeLimit {
					*truncated = true
					return
				}
				if !opts.skipEpisodeDetails && n.hasRawDesc {
					ep.Description = pick(n.rawDescHTML, htmlToShowNotes, cleanMultilineText)(n.rawDescription)
				}
				ep.Title, ep.SourceOrder = cmp.Or(ep.Title, ep.URL), int64(len(*episodes))
				*episodes = append(*episodes, *ep)
			}
		}
	} else {
		nestedFeed := len(stack) >= 2 && computeScope(stack[:len(stack)-1]) == scopeFeed
		switch {
		case n.name == "new-feed-url" && parentScope == scopeFeed:
			feed.NewFeedURL = cmp.Or(xmlNodeURL(n, text), feed.NewFeedURL)
		case n.name == "title" && parentScope == scopeFeed:
			feed.Title = display(text)
		case ((n.name == "author" || n.name == "managingEditor") && parentScope == scopeFeed || (n.name == "name" && parentName == "author" && nestedFeed)) && text != "":
			feed.Author = display(text)
		case (n.name == "description" || n.name == "subtitle") && parentScope == scopeFeed && text != "":
			feed.Description = pick(n.isHTML, htmlToShowNotes, cleanMultilineText)(text)
		case n.name == "link" && parentScope == scopeFeed && text != "":
			feed.Website = cmp.Or(xmlNodeURL(n, text), feed.Website)
		case ((n.name == "url" && parentName == "image" && nestedFeed) || ((n.name == "logo" || n.name == "icon") && parentScope == scopeFeed)) && feed.Image == "":
			feed.Image = xmlNodeURL(n, text)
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
			prevSpace, i = b == ' ', i+1
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if (r == utf8.RuneError && w == 1) || unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
		prevSpace, i = false, i+w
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
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
		} else if r != utf8.RuneError && !unicode.IsControl(r) {
			b.WriteRune(r)
			inSpace = false
		}
	}
	return strings.TrimSuffix(b.String(), " ")
}

func cleanPlainText(s string) string {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] >= 0x7f {
			if !utf8.ValidString(s) {
				s = strings.ToValidUTF8(s, "")
			}
			return strings.Map(func(r rune) rune {
				return pick(r == '\r' || r == '\n' || r == '\t', ' ', pick(unicode.IsControl(r), rune(-1), r))
			}, s)
		}
	}
	return s
}

func cleanMultilineText(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	for len(s) > 0 {
		var line string
		line, s = nextSubtitleLine(s)
		if trimmed := strings.TrimSpace(cleanPlainText(line)); trimmed != "" {
			if out.Len() > 0 {
				out.WriteString("\n\n")
			}
			out.WriteString(trimmed)
		}
	}
	return out.String()
}

func isHTMLBlockTag(b []byte) bool {
	switch len(b) {
	case 1:
		return b[0]|0x20 == 'p'
	case 2:
		c0, c1 := b[0]|0x20, b[1]|0x20
		return (c0 == 'l' && c1 == 'i') || (c0 == 'u' && c1 == 'l') || (c0 == 'o' && c1 == 'l') || (c0 == 'b' && c1 == 'r') || (c0 == 'h' && c1 >= '1' && c1 <= '4')
	case 3:
		return b[0]|0x20 == 'd' && b[1]|0x20 == 'i' && b[2]|0x20 == 'v'
	}
	return false
}

func writeCollapsedBytes(out *strings.Builder, raw []byte) bool {
	wrote, inSpace := false, true
	for i := 0; i < len(raw); {
		w, isSp := 1, false
		if b := raw[i]; b < 0x80 {
			isSp = b == ' ' || (b >= '\t' && b <= '\r')
		} else {
			var r rune
			r, w = utf8.DecodeRune(raw[i:])
			isSp = unicode.IsSpace(r)
		}
		if isSp {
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
	finish := pick(showNotes, cleanMultilineText, collapseWhitespace)
	if !strings.ContainsAny(s, "<&\x00\r") {
		return finish(s)
	}
	if strings.IndexByte(s, '<') < 0 {
		return finish(html.UnescapeString(s))
	}
	z := html.NewTokenizer(strings.NewReader(s))
	var out strings.Builder
	out.Grow(len(s))
	lastByte, skipDepth := byte(0), 0
	var hrefStack []string
	isSkip := func(b []byte) bool {
		return bytes.EqualFold(b, []byte("script")) || bytes.EqualFold(b, []byte("style"))
	}
	emitNL := func(name []byte) {
		if isHTMLBlockTag(name) && out.Len() > 0 && lastByte != '\n' {
			out.WriteByte('\n')
			lastByte = '\n'
		}
	}
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return finish(out.String())
		}
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			if isSkip(name) {
				if tt == html.StartTagToken {
					skipDepth++
				}
			} else if skipDepth == 0 && showNotes {
				emitNL(name)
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
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			if isSkip(name) {
				skipDepth = max(0, skipDepth-1)
			} else if skipDepth == 0 && showNotes {
				if len(name) == 1 && name[0]|0x20 == 'a' && len(hrefStack) > 0 {
					if href := hrefStack[len(hrefStack)-1]; href != "" {
						out.WriteString(" (" + href + ") ")
						lastByte = ' '
					}
					hrefStack = hrefStack[:len(hrefStack)-1]
				}
				emitNL(name)
			}
		case html.TextToken:
			if skipDepth == 0 {
				if raw := z.Text(); (!showNotes && len(raw) > 0) || (showNotes && writeCollapsedBytes(&out, raw)) {
					if !showNotes {
						out.Write(raw)
					}
					out.WriteByte(' ')
					lastByte = ' '
				}
			}
		}
	}
}

func htmlToPlain(s string) string     { return stripHTML(s, false) }
func htmlToShowNotes(s string) string { return stripHTML(s, true) }

func parseDurationMs(value string) (int64, bool) {
	if value = strings.TrimSpace(value); value == "" {
		return 0, false
	}
	seconds := 0.0
	for parts := 1; ; parts++ {
		seg, rest, found := strings.Cut(value, ":")
		n, err := strconv.ParseFloat(strings.TrimSpace(seg), 64)
		if parts > 3 || err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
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
	tryParse := func(cand string) string {
		for _, layout := range pick(len(cand) > 0 && cand[0] >= '0' && cand[0] <= '9', dateLayoutsISO, dateLayoutsRFC) {
			if t, err := time.Parse(layout, cand); err == nil {
				return t.UTC().Format(time.RFC3339)
			}
		}
		return ""
	}
	if ts := tryParse(s); ts != "" {
		return ts
	}
	if _, after, ok := strings.Cut(s, ","); ok {
		s = strings.TrimSpace(after)
	}
	if fields := strings.Fields(s); len(fields) > 0 {
		last := &fields[len(fields)-1]
		switch {
		case *last == "UTC" || *last == "GMT":
			*last = "+0000"
		case *last == "CEST":
			*last = "+0200"
		case len(*last) == 6 && ((*last)[0] == '+' || (*last)[0] == '-') && (*last)[3] == ':':
			*last = strings.ReplaceAll(*last, ":", "")
		}
		return tryParse(strings.Join(fields, " "))
	}
	return ""
}
