package podcast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"radio-desktop/internal/model"
)

// Categories lists Apple Podcasts' 19 top-level categories matching radio-cli.
var Categories = []model.PodcastCategory{
	{ID: "1301", Slug: "arts", LabelEn: "Arts", LabelZh: "艺术"},
	{ID: "1321", Slug: "business", LabelEn: "Business", LabelZh: "商务"},
	{ID: "1303", Slug: "comedy", LabelEn: "Comedy", LabelZh: "喜剧"},
	{ID: "1304", Slug: "education", LabelEn: "Education", LabelZh: "教育"},
	{ID: "1483", Slug: "fiction", LabelEn: "Fiction", LabelZh: "小说"},
	{ID: "1511", Slug: "government", LabelEn: "Government", LabelZh: "政府"},
	{ID: "1512", Slug: "health-fitness", LabelEn: "Health & Fitness", LabelZh: "健康与健身"},
	{ID: "1487", Slug: "history", LabelEn: "History", LabelZh: "历史"},
	{ID: "1305", Slug: "kids-family", LabelEn: "Kids & Family", LabelZh: "儿童与家庭"},
	{ID: "1502", Slug: "leisure", LabelEn: "Leisure", LabelZh: "休闲"},
	{ID: "1310", Slug: "music", LabelEn: "Music", LabelZh: "音乐"},
	{ID: "1489", Slug: "news", LabelEn: "News", LabelZh: "新闻"},
	{ID: "1314", Slug: "religion-spirituality", LabelEn: "Religion & Spirituality", LabelZh: "宗教与心灵"},
	{ID: "1533", Slug: "science", LabelEn: "Science", LabelZh: "科学"},
	{ID: "1324", Slug: "society-culture", LabelEn: "Society & Culture", LabelZh: "社会与文化"},
	{ID: "1545", Slug: "sports", LabelEn: "Sports", LabelZh: "体育"},
	{ID: "1318", Slug: "technology", LabelEn: "Technology", LabelZh: "科技"},
	{ID: "1488", Slug: "true-crime", LabelEn: "True Crime", LabelZh: "犯罪纪实"},
	{ID: "1309", Slug: "tv-film", LabelEn: "TV & Film", LabelZh: "电视与电影"},
}

func ResolveCategoryID(value string) (string, error) {
	if value = strings.TrimSpace(value); value == "" {
		return "", nil
	}
	for _, cat := range Categories {
		if cat.ID == value || strings.EqualFold(cat.Slug, value) {
			return cat.ID, nil
		}
	}
	return "", fmt.Errorf("radio:podcastInvalidCategory")
}

func NormalizeCountry(value, defaultCode string) (string, error) {
	value = firstNonEmpty(strings.TrimSpace(value), defaultCode, "US")
	if len(value) != 2 || !isASCIIAlpha(value) {
		return "", fmt.Errorf("radio:podcastInvalidCountry")
	}
	return strings.ToUpper(value), nil
}

func parseFlexJSON(b []byte) (str string, num int64) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return "", 0
	}
	if b[0] == '"' {
		var s string
		if json.Unmarshal(b, &s) == nil {
			s = strings.TrimSpace(s)
			if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
				return s, n
			}
			return s, 0
		}
		return "", 0
	}
	var n float64
	if json.Unmarshal(b, &n) == nil {
		iv := int64(n)
		if iv > 0 {
			return strconv.FormatInt(iv, 10), iv
		}
		return strconv.FormatInt(iv, 10), 0
	}
	return "", 0
}

type flexID string
type flexInt64 int64

func (f *flexID) UnmarshalJSON(b []byte) error {
	s, _ := parseFlexJSON(b)
	*f = flexID(s)
	return nil
}

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	_, n := parseFlexJSON(b)
	*f = flexInt64(n)
	return nil
}

type appleRow struct {
	WrapperType          string    `json:"wrapperType"`
	Kind                 string    `json:"kind"`
	CollectionID         flexID    `json:"collectionId"`
	CollectionName       string    `json:"collectionName"`
	ArtistID             flexID    `json:"artistId"`
	ArtistName           string    `json:"artistName"`
	ArtistViewURL        string    `json:"artistViewUrl"`
	FeedURL              string    `json:"feedUrl"`
	CollectionViewURL    string    `json:"collectionViewUrl"`
	ArtworkURL600        string    `json:"artworkUrl600"`
	ArtworkURL160        string    `json:"artworkUrl160"`
	ArtworkURL100        string    `json:"artworkUrl100"`
	PrimaryGenreName     string    `json:"primaryGenreName"`
	TrackID              flexID    `json:"trackId"`
	TrackName            string    `json:"trackName"`
	TrackCount           flexInt64 `json:"trackCount"`
	TrackViewURL         string    `json:"trackViewUrl"`
	TrackTimeMillis      flexInt64 `json:"trackTimeMillis"`
	EpisodeGUID          string    `json:"episodeGuid"`
	EpisodeURL           string    `json:"episodeUrl"`
	EpisodeContentType   string    `json:"episodeContentType"`
	EpisodeFileExtension string    `json:"episodeFileExtension"`
	Description          string    `json:"description"`
	ShortDescription     string    `json:"shortDescription"`
	ReleaseDate          string    `json:"releaseDate"`
}

