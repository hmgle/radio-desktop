package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"

	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
)

// PodcastBookmarksChanged invalidates only the affected episode's notes.
type PodcastBookmarksChanged struct {
	EpisodeID string `json:"episodeId"`
}

// PodcastEpisodesMarked carries the exact episode IDs and played flag for an
// explicit mark operation so active playback only reacts to its own episode.
type PodcastEpisodesMarked struct {
	EpisodeIDs []string `json:"episodeIds"`
	Played     bool     `json:"played"`
}

// Events pushed to the frontend for podcast background activity.
var (
	EventPodcastUnsubscribed        = mygo.NewEvent[string]("podcastUnsubscribed")
	EventPodcastShowSettingsChanged = mygo.NewEvent[string]("podcastShowSettingsChanged")
	EventPodcastBookmarksChanged    = mygo.NewEvent[PodcastBookmarksChanged]("podcastBookmarksChanged")
	EventPodcastEpisodesMarked      = mygo.NewEvent[PodcastEpisodesMarked]("podcastEpisodesMarked")
	// EventPodcastChanged signals that feeds, episodes, queue, downloads, or settings changed.
	EventPodcastChanged = mygo.NewEvent[string]("podcastChanged")
	// EventPodcastDownloadProgress streams throttled download byte/state updates.
	EventPodcastDownloadProgress = mygo.NewEvent[podcast.DownloadProgressEvent]("podcastDownloadProgress")
)

// PodcastPlayInfo is returned by PodcastPlayEpisode / PodcastGetPlayInfo / PodcastPlayTransient.
type PodcastPlayInfo struct {
	SessionID          uint64                     `json:"sessionId"`
	Episode            model.PodcastEpisodeDetail `json:"episode"`
	ShowSettings       model.PodcastShowSettings  `json:"showSettings"`
	PlayURL            string                     `json:"playUrl"`
	FallbackURL        string                     `json:"fallbackUrl,omitempty"`
	Offline            bool                       `json:"offline"`
	Ephemeral          bool                       `json:"ephemeral,omitempty"`
	SubscriptionURL    string                     `json:"subscriptionUrl,omitempty"`
	StartMs            int64                      `json:"startMs"`
	PreviousPositionMs *int64                     `json:"previousPositionMs,omitempty"`
	Rate               float64                    `json:"rate"`
	SkipBack           int                        `json:"skipBack"`
	SkipForward        int                        `json:"skipForward"`
}

type podcastBrowseCacheEntry struct {
	at          time.Time
	limit       int  // 0 means full feed
	previewOnly bool // true for lightweight PodcastPreview (skipped descriptions/chapters)
	preview     model.PodcastPreview
	aliases     []string
}

const (
	podcastBrowseCacheTTL = 10 * time.Minute
	podcastBrowseCacheMax = 16
)

func ephemeralEpisodeID(audioURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(audioURL)))
	return "ephemeral:" + hex.EncodeToString(sum[:12])
}

// ConfigurePodcasts initializes the podcast HTTP client and background manager
// without starting its background loops. Call StartPodcasts once host callbacks
// (such as OnPowerStateChange) are wired in WhenReady so binding generation
// never starts downloads and callbacks never race.
func ConfigurePodcasts(s *Service, dataDir string) {
	s.dataDir = dataDir
	speech.CleanupTempChunks(dataDir)
	s.ensureSpeechManager()
	s.ensureSubtitles()
	coord := s.ensureEpisodeCoordinator()
	var transport http.RoundTripper = netproxy.Transport()
	if s.network != nil && s.network.Transport != nil {
		transport = s.network.Transport
	}
	client := podcast.NewClient(transport)
	mgr := podcast.NewManager(podcast.ManagerConfig{
		Store:   s.store,
		Client:  client,
		DataDir: dataDir,
		DownloadDir: func() string {
			return s.GetSettings().PodcastDownloadDir
		},
		MaxStorageBytes: func() int64 {
			return int64(s.GetSettings().PodcastMaxStorageMB) << 20
		},
		RefreshHours: func() int {
			return s.GetSettings().PodcastRefreshHours
		},
		ActiveEpisodeID: func() string {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.currentEpisodeID
		},
		IsSubtitleActive: func(episodeID string) bool {
			return s.isSubtitleActive(episodeID)
		},
		Coordinator: coord,
		OnChanged: func(reason string) {
			if s.ctx.Err() == nil {
				_ = EventPodcastChanged.Broadcast(reason)
			}
		},
		OnProgress: func(ev podcast.DownloadProgressEvent) {
			if s.ctx.Err() == nil {
				_ = EventPodcastDownloadProgress.Broadcast(ev)
			}
		},
		OnActiveDownloadsChanged: func() {
			if s.ctx.Err() == nil {
				s.powerChanged()
			}
		},
	})
	s.podcastClient = client
	s.podcastMgr = mgr
}

// StartPodcasts starts the podcast background download and auto-refresh loops.
// Call after host callbacks are wired inside mygo.App.WhenReady.
func StartPodcasts(s *Service) {
	if s.podcastMgr != nil {
		s.podcastMgr.Start(s.ctx)
	}
}

func (s *Service) ensurePodcastClient() *podcast.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.podcastClient != nil {
		return s.podcastClient
	}
	var transport http.RoundTripper = netproxy.Transport()
	if s.network != nil && s.network.Transport != nil {
		transport = s.network.Transport
	}
	s.podcastClient = podcast.NewClient(transport)
	return s.podcastClient
}

func (s *Service) defaultPodcastCountry() string {
	v := s.GetSettings()
	if v.PodcastCountry != "" {
		return v.PodcastCountry
	}
	lang := v.Language
	// Locale may wait for the platform main loop before desktop startup.
	if (lang == "system" || lang == "") && mygo.App.IsReady() {
		lang = mygo.App.Locale()
	}
	if strings.HasPrefix(strings.ToLower(lang), "zh") {
		return "CN"
	}
	return "US"
}

func (s *Service) podcastDataDir() string {
	if s.dataDir != "" {
		return s.dataDir
	}
	return filepath.Join(os.TempDir(), "radio-desktop-podcasts")
}

func (s *Service) rewriteFeedImage(raw string) string {
	return s.mediaURL(raw)
}

func (s *Service) originalMediaURL(raw string) string {
	if s.network != nil {
		return s.network.OriginalResourceURL(raw)
	}
	return raw
}

func (s *Service) rewriteEpisodeDetail(ep model.PodcastEpisodeDetail) model.PodcastEpisodeDetail {
	ep.FeedImage = s.mediaURL(ep.FeedImage)
	return ep
}

// ---- Discovery & Directory ----

// PodcastCategories returns Apple Podcasts' 19 top-level categories.
func (s *Service) PodcastCategories() []model.PodcastCategory {
	out := make([]model.PodcastCategory, len(podcast.Categories))
	copy(out, podcast.Categories)
	return out
}

// PodcastSearch searches Apple Podcasts for public shows.
func (s *Service) PodcastSearch(ctx context.Context, query, country string, limit int) ([]model.PodcastDirectoryItem, error) {
	if country == "" {
		country = s.defaultPodcastCountry()
	}
	items, err := s.ensurePodcastClient().Search(ctx, query, country, limit, nil)
	if err != nil {
		return nil, err
	}
	subscribed, err := s.store.SubscribedPodcastURLMap()
	if err != nil {
		return nil, err
	}
	podcast.AnnotateDirectoryItems(items, subscribed)
	for i := range items {
		items[i].ArtworkURL = s.mediaURL(items[i].ArtworkURL)
	}
	return items, nil
}

