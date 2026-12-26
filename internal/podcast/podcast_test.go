package podcast

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestParseFeedRSSAndAtomSecurityAndFeatures(t *testing.T) {
	// RSS 2.0 with namespaces, chapters, transcript, HTML show notes, and episode image isolation.
	rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"
     xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"
     xmlns:podcast="https://podcastindex.org/namespace/1.0"
     xmlns:psc="http://podlove.org/simple-chapters">
  <channel>
    <title>Test Show</title>
    <itunes:author>Host Name</itunes:author>
    <description><![CDATA[<p>Hello <b>world</b></p><script>alert(1)</script><p><a href="https://example.test/link">Site</a></p>]]></description>
    <link>https://example.test/</link>
    <itunes:image href="show.jpg"/>
    <item>
      <guid>ep-1</guid>
      <title>Episode One</title>
      <pubDate>Mon, 02 Jan 2026 15:04:05 UTC</pubDate>
      <itunes:duration>1:02:03</itunes:duration>
      <itunes:image href="episode.jpg"/>
      <enclosure url="audio/ep1.mp3" type="audio/mpeg" length="4096"/>
      <podcast:chapters url="chapters.json" type="application/json+chapters"/>
      <podcast:transcript url="captions.vtt" type="text/vtt" language="zh"/>
      <psc:chapters>
        <psc:chapter start="00:00:00" title="Intro"/>
        <psc:chapter start="00:10:00" title="Deep Dive"/>
      </psc:chapters>
      <description><![CDATA[<ul><li>Point A</li><li>Point B</li></ul>]]></description>
    </item>
  </channel>
</rss>`
	preview, err := ParseFeed([]byte(rss), mustURL(t, "https://example.test/feeds/rss.xml"))
	if err != nil {
		t.Fatalf("ParseFeed RSS: %v", err)
	}
	if preview.Feed.Title != "Test Show" || preview.Feed.Author != "Host Name" {
		t.Fatalf("feed metadata: %+v", preview.Feed)
	}
	if preview.Feed.Image != "https://example.test/feeds/show.jpg" {
		t.Fatalf("show image overwritten or wrong: %q", preview.Feed.Image)
	}
	if strings.Contains(preview.Feed.Description, "alert(1)") || !strings.Contains(preview.Feed.Description, "https://example.test/link") {
		t.Fatalf("unexpected sanitized description: %q", preview.Feed.Description)
	}
	if len(preview.Episodes) != 1 {
		t.Fatalf("episodes len = %d", len(preview.Episodes))
	}
	ep := preview.Episodes[0]
	if ep.URL != "https://example.test/feeds/audio/ep1.mp3" || ep.DurationMs != (3600+120+3)*1000 || ep.Bytes != 4096 {
		t.Fatalf("unexpected episode: %+v", ep)
	}
	if ep.ChaptersURL != "https://example.test/feeds/chapters.json" || len(ep.Chapters) != 2 {
		t.Fatalf("unexpected chapters: url=%q list=%+v", ep.ChaptersURL, ep.Chapters)
	}
	if len(ep.Transcripts) != 1 || ep.Transcripts[0].URL != "https://example.test/feeds/captions.vtt" || ep.Transcripts[0].Language != "zh" {
		t.Fatalf("unexpected transcripts: %+v", ep.Transcripts)
	}
	if !strings.Contains(ep.Description, "• Point A") {
		t.Fatalf("expected bullet list in show notes: %q", ep.Description)
	}

	// Atom with <source> metadata must not leak into entry fields.
	atom := `<feed xmlns="http://www.w3.org/2005/Atom" xml:base="https://atom.test/base/">
	  <title>Atom Show</title>
	  <author><name>Atom Host</name></author>
	  <logo>cover.png</logo>
	  <entry>
	    <source><id>src-id</id><title>Src Title</title><link rel="enclosure" href="src.mp3" type="audio/mpeg"/></source>
	    <id>entry-1</id>
	    <title>Entry One</title>
	    <published>2026-01-01T00:00:00Z</published>
	    <link rel="enclosure" href="ep1.mp3" type="audio/mpeg"/>
	  </entry>
	</feed>`
	atomPreview, err := ParseFeed([]byte(atom), mustURL(t, "https://atom.test/feed.xml"))
	if err != nil {
		t.Fatalf("ParseFeed Atom: %v", err)
	}
	if atomPreview.Feed.Author != "Atom Host" || atomPreview.Episodes[0].GUID != "entry-1" || atomPreview.Episodes[0].URL != "https://atom.test/base/ep1.mp3" {
		t.Fatalf("atom isolation failed: %+v", atomPreview)
	}

	// Reject DTD declarations.
	dtd := `<?xml version="1.0"?><!DOCTYPE rss [<!ENTITY xxe "bad">]><rss><channel><title>X</title><item><enclosure url="https://a/b.mp3"/></item></channel></rss>`
	if _, err := ParseFeed([]byte(dtd), mustURL(t, "https://a/f")); err == nil {
		t.Fatal("expected DTD feed to be rejected")
	}
}

func TestFetchConditionalRedirectsAndDiscover(t *testing.T) {
	var hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old.xml":
			w.Header().Set("Location", "/new.xml")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/new.xml":
			hits.Add(1)
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"v1"`)
			fmt.Fprint(w, `<rss><channel><title>Moved Show</title><item><guid>1</guid><title>Ep 1</title><enclosure url="/a.mp3" type="audio/mpeg"/></item></channel></rss>`)
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<html><head><link rel="alternate" type="application/rss+xml" href="/new.xml"></head><body>Hi</body></html>`)
		case "/chapters.json":
			fmt.Fprint(w, `{"chapters":[{"startTime":0,"title":"Start"},{"startTime":65.5,"title":"Middle"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.Client().Transport)
	ctx := context.Background()

	preview, notMod, err := c.Fetch(ctx, srv.URL+"/old.xml", nil)
	if err != nil || notMod || preview == nil {
		t.Fatalf("Fetch permanent redirect: preview=%v notMod=%v err=%v", preview, notMod, err)
	}
	if preview.Feed.URL != srv.URL+"/new.xml" || preview.Feed.ETag != `"v1"` {
		t.Fatalf("expected canonical URL & ETag, got %+v", preview.Feed)
	}

	// Second fetch with ETag returns 304.
	_, notMod, err = c.Fetch(ctx, preview.Feed.URL, &preview.Feed)
	if err != nil || !notMod {
		t.Fatalf("expected 304 notModified, got notMod=%v err=%v", notMod, err)
	}

	// HTML feed discovery.
	found, err := c.Discover(ctx, srv.URL+"/page")
	if err != nil || len(found) != 1 || found[0] != srv.URL+"/new.xml" {
		t.Fatalf("Discover HTML: %+v, %v", found, err)
	}

	// Podcasting 2.0 JSON chapters.
	chs, err := c.LoadChapters(ctx, model.PodcastEpisode{ChaptersURL: srv.URL + "/chapters.json"})
	if err != nil || len(chs) != 2 || chs[1].PositionMs != 65500 || chs[1].Title != "Middle" {
		t.Fatalf("LoadChapters: %+v, %v", chs, err)
	}
}

func TestDirectoryChartsSearchCacheAndCooldown(t *testing.T) {
	var chartCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/rss/toppodcasts/"):
			chartCalls.Add(1)
			if strings.Contains(r.URL.Path, "/zz/") {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, `{"feed":{"entry":[
				{"id":{"attributes":{"im:id":"101"}},"im:name":{"label":"Show One"},"im:artist":{"label":"Host 1"},"category":{"attributes":{"label":"Tech"}}},
				{"id":{"attributes":{"im:id":"102"}},"im:name":{"label":"Show Two"},"im:artist":{"label":"Host 2"},"category":{"attributes":{"label":"Tech"}}}
			]}}`)
		case r.URL.Path == "/search":
			fmt.Fprint(w, `{"results":[{"collectionId":101,"collectionName":"Show One","artistName":"Host 1","feedUrl":"https://example.test/101.xml"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.Client().Transport)
	c.appleBase = srv.URL
	ctx := context.Background()

	sub := map[string]string{
		"https://podcasts.apple.com/cn/podcast/id101": "feed-local-101",
		"https://example.test/101.xml":                "feed-local-101",
	}
	res, err := c.Charts(ctx, "cn", "technology", 10, false, sub)
	if err != nil || len(res.Items) != 2 || res.Items[0].ChartRank != 1 || res.Items[0].LocalFeedID != "feed-local-101" {
		t.Fatalf("Charts: %+v, %v", res, err)
	}
	// Cached hit should not hit network again.
	_, err = c.Charts(ctx, "cn", "technology", 10, true, sub)
	if err != nil || chartCalls.Load() != 1 {
		t.Fatalf("expected cached chart hit, calls=%d err=%v", chartCalls.Load(), err)
	}

	// Search annotates local subscriptions.
	found, err := c.Search(ctx, "Show", "CN", 10, sub)
	if err != nil || len(found) != 1 || found[0].LocalFeedID != "feed-local-101" {
		t.Fatalf("Search: %+v, %v", found, err)
	}

	// 429 triggers rate-limit cooldown.
	if _, err := c.Charts(ctx, "zz", "", 10, false, nil); err == nil {
		t.Fatal("expected rate limit error on 429")
	}
}

func TestDirectoryChartsTop200LimitsAndFiltering(t *testing.T) {
	makeEntries := func(count int, mutate func(idx int) string) string {
		var b strings.Builder
		b.WriteString(`{"feed":{"entry":[`)
		for i := 0; i < count; i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			if mutate != nil {
				if custom := mutate(i); custom != "" {
					b.WriteString(custom)
					continue
				}
			}
			fmt.Fprintf(&b, `{"id":{"attributes":{"im:id":"%d"}},"im:name":{"label":"Show %d"},"im:artist":{"label":"Host %d"}}`, 1000+i, i+1, i+1)
		}
		b.WriteString(`]}}`)
		return b.String()
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/us/rss/toppodcasts/limit=200/json":
			// Provide 205 entries to confirm maxChartItems=200 truncation.
			io.WriteString(w, makeEntries(205, nil))
		case "/cn/rss/toppodcasts/limit=200/genre=1511/json":
			// Real-world short chart (e.g., CN Government with 41 entries).
			io.WriteString(w, makeEntries(41, nil))
		case "/gb/rss/toppodcasts/limit=200/json":
			// Empty chart feed.
			io.WriteString(w, `{"feed":{}}`)
		case "/jp/rss/toppodcasts/limit=200/json":
			// Entry 2 invalid (non-numeric ID), entry 3 duplicate of entry 1, entry 4 valid -> ChartRank 1 and 4.
			io.WriteString(w, makeEntries(4, func(i int) string {
				switch i {
				case 1:
					return `{"id":{"attributes":{"im:id":"bad"}},"im:name":{"label":"Invalid"}}`
				case 2:
					return `{"id":{"attributes":{"im:id":"1000"}},"im:name":{"label":"Dup Show"}}`
				default:
					return ""
				}
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.Client().Transport)
	c.appleBase = srv.URL
	ctx := t.Context()

	// 1. Requesting 200 items returns all 200 with ranks 1..200.
	top200, err := c.Charts(ctx, "US", "", 200, false, nil)
	if err != nil {
		t.Fatalf("Charts(200): %v", err)
	}
	if len(top200.Items) != 200 || top200.Items[0].ChartRank != 1 || top200.Items[199].ChartRank != 200 {
		t.Fatalf("unexpected top200: len=%d first=%+v last=%+v", len(top200.Items), top200.Items[0], top200.Items[len(top200.Items)-1])
	}

	// 2. Default limit (0 or >200) falls back to 25 and hits cache.
	defZero, err := c.Charts(ctx, "US", "", 0, false, nil)
	if err != nil || len(defZero.Items) != 25 {
		t.Fatalf("Charts(0): len=%d err=%v", len(defZero.Items), err)
	}
	defOver, err := c.Charts(ctx, "US", "", 201, false, nil)
	if err != nil || len(defOver.Items) != 25 {
		t.Fatalf("Charts(201): len=%d err=%v", len(defOver.Items), err)
	}

	// 3. Random mode on 200 items returns 200 unique items without drops or duplicates.
	rand200, err := c.Charts(ctx, "US", "", 200, true, nil)
	if err != nil || len(rand200.Items) != 200 {
		t.Fatalf("Charts(200, random): len=%d err=%v", len(rand200.Items), err)
	}
	seenIDs := make(map[string]struct{}, 200)
	for _, it := range rand200.Items {
		if _, dup := seenIDs[it.CollectionID]; dup {
			t.Fatalf("duplicate collection ID %s in random 200", it.CollectionID)
		}
		seenIDs[it.CollectionID] = struct{}{}
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 upstream call for cached US chart, got %d", calls.Load())
	}

	// 4. Short chart (41 items) returns all 41 cleanly.
	shortRes, err := c.Charts(ctx, "CN", "government", 200, false, nil)
	if err != nil || len(shortRes.Items) != 41 || shortRes.Items[40].ChartRank != 41 {
		t.Fatalf("short chart: len=%d err=%v", len(shortRes.Items), err)
	}

	// 5. Empty chart returns empty slice without error.
	emptyRes, err := c.Charts(ctx, "GB", "", 200, false, nil)
	if err != nil || len(emptyRes.Items) != 0 {
		t.Fatalf("empty chart: len=%d err=%v", len(emptyRes.Items), err)
	}

	// 6. Invalid/duplicate entries are filtered while preserving original ChartRank.
	filteredRes, err := c.Charts(ctx, "JP", "", 200, false, nil)
	if err != nil || len(filteredRes.Items) != 2 {
		t.Fatalf("filtered chart: len=%d err=%v", len(filteredRes.Items), err)
	}
	if filteredRes.Items[0].ChartRank != 1 || filteredRes.Items[1].ChartRank != 4 {
		t.Fatalf("expected preserved ranks [1, 4], got [%d, %d]", filteredRes.Items[0].ChartRank, filteredRes.Items[1].ChartRank)
	}
}

func TestSearchGroupedChannelsTopResultsAndArtistLookup(t *testing.T) {
	var failEpisodes atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			entity := r.URL.Query().Get("entity")
			if entity == "podcastEpisode" {
				if failEpisodes.Load() {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				fmt.Fprint(w, `{"results":[
					{
						"wrapperType":"podcastEpisode",
						"kind":"podcast-episode",
						"trackId":9001,
						"trackName":"BBC World Report: Morning",
						"collectionId":101,
						"collectionName":"Global News Podcast",
						"feedUrl":"https://example.test/101.xml",
						"collectionViewUrl":"https://podcasts.apple.com/us/podcast/id101",
						"episodeUrl":"https://example.test/ep9001.mp3",
						"artworkUrl600":"https://img.test/101.jpg",
						"description":"<p>Breaking <b>news</b><script>bad()</script> today.</p>",
						"releaseDate":"2026-12-10T08:00:00Z",
						"trackTimeMillis":1800000
					},
					{
						"wrapperType":"podcastEpisode",
						"kind":"podcast-episode",
						"trackId":9002,
						"trackName":"Science Weekly",
						"collectionId":102,
						"collectionName":"BBC Inside Science",
						"feedUrl":"https://example.test/102.xml",
						"episodeUrl":"https://example.test/ep9002.mp3",
						"artworkUrl160":"https://img.test/102.jpg",
						"shortDescription":"Plain episode summary.",
						"releaseDate":"2026-12-09T08:00:00Z",
						"trackTimeMillis":900000
					}
				]}`)
				return
			}
			// entity=podcast
			fmt.Fprint(w, `{"results":[
				{
					"collectionId":101,
					"collectionName":"Global News Podcast",
					"artistId":121676617,
					"artistName":"BBC World Service",
					"artistViewUrl":"https://podcasts.apple.com/us/artist/bbc/121676617",
					"feedUrl":"https://example.test/101.xml",
					"artworkUrl600":"https://img.test/101.jpg",
					"primaryGenreName":"Daily News"
				},
				{
					"collectionId":102,
					"collectionName":"BBC Inside Science",
					"artistName":"BBC World Service",
					"feedUrl":"https://example.test/102.xml",
					"artworkUrl600":"https://img.test/102.jpg",
					"primaryGenreName":"Science"
				},
				{
					"collectionId":103,
					"collectionName":"Solo Self Named",
					"artistName":"Solo Self Named",
					"feedUrl":"https://example.test/103.xml",
					"artworkUrl600":"https://img.test/103.jpg",
					"primaryGenreName":"Society"
				}
			]}`)
		case "/lookup":
			if r.URL.Query().Get("id") != "121676617" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"results":[
				{"wrapperType":"artist","artistId":121676617,"artistName":"BBC World Service"},
				{"wrapperType":"track","kind":"podcast","collectionId":101,"collectionName":"Global News Podcast","artistId":121676617,"artistName":"BBC World Service","feedUrl":"https://example.test/101.xml","artworkUrl600":"https://img.test/101.jpg"},
				{"wrapperType":"track","kind":"podcast","collectionId":104,"collectionName":"6 Minute English","artistId":121676617,"artistName":"BBC World Service","feedUrl":"https://example.test/104.xml","artworkUrl600":"https://img.test/104.jpg"}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.Client().Transport)
	c.appleBase = srv.URL
	ctx := context.Background()
	sub := map[string]string{
		"https://example.test/101.xml": "feed-local-101",
	}

	start := time.Now()
	res, err := c.SearchGrouped(ctx, "BBC", "us", 25, sub)
	if err != nil {
		t.Fatalf("SearchGrouped: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("expected parallel grouped search without 2s throttle stall, took %v", elapsed)
	}
	if res.Country != "US" || len(res.Shows) != 3 || len(res.Episodes) != 2 {
		t.Fatalf("unexpected grouped counts: country=%q shows=%d episodes=%d", res.Country, len(res.Shows), len(res.Episodes))
	}
	// BBC World Service (with and without artistId) must merge into 1 channel with 2 shows;
	// Solo Self Named (no artistId, 1 show, doesn't match query) must be excluded.
	if len(res.Channels) != 1 {
		t.Fatalf("expected 1 merged channel, got %+v", res.Channels)
	}
	ch := res.Channels[0]
	if ch.ArtistID != "121676617" || ch.Name != "BBC World Service" || ch.ShowCount != 2 || len(ch.Artworks) != 2 {
		t.Fatalf("unexpected merged channel: %+v", ch)
	}
	// Episode HTML sanitization & localFeedId annotation.
	ep0 := res.Episodes[0]
	if ep0.LocalFeedID != "feed-local-101" || ep0.DurationMs != 1800000 {
		t.Fatalf("unexpected ep0 metadata: %+v", ep0)
	}
	if strings.Contains(ep0.Description, "<") || strings.Contains(ep0.Description, "bad()") || !strings.Contains(ep0.Description, "Breaking news") {
		t.Fatalf("episode description not sanitized: %q", ep0.Description)
	}
	// TopResults blends show, channel, and episode without aliasing channel slices.
	var seenShow, seenChannel, seenEpisode bool
	for _, tr := range res.TopResults {
		switch tr.Kind {
		case "show":
			seenShow = true
		case "channel":
			seenChannel = true
			if tr.Channel != nil && len(tr.Channel.Artworks) > 0 {
				tr.Channel.Artworks[0] = "mutated"
			}
		case "episode":
			seenEpisode = true
		}
	}
	if !seenShow || !seenChannel || !seenEpisode {
		t.Fatalf("expected blended TopResults (show=%v channel=%v episode=%v): %+v", seenShow, seenChannel, seenEpisode, res.TopResults)
	}
	if res.Channels[0].Artworks[0] == "mutated" {
		t.Fatal("TopResults channel shares Artworks slice backing array with Channels")
	}

	// Partial failure: episodes endpoint fails while shows endpoint succeeds.
	failEpisodes.Store(true)
	c2 := NewClient(srv.Client().Transport)
	c2.appleBase = srv.URL
	resPartial, err := c2.SearchGrouped(ctx, "BBC partial", "us", 10, sub)
	if err != nil {
		t.Fatalf("expected partial fallback when episodes fail, got err: %v", err)
	}
	if len(resPartial.Shows) != 3 || len(resPartial.Episodes) != 0 {
		t.Fatalf("unexpected partial result: shows=%d episodes=%d", len(resPartial.Shows), len(resPartial.Episodes))
	}

	// Artist lookup skips wrapperType=artist row and annotates subscribed shows.
	c3 := NewClient(srv.Client().Transport)
	c3.appleBase = srv.URL
	artistShows, err := c3.LookupArtistShows(ctx, "121676617", "US", 25, sub)
	if err != nil {
		t.Fatalf("LookupArtistShows: %v", err)
	}
	if len(artistShows) != 2 || artistShows[0].LocalFeedID != "feed-local-101" || artistShows[1].CollectionName != "6 Minute English" {
		t.Fatalf("unexpected artist shows: %+v", artistShows)
	}
	if _, err := c.LookupArtistShows(ctx, "bad-id", "US", 25, nil); err == nil {
		t.Fatal("expected invalid artistID to fail")
	}
}

func TestSearchGroupedDoesNotMaskErrorAsEmptySuccess(t *testing.T) {
	t.Run("shows 429 and empty episodes returns ErrRateLimited", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("entity") == "podcast" {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, `{"results":[]}`)
		}))
		defer srv.Close()

		c := NewClient(srv.Client().Transport)
		c.appleBase = srv.URL
		if _, err := c.SearchGrouped(context.Background(), "npr", "US", 25, nil); err != ErrRateLimited {
			t.Fatalf("got err=%v, want ErrRateLimited", err)
		}
	})

	t.Run("empty shows and episodes 500 returns error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("entity") == "podcastEpisode" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, `{"results":[]}`)
		}))
		defer srv.Close()

		c := NewClient(srv.Client().Transport)
		c.appleBase = srv.URL
		if _, err := c.SearchGrouped(context.Background(), "empty", "US", 25, nil); err == nil {
			t.Fatal("expected error when shows are empty and episodes fail")
		}
	})

	t.Run("shows 429 and non-empty episodes degrades gracefully", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("entity") == "podcast" {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, `{"results":[{"trackId":77,"trackName":"Fallback Ep","collectionName":"Some Show","feedUrl":"https://example.test/f.xml"}]}`)
		}))
		defer srv.Close()

		c := NewClient(srv.Client().Transport)
		c.appleBase = srv.URL
		res, err := c.SearchGrouped(context.Background(), "fallback", "US", 25, nil)
		if err != nil {
			t.Fatalf("expected graceful degradation with non-empty episodes, got err=%v", err)
		}
		if len(res.Episodes) != 1 || len(res.TopResults) != 1 || len(res.Warnings) != 1 || res.Warnings[0] != "shows_unavailable" {
			t.Fatalf("unexpected degraded result: %+v", res)
		}
	})

	t.Run("parallel 429 keeps later Retry-After deadline", func(t *testing.T) {
		firstDone := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("entity") == "podcast" {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				close(firstDone)
				return
			}
			select {
			case <-firstDone:
			case <-r.Context().Done():
				return
			}
			time.Sleep(25 * time.Millisecond)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
		}))
		defer srv.Close()

		c := NewClient(srv.Client().Transport)
		c.appleBase = srv.URL
		if _, err := c.SearchGrouped(context.Background(), "parallel429", "US", 25, nil); err != ErrRateLimited {
			t.Fatalf("got err=%v, want ErrRateLimited", err)
		}
		c.dirCache.mu.Lock()
		retryAt := c.dirCache.appleRetryAt
		c.dirCache.mu.Unlock()
		if remaining := time.Until(retryAt); remaining < 30*time.Second {
			t.Fatalf("appleRetryAt shortened by later Retry-After:1, remaining=%v", remaining)
		}
	})
}

func TestTranscriptParseCacheAndImport(t *testing.T) {
	vtt := "WEBVTT\n\nNOTE ignore this\n\n00:00.500 --> 00:02.000\n<b>Hello</b> world\n\n00:02.500 --> 00:05.000\nSecond line\n"
	cues, err := ParseTranscript([]byte(vtt))
	if err != nil || len(cues) != 2 || cues[0].StartMs != 500 || cues[0].Text != "Hello world" {
		t.Fatalf("ParseTranscript VTT: %+v, %v", cues, err)
	}
	srt := "1\r\n00:00:01,250 --> 00:00:03,750\r\nLine 1\r\nLine 2\r\n"
	srtCues, err := ParseTranscript([]byte(srt))
	if err != nil || len(srtCues) != 1 || srtCues[0].StartMs != 1250 || srtCues[0].Text != "Line 1 Line 2" {
		t.Fatalf("ParseTranscript SRT: %+v, %v", srtCues, err)
	}

	dir := t.TempDir()
	srcFile := filepath.Join(dir, "ep.vtt")
	_ = os.WriteFile(srcFile, []byte(vtt), 0o644)

	ep := model.PodcastEpisode{ID: "../unsafe-ep", URL: "https://example.test/a.mp3", Bytes: 1234}
	imported, err := ImportTranscript(dir, ep, srcFile)
	if err != nil || len(imported) != 2 {
		t.Fatalf("ImportTranscript: %+v, %v", imported, err)
	}
	// Remove original file; cached import remains usable offline.
	_ = os.Remove(srcFile)
	c := NewClient(nil)
	loaded, err := c.LoadTranscript(context.Background(), dir, ep)
	if err != nil || len(loaded) != 2 {
		t.Fatalf("LoadTranscript cached: %+v, %v", loaded, err)
	}
	// Changing episode media invalidates cache.
	ep.Bytes = 9999
	if _, err := c.LoadTranscript(context.Background(), dir, ep); err == nil {
		t.Fatal("expected cache miss after media change")
	}
}

func TestOPMLImportAndExport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<rss><channel><title>OPML Show</title><item><guid>1</guid><title>Ep</title><enclosure url="https://example.test/1.mp3" type="audio/mpeg"/></item></channel></rss>`)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	opml := fmt.Sprintf(`<?xml version="1.0"?><opml version="2.0"><body><outline type="rss" text="S1" xmlUrl="%s/feed.xml"/><outline type="rss" text="Dup" xmlUrl="%s/feed.xml"/></body></opml>`, srv.URL, srv.URL)
	c := NewClient(srv.Client().Transport)
	report, err := c.ImportOPML(context.Background(), st, []byte(opml))
	if err != nil || report.Total != 1 || report.Imported != 1 || report.Failed != 0 {
		t.Fatalf("ImportOPML: %+v, %v", report, err)
	}

	outPath := filepath.Join(t.TempDir(), "exported.opml")
	n, err := ExportOPML(st, outPath)
	if err != nil || n != 1 {
		t.Fatalf("ExportOPML: n=%d err=%v", n, err)
	}
	exportedBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	urls, err := ParseOPML(exportedBytes)
	if err != nil || len(urls) != 1 || urls[0] != srv.URL+"/feed.xml" {
		t.Fatalf("re-parsed exported OPML: %+v, %v", urls, err)
	}
}

func TestDownloadManagerRangeResumeValidationAndCleanup(t *testing.T) {
	audioPayload := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 4096)...)
	for i := 10; i < len(audioPayload); i++ {
		audioPayload[i] = byte(i % 251)
	}
	var rangeSeen atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.mp3":
			w.Header().Set("Content-Type", "audio/mpeg")
			w.Header().Set("ETag", `"etag-1"`)
			if r.Header.Get("Range") != "" {
				rangeSeen.Store(true)
			}
			http.ServeContent(w, r, "ok.mp3", time.Unix(1700000000, 0), strings.NewReader(string(audioPayload)))
		case "/html.mp3":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><body>403 Forbidden</body></html>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: srv.URL + "/rss.xml", Title: "DL Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ok", Title: "OK Ep", URL: srv.URL + "/ok.mp3", Mime: "audio/mpeg", Bytes: int64(len(audioPayload))},
			{GUID: "bad", Title: "Bad Ep", URL: srv.URL + "/html.mp3", Mime: "audio/mpeg"},
		},
	}, srv.URL+"/rss.xml")
	if err != nil {
		t.Fatal(err)
	}
	eps, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || len(eps.Items) != 2 {
		t.Fatalf("list episodes: %+v, %v", eps, err)
	}
	var okEp, badEp model.PodcastEpisodeDetail
	for _, ep := range eps.Items {
		if ep.GUID == "ok" {
			okEp = ep
		} else {
			badEp = ep
		}
	}

	c := NewClient(srv.Client().Transport)
	mgr := NewManager(ManagerConfig{
		Store:   st,
		Client:  c,
		DataDir: dir,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	// Seed a partial .part file + matching strong ETag to verify HTTP Range resume!
	dlDir := mgr.DownloadDir()
	_ = os.MkdirAll(filepath.Join(dlDir, ".staging"), 0o755)
	_ = os.WriteFile(stagingPath(dlDir, okEp.ID), audioPayload[:1024], 0o644)
	_ = st.SavePodcastDownload(model.PodcastDownload{
		EpisodeID:  okEp.ID,
		State:      model.DownloadPaused,
		URL:        okEp.URL,
		Media:      okEp.Media(),
		Bytes:      1024,
		TotalBytes: int64(len(audioPayload)),
		ETag:       `"etag-1"`,
		Generation: 1,
	})

	if _, err := mgr.EnqueueDownload(okEp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.EnqueueDownload(badEp.ID); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		d1, _, _ := st.GetPodcastDownload(okEp.ID)
		d2, _, _ := st.GetPodcastDownload(badEp.ID)
		if d1.State == model.DownloadComplete && d2.State == model.DownloadFailed {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	d1, _, _ := st.GetPodcastDownload(okEp.ID)
	if d1.State != model.DownloadComplete || d1.OfflinePath(okEp.PodcastEpisode) == "" {
		t.Fatalf("expected okEp complete download, got %+v", d1)
	}
	if !rangeSeen.Load() {
		t.Fatal("expected HTTP Range resume request for partial download")
	}
	d2, _, _ := st.GetPodcastDownload(badEp.ID)
	if d2.State != model.DownloadFailed || d2.Error != ErrInvalidAudio.Error() {
		t.Fatalf("expected HTML error page rejected as invalid audio, got %+v", d2)
	}

	// Verify download stats & removal.
	stats, err := mgr.DownloadStats()
	if err != nil || stats.Completed != 1 || stats.Bytes < int64(len(audioPayload)) {
		t.Fatalf("DownloadStats: %+v, %v", stats, err)
	}
	if err := mgr.RemoveDownload(okEp.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d1.Path); !os.IsNotExist(err) {
		t.Fatalf("expected downloaded file removed, stat err=%v", err)
	}
}

func TestDownloadEarlyMkdirFailureDoesNotSpinHotLoop(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Point download directory at a regular file so os.MkdirAll fails immediately.
	blockingFile := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}

	feed, err := st.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.test/rss.xml", Title: "Broken Dir Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "ep1", Title: "Ep 1", URL: "https://example.test/ep1.mp3", Mime: "audio/mpeg"},
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	eps, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || len(eps.Items) != 1 {
		t.Fatalf("list: %+v, %v", eps, err)
	}
	ep := eps.Items[0]

	var failedEvents atomic.Int32
	mgr := NewManager(ManagerConfig{
		Store:       st,
		Client:      NewClient(nil),
		DataDir:     dir,
		DownloadDir: func() string { return blockingFile },
		OnProgress: func(ev DownloadProgressEvent) {
			if ev.State == model.DownloadFailed {
				failedEvents.Add(1)
			}
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	if _, err := mgr.EnqueueDownload(ep.ID); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		dl, found, _ := st.GetPodcastDownload(ep.ID)
		if found && dl.State == model.DownloadFailed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Let the loop settle briefly and confirm it did NOT keep re-claiming in a hot loop.
	time.Sleep(150 * time.Millisecond)

	dl, found, err := st.GetPodcastDownload(ep.ID)
	if err != nil || !found || dl.State != model.DownloadFailed || dl.Error == "" {
		t.Fatalf("expected single transition to DownloadFailed, got %+v (found=%v err=%v)", dl, found, err)
	}
	if dl.Generation != 2 {
		t.Fatalf("expected generation=2 (enqueue + single claim), got %d (possible hot loop)", dl.Generation)
	}
	if n := failedEvents.Load(); n != 1 {
		t.Fatalf("expected exactly 1 failed event, got %d", n)
	}
}

func TestDownload206ContentRangeValidationRejectsTruncatedAndMismatched(t *testing.T) {
	audioPayload := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 990)...) // 1000 bytes total
	for i := 10; i < len(audioPayload); i++ {
		audioPayload[i] = byte(i % 251)
	}

	cases := []struct {
		name         string
		contentRange string
		body         []byte
	}{
		{
			name:         "partial sub-range not reaching EOF",
			contentRange: "bytes 100-199/1000",
			body:         audioPayload[100:200],
		},
		{
			name:         "mismatched start offset",
			contentRange: "bytes 0-999/1000",
			body:         audioPayload,
		},
		{
			name:         "unknown total length",
			contentRange: "bytes 100-999/*",
			body:         audioPayload[100:],
		},
		{
			name:         "missing content-range header",
			contentRange: "",
			body:         audioPayload[100:],
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "audio/mpeg")
				w.Header().Set("ETag", `"etag-range"`)
				if tc.contentRange != "" {
					w.Header().Set("Content-Range", tc.contentRange)
				}
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(tc.body)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()

			dir := t.TempDir()
			st, err := store.Open(filepath.Join(dir, "radio.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()

			feed, err := st.SubscribePodcast(model.PodcastPreview{
				Feed: model.PodcastFeed{URL: srv.URL + "/rss.xml", Title: "Range Pod"},
				Episodes: []model.PodcastEpisode{
					{GUID: "ep1", Title: "Ep 1", URL: srv.URL + "/ep1.mp3", Mime: "audio/mpeg", Bytes: 1000},
				},
			}, "")
			if err != nil {
				t.Fatal(err)
			}
			eps, _ := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
			ep := eps.Items[0]

			mgr := NewManager(ManagerConfig{
				Store:   st,
				Client:  NewClient(srv.Client().Transport),
				DataDir: dir,
			})
			dlDir := mgr.DownloadDir()
			_ = os.MkdirAll(filepath.Join(dlDir, ".staging"), 0o755)
			_ = os.WriteFile(stagingPath(dlDir, ep.ID), audioPayload[:100], 0o644)

			claimed := model.PodcastDownload{
				EpisodeID:  ep.ID,
				State:      model.DownloadDownloading,
				URL:        ep.URL,
				Media:      ep.Media(),
				Bytes:      100,
				TotalBytes: 1000,
				ETag:       `"etag-range"`,
				Generation: 1,
			}
			if err := st.SavePodcastDownload(claimed); err != nil {
				t.Fatal(err)
			}

			if err := mgr.downloadOne(context.Background(), claimed); err == nil {
				t.Fatalf("expected downloadOne to reject invalid 206 (%s)", tc.name)
			}
			dl, _, _ := st.GetPodcastDownload(ep.ID)
			if dl.State != model.DownloadFailed {
				t.Fatalf("expected DownloadFailed, got %+v", dl)
			}
			if _, statErr := os.Stat(DownloadPath(dlDir, ep.ID)); !os.IsNotExist(statErr) {
				t.Fatalf("truncated/mismatched audio must not be published to final path")
			}
		})
	}
}

func TestRefreshListSingleFeedTimeoutContinuesBatchAndParentCancelAborts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow.xml" {
			select {
			case <-r.Context().Done():
			case <-time.After(400 * time.Millisecond):
			}
			return
		}
		fmt.Fprintf(w, `<rss><channel><title>Show %s</title>
			<item><guid>g-initial</guid><title>Ep 1</title><enclosure url="https://example.test/1.mp3" type="audio/mpeg"/></item>
			<item><guid>g-new</guid><title>Ep 2</title><enclosure url="https://example.test/2.mp3" type="audio/mpeg"/></item>
		</channel></rss>`, r.URL.Path)
	}))
	defer srv.Close()

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Subscribe 6 feeds (spans 2 batches since maxConcurrentRefreshes == 4);
	// feed 0 hits per-request HTTP client timeout while feeds 1..5 succeed.
	var slowFeedID string
	for i := 0; i < 6; i++ {
		feedURL := fmt.Sprintf("%s/ok-%d.xml", srv.URL, i)
		if i == 0 {
			feedURL = srv.URL + "/slow.xml"
		}
		f, err := st.SubscribePodcast(model.PodcastPreview{
			Feed: model.PodcastFeed{URL: feedURL, Title: fmt.Sprintf("Show %d", i)},
			Episodes: []model.PodcastEpisode{
				{GUID: "g-initial", Title: "Ep 1", URL: "https://example.test/1.mp3"},
			},
		}, "")
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			slowFeedID = f.ID
		}
	}

	client := NewClient(srv.Client().Transport)
	client.http.Timeout = 80 * time.Millisecond
	mgr := NewManager(ManagerConfig{
		Store:   st,
		Client:  client,
		DataDir: dir,
	})

	results, err := mgr.RefreshFeeds(context.Background(), "")
	if err != nil {
		t.Fatalf("expected batch refresh to continue past single feed timeout, got err=%v", err)
	}
	if len(results) != 6 {
		t.Fatalf("expected 6 results, got %d: %+v", len(results), results)
	}
	okCount := 0
	failCount := 0
	for _, r := range results {
		if r.FeedID == slowFeedID {
			if r.OK || r.Error == "" {
				t.Fatalf("expected slow feed failure result, got %+v", r)
			}
			failCount++
		} else {
			if !r.OK || r.NewEpisodes != 1 {
				t.Fatalf("expected healthy feed to refresh with 1 new episode, got %+v", r)
			}
			okCount++
		}
	}
	if failCount != 1 || okCount != 5 {
		t.Fatalf("unexpected counts: fail=%d ok=%d", failCount, okCount)
	}
	slowFeed, err := st.GetPodcastFeed(slowFeedID)
	if err != nil || slowFeed.Failures != 1 || slowFeed.Error == "" {
		t.Fatalf("expected slow feed error/backoff recorded, got %+v (err=%v)", slowFeed, err)
	}

	// Parent context cancellation MUST still abort the batch.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := mgr.RefreshFeeds(canceledCtx, ""); err != context.Canceled {
		t.Fatalf("expected context.Canceled for canceled parent ctx, got %v", err)
	}
}

