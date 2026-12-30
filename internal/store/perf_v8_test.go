package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"radio-desktop/internal/model"
)

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestPodcastShowSettingsBatch(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	f1, err := s.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://ex/f1.xml", Title: "Show 1"},
	}, "https://ex/f1.xml")
	if err != nil {
		t.Fatal(err)
	}
	f2, err := s.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://ex/f2.xml", Title: "Show 2"},
	}, "https://ex/f2.xml")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.SavePodcastShowSettings(f1.ID, model.PodcastShowSettings{Speed: 1.5, Sort: "oldest", AutoDownload: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePodcastShowSettings(f2.ID, model.PodcastShowSettings{SkipIntro: 30, AutoCleanup: true}); err != nil {
		t.Fatal(err)
	}

	got, err := s.PodcastShowSettingsBatch(ctx, []string{f1.ID, f2.ID, f1.ID, "missing-feed", ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("batch len = %d, want 2 (%+v)", len(got), got)
	}
	if got[f1.ID].Speed != 1.5 || got[f1.ID].Sort != "oldest" || !got[f1.ID].AutoDownload {
		t.Fatalf("f1 settings = %+v", got[f1.ID])
	}
	if got[f2.ID].SkipIntro != 30 || !got[f2.ID].AutoCleanup {
		t.Fatalf("f2 settings = %+v", got[f2.ID])
	}
	if empty, err := s.PodcastShowSettingsBatch(ctx, nil); err != nil || len(empty) != 0 {
		t.Fatalf("empty batch = (%+v, %v)", empty, err)
	}
}

func TestSchemaV7ToV8MigrationAndPodcastEpisodesFTS(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "baseline-v7.db")

	// Construct an authentic baseline v7 database using cd63fc1's exact DDL (no v8 objects).
	rawDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath)+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	baselineV7DDL := schemaV1 + "\n" + schemaV3 + "\n" + schemaV4 + `
ALTER TABLE podcast_episodes ADD COLUMN enclosure_url TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_feed_url ON podcast_episodes(feed_id, enclosure_url, published DESC, source_order ASC, id ASC);
ALTER TABLE podcast_episodes ADD COLUMN enclosure_bytes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE podcast_episodes ADD COLUMN enclosure_duration_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE podcast_downloads ADD COLUMN download_url TEXT NOT NULL DEFAULT '';
ALTER TABLE podcast_downloads ADD COLUMN media_url TEXT NOT NULL DEFAULT '';
ALTER TABLE podcast_downloads ADD COLUMN media_bytes INTEGER NOT NULL DEFAULT 0;
ALTER TABLE podcast_downloads ADD COLUMN media_duration_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE podcast_downloads ADD COLUMN file_path TEXT NOT NULL DEFAULT '';
` + schemaV6 + "\n" + schemaV7 + `
ALTER TABLE stations ADD COLUMN source_id TEXT NOT NULL DEFAULT '';
ALTER TABLE stations ADD COLUMN source_order INTEGER NOT NULL DEFAULT 0;
CREATE INDEX IF NOT EXISTS idx_stations_source_active ON stations(source_id, active, source_order, name COLLATE NOCASE);
` + perfIndexesSQL + `
PRAGMA user_version = 7;`
	if _, err := rawDB.Exec(baselineV7DDL); err != nil {
		rawDB.Close()
		t.Fatalf("init baseline v7 schema: %v", err)
	}

	// Populate baseline v7 DB with catalog/custom/subscribed stations and EN + ZH podcast episodes.
	catSt := station("11111111-1111-1111-1111-111111111111", "Baseline Catalog FM")
	catSt.CountryCode, catSt.Country, catSt.Bitrate, catSt.ClickCount = "US", "United States", 192, 500
	subSt := station("22222222-2222-2222-2222-222222222222", "Baseline Sub FM")
	subSt.CountryCode, subSt.Country, subSt.Bitrate, subSt.SourceID = "US", "United States", 128, "src-v7"
	if _, err := rawDB.Exec(`INSERT INTO station_sources(id, name, url, auto_refresh, created_at) VALUES('src-v7', 'V7 Sub', 'https://ex/v7.m3u', 1, 1700000000)`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, source_id, source_order, json) VALUES
		(?, ?, ?, 'US', 'united states', 192, 10, 500, 0, 1, '', 0, ?),
		(?, ?, ?, 'US', 'united states', 128, 5, 100, 0, 1, 'src-v7', 0, ?)`,
		catSt.StationUUID, catSt.Name, catSt.SearchText(), stationJSON(catSt),
		subSt.StationUUID, subSt.Name, subSt.SearchText(), stationJSON(subSt)); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`INSERT INTO stations_fts(stations_fts) VALUES('rebuild')`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	const feedID = "feed-v7"
	feed := model.PodcastFeed{ID: feedID, URL: "https://ex/fts.xml", Title: "FTS Show", Subscribed: true}
	ep1 := model.PodcastEpisode{ID: "ep-v7-1", FeedID: feedID, GUID: "g1", Title: "Quantum Computing Basics", URL: "https://ex/1.mp3", Published: "2025-01-02T00:00:00Z"}
	ep2 := model.PodcastEpisode{ID: "ep-v7-2", FeedID: feedID, GUID: "g2", Title: "北京文化漫谈", URL: "https://ex/2.mp3", Published: "2025-01-01T00:00:00Z"}
	ep3 := model.PodcastEpisode{ID: "ep-v7-3", FeedID: feedID, GUID: "g3", Title: "Distributed Systems Deep Dive", URL: "https://ex/3.mp3", Published: "2025-01-03T00:00:00Z"}
	if _, err := rawDB.Exec(`INSERT INTO podcast_feeds(id, url, subscribed, json) VALUES(?, ?, 1, ?)`, feed.ID, feed.URL, mustJSON(feed)); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	for i, ep := range []model.PodcastEpisode{ep1, ep2, ep3} {
		if _, err := rawDB.Exec(`INSERT INTO podcast_episodes(id, feed_id, identity, title_lower, published, source_order, enclosure_url, json) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
			ep.ID, ep.FeedID, "guid:"+ep.GUID, strings.ToLower(ep.Title), ep.Published, i, ep.URL, mustJSON(ep)); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Upgrade v7 -> v8 via store.Open.
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var ver int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != currentSchemaVersion {
		t.Fatalf("user_version = %d, want %d (err=%v)", ver, currentSchemaVersion, err)
	}
	if n, err := s.CatalogSize(); err != nil || n != 1 {
		t.Fatalf("post-upgrade CatalogSize = (%d, %v), want (1, nil)", n, err)
	}

	ctx := context.Background()
	// 1. Backfilled >=3-rune EN and ZH FTS searches.
	if page, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "quantum", Limit: 10}); err != nil || page.Total != 1 || page.Items[0].ID != ep1.ID {
		t.Fatalf("EN FTS backfill query = (%+v, %v)", page, err)
	}
	if zhFTS, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "北京文化", Limit: 10}); err != nil || zhFTS.Total != 1 || zhFTS.Items[0].ID != ep2.ID {
		t.Fatalf("ZH >=3-rune FTS backfill query = (%+v, %v)", zhFTS, err)
	}
	// 2-char CJK fallback search.
	if cjk, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "北京", Limit: 10}); err != nil || cjk.Total != 1 || cjk.Items[0].ID != ep2.ID {
		t.Fatalf("CJK 2-char episode query = (%+v, %v)", cjk, err)
	}

	// 2. Title-unchanged UPDATE must skip FTS5 trigger churn (WHEN OLD.title_lower != NEW.title_lower).
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var beforeChanges, afterUnchanged, afterChanged int
	if err := conn.QueryRowContext(ctx, "SELECT total_changes()").Scan(&beforeChanges); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "UPDATE podcast_episodes SET title_lower = title_lower, published = '2025-01-04T00:00:00Z' WHERE id = ?", ep3.ID); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT total_changes()").Scan(&afterUnchanged); err != nil {
		t.Fatal(err)
	}
	if delta := afterUnchanged - beforeChanges; delta != 1 {
		t.Fatalf("title-unchanged UPDATE caused %d total_changes (want 1; FTS trigger fired unnecessarily)", delta)
	}

	// 3. Title-changed UPDATE fires FTS5 trigger and updates FTS index.
	if _, err := conn.ExecContext(ctx, "UPDATE podcast_episodes SET title_lower = 'distributed consensus algorithms' WHERE id = ?", ep3.ID); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT total_changes()").Scan(&afterChanged); err != nil {
		t.Fatal(err)
	}
	if delta := afterChanged - afterUnchanged; delta <= 1 {
		t.Fatalf("title-changed UPDATE caused only %d total_changes (want >1 for FTS sync)", delta)
	}
	if stale, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "deep dive", Limit: 10}); err != nil || stale.Total != 0 {
		t.Fatalf("stale FTS match after direct title update = (%+v, %v)", stale, err)
	}
	if fresh, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "consensus", Limit: 10}); err != nil || fresh.Total != 1 || fresh.Items[0].ID != ep3.ID {
		t.Fatalf("updated FTS match after direct title update = (%+v, %v)", fresh, err)
	}

	// 4. Live RefreshMergePodcast insert + title-changed update + title-unchanged update.
	cur, err := s.GetPodcastFeed(feed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshMergePodcast(cur, &model.PodcastPreview{
		Feed: cur,
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Renamed Photonics Episode", URL: "https://ex/1.mp3", Published: "2025-01-02T00:00:00Z"},
			{GUID: "g2", Title: "北京文化漫谈", URL: "https://ex/2.mp3", Published: "2025-01-01T00:00:00Z"},
			{GUID: "g4", Title: "Fresh Astronomy Episode", URL: "https://ex/4.mp3", Published: "2025-01-05T00:00:00Z"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if old, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "quantum", Limit: 10}); err != nil || old.Total != 0 {
		t.Fatalf("stale FTS match after RefreshMergePodcast update = (%+v, %v)", old, err)
	}
	if updated, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "photonics", Limit: 10}); err != nil || updated.Total != 1 {
		t.Fatalf("updated FTS match = (%+v, %v)", updated, err)
	}
	if added, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "astronomy", Limit: 10}); err != nil || added.Total != 1 {
		t.Fatalf("inserted FTS match = (%+v, %v)", added, err)
	}

	// 5. DELETE removes FTS entry.
	if _, err := s.db.Exec("DELETE FROM podcast_episodes WHERE id = ?", ep2.ID); err != nil {
		t.Fatal(err)
	}
	if deleted, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "北京文化", Limit: 10}); err != nil || deleted.Total != 0 {
		t.Fatalf("deleted episode still matched FTS = (%+v, %v)", deleted, err)
	}

	// 6. Verify SQLite FTS5 internal integrity check passes after all operations.
	if _, err := s.db.Exec("INSERT INTO podcast_episodes_fts(podcast_episodes_fts) VALUES('integrity-check')"); err != nil {
		t.Fatalf("podcast_episodes_fts integrity-check failed: %v", err)
	}
}

