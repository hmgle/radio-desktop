package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"radio-desktop/internal/model"
)

var (
	ErrStationSourceNotFound = errors.New("store: station source not found")
	ErrStationSourceExists   = errors.New("store: station source URL already subscribed")
)

const schemaV7 = `
CREATE TABLE IF NOT EXISTS station_sources (
	id             TEXT PRIMARY KEY,
	name           TEXT NOT NULL,
	url            TEXT NOT NULL UNIQUE,
	auto_refresh   INTEGER NOT NULL DEFAULT 1,
	last_synced_at INTEGER NOT NULL DEFAULT 0,
	last_error     TEXT NOT NULL DEFAULT '',
	failures       INTEGER NOT NULL DEFAULT 0,
	created_at     INTEGER NOT NULL
);
`

func migrateStationSources(tx *sql.Tx) error {
	if _, err := tx.Exec(schemaV7); err != nil {
		return err
	}
	for _, col := range []struct{ name, def string }{
		{"source_id", "source_id TEXT NOT NULL DEFAULT ''"},
		{"source_order", "source_order INTEGER NOT NULL DEFAULT 0"},
	} {
		exists, err := hasTableColumn(tx, "stations", col.name)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := tx.Exec("ALTER TABLE stations ADD COLUMN " + col.def); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_stations_source_active ON stations(source_id, active, source_order, name COLLATE NOCASE)")
	return err
}

func scanStationSource(scanner interface{ Scan(...any) error }) (model.StationSource, error) {
	var src model.StationSource
	var autoRefresh int
	if err := scanner.Scan(
		&src.ID, &src.Name, &src.URL, &autoRefresh,
		&src.LastSyncedAt, &src.LastError, &src.Failures, &src.CreatedAt, &src.StationCount,
	); err != nil {
		return model.StationSource{}, err
	}
	src.AutoRefresh = autoRefresh != 0
	return src, nil
}

const selectStationSourceCols = `
SELECT
	s.id, s.name, s.url, s.auto_refresh,
	s.last_synced_at, s.last_error, s.failures, s.created_at,
	(SELECT COUNT(*) FROM stations st WHERE st.source_id = s.id AND st.active = 1)
FROM station_sources s
`

// ListStationSources returns all subscribed playlist sources ordered by creation time.
func (s *Store) ListStationSources() ([]model.StationSource, error) {
	rows, err := s.db.Query(selectStationSourceCols + " ORDER BY s.created_at ASC, s.name COLLATE NOCASE")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.StationSource{}
	for rows.Next() {
		src, err := scanStationSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

func (s *Store) getStationSourceWhere(where string, arg any) (model.StationSource, bool, error) {
	src, err := scanStationSource(s.db.QueryRow(selectStationSourceCols+" WHERE "+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return model.StationSource{}, false, nil
	}
	if err != nil {
		return model.StationSource{}, false, err
	}
	return src, true, nil
}

// GetStationSource returns one station source by ID.
func (s *Store) GetStationSource(id string) (model.StationSource, bool, error) {
	return s.getStationSourceWhere("s.id = ?", id)
}

// FindStationSourceByURL finds an existing source by trimmed exact URL (including query params).
func (s *Store) FindStationSourceByURL(rawURL string) (model.StationSource, bool, error) {
	needle := strings.TrimSpace(rawURL)
	if needle == "" {
		return model.StationSource{}, false, nil
	}
	return s.getStationSourceWhere("s.url = ?", needle)
}

// ListSourceStations returns all stations belonging to sourceID (both active and
// archived inactive rows) for per-source identity reconciliation.
func (s *Store) ListSourceStations(sourceID string) ([]model.Station, error) {
	rows, err := s.db.Query(
		"SELECT json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), active "+
			"FROM stations WHERE source_id = ? ORDER BY source_order ASC, name COLLATE NOCASE",
		sourceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Station{}
	for rows.Next() {
		st, ok, err := scanStation(rows)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.New("store: corrupted subscribed station JSON")
		}
		st.SourceID = sourceID
		out = append(out, st)
	}
	return out, rows.Err()
}

func prepareSubscribedStations(sourceID string, stations []model.Station, generateUUIDs bool) ([]model.Station, error) {
	out := make([]model.Station, len(stations))
	for i := range stations {
		st := stations[i]
		if generateUUIDs && st.StationUUID == "" {
			var err error
			if st.StationUUID, err = model.NewSubscriptionUUID(); err != nil {
				return nil, fmt.Errorf("store: generate subscribed station ID: %w", err)
			}
		}
		st.Custom, st.Inactive, st.SourceID, st.SourceOrder = false, false, sourceID, i+1
		out[i] = st
	}
	return out, nil
}

// CreateStationSource atomically creates a playlist source and its initial stations.
func (s *Store) CreateStationSource(src *model.StationSource, stations []model.Station) error {
	src.Name = strings.TrimSpace(src.Name)
	src.URL = strings.TrimSpace(src.URL)
	if src.Name == "" || src.URL == "" {
		return errors.New("store: station source name and URL are required")
	}
	if src.ID == "" {
		var err error
		if src.ID, err = model.NewSourceID(); err != nil {
			return fmt.Errorf("store: generate station source ID: %w", err)
		}
	}
	now := time.Now().Unix()
	if src.CreatedAt == 0 {
		src.CreatedAt = now
	}
	if src.LastSyncedAt == 0 {
		src.LastSyncedAt = now
	}
	prepared, err := prepareSubscribedStations(src.ID, stations, true)
	if err != nil {
		return err
	}

	ctx := context.Background()
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		var existingID string
		if err := tx.QueryRow("SELECT id FROM station_sources WHERE url = ?", src.URL).Scan(&existingID); err == nil {
			return ErrStationSourceExists
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(
			"INSERT INTO station_sources(id, name, url, auto_refresh, last_synced_at, last_error, failures, created_at) VALUES(?,?,?,?,?,?,?,?)",
			src.ID, src.Name, src.URL, boolToInt(src.AutoRefresh), src.LastSyncedAt, "", 0, src.CreatedAt,
		); err != nil {
			return err
		}
		return batchWriteSubscribedStationsTx(ctx, tx, src.ID, prepared, nil)
	})
	if err != nil {
		return err
	}
	src.StationCount, src.LastError, src.Failures = len(stations), "", 0
	return nil
}

// SyncStationSource atomically reconciles a subscribed source's stations.
// If the source was unsubscribed before the write commits, ErrStationSourceNotFound
// is returned so late refresh responses can never restore a removed source.
func (s *Store) SyncStationSource(ctx context.Context, sourceID string, syncedAt int64, upserts []model.Station, deactivateUUIDs []string) (model.StationSource, error) {
	if err := ctx.Err(); err != nil {
		return model.StationSource{}, err
	}
	if syncedAt == 0 {
		syncedAt = time.Now().Unix()
	}
	prepared, _ := prepareSubscribedStations(sourceID, upserts, false)

	var updated model.StationSource
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM station_sources WHERE id = ?", sourceID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrStationSourceNotFound
		}
		if err := batchWriteSubscribedStationsTx(ctx, tx, sourceID, prepared, deactivateUUIDs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE station_sources SET last_synced_at = ?, last_error = '', failures = 0 WHERE id = ?",
			syncedAt, sourceID,
		); err != nil {
			return err
		}
		var err error
		updated, err = scanStationSource(tx.QueryRowContext(ctx, selectStationSourceCols+" WHERE s.id = ?", sourceID))
		return err
	})
	return updated, err
}

