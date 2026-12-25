package network

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type loopbackServer struct {
	secret [32]byte
	base   string
	server *http.Server
}

type relay struct {
	loopbackServer
	client       *http.Client
	typesMu      sync.Mutex
	types        map[string]*resourceType
	typeWarning  sync.Once
	probeTimeout time.Duration
	failuresMu   sync.Mutex
	failures     map[playbackAttempt]relayDiagnostic
}

var relayCopyPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32*1024)
		return &b
	},
}

// Initialize the handler's loopback state before Serve can dispatch a request.
func (s *loopbackServer) start(handler http.Handler) error {
	if _, err := rand.Read(s.secret[:]); err != nil {
		return err
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	s.base = "http://" + l.Addr().String()
	s.server = &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	go s.server.Serve(l)
	return nil
}

func hmacSign(secret *[32]byte, parts ...string) []byte {
	h := hmac.New(sha256.New, secret[:])
	for i, p := range parts {
		if i > 0 {
			h.Write([]byte{0})
		}
		h.Write([]byte(p))
	}
	return h.Sum(nil)
}

func checkLoopbackRequest(w http.ResponseWriter, req *http.Request, base string) bool {
	if "http://"+req.Host != base {
		http.Error(w, "invalid host", http.StatusForbidden)
		return false
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	return true
}

func (s *Session) newRelay() (*relay, error) {
	// Streams have no overall deadline; header waits remain bounded.
	t := s.Transport.Clone()
	t.ResponseHeaderTimeout = 15 * time.Second
	r := &relay{
		client:       &http.Client{Transport: t, CheckRedirect: s.checkMediaRedirect},
		types:        make(map[string]*resourceType),
		probeTimeout: defaultProbeTimeout,
	}
	if err := r.start(r); err != nil {
		return nil, err
	}
	return r, nil
}

func remoteURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || len(raw) > 8192 {
		return nil, errors.New("invalid media URL")
	}
	return u, nil
}

func (r *relay) signature(target string, kind resourceKind, ext string) []byte {
	if ext != "" {
		return hmacSign(&r.secret, string(kind), ext, target)
	}
	return hmacSign(&r.secret, string(kind), target)
}

// allowedRelayExt returns a controlled, lowercase media extension derived from
// the upstream URL path so media tools like FFmpeg HLS demuxer accept relayed
// segments without relaxing global extension checks. Playlists already carry
// the ".m3u8" suffix in resourcePlaylist.
func allowedRelayExt(u *url.URL, kind resourceKind) string {
	if kind == resourcePlaylist || u == nil {
		return ""
	}
	p := strings.ToLower(u.Path)
	if dot := strings.LastIndexByte(p, '.'); dot >= 0 && dot > strings.LastIndexByte(p, '/') {
		ext := p[dot:]
		switch ext {
		case ".ts", ".m2ts", ".m4s", ".mp4", ".m4a",
			".aac", ".mp3", ".ogg", ".oga", ".opus", ".flac", ".wav",
			".vtt", ".webvtt", ".key", ".cmfa", ".cmfv":
			return ext
		}
	}
	return ""
}

func parseKindAndExt(segment string) (resourceKind, string, bool) {
	switch resourceKind(segment) {
	case resourceUnknown, resourcePlaylist, resourceBinary:
		return resourceKind(segment), "", true
	}
	dot := strings.IndexByte(segment, '.')
	if dot <= 0 {
		return "", "", false
	}
	kind := resourceKind(segment[:dot])
	if kind != resourceUnknown && kind != resourceBinary {
		return "", "", false
	}
	ext := segment[dot:]
	switch ext {
	case ".ts", ".m2ts", ".m4s", ".mp4", ".m4a",
		".aac", ".mp3", ".ogg", ".oga", ".opus", ".flac", ".wav",
		".vtt", ".webvtt", ".key", ".cmfa", ".cmfv":
		return kind, ext, true
	default:
		return "", "", false
	}
}

func (r *relay) mediaURL(raw string) string {
	kind := resourceUnknown
	if u, err := remoteURL(raw); err == nil && playlistURL(u) {
		kind = resourcePlaylist
	}
	return r.typedURL(raw, kind)
}

func (r *relay) typedURL(raw string, kind resourceKind) string {
	u, err := remoteURL(raw)
	if err != nil {
		return ""
	}
	ext := allowedRelayExt(u, kind)
	encoded := base64.RawURLEncoding.EncodeToString([]byte(raw))
	sig := base64.RawURLEncoding.EncodeToString(r.signature(encoded, kind, ext))
	return r.base + "/" + sig + "/" + encoded + "/" + string(kind) + ext
}

func (r *relay) isSignedURL(raw string, wantKind resourceKind) bool {
	_, ok := r.decodeSignedURL(raw, wantKind)
	return ok
}

func (r *relay) decodeSignedURL(raw string, wantKind resourceKind) (string, bool) {
	if !strings.HasPrefix(raw, r.base+"/") {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(raw, r.base+"/"), "/")
	if len(parts) != 3 {
		return "", false
	}
	kind, ext, ok := parseKindAndExt(parts[2])
	if !ok || kind != wantKind {
		return "", false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || !hmac.Equal(sig, r.signature(parts[1], wantKind, ext)) {
		return "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false
	}
	target := string(decoded)
	if _, err := remoteURL(target); err != nil {
		return "", false
	}
	return target, true
}

func (r *relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	// Exact Host and per-process signatures prevent DNS rebinding and
	// unauthenticated callers from turning this into an open forward proxy.
	if !checkLoopbackRequest(w, req, r.base) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")
	var attempt playbackAttempt
	if len(parts) == 6 && parts[0] == "play" {
		session, e1 := strconv.ParseUint(parts[1], 10, 64)
		load, e2 := strconv.ParseUint(parts[2], 10, 64)
		if e1 == nil && e2 == nil && session != 0 && load != 0 {
			attempt.session, attempt.load = session, load
			parts = parts[3:]
		}
	}
	if len(parts) != 3 {
		http.NotFound(w, req)
		return
	}
	kind, ext, ok := parseKindAndExt(parts[2])
	if !ok {
		http.Error(w, "invalid media type", http.StatusForbidden)
		return
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || !hmac.Equal(sig, r.signature(parts[1], kind, ext)) {
		http.Error(w, "invalid media token", http.StatusForbidden)
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		http.Error(w, "invalid media target", http.StatusBadRequest)
		return
	}
	u, err := remoteURL(string(raw))
	if err != nil {
		http.Error(w, "invalid media target", http.StatusBadRequest)
		return
	}
	if kind != resourceBinary {
		if err := mergeDeliveryDirectives(u, req.URL.RawQuery); err != nil {
			http.Error(w, "invalid HLS delivery directives", http.StatusBadRequest)
			return
		}
	} else if req.URL.RawQuery != "" {
		http.Error(w, "invalid HLS delivery directives", http.StatusBadRequest)
		return
	}
	attempt.target = string(raw)
	record := func(result PlaybackFallback) {
		if attempt.load != 0 && req.Context().Err() == nil {
			r.recordDiagnostic(attempt, req.Method, result)
		}
	}
	kind, resp, observation, err := r.open(req, u, kind, parts[1], attempt)
	// Every error and unsupported response leaves learned routes eligible
	// for another probe. Successful paths finish the observation explicitly.
	defer observation.finish(resourceUnknown)
	fail := func(message string, status int, diagnostic string) {
		// Publish the outcome before the client can observe the error and
		// start a retry; deferred cleanup alone would leave a race window.
		observation.finish(resourceUnknown)
		record(PlaybackFallback{Kind: diagnostic})
		http.Error(w, message, status)
	}
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errProbeTimeout) {
			status = http.StatusGatewayTimeout
		}
		fail("media connection failed", status, "network-error")
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Cache-Control", "no-store")

	if kind == resourcePlaylist && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if resp.StatusCode != http.StatusOK {
			fail("incomplete media playlist", http.StatusBadGateway, "network-error")
			return
		}
		const maxPlaylist = 2 << 20
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxPlaylist+1))
		if err != nil || req.Context().Err() != nil || len(data) > maxPlaylist {
			fail("invalid media playlist", http.StatusBadGateway, "network-error")
			return
		}
		data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
		if !validPlaylistText(data) {
			fail("invalid media playlist", http.StatusBadGateway, "network-error")
			return
		}
		data, err = r.rewritePlaylist(data, resp.Request.URL)
		if err != nil {
			// The Go-backed hls.js loader can handle references such as
			// playlist variables. Never serve the original text to native audio.
			fail("unsupported media playlist", http.StatusBadGateway, "hls")
			return
		}
		// MIME, redirects, and a prefix are provisional until the complete
		// supported representation has been read, validated, and rewritten.
		observation.finish(resourcePlaylist)
		record(PlaybackFallback{Kind: "hls"})
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
		http.ServeContent(w, req, "playlist.m3u8", time.Time{}, bytes.NewReader(data))
		return
	}
	if kind == resourceBinary {
		observation.acceptBinary(resp)
	}
	observation.finish(resourceUnknown)
	for _, key := range []string{
		"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified",
		"Icy-Metaint", "Icy-Name", "Icy-Genre", "Icy-Br", "Icy-Cover",
	} {
		if v := resp.Header.Get(key); v != "" {
			w.Header().Set(key, v)
		}
	}
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		record(PlaybackFallback{Kind: "http-error", Status: resp.StatusCode})
	} else if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
		mime := strings.ToLower(resp.Header.Get("Content-Type"))
		if (observation != nil && observation.nonMediaProbe != nil) || strings.HasPrefix(mime, "text/") ||
			strings.HasPrefix(mime, "image/") || strings.HasPrefix(mime, "video/") ||
			strings.HasPrefix(mime, "application/json") || strings.HasPrefix(mime, "application/xml") {
			record(PlaybackFallback{Kind: "non-media"})
		} else if attempt.load != 0 && req.Method == http.MethodGet && usableMediaResponse(resp, mime) {
			record(PlaybackFallback{})
		}
	}
	w.WriteHeader(resp.StatusCode)
	if req.Method == http.MethodHead {
		return
	}
	bufPtr := relayCopyPool.Get().(*[]byte)
	defer relayCopyPool.Put(bufPtr)
	if resp.ContentLength < 0 {
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		io.CopyBuffer(flushingWriter{w: w, flusher: flusher}, resp.Body, *bufPtr)
		return
	}
	io.CopyBuffer(w, resp.Body, *bufPtr)
}

type flushingWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func (f flushingWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil && f.flusher != nil {
		f.flusher.Flush()
	}
	return n, err
}

var playlistURI = regexp.MustCompile(`\b(?:[A-Z-]*URI)="([^"]*)"`)

// rewriteTagURIAttributes rewrites all *URI="..." attributes in an HLS tag
// attribute list using a quote-aware scanner, ignoring "URI=" inside quoted
// attribute values or #EXTINF titles while strictly rejecting unquoted or
// malformed *URI= attributes.
func rewriteTagURIAttributes(line string, rewrite func(string) string) (string, error) {
	colon := strings.IndexByte(line, ':')
	if colon < 0 {
		return line, nil
	}
	tag := strings.TrimSpace(line[:colon])
	if tag == "#EXTINF" {
		return line, nil
	}
	rest := line[colon+1:]
	if !strings.Contains(rest, "URI=") {
		return line, nil
	}
	var out strings.Builder
	out.Grow(len(line) + 64)
	out.WriteString(line[:colon+1])
	i := 0
	for i < len(rest) {
		// Preserve leading whitespace / commas before attribute name.
		wsStart := i
		for i < len(rest) && (rest[i] == ',' || rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		out.WriteString(rest[wsStart:i])
		if i >= len(rest) {
			break
		}
		// Scan attribute key up to '=' or ','.
		keyStart := i
		for i < len(rest) && rest[i] != '=' && rest[i] != ',' {
			i++
		}
		key := rest[keyStart:i]
		if i >= len(rest) || rest[i] != '=' {
			out.WriteString(key)
			continue
		}
		i++ // consume '='
		isURI := strings.HasSuffix(key, "URI") && isHLSAttrName(key)
		if i < len(rest) && rest[i] == '"' {
			valStart := i + 1
			closeRel := strings.IndexByte(rest[valStart:], '"')
			if closeRel < 0 {
				if isURI {
					return "", errors.New("malformed playlist URI")
				}
				out.WriteString(key)
				out.WriteByte('=')
				out.WriteString(rest[i:])
				break
			}
			val := rest[valStart : valStart+closeRel]
			i = valStart + closeRel + 1
			out.WriteString(key)
			out.WriteString(`="`)
			if isURI {
				out.WriteString(rewrite(val))
			} else {
				out.WriteString(val)
			}
			out.WriteByte('"')
		} else {
			if isURI {
				return "", errors.New("malformed playlist URI")
			}
			valStart := i
			for i < len(rest) && rest[i] != ',' {
				i++
			}
			out.WriteString(key)
			out.WriteByte('=')
			out.WriteString(rest[valStart:i])
		}
	}
	return out.String(), nil
}

func isHLSAttrName(key string) bool {
	if len(key) == 0 {
		return false
	}
	for i := range len(key) {
		c := key[i]
		if !((c >= 'A' && c <= 'Z') || c == '-') {
			return false
		}
	}
	return true
}

func validPlaylistText(data []byte) bool {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	header, _, _ := bytes.Cut(data, []byte{'\n'})
	if !utf8.Valid(data) || !bytes.Equal(bytes.TrimSuffix(header, []byte{'\r'}), []byte("#EXTM3U")) {
		return false
	}
	for i, c := range string(data) {
		if c == '\r' {
			if i+1 == len(data) || data[i+1] != '\n' {
				return false
			}
		} else if c < 0x20 && c != '\n' && c != '\t' || c >= 0x7f && c <= 0x9f {
			return false
		}
	}
	return true
}

func (r *relay) rewritePlaylist(data []byte, base *url.URL) ([]byte, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	var rewriteErr error
	rewrite := func(ref string, kind resourceKind) string {
		if strings.HasPrefix(ref, "data:") {
			return ref
		}
		u, err := url.Parse(ref)
		if err != nil || strings.Contains(ref, "{$") {
			rewriteErr = errors.New("unsupported playlist reference")
			return ""
		}
		result := r.typedURL(base.ResolveReference(u).String(), kind)
		if result == "" {
			rewriteErr = errors.New("unsupported playlist protocol")
		}
		return result
	}
	lines := strings.Split(string(data), "\n")
	variant := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#EXT-X-CONTENT-STEERING:") {
			return nil, errors.New("unsupported content steering")
		}
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			kind := resourceBinary
			if variant {
				kind = resourcePlaylist
			}
			lines[i] = rewrite(trimmed, kind)
			variant = false
		} else {
			tag, _, _ := strings.Cut(trimmed, ":")
			kind := resourceUnknown
			switch tag {
			case "#EXT-X-STREAM-INF":
				variant = true
			case "#EXT-X-MEDIA", "#EXT-X-I-FRAME-STREAM-INF", "#EXT-X-RENDITION-REPORT", "#EXT-X-IMAGE-STREAM-INF":
				kind = resourcePlaylist
			case "#EXT-X-KEY", "#EXT-X-SESSION-KEY", "#EXT-X-MAP", "#EXT-X-PART", "#EXT-X-PRELOAD-HINT":
				kind = resourceBinary
			}
			// Native parsers may accept malformed unquoted URI attributes.
			// Refuse any attribute we cannot rewrite, rather than allowing
			// an upstream URL to reach a platform's own network stack.
			rewritten, err := rewriteTagURIAttributes(line, func(ref string) string {
				return rewrite(ref, kind)
			})
			if err != nil {
				return nil, err
			}
			lines[i] = rewritten
		}
	}
	return []byte(strings.Join(lines, "\n")), rewriteErr
}
