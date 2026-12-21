package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/store"
)

// Tokens live in the running app, so separate short-lived CLI clients can use
// them. Keep only bounded metadata for the requested action. Playback tokens
// are distinct from preview and subscription credentials and never go to disk.
type tokenKind int

const (
	candidateToken tokenKind = iota
	previewToken
	playbackToken
)

type discoveryEntry struct {
	episode       *model.PodcastTransientEpisode
	expires       time.Time
	rss, apple    string
	title, author string
	seed          *model.PodcastFeed
}

type discoveryState struct {
	mu      sync.Mutex
	entries map[string]discoveryEntry
	client  *podcast.Client
}

func (d *discoveryState) put(e discoveryEntry) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.entries == nil {
		d.entries = make(map[string]discoveryEntry)
	}
	now := time.Now()
	// Sweep expired entries / evict oldest only at capacity (O(1) amortized instead of O(N^2)).
	if len(d.entries) >= 512 {
		var oldest string
		for id, item := range d.entries {
			if !item.expires.After(now) {
				delete(d.entries, id)
				continue
			}
			if oldest == "" || item.expires.Before(d.entries[oldest].expires) {
				oldest = id
			}
		}
		if len(d.entries) >= 512 && oldest != "" {
			delete(d.entries, oldest)
		}
	}
	id := rand.Text()
	e.expires = now.Add(10 * time.Minute)
	d.entries[id] = e
	return id
}

func (d *discoveryState) get(id string, kind tokenKind) (discoveryEntry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if strings.TrimSpace(id) == "" {
		return discoveryEntry{}, invalid("missing podcast token")
	}
	e, ok := d.entries[id]
	if !ok || !e.expires.After(time.Now()) || (e.seed != nil) != (kind == previewToken) || (e.episode != nil) != (kind == playbackToken) {
		return discoveryEntry{}, control.NewError(control.CodeExpiredToken, "invalid or expired podcast token")
	}
	return e, nil
}

func (s *Service) publicPodcasts() *podcast.Client {
	d := &s.discovery
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client == nil {
		d.client = s.ensurePodcastClient().PublicClient()
	}
	return d.client
}

func discoveryError(err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return control.NewError(control.CodeTimeout, "podcast request timed out")
	case errors.Is(err, podcast.ErrRateLimited):
		return control.NewError(control.CodeRateLimited, "directory rate limited")
	case errors.Is(err, podcast.ErrDirectoryRedirect):
		return control.NewError(control.CodeInternalError, podcast.ErrDirectoryRedirect.Error())
	case errors.Is(err, podcast.ErrDirectoryRequest):
		return control.NewError(control.CodeInternalError, "podcast directory request failed. Check network and proxy settings")
	case errors.Is(err, podcast.ErrDirectoryResponse):
		return control.NewError(control.CodeInternalError, podcast.ErrDirectoryResponse.Error())
	case errors.Is(err, podcast.ErrNoPublicFeed):
		return control.NewError(control.CodeNoPublicFeed, "no public feed available")
	case errors.Is(err, podcast.ErrPublicTarget):
		return control.NewError(control.CodeInvalidFeed, "podcast destination blocked by public feed policy")
	case errors.Is(err, podcast.ErrInvalidURL), errors.Is(err, podcast.ErrInvalidFeed), errors.Is(err, podcast.ErrLimit):
		return control.NewError(control.CodeInvalidFeed, "invalid or oversized feed")
	case errors.Is(err, store.ErrPodcastURLConflict):
		return control.NewError(control.CodeFeedConflict, "subscription identities conflict")
	default:
		return control.NewError(control.CodeInternalError, "podcast request failed")
	}
}

func (s *Service) controlDiscovery(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "podcasts.categories", "podcasts.charts", "podcasts.channel_shows", "podcasts.discover":
		p, err := control.DecodeBrowseParams(method, raw)
		if err != nil {
			return nil, err
		}
		return s.browsePodcasts(ctx, p)
	case "podcasts.search":
		var p control.DirectoryParams
		if err := control.DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		p.Query = strings.TrimSpace(p.Query)
		if p.Query == "" || len(p.Query) > 512 || p.Limit < 0 || p.Limit > 25 {
			return nil, invalid("expected query and limit up to 25")
		}
		if p.Country == "" {
			p.Country = s.defaultPodcastCountry()
		}
		country, err := podcast.NormalizeCountry(p.Country, "US")
		if err != nil {
			return nil, invalid("invalid country")
		}
		if p.Limit == 0 {
			p.Limit = 10
		}
		return s.searchDirectory(ctx, p.Query, country, p.Limit)
	case "podcasts.preview":
		var p control.CandidateParams
		if err := control.DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		entry, err := s.discovery.get(p.CandidateID, candidateToken)
		if err != nil {
			return nil, err
		}
		return s.previewCandidate(ctx, entry)
	default:
		var p control.PreviewParams
		if err := control.DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		entry, err := s.discovery.get(p.PreviewID, previewToken)
		if err != nil {
			return nil, err
		}
		return s.subscribePreview(ctx, entry)
	}
}

