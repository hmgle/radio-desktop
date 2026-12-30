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

const (
	schemaV7                = `CREATE TABLE IF NOT EXISTS station_sources (id TEXT PRIMARY KEY, name TEXT NOT NULL, url TEXT NOT NULL UNIQUE, auto_refresh INTEGER NOT NULL DEFAULT 1, last_synced_at INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '', failures INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);`
	selectStationSourceCols = `SELECT s.id, s.name, s.url, s.auto_refresh, s.last_synced_at, s.last_error, s.failures, s.created_at, (SELECT COUNT(*) FROM stations st WHERE st.source_id = s.id AND st.active = 1) FROM station_sources s`
)

func migrateStationSources(tx *sql.Tx) error {
	r := sqlRunner{ctx: context.Background(), q: tx}
	r.exec(schemaV7)
	r.do(func() error {
		_, err := ensureColumns(tx, "stations", "source_id TEXT NOT NULL DEFAULT ''", "source_order INTEGER NOT NULL DEFAULT 0")
		return err
	})
	r.exec("CREATE INDEX IF NOT EXISTS idx_stations_source_active ON stations(source_id, active, source_order, name COLLATE NOCASE)")
	return r.err
}
func scanStationSource(sc sqlScanner) (model.StationSource, error) {
	var src model.StationSource
	var autoRefresh int
	err := sc.Scan(&src.ID, &src.Name, &src.URL, &autoRefresh, &src.LastSyncedAt, &src.LastError, &src.Failures, &src.CreatedAt, &src.StationCount)
	src.AutoRefresh = autoRefresh != 0
	return src, err
}
func (s *Store) ListStationSources() ([]model.StationSource, error) {
	return queryList(context.Background(), s.db, 0, func(sc sqlScanner) (model.StationSource, bool, error) {
		src, err := scanStationSource(sc)
		return src, true, err
	}, selectStationSourceCols+" ORDER BY s.created_at ASC, s.name COLLATE NOCASE")
}
func (s *Store) GetStationSource(id string) (model.StationSource, bool, error) {
	return queryOne(context.Background(), s.db, scanStationSource, selectStationSourceCols+" WHERE s.id = ?", id)
}
func (s *Store) FindStationSourceByURL(rawURL string) (model.StationSource, bool, error) {
	if needle := strings.TrimSpace(rawURL); needle != "" {
		return queryOne(context.Background(), s.db, scanStationSource, selectStationSourceCols+" WHERE s.url = ?", needle)
	}
	return model.StationSource{}, false, nil
}
func (s *Store) ListSourceStations(sourceID string) ([]model.Station, error) {
	return queryList(context.Background(), s.db, 0, func(sc sqlScanner) (model.Station, bool, error) {
		st, ok, err := scanStation(sc)
		if err == nil && !ok {
			return st, false, errors.New("store: corrupted subscribed station JSON")
		}
		st.SourceID = sourceID
		return st, true, err
	}, "SELECT json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), active FROM stations WHERE source_id = ? ORDER BY source_order ASC, name COLLATE NOCASE", sourceID)
}
func prepareSubscribedStations(sourceID string, stations []model.Station, generateUUIDs bool) ([]model.Station, error) {
	out := make([]model.Station, len(stations))
	for i, st := range stations {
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
func (s *Store) CreateStationSource(src *model.StationSource, stations []model.Station) error {
	src.Name, src.URL = strings.TrimSpace(src.Name), strings.TrimSpace(src.URL)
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
	if err := s.withTx(ctx, func(tx *sql.Tx) error {
		if exists, err := rowExists(ctx, tx, "SELECT EXISTS(SELECT 1 FROM station_sources WHERE url = ?)", src.URL); err != nil {
			return err
		} else if exists {
			return ErrStationSourceExists
		}
		r := sqlRunner{ctx: ctx, q: tx}
		r.exec("INSERT INTO station_sources(id, name, url, auto_refresh, last_synced_at, last_error, failures, created_at) VALUES(?,?,?,?,?,?,?,?)",
			src.ID, src.Name, src.URL, boolToInt(src.AutoRefresh), src.LastSyncedAt, "", 0, src.CreatedAt)
		r.do(func() error { return batchWriteSubscribedStationsTx(ctx, tx, src.ID, prepared, nil) })
		return r.err
	}); err != nil {
		return err
	}
	src.StationCount, src.LastError, src.Failures = len(stations), "", 0
	return nil
}
func (s *Store) SyncStationSource(ctx context.Context, sourceID string, syncedAt int64, upserts []model.Station, deactivateUUIDs []string) (model.StationSource, error) {
	if err := ctx.Err(); err != nil {
		return model.StationSource{}, err
	}
	if syncedAt == 0 {
		syncedAt = time.Now().Unix()
	}
	prepared, _ := prepareSubscribedStations(sourceID, upserts, false)
	return withTxVal(s, ctx, false, func(tx *sql.Tx) (model.StationSource, error) {
		if exists, err := rowExists(ctx, tx, "SELECT EXISTS(SELECT 1 FROM station_sources WHERE id = ?)", sourceID); err != nil {
			return model.StationSource{}, err
		} else if !exists {
			return model.StationSource{}, ErrStationSourceNotFound
		}
		r := sqlRunner{ctx: ctx, q: tx}
		r.do(func() error { return batchWriteSubscribedStationsTx(ctx, tx, sourceID, prepared, deactivateUUIDs) })
		r.exec("UPDATE station_sources SET last_synced_at = ?, last_error = '', failures = 0 WHERE id = ?", syncedAt, sourceID)
		if r.err != nil {
			return model.StationSource{}, r.err
		}
		return scanStationSource(tx.QueryRowContext(ctx, selectStationSourceCols+" WHERE s.id = ?", sourceID))
	})
}
func (s *Store) updateStationSource(sourceID, setClause string, args ...any) (model.StationSource, error) {
	return withTxVal(s, context.Background(), false, func(tx *sql.Tx) (model.StationSource, error) {
		if res, err := tx.Exec("UPDATE station_sources SET "+setClause+" WHERE id = ?", append(args, sourceID)...); err != nil {
			return model.StationSource{}, err
		} else if n, err := res.RowsAffected(); err != nil {
			return model.StationSource{}, err
		} else if n == 0 {
			return model.StationSource{}, ErrStationSourceNotFound
		}
		return scanStationSource(tx.QueryRow(selectStationSourceCols+" WHERE s.id = ?", sourceID))
	})
}
func (s *Store) RecordStationSourceError(sourceID, errMsg string) (model.StationSource, error) {
	return s.updateStationSource(sourceID, "last_error = ?, failures = failures + 1", strings.TrimSpace(errMsg))
}
func (s *Store) SetStationSourceAutoRefresh(sourceID string, enabled bool) (model.StationSource, error) {
	return s.updateStationSource(sourceID, "auto_refresh = ?", boolToInt(enabled))
}
func (s *Store) UnsubscribeStationSource(sourceID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		if res, err := tx.Exec("DELETE FROM station_sources WHERE id = ?", sourceID); err != nil {
			return err
		} else if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrStationSourceNotFound
		}
		r := sqlRunner{ctx: context.Background(), q: tx}
		r.exec("UPDATE stations SET active = 0 WHERE source_id = ?", sourceID)
		r.exec("DELETE FROM station_lang WHERE uuid IN (SELECT uuid FROM stations WHERE source_id = ?)", sourceID)
		r.exec("DELETE FROM station_tag WHERE uuid IN (SELECT uuid FROM stations WHERE source_id = ?)", sourceID)
		return r.err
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
		r := sqlRunner{ctx: ctx, q: tx}
		if len(deactivateUUIDs) > 0 {
			r.do(func() error {
				return forChunks(deactivateUUIDs, 450, func(batch []string) error {
					ph, idArgs := inPlaceholders(batch)
					_, err := tx.ExecContext(ctx, "UPDATE stations SET active = 0 WHERE source_id = ? AND uuid IN ("+ph+")", append([]any{sourceID}, idArgs...)...)
					return err
				})
			})
			r.do(func() error { return deleteStationFacetsTx(ctx, tx, deactivateUUIDs) })
		}
		if len(diff.indices) == 0 || r.err != nil {
			return r.err
		}
		r.do(func() error {
			return batchUpsertStationsTx(ctx, tx, stations, diff.indices, diff.searches, diff.jsons, true)
		})
		r.do(func() error { return deleteStationFacetsTx(ctx, tx, diff.facetRefresh) })
		r.do(func() error { return insertStationFacetsByIdx(ctx, tx, stations, diff.indices) })
		return r.err
	}); err != nil {
		return err
	}
	return applyFTSChangesTx(ctx, tx, diff.ftsChanges, false)
}
