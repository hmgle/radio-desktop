package model

import (
	"fmt"
	"strings"
)

const (
	// LocalAudioIDPrefix namespaces local audio items so they never collide with
	// podcast episode IDs and remain excluded from podcast-only SQL JOINs.
	LocalAudioIDPrefix = "local:"
	LocalAudioFeedID   = "local-audio"
)

// IsLocalAudioID reports whether id refers to a user-imported local audio item.
func IsLocalAudioID(id string) bool {
	return strings.HasPrefix(id, LocalAudioIDPrefix)
}

// LocalAudioItem describes a user-imported local audio file persisted in
// local_audio_items. FilePath is omitted from JSON by default so paths are not
// inadvertently leaked to untrusted surfaces.
type LocalAudioItem struct {
	ID                 string `json:"id"`
	FilePath           string `json:"-"`
	FileName           string `json:"fileName"`
	Title              string `json:"title"`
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

// EffectiveDurationMs returns observed player duration if known, else probed duration.
func (l LocalAudioItem) EffectiveDurationMs() int64 {
	if l.ObservedDurationMs > 0 {
		return l.ObservedDurationMs
	}
	return l.DurationMs
}

// Media returns an opaque fingerprint that invalidates caches whenever the
// underlying file changes size or modification time, without embedding the
// filesystem path into transcript or translation caches.
func (l LocalAudioItem) Media() PodcastEpisodeMedia {
	return PodcastEpisodeMedia{
		URL:        fmt.Sprintf("local://%s?mtime=%d", l.ID, l.MtimeNs),
		Bytes:      l.SizeBytes,
		DurationMs: l.DurationMs,
	}
}

// ToPodcastEpisode adapts a local audio item for shared progress, bookmark,
// subtitle, ASR, and translation pipelines.
func (l LocalAudioItem) ToPodcastEpisode() PodcastEpisode {
	return PodcastEpisode{
		ID:                 l.ID,
		FeedID:             LocalAudioFeedID,
		Title:              l.Title,
		Published:          l.AddedAt,
		URL:                fmt.Sprintf("local://%s?mtime=%d", l.ID, l.MtimeNs),
		Mime:               l.Mime,
		Bytes:              l.SizeBytes,
		DurationMs:         l.DurationMs,
		PositionMs:         l.PositionMs,
		ObservedDurationMs: l.ObservedDurationMs,
		Completed:          l.Completed,
	}
}

// ToPodcastEpisodeDetail adapts a local audio item for the shared player bar,
// Now Playing panel, Zen Mode, and desktop caption overlay.
func (l LocalAudioItem) ToPodcastEpisodeDetail(feedTitle string) PodcastEpisodeDetail {
	if strings.TrimSpace(feedTitle) == "" {
		feedTitle = "Local Audio"
	}
	return PodcastEpisodeDetail{
		PodcastEpisode:   l.ToPodcastEpisode(),
		FeedTitle:        feedTitle,
		FeedAuthor:       l.FileName,
		OfflineAvailable: !l.Missing,
	}
}
