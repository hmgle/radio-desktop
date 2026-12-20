package podcast

import (
	"context"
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

// ResolveCategoryID accepts either a numeric Apple genre ID or a category slug.
func ResolveCategoryID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	for _, cat := range Categories {
		if cat.ID == value || strings.EqualFold(cat.Slug, value) {
			return cat.ID, nil
		}
	}
	return "", fmt.Errorf("radio:podcastInvalidCategory")
}

// NormalizeCountry validates a 2-letter ISO region code or returns defaultCode.
func NormalizeCountry(value, defaultCode string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		value = defaultCode
	}
	if value == "" {
		value = "US"
	}
	if len(value) != 2 || !isASCIIAlpha(value) {
		return "", fmt.Errorf("radio:podcastInvalidCountry")
	}
	return strings.ToUpper(value), nil
}

type cacheEntry[T any] struct {
	at   time.Time
	data T
}

type directoryCache struct {
	mu            sync.Mutex
	charts        map[string]cacheEntry[[]model.PodcastDirectoryItem]
	chartRetryAt  time.Time
	apple         map[string]cacheEntry[[]map[string]any]
	appleTokens   float64
	appleRefillAt time.Time
	appleRetryAt  time.Time
}

const (
	directoryCacheTTL = 10 * time.Minute
	appleBucketBurst  = 2.0 // allow parallel shows + episodes queries for one user search
	appleRefillRate   = 0.5 // 1 token per 2 seconds sustained (~30/min ceiling)
)

func newDirectoryCache() *directoryCache {
	return &directoryCache{
		charts:      make(map[string]cacheEntry[[]model.PodcastDirectoryItem]),
		apple:       make(map[string]cacheEntry[[]map[string]any]),
		appleTokens: appleBucketBurst,
	}
}

func (c *Client) appleJSON(ctx context.Context, endpoint string, params url.Values) ([]map[string]any, error) {
	key := endpoint + "?" + params.Encode()
	now := time.Now()

	c.dirCache.mu.Lock()
	if entry, ok := c.dirCache.apple[key]; ok && now.Sub(entry.at) < directoryCacheTTL {
		rows := entry.data
		c.dirCache.mu.Unlock()
		return rows, nil
	}
	if now.Before(c.dirCache.appleRetryAt) {
		c.dirCache.mu.Unlock()
		return nil, ErrRateLimited
	}
	if !c.dirCache.appleRefillAt.IsZero() {
		elapsed := now.Sub(c.dirCache.appleRefillAt).Seconds()
		if elapsed > 0 {
			c.dirCache.appleTokens = min(appleBucketBurst, c.dirCache.appleTokens+elapsed*appleRefillRate)
		}
	}
	c.dirCache.appleRefillAt = now
	var wait time.Duration
	if c.dirCache.appleTokens >= 1.0 {
		c.dirCache.appleTokens -= 1.0
	} else {
		need := 1.0 - c.dirCache.appleTokens
		wait = time.Duration((need / appleRefillRate) * float64(time.Second))
		c.dirCache.appleTokens -= 1.0 // reserve next slot for concurrent callers
	}
	c.dirCache.mu.Unlock()

	if wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			c.dirCache.mu.Lock()
			c.dirCache.appleTokens = min(appleBucketBurst, c.dirCache.appleTokens+1.0)
			c.dirCache.mu.Unlock()
			return nil, ctx.Err()
		case <-timer.C:
		}
		c.dirCache.mu.Lock()
		if time.Now().Before(c.dirCache.appleRetryAt) {
			c.dirCache.mu.Unlock()
			return nil, ErrRateLimited
		}
		c.dirCache.mu.Unlock()
	}

	reqURL := strings.TrimRight(c.appleBase, "/") + "/" + endpoint + "?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		secs := parseRetryAfterSeconds(resp.Header.Get("Retry-After"), 60)
		resp.Body.Close()
		retryAt := time.Now().Add(time.Duration(secs) * time.Second)
		c.dirCache.mu.Lock()
		if retryAt.After(c.dirCache.appleRetryAt) {
			c.dirCache.appleRetryAt = retryAt
		}
		c.dirCache.mu.Unlock()
		return nil, ErrRateLimited
	}
	data, err := readBoundedBody(resp, maxFeedBytes)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Results []map[string]any `json:"results"`
	}
	if err := decodeJSON(data, &payload); err != nil {
		return nil, err
	}
	c.dirCache.mu.Lock()
	if len(c.dirCache.apple) >= 100 {
		c.dirCache.apple = make(map[string]cacheEntry[[]map[string]any])
	}
	c.dirCache.apple[key] = cacheEntry[[]map[string]any]{at: time.Now(), data: payload.Results}
	c.dirCache.mu.Unlock()
	return payload.Results, nil
}

