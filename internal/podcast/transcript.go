package podcast

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
)

const (
	maxTranscriptBytes = 10 << 20 // 10 MiB
	maxTranscriptCues  = 100_000
)

var (
	ErrSubtitleInvalid      = errors.New("radio:podcastSubtitleInvalid")
	ErrSubtitleMissing      = errors.New("radio:podcastSubtitleMissing")
	ErrSubtitleChanged      = errors.New("radio:podcastSubtitleChanged")
	ErrSubtitleBusy         = errors.New("radio:podcastSubtitleBusy")
	ErrSubtitleDownloadBusy = errors.New("radio:podcastDownloadBusy")
	ErrSubtitleWindowFailed = errors.New("radio:podcastSubtitleWindowFailed")
)

var transcriptWriteMu sync.Mutex

// TranscriptResult bundles timed cues with their provenance and completeness.
type TranscriptResult struct {
	Cues     []model.PodcastTranscriptCue `json:"cues"`
	Source   string                       `json:"source"` // "feed" | "import" | "local-asr" | "partial" | ""
	Complete bool                         `json:"complete"`
}

const (
	transcriptCacheVersionLegacy = 1
	transcriptCacheVersionASR    = 2
)

type transcriptCache struct {
	Version        int                          `json:"version"`
	Media          model.PodcastEpisodeMedia    `json:"media"`
	Source         string                       `json:"source"`
	EndMs          int64                        `json:"endMs,omitempty"`
	CoveredWindows int                          `json:"coveredWindows,omitempty"`
	Segments       []model.PodcastTranscriptCue `json:"segments"`
}

func transcriptCacheDir(dataDir string) string {
	return filepath.Join(dataDir, "podcasts", "transcripts")
}

func transcriptCacheHash(episodeID string) string {
	sum := sha256.Sum256([]byte(episodeID))
	return hex.EncodeToString(sum[:])
}

func transcriptCachePath(dataDir, episodeID string) string {
	return filepath.Join(transcriptCacheDir(dataDir), transcriptCacheHash(episodeID)+".json")
}

// isTranscriptCacheFileName reports whether name matches the exact managed cache
// file naming (<64-lowercase-hex>.json or <64-lowercase-hex>.partial.json).
func isTranscriptCacheFileName(name string) (hash string, isPartial bool, ok bool) {
	switch {
	case strings.HasSuffix(name, ".partial.json"):
		hash = name[:len(name)-len(".partial.json")]
		isPartial = true
	case strings.HasSuffix(name, ".json"):
		hash = name[:len(name)-len(".json")]
	default:
		return "", false, false
	}
	if len(hash) != 64 {
		return "", false, false
	}
	for i := 0; i < len(hash); i++ {
		c := hash[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false, false
		}
	}
	return hash, isPartial, true
}

