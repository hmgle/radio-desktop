package store

import (
	"context"
	"database/sql"
	"encoding/json"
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
	for _, col := range []struct {
		name string
		def  string
	}{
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

// GetStationSource returns one station source by ID.
func (s *Store) GetStationSource(id string) (model.StationSource, bool, error) {
	src, err := scanStationSource(s.db.QueryRow(selectStationSourceCols+" WHERE s.id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return model.StationSource{}, false, nil
	}
	if err != nil {
		return model.StationSource{}, false, err
	}
	return src, true, nil
}

// FindStationSourceByURL finds an existing source by trimmed exact URL (including query params).
func (s *Store) FindStationSourceByURL(rawURL string) (model.StationSource, bool, error) {
	needle := strings.TrimSpace(rawURL)
	if needle == "" {
		return model.StationSource{}, false, nil
	}
	src, err := scanStationSource(s.db.QueryRow(selectStationSourceCols+" WHERE s.url = ?", needle))
	if errors.Is(err, sql.ErrNoRows) {
		return model.StationSource{}, false, nil
	}
	if err != nil {
		return model.StationSource{}, false, err
	}
	return src, true, nil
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
		var raw string
		var fav, active int
		if err := rows.Scan(&raw, &fav, &active); err != nil {
			return nil, err
		}
		var st model.Station
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			return nil, err
		}
		st.Favorite = fav != 0
		st.Inactive = active == 0
		st.SourceID = sourceID
		st.TagsList = st.TagList()
		out = append(out, st)
	}
	return out, rows.Err()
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
		src.ID, err = model.NewSourceID()
		if err != nil {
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

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var existingID string
	err = tx.QueryRow("SELECT id FROM station_sources WHERE url = ?", src.URL).Scan(&existingID)
	if err == nil {
		return ErrStationSourceExists
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if _, err := tx.Exec(
		"INSERT INTO station_sources(id, name, url, auto_refresh, last_synced_at, last_error, failures, created_at) VALUES(?,?,?,?,?,?,?,?)",
		src.ID, src.Name, src.URL, boolToInt(src.AutoRefresh), src.LastSyncedAt, "", 0, src.CreatedAt,
	); err != nil {
		return err
	}

	for i := range stations {
		st := stations[i]
		if st.StationUUID == "" {
			var err error
			st.StationUUID, err = model.NewSubscriptionUUID()
			if err != nil {
				return fmt.Errorf("store: generate subscribed station ID: %w", err)
			}
		}
		st.Custom = false
		st.Inactive = false
		st.SourceID = src.ID
		st.SourceOrder = i + 1
		if err := upsertSubscribedStationTx(tx, st); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	src.StationCount = len(stations)
	src.LastError = ""
	src.Failures = 0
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.StationSource{}, err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM station_sources WHERE id = ?", sourceID).Scan(&exists); err != nil {
		return model.StationSource{}, err
	}
	if exists == 0 {
		return model.StationSource{}, ErrStationSourceNotFound
	}

	// Deactivate unmatched active stations without deleting stations_fts or source_id
	// so archived favorites and listening history stay searchable and isolated.
	if len(deactivateUUIDs) > 0 {
		if err := execBatchedIDs(ctx, tx, "UPDATE stations SET active = 0 WHERE source_id = '"+escapeSQLString(sourceID)+"' AND uuid IN (", ")", deactivateUUIDs); err != nil {
			return model.StationSource{}, err
		}
		for _, table := range []string{"station_lang", "station_tag"} {
			if err := execBatchedIDs(ctx, tx, "DELETE FROM "+table+" WHERE uuid IN (", ")", deactivateUUIDs); err != nil {
				return model.StationSource{}, err
			}
		}
	}

	for i := range upserts {
		if err := ctx.Err(); err != nil {
			return model.StationSource{}, err
		}
		st := upserts[i]
		st.Custom = false
		st.Inactive = false
		st.SourceID = sourceID
		st.SourceOrder = i + 1
		if err := upsertSubscribedStationTx(tx, st); err != nil {
			return model.StationSource{}, err
		}
	}

	if _, err := tx.ExecContext(ctx,
		"UPDATE station_sources SET last_synced_at = ?, last_error = '', failures = 0 WHERE id = ?",
		syncedAt, sourceID,
	); err != nil {
		return model.StationSource{}, err
	}

	updated, err := scanStationSource(tx.QueryRowContext(ctx, selectStationSourceCols+" WHERE s.id = ?", sourceID))
	if err != nil {
		return model.StationSource{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.StationSource{}, err
	}
	return updated, nil
}

// RecordStationSourceError records a refresh failure without altering existing
// stations. Returns ErrStationSourceNotFound if the source was already removed.
func (s *Store) RecordStationSourceError(sourceID, errMsg string) (model.StationSource, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return model.StationSource{}, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(
		"UPDATE station_sources SET last_error = ?, failures = failures + 1 WHERE id = ?",
		strings.TrimSpace(errMsg), sourceID,
	)
	if err != nil {
		return model.StationSource{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return model.StationSource{}, err
	}
	if n == 0 {
		return model.StationSource{}, ErrStationSourceNotFound
	}
	updated, err := scanStationSource(tx.QueryRow(selectStationSourceCols+" WHERE s.id = ?", sourceID))
	if err != nil {
		return model.StationSource{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.StationSource{}, err
	}
	return updated, nil
}

// SetStationSourceAutoRefresh toggles daily automatic refresh for one source.
func (s *Store) SetStationSourceAutoRefresh(sourceID string, enabled bool) (model.StationSource, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return model.StationSource{}, err
	}
	defer tx.Rollback()

	res, err := tx.Exec("UPDATE station_sources SET auto_refresh = ? WHERE id = ?", boolToInt(enabled), sourceID)
	if err != nil {
		return model.StationSource{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return model.StationSource{}, err
	}
	if n == 0 {
		return model.StationSource{}, ErrStationSourceNotFound
	}
	updated, err := scanStationSource(tx.QueryRow(selectStationSourceCols+" WHERE s.id = ?", sourceID))
	if err != nil {
		return model.StationSource{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.StationSource{}, err
	}
	return updated, nil
}

// UnsubscribeStationSource removes the source configuration and deactivates its
// stations while preserving archived favorites/history, FTS searchability, and
// non-empty source_id so retained rows never become directory rows.
func (s *Store) UnsubscribeStationSource(sourceID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.Exec("DELETE FROM station_sources WHERE id = ?", sourceID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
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
	return tx.Commit()
}

func upsertSubscribedStationTx(tx *sql.Tx, st model.Station) error {
	var oldRowID int64
	var oldSearch string
	hadOld := tx.QueryRow("SELECT rowid, search FROM stations WHERE uuid = ?", st.StationUUID).Scan(&oldRowID, &oldSearch) == nil

	searchText := st.SearchText()
	if _, err := tx.Exec(
		"INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, source_id, source_order, json) "+
			"VALUES(?,?,?,?,?,?,?,?,0,1,?,?,?) ON CONFLICT(uuid) DO UPDATE SET name=excluded.name, search=excluded.search, "+
			"country=excluded.country, countryname=excluded.countryname, bitrate=excluded.bitrate, votes=excluded.votes, "+
			"clickcount=excluded.clickcount, custom=0, active=1, source_id=excluded.source_id, source_order=excluded.source_order, json=excluded.json",
		st.StationUUID, st.Name, searchText, strings.ToUpper(st.CountryCode), strings.ToLower(st.Country),
		st.Bitrate, st.Votes, st.ClickCount, st.SourceID, st.SourceOrder, stationJSON(st),
	); err != nil {
		return err
	}
	var newRowID int64
	if err := tx.QueryRow("SELECT rowid FROM stations WHERE uuid = ?", st.StationUUID).Scan(&newRowID); err != nil {
		return err
	}
	if !hadOld || oldRowID != newRowID || oldSearch != searchText {
		if hadOld {
			if _, err := tx.Exec("INSERT INTO stations_fts(stations_fts, rowid, search) VALUES('delete', ?, ?)", oldRowID, oldSearch); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT INTO stations_fts(rowid, search) VALUES(?, ?)", newRowID, searchText); err != nil {
			return err
		}
	}
	for _, table := range []string{"station_lang", "station_tag"} {
		if _, err := tx.Exec("DELETE FROM "+table+" WHERE uuid = ?", st.StationUUID); err != nil {
			return err
		}
	}
	for _, lang := range st.Languages() {
		if _, err := tx.Exec("INSERT INTO station_lang(uuid, lang) VALUES(?, ?)", st.StationUUID, lang); err != nil {
			return err
		}
	}
	for _, tag := range st.TagList() {
		if _, err := tx.Exec("INSERT INTO station_tag(uuid, tag) VALUES(?, ?)", st.StationUUID, tag); err != nil {
			return err
		}
	}
	return nil
}

func escapeSQLString(v string) string {
	return strings.ReplaceAll(v, "'", "''")
}
