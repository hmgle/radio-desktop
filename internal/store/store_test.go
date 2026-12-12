package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"radio-desktop/internal/model"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenEscapesDatabasePath(t *testing.T) {
	name := "radio #1%.db"
	if runtime.GOOS != "windows" {
		name = "radio #1%?.db"
	}
	path := filepath.Join(t.TempDir(), name)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetMeta("test", "saved"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database was not created at the requested path: %v", err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if value, ok, err := s.GetMeta("test"); err != nil || !ok || value != "saved" {
		t.Fatalf("reopened database: %q, %v, %v", value, ok, err)
	}
}

func TestReadDuringCatalogWrite(t *testing.T) {
	s := testStore(t)
	mustPublish(t, s, station("aaaaaaaa-1111-2222-3333-444444444444", "A"))
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE stations SET name = 'pending'"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		res, err := s.Search(SearchRequest{})
		if err == nil && (res.Total != 1 || res.Items[0].Name != "A") {
			err = fmt.Errorf("unexpected snapshot: %+v", res)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("read blocked behind write transaction")
	}
}

func station(uuid, name string) model.Station {
	return model.Station{
		StationUUID:   uuid,
		Name:          name,
		URL:           "https://example.com/" + uuid + ".mp3",
		URLResolved:   "https://example.com/" + uuid + ".mp3",
		Country:       "France",
		CountryCode:   "FR",
		Language:      "French",
		LanguageCodes: "fr",
		Tags:          "jazz,news",
		Bitrate:       128,
		Votes:         10,
		ClickCount:    100,
	}
}

func mustPublish(t *testing.T, s *Store, stations ...model.Station) {
	t.Helper()
	if err := s.PublishCatalog(stations); err != nil {
		t.Fatal(err)
	}
}