// PodcastSearchGrouped searches Apple Podcasts and groups results into Top
// Results, Shows, Channels, and Episodes.
func (s *Service) PodcastSearchGrouped(ctx context.Context, query, country string, limit int) (model.PodcastSearchResult, error) {
	if country == "" {
		country = s.defaultPodcastCountry()
	}
	res, err := s.ensurePodcastClient().SearchGrouped(ctx, query, country, limit, nil)
	if err != nil {
		return model.PodcastSearchResult{}, err
	}
	subscribed, err := s.store.SubscribedPodcastURLMap()
	if err != nil {
		return model.PodcastSearchResult{}, err
	}
	podcast.AnnotateSearchResult(&res, subscribed)
	for i := range res.Shows {
		res.Shows[i].ArtworkURL = s.mediaURL(res.Shows[i].ArtworkURL)
	}
	for i := range res.Channels {
		s.rewriteDirectoryChannel(&res.Channels[i])
	}
	for i := range res.Episodes {
		res.Episodes[i].ArtworkURL = s.mediaURL(res.Episodes[i].ArtworkURL)
	}
	for i := range res.TopResults {
		if res.TopResults[i].Show != nil {
			res.TopResults[i].Show.ArtworkURL = s.mediaURL(res.TopResults[i].Show.ArtworkURL)
		}
		if res.TopResults[i].Channel != nil {
			s.rewriteDirectoryChannel(res.TopResults[i].Channel)
		}
		if res.TopResults[i].Episode != nil {
			res.TopResults[i].Episode.ArtworkURL = s.mediaURL(res.TopResults[i].Episode.ArtworkURL)
		}
	}
	return res, nil
}

// PodcastChannelShows lists public podcast shows published by an Apple artistId.
func (s *Service) PodcastChannelShows(ctx context.Context, artistID, country string, limit int) ([]model.PodcastDirectoryItem, error) {
	if country == "" {
		country = s.defaultPodcastCountry()
	}
	items, err := s.ensurePodcastClient().LookupArtistShows(ctx, artistID, country, limit, nil)
	if err != nil {
		return nil, err
	}
	subscribed, err := s.store.SubscribedPodcastURLMap()
	if err != nil {
		return nil, err
	}
	podcast.AnnotateDirectoryItems(items, subscribed)
	for i := range items {
		items[i].ArtworkURL = s.mediaURL(items[i].ArtworkURL)
	}
	return items, nil
}

func (s *Service) rewriteDirectoryChannel(ch *model.PodcastDirectoryChannel) {
	ch.ArtworkURL = s.mediaURL(ch.ArtworkURL)
	for i := range ch.Artworks {
		ch.Artworks[i] = s.mediaURL(ch.Artworks[i])
	}
	for i := range ch.Shows {
		ch.Shows[i].ArtworkURL = s.mediaURL(ch.Shows[i].ArtworkURL)
	}
}

// PodcastCharts loads regional Apple Podcasts top charts or random candidates.
func (s *Service) PodcastCharts(ctx context.Context, country, category string, limit int, random bool) (model.PodcastChartResult, error) {
	if country == "" {
		country = s.defaultPodcastCountry()
	}
	res, err := s.ensurePodcastClient().Charts(ctx, country, category, limit, random, nil)
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	subscribed, err := s.store.SubscribedPodcastURLMap()
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	podcast.AnnotateDirectoryItems(res.Items, subscribed)
	for i := range res.Items {
		res.Items[i].ArtworkURL = s.mediaURL(res.Items[i].ArtworkURL)
	}
	return res, nil
}

// PodcastDiscover resolves a webpage, RSS/Atom URL, or Apple Podcasts URL into feed URLs.
func (s *Service) PodcastDiscover(ctx context.Context, rawURL string) ([]string, error) {
	return s.ensurePodcastClient().Discover(ctx, rawURL)
}

// PodcastPreview fetches a podcast feed (resolving Apple URLs or webpages) without subscribing.
func (s *Service) PodcastPreview(ctx context.Context, rawURL string) (model.PodcastPreview, error) {
	rawURL = strings.TrimSpace(rawURL)
	client := s.ensurePodcastClient()
	if podcast.IsApplePodcastURL(rawURL) {
		preview, aliases, err := client.FetchAppleOrRSS(ctx, rawURL, podcast.DefaultPreviewEpisodes, true)
		if err != nil {
			return model.PodcastPreview{}, err
		}
		preview.SubscriptionURL = rawURL
		s.putBrowseCache(rawURL, podcast.DefaultPreviewEpisodes, true, *preview, aliases)
		out := *preview
		out.Feed.Image = s.rewriteFeedImage(out.Feed.Image)
		return out, nil
	}
	preview, _, err := client.FetchPreviewWithDiscovery(ctx, rawURL, podcast.DefaultPreviewEpisodes)
	if err != nil {
		return model.PodcastPreview{}, err
	}
	if preview == nil {
		return model.PodcastPreview{}, podcast.ErrInvalidFeed
	}
	if len(preview.CandidateURLs) == 1 {
		cand := preview.CandidateURLs[0]
		if cand == rawURL {
			return model.PodcastPreview{}, podcast.ErrInvalidFeed
		}
		p2, _, ferr := client.FetchPreview(ctx, cand, podcast.DefaultPreviewEpisodes)
		if ferr != nil {
			return model.PodcastPreview{}, ferr
		}
		if p2 == nil {
			return model.PodcastPreview{}, podcast.ErrInvalidFeed
		}
		p2.SubscriptionURL = cand
		s.putBrowseCache(cand, podcast.DefaultPreviewEpisodes, true, *p2, []string{rawURL, cand})
		out := *p2
		out.Feed.Image = s.rewriteFeedImage(out.Feed.Image)
		return out, nil
	}
	if len(preview.CandidateURLs) > 1 {
		return model.PodcastPreview{
			SubscriptionURL: rawURL,
			CandidateURLs:   preview.CandidateURLs,
		}, nil
	}
	preview.SubscriptionURL = rawURL
	s.putBrowseCache(rawURL, podcast.DefaultPreviewEpisodes, true, *preview, nil)
	out := *preview
	out.Feed.Image = s.rewriteFeedImage(out.Feed.Image)
	return out, nil
}

func (s *Service) decorateBrowsePreview(raw model.PodcastPreview, aliases []string) model.PodcastPreview {
	out := raw
	if len(raw.Episodes) > 0 {
		out.Episodes = append([]model.PodcastEpisode(nil), raw.Episodes...)
	}
	if len(raw.CandidateURLs) > 0 {
		out.CandidateURLs = append([]string(nil), raw.CandidateURLs...)
	}
	if s.store != nil {
		candidates := make([]string, 0, 2+len(aliases))
		candidates = append(candidates, out.SubscriptionURL, out.Feed.URL)
		candidates = append(candidates, aliases...)
		for _, candidate := range candidates {
			if candidate == "" {
				continue
			}
			if existing, ok, err := s.store.PodcastFeedByURL(candidate); err == nil && ok && existing.Subscribed {
				out.Feed.ID = existing.ID
				out.Feed.Subscribed = true
				break
			}
		}
	}
	out.Feed.Image = s.rewriteFeedImage(out.Feed.Image)
	return out
}

func expandPodcastMatchKeys(urls ...string) map[string]struct{} {
	keys := make(map[string]struct{}, len(urls)*2)
	for _, raw := range urls {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		keys[trimmed] = struct{}{}
		if valid, err := podcast.ValidateURL(trimmed, nil); err == nil {
			keys[valid.String()] = struct{}{}
		}
		if idKey := podcast.ApplePodcastIDKey(trimmed); idKey != "" {
			keys[idKey] = struct{}{}
		}
		if canon := podcast.CanonicalApplePodcastURL(trimmed); canon != "" {
			keys[canon] = struct{}{}
		}
	}
	return keys
}

func browseEntryRichness(e podcastBrowseCacheEntry) int {
	if !e.previewOnly {
		if e.limit == 0 || !e.preview.EpisodesTruncated {
			return 3
		}
		return 2
	}
	return 1
}

