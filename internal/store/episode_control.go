package store

import (
	"context"
	"database/sql"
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
	var changed bool
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM podcast_episodes WHERE id = ?", episodeID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrPodcastNotFound
			}
			return err
		}
		var res sql.Result
		var err error
		if saved {
			res, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO podcast_saved(episode_id, saved_at) VALUES(?, ?)", episodeID, nowRFC3339())
		} else {
			res, err = tx.ExecContext(ctx, "DELETE FROM podcast_saved WHERE episode_id = ?", episodeID)
		}
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		changed = n > 0
		return nil
	})
	return changed, err
}

// MarkPodcastEpisodesWithReport marks existing local episodes played or
// unplayed in one transaction and reports updated count and any missing IDs.
func (s *Store) MarkPodcastEpisodesWithReport(ctx context.Context, episodeIDs []string, played bool) (EpisodeMarkReport, error) {
	return s.markPodcastEpisodes(ctx, episodeIDs, played, true)
}

func (s *Store) markPodcastEpisodes(ctx context.Context, episodeIDs []string, played, reportMode bool) (EpisodeMarkReport, error) {
	targets := episodeIDs
	if reportMode {
		targets = dedupeEpisodeIDs(episodeIDs)
	}
	report := EpisodeMarkReport{Requested: len(targets)}
	if len(targets) == 0 {
		return report, nil
	}

	err := s.withTx(ctx, func(tx *sql.Tx) error {
		now := nowRFC3339()
		type progressRow struct {
			id        string
			posMs     int64
			obsDurMs  int64
			completed int
		}
		var toWrite []progressRow
		const chunk = 400
		validCol := "1"
		if reportMode {
			validCol = "json_valid(e.json)"
		}
		for start := 0; start < len(targets); start += chunk {
			batch := targets[start:min(start+chunk, len(targets))]
			placeholders, args := inPlaceholders(batch)
			rows, err := tx.QueryContext(ctx, `
				SELECT e.id, e.enclosure_duration_ms, `+validCol+`, p.position_ms, p.duration_ms, p.completed
				FROM podcast_episodes e
				LEFT JOIN podcast_progress p ON p.episode_id = e.id
				WHERE e.id IN (`+placeholders+`)
			`, args...)
			if err != nil {
				return err
			}
			loaded := make(map[string]model.PodcastEpisode, len(batch))
			for rows.Next() {
				var id string
				var encDurMs int64
				var valid int
				var posMs, obsDurMs, comp sql.NullInt64
				if err := rows.Scan(&id, &encDurMs, &valid, &posMs, &obsDurMs, &comp); err != nil {
					rows.Close()
					return err
				}
				if valid == 0 {
					if reportMode {
						rows.Close()
						return errors.New("store: corrupted episode JSON")
					}
					continue
				}
				ep := model.PodcastEpisode{ID: id, DurationMs: encDurMs}
				if posMs.Valid {
					ep.PositionMs = posMs.Int64
					ep.ObservedDurationMs = obsDurMs.Int64
					ep.Completed = comp.Int64 != 0
				}
				loaded[id] = ep
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()

			for _, id := range batch {
				ep, ok := loaded[id]
				if !ok {
					if reportMode {
						report.MissingIDs = append(report.MissingIDs, id)
					}
					continue
				}
				beforePos, beforeComp := ep.PositionMs, ep.Completed
				ep.Mark(played)
				if reportMode && beforePos == ep.PositionMs && beforeComp == ep.Completed {
					continue
				}
				loaded[id] = ep
				toWrite = append(toWrite, progressRow{
					id: id, posMs: ep.PositionMs, obsDurMs: ep.ObservedDurationMs, completed: boolToInt(ep.Completed),
				})
				report.Updated++
				if reportMode {
					report.UpdatedIDs = append(report.UpdatedIDs, id)
				}
			}
		}

		if len(toWrite) > 0 {
			const (
				cols      = 5
				upChunk   = 150 // 750 params < 999
				upPrefix  = `INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at) VALUES `
				upSuffix  = ` ON CONFLICT(episode_id) DO UPDATE SET position_ms = excluded.position_ms, duration_ms = CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE podcast_progress.duration_ms END, completed = excluded.completed, updated_at = excluded.updated_at`
				upRowExpr = "(?,?,?,?,?),"
			)
			for start := 0; start < len(toWrite); start += upChunk {
				sub := toWrite[start:min(start+upChunk, len(toWrite))]
				args := make([]any, len(sub)*cols)
				for i, r := range sub {
					b := i * cols
					args[b], args[b+1], args[b+2], args[b+3], args[b+4] = r.id, r.posMs, r.obsDurMs, r.completed, now
				}
				sqlStr := upPrefix + strings.TrimSuffix(strings.Repeat(upRowExpr, len(sub)), ",") + upSuffix
				if _, err := tx.ExecContext(ctx, sqlStr, args...); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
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

	err := s.withTx(ctx, func(tx *sql.Tx) error {
		const chunk = 400
		for start := 0; start < len(unique); start += chunk {
			batch := unique[start:min(start+chunk, len(unique))]
			placeholders, args := inPlaceholders(batch)
			rows, err := tx.QueryContext(ctx, "SELECT id FROM podcast_episodes WHERE id IN ("+placeholders+")", args...)
			if err != nil {
				return err
			}
			existing := make(map[string]struct{}, len(batch))
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				existing[id] = struct{}{}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()

			found := make([]string, 0, len(existing))
			for _, id := range batch {
				if _, ok := existing[id]; !ok {
					report.MissingIDs = append(report.MissingIDs, id)
				} else {
					found = append(found, id)
				}
			}
			if len(found) > 0 {
				delPH, delArgs := inPlaceholders(found)
				res, err := tx.ExecContext(ctx, "DELETE FROM podcast_inbox WHERE episode_id IN ("+delPH+")", delArgs...)
				if err != nil {
					return err
				}
				n, _ := res.RowsAffected()
				report.Dismissed += int(n)
			}
		}
		return nil
	})
	if err != nil {
		return InboxDismissReport{}, err
	}
	return report, nil
}

// ClearPodcastQueueWithCount empties the podcast queue and returns the number
// of removed items.
func (s *Store) ClearPodcastQueueWithCount(ctx context.Context) (int, error) {
	var count int
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM podcast_queue")
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		count = int(n)
		return nil
	})
	return count, err
}
