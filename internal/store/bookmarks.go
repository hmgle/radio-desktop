package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"

	"radio-desktop/internal/model"
)

var ErrBookmarkPosition = errors.New("invalid bookmark position")

type BookmarkOptions struct{ AllowDuplicate bool }
type BookmarkChange struct {
	Bookmark model.PodcastBookmark
	Changed  bool
}

func bookmarkLookupError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPodcastNotFound
	}
	return err
}
func scanBookmark(sc sqlScanner) (model.PodcastBookmark, bool, error) {
	var b model.PodcastBookmark
	return b, true, sc.Scan(&b.ID, &b.EpisodeID, &b.PositionMs, &b.Note)
}
func (s *Store) BookmarkPage(ctx context.Context, episodeID string, limit, offset int) ([]model.PodcastBookmark, int, error) {
	var total int
	items, err := withTxVal(s, ctx, true, func(tx *sql.Tx) ([]model.PodcastBookmark, error) {
		table := "podcast_episodes"
		if model.IsLocalAudioID(episodeID) {
			table = "local_audio_items"
		}
		if err := tx.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM podcast_bookmarks WHERE episode_id=t.id) FROM "+table+" t WHERE t.id=?", episodeID).Scan(&total); err != nil {
			return nil, bookmarkLookupError(err)
		}
		return queryList(ctx, tx, 0, scanBookmark, "SELECT id,episode_id,position_ms,note FROM podcast_bookmarks WHERE episode_id=? ORDER BY position_ms,id LIMIT ? OFFSET ?", episodeID, limit, offset)
	})
	return items, total, err
}
func (s *Store) CreateBookmark(ctx context.Context, episodeID string, positionMs int64, note string, opts BookmarkOptions) (BookmarkChange, error) {
	return withTxVal(s, ctx, false, func(tx *sql.Tx) (BookmarkChange, error) {
		durMs, err := lookupAudioDurationTx(ctx, tx, episodeID)
		if err != nil {
			return BookmarkChange{}, err
		}
		if positionMs < 0 || durMs > 0 && positionMs > durMs {
			return BookmarkChange{}, ErrBookmarkPosition
		}
		b := model.PodcastBookmark{EpisodeID: episodeID, PositionMs: positionMs, Note: strings.TrimSpace(note)}
		if !opts.AllowDuplicate {
			if err = tx.QueryRowContext(ctx, "SELECT id FROM podcast_bookmarks WHERE episode_id=? AND position_ms=? AND note=? ORDER BY id LIMIT 1", episodeID, positionMs, b.Note).Scan(&b.ID); err == nil {
				return BookmarkChange{Bookmark: b}, nil
			} else if !errors.Is(err, sql.ErrNoRows) {
				return BookmarkChange{}, err
			}
		}
		b.ID = uuid.NewString()
		_, err = tx.ExecContext(ctx, "INSERT INTO podcast_bookmarks(id,episode_id,position_ms,note) VALUES(?,?,?,?)", b.ID, episodeID, positionMs, b.Note)
		return BookmarkChange{Bookmark: b, Changed: true}, err
	})
}
func (s *Store) GetBookmark(ctx context.Context, id string) (model.PodcastBookmark, error) {
	var b model.PodcastBookmark
	return b, bookmarkLookupError(s.db.QueryRowContext(ctx, "SELECT id,episode_id,position_ms,note FROM podcast_bookmarks WHERE id=?", id).Scan(&b.ID, &b.EpisodeID, &b.PositionMs, &b.Note))
}
func (s *Store) EditBookmark(ctx context.Context, id, note string) (BookmarkChange, error) {
	note = strings.TrimSpace(note)
	return s.changeBookmark(ctx, id, &note)
}
func (s *Store) DeleteBookmark(ctx context.Context, id string) (BookmarkChange, error) {
	return s.changeBookmark(ctx, id, nil)
}
func (s *Store) changeBookmark(ctx context.Context, id string, replacement *string) (BookmarkChange, error) {
	return withTxVal(s, ctx, false, func(tx *sql.Tx) (BookmarkChange, error) {
		var b model.PodcastBookmark
		if err := tx.QueryRowContext(ctx, "SELECT id,episode_id,position_ms,note FROM podcast_bookmarks WHERE id=?", id).Scan(&b.ID, &b.EpisodeID, &b.PositionMs, &b.Note); err != nil {
			return BookmarkChange{}, bookmarkLookupError(err)
		}
		var err error
		if replacement == nil {
			_, err = tx.ExecContext(ctx, "DELETE FROM podcast_bookmarks WHERE id=?", id)
			b.Note = ""
		} else if b.Note == *replacement {
			return BookmarkChange{Bookmark: b}, nil
		} else {
			b.Note = *replacement
			_, err = tx.ExecContext(ctx, "UPDATE podcast_bookmarks SET note=? WHERE id=?", b.Note, id)
		}
		return BookmarkChange{Bookmark: b, Changed: true}, err
	})
}
