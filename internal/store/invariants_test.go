package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"radio-desktop/internal/model"
)

// TestInvariantC4_SubscribeURLConflictAndAliasConsistency reproduces counterexample C4:
// (a) Redirect collision with another feed's canonical URL OR alias URL returns
//
//	ErrPodcastURLConflict and leaves the database untouched.
//
// (b) Re-subscribing with an extra alias owned by another feed is NOT falsely rejected,
//
//	retains older aliases, and never claims an alias owned by another feed.
func TestInvariantC4_SubscribeURLConflictAndAliasConsistency(t *testing.T) {
	s := testStore(t)

	feedA, err := s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://a.example/rss", Title: "Show A"},
	}, "https://a.example/rss", "https://a.example/old-alias")
	if err != nil {
		t.Fatalf("subscribe A: %v", err)
	}
	feedB, err := s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://b.example/rss", Title: "Show B"},
	}, "https://b.example/rss", "https://b.example/alias")
	if err != nil {
		t.Fatalf("subscribe B: %v", err)
	}

	// (a1) Redirect from A's requested URL to B's canonical URL must return ErrPodcastURLConflict.
	_, err = s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: feedB.URL, Title: "Show A Redirected"},
		Episodes: []model.PodcastEpisode{{GUID: "ep-conflict-1", Title: "Should Not Persist", URL: "https://b.example/e1.mp3"}},
	}, "https://a.example/rss")
	if !errors.Is(err, ErrPodcastURLConflict) {
		t.Fatalf("expected ErrPodcastURLConflict for canonical collision, got %v", err)
	}

	// (a2) Redirect from A's requested URL to B's ALIAS URL must also return ErrPodcastURLConflict.
	_, err = s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: "https://b.example/alias", Title: "Show A Alias Redirect"},
		Episodes: []model.PodcastEpisode{{GUID: "ep-conflict-2", Title: "Should Not Persist", URL: "https://b.example/e2.mp3"}},
	}, "https://a.example/rss")
	if !errors.Is(err, ErrPodcastURLConflict) {
		t.Fatalf("expected ErrPodcastURLConflict for alias collision, got %v", err)
	}

	// Verify failed conflict transactions left both feeds, aliases, and episodes untouched.
	gotA, err := s.GetPodcastFeed(feedA.ID)
	if err != nil {
		t.Fatalf("GetPodcastFeed A: %v", err)
	}
	if gotA.URL != feedA.URL || gotA.Title != "Show A" || gotA.Revision != feedA.Revision {
		t.Fatalf("conflict mutated feed A: got %+v, want url=%q rev=%d", gotA, feedA.URL, feedA.Revision)
	}
	gotB, err := s.GetPodcastFeed(feedB.ID)
	if err != nil {
		t.Fatalf("GetPodcastFeed B: %v", err)
	}
	if gotB.URL != feedB.URL || gotB.Revision != feedB.Revision || !slices.Contains(gotB.AliasURLs, "https://b.example/alias") {
		t.Fatalf("conflict mutated feed B: got %+v", gotB)
	}
	ownerC, ok, err := s.PodcastFeedByURL("https://b.example/alias")
	if err != nil || !ok || ownerC.ID != feedB.ID {
		t.Fatalf("alias C owner changed: ok=%v owner=%q want=%q err=%v", ok, ownerC.ID, feedB.ID, err)
	}
	pageA, err := s.QueryPodcastLibrary(t.Context(), model.PodcastLibraryQuery{View: "all", FeedID: feedA.ID, Limit: 10})
	if err != nil || pageA.Total != 0 {
		t.Fatalf("conflict leaked episodes into feed A: total=%d err=%v", pageA.Total, err)
	}

	// (b) Re-subscribing A with an extra alias already owned by B must succeed (not falsely
	// rejected), preserve A's existing aliases, and must NOT include B's alias in feedA.AliasURLs.
	resubA, err := s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: feedA.URL, Title: "Show A Updated"},
	}, feedA.URL, "https://b.example/alias", "https://a.example/new-alias")
	if err != nil {
		t.Fatalf("resubscribe A with foreign extra alias should not fail: %v", err)
	}
	if !slices.Contains(resubA.AliasURLs, "https://a.example/old-alias") {
		t.Fatalf("lost existing alias on resubscribe: %v", resubA.AliasURLs)
	}
	if !slices.Contains(resubA.AliasURLs, "https://a.example/new-alias") {
		t.Fatalf("missing new alias on resubscribe: %v", resubA.AliasURLs)
	}
	if slices.Contains(resubA.AliasURLs, "https://b.example/alias") {
		t.Fatalf("hijacked feed B alias in returned AliasURLs: %v", resubA.AliasURLs)
	}
}

