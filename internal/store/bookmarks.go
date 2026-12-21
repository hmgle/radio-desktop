package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"

	"radio-desktop/internal/model"
)

var ErrBookmarkPosition = errors.New("invalid bookmark position")

// BookmarkOptions defaults to the subscribed library. The desktop also
// retains access to notes on local episodes after unsubscribing.
type BookmarkOptions struct {
	IncludeUnsubscribed bool
	AllowDuplicate      bool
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

// SubscribedBookmarks reads membership, count and a stable page in one snapshot.
func (s *Store) SubscribedBookmarks(ctx context.Context, episodeID string, limit, offset int) ([]model.PodcastBookmark, int, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var total int
	err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM podcast_bookmarks WHERE episode_id=e.id)
		FROM podcast_episodes e JOIN podcast_feeds f ON f.id=e.feed_id
		WHERE e.id=? AND f.subscribed=1`, episodeID).Scan(&total)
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
// membership and duplicates (_txlock=immediate). No uniqueness constraint:
// distinct user actions may deliberately create identical bookmarks.
func (s *Store) CreateBookmark(ctx context.Context, episodeID string, positionMs int64, note string, opts BookmarkOptions) (BookmarkChange, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BookmarkChange{}, err
	}
	defer tx.Rollback()

	var raw string
	var observed int64
	err = tx.QueryRowContext(ctx, `SELECT e.json,COALESCE(p.duration_ms,0)
		FROM podcast_episodes e JOIN podcast_feeds f ON f.id=e.feed_id
		LEFT JOIN podcast_progress p ON p.episode_id=e.id
		WHERE e.id=? AND (f.subscribed=1 OR ?)`, episodeID, opts.IncludeUnsubscribed).Scan(&raw, &observed)
	if err != nil {
		return BookmarkChange{}, bookmarkLookupError(err)
	}
	var ep model.PodcastEpisode
	if err := json.Unmarshal([]byte(raw), &ep); err != nil {
		return BookmarkChange{}, err
	}
	ep.ObservedDurationMs = observed
	if d := ep.EffectiveDurationMs(); positionMs < 0 || d > 0 && positionMs > d {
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

func (s *Store) EditBookmark(ctx context.Context, id, note string, opts BookmarkOptions) (BookmarkChange, error) {
	note = strings.TrimSpace(note)
	return s.changeBookmark(ctx, id, &note, opts)
}

func (s *Store) DeleteBookmark(ctx context.Context, id string, opts BookmarkOptions) (BookmarkChange, error) {
	return s.changeBookmark(ctx, id, nil, opts)
}

// Resolve the real owner under the same reservation as the edit or delete.
// A nil replacement denotes deletion. An explicit empty note clears the text.
func (s *Store) changeBookmark(ctx context.Context, id string, replacement *string, opts BookmarkOptions) (BookmarkChange, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BookmarkChange{}, err
	}
	defer tx.Rollback()
	var b model.PodcastBookmark
	err = tx.QueryRowContext(ctx, `SELECT b.id,b.episode_id,b.position_ms,b.note FROM podcast_bookmarks b
		JOIN podcast_episodes e ON e.id=b.episode_id JOIN podcast_feeds f ON f.id=e.feed_id
		WHERE b.id=? AND (f.subscribed=1 OR ?)`, id, opts.IncludeUnsubscribed).Scan(&b.ID, &b.EpisodeID, &b.PositionMs, &b.Note)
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
