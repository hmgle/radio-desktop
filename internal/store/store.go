// Package store persists the station catalog, favorites, history and
// preferences in SQLite. The schema follows radio-cli's store (src/store.rs):
// a stations table holding the full station JSON plus normalized columns
// for queries, and junction tables for exact language/tag token matching.
package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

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
	Sort       string `json:"sort"`               // popularity|votes|name|bitrate|random
	Source     string `json:"source"`             // all|favorites|history|custom|subscriptions
	SourceID   string `json:"sourceId,omitempty"` // optional filter when Source == "subscriptions"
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

const schemaV4 = `
CREATE INDEX IF NOT EXISTS idx_stations_active_country ON stations(active, country, countryname);
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_published ON podcast_episodes(published DESC, source_order ASC, id ASC);
CREATE VIRTUAL TABLE IF NOT EXISTS stations_fts USING fts5(
	search,
	content='stations',
	content_rowid='rowid',
	tokenize='trigram case_sensitive 1'
);
`

const schemaV8 = `
CREATE INDEX IF NOT EXISTS idx_stations_popularity_catalog ON stations(clickcount DESC, votes DESC, name COLLATE NOCASE) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_name_catalog ON stations(name COLLATE NOCASE) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_votes_catalog ON stations(votes DESC, name COLLATE NOCASE) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_bitrate_catalog ON stations(bitrate DESC, clickcount DESC) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_country_catalog ON stations(country, countryname) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_custom_bitrate_catalog ON stations(custom, bitrate DESC) WHERE active = 1 AND source_id = '';

CREATE VIRTUAL TABLE IF NOT EXISTS podcast_episodes_fts USING fts5(
	title_lower,
	content='podcast_episodes',
	content_rowid='rowid',
	tokenize='trigram case_sensitive 1'
);
CREATE TRIGGER IF NOT EXISTS trg_podcast_episodes_fts_ai AFTER INSERT ON podcast_episodes BEGIN
	INSERT INTO podcast_episodes_fts(rowid, title_lower) VALUES (new.rowid, new.title_lower);
END;
CREATE TRIGGER IF NOT EXISTS trg_podcast_episodes_fts_ad AFTER DELETE ON podcast_episodes BEGIN
	INSERT INTO podcast_episodes_fts(podcast_episodes_fts, rowid, title_lower) VALUES ('delete', old.rowid, old.title_lower);
END;
CREATE TRIGGER IF NOT EXISTS trg_podcast_episodes_fts_au AFTER UPDATE OF title_lower ON podcast_episodes BEGIN
	INSERT INTO podcast_episodes_fts(podcast_episodes_fts, rowid, title_lower) VALUES ('delete', old.rowid, old.title_lower);
	INSERT INTO podcast_episodes_fts(rowid, title_lower) VALUES (new.rowid, new.title_lower);
END;
`

const currentSchemaVersion = 8

type tokenFacetIndex struct {
	facets  []Facet // sorted by Count DESC, Value ASC
	byValue []int   // indices into facets sorted by Value ASC
}

func buildTokenFacetIndex(facets []Facet) tokenFacetIndex {
	byVal := make([]int, len(facets))
	for i := range byVal {
		byVal[i] = i
	}
	slices.SortFunc(byVal, func(a, b int) int {
		return cmp.Compare(facets[a].Value, facets[b].Value)
	})
	return tokenFacetIndex{facets: facets, byValue: byVal}
}

func (idx *tokenFacetIndex) query(prefix string, limit, offset int) []Facet {
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	if offset < 0 {
		offset = 0
	}
	p := strings.ToLower(strings.TrimSpace(prefix))
	if p == "" {
		if offset >= len(idx.facets) {
			return []Facet{}
		}
		end := min(offset+limit, len(idx.facets))
		out := make([]Facet, end-offset)
		copy(out, idx.facets[offset:end])
		return out
	}
	lo := sort.Search(len(idx.byValue), func(i int) bool {
		return idx.facets[idx.byValue[i]].Value >= p
	})
	hi := len(idx.byValue)
	if upper, ok := prefixUpperBound(p); ok {
		hi = sort.Search(len(idx.byValue)-lo, func(i int) bool {
			return idx.facets[idx.byValue[lo+i]].Value >= upper
		}) + lo
	}
	if hi <= lo || offset >= hi-lo {
		return []Facet{}
	}
	matched := make([]int, hi-lo)
	copy(matched, idx.byValue[lo:hi])
	slices.Sort(matched) // indices into facets are already ordered by Count DESC, Value ASC
	end := min(offset+limit, len(matched))
	out := make([]Facet, end-offset)
	for i, fi := range matched[offset:end] {
		out[i] = idx.facets[fi]
	}
	return out
}

// Each index is built on demand, once per revision. Use the caller's
// read transaction for both revision validation and loading the data.
type catalogCache[T any] struct {
	mu    sync.Mutex
	rev   int64
	value *T
}

func (c *catalogCache[T]) get(ctx context.Context, tx *sql.Tx, load func() (T, error)) (T, error) {
	var zero T
	rev, err := stationRevision(ctx, tx)
	if err != nil {
		return zero, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if c.value != nil && c.rev == rev {
		return *c.value, nil
	}
	value, err := load()
	if err != nil {
		return zero, err
	}
	if c.value == nil || rev > c.rev {
		c.rev, c.value = rev, &value
	}
	return value, nil
}

type searchEntry struct {
	rowID   int64
	off     uint32
	end     uint32
	bitrate uint32
	country uint16
	source  uint16 // high bit (0x8000) = custom flag; low 15 bits = sourceID intern index (0 = "")
}

const searchEntryCustomBit = 1 << 15

type stationSearchIndex struct {
	arena     string
	entries   []searchEntry
	countries map[string]uint16
	sources   map[string]uint16
}

// Store wraps the SQLite database. WAL allows readers to continue while
// a catalog publication holds the write transaction.
type Store struct {
	db              *sql.DB
	statFile        func(string) (os.FileInfo, error)
	countries       catalogCache[[]Facet]
	languages, tags catalogCache[tokenFacetIndex]
	activeRowIDs    catalogCache[[]int64]
	searchIndex     catalogCache[stationSearchIndex]
}

// Open creates or opens the database at path and applies migrations.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	fileURL := &url.URL{Path: filepath.ToSlash(path)}
	dsn := "file:" + fileURL.EscapedPath() + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-32000)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(134217728)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensurePerfObjects(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) withReadTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

const perfIndexesSQL = `
CREATE INDEX IF NOT EXISTS idx_stations_url ON stations(json_extract(json, '$.url')) WHERE active = 1;
CREATE INDEX IF NOT EXISTS idx_stations_url_resolved ON stations(json_extract(json, '$.url_resolved')) WHERE active = 1;
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_feed_title ON podcast_episodes(feed_id, title_lower, id);
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_identity ON podcast_episodes(identity);
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_url ON podcast_episodes(enclosure_url);
CREATE INDEX IF NOT EXISTS idx_podcast_history_played ON podcast_history(played_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_podcast_downloads_complete ON podcast_downloads(episode_id) WHERE state = 'complete';
`

const bumpStationRevSQL = `INSERT INTO meta(key, value) VALUES('_station_rev', '1') ON CONFLICT(key) DO UPDATE SET value = CAST(CAST(meta.value AS INTEGER) + 1 AS TEXT)`

func stationRevTriggersSQL(create bool) string {
	var b strings.Builder
	for _, tbl := range [3]string{"stations", "station_lang", "station_tag"} {
		for _, op := range [3][2]string{{"ai", "INSERT"}, {"au", "UPDATE"}, {"ad", "DELETE"}} {
			name := "trg_" + tbl + "_" + op[0]
			if create {
				fmt.Fprintf(&b, "CREATE TRIGGER IF NOT EXISTS %s AFTER %s ON %s BEGIN %s; END;\n", name, op[1], tbl, bumpStationRevSQL)
			} else {
				fmt.Fprintf(&b, "DROP TRIGGER IF EXISTS %s;\n", name)
			}
		}
	}
	return b.String()
}

