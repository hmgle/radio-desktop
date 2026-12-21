package podcast

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"sync"

	"radio-desktop/internal/model"
)

// ErrInvalidTimeRange is returned when a transcript query has from >= to or negative bounds.
var ErrInvalidTimeRange = errors.New("radio:invalidTimeRange")

// TranscriptQuery specifies a strictly read-only, bounded slice over cached captions.
type TranscriptQuery struct {
	FromMs *int64
	ToMs   *int64
	Offset int
	Limit  int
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
	Coverage        string          `json:"coverage"` // "none" | "partial" | "complete"
	Status          string          `json:"status"`   // "missing" | "ok" | "no_speech" | "uncovered"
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
	path    string
	modNano int64
	size    int64
}

type transcriptCacheMemEntry struct {
	key      transcriptFileKey
	complete *transcriptCache
	partial  *partialTranscript
}

var (
	transcriptMemMu  sync.Mutex
	transcriptMemLRU []transcriptCacheMemEntry
)

const transcriptMemMaxEntries = 16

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
	for i := range transcriptMemLRU {
		if transcriptMemLRU[i].key.path == entry.key.path {
			copy(transcriptMemLRU[i:], transcriptMemLRU[i+1:])
			transcriptMemLRU[len(transcriptMemLRU)-1] = entry
			return
		}
	}
	if len(transcriptMemLRU) >= transcriptMemMaxEntries {
		copy(transcriptMemLRU, transcriptMemLRU[1:])
		transcriptMemLRU[len(transcriptMemLRU)-1] = entry
		return
	}
	transcriptMemLRU = append(transcriptMemLRU, entry)
}

// QueryCachedTranscript reads already-cached full or partial captions for ep
// without starting ASR, fetching remote audio/transcripts, or mutating progress.
func QueryCachedTranscript(dataDir string, ep model.PodcastEpisode, q TranscriptQuery) (TranscriptPage, error) {
	if q.Limit <= 0 {
		q.Limit = 100
	}
	if q.Limit > 1000 {
		q.Limit = 1000
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	if q.FromMs != nil && *q.FromMs < 0 {
		return TranscriptPage{}, ErrInvalidTimeRange
	}
	if q.ToMs != nil && *q.ToMs < 0 {
		return TranscriptPage{}, ErrInvalidTimeRange
	}
	if q.FromMs != nil && q.ToMs != nil && *q.FromMs >= *q.ToMs {
		return TranscriptPage{}, ErrInvalidTimeRange
	}

	page := TranscriptPage{
		ID:              ep.ID,
		Kind:            "podcast",
		Coverage:        "none",
		Status:          "missing",
		RequestedFromMs: q.FromMs,
		RequestedToMs:   q.ToMs,
		CoveredRangesMs: [][2]int64{},
		Items:           []TranscriptCue{},
		Offset:          q.Offset,
		Limit:           q.Limit,
	}

	// 1. Check complete cache first.
	cache, foundComplete, err := readCachedTranscriptStrict(dataDir, ep)
	if err != nil {
		return TranscriptPage{}, err
	}
	if foundComplete {
		src := normalizeTranscriptSource(cache.Source)
		if src == "" {
			src = "feed"
		}
		var endMs *int64
		if cache.EndMs > 0 {
			e := cache.EndMs
			endMs = &e
		} else if d := ep.EffectiveDurationMs(); d > 0 {
			endMs = &d
		}
		var covered [][2]int64
		if endMs != nil && *endMs > 0 {
			covered = [][2]int64{{0, *endMs}}
		} else {
			covered = [][2]int64{}
		}
		return buildTranscriptPage(page, src, "complete", covered, endMs, cache.Segments, q), nil
	}

	// 2. Fall back to partial ASR checkpoint without triggering transcription.
	// Uses readPartialTranscript so NDJSON append-log checkpoints are decoded
	// identically to progressive playback and source is always canonical "local-asr".
	partial, foundPartial, err := readPartialTranscriptCached(dataDir, ep)
	if err != nil {
		return TranscriptPage{}, err
	}
	if foundPartial {
		covered := windowsToRanges(partial.sortedWindows(), partial.EndMs)
		return buildTranscriptPage(page, "local-asr", "partial", covered, partial.EndMs, partial.Segments, q), nil
	}

	return page, nil
}

func buildTranscriptPage(
	page TranscriptPage,
	source string,
	coverage string,
	coveredRanges [][2]int64,
	endMs *int64,
	segments []model.PodcastTranscriptCue,
	q TranscriptQuery,
) TranscriptPage {
	// Segments are sorted by StartMs ASC. Binary-search the upper bound for ToMs
	// and collect only the requested [Offset, Offset+Limit) window without
	// allocating a full filtered slice.
	hi := len(segments)
	if q.ToMs != nil {
		to := *q.ToMs
		hi = sort.Search(len(segments), func(i int) bool {
			return segments[i].StartMs >= to
		})
	}
	items := make([]TranscriptCue, 0, min(q.Limit, hi))
	total := 0
	for i := range hi {
		seg := segments[i]
		if q.FromMs != nil && seg.EndMs <= *q.FromMs {
			continue
		}
		if total >= q.Offset && len(items) < q.Limit {
			items = append(items, TranscriptCue{
				StartMs: seg.StartMs,
				EndMs:   seg.EndMs,
				Text:    seg.Text,
			})
		}
		total++
	}
	hasMore := q.Offset+len(items) < total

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
	page.Source = &srcCopy
	page.Coverage = coverage
	page.Status = status
	if coveredRanges != nil {
		page.CoveredRangesMs = coveredRanges
	}
	page.Items = items
	page.Total = total
	page.HasMore = hasMore
	return page
}

func windowsToRanges(windows []int64, endMs *int64) [][2]int64 {
	if len(windows) == 0 {
		return [][2]int64{}
	}
	sorted := append([]int64(nil), windows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	out := make([][2]int64, 0, len(sorted))
	for _, idx := range sorted {
		if idx < 0 {
			continue
		}
		start := idx * progressiveWindowMs
		end := (idx + 1) * progressiveWindowMs
		if endMs != nil && *endMs > 0 {
			if start >= *endMs {
				continue
			}
			if end > *endMs {
				end = *endMs
			}
		}
		if len(out) > 0 && out[len(out)-1][1] >= start {
			if end > out[len(out)-1][1] {
				out[len(out)-1][1] = end
			}
		} else {
			out = append(out, [2]int64{start, end})
		}
	}
	return out
}

func windowIsCovered(ranges [][2]int64, endMs *int64, fromMs, toMs *int64) bool {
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
		if endMs != nil && *endMs > 0 && reqTo > *endMs {
			reqTo = *endMs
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
		cursor = r[1]
		if cursor >= reqTo {
			return true
		}
	}
	return cursor >= reqTo
}

func readCachedTranscriptStrict(dataDir string, ep model.PodcastEpisode) (transcriptCache, bool, error) {
	p := transcriptCachePath(dataDir, ep.ID)
	info, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return transcriptCache{}, false, nil
		}
		return transcriptCache{}, false, err
	}
	if info.Size() > maxTranscriptBytes {
		return transcriptCache{}, false, ErrSubtitleInvalid
	}
	key := transcriptFileKey{path: p, modNano: info.ModTime().UnixNano(), size: info.Size()}
	if entry, ok := lookupTranscriptMem(key); ok && entry.complete != nil {
		c := *entry.complete
		if c.Media != ep.Media() {
			return transcriptCache{}, false, nil
		}
		return c, true, nil
	}
	f, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) {
			return transcriptCache{}, false, nil
		}
		return transcriptCache{}, false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTranscriptBytes+1))
	if err != nil {
		return transcriptCache{}, false, err
	}
	if int64(len(data)) > maxTranscriptBytes {
		return transcriptCache{}, false, ErrSubtitleInvalid
	}
	var cache transcriptCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return transcriptCache{}, false, ErrSubtitleInvalid
	}
	if cache.Media != ep.Media() {
		return transcriptCache{}, false, nil
	}
	if cache.Version == transcriptCacheVersionASR {
		expected := expectedProgressiveWindows(cache.EndMs)
		if normalizeTranscriptSource(cache.Source) != "local-asr" || expected <= 0 || cache.CoveredWindows != expected {
			return transcriptCache{}, false, nil
		}
	} else if cache.Version != transcriptCacheVersionLegacy {
		return transcriptCache{}, false, nil
	}
	if len(cache.Segments) > maxTranscriptCues {
		return transcriptCache{}, false, ErrSubtitleInvalid
	}
	if len(cache.Segments) > 0 {
		if err := validateCues(cache.Segments); err != nil {
			return transcriptCache{}, false, err
		}
	}
	cCopy := cache
	storeTranscriptMem(transcriptCacheMemEntry{key: key, complete: &cCopy})
	return cache, true, nil
}

