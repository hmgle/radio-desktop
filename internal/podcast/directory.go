package podcast

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
)

var (
	ErrDirectoryRedirect = errors.New("podcast directory redirect rejected")
	ErrDirectoryRequest  = errors.New("podcast directory request failed")
	ErrDirectoryResponse = errors.New("invalid podcast directory response")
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
	if i := slices.IndexFunc(Categories, func(c model.PodcastCategory) bool { return c.ID == value || strings.EqualFold(c.Slug, value) }); i >= 0 {
		return Categories[i].ID, nil
	}
	return "", fmt.Errorf("radio:podcastInvalidCategory")
}

func NormalizeCountry(value, defaultCode string) (string, error) {
	value = cmp.Or(strings.TrimSpace(value), defaultCode, "US")
	if len(value) != 2 || !isASCIIAlpha(value) {
		return "", fmt.Errorf("radio:podcastInvalidCountry")
	}
	return strings.ToUpper(value), nil
}

func parseApplePodcastURL(u *url.URL) (id, country string) {
	if u == nil {
		return "", ""
	}
	if seg, _, _ := strings.Cut(strings.Trim(u.Path, "/"), "/"); len(seg) == 2 && isASCIIAlpha(seg) {
		country = strings.ToLower(seg)
	}
	return model.ApplePodcastID(u.String()), country
}

func canonicalApplePodcastURL(id, country string) string {
	if country != "" {
		return "https://podcasts.apple.com/" + strings.ToLower(country) + "/podcast/id" + id
	}
	return "https://podcasts.apple.com/podcast/id" + id
}

func ApplePodcastIDKey(raw string) string {
	id := model.ApplePodcastID(raw)
	if id == "" {
		return ""
	}
	return "apple-id:" + id
}

func CanonicalApplePodcastURL(raw string) string {
	u, err := ValidateURL(raw, nil)
	if err != nil || !IsApplePodcastURL(u.String()) {
		return ""
	}
	id, cc := parseApplePodcastURL(u)
	if id == "" {
		return ""
	}
	return canonicalApplePodcastURL(id, cc)
}

func (c *Client) discoverApple(ctx context.Context, u *url.URL) ([]string, error) {
	id, country := parseApplePodcastURL(u)
	if id == "" {
		return nil, ErrNoPublicFeed
	}
	params := url.Values{"id": {id}}
	if country != "" {
		params.Set("country", country)
	}
	rows, err := c.appleJSON(ctx, "lookup", params)
	if err != nil {
		return nil, err
	}
	out, seen := make([]string, 0, len(rows)), make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if valid, err := ValidateURL(row.FeedURL, nil); err == nil && markSeen(seen, valid.String()) {
			out = append(out, valid.String())
		}
	}
	return out, nil
}

func directoryRequestError(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return pick[error](errors.Is(err, context.DeadlineExceeded), context.DeadlineExceeded, ErrDirectoryRequest)
}

func parseFlexJSON(b []byte) (string, int64) {
	if b = bytes.TrimSpace(b); len(b) == 0 || bytes.Equal(b, []byte("null")) {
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
		return strconv.FormatInt(iv, 10), max(int64(0), iv)
	}
	return "", 0
}

type flexID string
type flexInt64 int64

func (f *flexID) UnmarshalJSON(b []byte) error { s, _ := parseFlexJSON(b); *f = flexID(s); return nil }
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
	if v := strings.TrimSpace(r.ArtworkURL600); v != "" {
		return v
	}
	if include160 {
		if v := strings.TrimSpace(r.ArtworkURL160); v != "" {
			return v
		}
	}
	return strings.TrimSpace(r.ArtworkURL100)
}

type labelWrap struct {
	Label string `json:"label"`
}

