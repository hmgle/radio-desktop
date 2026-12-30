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

type PodcastBookmarksChanged struct {
	EpisodeID string `json:"episodeId"`
}

type PodcastEpisodesMarked struct {
	EpisodeIDs []string `json:"episodeIds"`
	Played     bool     `json:"played"`
}

var (
	EventPodcastUnsubscribed        = mygo.NewEvent[string]("podcastUnsubscribed")
	EventPodcastShowSettingsChanged = mygo.NewEvent[string]("podcastShowSettingsChanged")
	EventPodcastBookmarksChanged    = mygo.NewEvent[PodcastBookmarksChanged]("podcastBookmarksChanged")
	EventPodcastEpisodesMarked      = mygo.NewEvent[PodcastEpisodesMarked]("podcastEpisodesMarked")
	EventPodcastChanged             = mygo.NewEvent[string]("podcastChanged")
	EventPodcastDownloadProgress    = mygo.NewEvent[podcast.DownloadProgressEvent]("podcastDownloadProgress")
	errPodcastMgrNotConfigured      = errors.New("podcast manager not configured")
)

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
	limit       int
	previewOnly bool
	preview     model.PodcastPreview
	aliases     []string
	matchKeys   map[string]struct{}
}

const (
	podcastBrowseCacheTTL = 10 * time.Minute
	podcastBrowseCacheMax = 16
)

func ephemeralEpisodeID(audioURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(audioURL)))
	return "ephemeral:" + hex.EncodeToString(sum[:12])
}

func ConfigurePodcasts(s *Service, dataDir string) {
	s.dataDir = dataDir
	s.runJob(func(context.Context) { speech.CleanupTempChunks(dataDir) })
	s.ensureSpeechManager()
	s.ensureSubtitles()
	var tr http.RoundTripper = netproxy.Transport()
	if s.network != nil && s.network.Transport != nil {
		tr = s.network.Transport
	}
	client := podcast.NewClient(tr)
	s.podcastClient = client
	s.podcastMgr = podcast.NewManager(podcast.ManagerConfig{
		Store: s.store, Client: client, DataDir: dataDir,
		DownloadDir:     func() string { return s.GetSettings().PodcastDownloadDir },
		MaxStorageBytes: func() int64 { return int64(s.GetSettings().PodcastMaxStorageMB) << 20 },
		RefreshHours:    func() int { return s.GetSettings().PodcastRefreshHours },
		ActiveEpisodeID: func() string { s.mu.Lock(); defer s.mu.Unlock(); return s.currentEpisodeID },
		IsSubtitleActive: s.isSubtitleActive, Coordinator: s.ensureEpisodeCoordinator(),
		OnChanged:                func(reason string) { if s.ctx.Err() == nil { _ = EventPodcastChanged.Broadcast(reason) } },
		OnProgress:               func(ev podcast.DownloadProgressEvent) { if s.ctx.Err() == nil { _ = EventPodcastDownloadProgress.Broadcast(ev) } },
		OnActiveDownloadsChanged: func() { if s.ctx.Err() == nil { s.powerChanged() } },
	})
}

func StartPodcasts(s *Service) {
	if s.podcastMgr != nil {
		s.podcastMgr.Start(s.ctx)
	}
}

func (s *Service) ensurePodcastClient() *podcast.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.podcastClient == nil {
		var tr http.RoundTripper = netproxy.Transport()
		if s.network != nil && s.network.Transport != nil {
			tr = s.network.Transport
		}
		s.podcastClient = podcast.NewClient(tr)
	}
	return s.podcastClient
}

