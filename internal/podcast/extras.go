package podcast

import (
	"context"
	"math"
	"net/http"
	"sort"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
)

// LoadChapters fetches Podcasting 2.0 JSON chapters when available and falls
// back to embedded Podlove Simple Chapters on error.
func (c *Client) LoadChapters(ctx context.Context, ep model.PodcastEpisode) ([]model.PodcastChapter, error) {
	chapters := make([]model.PodcastChapter, len(ep.Chapters))
	copy(chapters, ep.Chapters)

	if ep.ChaptersURL != "" {
		remote, err := c.fetchJSONChapters(ctx, ep.ChaptersURL)
		if err == nil && len(remote) > 0 {
			chapters = remote
		} else if err != nil && len(chapters) == 0 {
			return nil, err
		}
	}

	sort.Slice(chapters, func(i, j int) bool {
		return chapters[i].PositionMs < chapters[j].PositionMs
	})
	deduped := make([]model.PodcastChapter, 0, len(chapters))
	for _, ch := range chapters {
		if len(deduped) > 0 && deduped[len(deduped)-1].PositionMs == ch.PositionMs {
			continue
		}
		deduped = append(deduped, ch)
	}
	return deduped, nil
}

func (c *Client) fetchJSONChapters(ctx context.Context, rawURL string) ([]model.PodcastChapter, error) {
	u, err := ValidateURL(rawURL, nil)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	data, err := readBoundedBody(resp, maxFeedBytes)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Chapters []struct {
			StartTime *float64 `json:"startTime"`
			Title     string   `json:"title"`
		} `json:"chapters"`
	}
	if err := decodeJSON(data, &payload); err != nil {
		return nil, err
	}
	if len(payload.Chapters) > maxEpisodes {
		return nil, ErrLimit
	}
	out := make([]model.PodcastChapter, 0, len(payload.Chapters))
	for _, row := range payload.Chapters {
		if row.StartTime == nil {
			continue
		}
		secs := *row.StartTime
		if math.IsNaN(secs) || math.IsInf(secs, 0) || secs < 0 || secs > float64(math.MaxInt64/2000) {
			continue
		}
		out = append(out, model.PodcastChapter{
			Title:      cleanPlainText(row.Title),
			PositionMs: int64(secs * 1000),
		})
	}
	return out, nil
}
