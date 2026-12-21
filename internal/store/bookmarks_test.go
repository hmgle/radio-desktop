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
		rows, total, err := s.BookmarkPage(ctx, ep.ID, 1, i)
		if err != nil || len(rows) != 1 || total != 5 || rows[0] != want {
			t.Fatal(rows, total, err)
		}
	}
	if got, err := s.EditBookmark(ctx, id, " 笔记 "); err != nil || got.Changed {
		t.Fatal(got, err)
	}
	if got, err := s.EditBookmark(ctx, id, ""); err != nil || !got.Changed || got.Bookmark.Note != "" {
		t.Fatal(got, err)
	}
	if got, err := s.DeleteBookmark(ctx, id); err != nil || !got.Changed || got.Bookmark.EpisodeID != ep.ID {
		t.Fatal(got, err)
	}
	if _, err := s.DeleteBookmark(ctx, id); !errors.Is(err, ErrPodcastNotFound) {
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
	got, err := s.EditBookmark(ctx, b.Bookmark.ID, "replacement")
	if err == nil || got.Changed {
		t.Fatal(got, err)
	}
	if rows, err := s.ListPodcastBookmarks(ep.ID); err != nil || len(rows) != 1 || rows[0] != b.Bookmark {
		t.Fatal(rows, err)
	}
}

func TestLocalBookmarksAfterUnsubscribe(t *testing.T) {
	s, ep := bookmarkFixture(t)
	ctx := t.Context()
	b, err := s.CreateBookmark(ctx, ep.ID, 1, "retained", BookmarkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.UnsubscribePodcast(ep.FeedID); err != nil {
		t.Fatal(err)
	}
	again, err := s.CreateBookmark(ctx, ep.ID, 1, "retained", BookmarkOptions{})
	if err != nil || again.Changed || again.Bookmark != b.Bookmark {
		t.Fatal(again, err)
	}
	if edited, err := s.EditBookmark(ctx, b.Bookmark.ID, "new"); err != nil || !edited.Changed {
		t.Fatal(edited, err)
	}
	other, err := s.CreateBookmark(ctx, ep.ID, 2, "another", BookmarkOptions{})
	if err != nil || !other.Changed {
		t.Fatal(other, err)
	}
	if _, err := s.DeleteBookmark(ctx, b.Bookmark.ID); err != nil {
		t.Fatal(err)
	}
	rows, total, err := s.BookmarkPage(ctx, ep.ID, 10, 0)
	if err != nil || total != 1 || len(rows) != 1 || rows[0] != other.Bookmark {
		t.Fatal(rows, total, err)
	}
	if _, _, err = s.BookmarkPage(ctx, "missing", 10, 0); !errors.Is(err, ErrPodcastNotFound) {
		t.Fatal(err)
	}
	if _, err = s.CreateBookmark(ctx, "missing", 0, "", BookmarkOptions{}); !errors.Is(err, ErrPodcastNotFound) {
		t.Fatal(err)
	}
}
