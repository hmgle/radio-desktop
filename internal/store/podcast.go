package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"radio-desktop/internal/model"
)

var (
	// ErrPodcastNotFound indicates a missing feed, episode, download, or bookmark.
	ErrPodcastNotFound = errors.New("radio:podcastNotFound")
	// ErrPodcastURLConflict indicates a permanent redirect collided with another subscribed feed.
	ErrPodcastURLConflict = errors.New("radio:podcastURLConflict")
)

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- show settings ----

// PodcastShowSettings loads per-show settings (zero values mean inherit/off).
func (s *Store) PodcastShowSettings(feedID string) (model.PodcastShowSettings, error) {
	raw, ok, err := s.GetMeta("podcast_settings:" + feedID)
	if err != nil || !ok {
		return model.PodcastShowSettings{}, err
	}
	var cfg model.PodcastShowSettings
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return model.PodcastShowSettings{}, nil
	}
	return cfg, nil
}

// PodcastShowSettingsBatch loads per-show settings for multiple feeds in batched SQL queries.
func (s *Store) PodcastShowSettingsBatch(ctx context.Context, feedIDs []string) (map[string]model.PodcastShowSettings, error) {
	ids := dedupeEpisodeIDs(feedIDs)
	out := make(map[string]model.PodcastShowSettings, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const prefix = "podcast_settings:"
	const chunk = 400
	for start := 0; start < len(ids); start += chunk {
		batch := ids[start:min(start+chunk, len(ids))]
		keys := make([]string, len(batch))
		for i, id := range batch {
			keys[i] = prefix + id
		}
		ph, args := inPlaceholders(keys)
		rows, err := s.db.QueryContext(ctx, "SELECT key, value FROM meta WHERE key IN ("+ph+")", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var k, raw string
			if err := rows.Scan(&k, &raw); err != nil {
				rows.Close()
				return nil, err
			}
			var cfg model.PodcastShowSettings
			if json.Unmarshal([]byte(raw), &cfg) == nil {
				out[strings.TrimPrefix(k, prefix)] = cfg
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// SavePodcastShowSettings validates and persists per-show settings atomically
// for a subscribed feed (serialized with PatchPodcastShowSettings and Unsubscribe).
func (s *Store) SavePodcastShowSettings(feedID string, cfg model.PodcastShowSettings) (model.PodcastShowSettings, error) {
	if err := cfg.Validate(); err != nil {
		return model.PodcastShowSettings{}, err
	}
	return s.writePodcastShowSettings(context.Background(), feedID, func(cur *model.PodcastShowSettings) {
		*cur = cfg
	})
}

// PatchPodcastShowSettings serializes read-modify-write against other patches,
// full saves and unsubscriptions using the store's immediate transactions.
func (s *Store) PatchPodcastShowSettings(ctx context.Context, feedID string, patch model.PodcastShowSettingsPatch) (model.PodcastShowSettings, error) {
	return s.writePodcastShowSettings(ctx, feedID, patch.Apply)
}

func (s *Store) writePodcastShowSettings(ctx context.Context, feedID string, mutate func(*model.PodcastShowSettings)) (model.PodcastShowSettings, error) {
	var cfg model.PodcastShowSettings
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		feed, err := getPodcastFeedTx(tx, feedID)
		if err != nil {
			return err
		}
		if !feed.Subscribed {
			return ErrPodcastNotFound
		}
		key := "podcast_settings:" + feedID
		var raw string
		err = tx.QueryRow("SELECT value FROM meta WHERE key = ?", key).Scan(&raw)
		if err == nil {
			if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		mutate(&cfg)
		if err := cfg.Validate(); err != nil {
			return err
		}
		data, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(data))
		return err
	})
	return cfg, err
}

// ---- feeds & subscriptions ----

// ListPodcastFeeds returns all subscribed podcast feeds with unplayed counts.
func (s *Store) ListPodcastFeeds(ctx context.Context, query string) ([]model.PodcastFeed, error) {
	return s.listPodcastFeeds(ctx, query, "")
}

// SubscribedFeed returns live counts even when initial sync has no episodes.
func (s *Store) SubscribedFeed(ctx context.Context, id string) (model.PodcastFeed, error) {
	if id == "" {
		return model.PodcastFeed{}, ErrPodcastNotFound
	}
	feeds, err := s.listPodcastFeeds(ctx, "", id)
	if err != nil {
		return model.PodcastFeed{}, err
	}
	if len(feeds) == 0 {
		return model.PodcastFeed{}, ErrPodcastNotFound
	}
	return feeds[0], nil
}

func (s *Store) listPodcastFeeds(ctx context.Context, query, id string) ([]model.PodcastFeed, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	var (
		rows *sql.Rows
		err  error
	)
	if id != "" {
		// Dedicated single-feed query uses idx_podcast_episodes_feed_order directly.
		rows, err = s.db.QueryContext(ctx, `
			SELECT f.json,
			       (SELECT COUNT(*) FROM podcast_episodes e WHERE e.feed_id = f.id) -
			       (SELECT COUNT(*) FROM podcast_episodes e JOIN podcast_progress p ON p.episode_id = e.id WHERE e.feed_id = f.id AND p.completed = 1),
			       (SELECT COUNT(*) FROM podcast_episodes e WHERE e.feed_id = f.id),
			       COALESCE(m.value, '')
			FROM podcast_feeds f
			LEFT JOIN meta m ON m.key = 'podcast_settings:' || f.id
			WHERE f.subscribed = 1 AND f.id = ?
		`, id)
	} else {
		// Split total (covering index on podcast_episodes) and completed (indexed on
		// podcast_progress.completed=1) to avoid probing progress for every episode.
		rows, err = s.db.QueryContext(ctx, `
			SELECT f.json,
			       COALESCE(t.total, 0) - COALESCE(c.played, 0),
			       COALESCE(t.total, 0),
			       COALESCE(m.value, '')
			FROM podcast_feeds f
			LEFT JOIN (
				SELECT feed_id, COUNT(*) AS total FROM podcast_episodes GROUP BY feed_id
			) t ON t.feed_id = f.id
			LEFT JOIN (
				SELECT e.feed_id, COUNT(*) AS played
				FROM podcast_progress p
				JOIN podcast_episodes e ON e.id = p.episode_id
				WHERE p.completed = 1
				GROUP BY e.feed_id
			) c ON c.feed_id = f.id
			LEFT JOIN meta m ON m.key = 'podcast_settings:' || f.id
			WHERE f.subscribed = 1
			ORDER BY f.id
		`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	feeds := make([]model.PodcastFeed, 0)
	for rows.Next() {
		var raw, settingsRaw string
		var unplayed, total int
		if err := rows.Scan(&raw, &unplayed, &total, &settingsRaw); err != nil {
			return nil, err
		}
		var f model.PodcastFeed
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(f.Title), q) && !strings.Contains(strings.ToLower(f.Author), q) {
			continue
		}
		f.UnplayedCount = unplayed
		f.EpisodeCount = total
		if settingsRaw != "" {
			var cfg model.PodcastShowSettings
			if json.Unmarshal([]byte(settingsRaw), &cfg) == nil {
				f.Sort = cfg.Sort
			}
		}
		feeds = append(feeds, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if id == "" && len(feeds) > 0 {
		aliasRows, aerr := s.db.QueryContext(ctx, `
			SELECT a.feed_id, a.url
			FROM podcast_aliases a
			JOIN podcast_feeds f ON f.id = a.feed_id
			WHERE f.subscribed = 1
			ORDER BY a.feed_id, a.url
		`)
		if aerr != nil {
			return nil, aerr
		}
		aliasByFeed := make(map[string][]string)
		for aliasRows.Next() {
			var fid, u string
			if err := aliasRows.Scan(&fid, &u); err != nil {
				aliasRows.Close()
				return nil, err
			}
			aliasByFeed[fid] = append(aliasByFeed[fid], u)
		}
		if err := aliasRows.Err(); err != nil {
			aliasRows.Close()
			return nil, err
		}
		aliasRows.Close()
		for i := range feeds {
			if aliases := aliasByFeed[feeds[i].ID]; len(aliases) > 0 {
				feeds[i].AliasURLs = aliases
			}
		}
	}
	// Stable case-insensitive sort by title then ID.
	sortFeedsByTitle(feeds)
	return feeds, nil
}

// compareLower compares strings equivalently to cmp.Compare(strings.ToLower(a), strings.ToLower(b))
// with zero allocations for ASCII strings.
func compareLower(a, b string) int {
	n := min(len(a), len(b))
	for i := range n {
		ca, cb := a[i], b[i]
		if ca >= 0x80 || cb >= 0x80 {
			return cmp.Compare(strings.ToLower(a[i:]), strings.ToLower(b[i:]))
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			if ca < cb {
				return -1
			}
			return 1
		}
	}
	return cmp.Compare(len(a), len(b))
}

func sortFeedsByTitle(feeds []model.PodcastFeed) {
	if len(feeds) < 2 {
		return
	}
	type sortKey struct {
		idx   int
		title string
		id    string
	}
	keys := make([]sortKey, len(feeds))
	for i := range feeds {
		keys[i] = sortKey{idx: i, title: feeds[i].Title, id: feeds[i].ID}
	}
	slices.SortFunc(keys, func(a, b sortKey) int {
		if c := compareLower(a.title, b.title); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	// Apply permutation in-place in O(N) moves (each 300B struct moved at most once).
	for i := range keys {
		if keys[i].idx == i || keys[i].idx < 0 {
			continue
		}
		saved := feeds[i]
		cur := i
		for {
			next := keys[cur].idx
			keys[cur].idx = -1
			if next == i {
				feeds[cur] = saved
				break
			}
			feeds[cur] = feeds[next]
			cur = next
		}
	}
}

func queryStringSlice(q sqlQuerier, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		if v != "" {
			out = append(out, v)
		}
	}
	return out, rows.Err()
}

func loadFeedAliases(q sqlQuerier, feedID string) ([]string, error) {
	return queryStringSlice(q, "SELECT url FROM podcast_aliases WHERE feed_id = ? ORDER BY url", feedID)
}

type sqlQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

func loadPodcastFeed(q sqlQuerier, feedID string, withAliases bool) (model.PodcastFeed, error) {
	var raw string
	err := q.QueryRow("SELECT json FROM podcast_feeds WHERE id = ?", feedID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastFeed{}, ErrPodcastNotFound
	}
	if err != nil {
		return model.PodcastFeed{}, err
	}
	var f model.PodcastFeed
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return model.PodcastFeed{}, err
	}
	if withAliases {
		if aliases, aerr := loadFeedAliases(q, feedID); aerr == nil {
			f.AliasURLs = aliases
		}
	}
	return f, nil
}

func loadPodcastFeedByURL(q sqlQuerier, rawURL string, withAliases bool) (model.PodcastFeed, bool, error) {
	var id string
	err := q.QueryRow(`
		SELECT id FROM podcast_feeds WHERE url = ?
		UNION
		SELECT feed_id FROM podcast_aliases WHERE url = ?
		LIMIT 1
	`, rawURL, rawURL).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastFeed{}, false, nil
	}
	if err != nil {
		return model.PodcastFeed{}, false, err
	}
	f, err := loadPodcastFeed(q, id, withAliases)
	if err != nil {
		return model.PodcastFeed{}, false, err
	}
	return f, true, nil
}

// GetPodcastFeed loads a single feed by ID.
func (s *Store) GetPodcastFeed(feedID string) (model.PodcastFeed, error) {
	return loadPodcastFeed(s.db, feedID, true)
}

// PodcastFeedByURL resolves a feed by canonical URL or any recorded alias URL.
func (s *Store) PodcastFeedByURL(rawURL string) (model.PodcastFeed, bool, error) {
	return loadPodcastFeedByURL(s.db, rawURL, true)
}

// SubscribedPodcastURLMap returns a map of subscribed feed URLs and aliases -> feed ID.
func (s *Store) SubscribedPodcastURLMap() (map[string]string, error) {
	rows, err := s.db.Query(`
		SELECT url, id FROM podcast_feeds WHERE subscribed = 1
		UNION ALL
		SELECT a.url, f.id FROM podcast_aliases a
		JOIN podcast_feeds f ON f.id = a.feed_id WHERE f.subscribed = 1
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var u, id string
		if err := rows.Scan(&u, &id); err != nil {
			return nil, err
		}
		if _, exists := out[u]; !exists {
			out[u] = id
		}
	}
	return out, rows.Err()
}

// SubscribePodcast creates or re-subscribes a podcast feed from a fetched preview.
// Initial subscription does NOT flood the inbox with historical episodes.
func (s *Store) SubscribePodcast(preview model.PodcastPreview, requestedURL string) (model.PodcastFeed, error) {
	return s.SubscribePodcastWithAliases(preview, requestedURL)
}

// SubscribePodcastWithAliases creates or re-subscribes a podcast feed and records
// any additional alias URLs (such as an upstream RSS feedUrl alongside an Apple
// Podcasts canonical URL) for deduplication and directory matching.
func (s *Store) SubscribePodcastWithAliases(preview model.PodcastPreview, requestedURL string, extraAliases ...string) (model.PodcastFeed, error) {
	return s.subscribePodcast(preview, requestedURL, nil, extraAliases...)
}

// SubscribePublicFeed atomically checks aliases and persists the approved
// metadata seed. The manager fetches full episodes after commit.
func (s *Store) SubscribePublicFeed(seed model.PodcastFeed, aliases ...string) (model.PodcastFeed, string, error) {
	seed.InitialSyncPending = true
	seed.PublicOnly = true
	action := "subscribed"
	feed, err := s.subscribePodcast(model.PodcastPreview{Feed: seed}, seed.URL, &action, aliases...)
	return feed, action, err
}

// appleFeedOwnerTx includes inactive feeds so resubscribing in a different
// storefront keeps the ID that owns show settings, progress and downloads.
// Resolve inside the write transaction and reject ambiguous legacy aliases.
func appleFeedOwnerTx(tx *sql.Tx, candidates []string) (string, error) {
	ids := make(map[string]bool)
	for _, raw := range candidates {
		if id := model.ApplePodcastID(raw); id != "" {
			ids[id] = true
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	rows, err := tx.Query(`
		SELECT id, url FROM podcast_feeds WHERE url LIKE '%apple.com%'
		UNION ALL
		SELECT feed_id, url FROM podcast_aliases WHERE url LIKE '%apple.com%'
	`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var owner string
	for rows.Next() {
		var feedID, raw string
		if err := rows.Scan(&feedID, &raw); err != nil {
			return "", err
		}
		if !ids[model.ApplePodcastID(raw)] {
			continue
		}
		if owner != "" && owner != feedID {
			return "", ErrPodcastURLConflict
		}
		owner = feedID
	}
	return owner, rows.Err()
}

func mergeFeedMetadata(dst *model.PodcastFeed, fallback model.PodcastFeed) {
	if dst.Title == "" {
		dst.Title = fallback.Title
	}
	if dst.Author == "" {
		dst.Author = fallback.Author
	}
	if dst.Description == "" {
		dst.Description = fallback.Description
	}
	if dst.Image == "" {
		dst.Image = fallback.Image
	}
	if dst.Website == "" {
		dst.Website = fallback.Website
	}
}

func insertFeedAliasesTx(tx *sql.Tx, feedID string, aliases []string) error {
	for _, alias := range aliases {
		if alias == "" {
			continue
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO podcast_aliases(url, feed_id) VALUES(?, ?)", alias, feedID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) subscribePodcast(preview model.PodcastPreview, requestedURL string, action *string, extraAliases ...string) (model.PodcastFeed, error) {
	var feed model.PodcastFeed
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		candidates := make([]string, 0, 2+len(extraAliases))
		if requestedURL != "" {
			candidates = append(candidates, requestedURL)
		}
		if preview.Feed.URL != "" && preview.Feed.URL != requestedURL {
			candidates = append(candidates, preview.Feed.URL)
		}
		candidates = append(candidates, extraAliases...)

		var existing model.PodcastFeed
		var ok bool
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			found, match, err := podcastFeedByURLTx(tx, cand)
			if err != nil {
				return err
			}
			if match {
				if ok && existing.ID != found.ID {
					return ErrPodcastURLConflict
				}
				existing, ok = found, true
				if action == nil {
					break
				}
			}
		}
		if owner, err := appleFeedOwnerTx(tx, candidates); err != nil {
			return err
		} else if owner != "" {
			if ok && owner != existing.ID {
				return ErrPodcastURLConflict
			}
			if !ok {
				existing, err = getPodcastFeedTx(tx, owner)
				if err != nil {
					return err
				}
				ok = true
			}
		}
		feed = preview.Feed
		if action != nil && ok {
			if existing.Subscribed {
				*action = "already_subscribed"
				feed = existing
				return nil
			}
			*action = "resubscribed"
		}
		if ok {
			feed.PublicOnly = feed.PublicOnly || existing.PublicOnly
			feed.ID = existing.ID
			feed.Revision = existing.Revision + 1
			mergeFeedMetadata(&feed, existing)
		} else {
			feed.ID = uuid.NewString()
			feed.Revision = 1
		}
		feed.Subscribed = true
		feed.Error = ""
		feed.Failures = 0
		if feed.InitialSyncPending {
			feed.RefreshedAt = ""
		} else if feed.RefreshedAt == "" {
			feed.RefreshedAt = nowRFC3339()
		}

		if feed.URL != "" {
			if owner, found, err := podcastFeedByURLTx(tx, feed.URL); err != nil {
				return err
			} else if found && owner.ID != feed.ID {
				return ErrPodcastURLConflict
			}
		}
		if err := writePodcastFeedTx(tx, feed); err != nil {
			return err
		}
		if err := insertFeedAliasesTx(tx, feed.ID, candidates); err != nil {
			return err
		}
		savedAliases, err := loadFeedAliases(tx, feed.ID)
		if err != nil {
			return err
		}
		if _, err := mergePodcastEpisodesTx(tx, feed.ID, preview.Episodes, false); err != nil {
			return err
		}
		feed.AliasURLs = savedAliases
		return nil
	})
	return feed, err
}

// ResubscribePodcast re-subscribes an existing feed locally without waiting for
// a network fetch, preserving stored episodes, progress, downloads, and aliases.
func (s *Store) ResubscribePodcast(feedID string, extraAliases ...string) (model.PodcastFeed, error) {
	var feed model.PodcastFeed
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		var err error
		feed, err = getPodcastFeedTx(tx, feedID)
		if err != nil {
			return err
		}
		if !feed.Subscribed {
			feed.Subscribed = true
			feed.InitialSyncPending = true
			feed.Error = ""
			feed.Failures = 0
			feed.RefreshedAt = ""
			feed.Revision++
			if err := writePodcastFeedTx(tx, feed); err != nil {
				return err
			}
		}
		if err := insertFeedAliasesTx(tx, feed.ID, extraAliases); err != nil {
			return err
		}
		feed.AliasURLs, err = loadFeedAliases(tx, feed.ID)
		return err
	})
	return feed, err
}

// UnsubscribePodcast marks a feed unsubscribed while preserving local progress,
// bookmarks, history, and offline downloads (matching radio-cli).
func (s *Store) UnsubscribePodcast(feedID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		feed, err := getPodcastFeedTx(tx, feedID)
		if err != nil {
			return err
		}
		if !feed.Subscribed {
			return ErrPodcastNotFound
		}
		feed.Subscribed = false
		feed.Revision++
		return writePodcastFeedTx(tx, feed)
	})
}

// RefreshMergePodcast atomically merges a feed refresh result using optimistic
// revision checking. preview == nil means HTTP 304 Not Modified.
func (s *Store) RefreshMergePodcast(old model.PodcastFeed, preview *model.PodcastPreview) (int, error) {
	var newCount int
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		current, err := getPodcastFeedTx(tx, old.ID)
		if err != nil {
			return err
		}
		if !current.Subscribed || current.Revision != old.Revision {
			return nil
		}
		baseline := !current.InitialSyncPending
		feed := current
		if preview != nil {
			feed = preview.Feed
			mergeFeedMetadata(&feed, current)
		}
		feed.PublicOnly = current.PublicOnly
		feed.ID = old.ID
		feed.Subscribed = true
		feed.InitialSyncPending = false
		feed.Error = ""
		feed.Failures = 0
		feed.Revision = old.Revision + 1
		feed.RefreshedAt = nowRFC3339()

		if owner, found, err := podcastFeedByURLTx(tx, feed.URL); err != nil {
			return err
		} else if found && owner.ID != feed.ID {
			return ErrPodcastURLConflict
		}
		if err := writePodcastFeedTx(tx, feed); err != nil {
			return err
		}
		if err := insertFeedAliasesTx(tx, feed.ID, []string{feed.URL}); err != nil {
			return err
		}
		if preview != nil {
			if err := insertFeedAliasesTx(tx, feed.ID, preview.Feed.AliasURLs); err != nil {
				return err
			}
			newCount, err = mergePodcastEpisodesTx(tx, feed.ID, preview.Episodes, baseline)
			return err
		}
		return nil
	})
	return newCount, err
}

// RecordPodcastRefreshError updates failure count and last error without altering
// existing episodes.
func (s *Store) RecordPodcastRefreshError(old model.PodcastFeed, errMsg string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		current, err := getPodcastFeedTx(tx, old.ID)
		if err != nil {
			return err
		}
		if !current.Subscribed || current.Revision != old.Revision {
			return nil
		}
		current.Error = errMsg
		current.Failures++
		current.RefreshedAt = nowRFC3339()
		return writePodcastFeedTx(tx, current)
	})
}

func getPodcastFeedTx(tx *sql.Tx, feedID string) (model.PodcastFeed, error) {
	return loadPodcastFeed(tx, feedID, false)
}

func podcastFeedByURLTx(tx *sql.Tx, rawURL string) (model.PodcastFeed, bool, error) {
	return loadPodcastFeedByURL(tx, rawURL, false)
}

func writePodcastFeedTx(tx *sql.Tx, feed model.PodcastFeed) error {
	// Zero derived counts before serializing canonical row JSON.
	canonical := feed
	canonical.UnplayedCount = 0
	canonical.EpisodeCount = 0
	canonical.Sort = ""
	canonical.AliasURLs = nil
	raw, err := json.Marshal(canonical)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`
		INSERT INTO podcast_feeds(id, url, subscribed, json)
		VALUES(?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			url = excluded.url,
			subscribed = excluded.subscribed,
			json = excluded.json
	`, feed.ID, feed.URL, boolToInt(feed.Subscribed), string(raw))
	return err
}

func loadShowSettingsTx(tx *sql.Tx, feedID string) model.PodcastShowSettings {
	var raw string
	if err := tx.QueryRow("SELECT value FROM meta WHERE key = ?", "podcast_settings:"+feedID).Scan(&raw); err != nil {
		return model.PodcastShowSettings{}
	}
	var cfg model.PodcastShowSettings
	_ = json.Unmarshal([]byte(raw), &cfg)
	return cfg
}

func parseEpisodeTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func mergePodcastEpisodesTx(tx *sql.Tx, feedID string, episodes []model.PodcastEpisode, baseline bool) (int, error) {
	settings := loadShowSettingsTx(tx, feedID)

	type existingRow struct {
		id  string
		raw string
	}
	existing := make(map[string]existingRow)
	var oldestExistingTime time.Time
	hasOldestExisting := false
	rows, err := tx.Query("SELECT identity, id, published, json FROM podcast_episodes WHERE feed_id = ?", feedID)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var ident, id, pub, raw string
		if err := rows.Scan(&ident, &id, &pub, &raw); err != nil {
			rows.Close()
			return 0, err
		}
		existing[ident] = existingRow{id: id, raw: raw}
		if t, ok := parseEpisodeTime(pub); ok {
			if !hasOldestExisting || t.Before(oldestExistingTime) {
				oldestExistingTime = t
				hasOldestExisting = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	upsert, err := tx.Prepare(`
		INSERT INTO podcast_episodes(id, feed_id, identity, title_lower, published, source_order, enclosure_url, enclosure_bytes, enclosure_duration_ms, json)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(feed_id, identity) DO UPDATE SET
			title_lower = excluded.title_lower,
			published = excluded.published,
			source_order = excluded.source_order,
			enclosure_url = excluded.enclosure_url,
			enclosure_bytes = excluded.enclosure_bytes,
			enclosure_duration_ms = excluded.enclosure_duration_ms,
			json = excluded.json
	`)
	if err != nil {
		return 0, err
	}
	defer upsert.Close()

	newCount := 0
	for i, item := range episodes {
		identity := "url:" + item.URL
		if item.GUID != "" {
			identity = "guid:" + item.GUID
		}
		ep := item
		ep.FeedID = feedID
		ep.PositionMs = 0
		ep.ObservedDurationMs = 0
		ep.Completed = false
		if ep.SourceOrder == 0 {
			ep.SourceOrder = int64(i)
		}

		prev, exists := existing[identity]
		if exists {
			ep.ID = prev.id
		} else {
			ep.ID = uuid.NewString()
		}
		rawBytes, err := json.Marshal(ep)
		if err != nil {
			return 0, err
		}
		newRaw := string(rawBytes)
		if exists {
			if newRaw == prev.raw {
				continue
			}
			var oldEp model.PodcastEpisode
			if json.Unmarshal([]byte(prev.raw), &oldEp) == nil &&
				(oldEp.URL != ep.URL ||
					(oldEp.Bytes > 0 && ep.Bytes > 0 && oldEp.Bytes != ep.Bytes) ||
					(oldEp.DurationMs > 0 && ep.DurationMs > 0 && oldEp.DurationMs != ep.DurationMs)) {
				if ep.DurationMs > 0 {
					if _, err := tx.Exec("UPDATE podcast_progress SET completed = 0, duration_ms = 0, position_ms = MIN(position_ms, ?) WHERE episode_id = ?", ep.DurationMs, ep.ID); err != nil {
						return 0, err
					}
				} else if _, err := tx.Exec("UPDATE podcast_progress SET completed = 0, duration_ms = 0 WHERE episode_id = ?", ep.ID); err != nil {
					return 0, err
				}
			}
		}
		if _, err := upsert.Exec(ep.ID, feedID, identity, strings.ToLower(ep.Title), ep.Published, ep.SourceOrder, ep.URL, ep.Bytes, ep.DurationMs, newRaw); err != nil {
			return 0, err
		}
		existing[identity] = existingRow{id: ep.ID, raw: newRaw}
		if exists {
			continue
		}

		// Historical backfill episodes (older than existing episodes) must not flood Inbox or AutoDownload.
		if !baseline || (hasOldestExisting && func() bool { t, ok := parseEpisodeTime(ep.Published); return ok && t.Before(oldestExistingTime) }()) {
			continue
		}
		newCount++

		if _, err := tx.Exec("INSERT OR IGNORE INTO podcast_inbox(episode_id) VALUES(?)", ep.ID); err != nil {
			return 0, err
		}
		if settings.AutoDownload {
			if err := savePodcastDownloadTx(tx, model.PodcastDownload{
				EpisodeID: ep.ID, State: model.DownloadQueued, EnqueuedAt: nowRFC3339(), Generation: 1,
			}); err != nil {
				return 0, err
			}
		}
	}
	return newCount, nil
}

// ---- episodes & library queries ----

// offlineFileChecker deduplicates real-time filesystem stat checks within a
// single query call without retaining any cross-query cache.
type offlineFileChecker struct {
	statFn           func(string) (os.FileInfo, error)
	pathOK           map[string]bool
	missingDir       map[string]bool
	missingDirCounts map[string]int
}

func newOfflineFileChecker(statFn func(string) (os.FileInfo, error)) *offlineFileChecker {
	if statFn == nil {
		statFn = os.Stat
	}
	return &offlineFileChecker{
		statFn:           statFn,
		pathOK:           make(map[string]bool),
		missingDir:       make(map[string]bool),
		missingDirCounts: make(map[string]int),
	}
}

func (c *offlineFileChecker) valid(path string) bool {
	if path == "" {
		return false
	}
	if ok, seen := c.pathOK[path]; seen {
		return ok
	}
	// Keep the literal directory prefix. Cleaning ".." may cross a symlink
	// and group files from unrelated directories.
	dir, _ := filepath.Split(path)
	if c.missingDir[dir] {
		c.pathOK[path] = false
		return false
	}
	info, err := c.statFn(path)
	if err == nil && !info.IsDir() && info.Size() > 0 {
		c.pathOK[path] = true
		return true
	}
	c.pathOK[path] = false
	if err != nil && errors.Is(err, os.ErrNotExist) && dir != "" && dir != path {
		if _, checked := c.missingDir[dir]; !checked {
			c.missingDirCounts[dir]++
			if c.missingDirCounts[dir] >= 2 {
				dinfo, derr := c.statFn(dir)
				c.missingDir[dir] = (derr != nil && errors.Is(derr, os.ErrNotExist)) || (derr == nil && !dinfo.IsDir())
			}
		}
	}
	return false
}

func (c *offlineFileChecker) available(dl model.PodcastDownload, ep model.PodcastEpisode) bool {
	if c == nil {
		return dl.OfflinePath(ep) != ""
	}
	return dl.MatchesMedia(ep) && c.valid(dl.Path)
}

func decodeEpisodeDetail(
	epRaw string,
	posMs sql.NullInt64,
	obsDurMs sql.NullInt64,
	completed sql.NullInt64,
	feedTitle, feedAuthor, feedImage string,
	saved, queued, inInbox int,
	dlRaw sql.NullString,
	checker *offlineFileChecker,
) (model.PodcastEpisodeDetail, error) {
	var ep model.PodcastEpisode
	if err := json.Unmarshal([]byte(epRaw), &ep); err != nil {
		return model.PodcastEpisodeDetail{}, err
	}
	if posMs.Valid {
		ep.PositionMs = posMs.Int64
		ep.ObservedDurationMs = obsDurMs.Int64
		ep.Completed = completed.Int64 != 0
	}
	detail := model.PodcastEpisodeDetail{
		PodcastEpisode: ep,
		FeedTitle:      feedTitle,
		FeedAuthor:     feedAuthor,
		FeedImage:      feedImage,
		Saved:          saved != 0,
		Queued:         queued != 0,
		InInbox:        inInbox != 0,
	}
	if dlRaw.Valid && dlRaw.String != "" {
		var dl model.PodcastDownload
		if json.Unmarshal([]byte(dlRaw.String), &dl) == nil && dl.State != "" && dl.State != model.DownloadRemoved {
			detail.DownloadBytes = dl.Bytes
			detail.DownloadTotalBytes = dl.TotalBytes
			detail.DownloadSpeed = dl.BytesPerSecond
			detail.DownloadError = dl.Error
			if dl.State == model.DownloadComplete {
				if checker.available(dl, ep) {
					detail.DownloadState = model.DownloadComplete
					detail.OfflineAvailable = true
				} else {
					detail.DownloadState = model.DownloadStale
				}
			} else {
				detail.DownloadState = dl.State
			}
		}
	}
	return detail, nil
}

const episodeDetailSelectCols = `
		SELECT e.feed_id, e.json, f.json, p.position_ms, p.duration_ms, p.completed,
		       EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id),
		       d.json`

const episodeDetailSingleFeedCols = `
		SELECT e.json, p.position_ms, p.duration_ms, p.completed,
		       EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id),
		       d.json`

const completeMediaMatchSQL = `d.state = 'complete'
		AND d.file_path != ''
		AND d.download_url != ''
		AND d.download_url = e.enclosure_url
		AND d.media_url = e.enclosure_url
		AND d.media_bytes = e.enclosure_bytes
		AND d.media_duration_ms = e.enclosure_duration_ms`

const downloadOrderSQL = `
		ORDER BY
			CASE d.state
				WHEN 'downloading' THEN 0
				WHEN 'queued' THEN 1
				WHEN 'paused' THEN 2
				WHEN 'failed' THEN 3
				WHEN 'complete' THEN 4
				ELSE 5
			END,
			d.enqueued_at DESC,
			d.episode_id ASC`

func progressStatusClause(status string) string {
	switch status {
	case "played":
		return "COALESCE(p.completed, 0) = 1"
	case "unplayed":
		return "COALESCE(p.completed, 0) = 0"
	case "progress":
		return "COALESCE(p.completed, 0) = 0 AND COALESCE(p.position_ms, 0) > 0"
	default:
		return ""
	}
}

func scanEpisodeRows(rows *sql.Rows, capHint int, checker *offlineFileChecker, singleFeed *feedMeta) ([]model.PodcastEpisodeDetail, error) {
	items := make([]model.PodcastEpisodeDetail, 0, capHint)
	var feedCache map[string]feedMeta
	if singleFeed == nil {
		feedCache = make(map[string]feedMeta)
	}
	for rows.Next() {
		var d model.PodcastEpisodeDetail
		var err error
		if singleFeed != nil {
			var epRaw string
			var posMs, obsDurMs, completed sql.NullInt64
			var saved, queued, inInbox int
			var dlRaw sql.NullString
			if err = rows.Scan(&epRaw, &posMs, &obsDurMs, &completed, &saved, &queued, &inInbox, &dlRaw); err != nil {
				return nil, err
			}
			d, err = decodeEpisodeDetail(epRaw, posMs, obsDurMs, completed, singleFeed.title, singleFeed.author, singleFeed.image, saved, queued, inInbox, dlRaw, checker)
		} else {
			d, err = scanEpisodeRow(rows, feedCache, checker)
		}
		if err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	return items, rows.Err()
}

func hydrateEpisodePageByIDs(
	ctx context.Context,
	tx *sql.Tx,
	pageIDs []string,
	total, offset int,
	feedTitle string,
	checker *offlineFileChecker,
	singleFeed *feedMeta,
) (model.PodcastEpisodePage, error) {
	if len(pageIDs) == 0 || offset >= total {
		return model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: total, Offset: offset, FeedTitle: feedTitle}, nil
	}
	idsJSON, err := json.Marshal(pageIDs)
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	cols, feedJoin := episodeDetailSelectCols, "JOIN podcast_feeds f ON f.id = e.feed_id"
	if singleFeed != nil {
		cols, feedJoin = episodeDetailSingleFeedCols, ""
	}
	rows, err := tx.QueryContext(ctx, cols+`
		FROM json_each(?) page
		CROSS JOIN podcast_episodes e ON e.id = page.value
		`+feedJoin+`
		LEFT JOIN podcast_progress p ON p.episode_id = e.id
		JOIN podcast_downloads d ON d.episode_id = e.id
		ORDER BY page.key
	`, string(idsJSON))
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	defer rows.Close()
	items, err := scanEpisodeRows(rows, len(pageIDs), checker, singleFeed)
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	return model.PodcastEpisodePage{
		Items:     items,
		Total:     total,
		Offset:    offset,
		HasMore:   offset+len(items) < total,
		FeedTitle: feedTitle,
	}, nil
}

// GetPodcastEpisode returns one enriched episode by ID.
func (s *Store) GetPodcastEpisode(episodeID string) (model.PodcastEpisodeDetail, error) {
	var feedID, epRaw, feedRaw string
	var posMs, obsDurMs, completed sql.NullInt64
	var saved, queued, inInbox int
	var dlRaw sql.NullString
	err := s.db.QueryRow(episodeDetailSelectCols+`
		FROM podcast_episodes e
		JOIN podcast_feeds f ON f.id = e.feed_id
		LEFT JOIN podcast_progress p ON p.episode_id = e.id
		LEFT JOIN podcast_downloads d ON d.episode_id = e.id
		WHERE e.id = ?
	`, episodeID).Scan(&feedID, &epRaw, &feedRaw, &posMs, &obsDurMs, &completed, &saved, &queued, &inInbox, &dlRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastEpisodeDetail{}, ErrPodcastNotFound
	}
	if err != nil {
		return model.PodcastEpisodeDetail{}, err
	}
	var feed model.PodcastFeed
	_ = json.Unmarshal([]byte(feedRaw), &feed)
	return decodeEpisodeDetail(epRaw, posMs, obsDurMs, completed, feed.Title, feed.Author, feed.Image, saved, queued, inInbox, dlRaw, nil)
}

// FindPodcastEpisodeID looks up an existing local episode inside feedID using
// reliable media identity only (GUID identity or enclosure URL). It never
// falls back to title-only matching so newly published episodes with reused
// titles are not aliased onto older episodes.
func (s *Store) FindPodcastEpisodeID(feedID, guid, audioURL string) (string, bool, error) {
	feedID = strings.TrimSpace(feedID)
	if feedID == "" {
		return "", false, nil
	}
	guid = strings.TrimSpace(guid)
	audioURL = strings.TrimSpace(audioURL)

	lookupIdentity := func(ident string) (string, bool, error) {
		var id string
		err := s.db.QueryRow(
			"SELECT id FROM podcast_episodes WHERE feed_id = ? AND identity = ? LIMIT 1",
			feedID, ident,
		).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		return id, true, nil
	}

	if guid != "" {
		if id, ok, err := lookupIdentity("guid:" + guid); err != nil || ok {
			return id, ok, err
		}
	}
	if audioURL != "" {
		if id, ok, err := lookupIdentity("url:" + audioURL); err != nil || ok {
			return id, ok, err
		}
		// Episodes stored under a GUID identity still record their enclosure URL in
		// the indexed enclosure_url column. Reject a URL match when both sides carry
		// distinct non-empty GUIDs.
		rows, err := s.db.Query(
			"SELECT id, json FROM podcast_episodes WHERE feed_id = ? AND enclosure_url = ? ORDER BY published DESC, source_order ASC, id ASC",
			feedID, audioURL,
		)
		if err != nil {
			return "", false, err
		}
		var urlMatch string
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				rows.Close()
				return "", false, err
			}
			var ep model.PodcastEpisode
			if json.Unmarshal([]byte(raw), &ep) == nil && ep.URL == audioURL {
				if guid == "" || ep.GUID == "" || ep.GUID == guid {
					urlMatch = id
					break
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", false, err
		}
		rows.Close()
		if urlMatch != "" {
			return urlMatch, true, nil
		}
	}
	return "", false, nil
}

// QueryPodcastLibrary runs a consistent paginated query across podcast collections.
func (s *Store) QueryPodcastLibrary(ctx context.Context, q model.PodcastLibraryQuery) (model.PodcastEpisodePage, error) {
	return s.queryPodcastLibrary(ctx, q, false, nil)
}

// QuerySubscribedEpisodes enforces the subscription boundary inside the
// same snapshot used for filtering, counting and pagination.
func (s *Store) QuerySubscribedEpisodes(ctx context.Context, q model.PodcastLibraryQuery, ids []string) (model.PodcastEpisodePage, error) {
	return s.queryPodcastLibrary(ctx, q, true, ids)
}

func (s *Store) queryPodcastLibrary(ctx context.Context, q model.PodcastLibraryQuery, subscribed bool, ids []string) (model.PodcastEpisodePage, error) {
	var page model.PodcastEpisodePage
	err := s.withReadTx(ctx, func(tx *sql.Tx) error {
		view := q.View
		if view == "" {
			view = "all"
		}
		limit := q.Limit
		if limit <= 0 {
			limit = 100
		} else if limit > 500 {
			limit = 500
		}
		offset := max(0, q.Offset)

		var feedTitle string
		var singleFeed *feedMeta
		if q.FeedID != "" && !subscribed {
			feed, err := getPodcastFeedTx(tx, q.FeedID)
			if err != nil {
				return err
			}
			feedTitle = feed.Title
			singleFeed = &feedMeta{title: feed.Title, author: feed.Author, image: feed.Image}
		}

		var clauses []string
		var args []any
		from := "FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id"
		if singleFeed != nil && view != "inbox" {
			from = "FROM podcast_episodes e"
		}
		if subscribed || view == "inbox" {
			clauses = append(clauses, "f.subscribed = 1")
		}
		if subscribed {
			if len(ids) > 0 {
				raw, err := json.Marshal(ids)
				if err != nil {
					return err
				}
				clauses = append(clauses, "e.id IN (SELECT value FROM json_each(?))")
				args = append(args, string(raw))
			}
			if view == "queue" {
				from += " JOIN podcast_queue pq ON pq.episode_id = e.id"
			}
		}
		switch view {
		case "saved":
			from += " JOIN podcast_saved sv ON sv.episode_id = e.id"
		case "inbox":
			from += " JOIN podcast_inbox ib ON ib.episode_id = e.id"
		case "continue":
			clauses = append(clauses, "p.completed = 0 AND p.position_ms > 0")
			from += " JOIN podcast_progress p ON p.episode_id = e.id"
		case "history":
			from += ` JOIN (SELECT episode_id, MAX(played_at) AS played_at
				FROM podcast_history GROUP BY episode_id) h ON h.episode_id = e.id`
		default:
			if !subscribed && q.FeedID == "" {
				clauses = append(clauses, "f.subscribed = 1")
			}
		}
		if view != "continue" && (!q.DownloadedOnly || q.Status != "") {
			from += " LEFT JOIN podcast_progress p ON p.episode_id = e.id"
		}
		if q.DownloadedOnly {
			if view == "all" && q.FeedID == "" && !subscribed {
				from = "FROM podcast_downloads d CROSS JOIN podcast_episodes e ON e.id = d.episode_id JOIN podcast_feeds f ON f.id = e.feed_id"
				if q.Status != "" {
					from += " LEFT JOIN podcast_progress p ON p.episode_id = e.id"
				}
			} else {
				from += " JOIN podcast_downloads d ON d.episode_id = e.id"
			}
			clauses = append(clauses, completeMediaMatchSQL)
		} else {
			from += " LEFT JOIN podcast_downloads d ON d.episode_id = e.id"
		}

		if q.FeedID != "" {
			clauses = append(clauses, "e.feed_id = ?")
			args = append(args, q.FeedID)
		}
		if needle := strings.ToLower(strings.TrimSpace(q.Query)); needle != "" {
			if canUseFTSQuery(needle) {
				matched, err := queryInt64Slice(ctx, tx, 64,
					"SELECT rowid FROM podcast_episodes_fts WHERE podcast_episodes_fts MATCH ? LIMIT ?",
					ftsPhraseQuery(needle), ftsSparseCap+1)
				if err != nil {
					return err
				}
				if len(matched) == 0 {
					page = model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: 0, Offset: offset, FeedTitle: feedTitle}
					return nil
				}
				if len(matched) <= ftsSparseCap {
					ph, ridArgs := inPlaceholders(matched)
					clauses = append(clauses, "e.rowid IN ("+ph+")", "instr(e.title_lower, ?) > 0")
					args = append(args, ridArgs...)
					args = append(args, needle)
				} else {
					clauses = append(clauses, "e.rowid IN (SELECT rowid FROM podcast_episodes_fts WHERE podcast_episodes_fts MATCH ?)")
					args = append(args, ftsPhraseQuery(needle))
				}
			} else {
				clauses = append(clauses, "instr(e.title_lower, ?) > 0")
				args = append(args, needle)
			}
		}
		if cond := progressStatusClause(q.Status); cond != "" {
			clauses = append(clauses, cond)
		}
		where := ""
		if len(clauses) > 0 {
			where = "WHERE " + strings.Join(clauses, " AND ")
		}

		var orderBy string
		switch view {
		case "history":
			orderBy = "ORDER BY h.played_at DESC, e.id ASC"
		case "continue":
			orderBy = "ORDER BY p.updated_at DESC, e.id ASC"
		default:
			switch q.Sort {
			case "oldest":
				orderBy = "ORDER BY (e.published = '') ASC, e.published ASC, e.source_order ASC, e.id ASC"
			case "title":
				orderBy = "ORDER BY e.title_lower ASC, e.id ASC"
			default: // newest
				orderBy = "ORDER BY e.published DESC, e.source_order ASC, e.id ASC"
			}
		}
		if subscribed && view == "queue" {
			orderBy = "ORDER BY pq.position ASC"
		}

		if q.DownloadedOnly {
			rows, err := tx.QueryContext(ctx, "SELECT e.id, d.file_path "+from+" "+where+" "+orderBy, args...)
			if err != nil {
				return err
			}
			checker := newOfflineFileChecker(s.statFile)
			pageIDs := make([]string, 0, limit)
			total := 0
			for rows.Next() {
				var id, path string
				if err := rows.Scan(&id, &path); err != nil {
					rows.Close()
					return err
				}
				if !checker.valid(path) {
					continue
				}
				if total >= offset && len(pageIDs) < limit {
					pageIDs = append(pageIDs, id)
				}
				total++
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			page, err = hydrateEpisodePageByIDs(ctx, tx, pageIDs, total, offset, feedTitle, checker, singleFeed)
			return err
		}

		countFrom := from
		if view == "all" && q.Status == "" {
			if q.FeedID != "" && !subscribed {
				countFrom = "FROM podcast_episodes e"
			} else {
				countFrom = "FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id"
			}
		}
		var total int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) "+countFrom+" "+where, args...).Scan(&total); err != nil {
			return err
		}
		if offset >= total {
			page = model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: total, Offset: offset, FeedTitle: feedTitle}
			return nil
		}

		selectCols := episodeDetailSelectCols
		if singleFeed != nil {
			selectCols = episodeDetailSingleFeedCols
		}
		rows, err := tx.QueryContext(ctx, selectCols+"\n\t\t"+from+" "+where+" "+orderBy+" LIMIT ? OFFSET ?", append(args, limit, offset)...)
		if err != nil {
			return err
		}
		defer rows.Close()

		items, err := scanEpisodeRows(rows, min(limit, total-offset), nil, singleFeed)
		if err != nil {
			return err
		}
		page = model.PodcastEpisodePage{
			Items:     items,
			Total:     total,
			Offset:    offset,
			HasMore:   offset+len(items) < total,
			FeedTitle: feedTitle,
		}
		return nil
	})
	return page, err
}

type feedMeta struct {
	title  string
	author string
	image  string
}

func lookupFeedMeta(feedID, feedRaw string, feedCache map[string]feedMeta) feedMeta {
	if meta, ok := feedCache[feedID]; ok {
		return meta
	}
	var feed model.PodcastFeed
	_ = json.Unmarshal([]byte(feedRaw), &feed)
	meta := feedMeta{title: feed.Title, author: feed.Author, image: feed.Image}
	if feedCache != nil {
		feedCache[feedID] = meta
	}
	return meta
}

func scanEpisodeRow(rows *sql.Rows, feedCache map[string]feedMeta, checker *offlineFileChecker) (model.PodcastEpisodeDetail, error) {
	var feedID, epRaw, feedRaw string
	var posMs, obsDurMs, completed sql.NullInt64
	var saved, queued, inInbox int
	var dlRaw sql.NullString
	if err := rows.Scan(&feedID, &epRaw, &feedRaw, &posMs, &obsDurMs, &completed, &saved, &queued, &inInbox, &dlRaw); err != nil {
		return model.PodcastEpisodeDetail{}, err
	}
	meta := lookupFeedMeta(feedID, feedRaw, feedCache)
	return decodeEpisodeDetail(epRaw, posMs, obsDurMs, completed, meta.title, meta.author, meta.image, saved, queued, inInbox, dlRaw, checker)
}

// ---- progress, history, saved, inbox, batch mark ----

func (s *Store) withMatchingEpisodeMediaTx(episodeID string, expectedMedia model.PodcastEpisodeMedia, fn func(*sql.Tx) error) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		media, found, err := lookupAudioMediaTx(tx, episodeID)
		if err != nil || !found {
			return err
		}
		if expectedMedia.URL != "" && media != expectedMedia {
			return nil
		}
		return fn(tx)
	})
}

// SavePodcastProgress persists playback position & completion only if the
// episode's media fingerprint still matches expectedMedia (if non-empty URL).
func (s *Store) SavePodcastProgress(episodeID string, expectedMedia model.PodcastEpisodeMedia, positionMs, durationMs int64, completed bool) error {
	positionMs = max(0, positionMs)
	durationMs = max(0, durationMs)
	return s.withMatchingEpisodeMediaTx(episodeID, expectedMedia, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at)
			VALUES(?, ?, ?, ?, ?)
			ON CONFLICT(episode_id) DO UPDATE SET
				position_ms = excluded.position_ms,
				duration_ms = CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE podcast_progress.duration_ms END,
				completed = CASE WHEN excluded.completed != 0 THEN 1 ELSE podcast_progress.completed END,
				updated_at = excluded.updated_at
		`, episodeID, positionMs, durationMs, boolToInt(completed), nowRFC3339())
		return err
	})
}

// ResetPodcastProgress starts a fresh playthrough at positionMs (clearing completed)
// when replaying from start or replaying a completed episode, guarded by expectedMedia.
func (s *Store) ResetPodcastProgress(episodeID string, expectedMedia model.PodcastEpisodeMedia, positionMs int64) error {
	positionMs = max(0, positionMs)
	return s.withMatchingEpisodeMediaTx(episodeID, expectedMedia, func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at)
			VALUES(?, ?, 0, 0, ?)
			ON CONFLICT(episode_id) DO UPDATE SET
				position_ms = excluded.position_ms,
				completed = 0,
				updated_at = excluded.updated_at
		`, episodeID, positionMs, nowRFC3339())
		return err
	})
}

// MarkPodcastEpisodesBatch marks one or more episodes played or unplayed.
func (s *Store) MarkPodcastEpisodesBatch(episodeIDs []string, played bool) (int, error) {
	rep, err := s.markPodcastEpisodes(context.Background(), episodeIDs, played, false)
	return rep.Updated, err
}

// AddPodcastPlay atomically records an episode play in podcast_history (trimmed to 2000 rows).
func (s *Store) AddPodcastPlay(episodeID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO podcast_history(episode_id, played_at) SELECT id, ?2 FROM podcast_episodes WHERE id = ?1", episodeID, nowRFC3339()); err != nil {
			return err
		}
		return trimHistoryTx(tx, "podcast_history", 2000)
	})
}

// SavePodcastEpisode toggles "Saved / Listen Later" membership for an episode.
func (s *Store) SavePodcastEpisode(episodeID string, saved bool) error {
	_, err := s.SetPodcastEpisodeSaved(context.Background(), episodeID, saved)
	return err
}

// IsPodcastSaved reports whether episodeID is marked as Saved / Listen Later.
func (s *Store) IsPodcastSaved(episodeID string) (bool, error) {
	var exists int
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM podcast_saved WHERE episode_id = ?)", episodeID).Scan(&exists)
	return exists != 0, err
}

// DismissPodcastInbox removes an episode from the inbox without altering progress.
func (s *Store) DismissPodcastInbox(episodeID string) error {
	_, err := s.db.Exec("DELETE FROM podcast_inbox WHERE episode_id = ?", episodeID)
	return err
}

// ---- queue ----

// ListPodcastQueue returns queued episodes in playback order.
func (s *Store) ListPodcastQueue() ([]model.PodcastEpisodeDetail, error) {
	rows, err := s.db.Query(`
		SELECT e.feed_id, e.json, f.json, p.position_ms, p.duration_ms, p.completed,
		       EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id),
		       1,
		       EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id),
		       d.json
		FROM podcast_queue q
		JOIN podcast_episodes e ON e.id = q.episode_id
		JOIN podcast_feeds f ON f.id = e.feed_id
		LEFT JOIN podcast_progress p ON p.episode_id = e.id
		LEFT JOIN podcast_downloads d ON d.episode_id = e.id
		ORDER BY q.position ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEpisodeRows(rows, 0, nil, nil)
}

