package network

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"radio-desktop/internal/media"
)

// PlaybackFallback is ephemeral. Only a verified audio response carries a URL.
type PlaybackFallback struct {
	Kind     string `json:"kind"`
	Status   int    `json:"status,omitempty"`
	RelayURL string `json:"relayUrl,omitempty"`
}

// Match our own listeners, not arbitrary LAN or loopback stations.
func (s *Session) ownListenerLocked(u *url.URL) bool {
	base := "http://" + u.Host
	return s.local != nil && base == s.local.base ||
		s.relay != nil && base == s.relay.base ||
		s.fallbackRelay != nil && base == s.fallbackRelay.base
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

// RelayStreamURL returns a loopback relay URL for raw in every proxy mode
// (including auto) so external media processes such as FFmpeg inherit the
// application's exact HTTP transport, proxy, and redirect policy.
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

// ResolvePlaybackFallback uses the same client, redirect policy and prefix
// probe as the relay. Always inspect a fresh response for this playback:
// a previous binary classification alone does not establish audio or status.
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
	stop := context.AfterFunc(s.lifetime, cancel)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return failed
	}
	identity := base64.RawURLEncoding.EncodeToString([]byte(raw))
	state := r.resourceTypeFor(identity)
	select {
	case state.probe <- struct{}{}:
		defer func() { <-state.probe }()
	case <-ctx.Done():
		return failed
	}
	_, obs := state.observe(nil) // This RPC always probes a fresh response.
	defer obs.finish(resourceUnknown)
	kind, resp, err := r.probe(req, target, r.probeTimeout)
	if err != nil {
		return failed
	}
	defer resp.Body.Close()
	if ctx.Err() != nil {
		return failed
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return PlaybackFallback{Kind: "http-error", Status: resp.StatusCode}
	}
	if kind == resourcePlaylist {
		// Only ServeHTTP can commit a playlist after validating and rewriting it.
		return PlaybackFallback{Kind: "hls"}
	}
	if kind != resourceBinary || !probedAudio(resp) {
		return PlaybackFallback{Kind: "non-media"}
	}
	obs.finish(resourceBinary)
	return PlaybackFallback{Kind: "media", RelayURL: r.typedURL(raw, resourceUnknown)}
}

func errorPagePrefix(prefix []byte) bool {
	head := bytes.TrimSpace(bytes.TrimPrefix(prefix, []byte{0xef, 0xbb, 0xbf}))
	if len(head) == 0 || media.LooksLikeErrorMarkup(head) || bytes.HasPrefix(head, []byte("#EXTM3U")) {
		return true
	}
	// Raw audio can start mid-frame with any byte. Reject a JSON opener
	// only with a text prefix, allowing the peek to split a UTF-8 rune.
	if len(head) < 2 || (head[0] != '{' && head[0] != '[') {
		return false
	}
	for len(head) > 0 && utf8.FullRune(head) {
		ch, size := utf8.DecodeRune(head)
		if (ch == utf8.RuneError && size == 1) || (ch < 0x20 && ch != '\n' && ch != '\r' && ch != '\t') {
			return false
		}
		head = head[size:]
	}
	return true
}

func needsAudioHeader(mime string) bool {
	return mime == "" || mime == "binary/octet-stream" || mime == "application/octet-stream"
}

func probedAudio(resp *http.Response) bool {
	body, ok := resp.Body.(*probeBody)
	if !ok || errorPagePrefix(body.prefix) {
		return false
	}
	mime := responseMIME(resp)
	if needsAudioHeader(mime) {
		return media.LooksLikeAudioHeader(body.prefix)
	}
	return mime == "application/ogg" || mime == "application/mp4" ||
		strings.HasPrefix(mime, "audio/") && !strings.Contains(mime, "mpegurl")
}

// A local path prefix correlates WebView errors with one native audio load.
// It never enters the signed target, upstream query or classification key.
type playbackAttempt struct {
	session, load uint64
	target        string
}

// Judge success from headers without delaying or consuming a streaming GET.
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

type relayDiagnostic struct {
	result  PlaybackFallback
	fromGET bool
}

// HEAD failures are provisional. Remember even an empty GET result so a
// concurrent HEAD finishing later cannot resurrect a cleared diagnostic.
// A successful range must not erase another range's actual GET failure.
func (r *relay) recordDiagnostic(attempt playbackAttempt, method string, result PlaybackFallback) {
	fromGET := method == http.MethodGet
	if !fromGET && result.Kind != "http-error" && result.Kind != "hls" {
		return
	}
	r.failuresMu.Lock()
	defer r.failuresMu.Unlock()
	prev, exists := r.failures[attempt]
	if prev.fromGET && (!fromGET || result.Kind == "") {
		return
	}
	if r.failures == nil {
		r.failures = make(map[playbackAttempt]relayDiagnostic)
	}
	if !exists && len(r.failures) >= 16 {
		clear(r.failures)
	}
	r.failures[attempt] = relayDiagnostic{result: result, fromGET: fromGET}
}

// RelayFailure only looks up observations from the specified load. Missing
// data leaves the native error intact, with no extra request to the CDN.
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
