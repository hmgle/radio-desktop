package store

import (
	"bufio"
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

const currentSchemaVersion = 8

var (
	ErrShrink                = errors.New("store: catalog shrank below 75% of its previous size")
	ErrCustomStationNotFound = errors.New("store: custom station not found")
	sourceConditionMap       = map[string]string{
		"favorites":     "stations.uuid IN (SELECT uuid FROM favorites)",
		"history":       "stations.uuid IN (SELECT uuid FROM history)",
		"custom":        "stations.active = 1 AND stations.custom = 1 AND stations.source_id = ''",
		"subscriptions": "stations.active = 1 AND stations.source_id <> ''",
	}
	searchOrderMap = map[string]string{
		"votes":   "ORDER BY votes DESC, name COLLATE NOCASE",
		"name":    "ORDER BY name COLLATE NOCASE",
		"bitrate": "ORDER BY bitrate DESC, clickcount DESC",
		"random":  "ORDER BY RANDOM()",
	}
	chineseCountryAliases       = map[string]string{"HK": "香港", "MO": "澳门"}
	createStationRevTriggersSQL = stationRevTriggersSQL(true)
	dropStationRevTriggersSQL   = stationRevTriggersSQL(false)
)

type Facet struct {
	Value   string `json:"value"`
	Label   string `json:"label"`
	LabelZh string `json:"labelZh,omitempty"`
	Count   int    `json:"count"`
}
type SearchRequest struct {
	Query      string `json:"query"`
	Country    string `json:"country"`
	Language   string `json:"language"`
	Tag        string `json:"tag"`
	MinBitrate uint32 `json:"minBitrate"`
	Sort       string `json:"sort"`
	Source     string `json:"source"`
	SourceID   string `json:"sourceId,omitempty"`
	Limit      int    `json:"limit"`
	Offset     int    `json:"offset"`
}
type SearchResult struct {
	Total int             `json:"total"`
	Items []model.Station `json:"items"`
}

const (
	schemaV1 = `CREATE TABLE IF NOT EXISTS stations (uuid TEXT PRIMARY KEY, name TEXT NOT NULL, search TEXT NOT NULL DEFAULT '', country TEXT NOT NULL DEFAULT '', countryname TEXT NOT NULL DEFAULT '', bitrate INTEGER NOT NULL DEFAULT 0, votes INTEGER NOT NULL DEFAULT 0, clickcount INTEGER NOT NULL DEFAULT 0, custom INTEGER NOT NULL DEFAULT 0, active INTEGER NOT NULL DEFAULT 1, json TEXT NOT NULL);
DROP INDEX IF EXISTS idx_stations_active_pop; DROP INDEX IF EXISTS idx_stations_active_name;
CREATE INDEX IF NOT EXISTS idx_stations_popularity ON stations(active, clickcount DESC, votes DESC, name COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_stations_name ON stations(active, name COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_stations_active_bitrate ON stations(active, custom, bitrate DESC);
CREATE INDEX IF NOT EXISTS idx_stations_country ON stations(country);
CREATE TABLE IF NOT EXISTS station_lang (uuid TEXT NOT NULL, lang TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_station_lang_lang ON station_lang(lang, uuid); CREATE INDEX IF NOT EXISTS idx_station_lang_uuid ON station_lang(uuid);
CREATE TABLE IF NOT EXISTS station_tag (uuid TEXT NOT NULL, tag TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_station_tag_tag ON station_tag(tag, uuid); CREATE INDEX IF NOT EXISTS idx_station_tag_uuid ON station_tag(uuid);
CREATE TABLE IF NOT EXISTS favorites (uuid TEXT PRIMARY KEY, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS history (id INTEGER PRIMARY KEY AUTOINCREMENT, uuid TEXT NOT NULL, played_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS idx_history_played ON history(played_at DESC); CREATE INDEX IF NOT EXISTS idx_history_uuid_played ON history(uuid, played_at DESC, id DESC);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);`
	schemaV3 = `CREATE INDEX IF NOT EXISTS idx_stations_votes ON stations(active, votes DESC, name COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_stations_bitrate ON stations(active, bitrate DESC, clickcount DESC);
CREATE TABLE IF NOT EXISTS podcast_feeds (id TEXT PRIMARY KEY, url TEXT NOT NULL UNIQUE, subscribed INTEGER NOT NULL DEFAULT 1, json TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS podcast_aliases (url TEXT PRIMARY KEY, feed_id TEXT NOT NULL); CREATE INDEX IF NOT EXISTS idx_podcast_aliases_feed ON podcast_aliases(feed_id);
CREATE TABLE IF NOT EXISTS podcast_episodes (id TEXT PRIMARY KEY, feed_id TEXT NOT NULL, identity TEXT NOT NULL, title_lower TEXT NOT NULL DEFAULT '', published TEXT NOT NULL DEFAULT '', source_order INTEGER NOT NULL DEFAULT 0, json TEXT NOT NULL, UNIQUE(feed_id, identity));
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_feed_order ON podcast_episodes(feed_id, published DESC, source_order ASC, id ASC);
CREATE TABLE IF NOT EXISTS podcast_progress (episode_id TEXT PRIMARY KEY, position_ms INTEGER NOT NULL DEFAULT 0, duration_ms INTEGER NOT NULL DEFAULT 0, completed INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_podcast_progress_continue ON podcast_progress(completed, updated_at DESC);
CREATE TABLE IF NOT EXISTS podcast_history (id INTEGER PRIMARY KEY AUTOINCREMENT, episode_id TEXT NOT NULL, played_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_podcast_history_episode ON podcast_history(episode_id, played_at DESC);
CREATE TABLE IF NOT EXISTS podcast_downloads (episode_id TEXT PRIMARY KEY, state TEXT NOT NULL, enqueued_at TEXT NOT NULL DEFAULT '', json TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_podcast_downloads_state ON podcast_downloads(state, enqueued_at);
CREATE TABLE IF NOT EXISTS podcast_queue (episode_id TEXT PRIMARY KEY, position INTEGER NOT NULL); CREATE INDEX IF NOT EXISTS idx_podcast_queue_pos ON podcast_queue(position);
CREATE TABLE IF NOT EXISTS podcast_saved (episode_id TEXT PRIMARY KEY, saved_at TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS podcast_inbox (episode_id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS podcast_bookmarks (id TEXT PRIMARY KEY, episode_id TEXT NOT NULL, position_ms INTEGER NOT NULL, note TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS idx_podcast_bookmarks_ep ON podcast_bookmarks(episode_id, position_ms, id);`
	schemaV4 = `CREATE INDEX IF NOT EXISTS idx_stations_active_country ON stations(active, country, countryname);
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_published ON podcast_episodes(published DESC, source_order ASC, id ASC);
CREATE VIRTUAL TABLE IF NOT EXISTS stations_fts USING fts5(search, content='stations', content_rowid='rowid', tokenize='trigram case_sensitive 1');`
	schemaV8 = `CREATE INDEX IF NOT EXISTS idx_stations_popularity_catalog ON stations(clickcount DESC, votes DESC, name COLLATE NOCASE) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_name_catalog ON stations(name COLLATE NOCASE) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_votes_catalog ON stations(votes DESC, name COLLATE NOCASE) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_bitrate_catalog ON stations(bitrate DESC, clickcount DESC) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_country_catalog ON stations(country, countryname) WHERE active = 1 AND source_id = '';
CREATE INDEX IF NOT EXISTS idx_stations_custom_bitrate_catalog ON stations(custom, bitrate DESC) WHERE active = 1 AND source_id = '';
CREATE VIRTUAL TABLE IF NOT EXISTS podcast_episodes_fts USING fts5(title_lower, content='podcast_episodes', content_rowid='rowid', tokenize='trigram case_sensitive 1');
CREATE TRIGGER IF NOT EXISTS trg_podcast_episodes_fts_ai AFTER INSERT ON podcast_episodes BEGIN INSERT INTO podcast_episodes_fts(rowid, title_lower) VALUES (new.rowid, new.title_lower); END;
CREATE TRIGGER IF NOT EXISTS trg_podcast_episodes_fts_ad AFTER DELETE ON podcast_episodes BEGIN INSERT INTO podcast_episodes_fts(podcast_episodes_fts, rowid, title_lower) VALUES ('delete', old.rowid, old.title_lower); END;
CREATE TRIGGER IF NOT EXISTS trg_podcast_episodes_fts_au AFTER UPDATE OF title_lower ON podcast_episodes BEGIN INSERT INTO podcast_episodes_fts(podcast_episodes_fts, rowid, title_lower) VALUES ('delete', old.rowid, old.title_lower); INSERT INTO podcast_episodes_fts(rowid, title_lower) VALUES (new.rowid, new.title_lower); END;`
	perfIndexesSQL = `CREATE INDEX IF NOT EXISTS idx_stations_url ON stations(json_extract(json, '$.url')) WHERE active = 1;
CREATE INDEX IF NOT EXISTS idx_stations_url_resolved ON stations(json_extract(json, '$.url_resolved')) WHERE active = 1;
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_feed_title ON podcast_episodes(feed_id, title_lower, id);
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_identity ON podcast_episodes(identity);
CREATE INDEX IF NOT EXISTS idx_podcast_episodes_url ON podcast_episodes(enclosure_url);
CREATE INDEX IF NOT EXISTS idx_podcast_history_played ON podcast_history(played_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_podcast_downloads_complete ON podcast_downloads(episode_id) WHERE state = 'complete';`
	dropCatalogFacetsSQL = `DROP INDEX IF EXISTS idx_station_lang_lang; DROP INDEX IF EXISTS idx_station_lang_uuid;
DROP INDEX IF EXISTS idx_station_tag_tag; DROP INDEX IF EXISTS idx_station_tag_uuid;
DELETE FROM station_lang WHERE uuid IN (SELECT uuid FROM stations WHERE custom = 0 AND source_id = '');
DELETE FROM station_tag WHERE uuid IN (SELECT uuid FROM stations WHERE custom = 0 AND source_id = '');`
	createCatalogFacetIdxSQL = `CREATE INDEX IF NOT EXISTS idx_station_lang_lang ON station_lang(lang, uuid);
CREATE INDEX IF NOT EXISTS idx_station_lang_uuid ON station_lang(uuid);
CREATE INDEX IF NOT EXISTS idx_station_tag_tag ON station_tag(tag, uuid);
CREATE INDEX IF NOT EXISTS idx_station_tag_uuid ON station_tag(uuid);`
	ftsSparseCap         = 500
	searchEntryCustomBit = 1 << 15
	bumpStationRevSQL    = `INSERT INTO meta(key, value) VALUES('_station_rev', '1') ON CONFLICT(key) DO UPDATE SET value = CAST(CAST(meta.value AS INTEGER) + 1 AS TEXT)`
)

type sqlScanner interface{ Scan(...any) error }
type sqlQuerier interface {
	QueryRow(string, ...any) *sql.Row
	Query(string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}
type sqlRunner struct {
	ctx context.Context
	q   sqlQuerier
	err error
}

func (r *sqlRunner) exec(q string, args ...any) {
	if r.err == nil {
		_, r.err = r.q.ExecContext(r.ctx, q, args...)
	}
}
func (r *sqlRunner) do(fn func() error) {
	if r.err == nil {
		r.err = fn()
	}
}
func withTxVal[T any](s *Store, ctx context.Context, readOnly bool, fn func(*sql.Tx) (T, error)) (T, error) {
	var zero, res T
	var opts *sql.TxOptions
	if readOnly {
		opts = &sql.TxOptions{ReadOnly: true}
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	if res, err = fn(tx); err != nil {
		return zero, err
	}
	if !readOnly {
		if err = tx.Commit(); err != nil {
			return zero, err
		}
	}
	return res, nil
}
func (s *Store) withTx(ctx context.Context, fn func(*sql.Tx) error) error {
	_, err := withTxVal(s, ctx, false, func(tx *sql.Tx) (struct{}, error) { return struct{}{}, fn(tx) })
	return err
}
func eachRow(ctx context.Context, q sqlQuerier, query string, args []any, fn func(sqlScanner) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
func queryList[T any](ctx context.Context, q sqlQuerier, capHint int, scan func(sqlScanner) (T, bool, error), query string, args ...any) ([]T, error) {
	out := make([]T, 0, capHint)
	return out, eachRow(ctx, q, query, args, func(sc sqlScanner) error {
		v, ok, err := scan(sc)
		if err == nil && ok {
			out = append(out, v)
		}
		return err
	})
}
func queryOne[T any](ctx context.Context, q sqlQuerier, scan func(sqlScanner) (T, error), query string, args ...any) (T, bool, error) {
	v, err := scan(q.QueryRowContext(ctx, query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		var zero T
		return zero, false, nil
	}
	return v, err == nil, err
}
func forChunks[T any](xs []T, chunk int, fn func([]T) error) error {
	for start := 0; start < len(xs); start += chunk {
		if err := fn(xs[start:min(start+chunk, len(xs))]); err != nil {
			return err
		}
	}
	return nil
}
func execBatchUpsert[T any](ctx context.Context, tx *sql.Tx, items []T, chunk, cols int, prefix, tuple, suffix string, fill func([]any, T)) error {
	if len(items) == 0 {
		return nil
	}
	var fullStmt *sql.Stmt
	if len(items) >= chunk {
		var err error
		if fullStmt, err = tx.PrepareContext(ctx, prefix+strings.TrimSuffix(strings.Repeat(tuple, chunk), ",")+suffix); err != nil {
			return err
		}
		defer fullStmt.Close()
	}
	args := make([]any, chunk*cols)
	return forChunks(items, chunk, func(batch []T) error {
		dst := args[:len(batch)*cols]
		for i, item := range batch {
			fill(dst[i*cols:(i+1)*cols], item)
		}
		if len(batch) == chunk {
			_, err := fullStmt.ExecContext(ctx, dst...)
			return err
		}
		_, err := tx.ExecContext(ctx, prefix+strings.TrimSuffix(strings.Repeat(tuple, len(batch)), ",")+suffix, dst...)
		return err
	})
}
func execBatchedIDs(ctx context.Context, tx *sql.Tx, prefix, suffix string, ids []string) error {
	return forChunks(ids, 500, func(batch []string) error {
		ph, args := inPlaceholders(batch)
		_, err := tx.ExecContext(ctx, prefix+ph+suffix, args...)
		return err
	})
}
func inPlaceholders[T any](vals []T) (string, []any) {
	args := make([]any, len(vals))
	for i, v := range vals {
		args[i] = v
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(vals)), ","), args
}
func rowExists(ctx context.Context, q sqlQuerier, query string, args ...any) (bool, error) {
	var exists int
	return exists != 0, q.QueryRowContext(ctx, query, args...).Scan(&exists)
}
func ensureColumns(tx *sql.Tx, table string, defs ...string) (bool, error) {
	have := make(map[string]bool)
	if err := eachRow(context.Background(), tx, "PRAGMA table_info("+table+")", nil, func(sc sqlScanner) error {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		err := sc.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk)
		have[name] = true
		return err
	}); err != nil {
		return false, err
	}
	added := false
	for _, def := range defs {
		if name, _, _ := strings.Cut(def, " "); !have[name] {
			if _, err := tx.Exec("ALTER TABLE " + table + " ADD COLUMN " + def); err != nil {
				return false, err
			}
			added = true
		}
	}
	return added, nil
}

type tokenFacetIndex struct {
	facets  []Facet
	byValue []int
}
type catalogCache[T any] struct {
	mu    sync.Mutex
	rev   int64
	value *T
}
type searchEntry struct {
	rowID           int64
	off, end        uint32
	bitrate         uint32
	country, source uint16
}
type stationSearchIndex struct {
	arena              string
	entries            []searchEntry
	countries, sources map[string]uint16
}
type Store struct {
	db              *sql.DB
	statFile        func(string) (os.FileInfo, error)
	countries       catalogCache[[]Facet]
	languages, tags catalogCache[tokenFacetIndex]
	activeRowIDs    catalogCache[[]int64]
	searchIndex     catalogCache[stationSearchIndex]
}

func buildTokenFacetIndex(facets []Facet) tokenFacetIndex {
	byVal := make([]int, len(facets))
	for i := range byVal {
		byVal[i] = i
	}
	slices.SortFunc(byVal, func(a, b int) int { return cmp.Compare(facets[a].Value, facets[b].Value) })
	return tokenFacetIndex{facets, byVal}
}
func clampFacetLimit(limit int) int {
	if limit <= 0 || limit > 1000 {
		return 300
	}
	return limit
}
func (idx *tokenFacetIndex) query(prefix string, limit, offset int) []Facet {
	limit, offset = clampFacetLimit(limit), max(0, offset)
	p := strings.ToLower(strings.TrimSpace(prefix))
	if p == "" {
		if offset >= len(idx.facets) {
			return []Facet{}
		}
		return slices.Clone(idx.facets[offset:min(offset+limit, len(idx.facets))])
	}
	lo := sort.Search(len(idx.byValue), func(i int) bool { return idx.facets[idx.byValue[i]].Value >= p })
	hi := len(idx.byValue)
	if upper, ok := prefixUpperBound(p); ok {
		hi = sort.Search(len(idx.byValue)-lo, func(i int) bool { return idx.facets[idx.byValue[lo+i]].Value >= upper }) + lo
	}
	if hi <= lo || offset >= hi-lo {
		return []Facet{}
	}
	matched := slices.Clone(idx.byValue[lo:hi])
	slices.Sort(matched)
	end := min(offset+limit, len(matched))
	out := make([]Facet, end-offset)
	for i, fi := range matched[offset:end] {
		out[i] = idx.facets[fi]
	}
	return out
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

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := "file:" + (&url.URL{Path: filepath.ToSlash(path)}).EscapedPath() + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-32000)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(134217728)&_txlock=immediate"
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
	if _, err := db.Exec(perfIndexesSQL + "\n" + createStationRevTriggersSQL); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}
func (s *Store) Close() error { return s.db.Close() }

func stationRevTriggersSQL(create bool) string {
	var b strings.Builder
	for _, tbl := range [3]string{"stations", "station_lang", "station_tag"} {
		for _, op := range [3][2]string{{"ai", "INSERT"}, {"au", "UPDATE"}, {"ad", "DELETE"}} {
			if create {
				fmt.Fprintf(&b, "CREATE TRIGGER IF NOT EXISTS trg_%s_%s AFTER %s ON %s BEGIN %s; END;\n", tbl, op[0], op[1], tbl, bumpStationRevSQL)
			} else {
				fmt.Fprintf(&b, "DROP TRIGGER IF EXISTS trg_%s_%s;\n", tbl, op[0])
			}
		}
	}
	return b.String()
}
func withBulkStationRevTriggers(ctx context.Context, tx *sql.Tx, bulk bool, fn func() error) error {
	r := sqlRunner{ctx: ctx, q: tx}
	if bulk {
		r.exec(dropStationRevTriggersSQL)
	}
	r.do(fn)
	if bulk {
		r.exec(createStationRevTriggersSQL + "\n" + bumpStationRevSQL)
	}
	return r.err
}
func stationRevision(ctx context.Context, tx *sql.Tx) (int64, error) {
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT value FROM meta WHERE key = '_station_rev'").Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	return strconv.ParseInt(raw, 10, 64)
}
func loadStationSearchIndex(ctx context.Context, tx *sql.Tx) (stationSearchIndex, error) {
	idx := stationSearchIndex{entries: make([]searchEntry, 0, 1024), countries: make(map[string]uint16, 256), sources: make(map[string]uint16, 16)}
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
	err := eachRow(ctx, tx, "SELECT rowid, search, source_id, country, bitrate, custom FROM stations WHERE active = 1 ORDER BY clickcount DESC, votes DESC, name COLLATE NOCASE", nil, func(sc sqlScanner) error {
		var rid int64
		var search, sourceID, country string
		var bitrate uint32
		var custom int
		if err := sc.Scan(&rid, &search, &sourceID, &country, &bitrate, &custom); err != nil {
			return err
		}
		off := uint32(arena.Len())
		arena.WriteString(search)
		end := uint32(arena.Len())
		arena.WriteByte(0)
		src := intern(idx.sources, sourceID)
		if custom != 0 {
			src |= searchEntryCustomBit
		}
		idx.entries = append(idx.entries, searchEntry{rid, off, end, bitrate, intern(idx.countries, country), src})
		return nil
	})
	idx.arena = arena.String()
	return idx, err
}
func queryInt64Slice(ctx context.Context, tx *sql.Tx, capHint int, query string, args ...any) ([]int64, error) {
	out := make([]int64, 0, capHint)
	return out, eachRow(ctx, tx, query, args, func(sc sqlScanner) error {
		var v int64
		err := sc.Scan(&v)
		out = append(out, v)
		return err
	})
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
		tx2, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx2.Rollback()
		if _, err := tx2.Exec(`DELETE FROM station_lang WHERE uuid NOT IN (SELECT uuid FROM stations WHERE active = 1);
			DELETE FROM station_tag WHERE uuid NOT IN (SELECT uuid FROM stations WHERE active = 1); PRAGMA user_version = 1;`); err != nil {
			return err
		}
		if err := tx2.Commit(); err != nil {
			return err
		}
		version = 1
	}
	if version >= currentSchemaVersion {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r := sqlRunner{ctx: context.Background(), q: tx}
	if version < 3 {
		r.exec(schemaV3)
	}
	if version < 4 {
		r.exec(schemaV4)
		r.do(func() error {
			if added, err := ensureColumns(tx, "podcast_episodes", "enclosure_url TEXT NOT NULL DEFAULT ''"); err != nil || !added {
				return err
			}
			_, err := tx.Exec("UPDATE podcast_episodes SET enclosure_url = COALESCE(json_extract(json, '$.url'), '') WHERE enclosure_url = ''")
			return err
		})
		r.exec("CREATE INDEX IF NOT EXISTS idx_podcast_episodes_feed_url ON podcast_episodes(feed_id, enclosure_url, published DESC, source_order ASC, id ASC); INSERT INTO stations_fts(stations_fts) VALUES('rebuild');")
	}
	if version < 5 {
		for _, t := range [2]struct {
			name, update string
			cols         []string
		}{
			{"podcast_episodes", `UPDATE podcast_episodes SET enclosure_bytes = COALESCE(json_extract(json, '$.bytes'), 0), enclosure_duration_ms = COALESCE(json_extract(json, '$.durationMs'), 0) WHERE json_valid(json)`,
				[]string{"enclosure_bytes INTEGER NOT NULL DEFAULT 0", "enclosure_duration_ms INTEGER NOT NULL DEFAULT 0"}},
			{"podcast_downloads", `UPDATE podcast_downloads SET download_url = COALESCE(json_extract(json, '$.url'), ''), media_url = COALESCE(json_extract(json, '$.media.url'), ''), media_bytes = COALESCE(json_extract(json, '$.media.bytes'), 0), media_duration_ms = COALESCE(json_extract(json, '$.media.durationMs'), 0), file_path = COALESCE(json_extract(json, '$.path'), '') WHERE json_valid(json) AND json_extract(json, '$.state') = state`,
				[]string{"download_url TEXT NOT NULL DEFAULT ''", "media_url TEXT NOT NULL DEFAULT ''", "media_bytes INTEGER NOT NULL DEFAULT 0", "media_duration_ms INTEGER NOT NULL DEFAULT 0", "file_path TEXT NOT NULL DEFAULT ''"}},
		} {
			r.do(func() error { _, err := ensureColumns(tx, t.name, t.cols...); return err })
			r.exec(t.update)
		}
	}
	if version < 6 {
		r.exec(schemaV6)
	}
	if version < 7 {
		r.do(func() error { return migrateStationSources(tx) })
	}
	if version < 8 {
		r.exec(schemaV8 + "\nINSERT INTO podcast_episodes_fts(podcast_episodes_fts) VALUES('rebuild');")
	}
	r.exec(fmt.Sprintf("PRAGMA user_version = %d", currentSchemaVersion))
	if r.err != nil {
		return r.err
	}
	return tx.Commit()
}

// ---- search ----

func (s *Store) Search(req SearchRequest) (SearchResult, error) {
	return s.SearchContext(context.Background(), req)
}
func canUseFTSQuery(needle string) bool {
	return utf8.RuneCountInString(needle) >= 3 && !strings.ContainsRune(needle, 0)
}
func ftsPhraseQuery(needle string) string { return `"` + strings.ReplaceAll(needle, `"`, `""`) + `"` }
func ftsMatchRowIDs(ctx context.Context, tx *sql.Tx, table, needle string) ([]int64, error) {
	return queryInt64Slice(ctx, tx, 64, "SELECT rowid FROM "+table+" WHERE "+table+" MATCH ? LIMIT ?", ftsPhraseQuery(needle), ftsSparseCap+1)
}
func decodeStation(raw string, fav, active int) (model.Station, bool) {
	var st model.Station
	if json.Unmarshal([]byte(raw), &st) != nil {
		return model.Station{}, false
	}
	st.Favorite, st.Inactive, st.TagsList = fav != 0, active == 0, st.TagList()
	return st, true
}
func scanStation(sc sqlScanner) (model.Station, bool, error) {
	var raw string
	var fav, active int
	if err := sc.Scan(&raw, &fav, &active); err != nil {
		return model.Station{}, false, err
	}
	st, ok := decodeStation(raw, fav, active)
	return st, ok, nil
}
func fetchStationsByRowIDs(ctx context.Context, tx *sql.Tx, rowIDs []int64, extraWhere string) ([]model.Station, error) {
	if len(rowIDs) == 0 {
		return []model.Station{}, nil
	}
	ph, args := inPlaceholders(rowIDs)
	byID := make(map[int64]model.Station, len(rowIDs))
	if err := eachRow(ctx, tx, "SELECT rowid, json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), active FROM stations WHERE rowid IN ("+ph+")"+extraWhere, args, func(sc sqlScanner) error {
		var rid int64
		var raw string
		var fav, active int
		if err := sc.Scan(&rid, &raw, &fav, &active); err != nil {
			return err
		}
		if st, ok := decodeStation(raw, fav, active); ok {
			byID[rid] = st
		}
		return nil
	}); err != nil {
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

func searchMemIndex(idx stationSearchIndex, req SearchRequest, needle string, limit, offset int) (pageIDs, matchedIDs []int64, total int, canDirect bool) {
	var wantCountry, wantSub uint16
	if req.Country != "" {
		var ok bool
		if wantCountry, ok = idx.countries[strings.ToUpper(req.Country)]; !ok {
			return nil, nil, 0, true
		}
	}
	if req.Source == "subscriptions" {
		if sub := strings.TrimSpace(req.SourceID); sub != "" {
			var ok bool
			if wantSub, ok = idx.sources[sub]; !ok {
				return nil, nil, 0, true
			}
		}
	}
	canDirect = req.Language == "" && req.Tag == "" &&
		(req.Sort == "random" || ((req.Source == "" || req.Source == "all" || req.Source == "custom") && (req.Sort == "" || req.Sort == "popularity")))
	if canDirect && req.Sort != "random" {
		pageIDs = make([]int64, 0, limit)
	}
	matchEntry := func(e *searchEntry) {
		srcID := e.source &^ searchEntryCustomBit
		if (req.Source == "custom" && (srcID != 0 || e.source&searchEntryCustomBit == 0)) ||
			(req.Source == "subscriptions" && (srcID == 0 || (wantSub != 0 && srcID != wantSub))) ||
			(req.Source != "custom" && req.Source != "subscriptions" && srcID != 0) ||
			(wantCountry != 0 && e.country != wantCountry) || (req.MinBitrate > 0 && e.bitrate < req.MinBitrate) {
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
		return
	}
	arena, cur := idx.arena, 0
	for pos := 0; pos < len(arena); {
		rel := strings.Index(arena[pos:], needle)
		if rel < 0 {
			break
		}
		hit, i := pos+rel, cur
		if i+8 < len(entries) && int(entries[i+8].end) <= hit {
			i = cur + sort.Search(len(entries)-cur, func(k int) bool { return int(entries[cur+k].end) > hit })
		} else {
			for i < len(entries) && int(entries[i].end) <= hit {
				i++
			}
		}
		if i >= len(entries) {
			break
		}
		e := &entries[i]
		pos, cur = int(e.end)+1, i+1
		if hit >= int(e.off) {
			matchEntry(e)
		}
	}
	return
}

func (s *Store) SearchContext(ctx context.Context, req SearchRequest) (SearchResult, error) {
	limit, offset := req.Limit, max(0, req.Offset)
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	return withTxVal(s, ctx, true, func(tx *sql.Tx) (SearchResult, error) {
		empty := func(total int) SearchResult { return SearchResult{Total: total, Items: []model.Station{}} }
		needle := strings.ToLower(strings.TrimSpace(req.Query))
		if req.Sort == "random" && (req.Source == "" || req.Source == "all") && needle == "" && req.Country == "" && req.Language == "" && req.Tag == "" && req.MinBitrate == 0 {
			ids, err := s.activeRowIDs.get(ctx, tx, func() ([]int64, error) {
				return queryInt64Slice(ctx, tx, 1024, "SELECT rowid FROM stations WHERE active = 1 AND source_id = ''")
			})
			if err != nil || len(ids) == 0 || offset >= len(ids) {
				return empty(len(ids)), err
			}
			k := min(limit, len(ids)-offset)
			if items, err := fetchStationsByRowIDs(ctx, tx, sampleDistinctRowIDs(ids, k), " AND +active = 1 AND +source_id = ''"); err != nil {
				return SearchResult{}, err
			} else if len(items) == k {
				return SearchResult{len(ids), items}, nil
			}
		}

		var sparseRowIDs []int64
		knownTotal := -1
		if req.Source != "favorites" && req.Source != "history" && !strings.ContainsRune(needle, 0) &&
			(needle != "" || (req.Sort == "random" && req.Language == "" && req.Tag == "")) {
			idx, err := s.searchIndex.get(ctx, tx, func() (stationSearchIndex, error) { return loadStationSearchIndex(ctx, tx) })
			if err != nil {
				return SearchResult{}, err
			}
			pageIDs, matchedIDs, total, canDirect := searchMemIndex(idx, req, needle, limit, offset)
			if total == 0 || (canDirect && offset >= total) {
				return empty(total), nil
			}
			if canDirect {
				if req.Sort == "random" {
					pageIDs = sampleDistinctRowIDs(matchedIDs, min(limit, total-offset))
				}
				items, err := fetchStationsByRowIDs(ctx, tx, pageIDs, "")
				return SearchResult{total, items}, err
			}
			if len(matchedIDs) <= ftsSparseCap {
				sparseRowIDs = matchedIDs
			} else if req.Language == "" && req.Tag == "" {
				knownTotal = total
			}
		} else if needle != "" && canUseFTSQuery(needle) {
			ids, err := ftsMatchRowIDs(ctx, tx, "stations_fts", needle)
			if err != nil || len(ids) == 0 {
				return empty(0), err
			}
			if len(ids) <= ftsSparseCap {
				sparseRowIDs = ids
			}
		}

		from := searchFrom(req.Source)
		where, args := searchWhereWithRowIDs(req, sparseRowIDs)
		if req.Sort == "random" && req.Source != "history" {
			ids, err := queryInt64Slice(ctx, tx, 256, "SELECT stations.rowid "+from+" "+where, args...)
			if err != nil || len(ids) == 0 || offset >= len(ids) {
				return empty(len(ids)), err
			}
			items, err := fetchStationsByRowIDs(ctx, tx, sampleDistinctRowIDs(ids, min(limit, len(ids)-offset)), "")
			return SearchResult{len(ids), items}, err
		}
		order := searchOrder(req)
		if len(sparseRowIDs) > 0 && offset == 0 {
			total := 0
			items, err := queryList(ctx, tx, min(limit, len(sparseRowIDs)), func(sc sqlScanner) (model.Station, bool, error) {
				var raw string
				var fav, active int
				if err := sc.Scan(&total, &raw, &fav, &active); err != nil {
					return model.Station{}, false, err
				}
				st, ok := decodeStation(raw, fav, active)
				return st, ok, nil
			}, "SELECT COUNT(*) OVER(), stations.json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), stations.active "+from+" "+where+" "+order+" LIMIT ?", append(args, limit)...)
			return SearchResult{total, items}, err
		}
		total := knownTotal
		if total < 0 {
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) "+from+" "+where, args...).Scan(&total); err != nil {
				return SearchResult{}, err
			}
		}
		if total == 0 || offset >= total {
			return empty(total), nil
		}
		items, err := queryList(ctx, tx, min(limit, total-offset), scanStation,
			"SELECT stations.json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), stations.active "+from+" "+where+" "+order+" LIMIT ? OFFSET ?",
			append(args, limit, offset)...)
		return SearchResult{total, items}, err
	})
}

func sampleDistinctRowIDs(src []int64, k int) []int64 {
	n := len(src)
	if k >= n {
		out := slices.Clone(src)
		rand.Shuffle(n, func(i, j int) { out[i], out[j] = out[j], out[i] })
		return out
	}
	out := make([]int64, k)
	if k <= 4 {
		for i := range k {
			for v := src[rand.IntN(n)]; ; v = src[rand.IntN(n)] {
				if !slices.Contains(out[:i], v) {
					out[i] = v
					break
				}
			}
		}
		return out
	}
	swaps := make(map[int]int, k*2)
	get := func(i int) int {
		if v, ok := swaps[i]; ok {
			return v
		}
		return i
	}
	for i := range k {
		j := i + rand.IntN(n-i)
		out[i], swaps[j] = src[get(j)], get(i)
	}
	return out
}
func searchFrom(source string) string {
	if source == "history" {
		return "FROM stations JOIN (SELECT uuid, MAX(played_at) AS last_played, MAX(id) AS last_id FROM history GROUP BY uuid) h ON h.uuid = stations.uuid"
	}
	return "FROM stations"
}
func searchWhere(req SearchRequest) (string, []any) { return searchWhereWithRowIDs(req, nil) }
func searchWhereWithRowIDs(req SearchRequest, rowIDs []int64) (string, []any) {
	var conds []string
	var args []any
	if len(rowIDs) > 0 {
		ph, ridArgs := inPlaceholders(rowIDs)
		conds, args = append(conds, "stations.rowid IN ("+ph+")"), append(args, ridArgs...)
	}
	if req.Source != "history" {
		cond := sourceCondition(req.Source)
		if len(rowIDs) > 0 {
			cond = strings.NewReplacer("stations.active", "+stations.active", "stations.source_id", "+stations.source_id").Replace(cond)
		}
		conds = append(conds, cond)
	}
	if req.Source == "subscriptions" {
		if sub := strings.TrimSpace(req.SourceID); sub != "" {
			col := "stations.source_id = ?"
			if len(rowIDs) > 0 {
				col = "+" + col
			}
			conds, args = append(conds, col), append(args, sub)
		}
	}
	if needle := strings.ToLower(strings.TrimSpace(req.Query)); needle != "" {
		conds, args = append(conds, "instr(stations.search, ?) > 0"), append(args, needle)
	}
	if req.Country != "" {
		conds, args = append(conds, "stations.country = ?"), append(args, strings.ToUpper(req.Country))
	}
	if req.Language != "" {
		conds, args = append(conds, "stations.uuid IN (SELECT uuid FROM ("+facetRows("station_lang", "lang", req.Source)+") WHERE lang = ?)"), append(args, strings.ToLower(req.Language))
	}
	if req.Tag != "" {
		conds, args = append(conds, "stations.uuid IN (SELECT uuid FROM ("+facetRows("station_tag", "tag", req.Source)+") WHERE tag = ?)"), append(args, strings.ToLower(req.Tag))
	}
	if req.MinBitrate > 0 {
		conds, args = append(conds, "stations.bitrate >= ?"), append(args, req.MinBitrate)
	}
	if len(conds) == 0 {
		return "", args
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}
func sourceCondition(source string) string {
	if c, ok := sourceConditionMap[source]; ok {
		return c
	}
	return "stations.active = 1 AND stations.source_id = ''"
}
func searchOrder(req SearchRequest) string {
	if req.Source == "history" {
		return "ORDER BY h.last_played DESC, h.last_id DESC"
	}
	if req.Source == "subscriptions" && (req.Sort == "" || req.Sort == "popularity") {
		return "ORDER BY stations.source_id ASC, stations.source_order ASC, stations.name COLLATE NOCASE"
	}
	if o, ok := searchOrderMap[req.Sort]; ok {
		return o
	}
	return "ORDER BY clickcount DESC, votes DESC, name COLLATE NOCASE"
}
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
func prefixRangeSQL(column, p string) (string, []any) {
	if hi, ok := prefixUpperBound(p); ok {
		return "(" + column + " >= ? AND " + column + " < ?)", []any{p, hi}
	}
	return "(" + column + " >= ?)", []any{p}
}
func scanStationStrict(sc sqlScanner) (model.Station, error) {
	st, ok, err := scanStation(sc)
	if err == nil && !ok {
		return model.Station{}, errors.New("store: corrupted station JSON")
	}
	return st, err
}
func (s *Store) GetStation(uuid string) (model.Station, bool, error) {
	return queryOne(context.Background(), s.db, scanStationStrict,
		"SELECT json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), active FROM stations WHERE uuid = ?", uuid)
}
func (s *Store) FindStationByStreamURL(rawURL string) (model.Station, bool, error) {
	if needle := strings.TrimSpace(rawURL); needle != "" {
		return queryOne(context.Background(), s.db, scanStationStrict,
			"SELECT stations.json, (SELECT COUNT(*) FROM favorites f WHERE f.uuid = stations.uuid), stations.active "+
				"FROM (SELECT rowid FROM stations WHERE active = 1 AND json_extract(json, '$.url') = ? "+
				"UNION SELECT rowid FROM stations WHERE active = 1 AND json_extract(json, '$.url_resolved') = ?) m "+
				"JOIN stations ON stations.rowid = m.rowid ORDER BY (stations.source_id <> '') ASC, stations.custom ASC, stations.uuid ASC LIMIT 1",
			needle, needle)
	}
	return model.Station{}, false, nil
}

// ---- favorites, history, custom ----

func (s *Store) IsFavorite(uuid string) (bool, error) {
	if strings.TrimSpace(uuid) == "" {
		return false, nil
	}
	return rowExists(context.Background(), s.db, "SELECT EXISTS(SELECT 1 FROM favorites WHERE uuid = ?)", uuid)
}
func (s *Store) AddFavorite(uuid string) error {
	if strings.TrimSpace(uuid) == "" {
		return errors.New("store: station ID cannot be empty")
	}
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
func (s *Store) RemoveFavorite(uuid string) error {
	_, err := s.db.Exec("DELETE FROM favorites WHERE uuid = ?", uuid)
	return err
}
func trimHistoryTx(tx *sql.Tx, table string, keep int) error {
	var cutPlayed any
	var cutID int64
	if err := tx.QueryRow("SELECT played_at, id FROM "+table+" ORDER BY played_at DESC, id DESC LIMIT 1 OFFSET ?", keep).Scan(&cutPlayed, &cutID); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	_, err := tx.Exec("DELETE FROM "+table+" WHERE played_at < ? OR (played_at = ? AND id <= ?)", cutPlayed, cutPlayed, cutID)
	return err
}
func (s *Store) AddPlay(uuid string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		r := sqlRunner{ctx: context.Background(), q: tx}
		r.exec("INSERT INTO history(uuid, played_at) SELECT uuid, ?2 FROM stations WHERE uuid = ?1", uuid, time.Now().Unix())
		r.do(func() error { return trimHistoryTx(tx, "history", 1000) })
		return r.err
	})
}
func (s *Store) ClearHistory() error             { _, err := s.DeleteHistory(nil); return err }
func (s *Store) RemoveHistory(uuid string) error { _, err := s.DeleteHistory(&uuid); return err }
func (s *Store) DeleteHistory(uuid *string) (int64, error) {
	q, args := "DELETE FROM history", []any(nil)
	if uuid != nil {
		q, args = q+" WHERE uuid = ?", []any{*uuid}
	}
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
func upsertSingleStationTx(tx *sql.Tx, st model.Station, custom bool) error {
	var oldRowID int64
	var oldSearch string
	hadOld := tx.QueryRow("SELECT rowid, search FROM stations WHERE uuid = ?", st.StationUUID).Scan(&oldRowID, &oldSearch) == nil
	searchText, ctx := st.SearchText(), context.Background()
	r := sqlRunner{ctx: ctx, q: tx}
	r.exec("INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, json) VALUES(?,?,?,?,?,?,?,?,?,1,?) ON CONFLICT(uuid) DO UPDATE SET name=excluded.name, search=excluded.search, country=excluded.country, countryname=excluded.countryname, bitrate=excluded.bitrate, votes=excluded.votes, clickcount=excluded.clickcount, custom=excluded.custom, json=excluded.json, active=1",
		st.StationUUID, st.Name, searchText, strings.ToUpper(st.CountryCode), strings.ToLower(st.Country), st.Bitrate, st.Votes, st.ClickCount, boolToInt(custom), stationJSON(st))
	r.do(func() error {
		return applyFTSChangesTx(ctx, tx, []ftsChange{{st.StationUUID, oldRowID, oldSearch, searchText, hadOld}}, false)
	})
	r.do(func() error { return deleteStationFacetsTx(ctx, tx, []string{st.StationUUID}) })
	r.do(func() error { return insertStationFacetsByIdx(ctx, tx, []model.Station{st}, []int{0}) })
	return r.err
}
func (s *Store) AddCustomStation(st *model.Station) error {
	if st.StationUUID == "" {
		var err error
		if st.StationUUID, err = model.NewCustomUUID(); err != nil {
			return fmt.Errorf("store: generate custom station ID: %w", err)
		}
	}
	st.Custom = true
	return s.withTx(context.Background(), func(tx *sql.Tx) error { return upsertSingleStationTx(tx, *st, true) })
}
func (s *Store) UpsertCatalogStation(st model.Station) error {
	if !model.ValidUUID(st.StationUUID) || strings.TrimSpace(st.Name) == "" {
		return errors.New("store: invalid catalog station")
	}
	st.Custom, st.Inactive = false, false
	return s.withTx(context.Background(), func(tx *sql.Tx) error { return upsertSingleStationTx(tx, st, false) })
}
func (s *Store) RemoveCustomStation(uuid string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		var rowID int64
		var oldSearch string
		if err := tx.QueryRow("SELECT rowid, search FROM stations WHERE uuid = ? AND custom = 1 AND source_id = ''", uuid).Scan(&rowID, &oldSearch); errors.Is(err, sql.ErrNoRows) {
			return ErrCustomStationNotFound
		} else if err != nil {
			return err
		}
		if res, err := tx.Exec("DELETE FROM stations WHERE uuid = ? AND custom = 1 AND source_id = ''", uuid); err != nil {
			return err
		} else if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrCustomStationNotFound
		}
		r := sqlRunner{ctx: context.Background(), q: tx}
		r.exec("INSERT INTO stations_fts(stations_fts, rowid, search) VALUES('delete', ?, ?)", rowID, oldSearch)
		for _, table := range [4]string{"station_lang", "station_tag", "favorites", "history"} {
			r.exec("DELETE FROM "+table+" WHERE uuid = ?", uuid)
		}
		r.exec("DELETE FROM meta WHERE key='pref_last_station' AND value=?", uuid)
		return r.err
	})
}

// ---- facets ----

func (s *Store) Countries(prefix, source string, limit int) ([]Facet, error) {
	return s.CountriesPage(context.Background(), prefix, source, limit, 0)
}
func (s *Store) CountriesContext(ctx context.Context, prefix, source string, limit int) ([]Facet, error) {
	return s.CountriesPage(ctx, prefix, source, limit, 0)
}
func (s *Store) Languages(prefix, source string, limit int) ([]Facet, error) {
	return s.LanguagesPage(context.Background(), prefix, source, limit, 0)
}
func (s *Store) LanguagesContext(ctx context.Context, prefix, source string, limit int) ([]Facet, error) {
	return s.LanguagesPage(ctx, prefix, source, limit, 0)
}
func (s *Store) LanguagesPage(ctx context.Context, prefix, source string, limit, offset int) ([]Facet, error) {
	return s.tokenFacets(ctx, "station_lang", "lang", prefix, source, limit, offset)
}
func (s *Store) Tags(prefix, source string, limit int) ([]Facet, error) {
	return s.TagsPage(context.Background(), prefix, source, limit, 0)
}
func (s *Store) TagsContext(ctx context.Context, prefix, source string, limit int) ([]Facet, error) {
	return s.TagsPage(ctx, prefix, source, limit, 0)
}
func (s *Store) TagsPage(ctx context.Context, prefix, source string, limit, offset int) ([]Facet, error) {
	return s.tokenFacets(ctx, "station_tag", "tag", prefix, source, limit, offset)
}
func (s *Store) CountriesPage(ctx context.Context, prefix, source string, limit, offset int) ([]Facet, error) {
	if source == "" || source == "all" {
		return withTxVal(s, ctx, true, func(tx *sql.Tx) ([]Facet, error) {
			pairs, err := s.countries.get(ctx, tx, func() ([]Facet, error) {
				return queryFacetsRaw(ctx, tx, "SELECT country, countryname, COUNT(*) FROM stations WHERE active = 1 AND source_id = '' AND country <> '' GROUP BY country, countryname ORDER BY country, countryname")
			})
			if err != nil {
				return nil, err
			}
			p := strings.TrimSpace(prefix)
			code, name := strings.ToUpper(p), strings.ToLower(p)
			var codes []string
			if strings.IndexFunc(p, func(r rune) bool { return r >= 0x80 }) >= 0 {
				codes = chineseCountryPrefixCodes(p)
			}
			out := make([]Facet, 0, len(pairs))
			for _, f := range pairs {
				if !strings.HasPrefix(f.Value, code) && !strings.HasPrefix(f.Label, name) && !slices.Contains(codes, f.Value) {
					continue
				}
				if n := len(out); n > 0 && out[n-1].Value == f.Value {
					out[n-1].Count += f.Count
					out[n-1].Label = f.Label
				} else {
					f.LabelZh = chineseCountryNames[f.Value]
					out = append(out, f)
				}
			}
			slices.SortStableFunc(out, func(a, b Facet) int { return cmp.Compare(b.Count, a.Count) })
			limit, offset = clampFacetLimit(limit), min(max(offset, 0), len(out))
			return out[offset:min(offset+limit, len(out))], nil
		})
	}
	q, args := "SELECT country, MAX(countryname), COUNT(*) n FROM stations WHERE "+sourceCondition(source)+" AND country <> ''", []any{}
	if p := strings.TrimSpace(prefix); p != "" {
		codeCond, codeArgs := prefixRangeSQL("country", strings.ToUpper(p))
		nameCond, nameArgs := prefixRangeSQL("countryname", strings.ToLower(p))
		q, args = q+" AND ("+codeCond+" OR "+nameCond, append(args, append(codeArgs, nameArgs...)...)
		if codes := chineseCountryPrefixCodes(p); len(codes) > 0 {
			ph, phArgs := inPlaceholders(codes)
			q, args = q+" OR country IN ("+ph+")", append(args, phArgs...)
		}
		q += ")"
	}
	facets, err := queryFacetsRaw(ctx, s.db, q+" GROUP BY country ORDER BY n DESC, country LIMIT ? OFFSET ?", append(args, clampFacetLimit(limit), offset)...)
	for i := range facets {
		facets[i].LabelZh = chineseCountryNames[facets[i].Value]
	}
	return facets, err
}

//go:generate go run ../../tools/gencountrynames -out country_names_gen.go

func chineseCountryPrefixCodes(prefix string) []string {
	var codes []string
	for code, name := range chineseCountryNames {
		if strings.HasPrefix(name, prefix) || strings.HasPrefix(chineseCountryAliases[code], prefix) {
			codes = append(codes, code)
		}
	}
	return codes
}
func (s *Store) tokenFacets(ctx context.Context, table, column, prefix, source string, limit, offset int) ([]Facet, error) {
	if source == "" || source == "all" {
		return withTxVal(s, ctx, true, func(tx *sql.Tx) ([]Facet, error) {
			cache := &s.tags
			if column == "lang" {
				cache = &s.languages
			}
			idx, err := cache.get(ctx, tx, func() (tokenFacetIndex, error) {
				facets, err := queryFacetsRaw(ctx, tx, "SELECT t."+column+", t."+column+", COUNT(DISTINCT t.uuid) n FROM "+table+" t JOIN stations s ON s.uuid = t.uuid WHERE s.active = 1 AND s.source_id = '' AND t."+column+" <> '' GROUP BY t."+column+" ORDER BY n DESC, t."+column)
				return buildTokenFacetIndex(facets), err
			})
			if err != nil {
				return nil, err
			}
			return idx.query(prefix, limit, offset), nil
		})
	}
	q, args := "SELECT "+column+", "+column+", COUNT(DISTINCT uuid) n FROM ("+facetRows(table, column, source)+") WHERE "+column+" <> '' AND uuid IN (SELECT uuid FROM stations WHERE "+sourceCondition(source)+")", []any{}
	if p := strings.ToLower(strings.TrimSpace(prefix)); p != "" {
		cond, pArgs := prefixRangeSQL(column, p)
		q, args = q+" AND "+cond, append(args, pArgs...)
	}
	return queryFacetsRaw(ctx, s.db, q+" GROUP BY "+column+" ORDER BY n DESC, "+column+" LIMIT ? OFFSET ?", append(args, clampFacetLimit(limit), offset)...)
}
func facetRows(table, column, source string) string {
	if source == "favorites" || source == "history" {
		return "SELECT uuid, " + column + " FROM " + table + " WHERE uuid IN (SELECT uuid FROM " + source + ")" +
			" UNION ALL SELECT stations.uuid, tokens.value FROM stations CROSS JOIN json_each(station_facet_tokens(stations.json, '" + column + "')) AS tokens" +
			" WHERE stations.active = 0 AND stations.uuid IN (SELECT uuid FROM " + source + ")"
	}
	return "SELECT uuid, " + column + " FROM " + table
}
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("station_facet_tokens", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		var st model.Station
		if raw, ok := args[0].(string); !ok || json.Unmarshal([]byte(raw), &st) != nil {
			return nil, nil
		}
		tokens := st.TagList()
		if args[1] == "lang" {
			tokens = st.Languages()
		}
		if len(tokens) == 0 {
			return nil, nil
		}
		encoded, err := json.Marshal(tokens)
		return string(encoded), err
	})
}
func queryFacetsRaw(ctx context.Context, q sqlQuerier, query string, args ...any) ([]Facet, error) {
	return queryList(ctx, q, 0, func(sc sqlScanner) (Facet, bool, error) {
		var f Facet
		return f, true, sc.Scan(&f.Value, &f.Label, &f.Count)
	}, query, args...)
}

