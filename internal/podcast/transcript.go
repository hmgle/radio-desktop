package podcast

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"radio-desktop/internal/model"
)

const (
	maxTranscriptBytes = 10 << 20 // 10 MiB
	maxTranscriptCues  = 100_000
)

var (
	ErrSubtitleInvalid = errors.New("radio:podcastSubtitleInvalid")
	ErrSubtitleMissing = errors.New("radio:podcastSubtitleMissing")
)

type transcriptCache struct {
	Version  int                          `json:"version"`
	Media    model.PodcastEpisodeMedia    `json:"media"`
	Source   string                       `json:"source"`
	Segments []model.PodcastTranscriptCue `json:"segments"`
}

func transcriptCachePath(dataDir, episodeID string) string {
	sum := sha256.Sum256([]byte(episodeID))
	return filepath.Join(dataDir, "podcasts", "transcripts", hex.EncodeToString(sum[:])+".json")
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
	sort.Slice(cues, func(i, j int) bool {
		if cues[i].StartMs != cues[j].StartMs {
			return cues[i].StartMs < cues[j].StartMs
		}
		return cues[i].EndMs < cues[j].EndMs
	})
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

func loadCachedTranscript(dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, bool) {
	p := transcriptCachePath(dataDir, ep.ID)
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTranscriptBytes+1))
	if err != nil || int64(len(data)) > maxTranscriptBytes {
		return nil, false
	}
	var c transcriptCache
	if err := json.Unmarshal(data, &c); err != nil || c.Version != 1 || c.Media != ep.Media() {
		return nil, false
	}
	// Feed-fetched captions invalidate if their feed link disappears; explicit
	// local imports remain usable offline as long as EpisodeMedia matches.
	if strings.HasPrefix(c.Source, "http://") || strings.HasPrefix(c.Source, "https://") {
		found := false
		for _, ref := range ep.Transcripts {
			if ref.URL == c.Source {
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	if len(c.Segments) == 0 || len(c.Segments) > maxTranscriptCues {
		return nil, false
	}
	return c.Segments, true
}

func saveCachedTranscript(dataDir string, ep model.PodcastEpisode, source string, cues []model.PodcastTranscriptCue) error {
	payload, err := json.Marshal(transcriptCache{
		Version:  1,
		Media:    ep.Media(),
		Source:   source,
		Segments: cues,
	})
	if err != nil {
		return err
	}
	if int64(len(payload)) > maxTranscriptBytes {
		return ErrSubtitleInvalid
	}
	return writeFileAtomic(transcriptCachePath(dataDir, ep.ID), payload, 0o644)
}

// ImportTranscript parses a local UTF-8 WebVTT/SRT file and caches it bound to ep.Media().
func ImportTranscript(dataDir string, ep model.PodcastEpisode, filePath string) ([]model.PodcastTranscriptCue, error) {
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
	if err := saveCachedTranscript(dataDir, ep, "import", cues); err != nil {
		return nil, err
	}
	return cues, nil
}

// LoadTranscript returns cached captions if valid, or fetches the first
// supported WebVTT/SRT transcript declared in the episode's RSS metadata.
func (c *Client) LoadTranscript(ctx context.Context, dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, error) {
	if cached, ok := loadCachedTranscript(dataDir, ep); ok {
		return cached, nil
	}
	var lastErr error
	for _, ref := range ep.Transcripts {
		mimeType := strings.ToLower(strings.TrimSpace(strings.Split(ref.Mime, ";")[0]))
		switch mimeType {
		case "text/vtt", "application/x-subrip", "text/srt":
		default:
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
		req.Header.Set("User-Agent", userAgent)
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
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
		if err := saveCachedTranscript(dataDir, ep, ref.URL, cues); err != nil {
			return nil, err
		}
		return cues, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrSubtitleMissing
}
