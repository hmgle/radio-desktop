package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"radio-desktop/internal/model"
)

func syntheticStations(n int) []model.Station {
	countries := []struct{ code, name string }{
		{"US", "United States"}, {"GB", "United Kingdom"}, {"DE", "Germany"},
		{"FR", "France"}, {"JP", "Japan"}, {"CA", "Canada"}, {"AU", "Australia"},
		{"BR", "Brazil"}, {"CN", "China"}, {"ES", "Spain"},
	}
	langs := []string{"english", "german", "french", "japanese", "spanish", "portuguese", "chinese", "italian", "dutch", "russian"}
	tags := []string{"rock", "rockabilly", "rocknroll", "pop", "jazz", "classical", "news", "talk", "electronic", "indie", "ambient", "chillout", "blues", "folk", "metal", "hiphop", "latin", "country", "sports", "dance"}

	stations := make([]model.Station, n)
	for i := range n {
		c := countries[i%len(countries)]
		l1 := langs[i%len(langs)]
		l2 := langs[(i*7+3)%len(langs)]
		t1 := tags[i%len(tags)]
		t2 := tags[(i*13+5)%len(tags)]
		t3 := tags[(i*17+11)%len(tags)]
		name := fmt.Sprintf("Station %05d %s FM", i, t1)
		if i%500 == 0 {
			name = fmt.Sprintf("Midnight Jazz Lounge %05d", i)
		} else if i%500 == 1 {
			name = fmt.Sprintf("北京新闻广播 %05d", i)
		}
		stations[i] = model.Station{
			StationUUID: fmt.Sprintf("st-%06d", i),
			Name:        name,
			URL:         fmt.Sprintf("https://stream.example/%d.mp3", i),
			URLResolved: fmt.Sprintf("https://stream.example/%d.mp3", i),
			Country:     c.name,
			CountryCode: c.code,
			Language:    l1 + "," + l2,
			Tags:        t1 + "," + t2 + "," + t3,
			Codec:       "MP3",
			Bitrate:     uint32(64 + (i%5)*64),
			Votes:       uint64(i % 10000),
			ClickCount:  uint64((i * 31) % 50000),
		}
	}
	return stations
}