func TestOPMLImportContinuesAfterSingleFeedTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			select {
			case <-r.Context().Done():
			case <-time.After(350 * time.Millisecond):
			}
			return
		}
		fmt.Fprint(w, `<rss><channel><title>Healthy OPML Show</title><item><guid>1</guid><title>Ep 1</title><enclosure url="https://example.com/audio.mp3" type="audio/mpeg"/></item></channel></rss>`)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	c := NewClient(srv.Client().Transport)
	c.http.Timeout = 80 * time.Millisecond
	c.noRedir.Timeout = 80 * time.Millisecond
	opml := fmt.Sprintf(`<opml version="2.0"><body><outline xmlUrl="%s/slow"/><outline xmlUrl="%s/ok"/></body></opml>`, srv.URL, srv.URL)
	report, err := c.ImportOPML(context.Background(), st, []byte(opml))
	if err != nil || report.Cancelled || report.Imported != 1 || report.Failed != 1 {
		t.Fatalf("unexpected OPML timeout report=%+v err=%v", report, err)
	}
}

func buildLargeRSS(t *testing.T, title, newFeedURL string, episodes, descBytes int) string {
	t.Helper()
	var b strings.Builder
	b.Grow(episodes*(descBytes+256) + 512)
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd"><channel>`)
	fmt.Fprintf(&b, `<title>%s</title><description><p>Show summary</p></description>`, title)
	if newFeedURL != "" {
		fmt.Fprintf(&b, `<itunes:new-feed-url>%s</itunes:new-feed-url>`, newFeedURL)
	}
	pad := strings.Repeat("x", descBytes)
	for i := 1; i <= episodes; i++ {
		fmt.Fprintf(&b, `<item><guid>ep-%d</guid><title>Episode %d</title><pubDate>Mon, 02 Jan 2026 15:04:05 UTC</pubDate><itunes:duration>10:00</itunes:duration><enclosure url="https://example.test/ep-%d.mp3" type="audio/mpeg" length="1024"/><description><![CDATA[<p>Notes %d %s</p>]]></description></item>`, i, i, i, i, pad)
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

type failingReader struct {
	prefix []byte
	offset int
	err    error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.offset < len(f.prefix) {
		n := copy(p, f.prefix[f.offset:])
		f.offset += n
		return n, nil
	}
	return 0, f.err
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type countingReadCloser struct {
	r      io.Reader
	read   atomic.Int64
	closed atomic.Bool
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	if c.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	n, err := c.r.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func (c *countingReadCloser) Close() error {
	c.closed.Store(true)
	return nil
}

func TestLargeRSSStreamingFetchPreviewAndLimits(t *testing.T) {
	// ~11 MiB feed (exceeds legacy 10 MiB limit, well below 50 MiB maxRSSFeedBytes).
	largeFeed := buildLargeRSS(t, "Large Daily Show", "", 1150, 9600)
	if len(largeFeed) <= maxFeedBytes {
		t.Fatalf("expected test feed > 10 MiB, got %d bytes", len(largeFeed))
	}

	// Exact 8 valid episodes + 1 text-only item without enclosure -> must NOT be marked truncated.
	exactEight := buildLargeRSS(t, "Exact Eight", "", 8, 64)
	exactEight = strings.Replace(exactEight, `</channel>`, `<item><guid>notice</guid><title>Text Notice</title></item></channel>`, 1)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/large.xml":
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, largeFeed)
		case "/exact8.xml":
			_, _ = io.WriteString(w, exactEight)
		case "/moved.xml":
			_, _ = io.WriteString(w, buildLargeRSS(t, "Old Show", srv.URL+"/target.xml", 12, 128))
		case "/target.xml":
			_, _ = io.WriteString(w, buildLargeRSS(t, "Moved Target Show", "", 12, 128))
		case "/oversized-header.xml":
			w.Header().Set("Content-Length", strconv.FormatInt(maxRSSFeedBytes+1, 10))
			w.WriteHeader(http.StatusOK)
		case "/big-html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<html><head><link rel="alternate" type="application/rss+xml" href="/large.xml"></head><body>%s</body></html>`, strings.Repeat("b", maxDiscoverHTMLBytes+64*1024))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.Client().Transport)
	ctx := context.Background()

	// 1. Full Fetch succeeds on >10 MiB feed.
	full, notMod, err := c.Fetch(ctx, srv.URL+"/large.xml", nil)
	if err != nil || notMod || full == nil {
		t.Fatalf("Fetch(large.xml): preview=%v notMod=%v err=%v", full, notMod, err)
	}
	if full.Feed.Title != "Large Daily Show" || len(full.Episodes) != 1150 || full.EpisodesTruncated {
		t.Fatalf("unexpected full fetch result: title=%q episodes=%d truncated=%v", full.Feed.Title, len(full.Episodes), full.EpisodesTruncated)
	}
	if full.Episodes[0].Description == "" {
		t.Fatal("expected full Fetch to preserve episode description")
	}

	// 2. FetchPreview stops early on huge streamed feed, skips episode descriptions,
	// preserves feed description, and closes the body after reading only the leading prefix.
	streamedFeed := buildLargeRSS(t, "Streamed Big Show", "", 400, 16*1024)
	streamBody := &countingReadCloser{r: strings.NewReader(streamedFeed)}
	streamClient := NewClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/rss+xml"}},
			Body:       streamBody,
			Request:    req,
		}, nil
	}))
	prev, _, err := streamClient.FetchPreview(ctx, "https://stream.test/feed.xml", DefaultPreviewEpisodes)
	if err != nil || prev == nil {
		t.Fatalf("FetchPreview(stream.test): %v", err)
	}
	if prev.Feed.Title != "Streamed Big Show" || prev.Feed.Description != "Show summary" {
		t.Fatalf("unexpected preview feed metadata: %+v", prev.Feed)
	}
	if len(prev.Episodes) != DefaultPreviewEpisodes || !prev.EpisodesTruncated {
		t.Fatalf("expected %d truncated episodes, got len=%d truncated=%v", DefaultPreviewEpisodes, len(prev.Episodes), prev.EpisodesTruncated)
	}
	if prev.Episodes[0].Description != "" {
		t.Fatalf("expected preview to skip episode description, got %q", prev.Episodes[0].Description)
	}
	if !streamBody.closed.Load() {
		t.Fatal("expected FetchPreview to close response body immediately on early-stop")
	}
	// Header + 9 episodes (~150 KiB) + one 32 KiB bufio buffer must stay well under 256 KiB of the ~6.5 MiB body.
	if got := streamBody.read.Load(); got == 0 || got >= 256<<10 {
		t.Fatalf("expected FetchPreview to read < 256 KiB of %d-byte stream, actually read %d bytes", len(streamedFeed), got)
	}

	// 3. Exact 8 valid episodes + non-audio item is NOT truncated.
	exactPrev, _, err := c.FetchPreview(ctx, srv.URL+"/exact8.xml", DefaultPreviewEpisodes)
	if err != nil || exactPrev == nil {
		t.Fatalf("FetchPreview(exact8.xml): %v", err)
	}
	if len(exactPrev.Episodes) != 8 || exactPrev.EpisodesTruncated {
		t.Fatalf("expected 8 non-truncated episodes, got len=%d truncated=%v", len(exactPrev.Episodes), exactPrev.EpisodesTruncated)
	}

	// 4. FetchPreview still follows <itunes:new-feed-url>.
	movedPrev, _, err := c.FetchPreview(ctx, srv.URL+"/moved.xml", DefaultPreviewEpisodes)
	if err != nil || movedPrev == nil {
		t.Fatalf("FetchPreview(moved.xml): %v", err)
	}
	if movedPrev.Feed.Title != "Moved Target Show" || movedPrev.Feed.URL != srv.URL+"/target.xml" || !movedPrev.EpisodesTruncated {
		t.Fatalf("unexpected moved preview: %+v", movedPrev)
	}

	// 5. Oversized Content-Length fails fast with ErrLimit on both Fetch and FetchPreview.
	if _, _, err := c.Fetch(ctx, srv.URL+"/oversized-header.xml", nil); !errors.Is(err, ErrLimit) {
		t.Fatalf("expected ErrLimit for oversized Fetch, got %v", err)
	}
	if _, _, err := c.FetchPreview(ctx, srv.URL+"/oversized-header.xml", DefaultPreviewEpisodes); !errors.Is(err, ErrLimit) {
		t.Fatalf("expected ErrLimit for oversized FetchPreview, got %v", err)
	}

	// 6. Streamed byte limit enforcement in parseFeedReader returns ErrLimit.
	if _, err := parseFeedReader(strings.NewReader(exactEight), mustURL(t, "https://example.test/small.xml"), parseOptions{maxBytes: 256}); !errors.Is(err, ErrLimit) {
		t.Fatalf("expected ErrLimit when stream exceeds maxBytes, got %v", err)
	}

	// 7. Underlying stream read error is preserved (not masked as ErrInvalidFeed).
	sentinel := errors.New("boom-read-error")
	fr := &failingReader{prefix: []byte(`<rss><channel><title>Broken</title>`), err: sentinel}
	if _, err := parseFeedReader(fr, mustURL(t, "https://example.test/fail.xml"), parseOptions{maxBytes: maxRSSFeedBytes}); !errors.Is(err, sentinel) {
		t.Fatalf("expected underlying read error %v, got %v", sentinel, err)
	}

	// 8. Discover handles >10 MiB direct RSS and >4 MiB HTML page cleanly.
	directFound, err := c.Discover(ctx, srv.URL+"/large.xml")
	if err != nil || len(directFound) != 1 || directFound[0] != srv.URL+"/large.xml" {
		t.Fatalf("Discover(large.xml): %+v, %v", directFound, err)
	}
	htmlFound, err := c.Discover(ctx, srv.URL+"/big-html")
	if err != nil || len(htmlFound) != 1 || htmlFound[0] != srv.URL+"/large.xml" {
		t.Fatalf("Discover(big-html): %+v, %v", htmlFound, err)
	}
}

