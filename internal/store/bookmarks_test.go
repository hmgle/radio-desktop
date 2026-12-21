package store

import (
	"errors"
	"sync"
	"testing"

	"radio-desktop/internal/model"
)

func bookmarkFixture(t *testing.T) (*Store, model.PodcastEpisode) {
	t.Helper()
	s := testStore(t)
	_, err := s.SubscribePodcast(model.PodcastPreview{
		Feed:     model.PodcastFeed{URL: "https://example.org/show", Title: "Show"},
		Episodes: []model.PodcastEpisode{{URL: "https://example.org/episode", Title: "One", DurationMs: 1000}},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.QuerySubscribedEpisodes(t.Context(), model.PodcastLibraryQuery{}, nil)
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	return s, page.Items[0].PodcastEpisode
}

func TestBookmarkConcurrentCreationAndPaging(t *testing.T) {
	s, ep := bookmarkFixture(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	const n = 24
	results := make(chan BookmarkChange, n)
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			note := "笔记"
			if i%2 == 0 {
				note = "  笔记\n"
			}
			got, err := s.CreateBookmark(ctx, ep.ID, 500, note, BookmarkOptions{})
			if err != nil {
				t.Error(err)
				return
			}
			results <- got
		})
	}
	close(start)
	wg.Wait()
	close(results)
	var id string
	created := 0
	for got := range results {
		if id == "" {
			id = got.Bookmark.ID
		}
		if id != got.Bookmark.ID || got.Bookmark.Note != "笔记" {
			t.Fatal(got)
		}
		if got.Changed {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created %d", created)
	}
	for _, tc := range []struct {
		at        int64
		note      string
		duplicate bool
	}{
		{500, "笔记", true}, {500, "different", false}, {0, "笔记", false}, {1000, "", false},
	} {
		got, err := s.CreateBookmark(ctx, ep.ID, tc.at, tc.note, BookmarkOptions{AllowDuplicate: tc.duplicate})
		if err != nil || !got.Changed || got.Bookmark.ID == id {
			t.Fatal(got, err)
		}
	}
	all, err := s.ListPodcastBookmarks(ep.ID)
	if err != nil || len(all) != 5 {
		t.Fatal(all, err)
	}
	for i, want := range all {
		rows, total, err := s.SubscribedBookmarks(ctx, ep.ID, 1, i)
		if err != nil || len(rows) != 1 || total != 5 || rows[0] != want {
			t.Fatal(rows, total, err)
		}
	}
	if got, err := s.EditBookmark(ctx, id, " 笔记 ", BookmarkOptions{}); err != nil || got.Changed {
		t.Fatal(got, err)
	}
	if got, err := s.EditBookmark(ctx, id, "", BookmarkOptions{}); err != nil || !got.Changed || got.Bookmark.Note != "" {
		t.Fatal(got, err)
	}
	if got, err := s.DeleteBookmark(ctx, id, BookmarkOptions{}); err != nil || !got.Changed || got.Bookmark.EpisodeID != ep.ID {
		t.Fatal(got, err)
	}
	if _, err := s.DeleteBookmark(ctx, id, BookmarkOptions{}); !errors.Is(err, ErrPodcastNotFound) {
		t.Fatal(err)
	}
}

func TestBookmarkDurationAndRollback(t *testing.T) {
	s, ep := bookmarkFixture(t)
	ctx := t.Context()
	for _, pos := range []int64{-1, 1001} {
		if _, err := s.CreateBookmark(ctx, ep.ID, pos, "", BookmarkOptions{}); !errors.Is(err, ErrBookmarkPosition) {
			t.Fatal(pos, err)
		}
	}
	if err := s.SavePodcastProgress(ep.ID, ep.Media(), 0, 1500, false); err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateBookmark(ctx, ep.ID, 1500, "original", BookmarkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateBookmark(ctx, ep.ID, 1501, "", BookmarkOptions{}); !errors.Is(err, ErrBookmarkPosition) {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER edit_failure AFTER UPDATE ON podcast_bookmarks
		BEGIN SELECT RAISE(ABORT, 'failed edit'); END`); err != nil {
		t.Fatal(err)
	}
	got, err := s.EditBookmark(ctx, b.Bookmark.ID, "replacement", BookmarkOptions{})
	if err == nil || got.Changed {
		t.Fatal(got, err)
	}
	if rows, err := s.ListPodcastBookmarks(ep.ID); err != nil || len(rows) != 1 || rows[0] != b.Bookmark {
		t.Fatal(rows, err)
	}
}

func TestBookmarkWritersRecheckSubscription(t *testing.T) {
	s, ep := bookmarkFixture(t)
	ctx := t.Context()
	opts := BookmarkOptions{}
	b, err := s.CreateBookmark(ctx, ep.ID, 1, "retained", opts)
	if err != nil {
		t.Fatal(err)
	}
	// Hold the writer reservation while the other requests arrive. They
	// must check membership after this transaction releases the lock.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	f, err := getPodcastFeedTx(tx, ep.FeedID)
	if err != nil {
		t.Fatal(err)
	}
	f.Subscribed = false
	if err := writePodcastFeedTx(tx, f); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 3)
	done := make(chan error, 3)
	for _, op := range []func() (BookmarkChange, error){
		func() (BookmarkChange, error) { return s.CreateBookmark(ctx, ep.ID, 1, "retained", opts) },
		func() (BookmarkChange, error) { return s.EditBookmark(ctx, b.Bookmark.ID, "changed", opts) },
		func() (BookmarkChange, error) { return s.DeleteBookmark(ctx, b.Bookmark.ID, opts) },
	} {
		go func() { ready <- struct{}{}; _, err := op(); done <- err }()
	}
	for range 3 {
		<-ready
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := <-done; !errors.Is(err, ErrPodcastNotFound) {
			t.Fatal(err)
		}
	}
	if _, _, err := s.SubscribedBookmarks(ctx, ep.ID, 10, 0); !errors.Is(err, ErrPodcastNotFound) {
		t.Fatal(err)
	}
	if rows, err := s.ListPodcastBookmarks(ep.ID); err != nil || len(rows) != 1 || rows[0] != b.Bookmark {
		t.Fatal(rows, err)
	}
}
