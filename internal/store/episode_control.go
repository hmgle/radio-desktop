package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"radio-desktop/internal/model"
)

type EpisodeMarkReport struct {
	Requested, Updated     int
	UpdatedIDs, MissingIDs []string
}
type InboxDismissReport struct {
	Requested, Dismissed int
	MissingIDs           []string
}

func dedupeEpisodeIDs(ids []string) []string {
	seen, out := make(map[string]struct{}, len(ids)), make([]string, 0, len(ids))
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				out = append(out, id)
			}
		}
	}
	return out
}
func requirePodcastEpisodeTx(ctx context.Context, tx *sql.Tx, episodeID string) error {
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM podcast_episodes WHERE id = ?", episodeID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ErrPodcastNotFound
	} else {
		return err
	}
}
func (s *Store) SetPodcastEpisodeSaved(ctx context.Context, episodeID string, saved bool) (bool, error) {
	return withTxVal(s, ctx, false, func(tx *sql.Tx) (bool, error) {
		if err := requirePodcastEpisodeTx(ctx, tx, episodeID); err != nil {
			return false, err
		}
		q, args := "DELETE FROM podcast_saved WHERE episode_id = ?", []any{episodeID}
		if saved {
			q, args = "INSERT OR IGNORE INTO podcast_saved(episode_id, saved_at) VALUES(?, ?)", []any{episodeID, nowRFC3339()}
		}
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return false, err
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	})
}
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
			id              string
			posMs, obsDurMs int64
			completed       int
		}
		var toWrite []progressRow
		validCol := "1"
		if reportMode {
			validCol = "json_valid(e.json)"
		}
		if err := forChunks(targets, 400, func(batch []string) error {
			ph, args := inPlaceholders(batch)
			loaded := make(map[string]model.PodcastEpisode, len(batch))
			if err := eachRow(ctx, tx, "SELECT e.id, e.enclosure_duration_ms, "+validCol+", p.position_ms, p.duration_ms, p.completed FROM podcast_episodes e LEFT JOIN podcast_progress p ON p.episode_id = e.id WHERE e.id IN ("+ph+")", args, func(sc sqlScanner) error {
				var id string
				var encDurMs int64
				var valid int
				var posMs, obsDurMs, comp sql.NullInt64
				if err := sc.Scan(&id, &encDurMs, &valid, &posMs, &obsDurMs, &comp); err != nil {
					return err
				}
				if valid == 0 {
					if reportMode {
						return errors.New("store: corrupted episode JSON")
					}
					return nil
				}
				ep := model.PodcastEpisode{ID: id, DurationMs: encDurMs}
				if posMs.Valid {
					ep.PositionMs, ep.ObservedDurationMs, ep.Completed = posMs.Int64, obsDurMs.Int64, comp.Int64 != 0
				}
				loaded[id] = ep
				return nil
			}); err != nil {
				return err
			}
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
				toWrite = append(toWrite, progressRow{id, ep.PositionMs, ep.ObservedDurationMs, boolToInt(ep.Completed)})
				report.Updated++
				if reportMode {
					report.UpdatedIDs = append(report.UpdatedIDs, id)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		return execBatchUpsert(ctx, tx, toWrite, 150, 5,
			"INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at) VALUES ", "(?,?,?,?,?),",
			" ON CONFLICT(episode_id) DO UPDATE SET position_ms = excluded.position_ms, duration_ms = CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE podcast_progress.duration_ms END, completed = excluded.completed, updated_at = excluded.updated_at",
			func(dst []any, r progressRow) {
				dst[0], dst[1], dst[2], dst[3], dst[4] = r.id, r.posMs, r.obsDurMs, r.completed, now
			})
	})
	if err != nil {
		return EpisodeMarkReport{}, err
	}
	return report, nil
}
func (s *Store) DismissPodcastInboxBatch(ctx context.Context, episodeIDs []string) (InboxDismissReport, error) {
	unique := dedupeEpisodeIDs(episodeIDs)
	report := InboxDismissReport{Requested: len(unique)}
	if len(unique) == 0 {
		return report, nil
	}
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		return forChunks(unique, 400, func(batch []string) error {
			ph, args := inPlaceholders(batch)
			existing := make(map[string]struct{}, len(batch))
			if err := eachRow(ctx, tx, "SELECT id FROM podcast_episodes WHERE id IN ("+ph+")", args, func(sc sqlScanner) error {
				var id string
				err := sc.Scan(&id)
				existing[id] = struct{}{}
				return err
			}); err != nil {
				return err
			}
			found := make([]string, 0, len(existing))
			for _, id := range batch {
				if _, ok := existing[id]; ok {
					found = append(found, id)
				} else {
					report.MissingIDs = append(report.MissingIDs, id)
				}
			}
			if len(found) == 0 {
				return nil
			}
			delPH, delArgs := inPlaceholders(found)
			res, err := tx.ExecContext(ctx, "DELETE FROM podcast_inbox WHERE episode_id IN ("+delPH+")", delArgs...)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			report.Dismissed += int(n)
			return nil
		})
	})
	if err != nil {
		return InboxDismissReport{}, err
	}
	return report, nil
}
func (s *Store) ClearPodcastQueueWithCount(ctx context.Context) (int, error) {
	return withTxVal(s, ctx, false, func(tx *sql.Tx) (int, error) {
		res, err := tx.ExecContext(ctx, "DELETE FROM podcast_queue")
		if err != nil {
			return 0, err
		}
		n, _ := res.RowsAffected()
		return int(n), nil
	})
}
