package podcast

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sort"
	"sync"

	"radio-desktop/internal/model"
)

// ErrInvalidTimeRange is returned when a transcript query has from >= to or negative bounds.
var ErrInvalidTimeRange = errors.New("radio:invalidTimeRange")

// TranscriptQuery specifies a strictly read-only, bounded slice over cached captions.
type TranscriptQuery struct {
	FromMs, ToMs  *int64
	Offset, Limit int
}

// TranscriptCue is one timed caption line in a TranscriptPage.
type TranscriptCue struct {
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

// TranscriptPage mirrors radio-cli's bounded transcript contract (#110).
type TranscriptPage struct {
	ID              string          `json:"id"`
	Kind            string          `json:"kind"`
	Source          *string         `json:"source"`
	Coverage        string          `json:"coverage"`
	Status          string          `json:"status"`
	RequestedFromMs *int64          `json:"requested_from_ms"`
	RequestedToMs   *int64          `json:"requested_to_ms"`
	CoveredRangesMs [][2]int64      `json:"covered_ranges_ms"`
	Items           []TranscriptCue `json:"items"`
	Total           int             `json:"total"`
	Offset          int             `json:"offset"`
	Limit           int             `json:"limit"`
	HasMore         bool            `json:"has_more"`
}

type transcriptFileKey struct {
	path          string
	modNano, size int64
}

type transcriptCacheMemEntry struct {
	key            transcriptFileKey
	complete       *transcriptCache
	partial        *partialTranscript
	prefixMaxEndMs []int64
}

var (
	transcriptMemMu  sync.Mutex
	transcriptMemLRU []transcriptCacheMemEntry
)

const transcriptMemMaxEntries = 16

func buildPrefixMaxEndMs(cues []model.PodcastTranscriptCue) []int64 {
	if len(cues) == 0 {
		return nil
	}
	out := make([]int64, len(cues))
	var maxEnd int64
	for i, c := range cues {
		maxEnd = max(maxEnd, c.EndMs)
		out[i] = maxEnd
	}
	return out
}

func lookupTranscriptMem(key transcriptFileKey) (transcriptCacheMemEntry, bool) {
	transcriptMemMu.Lock()
	defer transcriptMemMu.Unlock()
	for i := len(transcriptMemLRU) - 1; i >= 0; i-- {
		if transcriptMemLRU[i].key == key {
			e := transcriptMemLRU[i]
			if i != len(transcriptMemLRU)-1 {
				copy(transcriptMemLRU[i:], transcriptMemLRU[i+1:])
				transcriptMemLRU[len(transcriptMemLRU)-1] = e
			}
			return e, true
		}
	}
	return transcriptCacheMemEntry{}, false
}

func storeTranscriptMem(entry transcriptCacheMemEntry) {
	transcriptMemMu.Lock()
	defer transcriptMemMu.Unlock()
	if i := slices.IndexFunc(transcriptMemLRU, func(e transcriptCacheMemEntry) bool { return e.key.path == entry.key.path }); i >= 0 {
		transcriptMemLRU = append(slices.Delete(transcriptMemLRU, i, i+1), entry)
		return
	}
	if len(transcriptMemLRU) >= transcriptMemMaxEntries {
		transcriptMemLRU = append(transcriptMemLRU[1:], entry)
		return
	}
	transcriptMemLRU = append(transcriptMemLRU, entry)
}

func invalidateTranscriptMem(path string) {
	transcriptMemMu.Lock()
	defer transcriptMemMu.Unlock()
	if i := slices.IndexFunc(transcriptMemLRU, func(e transcriptCacheMemEntry) bool { return e.key.path == path }); i >= 0 {
		transcriptMemLRU = slices.Delete(transcriptMemLRU, i, i+1)
	}
}

func statTranscriptFile(path string) (transcriptFileKey, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return transcriptFileKey{}, false, nil
		}
		return transcriptFileKey{}, false, err
	}
	if info.Size() > maxTranscriptBytes {
		return transcriptFileKey{}, false, ErrSubtitleInvalid
	}
	return transcriptFileKey{path: path, modNano: info.ModTime().UnixNano(), size: info.Size()}, true, nil
}