// PodcastQueueCount returns the number of episodes in the queue without
// loading or deserializing episode JSON blobs.
func (s *Store) PodcastQueueCount() (int, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM podcast_queue").Scan(&n)
	return n, err
}

func queueIDsTx(tx *sql.Tx) ([]string, error) {
	return queryStringSlice(tx, "SELECT episode_id FROM podcast_queue ORDER BY position ASC")
}

func writeQueueIDsTx(tx *sql.Tx, ids []string) error {
	if _, err := tx.Exec("DELETE FROM podcast_queue"); err != nil {
		return err
	}
	for i, id := range ids {
		if _, err := tx.Exec("INSERT INTO podcast_queue(episode_id, position) VALUES(?, ?)", id, i); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) mutateQueueTx(requireEpisodeID string, fn func(ids []string) ([]string, bool, error)) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		if requireEpisodeID != "" {
			var exists int
			if err := tx.QueryRow("SELECT 1 FROM podcast_episodes WHERE id = ?", requireEpisodeID).Scan(&exists); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrPodcastNotFound
				}
				return err
			}
		}
		ids, err := queueIDsTx(tx)
		if err != nil {
			return err
		}
		out, changed, err := fn(ids)
		if err != nil || !changed {
			return err
		}
		return writeQueueIDsTx(tx, out)
	})
}

