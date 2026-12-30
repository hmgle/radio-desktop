package podcast

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"radio-desktop/internal/model"
)

const (
	maxTranscriptBytes           = 10 << 20
	maxTranscriptCues            = 100_000
	transcriptCacheVersionLegacy = 1
	transcriptCacheVersionASR    = 2
	transcriptMemMaxEntries      = 16
	transcriptMemMaxBytes        = 32 << 20
)

var (
	ErrSubtitleInvalid      = errors.New("radio:podcastSubtitleInvalid")
	ErrSubtitleMissing      = errors.New("radio:podcastSubtitleMissing")
	ErrSubtitleChanged      = errors.New("radio:podcastSubtitleChanged")
	ErrSubtitleBusy         = errors.New("radio:podcastSubtitleBusy")
	ErrSubtitleDownloadBusy = errors.New("radio:podcastDownloadBusy")
	ErrSubtitleWindowFailed = errors.New("radio:podcastSubtitleWindowFailed")
	ErrInvalidTimeRange     = errors.New("radio:invalidTimeRange")
	transcriptWriteMu       sync.Mutex
	transcriptMemMu         sync.Mutex
	transcriptMemLRU        []transcriptCacheMemEntry
	transcriptMemBytes      int64
	transcriptMemLimit      = int64(transcriptMemMaxBytes)
	subtitleEscaper         = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "&", "&amp;", "<", "&lt;", ">", "&gt;")
)

type TranscriptResult struct {
	Cues     []model.PodcastTranscriptCue `json:"cues"`
	Source   string                       `json:"source"`
	Complete bool                         `json:"complete"`
}

type TranscriptQuery struct {
	FromMs, ToMs  *int64
	Offset, Limit int
}

type TranscriptCue struct {
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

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

type transcriptCache struct {
	Version        int                          `json:"version"`
	Media          model.PodcastEpisodeMedia    `json:"media"`
	Source         string                       `json:"source"`
	EndMs          int64                        `json:"endMs,omitempty"`
	CoveredWindows int                          `json:"coveredWindows,omitempty"`
	Segments       []model.PodcastTranscriptCue `json:"segments"`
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
	estBytes       int64
}

func transcriptCacheDir(dataDir string) string {
	return filepath.Join(dataDir, "podcasts", "transcripts")
}
func transcriptCacheHash(id string) string {
	s := sha256.Sum256([]byte(id))
	return hex.EncodeToString(s[:])
}
func transcriptCachePath(dataDir, id string) string {
	return filepath.Join(transcriptCacheDir(dataDir), transcriptCacheHash(id)+".json")
}
func normalizeTranscriptSource(raw string) string {
	return pick(strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://"), "feed", raw)
}
func cmpCue(a, b model.PodcastTranscriptCue) int {
	return cmp.Or(cmp.Compare(a.StartMs, b.StartMs), cmp.Compare(a.EndMs, b.EndMs))
}
func FormatWebVTT(c []model.PodcastTranscriptCue) string {
	return formatSubtitles(c, nil, nil, "original", false)
}
func FormatSRT(c []model.PodcastTranscriptCue) string {
	return formatSubtitles(c, nil, nil, "original", true)
}
func FormatWebVTTWithTranslations(c []model.PodcastTranscriptCue, tr map[string]string, k func(model.PodcastTranscriptCue) string, mode string) string {
	return formatSubtitles(c, tr, k, mode, false)
}
func FormatSRTWithTranslations(c []model.PodcastTranscriptCue, tr map[string]string, k func(model.PodcastTranscriptCue) string, mode string) string {
	return formatSubtitles(c, tr, k, mode, true)
}
func ExportTranscript(c []model.PodcastTranscriptCue, p string) error {
	return ExportTranscriptWithTranslations(c, nil, nil, "original", p)
}
func ImportTranscript(dir string, ep model.PodcastEpisode, p string) ([]model.PodcastTranscriptCue, error) {
	return ImportTranscriptChecked(dir, ep, p, nil)
}
func (c *Client) LoadTranscript(ctx context.Context, dir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, error) {
	res, err := c.LoadTranscriptDetailed(ctx, dir, ep)
	return res.Cues, err
}
func HasFeedTranscript(ep model.PodcastEpisode) bool {
	return slices.ContainsFunc(ep.Transcripts, func(r model.PodcastTranscriptRef) bool { return supportedTranscriptMIME(r.Mime) })
}
func saveCachedTranscript(dir string, ep model.PodcastEpisode, src string, cues []model.PodcastTranscriptCue) ([]model.PodcastTranscriptCue, error) {
	return writeTranscriptCache(dir, ep, transcriptCache{Version: transcriptCacheVersionLegacy, Media: ep.Media(), Source: src}, cues, nil)
}

func readFileBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	return data, pick[error](int64(len(data)) > limit, ErrSubtitleInvalid, nil)
}

func marshalBoundedJSON(v any, strip func() bool, appendNL, enforceLimit bool) ([]byte, error) {
	marshal := func() ([]byte, error) {
		b, err := json.Marshal(v)
		if err == nil && appendNL {
			b = append(b, '\n')
		}
		return b, err
	}
	data, err := marshal()
	if err == nil && int64(len(data)) > maxTranscriptBytes && strip != nil && strip() {
		data, err = marshal()
	}
	if err == nil && enforceLimit && int64(len(data)) > maxTranscriptBytes {
		return nil, ErrSubtitleInvalid
	}
	return data, err
}

func walkManagedTranscriptCache(dataDir string, protectedIDs []string, visit func(path string, size int64, protected bool)) {
	dir := transcriptCacheDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	protected := make(map[string]struct{}, len(protectedIDs))
	for _, id := range protectedIDs {
		if id != "" {
			protected[transcriptCacheHash(id)] = struct{}{}
		}
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		hash, ok := strings.CutSuffix(entry.Name(), ".partial.json")
		if !ok {
			hash, ok = strings.CutSuffix(entry.Name(), ".json")
		}
		if !ok || len(hash) != 64 || strings.ContainsFunc(hash, func(r rune) bool { return !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) }) {
			continue
		}
		info, ierr := entry.Info()
		isProt := hasKey(protected, hash)
		if ierr != nil || !info.Mode().IsRegular() {
			if isProt {
				visit(filepath.Join(dir, entry.Name()), 0, true)
			}
			continue
		}
		visit(filepath.Join(dir, entry.Name()), info.Size(), isProt)
	}
}