func browseEntryComplete(e podcastBrowseCacheEntry) bool {
	return !e.previewOnly && (e.limit == 0 || !e.preview.EpisodesTruncated)
}

func (s *Service) getBrowseCache(rawURL string, limit int) (model.PodcastPreview, []string, bool) {
	now := time.Now()
	s.browseCacheMu.Lock()
	defer s.browseCacheMu.Unlock()
	if s.browseCache == nil {
		return model.PodcastPreview{}, nil, false
	}
	entry, ok := s.browseCache[rawURL]
	if !ok || now.Sub(entry.at) >= podcastBrowseCacheTTL {
		if ok {
			delete(s.browseCache, rawURL)
		}
		return model.PodcastPreview{}, nil, false
	}
	if entry.previewOnly {
		return model.PodcastPreview{}, nil, false
	}
	// A full fetch (limit == 0) or a non-truncated fetch satisfies any request;
	// otherwise a cached slice satisfies requests with limit > 0 and limit <= entry.limit.
	if entry.limit == 0 || !entry.preview.EpisodesTruncated || (limit > 0 && entry.limit >= limit) {
		return entry.preview, entry.aliases, true
	}
	return model.PodcastPreview{}, nil, false
}

func (s *Service) findAnyBrowseCache(urls ...string) (podcastBrowseCacheEntry, bool) {
	want := expandPodcastMatchKeys(urls...)
	if len(want) == 0 {
		return podcastBrowseCacheEntry{}, false
	}
	now := time.Now()
	s.browseCacheMu.Lock()
	defer s.browseCacheMu.Unlock()
	if s.browseCache == nil {
		return podcastBrowseCacheEntry{}, false
	}
	var best podcastBrowseCacheEntry
	bestScore := 0
	for key, entry := range s.browseCache {
		if now.Sub(entry.at) >= podcastBrowseCacheTTL {
			delete(s.browseCache, key)
			continue
		}
		entryURLs := make([]string, 0, 3+len(entry.aliases))
		entryURLs = append(entryURLs, key, entry.preview.SubscriptionURL, entry.preview.Feed.URL)
		entryURLs = append(entryURLs, entry.aliases...)
		matched := false
		for ek := range expandPodcastMatchKeys(entryURLs...) {
			if _, ok := want[ek]; ok {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		score := browseEntryRichness(entry)
		if score > bestScore || (score == bestScore && entry.at.After(best.at)) {
			best = entry
			bestScore = score
		}
	}
	if bestScore == 0 {
		return podcastBrowseCacheEntry{}, false
	}
	return best, true
}

func (s *Service) putBrowseCache(rawURL string, limit int, previewOnly bool, preview model.PodcastPreview, aliases []string) {
	if len(preview.CandidateURLs) > 0 {
		return
	}
	now := time.Now()
	s.browseCacheMu.Lock()
	defer s.browseCacheMu.Unlock()
	if s.browseCache == nil {
		s.browseCache = make(map[string]podcastBrowseCacheEntry)
	}
	nextEntry := podcastBrowseCacheEntry{
		at:          now,
		limit:       limit,
		previewOnly: previewOnly,
		preview:     preview,
		aliases:     append([]string(nil), aliases...),
	}
	if existing, ok := s.browseCache[rawURL]; ok && now.Sub(existing.at) < podcastBrowseCacheTTL {
		if browseEntryRichness(existing) > browseEntryRichness(nextEntry) {
			return
		}
	}
	if len(s.browseCache) >= podcastBrowseCacheMax {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range s.browseCache {
			if oldestKey == "" || v.at.Before(oldestAt) {
				oldestKey, oldestAt = k, v.at
			}
		}
		if oldestKey != "" {
			delete(s.browseCache, oldestKey)
		}
	}
	s.browseCache[rawURL] = nextEntry
}

// PodcastBrowseShow fetches a browsable show snapshot (with episode show notes
// and chapters) without subscribing. Pass limit > 0 for fast early-stop browsing
// (default 50 when limit < 0) or limit == 0 to load all episodes. When the direct
// RSS feed is unavailable and an Apple Podcasts URL is provided (either rawURL or
// fallbackURL), falls back to Apple Podcasts' public Lookup API.
func (s *Service) PodcastBrowseShow(ctx context.Context, rawURL, fallbackURL string, limit int) (model.PodcastPreview, error) {
	rawURL = strings.TrimSpace(rawURL)
	fallbackURL = strings.TrimSpace(fallbackURL)
	if limit < 0 {
		limit = podcast.DefaultBrowseEpisodes
	}
	if cached, aliases, ok := s.getBrowseCache(rawURL, limit); ok {
		return s.decorateBrowsePreview(cached, aliases), nil
	}
	client := s.ensurePodcastClient()
	var (
		preview *model.PodcastPreview
		aliases []string
		err     error
	)
	appleURL := ""
	if podcast.IsApplePodcastURL(rawURL) {
		appleURL = rawURL
	} else if podcast.IsApplePodcastURL(fallbackURL) {
		appleURL = fallbackURL
	}
	if podcast.IsApplePodcastURL(rawURL) {
		preview, aliases, err = client.FetchAppleOrRSS(ctx, rawURL, limit, false)
		if err != nil {
			return model.PodcastPreview{}, err
		}
		preview.SubscriptionURL = rawURL
	} else {
		preview, _, err = client.FetchBrowseWithDiscovery(ctx, rawURL, limit)
		if err == nil && preview != nil && len(preview.CandidateURLs) == 1 {
			cand := preview.CandidateURLs[0]
			if cand == rawURL {
				preview, err = nil, podcast.ErrInvalidFeed
			} else {
				var p2 *model.PodcastPreview
				p2, _, err = client.FetchBrowse(ctx, cand, limit)
				if err == nil && p2 != nil {
					p2.SubscriptionURL = cand
					preview = p2
				} else {
					preview = nil
				}
			}
		} else if err == nil && preview != nil && len(preview.CandidateURLs) > 1 {
			return model.PodcastPreview{
				SubscriptionURL: rawURL,
				CandidateURLs:   preview.CandidateURLs,
			}, nil
		} else if err == nil && preview != nil {
			preview.SubscriptionURL = rawURL
		}
		if (err != nil || preview == nil) && appleURL != "" && podcast.ShouldFallbackToApple(ctx, err) {
			if ap, apAliases, aerr := client.FetchAppleShow(ctx, appleURL, limit); aerr == nil && ap != nil {
				ap.SubscriptionURL = appleURL
				preview, aliases, err = ap, append(apAliases, rawURL), nil
			}
		}
		if err != nil {
			return model.PodcastPreview{}, err
		}
		if preview == nil {
			return model.PodcastPreview{}, podcast.ErrInvalidFeed
		}
		if appleURL != "" {
			aliases = append(aliases, appleURL)
			if canon := podcast.CanonicalApplePodcastURL(appleURL); canon != "" {
				aliases = append(aliases, canon)
			}
		}
	}
	s.putBrowseCache(rawURL, limit, false, *preview, aliases)
	return s.decorateBrowsePreview(*preview, aliases), nil
}

func collectSubscribeAliases(rawURL, fallbackURL string, extra ...string) []string {
	seen := make(map[string]struct{}, 4+len(extra))
	var out []string
	add := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" {
			return
		}
		if valid, err := podcast.ValidateURL(u, nil); err == nil {
			s := valid.String()
			if _, dup := seen[s]; !dup {
				seen[s] = struct{}{}
				out = append(out, s)
			}
			if canon := podcast.CanonicalApplePodcastURL(s); canon != "" {
				if _, dup := seen[canon]; !dup {
					seen[canon] = struct{}{}
					out = append(out, canon)
				}
			}
		}
	}
	add(rawURL)
	add(fallbackURL)
	for _, e := range extra {
		add(e)
	}
	return out
}