func TestStationSearchIndexCJKWideAndFilteredRandom(t *testing.T) {
	s := testStore(t)
	stations := make([]model.Station, 0, 620)
	for i := range 600 {
		st := station(fmt.Sprintf("wide-%04d", i), fmt.Sprintf("Rock Radio %04d", i))
		st.CountryCode = "US"
		st.Country = "United States"
		st.Bitrate = uint32(64 + (i%3)*64)
		st.ClickCount = uint64(1000 - i)
		stations = append(stations, st)
	}
	for i := range 20 {
		st := station(fmt.Sprintf("cjk-%04d", i), fmt.Sprintf("北京交通广播 %02d", i))
		st.CountryCode = "CN"
		st.Country = "China"
		st.Bitrate = 192
		st.ClickCount = uint64(2000 - i)
		stations = append(stations, st)
	}
	mustPublish(t, s, stations...)

	// 2-char CJK
	cjk, err := s.Search(SearchRequest{Query: "北京", Limit: 10})
	if err != nil || cjk.Total != 20 || len(cjk.Items) != 10 || cjk.Items[0].StationUUID != "cjk-0000" {
		t.Fatalf("CJK search = (total=%d len=%d err=%v)", cjk.Total, len(cjk.Items), err)
	}
	// Wide query (>500 hits) with pagination
	wide, err := s.Search(SearchRequest{Query: "rock", Country: "US", MinBitrate: 128, Limit: 25, Offset: 10})
	if err != nil || wide.Total != 400 || len(wide.Items) != 25 {
		t.Fatalf("wide search = (total=%d len=%d err=%v)", wide.Total, len(wide.Items), err)
	}
	// Filtered random browse
	rnd, err := s.Search(SearchRequest{Sort: "random", Country: "CN", Limit: 5})
	if err != nil || rnd.Total != 20 || len(rnd.Items) != 5 {
		t.Fatalf("filtered random = (total=%d len=%d err=%v)", rnd.Total, len(rnd.Items), err)
	}
	// Direct SQL mutation invalidates searchIndex
	if _, err := s.db.Exec("UPDATE stations SET active = 0 WHERE uuid = 'cjk-0000'"); err != nil {
		t.Fatal(err)
	}
	cjk2, err := s.Search(SearchRequest{Query: "北京", Limit: 5})
	if err != nil || cjk2.Total != 19 || cjk2.Items[0].StationUUID != "cjk-0001" {
		t.Fatalf("post-SQL-mutation CJK search = (total=%d first=%+v err=%v)", cjk2.Total, cjk2.Items, err)
	}
}

