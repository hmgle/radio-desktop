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
// (a) Redirect collision with another feed's canonical URL OR alias URL returns
//     ErrPodcastURLConflict and leaves the database untouched.
// (b) Re-subscribing with an extra alias owned by another feed is NOT falsely rejected,
//     retains older aliases, and never claims an alias owned by another feed.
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