type appleChartResp struct {
	Feed *struct {
		Entry []struct {
			ID struct {
				Attributes struct {
					ID string `json:"im:id"`
				} `json:"attributes"`
			} `json:"id"`
			Name     labelWrap `json:"im:name"`
			Artist   labelWrap `json:"im:artist"`
			Summary  labelWrap `json:"summary"`
			Category struct {
				Attributes labelWrap `json:"attributes"`
			} `json:"category"`
			Image []labelWrap `json:"im:image"`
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
	return &directoryCache{charts: make(map[string]cacheEntry[[]model.PodcastDirectoryItem]), apple: make(map[string]cacheEntry[[]appleRow]), appleTokens: appleBucketBurst}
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
		if !dc.appleRefillAt.IsZero() && now.After(dc.appleRefillAt) {
			dc.appleTokens = min(appleBucketBurst, dc.appleTokens+now.Sub(dc.appleRefillAt).Seconds()*appleRefillRate)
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.appleBase, "/")+"/"+key, nil)
	if err != nil {
		return zero, ErrDirectoryRequest
	}
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	resp, err := c.directoryHTTP.Do(req)
	if err != nil {
		return zero, directoryRequestError(err)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		resp.Body.Close()
		return zero, ErrDirectoryRedirect
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		secs := parseRetryAfterSeconds(resp.Header.Get("Retry-After"), 60)
		resp.Body.Close()
		dc.mu.Lock()
		if until := time.Now().Add(time.Duration(secs) * time.Second); until.After(*retryAt) {
			*retryAt = until
		}
		dc.mu.Unlock()
		return zero, ErrRateLimited
	}
	data, err := readBoundedBody(resp, maxFeedBytes)
	if err != nil {
		if errors.Is(err, ErrLimit) {
			return zero, ErrDirectoryResponse
		}
		return zero, directoryRequestError(err)
	}
	val, err := decode(data)
	if err != nil {
		return zero, ErrDirectoryResponse
	}
	dc.mu.Lock()
	if len(*cacheMap) >= maxEntries {
		*cacheMap = make(map[string]cacheEntry[T])
	}
	(*cacheMap)[key] = cacheEntry[T]{time.Now(), val}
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
	return c.appleJSON(ctx, "search", url.Values{"term": {query}, "media": {"podcast"}, "entity": {entity}, "country": {cc}, "limit": {strconv.Itoa(limit)}})
}

func (c *Client) Search(ctx context.Context, query, country string, limit int, subscribed map[string]string) ([]model.PodcastDirectoryItem, error) {
	if query = strings.TrimSpace(query); query == "" {
		return []model.PodcastDirectoryItem{}, nil
	}
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return nil, err
	}
	rows, err := c.appleSearch(ctx, query, "podcast", cc, pick(limit <= 0 || limit > 200, 25, limit))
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
		return model.PodcastSearchResult{Query: query, Country: cc, TopResults: []model.PodcastTopResult{}, Shows: []model.PodcastDirectoryItem{}, Channels: []model.PodcastDirectoryChannel{}, Episodes: []model.PodcastDirectoryEpisode{}}, nil
	}
	lim := pick(limit <= 0 || limit > 50, 25, limit)
	var showRows, epRows []appleRow
	var showErr, epErr error
	var wg sync.WaitGroup
	wg.Go(func() { showRows, showErr = c.appleSearch(ctx, query, "podcast", cc, lim) })
	wg.Go(func() { epRows, epErr = c.appleSearch(ctx, query, "podcastEpisode", cc, lim) })
	wg.Wait()
	if ctx.Err() != nil {
		return model.PodcastSearchResult{}, ctx.Err()
	}

	sub := expandSubscribedMap(subscribed)
	shows, episodes := []model.PodcastDirectoryItem{}, []model.PodcastDirectoryEpisode{}
	if showErr == nil {
		shows = parsePodcastShowRows(showRows, sub)
	}
	if epErr == nil {
		episodes = parsePodcastEpisodeRows(epRows, sub)
	}
	if len(shows) == 0 && len(episodes) == 0 && (showErr != nil || epErr != nil) {
		return model.PodcastSearchResult{}, pick[error](errors.Is(showErr, ErrRateLimited) || errors.Is(epErr, ErrRateLimited), ErrRateLimited, cmp.Or(showErr, epErr))
	}
	var warnings []string
	if showErr != nil {
		warnings = append(warnings, "shows_unavailable")
	}
	if epErr != nil {
		warnings = append(warnings, "episodes_unavailable")
	}
	channels := buildChannels(shows, query)
	return model.PodcastSearchResult{Query: query, Country: cc, Warnings: warnings, TopResults: buildTopResults(query, shows, channels, episodes), Shows: shows, Channels: channels, Episodes: episodes}, nil
}