// TestInvariantC9_QueueNextSelfIsNoOp reproduces counterexample C9:
// PodcastQueueNext(ep, ep) must not teleport ep to queue index 0.
func TestInvariantC9_QueueNextSelfIsNoOp(t *testing.T) {
	s := testStore(t)
	feed, err := s.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://q.example/rss", Title: "Q"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "E1", URL: "https://q.example/1.mp3"},
			{GUID: "g2", Title: "E2", URL: "https://q.example/2.mp3"},
			{GUID: "g3", Title: "E3", URL: "https://q.example/3.mp3"},
		},
	}, "https://q.example/rss")
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.QueryPodcastLibrary(t.Context(), model.PodcastLibraryQuery{View: "all", FeedID: feed.ID, Limit: 10})
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("query episodes: len=%d err=%v", len(page.Items), err)
	}
	idA, idB, idC := page.Items[0].ID, page.Items[1].ID, page.Items[2].ID
	for _, id := range []string{idA, idB, idC} {
		if err := s.PodcastQueueAdd(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PodcastQueueNext(idB, idB); err != nil {
		t.Fatal(err)
	}
	q, err := s.ListPodcastQueue()
	if err != nil {
		t.Fatal(err)
	}
	got := []string{q[0].ID, q[1].ID, q[2].ID}
	want := []string{idA, idB, idC}
	if !slices.Equal(got, want) {
		t.Fatalf("PodcastQueueNext(B, B) reordered queue to %v, want %v", got, want)
	}
}

// TestInvariantV1_ActiveFacetTablesAndFTSSync property-tests V1 and FTS5 sync across
// random sequences of catalog publishes, custom station CRUD, favorites, and plays.
func TestInvariantV1_ActiveFacetTablesAndFTSSync(t *testing.T) {
	s := testStore(t)
	rng := rand.New(rand.NewPCG(7, 13))
	allTags := []string{"jazz", "rock", "news", "classical", "ambient"}
	allLangs := []string{"english", "french", "german", "japanese"}

	for step := range 20 {
		n := 5 + rng.IntN(10)
		cat := make([]model.Station, n)
		for i := range n {
			id := fmt.Sprintf("cat-%02d", rng.IntN(15))
			cat[i] = model.Station{
				StationUUID: id,
				Name:        fmt.Sprintf("Radio %s step%d", id, step),
				URL:         "https://stream.example/" + id,
				Country:     "Germany",
				CountryCode: "DE",
				Language:    allLangs[rng.IntN(len(allLangs))],
				Tags:        allTags[rng.IntN(len(allTags))],
				Bitrate:     128,
			}
		}
		if err := s.PublishCatalog(cat); err != nil {
			t.Fatalf("step %d publish: %v", step, err)
		}
		if step%3 == 0 {
			custom := &model.Station{
				Name:        fmt.Sprintf("Custom Special %d", step),
				URL:         "https://custom.example/live",
				Country:     "Japan",
				CountryCode: "JP",
				Language:    "japanese",
				Tags:        "ambient",
			}
			if err := s.AddCustomStation(custom); err != nil {
				t.Fatalf("step %d AddCustomStation: %v", step, err)
			}
			_ = s.AddFavorite(custom.StationUUID)
			if step%6 == 0 {
				if err := s.RemoveCustomStation(custom.StationUUID); err != nil {
					t.Fatalf("step %d RemoveCustomStation: %v", step, err)
				}
			}
		}

		// Invariant V1: zero inactive station UUIDs in station_lang or station_tag.
		for _, tbl := range []string{"station_lang", "station_tag"} {
			var leaked int
			err := s.db.QueryRow("SELECT COUNT(*) FROM " + tbl + " WHERE uuid NOT IN (SELECT uuid FROM stations WHERE active = 1)").Scan(&leaked)
			if err != nil {
				t.Fatal(err)
			}
			if leaked != 0 {
				t.Fatalf("step %d: V1 violated — %d inactive rows in %s", step, leaked, tbl)
			}
		}

		// Invariant: FTS5 trigram search results must match brute-force instr(search, ?) exactly.
		for _, q := range []string{"radio", "step", "custom special", "germany"} {
			got, err := s.Search(SearchRequest{Query: q, Limit: 200})
			if err != nil {
				t.Fatalf("step %d search %q: %v", step, q, err)
			}
			var oracleCount int
			if err := s.db.QueryRow("SELECT COUNT(*) FROM stations WHERE active = 1 AND instr(search, ?) > 0", q).Scan(&oracleCount); err != nil {
				t.Fatal(err)
			}
			if got.Total != oracleCount {
				t.Fatalf("step %d FTS mismatch for %q: got=%d oracle=%d", step, q, got.Total, oracleCount)
			}
		}
	}
}

func TestSearchFTSNULSpecialCharsAndWideSparseParity(t *testing.T) {
	s := testStore(t)
	// Create > ftsSparseCap (500) stations so both wide (>500) and sparse (<=500) paths run.
	const n = 650
	stations := make([]model.Station, n)
	for i := range n {
		name := fmt.Sprintf("Common Station %04d", i)
		if i == 0 {
			name = `Quoted "Alpha" 'Beta' AND OR NOT * ^`
		} else if i == 1 {
			name = "Null\x00Byte Station"
		} else if i < 10 {
			name = fmt.Sprintf("Rare Midnight Jazz %04d", i)
		}
		stations[i] = model.Station{
			StationUUID: fmt.Sprintf("st-%04d", i),
			Name:        name,
			URL:         fmt.Sprintf("https://stream.example/%d.mp3", i),
			Country:     "Germany",
			CountryCode: "DE",
			Language:    "english",
			Tags:        "music",
			ClickCount:  uint64(n - i),
		}
	}
	if err := s.PublishCatalog(stations); err != nil {
		t.Fatal(err)
	}

	queries := []string{
		"abc\x00x",
		"null\x00byte",
		"\x00",
		`"alpha"`,
		`'beta'`,
		"and or not * ^",
		"ra",                 // < 3 runes
		"rare midnight jazz", // sparse FTS path (8 hits)
		"common station",     // wide path (> 500 hits)
		"does-not-exist-xyz", // zero-hit FTS early exit
	}
	for _, q := range queries {
		got, err := s.Search(SearchRequest{Query: q, Limit: 50})
		if err != nil {
			t.Fatalf("Search(%q) returned unexpected error: %v", q, err)
		}
		needle := strings.ToLower(strings.TrimSpace(q))
		var oracle int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM stations WHERE active = 1 AND instr(search, ?) > 0", needle).Scan(&oracle); err != nil {
			t.Fatal(err)
		}
		if got.Total != oracle {
			t.Fatalf("Search(%q) total=%d, want oracle=%d", q, got.Total, oracle)
		}
	}
}