// PodcastQueueAdd appends an episode to the queue if not already present.
func (s *Store) PodcastQueueAdd(episodeID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRow("SELECT 1 FROM podcast_episodes WHERE id = ?", episodeID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrPodcastNotFound
			}
			return err
		}
		_, err := tx.Exec(
			"INSERT OR IGNORE INTO podcast_queue(episode_id, position) VALUES(?, COALESCE((SELECT MAX(position) + 1 FROM podcast_queue), 0))",
			episodeID,
		)
		return err
	})
}

// PodcastQueueNext inserts (or moves) episodeID right after afterEpisodeID
// (or at position 0 if afterEpisodeID is empty or not in the queue).
func (s *Store) PodcastQueueNext(episodeID, afterEpisodeID string) error {
	return s.mutateQueueTx(episodeID, func(ids []string) ([]string, bool, error) {
		if afterEpisodeID == episodeID {
			if slices.Contains(ids, episodeID) {
				return nil, false, nil
			}
			afterEpisodeID = ""
		}
		filtered := make([]string, 0, len(ids)+1)
		for _, id := range ids {
			if id != episodeID {
				filtered = append(filtered, id)
			}
		}
		insertAt := 0
		if afterEpisodeID != "" {
			if idx := slices.Index(filtered, afterEpisodeID); idx >= 0 {
				insertAt = idx + 1
			}
		}
		return slices.Insert(filtered, insertAt, episodeID), true, nil
	})
}

