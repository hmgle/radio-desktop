package app

import (
	"context"
	"strings"
	"unicode/utf8"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
)

func (s *Service) searchTranscripts(ctx context.Context, p control.TranscriptSearchParams) (control.TranscriptMatches, error) {
	out := control.TranscriptMatches{Items: []control.TranscriptHit{}}
	query := strings.ToLower(strings.TrimSpace(p.Query))
	if query == "" || len(query) > 256 || p.MaxEpisodes < 0 || p.MaxEpisodes > 200 || len(p.EpisodeIDs) > 200 || p.EpisodeIDs != nil && len(p.EpisodeIDs) == 0 {
		return out, invalid("invalid transcript query or episode limit")
	}
	for _, id := range p.EpisodeIDs {
		if strings.TrimSpace(id) == "" {
			return out, invalid("invalid episode id")
		}
	}
	view := "all"
	switch p.Scope {
	case "", "all":
	case "recent":
		view = "history"
	case "queue":
		view = "queue"
	default:
		return out, invalid("invalid scope")
	}
	if p.MaxEpisodes == 0 {
		p.MaxEpisodes = 25
	}
	out.Limit, out.Offset = clampControlPage(p.Limit, p.Offset, 20, 100)
	page, err := s.store.QuerySubscribedEpisodes(ctx, model.PodcastLibraryQuery{FeedID: p.FeedID, View: view, Limit: p.MaxEpisodes}, p.EpisodeIDs)
	if err != nil {
		return out, err
	}
	out.Truncated = page.HasMore
	for _, ep := range page.Items {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		out.ScannedEpisodes++
		snapshot, ok, err := podcast.CachedSearchCues(s.podcastDataDir(), ep.PodcastEpisode)
		if err != nil {
			out.UnreadableEpisodes++
			continue
		}
		if !ok {
			out.UncachedEpisodes++
			continue
		}
		if !snapshot.Complete {
			out.PartialEpisodes++
		}
		matched := false
		for _, cue := range snapshot.Cues {
			lower := strings.ToLower(cue.Text)
			i := strings.Index(lower, query)
			if i < 0 {
				continue
			}
			if !matched {
				out.MatchedEpisodes++
				matched = true
			}
			out.Total++
			if out.Total <= out.Offset || len(out.Items) >= out.Limit {
				continue
			}
			text := safeText(cue.Text, len(cue.Text)+256)
			if len(text) > 768 && i > 256 && text == cue.Text {
				start := max(0, utf8.RuneCountInString(lower[:i])-60)
				text = string([]rune(text)[start:])
			}
			out.Items = append(out.Items, control.TranscriptHit{
				EpisodeID:    ep.ID,
				FeedID:       ep.FeedID,
				FeedTitle:    safeText(ep.FeedTitle, 192),
				EpisodeTitle: boundedText(publicEpisodeTitle(ep.PodcastEpisode, ""), 256),
				StartMs:      cue.StartMs,
				EndMs:        cue.EndMs,
				Text:         boundedText(text, 768),
				Source:       snapshot.Source,
			})
		}
	}
	out.HasMore = out.Offset+len(out.Items) < out.Total
	return out, nil
}
