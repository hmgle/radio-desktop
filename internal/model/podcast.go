package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"os"
	"strings"
	"unicode/utf8"
)

// ApplePodcastID identifies the same show across storefronts and URL slugs.
// Both directory matching and subscription writes use this identity.
func ApplePodcastID(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	switch strings.ToLower(u.Hostname()) {
	case "podcasts.apple.com", "itunes.apple.com":
	default:
		return ""
	}
	var id string
	for seg := range strings.SplitSeq(u.Path, "/") {
		if suffix, ok := strings.CutPrefix(seg, "id"); ok && suffix != "" && strings.Trim(suffix, "0123456789") == "" {
			id = suffix
		}
	}
	if id == "" {
		if q := u.Query().Get("id"); strings.Trim(q, "0123456789") == "" {
			id = q
		}
	}
	return id
}

// PodcastTranscriptRef references a timed transcript linked from an RSS/Atom feed.
type PodcastTranscriptRef struct {
	URL      string `json:"url"`
	Mime     string `json:"mime"`
	Language string `json:"language,omitempty"`
}

// MaxCueWordUnits bounds per-cue highlight entries to prevent pathological
// payloads or excessive DOM nodes from malformed caches.
const (
	MaxCueWordUnits      = 1024
	maxCueWordsJSONBytes = 32 * 1024
)

// CueWords stores optional flat [relStartMs, endUTF16, ...] highlight units
// relative to a cue's StartMs and Text. UnmarshalJSON fails open to nil on
// malformed, null-element, or oversized values so corrupt highlight metadata
// never invalidates a cue or transcript cache.
type CueWords []uint32

// UnmarshalJSON decodes optional word timings fail-open with pre-decode size
// and null-element guards.
func (w *CueWords) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || len(trimmed) > maxCueWordsJSONBytes || bytes.Equal(trimmed, []byte("null")) || bytes.Contains(trimmed, []byte("null")) {
		*w = nil
		return nil
	}
	var vals []uint32
	if err := json.Unmarshal(trimmed, &vals); err != nil || len(vals) > MaxCueWordUnits*2 {
		*w = nil
		return nil
	}
	*w = vals
	return nil
}

// PodcastTranscriptCue is one timed caption segment in media time.
// Words optionally stores flat [relStartMs, endUTF16, ...] pairs for
// word/character-level highlighting relative to StartMs and Text.
type PodcastTranscriptCue struct {
	StartMs int64    `json:"startMs"`
	EndMs   int64    `json:"endMs"`
	Text    string   `json:"text"`
	Words   CueWords `json:"words,omitempty"`
}