func TestFeedRootErrorAndSinglePassHTMLDiscovery(t *testing.T) {
	ctx := context.Background()

	// 1. Recognizing <rss> immediately disables and releases captureReader buffer.
	largeFeed := buildLargeRSS(t, "Normal Large", "", 20, 4096)
	capR := &captureReader{r: strings.NewReader(largeFeed), limit: maxDiscoverHTMLBytes}
	if _, err := parseFeedReader(capR, mustURL(t, "https://example.test/normal.xml"), parseOptions{
		maxBytes:   maxRSSFeedBytes,
		onFeedRoot: capR.disable,
	}); err != nil {
		t.Fatalf("parseFeedReader(normal): %v", err)
	}
	if !capR.disabled || capR.buf.Len() != 0 {
		t.Fatalf("expected captureReader disabled and cleared after <rss> root, disabled=%v len=%d", capR.disabled, capR.buf.Len())
	}

	// 2. RSS with recognized <rss> root but 0 enclosures or corrupted tail returns
	// ErrInvalidFeed marked as IsInvalidFeedDocument, with exact legacy error string.
	var noEnclBuilder strings.Builder
	noEnclBuilder.WriteString(`<rss version="2.0"><channel><title>No Audio</title>`)
	pad := strings.Repeat("d", 11*1024)
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&noEnclBuilder, `<item><guid>n-%d</guid><title>Text %d</title><description>%s</description></item>`, i, i, pad)
	}
	noEnclBuilder.WriteString(`</channel></rss>`)
	noEnclRSS := noEnclBuilder.String()

	tailBrokenRSS := buildLargeRSS(t, "Tail Broken", "", 30, 1024)
	tailBrokenRSS = strings.TrimSuffix(tailBrokenRSS, `</channel></rss>`) + `<item><broken`

	var noEnclHits, tailHits, redirPageHits, multiPageHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/no-enclosure.xml":
			noEnclHits.Add(1)
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, noEnclRSS)
		case "/tail-broken.xml":
			tailHits.Add(1)
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, tailBrokenRSS)
		case "/old-page":
			w.Header().Set("Location", "/blog/page")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/blog/page":
			redirPageHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<!DOCTYPE html><html><head><link rel="alternate" type="application/rss+xml" href="../feed.xml"></head><body>Blog</body></html>`)
		case "/multi-page":
			multiPageHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><head><link rel="alternate" type="application/rss+xml" href="/a.xml"><link rel="alternate" type="application/atom+xml" href="/b.xml"></head></html>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.Client().Transport)

	for _, tc := range []struct {
		name string
		fn   func() error
	}{
		{"preview no-enclosure", func() error {
			_, _, err := c.FetchPreviewWithDiscovery(ctx, srv.URL+"/no-enclosure.xml", DefaultPreviewEpisodes)
			return err
		}},
		{"subscribe no-enclosure", func() error { _, _, err := c.FetchWithDiscovery(ctx, srv.URL+"/no-enclosure.xml"); return err }},
	} {
		err := tc.fn()
		if !errors.Is(err, ErrInvalidFeed) || !IsInvalidFeedDocument(err) || err.Error() != ErrInvalidFeed.Error() {
			t.Fatalf("%s: expected wrapped ErrInvalidFeed document error, got %v (isDoc=%v)", tc.name, err, IsInvalidFeedDocument(err))
		}
	}
	if got := noEnclHits.Load(); got != 2 {
		t.Fatalf("expected 1 hit per call (2 total) for no-enclosure RSS, got %d", got)
	}

	if _, _, err := c.FetchWithDiscovery(ctx, srv.URL+"/tail-broken.xml"); !errors.Is(err, ErrInvalidFeed) || !IsInvalidFeedDocument(err) || err.Error() != ErrInvalidFeed.Error() {
		t.Fatalf("tail-broken: expected wrapped ErrInvalidFeed document error, got %v", err)
	}
	if got := tailHits.Load(); got != 1 {
		t.Fatalf("expected 1 hit for tail-broken RSS, got %d", got)
	}

	// Discover on invalid <rss> skips HTML drain and returns empty without error.
	if found, err := c.Discover(ctx, srv.URL+"/no-enclosure.xml"); err != nil || len(found) != 0 {
		t.Fatalf("Discover(no-enclosure.xml): found=%+v err=%v", found, err)
	}

	// 3. Single-pass HTML discovery follows redirects and resolves relative links in 1 GET.
	discPrev, _, err := c.FetchPreviewWithDiscovery(ctx, srv.URL+"/old-page", DefaultPreviewEpisodes)
	if err != nil || discPrev == nil || len(discPrev.CandidateURLs) != 1 || discPrev.CandidateURLs[0] != srv.URL+"/feed.xml" {
		t.Fatalf("FetchPreviewWithDiscovery(old-page): preview=%+v err=%v", discPrev, err)
	}
	if got := redirPageHits.Load(); got != 1 {
		t.Fatalf("expected 1 hit to redirected HTML page, got %d", got)
	}

	// Multi-candidate webpage returns all candidates in 1 GET.
	multiPrev, _, err := c.FetchPreviewWithDiscovery(ctx, srv.URL+"/multi-page", DefaultPreviewEpisodes)
	if err != nil || multiPrev == nil || len(multiPrev.CandidateURLs) != 2 || multiPrev.CandidateURLs[0] != srv.URL+"/a.xml" || multiPrev.CandidateURLs[1] != srv.URL+"/b.xml" {
		t.Fatalf("FetchPreviewWithDiscovery(multi-page): preview=%+v err=%v", multiPrev, err)
	}
	if got := multiPageHits.Load(); got != 1 {
		t.Fatalf("expected 1 hit to multi-candidate HTML page, got %d", got)
	}

	// 4. Mid-read error during HTML discovery drain is propagated (never masked as ErrInvalidFeed).
	htmlReadErr := errors.New("html-stream-reset")
	htmlErrClient := NewClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		// Prefix larger than bufio.Reader's 32 KiB initial read isn't needed; failingReader returns
		// <html>... on first read and htmlReadErr on the drain read.
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/html"}},
			Body: io.NopCloser(&failingReader{
				prefix: []byte(`<!DOCTYPE html><html><head><link rel="alternate" type="application/rss+xml" href="/f.xml"></head>`),
				err:    htmlReadErr,
			}),
			Request: req,
		}, nil
	}))
	if _, _, err := htmlErrClient.FetchPreviewWithDiscovery(ctx, "https://broken-html.test/", DefaultPreviewEpisodes); !errors.Is(err, htmlReadErr) {
		t.Fatalf("expected HTML read error %v, got %v", htmlReadErr, err)
	}
	if _, _, err := htmlErrClient.FetchWithDiscovery(ctx, "https://broken-html.test/"); !errors.Is(err, htmlReadErr) {
		t.Fatalf("expected HTML read error %v on FetchWithDiscovery, got %v", htmlReadErr, err)
	}

	// 5. A legal io.Reader returning (n > 0, non-EOF err) on the first Read followed
	// by EOF must propagate that error in Discover, FetchPreviewWithDiscovery, and FetchWithDiscovery.
	dataAndErr := errors.New("html-data-and-error")
	dataAndErrClient := NewClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/html"}},
			Body: io.NopCloser(&dataAndErrorReader{
				data: []byte(`<!DOCTYPE html><html><head><link rel="alternate" type="application/rss+xml" href="/url.xml"></head></html>`),
				err:  dataAndErr,
			}),
			Request: req,
		}, nil
	}))
	if urls, err := dataAndErrClient.Discover(ctx, "https://data-and-err.test/"); !errors.Is(err, dataAndErr) {
		t.Fatalf("Discover(data-and-err): expected %v, got urls=%+v err=%v", dataAndErr, urls, err)
	}
	if prev, _, err := dataAndErrClient.FetchPreviewWithDiscovery(ctx, "https://data-and-err.test/", DefaultPreviewEpisodes); !errors.Is(err, dataAndErr) {
		t.Fatalf("FetchPreviewWithDiscovery(data-and-err): expected %v, got prev=%+v err=%v", dataAndErr, prev, err)
	}
	if prev, _, err := dataAndErrClient.FetchWithDiscovery(ctx, "https://data-and-err.test/"); !errors.Is(err, dataAndErr) {
		t.Fatalf("FetchWithDiscovery(data-and-err): expected %v, got prev=%+v err=%v", dataAndErr, prev, err)
	}
}

func TestFetchAppleShow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		id := r.URL.Query().Get("id")
		if id == "999999" {
			_, _ = io.WriteString(w, `{"resultCount":1,"results":[{"wrapperType":"track","kind":"podcast","collectionId":999999,"collectionName":"Apple Only Show"}]}`)
			return
		}
		if id == "12345" {
			_, _ = io.WriteString(w, `{
				"resultCount": 2,
				"results": [
					{"wrapperType":"track","kind":"podcast","collectionId":12345,"collectionName":"Small Apple Show","artistName":"Host","trackCount":1},
					{"wrapperType":"podcastEpisode","kind":"podcast-episode","trackId":1,"trackName":"Only Ep","episodeGuid":"only-1","episodeUrl":"https://media.example.test/only.mp3","releaseDate":"2026-12-10T12:00:00Z"}
				]
			}`)
			return
		}
		if id == "1559695855" {
			_, _ = io.WriteString(w, `{
				"resultCount": 3,
				"results": [
					{
						"wrapperType": "track",
						"kind": "podcast",
						"collectionId": 1559695855,
						"collectionName": "知行小酒馆",
						"artistName": "有知有行",
						"artworkUrl600": "https://art.example.test/cover.jpg",
						"feedUrl": "https://feed.xyzfm.space/j8yp8gxkmgqr",
						"collectionViewUrl": "https://podcasts.apple.com/cn/podcast/show/id1559695855?uo=4",
						"trackCount": 262
					},
					{
						"wrapperType": "podcastEpisode",
						"kind": "podcast-episode",
						"trackId": 10001,
						"trackName": "E262 Episode",
						"episodeGuid": "guid-262",
						"episodeUrl": "https://media.xyzcdn.net/ep262.m4a",
						"episodeContentType": "audio",
						"episodeFileExtension": "m4a",
						"releaseDate": "2026-12-11T12:00:00Z",
						"trackTimeMillis": 4093000,
						"description": "Line 1\nLine 2",
						"trackViewUrl": "https://podcasts.apple.com/cn/podcast/ep/id1559695855?i=10001"
					},
					{
						"wrapperType": "podcastEpisode",
						"kind": "podcast-episode",
						"trackId": 10002,
						"trackName": "E261 Episode",
						"episodeUrl": "https://media.xyzcdn.net/ep261.mp3",
						"episodeFileExtension": "mp3",
						"releaseDate": "2026-12-02T12:00:00Z",
						"trackTimeMillis": 3000000
					}
				]
			}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewClient(srv.Client().Transport)
	c.appleBase = srv.URL
	ctx := context.Background()

	prev, aliases, err := c.FetchAppleShow(ctx, "https://podcasts.apple.com/cn/podcast/id1559695855", 50)
	if err != nil {
		t.Fatalf("FetchAppleShow: %v", err)
	}
	if prev.Feed.Title != "知行小酒馆" || prev.Feed.Author != "有知有行" || prev.Feed.URL != "https://podcasts.apple.com/cn/podcast/id1559695855" {
		t.Fatalf("unexpected feed metadata: %+v", prev.Feed)
	}
	if !prev.EpisodesTruncated || prev.EpisodesCap != maxAppleLookupEpisodes || len(prev.Episodes) != 2 {
		t.Fatalf("expected 2 episodes with truncated=true cap=%d (trackCount=262, limit=50), got len=%d truncated=%v cap=%d", maxAppleLookupEpisodes, len(prev.Episodes), prev.EpisodesTruncated, prev.EpisodesCap)
	}
	if prev.Episodes[0].GUID != "guid-262" || prev.Episodes[0].Mime != "audio/mp4" || prev.Episodes[0].Description != "Line 1\n\nLine 2" {
		t.Fatalf("unexpected ep0: %+v", prev.Episodes[0])
	}
	if prev.Episodes[1].GUID != "apple:10002" || prev.Episodes[1].Mime != "audio/mpeg" {
		t.Fatalf("unexpected ep1: %+v", prev.Episodes[1])
	}
	joinedAliases := strings.Join(aliases, ",")
	if !strings.Contains(joinedAliases, "https://feed.xyzfm.space/j8yp8gxkmgqr") {
		t.Fatalf("expected upstream feedUrl in aliases, got %+v", aliases)
	}

	// Full lookup (limit=0 -> 200) does not claim truncated because Apple caps at 200,
	// but DOES report EpisodesCap so the UI indicates the directory cap instead of claiming a full feed.
	fullPrev, _, err := c.FetchAppleShow(ctx, "https://podcasts.apple.com/cn/podcast/id1559695855", 0)
	if err != nil {
		t.Fatalf("FetchAppleShow(0): %v", err)
	}
	if fullPrev.EpisodesTruncated || fullPrev.EpisodesCap != maxAppleLookupEpisodes {
		t.Fatalf("expected full Apple lookup (limit=0) truncated=false cap=%d, got truncated=%v cap=%d", maxAppleLookupEpisodes, fullPrev.EpisodesTruncated, fullPrev.EpisodesCap)
	}

	// Show within Apple's directory cap reports neither truncated nor capped.
	smallPrev, _, err := c.FetchAppleShow(ctx, "https://podcasts.apple.com/cn/podcast/id12345", 0)
	if err != nil {
		t.Fatalf("FetchAppleShow(small): %v", err)
	}
	if smallPrev.EpisodesTruncated || smallPrev.EpisodesCap != 0 {
		t.Fatalf("expected small Apple show truncated=false cap=0, got truncated=%v cap=%d", smallPrev.EpisodesTruncated, smallPrev.EpisodesCap)
	}

	// Show with no playable episodes returns ErrNoPublicFeed.
	if _, _, err := c.FetchAppleShow(ctx, "https://podcasts.apple.com/cn/podcast/id999999", 50); !errors.Is(err, ErrNoPublicFeed) {
		t.Fatalf("expected ErrNoPublicFeed for episode-less show, got %v", err)
	}
}