// PodcastSubscribe fetches and subscribes to a podcast feed URL (or Apple URL).
func (s *Service) PodcastSubscribe(ctx context.Context, rawURL string) (model.PodcastFeed, error) {
	return s.PodcastSubscribeWithFallback(ctx, rawURL, "")
}

// PodcastSubscribeWithFallback fetches and subscribes to rawURL, persisting
// fallbackURL (and its canonical Apple Podcasts URL when applicable) as aliases
// even when direct RSS succeeds without making extra network requests. If direct
// RSS fails and fallbackURL is an Apple Podcasts URL, falls back to Apple Lookup.
// When an unexpired complete full-detail browse cache entry already exists for
// rawURL/fallbackURL, it is reused without an extra network round trip.
func (s *Service) PodcastSubscribeWithFallback(ctx context.Context, rawURL, fallbackURL string) (model.PodcastFeed, error) {
	rawURL = strings.TrimSpace(rawURL)
	fallbackURL = strings.TrimSpace(fallbackURL)
	aliases := collectSubscribeAliases("", fallbackURL)

	// Reuse a complete, non-truncated browse snapshot if already cached.
	if cached, ok := s.findAnyBrowseCache(rawURL, fallbackURL); ok && browseEntryComplete(cached) {
		allAliases := collectSubscribeAliases(rawURL, fallbackURL, cached.aliases...)
		feed, err := s.store.SubscribePodcastWithAliases(cached.preview, rawURL, allAliases...)
		if err != nil {
			return model.PodcastFeed{}, err
		}
		feed.Image = s.rewriteFeedImage(feed.Image)
		_ = EventPodcastChanged.Broadcast("feeds")
		return feed, nil
	}

	client := s.ensurePodcastClient()
	var (
		preview *model.PodcastPreview
		err     error
	)
	if podcast.IsApplePodcastURL(rawURL) {
		var apAliases []string
		preview, apAliases, err = client.FetchAppleOrRSS(ctx, rawURL, 0, false)
		if err != nil {
			return model.PodcastFeed{}, err
		}
		aliases = append(aliases, apAliases...)
	} else {
		preview, _, err = client.FetchWithDiscovery(ctx, rawURL)
		if err == nil && preview != nil && len(preview.CandidateURLs) > 0 {
			if len(preview.CandidateURLs) != 1 || preview.CandidateURLs[0] == rawURL {
				preview, err = nil, podcast.ErrInvalidFeed
			} else {
				var p2 *model.PodcastPreview
				p2, _, err = client.Fetch(ctx, preview.CandidateURLs[0], nil)
				if err == nil {
					preview = p2
				} else {
					preview = nil
				}
			}
		}
		if (err != nil || preview == nil) && podcast.IsApplePodcastURL(fallbackURL) && podcast.ShouldFallbackToApple(ctx, err) {
			if ap, apAliases, aerr := client.FetchAppleShow(ctx, fallbackURL, 0); aerr == nil && ap != nil {
				preview, err = ap, nil
				aliases = append(aliases, apAliases...)
				aliases = append(aliases, rawURL)
			}
		}
		if err != nil {
			return model.PodcastFeed{}, err
		}
	}
	if preview == nil {
		return model.PodcastFeed{}, podcast.ErrInvalidFeed
	}
	feed, err := s.store.SubscribePodcastWithAliases(*preview, rawURL, aliases...)
	if err != nil {
		return model.PodcastFeed{}, err
	}
	feed.Image = s.rewriteFeedImage(feed.Image)
	_ = EventPodcastChanged.Broadcast("feeds")
	return feed, nil
}

// PodcastSubscribeWithSeed subscribes locally without blocking on a full RSS
// network fetch whenever sufficient data is already available (from browse or
// preview cache, a previously unsubscribed local record, or directory card
// metadata) and immediately queues an asynchronous background sync to backfill
// the full episode list. Bare URLs without cache/seed fall back to a normal
// network subscribe.
func (s *Service) PodcastSubscribeWithSeed(ctx context.Context, seed model.PodcastSubscribeSeed) (model.PodcastFeed, error) {
	rawURL := strings.TrimSpace(seed.URL)
	fallbackURL := strings.TrimSpace(seed.FallbackURL)
	validPrimary, err := podcast.ValidateURL(rawURL, nil)
	if err != nil {
		return model.PodcastFeed{}, err
	}
	primaryStr := validPrimary.String()
	cached, hit := s.findAnyBrowseCache(primaryStr, fallbackURL)
	extra := append([]string{cached.preview.Feed.URL, cached.preview.SubscriptionURL}, cached.aliases...)
	aliases := collectSubscribeAliases(primaryStr, fallbackURL, extra...)

	// A lightweight preview can omit notes, chapters and transcripts. Keep
	// existing episodes intact until a full refresh can replace their data.
	if !hit || !browseEntryComplete(cached) {
		for _, candidate := range aliases {
			existing, found, err := s.store.PodcastFeedByURL(candidate)
			if err != nil {
				return model.PodcastFeed{}, err
			}
			if !found {
				continue
			}
			feed, err := s.store.ResubscribePodcast(existing.ID, aliases...)
			if err != nil {
				return model.PodcastFeed{}, err
			}
			return s.finishPodcastSubscription(feed), nil
		}
	}

	if hit {
		preview := cached.preview
		preview.Feed.InitialSyncPending = !browseEntryComplete(cached)
		feed, err := s.store.SubscribePodcastWithAliases(preview, primaryStr, aliases...)
		if err != nil {
			return model.PodcastFeed{}, err
		}
		return s.finishPodcastSubscription(feed), nil
	}

	// Optimistically persist from already-known directory/preview metadata
	// and fetch the full episode catalog asynchronously in the background.
	title := strings.TrimSpace(seed.Title)
	if title != "" {
		feedURL := primaryStr
		if podcast.IsApplePodcastURL(feedURL) {
			if canon := podcast.CanonicalApplePodcastURL(feedURL); canon != "" {
				feedURL = canon
			}
		}
		img := strings.TrimSpace(s.originalMediaURL(strings.TrimSpace(seed.Image)))
		if validImg, ierr := podcast.ValidateURL(img, nil); ierr == nil {
			img = validImg.String()
		} else {
			img = ""
		}
		web := strings.TrimSpace(seed.Website)
		if validWeb, werr := podcast.ValidateURL(web, nil); werr == nil {
			web = validWeb.String()
		} else {
			web = ""
		}
		preview := model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL:                feedURL,
				Title:              title,
				Author:             strings.TrimSpace(seed.Author),
				Description:        strings.TrimSpace(seed.Description),
				Image:              img,
				Website:            web,
				InitialSyncPending: true,
			},
			SubscriptionURL: primaryStr,
		}
		feed, err := s.store.SubscribePodcastWithAliases(preview, primaryStr, aliases...)
		if err != nil {
			return model.PodcastFeed{}, err
		}
		return s.finishPodcastSubscription(feed), nil
	}

	// Bare URL without cached preview, existing record, or seed metadata.
	return s.PodcastSubscribeWithFallback(ctx, primaryStr, fallbackURL)
}

func (s *Service) finishPodcastSubscription(feed model.PodcastFeed) model.PodcastFeed {
	if feed.InitialSyncPending && s.podcastMgr != nil {
		s.podcastMgr.EnqueueRefresh(feed)
	}
	feed.Image = s.rewriteFeedImage(feed.Image)
	_ = EventPodcastChanged.Broadcast("feeds")
	return feed
}

// PodcastUnsubscribe unsubscribes a show while keeping local listening data and downloads.
func (s *Service) PodcastUnsubscribe(feedID string) error {
	if err := s.store.UnsubscribePodcast(feedID); err != nil {
		return err
	}
	_ = EventPodcastUnsubscribed.Broadcast(feedID)
	_ = EventPodcastChanged.Broadcast("feeds")
	return nil
}