func readPartialTranscriptCached(dataDir string, ep model.PodcastEpisode) (*partialTranscript, bool, error) {
	p := partialTranscriptPath(dataDir, ep.ID)
	info, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if info.Size() > maxTranscriptBytes {
		return nil, false, ErrSubtitleInvalid
	}
	key := transcriptFileKey{path: p, modNano: info.ModTime().UnixNano(), size: info.Size()}
	if entry, ok := lookupTranscriptMem(key); ok && entry.partial != nil {
		if entry.partial.Media != ep.Media() {
			return nil, false, nil
		}
		return entry.partial, true, nil
	}
	pt, ok, err := readPartialTranscript(dataDir, ep)
	if err != nil || !ok {
		return pt, ok, err
	}
	storeTranscriptMem(transcriptCacheMemEntry{key: key, partial: pt})
	return pt, true, nil
}

// CachedSearchCues reads the same media-bound snapshots as QueryCachedTranscript
// once per episode, without paging through and re-parsing the entire file.
func CachedSearchCues(dir string, ep model.PodcastEpisode) (TranscriptResult, bool, error) {
	cache, ok, err := readCachedTranscriptStrict(dir, ep)
	if err != nil {
		return TranscriptResult{}, false, err
	}
	if ok {
		source := normalizeTranscriptSource(cache.Source)
		switch source {
		case "import", "local-asr":
		default:
			source = "feed"
		}
		return TranscriptResult{Cues: cache.Segments, Source: source, Complete: true}, true, nil
	}
	partial, ok, err := readPartialTranscriptCached(dir, ep)
	if err != nil || !ok {
		return TranscriptResult{}, false, err
	}
	return TranscriptResult{Cues: partial.Segments, Source: "local-asr"}, true, nil
}
