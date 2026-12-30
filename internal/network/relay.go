package network

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/media"
)

type resourceKind string

const (
	resourceUnknown                resourceKind = "media"
	resourcePlaylist               resourceKind = "playlist.m3u8"
	resourceBinary                 resourceKind = "resource"
	defaultProbeTimeout                         = 5 * time.Second
	classificationWarningThreshold              = 1024
	classificationMaxEntries                    = 2048
)

var (
	errProbeTimeout = errors.New("media type probe timed out")
	relayCopyPool   = sync.Pool{New: func() any { b := make([]byte, 32*1024); return &b }}
	playlistURI     = regexp.MustCompile(`\b(?:[A-Z-]*URI)="([^"]*)"`)
	allowedRelayExt = map[string]bool{
		".ts": true, ".m2ts": true, ".m4s": true, ".mp4": true, ".m4a": true, ".aac": true, ".mp3": true,
		".ogg": true, ".oga": true, ".opus": true, ".flac": true, ".wav": true, ".vtt": true,
		".webvtt": true, ".key": true, ".cmfa": true, ".cmfv": true,
	}
	hlsTagKind = map[string]resourceKind{
		"#EXT-X-MEDIA": resourcePlaylist, "#EXT-X-I-FRAME-STREAM-INF": resourcePlaylist,
		"#EXT-X-RENDITION-REPORT": resourcePlaylist, "#EXT-X-IMAGE-STREAM-INF": resourcePlaylist,
		"#EXT-X-KEY": resourceBinary, "#EXT-X-SESSION-KEY": resourceBinary, "#EXT-X-MAP": resourceBinary,
		"#EXT-X-PART": resourceBinary, "#EXT-X-PRELOAD-HINT": resourceBinary,
	}
)

type loopbackServer struct {
	secret [32]byte
	base   string
	server *http.Server
}
type PlaybackFallback struct {
	Kind     string `json:"kind"`
	Status   int    `json:"status,omitempty"`
	RelayURL string `json:"relayUrl,omitempty"`
}
type playbackAttempt struct {
	session, load uint64
	target        string
}
type relayDiagnostic struct {
	result  PlaybackFallback
	fromGET bool
}
type resourceType struct {
	probe         chan struct{}
	mu            sync.Mutex
	kind          resourceKind
	nonMediaProbe *playbackAttempt
	revision      uint64
}
type typeObservation struct {
	state          *resourceType
	revision       uint64
	binaryVerified bool
	nonMediaProbe  *playbackAttempt
	done           bool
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

func b64Enc(b []byte) string          { return base64.RawURLEncoding.EncodeToString(b) }
func b64Dec(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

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

func verifyHMAC(secret *[32]byte, sigEnc string, parts ...string) bool {
	sig, err := b64Dec(sigEnc)
	return err == nil && hmac.Equal(sig, hmacSign(secret, parts...))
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

func (s *Session) ownListenerLocked(u *url.URL) bool {
	base := "http://" + u.Host
	return s.local != nil && base == s.local.base || s.relay != nil && base == s.relay.base || s.fallbackRelay != nil && base == s.fallbackRelay.base
}

func (s *Session) checkMediaRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return errors.New("unsupported media redirect scheme")
	}
	s.localMu.Lock()
	defer s.localMu.Unlock()
	if len(via) >= 10 || s.localClosed || s.ownListenerLocked(req.URL) || req.URL.User != nil {
		return errors.New("invalid media redirect")
	}
	return nil
}

func (s *Session) newRelay() (*relay, error) {
	t := s.Transport.Clone()
	t.ResponseHeaderTimeout = 15 * time.Second
	r := &relay{client: &http.Client{Transport: t, CheckRedirect: s.checkMediaRedirect}, types: make(map[string]*resourceType), probeTimeout: defaultProbeTimeout}
	return r, r.start(r)
}

func (s *Session) playbackRelay(target *url.URL) (*relay, error) {
	s.localMu.Lock()
	defer s.localMu.Unlock()
	if s.localClosed || s.ownListenerLocked(target) {
		return nil, errors.New("invalid playback target")
	}
	if s.relay != nil {
		return s.relay, nil
	}
	if s.fallbackRelay == nil {
		r, err := s.newRelay()
		if err != nil {
			return nil, err
		}
		s.fallbackRelay = r
	}
	return s.fallbackRelay, nil
}

func (s *Session) RelayStreamURL(raw string, hls bool) (string, error) {
	if s == nil || raw == "" {
		return "", errors.New("network session unavailable")
	}
	if s.localPlaybackURL(raw) {
		return raw, nil
	}
	target, err := remoteURL(raw)
	if err != nil || target.User != nil {
		return "", errors.New("invalid stream URL")
	}
	r, err := s.playbackRelay(target)
	if err != nil {
		return "", err
	}
	if hls {
		return r.typedURL(raw, resourcePlaylist), nil
	}
	return r.mediaURL(raw), nil
}

func (s *Session) ResolvePlaybackFallback(ctx context.Context, raw string) PlaybackFallback {
	failed := PlaybackFallback{Kind: "network-error"}
	target, err := remoteURL(raw)
	if s == nil || s.lifetime == nil || err != nil || target.User != nil || ctx.Err() != nil {
		return failed
	}
	r, err := s.playbackRelay(target)
	if err != nil {
		return failed
	}
	ctx, cancel := context.WithTimeout(ctx, r.probeTimeout)
	defer cancel()
	defer context.AfterFunc(s.lifetime, cancel)()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return failed
	}
	state := r.resourceTypeFor(b64Enc([]byte(raw)))
	select {
	case state.probe <- struct{}{}:
		defer func() { <-state.probe }()
	case <-ctx.Done():
		return failed
	}
	_, obs := state.observe(nil)
	defer obs.finish(resourceUnknown)
	kind, resp, err := r.probe(req, target, r.probeTimeout)
	if err != nil {
		return failed
	}
	defer resp.Body.Close()
	switch {
	case ctx.Err() != nil:
		return failed
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return PlaybackFallback{Kind: "http-error", Status: resp.StatusCode}
	case kind == resourcePlaylist:
		return PlaybackFallback{Kind: "hls"}
	case kind != resourceBinary || !probedAudio(resp):
		return PlaybackFallback{Kind: "non-media"}
	}
	obs.finish(resourceBinary)
	return PlaybackFallback{Kind: "media", RelayURL: r.typedURL(raw, resourceUnknown)}
}

