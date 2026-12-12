// Package store persists the station catalog, favorites, history and
// preferences in SQLite. The schema follows radio-cli's store (src/store.rs):
// a stations table holding the full station JSON plus normalized columns
// for queries, and junction tables for exact language/tag token matching.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"

	"radio-desktop/internal/model"
)

// ErrShrink rejects empty replacements of an existing catalog. Catalogs
// larger than 1000 stations also reject replacements below 75% of their
// previous size (radio-cli's catalog_shrink safeguard).
var ErrShrink = errors.New("store: catalog shrank below 75% of its previous size")

// Facet is a filter value with its station count.
type Facet struct {
	Value   string `json:"value"`
	Label   string `json:"label"`
	LabelZh string `json:"labelZh,omitempty"`
	Count   int    `json:"count"`
}

// SearchRequest describes a station list query.
type SearchRequest struct {
	Query      string `json:"query"`
	Country    string `json:"country"`  // uppercase ISO code, exact match
	Language   string `json:"language"` // lower-case token, exact match
	Tag        string `json:"tag"`      // lower-case token, exact match
	MinBitrate uint32 `json:"minBitrate"`
	Sort       string `json:"sort"`   // popularity|votes|name|bitrate|random
	Source     string `json:"source"` // all|favorites|history|custom
	Limit      int    `json:"limit"`
	Offset     int    `json:"offset"`
}

// SearchResult is one page of stations plus the total match count.
type SearchResult struct {
	Total int             `json:"total"`
	Items []model.Station `json:"items"`
}

