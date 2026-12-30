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
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/store"
)

func invalid(msg string) error { return control.NewError(control.CodeInvalidArgument, msg) }

func boundedText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n])
}

var privateText = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|(?:token|signature|sig|password|api[_-]?key)=)\S*|(?:^|[\s(])(?:/|~/|[a-z]:\\)[^\s)]\S*`)

func redactText(s string) string {
	if !strings.ContainsAny(s, "/:=") {
		return s
	}
	return privateText.ReplaceAllStringFunc(s, func(match string) string {
		prefix := ""
		if strings.ContainsAny(match[:1], " \t\n\r\f(") {
			prefix = match[:1]
		}
		return prefix + "[redacted]" + match[len(strings.TrimRight(match, ")")):]
	})
}

func safeText(s string, n int) string { return boundedText(redactText(s), n) }

func feedSummary(f model.PodcastFeed) control.FeedSummary {
	out := control.FeedSummary{
		ID: f.ID, Title: safeText(f.Title, 384), Author: safeText(f.Author, 256),
		EpisodeCount: f.EpisodeCount, UnplayedCount: f.UnplayedCount, Subscribed: f.Subscribed,
		RefreshedAt: safeText(f.RefreshedAt, 64), InitialSyncPending: f.InitialSyncPending,
	}
	if f.Error != "" {
		out.Error = "refresh_failed"
	}
	return out
}

func (s *Service) controlFeed(ctx context.Context, id string) (control.FeedSummary, error) {
	if strings.TrimSpace(id) == "" {
		return control.FeedSummary{}, invalid("feedId is required")
	}
	f, err := s.store.SubscribedFeed(ctx, id)
	if errors.Is(err, store.ErrPodcastNotFound) {
		return control.FeedSummary{}, control.NewError(control.CodeNotFound, "subscription not found")
	}
	return feedSummary(f), err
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

func sanitizePodcastStatus(st *control.PlaybackStatus) {
	if st.MediaKind == nil || *st.MediaKind != "podcast" {
		return
	}
	if st.Title != nil {
		t := safeText(*st.Title, 384)
		st.Title = &t
	}
	if st.ShowTitle != nil {
		t := safeText(*st.ShowTitle, 256)
		st.ShowTitle = &t
	}
}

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
			out.FeedID, out.Matched = feed.ID, true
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

func (s *Service) controlLibrary(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "feeds.list":
		p, err := decodeStrict[control.SearchParams](raw)
		if err != nil {
			return nil, err
		}
		limit, offset := clampControlPage(p.Limit, p.Offset, 50, 200)
		feeds, err := s.store.ListPodcastFeeds(ctx, p.Query)
		if err != nil {
			return nil, err
		}
		start, end := min(len(feeds), offset), min(len(feeds), offset+limit)
		out := control.FeedPage{PageMeta: control.PageMeta{Limit: limit, Offset: offset, Total: len(feeds), HasMore: end < len(feeds)}, Items: make([]control.FeedSummary, 0, max(0, end-start))}
		for _, f := range feeds[start:end] {
			out.Items = append(out.Items, feedSummary(f))
		}
		return out, nil
	case "feeds.get":
		p, err := decodeStrict[control.FeedParams](raw)
		if err != nil {
			return nil, err
		}
		return s.controlFeed(ctx, p.FeedID)
	case "episodes.search", "episodes.query":
		p, err := decodeStrict[control.EpisodeSearchParams](raw)
		if err != nil {
			return nil, err
		}
		if err := p.Validate(); err != nil {
			return nil, err
		}
		limit, offset := clampControlPage(p.Limit, p.Offset, 20, 200)
		res, err := s.store.QuerySubscribedEpisodes(ctx, model.PodcastLibraryQuery{
			FeedID: p.FeedID, View: p.View, Status: p.Status, DownloadedOnly: p.DownloadedOnly,
			Query: strings.TrimSpace(p.Query), Sort: "newest", Limit: limit, Offset: offset,
		}, nil)
		if err != nil {
			return nil, err
		}
		items, err := s.episodeSummaries(ctx, res.Items)
		return control.EpisodePage{PageMeta: control.PageMeta{Total: res.Total, Offset: offset, Limit: limit, HasMore: offset+len(items) < res.Total}, Items: items}, err
	case "queue.list":
		var p control.SearchParams
		if err := decodeOptionalJSON(raw, &p); err != nil {
			return nil, err
		}
		limit, offset := clampControlPage(p.Limit, p.Offset, 50, 200)
		all, err := s.store.ListPodcastQueue()
		if err != nil {
			return nil, err
		}
		items := []control.EpisodeSummary{}
		if offset < len(all) {
			if items, err = s.episodeSummaries(ctx, all[offset:min(offset+limit, len(all))]); err != nil {
				return nil, err
			}
		}
		return control.EpisodePage{PageMeta: control.PageMeta{Total: len(all), Offset: offset, Limit: limit, HasMore: offset+len(items) < len(all)}, Items: items}, nil
	default:
		p, err := decodeStrict[control.EpisodeParams](raw)
		if err != nil {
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
			Description:            safeText(ep.Description, 8192), Chapters: []control.Chapter{}, HasRemoteChapters: ep.ChaptersURL != "",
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

type feedRefreshSummary struct {
	FeedID      string `json:"feedId"`
	OK          bool   `json:"ok"`
	NewEpisodes int    `json:"newEpisodes"`
	Error       string `json:"error,omitempty"`
}

func (s *Service) controlFeedMaintenance(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	p, err := control.DecodeFeedMaintenance(method, raw)
	if err != nil || ctx.Err() != nil {
		if err != nil {
			return nil, err
		}
		return nil, ctx.Err()
	}
	id := p.FeedID
	switch method {
	case "feeds.refresh":
		if s.podcastMgr == nil {
			return nil, control.NewError(control.CodeNotReady, "podcast manager is not ready")
		}
		results, err := s.PodcastRefresh(ctx, id)
		if errors.Is(err, store.ErrPodcastNotFound) || (err == nil && id != "" && len(results) == 0) {
			return nil, control.NewError(control.CodeNotFound, "subscription not found")
		}
		if err != nil {
			return nil, err
		}
		items := make([]feedRefreshSummary, len(results))
		for i, r := range results {
			items[i] = feedRefreshSummary{FeedID: r.FeedID, OK: r.OK, NewEpisodes: r.NewEpisodes}
			if !r.OK {
				items[i].Error = "refresh_failed"
			}
		}
		return map[string]any{"items": items, "total": len(items)}, nil
	case "feeds.unsubscribe":
		if err = s.PodcastUnsubscribe(id); err == nil {
			return map[string]any{"feedId": id, "subscribed": false, "changed": true}, nil
		}
	case "feeds.settings.get":
		if _, err := s.controlFeed(ctx, id); err != nil {
			return nil, err
		}
		return s.PodcastGetShowSettings(id)
	case "feeds.settings.update":
		var cfg model.PodcastShowSettings
		if cfg, err = s.PodcastPatchShowSettings(ctx, id, *p.Patch); err == nil {
			return cfg, nil
		}
	}
	if errors.Is(err, store.ErrPodcastNotFound) {
		return nil, control.NewError(control.CodeNotFound, "subscription not found")
	}
	return nil, err
}

func (s *Service) controlLibraryOp(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	req, err := control.DecodeLibraryOpRequest(method, raw)
	if err != nil {
		return nil, err
	}
	switch p := req.(type) {
	case *control.EpisodeSaveParams:
		epID := strings.TrimSpace(p.EpisodeID)
		changed, err := s.store.SetPodcastEpisodeSaved(ctx, epID, *p.Saved)
		if err != nil {
			if errors.Is(err, store.ErrPodcastNotFound) {
				return nil, control.NewError(control.CodeNotFound, "episode not found")
			}
			return nil, err
		}
		if changed {
			_ = EventPodcastChanged.Broadcast("episodes")
			s.mu.Lock()
			active := s.currentEpisodeID != "" && s.currentEpisodeID == epID
			s.mu.Unlock()
			if active {
				s.uiChanged()
			}
		}
		return control.EpisodeSaveResult{EpisodeID: epID, Saved: *p.Saved, Changed: changed}, nil
	case *control.EpisodeMarkParams:
		report, err := s.store.MarkPodcastEpisodesWithReport(ctx, p.EpisodeIDs, *p.Played)
		if err != nil {
			return nil, err
		}
		if report.Updated > 0 {
			_ = EventPodcastEpisodesMarked.Broadcast(PodcastEpisodesMarked{EpisodeIDs: report.UpdatedIDs, Played: *p.Played})
			_ = EventPodcastChanged.Broadcast("episodes")
			if s.podcastMgr != nil {
				s.podcastMgr.Wake()
			}
		}
		return control.EpisodeMarkResult{Played: *p.Played, Requested: report.Requested, Updated: report.Updated, Changed: report.Updated > 0, MissingIDs: report.MissingIDs}, nil
	case *control.EpisodeDismissInboxParams:
		report, err := s.store.DismissPodcastInboxBatch(ctx, p.EpisodeIDs)
		if err != nil {
			return nil, err
		}
		if report.Dismissed > 0 {
			_ = EventPodcastChanged.Broadcast("episodes")
		}
		return control.EpisodeDismissInboxResult{Requested: report.Requested, Dismissed: report.Dismissed, Changed: report.Dismissed > 0, MissingIDs: report.MissingIDs}, nil
	default:
		return nil, control.NewError(control.CodeUnsupported, "unsupported library operation")
	}
}

func (s *Service) controlQueueClear(ctx context.Context, raw json.RawMessage) (control.QueueClearResult, error) {
	if err := control.DecodeParams(raw, &struct{}{}); err != nil {
		return control.QueueClearResult{}, err
	}
	cleared, err := s.store.ClearPodcastQueueWithCount(ctx)
	if err != nil {
		return control.QueueClearResult{}, err
	}
	if cleared > 0 {
		_ = EventPodcastChanged.Broadcast("queue_cleared")
		if s.podcastMgr != nil {
			s.podcastMgr.Wake()
		}
	}
	return control.QueueClearResult{Action: "clear", Cleared: cleared, Changed: cleared > 0}, nil
}

var bookmarkErrRules = []errRule{
	{store.ErrPodcastNotFound, control.CodeNotFound, "local episode or bookmark not found"},
	{store.ErrBookmarkPosition, control.CodeInvalidArgument, "positionMs outside episode duration"},
	{context.Canceled, control.CodeTimeout, "bookmark request interrupted"},
	{context.DeadlineExceeded, control.CodeTimeout, "bookmark request interrupted"},
}

func bookmarkError(err error) error {
	return mapControlError(err, bookmarkErrRules, control.CodeInternalError, "bookmark operation failed")
}
func controlBookmark(b model.PodcastBookmark) control.Bookmark {
	return control.Bookmark{ID: b.ID, EpisodeID: b.EpisodeID, PositionMs: b.PositionMs, Note: b.Note}
}

func (s *Service) requireNonLocalBookmark(ctx context.Context, bookmarkID string) error {
	existing, err := s.store.GetBookmark(ctx, bookmarkID)
	if err != nil {
		return bookmarkError(err)
	}
	if model.IsLocalAudioID(existing.EpisodeID) {
		return bookmarkError(store.ErrPodcastNotFound)
	}
	return nil
}

func (s *Service) controlBookmarks(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	req, err := control.DecodeBookmarkRequest(method, raw)
	if err != nil {
		return nil, err
	}
	var change store.BookmarkChange
	var action string
	switch p := req.(type) {
	case *control.BookmarkListParams:
		if model.IsLocalAudioID(p.EpisodeID) {
			return nil, bookmarkError(store.ErrPodcastNotFound)
		}
		limit := control.MaxBookmarkPage
		if p.Limit != nil {
			limit = *p.Limit
		}
		items, total, err := s.store.BookmarkPage(ctx, p.EpisodeID, limit, p.Offset)
		if err != nil {
			return nil, bookmarkError(err)
		}
		page := control.BookmarkPage{PageMeta: control.PageMeta{Limit: limit, Offset: p.Offset, Total: total, HasMore: p.Offset+len(items) < total}, Items: make([]control.Bookmark, 0, len(items))}
		header, _ := json.Marshal(page)
		remaining := control.MaxResponseDataBytes - len(header)
		for _, item := range items {
			b := controlBookmark(item)
			raw, _ := json.Marshal(b)
			if len(page.Items) > 0 {
				remaining--
			}
			if len(raw) > remaining {
				if len(page.Items) == 0 {
					return nil, control.NewError(control.CodeResponseTooLarge, "bookmark exceeds response budget")
				}
				page.Limit, page.HasMore = len(page.Items), true
				break
			}
			remaining -= len(raw)
			page.Items = append(page.Items, b)
		}
		return page, nil
	case *control.BookmarkAddParams:
		if model.IsLocalAudioID(p.EpisodeID) {
			return nil, bookmarkError(store.ErrPodcastNotFound)
		}
		change, err = s.store.CreateBookmark(ctx, p.EpisodeID, *p.PositionMs, p.Note, store.BookmarkOptions{AllowDuplicate: p.AllowDuplicate})
		action = "added"
		if !change.Changed {
			action = "already_exists"
		}
	case *control.BookmarkEditParams:
		if err := s.requireNonLocalBookmark(ctx, p.BookmarkID); err != nil {
			return nil, err
		}
		change, err = s.store.EditBookmark(ctx, p.BookmarkID, *p.Note)
		action = "edited"
		if !change.Changed {
			action = "unchanged"
		}
	case *control.BookmarkDeleteParams:
		if err := s.requireNonLocalBookmark(ctx, p.BookmarkID); err != nil {
			return nil, err
		}
		change, err = s.store.DeleteBookmark(ctx, p.BookmarkID)
		action = "deleted"
	default:
		return nil, control.NewError(control.CodeUnsupported, "unsupported bookmark method")
	}
	if err != nil {
		return nil, bookmarkError(err)
	}
	s.notifyBookmarkChange(change)
	out := control.BookmarkResult{Action: action, Changed: change.Changed}
	if action == "deleted" {
		out.BookmarkID, out.EpisodeID = change.Bookmark.ID, change.Bookmark.EpisodeID
	} else {
		b := controlBookmark(change.Bookmark)
		out.Bookmark = &b
	}
	return out, nil
}

func (s *Service) controlTranscripts(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "transcript.search" {
		p, err := decodeStrict[control.TranscriptSearchParams](raw)
		if err != nil {
			return nil, err
		}
		return s.searchTranscripts(ctx, p)
	}
	var p control.TranscriptQueryParams
	if err := decodeOptionalJSON(raw, &p); err != nil {
		return nil, err
	}
	epID := strings.TrimSpace(p.EpisodeID)
	var curPosMs int64
	if epID == "" {
		s.mu.Lock()
		epID = s.currentEpisodeID
		s.np.mu.Lock()
		curPosMs = s.np.position.Milliseconds()
		s.np.mu.Unlock()
		s.mu.Unlock()
		if epID == "" {
			return nil, control.NewError(control.CodeNotFound, "no active subscribed podcast episode")
		}
	}
	ep, err := s.subscribedEpisode(ctx, epID)
	if err != nil {
		return nil, err
	}
	fromMs, toMs := p.FromMs, p.ToMs
	if fromMs == nil && toMs == nil && (p.AroundMs != nil || p.WindowMs != nil) {
		center := curPosMs
		if p.AroundMs != nil {
			center = *p.AroundMs
		}
		win := int64(30_000)
		if p.WindowMs != nil && *p.WindowMs > 0 {
			win = min(*p.WindowMs, int64(600_000))
		}
		f := max(int64(0), center-win/2)
		t := max(f+1000, center+(win-win/2))
		fromMs, toMs = &f, &t
	}
	page, err := podcast.QueryCachedTranscript(s.podcastDataDir(), ep.PodcastEpisode, podcast.TranscriptQuery{FromMs: fromMs, ToMs: toMs, Offset: p.Offset, Limit: p.Limit})
	if err != nil {
		if errors.Is(err, podcast.ErrInvalidTimeRange) {
			return nil, control.NewError(control.CodeInvalidTimeRange, "invalid transcript time range (from must be < to and >= 0)")
		}
		return nil, control.NewError(control.CodeInternalError, "cannot read cached transcript")
	}
	for i := range page.Items {
		page.Items[i].Text = redactText(page.Items[i].Text)
	}
	if page.Source != nil {
		switch *page.Source {
		case "feed", "import", "local-asr":
		default:
			if page.Coverage == "partial" {
				*page.Source = "local-asr"
			} else {
				page.Source = nil
			}
		}
	}
	return page, nil
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func indexFoldASCII(haystack, lowerNeedle string) int {
	n := len(lowerNeedle)
	if n == 0 {
		return 0
	}
	limit := len(haystack) - n
	if limit < 0 {
		return -1
	}
	first := lowerNeedle[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	for i := 0; i <= limit; i++ {
		if c := haystack[i]; c != first && c != firstUpper {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			hc := haystack[i+j]
			if hc >= 'A' && hc <= 'Z' {
				hc += 'a' - 'A'
			}
			if hc != lowerNeedle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func (s *Service) searchTranscripts(ctx context.Context, p control.TranscriptSearchParams) (control.TranscriptMatches, error) {
	out := control.TranscriptMatches{Items: []control.TranscriptHit{}}
	query := strings.ToLower(strings.TrimSpace(p.Query))
	if query == "" || len(query) > 256 || p.MaxEpisodes < 0 || p.MaxEpisodes > 200 || len(p.EpisodeIDs) > 200 || (p.EpisodeIDs != nil && len(p.EpisodeIDs) == 0) {
		return out, invalid("invalid transcript query or episode limit")
	}
	for _, id := range p.EpisodeIDs {
		if strings.TrimSpace(id) == "" {
			return out, invalid("invalid episode id")
		}
	}
	view := map[string]string{"": "all", "all": "all", "recent": "history", "queue": "queue"}[p.Scope]
	if view == "" {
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

	asciiQuery := isASCIIString(query)
	queryHitsRedactedToken := strings.Contains("[redacted]", query)
	findMatch := func(text string) (int, string) {
		if asciiQuery {
			return indexFoldASCII(text, query), ""
		}
		lower := strings.ToLower(text)
		return strings.Index(lower, query), lower
	}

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
		var feedTitle, epTitle string
		for _, cue := range snapshot.Cues {
			rawText := cue.Text
			var text, lower string
			var idx int
			if !queryHitsRedactedToken {
				if idx, lower = findMatch(rawText); idx < 0 {
					continue
				}
				text = rawText
				if strings.ContainsAny(rawText, "/:=") {
					if text = redactText(rawText); text != rawText {
						if idx, lower = findMatch(text); idx < 0 {
							continue
						}
					}
				}
			} else {
				text = redactText(rawText)
				if idx, lower = findMatch(text); idx < 0 {
					continue
				}
			}
			if !matched {
				out.MatchedEpisodes++
				matched = true
				feedTitle, epTitle = safeText(ep.FeedTitle, 192), boundedText(publicEpisodeTitle(ep.PodcastEpisode, ""), 256)
			}
			out.Total++
			if out.Total <= out.Offset || len(out.Items) >= out.Limit {
				continue
			}
			excerpt := text
			if len(text) > 768 {
				if lower == "" {
					lower = strings.ToLower(text)
					idx = strings.Index(lower, query)
				}
				excerpt = transcriptExcerpt(text, lower, idx, len(query))
			}
			out.Items = append(out.Items, control.TranscriptHit{
				EpisodeID: ep.ID, FeedID: ep.FeedID, FeedTitle: feedTitle, EpisodeTitle: epTitle,
				StartMs: cue.StartMs, EndMs: cue.EndMs, Text: excerpt, Source: snapshot.Source,
			})
		}
	}
	out.HasMore = out.Offset+len(out.Items) < out.Total
	return out, nil
}

func transcriptExcerpt(text, lower string, offset, size int) string {
	const budget = 768
	if len(text) <= budget {
		return text
	}
	runes := []rune(text)
	first := min(len(runes), utf8.RuneCountInString(lower[:offset]))
	last := min(len(runes), first+utf8.RuneCountInString(lower[offset:offset+size]))
	start := max(0, first-60)
	for used := len(string(runes[start:last])); used > budget && start < first; start++ {
		used -= utf8.RuneLen(runes[start])
	}
	return boundedText(string(runes[start:min(len(runes), start+budget)]), budget)
}
