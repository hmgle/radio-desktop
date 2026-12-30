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
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/netproxy"
	"golang.org/x/text/encoding/simplifiedchinese"
)

type Meta struct {
	Name       string `json:"name"`
	Genre      string `json:"genre"`
	Title      string `json:"title"`
	ArtworkURL string `json:"artworkUrl"`
}

type Sidecar struct {
	url, userAgent string
	onMeta         func(Meta)
	transport      *http.Transport
	mu             sync.Mutex
	stopped        atomic.Bool
	clonedTr       *http.Transport
	client         *http.Client
	reads          atomic.Uint64
	cancel         context.CancelFunc
	done           chan struct{}
}

var (
	errNoMetaInt = errors.New("icy: stream has no icy-metaint header")
	errPermanent = errors.New("icy: permanent error")
)

func Start(url, userAgent string, onMeta func(Meta)) *Sidecar {
	return StartWithContext(context.Background(), url, userAgent, onMeta, netproxy.Transport())
}

func StartWithContext(parent context.Context, url, userAgent string, onMeta func(Meta), transport *http.Transport) *Sidecar {
	ctx, cancel := context.WithCancel(parent)
	s := &Sidecar{url: url, userAgent: userAgent, onMeta: onMeta, transport: transport, cancel: cancel, done: make(chan struct{})}
	go func() { defer close(s.done); s.run(ctx) }()
	return s
}

func (s *Sidecar) Stop() {
	if !s.stopped.Swap(true) {
		s.cancel()
	}
	<-s.done
}

func (s *Sidecar) httpClient() *http.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		base := s.transport
		if base == nil {
			base = netproxy.Transport()
		}
		tr := base.Clone()
		tr.ResponseHeaderTimeout = 15 * time.Second
		s.clonedTr, s.client = tr, &http.Client{Transport: tr}
	}
	return s.client
}