func (c *Client) LookupArtistShows(ctx context.Context, artistID, country string, limit int, subscribed map[string]string) ([]model.PodcastDirectoryItem, error) {
	if artistID = strings.TrimSpace(artistID); !isASCIIAllDigits(artistID) {
		return nil, ErrInvalidURL
	}
	cc, err := NormalizeCountry(country, "US")
	if err != nil {
		return nil, err
	}
	rows, err := c.appleJSON(ctx, "lookup", url.Values{"id": {artistID}, "entity": {"podcast"}, "country": {cc}, "limit": {strconv.Itoa(pick(limit <= 0 || limit > 100, 50, limit))}})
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
	urls, err := c.Discover(ctx, appleURL)
	if err != nil {
		return nil, nil, err
	}
	var preview *model.PodcastPreview
	var aliases []string
	err = ErrNoPublicFeed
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
	return preview, aliases, pick[error](preview == nil, ErrInvalidFeed, nil)
}

func (c *Client) RefreshFeed(ctx context.Context, feed model.PodcastFeed) (*model.PodcastPreview, bool, error) {
	if feed.PublicOnly {
		c = c.PublicClient()
	}
	appleURL := pick(IsApplePodcastURL(feed.URL), feed.URL, "")
	if appleURL == "" {
		if i := slices.IndexFunc(feed.AliasURLs, IsApplePodcastURL); i >= 0 {
			appleURL = feed.AliasURLs[i]
		}
	}
	var p *model.PodcastPreview
	var notMod bool
	var err error
	if IsApplePodcastURL(feed.URL) {
		var rssURL string
		if urls, derr := c.Discover(ctx, feed.URL); derr == nil && len(urls) > 0 {
			rssURL = urls[0]
			rssOld := feed
			rssOld.URL = rssURL
			p, notMod, err = c.Fetch(ctx, rssURL, &rssOld)
		} else {
			err = cmp.Or(derr, ErrNoPublicFeed)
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
		err = cmp.Or(err, ErrInvalidFeed)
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
	limit := pick(maxEpisodes <= 0 || maxEpisodes > maxAppleLookupEpisodes, maxAppleLookupEpisodes, maxEpisodes)
	params := url.Values{"id": {id}, "entity": {"podcastEpisode"}, "limit": {strconv.Itoa(limit)}}
	if country != "" {
		params.Set("country", country)
	}
	rows, err := c.appleJSON(ctx, "lookup", params)
	if err != nil {
		return nil, nil, err
	}

	trim := strings.TrimSpace
	canonicalURL := canonicalApplePodcastURL(id, country)
	feed := model.PodcastFeed{URL: canonicalURL, RefreshedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	var trackCount int
	var episodes []model.PodcastEpisode
	var aliases []string
	seenAlias, seenEp := make(map[string]struct{}, 4), make(map[string]struct{}, len(rows))
	addAlias := func(raw string) {
		if valid, verr := ValidateURL(raw, nil); verr == nil && markSeen(seenAlias, valid.String()) {
			aliases = append(aliases, valid.String())
		}
	}
	addAlias(u.String())
	addAlias(canonicalURL)

	for i := range rows {
		r := &rows[i]
		wt, kind := strings.ToLower(trim(r.WrapperType)), strings.ToLower(trim(r.Kind))
		if wt == "track" || kind == "podcast" {
			feed.Title, feed.Author, feed.Image = cmp.Or(trim(r.CollectionName), trim(r.TrackName), feed.Title), cmp.Or(trim(r.ArtistName), feed.Author), cmp.Or(r.artwork(false), feed.Image)
			if v := trim(r.CollectionViewURL); v != "" {
				feed.Website = v
				addAlias(v)
			}
			addAlias(trim(r.FeedURL))
			trackCount = max(trackCount, int(r.TrackCount))
			continue
		}
		if wt != "podcastepisode" && kind != "podcast-episode" {
			continue
		}
		validEpURL, verr := ValidateURL(trim(r.EpisodeURL), nil)
		if verr != nil {
			continue
		}
		epURL, guid := validEpURL.String(), trim(r.EpisodeGUID)
		if guid == "" && r.TrackID != "" {
			guid = "apple:" + string(r.TrackID)
		}
		if !markSeen(seenEp, cmp.Or(guid, epURL)) {
			continue
		}
		feed.Title, feed.Image = cmp.Or(feed.Title, trim(r.CollectionName)), cmp.Or(feed.Image, r.artwork(true))
		addAlias(trim(r.FeedURL))
		if v := trim(r.CollectionViewURL); v != "" {
			feed.Website = cmp.Or(feed.Website, v)
			addAlias(v)
		}
		episodes = append(episodes, model.PodcastEpisode{
			GUID: guid, Title: cmp.Or(trim(r.TrackName), epURL), Published: trim(r.ReleaseDate),
			Description: cleanMultilineText(cmp.Or(trim(r.Description), trim(r.ShortDescription))),
			Website:     trim(r.TrackViewURL), URL: epURL, Mime: inferAppleEpisodeMime(r.EpisodeContentType, r.EpisodeFileExtension),
			DurationMs: int64(r.TrackTimeMillis), SourceOrder: int64(len(episodes)),
		})
	}
	if feed.Title == "" || len(episodes) == 0 {
		return nil, nil, ErrNoPublicFeed
	}
	feed.Website = cmp.Or(feed.Website, canonicalURL)
	truncated := limit < maxAppleLookupEpisodes && (trackCount > len(episodes) || len(episodes) >= limit)
	episodesCap := pick(trackCount > maxAppleLookupEpisodes || (limit >= maxAppleLookupEpisodes && (trackCount > len(episodes) || len(episodes) >= maxAppleLookupEpisodes)), maxAppleLookupEpisodes, 0)
	return &model.PodcastPreview{Feed: feed, Episodes: episodes, EpisodesTruncated: truncated, EpisodesCap: episodesCap, SubscriptionURL: canonicalURL}, aliases, nil
}

var appleExtMime = map[string]string{
	"m4a": "audio/mp4", "mp4": "audio/mp4", "mp3": "audio/mpeg",
	"ogg": "audio/ogg", "oga": "audio/ogg", "opus": "audio/ogg",
	"wav": "audio/wav", "flac": "audio/flac", "aac": "audio/aac",
}

func inferAppleEpisodeMime(contentType, ext string) string {
	if m, ok := appleExtMime[strings.ToLower(strings.TrimSpace(ext))]; ok {
		return m
	}
	ct := strings.ToLower(strings.TrimSpace(contentType))
	return pick(strings.HasPrefix(ct, "audio/"), ct, "audio/mpeg")
}

func parsePodcastShowRows(rows []appleRow, subscribed map[string]string) []model.PodcastDirectoryItem {
	trim := strings.TrimSpace
	items, seen := make([]model.PodcastDirectoryItem, 0, len(rows)), make(map[string]struct{}, len(rows))
	for i := range rows {
		r := &rows[i]
		name, cid, feedURL := trim(r.CollectionName), string(r.CollectionID), trim(r.FeedURL)
		if name == "" || strings.EqualFold(trim(r.WrapperType), "artist") || !markSeen(seen, cmp.Or(cid, feedURL, strings.ToLower(name))) {
			continue
		}
		viewURL := trim(r.CollectionViewURL)
		items = append(items, model.PodcastDirectoryItem{
			CollectionID: cid, CollectionName: name, ArtistID: string(r.ArtistID), ArtistName: trim(r.ArtistName),
			ArtistViewURL: trim(r.ArtistViewURL), FeedURL: feedURL, CollectionViewURL: viewURL, ArtworkURL: r.artwork(false),
			PrimaryGenreName: trim(r.PrimaryGenreName), LocalFeedID: lookupSubscribed(feedURL, viewURL, subscribed),
		})
	}
	return items
}

func parsePodcastEpisodeRows(rows []appleRow, subscribed map[string]string) []model.PodcastDirectoryEpisode {
	trim := strings.TrimSpace
	items, seen := make([]model.PodcastDirectoryEpisode, 0, len(rows)), make(map[string]struct{}, len(rows))
	for i := range rows {
		r := &rows[i]
		title, tid, cid, epURL := trim(r.TrackName), string(r.TrackID), string(r.CollectionID), trim(r.EpisodeURL)
		if title == "" || !markSeen(seen, cmp.Or(tid, epURL, cid+":"+strings.ToLower(title))) {
			continue
		}
		feedURL, viewURL := trim(r.FeedURL), trim(r.CollectionViewURL)
		items = append(items, model.PodcastDirectoryEpisode{
			TrackID: tid, TrackName: title, EpisodeGUID: trim(r.EpisodeGUID), CollectionID: cid, CollectionName: trim(r.CollectionName),
			FeedURL: feedURL, CollectionViewURL: viewURL, TrackViewURL: trim(r.TrackViewURL), EpisodeURL: epURL,
			ArtworkURL: r.artwork(true), Description: truncateRunes(htmlToPlain(cmp.Or(trim(r.Description), trim(r.ShortDescription))), 4000),
			Published: trim(r.ReleaseDate), DurationMs: int64(r.TrackTimeMillis), LocalFeedID: lookupSubscribed(feedURL, viewURL, subscribed),
		})
	}
	return items
}

func buildChannels(shows []model.PodcastDirectoryItem, query string) []model.PodcastDirectoryChannel {
	if len(shows) == 0 {
		return []model.PodcastDirectoryChannel{}
	}
	normQuery := strings.ToLower(strings.TrimSpace(query))
	queryTokens, nameToArtistID := strings.Fields(normQuery), make(map[string]string, len(shows))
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
		artistID := cmp.Or(s.ArtistID, nameToArtistID[normName])
		var key string
		if artistID != "" {
			key = "id:" + artistID
		} else {
			key = "name:" + normName
		}
		agg := byKey[key]
		if agg == nil {
			agg = &channelAgg{
				channel:  model.PodcastDirectoryChannel{ID: key, ArtistID: artistID, Name: artistName, ViewURL: s.ArtistViewURL, Artworks: []string{}, Shows: []model.PodcastDirectoryItem{}},
				firstIdx: idx, artSeen: make(map[string]struct{}), showSeen: make(map[string]struct{}),
			}
			byKey[key] = agg
			order = append(order, agg)
		} else {
			agg.channel.ViewURL = cmp.Or(agg.channel.ViewURL, s.ArtistViewURL)
		}
		if !markSeen(agg.showSeen, cmp.Or(s.CollectionID, s.FeedURL, strings.ToLower(s.CollectionName))) {
			continue
		}
		agg.channel.Shows = append(agg.channel.Shows, s)
		agg.channel.ShowCount = len(agg.channel.Shows)
		if s.ArtworkURL != "" && len(agg.channel.Artworks) < 4 && markSeen(agg.artSeen, s.ArtworkURL) {
			agg.channel.Artworks = append(agg.channel.Artworks, s.ArtworkURL)
			agg.channel.ArtworkURL = cmp.Or(agg.channel.ArtworkURL, s.ArtworkURL)
		}
	}

	qualified := order[:0]
	for _, agg := range order {
		ch := agg.channel
		agg.score = matchScoreTokens(ch.Name, normQuery, queryTokens)
		if ch.ArtistID != "" || ch.ShowCount >= 2 || (normQuery != "" && agg.score >= 50 && (len(ch.Shows) == 0 || !strings.EqualFold(strings.TrimSpace(ch.Name), strings.TrimSpace(ch.Shows[0].CollectionName)))) {
			qualified = append(qualified, agg)
		}
	}
	slices.SortStableFunc(qualified, func(a, b *channelAgg) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.channel.ShowCount, a.channel.ShowCount), cmp.Compare(pick(a.channel.ArtistID != "", 0, 1), pick(b.channel.ArtistID != "", 0, 1)), cmp.Compare(a.firstIdx, b.firstIdx))
	})
	qualified = qualified[:min(len(qualified), 12)]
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
	cands := make([]candidate, 0, 12)
	for i := range min(len(shows), 4) {
		s := shows[i]
		cands = append(cands, candidate{model.PodcastTopResult{Kind: "show", Show: &s}, matchScoreTokens(s.CollectionName, normQuery, tokens) + matchScoreTokens(s.ArtistName, normQuery, tokens)/3 + max(0, 28-i*6), 0, i})
	}
	for i := range min(len(channels), 2) {
		ch := channels[i]
		ch.Artworks, ch.Shows = append([]string(nil), ch.Artworks...), append([]model.PodcastDirectoryItem(nil), ch.Shows...)
		if ns := matchScoreTokens(ch.Name, normQuery, tokens); ns >= 35 || ch.ShowCount >= 2 {
			cands = append(cands, candidate{model.PodcastTopResult{Kind: "channel", Channel: &ch}, ns + min(ch.ShowCount*4, 16) + 12, 1, i})
		}
	}
	for i := range min(len(episodes), 4) {
		ep := episodes[i]
		cands = append(cands, candidate{model.PodcastTopResult{Kind: "episode", Episode: &ep}, matchScoreTokens(ep.TrackName, normQuery, tokens) + matchScoreTokens(ep.CollectionName, normQuery, tokens)/4 + max(0, 22-i*5), 2, i})
	}
	slices.SortStableFunc(cands, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.kindRank, b.kindRank), cmp.Compare(a.origIdx, b.origIdx))
	})
	const maxTop = 6
	caps, counts, picked, out := [3]int{3, 2, 2}, [3]int{}, make([]bool, len(cands)), make([]model.PodcastTopResult, 0, maxTop)
	for i, c := range cands {
		if len(out) < maxTop && counts[c.kindRank] < caps[c.kindRank] {
			picked[i], counts[c.kindRank] = true, counts[c.kindRank]+1
			out = append(out, c.item)
		}
	}
	for i, c := range cands {
		if len(out) < maxTop && !picked[i] {
			out = append(out, c.item)
		}
	}
	return out
}