func TranscriptCacheStats(dataDir string, protectedEpisodeIDs ...string) (totalCount int, totalBytes int64, reclaimCount int, reclaimBytes int64) {
	walkManagedTranscriptCache(dataDir, protectedEpisodeIDs, func(_ string, sz int64, prot bool) {
		totalCount, totalBytes = totalCount+1, totalBytes+sz
		if !prot {
			reclaimCount, reclaimBytes = reclaimCount+1, reclaimBytes+sz
		}
	})
	return
}

func CleanupTranscriptCache(dataDir string, protectedEpisodeIDs ...string) (removed int, freedBytes int64, skipped int, firstErr error) {
	transcriptWriteMu.Lock()
	defer transcriptWriteMu.Unlock()
	walkManagedTranscriptCache(dataDir, protectedEpisodeIDs, func(fp string, sz int64, prot bool) {
		if prot {
			skipped++
			return
		}
		if err := os.Remove(fp); err != nil {
			if !os.IsNotExist(err) {
				firstErr = cmp.Or(firstErr, err)
			}
			return
		}
		invalidateTranscriptMem(fp)
		removed, freedBytes = removed+1, freedBytes+sz
	})
	return
}

func RemoveTranscriptCaches(dataDir, episodeID string) error {
	if strings.TrimSpace(episodeID) == "" {
		return nil
	}
	transcriptWriteMu.Lock()
	defer transcriptWriteMu.Unlock()
	var firstErr error
	for _, p := range [2]string{transcriptCachePath(dataDir, episodeID), partialTranscriptPath(dataDir, episodeID)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			firstErr = cmp.Or(firstErr, err)
		}
		invalidateTranscriptMem(p)
	}
	return firstErr
}

func validateCues(cues []model.PodcastTranscriptCue) error {
	if len(cues) > maxTranscriptCues {
		return ErrSubtitleInvalid
	}
	sorted := true
	for i := range cues {
		if cues[i].EndMs <= cues[i].StartMs {
			return ErrSubtitleInvalid
		}
		orig := cues[i].Text
		if !isCleanCollapsedText(orig) {
			if cues[i].Text = collapseWhitespace(orig); cues[i].Text == "" {
				return ErrSubtitleInvalid
			}
		}
		if len(cues[i].Words) > 0 {
			if cues[i].Text != orig {
				cues[i].Words = nil
			} else {
				cues[i].Words = model.SanitizeCueWords(cues[i].Text, cues[i].EndMs-cues[i].StartMs, cues[i].Words)
			}
		}
		if sorted && i > 0 && cmpCue(cues[i-1], cues[i]) > 0 {
			sorted = false
		}
	}
	if !sorted {
		slices.SortFunc(cues, cmpCue)
	}
	return nil
}

