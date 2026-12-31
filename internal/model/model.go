package model

import (
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	LocalAudioIDPrefix = "local:"
	LocalAudioFeedID   = "local-audio"
)

func IsLocalAudioID(id string) bool        { return strings.HasPrefix(id, LocalAudioIDPrefix) }
func NewCustomUUID() (string, error)       { return newPrefixedID("custom-") }
func NewSourceID() (string, error)         { return newPrefixedID("src-") }
func NewSubscriptionUUID() (string, error) { return newPrefixedID("sub-") }

func newPrefixedID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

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
	HLS           uint8    `json:"hls"`
	Votes         uint64   `json:"votes"`
	ClickCount    uint64   `json:"clickcount"`
	Custom        bool     `json:"custom"`
	Favorite      bool     `json:"favorite"`
	Inactive      bool     `json:"inactive"`
	SourceID      string   `json:"sourceId,omitempty"`
	SourceOrder   int      `json:"sourceOrder,omitempty"`
	SourceTvgID   string   `json:"sourceTvgId,omitempty"`
	SourceGroup   string   `json:"sourceGroup,omitempty"`
}

func (s *Station) StreamCandidates(extras []string) []string {
	all := append([]string{s.URLResolved, s.URL}, extras...)
	seen, out := make(map[string]bool, len(all)), make([]string, 0, len(all))
	for _, raw := range all {
		if raw != "" && !seen[raw] {
			if u, err := url.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
				seen[raw] = true
				out = append(out, raw)
			}
		}
	}
	return out
}

func toLowerFast(s string) string {
	for i := range len(s) {
		if c := s[i]; c >= 0x80 || (c >= 'A' && c <= 'Z') {
			return strings.ToLower(s)
		}
	}
	return s
}