// PodcastListFeeds returns all subscribed feeds matching optional title/author filter.
func (s *Service) PodcastListFeeds(ctx context.Context, query string) ([]model.PodcastFeed, error) {
	feeds, err := s.store.ListPodcastFeeds(ctx, query)
	if err != nil {
		return nil, err
	}
	for i := range feeds {
		feeds[i].Image = s.rewriteFeedImage(feeds[i].Image)
	}
	return feeds, nil
}

// PodcastRefresh refreshes one feed (when feedID != "") or all subscribed feeds.
func (s *Service) PodcastRefresh(ctx context.Context, feedID string) ([]model.PodcastRefreshResult, error) {
	if s.podcastMgr == nil {
		return nil, errors.New("podcast manager not configured")
	}
	return s.podcastMgr.RefreshFeeds(ctx, feedID)
}

// ---- Episodes & Library ----

// PodcastLibrary queries podcast episodes across views (all, inbox, continue, history, saved).
func (s *Service) PodcastLibrary(ctx context.Context, q model.PodcastLibraryQuery) (model.PodcastEpisodePage, error) {
	page, err := s.store.QueryPodcastLibrary(ctx, q)
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	for i := range page.Items {
		page.Items[i] = s.rewriteEpisodeDetail(page.Items[i])
	}
	return page, nil
}

// PodcastGetEpisode returns one enriched episode.
func (s *Service) PodcastGetEpisode(episodeID string) (model.PodcastEpisodeDetail, error) {
	ep, err := s.store.GetPodcastEpisode(episodeID)
	if err != nil {
		return model.PodcastEpisodeDetail{}, err
	}
	return s.rewriteEpisodeDetail(ep), nil
}

// PodcastSaveEpisode toggles Saved / Listen Later state for an episode.
func (s *Service) PodcastSaveEpisode(episodeID string, saved bool) error {
	if err := s.store.SavePodcastEpisode(episodeID, saved); err != nil {
		return err
	}
	_ = EventPodcastChanged.Broadcast("episodes")
	s.mu.Lock()
	active := s.currentEpisodeID != "" && s.currentEpisodeID == episodeID
	s.mu.Unlock()
	if active {
		s.uiChanged()
	}
	return nil
}

// PodcastDismissInbox removes an episode from the Inbox without changing progress.
func (s *Service) PodcastDismissInbox(episodeID string) error {
	if err := s.store.DismissPodcastInbox(episodeID); err != nil {
		return err
	}
	_ = EventPodcastChanged.Broadcast("episodes")
	return nil
}

// PodcastMarkEpisodes marks one or more episodes played or unplayed.
func (s *Service) PodcastMarkEpisodes(episodeIDs []string, played bool) (int, error) {
	n, err := s.store.MarkPodcastEpisodesBatch(episodeIDs, played)
	if err != nil {
		return 0, err
	}
	if n > 0 {
		_ = EventPodcastEpisodesMarked.Broadcast(PodcastEpisodesMarked{EpisodeIDs: append([]string(nil), episodeIDs...), Played: played})
		_ = EventPodcastChanged.Broadcast("episodes")
		if s.podcastMgr != nil {
			s.podcastMgr.Wake()
		}
	}
	return n, nil
}

// ---- Playback, Progress & Per-Show Settings ----

func clampStartMs(ms int64, durationMs int64) int64 {
	if ms < 0 {
		return 0
	}
	if durationMs > 0 && ms >= durationMs {
		if durationMs > 1000 {
			return durationMs - 1000
		}
		return 0
	}
	return ms
}

func playbackDefaults(ep model.PodcastEpisodeDetail, showSettings model.PodcastShowSettings, global Settings, fromStart bool, overrideStartMs *int64) (float64, int64, *int64) {
	rate := global.PodcastSpeed
	if showSettings.Speed > 0 {
		rate = showSettings.Speed
	}
	if !model.ValidPodcastSpeed(rate) {
		rate = 1.0
	}
	var startMs int64
	var prevPos *int64
	if overrideStartMs != nil {
		startMs = clampStartMs(*overrideStartMs, ep.EffectiveDurationMs())
		if ep.PositionMs > 0 && ep.PositionMs != startMs {
			p := ep.PositionMs
			prevPos = &p
		}
	} else if fromStart {
		startMs = 0
	} else if ep.Completed {
		startMs = int64(showSettings.SkipIntro) * 1000
	} else if ep.PositionMs > 0 {
		startMs = ep.PositionMs
	} else if showSettings.SkipIntro > 0 {
		startMs = int64(showSettings.SkipIntro) * 1000
	}

	return rate, startMs, prevPos
}

func (s *Service) buildPodcastPlayInfo(episodeID string, fromStart bool, overrideStartMs *int64) (PodcastPlayInfo, string, error) {
	ep, err := s.store.GetPodcastEpisode(episodeID)
	if err != nil {
		return PodcastPlayInfo{}, "", err
	}
	showSettings, err := s.store.PodcastShowSettings(ep.FeedID)
	if err != nil {
		return PodcastPlayInfo{}, "", err
	}
	global := s.GetSettings()
	rate, startMs, prevPos := playbackDefaults(ep, showSettings, global, fromStart, overrideStartMs)
	skipBack := showSettings.SkipBack
	if skipBack <= 0 {
		skipBack = 15
	}
	skipForward := showSettings.SkipForward
	if skipForward <= 0 {
		skipForward = 15
	}

	// Prefer verified local offline audio via loopback Range server when available.
	remoteURL := ep.URL
	if s.network != nil {
		remoteURL = s.network.MediaURL(ep.URL)
	}
	playURL := remoteURL
	fallbackURL := ""
	offline := false

	if dl, found, derr := s.store.GetPodcastDownload(ep.ID); derr == nil && found {
		if localPath := dl.OfflinePath(ep.PodcastEpisode); localPath != "" && s.network != nil && s.podcastMgr != nil {
			if localURL, lerr := s.network.LocalFileURL(s.podcastMgr.DownloadDir(), localPath, ep.Mime); lerr == nil {
				playURL = localURL
				fallbackURL = remoteURL
				offline = true
			}
		}
	}

	rawFeedImage := strings.TrimSpace(s.originalMediaURL(strings.TrimSpace(ep.FeedImage)))
	ep.FeedImage = rawFeedImage
	info := PodcastPlayInfo{
		Episode:            s.rewriteEpisodeDetail(ep),
		ShowSettings:       showSettings,
		PlayURL:            playURL,
		FallbackURL:        fallbackURL,
		Offline:            offline,
		StartMs:            startMs,
		PreviousPositionMs: prevPos,
		Rate:               rate,
		SkipBack:           skipBack,
		SkipForward:        skipForward,
	}
	return info, rawFeedImage, nil
}

// PodcastGetPlayInfo returns episode playback info without starting playback
// (used to arm the last session's episode or local audio item on startup).
func (s *Service) PodcastGetPlayInfo(episodeID string) (PodcastPlayInfo, error) {
	if model.IsLocalAudioID(episodeID) {
		return s.LocalAudioGetPlayInfo(episodeID)
	}
	info, _, err := s.buildPodcastPlayInfo(episodeID, false, nil)
	return info, err
}

