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

const (
	schemaV6 = `CREATE TABLE IF NOT EXISTS local_audio_items (id TEXT PRIMARY KEY, file_path TEXT NOT NULL UNIQUE, file_name TEXT NOT NULL, title TEXT NOT NULL, title_lower TEXT NOT NULL DEFAULT '', mime TEXT NOT NULL DEFAULT '', size_bytes INTEGER NOT NULL DEFAULT 0, mtime_ns INTEGER NOT NULL DEFAULT 0, duration_ms INTEGER NOT NULL DEFAULT 0, added_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_local_audio_added ON local_audio_items(added_at DESC, id ASC);`
	localAudioSelectCols = `SELECT l.id, l.file_path, l.file_name, l.title, l.origin, l.managed, l.mime, l.size_bytes, l.mtime_ns, l.duration_ms, l.added_at, p.position_ms, p.duration_ms, p.completed, p.updated_at FROM local_audio_items l LEFT JOIN podcast_progress p ON p.episode_id = l.id`
	localAudioInsertSQL  = `INSERT INTO local_audio_items(id, file_path, file_name, title, title_lower, origin, managed, mime, size_bytes, mtime_ns, duration_ms, added_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`
)

var (
	ErrLocalAudioNotFound = errors.New("store: local audio item not found")
	localAudioSortMap     = map[string]string{
		"oldest": " ORDER BY l.added_at ASC, l.id ASC",
		"title":  " ORDER BY l.title_lower ASC, l.id ASC",
		"recent": " ORDER BY COALESCE(p.updated_at, '') DESC, l.added_at DESC, l.id ASC",
	}
)

