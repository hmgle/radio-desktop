package app

import (
	"errors"
	"strings"

	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/translate"
)

func (s *Service) protectedTranscriptEpisodeIDs() []string {
	s.mu.Lock()
	playingEp, ctrl, tctrl := s.currentEpisodeID, s.subtitles, s.translation
	s.mu.Unlock()
	seen, ids := make(map[string]bool, 3), make([]string, 0, 3)
	for _, id := range []string{playingEp, ctrl.activeEpisodeID(), tctrl.activeEpisodeID()} {
		if id != "" && !seen[id] {
			seen[id], ids = true, append(ids, id)
		}
	}
	return ids
}

func (s *Service) StorageGetSummary() (model.StorageSummary, error) {
	var summary model.StorageSummary
	if s.podcastMgr != nil {
		var err error
		if summary, err = s.podcastMgr.DownloadStorageSummary(); err != nil {
			return model.StorageSummary{}, err
		}
	} else {
		summary.DataDir, summary.MaxStorageBytes = s.podcastDataDir(), int64(s.GetSettings().PodcastMaxStorageMB)<<20
	}
	dataDir, protected := s.podcastDataDir(), s.protectedTranscriptEpisodeIDs()
	su := s.ensureSpeechManager().StorageUsage(s.speechConfig())
	summary.SpeechModelsBytes, summary.SpeechModelsInstalled, summary.SpeechRuntimeBytes, summary.SpeechTempBytes = su.ModelsBytes, su.ModelsInstalled, su.RuntimeBytes, su.TempBytes
	summary.TranscriptCacheCount, summary.TranscriptCacheBytes, summary.TranscriptReclaimCount, summary.TranscriptReclaimBytes = podcast.TranscriptCacheStats(dataDir, protected...)
	tu := s.ensureTranslateManager().StorageUsage(s.translateConfig())
	summary.TranslationModelsBytes, summary.TranslationModelsInstalled, summary.TranslationTempBytes = tu.ModelsBytes, tu.ModelsInstalled, tu.TempBytes
	summary.TranslationCacheCount, summary.TranslationCacheBytes, summary.TranslationReclaimCount, summary.TranslationReclaimBytes = translate.CacheStats(dataDir, protected...)
	summary.TotalBytes = summary.AudioBytes + summary.SpeechModelsBytes + summary.SpeechRuntimeBytes + summary.SpeechTempBytes + summary.TranscriptCacheBytes + summary.TranslationModelsBytes + summary.TranslationTempBytes + summary.TranslationCacheBytes
	return summary, nil
}

func (s *Service) StorageCleanup(rule string) (model.StorageCleanupResult, error) {
	rule = strings.TrimSpace(rule)
	var cleanupFn func(string, ...string) (int, int64, int, error)
	switch rule {
	case "played", "stale_partials", "all_downloads":
		if s.podcastMgr == nil {
			return model.StorageCleanupResult{}, errors.New("podcast manager not configured")
		}
		return s.podcastMgr.CleanupDownloads(rule)
	case "transcript_cache":
		cleanupFn = podcast.CleanupTranscriptCache
	case "translation_cache":
		cleanupFn = translate.CleanupCache
	default:
		return model.StorageCleanupResult{}, errors.New("radio:invalidSettings")
	}
	removed, freed, skipped, rmErr := cleanupFn(s.podcastDataDir(), s.protectedTranscriptEpisodeIDs()...)
	if removed > 0 {
		emitHooked(s.ctx, nil, EventPodcastChanged, "storage")
	}
	return model.StorageCleanupResult{Rule: rule, RemovedCount: removed, FreedBytes: freed, SkippedActive: skipped}, rmErr
}