func TestAnnotateMatchesNormalizedAppleIDs(t *testing.T) {
	// Simulate subscribing via Search where RSS succeeded and the Search Apple URL
	// (with slug + ?uo=4) was persisted as an alias.
	subscribed := map[string]string{
		"https://feed.example.test/show.xml":                                "feed-1",
		"https://podcasts.apple.com/cn/podcast/some-slug/id1559695855?uo=4": "feed-1",
	}
	// Charts only carry /cn/podcast/id1559695855 (no slug, no query, no feedUrl).
	chartItems := []model.PodcastDirectoryItem{
		{
			CollectionID:      "1559695855",
			CollectionName:    "知行小酒馆",
			CollectionViewURL: "https://podcasts.apple.com/cn/podcast/id1559695855",
		},
		{
			CollectionID:      "1559695855",
			CollectionName:    "知行小酒馆 (US storefront)",
			CollectionViewURL: "https://podcasts.apple.com/us/podcast/id1559695855",
		},
		{
			CollectionID:      "999999999",
			CollectionName:    "Other Show",
			CollectionViewURL: "https://podcasts.apple.com/cn/podcast/id999999999",
		},
	}
	AnnotateDirectoryItems(chartItems, subscribed)
	if chartItems[0].LocalFeedID != "feed-1" || chartItems[1].LocalFeedID != "feed-1" {
		t.Fatalf("expected normalized Apple ID match for chart items, got %+v", chartItems)
	}
	if chartItems[2].LocalFeedID != "" {
		t.Fatalf("unrelated show should not match, got %+v", chartItems[2])
	}

	searchRes := &model.PodcastSearchResult{
		Episodes: []model.PodcastDirectoryEpisode{
			{
				TrackID:           "ep-1",
				TrackName:         "Ep 1",
				CollectionViewURL: "https://itunes.apple.com/podcast/id1559695855",
			},
		},
	}
	AnnotateSearchResult(searchRes, subscribed)
	if searchRes.Episodes[0].LocalFeedID != "feed-1" {
		t.Fatalf("expected normalized Apple ID match on search episode, got %+v", searchRes.Episodes[0])
	}
}

