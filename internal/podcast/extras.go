package podcast

import (
	"context"
	"math"
	"sort"

	"radio-desktop/internal/model"
)

// LoadChapters fetches Podcasting 2.0 JSON chapters when available and falls
// back to embedded Podlove Simple Chapters on error.
func (c *Client) LoadChapters(ctx context.Context, ep model.PodcastEpisode) ([]model.PodcastChapter, error) {
	chapters := append([]model.PodcastChapter(nil), ep.Chapters...)
	if ep.ChaptersURL != "" {
		if remote, err := c.fetchJSONChapters(ctx, ep.ChaptersURL); err == nil && len(remote) > 0 {
			chapters = remote
		} else if err != nil && len(chapters) == 0 {
			return nil, err
		}
	}
	sort.Slice(chapters, func(i, j int) bool { return chapters[i].PositionMs < chapters[j].PositionMs })
	deduped := chapters[:0]
	for _, ch := range chapters {
		if len(deduped) == 0 || deduped[len(deduped)-1].PositionMs != ch.PositionMs {
			deduped = append(deduped, ch)
		}
	}
	return deduped, nil
}

func (c *Client) fetchJSONChapters(ctx context.Context, rawURL string) ([]model.PodcastChapter, error) {
	u, err := ValidateURL(rawURL, nil)
	if err != nil {
		return nil, err
	}
	req, err := newPodcastRequest(ctx, u.String())
	if err != nil {
		return nil, err
	}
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
		if secs := *row.StartTime; !math.IsNaN(secs) && !math.IsInf(secs, 0) && secs >= 0 && secs <= float64(math.MaxInt64/2000) {
			out = append(out, model.PodcastChapter{Title: cleanPlainText(row.Title), PositionMs: int64(secs * 1000)})
		}
	}
	return out, nil
}