// Search queries the Apple Podcasts Search API for shows.
func (c *Client) Search(ctx context.Context, query, country string, limit int, subscribed map[string]string) ([]model.PodcastDirectoryItem, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return []model.PodcastDirectoryItem{}, nil
	}
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 25
	}
	params := url.Values{
		"term":    {query},
		"media":   {"podcast"},
		"entity":  {"podcast"},
		"country": {cc},
		"limit":   {strconv.Itoa(limit)},
	}
	rows, err := c.appleJSON(ctx, "search", params)
	if err != nil {
		return nil, err
	}
	return parsePodcastShowRows(rows, expandSubscribedMap(subscribed)), nil
}

// SearchGrouped queries Apple Podcasts for shows and episodes in parallel,
// aggregates publisher/network channels from show results, and ranks a blended
// Top Results shelf mirroring Apple Podcasts search sections.
func (c *Client) SearchGrouped(ctx context.Context, query, country string, limit int, subscribed map[string]string) (model.PodcastSearchResult, error) {
	query = strings.TrimSpace(query)
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return model.PodcastSearchResult{}, err
	}
	empty := model.PodcastSearchResult{
		Query:      query,
		Country:    cc,
		TopResults: []model.PodcastTopResult{},
		Shows:      []model.PodcastDirectoryItem{},
		Channels:   []model.PodcastDirectoryChannel{},
		Episodes:   []model.PodcastDirectoryEpisode{},
	}
	if query == "" {
		return empty, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 25
	}

	showParams := url.Values{
		"term":    {query},
		"media":   {"podcast"},
		"entity":  {"podcast"},
		"country": {cc},
		"limit":   {strconv.Itoa(limit)},
	}
	epParams := url.Values{
		"term":    {query},
		"media":   {"podcast"},
		"entity":  {"podcastEpisode"},
		"country": {cc},
		"limit":   {strconv.Itoa(limit)},
	}

	var (
		showRows []map[string]any
		epRows   []map[string]any
		showErr  error
		epErr    error
		wg       sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		showRows, showErr = c.appleJSON(ctx, "search", showParams)
	}()
	go func() {
		defer wg.Done()
		epRows, epErr = c.appleJSON(ctx, "search", epParams)
	}()
	wg.Wait()

	if ctx.Err() != nil {
		return model.PodcastSearchResult{}, ctx.Err()
	}

	shows := []model.PodcastDirectoryItem{}
	expandedSub := expandSubscribedMap(subscribed)
	if showErr == nil {
		shows = parsePodcastShowRows(showRows, expandedSub)
	}
	episodes := []model.PodcastDirectoryEpisode{}
	if epErr == nil {
		episodes = parsePodcastEpisodeRows(epRows, expandedSub)
	}
	// Only degrade gracefully when at least one displayable result was returned;
	// if one side failed and the other returned nothing, surface the actual error.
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
	topResults := buildTopResults(query, shows, channels, episodes)

	return model.PodcastSearchResult{
		Query:      query,
		Country:    cc,
		TopResults: topResults, Warnings: warnings,
		Shows:    shows,
		Channels: channels,
		Episodes: episodes,
	}, nil
}

// LookupArtistShows fetches public podcast shows published by an Apple artistId.
func (c *Client) LookupArtistShows(ctx context.Context, artistID, country string, limit int, subscribed map[string]string) ([]model.PodcastDirectoryItem, error) {
	artistID = strings.TrimSpace(artistID)
	if artistID == "" || !isASCIIAllDigits(artistID) {
		return nil, ErrInvalidURL
	}
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	params := url.Values{
		"id":      {artistID},
		"entity":  {"podcast"},
		"country": {cc},
		"limit":   {strconv.Itoa(limit)},
	}
	rows, err := c.appleJSON(ctx, "lookup", params)
	if err != nil {
		return nil, err
	}
	return parsePodcastShowRows(rows, expandSubscribedMap(subscribed)), nil
}

const maxAppleLookupEpisodes = 200

// ShouldFallbackToApple reports whether a direct RSS error warrants falling
// back to Apple Podcasts' public Lookup API. Caller cancellation or caller
// deadline expiration suppresses fallback, whereas a per-request HTTP timeout
// while ctx is still live allows falling back to Apple Lookup.
func ShouldFallbackToApple(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	return !errors.Is(err, context.Canceled) &&
		!errors.Is(err, ErrRateLimited)
}