func (s *Session) RelayFailure(raw string, session, load uint64) PlaybackFallback {
	s.localMu.Lock()
	r := s.relay
	if r == nil {
		r = s.fallbackRelay
	}
	s.localMu.Unlock()
	if r == nil {
		return PlaybackFallback{}
	}
	r.failuresMu.Lock()
	defer r.failuresMu.Unlock()
	return r.failures[playbackAttempt{session, load, raw}].result
}

func (r *relay) recordDiagnostic(attempt playbackAttempt, method string, result PlaybackFallback) {
	fromGET := method == http.MethodGet
	if !fromGET && result.Kind != "http-error" && result.Kind != "hls" {
		return
	}
	r.failuresMu.Lock()
	defer r.failuresMu.Unlock()
	if prev, exists := r.failures[attempt]; prev.fromGET && (!fromGET || result.Kind == "") {
		return
	} else if !exists && len(r.failures) >= 16 {
		clear(r.failures)
	}
	if r.failures == nil {
		r.failures = make(map[playbackAttempt]relayDiagnostic)
	}
	r.failures[attempt] = relayDiagnostic{result, fromGET}
}

func remoteURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || len(raw) > 8192 {
		return nil, errors.New("invalid media URL")
	}
	return u, nil
}

func (r *relay) sigParts(target string, kind resourceKind, ext string) []string {
	if ext != "" {
		return []string{string(kind), ext, target}
	}
	return []string{string(kind), target}
}