// PodcastQueueRemove deletes one episode from the queue.
func (s *Store) PodcastQueueRemove(episodeID string) error {
	_, err := s.db.Exec("DELETE FROM podcast_queue WHERE episode_id = ?", episodeID)
	return err
}

// PodcastQueueMove moves episodeID to 0-based index toIndex.
func (s *Store) PodcastQueueMove(episodeID string, toIndex int) error {
	return s.mutateQueueTx("", func(ids []string) ([]string, bool, error) {
		idx := slices.Index(ids, episodeID)
		if idx < 0 {
			return nil, false, ErrPodcastNotFound
		}
		filtered := slices.Delete(ids, idx, idx+1)
		toIndex = max(0, min(toIndex, len(filtered)))
		return slices.Insert(filtered, toIndex, episodeID), true, nil
	})
}

// PodcastQueueClear empties the queue.
func (s *Store) PodcastQueueClear() error {
	_, err := s.ClearPodcastQueueWithCount(context.Background())
	return err
}

// PodcastQueueConsume removes episodeID from the queue when played in queue mode
// and returns the next episode ID that follows it (if any).
func (s *Store) PodcastQueueConsume(episodeID string) (string, error) {
	var nextID string
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		var pos int
		err := tx.QueryRow("SELECT position FROM podcast_queue WHERE episode_id = ?", episodeID).Scan(&pos)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRow("SELECT episode_id FROM podcast_queue WHERE position > ? ORDER BY position ASC LIMIT 1", pos).Scan(&nextID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.Exec("DELETE FROM podcast_queue WHERE episode_id = ?", episodeID)
		return err
	})
	return nextID, err
}

