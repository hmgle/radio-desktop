package app

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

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
	checkPublicResult(t, got)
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
	if page.Items == nil || page.Total != 0 || page.Limit != 25 {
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
	if !result.Changed || result.Action != "added" || events != 1 || b == nil || b.ID == "" || b.EpisodeID != ep.ID || !b.NoteRedacted || !b.NoteTruncated || !utf8.ValidString(b.Note) || len(b.Note) > 1024 {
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
	if !clear.Changed || clear.Action != "edited" || clear.Bookmark.Note != "" || clear.Bookmark.NoteRedacted || clear.Bookmark.NoteTruncated || events != 2 {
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
	if page.Total != 3 || !page.HasMore || page.Offset != 1 || len(page.Items) != 1 || !page.Items[0].NoteRedacted || !page.Items[0].NoteTruncated {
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
	if err = s.store.UnsubscribePodcast(ep.FeedID); err != nil {
		t.Fatal(err)
	}
	for verb, p := range map[string]args{"list": list, "add": add, "edit": edit, "delete": {"bookmarkId": b.ID}} {
		bookmarkCall(t, s, verb, p, control.CodeNotFound)
	}
	dbRows, err = s.PodcastListBookmarks(ep.ID)
	if err != nil || len(dbRows) != 2 || dbRows[0].Note != "" || events != 5 {
		t.Fatal(err, events, dbRows)
	}
}

func TestBookmarkPageEncodingBudget(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "One", URL: "https://example.com/one"}})
	for i := range 40 {
		if _, err := s.PodcastAddBookmark(eps[0].ID, int64(i), strings.Repeat("<", 1024)); err != nil {
			t.Fatal(err)
		}
	}
	page := bookmarkCall(t, s, "list", map[string]any{"episodeId": eps[0].ID, "limit": 40}, "").(control.BookmarkPage)
	raw, err := json.Marshal(page)
	if err != nil || len(page.Items) != 40 || len(raw) > control.MaxMessageBytes*3/10 {
		t.Fatal(len(raw), err)
	}
}