func (s *Store) updateStationSource(sourceID, setClause string, args ...any) (model.StationSource, error) {
	var updated model.StationSource
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE station_sources SET "+setClause+" WHERE id = ?", append(args, sourceID)...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrStationSourceNotFound
		}
		updated, err = scanStationSource(tx.QueryRow(selectStationSourceCols+" WHERE s.id = ?", sourceID))
		return err
	})
	return updated, err
}

// RecordStationSourceError records a refresh failure without altering existing
// stations. Returns ErrStationSourceNotFound if the source was already removed.
func (s *Store) RecordStationSourceError(sourceID, errMsg string) (model.StationSource, error) {
	return s.updateStationSource(sourceID, "last_error = ?, failures = failures + 1", strings.TrimSpace(errMsg))
}

// SetStationSourceAutoRefresh toggles daily automatic refresh for one source.
func (s *Store) SetStationSourceAutoRefresh(sourceID string, enabled bool) (model.StationSource, error) {
	return s.updateStationSource(sourceID, "auto_refresh = ?", boolToInt(enabled))
}

// UnsubscribeStationSource removes the source configuration and deactivates its
// stations while preserving archived favorites/history, FTS searchability, and
// non-empty source_id so retained rows never become directory rows.
func (s *Store) UnsubscribeStationSource(sourceID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec("DELETE FROM station_sources WHERE id = ?", sourceID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrStationSourceNotFound
		}
		if _, err := tx.Exec("UPDATE stations SET active = 0 WHERE source_id = ?", sourceID); err != nil {
			return err
		}
		for _, table := range []string{"station_lang", "station_tag"} {
			if _, err := tx.Exec("DELETE FROM "+table+" WHERE uuid IN (SELECT uuid FROM stations WHERE source_id = ?)", sourceID); err != nil {
				return err
			}
		}
		return nil
	})
}

func batchWriteSubscribedStationsTx(ctx context.Context, tx *sql.Tx, sourceID string, stations []model.Station, deactivateUUIDs []string) error {
	existing, err := loadExistingStationsTx(ctx, tx, "source_id = ?", len(stations), sourceID)
	if err != nil {
		return err
	}
	order := make([]int, len(stations))
	for i := range order {
		order[i] = i
	}
	diff, err := diffStationsForUpsert(ctx, stations, order, existing)
	if err != nil {
		return err
	}

	if err := withBulkStationRevTriggers(ctx, tx, len(diff.indices)+len(deactivateUUIDs) >= 20, func() error {
		// Deactivate unmatched active stations without deleting stations_fts or source_id.
		if len(deactivateUUIDs) > 0 {
			const chunk = 450
			for start := 0; start < len(deactivateUUIDs); start += chunk {
				ph, idArgs := inPlaceholders(deactivateUUIDs[start:min(start+chunk, len(deactivateUUIDs))])
				if _, err := tx.ExecContext(ctx, "UPDATE stations SET active = 0 WHERE source_id = ? AND uuid IN ("+ph+")", append([]any{sourceID}, idArgs...)...); err != nil {
					return err
				}
			}
			if err := deleteStationFacetsTx(ctx, tx, deactivateUUIDs); err != nil {
				return err
			}
		}
		if len(diff.indices) == 0 {
			return nil
		}
		if err := batchUpsertStationsTx(ctx, tx, stations, diff.indices, diff.searches, diff.jsons, true); err != nil {
			return err
		}
		if err := deleteStationFacetsTx(ctx, tx, diff.facetRefreshIDs); err != nil {
			return err
		}
		return insertStationFacetsByIdx(ctx, tx, stations, diff.indices)
	}); err != nil {
		return err
	}

	return applyFTSChangesTx(ctx, tx, diff.ftsChanges, false)
}