// ---- bookmarks ----

// ListPodcastBookmarks returns all bookmarks for an episode sorted by position.
func (s *Store) ListPodcastBookmarks(episodeID string) ([]model.PodcastBookmark, error) {
	rows, err := s.db.Query("SELECT id, episode_id, position_ms, note FROM podcast_bookmarks WHERE episode_id = ? ORDER BY position_ms ASC, id ASC", episodeID)
	if err != nil {
		return nil, err
	}
	return scanBookmarks(rows)
}

func scanBookmarks(rows *sql.Rows) ([]model.PodcastBookmark, error) {
	defer rows.Close()
	out := make([]model.PodcastBookmark, 0)
	for rows.Next() {
		var b model.PodcastBookmark
		if err := rows.Scan(&b.ID, &b.EpisodeID, &b.PositionMs, &b.Note); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ---- downloads ----

func savePodcastDownloadTx(tx *sql.Tx, dl model.PodcastDownload) error {
	raw, err := json.Marshal(dl)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`
		INSERT INTO podcast_downloads(episode_id, state, enqueued_at, download_url, media_url, media_bytes, media_duration_ms, file_path, json)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(episode_id) DO UPDATE SET
			state = excluded.state,
			enqueued_at = excluded.enqueued_at,
			download_url = excluded.download_url,
			media_url = excluded.media_url,
			media_bytes = excluded.media_bytes,
			media_duration_ms = excluded.media_duration_ms,
			file_path = excluded.file_path,
			json = excluded.json
	`, dl.EpisodeID, dl.State, dl.EnqueuedAt, dl.URL, dl.Media.URL, dl.Media.Bytes, dl.Media.DurationMs, dl.Path, string(raw))
	return err
}

// GetPodcastDownload returns the download row for episodeID, if any.
func (s *Store) GetPodcastDownload(episodeID string) (model.PodcastDownload, bool, error) {
	var raw string
	err := s.db.QueryRow("SELECT json FROM podcast_downloads WHERE episode_id = ?", episodeID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastDownload{}, false, nil
	}
	if err != nil {
		return model.PodcastDownload{}, false, err
	}
	var dl model.PodcastDownload
	if err := json.Unmarshal([]byte(raw), &dl); err != nil {
		return model.PodcastDownload{}, false, err
	}
	return dl, true, nil
}

// SavePodcastDownload upserts a download record.
func (s *Store) SavePodcastDownload(dl model.PodcastDownload) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		return savePodcastDownloadTx(tx, dl)
	})
}