func (s *Service) searchDirectory(ctx context.Context, q, country string, limit int) (any, error) {
	res, err := s.publicPodcasts().SearchGrouped(ctx, q, country, limit, nil)
	if err != nil {
		return nil, discoveryError(err)
	}
	show, err := s.directoryShowBuilder(country)
	if err != nil {
		return nil, err
	}
	out := control.DirectoryResult{
		Country:        res.Country,
		PartialFailure: len(res.Warnings) > 0,
		Warnings:       append([]string{}, res.Warnings...),
		Shows:          []control.DirectoryShow{},
		Episodes:       []control.DirectoryEpisode{},
	}
	for _, v := range res.Shows[:min(limit, len(res.Shows))] {
		out.Shows = append(out.Shows, show(v))
	}
	for _, v := range res.Episodes[:min(limit, len(res.Episodes))] {
		item := show(model.PodcastDirectoryItem{CollectionID: v.CollectionID, FeedURL: v.FeedURL, CollectionViewURL: v.CollectionViewURL, CollectionName: v.CollectionName})
		out.Episodes = append(out.Episodes, control.DirectoryEpisode{
			Show:        item,
			Description: safeText(v.Description, 768),
			SampleEpisode: control.SampleEpisode{
				PlaybackID: s.playbackToken(model.PodcastTransientEpisode{
					URL: v.EpisodeURL, Title: v.TrackName, FeedTitle: item.Title,
					FeedAuthor: item.Author, FeedURL: v.FeedURL, SubscriptionURL: podcast.DirectoryShowURL(v.CollectionID,
						country), LocalFeedID: item.LocalFeedID, GUID: v.EpisodeGUID,
					Published: v.Published, DurationMs: v.DurationMs, FeedImage: v.ArtworkURL,
					Description: v.Description,
				}),
				Title:      safeText(v.TrackName, 384),
				Published:  safeText(v.Published, 64),
				DurationMs: v.DurationMs,
			},
		})
	}
	return out, nil
}

func (s *Service) playbackToken(ep model.PodcastTransientEpisode) string {
	ep.URL = validDiscoveryURL(ep.URL)
	if ep.URL == "" || !podcast.PublicCandidate(ep.URL) {
		return ""
	}
	ep.FeedURL = validDiscoveryURL(ep.FeedURL)
	ep.SubscriptionURL = validDiscoveryURL(ep.SubscriptionURL)
	ep.FeedImage = validDiscoveryURL(ep.FeedImage)
	ep.Title = safeText(ep.Title, 384)
	ep.FeedTitle = safeText(ep.FeedTitle, 384)
	ep.FeedAuthor = safeText(ep.FeedAuthor, 256)
	ep.Published = safeText(ep.Published, 64)
	ep.Description = safeText(ep.Description, 768)
	if len(ep.GUID) > 4096 {
		ep.GUID = ""
	} else {
		ep.GUID = strings.Clone(ep.GUID)
	}
	return s.discovery.put(discoveryEntry{episode: &ep})
}

func validDiscoveryURL(raw string) string {
	if len(raw) > 4096 {
		return ""
	}
	if u, err := podcast.ValidateURL(raw, nil); err == nil {
		return strings.Clone(u.String())
	}
	return ""
}