// FetchAppleOrRSS resolves an Apple Podcasts URL by trying its discovered RSS
// feed first and falling back to Apple Podcasts' public Lookup API when the
// RSS feed is missing or inaccessible. When previewOnly is true, uses
// lightweight preview parsing; otherwise uses FetchBrowse (when maxEpisodes > 0)
// or full Fetch (when maxEpisodes <= 0).
func (c *Client) FetchAppleOrRSS(ctx context.Context, appleURL string, maxEpisodes int, previewOnly bool) (*model.PodcastPreview, []string, error) {
	appleURL = strings.TrimSpace(appleURL)
	urls, derr := c.Discover(ctx, appleURL)
	if derr != nil {
		return nil, nil, derr
	}
	var (
		preview *model.PodcastPreview
		aliases []string
		err     error
	)
	if len(urls) > 0 {
		if previewOnly {
			preview, _, err = c.FetchPreview(ctx, urls[0], maxEpisodes)
		} else if maxEpisodes > 0 {
			preview, _, err = c.FetchBrowse(ctx, urls[0], maxEpisodes)
		} else {
			preview, _, err = c.Fetch(ctx, urls[0], nil)
		}
		if err == nil && preview != nil {
			if u, uerr := ValidateURL(appleURL, nil); uerr == nil {
				if id, cc := parseApplePodcastURL(u); id != "" {
					aliases = append(aliases, canonicalApplePodcastURL(id, cc))
				}
			}
			aliases = append(aliases, appleURL, urls[0])
		}
	} else {
		err = ErrNoPublicFeed
	}
	if (err != nil || preview == nil) && ShouldFallbackToApple(ctx, err) {
		if ap, apAliases, aerr := c.FetchAppleShow(ctx, appleURL, maxEpisodes); aerr == nil && ap != nil {
			preview, aliases, err = ap, apAliases, nil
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

// RefreshFeed refreshes a subscribed feed, preserving Apple Podcasts fallback
// capability when a feed is anchored on an Apple URL or has an Apple alias.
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

	if IsApplePodcastURL(feed.URL) {
		var (
			p      *model.PodcastPreview
			notMod bool
			err    error
			rssURL string
		)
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
		if err == nil {
			if notMod {
				return nil, true, nil
			}
			if p != nil {
				// Keep the canonical Apple URL on feed.URL so temporary RSS recovery
				// never forfeits Apple Lookup fallback if RSS becomes blocked again.
				aliases := []string{feed.URL}
				if p.Feed.URL != "" && p.Feed.URL != feed.URL {
					aliases = append(aliases, p.Feed.URL)
				}
				if rssURL != "" && rssURL != feed.URL && rssURL != p.Feed.URL {
					aliases = append(aliases, rssURL)
				}
				p.Feed.URL = feed.URL
				p.Feed.AliasURLs = aliases
				return p, false, nil
			}
			err = ErrInvalidFeed
		}
		if ShouldFallbackToApple(ctx, err) {
			if ap, apAliases, aerr := c.FetchAppleShow(ctx, feed.URL, maxAppleLookupEpisodes); aerr == nil && ap != nil {
				ap.Feed.URL = feed.URL
				ap.Feed.ETag = ""
				ap.Feed.Modified = ""
				ap.Feed.AliasURLs = apAliases
				return ap, false, nil
			}
		}
		return p, notMod, err
	}

	p, notMod, err := c.Fetch(ctx, feed.URL, &feed)
	if !notMod && p == nil && err == nil {
		err = ErrInvalidFeed
	}
	if !notMod && err != nil && appleURL != "" && ShouldFallbackToApple(ctx, err) {
		if ap, apAliases, aerr := c.FetchAppleShow(ctx, appleURL, maxAppleLookupEpisodes); aerr == nil && ap != nil {
			ap.Feed.URL = feed.URL
			ap.Feed.ETag = ""
			ap.Feed.Modified = ""
			ap.Feed.AliasURLs = apAliases
			return ap, false, nil
		}
	}
	return p, notMod, err
}

// FetchAppleShow queries Apple Podcasts' public Lookup API for a show's
// metadata and playable episodes. It serves as an official directory fallback
// when a show's direct RSS feed URL is unavailable or access-restricted.
// Returns the constructed preview and any extra alias URLs (e.g. upstream RSS
// feedUrl and Apple collectionViewUrl) associated with the show.
func (c *Client) FetchAppleShow(ctx context.Context, appleURL string, maxEpisodes int) (*model.PodcastPreview, []string, error) {
	u, err := ValidateURL(appleURL, nil)
	if err != nil {
		return nil, nil, err
	}
	if !IsApplePodcastURL(u.String()) {
		return nil, nil, ErrNoPublicFeed
	}
	id, country := parseApplePodcastURL(u)
	if id == "" {
		return nil, nil, ErrNoPublicFeed
	}
	limit := maxEpisodes
	if limit <= 0 || limit > maxAppleLookupEpisodes {
		limit = maxAppleLookupEpisodes
	}
	params := url.Values{
		"id":     {id},
		"entity": {"podcastEpisode"},
		"limit":  {strconv.Itoa(limit)},
	}
	if country != "" {
		params.Set("country", country)
	}
	rows, err := c.appleJSON(ctx, "lookup", params)
	if err != nil {
		return nil, nil, err
	}

	canonicalURL := canonicalApplePodcastURL(id, country)
	feed := model.PodcastFeed{
		URL:         canonicalURL,
		RefreshedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	var (
		trackCount int
		episodes   []model.PodcastEpisode
		aliases    []string
		seenAlias  = make(map[string]struct{})
		seenEp     = make(map[string]struct{})
	)
	addAlias := func(raw string) {
		if valid, verr := ValidateURL(raw, nil); verr == nil {
			s := valid.String()
			if _, dup := seenAlias[s]; !dup {
				seenAlias[s] = struct{}{}
				aliases = append(aliases, s)
			}
		}
	}
	addAlias(u.String())
	addAlias(canonicalURL)

	for _, row := range rows {
		wt := strings.ToLower(jsonString(row["wrapperType"]))
		kind := strings.ToLower(jsonString(row["kind"]))
		if wt == "track" || kind == "podcast" {
			if t := firstNonEmpty(jsonString(row["collectionName"]), jsonString(row["trackName"])); t != "" {
				feed.Title = t
			}
			if a := jsonString(row["artistName"]); a != "" {
				feed.Author = a
			}
			if img := firstNonEmpty(jsonString(row["artworkUrl600"]), jsonString(row["artworkUrl100"])); img != "" {
				feed.Image = img
			}
			if viewURL := jsonString(row["collectionViewUrl"]); viewURL != "" {
				feed.Website = viewURL
				addAlias(viewURL)
			}
			if feedURL := jsonString(row["feedUrl"]); feedURL != "" {
				addAlias(feedURL)
			}
			if tc := int(jsonInt64(row["trackCount"])); tc > trackCount {
				trackCount = tc
			}
			continue
		}
		if wt != "podcastepisode" && kind != "podcast-episode" {
			continue
		}
		rawEpURL := jsonString(row["episodeUrl"])
		validEpURL, verr := ValidateURL(rawEpURL, nil)
		if verr != nil {
			continue
		}
		epURL := validEpURL.String()
		guid := jsonString(row["episodeGuid"])
		tid := jsonStringID(row["trackId"])
		if guid == "" && tid != "" {
			guid = "apple:" + tid
		}
		dedupeKey := firstNonEmpty(guid, epURL)
		if _, dup := seenEp[dedupeKey]; dup {
			continue
		}
		seenEp[dedupeKey] = struct{}{}

		if feed.Title == "" {
			feed.Title = jsonString(row["collectionName"])
		}
		if feed.Image == "" {
			feed.Image = firstNonEmpty(jsonString(row["artworkUrl600"]), jsonString(row["artworkUrl160"]), jsonString(row["artworkUrl100"]))
		}
		if feedURL := jsonString(row["feedUrl"]); feedURL != "" {
			addAlias(feedURL)
		}
		if viewURL := jsonString(row["collectionViewUrl"]); viewURL != "" {
			if feed.Website == "" {
				feed.Website = viewURL
			}
			addAlias(viewURL)
		}

		title := firstNonEmpty(jsonString(row["trackName"]), epURL)
		rawDesc := firstNonEmpty(jsonString(row["description"]), jsonString(row["shortDescription"]))
		desc := cleanMultilineText(rawDesc)
		ep := model.PodcastEpisode{
			GUID:        guid,
			Title:       title,
			Published:   jsonString(row["releaseDate"]),
			Description: desc,
			Website:     jsonString(row["trackViewUrl"]),
			URL:         epURL,
			Mime:        inferAppleEpisodeMime(jsonString(row["episodeContentType"]), jsonString(row["episodeFileExtension"])),
			DurationMs:  jsonInt64(row["trackTimeMillis"]),
			SourceOrder: int64(len(episodes)),
		}
		episodes = append(episodes, ep)
	}

	if feed.Title == "" || len(episodes) == 0 {
		return nil, nil, ErrNoPublicFeed
	}
	if feed.Website == "" {
		feed.Website = canonicalURL
	}
	truncated := limit < maxAppleLookupEpisodes && (trackCount > len(episodes) || len(episodes) >= limit)
	episodesCap := 0
	if trackCount > maxAppleLookupEpisodes || (limit >= maxAppleLookupEpisodes && (trackCount > len(episodes) || len(episodes) >= maxAppleLookupEpisodes)) {
		episodesCap = maxAppleLookupEpisodes
	}
	return &model.PodcastPreview{
		Feed:              feed,
		Episodes:          episodes,
		EpisodesTruncated: truncated,
		EpisodesCap:       episodesCap,
		SubscriptionURL:   canonicalURL,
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
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if strings.HasPrefix(ct, "audio/") {
		return ct
	}
	return "audio/mpeg"
}

func parsePodcastShowRows(rows []map[string]any, subscribed map[string]string) []model.PodcastDirectoryItem {
	items := make([]model.PodcastDirectoryItem, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if strings.EqualFold(jsonString(row["wrapperType"]), "artist") {
			continue
		}
		name := jsonString(row["collectionName"])
		if name == "" {
			continue
		}
		cid := jsonStringID(row["collectionId"])
		feedURL := jsonString(row["feedUrl"])
		dedupeKey := firstNonEmpty(cid, feedURL, strings.ToLower(name))
		if _, dup := seen[dedupeKey]; dup {
			continue
		}
		seen[dedupeKey] = struct{}{}
		item := model.PodcastDirectoryItem{
			CollectionID:      cid,
			CollectionName:    name,
			ArtistID:          jsonStringID(row["artistId"]),
			ArtistName:        jsonString(row["artistName"]),
			ArtistViewURL:     jsonString(row["artistViewUrl"]),
			FeedURL:           feedURL,
			CollectionViewURL: jsonString(row["collectionViewUrl"]),
			ArtworkURL:        firstNonEmpty(jsonString(row["artworkUrl600"]), jsonString(row["artworkUrl100"])),
			PrimaryGenreName:  jsonString(row["primaryGenreName"]),
		}
		annotateItem(&item, subscribed)
		items = append(items, item)
	}
	return items
}

func parsePodcastEpisodeRows(rows []map[string]any, subscribed map[string]string) []model.PodcastDirectoryEpisode {
	items := make([]model.PodcastDirectoryEpisode, 0, len(rows))
	seen := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		title := jsonString(row["trackName"])
		if title == "" {
			continue
		}
		tid := jsonStringID(row["trackId"])
		cid := jsonStringID(row["collectionId"])
		epURL := jsonString(row["episodeUrl"])
		dedupeKey := firstNonEmpty(tid, epURL, cid+":"+strings.ToLower(title))
		if _, dup := seen[dedupeKey]; dup {
			continue
		}
		seen[dedupeKey] = struct{}{}
		rawDesc := firstNonEmpty(jsonString(row["description"]), jsonString(row["shortDescription"]))
		desc := truncateRunes(htmlToPlain(rawDesc), 4000)
		ep := model.PodcastDirectoryEpisode{
			TrackID:           tid,
			TrackName:         title,
			EpisodeGUID:       jsonString(row["episodeGuid"]),
			CollectionID:      cid,
			CollectionName:    jsonString(row["collectionName"]),
			FeedURL:           jsonString(row["feedUrl"]),
			CollectionViewURL: jsonString(row["collectionViewUrl"]),
			TrackViewURL:      jsonString(row["trackViewUrl"]),
			EpisodeURL:        epURL,
			ArtworkURL:        firstNonEmpty(jsonString(row["artworkUrl600"]), jsonString(row["artworkUrl160"]), jsonString(row["artworkUrl100"])),
			Description:       desc,
			Published:         jsonString(row["releaseDate"]),
			DurationMs:        jsonInt64(row["trackTimeMillis"]),
		}
		ep.LocalFeedID = lookupSubscribed(ep.FeedURL, ep.CollectionViewURL, subscribed)
		items = append(items, ep)
	}
	return items
}

func buildChannels(shows []model.PodcastDirectoryItem, query string) []model.PodcastDirectoryChannel {
	if len(shows) == 0 {
		return []model.PodcastDirectoryChannel{}
	}
	normQuery := strings.ToLower(strings.TrimSpace(query))

	// First pass: remember any Apple artistId associated with a normalized artistName
	// so shows missing artistId merge cleanly into the same publisher channel.
	nameToArtistID := make(map[string]string)
	for _, s := range shows {
		normName := strings.ToLower(strings.TrimSpace(s.ArtistName))
		if normName != "" && s.ArtistID != "" {
			if _, ok := nameToArtistID[normName]; !ok {
				nameToArtistID[normName] = s.ArtistID
			}
		}
	}

	type channelAgg struct {
		channel  model.PodcastDirectoryChannel
		firstIdx int
		artSeen  map[string]struct{}
		showSeen map[string]struct{}
	}
	byKey := make(map[string]*channelAgg)
	order := make([]*channelAgg, 0)

	for idx, s := range shows {
		artistName := strings.TrimSpace(s.ArtistName)
		if artistName == "" {
			continue
		}
		normName := strings.ToLower(artistName)
		artistID := s.ArtistID
		if artistID == "" {
			artistID = nameToArtistID[normName]
		}
		key := "name:" + normName
		if artistID != "" {
			key = "id:" + artistID
		}

		agg, exists := byKey[key]
		if !exists {
			agg = &channelAgg{
				channel: model.PodcastDirectoryChannel{
					ID:       key,
					ArtistID: artistID,
					Name:     artistName,
					ViewURL:  s.ArtistViewURL,
					Artworks: []string{},
					Shows:    []model.PodcastDirectoryItem{},
				},
				firstIdx: idx,
				artSeen:  make(map[string]struct{}),
				showSeen: make(map[string]struct{}),
			}
			byKey[key] = agg
			order = append(order, agg)
		} else if agg.channel.ViewURL == "" && s.ArtistViewURL != "" {
			agg.channel.ViewURL = s.ArtistViewURL
		}

		showKey := firstNonEmpty(s.CollectionID, s.FeedURL, strings.ToLower(s.CollectionName))
		if _, dup := agg.showSeen[showKey]; dup {
			continue
		}
		agg.showSeen[showKey] = struct{}{}
		agg.channel.Shows = append(agg.channel.Shows, s)
		agg.channel.ShowCount = len(agg.channel.Shows)

		if s.ArtworkURL != "" && len(agg.channel.Artworks) < 4 {
			if _, dup := agg.artSeen[s.ArtworkURL]; !dup {
				agg.artSeen[s.ArtworkURL] = struct{}{}
				agg.channel.Artworks = append(agg.channel.Artworks, s.ArtworkURL)
				if agg.channel.ArtworkURL == "" {
					agg.channel.ArtworkURL = s.ArtworkURL
				}
			}
		}
	}

	qualified := make([]*channelAgg, 0, len(order))
	for _, agg := range order {
		ch := agg.channel
		// Keep high-signal publishers/channels:
		// 1) verified Apple artistId (expandable to full publisher catalog via lookup),
		// 2) multiple distinct matching shows in results, or
		// 3) publisher name strongly matches the query and differs from its show's title.
		strongPublisherMatch := normQuery != "" &&
			matchScore(ch.Name, normQuery) >= 50 &&
			(len(ch.Shows) == 0 || !strings.EqualFold(strings.TrimSpace(ch.Name), strings.TrimSpace(ch.Shows[0].CollectionName)))
		if ch.ArtistID != "" || ch.ShowCount >= 2 || strongPublisherMatch {
			qualified = append(qualified, agg)
		}
	}

	sort.SliceStable(qualified, func(i, j int) bool {
		a, b := qualified[i], qualified[j]
		sa, sb := matchScore(a.channel.Name, normQuery), matchScore(b.channel.Name, normQuery)
		if sa != sb {
			return sa > sb
		}
		if a.channel.ShowCount != b.channel.ShowCount {
			return a.channel.ShowCount > b.channel.ShowCount
		}
		hasA, hasB := a.channel.ArtistID != "", b.channel.ArtistID != ""
		if hasA != hasB {
			return hasA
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

func buildTopResults(
	query string,
	shows []model.PodcastDirectoryItem,
	channels []model.PodcastDirectoryChannel,
	episodes []model.PodcastDirectoryEpisode,
) []model.PodcastTopResult {
	normQuery := strings.ToLower(strings.TrimSpace(query))

	type candidate struct {
		item     model.PodcastTopResult
		score    int
		kindRank int // 0=show, 1=channel, 2=episode
		origIdx  int
	}
	candidates := make([]candidate, 0, 12)

	maxShows := min(len(shows), 4)
	for i := 0; i < maxShows; i++ {
		s := shows[i]
		score := matchScore(s.CollectionName, normQuery) + matchScore(s.ArtistName, normQuery)/3 + max(0, 28-i*6)
		candidates = append(candidates, candidate{
			item:     model.PodcastTopResult{Kind: "show", Show: &s},
			score:    score,
			kindRank: 0,
			origIdx:  i,
		})
	}

	maxChannels := min(len(channels), 2)
	for i := 0; i < maxChannels; i++ {
		ch := cloneChannel(channels[i])
		nameScore := matchScore(ch.Name, normQuery)
		if nameScore < 35 && ch.ShowCount < 2 {
			continue
		}
		score := nameScore + min(ch.ShowCount*4, 16) + 12
		candidates = append(candidates, candidate{
			item:     model.PodcastTopResult{Kind: "channel", Channel: &ch},
			score:    score,
			kindRank: 1,
			origIdx:  i,
		})
	}

	maxEps := min(len(episodes), 4)
	for i := 0; i < maxEps; i++ {
		ep := episodes[i]
		score := matchScore(ep.TrackName, normQuery) + matchScore(ep.CollectionName, normQuery)/4 + max(0, 22-i*5)
		candidates = append(candidates, candidate{
			item:     model.PodcastTopResult{Kind: "episode", Episode: &ep},
			score:    score,
			kindRank: 2,
			origIdx:  i,
		})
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
	caps := map[string]int{"show": 3, "channel": 2, "episode": 2}
	counts := map[string]int{}
	picked := make([]bool, len(candidates))
	out := make([]model.PodcastTopResult, 0, maxTop)

	for i, c := range candidates {
		if len(out) >= maxTop {
			break
		}
		if counts[c.item.Kind] >= caps[c.item.Kind] {
			continue
		}
		picked[i] = true
		counts[c.item.Kind]++
		out = append(out, c.item)
	}
	// Backfill if one category had fewer items than its cap.
	for i, c := range candidates {
		if len(out) >= maxTop {
			break
		}
		if picked[i] {
			continue
		}
		out = append(out, c.item)
	}
	return out
}

func cloneChannel(ch model.PodcastDirectoryChannel) model.PodcastDirectoryChannel {
	if len(ch.Artworks) > 0 {
		art := make([]string, len(ch.Artworks))
		copy(art, ch.Artworks)
		ch.Artworks = art
	}
	if len(ch.Shows) > 0 {
		shows := make([]model.PodcastDirectoryItem, len(ch.Shows))
		copy(shows, ch.Shows)
		ch.Shows = shows
	}
	return ch
}

func matchScore(text, normQuery string) int {
	if normQuery == "" {
		return 0
	}
	normText := strings.ToLower(strings.TrimSpace(text))
	if normText == "" {
		return 0
	}
	if normText == normQuery {
		return 100
	}
	if strings.HasPrefix(normText, normQuery) {
		return 75
	}
	if strings.Contains(normText, normQuery) {
		return 50
	}
	tokens := strings.Fields(normQuery)
	if len(tokens) > 1 {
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

// Charts fetches regional Apple Podcasts top-100 charts, optionally filtered by
// category and optionally shuffled for "Surprise Me" discovery.
func (c *Client) Charts(ctx context.Context, country, category string, limit int, random bool, subscribed map[string]string) (model.PodcastChartResult, error) {
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	genreID, err := ResolveCategoryID(category)
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	genrePart := ""
	if genreID != "" {
		genrePart = "/genre=" + genreID
	}
	chartURL := fmt.Sprintf("%s/%s/rss/toppodcasts/limit=100%s/json",
		strings.TrimRight(c.appleBase, "/"), strings.ToLower(cc), genrePart)

	rows, err := c.fetchChart(ctx, chartURL, cc)
	if err != nil {
		return model.PodcastChartResult{}, err
	}
	out := make([]model.PodcastDirectoryItem, len(rows))
	copy(out, rows)
	if random {
		rand.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	}
	if len(out) > limit {
		out = out[:limit]
	}
	expandedSub := expandSubscribedMap(subscribed)
	for i := range out {
		annotateItem(&out[i], expandedSub)
	}
	return model.PodcastChartResult{
		Items:    out,
		Country:  cc,
		Category: genreID,
		Random:   random,
	}, nil
}

func (c *Client) fetchChart(ctx context.Context, chartURL, country string) ([]model.PodcastDirectoryItem, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	now := time.Now()
	c.dirCache.mu.Lock()
	if entry, ok := c.dirCache.charts[chartURL]; ok && now.Sub(entry.at) < directoryCacheTTL {
		rows := entry.data
		c.dirCache.mu.Unlock()
		return rows, nil
	}
	if now.Before(c.dirCache.chartRetryAt) {
		c.dirCache.mu.Unlock()
		return nil, ErrRateLimited
	}
	c.dirCache.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, chartURL, nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		secs := parseRetryAfterSeconds(resp.Header.Get("Retry-After"), 60)
		resp.Body.Close()
		retryAt := time.Now().Add(time.Duration(secs) * time.Second)
		c.dirCache.mu.Lock()
		if retryAt.After(c.dirCache.chartRetryAt) {
			c.dirCache.chartRetryAt = retryAt
		}
		c.dirCache.mu.Unlock()
		return nil, ErrRateLimited
	}
	data, err := readBoundedBody(resp, maxFeedBytes)
	if err != nil {
		return nil, err
	}
	rows, err := parseChartJSON(data, country)
	if err != nil {
		return nil, err
	}
	c.dirCache.mu.Lock()
	if len(c.dirCache.charts) >= 32 {
		c.dirCache.charts = make(map[string]cacheEntry[[]model.PodcastDirectoryItem])
	}
	c.dirCache.charts[chartURL] = cacheEntry[[]model.PodcastDirectoryItem]{at: time.Now(), data: rows}
	c.dirCache.mu.Unlock()
	return rows, nil
}

func parseChartJSON(data []byte, country string) ([]model.PodcastDirectoryItem, error) {
	var raw map[string]any
	if err := decodeJSON(data, &raw); err != nil {
		return nil, err
	}
	feedObj, ok := raw["feed"].(map[string]any)
	if !ok {
		return nil, ErrInvalidFeed
	}
	entryVal, exists := feedObj["entry"]
	if !exists {
		return []model.PodcastDirectoryItem{}, nil
	}
	entries, ok := entryVal.([]any)
	if !ok {
		return nil, ErrInvalidFeed
	}
	seen := make(map[string]struct{})
	out := make([]model.PodcastDirectoryItem, 0, min(len(entries), 100))
	for i, item := range entries {
		if i >= 100 {
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := nestedString(m, "id", "attributes", "im:id")
		if id == "" || !isASCIIAllDigits(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		title := nestedString(m, "im:name", "label")
		if title == "" {
			continue
		}
		seen[id] = struct{}{}
		artwork := pickChartArtwork(m["im:image"])
		out = append(out, model.PodcastDirectoryItem{
			CollectionID:      id,
			CollectionName:    title,
			ArtistName:        nestedString(m, "im:artist", "label"),
			CollectionViewURL: fmt.Sprintf("https://podcasts.apple.com/%s/podcast/id%s", strings.ToLower(country), id),
			ArtworkURL:        artwork,
			Description:       nestedString(m, "summary", "label"),
			PrimaryGenreName:  nestedString(m, "category", "attributes", "label"),
			ChartRank:         i + 1,
		})
	}
	if len(entries) > 0 && len(out) == 0 {
		return nil, ErrInvalidFeed
	}
	return out, nil
}

func pickChartArtwork(val any) string {
	arr, ok := val.([]any)
	if !ok || len(arr) == 0 {
		return ""
	}
	// Apple orders im:image from smallest to largest; pick the last non-empty URL.
	for i := len(arr) - 1; i >= 0; i-- {
		if m, ok := arr[i].(map[string]any); ok {
			if u := jsonString(m["label"]); u != "" {
				return u
			}
		}
	}
	return ""
}

// AnnotateDirectoryItems refreshes LocalFeedID on each show using subscribed.
func AnnotateDirectoryItems(items []model.PodcastDirectoryItem, subscribed map[string]string) {
	index := expandSubscribedMap(subscribed)
	for i := range items {
		annotateItem(&items[i], index)
	}
}

// AnnotateSearchResult refreshes LocalFeedID across shows, channels, episodes,
// and top results using subscribed.
func AnnotateSearchResult(res *model.PodcastSearchResult, subscribed map[string]string) {
	if res == nil {
		return
	}
	index := expandSubscribedMap(subscribed)
	for i := range res.Shows {
		annotateItem(&res.Shows[i], index)
	}
	for i := range res.Channels {
		for j := range res.Channels[i].Shows {
			annotateItem(&res.Channels[i].Shows[j], index)
		}
	}
	for i := range res.Episodes {
		res.Episodes[i].LocalFeedID = lookupSubscribed(res.Episodes[i].FeedURL, res.Episodes[i].CollectionViewURL, index)
	}
	for i := range res.TopResults {
		if res.TopResults[i].Show != nil {
			annotateItem(res.TopResults[i].Show, index)
		}
		if res.TopResults[i].Channel != nil {
			for j := range res.TopResults[i].Channel.Shows {
				annotateItem(&res.TopResults[i].Channel.Shows[j], index)
			}
		}
		if res.TopResults[i].Episode != nil {
			ep := res.TopResults[i].Episode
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
		if key := ApplePodcastIDKey(u); key != "" {
			if _, exists := out[key]; !exists {
				out[key] = id
			}
		}
	}
	return out
}

func annotateItem(item *model.PodcastDirectoryItem, subscribed map[string]string) {
	item.LocalFeedID = lookupSubscribed(item.FeedURL, item.CollectionViewURL, subscribed)
}

func lookupSubscribed(feedURL, collectionViewURL string, subscribed map[string]string) string {
	if len(subscribed) == 0 {
		return ""
	}
	if feedURL != "" {
		if id, ok := subscribed[feedURL]; ok {
			return id
		}
		if key := ApplePodcastIDKey(feedURL); key != "" {
			if id, ok := subscribed[key]; ok {
				return id
			}
		}
	}
	if collectionViewURL != "" {
		if id, ok := subscribed[collectionViewURL]; ok {
			return id
		}
		if key := ApplePodcastIDKey(collectionViewURL); key != "" {
			if id, ok := subscribed[key]; ok {
				return id
			}
		}
	}
	return ""
}

func jsonInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		if x > 0 {
			return int64(x)
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes])) + "…"
}

func parseRetryAfterSeconds(header string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || n <= 0 {
		return fallback
	}
	return min(3600, max(1, n))
}

func nestedString(m map[string]any, keys ...string) string {
	var cur any = m
	for _, k := range keys {
		obj, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = obj[k]
	}
	return jsonString(cur)
}

func jsonString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func jsonStringID(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	default:
		return ""
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
