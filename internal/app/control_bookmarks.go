package app

import (
	"context"
	"encoding/json"
	"errors"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func publicBookmark(b model.PodcastBookmark) control.Bookmark {
	redacted := redactText(b.Note)
	note := boundedText(redacted, 1024)
	return control.Bookmark{
		ID: b.ID, EpisodeID: b.EpisodeID, PositionMs: b.PositionMs, Note: note,
		NoteRedacted: redacted != b.Note, NoteTruncated: note != redacted,
	}
}

func bookmarkError(err error) error {
	switch {
	case errors.Is(err, store.ErrPodcastNotFound):
		return control.NewError(control.CodeNotFound, "subscribed episode or bookmark not found")
	case errors.Is(err, store.ErrBookmarkPosition):
		return invalid("positionMs outside episode duration")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return control.NewError(control.CodeTimeout, "bookmark request interrupted")
	default:
		return control.NewError(control.CodeInternalError, "bookmark operation failed")
	}
}

func (s *Service) controlBookmarks(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	req, err := control.DecodeBookmarkRequest(method, raw)
	if err != nil {
		return nil, err
	}
	var change store.BookmarkChange
	var action string
	switch p := req.(type) {
	case *control.BookmarkListParams:
		limit := 25
		if p.Limit != nil {
			limit = *p.Limit
		}
		items, total, err := s.store.SubscribedBookmarks(ctx, p.EpisodeID, limit, p.Offset)
		if err != nil {
			return nil, bookmarkError(err)
		}
		page := control.BookmarkPage{
			PageMeta: control.PageMeta{Limit: limit, Offset: p.Offset, Total: total, HasMore: p.Offset+len(items) < total},
			Items:    make([]control.Bookmark, 0, len(items)),
		}
		for _, item := range items {
			page.Items = append(page.Items, publicBookmark(item))
		}
		return page, nil
	case *control.BookmarkAddParams:
		change, err = s.store.CreateBookmark(ctx, p.EpisodeID, *p.PositionMs, p.Note, store.BookmarkOptions{AllowDuplicate: p.AllowDuplicate})
		action = "added"
		if !change.Changed {
			action = "already_exists"
		}
	case *control.BookmarkEditParams:
		change, err = s.store.EditBookmark(ctx, p.BookmarkID, *p.Note, store.BookmarkOptions{})
		action = "edited"
		if !change.Changed {
			action = "unchanged"
		}
	case *control.BookmarkDeleteParams:
		change, err = s.store.DeleteBookmark(ctx, p.BookmarkID, store.BookmarkOptions{})
		action = "deleted"
	default:
		return nil, control.NewError(control.CodeUnsupported, "unsupported bookmark method")
	}
	if err != nil {
		return nil, bookmarkError(err)
	}
	s.notifyBookmarkChange(change)
	out := control.BookmarkResult{Action: action, Changed: change.Changed}
	if action == "deleted" {
		out.BookmarkID = change.Bookmark.ID
		out.EpisodeID = change.Bookmark.EpisodeID
	} else {
		b := publicBookmark(change.Bookmark)
		out.Bookmark = &b
	}
	return out, nil
}
