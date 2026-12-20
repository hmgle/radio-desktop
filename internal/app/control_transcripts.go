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
			text := redactText(cue.Text)
			lower := strings.ToLower(text)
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
			out.Items = append(out.Items, control.TranscriptHit{
				EpisodeID:    ep.ID,
				FeedID:       ep.FeedID,
				FeedTitle:    safeText(ep.FeedTitle, 192),
				EpisodeTitle: boundedText(publicEpisodeTitle(ep.PodcastEpisode, ""), 256),
				StartMs:      cue.StartMs,
				EndMs:        cue.EndMs,
				Text:         transcriptExcerpt(text, lower, i, len(query)),
				Source:       snapshot.Source,
			})
		}
	}
	out.HasMore = out.Offset+len(out.Items) < out.Total
	return out, nil
}

// Simple Unicode lowercasing preserves rune count, but the byte widths can
// change. Map the matched rune range back to the redacted original.
func transcriptExcerpt(text, lower string, offset, size int) string {
	const budget = 768
	if len(text) <= budget {
		return text
	}
	runes := []rune(text)
	first := min(len(runes), utf8.RuneCountInString(lower[:offset]))
	last := min(len(runes), first+utf8.RuneCountInString(lower[offset:offset+size]))
	start := max(0, first-60)
	// Preserve the whole match even when its original spelling takes more bytes.
	for used := len(string(runes[start:last])); used > budget && start < first; start++ {
		used -= utf8.RuneLen(runes[start])
	}
	return boundedText(string(runes[start:min(len(runes), start+budget)]), budget)
}