func nextSubtitleLine(s string) (string, string) {
	for i := range len(s) {
		if s[i] == '\n' {
			return s[:i], s[i+1:]
		}
		if s[i] == '\r' {
			return s[:i], s[i+pick(i+1 < len(s) && s[i+1] == '\n', 2, 1):]
		}
	}
	return s, ""
}

func ParseTranscript(data []byte) ([]model.PodcastTranscriptCue, error) {
	if int64(len(data)) > maxTranscriptBytes || !utf8.Valid(data) {
		return nil, ErrSubtitleInvalid
	}
	s := strings.TrimPrefix(string(data), "\ufeff")
	cues := make([]model.PodcastTranscriptCue, 0, min(max(len(s)/64, 16), 4096))
	var block []string
	var bodyBuf strings.Builder

	flushBlock := func() error {
		defer func() { block = block[:0] }()
		for len(block) > 0 && strings.TrimSpace(block[0]) == "" {
			block = block[1:]
		}
		for len(block) > 0 && strings.TrimSpace(block[len(block)-1]) == "" {
			block = block[:len(block)-1]
		}
		if len(block) == 0 {
			return nil
		}
		if first := strings.TrimSpace(block[0]); first == "" || strings.HasPrefix(first, "NOTE") || strings.HasPrefix(first, "STYLE") || strings.HasPrefix(first, "REGION") {
			return nil
		}
		arrowIdx := slices.IndexFunc(block, func(l string) bool { return strings.Contains(l, "-->") })
		if arrowIdx < 0 {
			return nil
		}
		left, right, _ := strings.Cut(block[arrowIdx], "-->")
		startMs, err := parseSubtitleTimestamp(strings.TrimSpace(left))
		if err != nil {
			return err
		}
		endTok := strings.TrimSpace(right)
		if sp := strings.IndexAny(endTok, " \t"); sp >= 0 {
			endTok = endTok[:sp]
		}
		endMs, err := parseSubtitleTimestamp(endTok)
		if err != nil || endMs <= startMs {
			return ErrSubtitleInvalid
		}
		restLines, body := block[arrowIdx+1:], ""
		if len(restLines) == 1 {
			body = restLines[0]
		} else if len(restLines) > 1 {
			bodyBuf.Reset()
			for i, l := range restLines {
				if i > 0 {
					bodyBuf.WriteByte('\n')
				}
				bodyBuf.WriteString(l)
			}
			body = bodyBuf.String()
		}
		if body == "" {
			return nil
		}
		if body = htmlToPlain(body); body == "" {
			return nil
		}
		cues = append(cues, model.PodcastTranscriptCue{StartMs: startMs, EndMs: endMs, Text: body})
		return pick[error](len(cues) > maxTranscriptCues, ErrSubtitleInvalid, nil)
	}

	for len(s) > 0 {
		var line string
		line, s = nextSubtitleLine(s)
		if line == "" {
			if len(block) > 0 {
				if err := flushBlock(); err != nil {
					return nil, err
				}
			}
			continue
		}
		block = append(block, line)
	}
	if len(block) > 0 {
		if err := flushBlock(); err != nil {
			return nil, err
		}
	}
	if len(cues) == 0 {
		return nil, ErrSubtitleInvalid
	}
	return cues, validateCues(cues)
}

func parseASCIIUint(s string) (int64, bool) {
	if s == "" || len(s) > 18 {
		return 0, false
	}
	var n int64
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int64(s[i]-'0')
	}
	return n, true
}

func parseSubtitleTimestamp(raw string) (int64, error) {
	var totalMs int64
	for partIdx := 0; ; partIdx++ {
		head, tail, hasColon := strings.Cut(raw, ":")
		if !hasColon {
			sep := strings.IndexAny(raw, ".,")
			if partIdx < 1 || partIdx > 2 || sep <= 0 || len(raw)-sep-1 != 3 {
				return 0, ErrSubtitleInvalid
			}
			sec, ok1 := parseASCIIUint(raw[:sep])
			ms, ok2 := parseASCIIUint(raw[sep+1:])
			if !ok1 || !ok2 || sec >= 60 {
				return 0, ErrSubtitleInvalid
			}
			return totalMs*60 + sec*1000 + ms, nil
		}
		n, ok := parseASCIIUint(head)
		if partIdx >= 2 || !ok || ((partIdx > 0 || strings.IndexByte(tail, ':') < 0) && n >= 60) {
			return 0, ErrSubtitleInvalid
		}
		totalMs, raw = totalMs*60+n*1000, tail
	}
}