// ---- meta & catalog publish ----

func (s *Store) GetMeta(key string) (string, bool, error) {
	return queryOne(context.Background(), s.db, func(sc sqlScanner) (string, error) { var v string; return v, sc.Scan(&v) }, "SELECT value FROM meta WHERE key = ?", key)
}
func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec("INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}
func (s *Store) CatalogSize() (int, error) {
	var n int
	return n, s.db.QueryRow("SELECT COUNT(*) FROM stations WHERE active = 1 AND custom = 0 AND source_id = ''").Scan(&n)
}
func (s *Store) PublishCatalog(stations []model.Station) error {
	return s.PublishCatalogContext(context.Background(), stations)
}

type existingStationState struct {
	rowID       int64
	active      int
	search, raw string
}
type facetPair struct{ uuid, token string }
type stationBatchDiff struct {
	indices                       []int
	searches, jsons, facetRefresh []string
	ftsChanges                    []ftsChange
}
type ftsChange struct {
	uuid                 string
	oldRowID             int64
	oldSearch, newSearch string
	hadOld               bool
}

func hashCatalogStations(stations []model.Station) string {
	h := sha256.New()
	bw := bufio.NewWriterSize(h, 4096)
	var b [8]byte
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
			binary.LittleEndian.PutUint32(b[:4], uint32(len(f)))
			bw.Write(b[:4])
			bw.WriteString(f)
		}
		for _, n := range [5]uint64{uint64(st.Bitrate), st.Votes, st.ClickCount, uint64(st.HLS), uint64(boolToInt(st.Custom))} {
			binary.LittleEndian.PutUint64(b[:], n)
			bw.Write(b[:])
		}
	}
	binary.LittleEndian.PutUint64(b[:], count)
	bw.Write(b[:])
	bw.Flush()
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) PublishCatalogContext(ctx context.Context, stations []model.Station) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var digest string
	if len(stations) > 0 {
		digest = hashCatalogStations(stations)
		if unchanged, err := rowExists(ctx, s.db, `SELECT EXISTS (SELECT 1 FROM meta WHERE key = '_catalog_digest' AND value = ? AND (SELECT value FROM meta WHERE key = '_catalog_rev') = (SELECT value FROM meta WHERE key = '_station_rev'))`, digest); err != nil || unchanged {
			return err
		}
	}
	uniqIdx, order := make(map[string]int, len(stations)), make([]int, 0, len(stations))
	for i := range stations {
		if err := ctx.Err(); err != nil {
			return err
		}
		if id := stations[i].StationUUID; uniqIdx[id] == 0 {
			if _, dup := uniqIdx[id]; !dup {
				uniqIdx[id] = i
				order = append(order, i)
			}
		}
	}
	return s.withTx(ctx, func(tx *sql.Tx) error {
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
		var delisted []string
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
		r := sqlRunner{ctx: ctx, q: tx}
		r.do(func() error {
			return withBulkStationRevTriggers(ctx, tx, len(diff.indices)+len(delisted) >= 100, func() error {
				br := sqlRunner{ctx: ctx, q: tx}
				if len(delisted) > 0 {
					br.do(func() error {
						return execBatchedIDs(ctx, tx, "UPDATE stations SET active = 0 WHERE custom = 0 AND source_id = '' AND uuid IN (", ")", delisted)
					})
					br.do(func() error { return deleteStationFacetsTx(ctx, tx, delisted) })
				}
				if len(diff.indices) == 0 || br.err != nil {
					return br.err
				}
				br.do(func() error {
					return batchUpsertStationsTx(ctx, tx, stations, diff.indices, diff.searches, diff.jsons, false)
				})
				if len(diff.indices) >= 2000 && len(diff.indices) >= len(order)/2 {
					br.exec(dropCatalogFacetsSQL)
					br.do(func() error { return insertStationFacetsByIdx(ctx, tx, stations, order) })
					br.exec(createCatalogFacetIdxSQL)
					return br.err
				}
				br.do(func() error { return deleteStationFacetsTx(ctx, tx, diff.facetRefresh) })
				br.do(func() error { return insertStationFacetsByIdx(ctx, tx, stations, diff.indices) })
				return br.err
			})
		})
		r.do(func() error { return applyFTSChangesTx(ctx, tx, diff.ftsChanges, true) })
		if r.err != nil {
			return r.err
		}
		rev, err := stationRevision(ctx, tx)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO meta(key, value) VALUES('_catalog_digest', ?), ('_catalog_rev', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", digest, strconv.FormatInt(rev, 10))
		return err
	})
}
func loadExistingStationsTx(ctx context.Context, tx *sql.Tx, where string, capHint int, args ...any) (map[string]existingStationState, error) {
	existing := make(map[string]existingStationState, capHint)
	return existing, eachRow(ctx, tx, "SELECT uuid, rowid, active, search, json FROM stations WHERE "+where, args, func(sc sqlScanner) error {
		var id string
		var st existingStationState
		err := sc.Scan(&id, &st.rowID, &st.active, &st.search, &st.raw)
		existing[id] = st
		return err
	})
}
func diffStationsForUpsert(ctx context.Context, stations []model.Station, order []int, existing map[string]existingStationState) (stationBatchDiff, error) {
	var d stationBatchDiff
	for _, idx := range order {
		if err := ctx.Err(); err != nil {
			return stationBatchDiff{}, err
		}
		st := &stations[idx]
		id, raw := st.StationUUID, stationJSON(*st)
		old, ok := existing[id]
		if ok && old.active == 1 && old.raw == raw {
			continue
		}
		search := st.SearchText()
		if ok {
			if old.search != search {
				d.ftsChanges = append(d.ftsChanges, ftsChange{id, old.rowID, old.search, search, true})
			}
			d.facetRefresh = append(d.facetRefresh, id)
		} else {
			d.ftsChanges = append(d.ftsChanges, ftsChange{uuid: id, newSearch: search})
		}
		d.indices, d.searches, d.jsons = append(d.indices, idx), append(d.searches, search), append(d.jsons, raw)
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
func applyFTSChangesTx(ctx context.Context, tx *sql.Tx, changes []ftsChange, allowRebuild bool) error {
	if len(changes) == 0 {
		return nil
	}
	if allowRebuild && len(changes) > 500 {
		_, err := tx.ExecContext(ctx, "INSERT INTO stations_fts(stations_fts) VALUES('rebuild')")
		return err
	}
	rowIDs := make(map[string]int64, len(changes))
	if err := forChunks(changes, 500, func(sub []ftsChange) error {
		uuids := make([]string, len(sub))
		for i, ch := range sub {
			uuids[i] = ch.uuid
		}
		ph, args := inPlaceholders(uuids)
		return eachRow(ctx, tx, "SELECT uuid, rowid FROM stations WHERE uuid IN ("+ph+")", args, func(sc sqlScanner) error {
			var id string
			var rid int64
			err := sc.Scan(&id, &rid)
			rowIDs[id] = rid
			return err
		})
	}); err != nil {
		return err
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
	langPairs, tagPairs := make([]facetPair, 0, len(indices)*2), make([]facetPair, 0, len(indices)*3)
	for _, idx := range indices {
		st := &stations[idx]
		for _, l := range st.Languages() {
			langPairs = append(langPairs, facetPair{st.StationUUID, l})
		}
		for _, tg := range st.TagList() {
			tagPairs = append(tagPairs, facetPair{st.StationUUID, tg})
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
	tuple := "(?,?,?,?,?,?,?,?,0,1,?),"
	if withSource {
		cols, chunk = 11, 80
		prefix = "INSERT INTO stations(uuid, name, search, country, countryname, bitrate, votes, clickcount, custom, active, source_id, source_order, json) VALUES "
		suffix = " ON CONFLICT(uuid) DO UPDATE SET name=excluded.name, search=excluded.search, country=excluded.country, countryname=excluded.countryname, bitrate=excluded.bitrate, votes=excluded.votes, clickcount=excluded.clickcount, custom=0, active=1, source_id=excluded.source_id, source_order=excluded.source_order, json=excluded.json"
		tuple = "(?,?,?,?,?,?,?,?,0,1,?,?,?),"
	}
	type rowIdx struct{ pos, stIdx int }
	items := make([]rowIdx, len(indices))
	for i, stIdx := range indices {
		items[i] = rowIdx{i, stIdx}
	}
	return execBatchUpsert(ctx, tx, items, chunk, cols, prefix, tuple, suffix, func(dst []any, r rowIdx) {
		st := &stations[r.stIdx]
		dst[0], dst[1], dst[2] = st.StationUUID, st.Name, searches[r.pos]
		dst[3], dst[4] = strings.ToUpper(st.CountryCode), strings.ToLower(st.Country)
		dst[5], dst[6], dst[7] = st.Bitrate, st.Votes, st.ClickCount
		if withSource {
			dst[8], dst[9], dst[10] = st.SourceID, st.SourceOrder, jsons[r.pos]
		} else {
			dst[8] = jsons[r.pos]
		}
	})
}
func batchInsertFacets(ctx context.Context, tx *sql.Tx, table, column string, pairs []facetPair) error {
	return execBatchUpsert(ctx, tx, pairs, 400, 2, "INSERT INTO "+table+"(uuid, "+column+") VALUES ", "(?,?),", "", func(dst []any, p facetPair) {
		dst[0], dst[1] = p.uuid, p.token
	})
}
func stationJSON(st model.Station) string {
	if b, err := json.Marshal(st); err == nil {
		return string(b)
	}
	return "{}"
}