func TestPublishCatalogIncrementalFTSSync(t *testing.T) {
	s := testStore(t)
	stations := syntheticStations(100)
	if err := s.PublishCatalog(stations); err != nil {
		t.Fatal(err)
	}

	// Modify exactly 1 station's name (triggers incremental FTS5 delete+insert, not full rebuild)
	// and append 1 brand-new station.
	updated := append([]model.Station(nil), stations...)
	updated[5].Name = "Unique Renamed Synthwave FM"
	updated = append(updated, model.Station{
		StationUUID: "st-brand-new",
		Name:        "Brand New LoFi Beats",
		URL:         "https://stream.example/new.mp3",
		Country:     "Japan",
		CountryCode: "JP",
		Language:    "japanese",
		Tags:        "lofi",
	})
	if err := s.PublishCatalog(updated); err != nil {
		t.Fatal(err)
	}

	// Old name of station 5 must no longer match; new name and new station must match.
	oldRes, err := s.Search(SearchRequest{Query: stations[5].Name, Limit: 10})
	if err != nil || oldRes.Total != 0 {
		t.Fatalf("old name still matched after incremental FTS update: total=%d err=%v", oldRes.Total, err)
	}
	newRes, err := s.Search(SearchRequest{Query: "unique renamed synthwave", Limit: 10})
	if err != nil || newRes.Total != 1 || newRes.Items[0].StationUUID != stations[5].StationUUID {
		t.Fatalf("renamed station not found in FTS: res=%+v err=%v", newRes, err)
	}
	addedRes, err := s.Search(SearchRequest{Query: "brand new lofi", Limit: 10})
	if err != nil || addedRes.Total != 1 || addedRes.Items[0].StationUUID != "st-brand-new" {
		t.Fatalf("added station not found in FTS: res=%+v err=%v", addedRes, err)
	}
}