func (r *appleRow) artwork(include160 bool) string {
	if include160 {
		return firstNonEmpty(strings.TrimSpace(r.ArtworkURL600), strings.TrimSpace(r.ArtworkURL160), strings.TrimSpace(r.ArtworkURL100))
	}
	return firstNonEmpty(strings.TrimSpace(r.ArtworkURL600), strings.TrimSpace(r.ArtworkURL100))
}

func (r *appleRow) rawDesc() string {
	return firstNonEmpty(strings.TrimSpace(r.Description), strings.TrimSpace(r.ShortDescription))
}

type appleChartResp struct {
	Feed *struct {
		Entry []struct {
			ID struct {
				Attributes struct {
					ID string `json:"im:id"`
				} `json:"attributes"`
			} `json:"id"`
			Name struct {
				Label string `json:"label"`
			} `json:"im:name"`
			Artist struct {
				Label string `json:"label"`
			} `json:"im:artist"`
			Summary struct {
				Label string `json:"label"`
			} `json:"summary"`
			Category struct {
				Attributes struct {
					Label string `json:"label"`
				} `json:"attributes"`
			} `json:"category"`
			Image []struct {
				Label string `json:"label"`
			} `json:"im:image"`
		} `json:"entry"`
	} `json:"feed"`
}

type cacheEntry[T any] struct {
	at   time.Time
	data T
}

type directoryCache struct {
	mu                                        sync.Mutex
	charts                                    map[string]cacheEntry[[]model.PodcastDirectoryItem]
	apple                                     map[string]cacheEntry[[]appleRow]
	chartRetryAt, appleRetryAt, appleRefillAt time.Time
	appleTokens                               float64
}

const (
	directoryCacheTTL      = 10 * time.Minute
	appleBucketBurst       = 2.0
	appleRefillRate        = 0.5
	maxAppleLookupEpisodes = 200
	maxChartItems          = 200
	defaultChartLimit      = 25
)

func newDirectoryCache() *directoryCache {
	return &directoryCache{
		charts:      make(map[string]cacheEntry[[]model.PodcastDirectoryItem]),
		apple:       make(map[string]cacheEntry[[]appleRow]),
		appleTokens: appleBucketBurst,
	}
}

func fetchDirectoryCached[T any](
	ctx context.Context, c *Client, key string, cacheMap *map[string]cacheEntry[T],
	maxEntries int, retryAt *time.Time, throttle bool, decode func([]byte) (T, error),
) (T, error) {
	var zero T
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	now, dc := time.Now(), c.dirCache
	dc.mu.Lock()
	if entry, ok := (*cacheMap)[key]; ok && now.Sub(entry.at) < directoryCacheTTL {
		dc.mu.Unlock()
		return entry.data, nil
	}
	if now.Before(*retryAt) {
		dc.mu.Unlock()
		return zero, ErrRateLimited
	}
	var wait time.Duration
	if throttle {
		if !dc.appleRefillAt.IsZero() {
			if elapsed := now.Sub(dc.appleRefillAt).Seconds(); elapsed > 0 {
				dc.appleTokens = min(appleBucketBurst, dc.appleTokens+elapsed*appleRefillRate)
			}
		}
		dc.appleRefillAt = now
		if dc.appleTokens < 1.0 {
			wait = time.Duration(((1.0 - dc.appleTokens) / appleRefillRate) * float64(time.Second))
		}
		dc.appleTokens -= 1.0
	}
	dc.mu.Unlock()

	if wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			dc.mu.Lock()
			dc.appleTokens = min(appleBucketBurst, dc.appleTokens+1.0)
			dc.mu.Unlock()
			return zero, ctx.Err()
		case <-timer.C:
		}
		dc.mu.Lock()
		limited := time.Now().Before(*retryAt)
		dc.mu.Unlock()
		if limited {
			return zero, ErrRateLimited
		}
	}

	resp, err := c.directoryGet(ctx, key)
	if err != nil {
		return zero, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		secs := parseRetryAfterSeconds(resp.Header.Get("Retry-After"), 60)
		resp.Body.Close()
		until := time.Now().Add(time.Duration(secs) * time.Second)
		dc.mu.Lock()
		if until.After(*retryAt) {
			*retryAt = until
		}
		dc.mu.Unlock()
		return zero, ErrRateLimited
	}
	data, err := readDirectoryBody(resp)
	if err != nil {
		return zero, err
	}
	val, err := decode(data)
	if err != nil {
		return zero, ErrDirectoryResponse
	}
	dc.mu.Lock()
	if len(*cacheMap) >= maxEntries {
		*cacheMap = make(map[string]cacheEntry[T])
	}
	(*cacheMap)[key] = cacheEntry[T]{at: time.Now(), data: val}
	dc.mu.Unlock()
	return val, nil
}

