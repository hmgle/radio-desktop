package store

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"radio-desktop/internal/model"
)

// TestInvariantC4_SubscribeURLConflictAndAliasConsistency reproduces counterexample C4:
// (a) Redirect collision with another feed's canonical URL returns ErrPodcastURLConflict
//     instead of crashing with raw SQLite UNIQUE constraint error.
// (b) Returned feed.AliasURLs reflects true persisted aliases (retaining older aliases
//     and never claiming an alias owned by another feed).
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

	// (a) Redirect from A's requested URL to B's canonical URL must return ErrPodcastURLConflict.
	_, err = s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: feedB.URL, Title: "Show A Redirected"},
	}, "https://a.example/rss")
	if !errors.Is(err, ErrPodcastURLConflict) {
		t.Fatalf("expected ErrPodcastURLConflict, got %v", err)
	}

	// (b) Re-subscribing A with an alias already owned by B must preserve A's existing
	// aliases and must NOT include B's alias in feedA.AliasURLs.
	resubA, err := s.SubscribePodcastWithAliases(model.PodcastPreview{
		Feed: model.PodcastFeed{URL: feedA.URL, Title: "Show A Updated"},
	}, feedA.URL, "https://b.example/alias", "https://a.example/new-alias")
	if err != nil {
		t.Fatalf("resubscribe A: %v", err)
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
