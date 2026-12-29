// Package icy keeps a sidecar HTTP connection to a playing stream and
// parses ICY metadata (StreamTitle) out of it, the same trick radio-cli
// uses for track artwork: one auxiliary connection while the real audio
// plays elsewhere (here: the webview's <audio> element).
package icy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/netproxy"
)

// Meta is the metadata pushed on every change.
type Meta struct {
	Name  string `json:"name"`  // icy-name header
	Genre string `json:"genre"` // icy-genre header
	Title string `json:"title"` // StreamTitle
	// ArtworkURL is the current track's cover when the stream provides
	// one (StreamArtwork / image StreamUrl / icy-cover header).
	ArtworkURL string `json:"artworkUrl"`
}

// Sidecar watches one stream URL until stopped.
type Sidecar struct {
	url       string
	userAgent string
	onMeta    func(Meta)
	transport *http.Transport

	mu       sync.Mutex
	stopped  bool
	clonedTr *http.Transport
	client   *http.Client
	reads    atomic.Uint64
	cancel   context.CancelFunc
	done     chan struct{}
}

// Start launches the sidecar goroutine for url. onMeta is called from
// that goroutine (never from the caller's).
func Start(url, userAgent string, onMeta func(Meta)) *Sidecar {
	return StartWithContext(context.Background(), url, userAgent, onMeta, netproxy.Transport())
}

// StartWithContext stops when the application or this sidecar is cancelled.
func StartWithContext(parent context.Context, url, userAgent string, onMeta func(Meta), transport *http.Transport) *Sidecar {
	ctx, cancel := context.WithCancel(parent)
	s := &Sidecar{url: url, userAgent: userAgent, onMeta: onMeta, transport: transport, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		s.run(ctx)
	}()
	return s
}

// Stop ends the sidecar and waits for the goroutine.
func (s *Sidecar) Stop() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		<-s.done
		return
	}
	s.stopped = true
	s.mu.Unlock()
	s.cancel()
	<-s.done
}

func (s *Sidecar) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

func (s *Sidecar) httpClient() *http.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		// Clone once per sidecar so reconnects reuse the configured transport.
		base := s.transport
		if base == nil {
			base = netproxy.Transport()
		}
		tr := base.Clone()
		tr.ResponseHeaderTimeout = 15 * time.Second
		s.clonedTr = tr
		s.client = &http.Client{Transport: tr} // no overall stream timeout
	}
	return s.client
}

// run reconnects with capped backoff until stopped. A stream without
// icy-metaint cannot carry in-band titles; the header info is pushed once
// and the sidecar quits quietly.
func (s *Sidecar) run(ctx context.Context) {
	defer func() {
		s.mu.Lock()
		tr := s.clonedTr
		s.mu.Unlock()
		if tr != nil {
			tr.CloseIdleConnections()
		}
	}()
	backoff := 1 * time.Second
	for {
		if ctx.Err() != nil || s.isStopped() {
			return
		}
		started := time.Now()
		err := s.connect(ctx)
		if ctx.Err() != nil || s.isStopped() {
			return
		}
		if errors.Is(err, errNoMetaInt) || errors.Is(err, errPermanent) {
			return
		}
		if time.Since(started) >= 5*time.Second {
			backoff = 1 * time.Second
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*3, 30*time.Second)
	}
}

var (
	errNoMetaInt = errors.New("icy: stream has no icy-metaint header")
	errPermanent = errors.New("icy: permanent error")
)

func (s *Sidecar) connect(ctx context.Context) error {
	// The watchdog cancels connCtx to abort a hung response body.
	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()

	req, err := http.NewRequestWithContext(connCtx, http.MethodGet, s.url, nil)
	if err != nil {
		return errors.Join(errPermanent, err)
	}
	req.Header.Set("Icy-MetaData", "1")
	req.Header.Set("User-Agent", s.userAgent)
	// Transparent gzip would shift every frame and misalign metaint.
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := s.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
			return errors.Join(errPermanent, errors.New("icy: status "+resp.Status))
		}
		return errors.New("icy: status " + resp.Status)
	}

	headerCover := cleanArtworkURL(resp.Header.Get("icy-cover"))
	meta := Meta{
		Name:       cleanTitle([]byte(resp.Header.Get("icy-name"))),
		Genre:      cleanTitle([]byte(resp.Header.Get("icy-genre"))),
		ArtworkURL: headerCover,
	}
	metaint, _ := strconv.Atoi(resp.Header.Get("icy-metaint"))
	if metaint > 16<<20 {
		return errors.New("icy: metadata interval exceeds 16 MiB")
	}
	// Send headers immediately, before waiting for the first audio interval.
	// An empty snapshot also clears a previous connection's track metadata.
	s.onMeta(meta)
	if metaint <= 0 {
		return errNoMetaInt
	}

	// Idle watchdog: streams can hang mid-frame; force a reconnect.
	// Track read progress via an atomic counter to avoid time.Now() on every Read.
	startReads := s.reads.Load()
	watchdogDone := make(chan struct{})
	defer func() { connCancel(); <-watchdogDone }()
	go func() {
		defer close(watchdogDone)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		lastSeen := startReads
		lastChange := time.Now()
		for {
			select {
			case <-connCtx.Done():
				return
			case t := <-ticker.C:
				if cur := s.reads.Load(); cur != lastSeen {
					lastSeen = cur
					lastChange = t
				} else if t.Sub(lastChange) > 30*time.Second {
					connCancel()
					return
				}
			}
		}
	}()

	title := ""
	artwork := meta.ArtworkURL
	reader := activityReader{Reader: resp.Body, reads: &s.reads}
	metaLen := make([]byte, 1)
	var blockBuf []byte
	for {
		if _, err := io.CopyN(io.Discard, reader, int64(metaint)); err != nil {
			return err
		}
		if _, err := io.ReadFull(reader, metaLen); err != nil {
			return err
		}
		if n := int(metaLen[0]) * 16; n > 0 {
			if cap(blockBuf) < n {
				blockBuf = make([]byte, n)
			}
			block := blockBuf[:n]
			if _, err := io.ReadFull(reader, block); err != nil {
				return err
			}
			attrs := ParseBlock(block)
			nextTitle := attrs["StreamTitle"]
			nextArtwork, hasArtwork := pickArtwork(attrs)
			if !hasArtwork {
				if _, mentionsURL := attrs["StreamUrl"]; mentionsURL {
					// Track explicitly supplied a non-image StreamUrl (e.g. station
					// homepage): revert to the connect-time header cover rather than
					// sticking the previous track's artwork onto the new track.
					nextArtwork = headerCover
				} else {
					nextArtwork = artwork
				}
			}
			if nextTitle != title || nextArtwork != artwork {
				title = nextTitle
				artwork = nextArtwork
				meta.Title = title
				meta.ArtworkURL = artwork
				s.onMeta(meta)
			}
		}
	}
}

