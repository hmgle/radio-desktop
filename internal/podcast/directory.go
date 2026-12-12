package podcast

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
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
	mu           sync.Mutex
	charts       map[string]cacheEntry[[]model.PodcastDirectoryItem]
	chartRetryAt time.Time
	apple        map[string]cacheEntry[[]map[string]any]
	appleLast    time.Time
	appleRetryAt time.Time
}

func newDirectoryCache() *directoryCache {
	return &directoryCache{
		charts: make(map[string]cacheEntry[[]model.PodcastDirectoryItem]),
		apple:  make(map[string]cacheEntry[[]map[string]any]),
	}
}

const directoryCacheTTL = 10 * time.Minute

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
	if !c.dirCache.appleLast.IsZero() && now.Sub(c.dirCache.appleLast) < 2*time.Second {
		wait := 2*time.Second - now.Sub(c.dirCache.appleLast)
		c.dirCache.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		c.dirCache.mu.Lock()
	}
	c.dirCache.appleLast = time.Now()
	c.dirCache.mu.Unlock()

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
		c.dirCache.mu.Lock()
		c.dirCache.appleRetryAt = time.Now().Add(time.Duration(secs) * time.Second)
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

// Search queries the Apple Podcasts Search API.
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
	items := make([]model.PodcastDirectoryItem, 0, len(rows))
	for _, row := range rows {
		item := model.PodcastDirectoryItem{
			CollectionID:      jsonStringID(row["collectionId"]),
			CollectionName:    jsonString(row["collectionName"]),
			ArtistName:        jsonString(row["artistName"]),
			FeedURL:           jsonString(row["feedUrl"]),
			CollectionViewURL: jsonString(row["collectionViewUrl"]),
			ArtworkURL:        firstNonEmpty(jsonString(row["artworkUrl600"]), jsonString(row["artworkUrl100"])),
			PrimaryGenreName:  jsonString(row["primaryGenreName"]),
		}
		if item.CollectionName == "" {
			continue
		}
		annotateItem(&item, subscribed)
		items = append(items, item)
	}
	return items, nil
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
	for i := range out {
		annotateItem(&out[i], subscribed)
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
		c.dirCache.mu.Lock()
		c.dirCache.chartRetryAt = time.Now().Add(time.Duration(secs) * time.Second)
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

func annotateItem(item *model.PodcastDirectoryItem, subscribed map[string]string) {
	if len(subscribed) == 0 {
		return
	}
	if item.FeedURL != "" {
		if id, ok := subscribed[item.FeedURL]; ok {
			item.LocalFeedID = id
			return
		}
	}
	if item.CollectionViewURL != "" {
		if id, ok := subscribed[item.CollectionViewURL]; ok {
			item.LocalFeedID = id
		}
	}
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