func TestTrimHistoryTxAndDirectQueueSQL(t *testing.T) {
	s := testStore(t)
	st := station("st-hist", "Hist FM")
	mustPublish(t, s, st)
	if err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		for i := range 25 {
			if _, err := tx.Exec("INSERT INTO history(uuid, played_at) VALUES(?, ?)", st.StationUUID, int64(1000+i)); err != nil {
				return err
			}
		}
		return trimHistoryTx(tx, "history", 10)
	}); err != nil {
		t.Fatal(err)
	}
	var cnt int
	var minPlayed int64
	if err := s.db.QueryRow("SELECT COUNT(*), MIN(played_at) FROM history").Scan(&cnt, &minPlayed); err != nil {
		t.Fatal(err)
	}
	if cnt != 10 || minPlayed != 1015 {
		t.Fatalf("trimmed history = (cnt=%d, minPlayed=%d), want (10, 1015)", cnt, minPlayed)
	}

	// Direct SQL queue Add / Remove / Consume
	_, err := s.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://ex/q.xml", Title: "Q"},
		Episodes: []model.PodcastEpisode{
			{GUID: "q1", Title: "E1", URL: "https://ex/q1.mp3"},
			{GUID: "q2", Title: "E2", URL: "https://ex/q2.mp3"},
			{GUID: "q3", Title: "E3", URL: "https://ex/q3.mp3"},
		},
	}, "https://ex/q.xml")
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.QueryPodcastLibrary(context.Background(), model.PodcastLibraryQuery{View: "all", Limit: 10})
	if err != nil || len(page.Items) != 3 {
		t.Fatal(err)
	}
	e1, e2, e3 := page.Items[0].ID, page.Items[1].ID, page.Items[2].ID
	if err := s.PodcastQueueAdd(e1); err != nil {
		t.Fatal(err)
	}
	if err := s.PodcastQueueAdd(e2); err != nil {
		t.Fatal(err)
	}
	if err := s.PodcastQueueAdd(e3); err != nil {
		t.Fatal(err)
	}
	if err := s.PodcastQueueAdd(e2); err != nil { // idempotent duplicate
		t.Fatal(err)
	}
	if err := s.PodcastQueueRemove(e2); err != nil {
		t.Fatal(err)
	}
	next, err := s.PodcastQueueConsume(e1)
	if err != nil || next != e3 {
		t.Fatalf("PodcastQueueConsume(e1) = (%q, %v), want %q", next, err, e3)
	}
	q, err := s.ListPodcastQueue()
	if err != nil || len(q) != 1 || q[0].ID != e3 {
		t.Fatalf("remaining queue = (%+v, %v)", q, err)
	}
}