// UTF16Len returns the UTF-16 code unit length of s (matching JavaScript String.length).
func UTF16Len(s string) uint32 {
	var n uint32
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// SanitizeCueWords validates, clamps, and deduplicates flat [relMs, endUTF16, ...]
// highlight timings against text and durMs. Returns nil if timings are malformed,
// split a UTF-16 surrogate pair, exceed MaxCueWordUnits, or collapse to < 2 units.
func SanitizeCueWords(text string, durMs int64, words []uint32) CueWords {
	return RebaseCueWords(text, 0, 0, durMs, words)
}

// RebaseCueWords shifts cue-relative word timings when a cue's StartMs/EndMs
// bounds are clipped, preserving strict relMs < durMs activation, UTF-16
// surrogate safety, and monotonicity. Trailing units landing at/past newEndMs
// merge into the preceding valid unit; returns nil on failure or < 2 units.
func RebaseCueWords(text string, origStartMs, newStartMs, newEndMs int64, words []uint32) CueWords {
	newDur := newEndMs - newStartMs
	if newDur <= 0 || len(words) < 4 || len(words)%2 != 0 || len(words) > MaxCueWordUnits*2 || text == "" {
		return nil
	}
	shift := origStartMs - newStartMs
	out := make(CueWords, 0, len(words))
	var prevRawMs uint32
	var prevEnd uint32

	// Walk UTF-8 runes in lockstep with cumulative UTF-16 end positions to
	// guarantee no split ever lands inside a UTF-16 surrogate pair.
	bytePos := 0
	var utf16Cursor uint32

	for i := 0; i < len(words); i += 2 {
		rawMs := words[i]
		end := words[i+1]
		if end <= prevEnd {
			return nil
		}
		if i > 0 && rawMs < prevRawMs {
			return nil
		}
		for utf16Cursor < end && bytePos < len(text) {
			r, sz := utf8.DecodeRuneInString(text[bytePos:])
			bytePos += sz
			if r >= 0x10000 {
				utf16Cursor += 2
			} else {
				utf16Cursor++
			}
		}
		if utf16Cursor != end {
			return nil
		}
		prevRawMs = rawMs
		prevEnd = end

		shifted := int64(rawMs) + shift
		if shifted < 0 {
			shifted = 0
		}
		// Units at/past cue end can never activate inside [StartMs, EndMs);
		// merge them into the preceding valid unit instead of stranding them.
		if shifted >= newDur {
			if len(out) == 0 {
				return nil
			}
			out[len(out)-1] = end
			continue
		}
		relMs := uint32(min(shifted, int64(math.MaxUint32)))
		if len(out) >= 2 && relMs == out[len(out)-2] {
			out[len(out)-1] = end
			continue
		}
		out = append(out, relMs, end)
	}
	if bytePos != len(text) || len(out) < 4 {
		return nil
	}
	return out
}

// StripCueWords returns a shallow copy of cues with optional Words removed.
func StripCueWords(cues []PodcastTranscriptCue) []PodcastTranscriptCue {
	out := make([]PodcastTranscriptCue, len(cues))
	copy(out, cues)
	for i := range out {
		out[i].Words = nil
	}
	return out
}

// HasAnyCueWords reports whether any cue carries optional word timings.
func HasAnyCueWords(cues []PodcastTranscriptCue) bool {
	for i := range cues {
		if len(cues[i].Words) > 0 {
			return true
		}
	}
	return false
}

// PodcastChapter is a chapter marker in media time.
type PodcastChapter struct {
	Title      string `json:"title"`
	PositionMs int64  `json:"positionMs"`
}

// PodcastEpisodeMedia fingerprints an episode's audio enclosure so progress,
// offline downloads, and transcript caches invalidate when media changes.
type PodcastEpisodeMedia struct {
	URL        string `json:"url"`
	Bytes      int64  `json:"bytes,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}

// PodcastShowSettings holds per-show playback, sorting, and download preferences.
// Zero values for Speed, Sort, SkipBack, and SkipForward inherit global defaults.
type PodcastShowSettings struct {
	Speed             float64 `json:"speed"`
	Sort              string  `json:"sort"`
	SkipBack          int     `json:"skipBack"`
	SkipForward       int     `json:"skipForward"`
	SkipIntro         int     `json:"skipIntro"`
	SkipOutro         int     `json:"skipOutro"`
	CompletionSeconds int     `json:"completionSeconds"`
	AutoDownload      bool    `json:"autoDownload"`
	AutoCleanup       bool    `json:"autoCleanup"`
}

// PodcastShowSettingsPatch distinguishes omitted fields from explicit zero values.
type PodcastShowSettingsPatch struct {
	Speed             *float64 `json:"speed,omitempty"`
	Sort              *string  `json:"sort,omitempty"`
	SkipBack          *int     `json:"skipBack,omitempty"`
	SkipForward       *int     `json:"skipForward,omitempty"`
	SkipIntro         *int     `json:"skipIntro,omitempty"`
	SkipOutro         *int     `json:"skipOutro,omitempty"`
	CompletionSeconds *int     `json:"completionSeconds,omitempty"`
	AutoDownload      *bool    `json:"autoDownload,omitempty"`
	AutoCleanup       *bool    `json:"autoCleanup,omitempty"`
}

// Apply merges only supplied values into the current show preferences.
func (p PodcastShowSettingsPatch) Apply(cfg *PodcastShowSettings) {
	if p.Speed != nil {
		cfg.Speed = *p.Speed
	}
	if p.Sort != nil {
		cfg.Sort = *p.Sort
	}
	if p.SkipBack != nil {
		cfg.SkipBack = *p.SkipBack
	}
	if p.SkipForward != nil {
		cfg.SkipForward = *p.SkipForward
	}
	if p.SkipIntro != nil {
		cfg.SkipIntro = *p.SkipIntro
	}
	if p.SkipOutro != nil {
		cfg.SkipOutro = *p.SkipOutro
	}
	if p.CompletionSeconds != nil {
		cfg.CompletionSeconds = *p.CompletionSeconds
	}
	if p.AutoDownload != nil {
		cfg.AutoDownload = *p.AutoDownload
	}
	if p.AutoCleanup != nil {
		cfg.AutoCleanup = *p.AutoCleanup
	}
}

// ValidPodcastSpeed reports whether rate is within [0.5, 3.0].
func ValidPodcastSpeed(rate float64) bool {
	return !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate >= 0.5 && rate <= 3.0
}

// Validate checks per-show preference bounds.
func (s PodcastShowSettings) Validate() error {
	if s.Speed != 0 && !ValidPodcastSpeed(s.Speed) {
		return errors.New("radio:podcastInvalidSetting")
	}
	switch s.Sort {
	case "", "newest", "oldest", "title":
	default:
		return errors.New("radio:podcastInvalidSetting")
	}
	for _, secs := range []int{s.SkipBack, s.SkipForward, s.SkipIntro, s.SkipOutro, s.CompletionSeconds} {
		if secs < 0 || secs > 86400 {
			return errors.New("radio:podcastInvalidSetting")
		}
	}
	return nil
}

// PodcastFeed represents a public RSS/Atom podcast subscription.
type PodcastFeed struct {
	PublicOnly         bool     `json:"publicOnly,omitempty"`
	ID                 string   `json:"id"`
	URL                string   `json:"url"`
	Title              string   `json:"title"`
	Author             string   `json:"author"`
	Description        string   `json:"description"`
	Image              string   `json:"image"`
	Website            string   `json:"website"`
	Subscribed         bool     `json:"subscribed"`
	ETag               string   `json:"etag,omitempty"`
	Modified           string   `json:"modified,omitempty"`
	RefreshedAt        string   `json:"refreshedAt,omitempty"`
	Error              string   `json:"error,omitempty"`
	Failures           int      `json:"failures"`
	Revision           uint64   `json:"revision"`
	NewFeedURL         string   `json:"newFeedUrl,omitempty"`
	UnplayedCount      int      `json:"unplayedCount"`
	EpisodeCount       int      `json:"episodeCount"`
	Sort               string   `json:"sort,omitempty"`
	AliasURLs          []string `json:"aliasUrls,omitempty"`
	InitialSyncPending bool     `json:"initialSyncPending,omitempty"`
}

// PodcastSubscribeSeed carries optional already-known show metadata (such as
// from Discover cards, Browse Show Detail, or Preview) so subscription can
// persist locally without blocking on a full RSS network fetch.
type PodcastSubscribeSeed struct {
	URL         string `json:"url"`
	FallbackURL string `json:"fallbackUrl,omitempty"`
	Title       string `json:"title,omitempty"`
	Author      string `json:"author,omitempty"`
	Image       string `json:"image,omitempty"`
	Website     string `json:"website,omitempty"`
	Description string `json:"description,omitempty"`
}

// PodcastEpisode represents a single podcast episode with audio enclosure.
type PodcastEpisode struct {
	ID                 string                 `json:"id"`
	FeedID             string                 `json:"feedId"`
	GUID               string                 `json:"guid,omitempty"`
	Title              string                 `json:"title"`
	Published          string                 `json:"published,omitempty"`
	Description        string                 `json:"description"`
	Website            string                 `json:"website,omitempty"`
	URL                string                 `json:"url"`
	Mime               string                 `json:"mime,omitempty"`
	Bytes              int64                  `json:"bytes,omitempty"`
	DurationMs         int64                  `json:"durationMs,omitempty"`
	PositionMs         int64                  `json:"positionMs"`
	ObservedDurationMs int64                  `json:"observedDurationMs,omitempty"`
	Completed          bool                   `json:"completed"`
	SourceOrder        int64                  `json:"sourceOrder"`
	Chapters           []PodcastChapter       `json:"chapters,omitempty"`
	ChaptersURL        string                 `json:"chaptersUrl,omitempty"`
	Transcripts        []PodcastTranscriptRef `json:"transcripts,omitempty"`
}

// Media returns the episode's enclosure fingerprint.
func (e PodcastEpisode) Media() PodcastEpisodeMedia {
	return PodcastEpisodeMedia{
		URL:        e.URL,
		Bytes:      e.Bytes,
		DurationMs: e.DurationMs,
	}
}

// EffectiveDurationMs returns observed player duration if known, else feed duration.
func (e PodcastEpisode) EffectiveDurationMs() int64 {
	if e.ObservedDurationMs > 0 {
		return e.ObservedDurationMs
	}
	return e.DurationMs
}

// Mark updates completion state and adjusts position matching radio-cli rules.
func (e *PodcastEpisode) Mark(played bool) {
	e.Completed = played
	if played {
		if d := e.EffectiveDurationMs(); d > 0 {
			e.PositionMs = d
		}
	} else {
		e.PositionMs = 0
	}
}

// PodcastEpisodeDetail enriches an episode with feed metadata and local library flags.
type PodcastEpisodeDetail struct {
	PodcastEpisode
	FeedTitle          string `json:"feedTitle"`
	FeedAuthor         string `json:"feedAuthor"`
	FeedImage          string `json:"feedImage"`
	Saved              bool   `json:"saved"`
	Queued             bool   `json:"queued"`
	InInbox            bool   `json:"inInbox"`
	DownloadState      string `json:"downloadState,omitempty"`
	DownloadBytes      int64  `json:"downloadBytes,omitempty"`
	DownloadTotalBytes int64  `json:"downloadTotalBytes,omitempty"`
	DownloadSpeed      int64  `json:"downloadSpeed,omitempty"`
	DownloadError      string `json:"downloadError,omitempty"`
	OfflineAvailable   bool   `json:"offlineAvailable"`
}

// Download state constants matching radio-cli.
const (
	DownloadQueued      = "queued"
	DownloadDownloading = "downloading"
	DownloadPaused      = "paused"
	DownloadCancelled   = "cancelled"
	DownloadFailed      = "failed"
	DownloadComplete    = "complete"
	DownloadRemoved     = "removed"
	DownloadStale       = "stale"
)

// PodcastDownload tracks an episode's offline download state and validators.
type PodcastDownload struct {
	EpisodeID      string              `json:"episodeId"`
	State          string              `json:"state"`
	URL            string              `json:"url,omitempty"`
	Media          PodcastEpisodeMedia `json:"media"`
	Bytes          int64               `json:"bytes"`
	TotalBytes     int64               `json:"totalBytes,omitempty"`
	BytesPerSecond int64               `json:"bytesPerSecond,omitempty"`
	ETag           string              `json:"etag,omitempty"`
	Modified       string              `json:"modified,omitempty"`
	Path           string              `json:"path,omitempty"`
	Retries        int                 `json:"retries"`
	RetryAt        string              `json:"retryAt,omitempty"`
	EnqueuedAt     string              `json:"enqueuedAt,omitempty"`
	Generation     int64               `json:"generation"`
	Error          string              `json:"error,omitempty"`
	Cleanup        bool                `json:"-"`
}

// MatchesMedia reports whether the download matches the episode's current enclosure.
func (d PodcastDownload) MatchesMedia(ep PodcastEpisode) bool {
	return d.URL != "" && d.URL == ep.URL && d.Media == ep.Media()
}

// OfflinePath returns the local file path if the download is complete, matches
// the episode media, and exists on disk.
func (d PodcastDownload) OfflinePath(ep PodcastEpisode) string {
	if d.State != DownloadComplete || d.Path == "" || !d.MatchesMedia(ep) {
		return ""
	}
	info, err := os.Stat(d.Path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return ""
	}
	return d.Path
}

// PodcastBookmark is a user-created timestamped note on an episode.
type PodcastBookmark struct {
	ID         string `json:"id"`
	EpisodeID  string `json:"episodeId"`
	PositionMs int64  `json:"positionMs"`
	Note       string `json:"note"`
}

// PodcastPreview holds an unsaved feed fetch result before subscription.
type PodcastPreview struct {
	Feed              PodcastFeed      `json:"feed"`
	Episodes          []PodcastEpisode `json:"episodes"`
	EpisodesTruncated bool             `json:"episodesTruncated,omitempty"`
	EpisodesCap       int              `json:"episodesCap,omitempty"`
	SubscriptionURL   string           `json:"subscriptionUrl"`
	CandidateURLs     []string         `json:"candidateUrls,omitempty"`
}

// PodcastTransientEpisode carries metadata for playing an unsubscribed or
// directory-discovered episode without persisting it to the local library.
type PodcastTransientEpisode struct {
	Title           string           `json:"title"`
	FeedTitle       string           `json:"feedTitle"`
	FeedAuthor      string           `json:"feedAuthor,omitempty"`
	FeedImage       string           `json:"feedImage,omitempty"`
	FeedURL         string           `json:"feedUrl,omitempty"`
	SubscriptionURL string           `json:"subscriptionUrl,omitempty"`
	LocalFeedID     string           `json:"localFeedId,omitempty"`
	GUID            string           `json:"guid,omitempty"`
	Published       string           `json:"published,omitempty"`
	Description     string           `json:"description,omitempty"`
	Website         string           `json:"website,omitempty"`
	URL             string           `json:"url"`
	Mime            string           `json:"mime,omitempty"`
	Bytes           int64            `json:"bytes,omitempty"`
	DurationMs      int64            `json:"durationMs,omitempty"`
	StartAtMs       *int64           `json:"startAtMs,omitempty"`
	Chapters        []PodcastChapter `json:"chapters,omitempty"`
	ChaptersURL     string           `json:"chaptersUrl,omitempty"`
}

// PodcastCategory describes one Apple Podcasts top-level category.
type PodcastCategory struct {
	ID      string `json:"id"`
	Slug    string `json:"slug"`
	LabelEn string `json:"labelEn"`
	LabelZh string `json:"labelZh"`
}

// PodcastDirectoryItem is one show returned by Apple Podcasts search or charts.
type PodcastDirectoryItem struct {
	CollectionID      string `json:"collectionId"`
	CollectionName    string `json:"collectionName"`
	ArtistID          string `json:"artistId,omitempty"`
	ArtistName        string `json:"artistName"`
	ArtistViewURL     string `json:"artistViewUrl,omitempty"`
	FeedURL           string `json:"feedUrl,omitempty"`
	CollectionViewURL string `json:"collectionViewUrl,omitempty"`
	ArtworkURL        string `json:"artworkUrl,omitempty"`
	Description       string `json:"description,omitempty"`
	PrimaryGenreName  string `json:"primaryGenreName,omitempty"`
	ChartRank         int    `json:"chartRank,omitempty"`
	LocalFeedID       string `json:"localFeedId,omitempty"`
}

// PodcastDirectoryChannel represents a publisher/network aggregated from Apple
// Podcasts search results, optionally expandable via Apple's artist lookup API.
type PodcastDirectoryChannel struct {
	ID         string                 `json:"id"`
	ArtistID   string                 `json:"artistId,omitempty"`
	Name       string                 `json:"name"`
	ViewURL    string                 `json:"viewUrl,omitempty"`
	ArtworkURL string                 `json:"artworkUrl,omitempty"`
	Artworks   []string               `json:"artworks,omitempty"`
	ShowCount  int                    `json:"showCount"`
	Shows      []PodcastDirectoryItem `json:"shows,omitempty"`
}

// PodcastDirectoryEpisode is one episode returned by Apple Podcasts search.
type PodcastDirectoryEpisode struct {
	TrackID           string `json:"trackId"`
	TrackName         string `json:"trackName"`
	EpisodeGUID       string `json:"episodeGuid,omitempty"`
	CollectionID      string `json:"collectionId,omitempty"`
	CollectionName    string `json:"collectionName"`
	FeedURL           string `json:"feedUrl,omitempty"`
	CollectionViewURL string `json:"collectionViewUrl,omitempty"`
	TrackViewURL      string `json:"trackViewUrl,omitempty"`
	EpisodeURL        string `json:"episodeUrl,omitempty"`
	ArtworkURL        string `json:"artworkUrl,omitempty"`
	Description       string `json:"description,omitempty"`
	Published         string `json:"published,omitempty"`
	DurationMs        int64  `json:"durationMs,omitempty"`
	LocalFeedID       string `json:"localFeedId,omitempty"`
}

// PodcastTopResult is a ranked highlight in the Top Results shelf.
// Kind is one of "show", "channel", or "episode".
type PodcastTopResult struct {
	Kind    string                   `json:"kind"`
	Show    *PodcastDirectoryItem    `json:"show,omitempty"`
	Channel *PodcastDirectoryChannel `json:"channel,omitempty"`
	Episode *PodcastDirectoryEpisode `json:"episode,omitempty"`
}

// PodcastSearchResult groups Apple Podcasts discovery search results into
// Apple Podcasts-style sections: Top Results, Shows, Channels, and Episodes.
type PodcastSearchResult struct {
	Warnings   []string                  `json:"warnings,omitempty"`
	Query      string                    `json:"query"`
	Country    string                    `json:"country"`
	TopResults []PodcastTopResult        `json:"topResults"`
	Shows      []PodcastDirectoryItem    `json:"shows"`
	Channels   []PodcastDirectoryChannel `json:"channels"`
	Episodes   []PodcastDirectoryEpisode `json:"episodes"`
}

// PodcastChartResult wraps regional chart or random discovery items.
type PodcastChartResult struct {
	Items    []PodcastDirectoryItem `json:"items"`
	Country  string                 `json:"country"`
	Category string                 `json:"category,omitempty"`
	Random   bool                   `json:"random"`
}

// PodcastLibraryQuery describes filtered/sorted pagination across podcast collections.
type PodcastLibraryQuery struct {
	View           string `json:"view"`   // all | inbox | continue | history | saved
	FeedID         string `json:"feedId"` // optional show filter
	Query          string `json:"query"`
	Status         string `json:"status"` // all | unplayed | progress | played
	Sort           string `json:"sort"`   // newest | oldest | title
	DownloadedOnly bool   `json:"downloadedOnly"`
	Limit          int    `json:"limit"`
	Offset         int    `json:"offset"`
}

// PodcastEpisodePage is a paginated list of enriched podcast episodes.
type PodcastEpisodePage struct {
	Items     []PodcastEpisodeDetail `json:"items"`
	Total     int                    `json:"total"`
	Offset    int                    `json:"offset"`
	HasMore   bool                   `json:"hasMore"`
	FeedTitle string                 `json:"feedTitle,omitempty"`
}

// PodcastDownloadStats summarizes offline podcast storage usage.
type PodcastDownloadStats struct {
	CompletedBytes         int64  `json:"completedBytes,omitempty"`
	Active                 int    `json:"active,omitempty"`
	ActiveBytes            int64  `json:"activeBytes,omitempty"`
	PlayedReclaimable      int    `json:"playedReclaimable,omitempty"`
	PlayedReclaimableBytes int64  `json:"playedReclaimableBytes,omitempty"`
	Downloads              int    `json:"downloads"`
	Completed              int    `json:"completed"`
	Bytes                  int64  `json:"bytes"`
	AvailableBytes         int64  `json:"availableBytes"`
	Directory              string `json:"directory"`
}

// PodcastDownloadUsage pairs a persisted download record with playback/queue state
// for storage accounting and cleanup eligibility.
type PodcastDownloadUsage struct {
	Download  PodcastDownload `json:"download"`
	Completed bool            `json:"completed"`
	InQueue   bool            `json:"inQueue"`
}

// StorageSummary reports disk usage across offline podcast audio, speech
// models/runtime, and subtitle caches, along with reclaimable cleanup counts.
type StorageSummary struct {
	AudioBytes                 int64  `json:"audioBytes"`
	AudioCompletedBytes        int64  `json:"audioCompletedBytes"`
	AudioPartialBytes          int64  `json:"audioPartialBytes"`
	AudioCompletedCount        int    `json:"audioCompletedCount"`
	AudioActiveCount           int    `json:"audioActiveCount"`
	PlayedAudioBytes           int64  `json:"playedAudioBytes"`
	PlayedAudioCount           int    `json:"playedAudioCount"`
	PartialReclaimBytes        int64  `json:"partialReclaimBytes"`
	PartialReclaimCount        int    `json:"partialReclaimCount"`
	SpeechModelsBytes          int64  `json:"speechModelsBytes"`
	SpeechModelsInstalled      int    `json:"speechModelsInstalled"`
	SpeechRuntimeBytes         int64  `json:"speechRuntimeBytes"`
	SpeechTempBytes            int64  `json:"speechTempBytes"`
	TranscriptCacheBytes       int64  `json:"transcriptCacheBytes"`
	TranscriptCacheCount       int    `json:"transcriptCacheCount"`
	TranscriptReclaimBytes     int64  `json:"transcriptReclaimBytes"`
	TranscriptReclaimCount     int    `json:"transcriptReclaimCount"`
	TranslationModelsBytes     int64  `json:"translationModelsBytes"`
	TranslationModelsInstalled int    `json:"translationModelsInstalled"`
	TranslationTempBytes       int64  `json:"translationTempBytes"`
	TranslationCacheBytes      int64  `json:"translationCacheBytes"`
	TranslationCacheCount      int    `json:"translationCacheCount"`
	TranslationReclaimBytes    int64  `json:"translationReclaimBytes"`
	TranslationReclaimCount    int    `json:"translationReclaimCount"`
	TotalBytes                 int64  `json:"totalBytes"`
	MaxStorageBytes            int64  `json:"maxStorageBytes"`
	AvailableBytes             int64  `json:"availableBytes"`
	DownloadDir                string `json:"downloadDir"`
	DataDir                    string `json:"dataDir"`
}

// StorageCleanupResult reports the outcome of a rule-based storage cleanup action.
type StorageCleanupResult struct {
	Rule          string `json:"rule"`
	RemovedCount  int    `json:"removedCount"`
	FreedBytes    int64  `json:"freedBytes"`
	SkippedActive int    `json:"skippedActive"`
}

// PodcastRefreshResult records one feed's refresh or OPML import outcome.
type PodcastRefreshResult struct {
	FeedID      string `json:"feedId,omitempty"`
	Title       string `json:"title,omitempty"`
	URL         string `json:"url,omitempty"`
	OK          bool   `json:"ok"`
	NewEpisodes int    `json:"newEpisodes,omitempty"`
	Error       string `json:"error,omitempty"`
}

// PodcastOPMLImportReport summarizes a batch OPML subscription import.
type PodcastOPMLImportReport struct {
	Total     int                    `json:"total"`
	Imported  int                    `json:"imported"`
	Failed    int                    `json:"failed"`
	Cancelled bool                   `json:"cancelled"`
	Results   []PodcastRefreshResult `json:"results"`
}