var (
	createStationRevTriggersSQL = stationRevTriggersSQL(true)
	dropStationRevTriggersSQL   = stationRevTriggersSQL(false)
)

func ensurePerfObjects(db *sql.DB) error {
	if _, err := db.Exec(perfIndexesSQL); err != nil {
		return err
	}
	_, err := db.Exec(createStationRevTriggersSQL)
	return err
}

func withBulkStationRevTriggers(ctx context.Context, tx *sql.Tx, bulk bool, fn func() error) error {
	if bulk {
		if _, err := tx.ExecContext(ctx, dropStationRevTriggersSQL); err != nil {
			return err
		}
	}
	if err := fn(); err != nil {
		return err
	}
	if bulk {
		if _, err := tx.ExecContext(ctx, createStationRevTriggersSQL); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, bumpStationRevSQL); err != nil {
			return err
		}
	}
	return nil
}

func stationRevision(ctx context.Context, tx *sql.Tx) (int64, error) {
	var raw string
	err := tx.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = '_station_rev'").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(raw, 10, 64)
}

func loadStationSearchIndex(ctx context.Context, tx *sql.Tx) (stationSearchIndex, error) {
	rows, err := tx.QueryContext(ctx,
		"SELECT rowid, search, source_id, country, bitrate, custom FROM stations WHERE active = 1 ORDER BY clickcount DESC, votes DESC, name COLLATE NOCASE")
	if err != nil {
		return stationSearchIndex{}, err
	}
	defer rows.Close()

	idx := stationSearchIndex{
		entries:   make([]searchEntry, 0, 1024),
		countries: make(map[string]uint16, 256),
		sources:   make(map[string]uint16, 16),
	}
	var arena strings.Builder
	arena.Grow(64 * 1024)
	intern := func(m map[string]uint16, s string) uint16 {
		if s == "" {
			return 0
		}
		if id, ok := m[s]; ok {
			return id
		}
		id := uint16(len(m) + 1)
		m[s] = id
		return id
	}
	for rows.Next() {
		var rid int64
		var search, sourceID, country string
		var bitrate uint32
		var custom int
		if err := rows.Scan(&rid, &search, &sourceID, &country, &bitrate, &custom); err != nil {
			return stationSearchIndex{}, err
		}
		off := uint32(arena.Len())
		arena.WriteString(search)
		end := uint32(arena.Len())
		arena.WriteByte(0) // NUL delimiter enables single-pass SIMD sweep across arena
		src := intern(idx.sources, sourceID)
		if custom != 0 {
			src |= searchEntryCustomBit
		}
		idx.entries = append(idx.entries, searchEntry{
			rowID: rid, off: off, end: end, bitrate: bitrate,
			country: intern(idx.countries, country), source: src,
		})
	}
	if err := rows.Err(); err != nil {
		return stationSearchIndex{}, err
	}
	idx.arena = arena.String()
	return idx, nil
}