func buildProtectedTranscriptHashes(episodeIDs []string) map[string]bool {
	if len(episodeIDs) == 0 {
		return nil
	}
	out := make(map[string]bool, len(episodeIDs))
	for _, id := range episodeIDs {
		if id != "" {
			out[transcriptCacheHash(id)] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// TranscriptCacheStats returns the total and reclaimable file counts and disk
// bytes of managed subtitle/transcript cache files under podcasts/transcripts.
// Files belonging to protectedEpisodeIDs are counted in totals but excluded from
// reclaimable counts; unrelated .json files are ignored.
func TranscriptCacheStats(dataDir string, protectedEpisodeIDs ...string) (totalCount int, totalBytes int64, reclaimCount int, reclaimBytes int64) {
	entries, err := os.ReadDir(transcriptCacheDir(dataDir))
	if err != nil {
		return 0, 0, 0, 0
	}
	protected := buildProtectedTranscriptHashes(protectedEpisodeIDs)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		hash, _, ok := isTranscriptCacheFileName(entry.Name())
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		sz := info.Size()
		totalCount++
		totalBytes += sz
		if !protected[hash] {
			reclaimCount++
			reclaimBytes += sz
		}
	}
	return totalCount, totalBytes, reclaimCount, reclaimBytes
}

// CleanupTranscriptCache removes managed transcript .json and .partial.json
// files, skipping any files belonging to protectedEpisodeIDs (such as the
// currently playing episode or an active transcription job) and ignoring
// unrelated JSON files.
func CleanupTranscriptCache(dataDir string, protectedEpisodeIDs ...string) (removed int, freedBytes int64, skipped int, firstErr error) {
	transcriptWriteMu.Lock()
	defer transcriptWriteMu.Unlock()

	dir := transcriptCacheDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0, 0, nil
	}
	protected := buildProtectedTranscriptHashes(protectedEpisodeIDs)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		hash, _, ok := isTranscriptCacheFileName(name)
		if !ok {
			continue
		}
		if protected[hash] {
			skipped++
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed++
		freedBytes += info.Size()
	}
	return removed, freedBytes, skipped, firstErr
}

// RemoveTranscriptCaches deletes the managed .json and .partial.json transcript
// cache files for a single episode or local audio item.
func RemoveTranscriptCaches(dataDir, episodeID string) error {
	if strings.TrimSpace(episodeID) == "" {
		return nil
	}
	transcriptWriteMu.Lock()
	defer transcriptWriteMu.Unlock()

	var firstErr error
	for _, p := range []string{transcriptCachePath(dataDir, episodeID), partialTranscriptPath(dataDir, episodeID)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func normalizeTranscriptSource(raw string) string {
	switch {
	case raw == "import":
		return "import"
	case raw == "local-asr":
		return "local-asr"
	case strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://"):
		return "feed"
	default:
		return raw
	}
}

func validateCues(cues []model.PodcastTranscriptCue) error {
	if len(cues) > maxTranscriptCues {
		return ErrSubtitleInvalid
	}
	for i := range cues {
		if cues[i].EndMs <= cues[i].StartMs {
			return ErrSubtitleInvalid
		}
		origText := cues[i].Text
		cues[i].Text = collapseWhitespace(origText)
		if cues[i].Text == "" {
			return ErrSubtitleInvalid
		}
		if len(cues[i].Words) > 0 {
			if cues[i].Text != origText {
				cues[i].Words = nil
			} else {
				cues[i].Words = model.SanitizeCueWords(cues[i].Text, cues[i].EndMs-cues[i].StartMs, cues[i].Words)
			}
		}
	}
	sort.Slice(cues, func(i, j int) bool {
		if cues[i].StartMs != cues[j].StartMs {
			return cues[i].StartMs < cues[j].StartMs
		}
		return cues[i].EndMs < cues[j].EndMs
	})
	return nil
}

// ParseTranscript parses UTF-8 WebVTT or SRT subtitle files into sorted media-time cues.
func ParseTranscript(data []byte) ([]model.PodcastTranscriptCue, error) {
	if int64(len(data)) > maxTranscriptBytes || !utf8.Valid(data) {
		return nil, ErrSubtitleInvalid
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	blocks := strings.Split(text, "\n\n")
	cues := make([]model.PodcastTranscriptCue, 0, min(len(blocks), 256))
	for _, block := range blocks {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		if len(lines) == 0 {
			continue
		}
		first := strings.TrimSpace(lines[0])
		if first == "" || strings.HasPrefix(first, "NOTE") || strings.HasPrefix(first, "STYLE") || strings.HasPrefix(first, "REGION") {
			continue
		}
		arrowIdx := -1
		for i, line := range lines {
			if strings.Contains(line, "-->") {
				arrowIdx = i
				break
			}
		}
		if arrowIdx < 0 {
			continue
		}
		left, right, ok := strings.Cut(lines[arrowIdx], "-->")
		if !ok {
			return nil, ErrSubtitleInvalid
		}
		startMs, err := parseSubtitleTimestamp(strings.TrimSpace(left))
		if err != nil {
			return nil, err
		}
		endField := strings.Fields(strings.TrimSpace(right))
		if len(endField) == 0 {
			return nil, ErrSubtitleInvalid
		}
		endMs, err := parseSubtitleTimestamp(endField[0])
		if err != nil {
			return nil, err
		}
		if endMs <= startMs {
			return nil, ErrSubtitleInvalid
		}
		body := strings.Join(lines[arrowIdx+1:], "\n")
		if isPlainText(body) {
			body = collapseWhitespace(body)
		} else {
			body = htmlToPlain(body)
		}
		if body == "" {
			continue
		}
		cues = append(cues, model.PodcastTranscriptCue{
			StartMs: startMs,
			EndMs:   endMs,
			Text:    body,
		})
		if len(cues) > maxTranscriptCues {
			return nil, ErrSubtitleInvalid
		}
	}
	if len(cues) == 0 {
		return nil, ErrSubtitleInvalid
	}
	if err := validateCues(cues); err != nil {
		return nil, err
	}
	return cues, nil
}

func parseSubtitleTimestamp(raw string) (int64, error) {
	norm := strings.ReplaceAll(raw, ",", ".")
	fields := strings.Split(norm, ":")
	if len(fields) < 2 || len(fields) > 3 {
		return 0, ErrSubtitleInvalid
	}
	var totalMs int64
	for i, part := range fields {
		if i == len(fields)-1 {
			wholeStr, fracStr, ok := strings.Cut(part, ".")
			if !ok || !isASCIIAllDigits(wholeStr) || len(fracStr) != 3 || !isASCIIAllDigits(fracStr) {
				return 0, ErrSubtitleInvalid
			}
			sec, err := strconv.ParseInt(wholeStr, 10, 64)
			if err != nil || sec < 0 || sec >= 60 {
				return 0, ErrSubtitleInvalid
			}
			ms, err := strconv.ParseInt(fracStr, 10, 64)
			if err != nil {
				return 0, ErrSubtitleInvalid
			}
			totalMs = totalMs*60 + sec*1000 + ms
		} else {
			if !isASCIIAllDigits(part) {
				return 0, ErrSubtitleInvalid
			}
			n, err := strconv.ParseInt(part, 10, 64)
			if err != nil || n < 0 || ((i > 0 || len(fields) == 2) && n >= 60) {
				return 0, ErrSubtitleInvalid
			}
			totalMs = totalMs*60 + n*1000
		}
	}
	return totalMs, nil
}

// isSuspectLegacyASRCache checks ONLY legacy v1 local-asr caches (which lack
// verified window coverage metadata) for severe early truncation such as the
// FFmpeg short-window false-EOF bug. New v2 local-asr caches are verified by
// full window coverage at write time and never use last-cue heuristics so
// episodes with long silent/music outros remain complete.
func isSuspectLegacyASRCache(ep model.PodcastEpisode, cues []model.PodcastTranscriptCue) bool {
	durMs := ep.EffectiveDurationMs()
	if durMs <= 0 || len(cues) == 0 {
		return false
	}
	lastEndMs := cues[len(cues)-1].EndMs
	gapMs := durMs - lastEndMs
	if gapMs < 2*progressiveWindowMs {
		return false
	}
	return lastEndMs*100 < durMs*85 || gapMs >= 120_000
}

func readCachedTranscript(dataDir string, ep model.PodcastEpisode) (TranscriptResult, bool) {
	p := transcriptCachePath(dataDir, ep.ID)
	f, err := os.Open(p)
	if err != nil {
		return TranscriptResult{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTranscriptBytes+1))
	if err != nil || int64(len(data)) > maxTranscriptBytes {
		return TranscriptResult{}, false
	}
	var c transcriptCache
	if err := json.Unmarshal(data, &c); err != nil || c.Media != ep.Media() {
		return TranscriptResult{}, false
	}
	normSrc := normalizeTranscriptSource(c.Source)
	switch c.Version {
	case transcriptCacheVersionASR:
		expected := expectedProgressiveWindows(c.EndMs)
		if normSrc != "local-asr" || expected <= 0 || c.CoveredWindows != expected {
			return TranscriptResult{}, false
		}
	case transcriptCacheVersionLegacy:
		// Feed-fetched captions invalidate if their feed link disappears; explicit
		// local imports and local-asr caches remain usable offline as long as EpisodeMedia matches.
		if strings.HasPrefix(c.Source, "http://") || strings.HasPrefix(c.Source, "https://") {
			found := false
			for _, ref := range ep.Transcripts {
				if ref.URL == c.Source {
					found = true
					break
				}
			}
			if !found {
				return TranscriptResult{}, false
			}
		}
	default:
		return TranscriptResult{}, false
	}
	if len(c.Segments) == 0 || len(c.Segments) > maxTranscriptCues {
		return TranscriptResult{}, false
	}
	if err := validateCues(c.Segments); err != nil {
		return TranscriptResult{}, false
	}
	if c.Version == transcriptCacheVersionLegacy && normSrc == "local-asr" && isSuspectLegacyASRCache(ep, c.Segments) {
		return TranscriptResult{Cues: c.Segments, Source: "partial", Complete: false}, true
	}
	return TranscriptResult{Cues: c.Segments, Source: normSrc, Complete: true}, true
}

func loadCachedTranscriptWithSource(dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, string, bool) {
	res, ok := readCachedTranscript(dataDir, ep)
	if !ok || !res.Complete {
		return nil, "", false
	}
	return res.Cues, res.Source, true
}

func saveCachedTranscript(dataDir string, ep model.PodcastEpisode, source string, cues []model.PodcastTranscriptCue) ([]model.PodcastTranscriptCue, error) {
	return writeTranscriptCache(dataDir, ep, transcriptCache{
		Version: transcriptCacheVersionLegacy,
		Media:   ep.Media(),
		Source:  source,
	}, cues, nil)
}

func saveCompleteASRTranscript(dataDir string, ep model.PodcastEpisode, cues []model.PodcastTranscriptCue, endMs int64, coveredWindows int) ([]model.PodcastTranscriptCue, error) {
	expected := expectedProgressiveWindows(endMs)
	if expected <= 0 || coveredWindows != expected {
		return nil, ErrSubtitleInvalid
	}
	return writeTranscriptCache(dataDir, ep, transcriptCache{
		Version:        transcriptCacheVersionASR,
		Media:          ep.Media(),
		Source:         "local-asr",
		EndMs:          endMs,
		CoveredWindows: coveredWindows,
	}, cues, nil)
}

func writeTranscriptCache(dataDir string, ep model.PodcastEpisode, header transcriptCache, cues []model.PodcastTranscriptCue, validate func() error) ([]model.PodcastTranscriptCue, error) {
	cp := make([]model.PodcastTranscriptCue, len(cues))
	copy(cp, cues)
	if err := validateCues(cp); err != nil {
		return nil, err
	}

	transcriptWriteMu.Lock()
	defer transcriptWriteMu.Unlock()

	// Removal updates the store before taking this same lock to clear caches.
	// A delayed import either commits before cleanup or sees the new media.
	if validate != nil {
		if err := validate(); err != nil {
			return nil, err
		}
	}

	// A slow feed fetch must never overwrite an explicit import or valid complete local-asr result.
	if strings.HasPrefix(header.Source, "http://") || strings.HasPrefix(header.Source, "https://") {
		if existing, _, ok := loadCachedTranscriptWithSource(dataDir, ep); ok {
			return existing, nil
		}
	}

	header.Segments = cp
	payload, err := json.Marshal(header)
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > maxTranscriptBytes && model.HasAnyCueWords(cp) {
		cp = model.StripCueWords(cp)
		header.Segments = cp
		payload, err = json.Marshal(header)
		if err != nil {
			return nil, err
		}
	}
	if int64(len(payload)) > maxTranscriptBytes {
		return nil, ErrSubtitleInvalid
	}
	if err := writeFileAtomic(transcriptCachePath(dataDir, ep.ID), payload, 0o644); err != nil {
		return nil, err
	}
	return cp, nil
}

// ImportTranscript parses a local UTF-8 WebVTT/SRT file and caches it bound to ep.Media().
func ImportTranscript(dataDir string, ep model.PodcastEpisode, filePath string) ([]model.PodcastTranscriptCue, error) {
	return ImportTranscriptChecked(dataDir, ep, filePath, nil)
}

// ImportTranscriptChecked reads and parses the input without holding the cache
// lock. validate runs under that lock and must not call cache operations.
func ImportTranscriptChecked(dataDir string, ep model.PodcastEpisode, filePath string, validate func() error) ([]model.PodcastTranscriptCue, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTranscriptBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxTranscriptBytes {
		return nil, ErrSubtitleInvalid
	}
	cues, err := ParseTranscript(data)
	if err != nil {
		return nil, err
	}
	return writeTranscriptCache(dataDir, ep, transcriptCache{
		Version: transcriptCacheVersionLegacy,
		Media:   ep.Media(),
		Source:  "import",
	}, cues, validate)
}

// LoadCachedOrPartialTranscript returns cached full or partial local-asr cues without network I/O.
func LoadCachedOrPartialTranscript(dataDir string, ep model.PodcastEpisode) (TranscriptResult, bool) {
	cached, hasCached := readCachedTranscript(dataDir, ep)
	if hasCached && cached.Complete {
		return cached, true
	}
	if partial, ok := LoadPartialTranscript(dataDir, ep); ok {
		return TranscriptResult{Cues: partial, Source: "partial", Complete: false}, true
	}
	if hasCached {
		return cached, true
	}
	return TranscriptResult{}, false
}

// LoadTranscriptDetailed returns cached full captions, non-empty partial ASR
// checkpoints, or fetches the first supported WebVTT/SRT transcript from RSS.
func (c *Client) LoadTranscriptDetailed(ctx context.Context, dataDir string, ep model.PodcastEpisode) (TranscriptResult, error) {
	if res, ok := LoadCachedOrPartialTranscript(dataDir, ep); ok {
		return res, nil
	}
	return c.fetchFeedTranscript(ctx, dataDir, ep)
}

// LoadFeedTranscript returns any existing complete cache (protecting explicit
// local imports and completed local-asr caches) or fetches RSS captions,
// bypassing partial ASR checkpoints.
func (c *Client) LoadFeedTranscript(ctx context.Context, dataDir string, ep model.PodcastEpisode) (TranscriptResult, error) {
	if cached, src, ok := loadCachedTranscriptWithSource(dataDir, ep); ok {
		return TranscriptResult{Cues: cached, Source: src, Complete: true}, nil
	}
	return c.fetchFeedTranscript(ctx, dataDir, ep)
}

// HasFeedTranscript reports whether the episode advertises a supported format.
func HasFeedTranscript(ep model.PodcastEpisode) bool {
	for _, ref := range ep.Transcripts {
		if supportedTranscriptMIME(ref.Mime) {
			return true
		}
	}
	return false
}

func supportedTranscriptMIME(raw string) bool {
	mime, _, _ := strings.Cut(raw, ";")
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "text/vtt", "application/x-subrip", "text/srt":
		return true
	}
	return false
}

func (c *Client) fetchFeedTranscript(ctx context.Context, dataDir string, ep model.PodcastEpisode) (TranscriptResult, error) {
	var lastErr error
	for _, ref := range ep.Transcripts {
		if !supportedTranscriptMIME(ref.Mime) {
			continue
		}
		u, err := ValidateURL(ref.URL, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			lastErr = ErrInvalidURL
			continue
		}
		req.Header.Set("User-Agent", buildinfo.UserAgent())
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return TranscriptResult{}, ctx.Err()
			}
			lastErr = err
			continue
		}
		data, err := readBoundedBody(resp, maxTranscriptBytes)
		if err != nil {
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
	if lastErr != nil {
		return TranscriptResult{}, lastErr
	}
	return TranscriptResult{}, ErrSubtitleMissing
}

// LoadTranscript returns cached/partial captions or fetches RSS-linked WebVTT/SRT captions.
func (c *Client) LoadTranscript(ctx context.Context, dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, error) {
	res, err := c.LoadTranscriptDetailed(ctx, dataDir, ep)
	if err != nil {
		return nil, err
	}
	return res.Cues, nil
}

func formatTimestampMs(ms int64, sep byte) string {
	if ms < 0 {
		ms = 0
	}
	hrs := ms / 3_600_000
	ms %= 3_600_000
	mins := ms / 60_000
	ms %= 60_000
	secs := ms / 1_000
	rem := ms % 1_000
	return fmt.Sprintf("%02d:%02d:%02d%c%03d", hrs, mins, secs, sep, rem)
}

func escapeSubtitleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

func formatSubtitleLines(lines []string) string {
	escaped := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		escaped = append(escaped, escapeSubtitleLine(line))
	}
	return strings.Join(escaped, "\n")
}

// FormatWebVTT formats sorted cues as a UTF-8 WebVTT document.
func FormatWebVTT(cues []model.PodcastTranscriptCue) string {
	return FormatWebVTTWithTranslations(cues, nil, nil, "original")
}

// FormatSRT formats sorted cues as a UTF-8 SubRip (.srt) document.
func FormatSRT(cues []model.PodcastTranscriptCue) string {
	return FormatSRTWithTranslations(cues, nil, nil, "original")
}

func resolveExportLines(cue model.PodcastTranscriptCue, translations map[string]string, keyFn func(model.PodcastTranscriptCue) string, mode string) []string {
	orig := strings.TrimSpace(cue.Text)
	if mode == "" || mode == "original" || translations == nil || keyFn == nil {
		return []string{orig}
	}
	tr := strings.TrimSpace(translations[keyFn(cue)])
	switch mode {
	case "translated":
		// Fall back to original text when a cue is untranslated so no cue is silently dropped.
		if tr != "" {
			return []string{tr}
		}
		return []string{orig}
	case "bilingual":
		if tr != "" && tr != orig {
			return []string{orig, tr}
		}
		return []string{orig}
	default:
		return []string{orig}
	}
}

// FormatWebVTTWithTranslations formats sorted cues in "original", "translated",
// or "bilingual" mode without ever dropping untranslated cues.
func FormatWebVTTWithTranslations(cues []model.PodcastTranscriptCue, translations map[string]string, keyFn func(model.PodcastTranscriptCue) string, mode string) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for _, c := range cues {
		b.WriteString(formatTimestampMs(c.StartMs, '.'))
		b.WriteString(" --> ")
		b.WriteString(formatTimestampMs(c.EndMs, '.'))
		b.WriteByte('\n')
		b.WriteString(formatSubtitleLines(resolveExportLines(c, translations, keyFn, mode)))
		b.WriteString("\n\n")
	}
	return b.String()
}

// FormatSRTWithTranslations formats sorted cues as UTF-8 SubRip (.srt) in
// "original", "translated", or "bilingual" mode without dropping cues.
func FormatSRTWithTranslations(cues []model.PodcastTranscriptCue, translations map[string]string, keyFn func(model.PodcastTranscriptCue) string, mode string) string {
	var b strings.Builder
	for i, c := range cues {
		b.WriteString(strconv.Itoa(i + 1))
		b.WriteByte('\n')
		b.WriteString(formatTimestampMs(c.StartMs, ','))
		b.WriteString(" --> ")
		b.WriteString(formatTimestampMs(c.EndMs, ','))
		b.WriteByte('\n')
		b.WriteString(formatSubtitleLines(resolveExportLines(c, translations, keyFn, mode)))
		b.WriteString("\n\n")
	}
	return b.String()
}

// ExportTranscript atomically writes cues as SRT (if target ends in .srt) or WebVTT.
func ExportTranscript(cues []model.PodcastTranscriptCue, targetPath string) error {
	return ExportTranscriptWithTranslations(cues, nil, nil, "original", targetPath)
}

// ExportTranscriptWithTranslations atomically writes cues as SRT or WebVTT in
// "original", "translated", or "bilingual" mode.
func ExportTranscriptWithTranslations(
	cues []model.PodcastTranscriptCue,
	translations map[string]string,
	keyFn func(model.PodcastTranscriptCue) string,
	mode string,
	targetPath string,
) error {
	if len(cues) == 0 {
		return ErrSubtitleMissing
	}
	cp := make([]model.PodcastTranscriptCue, len(cues))
	copy(cp, cues)
	if err := validateCues(cp); err != nil {
		return err
	}
	var content string
	if strings.EqualFold(filepath.Ext(targetPath), ".srt") {
		content = FormatSRTWithTranslations(cp, translations, keyFn, mode)
	} else {
		content = FormatWebVTTWithTranslations(cp, translations, keyFn, mode)
	}
	return writeFileAtomic(targetPath, []byte(content), 0o644)
}
