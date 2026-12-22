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

type BookmarkOptions struct {
	AllowDuplicate bool
}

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

// BookmarkPage reads episode existence, count and a stable page in one snapshot.
func (s *Store) BookmarkPage(ctx context.Context, episodeID string, limit, offset int) ([]model.PodcastBookmark, int, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var total int
	if model.IsLocalAudioID(episodeID) {
		err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM podcast_bookmarks WHERE episode_id=l.id)
			FROM local_audio_items l
			WHERE l.id=?`, episodeID).Scan(&total)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM podcast_bookmarks WHERE episode_id=e.id)
			FROM podcast_episodes e
			WHERE e.id=?`, episodeID).Scan(&total)
	}
	if err != nil {
		return nil, 0, bookmarkLookupError(err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,episode_id,position_ms,note FROM podcast_bookmarks
		WHERE episode_id=? ORDER BY position_ms,id LIMIT ? OFFSET ?`, episodeID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	items, err := scanBookmarks(rows)
	return items, total, err
}

// A write transaction takes the SQLite writer reservation before checking
// duration and duplicates (_txlock=immediate). No uniqueness constraint:
// distinct user actions may deliberately create identical bookmarks.
func (s *Store) CreateBookmark(ctx context.Context, episodeID string, positionMs int64, note string, opts BookmarkOptions) (BookmarkChange, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BookmarkChange{}, err
	}
	defer tx.Rollback()

	durMs, err := lookupAudioDurationTx(ctx, tx, episodeID)
	if err != nil {
		return BookmarkChange{}, err
	}
	if positionMs < 0 || durMs > 0 && positionMs > durMs {
		return BookmarkChange{}, ErrBookmarkPosition
	}

	b := model.PodcastBookmark{EpisodeID: episodeID, PositionMs: positionMs, Note: strings.TrimSpace(note)}
	if !opts.AllowDuplicate {
		err = tx.QueryRowContext(ctx, `SELECT id FROM podcast_bookmarks
			WHERE episode_id=? AND position_ms=? AND note=? ORDER BY id LIMIT 1`, episodeID, positionMs, b.Note).Scan(&b.ID)
		if err == nil {
			return BookmarkChange{Bookmark: b}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return BookmarkChange{}, err
		}
	}
	b.ID = uuid.NewString()
	if _, err = tx.ExecContext(ctx, "INSERT INTO podcast_bookmarks(id,episode_id,position_ms,note) VALUES(?,?,?,?)", b.ID, episodeID, positionMs, b.Note); err != nil {
		return BookmarkChange{}, err
	}
	if err = tx.Commit(); err != nil {
		return BookmarkChange{}, err
	}
	return BookmarkChange{Bookmark: b, Changed: true}, nil
}

func (s *Store) GetBookmark(ctx context.Context, id string) (model.PodcastBookmark, error) {
	var b model.PodcastBookmark
	err := s.db.QueryRowContext(ctx, `SELECT id,episode_id,position_ms,note FROM podcast_bookmarks WHERE id=?`, id).
		Scan(&b.ID, &b.EpisodeID, &b.PositionMs, &b.Note)
	if err != nil {
		return model.PodcastBookmark{}, bookmarkLookupError(err)
	}
	return b, nil
}

func (s *Store) EditBookmark(ctx context.Context, id, note string) (BookmarkChange, error) {
	note = strings.TrimSpace(note)
	return s.changeBookmark(ctx, id, &note)
}

func (s *Store) DeleteBookmark(ctx context.Context, id string) (BookmarkChange, error) {
	return s.changeBookmark(ctx, id, nil)
}

// Resolve the real owner under the same reservation as the edit or delete.
// A nil replacement denotes deletion. An explicit empty note clears the text.
func (s *Store) changeBookmark(ctx context.Context, id string, replacement *string) (BookmarkChange, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BookmarkChange{}, err
	}
	defer tx.Rollback()
	var b model.PodcastBookmark
	err = tx.QueryRowContext(ctx, `SELECT id,episode_id,position_ms,note FROM podcast_bookmarks WHERE id=?`, id).Scan(&b.ID, &b.EpisodeID, &b.PositionMs, &b.Note)
	if err != nil {
		return BookmarkChange{}, bookmarkLookupError(err)
	}
	if replacement == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM podcast_bookmarks WHERE id=?", id)
		b.Note = ""
	} else {
		if b.Note == *replacement {
			return BookmarkChange{Bookmark: b}, nil
		}
		b.Note = *replacement
		_, err = tx.ExecContext(ctx, "UPDATE podcast_bookmarks SET note=? WHERE id=?", b.Note, id)
	}
	if err != nil {
		return BookmarkChange{}, err
	}
	if err = tx.Commit(); err != nil {
		return BookmarkChange{}, err
	}
	return BookmarkChange{Bookmark: b, Changed: true}, nil
}