func (s *Sidecar) run(ctx context.Context) {
	defer func() {
		s.mu.Lock()
		tr := s.clonedTr
		s.mu.Unlock()
		if tr != nil {
			tr.CloseIdleConnections()
		}
	}()
	for backoff := time.Second; ctx.Err() == nil && !s.stopped.Load(); {
		started := time.Now()
		err := s.connect(ctx)
		if ctx.Err() != nil || s.stopped.Load() || errors.Is(err, errNoMetaInt) || errors.Is(err, errPermanent) {
			return
		}
		if time.Since(started) >= 5*time.Second {
			backoff = time.Second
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

func (s *Sidecar) connect(ctx context.Context) error {
	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()
	req, err := http.NewRequestWithContext(connCtx, http.MethodGet, s.url, nil)
	if err != nil {
		return errors.Join(errPermanent, err)
	}
	req.Header.Set("Icy-MetaData", "1")
	req.Header.Set("User-Agent", s.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		statusErr := errors.New("icy: status " + resp.Status)
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			return errors.Join(errPermanent, statusErr)
		}
		return statusErr
	}
	headerCover := headerArtwork(resp.Header.Get("icy-cover"))
	meta := Meta{Name: cleanTitle([]byte(resp.Header.Get("icy-name"))), Genre: cleanTitle([]byte(resp.Header.Get("icy-genre"))), ArtworkURL: headerCover}
	metaint, _ := strconv.Atoi(resp.Header.Get("icy-metaint"))
	if metaint > 16<<20 {
		return errors.New("icy: metadata interval exceeds 16 MiB")
	}
	s.onMeta(meta)
	if metaint <= 0 {
		return errNoMetaInt
	}
	watchdogDone := make(chan struct{})
	defer func() { connCancel(); <-watchdogDone }()
	go func(lastSeen uint64) {
		defer close(watchdogDone)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		lastChange := time.Now()
		for {
			select {
			case <-connCtx.Done():
				return
			case t := <-ticker.C:
				if cur := s.reads.Load(); cur != lastSeen {
					lastSeen, lastChange = cur, t
				} else if t.Sub(lastChange) > 30*time.Second {
					connCancel()
					return
				}
			}
		}
	}(s.reads.Load())

	title, artwork, reader := "", meta.ArtworkURL, activityReader{resp.Body, &s.reads}
	var metaLen [1]byte
	var blockBuf []byte
	for {
		if _, err := io.CopyN(io.Discard, reader, int64(metaint)); err != nil {
			return err
		}
		if _, err := io.ReadFull(reader, metaLen[:]); err != nil {
			return err
		}
		if n := int(metaLen[0]) * 16; n > 0 {
			if cap(blockBuf) < n {
				blockBuf = make([]byte, n)
			}
			if _, err := io.ReadFull(reader, blockBuf[:n]); err != nil {
				return err
			}
			attrs := ParseBlock(blockBuf[:n])
			nextTitle := attrs["StreamTitle"]
			nextArtwork, hasArtwork := pickArtwork(attrs)
			if !hasArtwork {
				if _, mentionsURL := attrs["StreamUrl"]; mentionsURL {
					nextArtwork = headerCover
				} else {
					nextArtwork = artwork
				}
			}
			if nextTitle != title || nextArtwork != artwork {
				title, artwork = nextTitle, nextArtwork
				meta.Title, meta.ArtworkURL = title, artwork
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

func ParseBlock(block []byte) map[string]string {
	m := make(map[string]string, 3)
	for i := 0; i < len(block); {
		for i < len(block) && (block[i] == ';' || block[i] == ' ' || block[i] == 0) {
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
		key, j := strings.TrimSpace(string(block[i:i+eq])), i+eq+1
		if key == "" || j >= len(block) {
			semi := bytes.IndexByte(block[min(j, len(block)):], ';')
			if semi < 0 {
				break
			}
			i = j + semi + 1
			continue
		}
		var val []byte
		var next int
		if q := block[j]; q == '\'' || q == '"' {
			k := j + 1
			for k < len(block) {
				if block[k] == q {
					if q == '\'' && k+1 < len(block) && block[k+1] == '\'' {
						val, k = append(val, '\''), k+2
						continue
					}
					rest := k + 1
					for rest < len(block) && block[rest] == ' ' {
						rest++
					}
					if rest >= len(block) || block[rest] == ';' || block[rest] == 0 {
						break
					}
				}
				val, k = append(val, block[k]), k+1
			}
			next = min(k+1, len(block))
		} else {
			sep := bytes.IndexAny(block[j:], ";\x00")
			if sep < 0 {
				sep = len(block) - j
			}
			val, next = block[j:j+sep], j+sep
		}
		if key == "StreamTitle" {
			m[key] = cleanTitle(val)
		} else {
			m[key] = cleanText(string(val))
		}
		semi := bytes.IndexByte(block[next:], ';')
		if semi < 0 {
			break
		}
		i = next + semi + 1
	}
	return m
}

func pickArtwork(attrs map[string]string) (string, bool) {
	if u, ok := attrs["StreamArtwork"]; ok {
		return headerArtwork(u), true
	}
	if u := attrs["StreamUrl"]; looksLikeImageURL(u) {
		return headerArtwork(u), true
	}
	return "", false
}

func headerArtwork(u string) string {
	if !httpURL(u) || strings.Contains(strings.ToLower(u), "blankart.jpg") {
		return ""
	}
	return u
}

func looksLikeImageURL(u string) bool {
	if !httpURL(u) {
		return false
	}
	lu := strings.ToLower(u)
	for _, tok := range [7]string{".jpg", ".jpeg", ".png", ".webp", ".gif", "artwork", "cover"} {
		if strings.Contains(lu, tok) {
			return true
		}
	}
	return false
}

func httpURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func cleanTitle(b []byte) string {
	var decoded, repaired strings.Builder
	start := 0
	for i, c := range b {
		if c < utf8.RuneSelf {
			decodeTitleRun(b[start:i], &decoded)
			decoded.WriteByte(c)
			start = i + 1
		}
	}
	decodeTitleRun(b[start:], &decoded)
	text := decoded.String()
	hasHan := strings.ContainsFunc(text, isCJK)
	var run []byte
	flush := func() {
		if s, ok := repairLatin1Run(run, hasHan); ok {
			repaired.WriteString(s)
		} else {
			for _, c := range run {
				repaired.WriteRune(rune(c))
			}
		}
		run = run[:0]
	}
	for _, c := range text {
		if c >= 0x80 && c <= 0xff {
			run = append(run, byte(c))
		} else {
			flush()
			repaired.WriteRune(c)
		}
	}
	flush()
	return cleanText(repaired.String())
}

func decodeTitleRun(b []byte, out *strings.Builder) {
	if utf8.Valid(b) {
		out.Write(b)
		return
	}
	if !strings.ContainsFunc(string(b), isCJK) {
		if repaired, ok := repairLatin1Run(b, false); ok {
			out.WriteString(repaired)
			return
		}
	}
	var prev rune
	for len(b) > 0 {
		c, size := utf8.DecodeRune(b)
		if c == utf8.RuneError && size == 1 {
			if len(b) == 1 && b[0] >= 0xe0 && b[0] <= 0xf4 && isCJK(prev) {
				c = utf8.RuneError
			} else {
				c = rune(b[0])
			}
		}
		out.WriteRune(c)
		prev, b = c, b[size:]
	}
}

func repairLatin1Run(b []byte, hasHan bool) (string, bool) {
	i := 0
	for i < len(b) {
		c, size := utf8.DecodeRune(b[i:])
		if c == utf8.RuneError && size == 1 {
			break
		}
		i += size
	}
	if i == len(b) {
		return string(b), true
	}
	incomplete, prefix := !utf8.FullRune(b[i:]), string(b[:i])
	if incomplete && strings.ContainsFunc(prefix, isCJK) {
		return prefix + "\ufffd", true
	}
	if len(b) >= 4 {
		hasSymbol := false
		for _, c := range b {
			if r := rune(c); !unicode.IsLetter(r) && !unicode.IsControl(r) && !unicode.IsSpace(r) {
				hasSymbol = true
				break
			}
		}
		if hasSymbol {
			if decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(b); err == nil {
				if text := string(decoded); utf8.RuneCountInString(text)*2 == len(b) && !strings.ContainsFunc(text, func(c rune) bool { return !isCJK(c) }) {
					return text, true
				}
			}
		}
	}
	if incomplete && hasHan && len(b)-i >= 2 {
		return prefix + "\ufffd", true
	}
	return "", false
}

func isCJK(c rune) bool { return c >= 0x3400 && c <= 0x9fff || c >= 0xf900 && c <= 0xfaff }

func cleanText(text string) string {
	var out strings.Builder
	for _, c := range text {
		if !unicode.IsControl(c) {
			out.WriteRune(c)
		}
	}
	text = strings.TrimSpace(out.String())
	if len(text) > 1024 {
		end := 1024
		for !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end]
	}
	return text
}
