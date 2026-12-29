// Package playlist fetches, validates, parses, and matches remote extended M3U
// radio station playlists.
package playlist

import (
	"bytes"
	"errors"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"radio-desktop/internal/model"
)

const (
	MaxPlaylistBytes   = 4 << 20 // 4 MiB
	MaxPlaylistEntries = 5000
	MaxURLBytes        = 8192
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
)

// ParseM3U parses an extended M3U playlist by content (regardless of URL extension)
// into ordered station entries. Single-station HLS manifests are rejected with
// ErrHLSPlaylist.
func ParseM3U(data []byte, baseURL *url.URL) ([]model.Station, error) {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	if len(data) == 0 || !utf8.Valid(data) {
		return nil, ErrNotM3U
	}

	type pendingMeta struct {
		hasExtInf bool
		title     string
		tvgID     string
		tvgName   string
		tvgLogo   string
		group     string
	}
	type dedupeKey struct {
		tvgID, url, group, name, favicon string
	}

	var (
		headerSeen bool
		stations   []model.Station
		pending    pendingMeta
		seen       = make(map[dedupeKey]struct{})
		text       = string(data)
	)

	for rest := text; len(rest) > 0; {
		var raw string
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			raw, rest = rest[:nl], rest[nl+1:]
		} else {
			raw, rest = rest, ""
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if !headerSeen {
			if !isExtM3UHeader(line) {
				return nil, ErrNotM3U
			}
			headerSeen = true
			continue
		}
		if line[0] == '#' {
			if isHLSMediaTag(line) {
				return nil, ErrHLSPlaylist
			}
			if tail, ok := cutTagPrefix(line, "#EXTINF:"); ok {
				meta := parseExtInf(tail)
				pending.hasExtInf = true
				pending.title = meta.title
				pending.tvgID = meta.tvgID
				pending.tvgName = meta.tvgName
				pending.tvgLogo = meta.tvgLogo
				if meta.group != "" {
					pending.group = meta.group
				}
			} else if tail, ok := cutTagPrefix(line, "#EXTGRP:"); ok {
				if grp := strings.TrimSpace(tail); grp != "" {
					pending.group = grp
				}
			}
			continue
		}

		meta := pending
		pending = pendingMeta{}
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
		group := strings.TrimSpace(meta.group)
		tvgID := strings.TrimSpace(meta.tvgID)

		key := dedupeKey{tvgID: tvgID, url: streamURL, group: group, name: name, favicon: logo}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		if len(stations) >= MaxPlaylistEntries {
			return nil, ErrTooManyEntries
		}

		st := model.Station{
			Name:        name,
			URL:         streamURL,
			Favicon:     logo,
			Tags:        group,
			HLS:         hlsFlag(streamURL),
			SourceOrder: len(stations) + 1,
			SourceTvgID: tvgID,
			SourceGroup: group,
		}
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

// SuggestedName derives a readable default name for a playlist URL.
func SuggestedName(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "M3U Playlist"
	}
	base := path.Base(u.Path)
	if base != "" && base != "/" && base != "." {
		ext := path.Ext(base)
		trimmed := strings.TrimSuffix(base, ext)
		if decoded, err := url.PathUnescape(trimmed); err == nil && strings.TrimSpace(decoded) != "" {
			return strings.TrimSpace(decoded)
		}
		if strings.TrimSpace(trimmed) != "" {
			return strings.TrimSpace(trimmed)
		}
	}
	if host := strings.TrimSpace(u.Hostname()); host != "" {
		return host
	}
	return "M3U Playlist"
}

func isExtM3UHeader(line string) bool {
	if len(line) < len("#EXTM3U") || !strings.EqualFold(line[:len("#EXTM3U")], "#EXTM3U") {
		return false
	}
	if len(line) == len("#EXTM3U") {
		return true
	}
	c := line[len("#EXTM3U")]
	return c == ' ' || c == '\t'
}

func isHLSMediaTag(line string) bool {
	if !strings.HasPrefix(line, "#EXT-X-") {
		return false
	}
	tag, _, _ := strings.Cut(line, ":")
	switch tag {
	case "#EXT-X-TARGETDURATION",
		"#EXT-X-MEDIA-SEQUENCE",
		"#EXT-X-STREAM-INF",
		"#EXT-X-I-FRAME-STREAM-INF",
		"#EXT-X-PLAYLIST-TYPE",
		"#EXT-X-ENDLIST",
		"#EXT-X-MAP",
		"#EXT-X-BYTERANGE",
		"#EXT-X-PART",
		"#EXT-X-SERVER-CONTROL",
		"#EXT-X-INDEPENDENT-SEGMENTS",
		"#EXT-X-VERSION":
		return true
	}
	return false
}

func cutTagPrefix(line, prefix string) (string, bool) {
	if len(line) < len(prefix) || !strings.EqualFold(line[:len(prefix)], prefix) {
		return "", false
	}
	return line[len(prefix):], true
}

type extInfMeta struct {
	title   string
	tvgID   string
	tvgName string
	tvgLogo string
	group   string
}

// parseExtInf parses the part after "#EXTINF:" respecting quoted attribute values
// that may contain commas.
func parseExtInf(rest string) extInfMeta {
	inQuotes := false
	commaIdx := -1
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case '"':
			inQuotes = !inQuotes
		case ',':
			if !inQuotes {
				commaIdx = i
			}
		}
		if commaIdx >= 0 {
			break
		}
	}

	var attrPart, title string
	if commaIdx >= 0 {
		attrPart = rest[:commaIdx]
		title = strings.TrimSpace(rest[commaIdx+1:])
	} else {
		attrPart = rest
	}

	var out extInfMeta
	out.title = title

	// Skip duration token at start of attrPart (e.g. "-1" or "0").
	i := 0
	for i < len(attrPart) && (attrPart[i] == ' ' || attrPart[i] == '\t') {
		i++
	}
	for i < len(attrPart) && attrPart[i] != ' ' && attrPart[i] != '\t' {
		i++
	}

	for i < len(attrPart) {
		for i < len(attrPart) && (attrPart[i] == ' ' || attrPart[i] == '\t') {
			i++
		}
		if i >= len(attrPart) {
			break
		}
		keyStart := i
		for i < len(attrPart) && attrPart[i] != '=' && attrPart[i] != ' ' && attrPart[i] != '\t' {
			i++
		}
		key := strings.ToLower(strings.TrimSpace(attrPart[keyStart:i]))
		if i >= len(attrPart) || attrPart[i] != '=' {
			continue
		}
		i++ // consume '='
		var val string
		if i < len(attrPart) && attrPart[i] == '"' {
			i++ // opening quote
			valStart := i
			for i < len(attrPart) && attrPart[i] != '"' {
				i++
			}
			val = attrPart[valStart:i]
			if i < len(attrPart) && attrPart[i] == '"' {
				i++
			}
		} else {
			valStart := i
			for i < len(attrPart) && attrPart[i] != ' ' && attrPart[i] != '\t' {
				i++
			}
			val = attrPart[valStart:i]
		}

		switch key {
		case "tvg-id":
			out.tvgID = strings.TrimSpace(val)
		case "tvg-name":
			out.tvgName = strings.TrimSpace(val)
		case "tvg-logo":
			out.tvgLogo = strings.TrimSpace(val)
		case "group-title":
			out.group = strings.TrimSpace(val)
		}
	}
	return out
}

func hasDisallowedURIChar(raw string) bool {
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c <= 0x20 || c == 0x7f {
			return true
		}
		switch c {
		case '<', '>', '"', '{', '}', '|', '\\', '^', '`':
			return true
		}
	}
	return false
}

// resolvePlaylistURL validates and resolves a stream or artwork HTTP(S) URI.
// When rejectBareRelative is true, bare single-word relative tokens (such as
// HTTP error prose) without path/extension separators are rejected.
func resolvePlaylistURL(raw string, baseURL *url.URL, rejectBareRelative bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxURLBytes || hasDisallowedURIChar(raw) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if !u.IsAbs() {
		if baseURL == nil {
			return "", false
		}
		if rejectBareRelative && !strings.ContainsAny(raw, "/.") {
			return "", false
		}
		u = baseURL.ResolveReference(u)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", false
	}
	out := u.String()
	if len(out) > MaxURLBytes {
		return "", false
	}
	return out, true
}

func hlsFlag(rawURL string) uint8 {
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0
	}
	if strings.HasSuffix(strings.ToLower(u.Path), ".m3u8") {
		return 1
	}
	return 0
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