func (s *Service) previewCandidate(ctx context.Context, e discoveryEntry) (any, error) {
	c := s.publicPodcasts()
	out := control.PreviewResult{Title: e.title, Author: e.author, Source: "directory_only", RSSStatus: "missing", Episodes: []control.SampleEpisode{}}
	if e.rss == "" && e.apple != "" {
		urls, err := c.Discover(ctx, e.apple)
		if err != nil {
			return nil, discoveryError(err)
		}
		if len(urls) > 1 {
			out.RSSStatus = "multiple_candidates"
			return out, nil
		}
		if len(urls) == 1 {
			e.rss = validDiscoveryURL(urls[0])
		}
	}
	var preview *model.PodcastPreview
	var err error
	if e.rss != "" {
		preview, _, err = c.FetchPreviewWithDiscovery(ctx, e.rss, podcast.DefaultPreviewEpisodes)
		if err == nil && preview != nil && len(preview.CandidateURLs) > 0 {
			if len(preview.CandidateURLs) > 1 {
				out.RSSStatus = "multiple_candidates"
				return out, nil
			}
			preview, _, err = c.FetchPreview(ctx, preview.CandidateURLs[0], podcast.DefaultPreviewEpisodes)
		}
		if err == nil && preview != nil {
			out.Source = "rss"
			out.RSSStatus = "ok"
		} else {
			out.RSSStatus = "unreachable"
			if errors.Is(err, podcast.ErrPublicTarget) || errors.Is(err, podcast.ErrInvalidFeed) || errors.Is(err, podcast.ErrInvalidURL) || errors.Is(err, podcast.ErrLimit) {
				out.RSSStatus = "invalid"
			}
		}
	}
	if preview == nil && e.apple != "" && ctx.Err() == nil {
		preview, _, err = c.FetchAppleShow(ctx, e.apple, podcast.DefaultPreviewEpisodes)
		if err == nil && preview != nil {
			out.Source = "apple_lookup"
		}
	}
	if ctx.Err() != nil {
		return nil, discoveryError(ctx.Err())
	}
	if preview == nil {
		if err != nil && !errors.Is(err, podcast.ErrNoPublicFeed) {
			return nil, discoveryError(err)
		}
		return out, nil
	}
	f := preview.Feed
	if validDiscoveryURL(f.URL) == "" {
		return nil, discoveryError(podcast.ErrInvalidURL)
	}
	local, err := s.store.SubscribedPodcastURLMap()
	if err != nil {
		return nil, discoveryError(err)
	}
	candidates := []model.PodcastDirectoryItem{{FeedURL: f.URL, CollectionViewURL: e.apple}, {FeedURL: e.rss}}
	podcast.AnnotateDirectoryItems(candidates, local)
	for _, v := range candidates {
		if v.LocalFeedID != "" {
			out.LocalFeedID = v.LocalFeedID
			break
		}
	}
	out.AlreadySubscribed = out.LocalFeedID != ""
	out.Subscribable = true
	out.Title = safeText(f.Title, 384)
	out.Author = safeText(f.Author, 256)
	out.Description = safeText(f.Description, 4096)
	out.EpisodesTruncated = preview.EpisodesTruncated
	out.EpisodesCap = preview.EpisodesCap
	var latest time.Time
	for _, ep := range preview.Episodes {
		if len(out.Episodes) == podcast.DefaultPreviewEpisodes {
			out.EpisodesTruncated = true
			break
		}
		sample := control.SampleEpisode{
			PlaybackID: s.playbackToken(model.PodcastTransientEpisode{
				URL: ep.URL, Title: ep.Title, FeedTitle: f.Title,
				FeedAuthor: f.Author, FeedURL: f.URL, LocalFeedID: out.LocalFeedID,
				GUID: ep.GUID, Published: ep.Published, DurationMs: ep.DurationMs,
				FeedImage: f.Image, Description: ep.Description,
			}),
			Title:      publicEpisodeTitle(ep, ""),
			Published:  safeText(ep.Published, 64),
			DurationMs: ep.DurationMs,
		}
		if t, err := time.Parse(time.RFC3339, ep.Published); err == nil && t.After(latest) {
			latest = t
			out.LatestPublished = sample.Published
		}
		if out.AlreadySubscribed {
			id, ok, err := s.store.FindPodcastEpisodeID(out.LocalFeedID, ep.GUID, ep.URL)
			if err != nil {
				return nil, discoveryError(err)
			}
			if ok {
				sample.LocalEpisodeID = id
			}
		}
		sample.PossibleDuplicate, err = s.store.HasSimilarSubscribedEpisode(ctx, out.LocalFeedID, ep.GUID, ep.URL)
		if err != nil {
			return nil, discoveryError(err)
		}
		out.Episodes = append(out.Episodes, sample)
	}
	out.SampleEpisodeCount = len(out.Episodes)
	// Bind to the resolved feed and retain only the seed needed for first sync.
	e.seed = &model.PodcastFeed{
		URL:         f.URL,
		Title:       boundedText(f.Title, 1024),
		Author:      boundedText(f.Author, 512),
		Description: boundedText(f.Description, 4096),
		Image:       validDiscoveryURL(f.Image),
		Website:     validDiscoveryURL(f.Website),
	}
	out.PreviewID = s.discovery.put(e)
	return out, nil
}

func (s *Service) subscribePreview(ctx context.Context, e discoveryEntry) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	feed, action, err := s.store.SubscribePublicFeed(*e.seed, e.rss, e.apple)
	if err != nil {
		return nil, discoveryError(err)
	}
	changed := action != "already_subscribed"
	if changed {
		s.finishPodcastSubscription(feed)
	}
	summary, err := s.controlFeed(ctx, feed.ID)
	if err != nil {
		return nil, err
	}
	return control.SubscriptionResult{
		Action:             action,
		Changed:            changed,
		FeedID:             feed.ID,
		Subscribed:         summary.Subscribed,
		InitialSyncPending: summary.InitialSyncPending,
		Feed:               summary,
	}, nil
}