func (s *Store) updateDownloadTx(episodeID string, fn func(cur model.PodcastDownload) (model.PodcastDownload, bool)) (model.PodcastDownload, bool, error) {
	var updated model.PodcastDownload
	var changed bool
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		var existingRaw string
		err := tx.QueryRow("SELECT json FROM podcast_downloads WHERE episode_id = ?", episodeID).Scan(&existingRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var cur model.PodcastDownload
		if err := json.Unmarshal([]byte(existingRaw), &cur); err != nil {
			return err
		}
		next, ok := fn(cur)
		if !ok {
			return nil
		}
		if err := savePodcastDownloadTx(tx, next); err != nil {
			return err
		}
		updated, changed = next, true
		return nil
	})
	return updated, changed, err
}

// UpdatePodcastDownloadCAS saves dl only if the persisted row is still an active
// downloading record with the same Generation, returning false when superseded
// by pause/cancel/remove/re-enqueue.
func (s *Store) UpdatePodcastDownloadCAS(dl model.PodcastDownload) (bool, error) {
	_, ok, err := s.updateDownloadTx(dl.EpisodeID, func(cur model.PodcastDownload) (model.PodcastDownload, bool) {
		if cur.Generation != dl.Generation || cur.State != model.DownloadDownloading {
			return model.PodcastDownload{}, false
		}
		return dl, true
	})
	return ok, err
}