func parseKindAndExt(seg string) (resourceKind, string, bool) {
	if k := resourceKind(seg); k == resourceUnknown || k == resourcePlaylist || k == resourceBinary {
		return k, "", true
	}
	if dot := strings.IndexByte(seg, '.'); dot > 0 {
		if k := resourceKind(seg[:dot]); (k == resourceUnknown || k == resourceBinary) && allowedRelayExt[seg[dot:]] {
			return k, seg[dot:], true
		}
	}
	return "", "", false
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
	ext := ""
	if kind != resourcePlaylist {
		p := strings.ToLower(u.Path)
		if dot := strings.LastIndexByte(p, '.'); dot >= 0 && dot > strings.LastIndexByte(p, '/') && allowedRelayExt[p[dot:]] {
			ext = p[dot:]
		}
	}
	enc := b64Enc([]byte(raw))
	return r.base + "/" + b64Enc(hmacSign(&r.secret, r.sigParts(enc, kind, ext)...)) + "/" + enc + "/" + string(kind) + ext
}

func (r *relay) isSignedURL(raw string, wantKind resourceKind) bool {
	_, ok := r.decodeSignedURL(raw, wantKind)
	return ok
}

func (r *relay) verifySignedParts(parts []string) (resourceKind, string, *url.URL, int, string) {
	kind, ext, ok := parseKindAndExt(parts[2])
	if !ok {
		return "", "", nil, http.StatusForbidden, "invalid media type"
	}
	if !verifyHMAC(&r.secret, parts[0], r.sigParts(parts[1], kind, ext)...) {
		return "", "", nil, http.StatusForbidden, "invalid media token"
	}
	decoded, err := b64Dec(parts[1])
	if err != nil {
		return "", "", nil, http.StatusBadRequest, "invalid media target"
	}
	u, err := remoteURL(string(decoded))
	if err != nil {
		return "", "", nil, http.StatusBadRequest, "invalid media target"
	}
	return kind, string(decoded), u, 0, ""
}

func (r *relay) decodeSignedURL(raw string, wantKind resourceKind) (string, bool) {
	if !strings.HasPrefix(raw, r.base+"/") {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(raw, r.base+"/"), "/")
	if len(parts) != 3 {
		return "", false
	}
	kind, target, _, status, _ := r.verifySignedParts(parts)
	return target, status == 0 && kind == wantKind
}

func (r *relay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !checkLoopbackRequest(w, req, r.base) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")
	var attempt playbackAttempt
	if len(parts) == 6 && parts[0] == "play" {
		if sID, e1 := strconv.ParseUint(parts[1], 10, 64); e1 == nil && sID != 0 {
			if lID, e2 := strconv.ParseUint(parts[2], 10, 64); e2 == nil && lID != 0 {
				attempt.session, attempt.load, parts = sID, lID, parts[3:]
			}
		}
	}
	if len(parts) != 3 {
		http.NotFound(w, req)
		return
	}
	kind, rawTarget, u, errStatus, errMsg := r.verifySignedParts(parts)
	if errStatus != 0 {
		http.Error(w, errMsg, errStatus)
		return
	}
	if (kind != resourceBinary && mergeDeliveryDirectives(u, req.URL.RawQuery) != nil) || (kind == resourceBinary && req.URL.RawQuery != "") {
		http.Error(w, "invalid HLS delivery directives", http.StatusBadRequest)
		return
	}
	attempt.target = rawTarget
	record := func(res PlaybackFallback) {
		if attempt.load != 0 && req.Context().Err() == nil {
			r.recordDiagnostic(attempt, req.Method, res)
		}
	}
	kind, resp, obs, err := r.open(req, u, kind, parts[1], attempt)
	defer obs.finish(resourceUnknown)
	fail := func(msg string, status int, diag string) {
		obs.finish(resourceUnknown)
		record(PlaybackFallback{Kind: diag})
		http.Error(w, msg, status)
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
		const maxPlaylist = 2 << 20
		if resp.StatusCode != http.StatusOK {
			fail("incomplete media playlist", http.StatusBadGateway, "network-error")
			return
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxPlaylist+1))
		data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
		if err != nil || req.Context().Err() != nil || len(data) > maxPlaylist || !validPlaylistText(data) {
			fail("invalid media playlist", http.StatusBadGateway, "network-error")
			return
		}
		if data, err = r.rewritePlaylist(data, resp.Request.URL); err != nil {
			fail("unsupported media playlist", http.StatusBadGateway, "hls")
			return
		}
		obs.finish(resourcePlaylist)
		record(PlaybackFallback{Kind: "hls"})
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
		http.ServeContent(w, req, "playlist.m3u8", time.Time{}, bytes.NewReader(data))
		return
	}
	if kind == resourceBinary {
		obs.acceptBinary(resp)
	}
	obs.finish(resourceUnknown)
	for _, k := range [11]string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified", "Icy-Metaint", "Icy-Name", "Icy-Genre", "Icy-Br", "Icy-Cover"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		record(PlaybackFallback{Kind: "http-error", Status: resp.StatusCode})
	} else if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
		mime := strings.ToLower(resp.Header.Get("Content-Type"))
		if (obs != nil && obs.nonMediaProbe != nil) || hasAnyPrefix(mime, "text/", "image/", "video/", "application/json", "application/xml") {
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
	dst := io.Writer(w)
	if resp.ContentLength < 0 {
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
			dst = flushingWriter{w, flusher}
		}
	}
	io.CopyBuffer(dst, resp.Body, *bufPtr)
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

type flushingWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func (f flushingWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		f.flusher.Flush()
	}
	return n, err
}

func (s *resourceType) observe(attempt *playbackAttempt) (resourceKind, *typeObservation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kind, o := s.kind, &typeObservation{state: s, revision: s.revision}
	if attempt != nil && s.nonMediaProbe != nil {
		if attempt.load != 0 && *attempt != *s.nonMediaProbe {
			kind = resourceUnknown
		} else {
			o.nonMediaProbe = s.nonMediaProbe
		}
	}
	o.binaryVerified = kind == resourceBinary
	return kind, o
}

func (o *typeObservation) publish(kind resourceKind) {
	if kind == resourceBinary {
		o.binaryVerified = true
	}
	o.state.mu.Lock()
	defer o.state.mu.Unlock()
	if o.revision == o.state.revision {
		o.state.kind, o.state.nonMediaProbe = kind, nil
		if kind == resourceBinary {
			o.state.nonMediaProbe = o.nonMediaProbe
		}
		o.state.revision++
		o.revision = o.state.revision
	}
}

func (o *typeObservation) finish(kind resourceKind) {
	if o != nil && !o.done {
		o.done = true
		o.publish(kind)
	}
}

func (o *typeObservation) acceptBinary(resp *http.Response) {
	if o != nil && (resp.StatusCode == http.StatusOK && cacheableBinaryResponse(resp) ||
		o.binaryVerified && (resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable)) {
		o.finish(resourceBinary)
	}
}

func (r *relay) resourceTypeFor(identity string) *resourceType {
	r.typesMu.Lock()
	defer r.typesMu.Unlock()
	if r.types == nil {
		r.types = make(map[string]*resourceType)
	}
	if state, ok := r.types[identity]; ok {
		return state
	}
	if len(r.types) >= classificationMaxEntries {
		clear(r.types)
	}
	state := &resourceType{probe: make(chan struct{}, 1), kind: resourceUnknown}
	r.types[identity] = state
	if len(r.types) > classificationWarningThreshold {
		r.typeWarning.Do(func() {
			log.Printf("media classification cache exceeded %d URLs; cache resets at %d entries", classificationWarningThreshold, classificationMaxEntries)
		})
	}
	return state
}

func (r *relay) request(req *http.Request, target *url.URL, kind resourceKind) (*http.Response, error) {
	method := req.Method
	if kind == resourcePlaylist {
		method = http.MethodGet
	}
	upstream, err := http.NewRequestWithContext(req.Context(), method, target.String(), nil)
	if err != nil {
		return nil, err
	}
	for _, k := range [3]string{"Range", "If-Range", "Accept"} {
		if (kind != resourcePlaylist || k == "Accept") && req.Header.Get(k) != "" {
			upstream.Header.Set(k, req.Header.Get(k))
		}
	}
	if !playlistURL(target) && req.Header.Get("Icy-MetaData") == "1" && req.Header.Get("X-Radio-Inline-Icy") == "1" {
		upstream.Header.Set("Icy-MetaData", "1")
	}
	upstream.Header.Set("User-Agent", buildinfo.UserAgent())
	upstream.Header.Set("Accept-Encoding", "identity")
	resp, err := r.client.Do(upstream)
	if err != nil || resp.StatusCode != http.StatusPartialContent || upstream.Header.Get("Range") != "" {
		return resp, err
	}
	cr, ok := media.ParseContentRange(resp.Header.Get("Content-Range"))
	if !ok || cr.Start != 0 || cr.End != cr.Total-1 || cr.Total != resp.ContentLength || len(resp.Header.Values("Content-Range")) != 1 {
		resp.Body.Close()
		return nil, errors.New("incomplete unsolicited partial response")
	}
	resp.StatusCode, resp.Status = http.StatusOK, "200 OK"
	resp.Header.Del("Content-Range")
	return resp, nil
}