func queryInt64Slice(ctx context.Context, tx *sql.Tx, capHint int, query string, args ...any) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]int64, 0, capHint)
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func loadActiveRowIDs(ctx context.Context, tx *sql.Tx) ([]int64, error) {
	return queryInt64Slice(ctx, tx, 1024, "SELECT rowid FROM stations WHERE active = 1 AND source_id = ''")
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func hasTableColumn(tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Backfill all media fields in one pass per table. Malformed JSON keeps
// the column defaults and cannot make an offline download available.
func migratePodcastMedia(tx *sql.Tx) error {
	for _, table := range []struct {
		name    string
		columns []string
		update  string
	}{
		{"podcast_episodes", []string{
			"enclosure_bytes INTEGER NOT NULL DEFAULT 0",
			"enclosure_duration_ms INTEGER NOT NULL DEFAULT 0",
		}, `UPDATE podcast_episodes SET
			enclosure_bytes = COALESCE(json_extract(json, '$.bytes'), 0),
			enclosure_duration_ms = COALESCE(json_extract(json, '$.durationMs'), 0)
			WHERE json_valid(json)`},
		{"podcast_downloads", []string{
			"download_url TEXT NOT NULL DEFAULT ''",
			"media_url TEXT NOT NULL DEFAULT ''",
			"media_bytes INTEGER NOT NULL DEFAULT 0",
			"media_duration_ms INTEGER NOT NULL DEFAULT 0",
			"file_path TEXT NOT NULL DEFAULT ''",
		}, `UPDATE podcast_downloads SET
			download_url = COALESCE(json_extract(json, '$.url'), ''),
			media_url = COALESCE(json_extract(json, '$.media.url'), ''),
			media_bytes = COALESCE(json_extract(json, '$.media.bytes'), 0),
			media_duration_ms = COALESCE(json_extract(json, '$.media.durationMs'), 0),
			file_path = COALESCE(json_extract(json, '$.path'), '')
			WHERE json_valid(json) AND json_extract(json, '$.state') = state`},
	} {
		for _, def := range table.columns {
			name, _, _ := strings.Cut(def, " ")
			exists, err := hasTableColumn(tx, table.name, name)
			if err != nil {
				return err
			}
			if !exists {
				if _, err := tx.Exec("ALTER TABLE " + table.name + " ADD COLUMN " + def); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(table.update); err != nil {
			return err
		}
	}
	return nil
}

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
		if version < 3 {
			if _, err := tx.Exec(schemaV3); err != nil {
				return err
			}
		}
		if version < 4 {
			if _, err := tx.Exec(schemaV4); err != nil {
				return err
			}
			hasURL, err := hasTableColumn(tx, "podcast_episodes", "enclosure_url")
			if err != nil {
				return err
			}
			if !hasURL {
				if _, err := tx.Exec("ALTER TABLE podcast_episodes ADD COLUMN enclosure_url TEXT NOT NULL DEFAULT ''"); err != nil {
					return err
				}
				if _, err := tx.Exec("UPDATE podcast_episodes SET enclosure_url = COALESCE(json_extract(json, '$.url'), '') WHERE enclosure_url = ''"); err != nil {
					return err
				}
			}
			if _, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_podcast_episodes_feed_url ON podcast_episodes(feed_id, enclosure_url, published DESC, source_order ASC, id ASC)"); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO stations_fts(stations_fts) VALUES('rebuild')"); err != nil {
				return err
			}
		}
		if version < 5 {
			if err := migratePodcastMedia(tx); err != nil {
				return err
			}
		}
		if version < 6 {
			if _, err := tx.Exec(schemaV6); err != nil {
				return err
			}
		}
		if version < 7 {
			if err := migrateStationSources(tx); err != nil {
				return err
			}
		}
		if version < 8 {
			if _, err := tx.Exec(schemaV8); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO podcast_episodes_fts(podcast_episodes_fts) VALUES('rebuild')"); err != nil {
				return err
			}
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

const ftsSparseCap = 500

func canUseFTSQuery(needle string) bool {
	return utf8.RuneCountInString(needle) >= 3 && !strings.ContainsRune(needle, 0)
}

func ftsPhraseQuery(needle string) string {
	return `"` + strings.ReplaceAll(needle, `"`, `""`) + `"`
}

func decodeStation(raw string, fav, active int) (model.Station, bool) {
	var st model.Station
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return model.Station{}, false
	}
	st.Favorite = fav != 0
	st.Inactive = active == 0
	st.TagsList = st.TagList()
	return st, true
}

func scanStation(scanner interface{ Scan(...any) error }) (model.Station, bool, error) {
	var raw string
	var fav, active int
	if err := scanner.Scan(&raw, &fav, &active); err != nil {
		return model.Station{}, false, err
	}
	st, ok := decodeStation(raw, fav, active)
	return st, ok, nil
}

func fetchStationsByRowIDs(ctx context.Context, tx *sql.Tx, rowIDs []int64, extraWhere string) ([]model.Station, error) {
	if len(rowIDs) == 0 {
		return []model.Station{}, nil
	}
	placeholders, args := inPlaceholders(rowIDs)
	rows, err := tx.QueryContext(ctx,
		"SELECT rowid, json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), active FROM stations WHERE rowid IN ("+placeholders+")"+extraWhere,
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[int64]model.Station, len(rowIDs))
	for rows.Next() {
		var rid int64
		var raw string
		var fav, active int
		if err := rows.Scan(&rid, &raw, &fav, &active); err != nil {
			return nil, err
		}
		if st, ok := decodeStation(raw, fav, active); ok {
			byID[rid] = st
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	items := make([]model.Station, 0, len(byID))
	for _, rid := range rowIDs {
		if st, ok := byID[rid]; ok {
			items = append(items, st)
		}
	}
	return items, nil
}

// SearchContext runs a station query and stops when ctx is canceled.
func (s *Store) SearchContext(ctx context.Context, req SearchRequest) (SearchResult, error) {
	limit := req.Limit
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	offset := max(0, req.Offset)

	var res SearchResult
	err := s.withReadTx(ctx, func(tx *sql.Tx) error {
		// Fast paths using revision-validated in-memory snapshots:
		// 1. Unfiltered active random sampling in O(limit).
		// 2. Active-source text search (1-2 rune CJK, sparse, wide) OR filtered random
		//    without language/tag/NUL via the contiguous-arena stationSearchIndex.
		needle := strings.ToLower(strings.TrimSpace(req.Query))
		if req.Sort == "random" && (req.Source == "" || req.Source == "all") &&
			needle == "" && req.Country == "" && req.Language == "" && req.Tag == "" && req.MinBitrate == 0 {
			ids, err := s.activeRowIDs.get(ctx, tx, func() ([]int64, error) { return loadActiveRowIDs(ctx, tx) })
			if err != nil {
				return err
			}
			total := len(ids)
			if total == 0 || offset >= total {
				res = SearchResult{Total: total, Items: []model.Station{}}
				return nil
			}
			k := min(limit, total-offset)
			items, err := fetchStationsByRowIDs(ctx, tx, sampleDistinctRowIDs(ids, k), " AND +active = 1 AND +source_id = ''")
			if err != nil {
				return err
			}
			if len(items) == k {
				res = SearchResult{Total: total, Items: items}
				return nil
			}
		}

		var sparseRowIDs []int64
		knownTotal := -1
		activeSource := req.Source != "favorites" && req.Source != "history"
		useMemIndex := activeSource && !strings.ContainsRune(needle, 0) &&
			(needle != "" || (req.Sort == "random" && req.Language == "" && req.Tag == ""))
		if useMemIndex {
			idx, err := s.searchIndex.get(ctx, tx, func() (stationSearchIndex, error) {
				return loadStationSearchIndex(ctx, tx)
			})
			if err != nil {
				return err
			}
			var wantCountry, wantSub uint16
			if req.Country != "" {
				var ok bool
				if wantCountry, ok = idx.countries[strings.ToUpper(req.Country)]; !ok {
					res = SearchResult{Total: 0, Items: []model.Station{}}
					return nil
				}
			}
			if req.Source == "subscriptions" {
				if sub := strings.TrimSpace(req.SourceID); sub != "" {
					var ok bool
					if wantSub, ok = idx.sources[sub]; !ok {
						res = SearchResult{Total: 0, Items: []model.Station{}}
						return nil
					}
				}
			}
			minBR := req.MinBitrate
			canDirect := req.Language == "" && req.Tag == "" &&
				((req.Sort == "random") ||
					((req.Source == "" || req.Source == "all" || req.Source == "custom") && (req.Sort == "" || req.Sort == "popularity")))

			var pageIDs, matchedIDs []int64
			if canDirect && req.Sort != "random" {
				pageIDs = make([]int64, 0, limit)
			}
			total := 0
			matchEntry := func(e *searchEntry) {
				srcID := e.source &^ searchEntryCustomBit
				switch req.Source {
				case "custom":
					if srcID != 0 || e.source&searchEntryCustomBit == 0 {
						return
					}
				case "subscriptions":
					if srcID == 0 || (wantSub != 0 && srcID != wantSub) {
						return
					}
				default:
					if srcID != 0 {
						return
					}
				}
				if (wantCountry != 0 && e.country != wantCountry) || (minBR > 0 && e.bitrate < minBR) {
					return
				}
				if canDirect {
					if req.Sort == "random" {
						matchedIDs = append(matchedIDs, e.rowID)
					} else if total >= offset && len(pageIDs) < limit {
						pageIDs = append(pageIDs, e.rowID)
					}
				} else if len(matchedIDs) <= ftsSparseCap {
					matchedIDs = append(matchedIDs, e.rowID)
				}
				total++
			}
			entries := idx.entries
			if needle == "" {
				for i := range entries {
					matchEntry(&entries[i])
				}
			} else {
				// Single-pass SIMD sweep over NUL-delimited arena with galloping entry lookup.
				arena := idx.arena
				cur := 0
				for pos := 0; pos < len(arena); {
					rel := strings.Index(arena[pos:], needle)
					if rel < 0 {
						break
					}
					hit := pos + rel
					i := cur
					if i+8 < len(entries) && int(entries[i+8].end) <= hit {
						i = cur + sort.Search(len(entries)-cur, func(k int) bool {
							return int(entries[cur+k].end) > hit
						})
					} else {
						for i < len(entries) && int(entries[i].end) <= hit {
							i++
						}
					}
					if i >= len(entries) {
						break
					}
					e := &entries[i]
					pos = int(e.end) + 1
					cur = i + 1
					if hit >= int(e.off) {
						matchEntry(e)
					}
				}
			}
			if total == 0 {
				res = SearchResult{Total: 0, Items: []model.Station{}}
				return nil
			}
			if canDirect {
				if offset >= total {
					res = SearchResult{Total: total, Items: []model.Station{}}
					return nil
				}
				if req.Sort == "random" {
					pageIDs = sampleDistinctRowIDs(matchedIDs, min(limit, total-offset))
				}
				items, err := fetchStationsByRowIDs(ctx, tx, pageIDs, "")
				if err != nil {
					return err
				}
				res = SearchResult{Total: total, Items: items}
				return nil
			}
			if len(matchedIDs) <= ftsSparseCap {
				sparseRowIDs = matchedIDs
			} else if req.Language == "" && req.Tag == "" {
				knownTotal = total
			}
		} else if needle != "" && canUseFTSQuery(needle) {
			ids, err := queryInt64Slice(ctx, tx, 64,
				"SELECT rowid FROM stations_fts WHERE stations_fts MATCH ? LIMIT ?",
				ftsPhraseQuery(needle), ftsSparseCap+1)
			if err != nil {
				return err
			}
			if len(ids) == 0 {
				res = SearchResult{Total: 0, Items: []model.Station{}}
				return nil
			}
			if len(ids) <= ftsSparseCap {
				sparseRowIDs = ids
			}
		}

		from := searchFrom(req.Source)
		where, args := searchWhereWithRowIDs(req, sparseRowIDs)

		// Filtered random browse: collect matching rowids without loading JSON or
		// sorting in a temp B-tree, then fetch only the sampled k rows by PK.
		if req.Sort == "random" && req.Source != "history" {
			ids, err := queryInt64Slice(ctx, tx, 256, "SELECT stations.rowid "+from+" "+where, args...)
			if err != nil {
				return err
			}
			total := len(ids)
			if total == 0 || offset >= total {
				res = SearchResult{Total: total, Items: []model.Station{}}
				return nil
			}
			items, err := fetchStationsByRowIDs(ctx, tx, sampleDistinctRowIDs(ids, min(limit, total-offset)), "")
			if err != nil {
				return err
			}
			res = SearchResult{Total: total, Items: items}
			return nil
		}

		order := searchOrder(req)

		// When candidate rowids are bounded and offset == 0, fetch COUNT(*) OVER() in one pass.
		if len(sparseRowIDs) > 0 && offset == 0 {
			query := "SELECT COUNT(*) OVER(), stations.json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), stations.active " +
				from + " " + where + " " + order + " LIMIT ?"
			rows, err := tx.QueryContext(ctx, query, append(args, limit)...)
			if err != nil {
				return err
			}
			defer rows.Close()
			total := 0
			items := make([]model.Station, 0, min(limit, len(sparseRowIDs)))
			for rows.Next() {
				var raw string
				var fav, active int
				if err := rows.Scan(&total, &raw, &fav, &active); err != nil {
					return err
				}
				if st, ok := decodeStation(raw, fav, active); ok {
					items = append(items, st)
				}
			}
			res = SearchResult{Total: total, Items: items}
			return rows.Err()
		}

		total := knownTotal
		if total < 0 {
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) "+from+" "+where, args...).Scan(&total); err != nil {
				return err
			}
		}
		if total == 0 || offset >= total {
			res = SearchResult{Total: total, Items: []model.Station{}}
			return nil
		}

		query := "SELECT stations.json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), stations.active " +
			from + " " + where + " " + order + " LIMIT ? OFFSET ?"
		rows, err := tx.QueryContext(ctx, query, append(args, limit, offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()

		items := make([]model.Station, 0, min(limit, total-offset))
		for rows.Next() {
			st, ok, err := scanStation(rows)
			if err != nil {
				return err
			}
			if ok {
				items = append(items, st)
			}
		}
		res = SearchResult{Total: total, Items: items}
		return rows.Err()
	})
	return res, err
}

// sampleDistinctRowIDs draws k uniform distinct elements from src without mutating src.
func sampleDistinctRowIDs(src []int64, k int) []int64 {
	n := len(src)
	if k >= n {
		out := make([]int64, n)
		copy(out, src)
		rand.Shuffle(n, func(i, j int) { out[i], out[j] = out[j], out[i] })
		return out
	}
	out := make([]int64, k)
	if k <= 4 {
		for i := range k {
			for {
				v := src[rand.IntN(n)]
				dup := false
				for j := range i {
					if out[j] == v {
						dup = true
						break
					}
				}
				if !dup {
					out[i] = v
					break
				}
			}
		}
		return out
	}
	// Sparse Fisher-Yates using a small swap map: O(k) time & memory, strictly uniform.
	swaps := make(map[int]int, k*2)
	get := func(i int) int {
		if v, ok := swaps[i]; ok {
			return v
		}
		return i
	}
	for i := range k {
		j := i + rand.IntN(n-i)
		vi, vj := get(i), get(j)
		out[i] = src[vj]
		swaps[j] = vi
	}
	return out
}

func inPlaceholders[T any](vals []T) (string, []any) {
	args := make([]any, len(vals))
	for i, v := range vals {
		args[i] = v
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(vals)), ","), args
}

func searchFrom(source string) string {
	if source == "history" {
		return "FROM stations JOIN (SELECT uuid, MAX(played_at) AS last_played, MAX(id) AS last_id FROM history GROUP BY uuid) h ON h.uuid = stations.uuid"
	}
	return "FROM stations"
}

func searchWhere(req SearchRequest) (string, []any) {
	return searchWhereWithRowIDs(req, nil)
}

func searchWhereWithRowIDs(req SearchRequest, rowIDs []int64) (string, []any) {
	var conds []string
	var args []any

	if len(rowIDs) > 0 {
		placeholders, ridArgs := inPlaceholders(rowIDs)
		conds = append(conds, "stations.rowid IN ("+placeholders+")")
		args = append(args, ridArgs...)
		// Unary + disables active/source_id indexes so SQLite drives from PK rowid IN (...).
		switch req.Source {
		case "favorites":
			conds = append(conds, "stations.uuid IN (SELECT uuid FROM favorites)")
		case "history":
		case "custom":
			conds = append(conds, "+stations.active = 1 AND stations.custom = 1 AND +stations.source_id = ''")
		case "subscriptions":
			conds = append(conds, "+stations.active = 1 AND +stations.source_id <> ''")
		default:
			conds = append(conds, "+stations.active = 1 AND +stations.source_id = ''")
		}
	} else if req.Source != "history" {
		conds = append(conds, sourceCondition(req.Source))
	}
	if req.Source == "subscriptions" && strings.TrimSpace(req.SourceID) != "" {
		col := "stations.source_id = ?"
		if len(rowIDs) > 0 {
			col = "+" + col
		}
		conds = append(conds, col)
		args = append(args, strings.TrimSpace(req.SourceID))
	}
	if req.Query != "" {
		if needle := strings.ToLower(strings.TrimSpace(req.Query)); needle != "" {
			conds = append(conds, "instr(stations.search, ?) > 0")
			args = append(args, needle)
		}
	}
	if req.Country != "" {
		conds = append(conds, "stations.country = ?")
		args = append(args, strings.ToUpper(req.Country))
	}
	if req.Language != "" {
		conds = append(conds, "stations.uuid IN (SELECT uuid FROM ("+facetRows("station_lang", "lang", req.Source)+") WHERE lang = ?)")
		args = append(args, strings.ToLower(req.Language))
	}
	if req.Tag != "" {
		conds = append(conds, "stations.uuid IN (SELECT uuid FROM ("+facetRows("station_tag", "tag", req.Source)+") WHERE tag = ?)")
		args = append(args, strings.ToLower(req.Tag))
	}
	if req.MinBitrate > 0 {
		conds = append(conds, "stations.bitrate >= ?")
		args = append(args, req.MinBitrate)
	}
	if len(conds) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// Results and facet counts use the same source boundary.
func sourceCondition(source string) string {
	switch source {
	case "favorites":
		return "stations.uuid IN (SELECT uuid FROM favorites)"
	case "history":
		return "stations.uuid IN (SELECT uuid FROM history)"
	case "custom":
		return "stations.active = 1 AND stations.custom = 1 AND stations.source_id = ''"
	case "subscriptions":
		return "stations.active = 1 AND stations.source_id <> ''"
	default:
		return "stations.active = 1 AND stations.source_id = ''"
	}
}

func searchOrder(req SearchRequest) string {
	if req.Source == "history" {
		return "ORDER BY h.last_played DESC, h.last_id DESC"
	}
	if req.Source == "subscriptions" && (req.Sort == "" || req.Sort == "popularity") {
		return "ORDER BY stations.source_id ASC, stations.source_order ASC, stations.name COLLATE NOCASE"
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

// prefixUpperBound returns the smallest string strictly greater than every
// string with prefix p under SQLite BINARY byte ordering, or ("", false) when
// p consists exclusively of 0xFF bytes.
func prefixUpperBound(p string) (string, bool) {
	b := []byte(p)
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] < 0xFF {
			b[i]++
			return string(b[:i+1]), true
		}
	}
	return "", false
}

// prefixRangeSQL returns a BINARY-index-friendly prefix predicate equivalent
// to HasPrefix(column, p).
func prefixRangeSQL(column, p string) (string, []any) {
	if hi, ok := prefixUpperBound(p); ok {
		return "(" + column + " >= ? AND " + column + " < ?)", []any{p, hi}
	}
	return "(" + column + " >= ?)", []any{p}
}

// GetStation returns one station by uuid.
func (s *Store) GetStation(uuid string) (model.Station, bool, error) {
	st, ok, err := scanStation(s.db.QueryRow(
		"SELECT json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), active FROM stations WHERE uuid = ?",
		uuid))
	if errors.Is(err, sql.ErrNoRows) {
		return model.Station{}, false, nil
	}
	if err != nil {
		return model.Station{}, false, err
	}
	if !ok {
		return model.Station{}, false, errors.New("store: corrupted station JSON")
	}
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
	// A delayed GUI write must not recreate a favorite after custom removal.
	res, err := s.db.Exec("INSERT INTO favorites(uuid, created_at) SELECT uuid, ?2 FROM stations WHERE uuid = ?1 ON CONFLICT(uuid) DO NOTHING", uuid, time.Now().Unix())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	if exists, err := s.IsFavorite(uuid); err != nil || exists {
		return err
	}
	return errors.New("store: station not found")
}

// RemoveFavorite unmarks a station.
func (s *Store) RemoveFavorite(uuid string) error {
	_, err := s.db.Exec("DELETE FROM favorites WHERE uuid = ?", uuid)
	return err
}

// ---- history ----

func trimHistoryTx(tx *sql.Tx, table string, keep int) error {
	var cutPlayed any
	var cutID int64
	err := tx.QueryRow("SELECT played_at, id FROM "+table+" ORDER BY played_at DESC, id DESC LIMIT 1 OFFSET ?", keep).Scan(&cutPlayed, &cutID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec("DELETE FROM "+table+" WHERE played_at < ? OR (played_at = ? AND id <= ?)", cutPlayed, cutPlayed, cutID)
	return err
}

// AddPlay records a play and trims history to the most recent 1000 rows atomically.
func (s *Store) AddPlay(uuid string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO history(uuid, played_at) SELECT uuid, ?2 FROM stations WHERE uuid = ?1", uuid, time.Now().Unix()); err != nil {
			return err
		}
		return trimHistoryTx(tx, "history", 1000)
	})
}

// ClearHistory removes listening records without changing stations or favorites.
func (s *Store) ClearHistory() error {
	_, err := s.DeleteHistory(nil)
	return err
}

// RemoveHistory removes every listening record for one station.
func (s *Store) RemoveHistory(uuid string) error {
	_, err := s.DeleteHistory(&uuid)
	return err
}

// DeleteHistory counts individual plays, optionally restricted to a station.
func (s *Store) DeleteHistory(uuid *string) (int64, error) {
	query := "DELETE FROM history"
	var args []any
	if uuid != nil {
		query += " WHERE uuid = ?"
		args = append(args, *uuid)
	}
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---- custom stations ----

// upsertSingleStationTx writes a single station along with its FTS5 and facet rows.
func upsertSingleStationTx(tx *sql.Tx, st model.Station, custom bool) error {
	var oldRowID int64
	var oldSearch string
	hadOld := tx.QueryRow("SELECT rowid, search FROM stations WHERE uuid = ?", st.StationUUID).Scan(&oldRowID, &oldSearch) == nil

	searchText := st.SearchText()
	if _, err := tx.Exec(
		"INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, json) "+
			"VALUES(?,?,?,?,?,?,?,?,?,1,?) ON CONFLICT(uuid) DO UPDATE SET name=excluded.name, search=excluded.search, "+
			"country=excluded.country, countryname=excluded.countryname, bitrate=excluded.bitrate, votes=excluded.votes, "+
			"clickcount=excluded.clickcount, custom=excluded.custom, json=excluded.json, active=1",
		st.StationUUID, st.Name, searchText, strings.ToUpper(st.CountryCode), strings.ToLower(st.Country),
		st.Bitrate, st.Votes, st.ClickCount, boolToInt(custom), stationJSON(st),
	); err != nil {
		return err
	}
	ctx := context.Background()
	if err := applyFTSChangesTx(ctx, tx, []ftsChange{{
		uuid: st.StationUUID, oldRowID: oldRowID, oldSearch: oldSearch, newSearch: searchText, hadOld: hadOld,
	}}, false); err != nil {
		return err
	}
	if err := deleteStationFacetsTx(ctx, tx, []string{st.StationUUID}); err != nil {
		return err
	}
	return insertStationFacetsByIdx(ctx, tx, []model.Station{st}, []int{0})
}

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
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		return upsertSingleStationTx(tx, *st, true)
	})
}

