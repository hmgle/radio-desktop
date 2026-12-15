package app

import (
	"errors"
	"strings"

	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
)

func (s *Service) protectedTranscriptEpisodeIDs() []string {
	s.mu.Lock()
	playingEp := s.currentEpisodeID
	ctrl := s.subtitles
	s.mu.Unlock()

	var ids []string
	if playingEp != "" {
		ids = append(ids, playingEp)
	}
	if ctrl != nil {
		if subEp := ctrl.activeEpisodeID(); subEp != "" && subEp != playingEp {
			ids = append(ids, subEp)
		}
	}
	return ids
}

// StorageGetSummary returns disk usage across offline podcast downloads,
// local speech models/runtime, and cached subtitles, along with reclaimable totals.
func (s *Service) StorageGetSummary() (model.StorageSummary, error) {
	var summary model.StorageSummary
	if s.podcastMgr != nil {
		var err error
		summary, err = s.podcastMgr.DownloadStorageSummary()
		if err != nil {
			return model.StorageSummary{}, err
		}
	} else {
		summary.DataDir = s.podcastDataDir()
		summary.MaxStorageBytes = int64(s.GetSettings().PodcastMaxStorageMB) << 20
	}

	speechUsage := s.ensureSpeechManager().StorageUsage(s.speechConfig())
	summary.SpeechModelsBytes = speechUsage.ModelsBytes
	summary.SpeechModelsInstalled = speechUsage.ModelsInstalled
	summary.SpeechRuntimeBytes = speechUsage.RuntimeBytes
	summary.SpeechTempBytes = speechUsage.TempBytes

	tCount, tBytes, tReclaimCount, tReclaimBytes := podcast.TranscriptCacheStats(
		s.podcastDataDir(),
		s.protectedTranscriptEpisodeIDs()...,
	)
	summary.TranscriptCacheCount = tCount
	summary.TranscriptCacheBytes = tBytes
	summary.TranscriptReclaimCount = tReclaimCount
	summary.TranscriptReclaimBytes = tReclaimBytes

	summary.TotalBytes = summary.AudioBytes +
		summary.SpeechModelsBytes +
		summary.SpeechRuntimeBytes +
		summary.SpeechTempBytes +
		summary.TranscriptCacheBytes

	return summary, nil
}

// StorageCleanup executes a rule-based storage cleanup action:
// "played", "stale_partials", "all_downloads", or "transcript_cache".
func (s *Service) StorageCleanup(rule string) (model.StorageCleanupResult, error) {
	rule = strings.TrimSpace(rule)
	switch rule {
	case "played", "stale_partials", "all_downloads":
		if s.podcastMgr == nil {
			return model.StorageCleanupResult{}, errors.New("podcast manager not configured")
		}
		return s.podcastMgr.CleanupDownloads(rule)
	case "transcript_cache":
		removed, freed, skipped, rmErr := podcast.CleanupTranscriptCache(
			s.podcastDataDir(),
			s.protectedTranscriptEpisodeIDs()...,
		)
		if removed > 0 && s.ctx.Err() == nil {
			_ = EventPodcastChanged.Broadcast("storage")
		}
		return model.StorageCleanupResult{
			Rule:          rule,
			RemovedCount:  removed,
			FreedBytes:    freed,
			SkippedActive: skipped,
		}, rmErr
	default:
		return model.StorageCleanupResult{}, errors.New("radio:invalidSettings")
	}
}