func (r *relay) open(req *http.Request, target *url.URL, kind resourceKind, identity string, attempt playbackAttempt) (resourceKind, *http.Response, *typeObservation, error) {
	if kind != resourceUnknown {
		resp, err := r.request(req, target, kind)
		return kind, resp, nil, err
	}
	state := r.resourceTypeFor(identity)
	if kind, obs := state.observe(&attempt); kind != resourceUnknown {
		return r.requestDetected(req, target, kind, obs)
	}
	deadline, wait := time.Now().Add(r.probeTimeout), time.NewTimer(r.probeTimeout)
	defer wait.Stop()
	select {
	case state.probe <- struct{}{}:
	case <-req.Context().Done():
		return resourceUnknown, nil, nil, req.Context().Err()
	case <-wait.C:
		return resourceUnknown, nil, nil, errProbeTimeout
	}
	kind, obs := state.observe(&attempt)
	if kind != resourceUnknown {
		<-state.probe
		return r.requestDetected(req, target, kind, obs)
	}
	kind, resp, err := r.probe(req, target, time.Until(deadline))
	if err == nil && kind == resourceBinary {
		if !probedAudio(resp) {
			obs.nonMediaProbe = &attempt
		}
		if cacheableBinaryResponse(resp) {
			obs.publish(resourceBinary)
		}
	}
	<-state.probe
	if err == nil && kind == resourceBinary && req.Method == http.MethodGet && req.Header.Get("Range") != "" {
		resp.Body.Close()
		return r.requestDetected(req, target, kind, obs)
	}
	return kind, resp, obs, err
}

func (r *relay) requestDetected(req *http.Request, target *url.URL, kind resourceKind, obs *typeObservation) (resourceKind, *http.Response, *typeObservation, error) {
	resp, err := r.request(req, target, kind)
	if err != nil || kind != resourceBinary || !playlistResponse(resp) ||
		((resp.StatusCode < 200 || resp.StatusCode >= 300) && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable) {
		return kind, resp, obs, err
	}
	if req.Method == http.MethodHead || resp.StatusCode == http.StatusPartialContent || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		resp.Body.Close()
		resp, err = r.request(req, target, resourcePlaylist)
	}
	return resourcePlaylist, resp, obs, err
}

func (r *relay) probe(req *http.Request, target *url.URL, timeout time.Duration) (resourceKind, *http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	expired := make(chan struct{})
	timer := time.AfterFunc(timeout, func() { cancel(); close(expired) })
	stop := func() {
		if !timer.Stop() {
			<-expired
		}
	}
	probeErr := func(err error) (resourceKind, *http.Response, error) {
		stop()
		if req.Context().Err() == nil && ctx.Err() != nil {
			err = errProbeTimeout
		}
		cancel()
		return resourceUnknown, nil, err
	}
	resp, err := r.request(req.WithContext(ctx), target, resourcePlaylist)
	if err != nil {
		return probeErr(err)
	}
	body, kind := bufio.NewReader(resp.Body), resourceUnknown
	if resp.StatusCode == http.StatusOK {
		kind = resourcePlaylist
		if !playlistResponse(resp) {
			prefix, peekErr := body.Peek(7)
			if peekErr == nil || peekErr == io.EOF {
				if bytes.HasPrefix(prefix, []byte{0xef, 0xbb, 0xbf}) {
					prefix, peekErr = body.Peek(10)
					prefix = prefix[3:]
				} else if body.Buffered() == 7 && string(prefix[4:]) == "fty" && needsAudioHeader(responseMIME(resp)) {
					prefix, peekErr = body.Peek(8)
				}
			}
			if peekErr != nil && peekErr != io.EOF {
				resp.Body.Close()
				return probeErr(peekErr)
			}
			if !strings.HasPrefix(string(prefix), "#EXTM3U") {
				kind = resourceBinary
			}
		}
	}
	stop()
	if ctx.Err() != nil {
		resp.Body.Close()
		return probeErr(ctx.Err())
	}
	prefix, _ := body.Peek(body.Buffered())
	resp.Body = &probeBody{body, resp.Body, cancel, prefix}
	return kind, resp, nil
}

