package playlist

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
	"radio-desktop/internal/network"
)

const (
	MaxRedirects          = 5
	DefaultFetchTimeout   = 20 * time.Second
	responseHeaderTimeout = 15 * time.Second
	MaxPlaylistBytes      = 4 << 20
	MaxPlaylistEntries    = 5000
	MaxURLBytes           = 8192
)

var (
	ErrInvalidURL      = errors.New("playlist: invalid URL")
	ErrNotM3U          = errors.New("playlist: not an extended M3U playlist")
	ErrHLSPlaylist     = errors.New("playlist: single-station HLS playlist")
	ErrEmptyPlaylist   = errors.New("playlist: no playable stations found")
	ErrTooLarge        = errors.New("playlist: response exceeds size limit")
	ErrTooManyEntries  = errors.New("playlist: station count exceeds limit")
	ErrTooManyRedirect = errors.New("playlist: too many redirects")
	ErrRedirectBlocked = errors.New("playlist: redirect to private or loopback address blocked")
	hlsMediaTags       = map[string]bool{
		"#EXT-X-TARGETDURATION": true, "#EXT-X-MEDIA-SEQUENCE": true, "#EXT-X-STREAM-INF": true,
		"#EXT-X-I-FRAME-STREAM-INF": true, "#EXT-X-PLAYLIST-TYPE": true, "#EXT-X-ENDLIST": true,
		"#EXT-X-MAP": true, "#EXT-X-BYTERANGE": true, "#EXT-X-PART": true,
		"#EXT-X-SERVER-CONTROL": true, "#EXT-X-INDEPENDENT-SEGMENTS": true, "#EXT-X-VERSION": true,
	}
)

type Fetcher struct {
	transport *http.Transport
	userAgent string
	timeout   time.Duration
	lookup    func(ctx context.Context, network, host string) ([]netip.Addr, error)
}

func NewFetcher(base *http.Transport) *Fetcher {
	tr := &http.Transport{}
	if base != nil {
		tr = base.Clone()
	} else if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	}
	tr.ResponseHeaderTimeout = responseHeaderTimeout
	return &Fetcher{tr, buildinfo.UserAgent(), DefaultFetchTimeout, net.DefaultResolver.LookupNetIP}
}

func ValidatePlaylistURL(raw string) (string, *url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if trimmed == "" || len(trimmed) > MaxURLBytes || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", nil, ErrInvalidURL
	}
	return trimmed, u, nil
}