// Return the notification work so callers can finish persisting progress
// and release podcastProgressMu before invoking host callbacks.
func (s *Service) activatePodcastSession(info *PodcastPlayInfo, rawFeedImage string, transient *model.PodcastEpisodeDetail) (func(), error) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return nil, context.Canceled
	}
	sc := s.detachSidecarLocked()
	s.sessionID++
	info.SessionID = s.sessionID
	s.episodeRemoteIndex = 0
	if info.Offline {
		s.episodeRemoteIndex = 1
	}
	s.selected = PlayInfo{}
	s.sourceID, s.candidate = 0, -1
	s.currentUUID = ""
	if transient != nil {
		epCopy := *transient
		s.currentEpisodeID = ""
		s.currentEpisodeMedia = model.PodcastEpisodeMedia{}
		s.transientEpisode = &epCopy
	} else {
		s.currentEpisodeID = info.Episode.ID
		s.currentEpisodeMedia = info.Episode.Media()
		s.transientEpisode = nil
	}
	s.stoppedPodcast = podcastSessionSnapshot{}
	s.playbackState = "connecting"
	// Pass canonical upstream artwork URL (not loopback relay URL) to Now Playing
	// because np.httpClient already uses the configured proxy Transport.
	s.np.setEpisode(
		info.Episode.Title,
		info.Episode.FeedTitle,
		info.Episode.FeedAuthor,
		rawFeedImage,
		info.Episode.EffectiveDurationMs(),
		info.StartMs,
		info.Rate,
		mygo.PlaybackPlaying,
	)
	s.mu.Unlock()

	return func() {
		s.stopLiveSubtitleBeforeSession(info.SessionID)
		s.cancelOtherTranslations(info.SessionID)
		s.clearSleepEndForSession(info.SessionID)
		stopSidecar(sc)
		s.np.announce()
		s.powerChanged()
		s.uiChanged()
	}, nil
}

// PodcastPlayEpisode selects an episode session, updates OS Now Playing, records
// history & last-played episode, and returns playback URLs and preferences.
func (s *Service) PodcastPlayEpisode(episodeID string, fromStart bool) (PodcastPlayInfo, error) {
	if model.IsLocalAudioID(episodeID) {
		return s.localAudioPlayInternal(episodeID, fromStart, nil)
	}
	return s.podcastPlayEpisodeInternal(episodeID, fromStart, nil)
}

// PodcastPlayEpisodeAt starts a subscribed episode or local audio item at an
// explicit timestamp (clamped to [0, duration)), clearing completed and
// recording any overridden saved position in PreviousPositionMs.
func (s *Service) PodcastPlayEpisodeAt(episodeID string, startAtMs int64) (PodcastPlayInfo, error) {
	if model.IsLocalAudioID(episodeID) {
		return s.localAudioPlayInternal(episodeID, false, &startAtMs)
	}
	return s.podcastPlayEpisodeInternal(episodeID, false, &startAtMs)
}

func (s *Service) podcastPlayEpisodeInternal(episodeID string, fromStart bool, overrideStartMs *int64) (PodcastPlayInfo, error) {
	if s.podcastMgr != nil {
		release := s.podcastMgr.ReservePlayback(episodeID)
		defer release()
	}
	// A second play of this episode must read the result of the first
	// reset, and a report for the old session must finish before that reset.
	s.podcastProgressMu.Lock()
	info, rawFeedImage, err := s.buildPodcastPlayInfo(episodeID, fromStart, overrideStartMs)
	if err != nil {
		s.podcastProgressMu.Unlock()
		return PodcastPlayInfo{}, err
	}
	announce, err := s.activatePodcastSession(&info, rawFeedImage, nil)
	if err != nil {
		s.podcastProgressMu.Unlock()
		return PodcastPlayInfo{}, err
	}
	wasCompleted := info.Episode.Completed
	if fromStart || overrideStartMs != nil || wasCompleted {
		if err := s.store.ResetPodcastProgress(info.Episode.ID, info.Episode.Media(), info.StartMs); err != nil {
			log.Printf("podcast reset progress: %v", err)
		} else {
			info.Episode.PositionMs = info.StartMs
			info.Episode.Completed = false
		}
	}
	if err := s.store.AddPodcastPlay(info.Episode.ID); err != nil {
		log.Printf("podcast history: %v", err)
	}
	s.podcastProgressMu.Unlock()

	announce()
	if wasCompleted && !info.Episode.Completed {
		_ = EventPodcastChanged.Broadcast("episodes")
	}
	s.saveLastEpisode(info.SessionID, info.Episode.ID)
	return info, nil
}

// PodcastPlayTransient plays an unsubscribed or directory-discovered episode
// without persisting it to the local library, history, or progress store.
// When the episode belongs to an already-subscribed local show and a matching
// local episode exists, it automatically plays the local episode instead.
func (s *Service) PodcastPlayTransient(req model.PodcastTransientEpisode) (PodcastPlayInfo, error) {
	parsedAudio, err := podcast.ValidateURL(req.URL, nil)
	if err != nil {
		return PodcastPlayInfo{}, err
	}
	audioURL := parsedAudio.String()

	// Prefer the persisted local episode only when the show is currently subscribed.
	if s.store != nil {
		var feedID string
		if candidateID := strings.TrimSpace(req.LocalFeedID); candidateID != "" {
			if existing, ferr := s.store.GetPodcastFeed(candidateID); ferr == nil && existing.Subscribed {
				feedID = existing.ID
			}
		}
		if feedID == "" {
			for _, candidate := range []string{strings.TrimSpace(req.FeedURL), strings.TrimSpace(req.SubscriptionURL)} {
				if candidate == "" {
					continue
				}
				if existing, ok, ferr := s.store.PodcastFeedByURL(candidate); ferr == nil && ok && existing.Subscribed {
					feedID = existing.ID
					break
				}
			}
		}
		if feedID != "" {
			if localID, ok, ferr := s.store.FindPodcastEpisodeID(feedID, req.GUID, audioURL); ferr == nil && ok {
				if req.StartAtMs != nil {
					return s.PodcastPlayEpisodeAt(localID, *req.StartAtMs)
				}
				return s.PodcastPlayEpisode(localID, false)
			}
		}
	}

	global := s.GetSettings()
	rate := global.PodcastSpeed
	if !model.ValidPodcastSpeed(rate) {
		rate = 1.0
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = audioURL
	}
	subURL := strings.TrimSpace(req.SubscriptionURL)
	if subURL == "" {
		subURL = strings.TrimSpace(req.FeedURL)
	}
	var chapters []model.PodcastChapter
	if len(req.Chapters) > 0 {
		chapters = append([]model.PodcastChapter(nil), req.Chapters...)
	}
	rawFeedImage := strings.TrimSpace(s.originalMediaURL(strings.TrimSpace(req.FeedImage)))
	ep := model.PodcastEpisodeDetail{
		PodcastEpisode: model.PodcastEpisode{
			ID:          ephemeralEpisodeID(audioURL),
			GUID:        strings.TrimSpace(req.GUID),
			Title:       title,
			Published:   strings.TrimSpace(req.Published),
			Description: strings.TrimSpace(req.Description),
			Website:     strings.TrimSpace(req.Website),
			URL:         audioURL,
			Mime:        strings.TrimSpace(req.Mime),
			Bytes:       req.Bytes,
			DurationMs:  req.DurationMs,
			Chapters:    chapters,
			ChaptersURL: strings.TrimSpace(req.ChaptersURL),
		},
		FeedTitle:  strings.TrimSpace(req.FeedTitle),
		FeedAuthor: strings.TrimSpace(req.FeedAuthor),
		FeedImage:  s.rewriteFeedImage(rawFeedImage),
	}
	playURL := audioURL
	if s.network != nil {
		playURL = s.network.MediaURL(audioURL)
	}
	var transientStartMs int64
	if req.StartAtMs != nil {
		transientStartMs = clampStartMs(*req.StartAtMs, ep.EffectiveDurationMs())
	}
	info := PodcastPlayInfo{
		Episode:         ep,
		ShowSettings:    model.PodcastShowSettings{},
		PlayURL:         playURL,
		Offline:         false,
		Ephemeral:       true,
		SubscriptionURL: subURL,
		StartMs:         transientStartMs,
		Rate:            rate,
		SkipBack:        15,
		SkipForward:     15,
	}

	announce, err := s.activatePodcastSession(&info, rawFeedImage, &ep)
	if err != nil {
		return PodcastPlayInfo{}, err
	}
	announce()
	return info, nil
}