type dataAndErrorReader struct {
	data []byte
	err  error
	done bool
}

func (r *dataAndErrorReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	n := copy(p, r.data)
	return n, r.err
}

func TestShouldFallbackToAppleDistinguishesPerRequestTimeoutFromCallerCtx(t *testing.T) {
	liveCtx := context.Background()
	if !ShouldFallbackToApple(liveCtx, context.DeadlineExceeded) {
		t.Fatal("expected per-request DeadlineExceeded while caller ctx is live to allow Apple fallback")
	}
	if ShouldFallbackToApple(liveCtx, context.Canceled) {
		t.Fatal("expected context.Canceled to suppress Apple fallback")
	}
	if ShouldFallbackToApple(liveCtx, ErrRateLimited) {
		t.Fatal("expected ErrRateLimited to suppress Apple fallback")
	}
	if ShouldFallbackToApple(liveCtx, nil) {
		t.Fatal("expected nil error to return false")
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if ShouldFallbackToApple(canceledCtx, errors.New("boom")) {
		t.Fatal("expected canceled caller ctx to suppress Apple fallback")
	}

	expiredCtx, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if ShouldFallbackToApple(expiredCtx, context.DeadlineExceeded) {
		t.Fatal("expected expired caller ctx deadline to suppress Apple fallback")
	}
}

func TestManagerEnqueueRefreshRunsImmediatelyEvenWithAutoRefreshDisabled(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `<rss version="2.0"><channel><title>Immediate Sync Show</title><item><guid>e1</guid><title>Ep 1</title><enclosure url="https://example.test/e1.mp3" type="audio/mpeg"/></item></channel></rss>`)
	}))
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	feed, err := st.SubscribePodcastWithAliases(
		model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL:                srv.URL + "/feed.xml",
				Title:              "Immediate Sync Show",
				InitialSyncPending: true,
			},
		},
		srv.URL+"/feed.xml",
	)
	if err != nil {
		t.Fatal(err)
	}

	doneCh := make(chan string, 4)
	mgr := NewManager(ManagerConfig{
		Store:        st,
		Client:       NewClient(srv.Client().Transport),
		DataDir:      t.TempDir(),
		RefreshHours: func() int { return 0 }, // Periodic auto-refresh disabled
		OnChanged: func(reason string) {
			doneCh <- reason
		},
	})
	mgr.Start(context.Background())
	defer mgr.Close()

	// Duplicate enqueue calls for the same feed should coalesce cleanly.
	mgr.EnqueueRefresh(feed)
	mgr.EnqueueRefresh(feed)

	select {
	case reason := <-doneCh:
		if reason != "feeds" {
			t.Fatalf("expected feeds change event, got %q", reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for immediate EnqueueRefresh completion")
	}

	updated, err := st.GetPodcastFeed(feed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.InitialSyncPending {
		t.Fatalf("expected InitialSyncPending cleared after background sync, got %+v", updated)
	}
	page, err := st.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID})
	if err != nil || page.Total != 1 {
		t.Fatalf("expected 1 synced episode, got total=%d err=%v", page.Total, err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected coalesced single RSS fetch, got %d", got)
	}
}