func TestFacetCountsDistinctStations(t *testing.T) {
	s := testStore(t)
	st := station("aaaaaaaa-1111-2222-3333-444444444444", "A")
	st.Language, st.LanguageCodes, st.Tags = "French,french", "french,fr", "jazz,Jazz"
	mustPublish(t, s, st)
	// Existing databases may already contain repeated tokens.
	for _, query := range []string{
		"INSERT INTO station_lang(uuid, lang) VALUES(?, 'french')",
		"INSERT INTO station_tag(uuid, tag) VALUES(?, 'jazz')",
	} {
		if _, err := s.db.Exec(query, st.StationUUID); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []struct {
		name string
		load func(string, string, int) ([]Facet, error)
	}{{"language", s.Languages}, {"tag", s.Tags}} {
		rows, err := query.load("", "all", 300)
		if err != nil || len(rows) == 0 {
			t.Fatalf("%s facets: %v, %v", query.name, rows, err)
		}
		for _, row := range rows {
			if row.Count != 1 {
				t.Errorf("%s %q counts %d stations, want 1", query.name, row.Value, row.Count)
			}
		}
	}
}

func TestPublishAndSearch(t *testing.T) {
	s := testStore(t)
	jazz := station("aaaaaaaa-1111-2222-3333-444444444444", "Jazz Radio")
	jazz.Tags = "jazz"
	info := station("bbbbbbbb-1111-2222-3333-444444444444", "France Info")
	info.Tags = "news,talk"
	mustPublish(t, s, jazz, info)

	res, err := s.Search(SearchRequest{Query: "jazz"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].Name != "Jazz Radio" {
		t.Fatalf("query jazz: got %+v", res)
	}

	res, err = s.Search(SearchRequest{Country: "fr"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 2 {
		t.Fatalf("country FR: total %d", res.Total)
	}

	res, err = s.Search(SearchRequest{Language: "french"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 2 {
		t.Fatalf("language french: total %d", res.Total)
	}

	res, err = s.Search(SearchRequest{Tag: "news"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || res.Items[0].Name != "France Info" {
		t.Fatalf("tag news: %+v", res)
	}

	res, err = s.Search(SearchRequest{MinBitrate: 256})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 0 {
		t.Fatalf("min-bitrate 256: total %d", res.Total)
	}
}

func TestSearchSortingAndPaging(t *testing.T) {
	s := testStore(t)
	var batch []model.Station
	for i := 0; i < 12; i++ {
		st := station(
			string(rune('a'+i))+"aaaaaaa-1111-2222-3333-444444444444",
			"Station "+string(rune('A'+i)))
		st.ClickCount = uint64(i)
		st.Votes = uint64(100 - i)
		batch = append(batch, st)
	}
	mustPublish(t, s, batch...)

	res, _ := s.Search(SearchRequest{Sort: "popularity", Limit: 5})
	if len(res.Items) != 5 || res.Total != 12 {
		t.Fatalf("popularity page1: %d items, total %d", len(res.Items), res.Total)
	}
	if res.Items[0].ClickCount != 11 {
		t.Fatalf("popularity first = %+v", res.Items[0])
	}
	page2, _ := s.Search(SearchRequest{Sort: "popularity", Limit: 5, Offset: 10})
	if len(page2.Items) != 2 {
		t.Fatalf("page2: %d items", len(page2.Items))
	}
	byName, _ := s.Search(SearchRequest{Sort: "name"})
	if byName.Items[0].Name != "Station A" {
		t.Fatalf("name sort first = %s", byName.Items[0].Name)
	}
	byVotes, _ := s.Search(SearchRequest{Sort: "votes"})
	if byVotes.Items[0].Votes != 100 {
		t.Fatalf("votes sort first votes = %d", byVotes.Items[0].Votes)
	}
}

func TestSearchEscapesLikeWildcards(t *testing.T) {
	s := testStore(t)
	mustPublish(t, s, station("aaaaaaaa-1111-2222-3333-444444444444", "100% Hits"))
	res, err := s.Search(SearchRequest{Query: "100%"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 {
		t.Fatalf("literal %% query: total %d", res.Total)
	}
}

func TestFavoritesAndHistorySources(t *testing.T) {
	s := testStore(t)
	if err := s.AddFavorite(""); err == nil {
		t.Fatal("accepted an empty favorite ID")
	}
	a := station("aaaaaaaa-1111-2222-3333-444444444444", "A")
	b := station("bbbbbbbb-1111-2222-3333-444444444444", "B")
	c := station("cccccccc-1111-2222-3333-444444444444", "Unplayed")
	mustPublish(t, s, a, b, c)

	if err := s.AddFavorite(a.StationUUID); err != nil {
		t.Fatal(err)
	}
	res, _ := s.Search(SearchRequest{Source: "favorites"})
	if res.Total != 1 || res.Items[0].Name != "A" {
		t.Fatalf("favorites source: %+v", res)
	}
	if st, ok, _ := s.GetStation(a.StationUUID); !ok || !st.Favorite {
		t.Fatalf("GetStation favorite flag: %+v", st)
	}

	if err := s.AddPlay(a.StationUUID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPlay(b.StationUUID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPlay(a.StationUUID); err != nil {
		t.Fatal(err)
	}
	res, _ = s.Search(SearchRequest{Source: "history"})
	if res.Total != 2 || res.Items[0].Name != "A" {
		t.Fatalf("history source (deduped, recency): %+v", res)
	}

	if err := s.RemoveFavorite(a.StationUUID); err != nil {
		t.Fatal(err)
	}
	res, _ = s.Search(SearchRequest{Source: "favorites"})
	if res.Total != 0 {
		t.Fatalf("favorites after remove: %+v", res)
	}
}

func TestHistoryOrdersPlaysWithinTheSameSecond(t *testing.T) {
	s := testStore(t)
	a := station("aaaaaaaa-1111-2222-3333-444444444444", "A")
	b := station("bbbbbbbb-1111-2222-3333-444444444444", "B")
	mustPublish(t, s, a, b)
	for _, uuid := range []string{a.StationUUID, b.StationUUID} {
		if _, err := s.db.Exec("INSERT INTO history(uuid, played_at) VALUES(?, 123)", uuid); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.Search(SearchRequest{Source: "history"})
	if err != nil || len(res.Items) != 2 || res.Items[0].StationUUID != b.StationUUID {
		t.Fatalf("latest play should come first: %+v, %v", res, err)
	}
}

func TestDelistedStationsRemainInFavoritesAndHistory(t *testing.T) {
	s := testStore(t)
	a, b := station("a", "Archived"), station("b", "Active")
	mustPublish(t, s, a, b)
	if err := s.AddFavorite("a"); err != nil {
		t.Fatal(err)
	}
	for _, uuid := range []string{"a", "a", "b"} {
		if err := s.AddPlay(uuid); err != nil {
			t.Fatal(err)
		}
	}
	mustPublish(t, s, b)
	for _, source := range []string{"favorites", "history"} {
		res, err := s.Search(SearchRequest{Source: source, Query: "Archived"})
		if err != nil || len(res.Items) != 1 || !res.Items[0].Inactive {
			t.Fatalf("%s lost delisted station: %+v, %v", source, res, err)
		}
	}
	res, err := s.Search(SearchRequest{Query: "Archived"})
	if err != nil || res.Total != 0 {
		t.Fatalf("delisted station in exploration: %+v, %v", res, err)
	}
	if err := s.RemoveHistory("a"); err != nil {
		t.Fatal(err)
	}
	res, err = s.Search(SearchRequest{Source: "history"})
	if err != nil || res.Total != 1 || res.Items[0].StationUUID != "b" {
		t.Fatalf("history cleanup: %+v, %v", res, err)
	}
	got, ok, err := s.GetStation("a")
	if err != nil || !ok || !got.Favorite || !got.Inactive {
		t.Fatalf("cleanup changed station: %+v, %v", got, err)
	}
	if err := s.RemoveFavorite("a"); err != nil {
		t.Fatal(err)
	}
}

func TestCustomStations(t *testing.T) {
	s := testStore(t)
	mustPublish(t, s, station("aaaaaaaa-1111-2222-3333-444444444444", "Catalog"))

	st := model.Station{Name: "My Stream", URL: "https://example.net/live.aac"}
	if err := s.AddCustomStation(&st); err != nil {
		t.Fatal(err)
	}
	if st.StationUUID == "" || !st.Custom {
		t.Fatalf("uuid/custom not set: %+v", st)
	}
	res, _ := s.Search(SearchRequest{Source: "custom"})
	if res.Total != 1 || res.Items[0].Name != "My Stream" {
		t.Fatalf("custom source: %+v", res)
	}
	if err := s.AddFavorite(st.StationUUID); err != nil {
		t.Fatal(err)
	}

	if err := s.RemoveCustomStation("aaaaaaaa-1111-2222-3333-444444444444"); err == nil {
		t.Fatal("removing a catalog station should fail")
	}
	if err := s.RemoveCustomStation(st.StationUUID); err != nil {
		t.Fatal(err)
	}
	res, _ = s.Search(SearchRequest{})
	if res.Total != 1 {
		t.Fatalf("after custom removal total = %d", res.Total)
	}
}

func TestRemoveCustomStationIsAtomic(t *testing.T) {
	s := testStore(t)
	st := station("custom-test", "Custom")
	if err := s.AddCustomStation(&st); err != nil {
		t.Fatal(err)
	}
	if err := s.AddFavorite(st.StationUUID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPlay(st.StationUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("CREATE TRIGGER fail_delete BEFORE DELETE ON station_tag BEGIN SELECT RAISE(ABORT, 'disk failure'); END"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveCustomStation(st.StationUUID); err == nil {
		t.Fatal("expected deletion failure")
	}
	if got, ok, err := s.GetStation(st.StationUUID); err != nil || !ok || !got.Favorite {
		t.Fatalf("failed deletion lost the station: %+v, %v, %v", got, ok, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_delete"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveCustomStation(st.StationUUID); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"stations", "station_lang", "station_tag", "favorites", "history"} {
		var n int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE uuid = ?", st.StationUUID).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s retained deleted station: count %d, %v", table, n, err)
		}
	}
}

func TestCustomTokensSurviveUpdateAndPublish(t *testing.T) {
	s := testStore(t)
	catalog := station("aaaaaaaa-1111-2222-3333-444444444444", "Catalog")
	mustPublish(t, s, catalog)
	custom := model.Station{Name: "Custom", URL: "https://example.com", Tags: "unique-tag", Language: "unique-language"}
	if err := s.AddCustomStation(&custom); err != nil {
		t.Fatal(err)
	}
	if err := s.AddCustomStation(&custom); err != nil {
		t.Fatal(err)
	}
	mustPublish(t, s, catalog)
	for _, req := range []SearchRequest{{Tag: "unique-tag"}, {Language: "unique-language"}} {
		res, err := s.Search(req)
		if err != nil || res.Total != 1 {
			t.Fatalf("search %+v: %+v, %v", req, res, err)
		}
	}
	tags, err := s.Tags("unique-tag", "all", 10)
	if err != nil || len(tags) != 1 || tags[0].Count != 1 {
		t.Fatalf("tags: %+v, %v", tags, err)
	}
	countries, err := s.Countries("_", "all", 10)
	if err != nil || len(countries) != 0 {
		t.Fatalf("countries: %+v, %v", countries, err)
	}
}

func TestRepublishDeactivatesMissingAndKeepsFavorites(t *testing.T) {
	s := testStore(t)
	a := station("aaaaaaaa-1111-2222-3333-444444444444", "A")
	b := station("bbbbbbbb-1111-2222-3333-444444444444", "B")
	mustPublish(t, s, a, b)
	if err := s.AddFavorite(b.StationUUID); err != nil {
		t.Fatal(err)
	}

	// Second sync drops B: it becomes inactive but the favorite survives.
	b.Name = "A2"
	b.StationUUID = a.StationUUID
	mustPublish(t, s, b)

	if n, _ := s.CatalogSize(); n != 1 {
		t.Fatalf("catalog size = %d, want 1", n)
	}
	if _, ok, _ := s.GetStation("bbbbbbbb-1111-2222-3333-444444444444"); !ok {
		t.Fatal("B should still exist as a row")
	}
	res, _ := s.Search(SearchRequest{Source: "favorites"})
	if res.Total != 1 || !res.Items[0].Inactive {
		t.Fatalf("favorites should retain inactive station: %+v", res)
	}
	if err := s.AddFavorite("bbbbbbbb-1111-2222-3333-444444444444"); err != nil {
		t.Fatal(err)
	}
}

func TestShrinkProtection(t *testing.T) {
	s := testStore(t)
	big := make([]model.Station, 2000)
	for i := range big {
		big[i] = station(fmt.Sprintf("aaaaaaaa-1111-2222-3333-%012d", i), fmt.Sprintf("S%04d", i))
	}
	mustPublish(t, s, big...)

	err := s.PublishCatalog(big[:100]) // 100 < 2000*75%
	if !errors.Is(err, ErrShrink) {
		t.Fatalf("want ErrShrink, got %v", err)
	}
	// Database unchanged.
	if n, _ := s.CatalogSize(); n != 2000 {
		t.Fatalf("catalog size after rejected sync = %d", n)
	}
}

func TestEmptyCatalogCannotEraseBootstrap(t *testing.T) {
	s := testStore(t)
	mustPublish(t, s, station("aaaaaaaa-1111-2222-3333-444444444444", "Bootstrap"))
	if err := s.PublishCatalog(nil); !errors.Is(err, ErrShrink) {
		t.Fatalf("empty sync should be rejected: %v", err)
	}
	if n, err := s.CatalogSize(); err != nil || n != 1 {
		t.Fatalf("bootstrap catalog lost: count %d, %v", n, err)
	}
}

func TestFacets(t *testing.T) {
	s := testStore(t)
	de := station("aaaaaaaa-1111-2222-3333-444444444444", "De")
	de.Country, de.CountryCode, de.Language, de.LanguageCodes, de.Tags = "Germany", "DE", "german", "de", "rock"
	mustPublish(t, s, de, station("bbbbbbbb-1111-2222-3333-444444444444", "Fr"))

	cs, err := s.Countries("", "all", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 || cs[0].Value == "" {
		t.Fatalf("countries: %+v", cs)
	}
	cs, _ = s.Countries("d", "all", 10)
	if len(cs) != 1 || cs[0].Value != "DE" {
		t.Fatalf("country prefix d: %+v", cs)
	}
	ls, _ := s.Languages("ger", "all", 10)
	if len(ls) != 1 || ls[0].Value != "german" {
		t.Fatalf("languages: %+v", ls)
	}
	ts, _ := s.Tags("", "all", 10)
	if len(ts) != 3 { // rock, jazz, news
		t.Fatalf("tags: %+v", ts)
	}
}

func TestCountryFacetsChinesePrefixes(t *testing.T) {
	s := testStore(t)
	var stations []model.Station
	for _, country := range []struct {
		code, name string
		count      int
	}{
		{"AU", "Australia", 4},
		{"CF", "Central African Republic", 1},
		{"CN", "China", 2},
		{"HK", "Hong Kong", 1},
		{"MO", "Macao", 1},
		{"TW", "Taiwan", 1},
		{"QZ", "Unrecognized country", 1},
		{"ZZ", "Unknown country", 1},
		{"JP", "Japan", 1},
	} {
		for range country.count {
			st := station(fmt.Sprintf("country-%d", len(stations)), "Country fixture")
			st.Country, st.CountryCode = country.name, country.code
			stations = append(stations, st)
		}
	}
	mustPublish(t, s, stations...)
	if _, err := s.db.Exec("UPDATE stations SET active=0 WHERE country='JP'"); err != nil {
		t.Fatal(err)
	}
	chineseLabels := map[string]string{
		"AU": "澳大利亚", "CF": "中非共和国", "CN": "中国",
		"HK": "中国香港特别行政区", "MO": "中国澳门特别行政区", "TW": "台湾",
	}
	for _, tc := range []struct {
		prefix string
		limit  int
		codes  []string
	}{
		{"中", 10, []string{"CN", "CF", "HK", "MO"}},
		{" 中国　", 10, []string{"CN", "HK", "MO"}},
		{"中国香", 10, []string{"HK"}},
		{"台", 10, []string{"TW"}},
		{" c ", 10, []string{"CN", "CF"}},
		{"cn", 10, []string{"CN"}},
		{"CHi", 10, []string{"CN"}},
		{"central", 10, []string{"CF"}},
		{"qz", 10, []string{"QZ"}},
		{"zz", 10, []string{"ZZ"}},
		{"香", 10, []string{"HK"}},
		{"香港", 10, []string{"HK"}},
		{" 香港　", 10, []string{"HK"}},
		{"澳", 10, []string{"AU", "MO"}},
		{"澳门", 10, []string{"MO"}},
		{"国", 10, []string{}},
		{"日本", 10, []string{}},
		{"%", 10, []string{}},
		{"_", 10, []string{}},
		{"' OR 1=1 --", 10, []string{}},
		{"", 1, []string{"AU"}},
		{"中国", 1, []string{"CN"}},
		{"香", 1, []string{"HK"}},
		{"澳门", 1, []string{"MO"}},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.prefix, tc.limit), func(t *testing.T) {
			facets, err := s.Countries(tc.prefix, "all", tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			codes := []string{}
			for _, facet := range facets {
				codes = append(codes, facet.Value)
				if facet.LabelZh != chineseLabels[facet.Value] {
					t.Fatalf("Chinese label for %s = %q, want %q", facet.Value, facet.LabelZh, chineseLabels[facet.Value])
				}
				if facet.Value == "CN" && (facet.Count != 2 || facet.Label != "china") {
					t.Fatalf("country count or catalog label changed: %+v", facet)
				}
			}
			if !reflect.DeepEqual(codes, tc.codes) {
				t.Fatalf("codes = %v, want %v", codes, tc.codes)
			}
		})
	}
	selected, err := s.Search(SearchRequest{Country: "CN"})
	if err != nil || selected.Total != 2 || selected.Items[0].Country != "China" {
		t.Fatalf("country filter or original metadata changed: %+v, %v", selected, err)
	}
}

func TestMetaAndTokensRebuilt(t *testing.T) {
	s := testStore(t)
	if _, ok, _ := s.GetMeta("last_sync"); ok {
		t.Fatal("meta should start empty")
	}
	if err := s.SetMeta("last_sync", "12345"); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := s.GetMeta("last_sync"); !ok || v != "12345" {
		t.Fatalf("meta = %q %v", v, ok)
	}
	if err := s.SetMeta("last_sync", "67890"); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := s.GetMeta("last_sync"); v != "67890" {
		t.Fatalf("meta update = %q", v)
	}
}

func TestClearHistoryPreservesOtherData(t *testing.T) {
	s := testStore(t)
	custom := station("", "Custom")
	if err := s.AddCustomStation(&custom); err != nil {
		t.Fatal(err)
	}
	if err := s.AddFavorite(custom.StationUUID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPlay(custom.StationUUID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMeta("pref_last_station", custom.StationUUID); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearHistory(); err != nil {
		t.Fatal(err)
	}
	result, err := s.Search(SearchRequest{Source: "history"})
	if err != nil || result.Total != 0 {
		t.Fatalf("history = %+v, %v", result, err)
	}
	st, ok, err := s.GetStation(custom.StationUUID)
	if err != nil || !ok || !st.Favorite || !st.Custom {
		t.Fatalf("station changed: %+v, %v", st, err)
	}
	last, _, err := s.GetMeta("pref_last_station")
	if err != nil || last != custom.StationUUID {
		t.Fatal("last selection changed")
	}
}

func TestCatalogOrderUsesMatchingIndex(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, sort := range []string{"popularity", "name"} {
		t.Run(sort, func(t *testing.T) {
			req := SearchRequest{Sort: sort}
			where, args := searchWhere(req)
			rows, err := s.db.Query("EXPLAIN QUERY PLAN SELECT json FROM stations "+where+" "+searchOrder(req)+" LIMIT 50", args...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			usesIndex := false
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(detail, "TEMP B-TREE") {
					t.Fatalf("catalog ordering still needs a temporary sort: %s", detail)
				}
				usesIndex = usesIndex || strings.Contains(detail, "idx_stations_"+sort)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !usesIndex {
				t.Fatal("catalog order does not use its matching index")
			}
		})
	}
}

func TestCancelledPublicationRollsBackActiveTransaction(t *testing.T) {
	s := testStore(t)
	old := model.Station{StationUUID: "old", Name: "Old catalog", URL: "https://test/old"}
	if err := s.PublishCatalog([]model.Station{old}); err != nil {
		t.Fatal(err)
	}
	stations := make([]model.Station, 5000)
	for i := range stations {
		stations[i] = model.Station{StationUUID: fmt.Sprintf("new-%d", i), Name: "New", URL: "https://test/new", Language: "english", Tags: "jazz,rock"}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probe, err := s.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	if _, err := probe.ExecContext(t.Context(), "PRAGMA busy_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.PublishCatalogContext(ctx, stations) }()
	// Observe the writer lock from another SQLite connection, then cancel
	// during publication rather than relying on a machine-specific sleep.
	deadline := time.After(3 * time.Second)
	for {
		if _, err := probe.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
			if !strings.Contains(err.Error(), "SQLITE_BUSY") {
				t.Fatal(err)
			}
			break
		}
		if _, err := probe.ExecContext(t.Context(), "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("publication finished before cancellation: %v", err)
		case <-deadline:
			t.Fatal("publication never acquired the writer lock")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled publication committed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("publication ignored cancellation")
	}
	result, err := s.Search(SearchRequest{})
	if err != nil || result.Total != 1 || result.Items[0].StationUUID != "old" {
		t.Fatalf("cancelled publication damaged the previous catalog: %+v, %v", result, err)
	}
}

func TestDelistedStationsKeepSearchTokensAndSourceFacets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	old := station("old", "Archived")
	old.Language, old.LanguageCodes, old.Tags = "Français", "fr", " Jazz, Jazz "
	old.Country, old.CountryCode = "France", "FR"
	live := station("live", "Live")
	live.Language, live.LanguageCodes, live.Tags, live.Country, live.CountryCode = "English", "en", "rock", "Canada", "CA"
	if err := s.PublishCatalog([]model.Station{old, live}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddFavorite(old.StationUUID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.AddPlay(old.StationUUID); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PublishCatalog([]model.Station{live}); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		for _, source := range []string{"favorites", "history", "all", "custom"} {
			want := 0
			if source == "favorites" || source == "history" {
				want = 1
			}
			for _, req := range []SearchRequest{{Language: "FRANÇAIS"}, {Language: "fr"}, {Tag: "Jazz"}, {Language: "fr", Tag: "jazz"}} {
				req.Source = source
				res, err := s.Search(req)
				if err != nil || res.Total != want || len(res.Items) != want || want == 1 && !res.Items[0].Inactive {
					t.Errorf("search %+v: %+v, %v", req, res, err)
				}
			}
			for _, facet := range []struct {
				load          func(string, string, int) ([]Facet, error)
				prefix, value string
			}{{s.Countries, "法", "FR"}, {s.Languages, "fran", "français"}, {s.Tags, "jaz", "jazz"}} {
				values, err := facet.load(facet.prefix, source, 10)
				if err != nil || len(values) != want || want == 1 && (values[0].Value != facet.value || values[0].Count != 1) {
					t.Errorf("facet %q in %s: %+v, %v", facet.value, source, values, err)
				}
			}
		}
	}
	check()

	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchemaVersion {
		t.Fatalf("unexpected schema v%d (want %d): %v", version, currentSchemaVersion, err)
	}
	for _, table := range []string{"station_lang", "station_tag"} {
		var count int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE uuid = 'old'").Scan(&count); err != nil || count != 0 {
			t.Fatalf("legacy app would include archived tokens from %s: count=%d err=%v", table, count, err)
		}
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	check()

	// When the station returns, replace its old tokens with the new ones.
	old.Tags, old.Language, old.LanguageCodes = "blues", "English", "en"
	if err := s.PublishCatalog([]model.Station{old, live}); err != nil {
		t.Fatal(err)
	}
	res, err := s.Search(SearchRequest{Source: "favorites", Tag: "jazz"})
	if err != nil || res.Total != 0 {
		t.Fatalf("relisted station retained old tags: %+v, %v", res, err)
	}
	res, err = s.Search(SearchRequest{Source: "favorites", Tag: "blues", Language: "en"})
	if err != nil || res.Total != 1 || len(res.Items) != 1 || res.Items[0].Inactive {
		t.Fatalf("relisted station did not get new tokens: %+v, %v", res, err)
	}
}

func TestPreviewFacetCleanupRollsBackOnDeleteFailure(t *testing.T) {
	for _, failedTable := range []string{"station_lang", "station_tag"} {
		t.Run(failedTable, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "radio.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			archived, live := station("archived", "Archived"), station("live", "Live")
			archived.Language, archived.LanguageCodes, archived.Tags = "English", "en", "jazz"
			live.Language, live.LanguageCodes, live.Tags = "Spanish", "", "rock"
			if err := s.PublishCatalog([]model.Station{archived, live}); err != nil {
				t.Fatal(err)
			}
			if err := s.PublishCatalog([]model.Station{live}); err != nil {
				t.Fatal(err)
			}
			// Older previews kept these tokens after delisting a station.
			// A failed tag deletion must roll back the language deletion.
			if _, err := s.db.Exec(`
INSERT INTO station_lang(uuid, lang) VALUES('archived', 'english');
INSERT INTO station_tag(uuid, tag) VALUES('archived', 'jazz');
PRAGMA user_version = 2;
CREATE TRIGGER fail_archived_facet BEFORE DELETE ON ` + failedTable + `
WHEN OLD.uuid = 'archived' BEGIN SELECT RAISE(ABORT, 'injected facet delete failure'); END;`); err != nil {
				t.Fatal(err)
			}
			s.Close()
			if failed, err := Open(path); err == nil || !strings.Contains(err.Error(), "injected facet delete failure") {
				if failed != nil {
					failed.Close()
				}
				t.Fatalf("Open did not return the migration failure: %v", err)
			}

			// Inspect without running migrations, just as a subsequent launch
			// would find the database after the failed Open closed it.
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var version int
			if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 2 {
				t.Fatalf("failed migration changed user_version to %d: %v", version, err)
			}
			for _, table := range []string{"station_lang", "station_tag"} {
				var count int
				if err := db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE uuid = 'archived'").Scan(&count); err != nil || count != 1 {
					t.Fatalf("%s did not roll back: count=%d err=%v", table, count, err)
				}
			}
			if _, err := db.Exec("DROP TRIGGER fail_archived_facet"); err != nil {
				t.Fatal(err)
			}
			db.Close()
			retried, err := Open(path)
			if err != nil {
				t.Fatalf("migration could not be retried: %v", err)
			}
			defer retried.Close()
			if err := retried.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != currentSchemaVersion {
				t.Fatalf("retried migration did not reach user_version %d: %d, %v", currentSchemaVersion, version, err)
			}
			for _, table := range []string{"station_lang", "station_tag"} {
				var count int
				var uuid string
				if err := retried.db.QueryRow("SELECT COUNT(*), MIN(uuid) FROM "+table).Scan(&count, &uuid); err != nil || count != 1 || uuid != "live" {
					t.Fatalf("%s did not retain just the active token: count=%d uuid=%q err=%v", table, count, uuid, err)
				}
			}
			if result, err := retried.Search(SearchRequest{Source: "favorites", Language: "english", Tag: "jazz"}); err != nil || result.Total != 0 {
				t.Fatalf("migration changed source membership: %+v, %v", result, err)
			}
			if err := retried.AddFavorite("archived"); err != nil {
				t.Fatal(err)
			}
			if result, err := retried.Search(SearchRequest{Source: "favorites", Language: "english", Tag: "jazz"}); err != nil || result.Total != 1 {
				t.Fatalf("archived station no longer matches its tokens: %+v, %v", result, err)
			}
		})
	}
}

func TestQueryContextCancellation(t *testing.T) {
	s := testStore(t)
	if err := s.PublishCatalog([]model.Station{{
		StationUUID: "cancel-test-1",
		Name:        "Cancel FM",
		CountryCode: "US",
		Country:     "United States",
		Language:    "english",
		Tags:        "jazz",
		URL:         "https://stream.example/live.mp3",
	}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.SearchContext(ctx, SearchRequest{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("SearchContext err = %v, want context.Canceled", err)
	}
	if _, err := s.CountriesContext(ctx, "", "all", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("CountriesContext err = %v, want context.Canceled", err)
	}
	if _, err := s.LanguagesContext(ctx, "", "all", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("LanguagesContext err = %v, want context.Canceled", err)
	}
	if _, err := s.TagsContext(ctx, "", "all", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("TagsContext err = %v, want context.Canceled", err)
	}
}