func (s *Service) saveLastEpisode(sessionID uint64, episodeID string) {
	s.lastStationMu.Lock()
	defer s.lastStationMu.Unlock()
	if model.IsLocalAudioID(episodeID) {
		if _, busy := s.isLocalAudioBusy(episodeID); busy {
			return
		}
	}
	s.mu.Lock()
	stale := s.sessionID != sessionID
	s.mu.Unlock()
	if stale {
		return
	}
	if err := s.store.SetMeta("pref_last_episode", episodeID); err != nil {
		log.Printf("save last episode: %v", err)
	}
	_ = s.store.SetMeta("pref_last_media_kind", "podcast")
}

// PodcastReportProgress persists playback position/completion guarded by the
// session's media snapshot and updates OS Now Playing timeline.
// Reports from superseded or zero sessions are dropped rather than bypassing
// the media snapshot guard. Final reports for the immediately stopped session
// are accepted using its captured media until another session starts.
func (s *Service) PodcastReportProgress(sessionID uint64, episodeID string, positionMs, durationMs int64, completed bool, rate float64) error {
	if sessionID == 0 || episodeID == "" {
		return nil
	}
	s.podcastProgressMu.Lock()
	s.mu.Lock()
	transient := sessionID == s.sessionID && s.transientEpisode != nil && s.transientEpisode.ID == episodeID
	active := sessionID == s.sessionID && s.currentEpisodeID == episodeID
	stopped := sessionID == s.stoppedPodcast.sessionID && s.stoppedPodcast.episodeID == episodeID
	expectedMedia := s.currentEpisodeMedia
	if stopped {
		expectedMedia = s.stoppedPodcast.media
	}
	s.mu.Unlock()

	if !transient {
		if !active && !stopped {
			s.podcastProgressMu.Unlock()
			return nil
		}
		if err := s.store.SavePodcastProgress(episodeID, expectedMedia, positionMs, durationMs, completed); err != nil {
			s.podcastProgressMu.Unlock()
			return err
		}
	}
	// A stop or switch to radio can still supersede us during SQLite I/O.
	s.mu.Lock()
	stillActive := (active || transient) && s.sessionID == sessionID
	if stillActive {
		s.np.mu.Lock()
		state := s.np.state
		s.np.mu.Unlock()
		s.np.updateTimeline(state, positionMs, durationMs, rate)
	}
	s.mu.Unlock()
	s.podcastProgressMu.Unlock()

	if stillActive {
		if !transient {
			s.ensureSubtitles().follow(episodeID, expectedMedia, positionMs)
			s.ensureTranslation().follow(episodeID, positionMs)
		}
		s.np.announce()
	}
	if transient {
		return nil
	}
	if completed {
		if model.IsLocalAudioID(episodeID) {
			_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: "progress", ItemID: episodeID})
		} else {
			_ = EventPodcastChanged.Broadcast("episodes")
			if s.podcastMgr != nil {
				s.podcastMgr.Wake()
			}
		}
	}
	return nil
}

// PodcastGetShowSettings returns per-show settings for feedID.
func (s *Service) PodcastGetShowSettings(feedID string) (model.PodcastShowSettings, error) {
	return s.store.PodcastShowSettings(feedID)
}

// PodcastUpdateShowSettings validates and saves per-show settings for feedID.
func (s *Service) PodcastUpdateShowSettings(feedID string, cfg model.PodcastShowSettings) (model.PodcastShowSettings, error) {
	saved, err := s.store.SavePodcastShowSettings(feedID, cfg)
	if err != nil {
		return model.PodcastShowSettings{}, err
	}
	s.notifyShowSettings(feedID)
	return saved, nil
}

// PodcastPatchShowSettings merges edits from the desktop and local clients.
func (s *Service) PodcastPatchShowSettings(ctx context.Context, feedID string, patch model.PodcastShowSettingsPatch) (model.PodcastShowSettings, error) {
	saved, err := s.store.PatchPodcastShowSettings(ctx, feedID, patch)
	if err == nil {
		s.notifyShowSettings(feedID)
	}
	return saved, err
}

func (s *Service) notifyShowSettings(feedID string) {
	_ = EventPodcastShowSettingsChanged.Broadcast(feedID)
	_ = EventPodcastChanged.Broadcast("settings")
	if s.podcastMgr != nil {
		s.podcastMgr.Wake()
	}
}

// ---- Queue ----

// PodcastListQueue returns queued episodes in playback order.
func (s *Service) PodcastListQueue() ([]model.PodcastEpisodeDetail, error) {
	items, err := s.store.ListPodcastQueue()
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i] = s.rewriteEpisodeDetail(items[i])
	}
	return items, nil
}

// PodcastQueueAdd appends an episode to the queue.
func (s *Service) PodcastQueueAdd(episodeID string) error {
	if err := s.store.PodcastQueueAdd(episodeID); err != nil {
		return err
	}
	_ = EventPodcastChanged.Broadcast("queue")
	return nil
}

// PodcastQueueNext places an episode right after afterEpisodeID (or at the front).
func (s *Service) PodcastQueueNext(episodeID, afterEpisodeID string) error {
	if err := s.store.PodcastQueueNext(episodeID, afterEpisodeID); err != nil {
		return err
	}
	_ = EventPodcastChanged.Broadcast("queue")
	return nil
}

// PodcastQueueRemove removes an episode from the queue.
func (s *Service) PodcastQueueRemove(episodeID string) error {
	if err := s.store.PodcastQueueRemove(episodeID); err != nil {
		return err
	}
	_ = EventPodcastChanged.Broadcast("queue")
	return nil
}

// PodcastQueueMove reorders an episode to 0-based index toIndex.
func (s *Service) PodcastQueueMove(episodeID string, toIndex int) error {
	if err := s.store.PodcastQueueMove(episodeID, toIndex); err != nil {
		return err
	}
	_ = EventPodcastChanged.Broadcast("queue")
	return nil
}

// PodcastQueueClear clears all items from the podcast queue.
func (s *Service) PodcastQueueClear() error {
	if err := s.store.PodcastQueueClear(); err != nil {
		return err
	}
	_ = EventPodcastChanged.Broadcast("queue_cleared")
	if s.podcastMgr != nil {
		s.podcastMgr.Wake()
	}
	return nil
}

// PodcastQueueConsume removes episodeID from the queue and returns the next
// episode ID following it (or "" if none).
func (s *Service) PodcastQueueConsume(episodeID string) (string, error) {
	nextID, err := s.store.PodcastQueueConsume(episodeID)
	if err != nil {
		return "", err
	}
	_ = EventPodcastChanged.Broadcast("queue")
	return nextID, nil
}

// ---- Downloads ----

// PodcastListDownloads returns all non-removed downloads with episode details.
func (s *Service) PodcastListDownloads() ([]model.PodcastEpisodeDetail, error) {
	items, err := s.store.ListPodcastDownloads()
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i] = s.rewriteEpisodeDetail(items[i])
	}
	return items, nil
}

// PodcastDownloadStats returns offline download counts and disk space metrics.
func (s *Service) PodcastDownloadStats() (model.PodcastDownloadStats, error) {
	if s.podcastMgr == nil {
		return model.PodcastDownloadStats{}, errors.New("podcast manager not configured")
	}
	return s.podcastMgr.DownloadStats()
}

// PodcastDownloadEnqueue enqueues an episode for offline download.
func (s *Service) PodcastDownloadEnqueue(episodeID string) (model.PodcastDownload, error) {
	if s.podcastMgr == nil {
		return model.PodcastDownload{}, errors.New("podcast manager not configured")
	}
	return s.podcastMgr.EnqueueDownload(episodeID)
}

// PodcastDownloadPause pauses an active or queued download.
func (s *Service) PodcastDownloadPause(episodeID string) (model.PodcastDownload, error) {
	if s.podcastMgr == nil {
		return model.PodcastDownload{}, errors.New("podcast manager not configured")
	}
	return s.podcastMgr.PauseDownload(episodeID)
}