type probeBody struct {
	io.Reader
	io.Closer
	cancel context.CancelFunc
	prefix []byte
}

func (b *probeBody) Close() error { b.cancel(); return b.Closer.Close() }

func responseMIME(resp *http.Response) string {
	mime, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	return strings.ToLower(strings.TrimSpace(mime))
}
func playlistURL(u *url.URL) bool {
	p := strings.ToLower(u.Path)
	return strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".m3u")
}
func playlistResponse(resp *http.Response) bool {
	return strings.Contains(responseMIME(resp), "mpegurl") || playlistURL(resp.Request.URL)
}
func needsAudioHeader(m string) bool {
	return m == "" || m == "binary/octet-stream" || m == "application/octet-stream"
}

func errorPagePrefix(prefix []byte) bool {
	head := bytes.TrimSpace(bytes.TrimPrefix(prefix, []byte{0xef, 0xbb, 0xbf}))
	if len(head) == 0 || media.LooksLikeErrorMarkup(head) || bytes.HasPrefix(head, []byte("#EXTM3U")) {
		return true
	}
	if len(head) < 2 || (head[0] != '{' && head[0] != '[') {
		return false
	}
	for len(head) > 0 && utf8.FullRune(head) {
		ch, sz := utf8.DecodeRune(head)
		if (ch == utf8.RuneError && sz == 1) || (ch < 0x20 && ch != '\n' && ch != '\r' && ch != '\t') {
			return false
		}
		head = head[sz:]
	}
	return true
}

func probedAudio(resp *http.Response) bool {
	body, ok := resp.Body.(*probeBody)
	if !ok || errorPagePrefix(body.prefix) {
		return false
	}
	if m := responseMIME(resp); needsAudioHeader(m) {
		return media.LooksLikeAudioHeader(body.prefix)
	} else {
		return m == "application/ogg" || m == "application/mp4" || strings.HasPrefix(m, "audio/") && !strings.Contains(m, "mpegurl")
	}
}

func cacheableBinaryResponse(resp *http.Response) bool {
	if body, ok := resp.Body.(*probeBody); ok && errorPagePrefix(body.prefix) {
		return false
	}
	m := responseMIME(resp)
	return m == "application/octet-stream" || m == "binary/octet-stream" || m == "application/ogg" || m == "application/mp4" || hasAnyPrefix(m, "audio/", "video/", "image/")
}

func usableMediaResponse(resp *http.Response, mime string) bool {
	if resp.ContentLength == 0 {
		return false
	}
	if resp.StatusCode == http.StatusOK || strings.HasPrefix(mime, "multipart/byteranges") {
		return true
	}
	cr, ok := media.ParseContentRange(resp.Header.Get("Content-Range"))
	return ok && (resp.ContentLength < 0 || cr.End-cr.Start+1 == resp.ContentLength)
}

func rewriteTagURIAttributes(line string, rewrite func(string) string) (string, error) {
	colon := strings.IndexByte(line, ':')
	if colon < 0 || strings.TrimSpace(line[:colon]) == "#EXTINF" || !strings.Contains(line[colon+1:], "URI=") {
		return line, nil
	}
	var out strings.Builder
	out.Grow(len(line) + 64)
	out.WriteString(line[:colon+1])
	for rest := line[colon+1:]; rest != ""; {
		trimmed := strings.TrimLeft(rest, ", \t")
		out.WriteString(rest[:len(rest)-len(trimmed)])
		if rest = trimmed; rest == "" {
			break
		}
		end := strings.IndexAny(rest, "=,")
		if end < 0 || rest[end] != '=' {
			if end < 0 {
				out.WriteString(rest)
				break
			}
			out.WriteString(rest[:end])
			rest = rest[end:]
			continue
		}
		key, after := rest[:end], rest[end+1:]
		isURI := strings.HasSuffix(key, "URI") && key != "" && strings.IndexFunc(key, func(r rune) bool { return !((r >= 'A' && r <= 'Z') || r == '-') }) < 0
		if strings.HasPrefix(after, `"`) {
			val, tail, ok := strings.Cut(after[1:], `"`)
			if !ok {
				if isURI {
					return "", errors.New("malformed playlist URI")
				}
				out.WriteString(key + "=" + after)
				break
			}
			if isURI {
				val = rewrite(val)
			}
			out.WriteString(key + `="` + val + `"`)
			rest = tail
		} else {
			if isURI {
				return "", errors.New("malformed playlist URI")
			}
			val, tail, found := strings.Cut(after, ",")
			out.WriteString(key + "=" + val)
			if !found {
				break
			}
			rest = "," + tail
		}
	}
	return out.String(), nil
}

