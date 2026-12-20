package app

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

// Limit UTF-8 bytes, leaving space for JSON escaping and the MCP text copy.
func boundedText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n])
}

// Require a path segment so a standalone slash remains a separator.
var privateText = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|(?:token|signature|sig|password|api[_-]?key)=)\S*|(?:^|[\s(])(?:/|~/|[a-z]:\\)[^\s)]\S*`)

func redactText(s string) string {
	if !strings.ContainsAny(s, "/:=") {
		return s
	}
	return privateText.ReplaceAllStringFunc(s, func(match string) string {
		// Only path matches consume the preceding delimiter.
		prefix := ""
		if strings.ContainsAny(match[:1], " \t\n\r\f(") {
			prefix = match[:1]
		}
		suffix := match[len(strings.TrimRight(match, ")")):]
		return prefix + "[redacted]" + suffix
	})
}

func safeText(s string, n int) string {
	return boundedText(redactText(s), n)
}

func feedSummary(f model.PodcastFeed) control.FeedSummary {
	out := control.FeedSummary{
		ID:                 f.ID,
		Title:              safeText(f.Title, 384),
		Author:             safeText(f.Author, 256),
		EpisodeCount:       f.EpisodeCount,
		UnplayedCount:      f.UnplayedCount,
		Subscribed:         f.Subscribed,
		RefreshedAt:        safeText(f.RefreshedAt, 64),
		InitialSyncPending: f.InitialSyncPending,
	}
	if f.Error != "" {
		out.Error = "refresh_failed"
	}
	return out
}

func invalid(msg string) error { return control.NewError(control.CodeInvalidArgument, msg) }

func (s *Service) controlFeed(ctx context.Context, id string) (control.FeedSummary, error) {
	if strings.TrimSpace(id) == "" {
		return control.FeedSummary{}, invalid("feedId is required")
	}
	f, err := s.store.SubscribedFeed(ctx, id)
	if errors.Is(err, store.ErrPodcastNotFound) {
		return control.FeedSummary{}, control.NewError(control.CodeNotFound, "subscription not found")
	}
	if err != nil {
		return control.FeedSummary{}, err
	}
	return feedSummary(f), nil
}

func (s *Service) subscribedEpisode(ctx context.Context, id string) (model.PodcastEpisodeDetail, error) {
	if strings.TrimSpace(id) == "" {
		return model.PodcastEpisodeDetail{}, invalid("episodeId is required")
	}
	page, err := s.store.QuerySubscribedEpisodes(ctx, model.PodcastLibraryQuery{Limit: 1}, []string{id})
	if err != nil {
		return model.PodcastEpisodeDetail{}, err
	}
	if len(page.Items) == 0 {
		return model.PodcastEpisodeDetail{}, control.NewError(control.CodeNotFound, "subscribed episode not found")
	}
	return page.Items[0], nil
}

func (s *Service) controlLibrary(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "feeds.list":
		var p control.SearchParams
		if err := control.DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		limit, offset := clampControlPage(p.Limit, p.Offset, 50, 200)
		feeds, err := s.store.ListPodcastFeeds(ctx, p.Query)
		if err != nil {
			return nil, err
		}
		start := min(len(feeds), offset)
		end := min(len(feeds), start+limit)
		out := control.FeedPage{
			PageMeta: control.PageMeta{Limit: limit,
				Offset:  offset,
				Total:   len(feeds),
				HasMore: end < len(feeds)},
			Items: []control.FeedSummary{},
		}
		for _, f := range feeds[start:end] {
			out.Items = append(out.Items, feedSummary(f))
		}
		return out, nil
	case "feeds.get":
		var p control.FeedParams
		if err := control.DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		return s.controlFeed(ctx, p.FeedID)
	default:
		var p control.EpisodeParams
		if err := control.DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		ep, err := s.subscribedEpisode(ctx, p.EpisodeID)
		if err != nil {
			return nil, err
		}
		cfg, err := s.store.PodcastShowSettings(ep.FeedID)
		if err != nil {
			return nil, err
		}
		out := control.EpisodeDetail{
			TranscriptAvailability: s.transcriptAvailability(ep.PodcastEpisode),
			EpisodeSummary:         toEpisodeSummary(ep, cfg, s.GetSettings()),
			Description:            safeText(ep.Description, 8192),
			Chapters:               []control.Chapter{},
			HasRemoteChapters:      ep.ChaptersURL != "",
		}
		for _, ch := range ep.Chapters {
			if len(out.Chapters) >= 100 {
				out.ChaptersTruncated = true
				break
			}
			out.Chapters = append(out.Chapters, control.Chapter{Title: safeText(ch.Title, 256), PositionMs: ch.PositionMs})
		}
		return out, nil
	}
}

// Untitled podcast episodes may use their private media URL as a title.
func sanitizePodcastStatus(st *control.PlaybackStatus) {
	if st.MediaKind == nil || *st.MediaKind != "podcast" {
		return
	}
	if st.Title != nil {
		title := safeText(*st.Title, 384)
		st.Title = &title
	}
	if st.ShowTitle != nil {
		title := safeText(*st.ShowTitle, 256)
		st.ShowTitle = &title
	}
}

// Keep resolution separate from ResolveDeepLink, which may contact the
// station directory and populate the catalog on a miss.
func (s *Service) resolveLocalLink(raw string) (control.LinkMatch, error) {
	p, err := ParseDeepLink(raw)
	if err != nil {
		return control.LinkMatch{}, invalid("invalid or blocked Radio Desktop link")
	}
	out := control.LinkMatch{Kind: p.Kind, StartAtMs: p.StartAtMs}
	switch p.Kind {
	case "station", "custom_station":
		var st model.Station
		if p.Kind == "station" {
			st, out.Matched, err = s.store.GetStation(p.StationUUID)
		} else {
			st, out.Matched, err = s.store.FindStationByStreamURL(p.CustomURL)
		}
		if out.Matched {
			out.StationUUID = st.StationUUID
		}
	case "podcast_show", "podcast_episode":
		if feed, ok := s.findSubscribedFeed(p.FeedURL, p.FallbackURL); ok {
			out.FeedID = feed.ID
			out.Matched = true
			if p.Kind == "podcast_episode" {
				out.EpisodeID, out.Matched, err = s.store.FindPodcastEpisodeID(feed.ID, p.GUID, p.Enclosure)
			}
		}
	}
	if err != nil {
		return control.LinkMatch{}, control.NewError(control.CodeInternalError, "cannot resolve local link")
	}
	return out, nil
}