// QueryCachedTranscript reads already-cached full or partial captions without side effects.
func QueryCachedTranscript(dataDir string, ep model.PodcastEpisode, q TranscriptQuery) (TranscriptPage, error) {
	if q.Limit <= 0 {
		q.Limit = 100
	} else if q.Limit > 1000 {
		q.Limit = 1000
	}
	q.Offset = max(0, q.Offset)
	if (q.FromMs != nil && *q.FromMs < 0) || (q.ToMs != nil && *q.ToMs < 0) || (q.FromMs != nil && q.ToMs != nil && *q.FromMs >= *q.ToMs) {
		return TranscriptPage{}, ErrInvalidTimeRange
	}
	page := TranscriptPage{
		ID: ep.ID, Kind: "podcast", Coverage: "none", Status: "missing",
		RequestedFromMs: q.FromMs, RequestedToMs: q.ToMs,
		CoveredRangesMs: [][2]int64{}, Items: []TranscriptCue{}, Offset: q.Offset, Limit: q.Limit,
	}

	cache, prefixMax, foundComplete, err := readCachedTranscriptStrict(dataDir, ep)
	if err != nil {
		return TranscriptPage{}, err
	}
	if foundComplete {
		src := firstNonEmpty(normalizeTranscriptSource(cache.Source), "feed")
		var endMs *int64
		if cache.EndMs > 0 {
			e := cache.EndMs
			endMs = &e
		} else if d := ep.EffectiveDurationMs(); d > 0 {
			endMs = &d
		}
		covered := [][2]int64{}
		if endMs != nil && *endMs > 0 {
			covered = [][2]int64{{0, *endMs}}
		}
		return buildTranscriptPage(page, src, "complete", covered, endMs, cache.Segments, prefixMax, q), nil
	}

	partial, partialPrefix, foundPartial, err := readPartialTranscriptCached(dataDir, ep)
	if err != nil {
		return TranscriptPage{}, err
	}
	if foundPartial {
		return buildTranscriptPage(page, "local-asr", "partial", windowsToRanges(partial.sortedWindows(), partial.EndMs), partial.EndMs, partial.Segments, partialPrefix, q), nil
	}
	return page, nil
}

func buildTranscriptPage(page TranscriptPage, source, coverage string, coveredRanges [][2]int64, endMs *int64, segments []model.PodcastTranscriptCue, prefixMaxEndMs []int64, q TranscriptQuery) TranscriptPage {
	hi := len(segments)
	if q.ToMs != nil {
		to := *q.ToMs
		hi = sort.Search(len(segments), func(i int) bool { return segments[i].StartMs >= to })
	}
	lo := 0
	if q.FromMs != nil && len(prefixMaxEndMs) == len(segments) {
		from := *q.FromMs
		lo = sort.Search(hi, func(i int) bool { return prefixMaxEndMs[i] > from })
	}
	items := make([]TranscriptCue, 0, min(q.Limit, max(0, hi-lo)))
	total := 0
	for i := lo; i < hi; i++ {
		seg := segments[i]
		if q.FromMs != nil && seg.EndMs <= *q.FromMs {
			continue
		}
		if total >= q.Offset && len(items) < q.Limit {
			items = append(items, TranscriptCue{StartMs: seg.StartMs, EndMs: seg.EndMs, Text: seg.Text})
		}
		total++
	}
	pastEOF := endMs != nil && q.FromMs != nil && *q.FromMs >= *endMs
	covered := !pastEOF && (coverage == "complete" || windowIsCovered(coveredRanges, endMs, q.FromMs, q.ToMs))
	status := "uncovered"
	if total > 0 {
		status = "ok"
	} else if covered {
		if source == "local-asr" {
			status = "no_speech"
		} else {
			status = "ok"
		}
	}
	srcCopy := source
	page.Source, page.Coverage, page.Status = &srcCopy, coverage, status
	if coveredRanges != nil {
		page.CoveredRangesMs = coveredRanges
	}
	page.Items, page.Total, page.HasMore = items, total, q.Offset+len(items) < total
	return page
}

func windowsToRanges(windows []int64, endMs *int64) [][2]int64 {
	if len(windows) == 0 {
		return [][2]int64{}
	}
	sorted := append([]int64(nil), windows...)
	slices.Sort(sorted)
	out := make([][2]int64, 0, len(sorted))
	for _, idx := range sorted {
		if idx < 0 {
			continue
		}
		start, end := idx*progressiveWindowMs, (idx+1)*progressiveWindowMs
		if endMs != nil && *endMs > 0 {
			if start >= *endMs {
				continue
			}
			end = min(end, *endMs)
		}
		if len(out) > 0 && out[len(out)-1][1] >= start {
			out[len(out)-1][1] = max(out[len(out)-1][1], end)
		} else {
			out = append(out, [2]int64{start, end})
		}
	}
	return out
}