// Share subscription annotations and token identity across directory surfaces.
func (s *Service) directoryShowBuilder(country string) (func(model.PodcastDirectoryItem) control.DirectoryShow, error) {
	subscribed, err := s.store.SubscribedPodcastURLMap()
	if err != nil {
		return nil, discoveryError(err)
	}
	seen := map[string]control.DirectoryShow{}
	return func(v model.PodcastDirectoryItem) control.DirectoryShow {
		id, rss, view, title, author := v.CollectionID, v.FeedURL, v.CollectionViewURL, v.CollectionName, v.ArtistName
		apple := podcast.DirectoryShowURL(id, country)
		if apple == "" {
			apple = podcast.CanonicalApplePodcastURL(view)
		}
		rss = validDiscoveryURL(rss)
		key := apple
		if key == "" {
			key = rss
		}
		if prev, ok := seen[key]; ok {
			return prev
		}
		item := []model.PodcastDirectoryItem{{FeedURL: rss, CollectionViewURL: apple}}
		podcast.AnnotateDirectoryItems(item, subscribed)
		local := item[0].LocalFeedID
		result := control.DirectoryShow{ArtistID: safeText(v.ArtistID, 64), ChartRank: v.ChartRank, Genre: safeText(v.PrimaryGenreName, 128), Title: safeText(title, 384), Author: safeText(author, 256), LocalFeedID: local, Subscribed: local != ""}
		if key != "" {
			result.CandidateID = s.discovery.put(discoveryEntry{rss: rss, apple: apple, title: result.Title, author: result.Author})
			seen[key] = result
		}
		return result
	}, nil
}

func (s *Service) browsePodcasts(ctx context.Context, params any) (any, error) {
	var country, category string
	var limit int
	var random bool
	switch p := params.(type) {
	case *struct{}:
		return s.PodcastCategories(), nil
	case *control.DiscoverParams:
		return s.discoverFeeds(ctx, p.URL)
	case *control.ChartParams:
		var err error
		category, err = podcast.ResolveCategoryID(p.Category)
		if err != nil {
			return nil, invalid("invalid podcast category")
		}
		country, limit, random = p.Country, p.Limit, p.Random
	case *control.ChannelParams:
		country, limit = p.Country, p.Limit
	}
	if strings.TrimSpace(country) == "" {
		country = s.defaultPodcastCountry()
	}
	country, err := podcast.NormalizeCountry(country, "US")
	if err != nil {
		return nil, invalid("invalid country")
	}
	var items []model.PodcastDirectoryItem
	result := map[string]any{"country": country}
	client := s.publicPodcasts()
	if channel, ok := params.(*control.ChannelParams); ok {
		items, err = client.LookupArtistShows(ctx, channel.ArtistID, country, limit, nil)
		result["artistId"] = channel.ArtistID
	} else {
		var chart model.PodcastChartResult
		chart, err = client.Charts(ctx, country, category, limit, random, nil)
		items = chart.Items
		result["category"], result["random"] = category, random
	}
	if err != nil {
		return nil, discoveryError(err)
	}
	show, err := s.directoryShowBuilder(country)
	if err != nil {
		return nil, err
	}
	shows := make([]control.DirectoryShow, 0, min(limit, len(items)))
	for _, item := range items[:min(limit, len(items))] {
		shows = append(shows, show(item))
	}
	result["items"] = shows
	return result, nil
}

func (s *Service) discoverFeeds(ctx context.Context, raw string) (any, error) {
	if validDiscoveryURL(raw) == "" {
		return nil, invalid("invalid podcast URL")
	}
	urls, err := s.publicPodcasts().Discover(ctx, raw)
	if err != nil {
		return nil, discoveryError(err)
	}
	type candidate struct {
		FeedURL     string `json:"feedUrl"`
		CandidateID string `json:"candidateId"`
	}
	items := []candidate{}
	// Bound the escaped URL payload as well as the number of live tokens.
	size := 0
	truncated := false
	for _, v := range urls {
		rss := validDiscoveryURL(v)
		if rss == "" || !podcast.PublicCandidate(rss) {
			continue
		}
		encoded, _ := json.Marshal(rss)
		size += len(encoded)
		if len(items) >= 100 || size > control.MaxResponseDataBytes/2 {
			truncated = true
			break
		}
		id := s.discovery.put(discoveryEntry{rss: rss, apple: podcast.CanonicalApplePodcastURL(raw)})
		items = append(items, candidate{rss, id})
	}
	return map[string]any{"items": items, "truncated": truncated}, nil
}