func (f *Fetcher) Fetch(ctx context.Context, rawURL string) ([]model.Station, error) {
	trimmed, initialURL, err := ValidatePlaylistURL(rawURL)
	if err != nil {
		return nil, err
	}
	fetchCtx := ctx
	if f.timeout > 0 {
		var cancel context.CancelFunc
		fetchCtx, cancel = context.WithTimeout(ctx, f.timeout)
		defer cancel()
	}
	initialClass := f.classifyTarget(fetchCtx, initialURL)
	client := &http.Client{
		Transport: f.transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= MaxRedirects {
				return ErrTooManyRedirect
			}
			if req.URL == nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || req.URL.Hostname() == "" {
				return ErrInvalidURL
			}
			hopClass := f.classifyTarget(req.Context(), req.URL)
			if (initialClass == network.IPPublic && hopClass != network.IPPublic) || (initialClass != network.IPLoopback && hopClass == network.IPLoopback) {
				return ErrRedirectBlocked
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, trimmed, nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("User-Agent", f.userAgent)
	req.Header.Set("Accept", "audio/x-mpegurl, application/vnd.apple.mpegurl, text/plain;q=0.9, */*;q=0.1")
	resp, err := client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && (errors.Is(urlErr.Err, ErrRedirectBlocked) || errors.Is(urlErr.Err, ErrTooManyRedirect) || errors.Is(urlErr.Err, ErrInvalidURL)) {
			return nil, urlErr.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxPlaylistBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxPlaylistBytes {
		return nil, ErrTooLarge
	}
	base := initialURL
	if resp.Request != nil && resp.Request.URL != nil {
		base = resp.Request.URL
	}
	return ParseM3U(data, base)
}

func (f *Fetcher) classifyTarget(ctx context.Context, u *url.URL) network.IPClass {
	host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return network.IPLoopback
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return network.ClassifyIP(ip)
	}
	if strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return network.IPPrivate
	}
	if f.lookup == nil {
		return network.IPPublic
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := f.lookup(lookupCtx, "ip", host)
	if err != nil || len(ips) == 0 {
		return network.IPPublic
	}
	worst := network.IPPublic
	for _, ip := range ips {
		switch network.ClassifyIP(ip) {
		case network.IPLoopback:
			return network.IPLoopback
		case network.IPPrivate:
			worst = network.IPPrivate
		}
	}
	return worst
}

type extInfMeta struct {
	hasExtInf                           bool
	title, tvgID, tvgName, tvgLogo, grp string
}

func ParseM3U(data []byte, baseURL *url.URL) ([]model.Station, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if len(data) == 0 || !utf8.Valid(data) {
		return nil, ErrNotM3U
	}
	type dedupeKey struct{ tvgID, url, group, name, favicon string }
	var (
		headerSeen bool
		stations   []model.Station
		pending    extInfMeta
		seen       = make(map[dedupeKey]struct{})
	)
	for raw := range strings.SplitSeq(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if !headerSeen {
			if len(line) < 7 || !strings.EqualFold(line[:7], "#EXTM3U") || (len(line) > 7 && line[7] != ' ' && line[7] != '\t') {
				return nil, ErrNotM3U
			}
			headerSeen = true
			continue
		}
		if line[0] == '#' {
			if tag, _, _ := strings.Cut(line, ":"); hlsMediaTags[tag] {
				return nil, ErrHLSPlaylist
			}
			if len(line) >= 8 && strings.EqualFold(line[:8], "#EXTINF:") {
				prevGrp := pending.grp
				pending = parseExtInf(line[8:])
				pending.hasExtInf = true
				if pending.grp == "" {
					pending.grp = prevGrp
				}
			} else if len(line) >= 8 && strings.EqualFold(line[:8], "#EXTGRP:") {
				if grp := strings.TrimSpace(line[8:]); grp != "" {
					pending.grp = grp
				}
			}
			continue
		}
		meta := pending
		pending = extInfMeta{}
		streamURL, ok := resolvePlaylistURL(line, baseURL, !meta.hasExtInf)
		if !ok {
			continue
		}
		name := strings.TrimSpace(meta.title)
		if name == "" {
			name = strings.TrimSpace(meta.tvgName)
		}
		if name == "" {
			name = fallbackStationName(streamURL)
		}
		logo, _ := resolvePlaylistURL(meta.tvgLogo, baseURL, false)
		group, tvgID := strings.TrimSpace(meta.grp), strings.TrimSpace(meta.tvgID)
		key := dedupeKey{tvgID, streamURL, group, name, logo}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		if len(stations) >= MaxPlaylistEntries {
			return nil, ErrTooManyEntries
		}
		var hls uint8
		if u, err := url.Parse(streamURL); err == nil && strings.HasSuffix(strings.ToLower(u.Path), ".m3u8") {
			hls = 1
		}
		st := model.Station{Name: name, URL: streamURL, Favicon: logo, Tags: group, HLS: hls, SourceOrder: len(stations) + 1, SourceTvgID: tvgID, SourceGroup: group}
		st.TagsList = st.TagList()
		stations = append(stations, st)
	}
	if !headerSeen {
		return nil, ErrNotM3U
	}
	if len(stations) == 0 {
		return nil, ErrEmptyPlaylist
	}
	return stations, nil
}

func SuggestedName(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "M3U Playlist"
	}
	if base := path.Base(u.Path); base != "" && base != "/" && base != "." {
		trimmed := strings.TrimSuffix(base, path.Ext(base))
		if decoded, err := url.PathUnescape(trimmed); err == nil && strings.TrimSpace(decoded) != "" {
			return strings.TrimSpace(decoded)
		}
		if s := strings.TrimSpace(trimmed); s != "" {
			return s
		}
	}
	if host := strings.TrimSpace(u.Hostname()); host != "" {
		return host
	}
	return "M3U Playlist"
}

func parseExtInf(rest string) extInfMeta {
	inQuotes, commaIdx := false, -1
	for i := range len(rest) {
		if rest[i] == '"' {
			inQuotes = !inQuotes
		} else if rest[i] == ',' && !inQuotes {
			commaIdx = i
			break
		}
	}
	attrPart, out := rest, extInfMeta{}
	if commaIdx >= 0 {
		attrPart, out.title = rest[:commaIdx], strings.TrimSpace(rest[commaIdx+1:])
	}
	s := strings.TrimLeft(attrPart, " \t")
	if idx := strings.IndexAny(s, " \t"); idx < 0 {
		return out
	} else {
		s = s[idx:]
	}
	for s = strings.TrimLeft(s, " \t"); s != ""; s = strings.TrimLeft(s, " \t") {
		end := strings.IndexAny(s, "= \t")
		if end < 0 {
			break
		}
		key := strings.ToLower(s[:end])
		if s[end] != '=' {
			s = s[end:]
			continue
		}
		s = s[end+1:]
		var val string
		if strings.HasPrefix(s, `"`) {
			val, s, _ = strings.Cut(s[1:], `"`)
		} else if sp := strings.IndexAny(s, " \t"); sp >= 0 {
			val, s = s[:sp], s[sp:]
		} else {
			val, s = s, ""
		}
		switch key {
		case "tvg-id":
			out.tvgID = strings.TrimSpace(val)
		case "tvg-name":
			out.tvgName = strings.TrimSpace(val)
		case "tvg-logo":
			out.tvgLogo = strings.TrimSpace(val)
		case "group-title":
			out.grp = strings.TrimSpace(val)
		}
	}
	return out
}

func resolvePlaylistURL(raw string, baseURL *url.URL, rejectBareRelative bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxURLBytes || strings.IndexFunc(raw, func(r rune) bool { return r <= 0x20 || r == 0x7f || strings.ContainsRune("<>\"{}|\\^`", r) }) >= 0 {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if !u.IsAbs() {
		if baseURL == nil || (rejectBareRelative && !strings.ContainsAny(raw, "/.")) {
			return "", false
		}
		u = baseURL.ResolveReference(u)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", false
	}
	out := u.String()
	return out, len(out) <= MaxURLBytes
}

func fallbackStationName(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	if base := path.Base(u.Path); base != "" && base != "/" && base != "." {
		return base
	}
	if host := u.Hostname(); host != "" {
		return host
	}
	return rawURL
}

type MatchResult struct {
	Upserts         []model.Station
	DeactivateUUIDs []string
}

func uniqueKeyMap(stations []model.Station, matched []bool, key func(model.Station) string) map[string]int {
	counts, idx := make(map[string]int, len(stations)), make(map[string]int, len(stations))
	for i, st := range stations {
		if !matched[i] {
			if k := key(st); k != "" {
				counts[k]++
				idx[k] = i
			}
		}
	}
	for k, c := range counts {
		if c != 1 {
			delete(idx, k)
		}
	}
	return idx
}

func MatchSourceStations(sourceID string, existing, incoming []model.Station, newUUID func() (string, error)) (MatchResult, error) {
	if newUUID == nil {
		newUUID = model.NewSubscriptionUUID
	}
	matchedOld, matchedNew := make([]bool, len(existing)), make([]bool, len(incoming))
	resolvedUUID, matchedOldIdx := make([]string, len(incoming)), make([]int, len(incoming))
	for i := range matchedOldIdx {
		matchedOldIdx[i] = -1
	}
	matchRound := func(key func(model.Station) string, checkIDConflict bool) {
		oldIdx, newIdx := uniqueKeyMap(existing, matchedOld, key), uniqueKeyMap(incoming, matchedNew, key)
		for k, oi := range oldIdx {
			ni, ok := newIdx[k]
			if !ok {
				continue
			}
			a, b := existing[oi].SourceTvgID, incoming[ni].SourceTvgID
			if checkIDConflict && a != "" && b != "" && a != b {
				continue
			}
			matchedOld[oi], matchedNew[ni], resolvedUUID[ni], matchedOldIdx[ni] = true, true, existing[oi].StationUUID, oi
		}
	}
	matchRound(func(st model.Station) string { return st.SourceTvgID }, false)
	matchRound(func(st model.Station) string { return st.URL }, true)
	matchRound(func(st model.Station) string {
		if st.Name == "" {
			return ""
		}
		return st.SourceGroup + "\x00" + st.Name
	}, true)

	upserts := make([]model.Station, len(incoming))
	for i, st := range incoming {
		uuid := resolvedUUID[i]
		if uuid == "" {
			var err error
			if uuid, err = newUUID(); err != nil {
				return MatchResult{}, err
			}
		} else if st.SourceTvgID == "" && matchedOldIdx[i] >= 0 && existing[matchedOldIdx[i]].SourceTvgID != "" {
			st.SourceTvgID = existing[matchedOldIdx[i]].SourceTvgID
		}
		st.StationUUID, st.SourceID, st.SourceOrder, st.Custom, st.Inactive, st.TagsList = uuid, sourceID, i+1, false, false, st.TagList()
		upserts[i] = st
	}
	var deactivate []string
	for i, st := range existing {
		if !matchedOld[i] && !st.Inactive {
			deactivate = append(deactivate, st.StationUUID)
		}
	}
	return MatchResult{upserts, deactivate}, nil
}
