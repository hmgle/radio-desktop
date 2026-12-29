// Package model defines the station data model shared by the store,
// directory sync and the IPC surface. Fields mirror the Radio Browser
// station JSON (and radio-cli's src/model.rs) so directory responses
// decode directly into Station.
package model

import (
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
)

// Station is a radio station from the Radio Browser directory or one the
// user added. The JSON tags match the Radio Browser API.
type Station struct {
	StationUUID   string   `json:"stationuuid"`
	Name          string   `json:"name"`
	URL           string   `json:"url"`
	URLResolved   string   `json:"url_resolved"`
	Homepage      string   `json:"homepage"`
	Favicon       string   `json:"favicon"`
	Country       string   `json:"country"`
	CountryCode   string   `json:"countrycode"`
	State         string   `json:"state"`
	Language      string   `json:"language"`
	LanguageCodes string   `json:"languagecodes"`
	Tags          string   `json:"tags"`
	TagsList      []string `json:"tagsList"`
	Codec         string   `json:"codec"`
	Bitrate       uint32   `json:"bitrate"`
	// HLS is 0/1 in the Radio Browser API (not a bool).
	HLS         uint8  `json:"hls"`
	Votes       uint64 `json:"votes"`
	ClickCount  uint64 `json:"clickcount"`
	Custom      bool   `json:"custom"`
	Favorite    bool   `json:"favorite"`
	Inactive    bool   `json:"inactive"` // absent from the latest directory or source, not a playback failure
	SourceID    string `json:"sourceId,omitempty"`
	SourceOrder int    `json:"sourceOrder,omitempty"`
	SourceTvgID string `json:"sourceTvgId,omitempty"`
	SourceGroup string `json:"sourceGroup,omitempty"`
}

// StreamCandidates lists playable URLs in priority order: resolved URL,
// the original URL, then extras. Duplicates and non-http(s) URLs are
// dropped, mirroring radio-cli's Station::stream_candidates.
func (s *Station) StreamCandidates(extras []string) []string {
	all := append([]string{s.URLResolved, s.URL}, extras...)
	seen := make(map[string]bool, len(all))
	out := make([]string, 0, len(all))
	for _, u := range all {
		if u == "" || seen[u] || !httpURL(u) {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}

func httpURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// toLowerFast lower-cases s without allocating when it is already lowercase ASCII.
func toLowerFast(s string) string {
	for i := range len(s) {
		c := s[i]
		if c >= 0x80 || (c >= 'A' && c <= 'Z') {
			return strings.ToLower(s)
		}
	}
	return s
}

// splitList splits a comma-separated radio-browser field, dropping blanks,
// lower-casing the tokens, and keeping only the first occurrence.
func splitList(s string) []string {
	if s == "" {
		return []string{}
	}
	out := make([]string, 0, 4)
	var seen map[string]struct{}
	for p := range strings.SplitSeq(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		p = toLowerFast(p)
		if seen != nil {
			if _, ok := seen[p]; ok {
				continue
			}
			seen[p] = struct{}{}
		} else if slices.Contains(out, p) {
			continue
		} else if len(out) == 8 {
			seen = make(map[string]struct{}, 16)
			for _, v := range out {
				seen[v] = struct{}{}
			}
			seen[p] = struct{}{}
		}
		out = append(out, p)
	}
	return out
}

// Languages returns the station's languages as lower-case tokens,
// combining the human-readable and ISO fields.
func (s *Station) Languages() []string {
	if s.LanguageCodes == "" {
		return splitList(s.Language)
	}
	if s.Language == "" {
		return splitList(s.LanguageCodes)
	}
	return splitList(s.Language + "," + s.LanguageCodes)
}

// TagList returns the station's tags as lower-case tokens.
func (s *Station) TagList() []string {
	return splitList(s.Tags)
}

// SearchText builds the normalized text the store's LIKE search runs over.
func (s *Station) SearchText() string {
	fields := [7]string{s.Name, s.Country, s.CountryCode, s.State, s.Language, s.LanguageCodes, s.Tags}
	n := 6
	for _, f := range fields {
		n += len(f)
	}
	var b strings.Builder
	b.Grow(n)
	for i, f := range fields {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(toLowerFast(f))
	}
	return b.String()
}

func newPrefixedID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

// NewCustomUUID returns a uuid for user-added stations, namespaced so it
// can never collide with a Radio Browser uuid.
func NewCustomUUID() (string, error) {
	return newPrefixedID("custom-")
}

// ValidUUID reports whether s looks like a Radio Browser stationuuid.
func ValidUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			isHex := c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
			if !isHex {
				return false
			}
		}
	}
	return true
}