// ClaimPodcastDownload atomically transitions a queued/downloading row to
// downloading and bumps its Generation.
func (s *Store) ClaimPodcastDownload(expected model.PodcastDownload) (model.PodcastDownload, bool, error) {
	return s.updateDownloadTx(expected.EpisodeID, func(cur model.PodcastDownload) (model.PodcastDownload, bool) {
		if cur.Generation != expected.Generation || (cur.State != model.DownloadQueued && cur.State != model.DownloadDownloading) {
			return model.PodcastDownload{}, false
		}
		cur.State = model.DownloadDownloading
		cur.Error = ""
		cur.RetryAt = ""
		cur.BytesPerSecond = 0
		cur.Generation++
		return cur, true
	})
}

// ListPodcastDownloads returns enriched episode details for all non-removed downloads.
func (s *Store) ListPodcastDownloads() ([]model.PodcastEpisodeDetail, error) {
	rows, err := s.db.Query(episodeDetailSelectCols + `
		FROM podcast_downloads d
		JOIN podcast_episodes e ON e.id = d.episode_id
		JOIN podcast_feeds f ON f.id = e.feed_id
		LEFT JOIN podcast_progress p ON p.episode_id = e.id
		WHERE d.state != 'removed'` + downloadOrderSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEpisodeRows(rows, 0, nil, nil)
}

// QueryPodcastDownloads returns a bounded, context-aware page of non-removed
// podcast downloads ordered identically to ListPodcastDownloads.
func (s *Store) QueryPodcastDownloads(ctx context.Context, stateFilter string, limit, offset int) (model.PodcastEpisodePage, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset = max(0, offset)
	stateFilter = strings.TrimSpace(stateFilter)
	if stateFilter == model.DownloadRemoved {
		return model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: 0, Offset: offset}, nil
	}

	var page model.PodcastEpisodePage
	err := s.withReadTx(ctx, func(tx *sql.Tx) error {
		switch stateFilter {
		case model.DownloadComplete, model.DownloadStale:
			wantComplete := stateFilter == model.DownloadComplete
			candidateWhere := "WHERE d.state IN ('complete', 'stale')"
			candidateOrder := "ORDER BY CASE d.state WHEN 'complete' THEN 4 ELSE 5 END, d.enqueued_at DESC, d.episode_id ASC"
			if wantComplete {
				candidateWhere = "WHERE " + completeMediaMatchSQL
				candidateOrder = "ORDER BY d.enqueued_at DESC, d.episode_id ASC"
			}
			candidateSQL := fmt.Sprintf(`
				SELECT d.episode_id, d.state, d.file_path,
				       CASE WHEN %s THEN 1 ELSE 0 END AS media_ok
				FROM podcast_downloads d
				JOIN podcast_episodes e ON e.id = d.episode_id
				JOIN podcast_feeds f ON f.id = e.feed_id
				%s %s
			`, completeMediaMatchSQL, candidateWhere, candidateOrder)
			rows, err := tx.QueryContext(ctx, candidateSQL)
			if err != nil {
				return err
			}
			checker := newOfflineFileChecker(s.statFile)
			pageIDs := make([]string, 0, limit)
			total := 0
			for rows.Next() {
				if err := ctx.Err(); err != nil {
					rows.Close()
					return err
				}
				var id, state, path string
				var mediaOK int
				if err := rows.Scan(&id, &state, &path, &mediaOK); err != nil {
					rows.Close()
					return err
				}
				if (state == model.DownloadComplete && mediaOK != 0 && checker.valid(path)) != wantComplete {
					continue
				}
				if total >= offset && len(pageIDs) < limit {
					pageIDs = append(pageIDs, id)
				}
				total++
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			page, err = hydrateEpisodePageByIDs(ctx, tx, pageIDs, total, offset, "", checker, nil)
			return err

		default:
			const baseFrom = `FROM podcast_downloads d
				JOIN podcast_episodes e ON e.id = d.episode_id
				JOIN podcast_feeds f ON f.id = e.feed_id`
			where := "WHERE d.state != 'removed'"
			var args []any
			if stateFilter != "" {
				where = "WHERE d.state = ?"
				args = append(args, stateFilter)
			}
			var total int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) "+baseFrom+" "+where, args...).Scan(&total); err != nil {
				return err
			}
			if offset >= total {
				page = model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: total, Offset: offset}
				return nil
			}
			rows, err := tx.QueryContext(ctx,
				episodeDetailSelectCols+"\n\t\t"+baseFrom+" LEFT JOIN podcast_progress p ON p.episode_id = e.id "+where+downloadOrderSQL+" LIMIT ? OFFSET ?",
				append(args, limit, offset)...)
			if err != nil {
				return err
			}
			defer rows.Close()
			items, err := scanEpisodeRows(rows, min(limit, total-offset), newOfflineFileChecker(s.statFile), nil)
			if err != nil {
				return err
			}
			page = model.PodcastEpisodePage{
				Items:   items,
				Total:   total,
				Offset:  offset,
				HasMore: offset+len(items) < total,
			}
			return nil
		}
	})
	return page, err
}