func TestMigrateV3WithDataToV4(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v3_populated.db")
	rawDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(schemaV1 + schemaV3 + "PRAGMA user_version = 3;"); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	// Populate v3 stations (active catalog, archived favorite, custom).
	activeSt := model.Station{
		StationUUID: "v3-active-1", Name: "V3 Berlin Jazz", URL: "https://v3.example/1",
		Country: "Germany", CountryCode: "DE", Language: "german", Tags: "jazz", ClickCount: 100,
	}
	archivedSt := model.Station{
		StationUUID: "v3-arch-1", Name: "V3 Archived Classic", URL: "https://v3.example/2",
		Country: "France", CountryCode: "FR", Language: "french", Tags: "classical",
	}
	customSt := model.Station{
		StationUUID: "custom-v3-1", Name: "V3 Custom Ambient", URL: "https://v3.example/3",
		Country: "Japan", CountryCode: "JP", Language: "japanese", Tags: "ambient", Custom: true,
	}
	for _, row := range []struct {
		st             model.Station
		custom, active int
	}{
		{activeSt, 0, 1},
		{archivedSt, 0, 0},
		{customSt, 1, 1},
	} {
		b, _ := json.Marshal(row.st)
		if _, err := rawDB.Exec(
			"INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, json) VALUES(?,?,?,?,?,?,?,?,?,?,?)",
			row.st.StationUUID, row.st.Name, row.st.SearchText(), row.st.CountryCode, strings.ToLower(row.st.Country),
			row.st.Bitrate, row.st.Votes, row.st.ClickCount, row.custom, row.active, string(b),
		); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
	}
	if _, err := rawDB.Exec("INSERT INTO favorites(uuid, created_at) VALUES(?, 1000)", archivedSt.StationUUID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	// Populate v3 podcast feed & episode (v3 schema has NO enclosure_url column).
	feed := model.PodcastFeed{ID: "v3-feed-1", URL: "https://v3.example/rss.xml", Title: "V3 Podcast", Subscribed: true}
	feedJSON, _ := json.Marshal(feed)
	if _, err := rawDB.Exec("INSERT INTO podcast_feeds(id, url, subscribed, json) VALUES(?, ?, 1, ?)", feed.ID, feed.URL, string(feedJSON)); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	ep := model.PodcastEpisode{
		ID: "v3-ep-1", FeedID: feed.ID, GUID: "v3-guid-1", Title: "V3 Episode One",
		Published: "2025-01-01T00:00:00Z", URL: "https://cdn.v3.example/ep1.mp3",
	}
	epJSON, _ := json.Marshal(ep)
	if _, err := rawDB.Exec(
		"INSERT INTO podcast_episodes(id, feed_id, identity, title_lower, published, source_order, json) VALUES(?, ?, ?, ?, ?, 0, ?)",
		ep.ID, feed.ID, "guid:"+ep.GUID, strings.ToLower(ep.Title), ep.Published, string(epJSON),
	); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Open via Store.Open() to run v3 -> v4 migration with existing data.
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open v3 DB: %v", err)
	}
	defer s.Close()

	var ver int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != currentSchemaVersion {
		t.Fatalf("user_version = %d, want %d (err=%v)", ver, currentSchemaVersion, err)
	}

	// Verify stations_fts was backfilled for active, custom, and archived favorite rows.
	if res, err := s.Search(SearchRequest{Query: "berlin jazz", Limit: 10}); err != nil || res.Total != 1 || res.Items[0].StationUUID != activeSt.StationUUID {
		t.Fatalf("v3->v4 FTS missed active station: res=%+v err=%v", res, err)
	}
	if res, err := s.Search(SearchRequest{Query: "custom ambient", Source: "custom", Limit: 10}); err != nil || res.Total != 1 || res.Items[0].StationUUID != customSt.StationUUID {
		t.Fatalf("v3->v4 FTS missed custom station: res=%+v err=%v", res, err)
	}
	if res, err := s.Search(SearchRequest{Query: "archived classic", Source: "favorites", Limit: 10}); err != nil || res.Total != 1 || res.Items[0].StationUUID != archivedSt.StationUUID {
		t.Fatalf("v3->v4 FTS missed archived favorite station: res=%+v err=%v", res, err)
	}
	if res, err := s.Search(SearchRequest{Query: "abc\x00x", Limit: 10}); err != nil || res.Total != 0 {
		t.Fatalf("v3->v4 NUL search failed: res=%+v err=%v", res, err)
	}

	// Verify podcast_episodes.enclosure_url was backfilled and indexed.
	foundID, ok, err := s.FindPodcastEpisodeID(feed.ID, "", ep.URL)
	if err != nil || !ok || foundID != ep.ID {
		t.Fatalf("v3->v4 FindPodcastEpisodeID by URL failed: id=%q ok=%v err=%v", foundID, ok, err)
	}

	// Verify countries & library queries work cleanly on migrated data.
	countries, err := s.Countries("", "all", 10)
	if err != nil || len(countries) != 2 {
		t.Fatalf("v3->v4 Countries failed: %+v err=%v", countries, err)
	}
	page, err := s.QueryPodcastLibrary(t.Context(), model.PodcastLibraryQuery{View: "all", Limit: 10})
	if err != nil || page.Total != 1 || page.Items[0].ID != ep.ID {
		t.Fatalf("v3->v4 QueryPodcastLibrary failed: %+v err=%v", page, err)
	}
}