// UpsertCatalogStation inserts or updates a single non-custom directory station
// (e.g. fetched by UUID via a deep link). The next full catalog sync reconciles it.
func (s *Store) UpsertCatalogStation(st model.Station) error {
	if !model.ValidUUID(st.StationUUID) || strings.TrimSpace(st.Name) == "" {
		return errors.New("store: invalid catalog station")
	}
	st.Custom = false
	st.Inactive = false
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		return upsertSingleStationTx(tx, st, false)
	})
}

// FindStationByStreamURL finds an existing active catalog or custom station whose
// primary or resolved stream URL matches rawURL, preventing duplicates when
// importing a shared custom-station deep link.
func (s *Store) FindStationByStreamURL(rawURL string) (model.Station, bool, error) {
	needle := strings.TrimSpace(rawURL)
	if needle == "" {
		return model.Station{}, false, nil
	}
	st, ok, err := scanStation(s.db.QueryRow(
		"SELECT stations.json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), stations.active "+
			"FROM (SELECT rowid FROM stations WHERE active = 1 AND json_extract(json, '$.url') = ? "+
			"UNION SELECT rowid FROM stations WHERE active = 1 AND json_extract(json, '$.url_resolved') = ?) m "+
			"JOIN stations ON stations.rowid = m.rowid "+
			"ORDER BY (stations.source_id <> '') ASC, stations.custom ASC, stations.uuid ASC LIMIT 1",
		needle, needle,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return model.Station{}, false, nil
	}
	if err != nil {
		return model.Station{}, false, err
	}
	if !ok {
		return model.Station{}, false, errors.New("store: corrupted station JSON")
	}
	return st, true, nil
}

var ErrCustomStationNotFound = errors.New("store: custom station not found")

// RemoveCustomStation deletes a user-defined station. Catalog stations
// cannot be removed this way.
func (s *Store) RemoveCustomStation(uuid string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		var rowID int64
		var oldSearch string
		err := tx.QueryRow("SELECT rowid, search FROM stations WHERE uuid = ? AND custom = 1 AND source_id = ''", uuid).Scan(&rowID, &oldSearch)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrCustomStationNotFound
		}
		if err != nil {
			return err
		}
		res, err := tx.Exec("DELETE FROM stations WHERE uuid = ? AND custom = 1 AND source_id = ''", uuid)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrCustomStationNotFound
		}
		if _, err := tx.Exec("INSERT INTO stations_fts(stations_fts, rowid, search) VALUES('delete', ?, ?)", rowID, oldSearch); err != nil {
			return err
		}
		for _, table := range []string{"station_lang", "station_tag", "favorites", "history"} {
			if _, err := tx.Exec("DELETE FROM "+table+" WHERE uuid = ?", uuid); err != nil {
				return err
			}
		}
		_, err = tx.Exec("DELETE FROM meta WHERE key='pref_last_station' AND value=?", uuid)
		return err
	})
}

