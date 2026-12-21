package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"radio-desktop/internal/model"
)

// EpisodeMarkReport summarizes a transactional batch mark operation.
type EpisodeMarkReport struct {
	Requested  int
	Updated    int
	UpdatedIDs []string
	MissingIDs []string
}

// InboxDismissReport summarizes a transactional inbox dismissal.
type InboxDismissReport struct {
	Requested  int
	Dismissed  int
	MissingIDs []string
}

func dedupeEpisodeIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// SetPodcastEpisodeSaved atomically updates Saved / Listen Later membership
// for a local episode and reports whether its membership changed.
func (s *Store) SetPodcastEpisodeSaved(ctx context.Context, episodeID string, saved bool) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM podcast_episodes WHERE id = ?", episodeID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrPodcastNotFound
		}
		return false, err
	}

	var res sql.Result
	if saved {
		res, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO podcast_saved(episode_id, saved_at) VALUES(?, ?)", episodeID, nowRFC3339())
	} else {
		res, err = tx.ExecContext(ctx, "DELETE FROM podcast_saved WHERE episode_id = ?", episodeID)
	}
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// MarkPodcastEpisodesWithReport marks existing local episodes played or
// unplayed in one transaction and reports updated count and any missing IDs.
func (s *Store) MarkPodcastEpisodesWithReport(ctx context.Context, episodeIDs []string, played bool) (EpisodeMarkReport, error) {
	unique := dedupeEpisodeIDs(episodeIDs)
	report := EpisodeMarkReport{Requested: len(unique)}
	if len(unique) == 0 {
		return report, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return EpisodeMarkReport{}, err
	}
	defer tx.Rollback()

	upsert, err := tx.PrepareContext(ctx, `
		INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(episode_id) DO UPDATE SET
			position_ms = excluded.position_ms,
			duration_ms = CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE podcast_progress.duration_ms END,
			completed = excluded.completed,
			updated_at = excluded.updated_at
	`)
	if err != nil {
		return EpisodeMarkReport{}, err
	}
	defer upsert.Close()

	now := nowRFC3339()
	const chunk = 400
	for start := 0; start < len(unique); start += chunk {
		batch := unique[start:min(start+chunk, len(unique))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := tx.QueryContext(ctx, `
			SELECT e.id, e.json, p.position_ms, p.duration_ms, p.completed
			FROM podcast_episodes e
			LEFT JOIN podcast_progress p ON p.episode_id = e.id
			WHERE e.id IN (`+placeholders+`)
		`, args...)
		if err != nil {
			return EpisodeMarkReport{}, err
		}
		loaded := make(map[string]model.PodcastEpisode, len(batch))
		for rows.Next() {
			var id, epRaw string
			var posMs, obsDurMs, comp sql.NullInt64
			if err := rows.Scan(&id, &epRaw, &posMs, &obsDurMs, &comp); err != nil {
				rows.Close()
				return EpisodeMarkReport{}, err
			}
			var ep model.PodcastEpisode
			if err := json.Unmarshal([]byte(epRaw), &ep); err != nil {
				rows.Close()
				return EpisodeMarkReport{}, err
			}
			ep.ID = id
			if posMs.Valid {
				ep.PositionMs = posMs.Int64
				ep.ObservedDurationMs = obsDurMs.Int64
				ep.Completed = comp.Int64 != 0
			}
			loaded[id] = ep
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return EpisodeMarkReport{}, err
		}
		rows.Close()

		for _, id := range batch {
			ep, ok := loaded[id]
			if !ok {
				report.MissingIDs = append(report.MissingIDs, id)
				continue
			}
			beforePos := ep.PositionMs
			beforeComp := ep.Completed
			ep.Mark(played)
			if beforePos == ep.PositionMs && beforeComp == ep.Completed {
				continue
			}
			if _, err := upsert.ExecContext(ctx, id, ep.PositionMs, ep.ObservedDurationMs, boolToInt(ep.Completed), now); err != nil {
				return EpisodeMarkReport{}, err
			}
			report.Updated++
			report.UpdatedIDs = append(report.UpdatedIDs, id)
		}
	}
	if err := tx.Commit(); err != nil {
		return EpisodeMarkReport{}, err
	}
	return report, nil
}

// DismissPodcastInboxBatch removes existing episodes from podcast_inbox in one
// transaction, reporting how many were dismissed and which IDs were not found.
func (s *Store) DismissPodcastInboxBatch(ctx context.Context, episodeIDs []string) (InboxDismissReport, error) {
	unique := dedupeEpisodeIDs(episodeIDs)
	report := InboxDismissReport{Requested: len(unique)}
	if len(unique) == 0 {
		return report, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InboxDismissReport{}, err
	}
	defer tx.Rollback()

	const chunk = 400
	for start := 0; start < len(unique); start += chunk {
		batch := unique[start:min(start+chunk, len(unique))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := tx.QueryContext(ctx, "SELECT id FROM podcast_episodes WHERE id IN ("+placeholders+")", args...)
		if err != nil {
			return InboxDismissReport{}, err
		}
		existing := make(map[string]struct{}, len(batch))
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return InboxDismissReport{}, err
			}
			existing[id] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return InboxDismissReport{}, err
		}
		rows.Close()

		for _, id := range batch {
			if _, ok := existing[id]; !ok {
				report.MissingIDs = append(report.MissingIDs, id)
				continue
			}
			res, err := tx.ExecContext(ctx, "DELETE FROM podcast_inbox WHERE episode_id = ?", id)
			if err != nil {
				return InboxDismissReport{}, err
			}
			n, _ := res.RowsAffected()
			report.Dismissed += int(n)
		}
	}
	if err := tx.Commit(); err != nil {
		return InboxDismissReport{}, err
	}
	return report, nil
}

// ClearPodcastQueueWithCount empties the podcast queue and returns the number
// of removed items.
func (s *Store) ClearPodcastQueueWithCount(ctx context.Context) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "DELETE FROM podcast_queue")
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return int(n), nil
}