func validPlaylistText(data []byte) bool {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	header, _, _ := bytes.Cut(data, []byte{'\n'})
	if !utf8.Valid(data) || !bytes.Equal(bytes.TrimSuffix(header, []byte{'\r'}), []byte("#EXTM3U")) {
		return false
	}
	for i, c := range string(data) {
		if (c == '\r' && (i+1 == len(data) || data[i+1] != '\n')) || (c != '\r' && (c < 0x20 && c != '\n' && c != '\t' || c >= 0x7f && c <= 0x9f)) {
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
		if u, err := url.Parse(ref); err != nil || strings.Contains(ref, "{$") {
			rewriteErr = errors.New("unsupported playlist reference")
			return ""
		} else if res := r.typedURL(base.ResolveReference(u).String(), kind); res == "" {
			rewriteErr = errors.New("unsupported playlist protocol")
			return ""
		} else {
			return res
		}
	}
	lines, variant := strings.Split(string(data), "\n"), false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#EXT-X-CONTENT-STEERING:") {
			return nil, errors.New("unsupported content steering")
		}
		if trimmed != "" && trimmed[0] != '#' {
			kind := resourceBinary
			if variant {
				kind = resourcePlaylist
			}
			lines[i], variant = rewrite(trimmed, kind), false
			continue
		}
		tag, _, _ := strings.Cut(trimmed, ":")
		if tag == "#EXT-X-STREAM-INF" {
			variant = true
		}
		kind := hlsTagKind[tag]
		if kind == "" {
			kind = resourceUnknown
		}
		var err error
		if lines[i], err = rewriteTagURIAttributes(line, func(ref string) string { return rewrite(ref, kind) }); err != nil {
			return nil, err
		}
	}
	return []byte(strings.Join(lines, "\n")), rewriteErr
}

func mergeDeliveryDirectives(target *url.URL, rawQuery string) error {
	if rawQuery == "" {
		return nil
	}
	invalid := errors.New("invalid HLS delivery directives")
	added, err := url.ParseQuery(rawQuery)
	if err != nil {
		return invalid
	}
	seqOK := func(v string) bool {
		_, err := strconv.ParseUint(v, 10, 64)
		return err == nil && v != "" && strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' }) < 0
	}
	for k, vals := range added {
		if len(vals) != 1 || ((k == "_HLS_msn" || k == "_HLS_part") && !seqOK(vals[0])) ||
			(k == "_HLS_skip" && vals[0] != "YES" && vals[0] != "v2") ||
			(k != "_HLS_msn" && k != "_HLS_part" && k != "_HLS_skip") {
			return invalid
		}
	}
	if added.Has("_HLS_part") {
		msn := added.Get("_HLS_msn")
		if !added.Has("_HLS_msn") {
			msn = target.Query().Get("_HLS_msn")
		}
		if !seqOK(msn) {
			return invalid
		}
	}
	var fields []string
	if target.RawQuery != "" {
		for field := range strings.SplitSeq(target.RawQuery, "&") {
			key, _, _ := strings.Cut(field, "=")
			if key, _ = url.QueryUnescape(key); !added.Has(key) {
				fields = append(fields, field)
			}
		}
	}
	if enc := added.Encode(); enc != "" {
		fields = append(fields, enc)
	}
	target.RawQuery = strings.Join(fields, "&")
	return nil
}
