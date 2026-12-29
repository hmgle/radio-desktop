package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"

	"github.com/google/uuid"

	"radio-desktop/internal/model"
)

const schemaV6 = `
CREATE TABLE IF NOT EXISTS local_audio_items (
	id          TEXT PRIMARY KEY,
	file_path   TEXT NOT NULL UNIQUE,
	file_name   TEXT NOT NULL,
	title       TEXT NOT NULL,
	title_lower TEXT NOT NULL DEFAULT '',
	mime        TEXT NOT NULL DEFAULT '',
	size_bytes  INTEGER NOT NULL DEFAULT 0,
	mtime_ns    INTEGER NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	added_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_local_audio_added ON local_audio_items(added_at DESC, id ASC);
`

// ErrLocalAudioNotFound indicates a requested local audio item does not exist.
var ErrLocalAudioNotFound = errors.New("store: local audio item not found")

func resetLocalAudioProgressTx(tx *sql.Tx, id string, durationMs int64) error {
	_, err := tx.Exec(`
		UPDATE podcast_progress
		SET duration_ms = 0,
		    completed = 0,
		    position_ms = CASE WHEN ? > 0 AND position_ms >= ? THEN 0 ELSE position_ms END
		WHERE episode_id = ?
	`, durationMs, durationMs, id)
	return err
}

func prepareLocalAudioInsert(item *model.LocalAudioItem) string {
	if item.ID == "" || !model.IsLocalAudioID(item.ID) {
		item.ID = model.LocalAudioIDPrefix + uuid.NewString()
	}
	if item.AddedAt == "" {
		item.AddedAt = nowRFC3339()
	}
	return strings.ToLower(strings.TrimSpace(item.Title))
}