// ---- facets ----

// Countries lists country facets (value = ISO code) with station counts.
// Prefixes match codes, catalog names, or Simplified Chinese names and aliases.
func (s *Store) Countries(prefix, source string, limit int) ([]Facet, error) {
	return s.CountriesContext(context.Background(), prefix, source, limit)
}

// CountriesContext lists country facets and stops when ctx is canceled.
func (s *Store) CountriesContext(ctx context.Context, prefix, source string, limit int) ([]Facet, error) {
	return s.CountriesPage(ctx, prefix, source, limit, 0)
}

func (s *Store) CountriesPage(ctx context.Context, prefix, source string, limit, offset int) ([]Facet, error) {
	if source == "" || source == "all" {
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()

		// Keep distinct names for a code separate until after prefix filtering.
		pairs, err := s.countries.get(ctx, tx, func() ([]Facet, error) {
			return scanFacets(tx.QueryContext(ctx, `SELECT country, countryname, COUNT(*) FROM stations
				WHERE active = 1 AND source_id = '' AND country <> '' GROUP BY country, countryname ORDER BY country, countryname`))
		})
		if err != nil {
			return nil, err
		}
		p := strings.TrimSpace(prefix)
		code, name := strings.ToUpper(p), strings.ToLower(p)
		var codes []string
		if hasNonASCII(p) {
			codes = chineseCountryPrefixCodes(p)
		}
		out := make([]Facet, 0, len(pairs))
		for _, f := range pairs {
			if !strings.HasPrefix(f.Value, code) && !strings.HasPrefix(f.Label, name) && !slices.Contains(codes, f.Value) {
				continue
			}
			if n := len(out); n > 0 && out[n-1].Value == f.Value {
				out[n-1].Count += f.Count
				out[n-1].Label = f.Label // last matching name is MAX(countryname)
			} else {
				f.LabelZh = chineseCountryNames[f.Value]
				out = append(out, f)
			}
		}
		slices.SortStableFunc(out, func(a, b Facet) int { return cmp.Compare(b.Count, a.Count) })
		if limit <= 0 || limit > 1000 {
			limit = 300
		}
		offset = min(max(offset, 0), len(out))
		return out[offset:min(offset+limit, len(out))], nil
	}

	q := "SELECT country, MAX(countryname), COUNT(*) n FROM stations WHERE " + sourceCondition(source) + " AND country <> ''"
	args := []any{}
	if p := strings.TrimSpace(prefix); p != "" {
		codeCond, codeArgs := prefixRangeSQL("country", strings.ToUpper(p))
		nameCond, nameArgs := prefixRangeSQL("countryname", strings.ToLower(p))
		q += " AND (" + codeCond + " OR " + nameCond
		args = append(args, codeArgs...)
		args = append(args, nameArgs...)
		codes := chineseCountryPrefixCodes(p)
		if len(codes) > 0 {
			ph, phArgs := inPlaceholders(codes)
			q += " OR country IN (" + ph + ")"
			args = append(args, phArgs...)
		}
		q += ")"
	}
	facets, err := s.queryFacets(ctx, q+" GROUP BY country ORDER BY n DESC, country", limit, offset, args)
	for i := range facets {
		facets[i].LabelZh = chineseCountryNames[facets[i].Value]
	}
	return facets, err
}

func hasNonASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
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
	return s.LanguagesPage(ctx, prefix, source, limit, 0)
}

func (s *Store) LanguagesPage(ctx context.Context, prefix, source string, limit, offset int) ([]Facet, error) {
	return s.tokenFacets(ctx, "station_lang", "lang", prefix, source, limit, offset)
}

// Tags lists tag facets from the tag junction table.
func (s *Store) Tags(prefix, source string, limit int) ([]Facet, error) {
	return s.TagsContext(context.Background(), prefix, source, limit)
}

// TagsContext lists tag facets and stops when ctx is canceled.
func (s *Store) TagsContext(ctx context.Context, prefix, source string, limit int) ([]Facet, error) {
	return s.TagsPage(ctx, prefix, source, limit, 0)
}

func (s *Store) TagsPage(ctx context.Context, prefix, source string, limit, offset int) ([]Facet, error) {
	return s.tokenFacets(ctx, "station_tag", "tag", prefix, source, limit, offset)
}

func (s *Store) tokenFacets(ctx context.Context, table, column, prefix, source string, limit, offset int) ([]Facet, error) {
	if source == "" || source == "all" {
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()

		cache := &s.tags
		if column == "lang" {
			cache = &s.languages
		}
		idx, err := cache.get(ctx, tx, func() (tokenFacetIndex, error) {
			q := "SELECT t." + column + ", t." + column + ", COUNT(DISTINCT t.uuid) n FROM " + table + " t " +
				"JOIN stations s ON s.uuid = t.uuid " +
				"WHERE s.active = 1 AND s.source_id = '' AND t." + column + " <> '' " +
				"GROUP BY t." + column + " ORDER BY n DESC, t." + column
			facets, err := scanFacets(tx.QueryContext(ctx, q))
			return buildTokenFacetIndex(facets), err
		})
		if err != nil {
			return nil, err
		}
		return idx.query(prefix, limit, offset), nil
	}
	q := "SELECT " + column + ", " + column + ", COUNT(DISTINCT uuid) n FROM (" +
		facetRows(table, column, source) + ") WHERE " + column + " <> ''" +
		" AND uuid IN (SELECT uuid FROM stations WHERE " + sourceCondition(source) + ")"
	args := []any{}
	if p := strings.ToLower(strings.TrimSpace(prefix)); p != "" {
		cond, pArgs := prefixRangeSQL(column, p)
		q += " AND " + cond
		args = append(args, pArgs...)
	}
	return s.queryFacets(ctx, q+" GROUP BY "+column+" ORDER BY n DESC, "+column, limit, offset, args)
}