func TestInvariantS1_SaveShowSettingsRejectsUnsubscribed(t *testing.T) {
	s := testStore(t)
	feed, err := s.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://example.com/s1.xml", Title: "S1"},
	}, "https://example.com/s1.xml")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UnsubscribePodcast(feed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePodcastShowSettings(feed.ID, model.PodcastShowSettings{Speed: 1.5}); !errors.Is(err, ErrPodcastNotFound) {
		t.Fatalf("SavePodcastShowSettings on unsubscribed feed = %v, want ErrPodcastNotFound", err)
	}
}

func TestInvariantS2_AppleStorefrontDedupOnSubscribeWithAliases(t *testing.T) {
	s := testStore(t)
	usURL := "https://podcasts.apple.com/us/podcast/show/id998877"
	gbURL := "https://podcasts.apple.com/gb/podcast/show/id998877"
	f1, err := s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: usURL, Title: "Show"},
	}, usURL)
	if err != nil {
		t.Fatal(err)
	}
	f2, err := s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: gbURL, Title: "Show"},
	}, gbURL)
	if err != nil {
		t.Fatal(err)
	}
	if f1.ID != f2.ID {
		t.Fatalf("cross-storefront subscribe created duplicate feeds: %q vs %q", f1.ID, f2.ID)
	}
	// SubscribePublicFeed for the same Apple ID must not fail with ErrPodcastURLConflict.
	f3, action, err := s.SubscribePublicFeed(model.PodcastFeed{URL: "https://podcasts.apple.com/jp/podcast/show/id998877", Title: "Show"})
	if err != nil || f3.ID != f1.ID || action != "already_subscribed" {
		t.Fatalf("SubscribePublicFeed after cross-storefront subscribe = (%q, %q, %v)", f3.ID, action, err)
	}
}