type activityReader struct {
	io.Reader
	reads *atomic.Uint64
}

func (r activityReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.reads.Add(1)
	}
	return n, err
}

// ParseBlock parses one ICY metadata block — "key='value';key2='value2'"
// with ” escapes inside single quotes — into its attributes. Sources
// differ in what they send: StreamTitle always, and StreamArtwork /
// StreamUrl for the current track's cover (Live365 DAS, some Icecast).
func ParseBlock(block []byte) map[string]string {
	m := make(map[string]string, 3)
	i := 0
	for i < len(block) {
		for i < len(block) && (block[i] == ';' || block[i] == ' ' || block[i] == '\x00') {
			i++
		}
		eq := bytes.IndexByte(block[i:], '=')
		if eq < 0 {
			break
		}
		if semi := bytes.IndexByte(block[i:i+eq], ';'); semi >= 0 {
			i += semi + 1
			continue
		}
		key := strings.TrimSpace(string(block[i : i+eq]))
		j := i + eq + 1
		if key == "" {
			semi := bytes.IndexByte(block[j:], ';')
			if semi < 0 {
				break
			}
			i = j + semi + 1
			continue
		}
		if j >= len(block) {
			break
		}
		var val []byte
		var next int
		if q := block[j]; q == '\'' || q == '"' {
			k := j + 1
			for k < len(block) {
				c := block[k]
				if c == q {
					if q == '\'' && k+1 < len(block) && block[k+1] == '\'' {
						val = append(val, '\'')
						k += 2
						continue
					}
					// Many real-world SHOUTcast/Icecast servers emit unescaped
					// apostrophes inside StreamTitle='Artist - Don't Stop';.
					// Only treat q as the closing delimiter when followed by
					// ';', NUL, end-of-block, or trailing spaces before ';'/NUL/end.
					rest := k + 1
					for rest < len(block) && block[rest] == ' ' {
						rest++
					}
					if rest >= len(block) || block[rest] == ';' || block[rest] == '\x00' {
						break
					}
				}
				val = append(val, c)
				k++
			}
			next = k
			if next < len(block) {
				next++
			}
		} else {
			// Unquoted value: runs to the next separator or NUL padding.
			sep := bytes.IndexAny(block[j:], ";\x00")
			if sep < 0 {
				sep = len(block) - j
			}
			val = append(val, block[j:j+sep]...)
			next = j + sep
		}
		if key != "" {
			if key == "StreamTitle" {
				m[key] = cleanTitle(val)
			} else {
				// Encoding repair is for display text, never URL values.
				m[key] = cleanText(string(val))
			}
		}
		// Resume at the attribute after the next ';'.
		semi := bytes.IndexByte(block[next:], ';')
		if semi < 0 {
			break
		}
		i = next + semi + 1
	}
	return m
}

// pickArtwork selects the track cover URL out of a metadata block. The
// second return reports whether the block spoke about artwork at all —
// streams that never mention it keep their previous cover (e.g. the
// connect-time icy-cover header). Placeholder images (Live365's
// blankart) and non-image StreamUrls (some stations put their homepage
// there) are rejected.
func pickArtwork(attrs map[string]string) (string, bool) {
	if attrs == nil {
		return "", false
	}
	if u, ok := attrs["StreamArtwork"]; ok {
		return cleanArtworkURL(u), true
	}
	if u := attrs["StreamUrl"]; looksLikeImageURL(u) {
		return cleanArtworkURL(u), true
	}
	return "", false
}

var headerArtwork = cleanArtworkURL

func cleanArtworkURL(u string) string {
	if !httpURL(u) || isPlaceholderArtwork(u) {
		return ""
	}
	return u
}

var placeholderArtwork = []string{"blankart.jpg"}

func isPlaceholderArtwork(u string) bool {
	lu := strings.ToLower(u)
	for _, p := range placeholderArtwork {
		if strings.Contains(lu, p) {
			return true
		}
	}
	return false
}

func looksLikeImageURL(u string) bool {
	if u == "" || !httpURL(u) {
		return false
	}
	lu := strings.ToLower(u)
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp", ".gif"} {
		if strings.Contains(lu, ext) {
			return true
		}
	}
	// Query-string URLs without extensions.
	return strings.Contains(lu, "artwork") || strings.Contains(lu, "cover")
}

func httpURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