func splitList(s string) []string {
	if s == "" {
		return []string{}
	}
	out := make([]string, 0, 4)
	var seen map[string]struct{}
	for p := range strings.SplitSeq(s, ",") {
		if p = toLowerFast(strings.TrimSpace(p)); p == "" {
			continue
		}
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

func (s *Station) Languages() []string {
	if s.LanguageCodes == "" {
		return splitList(s.Language)
	}
	if s.Language == "" {
		return splitList(s.LanguageCodes)
	}
	return splitList(s.Language + "," + s.LanguageCodes)
}

func (s *Station) TagList() []string { return splitList(s.Tags) }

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

func ValidUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if (i == 8 || i == 13 || i == 18 || i == 23) && c != '-' {
			return false
		}
		if i != 8 && i != 13 && i != 18 && i != 23 && !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

type StationSource struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	URL          string `json:"url"`
	AutoRefresh  bool   `json:"autoRefresh"`
	StationCount int    `json:"stationCount"`
	LastSyncedAt int64  `json:"lastSyncedAt"`
	LastError    string `json:"lastError"`
	Failures     int    `json:"failures"`
	CreatedAt    int64  `json:"createdAt"`
}

type StationSourcePreview struct {
	URL            string         `json:"url"`
	SuggestedName  string         `json:"suggestedName"`
	StationCount   int            `json:"stationCount"`
	ExistingSource *StationSource `json:"existingSource,omitempty"`
}

const (
	LocalAudioOriginImported  = "imported"
	LocalAudioOriginRecording = "recording"
)

type LocalAudioItem struct {
	ID                 string `json:"id"`
	FilePath           string `json:"-"`
	FileName           string `json:"fileName"`
	Title              string `json:"title"`
	Origin             string `json:"origin,omitempty"`
	Managed            bool   `json:"managed,omitempty"`
	Mime               string `json:"mime,omitempty"`
	SizeBytes          int64  `json:"sizeBytes"`
	MtimeNs            int64  `json:"mtimeNs"`
	DurationMs         int64  `json:"durationMs,omitempty"`
	ObservedDurationMs int64  `json:"observedDurationMs,omitempty"`
	PositionMs         int64  `json:"positionMs"`
	Completed          bool   `json:"completed"`
	AddedAt            string `json:"addedAt"`
	UpdatedAt          string `json:"updatedAt,omitempty"`
	Missing            bool   `json:"missing"`
}

func (l LocalAudioItem) mediaURL() string {
	return "local://" + l.ID + "?mtime=" + strconv.FormatInt(l.MtimeNs, 10)
}

func (l LocalAudioItem) EffectiveDurationMs() int64 {
	if l.ObservedDurationMs > 0 {
		return l.ObservedDurationMs
	}
	return l.DurationMs
}

func (l LocalAudioItem) Media() PodcastEpisodeMedia {
	return PodcastEpisodeMedia{URL: l.mediaURL(), Bytes: l.SizeBytes, DurationMs: l.DurationMs}
}

func (l LocalAudioItem) ToPodcastEpisode() PodcastEpisode {
	return PodcastEpisode{
		ID: l.ID, FeedID: LocalAudioFeedID, Title: l.Title, Published: l.AddedAt, URL: l.mediaURL(),
		Mime: l.Mime, Bytes: l.SizeBytes, DurationMs: l.DurationMs, PositionMs: l.PositionMs,
		ObservedDurationMs: l.ObservedDurationMs, Completed: l.Completed,
	}
}

func (l LocalAudioItem) ToPodcastEpisodeDetail(feedTitle string) PodcastEpisodeDetail {
	if strings.TrimSpace(feedTitle) == "" {
		feedTitle = "Local Audio"
	}
	return PodcastEpisodeDetail{PodcastEpisode: l.ToPodcastEpisode(), FeedTitle: feedTitle, FeedAuthor: l.FileName, OfflineAvailable: !l.Missing}
}

type SettingsPatch struct {
	Language                     *string  `json:"language,omitempty"`
	Appearance                   *string  `json:"appearance,omitempty"`
	Resume                       *string  `json:"resume,omitempty"`
	AutoSyncDays                 *int     `json:"autoSyncDays,omitempty"`
	CloseBehavior                *string  `json:"closeBehavior,omitempty"`
	PlaybackAnimations           *bool    `json:"playbackAnimations,omitempty"`
	ProxyMode                    *string  `json:"proxyMode,omitempty"`
	ProxyURL                     *string  `json:"proxyURL,omitempty"`
	PodcastCountry               *string  `json:"podcastCountry,omitempty"`
	PodcastRefreshHours          *int     `json:"podcastRefreshHours,omitempty"`
	PodcastSpeed                 *float64 `json:"podcastSpeed,omitempty"`
	PodcastAutoNext              *bool    `json:"podcastAutoNext,omitempty"`
	PodcastDownloadDir           *string  `json:"podcastDownloadDir,omitempty"`
	PodcastMaxStorageMB          *int     `json:"podcastMaxStorageMB,omitempty"`
	SubtitleModel                *string  `json:"subtitleModel,omitempty"`
	SubtitleLanguage             *string  `json:"subtitleLanguage,omitempty"`
	SubtitleThreads              *int     `json:"subtitleThreads,omitempty"`
	SubtitleMaxSegmentSecs       *int     `json:"subtitleMaxSegmentSecs,omitempty"`
	SubtitleVADProfile           *string  `json:"subtitleVADProfile,omitempty"`
	SubtitleModelMirror          *string  `json:"subtitleModelMirror,omitempty"`
	SubtitleUvPath               *string  `json:"subtitleUvPath,omitempty"`
	SubtitleFfmpegPath           *string  `json:"subtitleFfmpegPath,omitempty"`
	SubtitleShowBar              *bool    `json:"subtitleShowBar,omitempty"`
	SubtitleWordHighlight        *bool    `json:"subtitleWordHighlight,omitempty"`
	SubtitleFontSize             *int     `json:"subtitleFontSize,omitempty"`
	SubtitleFontFamily           *string  `json:"subtitleFontFamily,omitempty"`
	SubtitleTranslationMode      *string  `json:"subtitleTranslationMode,omitempty"`
	SubtitleTranslationDirection *string  `json:"subtitleTranslationDirection,omitempty"`
	TranslationModelMirror       *string  `json:"translationModelMirror,omitempty"`
	CaptionOverlayEnabled        *bool    `json:"captionOverlayEnabled,omitempty"`
	CaptionOverlayLocked         *bool    `json:"captionOverlayLocked,omitempty"`
	CaptionOverlayFontSize       *int     `json:"captionOverlayFontSize,omitempty"`
	CaptionOverlayOpacity        *int     `json:"captionOverlayOpacity,omitempty"`
	CaptionOverlayBackground     *string  `json:"captionOverlayBackground,omitempty"`
	CaptionOverlayLines          *string  `json:"captionOverlayLines,omitempty"`
	CaptionOverlayToggleShortcut *string  `json:"captionOverlayToggleShortcut,omitempty"`
	CaptionOverlayLockShortcut   *string  `json:"captionOverlayLockShortcut,omitempty"`
	ZenFontScale                 *int     `json:"zenFontScale,omitempty"`
	ZenKeepAwake                 *bool    `json:"zenKeepAwake,omitempty"`
	LiveSubtitleEnabled          *bool    `json:"liveSubtitleEnabled,omitempty"`
	LiveSubtitleDelaySecs        *int     `json:"liveSubtitleDelaySecs,omitempty"`
	LiveSubtitlePauseBufferSecs  *int     `json:"liveSubtitlePauseBufferSecs,omitempty"`
	LiveSubtitleModel            *string  `json:"liveSubtitleModel,omitempty"`
	TimeshiftEnabled             *bool    `json:"timeshiftEnabled,omitempty"`
	TimeshiftBufferSecs          *int     `json:"timeshiftBufferSecs,omitempty"`
	RecordingDir                 *string  `json:"recordingDir,omitempty"`
}
