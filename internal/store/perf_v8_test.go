package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"radio-desktop/internal/model"
)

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
	dbPath := filepath.Join(t.TempDir(), "v7.db")
	s0, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	feed, err := s0.SubscribePodcast(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: "https://ex/fts.xml", Title: "FTS Show"},
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Quantum Computing Basics", URL: "https://ex/1.mp3", Published: "2025-01-02T00:00:00Z"},
			{GUID: "g2", Title: "北京文化漫谈", URL: "https://ex/2.mp3", Published: "2025-01-01T00:00:00Z"},
		},
	}, "https://ex/fts.xml")
	if err != nil {
		t.Fatal(err)
	}
	// Roll back to v7 state (drop v8 FTS table/triggers & reset user_version=7) to test real migration backfill.
	if _, err := s0.db.Exec(`
		DROP TRIGGER IF EXISTS trg_podcast_episodes_fts_ai;
		DROP TRIGGER IF EXISTS trg_podcast_episodes_fts_ad;
		DROP TRIGGER IF EXISTS trg_podcast_episodes_fts_au;
		DROP TABLE IF EXISTS podcast_episodes_fts;
		PRAGMA user_version = 7;
	`); err != nil {
		t.Fatal(err)
	}
	s0.Close()

	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var ver int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != currentSchemaVersion {
		t.Fatalf("user_version = %d, want %d (err=%v)", ver, currentSchemaVersion, err)
	}

	ctx := context.Background()
	// Backfilled >=3-rune FTS search
	page, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "quantum", Limit: 10})
	if err != nil || page.Total != 1 || page.Items[0].Title != "Quantum Computing Basics" {
		t.Fatalf("FTS backfill query = (%+v, %v)", page, err)
	}
	// 2-char CJK fallback search
	cjk, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "北京", Limit: 10})
	if err != nil || cjk.Total != 1 || cjk.Items[0].Title != "北京文化漫谈" {
		t.Fatalf("CJK episode query = (%+v, %v)", cjk, err)
	}
	// Live insert/update trigger sync via RefreshMergePodcast
	cur, err := s.GetPodcastFeed(feed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RefreshMergePodcast(cur, &model.PodcastPreview{
		Feed: cur,
		Episodes: []model.PodcastEpisode{
			{GUID: "g1", Title: "Renamed Photonics Episode", URL: "https://ex/1.mp3", Published: "2025-01-02T00:00:00Z"},
			{GUID: "g3", Title: "Fresh Astronomy Episode", URL: "https://ex/3.mp3", Published: "2025-01-03T00:00:00Z"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if old, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "quantum", Limit: 10}); err != nil || old.Total != 0 {
		t.Fatalf("stale FTS match after update = (%+v, %v)", old, err)
	}
	if updated, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "photonics", Limit: 10}); err != nil || updated.Total != 1 {
		t.Fatalf("updated FTS match = (%+v, %v)", updated, err)
	}
	if added, err := s.QueryPodcastLibrary(ctx, model.PodcastLibraryQuery{View: "all", Query: "astronomy", Limit: 10}); err != nil || added.Total != 1 {
		t.Fatalf("inserted FTS match = (%+v, %v)", added, err)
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