func TestCatalogIndexEQPAudit(t *testing.T) {
	s := testStore(t)
	stations := make([]model.Station, 0, 10000)
	countries := []struct{ code, name string }{
		{"US", "United States"}, {"GB", "United Kingdom"}, {"CN", "China"},
		{"DE", "Germany"}, {"JP", "Japan"}, {"FR", "France"},
		{"BR", "Brazil"}, {"CA", "Canada"}, {"AU", "Australia"}, {"ES", "Spain"},
	}
	for i := range 10000 {
		c := countries[i%len(countries)]
		st := station(fmt.Sprintf("cat-%05d", i), fmt.Sprintf("Station %05d", i))
		st.CountryCode = c.code
		st.Country = c.name
		st.Bitrate = uint32(64 + (i%5)*64)
		st.Votes = uint64(i % 500)
		st.ClickCount = uint64(10000 - i)
		stations = append(stations, st)
	}
	mustPublish(t, s, stations...)
	// Add 50 custom stations
	for i := range 50 {
		st := station(fmt.Sprintf("cust-%03d", i), fmt.Sprintf("Custom %03d", i))
		st.CountryCode = "US"
		st.Country = "United States"
		st.Bitrate = uint32(128 + (i%3)*64)
		st.ClickCount = uint64(500 - i)
		if err := s.AddCustomStation(&st); err != nil {
			t.Fatal(err)
		}
	}
	// Add 500 subscribed stations
	src := model.StationSource{Name: "Sub", URL: "https://example.org/sub.m3u", AutoRefresh: true}
	subStations := make([]model.Station, 500)
	for i := range 500 {
		st := station(fmt.Sprintf("sub-%04d", i), fmt.Sprintf("Subscribed %04d", i))
		st.SourceOrder = i
		st.CountryCode = "US"
		st.Country = "United States"
		st.Bitrate = 192
		subStations[i] = st
	}
	if err := s.CreateStationSource(&src, subStations); err != nil {
		t.Fatal(err)
	}
	queries := []struct {
		name string
		sql  string
		args []any
	}{
		{"browse_popularity", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id = '' ORDER BY clickcount DESC, votes DESC, name COLLATE NOCASE LIMIT 50", nil},
		{"browse_name", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id = '' ORDER BY name COLLATE NOCASE LIMIT 50", nil},
		{"browse_votes", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id = '' ORDER BY votes DESC, name COLLATE NOCASE LIMIT 50", nil},
		{"browse_bitrate", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id = '' ORDER BY bitrate DESC, clickcount DESC LIMIT 50", nil},
		{"browse_count", "SELECT COUNT(*) FROM stations WHERE stations.active = 1 AND stations.source_id = ''", nil},
		{"catalog_size", "SELECT COUNT(*) FROM stations WHERE active = 1 AND custom = 0 AND source_id = ''", nil},
		{"browse_country_pop", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id = '' AND stations.country = 'US' ORDER BY clickcount DESC, votes DESC, name COLLATE NOCASE LIMIT 50", nil},
		{"browse_country_count", "SELECT COUNT(*) FROM stations WHERE stations.active = 1 AND stations.source_id = '' AND stations.country = 'US'", nil},
		{"browse_minbitrate_pop", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id = '' AND stations.bitrate >= 256 ORDER BY clickcount DESC, votes DESC, name COLLATE NOCASE LIMIT 50", nil},
		{"browse_minbitrate_bitrate", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id = '' AND stations.bitrate >= 256 ORDER BY bitrate DESC, clickcount DESC LIMIT 50", nil},
		{"browse_minbitrate_count", "SELECT COUNT(*) FROM stations WHERE stations.active = 1 AND stations.source_id = '' AND stations.bitrate >= 256", nil},
		{"countries_facet_all", "SELECT country, countryname, COUNT(*) FROM stations WHERE active = 1 AND source_id = '' AND country <> '' GROUP BY country, countryname ORDER BY country, countryname", nil},
		{"custom_pop", "SELECT json FROM stations WHERE stations.active = 1 AND stations.custom = 1 AND stations.source_id = '' ORDER BY clickcount DESC, votes DESC, name COLLATE NOCASE LIMIT 50", nil},
		{"custom_bitrate", "SELECT json FROM stations WHERE stations.active = 1 AND stations.custom = 1 AND stations.source_id = '' ORDER BY bitrate DESC, clickcount DESC LIMIT 50", nil},
		{"custom_count", "SELECT COUNT(*) FROM stations WHERE stations.active = 1 AND stations.custom = 1 AND stations.source_id = ''", nil},
		{"custom_minbitrate", "SELECT json FROM stations WHERE stations.active = 1 AND stations.custom = 1 AND stations.source_id = '' AND stations.bitrate >= 192 ORDER BY bitrate DESC, clickcount DESC LIMIT 50", nil},
		{"subs_default", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id <> '' ORDER BY stations.source_id ASC, stations.source_order ASC, stations.name COLLATE NOCASE LIMIT 50", nil},
		{"subs_single", "SELECT json FROM stations WHERE stations.active = 1 AND stations.source_id <> '' AND stations.source_id = ? ORDER BY stations.source_id ASC, stations.source_order ASC, stations.name COLLATE NOCASE LIMIT 50", []any{src.ID}},
		{"random_rowids", "SELECT rowid FROM stations WHERE active = 1 AND source_id = ''", nil},
	}

	// Confirm the 4 demonstrably redundant v8 catalog partial indexes are absent.
	for _, dropped := range []string{
		"idx_stations_popularity_catalog",
		"idx_stations_name_catalog",
		"idx_stations_votes_catalog",
		"idx_stations_bitrate_catalog",
	} {
		var cnt int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?", dropped).Scan(&cnt); err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("redundant unused index %s should not exist", dropped)
		}
	}

	runEQP := func(label string) map[string]string {
		t.Logf("--- %s ---", label)
		plans := make(map[string]string, len(queries))
		for _, q := range queries {
			rows, err := s.db.Query("EXPLAIN QUERY PLAN "+q.sql, q.args...)
			if err != nil {
				t.Fatalf("%s: %v", q.name, err)
			}
			var details []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				_ = rows.Scan(&id, &parent, &unused, &detail)
				details = append(details, detail)
			}
			rows.Close()
			joined := strings.Join(details, " | ")
			plans[q.name] = joined
			t.Logf("%-26s => %s", q.name, joined)
		}
		return plans
	}
	noAnalyze := runEQP("WITHOUT ANALYZE")
	for _, name := range []string{"browse_popularity", "browse_name", "browse_votes", "browse_bitrate"} {
		if strings.Contains(noAnalyze[name], "TEMP B-TREE") {
			t.Fatalf("%s unexpectedly needed TEMP B-TREE: %s", name, noAnalyze[name])
		}
	}
	if !strings.Contains(noAnalyze["browse_country_count"], "idx_stations_country_catalog") {
		t.Fatalf("browse_country_count did not use idx_stations_country_catalog: %s", noAnalyze["browse_country_count"])
	}
	if !strings.Contains(noAnalyze["catalog_size"], "idx_stations_custom_bitrate_catalog") {
		t.Fatalf("catalog_size did not use idx_stations_custom_bitrate_catalog: %s", noAnalyze["catalog_size"])
	}
	if !strings.Contains(noAnalyze["custom_count"], "idx_stations_custom_bitrate_catalog") {
		t.Fatalf("custom_count did not use idx_stations_custom_bitrate_catalog: %s", noAnalyze["custom_count"])
	}
	if _, err := s.db.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}
	withAnalyze := runEQP("WITH ANALYZE")
	if !strings.Contains(withAnalyze["countries_facet_all"], "idx_stations_country_catalog") {
		t.Fatalf("countries_facet_all (with ANALYZE) did not use idx_stations_country_catalog: %s", withAnalyze["countries_facet_all"])
	}
}