// ---- Transcript LRU Cache & Query ----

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

func estimateTranscriptCuesBytes(cues []model.PodcastTranscriptCue) int64 {
	total := int64(len(cues)) * 64
	for i := range cues {
		total += int64(len(cues[i].Text)) + int64(len(cues[i].Words))*24
	}
	return total
}

func estimateTranscriptMemBytes(entry transcriptCacheMemEntry) int64 {
	est := int64(256) + int64(len(entry.key.path)) + int64(len(entry.prefixMaxEndMs))*8
	if entry.complete != nil {
		est += estimateTranscriptCuesBytes(entry.complete.Segments)
	}
	if entry.partial != nil {
		est += estimateTranscriptCuesBytes(entry.partial.Segments) + int64(len(entry.partial.Windows))*8
	}
	return est
}

func deleteTranscriptMemAtLocked(i int) {
	transcriptMemBytes -= transcriptMemLRU[i].estBytes
	copy(transcriptMemLRU[i:], transcriptMemLRU[i+1:])
	transcriptMemLRU[len(transcriptMemLRU)-1] = transcriptCacheMemEntry{}
	transcriptMemLRU = transcriptMemLRU[:len(transcriptMemLRU)-1]
}

func storeTranscriptMem(entry transcriptCacheMemEntry) {
	if entry.estBytes <= 0 {
		entry.estBytes = estimateTranscriptMemBytes(entry)
	}
	transcriptMemMu.Lock()
	defer transcriptMemMu.Unlock()
	if i := slices.IndexFunc(transcriptMemLRU, func(e transcriptCacheMemEntry) bool { return e.key.path == entry.key.path }); i >= 0 {
		deleteTranscriptMemAtLocked(i)
	}
	transcriptMemLRU = append(transcriptMemLRU, entry)
	transcriptMemBytes += entry.estBytes
	for len(transcriptMemLRU) > 1 && (len(transcriptMemLRU) > transcriptMemMaxEntries || transcriptMemBytes > transcriptMemLimit) {
		deleteTranscriptMemAtLocked(0)
	}
}

func invalidateTranscriptMem(path string) {
	transcriptMemMu.Lock()
	defer transcriptMemMu.Unlock()
	if i := slices.IndexFunc(transcriptMemLRU, func(e transcriptCacheMemEntry) bool { return e.key.path == path }); i >= 0 {
		deleteTranscriptMemAtLocked(i)
	}
}

func statTranscriptFile(path string) (transcriptFileKey, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return transcriptFileKey{}, false, pick[error](os.IsNotExist(err), nil, err)
	}
	if info.Size() > maxTranscriptBytes {
		return transcriptFileKey{}, false, ErrSubtitleInvalid
	}
	return transcriptFileKey{path, info.ModTime().UnixNano(), info.Size()}, true, nil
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
		return transcriptCache{}, nil, false, pick[error](os.IsNotExist(err), nil, err)
	}
	var cache transcriptCache
	if json.Unmarshal(data, &cache) != nil {
		return transcriptCache{}, nil, false, ErrSubtitleInvalid
	}
	exp := expectedProgressiveWindows(cache.EndMs)
	if cache.Media != ep.Media() ||
		(cache.Version == transcriptCacheVersionASR && (normalizeTranscriptSource(cache.Source) != "local-asr" || exp <= 0 || cache.CoveredWindows != exp)) ||
		(cache.Version != transcriptCacheVersionASR && cache.Version != transcriptCacheVersionLegacy) {
		return transcriptCache{}, nil, false, nil
	}
	if len(cache.Segments) > maxTranscriptCues || (len(cache.Segments) > 0 && validateCues(cache.Segments) != nil) {
		return transcriptCache{}, nil, false, ErrSubtitleInvalid
	}
	cCopy, prefix := cache, buildPrefixMaxEndMs(cache.Segments)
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