func (s *Service) defaultPodcastCountry() string {
	v := s.GetSettings()
	if v.PodcastCountry != "" {
		return v.PodcastCountry
	}
	lang := v.Language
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

func (s *Service) rewriteFeedImage(raw string) string { return s.mediaURL(raw) }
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
func (s *Service) resolveCountry(country string) string {
	if country == "" {
		return s.defaultPodcastCountry()
	}
	return country
}

func (s *Service) PodcastCategories() []model.PodcastCategory {
	return append([]model.PodcastCategory(nil), podcast.Categories...)
}

func (s *Service) annotateDirectoryItems(items []model.PodcastDirectoryItem) error {
	subscribed, err := s.store.SubscribedPodcastURLMap()
	if err != nil {
		return err
	}
	podcast.AnnotateDirectoryItems(items, subscribed)
	for i := range items {
		items[i].ArtworkURL = s.mediaURL(items[i].ArtworkURL)
	}
	return nil
}

func (s *Service) PodcastSearch(ctx context.Context, query, country string, limit int) ([]model.PodcastDirectoryItem, error) {
	items, err := s.ensurePodcastClient().Search(ctx, query, s.resolveCountry(country), limit, nil)
	if err != nil {
		return nil, err
	}
	return items, s.annotateDirectoryItems(items)
}

func (s *Service) PodcastSearchGrouped(ctx context.Context, query, country string, limit int) (model.PodcastSearchResult, error) {
	res, err := s.ensurePodcastClient().SearchGrouped(ctx, query, s.resolveCountry(country), limit, nil)
	if err != nil {
		return model.PodcastSearchResult{}, err
	}
	subscribed, err := s.store.SubscribedPodcastURLMap()
	if err != nil {
		return model.PodcastSearchResult{}, err
	}
	podcast.AnnotateSearchResult(&res, subscribed)
	rewriteCh := func(ch *model.PodcastDirectoryChannel) {
		ch.ArtworkURL = s.mediaURL(ch.ArtworkURL)
		for i := range ch.Artworks {
			ch.Artworks[i] = s.mediaURL(ch.Artworks[i])
		}
		for i := range ch.Shows {
			ch.Shows[i].ArtworkURL = s.mediaURL(ch.Shows[i].ArtworkURL)
		}
	}
	for i := range res.Shows {
		res.Shows[i].ArtworkURL = s.mediaURL(res.Shows[i].ArtworkURL)
	}
	for i := range res.Channels {
		rewriteCh(&res.Channels[i])
	}
	for i := range res.Episodes {
		res.Episodes[i].ArtworkURL = s.mediaURL(res.Episodes[i].ArtworkURL)
	}
	for i := range res.TopResults {
		if t := &res.TopResults[i]; t.Show != nil {
			t.Show.ArtworkURL = s.mediaURL(t.Show.ArtworkURL)
		}
		if t := &res.TopResults[i]; t.Channel != nil {
			rewriteCh(t.Channel)
		}
		if t := &res.TopResults[i]; t.Episode != nil {
			t.Episode.ArtworkURL = s.mediaURL(t.Episode.ArtworkURL)
		}
	}
	return res, nil
}

func (s *Service) PodcastChannelShows(ctx context.Context, artistID, country string, limit int) ([]model.PodcastDirectoryItem, error) {
	items, err := s.ensurePodcastClient().LookupArtistShows(ctx, artistID, s.resolveCountry(country), limit, nil)
	if err != nil {
		return nil, err
	}
	return items, s.annotateDirectoryItems(items)
}

func (s *Service) PodcastCharts(ctx context.Context, country, category string, limit int, random bool) (model.PodcastChartResult, error) {
	res, err := s.ensurePodcastClient().Charts(ctx, s.resolveCountry(country), category, limit, random, nil)
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	return res, s.annotateDirectoryItems(res.Items)
}

func (s *Service) PodcastDiscover(ctx context.Context, rawURL string) ([]string, error) {
	return s.ensurePodcastClient().Discover(ctx, rawURL)
}

func (s *Service) fetchPodcastFeed(ctx context.Context, rawURL, fallbackURL string, limit int, previewOnly, allowMulti bool) (*model.PodcastPreview, []string, error) {
	client := s.ensurePodcastClient()
	if podcast.IsApplePodcastURL(rawURL) {
		p, aliases, err := client.FetchAppleOrRSS(ctx, rawURL, limit, previewOnly)
		if err != nil {
			return nil, nil, err
		}
		p.SubscriptionURL = rawURL
		return p, aliases, nil
	}
	fetchOne := func(u string, discover bool) (*model.PodcastPreview, error) {
		var p *model.PodcastPreview
		var err error
		switch {
		case previewOnly && discover:
			p, _, err = client.FetchPreviewWithDiscovery(ctx, u, limit)
		case previewOnly:
			p, _, err = client.FetchPreview(ctx, u, limit)
		case limit == 0 && !allowMulti && discover:
			p, _, err = client.FetchWithDiscovery(ctx, u)
		case limit == 0 && !allowMulti:
			p, _, err = client.Fetch(ctx, u, nil)
		case discover:
			p, _, err = client.FetchBrowseWithDiscovery(ctx, u, limit)
		default:
			p, _, err = client.FetchBrowse(ctx, u, limit)
		}
		return p, err
	}

	preview, err := fetchOne(rawURL, true)
	var aliases []string
	if err == nil && preview != nil && len(preview.CandidateURLs) > 0 {
		if len(preview.CandidateURLs) > 1 {
			if allowMulti {
				return &model.PodcastPreview{SubscriptionURL: rawURL, CandidateURLs: preview.CandidateURLs}, nil, nil
			}
			preview, err = nil, podcast.ErrInvalidFeed
		} else if cand := preview.CandidateURLs[0]; cand == rawURL {
			preview, err = nil, podcast.ErrInvalidFeed
		} else if p2, err2 := fetchOne(cand, false); err2 == nil && p2 != nil {
			p2.SubscriptionURL = cand
			preview, aliases = p2, append(aliases, rawURL, cand)
		} else {
			preview, err = nil, err2
		}
	} else if err == nil && preview != nil {
		preview.SubscriptionURL = rawURL
	}

	appleURL := ""
	if podcast.IsApplePodcastURL(fallbackURL) {
		appleURL = fallbackURL
	}
	if (err != nil || preview == nil) && appleURL != "" && podcast.ShouldFallbackToApple(ctx, err) {
		if ap, apAliases, aerr := client.FetchAppleShow(ctx, appleURL, limit); aerr == nil && ap != nil {
			ap.SubscriptionURL = appleURL
			preview, aliases, err = ap, append(apAliases, rawURL), nil
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if preview == nil {
		return nil, nil, podcast.ErrInvalidFeed
	}
	if appleURL != "" {
		aliases = append(aliases, appleURL)
		if canon := podcast.CanonicalApplePodcastURL(appleURL); canon != "" {
			aliases = append(aliases, canon)
		}
	}
	return preview, aliases, nil
}

func (s *Service) PodcastPreview(ctx context.Context, rawURL string) (model.PodcastPreview, error) {
	rawURL = strings.TrimSpace(rawURL)
	preview, aliases, err := s.fetchPodcastFeed(ctx, rawURL, "", podcast.DefaultPreviewEpisodes, true, true)
	if err != nil || len(preview.CandidateURLs) > 1 {
		if err != nil {
			return model.PodcastPreview{}, err
		}
		return *preview, nil
	}
	key := preview.SubscriptionURL
	if key == "" {
		key = rawURL
	}
	s.putBrowseCache(key, podcast.DefaultPreviewEpisodes, true, *preview, aliases)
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
	if feed, ok := s.findSubscribedFeed(append([]string{out.SubscriptionURL, out.Feed.URL}, aliases...)...); ok {
		out.Feed.ID, out.Feed.Subscribed = feed.ID, true
	}
	out.Feed.Image = s.rewriteFeedImage(out.Feed.Image)
	return out
}

func expandPodcastMatchKeys(urls ...string) map[string]struct{} {
	keys := make(map[string]struct{}, len(urls)*2)
	for _, raw := range urls {
		if raw = strings.TrimSpace(raw); raw == "" {
			continue
		}
		keys[raw] = struct{}{}
		if valid, err := podcast.ValidateURL(raw, nil); err == nil {
			keys[valid.String()] = struct{}{}
		}
		if idKey := podcast.ApplePodcastIDKey(raw); idKey != "" {
			keys[idKey] = struct{}{}
		}
		if canon := podcast.CanonicalApplePodcastURL(raw); canon != "" {
			keys[canon] = struct{}{}
		}
	}
	return keys
}

func browseEntryRichness(e podcastBrowseCacheEntry) int {
	if e.previewOnly {
		return 1
	}
	if e.limit == 0 || !e.preview.EpisodesTruncated {
		return 3
	}
	return 2
}
func browseEntryComplete(e podcastBrowseCacheEntry) bool { return browseEntryRichness(e) == 3 }

func (s *Service) getBrowseCache(rawURL string, limit int) (model.PodcastPreview, []string, bool) {
	now := time.Now()
	s.browseCacheMu.Lock()
	defer s.browseCacheMu.Unlock()
	entry, ok := s.browseCache[rawURL]
	if !ok || now.Sub(entry.at) >= podcastBrowseCacheTTL {
		delete(s.browseCache, rawURL)
		return model.PodcastPreview{}, nil, false
	}
	if !entry.previewOnly && (entry.limit == 0 || !entry.preview.EpisodesTruncated || (limit > 0 && entry.limit >= limit)) {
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
	var best podcastBrowseCacheEntry
	bestScore := 0
	for key, entry := range s.browseCache {
		if now.Sub(entry.at) >= podcastBrowseCacheTTL {
			delete(s.browseCache, key)
			continue
		}
		matched := false
		for ek := range entry.matchKeys {
			if _, ok := want[ek]; ok {
				matched = true
				break
			}
		}
		if matched {
			if score := browseEntryRichness(entry); score > bestScore || (score == bestScore && entry.at.After(best.at)) {
				best, bestScore = entry, score
			}
		}
	}
	return best, bestScore > 0
}

func (s *Service) putBrowseCache(rawURL string, limit int, previewOnly bool, preview model.PodcastPreview, aliases []string) {
	if len(preview.CandidateURLs) > 0 {
		return
	}
	entryURLs := append([]string{rawURL, preview.SubscriptionURL, preview.Feed.URL}, aliases...)
	now := time.Now()
	nextEntry := podcastBrowseCacheEntry{
		at: now, limit: limit, previewOnly: previewOnly, preview: preview,
		aliases: append([]string(nil), aliases...), matchKeys: expandPodcastMatchKeys(entryURLs...),
	}
	s.browseCacheMu.Lock()
	defer s.browseCacheMu.Unlock()
	if s.browseCache == nil {
		s.browseCache = make(map[string]podcastBrowseCacheEntry)
	}
	if existing, ok := s.browseCache[rawURL]; ok && now.Sub(existing.at) < podcastBrowseCacheTTL && browseEntryRichness(existing) > browseEntryRichness(nextEntry) {
		return
	}
	if len(s.browseCache) >= podcastBrowseCacheMax {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range s.browseCache {
			if oldestKey == "" || v.at.Before(oldestAt) {
				oldestKey, oldestAt = k, v.at
			}
		}
		delete(s.browseCache, oldestKey)
	}
	s.browseCache[rawURL] = nextEntry
}

func (s *Service) PodcastBrowseShow(ctx context.Context, rawURL, fallbackURL string, limit int) (model.PodcastPreview, error) {
	rawURL, fallbackURL = strings.TrimSpace(rawURL), strings.TrimSpace(fallbackURL)
	if limit < 0 {
		limit = podcast.DefaultBrowseEpisodes
	}
	if cached, aliases, ok := s.getBrowseCache(rawURL, limit); ok {
		return s.decorateBrowsePreview(cached, aliases), nil
	}
	preview, aliases, err := s.fetchPodcastFeed(ctx, rawURL, fallbackURL, limit, false, true)
	if err != nil || len(preview.CandidateURLs) > 1 {
		if err != nil {
			return model.PodcastPreview{}, err
		}
		return *preview, nil
	}
	s.putBrowseCache(rawURL, limit, false, *preview, aliases)
	return s.decorateBrowsePreview(*preview, aliases), nil
}

func collectSubscribeAliases(urls ...string) []string {
	seen := make(map[string]struct{}, len(urls)*2)
	var out []string
	for _, u := range urls {
		if valid, err := podcast.ValidateURL(strings.TrimSpace(u), nil); err == nil {
			for _, s := range []string{valid.String(), podcast.CanonicalApplePodcastURL(valid.String())} {
				if s != "" {
					if _, dup := seen[s]; !dup {
						seen[s] = struct{}{}
						out = append(out, s)
					}
				}
			}
		}
	}
	return out
}

func (s *Service) PodcastSubscribe(ctx context.Context, rawURL string) (model.PodcastFeed, error) {
	return s.PodcastSubscribeWithFallback(ctx, rawURL, "")
}

func (s *Service) PodcastSubscribeWithFallback(ctx context.Context, rawURL, fallbackURL string) (model.PodcastFeed, error) {
	rawURL, fallbackURL = strings.TrimSpace(rawURL), strings.TrimSpace(fallbackURL)
	if cached, ok := s.findAnyBrowseCache(rawURL, fallbackURL); ok && browseEntryComplete(cached) {
		feed, err := s.store.SubscribePodcastWithAliases(cached.preview, rawURL, collectSubscribeAliases(append([]string{rawURL, fallbackURL}, cached.aliases...)...)...)
		if err != nil {
			return model.PodcastFeed{}, err
		}
		return s.finishPodcastSubscription(feed), nil
	}
	preview, fetchAliases, err := s.fetchPodcastFeed(ctx, rawURL, fallbackURL, 0, false, false)
	if err != nil {
		return model.PodcastFeed{}, err
	}
	feed, err := s.store.SubscribePodcastWithAliases(*preview, rawURL, collectSubscribeAliases(append([]string{fallbackURL}, fetchAliases...)...)...)
	if err != nil {
		return model.PodcastFeed{}, err
	}
	return s.finishPodcastSubscription(feed), nil
}

func (s *Service) PodcastSubscribeWithSeed(ctx context.Context, seed model.PodcastSubscribeSeed) (model.PodcastFeed, error) {
	validPrimary, err := podcast.ValidateURL(strings.TrimSpace(seed.URL), nil)
	if err != nil {
		return model.PodcastFeed{}, err
	}
	primaryStr, fallbackURL := validPrimary.String(), strings.TrimSpace(seed.FallbackURL)
	cached, hit := s.findAnyBrowseCache(primaryStr, fallbackURL)
	aliases := collectSubscribeAliases(append([]string{primaryStr, fallbackURL, cached.preview.Feed.URL, cached.preview.SubscriptionURL}, cached.aliases...)...)

	if !hit || !browseEntryComplete(cached) {
		for _, candidate := range aliases {
			if existing, found, err := s.store.PodcastFeedByURL(candidate); err != nil {
				return model.PodcastFeed{}, err
			} else if found {
				feed, err := s.store.ResubscribePodcast(existing.ID, aliases...)
				if err != nil {
					return model.PodcastFeed{}, err
				}
				return s.finishPodcastSubscription(feed), nil
			}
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
	if title := strings.TrimSpace(seed.Title); title != "" {
		feedURL := primaryStr
		if canon := podcast.CanonicalApplePodcastURL(feedURL); podcast.IsApplePodcastURL(feedURL) && canon != "" {
			feedURL = canon
		}
		validOpt := func(raw string) string {
			if u, err := podcast.ValidateURL(strings.TrimSpace(raw), nil); err == nil {
				return u.String()
			}
			return ""
		}
		feed, err := s.store.SubscribePodcastWithAliases(model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL: feedURL, Title: title, Author: strings.TrimSpace(seed.Author),
				Description: strings.TrimSpace(seed.Description),
				Image:       validOpt(s.originalMediaURL(strings.TrimSpace(seed.Image))),
				Website:     validOpt(seed.Website), InitialSyncPending: true,
			},
			SubscriptionURL: primaryStr,
		}, primaryStr, aliases...)
		if err != nil {
			return model.PodcastFeed{}, err
		}
		return s.finishPodcastSubscription(feed), nil
	}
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

func (s *Service) PodcastUnsubscribe(feedID string) error {
	if err := s.store.UnsubscribePodcast(feedID); err != nil {
		return err
	}
	_ = EventPodcastUnsubscribed.Broadcast(feedID)
	_ = EventPodcastChanged.Broadcast("feeds")
	return nil
}

func (s *Service) PodcastListFeeds(ctx context.Context, query string) ([]model.PodcastFeed, error) {
	feeds, err := s.store.ListPodcastFeeds(ctx, query)
	for i := range feeds {
		feeds[i].Image = s.rewriteFeedImage(feeds[i].Image)
	}
	return feeds, err
}

func (s *Service) PodcastRefresh(ctx context.Context, feedID string) ([]model.PodcastRefreshResult, error) {
	if s.podcastMgr == nil {
		return nil, errPodcastMgrNotConfigured
	}
	return s.podcastMgr.RefreshFeeds(ctx, feedID)
}

func (s *Service) PodcastLibrary(ctx context.Context, q model.PodcastLibraryQuery) (model.PodcastEpisodePage, error) {
	page, err := s.store.QueryPodcastLibrary(ctx, q)
	for i := range page.Items {
		page.Items[i] = s.rewriteEpisodeDetail(page.Items[i])
	}
	return page, err
}

func (s *Service) PodcastGetEpisode(episodeID string) (model.PodcastEpisodeDetail, error) {
	ep, err := s.store.GetPodcastEpisode(episodeID)
	return s.rewriteEpisodeDetail(ep), err
}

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

func (s *Service) PodcastDismissInbox(episodeID string) error {
	return s.mutateQueue("episodes", func() error { return s.store.DismissPodcastInbox(episodeID) })
}

func (s *Service) PodcastMarkEpisodes(episodeIDs []string, played bool) (int, error) {
	n, err := s.store.MarkPodcastEpisodesBatch(episodeIDs, played)
	if err == nil && n > 0 {
		_ = EventPodcastEpisodesMarked.Broadcast(PodcastEpisodesMarked{EpisodeIDs: append([]string(nil), episodeIDs...), Played: played})
		_ = EventPodcastChanged.Broadcast("episodes")
		if s.podcastMgr != nil {
			s.podcastMgr.Wake()
		}
	}
	return n, err
}

func clampStartMs(ms, durationMs int64) int64 {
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
	switch {
	case overrideStartMs != nil:
		startMs = clampStartMs(*overrideStartMs, ep.EffectiveDurationMs())
		if ep.PositionMs > 0 && ep.PositionMs != startMs {
			p := ep.PositionMs
			prevPos = &p
		}
	case fromStart:
	case ep.Completed:
		startMs = int64(showSettings.SkipIntro) * 1000
	case ep.PositionMs > 0:
		startMs = ep.PositionMs
	case showSettings.SkipIntro > 0:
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
	rate, startMs, prevPos := playbackDefaults(ep, showSettings, s.GetSettings(), fromStart, overrideStartMs)
	skipBack, skipForward := showSettings.SkipBack, showSettings.SkipForward
	if skipBack <= 0 {
		skipBack = 15
	}
	if skipForward <= 0 {
		skipForward = 15
	}
	remoteURL := ep.URL
	if s.network != nil {
		remoteURL = s.network.MediaURL(ep.URL)
	}
	playURL, fallbackURL, offline := remoteURL, "", false
	if dl, found, derr := s.store.GetPodcastDownload(ep.ID); derr == nil && found {
		if localPath := dl.OfflinePath(ep.PodcastEpisode); localPath != "" && s.network != nil && s.podcastMgr != nil {
			if localURL, lerr := s.network.LocalFileURL(s.podcastMgr.DownloadDir(), localPath, ep.Mime); lerr == nil {
				playURL, fallbackURL, offline = localURL, remoteURL, true
			}
		}
	}
	rawFeedImage := strings.TrimSpace(s.originalMediaURL(strings.TrimSpace(ep.FeedImage)))
	ep.FeedImage = rawFeedImage
	return PodcastPlayInfo{
		Episode: s.rewriteEpisodeDetail(ep), ShowSettings: showSettings, PlayURL: playURL, FallbackURL: fallbackURL,
		Offline: offline, StartMs: startMs, PreviousPositionMs: prevPos, Rate: rate, SkipBack: skipBack, SkipForward: skipForward,
	}, rawFeedImage, nil
}

func (s *Service) PodcastGetPlayInfo(episodeID string) (PodcastPlayInfo, error) {
	if model.IsLocalAudioID(episodeID) {
		return s.LocalAudioGetPlayInfo(episodeID)
	}
	info, _, err := s.buildPodcastPlayInfo(episodeID, false, nil)
	return info, err
}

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
	s.selected, s.sourceID, s.candidate, s.currentUUID = PlayInfo{}, 0, -1, ""
	if transient != nil {
		epCopy := *transient
		s.currentEpisodeID, s.currentEpisodeMedia, s.transientEpisode = "", model.PodcastEpisodeMedia{}, &epCopy
	} else {
		s.currentEpisodeID, s.currentEpisodeMedia, s.transientEpisode = info.Episode.ID, info.Episode.Media(), nil
	}
	s.stoppedPodcast, s.playbackState = podcastSessionSnapshot{}, "connecting"
	s.np.setEpisode(info.Episode.Title, info.Episode.FeedTitle, info.Episode.FeedAuthor, rawFeedImage, info.Episode.EffectiveDurationMs(), info.StartMs, info.Rate, mygo.PlaybackPlaying)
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

func (s *Service) PodcastPlayEpisode(episodeID string, fromStart bool) (PodcastPlayInfo, error) {
	if model.IsLocalAudioID(episodeID) {
		return s.localAudioPlayInternal(episodeID, fromStart, nil)
	}
	return s.podcastPlayEpisodeInternal(episodeID, fromStart, nil)
}

func (s *Service) PodcastPlayEpisodeAt(episodeID string, startAtMs int64) (PodcastPlayInfo, error) {
	if model.IsLocalAudioID(episodeID) {
		return s.localAudioPlayInternal(episodeID, false, &startAtMs)
	}
	return s.podcastPlayEpisodeInternal(episodeID, false, &startAtMs)
}

func (s *Service) startEpisodeSession(fromStart bool, overrideStartMs *int64, isLocal bool, build func() (PodcastPlayInfo, string, error)) (PodcastPlayInfo, error) {
	s.podcastProgressMu.Lock()
	info, rawFeedImage, err := build()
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
			log.Printf("reset progress: %v", err)
		} else {
			info.Episode.PositionMs, info.Episode.Completed = info.StartMs, false
		}
	}
	if !isLocal {
		if err := s.store.AddPodcastPlay(info.Episode.ID); err != nil {
			log.Printf("podcast history: %v", err)
		}
	}
	s.podcastProgressMu.Unlock()
	announce()
	if wasCompleted && !info.Episode.Completed {
		if isLocal {
			_ = EventLocalAudioChanged.Broadcast(LocalAudioChangeEvent{Action: "progress", ItemID: info.Episode.ID})
		} else {
			_ = EventPodcastChanged.Broadcast("episodes")
		}
	}
	s.saveLastEpisode(info.SessionID, info.Episode.ID)
	return info, nil
}

func (s *Service) podcastPlayEpisodeInternal(episodeID string, fromStart bool, overrideStartMs *int64) (PodcastPlayInfo, error) {
	if s.podcastMgr != nil {
		defer s.podcastMgr.ReservePlayback(episodeID)()
	}
	return s.startEpisodeSession(fromStart, overrideStartMs, false, func() (PodcastPlayInfo, string, error) {
		return s.buildPodcastPlayInfo(episodeID, fromStart, overrideStartMs)
	})
}

func (s *Service) PodcastPlayTransient(req model.PodcastTransientEpisode) (PodcastPlayInfo, error) {
	parsedAudio, err := podcast.ValidateURL(req.URL, nil)
	if err != nil {
		return PodcastPlayInfo{}, err
	}
	audioURL := parsedAudio.String()
	if s.store != nil {
		var feedID string
		if id := strings.TrimSpace(req.LocalFeedID); id != "" {
			if existing, ferr := s.store.GetPodcastFeed(id); ferr == nil && existing.Subscribed {
				feedID = existing.ID
			}
		}
		if feedID == "" {
			if feed, ok := s.findSubscribedFeed(req.FeedURL, req.SubscriptionURL); ok {
				feedID = feed.ID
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

	rate := s.GetSettings().PodcastSpeed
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
	rawFeedImage := strings.TrimSpace(s.originalMediaURL(strings.TrimSpace(req.FeedImage)))
	ep := model.PodcastEpisodeDetail{
		PodcastEpisode: model.PodcastEpisode{
			ID: ephemeralEpisodeID(audioURL), GUID: strings.TrimSpace(req.GUID), Title: title,
			Published: strings.TrimSpace(req.Published), Description: strings.TrimSpace(req.Description),
			Website: strings.TrimSpace(req.Website), URL: audioURL, Mime: strings.TrimSpace(req.Mime),
			Bytes: req.Bytes, DurationMs: req.DurationMs,
			Chapters: append([]model.PodcastChapter(nil), req.Chapters...), ChaptersURL: strings.TrimSpace(req.ChaptersURL),
		},
		FeedTitle: strings.TrimSpace(req.FeedTitle), FeedAuthor: strings.TrimSpace(req.FeedAuthor), FeedImage: s.rewriteFeedImage(rawFeedImage),
	}
	playURL := audioURL
	if s.network != nil {
		playURL = s.network.MediaURL(audioURL)
	}
	var startMs int64
	if req.StartAtMs != nil {
		startMs = clampStartMs(*req.StartAtMs, ep.EffectiveDurationMs())
	}
	info := PodcastPlayInfo{Episode: ep, PlayURL: playURL, Ephemeral: true, SubscriptionURL: subURL, StartMs: startMs, Rate: rate, SkipBack: 15, SkipForward: 15}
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
	if !transient && completed {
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

func (s *Service) PodcastGetShowSettings(feedID string) (model.PodcastShowSettings, error) {
	return s.store.PodcastShowSettings(feedID)
}
func (s *Service) PodcastUpdateShowSettings(feedID string, cfg model.PodcastShowSettings) (model.PodcastShowSettings, error) {
	saved, err := s.store.SavePodcastShowSettings(feedID, cfg)
	if err == nil {
		s.notifyShowSettings(feedID)
	}
	return saved, err
}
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

func (s *Service) mutateQueue(event string, fn func() error) error {
	if err := fn(); err != nil {
		return err
	}
	_ = EventPodcastChanged.Broadcast(event)
	return nil
}

func (s *Service) PodcastListQueue() ([]model.PodcastEpisodeDetail, error) {
	items, err := s.store.ListPodcastQueue()
	for i := range items {
		items[i] = s.rewriteEpisodeDetail(items[i])
	}
	return items, err
}
func (s *Service) PodcastQueueAdd(episodeID string) error {
	return s.mutateQueue("queue", func() error { return s.store.PodcastQueueAdd(episodeID) })
}
func (s *Service) PodcastQueueNext(episodeID, afterEpisodeID string) error {
	return s.mutateQueue("queue", func() error { return s.store.PodcastQueueNext(episodeID, afterEpisodeID) })
}
func (s *Service) PodcastQueueRemove(episodeID string) error {
	return s.mutateQueue("queue", func() error { return s.store.PodcastQueueRemove(episodeID) })
}
func (s *Service) PodcastQueueMove(episodeID string, toIndex int) error {
	return s.mutateQueue("queue", func() error { return s.store.PodcastQueueMove(episodeID, toIndex) })
}
func (s *Service) PodcastQueueClear() error {
	if err := s.mutateQueue("queue_cleared", s.store.PodcastQueueClear); err != nil {
		return err
	}
	if s.podcastMgr != nil {
		s.podcastMgr.Wake()
	}
	return nil
}
func (s *Service) PodcastQueueConsume(episodeID string) (string, error) {
	nextID, err := s.store.PodcastQueueConsume(episodeID)
	if err == nil {
		_ = EventPodcastChanged.Broadcast("queue")
	}
	return nextID, err
}

func (s *Service) PodcastListDownloads() ([]model.PodcastEpisodeDetail, error) {
	items, err := s.store.ListPodcastDownloads()
	for i := range items {
		items[i] = s.rewriteEpisodeDetail(items[i])
	}
	return items, err
}
func (s *Service) PodcastDownloadStats() (model.PodcastDownloadStats, error) {
	if s.podcastMgr == nil {
		return model.PodcastDownloadStats{}, errPodcastMgrNotConfigured
	}
	return s.podcastMgr.DownloadStats()
}
func (s *Service) downloadAction(fn func(*podcast.Manager) (model.PodcastDownload, error)) (model.PodcastDownload, error) {
	if s.podcastMgr == nil {
		return model.PodcastDownload{}, errPodcastMgrNotConfigured
	}
	return fn(s.podcastMgr)
}
func (s *Service) PodcastDownloadEnqueue(id string) (model.PodcastDownload, error) {
	return s.downloadAction(func(m *podcast.Manager) (model.PodcastDownload, error) { return m.EnqueueDownload(id) })
}
func (s *Service) PodcastDownloadPause(id string) (model.PodcastDownload, error) {
	return s.downloadAction(func(m *podcast.Manager) (model.PodcastDownload, error) { return m.PauseDownload(id) })
}
func (s *Service) PodcastDownloadResume(id string) (model.PodcastDownload, error) {
	return s.PodcastDownloadEnqueue(id)
}
func (s *Service) PodcastDownloadCancel(id string) (model.PodcastDownload, error) {
	return s.downloadAction(func(m *podcast.Manager) (model.PodcastDownload, error) { return m.CancelDownload(id) })
}
func (s *Service) PodcastDownloadRemove(id string) error {
	if s.podcastMgr == nil {
		return errPodcastMgrNotConfigured
	}
	return s.podcastMgr.RemoveDownload(id)
}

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

func (s *Service) PodcastListBookmarks(episodeID string) ([]model.PodcastBookmark, error) {
	return s.store.ListPodcastBookmarks(episodeID)
}
func (s *Service) PodcastAddBookmark(episodeID string, positionMs int64, note string) (model.PodcastBookmark, error) {
	res, err := s.store.CreateBookmark(s.ctx, episodeID, positionMs, note, store.BookmarkOptions{AllowDuplicate: true})
	s.notifyBookmarkChange(res)
	return res.Bookmark, err
}
func (s *Service) PodcastEditBookmark(bookmarkID, note string) error {
	res, err := s.store.EditBookmark(s.ctx, bookmarkID, note)
	s.notifyBookmarkChange(res)
	return err
}
func (s *Service) PodcastDeleteBookmark(bookmarkID string) error {
	res, err := s.store.DeleteBookmark(s.ctx, bookmarkID)
	s.notifyBookmarkChange(res)
	return err
}

func (s *Service) PodcastLoadTranscript(ctx context.Context, episodeID string) ([]model.PodcastTranscriptCue, error) {
	snap, err := s.PodcastLoadTranscriptDetailed(ctx, episodeID)
	return snap.Cues, err
}

func (s *Service) PodcastImportTranscriptDialog(episodeID string) ([]model.PodcastTranscriptCue, error) {
	if s.ensureEpisodeCoordinator().IsTranscriptionActive(episodeID) {
		return nil, podcast.ErrSubtitleBusy
	}
	if _, err := s.lookupAudioEpisodeReadOnly(episodeID); err != nil {
		return nil, err
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Filters: []mygo.FileFilter{{Name: "Subtitles (VTT, SRT)", Extensions: []string{"vtt", "srt"}}}})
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
		s.emitSubtitleCues(PodcastSubtitleCuesEvent{EpisodeID: ep.ID, Reset: true, Cues: cues, Source: "import", Complete: true})
		s.notifyTranslationCues(ep.ID, ep.Media(), true, cues)
	}
	return cues, err
}

func (s *Service) PodcastImportOPMLDialog(ctx context.Context) (model.PodcastOPMLImportReport, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Filters: []mygo.FileFilter{{Name: "OPML Subscriptions", Extensions: []string{"opml", "xml"}}}})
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

func (s *Service) PodcastExportOPMLDialog() (int, error) {
	target, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		DefaultPath: "podcasts.opml",
		Filters:     []mygo.FileFilter{{Name: "OPML Subscriptions", Extensions: []string{"opml"}}},
	})
	if err != nil || target == "" {
		return 0, err
	}
	return podcast.ExportOPML(s.store, target)
}