func resetLocalAudioProgressTx(tx *sql.Tx, id string, durationMs int64) error {
	_, err := tx.Exec("UPDATE podcast_progress SET duration_ms = 0, completed = 0, position_ms = CASE WHEN ? > 0 AND position_ms >= ? THEN 0 ELSE position_ms END WHERE episode_id = ?", durationMs, durationMs, id)
	return err
}
func normalizeLocalAudioOrigin(origin string) string {
	if strings.TrimSpace(origin) == model.LocalAudioOriginRecording {
		return model.LocalAudioOriginRecording
	}
	return model.LocalAudioOriginImported
}
func prepareLocalAudioInsert(item *model.LocalAudioItem) []any {
	if item.ID == "" || !model.IsLocalAudioID(item.ID) {
		item.ID = model.LocalAudioIDPrefix + uuid.NewString()
	}
	if item.AddedAt == "" {
		item.AddedAt = nowRFC3339()
	}
	item.Origin = normalizeLocalAudioOrigin(item.Origin)
	return []any{item.ID, item.FilePath, item.FileName, item.Title, strings.ToLower(strings.TrimSpace(item.Title)), item.Origin, boolToInt(item.Managed), item.Mime, item.SizeBytes, item.MtimeNs, item.DurationMs, item.AddedAt}
}
func scanLocalAudio(sc sqlScanner) (model.LocalAudioItem, error) {
	var it model.LocalAudioItem
	var managed int64
	var posMs, obsDurMs, completed sql.NullInt64
	var updatedAt sql.NullString
	err := sc.Scan(&it.ID, &it.FilePath, &it.FileName, &it.Title, &it.Origin, &managed, &it.Mime, &it.SizeBytes, &it.MtimeNs, &it.DurationMs, &it.AddedAt, &posMs, &obsDurMs, &completed, &updatedAt)
	it.Origin = normalizeLocalAudioOrigin(it.Origin)
	it.Managed = managed != 0
	it.PositionMs, it.ObservedDurationMs, it.Completed, it.UpdatedAt = posMs.Int64, obsDurMs.Int64, completed.Valid && completed.Int64 != 0, updatedAt.String
	return it, err
}
func getLocalAudio(q sqlQuerier, id string) (model.LocalAudioItem, error) {
	it, err := scanLocalAudio(q.QueryRow(localAudioSelectCols+" WHERE l.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return model.LocalAudioItem{}, ErrLocalAudioNotFound
	}
	return it, err
}
func (s *Store) GetLocalAudio(id string) (model.LocalAudioItem, error) {
	return getLocalAudio(s.db, id)
}
func (s *Store) UpsertLocalAudio(item model.LocalAudioItem) (model.LocalAudioItem, bool, bool, error) {
	var got model.LocalAudioItem
	var created, mediaChanged bool
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		var existingID string
		var prevSize, prevMtime int64
		if err := tx.QueryRow("SELECT id, size_bytes, mtime_ns FROM local_audio_items WHERE file_path = ?", item.FilePath).Scan(&existingID, &prevSize, &prevMtime); err == nil {
			mediaChanged = prevSize != item.SizeBytes || prevMtime != item.MtimeNs
			r := sqlRunner{ctx: context.Background(), q: tx}
			r.exec("UPDATE local_audio_items SET file_name = ?, mime = ?, size_bytes = ?, mtime_ns = ?, duration_ms = CASE WHEN ? THEN ? WHEN ? > 0 THEN ? ELSE duration_ms END WHERE id = ?",
				item.FileName, item.Mime, item.SizeBytes, item.MtimeNs, mediaChanged, item.DurationMs, item.DurationMs, item.DurationMs, existingID)
			if mediaChanged {
				r.do(func() error { return resetLocalAudioProgressTx(tx, existingID, item.DurationMs) })
			}
			if r.err != nil {
				return r.err
			}
			got, err = getLocalAudio(tx, existingID)
			return err
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(localAudioInsertSQL, prepareLocalAudioInsert(&item)...); err != nil {
			return err
		}
		created = true
		var err error
		got, err = getLocalAudio(tx, item.ID)
		return err
	})
	return got, created, mediaChanged, err
}
func (s *Store) InsertOrGetLocalAudio(item model.LocalAudioItem) (model.LocalAudioItem, bool, error) {
	var got model.LocalAudioItem
	var created bool
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec(localAudioInsertSQL+" ON CONFLICT(file_path) DO NOTHING", prepareLocalAudioInsert(&item)...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else {
			created = n == 1
		}
		got, err = scanLocalAudio(tx.QueryRow(localAudioSelectCols+" WHERE l.file_path = ?", item.FilePath))
		return err
	})
	return got, created, err
}
func (s *Store) ListLocalAudio(ctx context.Context, query, status, sortBy string) ([]model.LocalAudioItem, error) {
	return s.ListLocalAudioByOrigin(ctx, model.LocalAudioOriginImported, query, status, sortBy)
}
func (s *Store) ListLocalAudioByOrigin(ctx context.Context, origin, query, status, sortBy string) ([]model.LocalAudioItem, error) {
	var clauses []string
	var args []any
	if o := strings.TrimSpace(origin); o != "" {
		clauses, args = append(clauses, "l.origin = ?"), append(args, o)
	}
	if q := strings.ToLower(strings.TrimSpace(query)); q != "" {
		clauses, args = append(clauses, "(instr(l.title_lower, ?) > 0 OR instr(lower(l.file_name), ?) > 0)"), append(args, q, q)
	}
	if cond := progressStatusClause(status); cond != "" {
		clauses = append(clauses, cond)
	}
	where, orderBy := "", localAudioSortMap[sortBy]
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	if orderBy == "" {
		orderBy = " ORDER BY l.added_at DESC, l.id ASC"
	}
	return queryList(ctx, s.db, 0, func(sc sqlScanner) (model.LocalAudioItem, bool, error) {
		it, err := scanLocalAudio(sc)
		if err == nil {
			if info, serr := os.Stat(it.FilePath); serr != nil || !info.Mode().IsRegular() {
				it.Missing = true
			}
		}
		return it, err == nil, err
	}, localAudioSelectCols+where+orderBy, args...)
}
func (s *Store) UpdateLocalAudioFile(id, filePath, fileName, mime string, sizeBytes, mtimeNs, durationMs int64, resetDuration bool) (model.LocalAudioItem, error) {
	return withTxVal(s, context.Background(), false, func(tx *sql.Tx) (model.LocalAudioItem, error) {
		if res, err := tx.Exec("UPDATE local_audio_items SET file_path = ?, file_name = ?, mime = ?, size_bytes = ?, mtime_ns = ?, duration_ms = ?, managed = 0 WHERE id = ?",
			filePath, fileName, mime, sizeBytes, mtimeNs, durationMs, id); err != nil {
			return model.LocalAudioItem{}, err
		} else if n, _ := res.RowsAffected(); n == 0 {
			return model.LocalAudioItem{}, ErrLocalAudioNotFound
		}
		if resetDuration {
			if err := resetLocalAudioProgressTx(tx, id, durationMs); err != nil {
				return model.LocalAudioItem{}, err
			}
		}
		return getLocalAudio(tx, id)
	})
}
func (s *Store) MarkLocalAudio(id string, played bool) (model.LocalAudioItem, error) {
	return withTxVal(s, context.Background(), false, func(tx *sql.Tx) (model.LocalAudioItem, error) {
		it, err := getLocalAudio(tx, id)
		if err != nil {
			return model.LocalAudioItem{}, err
		}
		posMs := int64(0)
		if played {
			posMs = it.EffectiveDurationMs()
		}
		if _, err := tx.Exec("INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at) VALUES(?,?,?,?,?) ON CONFLICT(episode_id) DO UPDATE SET position_ms = excluded.position_ms, completed = excluded.completed, updated_at = excluded.updated_at",
			id, posMs, it.ObservedDurationMs, boolToInt(played), nowRFC3339()); err != nil {
			return model.LocalAudioItem{}, err
		}
		return getLocalAudio(tx, id)
	})
}
func (s *Store) DeleteLocalAudio(id string) (bool, error) {
	return withTxVal(s, context.Background(), false, func(tx *sql.Tx) (bool, error) {
		if res, err := tx.Exec("DELETE FROM local_audio_items WHERE id = ?", id); err != nil {
			return false, err
		} else if n, _ := res.RowsAffected(); n == 0 {
			return false, nil
		}
		r := sqlRunner{ctx: context.Background(), q: tx}
		for _, table := range [5]string{"podcast_progress", "podcast_bookmarks", "podcast_history", "podcast_saved", "podcast_queue"} {
			r.exec("DELETE FROM "+table+" WHERE episode_id = ?", id)
		}
		return true, r.err
	})
}
func lookupAudioMediaTx(tx *sql.Tx, id string) (model.PodcastEpisodeMedia, bool, error) {
	if model.IsLocalAudioID(id) {
		return queryOne(context.Background(), tx, func(sc sqlScanner) (model.PodcastEpisodeMedia, error) {
			var it model.LocalAudioItem
			err := sc.Scan(&it.ID, &it.SizeBytes, &it.MtimeNs, &it.DurationMs)
			return it.Media(), err
		}, "SELECT id, size_bytes, mtime_ns, duration_ms FROM local_audio_items WHERE id = ?", id)
	}
	return queryOne(context.Background(), tx, func(sc sqlScanner) (model.PodcastEpisodeMedia, error) {
		var m model.PodcastEpisodeMedia
		return m, sc.Scan(&m.URL, &m.Bytes, &m.DurationMs)
	}, "SELECT enclosure_url, enclosure_bytes, enclosure_duration_ms FROM podcast_episodes WHERE id = ?", id)
}
func lookupAudioDurationTx(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	var durMs int64
	var obsDurMs sql.NullInt64
	q := "SELECT e.enclosure_duration_ms, p.duration_ms FROM podcast_episodes e LEFT JOIN podcast_progress p ON p.episode_id = e.id WHERE e.id = ?"
	if model.IsLocalAudioID(id) {
		q = "SELECT l.duration_ms, p.duration_ms FROM local_audio_items l LEFT JOIN podcast_progress p ON p.episode_id = l.id WHERE l.id = ?"
	}
	if err := tx.QueryRowContext(ctx, q, id).Scan(&durMs, &obsDurMs); err != nil {
		return 0, bookmarkLookupError(err)
	}
	if obsDurMs.Valid && obsDurMs.Int64 > 0 {
		return obsDurMs.Int64, nil
	}
	return durMs, nil
}