func readCachedTranscript(dataDir string, ep model.PodcastEpisode) (TranscriptResult, bool) {
	c, _, ok, err := readCachedTranscriptStrict(dataDir, ep)
	if err != nil || !ok || len(c.Segments) == 0 {
		return TranscriptResult{}, false
	}
	normSrc := normalizeTranscriptSource(c.Source)
	if c.Version == transcriptCacheVersionLegacy && (strings.HasPrefix(c.Source, "http://") || strings.HasPrefix(c.Source, "https://")) &&
		!slices.ContainsFunc(ep.Transcripts, func(ref model.PodcastTranscriptRef) bool { return ref.URL == c.Source }) {
		return TranscriptResult{}, false
	}
	if c.Version == transcriptCacheVersionLegacy && normSrc == "local-asr" {
		if durMs := ep.EffectiveDurationMs(); durMs > 0 {
			lastEnd := c.Segments[len(c.Segments)-1].EndMs
			if gap := durMs - lastEnd; gap >= 2*progressiveWindowMs && (lastEnd*100 < durMs*85 || gap >= 120_000) {
				return TranscriptResult{Cues: c.Segments, Source: "partial"}, true
			}
		}
	}
	return TranscriptResult{Cues: c.Segments, Source: normSrc, Complete: true}, true
}

func loadCachedTranscriptWithSource(dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, string, bool) {
	if res, ok := readCachedTranscript(dataDir, ep); ok && res.Complete {
		return res.Cues, res.Source, true
	}
	return nil, "", false
}

func saveCompleteASRTranscript(dataDir string, ep model.PodcastEpisode, cues []model.PodcastTranscriptCue, endMs int64, coveredWindows int) ([]model.PodcastTranscriptCue, error) {
	if expected := expectedProgressiveWindows(endMs); expected <= 0 || coveredWindows != expected {
		return nil, ErrSubtitleInvalid
	}
	return writeTranscriptCache(dataDir, ep, transcriptCache{Version: transcriptCacheVersionASR, Media: ep.Media(), Source: "local-asr", EndMs: endMs, CoveredWindows: coveredWindows}, cues, nil)
}