// Saved lists derive archived facets from their station records. Push the small
// source membership filter directly into the active-token branch so SQLite uses
// idx_station_<col>_uuid instead of scanning all 150k+ rows before UNION ALL.
func facetRows(table, column, source string) string {
	if source == "favorites" || source == "history" {
		return "SELECT uuid, " + column + " FROM " + table + " WHERE uuid IN (SELECT uuid FROM " + source + ")" +
			" UNION ALL SELECT stations.uuid, tokens.value FROM stations" +
			" CROSS JOIN json_each(station_facet_tokens(stations.json, '" + column + "')) AS tokens" +
			" WHERE stations.active = 0 AND stations.uuid IN (SELECT uuid FROM " + source + ")"
	}
	return "SELECT uuid, " + column + " FROM " + table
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

func (s *Store) queryFacets(ctx context.Context, query string, limit, offset int, args []any) ([]Facet, error) {
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	return scanFacets(s.db.QueryContext(ctx, query+" LIMIT ? OFFSET ?", append(args, limit, offset)...))
}

func scanFacets(rows *sql.Rows, err error) ([]Facet, error) {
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

// CatalogSize returns the number of active catalog (non-custom, non-subscribed) stations.
func (s *Store) CatalogSize() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM stations WHERE active = 1 AND custom = 0 AND source_id = ''").Scan(&n)
	return n, err
}

// ---- catalog publish ----

// PublishCatalog atomically replaces the catalog: non-custom stations are
// deactivated, the incoming set is upserted, and language/tag tokens are
// rebuilt. Favorites and history survive because rows are never deleted.
func (s *Store) PublishCatalog(stations []model.Station) error {
	return s.PublishCatalogContext(context.Background(), stations)
}

type existingStationState struct {
	rowID  int64
	active int
	search string
	raw    string
}

type facetPair struct {
	uuid  string
	token string
}

func hashCatalogStations(stations []model.Station) string {
	h := sha256.New()
	var buf [4096]byte
	pos := 0
	flush := func() {
		if pos > 0 {
			h.Write(buf[:pos])
			pos = 0
		}
	}
	writeU32 := func(v uint32) {
		if pos+4 > len(buf) {
			flush()
		}
		binary.LittleEndian.PutUint32(buf[pos:pos+4], v)
		pos += 4
	}
	writeU64 := func(v uint64) {
		if pos+8 > len(buf) {
			flush()
		}
		binary.LittleEndian.PutUint64(buf[pos:pos+8], v)
		pos += 8
	}
	writeStr := func(v string) {
		writeU32(uint32(len(v)))
		for len(v) > 0 {
			if pos == len(buf) {
				flush()
			}
			n := copy(buf[pos:], v)
			pos += n
			v = v[n:]
		}
	}
	seen := make(map[string]struct{}, len(stations))
	var count uint64
	for i := range stations {
		st := &stations[i]
		if _, dup := seen[st.StationUUID]; dup {
			continue
		}
		seen[st.StationUUID] = struct{}{}
		count++
		for _, f := range [13]string{
			st.StationUUID, st.Name, st.URL, st.URLResolved, st.Homepage, st.Favicon,
			st.Tags, st.Country, st.CountryCode, st.State, st.Language, st.LanguageCodes, st.Codec,
		} {
			writeStr(f)
		}
		for _, n := range [5]uint64{uint64(st.Bitrate), st.Votes, st.ClickCount, uint64(st.HLS), uint64(boolToInt(st.Custom))} {
			writeU64(n)
		}
	}
	writeU64(count)
	flush()
	return hex.EncodeToString(h.Sum(nil))
}

// PublishCatalogContext rolls back an interrupted publication.
func (s *Store) PublishCatalogContext(ctx context.Context, stations []model.Station) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// Fast no-op check BEFORE allocating the dedup map of 30k+ Station structs:
	// if incoming catalog matches the exact SHA-256 digest of the last committed
	// catalog AND no station/facet mutation occurred since (_station_rev == _catalog_rev),
	// skip reading & marshaling 30k+ rows.
	var digest string
	if len(stations) > 0 {
		digest = hashCatalogStations(stations)
		var unchanged bool
		err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM meta WHERE key = '_catalog_digest' AND value = ?
			  AND (SELECT value FROM meta WHERE key = '_catalog_rev') =
			      (SELECT value FROM meta WHERE key = '_station_rev')
		)`, digest).Scan(&unchanged)
		if err != nil {
			return err
		}
		if unchanged {
			return nil
		}
	}

	// Dedup by uuid using indices to avoid copying 30k+ Station structs by value.
	uniqIdx := make(map[string]int, len(stations))
	order := make([]int, 0, len(stations))
	for i := range stations {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := stations[i].StationUUID
		if _, dup := uniqIdx[id]; !dup {
			uniqIdx[id] = i
			order = append(order, i)
		}
	}

	return s.withTx(ctx, func(tx *sql.Tx) error {
		// Perform shrink check inside the write transaction to avoid TOCTOU races.
		var prev int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM stations WHERE active = 1 AND custom = 0 AND source_id = ''").Scan(&prev); err != nil {
			return err
		}
		if prev > 0 && len(uniqIdx) == 0 || prev > 1000 && len(uniqIdx) < prev*3/4 {
			return fmt.Errorf("%w: previous %d, incoming %d", ErrShrink, prev, len(uniqIdx))
		}

		existing, err := loadExistingStationsTx(ctx, tx, "custom = 0 AND source_id = ''", prev)
		if err != nil {
			return err
		}

		delisted := make([]string, 0)
		for id, old := range existing {
			if old.active != 0 {
				if _, ok := uniqIdx[id]; !ok {
					delisted = append(delisted, id)
				}
			}
		}

		diff, err := diffStationsForUpsert(ctx, stations, order, existing)
		if err != nil {
			return err
		}

		if err := withBulkStationRevTriggers(ctx, tx, len(diff.indices)+len(delisted) >= 100, func() error {
			if len(delisted) > 0 {
				if err := execBatchedIDs(ctx, tx, "UPDATE stations SET active = 0 WHERE custom = 0 AND source_id = '' AND uuid IN (", ")", delisted); err != nil {
					return err
				}
				if err := deleteStationFacetsTx(ctx, tx, delisted); err != nil {
					return err
				}
			}
			if len(diff.indices) == 0 {
				return nil
			}
			if err := batchUpsertStationsTx(ctx, tx, stations, diff.indices, diff.searches, diff.jsons, false); err != nil {
				return err
			}
			bulkRebuild := len(diff.indices) >= 2000 && len(diff.indices) >= len(order)/2
			if bulkRebuild {
				for _, q := range []string{
					"DROP INDEX IF EXISTS idx_station_lang_lang",
					"DROP INDEX IF EXISTS idx_station_lang_uuid",
					"DROP INDEX IF EXISTS idx_station_tag_tag",
					"DROP INDEX IF EXISTS idx_station_tag_uuid",
					"DELETE FROM station_lang WHERE uuid IN (SELECT uuid FROM stations WHERE custom = 0 AND source_id = '')",
					"DELETE FROM station_tag WHERE uuid IN (SELECT uuid FROM stations WHERE custom = 0 AND source_id = '')",
				} {
					if _, err := tx.ExecContext(ctx, q); err != nil {
						return err
					}
				}
				if err := insertStationFacetsByIdx(ctx, tx, stations, order); err != nil {
					return err
				}
				for _, q := range []string{
					"CREATE INDEX IF NOT EXISTS idx_station_lang_lang ON station_lang(lang, uuid)",
					"CREATE INDEX IF NOT EXISTS idx_station_lang_uuid ON station_lang(uuid)",
					"CREATE INDEX IF NOT EXISTS idx_station_tag_tag ON station_tag(tag, uuid)",
					"CREATE INDEX IF NOT EXISTS idx_station_tag_uuid ON station_tag(uuid)",
				} {
					if _, err := tx.ExecContext(ctx, q); err != nil {
						return err
					}
				}
				return nil
			}
			if err := deleteStationFacetsTx(ctx, tx, diff.facetRefreshIDs); err != nil {
				return err
			}
			return insertStationFacetsByIdx(ctx, tx, stations, diff.indices)
		}); err != nil {
			return err
		}

		if err := applyFTSChangesTx(ctx, tx, diff.ftsChanges, true); err != nil {
			return err
		}

		rev, err := stationRevision(ctx, tx)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO meta(key, value) VALUES('_catalog_digest', ?), ('_catalog_rev', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", digest, strconv.FormatInt(rev, 10))
		return err
	})
}

type stationBatchDiff struct {
	indices         []int
	searches        []string
	jsons           []string
	facetRefreshIDs []string
	ftsChanges      []ftsChange
}

func loadExistingStationsTx(ctx context.Context, tx *sql.Tx, where string, capHint int, args ...any) (map[string]existingStationState, error) {
	existing := make(map[string]existingStationState, capHint)
	rows, err := tx.QueryContext(ctx, "SELECT uuid, rowid, active, search, json FROM stations WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st existingStationState
		if err := rows.Scan(&id, &st.rowID, &st.active, &st.search, &st.raw); err != nil {
			return nil, err
		}
		existing[id] = st
	}
	return existing, rows.Err()
}

func diffStationsForUpsert(ctx context.Context, stations []model.Station, order []int, existing map[string]existingStationState) (stationBatchDiff, error) {
	var d stationBatchDiff
	for _, idx := range order {
		if err := ctx.Err(); err != nil {
			return stationBatchDiff{}, err
		}
		st := &stations[idx]
		id := st.StationUUID
		raw := stationJSON(*st)
		if old, ok := existing[id]; ok {
			if old.active == 1 && old.raw == raw {
				continue
			}
			search := st.SearchText()
			if old.search != search {
				d.ftsChanges = append(d.ftsChanges, ftsChange{
					uuid: id, oldRowID: old.rowID, oldSearch: old.search, newSearch: search, hadOld: true,
				})
			}
			d.facetRefreshIDs = append(d.facetRefreshIDs, id)
			d.indices = append(d.indices, idx)
			d.searches = append(d.searches, search)
			d.jsons = append(d.jsons, raw)
		} else {
			search := st.SearchText()
			d.ftsChanges = append(d.ftsChanges, ftsChange{uuid: id, newSearch: search})
			d.indices = append(d.indices, idx)
			d.searches = append(d.searches, search)
			d.jsons = append(d.jsons, raw)
		}
	}
	return d, nil
}

func deleteStationFacetsTx(ctx context.Context, tx *sql.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	for _, table := range [2]string{"station_lang", "station_tag"} {
		if err := execBatchedIDs(ctx, tx, "DELETE FROM "+table+" WHERE uuid IN (", ")", ids); err != nil {
			return err
		}
	}
	return nil
}

type ftsChange struct {
	uuid      string
	oldRowID  int64
	oldSearch string
	newSearch string
	hadOld    bool
}

func applyFTSChangesTx(ctx context.Context, tx *sql.Tx, changes []ftsChange, allowRebuild bool) error {
	if len(changes) == 0 {
		return nil
	}
	if allowRebuild && len(changes) > 500 {
		_, err := tx.ExecContext(ctx, "INSERT INTO stations_fts(stations_fts) VALUES('rebuild')")
		return err
	}
	rowIDs := make(map[string]int64, len(changes))
	const chunk = 500
	for start := 0; start < len(changes); start += chunk {
		sub := changes[start:min(start+chunk, len(changes))]
		args := make([]any, len(sub))
		for i, ch := range sub {
			args[i] = ch.uuid
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(sub)), ",")
		rows, err := tx.QueryContext(ctx, "SELECT uuid, rowid FROM stations WHERE uuid IN ("+ph+")", args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var rid int64
			if err := rows.Scan(&id, &rid); err != nil {
				rows.Close()
				return err
			}
			rowIDs[id] = rid
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}

	delStmt, err := tx.PrepareContext(ctx, "INSERT INTO stations_fts(stations_fts, rowid, search) VALUES('delete', ?, ?)")
	if err != nil {
		return err
	}
	defer delStmt.Close()
	insStmt, err := tx.PrepareContext(ctx, "INSERT INTO stations_fts(rowid, search) VALUES(?, ?)")
	if err != nil {
		return err
	}
	defer insStmt.Close()
	for _, ch := range changes {
		if ch.hadOld {
			if _, err := delStmt.ExecContext(ctx, ch.oldRowID, ch.oldSearch); err != nil {
				return err
			}
		}
		if _, err := insStmt.ExecContext(ctx, rowIDs[ch.uuid], ch.newSearch); err != nil {
			return err
		}
	}
	return nil
}

func insertStationFacetsByIdx(ctx context.Context, tx *sql.Tx, stations []model.Station, indices []int) error {
	langPairs := make([]facetPair, 0, len(indices)*2)
	tagPairs := make([]facetPair, 0, len(indices)*3)
	for _, idx := range indices {
		st := &stations[idx]
		for _, l := range st.Languages() {
			langPairs = append(langPairs, facetPair{uuid: st.StationUUID, token: l})
		}
		for _, tg := range st.TagList() {
			tagPairs = append(tagPairs, facetPair{uuid: st.StationUUID, token: tg})
		}
	}
	if err := batchInsertFacets(ctx, tx, "station_lang", "lang", langPairs); err != nil {
		return err
	}
	return batchInsertFacets(ctx, tx, "station_tag", "tag", tagPairs)
}

func batchUpsertStationsTx(ctx context.Context, tx *sql.Tx, stations []model.Station, indices []int, searches, jsons []string, withSource bool) error {
	cols, chunk := 9, 100
	prefix := "INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, json) VALUES "
	suffix := " ON CONFLICT(uuid) DO UPDATE SET name=excluded.name, search=excluded.search, country=excluded.country, countryname=excluded.countryname, bitrate=excluded.bitrate, votes=excluded.votes, clickcount=excluded.clickcount, json=excluded.json, active=1"
	rowTuple := "(?,?,?,?,?,?,?,?,0,1,?),"
	if withSource {
		cols, chunk = 11, 80
		prefix = "INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, source_id, source_order, json) VALUES "
		suffix = " ON CONFLICT(uuid) DO UPDATE SET name=excluded.name, search=excluded.search, country=excluded.country, countryname=excluded.countryname, bitrate=excluded.bitrate, votes=excluded.votes, clickcount=excluded.clickcount, custom=0, active=1, source_id=excluded.source_id, source_order=excluded.source_order, json=excluded.json"
		rowTuple = "(?,?,?,?,?,?,?,?,0,1,?,?,?),"
	}

	var fullStmt *sql.Stmt
	if len(indices) >= chunk {
		var err error
		fullStmt, err = tx.PrepareContext(ctx, prefix+strings.TrimSuffix(strings.Repeat(rowTuple, chunk), ",")+suffix)
		if err != nil {
			return err
		}
		defer fullStmt.Close()
	}
	args := make([]any, chunk*cols)
	for start := 0; start < len(indices); start += chunk {
		end := min(start+chunk, len(indices))
		n := end - start
		dst := args[:n*cols]
		for i := start; i < end; i++ {
			st := &stations[indices[i]]
			b := (i - start) * cols
			dst[b] = st.StationUUID
			dst[b+1] = st.Name
			dst[b+2] = searches[i]
			dst[b+3] = strings.ToUpper(st.CountryCode)
			dst[b+4] = strings.ToLower(st.Country)
			dst[b+5] = st.Bitrate
			dst[b+6] = st.Votes
			dst[b+7] = st.ClickCount
			if withSource {
				dst[b+8] = st.SourceID
				dst[b+9] = st.SourceOrder
				dst[b+10] = jsons[i]
			} else {
				dst[b+8] = jsons[i]
			}
		}
		var err error
		if n == chunk {
			_, err = fullStmt.ExecContext(ctx, dst...)
		} else {
			_, err = tx.ExecContext(ctx, prefix+strings.TrimSuffix(strings.Repeat(rowTuple, n), ",")+suffix, dst...)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func execBatchedIDs(ctx context.Context, tx *sql.Tx, prefix, suffix string, ids []string) error {
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		ph, args := inPlaceholders(ids[start:min(start+chunk, len(ids))])
		if _, err := tx.ExecContext(ctx, prefix+ph+suffix, args...); err != nil {
			return err
		}
	}
	return nil
}

func batchInsertFacets(ctx context.Context, tx *sql.Tx, table, column string, pairs []facetPair) error {
	if len(pairs) == 0 {
		return nil
	}
	const chunk = 400
	prefix := "INSERT INTO " + table + "(uuid, " + column + ") VALUES "
	var fullStmt *sql.Stmt
	if len(pairs) >= chunk {
		var err error
		fullStmt, err = tx.PrepareContext(ctx, prefix+strings.TrimSuffix(strings.Repeat("(?,?),", chunk), ","))
		if err != nil {
			return err
		}
		defer fullStmt.Close()
	}
	args := make([]any, chunk*2)
	for start := 0; start < len(pairs); start += chunk {
		batch := pairs[start:min(start+chunk, len(pairs))]
		dst := args[:len(batch)*2]
		for i, p := range batch {
			dst[i*2], dst[i*2+1] = p.uuid, p.token
		}
		var err error
		if len(batch) == chunk {
			_, err = fullStmt.ExecContext(ctx, dst...)
		} else {
			_, err = tx.ExecContext(ctx, prefix+strings.TrimSuffix(strings.Repeat("(?,?),", len(batch)), ","), dst...)
		}
		if err != nil {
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
