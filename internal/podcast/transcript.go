package podcast

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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
)

var (
	ErrSubtitleInvalid      = errors.New("radio:podcastSubtitleInvalid")
	ErrSubtitleMissing      = errors.New("radio:podcastSubtitleMissing")
	ErrSubtitleChanged      = errors.New("radio:podcastSubtitleChanged")
	ErrSubtitleBusy         = errors.New("radio:podcastSubtitleBusy")
	ErrSubtitleDownloadBusy = errors.New("radio:podcastDownloadBusy")
	ErrSubtitleWindowFailed = errors.New("radio:podcastSubtitleWindowFailed")
	transcriptWriteMu       sync.Mutex
	subtitleEscaper         = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "&", "&amp;", "<", "&lt;", ">", "&gt;")
)

// TranscriptResult bundles timed cues with their provenance and completeness.
type TranscriptResult struct {
	Cues     []model.PodcastTranscriptCue `json:"cues"`
	Source   string                       `json:"source"`
	Complete bool                         `json:"complete"`
}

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
	if int64(len(data)) > limit {
		return nil, ErrSubtitleInvalid
	}
	return data, nil
}

func isTranscriptCacheFileName(name string) (hash string, ok bool) {
	switch {
	case strings.HasSuffix(name, ".partial.json"):
		hash = name[:len(name)-len(".partial.json")]
	case strings.HasSuffix(name, ".json"):
		hash = name[:len(name)-len(".json")]
	default:
		return "", false
	}
	if len(hash) != 64 {
		return "", false
	}
	for i := 0; i < 64; i++ {
		if c := hash[i]; !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return hash, true
}

func walkManagedTranscriptCache(dataDir string, protectedIDs []string, visit func(path string, size int64, protected bool)) {
	dir := transcriptCacheDir(dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var protected map[string]bool
	if len(protectedIDs) > 0 {
		protected = make(map[string]bool, len(protectedIDs))
		for _, id := range protectedIDs {
			if id != "" {
				protected[transcriptCacheHash(id)] = true
			}
		}
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		hash, ok := isTranscriptCacheFileName(entry.Name())
		if !ok {
			continue
		}
		info, err := entry.Info()
		if protected[hash] {
			var sz int64
			if err == nil && info.Mode().IsRegular() {
				sz = info.Size()
			}
			visit(filepath.Join(dir, entry.Name()), sz, true)
		} else if err == nil && info.Mode().IsRegular() {
			visit(filepath.Join(dir, entry.Name()), info.Size(), false)
		}
	}
}

func TranscriptCacheStats(dataDir string, protectedEpisodeIDs ...string) (totalCount int, totalBytes int64, reclaimCount int, reclaimBytes int64) {
	walkManagedTranscriptCache(dataDir, protectedEpisodeIDs, func(_ string, sz int64, protected bool) {
		totalCount++
		totalBytes += sz
		if !protected {
			reclaimCount++
			reclaimBytes += sz
		}
	})
	return
}

func CleanupTranscriptCache(dataDir string, protectedEpisodeIDs ...string) (removed int, freedBytes int64, skipped int, firstErr error) {
	transcriptWriteMu.Lock()
	defer transcriptWriteMu.Unlock()
	walkManagedTranscriptCache(dataDir, protectedEpisodeIDs, func(fp string, sz int64, protected bool) {
		if protected {
			skipped++
			return
		}
		if err := os.Remove(fp); err != nil {
			if !os.IsNotExist(err) && firstErr == nil {
				firstErr = err
			}
			return
		}
		invalidateTranscriptMem(fp)
		removed++
		freedBytes += sz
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
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
		invalidateTranscriptMem(p)
	}
	return firstErr
}

func normalizeTranscriptSource(raw string) string {
	switch {
	case raw == "import", raw == "local-asr":
		return raw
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
		if sorted && i > 0 && !lessCueOrEqual(cues[i-1], cues[i]) {
			sorted = false
		}
	}
	if !sorted {
		sort.Slice(cues, func(i, j int) bool { return strictlyLessCue(cues[i], cues[j]) })
	}
	return nil
}

func nextSubtitleLine(s string) (line, rest string) {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return s[:i], s[i+1:]
		}
		if s[i] == '\r' {
			if i+1 < len(s) && s[i+1] == '\n' {
				return s[:i], s[i+2:]
			}
			return s[:i], s[i+1:]
		}
	}
	return s, ""
}

// ParseTranscript parses UTF-8 WebVTT or SRT subtitle files into sorted media-time cues.
func ParseTranscript(data []byte) ([]model.PodcastTranscriptCue, error) {
	if int64(len(data)) > maxTranscriptBytes || !utf8.Valid(data) {
		return nil, ErrSubtitleInvalid
	}
	s := strings.TrimPrefix(string(data), "\ufeff")
	cues := make([]model.PodcastTranscriptCue, 0, min(max(len(s)/64, 16), 4096))
	var blockLines []string
	var bodyBuf strings.Builder

	flushBlock := func() error {
		defer func() { blockLines = blockLines[:0] }()
		for len(blockLines) > 0 && strings.TrimSpace(blockLines[0]) == "" {
			blockLines = blockLines[1:]
		}
		for len(blockLines) > 0 && strings.TrimSpace(blockLines[len(blockLines)-1]) == "" {
			blockLines = blockLines[:len(blockLines)-1]
		}
		if len(blockLines) == 0 {
			return nil
		}
		first := strings.TrimSpace(blockLines[0])
		if first == "" || strings.HasPrefix(first, "NOTE") || strings.HasPrefix(first, "STYLE") || strings.HasPrefix(first, "REGION") {
			return nil
		}
		arrowIdx := -1
		for i, line := range blockLines {
			if strings.Contains(line, "-->") {
				arrowIdx = i
				break
			}
		}
		if arrowIdx < 0 {
			return nil
		}
		left, right, _ := strings.Cut(blockLines[arrowIdx], "-->")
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
		restLines := blockLines[arrowIdx+1:]
		body := ""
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
		if len(cues) > maxTranscriptCues {
			return ErrSubtitleInvalid
		}
		return nil
	}

	for len(s) > 0 {
		line, rest := nextSubtitleLine(s)
		s = rest
		if line == "" {
			if len(blockLines) > 0 {
				if err := flushBlock(); err != nil {
					return nil, err
				}
			}
			continue
		}
		blockLines = append(blockLines, line)
	}
	if len(blockLines) > 0 {
		if err := flushBlock(); err != nil {
			return nil, err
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

func parseASCIIUint(s string) (int64, bool) {
	if s == "" || len(s) > 18 {
		return 0, false
	}
	var n int64
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int64(s[i]-'0')
	}
	return n, true
}

func parseSubtitleTimestamp(raw string) (int64, error) {
	var totalMs int64
	rem := raw
	for partIdx := 0; ; partIdx++ {
		colon := strings.IndexByte(rem, ':')
		if colon < 0 {
			if partIdx < 1 || partIdx > 2 {
				return 0, ErrSubtitleInvalid
			}
			sep := strings.IndexAny(rem, ".,")
			if sep <= 0 || len(rem)-sep-1 != 3 {
				return 0, ErrSubtitleInvalid
			}
			sec, ok1 := parseASCIIUint(rem[:sep])
			ms, ok2 := parseASCIIUint(rem[sep+1:])
			if !ok1 || !ok2 || sec >= 60 {
				return 0, ErrSubtitleInvalid
			}
			return totalMs*60 + sec*1000 + ms, nil
		}
		if partIdx >= 2 {
			return 0, ErrSubtitleInvalid
		}
		n, ok := parseASCIIUint(rem[:colon])
		if !ok || ((partIdx > 0 || strings.IndexByte(rem[colon+1:], ':') < 0) && n >= 60) {
			return 0, ErrSubtitleInvalid
		}
		totalMs = totalMs*60 + n*1000
		rem = rem[colon+1:]
	}
}

func isSuspectLegacyASRCache(ep model.PodcastEpisode, cues []model.PodcastTranscriptCue) bool {
	durMs := ep.EffectiveDurationMs()
	if durMs <= 0 || len(cues) == 0 {
		return false
	}
	lastEndMs := cues[len(cues)-1].EndMs
	gapMs := durMs - lastEndMs
	return gapMs >= 2*progressiveWindowMs && (lastEndMs*100 < durMs*85 || gapMs >= 120_000)
}

func readCachedTranscript(dataDir string, ep model.PodcastEpisode) (TranscriptResult, bool) {
	c, _, ok, err := readCachedTranscriptStrict(dataDir, ep)
	if err != nil || !ok || len(c.Segments) == 0 {
		return TranscriptResult{}, false
	}
	normSrc := normalizeTranscriptSource(c.Source)
	if c.Version == transcriptCacheVersionLegacy && (strings.HasPrefix(c.Source, "http://") || strings.HasPrefix(c.Source, "https://")) {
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
	if c.Version == transcriptCacheVersionLegacy && normSrc == "local-asr" && isSuspectLegacyASRCache(ep, c.Segments) {
		return TranscriptResult{Cues: c.Segments, Source: "partial"}, true
	}
	return TranscriptResult{Cues: c.Segments, Source: normSrc, Complete: true}, true
}

func loadCachedTranscriptWithSource(dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, string, bool) {
	if res, ok := readCachedTranscript(dataDir, ep); ok && res.Complete {
		return res.Cues, res.Source, true
	}
	return nil, "", false
}

func saveCachedTranscript(dataDir string, ep model.PodcastEpisode, source string, cues []model.PodcastTranscriptCue) ([]model.PodcastTranscriptCue, error) {
	return writeTranscriptCache(dataDir, ep, transcriptCache{Version: transcriptCacheVersionLegacy, Media: ep.Media(), Source: source}, cues, nil)
}

func saveCompleteASRTranscript(dataDir string, ep model.PodcastEpisode, cues []model.PodcastTranscriptCue, endMs int64, coveredWindows int) ([]model.PodcastTranscriptCue, error) {
	if expected := expectedProgressiveWindows(endMs); expected <= 0 || coveredWindows != expected {
		return nil, ErrSubtitleInvalid
	}
	return writeTranscriptCache(dataDir, ep, transcriptCache{
		Version: transcriptCacheVersionASR, Media: ep.Media(), Source: "local-asr", EndMs: endMs, CoveredWindows: coveredWindows,
	}, cues, nil)
}

func writeTranscriptCache(dataDir string, ep model.PodcastEpisode, header transcriptCache, cues []model.PodcastTranscriptCue, validate func() error) ([]model.PodcastTranscriptCue, error) {
	cp := append([]model.PodcastTranscriptCue(nil), cues...)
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
	payload, err := json.Marshal(header)
	if err != nil {
		return nil, err
	}
	if int64(len(payload)) > maxTranscriptBytes && model.HasAnyCueWords(cp) {
		cp = model.StripCueWords(cp)
		header.Segments = cp
		if payload, err = json.Marshal(header); err != nil {
			return nil, err
		}
	}
	if int64(len(payload)) > maxTranscriptBytes {
		return nil, ErrSubtitleInvalid
	}
	target := transcriptCachePath(dataDir, ep.ID)
	if err := writeFileAtomic(target, payload, 0o644); err != nil {
		return nil, err
	}
	invalidateTranscriptMem(target)
	return cp, nil
}

func ImportTranscript(dataDir string, ep model.PodcastEpisode, filePath string) ([]model.PodcastTranscriptCue, error) {
	return ImportTranscriptChecked(dataDir, ep, filePath, nil)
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
	cached, hasCached := readCachedTranscript(dataDir, ep)
	if hasCached && cached.Complete {
		return cached, true
	}
	if partial, ok := LoadPartialTranscript(dataDir, ep); ok {
		return TranscriptResult{Cues: partial, Source: "partial"}, true
	}
	return cached, hasCached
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

func (c *Client) LoadTranscript(ctx context.Context, dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, error) {
	res, err := c.LoadTranscriptDetailed(ctx, dataDir, ep)
	return res.Cues, err
}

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
		req, err := newPodcastRequest(ctx, u.String())
		if err != nil {
			lastErr = err
			continue
		}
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

func writeTimestampMs(b *strings.Builder, ms int64, sep byte) {
	ms = max(int64(0), ms)
	hrs := ms / 3_600_000
	ms %= 3_600_000
	mins := ms / 60_000
	ms %= 60_000
	secs, rem := ms/1_000, ms%1_000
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
	sep := byte('.')
	if isSRT {
		sep = ','
	} else {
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
		default:
			if orig != "" {
				writeEscapedLine(&b, orig)
			}
		}
		b.WriteString("\n\n")
	}
	return b.String()
}

func FormatWebVTT(cues []model.PodcastTranscriptCue) string {
	return formatSubtitles(cues, nil, nil, "original", false)
}

func FormatSRT(cues []model.PodcastTranscriptCue) string {
	return formatSubtitles(cues, nil, nil, "original", true)
}

func FormatWebVTTWithTranslations(cues []model.PodcastTranscriptCue, translations map[string]string, keyFn func(model.PodcastTranscriptCue) string, mode string) string {
	return formatSubtitles(cues, translations, keyFn, mode, false)
}

func FormatSRTWithTranslations(cues []model.PodcastTranscriptCue, translations map[string]string, keyFn func(model.PodcastTranscriptCue) string, mode string) string {
	return formatSubtitles(cues, translations, keyFn, mode, true)
}

func ExportTranscript(cues []model.PodcastTranscriptCue, targetPath string) error {
	return ExportTranscriptWithTranslations(cues, nil, nil, "original", targetPath)
}

func ExportTranscriptWithTranslations(cues []model.PodcastTranscriptCue, translations map[string]string, keyFn func(model.PodcastTranscriptCue) string, mode, targetPath string) error {
	if len(cues) == 0 {
		return ErrSubtitleMissing
	}
	cp := append([]model.PodcastTranscriptCue(nil), cues...)
	if err := validateCues(cp); err != nil {
		return err
	}
	return writeFileAtomic(targetPath, []byte(formatSubtitles(cp, translations, keyFn, mode, strings.EqualFold(filepath.Ext(targetPath), ".srt"))), 0o644)
}