func matchScoreTokens(text, normQuery string, tokens []string) int {
	normText := strings.ToLower(strings.TrimSpace(text))
	switch {
	case normQuery == "" || normText == "":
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
		return pick(matched == len(tokens), 35, pick(matched > 0, 15, 0))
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
	genreSeg := ""
	if genreID != "" {
		genreSeg = "/genre=" + genreID
	}
	chartPath := fmt.Sprintf("%s/rss/toppodcasts/limit=%d%s/json", strings.ToLower(cc), maxChartItems, genreSeg)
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
	out = out[:min(len(out), pick(limit <= 0 || limit > maxChartItems, defaultChartLimit, limit))]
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
	n, ccLower := min(len(entries), maxChartItems), strings.ToLower(country)
	seen, out := make(map[string]struct{}, n), make([]model.PodcastDirectoryItem, 0, n)
	for i, e := range entries[:n] {
		id, title := strings.TrimSpace(e.ID.Attributes.ID), strings.TrimSpace(e.Name.Label)
		if !isASCIIAllDigits(id) || title == "" || !markSeen(seen, id) {
			continue
		}
		artwork := ""
		for j := len(e.Image) - 1; j >= 0 && artwork == ""; j-- {
			artwork = strings.TrimSpace(e.Image[j].Label)
		}
		out = append(out, model.PodcastDirectoryItem{
			CollectionID: id, CollectionName: title, ArtistName: strings.TrimSpace(e.Artist.Label),
			CollectionViewURL: "https://podcasts.apple.com/" + ccLower + "/podcast/id" + id, ArtworkURL: artwork,
			Description: strings.TrimSpace(e.Summary.Label), PrimaryGenreName: strings.TrimSpace(e.Category.Attributes.Label), ChartRank: i + 1,
		})
	}
	return out, pick[error](len(out) == 0, ErrInvalidFeed, nil)
}

func annotateShowsWithIndex(items []model.PodcastDirectoryItem, index map[string]string) {
	for i := range items {
		items[i].LocalFeedID = lookupSubscribed(items[i].FeedURL, items[i].CollectionViewURL, index)
	}
}

func AnnotateDirectoryItems(items []model.PodcastDirectoryItem, subscribed map[string]string) {
	annotateShowsWithIndex(items, expandSubscribedMap(subscribed))
}

func AnnotateSearchResult(res *model.PodcastSearchResult, subscribed map[string]string) {
	if res == nil {
		return
	}
	idx := expandSubscribedMap(subscribed)
	annotateShowsWithIndex(res.Shows, idx)
	for i := range res.Channels {
		annotateShowsWithIndex(res.Channels[i].Shows, idx)
	}
	for i := range res.Episodes {
		res.Episodes[i].LocalFeedID = lookupSubscribed(res.Episodes[i].FeedURL, res.Episodes[i].CollectionViewURL, idx)
	}
	for i := range res.TopResults {
		if s := res.TopResults[i].Show; s != nil {
			s.LocalFeedID = lookupSubscribed(s.FeedURL, s.CollectionViewURL, idx)
		}
		if ch := res.TopResults[i].Channel; ch != nil {
			annotateShowsWithIndex(ch.Shows, idx)
		}
		if ep := res.TopResults[i].Episode; ep != nil {
			ep.LocalFeedID = lookupSubscribed(ep.FeedURL, ep.CollectionViewURL, idx)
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
		if u != "" {
			if id := cmp.Or(subscribed[u], subscribed[ApplePodcastIDKey(u)]); id != "" {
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
