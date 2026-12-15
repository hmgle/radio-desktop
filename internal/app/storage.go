package app

import (
	"errors"
	"strings"

	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
)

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

	tCount, tBytes := podcast.TranscriptCacheStats(s.podcastDataDir())
	summary.TranscriptCacheCount = tCount
	summary.TranscriptCacheBytes = tBytes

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
		activeEp := ""
		s.mu.Lock()
		ctrl := s.subtitles
		s.mu.Unlock()
		if ctrl != nil {
			activeEp = ctrl.activeEpisodeID()
		}
		removed, freed, skipped := podcast.CleanupTranscriptCache(s.podcastDataDir(), activeEp)
		if removed > 0 && s.ctx.Err() == nil {
			_ = EventPodcastChanged.Broadcast("storage")
		}
		return model.StorageCleanupResult{
			Rule:          rule,
			RemovedCount:  removed,
			FreedBytes:    freed,
			SkippedActive: skipped,
		}, nil
	default:
		return model.StorageCleanupResult{}, errors.New("radio:invalidSettings")
	}
}
