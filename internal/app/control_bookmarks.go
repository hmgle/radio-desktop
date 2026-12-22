package app

import (
	"context"
	"encoding/json"
	"errors"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func controlBookmark(b model.PodcastBookmark) control.Bookmark {
	return control.Bookmark{ID: b.ID, EpisodeID: b.EpisodeID, PositionMs: b.PositionMs, Note: b.Note}
}

func bookmarkError(err error) error {
	switch {
	case errors.Is(err, store.ErrPodcastNotFound):
		return control.NewError(control.CodeNotFound, "local episode or bookmark not found")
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
		if model.IsLocalAudioID(p.EpisodeID) {
			return nil, bookmarkError(store.ErrPodcastNotFound)
		}
		limit := control.MaxBookmarkPage
		if p.Limit != nil {
			limit = *p.Limit
		}
		items, total, err := s.store.BookmarkPage(ctx, p.EpisodeID, limit, p.Offset)
		if err != nil {
			return nil, bookmarkError(err)
		}
		page := control.BookmarkPage{
			PageMeta: control.PageMeta{Limit: limit, Offset: p.Offset, Total: total, HasMore: p.Offset+len(items) < total},
			Items:    make([]control.Bookmark, 0, len(items)),
		}
		// Desktop notes can exceed the control input limit. Page between
		// complete notes, even when JSON escaping expands their size.
		header, _ := json.Marshal(page)
		remaining := control.MaxResponseDataBytes - len(header)
		for _, item := range items {
			b := controlBookmark(item)
			raw, _ := json.Marshal(b)
			if len(page.Items) > 0 {
				remaining-- // comma between items
			}
			if len(raw) > remaining {
				if len(page.Items) == 0 {
					return nil, control.NewError(control.CodeResponseTooLarge, "bookmark exceeds response budget")
				}
				page.Limit = len(page.Items)
				page.HasMore = true
				break
			}
			remaining -= len(raw)
			page.Items = append(page.Items, b)
		}
		return page, nil
	case *control.BookmarkAddParams:
		if model.IsLocalAudioID(p.EpisodeID) {
			return nil, bookmarkError(store.ErrPodcastNotFound)
		}
		change, err = s.store.CreateBookmark(ctx, p.EpisodeID, *p.PositionMs, p.Note, store.BookmarkOptions{AllowDuplicate: p.AllowDuplicate})
		action = "added"
		if !change.Changed {
			action = "already_exists"
		}
	case *control.BookmarkEditParams:
		existing, lookupErr := s.store.GetBookmark(ctx, p.BookmarkID)
		if lookupErr != nil {
			return nil, bookmarkError(lookupErr)
		}
		if model.IsLocalAudioID(existing.EpisodeID) {
			return nil, bookmarkError(store.ErrPodcastNotFound)
		}
		change, err = s.store.EditBookmark(ctx, p.BookmarkID, *p.Note)
		action = "edited"
		if !change.Changed {
			action = "unchanged"
		}
	case *control.BookmarkDeleteParams:
		existing, lookupErr := s.store.GetBookmark(ctx, p.BookmarkID)
		if lookupErr != nil {
			return nil, bookmarkError(lookupErr)
		}
		if model.IsLocalAudioID(existing.EpisodeID) {
			return nil, bookmarkError(store.ErrPodcastNotFound)
		}
		change, err = s.store.DeleteBookmark(ctx, p.BookmarkID)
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
		b := controlBookmark(change.Bookmark)
		out.Bookmark = &b
	}
	return out, nil
}