func TestInvariantS3_UpsertCatalogAndCustomCollisionColumns(t *testing.T) {
	s := testStore(t)
	st := model.Station{
		StationUUID: "11111111-1111-1111-1111-111111111111",
		Name:        "High Click Station",
		URL:         "https://stream.example/hi.mp3",
		Votes:       420,
		ClickCount:  9999,
	}
	if err := s.UpsertCatalogStation(st); err != nil {
		t.Fatal(err)
	}
	var votes, clicks, custom int
	if err := s.db.QueryRow("SELECT votes, clickcount, custom FROM stations WHERE uuid = ?", st.StationUUID).Scan(&votes, &clicks, &custom); err != nil {
		t.Fatal(err)
	}
	if votes != 420 || clicks != 9999 || custom != 0 {
		t.Fatalf("UpsertCatalogStation columns = (%d, %d, %d), want (420, 9999, 0)", votes, clicks, custom)
	}
	// Upserting a custom station with same UUID must update SQL column custom=1.
	stCustom := st
	if err := s.AddCustomStation(&stCustom); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("SELECT custom FROM stations WHERE uuid = ?", st.StationUUID).Scan(&custom); err != nil {
		t.Fatal(err)
	}
	if custom != 1 {
		t.Fatalf("AddCustomStation left custom=%d, want 1", custom)
	}
	if err := s.RemoveCustomStation(st.StationUUID); err != nil {
		t.Fatalf("RemoveCustomStation failed after collision: %v", err)
	}
}