func windowIsCovered(ranges [][2]int64, endMs, fromMs, toMs *int64) bool {
	if len(ranges) == 0 {
		return false
	}
	reqFrom := int64(0)
	if fromMs != nil {
		reqFrom = *fromMs
	}
	var reqTo int64
	switch {
	case toMs != nil:
		reqTo = *toMs
		if endMs != nil && *endMs > 0 {
			reqTo = min(reqTo, *endMs)
		}
	case endMs != nil && *endMs > 0:
		reqTo = *endMs
	default:
		return false
	}
	if reqFrom >= reqTo {
		return false
	}
	cursor := reqFrom
	for _, r := range ranges {
		if r[1] <= cursor {
			continue
		}
		if r[0] > cursor {
			return false
		}
		if cursor = r[1]; cursor >= reqTo {
			return true
		}
	}
	return cursor >= reqTo
}

func readCachedTranscriptStrict(dataDir string, ep model.PodcastEpisode) (transcriptCache, []int64, bool, error) {
	key, exists, err := statTranscriptFile(transcriptCachePath(dataDir, ep.ID))
	if err != nil || !exists {
		return transcriptCache{}, nil, false, err
	}
	if entry, ok := lookupTranscriptMem(key); ok && entry.complete != nil {
		if entry.complete.Media != ep.Media() {
			return transcriptCache{}, nil, false, nil
		}
		return *entry.complete, entry.prefixMaxEndMs, true, nil
	}
	data, err := readFileBounded(key.path, maxTranscriptBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return transcriptCache{}, nil, false, nil
		}
		return transcriptCache{}, nil, false, err
	}
	var cache transcriptCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return transcriptCache{}, nil, false, ErrSubtitleInvalid
	}
	if cache.Media != ep.Media() {
		return transcriptCache{}, nil, false, nil
	}
	if cache.Version == transcriptCacheVersionASR {
		if expected := expectedProgressiveWindows(cache.EndMs); normalizeTranscriptSource(cache.Source) != "local-asr" || expected <= 0 || cache.CoveredWindows != expected {
			return transcriptCache{}, nil, false, nil
		}
	} else if cache.Version != transcriptCacheVersionLegacy {
		return transcriptCache{}, nil, false, nil
	}
	if len(cache.Segments) > maxTranscriptCues {
		return transcriptCache{}, nil, false, ErrSubtitleInvalid
	}
	if len(cache.Segments) > 0 {
		if err := validateCues(cache.Segments); err != nil {
			return transcriptCache{}, nil, false, err
		}
	}
	cCopy := cache
	prefix := buildPrefixMaxEndMs(cCopy.Segments)
	storeTranscriptMem(transcriptCacheMemEntry{key: key, complete: &cCopy, prefixMaxEndMs: prefix})
	return cache, prefix, true, nil
}

func readPartialTranscriptCached(dataDir string, ep model.PodcastEpisode) (*partialTranscript, []int64, bool, error) {
	key, exists, err := statTranscriptFile(partialTranscriptPath(dataDir, ep.ID))
	if err != nil || !exists {
		return nil, nil, false, err
	}
	if entry, ok := lookupTranscriptMem(key); ok && entry.partial != nil {
		if entry.partial.Media != ep.Media() {
			return nil, nil, false, nil
		}
		return entry.partial, entry.prefixMaxEndMs, true, nil
	}
	pt, ok, err := readPartialTranscript(dataDir, ep)
	if err != nil || !ok {
		return pt, nil, ok, err
	}
	prefix := buildPrefixMaxEndMs(pt.Segments)
	storeTranscriptMem(transcriptCacheMemEntry{key: key, partial: pt, prefixMaxEndMs: prefix})
	return pt, prefix, true, nil
}

func CachedSearchCues(dir string, ep model.PodcastEpisode) (TranscriptResult, bool, error) {
	cache, _, ok, err := readCachedTranscriptStrict(dir, ep)
	if err != nil {
		return TranscriptResult{}, false, err
	}
	if ok {
		src := normalizeTranscriptSource(cache.Source)
		if src != "import" && src != "local-asr" {
			src = "feed"
		}
		return TranscriptResult{Cues: cache.Segments, Source: src, Complete: true}, true, nil
	}
	partial, _, ok, err := readPartialTranscriptCached(dir, ep)
	if err != nil || !ok {
		return TranscriptResult{}, false, err
	}
	return TranscriptResult{Cues: partial.Segments, Source: "local-asr"}, true, nil
}