func BenchmarkStoreHotPaths(b *testing.B) {
	const numStations = 30000
	stations := syntheticStations(numStations)
	s, err := Open(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })
	if err := s.PublishCatalog(stations); err != nil {
		b.Fatal(err)
	}

	b.Run("SearchText_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			res, err := s.Search(SearchRequest{Query: "midnight jazz", Limit: 50})
			if err != nil || res.Total == 0 {
				b.Fatalf("Search failed: total=%d err=%v", res.Total, err)
			}
		}
	})

	b.Run("SearchTextCJK2Char_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			res, err := s.Search(SearchRequest{Query: "北京", Limit: 50})
			if err != nil || res.Total == 0 {
				b.Fatalf("Search CJK failed: total=%d err=%v", res.Total, err)
			}
		}
	})

	b.Run("SearchTextWide_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			res, err := s.Search(SearchRequest{Query: "rock", Limit: 50})
			if err != nil || res.Total == 0 {
				b.Fatalf("Search wide failed: total=%d err=%v", res.Total, err)
			}
		}
	})

	b.Run("SearchRandom_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			res, err := s.Search(SearchRequest{Sort: "random", Limit: 2})
			if err != nil || len(res.Items) != 2 || res.Total != numStations {
				b.Fatalf("Search random failed: len=%d total=%d err=%v", len(res.Items), res.Total, err)
			}
		}
	})

	b.Run("SearchRandomBrowse_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			res, err := s.Search(SearchRequest{Sort: "random", Limit: 50})
			if err != nil || len(res.Items) != 50 || res.Total != numStations {
				b.Fatalf("Search random browse failed: len=%d total=%d err=%v", len(res.Items), res.Total, err)
			}
		}
	})

	b.Run("SearchRandomFiltered_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			res, err := s.Search(SearchRequest{Sort: "random", Country: "US", Limit: 50})
			if err != nil || len(res.Items) != 50 || res.Total == 0 {
				b.Fatalf("Search random filtered failed: len=%d total=%d err=%v", len(res.Items), res.Total, err)
			}
		}
	})

	b.Run("TagsPrefix_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			f, err := s.Tags("rock", "all", 50)
			if err != nil || len(f) == 0 {
				b.Fatalf("Tags failed: len=%d err=%v", len(f), err)
			}
		}
	})

	b.Run("LanguagesPrefix_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			f, err := s.Languages("eng", "all", 50)
			if err != nil || len(f) == 0 {
				b.Fatalf("Languages failed: len=%d err=%v", len(f), err)
			}
		}
	})

	b.Run("CountriesAll_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			f, err := s.Countries("", "all", 100)
			if err != nil || len(f) == 0 {
				b.Fatalf("Countries failed: len=%d err=%v", len(f), err)
			}
		}
	})

	b.Run("CountriesPrefix_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			f, err := s.Countries("united", "all", 100)
			if err != nil || len(f) == 0 {
				b.Fatalf("Countries prefix failed: len=%d err=%v", len(f), err)
			}
		}
	})

	b.Run("PublishCatalog_30k", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := s.PublishCatalog(stations); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkPodcastHotPaths(b *testing.B) {
	dir := b.TempDir()
	s, err := Open(filepath.Join(dir, "podcast_bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })

	const numFeeds = 50
	const epsPerFeed = 200
	baseTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	var firstFeedID string
	var targetURL string
	var batchIDs []string
	audioFile := filepath.Join(dir, "offline.mp3")
	if err := os.WriteFile(audioFile, []byte("mp3data"), 0o600); err != nil {
		b.Fatal(err)
	}

	for f := range numFeeds {
		eps := make([]model.PodcastEpisode, epsPerFeed)
		for e := range epsPerFeed {
			pub := baseTime.Add(time.Duration(f*epsPerFeed+e) * time.Hour).Format(time.RFC3339)
			encURL := fmt.Sprintf("https://cdn.example/show-%02d/ep-%04d.mp3", f, e)
			eps[e] = model.PodcastEpisode{
				GUID:        fmt.Sprintf("guid-%02d-%04d", f, e),
				Title:       fmt.Sprintf("Show %02d Episode %04d Deep Dive", f, e),
				Description: "A fairly typical podcast episode description with show notes and links.",
				Published:   pub,
				URL:         encURL,
				Mime:        "audio/mpeg",
				Bytes:       12345678,
				DurationMs:  3600000,
			}
		}
		feedURL := fmt.Sprintf("https://feeds.example/show-%02d.xml", f)
		feed, err := s.SubscribePodcast(model.PodcastPreview{
			Feed: model.PodcastFeed{
				URL:         feedURL,
				Title:       fmt.Sprintf("Podcast Show %02d", f),
				Author:      fmt.Sprintf("Host %02d", f),
				Description: "Long description text for show metadata to measure JSON unmarshal cost.",
				Image:       fmt.Sprintf("https://cdn.example/show-%02d/cover.jpg", f),
			},
			Episodes: eps,
		}, feedURL)
		if err != nil {
			b.Fatal(err)
		}
		if f == 0 {
			firstFeedID = feed.ID
			targetURL = fmt.Sprintf("https://cdn.example/show-%02d/ep-%04d.mp3", 0, 0)
		}
	}

	ctx := context.Background()
	res, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Limit: 500})
	if err != nil {
		b.Fatal(err)
	}
	for i, ep := range res.Items {
		if i < 200 {
			batchIDs = append(batchIDs, ep.ID)
		}
		if i < 300 {
			if err := s.SavePodcastDownload(model.PodcastDownload{
				EpisodeID:  ep.ID,
				State:      model.DownloadComplete,
				URL:        ep.URL,
				Media:      ep.Media(),
				Path:       audioFile,
				Bytes:      7,
				TotalBytes: 7,
				EnqueuedAt: baseTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
			}); err != nil {
				b.Fatal(err)
			}
		}
	}

	b.Run("FindEpisodeByURL_200eps", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			id, ok, err := s.FindPodcastEpisodeID(firstFeedID, "", targetURL)
			if err != nil || !ok || id == "" {
				b.Fatalf("FindPodcastEpisodeID failed: id=%q ok=%v err=%v", id, ok, err)
			}
		}
	})

	b.Run("QueryLibraryAll_10kEps", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			page, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Limit: 50})
			if err != nil || len(page.Items) != 50 {
				b.Fatalf("QueryPodcastLibrary all failed: len=%d err=%v", len(page.Items), err)
			}
		}
	})

	b.Run("QueryLibraryFeed_200Eps", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			page, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", FeedID: firstFeedID, Limit: 200})
			if err != nil || len(page.Items) != 200 {
				b.Fatalf("QueryPodcastLibrary feed failed: len=%d err=%v", len(page.Items), err)
			}
		}
	})

	b.Run("QueryLibraryDownloaded_300", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			page, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", DownloadedOnly: true, Limit: 50})
			if err != nil || len(page.Items) != 50 {
				b.Fatalf("QueryPodcastLibrary downloaded failed: len=%d err=%v", len(page.Items), err)
			}
		}
	})

	b.Run("QueryLibrarySearchText_10kEps", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			page, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "episode 0150", Limit: 50})
			if err != nil || page.Total != numFeeds {
				b.Fatalf("QueryPodcastLibrary text search failed: total=%d err=%v", page.Total, err)
			}
		}
	})

	b.Run("MarkEpisodesBatch_200", func(b *testing.B) {
		b.ReportAllocs()
		played := true
		for b.Loop() {
			played = !played
			if _, err := s.MarkPodcastEpisodesBatch(batchIDs, played); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("SortFeedsByTitle_1000", func(b *testing.B) {
		base := make([]model.PodcastFeed, 1000)
		for i := range base {
			base[i] = model.PodcastFeed{
				ID:    fmt.Sprintf("f-%04d", i),
				Title: fmt.Sprintf("Podcast %04d", (i*7919)%1000),
			}
		}
		buf := make([]model.PodcastFeed, len(base))
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			copy(buf, base)
			sortFeedsByTitle(buf)
		}
	})
}

func BenchmarkSyncStationSource_2000(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "sync_bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close() })

	const n = 2000
	base := make([]model.Station, n)
	for i := range n {
		base[i] = model.Station{
			StationUUID: fmt.Sprintf("sub-%06d", i),
			Name:        fmt.Sprintf("Playlist Radio %04d", i),
			URL:         fmt.Sprintf("https://m3u.example/stream-%04d.m3u8", i),
			Tags:        "news,music",
			Language:    "english",
			SourceGroup: "National",
		}
	}
	src := model.StationSource{
		ID:          "src-bench",
		Name:        "Bench M3U",
		URL:         "https://m3u.example/list.m3u",
		AutoRefresh: true,
	}
	if err := s.CreateStationSource(&src, base); err != nil {
		b.Fatal(err)
	}

	ctx := context.Background()
	iter := 0
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		iter++
		// Mutate all 2000 rows so every iteration exercises full batched upsert + facets + FTS.
		next := make([]model.Station, n)
		copy(next, base)
		for i := range next {
			next[i].URL = fmt.Sprintf("https://m3u.example/v%d/stream-%04d.m3u8", iter, i)
		}
		if _, err := s.SyncStationSource(ctx, src.ID, int64(1700000000+iter), next, nil); err != nil {
			b.Fatal(err)
		}
	}
}