// PodcastDownloadResume resumes a paused, cancelled, or failed download.
func (s *Service) PodcastDownloadResume(episodeID string) (model.PodcastDownload, error) {
	if s.podcastMgr == nil {
		return model.PodcastDownload{}, errors.New("podcast manager not configured")
	}
	return s.podcastMgr.EnqueueDownload(episodeID)
}

// PodcastDownloadCancel cancels a download and removes its partial staging file.
func (s *Service) PodcastDownloadCancel(episodeID string) (model.PodcastDownload, error) {
	if s.podcastMgr == nil {
		return model.PodcastDownload{}, errors.New("podcast manager not configured")
	}
	return s.podcastMgr.CancelDownload(episodeID)
}

// PodcastDownloadRemove deletes a downloaded audio file and clears its download record.
func (s *Service) PodcastDownloadRemove(episodeID string) error {
	if s.podcastMgr == nil {
		return errors.New("podcast manager not configured")
	}
	return s.podcastMgr.RemoveDownload(episodeID)
}

// ---- Chapters, Bookmarks & Transcripts ----

// PodcastChapters returns chapters (Podcasting 2.0 JSON or embedded Podlove) for an episode.
func (s *Service) PodcastChapters(ctx context.Context, episodeID string) ([]model.PodcastChapter, error) {
	s.mu.Lock()
	var transient *model.PodcastEpisode
	if s.transientEpisode != nil && s.transientEpisode.ID == episodeID {
		epCopy := s.transientEpisode.PodcastEpisode
		transient = &epCopy
	}
	s.mu.Unlock()
	if transient != nil {
		return s.ensurePodcastClient().LoadChapters(ctx, *transient)
	}
	ep, err := s.store.GetPodcastEpisode(episodeID)
	if err != nil {
		return nil, err
	}
	return s.ensurePodcastClient().LoadChapters(ctx, ep.PodcastEpisode)
}

// Both desktop and control writes publish after commit. Do not broadcast
// note text, failed writes, or idempotent retries.
func (s *Service) notifyBookmarkChange(result store.BookmarkChange) {
	if !result.Changed || s.ctx.Err() != nil {
		return
	}
	ev := PodcastBookmarksChanged{EpisodeID: result.Bookmark.EpisodeID}
	if s.bookmarkChangeHook != nil {
		s.bookmarkChangeHook(ev)
	}
	_ = EventPodcastBookmarksChanged.Broadcast(ev)
}

// PodcastListBookmarks returns timestamped bookmarks for an episode.
func (s *Service) PodcastListBookmarks(episodeID string) ([]model.PodcastBookmark, error) {
	return s.store.ListPodcastBookmarks(episodeID)
}

// PodcastAddBookmark creates a timestamped bookmark on an episode.
func (s *Service) PodcastAddBookmark(episodeID string, positionMs int64, note string) (model.PodcastBookmark, error) {
	result, err := s.store.CreateBookmark(s.ctx, episodeID, positionMs, note, store.BookmarkOptions{AllowDuplicate: true})
	s.notifyBookmarkChange(result)
	return result.Bookmark, err
}

// PodcastEditBookmark updates a bookmark's note.
func (s *Service) PodcastEditBookmark(bookmarkID, note string) error {
	result, err := s.store.EditBookmark(s.ctx, bookmarkID, note)
	s.notifyBookmarkChange(result)
	return err
}

// PodcastDeleteBookmark removes a bookmark.
func (s *Service) PodcastDeleteBookmark(bookmarkID string) error {
	result, err := s.store.DeleteBookmark(s.ctx, bookmarkID)
	s.notifyBookmarkChange(result)
	return err
}

// PodcastLoadTranscript returns cached or RSS-linked timed WebVTT/SRT captions.
func (s *Service) PodcastLoadTranscript(ctx context.Context, episodeID string) ([]model.PodcastTranscriptCue, error) {
	snap, err := s.PodcastLoadTranscriptDetailed(ctx, episodeID)
	return snap.Cues, err
}

// PodcastImportTranscriptDialog opens a native file picker for a UTF-8 .vtt/.srt
// file and imports it for episodeID. Returns empty slice with nil error if cancelled.
func (s *Service) PodcastImportTranscriptDialog(episodeID string) ([]model.PodcastTranscriptCue, error) {
	if s.ensureEpisodeCoordinator().IsTranscriptionActive(episodeID) {
		return nil, podcast.ErrSubtitleBusy
	}
	if _, err := s.lookupAudioEpisodeReadOnly(episodeID); err != nil {
		return nil, err
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Filters: []mygo.FileFilter{
			{Name: "Subtitles (VTT, SRT)", Extensions: []string{"vtt", "srt"}},
		},
	})
	if err != nil || len(paths) == 0 {
		return nil, err
	}
	return s.importTranscriptFile(episodeID, paths[0])
}

func (s *Service) importTranscriptFile(episodeID, filePath string) ([]model.PodcastTranscriptCue, error) {
	if !s.beginJob() {
		return nil, context.Canceled
	}
	defer s.workers.Done()

	coord := s.ensureEpisodeCoordinator()
	if err := coord.TryAcquire(episodeID, podcast.OpImport); err != nil {
		return nil, err
	}
	defer coord.Release(episodeID, podcast.OpImport)

	ep, err := s.lookupAudioEpisodeReadOnly(episodeID)
	if err != nil {
		return nil, err
	}
	return s.importTranscriptForEpisode(ep, filePath)
}

func (s *Service) importTranscriptForEpisode(ep model.PodcastEpisode, filePath string) ([]model.PodcastTranscriptCue, error) {
	var validate func() error
	if model.IsLocalAudioID(ep.ID) {
		validate = func() error { return s.validateLocalCaptionMedia(ep) }
	}
	cues, err := podcast.ImportTranscriptChecked(s.podcastDataDir(), ep, filePath, validate)
	if err == nil && len(cues) > 0 {
		s.emitSubtitleCues(PodcastSubtitleCuesEvent{
			EpisodeID: ep.ID,
			Reset:     true,
			Cues:      cues,
			Source:    "import",
			Complete:  true,
		})
		s.notifyTranslationCues(ep.ID, ep.Media(), true, cues)
	}
	return cues, err
}

// ---- OPML Import & Export ----

// PodcastImportOPMLDialog opens a native file picker for an OPML file and
// imports all valid feeds concurrently. Returns Total == 0 with nil error if cancelled.
func (s *Service) PodcastImportOPMLDialog(ctx context.Context) (model.PodcastOPMLImportReport, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Filters: []mygo.FileFilter{
			{Name: "OPML Subscriptions", Extensions: []string{"opml", "xml"}},
		},
	})
	if err != nil || len(paths) == 0 {
		return model.PodcastOPMLImportReport{}, err
	}
	f, err := os.Open(paths[0])
	if err != nil {
		return model.PodcastOPMLImportReport{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, (10<<20)+1))
	f.Close()
	if err != nil {
		return model.PodcastOPMLImportReport{}, err
	}
	report, err := s.ensurePodcastClient().ImportOPML(ctx, s.store, data)
	if report.Imported > 0 {
		_ = EventPodcastChanged.Broadcast("feeds")
	}
	return report, err
}

// PodcastExportOPMLDialog opens a native Save dialog and atomically exports all
// subscribed podcast feeds as OPML 2.0. Returns 0 with nil error if cancelled.
func (s *Service) PodcastExportOPMLDialog() (int, error) {
	target, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		DefaultPath: "podcasts.opml",
		Filters: []mygo.FileFilter{
			{Name: "OPML Subscriptions", Extensions: []string{"opml"}},
		},
	})
	if err != nil || target == "" {
		return 0, err
	}
	return podcast.ExportOPML(s.store, target)
}
