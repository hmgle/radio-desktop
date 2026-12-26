package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"radio-desktop/internal/model"
)

func TestStationSourcesIsolationOrderAndLifecycle(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	// Seed directory station and manual custom station.
	dirSt := station("11111111-1111-1111-1111-111111111111", "Directory Jazz")
	dirSt.Tags = "jazz"
	dirSt.Country = "Germany"
	dirSt.CountryCode = "DE"
	if err := s.PublishCatalog([]model.Station{dirSt}); err != nil {
		t.Fatal(err)
	}
	customSt := model.Station{Name: "My Manual Stream", URL: "https://manual.example/live.mp3", Tags: "indie"}
	if err := s.AddCustomStation(&customSt); err != nil {
		t.Fatal(err)
	}

	// Create subscribed source with non-alphabetical order.
	src := &model.StationSource{
		Name:        "National Radio",
		URL:         "https://example.org/radio.m3u?cat=1",
		AutoRefresh: true,
	}
	subStations := []model.Station{
		{StationUUID: "sub-1", Name: "Zebra Radio", URL: "https://sub.example/1.m3u8", Tags: "national", SourceGroup: "national", Country: "China", CountryCode: "CN"},
		{StationUUID: "sub-2", Name: "Alpha Radio", URL: "https://sub.example/2.m3u8", Tags: "music", SourceGroup: "music"},
	}
	if err := s.CreateStationSource(src, subStations); err != nil {
		t.Fatalf("CreateStationSource: %v", err)
	}

	// Duplicate exact URL (preserving query params) rejected.
	dup := &model.StationSource{Name: "Dup", URL: "https://example.org/radio.m3u?cat=1"}
	if err := s.CreateStationSource(dup, subStations); !errors.Is(err, ErrStationSourceExists) {
		t.Fatalf("duplicate URL err = %v, want ErrStationSourceExists", err)
	}
	// Different query param is distinct.
	if _, found, err := s.FindStationSourceByURL("https://example.org/radio.m3u?cat=2"); err != nil || found {
		t.Fatalf("different query param unexpectedly matched: found=%v err=%v", found, err)
	}
	if got, found, err := s.FindStationSourceByURL("  https://example.org/radio.m3u?cat=1  "); err != nil || !found || got.ID != src.ID {
		t.Fatalf("FindStationSourceByURL trimmed failed: got=%+v found=%v err=%v", got, found, err)
	}

	// Discovery ("all"), random, global facets, custom view, and CatalogSize must exclude subscribed rows.
	allRes, err := s.Search(SearchRequest{Source: "all", Limit: 50})
	if err != nil || allRes.Total != 2 {
		t.Fatalf("all search = (%d, %v), want 2 (directory + custom)", allRes.Total, err)
	}
	randRes, err := s.Search(SearchRequest{Source: "all", Sort: "random", Limit: 50})
	if err != nil || randRes.Total != 2 {
		t.Fatalf("random search = (%d, %v), want 2", randRes.Total, err)
	}
	customRes, err := s.Search(SearchRequest{Source: "custom", Limit: 50})
	if err != nil || customRes.Total != 1 || customRes.Items[0].StationUUID != customSt.StationUUID {
		t.Fatalf("custom search = (%+v, %v)", customRes, err)
	}
	if size, err := s.CatalogSize(); err != nil || size != 1 {
		t.Fatalf("CatalogSize = (%d, %v), want 1", size, err)
	}
	tags, err := s.Tags("", "all", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range tags {
		if f.Value == "national" || f.Value == "music" {
			t.Fatalf("subscribed tag %q leaked into discovery facets", f.Value)
		}
	}
	countries, err := s.Countries("", "all", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range countries {
		if f.Value == "CN" {
			t.Fatalf("subscribed country CN leaked into discovery facets")
		}
	}

	// Subscriptions view preserves original playlist order (Zebra before Alpha).
	subRes, err := s.Search(SearchRequest{Source: "subscriptions", SourceID: src.ID, Limit: 50})
	if err != nil || subRes.Total != 2 {
		t.Fatalf("subscriptions search = (%d, %v), want 2", subRes.Total, err)
	}
	if subRes.Items[0].Name != "Zebra Radio" || subRes.Items[1].Name != "Alpha Radio" {
		t.Fatalf("order not preserved: got %q, %q", subRes.Items[0].Name, subRes.Items[1].Name)
	}

	// Subscribed stations cannot be removed by RemoveCustomStation.
	if err := s.RemoveCustomStation("sub-1"); !errors.Is(err, ErrCustomStationNotFound) {
		t.Fatalf("RemoveCustomStation on subscribed row = %v, want ErrCustomStationNotFound", err)
	}

	// Publishing a new Radio Browser catalog leaves subscribed rows untouched.
	dirSt2 := station("22222222-2222-2222-2222-222222222222", "Directory Rock")
	if err := s.PublishCatalog([]model.Station{dirSt2}); err != nil {
		t.Fatalf("PublishCatalog: %v", err)
	}
	subRes, err = s.Search(SearchRequest{Source: "subscriptions", SourceID: src.ID, Limit: 50})
	if err != nil || subRes.Total != 2 {
		t.Fatalf("subscriptions after catalog sync = (%d, %v), want 2", subRes.Total, err)
	}

	// Favorite and play sub-1, then refresh removing sub-1 and updating sub-2.
	if err := s.AddFavorite("sub-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPlay("sub-1"); err != nil {
		t.Fatal(err)
	}
	updatedSub2 := subStations[1]
	updatedSub2.URL = "https://sub.example/2-new.m3u8"
	updatedSub2.Name = "Alpha Radio HD"
	updatedSrc, err := s.SyncStationSource(context.Background(), src.ID, 1700000000, []model.Station{updatedSub2}, []string{"sub-1"})
	if err != nil {
		t.Fatalf("SyncStationSource: %v", err)
	}
	if updatedSrc.StationCount != 1 {
		t.Fatalf("StationCount = %d, want 1", updatedSrc.StationCount)
	}

	// Invariant V1: zero inactive rows in station_lang / station_tag.
	for _, tbl := range []string{"station_lang", "station_tag"} {
		var leaked int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM " + tbl + " WHERE uuid NOT IN (SELECT uuid FROM stations WHERE active = 1)").Scan(&leaked); err != nil {
			t.Fatal(err)
		}
		if leaked != 0 {
			t.Fatalf("V1 violated: %d inactive rows in %s", leaked, tbl)
		}
	}

	// Archived sub-1 remains searchable in favorites and history via FTS.
	for _, targetSrc := range []string{"favorites", "history"} {
		res, err := s.Search(SearchRequest{Source: targetSrc, Query: "zebra", Limit: 10})
		if err != nil || res.Total != 1 || res.Items[0].StationUUID != "sub-1" || !res.Items[0].Inactive {
			t.Fatalf("archived search in %s = (%+v, %v)", targetSrc, res, err)
		}
	}

	// Favorite sub-2 as well, then unsubscribe.
	if err := s.AddFavorite("sub-2"); err != nil {
		t.Fatal(err)
	}
	if err := s.UnsubscribeStationSource(src.ID); err != nil {
		t.Fatalf("UnsubscribeStationSource: %v", err)
	}

	// Late refresh or error write after unsubscribe must fail with ErrStationSourceNotFound.
	if _, err := s.SyncStationSource(context.Background(), src.ID, 1700000100, []model.Station{updatedSub2}, nil); !errors.Is(err, ErrStationSourceNotFound) {
		t.Fatalf("late SyncStationSource err = %v, want ErrStationSourceNotFound", err)
	}
	if _, err := s.RecordStationSourceError(src.ID, "boom"); !errors.Is(err, ErrStationSourceNotFound) {
		t.Fatalf("late RecordStationSourceError err = %v, want ErrStationSourceNotFound", err)
	}

	// Retained rows keep source_id <> '' so they never convert into directory rows.
	var retainedSourceID string
	if err := s.db.QueryRow("SELECT source_id FROM stations WHERE uuid = 'sub-2'").Scan(&retainedSourceID); err != nil {
		t.Fatal(err)
	}
	if retainedSourceID != src.ID {
		t.Fatalf("retained source_id = %q, want %q", retainedSourceID, src.ID)
	}
	favRes, err := s.Search(SearchRequest{Source: "favorites", Query: "alpha", Limit: 10})
	if err != nil || favRes.Total != 1 || !favRes.Items[0].Inactive {
		t.Fatalf("unsubscribed favorite search = (%+v, %v)", favRes, err)
	}
}