const schemaV1 = `
CREATE TABLE IF NOT EXISTS stations (
	uuid       TEXT PRIMARY KEY,
	name       TEXT NOT NULL,
	search     TEXT NOT NULL DEFAULT '',
	country    TEXT NOT NULL DEFAULT '',
	countryname TEXT NOT NULL DEFAULT '',
	bitrate    INTEGER NOT NULL DEFAULT 0,
	votes      INTEGER NOT NULL DEFAULT 0,
	clickcount INTEGER NOT NULL DEFAULT 0,
	custom     INTEGER NOT NULL DEFAULT 0,
	active     INTEGER NOT NULL DEFAULT 1,
	json       TEXT NOT NULL
);
DROP INDEX IF EXISTS idx_stations_active_pop;
DROP INDEX IF EXISTS idx_stations_active_name;
CREATE INDEX IF NOT EXISTS idx_stations_popularity ON stations(active, clickcount DESC, votes DESC, name COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_stations_name ON stations(active, name COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_stations_active_bitrate ON stations(active, custom, bitrate DESC);
CREATE INDEX IF NOT EXISTS idx_stations_country ON stations(country);

CREATE TABLE IF NOT EXISTS station_lang (
	uuid TEXT NOT NULL,
	lang TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_station_lang_lang ON station_lang(lang, uuid);
CREATE INDEX IF NOT EXISTS idx_station_lang_uuid ON station_lang(uuid);

CREATE TABLE IF NOT EXISTS station_tag (
	uuid TEXT NOT NULL,
	tag  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_station_tag_tag ON station_tag(tag, uuid);
CREATE INDEX IF NOT EXISTS idx_station_tag_uuid ON station_tag(uuid);

CREATE TABLE IF NOT EXISTS favorites (
	uuid       TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS history (
	id        INTEGER PRIMARY KEY AUTOINCREMENT,
	uuid      TEXT NOT NULL,
	played_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_history_played ON history(played_at DESC);
CREATE INDEX IF NOT EXISTS idx_history_uuid_played ON history(uuid, played_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

const schemaV3 = `
CREATE INDEX IF NOT EXISTS idx_stations_votes ON stations(active, votes DESC, name COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_stations_bitrate ON stations(active, bitrate DESC, clickcount DESC);

CREATE TABLE IF NOT EXISTS podcast_feeds (
	id         TEXT PRIMARY KEY,
	url        TEXT NOT NULL UNIQUE,
	subscribed INTEGER NOT NULL DEFAULT 1,
	json       TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS podcast_aliases (
	url     TEXT PRIMARY KEY,
	feed_id TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_podcast_aliases_feed ON podcast_aliases(feed_id);

CREATE TABLE IF NOT EXISTS podcast_episodes (
	id           TEXT PRIMARY KEY,
	feed_id      TEXT NOT NULL,
	identity     TEXT NOT NULL,
	title_lower  TEXT NOT NULL DEFAULT '',
	published    TEXT NOT NULL DEFAULT '',
	source_order INTEGER NOT NULL DEFAULT 0,
	json         TEXT NOT NULL,
	UNIQUE(feed_id, identity)
);
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_feed_order ON podcast_episodes(feed_id, published DESC, source_order ASC, id ASC);

CREATE TABLE IF NOT EXISTS podcast_progress (
	episode_id  TEXT PRIMARY KEY,
	position_ms INTEGER NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	completed   INTEGER NOT NULL DEFAULT 0,
	updated_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_podcast_progress_continue ON podcast_progress(completed, updated_at DESC);

CREATE TABLE IF NOT EXISTS podcast_history (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	episode_id TEXT NOT NULL,
	played_at  TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_podcast_history_episode ON podcast_history(episode_id, played_at DESC);

CREATE TABLE IF NOT EXISTS podcast_downloads (
	episode_id  TEXT PRIMARY KEY,
	state       TEXT NOT NULL,
	enqueued_at TEXT NOT NULL DEFAULT '',
	json        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_podcast_downloads_state ON podcast_downloads(state, enqueued_at);

CREATE TABLE IF NOT EXISTS podcast_queue (
	episode_id TEXT PRIMARY KEY,
	position   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_podcast_queue_pos ON podcast_queue(position);

CREATE TABLE IF NOT EXISTS podcast_saved (
	episode_id TEXT PRIMARY KEY,
	saved_at   TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS podcast_inbox (
	episode_id TEXT PRIMARY KEY
);

CREATE TABLE IF NOT EXISTS podcast_bookmarks (
	id          TEXT PRIMARY KEY,
	episode_id  TEXT NOT NULL,
	position_ms INTEGER NOT NULL,
	note        TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_podcast_bookmarks_ep ON podcast_bookmarks(episode_id, position_ms, id);
`

const currentSchemaVersion = 3

// Store wraps the SQLite database. WAL allows readers to continue while
// a catalog publication holds the write transaction.
type Store struct {
	db *sql.DB
}

// Open creates or opens the database at path and applies migrations.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	fileURL := &url.URL{Path: filepath.ToSlash(path)}
	dsn := "file:" + fileURL.EscapedPath() + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > currentSchemaVersion {
		return fmt.Errorf("store: database schema v%d is newer than this app", version)
	}
	if _, err := db.Exec(schemaV1); err != nil {
		return err
	}
	if version == 2 {
		if err := restoreLegacyFacetIndexes(db); err != nil {
			return err
		}
		version = 1
	}
	if version < currentSchemaVersion {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(schemaV3); err != nil {
			return err
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", currentSchemaVersion)); err != nil {
			return err
		}
		return tx.Commit()
	}
	return nil
}

// Preview builds wrote archived tokens into tables that older releases scan
// for active catalog facets. They can read v1 once those tokens are removed.
func restoreLegacyFacetIndexes(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"station_lang", "station_tag"} {
		if _, err := tx.Exec("DELETE FROM " + table + " WHERE uuid NOT IN (SELECT uuid FROM stations WHERE active = 1)"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("PRAGMA user_version = 1"); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- search ----

// Search runs a station query. The history source is always ordered by
// recency; other sources honor req.Sort (default popularity).
func (s *Store) Search(req SearchRequest) (SearchResult, error) {
	return s.SearchContext(context.Background(), req)
}

// SearchContext runs a station query and stops when ctx is canceled.
func (s *Store) SearchContext(ctx context.Context, req SearchRequest) (SearchResult, error) {
	where, args := searchWhere(req)
	order := searchOrder(req)

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SearchResult{}, err
	}
	defer tx.Rollback()

	total := 0
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM stations "+where, args...).Scan(&total); err != nil {
		return SearchResult{}, err
	}
	if total == 0 {
		return SearchResult{Total: 0, Items: []model.Station{}}, nil
	}

	limit := req.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}

	query := "SELECT json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), active FROM stations " +
		where + " " + order + " LIMIT ? OFFSET ?"
	rows, err := tx.QueryContext(ctx, query, append(args, limit, offset)...)
	if err != nil {
		return SearchResult{}, err
	}
	defer rows.Close()

	items := make([]model.Station, 0, limit)
	for rows.Next() {
		var raw string
		var fav int
		var active int
		if err := rows.Scan(&raw, &fav, &active); err != nil {
			return SearchResult{}, err
		}
		var st model.Station
		if err := json.Unmarshal([]byte(raw), &st); err != nil {
			continue // skip corrupt rows
		}
		st.Favorite = fav != 0
		st.Inactive = active == 0
		st.TagsList = st.TagList()
		items = append(items, st)
	}
	return SearchResult{Total: total, Items: items}, rows.Err()
}

func searchWhere(req SearchRequest) (string, []any) {
	conds := []string{sourceCondition(req.Source)}
	var args []any

	if req.Query != "" {
		conds = append(conds, "search LIKE ? ESCAPE '\\'")
		args = append(args, "%"+escapeLike(strings.ToLower(strings.TrimSpace(req.Query)))+"%")
	}
	if req.Country != "" {
		conds = append(conds, "country = ?")
		args = append(args, strings.ToUpper(req.Country))
	}
	if req.Language != "" {
		conds = append(conds, "uuid IN (SELECT uuid FROM ("+facetRows("station_lang", "lang", req.Source)+") WHERE lang = ?)")
		args = append(args, strings.ToLower(req.Language))
	}
	if req.Tag != "" {
		conds = append(conds, "uuid IN (SELECT uuid FROM ("+facetRows("station_tag", "tag", req.Source)+") WHERE tag = ?)")
		args = append(args, strings.ToLower(req.Tag))
	}
	if req.MinBitrate > 0 {
		conds = append(conds, "bitrate >= ?")
		args = append(args, req.MinBitrate)
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// Results and facet counts use the same source boundary.
func sourceCondition(source string) string {
	switch source {
	case "favorites":
		return "uuid IN (SELECT uuid FROM favorites)"
	case "history":
		return "uuid IN (SELECT uuid FROM history)"
	case "custom":
		return "active = 1 AND custom = 1"
	default:
		return "active = 1"
	}
}

func searchOrder(req SearchRequest) string {
	if req.Source == "history" {
		return "ORDER BY (SELECT MAX(played_at) FROM history h WHERE h.uuid = stations.uuid) DESC, " +
			"(SELECT id FROM history h WHERE h.uuid = stations.uuid ORDER BY played_at DESC, id DESC LIMIT 1) DESC"
	}
	switch req.Sort {
	case "votes":
		return "ORDER BY votes DESC, name COLLATE NOCASE"
	case "name":
		return "ORDER BY name COLLATE NOCASE"
	case "bitrate":
		return "ORDER BY bitrate DESC, clickcount DESC"
	case "random":
		return "ORDER BY RANDOM()"
	default: // popularity
		return "ORDER BY clickcount DESC, votes DESC, name COLLATE NOCASE"
	}
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// GetStation returns one station by uuid.
func (s *Store) GetStation(uuid string) (model.Station, bool, error) {
	var raw string
	var fav int
	var active int
	err := s.db.QueryRow(
		"SELECT json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), active FROM stations WHERE uuid = ?",
		uuid).Scan(&raw, &fav, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Station{}, false, nil
	}
	if err != nil {
		return model.Station{}, false, err
	}
	var st model.Station
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return model.Station{}, false, err
	}
	st.Favorite = fav != 0
	st.Inactive = active == 0
	st.TagsList = st.TagList()
	return st, true, nil
}

// ---- favorites ----

// IsFavorite reports whether uuid is in favorites without loading station JSON.
func (s *Store) IsFavorite(uuid string) (bool, error) {
	if strings.TrimSpace(uuid) == "" {
		return false, nil
	}
	var exists int
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM favorites WHERE uuid = ?)", uuid).Scan(&exists)
	return exists != 0, err
}

// AddFavorite marks a station as favorite.
func (s *Store) AddFavorite(uuid string) error {
	if strings.TrimSpace(uuid) == "" {
		return errors.New("store: station ID cannot be empty")
	}
	_, err := s.db.Exec("INSERT INTO favorites(uuid, created_at) VALUES(?, ?) ON CONFLICT(uuid) DO NOTHING",
		uuid, time.Now().Unix())
	return err
}

// RemoveFavorite unmarks a station.
func (s *Store) RemoveFavorite(uuid string) error {
	_, err := s.db.Exec("DELETE FROM favorites WHERE uuid = ?", uuid)
	return err
}

// ---- history ----

// AddPlay records a play and trims history to the most recent 1000 rows.
func (s *Store) AddPlay(uuid string) error {
	if _, err := s.db.Exec("INSERT INTO history(uuid, played_at) VALUES(?, ?)", uuid, time.Now().Unix()); err != nil {
		return err
	}
	_, err := s.db.Exec(
		"DELETE FROM history WHERE id NOT IN (SELECT id FROM history ORDER BY played_at DESC, id DESC LIMIT 1000)")
	return err
}

// ClearHistory removes listening records without changing stations or favorites.
func (s *Store) ClearHistory() error {
	_, err := s.db.Exec("DELETE FROM history")
	return err
}

// RemoveHistory removes every listening record for one station.
func (s *Store) RemoveHistory(uuid string) error {
	_, err := s.db.Exec("DELETE FROM history WHERE uuid = ?", uuid)
	return err
}

// ---- custom stations ----

// AddCustomStation inserts a user-defined station and returns it with its
// uuid set.
func (s *Store) AddCustomStation(st *model.Station) error {
	if st.StationUUID == "" {
		var err error
		st.StationUUID, err = model.NewCustomUUID()
		if err != nil {
			return fmt.Errorf("store: generate custom station ID: %w", err)
		}
	}
	st.Custom = true
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("INSERT INTO stations(uuid, name, search, country, countryname, bitrate, custom, active, json) "+
		"VALUES(?,?,?,?,?,?,1,1,?) ON CONFLICT(uuid) DO UPDATE SET name=excluded.name, search=excluded.search, "+
		"country=excluded.country, countryname=excluded.countryname, bitrate=excluded.bitrate, json=excluded.json, active=1",
		st.StationUUID, st.Name, st.SearchText(), strings.ToUpper(st.CountryCode), strings.ToLower(st.Country),
		st.Bitrate, stationJSON(*st)); err != nil {
		return err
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
	return tx.Commit()
}

// RemoveCustomStation deletes a user-defined station. Catalog stations
// cannot be removed this way.
func (s *Store) RemoveCustomStation(uuid string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("DELETE FROM stations WHERE uuid = ? AND custom = 1", uuid)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("store: %s is not a custom station", uuid)
	}
	for _, table := range []string{"station_lang", "station_tag", "favorites", "history"} {
		if _, err := tx.Exec("DELETE FROM "+table+" WHERE uuid = ?", uuid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---- facets ----

// Countries lists country facets (value = ISO code) with station counts.
// Prefixes match codes, catalog names, or Simplified Chinese names and aliases.
func (s *Store) Countries(prefix, source string, limit int) ([]Facet, error) {
	return s.CountriesContext(context.Background(), prefix, source, limit)
}

// CountriesContext lists country facets and stops when ctx is canceled.
func (s *Store) CountriesContext(ctx context.Context, prefix, source string, limit int) ([]Facet, error) {
	q := "SELECT country, MAX(countryname), COUNT(*) n FROM stations WHERE " + sourceCondition(source) + " AND country <> ''"
	args := []any{}
	if p := strings.TrimSpace(prefix); p != "" {
		q += " AND (country LIKE ? ESCAPE '\\' OR countryname LIKE ? ESCAPE '\\'"
		args = append(args, escapeLike(strings.ToUpper(p))+"%", escapeLike(strings.ToLower(p))+"%")
		// Resolve localized prefixes before grouping and LIMIT; the catalog
		// retains its original labels and counts, and needs no migration.
		codes := chineseCountryPrefixCodes(p)
		if len(codes) > 0 {
			q += " OR country IN (" + strings.TrimSuffix(strings.Repeat("?,", len(codes)), ",") + ")"
			for _, code := range codes {
				args = append(args, code)
			}
		}
		q += ")"
	}
	facets, err := s.queryFacets(ctx, q+" GROUP BY country ORDER BY n DESC, country", limit, args)
	for i := range facets {
		facets[i].LabelZh = chineseCountryNames[facets[i].Value]
	}
	return facets, err
}

//go:generate go run ../../tools/gencountrynames -out country_names_gen.go

// Search aliases supplement CLDR names without changing display labels.
var chineseCountryAliases = map[string]string{
	"HK": "香港",
	"MO": "澳门",
}

func chineseCountryPrefixCodes(prefix string) []string {
	var codes []string
	for code, name := range chineseCountryNames {
		if strings.HasPrefix(name, prefix) || strings.HasPrefix(chineseCountryAliases[code], prefix) {
			codes = append(codes, code)
		}
	}
	return codes
}

// Languages lists language facets from the lang junction table.
func (s *Store) Languages(prefix, source string, limit int) ([]Facet, error) {
	return s.LanguagesContext(context.Background(), prefix, source, limit)
}

// LanguagesContext lists language facets and stops when ctx is canceled.
func (s *Store) LanguagesContext(ctx context.Context, prefix, source string, limit int) ([]Facet, error) {
	return s.tokenFacets(ctx, "station_lang", "lang", prefix, source, limit)
}

// Tags lists tag facets from the tag junction table.
func (s *Store) Tags(prefix, source string, limit int) ([]Facet, error) {
	return s.TagsContext(context.Background(), prefix, source, limit)
}

// TagsContext lists tag facets and stops when ctx is canceled.
func (s *Store) TagsContext(ctx context.Context, prefix, source string, limit int) ([]Facet, error) {
	return s.tokenFacets(ctx, "station_tag", "tag", prefix, source, limit)
}

func (s *Store) tokenFacets(ctx context.Context, table, column, prefix, source string, limit int) ([]Facet, error) {
	q := "SELECT " + column + ", " + column + ", COUNT(DISTINCT uuid) n FROM (" +
		facetRows(table, column, source) + ") WHERE " + column + " <> ''"
	switch source {
	case "favorites", "history", "custom":
		q += " AND uuid IN (SELECT uuid FROM stations WHERE " + sourceCondition(source) + ")"
	}
	args := []any{}
	if p := strings.TrimSpace(prefix); p != "" {
		q += " AND " + column + " LIKE ? ESCAPE '\\'"
		args = append(args, escapeLike(strings.ToLower(p))+"%")
	}
	return s.queryFacets(ctx, q+" GROUP BY "+column+" ORDER BY n DESC, "+column, limit, args)
}

// Saved lists derive archived facets from their station records. The shared
// index tables hold active facets so older releases can use them directly.
func facetRows(table, column, source string) string {
	q := "SELECT uuid, " + column + " FROM " + table
	if source == "favorites" || source == "history" {
		q += " UNION ALL SELECT stations.uuid, tokens.value FROM stations" +
			" CROSS JOIN json_each(station_facet_tokens(stations.json, '" + column + "')) AS tokens" +
			" WHERE stations.active = 0 AND " + sourceCondition(source)
	}
	return q
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("station_facet_tokens", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		var st model.Station
		raw, ok := args[0].(string)
		if !ok || json.Unmarshal([]byte(raw), &st) != nil {
			return nil, nil
		}
		var tokens []string
		if args[1] == "lang" {
			tokens = st.Languages()
		} else {
			tokens = st.TagList()
		}
		if len(tokens) == 0 {
			return nil, nil
		}
		encoded, err := json.Marshal(tokens)
		return string(encoded), err
	})
}

func (s *Store) queryFacets(ctx context.Context, query string, limit int, args []any) ([]Facet, error) {
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	rows, err := s.db.QueryContext(ctx, query+" LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Facet{}
	for rows.Next() {
		var f Facet
		if err := rows.Scan(&f.Value, &f.Label, &f.Count); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ---- meta ----

// GetMeta reads a meta value.
func (s *Store) GetMeta(key string) (string, bool, error) {
	var v string
	err := s.db.QueryRow("SELECT value FROM meta WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// SetMeta writes a meta value.
func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec("INSERT INTO meta(key, value) VALUES(?, ?) "+
		"ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// CatalogSize returns the number of active catalog (non-custom) stations.
func (s *Store) CatalogSize() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM stations WHERE active = 1 AND custom = 0").Scan(&n)
	return n, err
}

// ---- catalog publish ----

// PublishCatalog atomically replaces the catalog: non-custom stations are
// deactivated, the incoming set is upserted, and language/tag tokens are
// rebuilt. Favorites and history survive because rows are never deleted.
func (s *Store) PublishCatalog(stations []model.Station) error {
	return s.PublishCatalogContext(context.Background(), stations)
}

// PublishCatalogContext rolls back an interrupted publication.
func (s *Store) PublishCatalogContext(ctx context.Context, stations []model.Station) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Dedup by uuid first; the directory occasionally returns duplicates.
	uniq := make(map[string]model.Station, len(stations))
	order := make([]string, 0, len(stations))
	for _, st := range stations {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, dup := uniq[st.StationUUID]; !dup {
			uniq[st.StationUUID] = st
			order = append(order, st.StationUUID)
		}
	}

	var prev int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM stations WHERE active = 1 AND custom = 0").Scan(&prev); err != nil {
		return err
	}
	if prev > 0 && len(uniq) == 0 || prev > 1000 && len(uniq) < prev*3/4 {
		return fmt.Errorf("%w: previous %d, incoming %d", ErrShrink, prev, len(uniq))
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "UPDATE stations SET active = 0 WHERE custom = 0"); err != nil {
		return err
	}
	upsert, err := tx.PrepareContext(ctx, "INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, json) "+
		"VALUES(?,?,?,?,?,?,?,?,0,1,?) ON CONFLICT(uuid) DO UPDATE SET name=excluded.name, search=excluded.search, "+
		"country=excluded.country, countryname=excluded.countryname, bitrate=excluded.bitrate, votes=excluded.votes, "+
		"clickcount=excluded.clickcount, json=excluded.json, active=1")
	if err != nil {
		return err
	}
	defer upsert.Close()
	for _, uuid := range order {
		st := uniq[uuid]
		if _, err := upsert.ExecContext(ctx, st.StationUUID, st.Name, st.SearchText(), strings.ToUpper(st.CountryCode),
			strings.ToLower(st.Country), st.Bitrate, st.Votes, st.ClickCount, stationJSON(st)); err != nil {
			return err
		}
	}

	// Token indexes describe the current catalog. Saved lists read delisted
	// stations' tokens from their retained station records.
	for _, table := range []string{"station_lang", "station_tag"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE uuid IN (SELECT uuid FROM stations WHERE custom = 0)"); err != nil {
			return err
		}
	}
	langs, tags, err := prepareFacetInserts(ctx, tx)
	if err != nil {
		return err
	}
	defer langs.Close()
	defer tags.Close()
	for _, uuid := range order {
		if err := insertFacets(ctx, langs, tags, uniq[uuid]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func prepareFacetInserts(ctx context.Context, tx *sql.Tx) (*sql.Stmt, *sql.Stmt, error) {
	langs, err := tx.PrepareContext(ctx, "INSERT INTO station_lang(uuid, lang) VALUES(?, ?)")
	if err != nil {
		return nil, nil, err
	}
	tags, err := tx.PrepareContext(ctx, "INSERT INTO station_tag(uuid, tag) VALUES(?, ?)")
	if err != nil {
		langs.Close()
		return nil, nil, err
	}
	return langs, tags, nil
}

func insertFacets(ctx context.Context, langs, tags *sql.Stmt, st model.Station) error {
	for _, lang := range st.Languages() {
		if _, err := langs.ExecContext(ctx, st.StationUUID, lang); err != nil {
			return err
		}
	}
	for _, tag := range st.TagList() {
		if _, err := tags.ExecContext(ctx, st.StationUUID, tag); err != nil {
			return err
		}
	}
	return nil
}

func stationJSON(st model.Station) string {
	b, err := json.Marshal(st)
	if err != nil {
		return "{}"
	}
	return string(b)
}