func (c *Client) appleJSON(ctx context.Context, endpoint string, params url.Values) ([]appleRow, error) {
	return fetchDirectoryCached(ctx, c, endpoint+"?"+params.Encode(), &c.dirCache.apple, 100, &c.dirCache.appleRetryAt, true, func(data []byte) ([]appleRow, error) {
		var payload struct {
			Results []appleRow `json:"results"`
		}
		if err := decodeJSON(data, &payload); err != nil || payload.Results == nil {
			return nil, ErrDirectoryResponse
		}
		return payload.Results, nil
	})
}

func (c *Client) appleSearch(ctx context.Context, query, entity, cc string, limit int) ([]appleRow, error) {
	return c.appleJSON(ctx, "search", url.Values{
		"term": {query}, "media": {"podcast"}, "entity": {entity}, "country": {cc}, "limit": {strconv.Itoa(limit)},
	})
}

func (c *Client) Search(ctx context.Context, query, country string, limit int, subscribed map[string]string) ([]model.PodcastDirectoryItem, error) {
	if query = strings.TrimSpace(query); query == "" {
		return []model.PodcastDirectoryItem{}, nil
	}
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 25
	}
	rows, err := c.appleSearch(ctx, query, "podcast", cc, limit)
	if err != nil {
		return nil, err
	}
	return parsePodcastShowRows(rows, expandSubscribedMap(subscribed)), nil
}

func (c *Client) SearchGrouped(ctx context.Context, query, country string, limit int, subscribed map[string]string) (model.PodcastSearchResult, error) {
	query = strings.TrimSpace(query)
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return model.PodcastSearchResult{}, err
	}
	if query == "" {
		return model.PodcastSearchResult{
			Query: query, Country: cc,
			TopResults: []model.PodcastTopResult{}, Shows: []model.PodcastDirectoryItem{},
			Channels: []model.PodcastDirectoryChannel{}, Episodes: []model.PodcastDirectoryEpisode{},
		}, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 25
	}
	var (
		showRows, epRows []appleRow
		showErr, epErr   error
		wg               sync.WaitGroup
	)
	wg.Go(func() { showRows, showErr = c.appleSearch(ctx, query, "podcast", cc, limit) })
	wg.Go(func() { epRows, epErr = c.appleSearch(ctx, query, "podcastEpisode", cc, limit) })
	wg.Wait()
	if ctx.Err() != nil {
		return model.PodcastSearchResult{}, ctx.Err()
	}

	expandedSub := expandSubscribedMap(subscribed)
	shows, episodes := []model.PodcastDirectoryItem{}, []model.PodcastDirectoryEpisode{}
	if showErr == nil {
		shows = parsePodcastShowRows(showRows, expandedSub)
	}
	if epErr == nil {
		episodes = parsePodcastEpisodeRows(epRows, expandedSub)
	}
	if len(shows) == 0 && len(episodes) == 0 && (showErr != nil || epErr != nil) {
		if errors.Is(showErr, ErrRateLimited) || errors.Is(epErr, ErrRateLimited) {
			return model.PodcastSearchResult{}, ErrRateLimited
		}
		if showErr != nil {
			return model.PodcastSearchResult{}, showErr
		}
		return model.PodcastSearchResult{}, epErr
	}
	var warnings []string
	if showErr != nil {
		warnings = append(warnings, "shows_unavailable")
	}
	if epErr != nil {
		warnings = append(warnings, "episodes_unavailable")
	}
	channels := buildChannels(shows, query)
	return model.PodcastSearchResult{
		Query: query, Country: cc, Warnings: warnings,
		TopResults: buildTopResults(query, shows, channels, episodes),
		Shows:      shows, Channels: channels, Episodes: episodes,
	}, nil
}

func (c *Client) LookupArtistShows(ctx context.Context, artistID, country string, limit int, subscribed map[string]string) ([]model.PodcastDirectoryItem, error) {
	if artistID = strings.TrimSpace(artistID); !isASCIIAllDigits(artistID) {
		return nil, ErrInvalidURL
	}
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := c.appleJSON(ctx, "lookup", url.Values{
		"id": {artistID}, "entity": {"podcast"}, "country": {cc}, "limit": {strconv.Itoa(limit)},
	})
	if err != nil {
		return nil, err
	}
	return parsePodcastShowRows(rows, expandSubscribedMap(subscribed)), nil
}

func ShouldFallbackToApple(ctx context.Context, err error) bool {
	return err != nil && (ctx == nil || ctx.Err() == nil) && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrRateLimited)
}

