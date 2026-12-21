package app

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
)

func bookmarkCall(t *testing.T, s *Service, verb string, params map[string]any, code string) any {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	got, handled, err := ControlExtendedHandler(s)(t.Context(), "bookmarks."+verb, raw)
	if !handled || code == "" && err != nil || code != "" && (err == nil || control.ErrorCode(err) != code) {
		t.Fatalf("%s: %v %v", verb, got, err)
	}
	if err != nil {
		checkPublicResult(t, err.Error())
		if got != nil {
			t.Fatalf("data on error: %v", got)
		}
	}
	return got
}

func TestControlBookmarks(t *testing.T) {
	s, dir, episodes := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "One", URL: "https://example.com/secret", DurationMs: 10000}})
	ep := episodes[0]
	events := 0
	s.bookmarkChangeHook = func(e PodcastBookmarksChanged) {
		if e.EpisodeID != ep.ID {
			t.Error(e)
		}
		events++
	}
	type args = map[string]any
	list := args{"episodeId": ep.ID}
	page := bookmarkCall(t, s, "list", list, "").(control.BookmarkPage)
	if page.Items == nil || page.Total != 0 || page.Limit != control.MaxBookmarkPage {
		t.Fatal(page)
	}
	for _, p := range []args{
		list, {"episodeId": ep.ID, "positionMs": nil}, {"episodeId": ep.ID, "positionMs": 10001}, {"episodeId": ep.ID, "positionMs": 0, "unknown": true}, {"episodeId": ep.ID, "positionMs": 0, "note": strings.Repeat("书", 2049)},
	} {
		bookmarkCall(t, s, "add", p, control.CodeInvalidArgument)
	}
	note := "开头 /Users/secret https://test.com/secret token=secret " + strings.Repeat("书", 500)
	add := args{"episodeId": ep.ID, "positionMs": 0, "note": "  " + note + "\n"}
	result := bookmarkCall(t, s, "add", add, "").(control.BookmarkResult)
	b := result.Bookmark
	if !result.Changed || result.Action != "added" || events != 1 || b == nil || b.ID == "" || b.EpisodeID != ep.ID || b.Note != note {
		t.Fatal(result, events)
	}
	dbRows, err := s.PodcastListBookmarks(ep.ID)
	if err != nil || len(dbRows) != 1 || dbRows[0].Note != note {
		t.Fatal(dbRows, err)
	}
	add["note"] = note
	again := bookmarkCall(t, s, "add", add, "").(control.BookmarkResult)
	if again.Action != "already_exists" || again.Changed || *again.Bookmark != *b {
		t.Fatal(again)
	}
	edit := args{"bookmarkId": b.ID, "note": note}
	same := bookmarkCall(t, s, "edit", edit, "").(control.BookmarkResult)
	if same.Action != "unchanged" || same.Changed || events != 1 {
		t.Fatal(same, events)
	}
	bookmarkCall(t, s, "edit", args{"bookmarkId": b.ID}, control.CodeInvalidArgument)
	bookmarkCall(t, s, "edit", args{"bookmarkId": b.ID, "note": nil}, control.CodeInvalidArgument)
	bookmarkCall(t, s, "edit", args{"bookmarkId": b.ID, "note": strings.Repeat("书", 2049)}, control.CodeInvalidArgument)
	edit["note"] = ""
	clear := bookmarkCall(t, s, "edit", edit, "").(control.BookmarkResult)
	if !clear.Changed || clear.Action != "edited" || clear.Bookmark.Note != "" || events != 2 {
		t.Fatal(clear, events)
	}
	add["positionMs"] = 10000
	second := bookmarkCall(t, s, "add", add, "").(control.BookmarkResult)
	add["allowDuplicate"] = true
	extra := bookmarkCall(t, s, "add", add, "").(control.BookmarkResult)
	if !extra.Changed || second.Bookmark.ID == extra.Bookmark.ID || events != 4 {
		t.Fatal(extra, events)
	}
	page = bookmarkCall(t, s, "list", args{"episodeId": ep.ID, "limit": 1, "offset": 1}, "").(control.BookmarkPage)
	if page.Total != 3 || !page.HasMore || page.Offset != 1 || len(page.Items) != 1 || page.Items[0].Note != note {
		t.Fatal(page)
	}
	remove := args{"bookmarkId": extra.Bookmark.ID}
	deleted := bookmarkCall(t, s, "delete", remove, "").(control.BookmarkResult)
	if !deleted.Changed || deleted.Action != "deleted" || deleted.Bookmark != nil || deleted.BookmarkID != extra.Bookmark.ID || deleted.EpisodeID != ep.ID || events != 5 {
		t.Fatal(deleted, events)
	}
	bookmarkCall(t, s, "delete", remove, control.CodeNotFound)
	bookmarkCall(t, s, "edit", args{"bookmarkId": extra.Bookmark.ID, "note": "x"}, control.CodeNotFound)

	db, err := sql.Open("sqlite", filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER fail_edit AFTER UPDATE ON podcast_bookmarks BEGIN SELECT RAISE(ABORT,'permission denied /Users/secret'); END`); err != nil {
		t.Fatal(err)
	}
	edit["note"] = "replacement"
	bookmarkCall(t, s, "edit", edit, control.CodeInternalError)
	bookmarkCall(t, s, "list", args{"episodeId": "missing"}, control.CodeNotFound)
	bookmarkCall(t, s, "add", args{"episodeId": "missing", "positionMs": 0}, control.CodeNotFound)
	dbRows, err = s.PodcastListBookmarks(ep.ID)
	if err != nil || len(dbRows) != 2 || dbRows[0].Note != "" || events != 5 {
		t.Fatal(err, events, dbRows)
	}
}

func TestBookmarkPageEncodingBudget(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "One", URL: "https://example.com/one"}})
	for i := range control.MaxBookmarkPage {
		if _, err := s.PodcastAddBookmark(eps[0].ID, int64(i), strings.Repeat("<", 2048)); err != nil {
			t.Fatal(err)
		}
	}
	page := bookmarkCall(t, s, "list", map[string]any{"episodeId": eps[0].ID, "limit": control.MaxBookmarkPage}, "").(control.BookmarkPage)
	raw, err := json.Marshal(page)
	if err != nil || len(page.Items) != control.MaxBookmarkPage || len(raw) > control.MaxResponseDataBytes {
		t.Fatal(len(raw), err)
	}
}

func TestLargeDesktopBookmarksPageBetweenNotes(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "One", URL: "https://example.com/one"}})
	note := strings.Repeat("x", control.MaxResponseDataBytes/2)
	for i := range 2 {
		if _, err := s.PodcastAddBookmark(eps[0].ID, int64(i), note); err != nil {
			t.Fatal(err)
		}
	}
	for offset := range 2 {
		page := bookmarkCall(t, s, "list", map[string]any{"episodeId": eps[0].ID, "offset": offset}, "").(control.BookmarkPage)
		if page.Total != 2 || offset == 0 && page.Limit != 1 || page.HasMore != (offset == 0) || len(page.Items) != 1 || page.Items[0].Note != note || page.Items[0].PositionMs != int64(offset) {
			t.Fatal(page.PageMeta)
		}
	}
	if _, err := s.PodcastAddBookmark(eps[0].ID, 2, strings.Repeat("x", control.MaxResponseDataBytes)); err != nil {
		t.Fatal(err)
	}
	bookmarkCall(t, s, "list", map[string]any{"episodeId": eps[0].ID, "offset": 2}, control.CodeResponseTooLarge)
}