func TestInvariantS4_MediaChangeClampsPositionAndHandlesURLChange(t *testing.T) {
	s := testStore(t)
	feedURL := "https://example.com/s4.xml"
	ep := model.PodcastEpisode{GUID: "g1", Title: "Ep1", URL: "https://cdn.example/v1.mp3", DurationMs: 3600000}
	feed, err := s.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: feedURL, Title: "S4"},
		Episodes: []model.PodcastEpisode{ep},
	}, feedURL)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := s.QueryPodcastLibrary(t.Context(), model.PodcastLibraryQuery{FeedID: feed.ID})
	epID := page.Items[0].ID
	if err := s.SavePodcastProgress(epID, page.Items[0].Media(), 3500000, 3600000, true); err != nil {
		t.Fatal(err)
	}

	// Shorten duration to 1800s -> completed=false, observed duration cleared, position clamped <= 1800s.
	shortEp := ep
	shortEp.DurationMs = 1800000
	if _, err := s.RefreshMergePodcast(feed, &model.PodcastPreview{
		Feed:     feed,
		Episodes: []model.PodcastEpisode{shortEp},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetPodcastEpisode(epID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Completed || got.ObservedDurationMs != 0 || got.PositionMs > 1800000 {
		t.Fatalf("shortened media left stale progress: completed=%v obsDur=%d pos=%d", got.Completed, got.ObservedDurationMs, got.PositionMs)
	}

	// Change only enclosure URL (bytes=0) -> completed must reset too.
	feed, _ = s.GetPodcastFeed(feed.ID)
	_ = s.SavePodcastProgress(epID, got.Media(), 100000, 1800000, true)
	reupload := shortEp
	reupload.URL = "https://cdn.example/v2.mp3"
	if _, err := s.RefreshMergePodcast(feed, &model.PodcastPreview{
		Feed:     feed,
		Episodes: []model.PodcastEpisode{reupload},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetPodcastEpisode(epID)
	if got.Completed || got.ObservedDurationMs != 0 {
		t.Fatalf("URL-only media change did not reset completion/observed duration: %+v", got)
	}
}

func TestInvariantS5_CatalogCacheInvalidatesOnDirectSQLMutation(t *testing.T) {
	s := testStore(t)
	st1 := station("cache-1", "Alpha")
	st1.Country, st1.CountryCode, st1.Tags = "Japan", "JP", "jazz"
	st2 := station("cache-2", "Beta")
	st2.Country, st2.CountryCode, st2.Tags = "France", "FR", "rock"
	mustPublish(t, s, st1, st2)

	// Populate cache.
	c1, err := s.Countries("", "all", 10)
	if err != nil || len(c1) != 2 {
		t.Fatalf("initial Countries = %+v, %v", c1, err)
	}
	// Mutate DB directly bypassing Store methods.
	if _, err := s.db.Exec("UPDATE stations SET active = 0 WHERE uuid = 'cache-1'"); err != nil {
		t.Fatal(err)
	}
	c2, err := s.Countries("", "all", 10)
	if err != nil || len(c2) != 1 || c2[0].Value != "FR" {
		t.Fatalf("cache served stale countries after direct SQL mutation: %+v, %v", c2, err)
	}
	res, err := s.Search(SearchRequest{Sort: "random", Limit: 10})
	if err != nil || res.Total != 1 || len(res.Items) != 1 || res.Items[0].StationUUID != "cache-2" {
		t.Fatalf("random search served stale rowid after direct SQL mutation: %+v, %v", res, err)
	}
}

func TestCountriesFilterNamesBeforeCounting(t *testing.T) {
	s := testStore(t)
	a, b := station("a", "Alpha"), station("b", "Beta")
	a.CountryCode, a.Country = "DE", "Deutschland"
	b.CountryCode, b.Country = "DE", "Germany"
	mustPublish(t, s, a, b)
	for _, tc := range []struct {
		prefix, label string
		count         int
	}{{"", "germany", 2}, {"deut", "deutschland", 1}, {"Ger", "germany", 1}, {"de", "germany", 2}, {"德国", "germany", 2}} {
		got, err := s.Countries(tc.prefix, "all", 10)
		if err != nil || len(got) != 1 || got[0].Value != "DE" || got[0].Label != tc.label || got[0].Count != tc.count {
			t.Fatalf("prefix %q: got %+v, %v", tc.prefix, got, err)
		}
	}
}

func TestCatalogTokenCacheTracksUpdates(t *testing.T) {
	s := testStore(t)
	mustPublish(t, s, station("a", "Alpha"))
	for _, tag := range []string{"jazz", "rock"} {
		got, err := s.Tags(tag, "all", 10)
		if err != nil || len(got) != 1 || got[0].Value != tag {
			t.Fatalf("tag %q: got %+v, %v", tag, got, err)
		}
		if tag == "jazz" {
			if _, err := s.db.Exec("UPDATE station_tag SET tag = 'rock' WHERE tag = 'jazz'"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRandomSearchReadsOneCatalogRevision(t *testing.T) {
	s := testStore(t)
	small := []model.Station{station("a", "one")}
	large := []model.Station{station("a", "two"), station("b", "two")}
	mustPublish(t, s, small...)
	done := make(chan error, 1)
	go func() {
		for range 20 {
			for _, catalog := range [][]model.Station{large, small} {
				if err := s.PublishCatalog(catalog); err != nil {
					done <- err
					return
				}
			}
		}
		done <- nil
	}()
	for range 100 {
		got, err := s.Search(SearchRequest{Sort: "random", Limit: 1})
		if err != nil || len(got.Items) != 1 ||
			!(got.Total == 1 && got.Items[0].Name == "one" || got.Total == 2 && got.Items[0].Name == "two") {
			t.Errorf("mixed catalog revisions: %+v, %v", got, err)
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