// UpsertLocalAudio inserts a new local audio item or returns/refreshes the
// existing record when filePath was already imported. mediaChanged reports
// whether an already-imported path had a different size or mtime on disk.
func (s *Store) UpsertLocalAudio(item model.LocalAudioItem) (model.LocalAudioItem, bool, bool, error) {
	var got model.LocalAudioItem
	var created, mediaChanged bool
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		var existingID string
		var prevSize, prevMtime int64
		err := tx.QueryRow("SELECT id, size_bytes, mtime_ns FROM local_audio_items WHERE file_path = ?", item.FilePath).Scan(&existingID, &prevSize, &prevMtime)
		switch {
		case err == nil:
			mediaChanged = prevSize != item.SizeBytes || prevMtime != item.MtimeNs
			if _, err := tx.Exec(`
				UPDATE local_audio_items
				SET file_name = ?, mime = ?, size_bytes = ?, mtime_ns = ?,
				    duration_ms = CASE WHEN ? THEN ? WHEN ? > 0 THEN ? ELSE duration_ms END
				WHERE id = ?
			`, item.FileName, item.Mime, item.SizeBytes, item.MtimeNs, mediaChanged, item.DurationMs, item.DurationMs, item.DurationMs, existingID); err != nil {
				return err
			}
			if mediaChanged {
				if err := resetLocalAudioProgressTx(tx, existingID, item.DurationMs); err != nil {
					return err
				}
			}
			got, err = getLocalAudio(tx, existingID)
			return err
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}

		titleLower := prepareLocalAudioInsert(&item)
		if _, err := tx.Exec(`
			INSERT INTO local_audio_items(id, file_path, file_name, title, title_lower, mime, size_bytes, mtime_ns, duration_ms, added_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, item.ID, item.FilePath, item.FileName, item.Title, titleLower, item.Mime, item.SizeBytes, item.MtimeNs, item.DurationMs, item.AddedAt); err != nil {
			return err
		}
		created = true
		got, err = getLocalAudio(tx, item.ID)
		return err
	})
	return got, created, mediaChanged, err
}

// InsertOrGetLocalAudio leaves an existing path untouched. The caller must
// coordinate any replacement with playback, transcription and cache cleanup.
func (s *Store) InsertOrGetLocalAudio(item model.LocalAudioItem) (model.LocalAudioItem, bool, error) {
	var got model.LocalAudioItem
	var created bool
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		titleLower := prepareLocalAudioInsert(&item)
		result, err := tx.Exec(`
			INSERT INTO local_audio_items(id, file_path, file_name, title, title_lower, mime, size_bytes, mtime_ns, duration_ms, added_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(file_path) DO NOTHING
		`, item.ID, item.FilePath, item.FileName, item.Title, titleLower, item.Mime, item.SizeBytes, item.MtimeNs, item.DurationMs, item.AddedAt)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		created = n == 1
		got, err = scanLocalAudioRow(tx.QueryRow(localAudioSelectCols+" WHERE l.file_path = ?", item.FilePath).Scan)
		return err
	})
	return got, created, err
}

func scanLocalAudioRow(scan func(dest ...any) error) (model.LocalAudioItem, error) {
	var it model.LocalAudioItem
	var posMs, obsDurMs, completed sql.NullInt64
	var updatedAt sql.NullString
	if err := scan(
		&it.ID, &it.FilePath, &it.FileName, &it.Title, &it.Mime,
		&it.SizeBytes, &it.MtimeNs, &it.DurationMs, &it.AddedAt,
		&posMs, &obsDurMs, &completed, &updatedAt,
	); err != nil {
		return model.LocalAudioItem{}, err
	}
	if posMs.Valid {
		it.PositionMs = posMs.Int64
	}
	if obsDurMs.Valid {
		it.ObservedDurationMs = obsDurMs.Int64
	}
	it.Completed = completed.Valid && completed.Int64 != 0
	if updatedAt.Valid {
		it.UpdatedAt = updatedAt.String
	}
	return it, nil
}

const localAudioSelectCols = `
	SELECT l.id, l.file_path, l.file_name, l.title, l.mime,
	       l.size_bytes, l.mtime_ns, l.duration_ms, l.added_at,
	       p.position_ms, p.duration_ms, p.completed, p.updated_at
	FROM local_audio_items l
	LEFT JOIN podcast_progress p ON p.episode_id = l.id
`

func getLocalAudio(q sqlQuerier, id string) (model.LocalAudioItem, error) {
	it, err := scanLocalAudioRow(q.QueryRow(localAudioSelectCols+" WHERE l.id = ?", id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return model.LocalAudioItem{}, ErrLocalAudioNotFound
	}
	return it, err
}

// GetLocalAudio fetches one local audio item with its persisted progress.
func (s *Store) GetLocalAudio(id string) (model.LocalAudioItem, error) {
	return getLocalAudio(s.db, id)
}

// ListLocalAudio queries local audio items with optional text search, status
// filter ("all"|"unplayed"|"progress"|"played"), and sort ("newest"|"oldest"|"title"|"recent").
func (s *Store) ListLocalAudio(ctx context.Context, query, status, sortBy string) ([]model.LocalAudioItem, error) {
	var clauses []string
	var args []any
	if q := strings.ToLower(strings.TrimSpace(query)); q != "" {
		clauses = append(clauses, "(instr(l.title_lower, ?) > 0 OR instr(lower(l.file_name), ?) > 0)")
		args = append(args, q, q)
	}
	if cond := progressStatusClause(status); cond != "" {
		clauses = append(clauses, cond)
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	orderBy := " ORDER BY l.added_at DESC, l.id ASC"
	switch sortBy {
	case "oldest":
		orderBy = " ORDER BY l.added_at ASC, l.id ASC"
	case "title":
		orderBy = " ORDER BY l.title_lower ASC, l.id ASC"
	case "recent":
		orderBy = " ORDER BY COALESCE(p.updated_at, '') DESC, l.added_at DESC, l.id ASC"
	}
	rows, err := s.db.QueryContext(ctx, localAudioSelectCols+where+orderBy, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]model.LocalAudioItem, 0)
	for rows.Next() {
		it, err := scanLocalAudioRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		if info, serr := os.Stat(it.FilePath); serr != nil || !info.Mode().IsRegular() {
			it.Missing = true
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// UpdateLocalAudioFile updates the file path/metadata after relocation or
// external file modification. When resetDuration is true, observed player
// duration in podcast_progress is cleared so stale duration cannot persist.
func (s *Store) UpdateLocalAudioFile(id, filePath, fileName, mime string, sizeBytes, mtimeNs, durationMs int64, resetDuration bool) (model.LocalAudioItem, error) {
	var got model.LocalAudioItem
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec(`
			UPDATE local_audio_items
			SET file_path = ?, file_name = ?, mime = ?, size_bytes = ?, mtime_ns = ?, duration_ms = ?
			WHERE id = ?
		`, filePath, fileName, mime, sizeBytes, mtimeNs, durationMs, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrLocalAudioNotFound
		}
		if resetDuration {
			if err := resetLocalAudioProgressTx(tx, id, durationMs); err != nil {
				return err
			}
		}
		got, err = getLocalAudio(tx, id)
		return err
	})
	return got, err
}

// MarkLocalAudio marks a local audio item played or unplayed.
func (s *Store) MarkLocalAudio(id string, played bool) (model.LocalAudioItem, error) {
	var got model.LocalAudioItem
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		it, err := getLocalAudio(tx, id)
		if err != nil {
			return err
		}
		posMs := int64(0)
		if played {
			posMs = it.EffectiveDurationMs()
		}
		if _, err := tx.Exec(`
			INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at)
			VALUES(?, ?, ?, ?, ?)
			ON CONFLICT(episode_id) DO UPDATE SET
				position_ms = excluded.position_ms,
				completed = excluded.completed,
				updated_at = excluded.updated_at
		`, id, posMs, it.ObservedDurationMs, boolToInt(played), nowRFC3339()); err != nil {
			return err
		}
		got, err = getLocalAudio(tx, id)
		return err
	})
	return got, err
}

// DeleteLocalAudio atomically removes a local audio item and all associated
// local metadata rows (progress, bookmarks, history, saved, defensive queue
// cleanup) without touching the user's audio file on disk.
func (s *Store) DeleteLocalAudio(id string) (bool, error) {
	var deleted bool
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec("DELETE FROM local_audio_items WHERE id = ?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		for _, table := range []string{"podcast_progress", "podcast_bookmarks", "podcast_history", "podcast_saved", "podcast_queue"} {
			if _, err := tx.Exec("DELETE FROM "+table+" WHERE episode_id = ?", id); err != nil {
				return err
			}
		}
		deleted = true
		return nil
	})
	return deleted, err
}

// lookupAudioMediaTx returns the current media fingerprint for either a podcast
// episode or a local audio item directly from indexed columns without JSON decoding.
func lookupAudioMediaTx(tx *sql.Tx, id string) (model.PodcastEpisodeMedia, bool, error) {
	if model.IsLocalAudioID(id) {
		var it model.LocalAudioItem
		err := tx.QueryRow("SELECT id, size_bytes, mtime_ns, duration_ms FROM local_audio_items WHERE id = ?", id).
			Scan(&it.ID, &it.SizeBytes, &it.MtimeNs, &it.DurationMs)
		if errors.Is(err, sql.ErrNoRows) {
			return model.PodcastEpisodeMedia{}, false, nil
		}
		if err != nil {
			return model.PodcastEpisodeMedia{}, false, err
		}
		return it.Media(), true, nil
	}
	var m model.PodcastEpisodeMedia
	err := tx.QueryRow("SELECT enclosure_url, enclosure_bytes, enclosure_duration_ms FROM podcast_episodes WHERE id = ?", id).
		Scan(&m.URL, &m.Bytes, &m.DurationMs)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastEpisodeMedia{}, false, nil
	}
	if err != nil {
		return model.PodcastEpisodeMedia{}, false, err
	}
	return m, true, nil
}

// lookupAudioDurationTx verifies item existence and returns EffectiveDurationMs
// for bookmark range validation without unmarshaling episode JSON.
func lookupAudioDurationTx(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	var durMs int64
	var obsDurMs sql.NullInt64
	query := "SELECT e.enclosure_duration_ms, p.duration_ms FROM podcast_episodes e LEFT JOIN podcast_progress p ON p.episode_id = e.id WHERE e.id = ?"
	if model.IsLocalAudioID(id) {
		query = "SELECT l.duration_ms, p.duration_ms FROM local_audio_items l LEFT JOIN podcast_progress p ON p.episode_id = l.id WHERE l.id = ?"
	}
	if err := tx.QueryRowContext(ctx, query, id).Scan(&durMs, &obsDurMs); err != nil {
		return 0, bookmarkLookupError(err)
	}
	if obsDurMs.Valid && obsDurMs.Int64 > 0 {
		return obsDurMs.Int64, nil
	}
	return durMs, nil
}