func writeTranscriptCache(dataDir string, ep model.PodcastEpisode, header transcriptCache, cues []model.PodcastTranscriptCue, validate func() error) ([]model.PodcastTranscriptCue, error) {
	cp := slices.Clone(cues)
	if err := validateCues(cp); err != nil {
		return nil, err
	}
	transcriptWriteMu.Lock()
	defer transcriptWriteMu.Unlock()
	if validate != nil {
		if err := validate(); err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(header.Source, "http://") || strings.HasPrefix(header.Source, "https://") {
		if existing, _, ok := loadCachedTranscriptWithSource(dataDir, ep); ok {
			return existing, nil
		}
	}
	header.Segments = cp
	payload, err := marshalBoundedJSON(&header, func() bool {
		if !model.HasAnyCueWords(cp) {
			return false
		}
		cp = model.StripCueWords(cp)
		header.Segments = cp
		return true
	}, false, true)
	if err != nil {
		return nil, err
	}
	target := transcriptCachePath(dataDir, ep.ID)
	if err := writeFileAtomic(target, payload, 0o644); err != nil {
		return nil, err
	}
	invalidateTranscriptMem(target)
	return cp, nil
}

func ImportTranscriptChecked(dataDir string, ep model.PodcastEpisode, filePath string, validate func() error) ([]model.PodcastTranscriptCue, error) {
	data, err := readFileBounded(filePath, maxTranscriptBytes)
	if err != nil {
		return nil, err
	}
	cues, err := ParseTranscript(data)
	if err != nil {
		return nil, err
	}
	return writeTranscriptCache(dataDir, ep, transcriptCache{Version: transcriptCacheVersionLegacy, Media: ep.Media(), Source: "import"}, cues, validate)
}

func LoadCachedOrPartialTranscript(dataDir string, ep model.PodcastEpisode) (TranscriptResult, bool) {
	if cached, ok := readCachedTranscript(dataDir, ep); ok && cached.Complete {
		return cached, true
	} else if partial, pok := LoadPartialTranscript(dataDir, ep); pok {
		return TranscriptResult{Cues: partial, Source: "partial"}, true
	} else {
		return cached, ok
	}
}

func (c *Client) LoadTranscriptDetailed(ctx context.Context, dataDir string, ep model.PodcastEpisode) (TranscriptResult, error) {
	if res, ok := LoadCachedOrPartialTranscript(dataDir, ep); ok {
		return res, nil
	}
	return c.fetchFeedTranscript(ctx, dataDir, ep)
}

func (c *Client) LoadFeedTranscript(ctx context.Context, dataDir string, ep model.PodcastEpisode) (TranscriptResult, error) {
	if cached, src, ok := loadCachedTranscriptWithSource(dataDir, ep); ok {
		return TranscriptResult{Cues: cached, Source: src, Complete: true}, nil
	}
	return c.fetchFeedTranscript(ctx, dataDir, ep)
}

func supportedTranscriptMIME(raw string) bool {
	mime, _, _ := strings.Cut(raw, ";")
	m := strings.ToLower(strings.TrimSpace(mime))
	return m == "text/vtt" || m == "application/x-subrip" || m == "text/srt"
}

func (c *Client) fetchFeedTranscript(ctx context.Context, dataDir string, ep model.PodcastEpisode) (TranscriptResult, error) {
	var lastErr error
	for _, ref := range ep.Transcripts {
		if !supportedTranscriptMIME(ref.Mime) {
			continue
		}
		data, err := c.getBounded(ctx, ref.URL, maxTranscriptBytes)
		if err != nil {
			if ctx.Err() != nil {
				return TranscriptResult{}, ctx.Err()
			}
			lastErr = err
			continue
		}
		cues, err := ParseTranscript(data)
		if err != nil {
			lastErr = err
			continue
		}
		saved, err := saveCachedTranscript(dataDir, ep, ref.URL, cues)
		if err != nil {
			return TranscriptResult{}, err
		}
		return TranscriptResult{Cues: saved, Source: "feed", Complete: true}, nil
	}
	return TranscriptResult{}, cmp.Or(lastErr, ErrSubtitleMissing)
}

func QueryCachedTranscript(dataDir string, ep model.PodcastEpisode, q TranscriptQuery) (TranscriptPage, error) {
	q.Limit, q.Offset = pick(q.Limit <= 0, 100, min(q.Limit, 1000)), max(0, q.Offset)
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
		var endMs *int64
		covered := [][2]int64{}
		if e := cmp.Or(cache.EndMs, ep.EffectiveDurationMs()); e > 0 {
			endMs, covered = &e, [][2]int64{{0, e}}
		}
		return buildTranscriptPage(page, cmp.Or(normalizeTranscriptSource(cache.Source), "feed"), "complete", covered, endMs, cache.Segments, prefixMax, q), nil
	}
	partial, partialPrefix, foundPartial, err := readPartialTranscriptCached(dataDir, ep)
	if err != nil || !foundPartial {
		return page, err
	}
	return buildTranscriptPage(page, "local-asr", "partial", windowsToRanges(partial.sortedWindows(), partial.EndMs), partial.EndMs, partial.Segments, partialPrefix, q), nil
}

func buildTranscriptPage(page TranscriptPage, source, coverage string, coveredRanges [][2]int64, endMs *int64, segments []model.PodcastTranscriptCue, prefixMaxEndMs []int64, q TranscriptQuery) TranscriptPage {
	hi, lo := len(segments), 0
	if q.ToMs != nil {
		to := *q.ToMs
		hi = sort.Search(len(segments), func(i int) bool { return segments[i].StartMs >= to })
	}
	if q.FromMs != nil && len(prefixMaxEndMs) == len(segments) {
		from := *q.FromMs
		lo = sort.Search(hi, func(i int) bool { return prefixMaxEndMs[i] > from })
	}
	items, total := make([]TranscriptCue, 0, min(q.Limit, max(0, hi-lo))), 0
	for i := lo; i < hi; i++ {
		if seg := segments[i]; q.FromMs == nil || seg.EndMs > *q.FromMs {
			if total >= q.Offset && len(items) < q.Limit {
				items = append(items, TranscriptCue{seg.StartMs, seg.EndMs, seg.Text})
			}
			total++
		}
	}
	pastEOF := endMs != nil && q.FromMs != nil && *q.FromMs >= *endMs
	status := "uncovered"
	if total > 0 {
		status = "ok"
	} else if !pastEOF && (coverage == "complete" || windowIsCovered(coveredRanges, endMs, q.FromMs, q.ToMs)) {
		status = pick(source == "local-asr", "no_speech", "ok")
	}
	srcCopy := source
	page.Source, page.Coverage, page.Status, page.Items, page.Total, page.HasMore = &srcCopy, coverage, status, items, total, q.Offset+len(items) < total
	if coveredRanges != nil {
		page.CoveredRangesMs = coveredRanges
	}
	return page
}