// ListRawPodcastDownloads returns raw download records (excluding removed).
func (s *Store) ListRawPodcastDownloads() ([]model.PodcastDownload, error) {
	rows, err := s.db.Query("SELECT json FROM podcast_downloads WHERE state != 'removed' ORDER BY enqueued_at ASC, episode_id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.PodcastDownload, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var dl model.PodcastDownload
		if json.Unmarshal([]byte(raw), &dl) == nil {
			out = append(out, dl)
		}
	}
	return out, rows.Err()
}

const downloadUsageSelectSQL = `
	SELECT d.json,
	       COALESCE(p.completed, 0),
	       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = d.episode_id)
	FROM podcast_downloads d
	LEFT JOIN podcast_progress p ON p.episode_id = d.episode_id
`

func scanDownloadUsage(scanner interface{ Scan(...any) error }) (model.PodcastDownloadUsage, error) {
	var raw string
	var completed, inQueue int
	if err := scanner.Scan(&raw, &completed, &inQueue); err != nil {
		return model.PodcastDownloadUsage{}, err
	}
	var dl model.PodcastDownload
	if err := json.Unmarshal([]byte(raw), &dl); err != nil {
		return model.PodcastDownloadUsage{}, err
	}
	return model.PodcastDownloadUsage{
		Download:  dl,
		Completed: completed != 0,
		InQueue:   inQueue != 0,
	}, nil
}

// ListPodcastDownloadUsage returns all non-removed downloads ordered oldest-first
// along with each episode's played completion and queue membership flags.
func (s *Store) ListPodcastDownloadUsage() ([]model.PodcastDownloadUsage, error) {
	rows, err := s.db.Query(downloadUsageSelectSQL + " WHERE d.state != 'removed' ORDER BY d.enqueued_at ASC, d.episode_id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.PodcastDownloadUsage, 0)
	for rows.Next() {
		u, err := scanDownloadUsage(rows)
		if err != nil {
			var syntaxErr *json.SyntaxError
			var typeErr *json.UnmarshalTypeError
			if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
				continue
			}
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// GetPodcastDownloadUsage returns the live download row plus played/queue flags
// for a single episode.
func (s *Store) GetPodcastDownloadUsage(episodeID string) (model.PodcastDownloadUsage, bool, error) {
	u, err := scanDownloadUsage(s.db.QueryRow(downloadUsageSelectSQL+" WHERE d.episode_id = ?", episodeID))
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastDownloadUsage{}, false, nil
	}
	if err != nil {
		return model.PodcastDownloadUsage{}, false, err
	}
	return u, true, nil
}

// ScheduledPodcastDownloads returns queued/downloading rows in FIFO order plus
// completed rows eligible for per-show auto_cleanup.
func (s *Store) ScheduledPodcastDownloads() ([]model.PodcastDownload, error) {
	rows, err := s.db.Query(`
		SELECT d.json, (d.state = 'complete') AS is_cleanup
		FROM podcast_downloads d
		JOIN podcast_episodes e ON e.id = d.episode_id
		LEFT JOIN podcast_progress p ON p.episode_id = e.id
		LEFT JOIN meta m ON m.key = 'podcast_settings:' || e.feed_id
		WHERE d.state IN ('queued', 'downloading')
		   OR (
		       d.state = 'complete'
		       AND COALESCE(p.completed, 0) = 1
		       AND m.value IS NOT NULL
		       AND json_extract(m.value, '$.autoCleanup') = 1
		       AND NOT EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id)
		   )
		ORDER BY d.enqueued_at ASC, d.rowid ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.PodcastDownload, 0)
	for rows.Next() {
		var raw string
		var cleanup int
		if err := rows.Scan(&raw, &cleanup); err != nil {
			return nil, err
		}
		var dl model.PodcastDownload
		if json.Unmarshal([]byte(raw), &dl) == nil {
			dl.Cleanup = cleanup != 0
			out = append(out, dl)
		}
	}
	return out, rows.Err()
}

// HasSimilarSubscribedEpisode reports weak evidence only. Neither an enclosure
// nor a GUID shared across shows establishes recording identity.
// Uses two conditional indexed probes instead of an OR to leverage
// idx_podcast_episodes_identity and idx_podcast_episodes_url.
func (s *Store) HasSimilarSubscribedEpisode(ctx context.Context, excludeFeed, guid, media string) (bool, error) {
	if guid != "" {
		var found bool
		err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id
			WHERE e.identity = ? AND f.subscribed = 1 AND f.id <> ?)`,
			"guid:"+guid, excludeFeed).Scan(&found)
		if err != nil || found {
			return found, err
		}
	}
	if media != "" {
		var found bool
		err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id
			WHERE e.enclosure_url = ? AND f.subscribed = 1 AND f.id <> ?)`,
			media, excludeFeed).Scan(&found)
		return found, err
	}
	return false, nil
}