func (c *Client) FetchAppleOrRSS(ctx context.Context, appleURL string, maxEpisodes int, previewOnly bool) (*model.PodcastPreview, []string, error) {
	appleURL = strings.TrimSpace(appleURL)
	urls, derr := c.Discover(ctx, appleURL)
	if derr != nil {
		return nil, nil, derr
	}
	var (
		preview *model.PodcastPreview
		aliases []string
		err     error = ErrNoPublicFeed
	)
	if len(urls) > 0 {
		switch {
		case previewOnly:
			preview, _, err = c.FetchPreview(ctx, urls[0], maxEpisodes)
		case maxEpisodes > 0:
			preview, _, err = c.FetchBrowse(ctx, urls[0], maxEpisodes)
		default:
			preview, _, err = c.Fetch(ctx, urls[0], nil)
		}
		if err == nil && preview != nil {
			if canon := CanonicalApplePodcastURL(appleURL); canon != "" {
				aliases = append(aliases, canon)
			}
			aliases = append(aliases, appleURL, urls[0])
		}
	}
	if (err != nil || preview == nil) && ShouldFallbackToApple(ctx, err) {
		if ap, apAliases, aerr := c.FetchAppleShow(ctx, appleURL, maxEpisodes); aerr == nil && ap != nil {
			return ap, apAliases, nil
		} else if err == nil {
			err = aerr
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if preview == nil {
		return nil, nil, ErrInvalidFeed
	}
	return preview, aliases, nil
}

func (c *Client) RefreshFeed(ctx context.Context, feed model.PodcastFeed) (*model.PodcastPreview, bool, error) {
	if feed.PublicOnly {
		c = c.PublicClient()
	}
	appleURL := ""
	if IsApplePodcastURL(feed.URL) {
		appleURL = feed.URL
	} else {
		for _, alias := range feed.AliasURLs {
			if IsApplePodcastURL(alias) {
				appleURL = alias
				break
			}
		}
	}

	var (
		p      *model.PodcastPreview
		notMod bool
		err    error
		rssURL string
	)
	if IsApplePodcastURL(feed.URL) {
		if urls, derr := c.Discover(ctx, feed.URL); derr == nil && len(urls) > 0 {
			rssURL = urls[0]
			rssOld := feed
			rssOld.URL = rssURL
			p, notMod, err = c.Fetch(ctx, rssURL, &rssOld)
		} else if derr != nil {
			err = derr
		} else {
			err = ErrNoPublicFeed
		}
		if err == nil && notMod {
			return nil, true, nil
		}
		if err == nil && p != nil {
			aliases := []string{feed.URL}
			for _, u := range [2]string{p.Feed.URL, rssURL} {
				if u != "" && u != feed.URL && (len(aliases) == 1 || u != aliases[1]) {
					aliases = append(aliases, u)
				}
			}
			p.Feed.URL, p.Feed.AliasURLs = feed.URL, aliases
			return p, false, nil
		}
		if err == nil {
			err = ErrInvalidFeed
		}
	} else {
		p, notMod, err = c.Fetch(ctx, feed.URL, &feed)
		if !notMod && p == nil && err == nil {
			err = ErrInvalidFeed
		}
	}
	if !notMod && err != nil && appleURL != "" && ShouldFallbackToApple(ctx, err) {
		if ap, apAliases, aerr := c.FetchAppleShow(ctx, appleURL, maxAppleLookupEpisodes); aerr == nil && ap != nil {
			ap.Feed.URL, ap.Feed.ETag, ap.Feed.Modified, ap.Feed.AliasURLs = feed.URL, "", "", apAliases
			return ap, false, nil
		}
	}
	return p, notMod, err
}

func (c *Client) FetchAppleShow(ctx context.Context, appleURL string, maxEpisodes int) (*model.PodcastPreview, []string, error) {
	u, err := ValidateURL(appleURL, nil)
	if err != nil {
		return nil, nil, err
	}
	id, country := parseApplePodcastURL(u)
	if !IsApplePodcastURL(u.String()) || id == "" {
		return nil, nil, ErrNoPublicFeed
	}
	limit := maxEpisodes
	if limit <= 0 || limit > maxAppleLookupEpisodes {
		limit = maxAppleLookupEpisodes
	}
	params := url.Values{"id": {id}, "entity": {"podcastEpisode"}, "limit": {strconv.Itoa(limit)}}
	if country != "" {
		params.Set("country", country)
	}
	rows, err := c.appleJSON(ctx, "lookup", params)
	if err != nil {
		return nil, nil, err
	}

	canonicalURL := canonicalApplePodcastURL(id, country)
	feed := model.PodcastFeed{URL: canonicalURL, RefreshedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	var (
		trackCount int
		episodes   []model.PodcastEpisode
		aliases    []string
		seenAlias  = make(map[string]struct{}, 4)
		seenEp     = make(map[string]struct{}, len(rows))
	)
	addAlias := func(raw string) {
		if valid, verr := ValidateURL(raw, nil); verr == nil {
			if s := valid.String(); !hasKey(seenAlias, s) {
				seenAlias[s] = struct{}{}
				aliases = append(aliases, s)
			}
		}
	}
	addAlias(u.String())
	addAlias(canonicalURL)

	for i := range rows {
		r := &rows[i]
		wt, kind := strings.ToLower(strings.TrimSpace(r.WrapperType)), strings.ToLower(strings.TrimSpace(r.Kind))
		if wt == "track" || kind == "podcast" {
			feed.Title = firstNonEmpty(strings.TrimSpace(r.CollectionName), strings.TrimSpace(r.TrackName), feed.Title)
			feed.Author = firstNonEmpty(strings.TrimSpace(r.ArtistName), feed.Author)
			feed.Image = firstNonEmpty(r.artwork(false), feed.Image)
			if v := strings.TrimSpace(r.CollectionViewURL); v != "" {
				feed.Website = v
				addAlias(v)
			}
			addAlias(strings.TrimSpace(r.FeedURL))
			trackCount = max(trackCount, int(r.TrackCount))
			continue
		}
		if wt != "podcastepisode" && kind != "podcast-episode" {
			continue
		}
		validEpURL, verr := ValidateURL(strings.TrimSpace(r.EpisodeURL), nil)
		if verr != nil {
			continue
		}
		epURL := validEpURL.String()
		guid := strings.TrimSpace(r.EpisodeGUID)
		if guid == "" && r.TrackID != "" {
			guid = "apple:" + string(r.TrackID)
		}
		if key := firstNonEmpty(guid, epURL); hasKey(seenEp, key) {
			continue
		} else {
			seenEp[key] = struct{}{}
		}
		feed.Title = firstNonEmpty(feed.Title, strings.TrimSpace(r.CollectionName))
		feed.Image = firstNonEmpty(feed.Image, r.artwork(true))
		addAlias(strings.TrimSpace(r.FeedURL))
		if v := strings.TrimSpace(r.CollectionViewURL); v != "" {
			feed.Website = firstNonEmpty(feed.Website, v)
			addAlias(v)
		}
		episodes = append(episodes, model.PodcastEpisode{
			GUID: guid, Title: firstNonEmpty(strings.TrimSpace(r.TrackName), epURL),
			Published: strings.TrimSpace(r.ReleaseDate), Description: cleanMultilineText(r.rawDesc()),
			Website: strings.TrimSpace(r.TrackViewURL), URL: epURL,
			Mime:       inferAppleEpisodeMime(r.EpisodeContentType, r.EpisodeFileExtension),
			DurationMs: int64(r.TrackTimeMillis), SourceOrder: int64(len(episodes)),
		})
	}
	if feed.Title == "" || len(episodes) == 0 {
		return nil, nil, ErrNoPublicFeed
	}
	feed.Website = firstNonEmpty(feed.Website, canonicalURL)
	truncated := limit < maxAppleLookupEpisodes && (trackCount > len(episodes) || len(episodes) >= limit)
	episodesCap := 0
	if trackCount > maxAppleLookupEpisodes || (limit >= maxAppleLookupEpisodes && (trackCount > len(episodes) || len(episodes) >= maxAppleLookupEpisodes)) {
		episodesCap = maxAppleLookupEpisodes
	}
	return &model.PodcastPreview{
		Feed: feed, Episodes: episodes, EpisodesTruncated: truncated, EpisodesCap: episodesCap, SubscriptionURL: canonicalURL,
	}, aliases, nil
}

func inferAppleEpisodeMime(contentType, ext string) string {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case "m4a", "mp4":
		return "audio/mp4"
	case "mp3":
		return "audio/mpeg"
	case "ogg", "oga", "opus":
		return "audio/ogg"
	case "wav":
		return "audio/wav"
	case "flac":
		return "audio/flac"
	case "aac":
		return "audio/aac"
	}
	if ct := strings.ToLower(strings.TrimSpace(contentType)); strings.HasPrefix(ct, "audio/") {
		return ct
	}
	return "audio/mpeg"
}

func parsePodcastShowRows(rows []appleRow, subscribed map[string]string) []model.PodcastDirectoryItem {
	items := make([]model.PodcastDirectoryItem, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for i := range rows {
		r := &rows[i]
		name := strings.TrimSpace(r.CollectionName)
		if name == "" || strings.EqualFold(strings.TrimSpace(r.WrapperType), "artist") {
			continue
		}
		cid, feedURL := string(r.CollectionID), strings.TrimSpace(r.FeedURL)
		if key := firstNonEmpty(cid, feedURL, strings.ToLower(name)); hasKey(seen, key) {
			continue
		} else {
			seen[key] = struct{}{}
		}
		viewURL := strings.TrimSpace(r.CollectionViewURL)
		items = append(items, model.PodcastDirectoryItem{
			CollectionID: cid, CollectionName: name, ArtistID: string(r.ArtistID),
			ArtistName: strings.TrimSpace(r.ArtistName), ArtistViewURL: strings.TrimSpace(r.ArtistViewURL),
			FeedURL: feedURL, CollectionViewURL: viewURL, ArtworkURL: r.artwork(false),
			PrimaryGenreName: strings.TrimSpace(r.PrimaryGenreName),
			LocalFeedID:      lookupSubscribed(feedURL, viewURL, subscribed),
		})
	}
	return items
}

func parsePodcastEpisodeRows(rows []appleRow, subscribed map[string]string) []model.PodcastDirectoryEpisode {
	items := make([]model.PodcastDirectoryEpisode, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for i := range rows {
		r := &rows[i]
		title := strings.TrimSpace(r.TrackName)
		if title == "" {
			continue
		}
		tid, cid, epURL := string(r.TrackID), string(r.CollectionID), strings.TrimSpace(r.EpisodeURL)
		if key := firstNonEmpty(tid, epURL, cid+":"+strings.ToLower(title)); hasKey(seen, key) {
			continue
		} else {
			seen[key] = struct{}{}
		}
		feedURL, viewURL := strings.TrimSpace(r.FeedURL), strings.TrimSpace(r.CollectionViewURL)
		items = append(items, model.PodcastDirectoryEpisode{
			TrackID: tid, TrackName: title, EpisodeGUID: strings.TrimSpace(r.EpisodeGUID),
			CollectionID: cid, CollectionName: strings.TrimSpace(r.CollectionName),
			FeedURL: feedURL, CollectionViewURL: viewURL, TrackViewURL: strings.TrimSpace(r.TrackViewURL), EpisodeURL: epURL,
			ArtworkURL: r.artwork(true), Description: truncateRunes(htmlToPlain(r.rawDesc()), 4000),
			Published: strings.TrimSpace(r.ReleaseDate), DurationMs: int64(r.TrackTimeMillis),
			LocalFeedID: lookupSubscribed(feedURL, viewURL, subscribed),
		})
	}
	return items
}

func buildChannels(shows []model.PodcastDirectoryItem, query string) []model.PodcastDirectoryChannel {
	if len(shows) == 0 {
		return []model.PodcastDirectoryChannel{}
	}
	normQuery := strings.ToLower(strings.TrimSpace(query))
	queryTokens := strings.Fields(normQuery)
	nameToArtistID := make(map[string]string, len(shows))
	for _, s := range shows {
		if normName := strings.ToLower(strings.TrimSpace(s.ArtistName)); normName != "" && s.ArtistID != "" && nameToArtistID[normName] == "" {
			nameToArtistID[normName] = s.ArtistID
		}
	}

	type channelAgg struct {
		channel           model.PodcastDirectoryChannel
		firstIdx, score   int
		artSeen, showSeen map[string]struct{}
	}
	byKey := make(map[string]*channelAgg)
	var order []*channelAgg
	for idx, s := range shows {
		artistName := strings.TrimSpace(s.ArtistName)
		if artistName == "" {
			continue
		}
		normName := strings.ToLower(artistName)
		artistID := firstNonEmpty(s.ArtistID, nameToArtistID[normName])
		key := "name:" + normName
		if artistID != "" {
			key = "id:" + artistID
		}
		agg := byKey[key]
		if agg == nil {
			agg = &channelAgg{
				channel: model.PodcastDirectoryChannel{
					ID: key, ArtistID: artistID, Name: artistName, ViewURL: s.ArtistViewURL,
					Artworks: []string{}, Shows: []model.PodcastDirectoryItem{},
				},
				firstIdx: idx, artSeen: make(map[string]struct{}), showSeen: make(map[string]struct{}),
			}
			byKey[key] = agg
			order = append(order, agg)
		} else {
			agg.channel.ViewURL = firstNonEmpty(agg.channel.ViewURL, s.ArtistViewURL)
		}
		if showKey := firstNonEmpty(s.CollectionID, s.FeedURL, strings.ToLower(s.CollectionName)); hasKey(agg.showSeen, showKey) {
			continue
		} else {
			agg.showSeen[showKey] = struct{}{}
		}
		agg.channel.Shows = append(agg.channel.Shows, s)
		agg.channel.ShowCount = len(agg.channel.Shows)
		if s.ArtworkURL != "" && len(agg.channel.Artworks) < 4 && !hasKey(agg.artSeen, s.ArtworkURL) {
			agg.artSeen[s.ArtworkURL] = struct{}{}
			agg.channel.Artworks = append(agg.channel.Artworks, s.ArtworkURL)
			agg.channel.ArtworkURL = firstNonEmpty(agg.channel.ArtworkURL, s.ArtworkURL)
		}
	}

	qualified := order[:0]
	for _, agg := range order {
		ch := agg.channel
		agg.score = matchScoreTokens(ch.Name, normQuery, queryTokens)
		strong := normQuery != "" && agg.score >= 50 &&
			(len(ch.Shows) == 0 || !strings.EqualFold(strings.TrimSpace(ch.Name), strings.TrimSpace(ch.Shows[0].CollectionName)))
		if ch.ArtistID != "" || ch.ShowCount >= 2 || strong {
			qualified = append(qualified, agg)
		}
	}
	sort.SliceStable(qualified, func(i, j int) bool {
		a, b := qualified[i], qualified[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if a.channel.ShowCount != b.channel.ShowCount {
			return a.channel.ShowCount > b.channel.ShowCount
		}
		if (a.channel.ArtistID != "") != (b.channel.ArtistID != "") {
			return a.channel.ArtistID != ""
		}
		return a.firstIdx < b.firstIdx
	})
	if len(qualified) > 12 {
		qualified = qualified[:12]
	}
	out := make([]model.PodcastDirectoryChannel, len(qualified))
	for i, agg := range qualified {
		out[i] = agg.channel
	}
	return out
}

func buildTopResults(query string, shows []model.PodcastDirectoryItem, channels []model.PodcastDirectoryChannel, episodes []model.PodcastDirectoryEpisode) []model.PodcastTopResult {
	normQuery := strings.ToLower(strings.TrimSpace(query))
	tokens := strings.Fields(normQuery)
	type candidate struct {
		item                     model.PodcastTopResult
		score, kindRank, origIdx int
	}
	candidates := make([]candidate, 0, 12)
	for i := range min(len(shows), 4) {
		s := shows[i]
		score := matchScoreTokens(s.CollectionName, normQuery, tokens) + matchScoreTokens(s.ArtistName, normQuery, tokens)/3 + max(0, 28-i*6)
		candidates = append(candidates, candidate{model.PodcastTopResult{Kind: "show", Show: &s}, score, 0, i})
	}
	for i := range min(len(channels), 2) {
		ch := channels[i]
		ch.Artworks, ch.Shows = append([]string(nil), ch.Artworks...), append([]model.PodcastDirectoryItem(nil), ch.Shows...)
		if nameScore := matchScoreTokens(ch.Name, normQuery, tokens); nameScore >= 35 || ch.ShowCount >= 2 {
			candidates = append(candidates, candidate{model.PodcastTopResult{Kind: "channel", Channel: &ch}, nameScore + min(ch.ShowCount*4, 16) + 12, 1, i})
		}
	}
	for i := range min(len(episodes), 4) {
		ep := episodes[i]
		score := matchScoreTokens(ep.TrackName, normQuery, tokens) + matchScoreTokens(ep.CollectionName, normQuery, tokens)/4 + max(0, 22-i*5)
		candidates = append(candidates, candidate{model.PodcastTopResult{Kind: "episode", Episode: &ep}, score, 2, i})
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if candidates[i].kindRank != candidates[j].kindRank {
			return candidates[i].kindRank < candidates[j].kindRank
		}
		return candidates[i].origIdx < candidates[j].origIdx
	})
	const maxTop = 6
	caps := [3]int{3, 2, 2}
	var counts [3]int
	picked := make([]bool, len(candidates))
	out := make([]model.PodcastTopResult, 0, maxTop)
	for i, c := range candidates {
		if len(out) < maxTop && counts[c.kindRank] < caps[c.kindRank] {
			picked[i] = true
			counts[c.kindRank]++
			out = append(out, c.item)
		}
	}
	for i, c := range candidates {
		if len(out) < maxTop && !picked[i] {
			out = append(out, c.item)
		}
	}
	return out
}

func matchScoreTokens(text, normQuery string, tokens []string) int {
	if normQuery == "" {
		return 0
	}
	normText := strings.ToLower(strings.TrimSpace(text))
	switch {
	case normText == "":
		return 0
	case normText == normQuery:
		return 100
	case strings.HasPrefix(normText, normQuery):
		return 75
	case strings.Contains(normText, normQuery):
		return 50
	case len(tokens) > 1:
		matched := 0
		for _, tok := range tokens {
			if strings.Contains(normText, tok) {
				matched++
			}
		}
		if matched == len(tokens) {
			return 35
		}
		if matched > 0 {
			return 15
		}
	}
	return 0
}

func (c *Client) Charts(ctx context.Context, country, category string, limit int, random bool, subscribed map[string]string) (model.PodcastChartResult, error) {
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	genreID, err := ResolveCategoryID(category)
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	if limit <= 0 || limit > maxChartItems {
		limit = defaultChartLimit
	}
	genrePart := ""
	if genreID != "" {
		genrePart = "/genre=" + genreID
	}
	chartPath := fmt.Sprintf("%s/rss/toppodcasts/limit=%d%s/json", strings.ToLower(cc), maxChartItems, genrePart)
	rows, err := fetchDirectoryCached(ctx, c, chartPath, &c.dirCache.charts, 32, &c.dirCache.chartRetryAt, false, func(data []byte) ([]model.PodcastDirectoryItem, error) {
		return parseChartJSON(data, cc)
	})
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	out := append([]model.PodcastDirectoryItem(nil), rows...)
	if random {
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	}
	if len(out) > limit {
		out = out[:limit]
	}
	AnnotateDirectoryItems(out, subscribed)
	return model.PodcastChartResult{Items: out, Country: cc, Category: genreID, Random: random}, nil
}

func parseChartJSON(data []byte, country string) ([]model.PodcastDirectoryItem, error) {
	var resp appleChartResp
	if err := decodeJSON(data, &resp); err != nil || resp.Feed == nil {
		return nil, ErrInvalidFeed
	}
	entries := resp.Feed.Entry
	if len(entries) == 0 {
		return []model.PodcastDirectoryItem{}, nil
	}
	ccLower := strings.ToLower(country)
	seen := make(map[string]struct{}, min(len(entries), maxChartItems))
	out := make([]model.PodcastDirectoryItem, 0, min(len(entries), maxChartItems))
	for i, e := range entries {
		if i >= maxChartItems {
			break
		}
		id, title := strings.TrimSpace(e.ID.Attributes.ID), strings.TrimSpace(e.Name.Label)
		if !isASCIIAllDigits(id) || title == "" || hasKey(seen, id) {
			continue
		}
		seen[id] = struct{}{}
		artwork := ""
		for j := len(e.Image) - 1; j >= 0; j-- {
			if u := strings.TrimSpace(e.Image[j].Label); u != "" {
				artwork = u
				break
			}
		}
		out = append(out, model.PodcastDirectoryItem{
			CollectionID: id, CollectionName: title, ArtistName: strings.TrimSpace(e.Artist.Label),
			CollectionViewURL: "https://podcasts.apple.com/" + ccLower + "/podcast/id" + id,
			ArtworkURL:        artwork, Description: strings.TrimSpace(e.Summary.Label),
			PrimaryGenreName: strings.TrimSpace(e.Category.Attributes.Label), ChartRank: i + 1,
		})
	}
	if len(out) == 0 {
		return nil, ErrInvalidFeed
	}
	return out, nil
}

func AnnotateDirectoryItems(items []model.PodcastDirectoryItem, subscribed map[string]string) {
	index := expandSubscribedMap(subscribed)
	for i := range items {
		items[i].LocalFeedID = lookupSubscribed(items[i].FeedURL, items[i].CollectionViewURL, index)
	}
}

func AnnotateSearchResult(res *model.PodcastSearchResult, subscribed map[string]string) {
	if res == nil {
		return
	}
	index := expandSubscribedMap(subscribed)
	annotateShows := func(shows []model.PodcastDirectoryItem) {
		for i := range shows {
			shows[i].LocalFeedID = lookupSubscribed(shows[i].FeedURL, shows[i].CollectionViewURL, index)
		}
	}
	annotateShows(res.Shows)
	for i := range res.Channels {
		annotateShows(res.Channels[i].Shows)
	}
	for i := range res.Episodes {
		res.Episodes[i].LocalFeedID = lookupSubscribed(res.Episodes[i].FeedURL, res.Episodes[i].CollectionViewURL, index)
	}
	for i := range res.TopResults {
		if s := res.TopResults[i].Show; s != nil {
			s.LocalFeedID = lookupSubscribed(s.FeedURL, s.CollectionViewURL, index)
		}
		if ch := res.TopResults[i].Channel; ch != nil {
			annotateShows(ch.Shows)
		}
		if ep := res.TopResults[i].Episode; ep != nil {
			ep.LocalFeedID = lookupSubscribed(ep.FeedURL, ep.CollectionViewURL, index)
		}
	}
}

func expandSubscribedMap(subscribed map[string]string) map[string]string {
	if len(subscribed) == 0 {
		return subscribed
	}
	out := make(map[string]string, len(subscribed)*2)
	for u, id := range subscribed {
		out[u] = id
		if key := ApplePodcastIDKey(u); key != "" && out[key] == "" {
			out[key] = id
		}
	}
	return out
}

func lookupSubscribed(feedURL, collectionViewURL string, subscribed map[string]string) string {
	if len(subscribed) == 0 {
		return ""
	}
	for _, u := range [2]string{feedURL, collectionViewURL} {
		if u == "" {
			continue
		}
		if id := subscribed[u]; id != "" {
			return id
		}
		if key := ApplePodcastIDKey(u); key != "" {
			if id := subscribed[key]; id != "" {
				return id
			}
		}
	}
	return ""
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if runes := []rune(s); len(runes) > maxRunes {
		return strings.TrimSpace(string(runes[:maxRunes])) + "…"
	}
	return s
}

func parseRetryAfterSeconds(header string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && n > 0 {
		return min(3600, max(1, n))
	}
	return fallback
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