func windowsToRanges(windows []int64, endMs *int64) [][2]int64 {
	if len(windows) == 0 {
		return [][2]int64{}
	}
	sorted := slices.Clone(windows)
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
	if toMs != nil {
		reqTo = *toMs
		if endMs != nil && *endMs > 0 {
			reqTo = min(reqTo, *endMs)
		}
	} else if endMs != nil && *endMs > 0 {
		reqTo = *endMs
	} else {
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

func CachedSearchCues(dir string, ep model.PodcastEpisode) (TranscriptResult, bool, error) {
	if cache, _, ok, err := readCachedTranscriptStrict(dir, ep); err != nil || ok {
		if err != nil {
			return TranscriptResult{}, false, err
		}
		src := normalizeTranscriptSource(cache.Source)
		return TranscriptResult{Cues: cache.Segments, Source: pick(src == "import" || src == "local-asr", src, "feed"), Complete: true}, true, nil
	}
	partial, _, ok, err := readPartialTranscriptCached(dir, ep)
	if err != nil || !ok {
		return TranscriptResult{}, false, err
	}
	return TranscriptResult{Cues: partial.Segments, Source: "local-asr"}, true, nil
}

// ---- Subtitle Formatting & Export ----

func writeTimestampMs(b *strings.Builder, ms int64, sep byte) {
	ms = max(int64(0), ms)
	hrs, rem := ms/3_600_000, ms%3_600_000
	mins, rem := rem/60_000, rem%60_000
	secs, rem := rem/1_000, rem%1_000
	if hrs >= 100 {
		b.WriteString(strconv.FormatInt(hrs, 10))
	} else {
		b.Write([]byte{byte('0' + hrs/10), byte('0' + hrs%10)})
	}
	b.Write([]byte{':', byte('0' + mins/10), byte('0' + mins%10), ':', byte('0' + secs/10), byte('0' + secs%10), sep, byte('0' + rem/100), byte('0' + (rem/10)%10), byte('0' + rem%10)})
}

func writeEscapedLine(b *strings.Builder, s string) {
	if !strings.ContainsAny(s, "\r\n&<>") {
		b.WriteString(s)
		return
	}
	_, _ = subtitleEscaper.WriteString(b, s)
}

func formatSubtitles(cues []model.PodcastTranscriptCue, translations map[string]string, keyFn func(model.PodcastTranscriptCue) string, mode string, isSRT bool) string {
	var b strings.Builder
	b.Grow(len(cues)*72 + 16)
	sep := pick(isSRT, byte(','), byte('.'))
	if !isSRT {
		b.WriteString("WEBVTT\n\n")
	}
	useTrans := mode != "" && mode != "original" && translations != nil && keyFn != nil
	var numBuf [20]byte
	for i, c := range cues {
		if isSRT {
			b.Write(strconv.AppendInt(numBuf[:0], int64(i+1), 10))
			b.WriteByte('\n')
		}
		writeTimestampMs(&b, c.StartMs, sep)
		b.WriteString(" --> ")
		writeTimestampMs(&b, c.EndMs, sep)
		b.WriteByte('\n')
		orig, tr := strings.TrimSpace(c.Text), ""
		if useTrans {
			tr = strings.TrimSpace(translations[keyFn(c)])
		}
		switch {
		case mode == "translated" && tr != "":
			writeEscapedLine(&b, tr)
		case mode == "bilingual" && tr != "" && tr != orig:
			if orig != "" {
				writeEscapedLine(&b, orig)
				b.WriteByte('\n')
			}
			writeEscapedLine(&b, tr)
		case orig != "":
			writeEscapedLine(&b, orig)
		}
		b.WriteString("\n\n")
	}
	return b.String()
}

func ExportTranscriptWithTranslations(cues []model.PodcastTranscriptCue, translations map[string]string, keyFn func(model.PodcastTranscriptCue) string, mode, targetPath string) error {
	if len(cues) == 0 {
		return ErrSubtitleMissing
	}
	cp := slices.Clone(cues)
	if err := validateCues(cp); err != nil {
		return err
	}
	return writeFileAtomic(targetPath, []byte(formatSubtitles(cp, translations, keyFn, mode, strings.EqualFold(filepath.Ext(targetPath), ".srt"))), 0o644)
}
