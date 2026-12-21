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

// SavePodcastShowSettings validates and persists per-show settings.
func (s *Store) SavePodcastShowSettings(feedID string, cfg model.PodcastShowSettings) (model.PodcastShowSettings, error) {
	if err := cfg.Validate(); err != nil {
		return model.PodcastShowSettings{}, err
	}
	if _, err := s.GetPodcastFeed(feedID); err != nil {
		return model.PodcastShowSettings{}, err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return model.PodcastShowSettings{}, err
	}
	if err := s.SetMeta("podcast_settings:"+feedID, string(data)); err != nil {
		return model.PodcastShowSettings{}, err
	}
	return cfg, nil
}

// PatchPodcastShowSettings serializes read-modify-write against other patches,
// full saves and unsubscriptions using the store's immediate transactions.
func (s *Store) PatchPodcastShowSettings(ctx context.Context, feedID string, apply func(*model.PodcastShowSettings) error) (model.PodcastShowSettings, error) {
	var cfg model.PodcastShowSettings
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return cfg, err
	}
	defer tx.Rollback()
	feed, err := getPodcastFeedTx(tx, feedID)
	if err != nil {
		return cfg, err
	}
	if !feed.Subscribed {
		return cfg, ErrPodcastNotFound
	}
	key := "podcast_settings:" + feedID
	var raw string
	err = tx.QueryRow("SELECT value FROM meta WHERE key = ?", key).Scan(&raw)
	if err == nil {
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			return cfg, err
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return cfg, err
	}
	if err := apply(&cfg); err != nil {
		return cfg, err
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return cfg, err
	}
	if _, err := tx.Exec("INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(data)); err != nil {
		return cfg, err
	}
	return cfg, tx.Commit()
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
	rows, err := s.db.QueryContext(ctx, `
		SELECT f.json,
		       COALESCE(u.unplayed, 0),
		       COALESCE(u.total, 0),
		       COALESCE(m.value, '')
		FROM podcast_feeds f
		LEFT JOIN (
			SELECT e.feed_id,
			       COUNT(*) AS total,
			       SUM(CASE WHEN COALESCE(p.completed, 0) = 0 THEN 1 ELSE 0 END) AS unplayed
			FROM podcast_episodes e
			LEFT JOIN podcast_progress p ON p.episode_id = e.id
			WHERE (? = '' OR e.feed_id = ?)
			GROUP BY e.feed_id
		) u ON u.feed_id = f.id
		LEFT JOIN meta m ON m.key = 'podcast_settings:' || f.id
		WHERE f.subscribed = 1 AND (? = '' OR f.id = ?)
		ORDER BY f.id
	`, id, id, id, id)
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

func sortFeedsByTitle(feeds []model.PodcastFeed) {
	if len(feeds) < 2 {
		return
	}
	type keyed struct {
		feed model.PodcastFeed
		key  string
	}
	items := make([]keyed, len(feeds))
	for i, f := range feeds {
		items[i] = keyed{feed: f, key: strings.ToLower(f.Title)}
	}
	slices.SortFunc(items, func(a, b keyed) int {
		if c := cmp.Compare(a.key, b.key); c != 0 {
			return c
		}
		return cmp.Compare(a.feed.ID, b.feed.ID)
	})
	for i, it := range items {
		feeds[i] = it.feed
	}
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
		if aliasRows, aerr := q.Query("SELECT url FROM podcast_aliases WHERE feed_id = ? ORDER BY url", feedID); aerr == nil {
			for aliasRows.Next() {
				var u string
				if aliasRows.Scan(&u) == nil && u != "" {
					f.AliasURLs = append(f.AliasURLs, u)
				}
			}
			aliasRows.Close()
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

func (s *Store) subscribePodcast(preview model.PodcastPreview, requestedURL string, action *string, extraAliases ...string) (model.PodcastFeed, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return model.PodcastFeed{}, err
	}
	defer tx.Rollback()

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
			return model.PodcastFeed{}, err
		}
		if match {
			if ok && existing.ID != found.ID {
				return model.PodcastFeed{}, ErrPodcastURLConflict
			}
			existing, ok = found, true
			if action == nil {
				break
			}
		}
	}
	if action != nil {
		owner, err := appleFeedOwnerTx(tx, candidates)
		if err != nil {
			return model.PodcastFeed{}, err
		}
		if owner != "" {
			if ok && owner != existing.ID {
				return model.PodcastFeed{}, ErrPodcastURLConflict
			}
			if !ok {
				existing, err = getPodcastFeedTx(tx, owner)
				if err != nil {
					return model.PodcastFeed{}, err
				}
				ok = true
			}
		}
	}
	feed := preview.Feed
	if action != nil && ok {
		if existing.Subscribed {
			*action = "already_subscribed"
			return existing, nil
		}
		*action = "resubscribed"
	}
	if ok {
		feed.PublicOnly = feed.PublicOnly || existing.PublicOnly
		feed.ID = existing.ID
		feed.Revision = existing.Revision + 1
		if feed.Title == "" {
			feed.Title = existing.Title
		}
		if feed.Author == "" {
			feed.Author = existing.Author
		}
		if feed.Description == "" {
			feed.Description = existing.Description
		}
		if feed.Image == "" {
			feed.Image = existing.Image
		}
		if feed.Website == "" {
			feed.Website = existing.Website
		}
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

	// Prevent a permanent redirect from colliding with another feed's canonical
	// URL or recorded alias URL (mirroring RefreshMergePodcast).
	if feed.URL != "" {
		if owner, found, err := podcastFeedByURLTx(tx, feed.URL); err != nil {
			return model.PodcastFeed{}, err
		} else if found && owner.ID != feed.ID {
			return model.PodcastFeed{}, ErrPodcastURLConflict
		}
	}

	if err := writePodcastFeedTx(tx, feed); err != nil {
		return model.PodcastFeed{}, err
	}
	for _, alias := range candidates {
		if alias == "" {
			continue
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO podcast_aliases(url, feed_id) VALUES(?, ?)", alias, feed.ID); err != nil {
			return model.PodcastFeed{}, err
		}
	}
	var savedAliases []string
	aliasRows, err := tx.Query("SELECT url FROM podcast_aliases WHERE feed_id = ? ORDER BY url", feed.ID)
	if err != nil {
		return model.PodcastFeed{}, err
	}
	for aliasRows.Next() {
		var u string
		if err := aliasRows.Scan(&u); err != nil {
			aliasRows.Close()
			return model.PodcastFeed{}, err
		}
		if u != "" {
			savedAliases = append(savedAliases, u)
		}
	}
	if err := aliasRows.Err(); err != nil {
		aliasRows.Close()
		return model.PodcastFeed{}, err
	}
	aliasRows.Close()
	if _, err := mergePodcastEpisodesTx(tx, feed.ID, preview.Episodes, false); err != nil {
		return model.PodcastFeed{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.PodcastFeed{}, err
	}
	feed.AliasURLs = savedAliases
	return feed, nil
}

// ResubscribePodcast re-subscribes an existing feed locally without waiting for
// a network fetch, preserving stored episodes, progress, downloads, and aliases.
func (s *Store) ResubscribePodcast(feedID string, extraAliases ...string) (model.PodcastFeed, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return model.PodcastFeed{}, err
	}
	defer tx.Rollback()

	feed, err := getPodcastFeedTx(tx, feedID)
	if err != nil {
		return model.PodcastFeed{}, err
	}
	wasSubscribed := feed.Subscribed
	feed.Subscribed = true
	if !wasSubscribed {
		// Treat episodes published during the gap like an initial import.
		feed.InitialSyncPending = true
		feed.Error = ""
		feed.Failures = 0
		feed.RefreshedAt = ""
		feed.Revision++
		if err := writePodcastFeedTx(tx, feed); err != nil {
			return model.PodcastFeed{}, err
		}
	}
	for _, alias := range extraAliases {
		if alias == "" {
			continue
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO podcast_aliases(url, feed_id) VALUES(?, ?)", alias, feed.ID); err != nil {
			return model.PodcastFeed{}, err
		}
	}
	aliasRows, aerr := tx.Query("SELECT url FROM podcast_aliases WHERE feed_id = ? ORDER BY url", feed.ID)
	if aerr != nil {
		return model.PodcastFeed{}, aerr
	}
	var savedAliases []string
	for aliasRows.Next() {
		var u string
		if err := aliasRows.Scan(&u); err != nil {
			aliasRows.Close()
			return model.PodcastFeed{}, err
		}
		if u != "" {
			savedAliases = append(savedAliases, u)
		}
	}
	if err := aliasRows.Err(); err != nil {
		aliasRows.Close()
		return model.PodcastFeed{}, err
	}
	aliasRows.Close()
	if err := tx.Commit(); err != nil {
		return model.PodcastFeed{}, err
	}
	feed.AliasURLs = savedAliases
	return feed, nil
}

// UnsubscribePodcast marks a feed unsubscribed while preserving local progress,
// bookmarks, history, and offline downloads (matching radio-cli).
func (s *Store) UnsubscribePodcast(feedID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	feed, err := getPodcastFeedTx(tx, feedID)
	if err != nil {
		return err
	}
	if !feed.Subscribed {
		return ErrPodcastNotFound
	}
	feed.Subscribed = false
	feed.Revision++
	if err := writePodcastFeedTx(tx, feed); err != nil {
		return err
	}
	return tx.Commit()
}

// RefreshMergePodcast atomically merges a feed refresh result using optimistic
// revision checking. preview == nil means HTTP 304 Not Modified.
func (s *Store) RefreshMergePodcast(old model.PodcastFeed, preview *model.PodcastPreview) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	current, err := getPodcastFeedTx(tx, old.ID)
	if err != nil {
		return 0, err
	}
	if !current.Subscribed || current.Revision != old.Revision {
		return 0, nil
	}

	baseline := !current.InitialSyncPending
	feed := current
	if preview != nil {
		feed = preview.Feed
		if feed.Title == "" {
			feed.Title = current.Title
		}
		if feed.Author == "" {
			feed.Author = current.Author
		}
		if feed.Description == "" {
			feed.Description = current.Description
		}
		if feed.Image == "" {
			feed.Image = current.Image
		}
		if feed.Website == "" {
			feed.Website = current.Website
		}
	}
	feed.PublicOnly = current.PublicOnly
	feed.ID = old.ID
	feed.Subscribed = true
	feed.InitialSyncPending = false
	feed.Error = ""
	feed.Failures = 0
	feed.Revision = old.Revision + 1
	feed.RefreshedAt = nowRFC3339()

	// Prevent a permanent redirect from colliding with a different feed.
	if owner, found, err := podcastFeedByURLTx(tx, feed.URL); err != nil {
		return 0, err
	} else if found && owner.ID != feed.ID {
		return 0, ErrPodcastURLConflict
	}

	if err := writePodcastFeedTx(tx, feed); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("INSERT OR IGNORE INTO podcast_aliases(url, feed_id) VALUES(?, ?)", feed.URL, feed.ID); err != nil {
		return 0, err
	}
	if preview != nil {
		for _, alias := range preview.Feed.AliasURLs {
			if alias == "" {
				continue
			}
			if _, err := tx.Exec("INSERT OR IGNORE INTO podcast_aliases(url, feed_id) VALUES(?, ?)", alias, feed.ID); err != nil {
				return 0, err
			}
		}
	}

	newCount := 0
	if preview != nil {
		newCount, err = mergePodcastEpisodesTx(tx, feed.ID, preview.Episodes, baseline)
		if err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return newCount, nil
}

// RecordPodcastRefreshError updates failure count and last error without altering
// existing episodes.
func (s *Store) RecordPodcastRefreshError(old model.PodcastFeed, errMsg string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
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
	if err := writePodcastFeedTx(tx, current); err != nil {
		return err
	}
	return tx.Commit()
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
			rawBytes, err := json.Marshal(ep)
			if err != nil {
				return 0, err
			}
			newRaw := string(rawBytes)
			if newRaw == prev.raw {
				continue
			}
			var oldEp model.PodcastEpisode
			if json.Unmarshal([]byte(prev.raw), &oldEp) == nil {
				bytesChanged := oldEp.Bytes > 0 && ep.Bytes > 0 && oldEp.Bytes != ep.Bytes
				durChanged := oldEp.DurationMs > 0 && ep.DurationMs > 0 && oldEp.DurationMs != ep.DurationMs
				if bytesChanged || durChanged {
					if _, err := tx.Exec("UPDATE podcast_progress SET completed = 0 WHERE episode_id = ?", ep.ID); err != nil {
						return 0, err
					}
				}
			}
			if _, err := upsert.Exec(ep.ID, feedID, identity, strings.ToLower(ep.Title), ep.Published, ep.SourceOrder, ep.URL, ep.Bytes, ep.DurationMs, newRaw); err != nil {
				return 0, err
			}
			existing[identity] = existingRow{id: ep.ID, raw: newRaw}
			continue
		}

		ep.ID = uuid.NewString()
		rawBytes, err := json.Marshal(ep)
		if err != nil {
			return 0, err
		}
		newRaw := string(rawBytes)
		if _, err := upsert.Exec(ep.ID, feedID, identity, strings.ToLower(ep.Title), ep.Published, ep.SourceOrder, ep.URL, ep.Bytes, ep.DurationMs, newRaw); err != nil {
			return 0, err
		}
		existing[identity] = existingRow{id: ep.ID, raw: newRaw}

		// Older historical episodes backfilled when a fuller source (e.g. recovered RSS
		// after an Apple Lookup cap) appears must be stored without flooding Inbox or
		// triggering AutoDownload.
		isHistoricalBackfill := false
		if baseline && hasOldestExisting {
			if epTime, ok := parseEpisodeTime(ep.Published); ok && epTime.Before(oldestExistingTime) {
				isHistoricalBackfill = true
			}
		}
		if !baseline || isHistoricalBackfill {
			continue
		}
		newCount++

		if _, err := tx.Exec("INSERT OR IGNORE INTO podcast_inbox(episode_id) VALUES(?)", ep.ID); err != nil {
			return 0, err
		}
		if settings.AutoDownload {
			dl := model.PodcastDownload{
				EpisodeID:  ep.ID,
				State:      model.DownloadQueued,
				EnqueuedAt: nowRFC3339(),
				Generation: 1,
			}
			if err := savePodcastDownloadTx(tx, dl); err != nil {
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

// GetPodcastEpisode returns one enriched episode by ID.
func (s *Store) GetPodcastEpisode(episodeID string) (model.PodcastEpisodeDetail, error) {
	var epRaw, feedRaw string
	var posMs, obsDurMs, completed sql.NullInt64
	var saved, queued, inInbox int
	var dlRaw sql.NullString
	err := s.db.QueryRow(`
		SELECT e.json, f.json, p.position_ms, p.duration_ms, p.completed,
		       EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id),
		       d.json
		FROM podcast_episodes e
		JOIN podcast_feeds f ON f.id = e.feed_id
		LEFT JOIN podcast_progress p ON p.episode_id = e.id
		LEFT JOIN podcast_downloads d ON d.episode_id = e.id
		WHERE e.id = ?
	`, episodeID).Scan(&epRaw, &feedRaw, &posMs, &obsDurMs, &completed, &saved, &queued, &inInbox, &dlRaw)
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
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	defer tx.Rollback()

	view := q.View
	if view == "" {
		view = "all"
	}
	clauses := []string{}
	args := []any{}
	from := "FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id"
	if subscribed || view == "inbox" {
		clauses = append(clauses, "f.subscribed = 1")
	}
	if subscribed {
		if len(ids) > 0 {
			raw, err := json.Marshal(ids)
			if err != nil {
				return model.PodcastEpisodePage{}, err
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
		from += " JOIN podcast_downloads d ON d.episode_id = e.id"
		// Mirror PodcastDownload.MatchesMedia using the stored media columns.
		clauses = append(clauses, "d.state = 'complete'", "d.file_path != ''", "d.download_url != ''",
			"d.download_url = e.enclosure_url", "d.media_url = e.enclosure_url",
			"d.media_bytes = e.enclosure_bytes", "d.media_duration_ms = e.enclosure_duration_ms")
	} else {
		from += " LEFT JOIN podcast_downloads d ON d.episode_id = e.id"
	}

	var feedTitle string
	if q.FeedID != "" {
		if !subscribed {
			feed, err := getPodcastFeedTx(tx, q.FeedID)
			if err != nil {
				return model.PodcastEpisodePage{}, err
			}
			feedTitle = feed.Title
		}
		clauses = append(clauses, "e.feed_id = ?")
		args = append(args, q.FeedID)
	}
	if needle := strings.ToLower(strings.TrimSpace(q.Query)); needle != "" {
		clauses = append(clauses, "instr(e.title_lower, ?) > 0")
		args = append(args, needle)
	}
	switch q.Status {
	case "played":
		clauses = append(clauses, "COALESCE(p.completed, 0) = 1")
	case "unplayed":
		clauses = append(clauses, "COALESCE(p.completed, 0) = 0")
	case "progress":
		clauses = append(clauses, "COALESCE(p.completed, 0) = 0 AND COALESCE(p.position_ms, 0) > 0")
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
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	offset := max(0, q.Offset)

	var total int
	var checker *offlineFileChecker
	if q.DownloadedOnly {
		// Exact totals require checking all candidate paths. Read only IDs and
		// paths here and keep only the requested page for the detail query.
		candidateSQL := "SELECT e.id, d.file_path " + from + " " + where + " " + orderBy
		rows, err := tx.QueryContext(ctx, candidateSQL, args...)
		if err != nil {
			return model.PodcastEpisodePage{}, err
		}
		checker = newOfflineFileChecker(s.statFile)
		pageIDs := make([]string, 0, limit)
		for rows.Next() {
			var id, path string
			if err := rows.Scan(&id, &path); err != nil {
				rows.Close()
				return model.PodcastEpisodePage{}, err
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
			return model.PodcastEpisodePage{}, err
		}
		rows.Close()

		// json_each exposes the page order as an integer key. Drive indexed
		// episode lookups from this bounded list, even for deep offsets.
		ids, err := json.Marshal(pageIDs)
		if err != nil {
			return model.PodcastEpisodePage{}, err
		}
		from = `FROM json_each(?) page CROSS JOIN podcast_episodes e ON e.id = page.value
			JOIN podcast_feeds f ON f.id = e.feed_id
			LEFT JOIN podcast_progress p ON p.episode_id = e.id
			JOIN podcast_downloads d ON d.episode_id = e.id`
		where, orderBy = "", "ORDER BY page.key"
		args = []any{string(ids)}
	} else {
		countFrom := from
		if view == "all" && q.Status == "" {
			if q.FeedID != "" && !subscribed {
				countFrom = "FROM podcast_episodes e"
			} else {
				countFrom = "FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id"
			}
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) "+countFrom+" "+where, args...).Scan(&total); err != nil {
			return model.PodcastEpisodePage{}, err
		}
		orderBy += " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
	}
	if offset >= total {
		return model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: total, Offset: offset, FeedTitle: feedTitle}, nil
	}

	sqlStr := fmt.Sprintf(`
		SELECT e.json, f.json, p.position_ms, p.duration_ms, p.completed,
		       EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id),
		       d.json
		%s %s %s
	`, from, where, orderBy)
	rows, err := tx.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	defer rows.Close()

	items := make([]model.PodcastEpisodeDetail, 0, min(limit, total))
	feedCache := make(map[string]feedMeta)
	for rows.Next() {
		detail, err := scanEpisodeRow(rows, feedCache, checker)
		if err != nil {
			return model.PodcastEpisodePage{}, err
		}
		items = append(items, detail)
	}
	if err := rows.Err(); err != nil {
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

type feedMeta struct {
	title  string
	author string
	image  string
}

func lookupFeedMeta(feedRaw string, feedCache map[string]feedMeta) feedMeta {
	meta, ok := feedCache[feedRaw]
	if !ok {
		var feed model.PodcastFeed
		_ = json.Unmarshal([]byte(feedRaw), &feed)
		meta = feedMeta{title: feed.Title, author: feed.Author, image: feed.Image}
		if feedCache != nil {
			feedCache[feedRaw] = meta
		}
	}
	return meta
}

func scanEpisodeRow(rows *sql.Rows, feedCache map[string]feedMeta, checker *offlineFileChecker) (model.PodcastEpisodeDetail, error) {
	var epRaw, feedRaw string
	var posMs, obsDurMs, completed sql.NullInt64
	var saved, queued, inInbox int
	var dlRaw sql.NullString
	if err := rows.Scan(&epRaw, &feedRaw, &posMs, &obsDurMs, &completed, &saved, &queued, &inInbox, &dlRaw); err != nil {
		return model.PodcastEpisodeDetail{}, err
	}
	meta := lookupFeedMeta(feedRaw, feedCache)
	return decodeEpisodeDetail(epRaw, posMs, obsDurMs, completed, meta.title, meta.author, meta.image, saved, queued, inInbox, dlRaw, checker)
}

// ---- progress, history, saved, inbox, batch mark ----

func (s *Store) withMatchingEpisodeMediaTx(episodeID string, expectedMedia model.PodcastEpisodeMedia, fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var epRaw string
	err = tx.QueryRow("SELECT json FROM podcast_episodes WHERE id = ?", episodeID).Scan(&epRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var ep model.PodcastEpisode
	if err := json.Unmarshal([]byte(epRaw), &ep); err != nil {
		return err
	}
	if expectedMedia.URL != "" && ep.Media() != expectedMedia {
		return nil
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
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
	if len(episodeIDs) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	upsert, err := tx.Prepare(`
		INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(episode_id) DO UPDATE SET
			position_ms = excluded.position_ms,
			duration_ms = CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE podcast_progress.duration_ms END,
			completed = excluded.completed,
			updated_at = excluded.updated_at
	`)
	if err != nil {
		return 0, err
	}
	defer upsert.Close()

	now := nowRFC3339()
	count := 0
	const chunk = 400
	for start := 0; start < len(episodeIDs); start += chunk {
		batch := episodeIDs[start:min(start+chunk, len(episodeIDs))]
		// Deduplicate within chunk while preserving count for duplicate caller IDs?
		// Match original behavior: count each matching entry in episodeIDs.
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := tx.Query(`
			SELECT e.id, e.json, p.position_ms, p.duration_ms, p.completed
			FROM podcast_episodes e
			LEFT JOIN podcast_progress p ON p.episode_id = e.id
			WHERE e.id IN (`+placeholders+`)
		`, args...)
		if err != nil {
			return 0, err
		}
		loaded := make(map[string]model.PodcastEpisode, len(batch))
		for rows.Next() {
			var id, epRaw string
			var posMs, obsDurMs, comp sql.NullInt64
			if err := rows.Scan(&id, &epRaw, &posMs, &obsDurMs, &comp); err != nil {
				rows.Close()
				return 0, err
			}
			var ep model.PodcastEpisode
			if err := json.Unmarshal([]byte(epRaw), &ep); err != nil {
				continue
			}
			if posMs.Valid {
				ep.PositionMs = posMs.Int64
				ep.ObservedDurationMs = obsDurMs.Int64
				ep.Completed = comp.Int64 != 0
			}
			loaded[id] = ep
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, err
		}
		rows.Close()

		for _, id := range batch {
			ep, ok := loaded[id]
			if !ok {
				continue
			}
			ep.Mark(played)
			if _, err := upsert.Exec(ep.ID, ep.PositionMs, ep.ObservedDurationMs, boolToInt(ep.Completed), now); err != nil {
				return 0, err
			}
			loaded[id] = ep
			count++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

// AddPodcastPlay records an episode play in podcast_history (trimmed to 2000 rows).
func (s *Store) AddPodcastPlay(episodeID string) error {
	if _, err := s.db.Exec("INSERT INTO podcast_history(episode_id, played_at) VALUES(?, ?)", episodeID, nowRFC3339()); err != nil {
		return err
	}
	_, err := s.db.Exec("DELETE FROM podcast_history WHERE id NOT IN (SELECT id FROM podcast_history ORDER BY played_at DESC, id DESC LIMIT 2000)")
	return err
}

// SavePodcastEpisode toggles "Saved / Listen Later" membership for an episode.
func (s *Store) SavePodcastEpisode(episodeID string, saved bool) error {
	if _, err := s.GetPodcastEpisode(episodeID); err != nil {
		return err
	}
	if saved {
		_, err := s.db.Exec("INSERT OR IGNORE INTO podcast_saved(episode_id, saved_at) VALUES(?, ?)", episodeID, nowRFC3339())
		return err
	}
	_, err := s.db.Exec("DELETE FROM podcast_saved WHERE episode_id = ?", episodeID)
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
		SELECT e.json, f.json, p.position_ms, p.duration_ms, p.completed,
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
	out := make([]model.PodcastEpisodeDetail, 0)
	feedCache := make(map[string]feedMeta)
	for rows.Next() {
		d, err := scanEpisodeRow(rows, feedCache, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func queueIDsTx(tx *sql.Tx) ([]string, error) {
	rows, err := tx.Query("SELECT episode_id FROM podcast_queue ORDER BY position ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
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

// PodcastQueueAdd appends an episode to the queue if not already present.
func (s *Store) PodcastQueueAdd(episodeID string) error {
	if _, err := s.GetPodcastEpisode(episodeID); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := queueIDsTx(tx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id == episodeID {
			return nil
		}
	}
	ids = append(ids, episodeID)
	if err := writeQueueIDsTx(tx, ids); err != nil {
		return err
	}
	return tx.Commit()
}

// PodcastQueueNext inserts (or moves) episodeID right after afterEpisodeID
// (or at position 0 if afterEpisodeID is empty or not in the queue).
func (s *Store) PodcastQueueNext(episodeID, afterEpisodeID string) error {
	if _, err := s.GetPodcastEpisode(episodeID); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := queueIDsTx(tx)
	if err != nil {
		return err
	}
	if afterEpisodeID == episodeID {
		for _, id := range ids {
			if id == episodeID {
				return nil
			}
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
		for i, id := range filtered {
			if id == afterEpisodeID {
				insertAt = i + 1
				break
			}
		}
	}
	out := make([]string, 0, len(filtered)+1)
	out = append(out, filtered[:insertAt]...)
	out = append(out, episodeID)
	out = append(out, filtered[insertAt:]...)
	if err := writeQueueIDsTx(tx, out); err != nil {
		return err
	}
	return tx.Commit()
}

// PodcastQueueRemove deletes one episode from the queue.
func (s *Store) PodcastQueueRemove(episodeID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := queueIDsTx(tx)
	if err != nil {
		return err
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != episodeID {
			out = append(out, id)
		}
	}
	if err := writeQueueIDsTx(tx, out); err != nil {
		return err
	}
	return tx.Commit()
}

// PodcastQueueMove moves episodeID to 0-based index toIndex.
func (s *Store) PodcastQueueMove(episodeID string, toIndex int) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := queueIDsTx(tx)
	if err != nil {
		return err
	}
	found := false
	filtered := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == episodeID {
			found = true
			continue
		}
		filtered = append(filtered, id)
	}
	if !found {
		return ErrPodcastNotFound
	}
	if toIndex < 0 {
		toIndex = 0
	}
	if toIndex > len(filtered) {
		toIndex = len(filtered)
	}
	out := make([]string, 0, len(filtered)+1)
	out = append(out, filtered[:toIndex]...)
	out = append(out, episodeID)
	out = append(out, filtered[toIndex:]...)
	if err := writeQueueIDsTx(tx, out); err != nil {
		return err
	}
	return tx.Commit()
}

// PodcastQueueClear empties the queue.
func (s *Store) PodcastQueueClear() error {
	_, err := s.db.Exec("DELETE FROM podcast_queue")
	return err
}

// PodcastQueueConsume removes episodeID from the queue when played in queue mode
// and returns the next episode ID that follows it (if any).
func (s *Store) PodcastQueueConsume(episodeID string) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	ids, err := queueIDsTx(tx)
	if err != nil {
		return "", err
	}
	idx := -1
	for i, id := range ids {
		if id == episodeID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", nil
	}
	nextID := ""
	if idx+1 < len(ids) {
		nextID = ids[idx+1]
	}
	out := append(ids[:idx], ids[idx+1:]...)
	if err := writeQueueIDsTx(tx, out); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return nextID, nil
}

// IsPodcastQueued reports whether episodeID is currently in the queue.
func (s *Store) IsPodcastQueued(episodeID string) (bool, error) {
	var exists int
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM podcast_queue WHERE episode_id = ?)", episodeID).Scan(&exists)
	return exists != 0, err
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
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := savePodcastDownloadTx(tx, dl); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdatePodcastDownloadCAS saves dl only if the persisted row is still an active
// downloading record with the same Generation, returning false when superseded
// by pause/cancel/remove/re-enqueue.
func (s *Store) UpdatePodcastDownloadCAS(dl model.PodcastDownload) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var existingRaw string
	err = tx.QueryRow("SELECT json FROM podcast_downloads WHERE episode_id = ?", dl.EpisodeID).Scan(&existingRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var existing model.PodcastDownload
	if err := json.Unmarshal([]byte(existingRaw), &existing); err != nil {
		return false, err
	}
	if existing.Generation != dl.Generation || existing.State != model.DownloadDownloading {
		return false, nil
	}
	if err := savePodcastDownloadTx(tx, dl); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ClaimPodcastDownload atomically transitions a queued/downloading row to
// downloading and bumps its Generation.
func (s *Store) ClaimPodcastDownload(expected model.PodcastDownload) (model.PodcastDownload, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return model.PodcastDownload{}, false, err
	}
	defer tx.Rollback()
	var existingRaw string
	err = tx.QueryRow("SELECT json FROM podcast_downloads WHERE episode_id = ?", expected.EpisodeID).Scan(&existingRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastDownload{}, false, nil
	}
	if err != nil {
		return model.PodcastDownload{}, false, err
	}
	var cur model.PodcastDownload
	if err := json.Unmarshal([]byte(existingRaw), &cur); err != nil {
		return model.PodcastDownload{}, false, err
	}
	if cur.Generation != expected.Generation || (cur.State != model.DownloadQueued && cur.State != model.DownloadDownloading) {
		return model.PodcastDownload{}, false, nil
	}
	cur.State = model.DownloadDownloading
	cur.Error = ""
	cur.RetryAt = ""
	cur.BytesPerSecond = 0
	cur.Generation++
	if err := savePodcastDownloadTx(tx, cur); err != nil {
		return model.PodcastDownload{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return model.PodcastDownload{}, false, err
	}
	return cur, true, nil
}

// ListPodcastDownloads returns enriched episode details for all non-removed downloads.
func (s *Store) ListPodcastDownloads() ([]model.PodcastEpisodeDetail, error) {
	rows, err := s.db.Query(`
		SELECT e.json, f.json, p.position_ms, p.duration_ms, p.completed,
		       EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id),
		       d.json
		FROM podcast_downloads d
		JOIN podcast_episodes e ON e.id = d.episode_id
		JOIN podcast_feeds f ON f.id = e.feed_id
		LEFT JOIN podcast_progress p ON p.episode_id = e.id
		WHERE d.state != 'removed'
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
			d.episode_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.PodcastEpisodeDetail, 0)
	feedCache := make(map[string]feedMeta)
	for rows.Next() {
		d, err := scanEpisodeRow(rows, feedCache, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// QueryPodcastDownloads returns a bounded, context-aware page of non-removed
// podcast downloads ordered identically to ListPodcastDownloads.
//
// Ordinary state filters and unfiltered queries count, sort, and paginate
// directly in SQLite and decode/stat only the requested page. Filtering by
// "complete" or "stale" evaluates disk availability and media match over
// candidate IDs/paths first so Total and HasMore are exact while still decoding
// full episode details only for the requested page.
func (s *Store) QueryPodcastDownloads(ctx context.Context, stateFilter string, limit, offset int) (model.PodcastEpisodePage, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	stateFilter = strings.TrimSpace(stateFilter)
	if stateFilter == model.DownloadRemoved {
		return model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: 0, Offset: offset}, nil
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	defer tx.Rollback()

	const defaultOrder = `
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
	const completeMediaMatchSQL = `d.state = 'complete'
		AND d.file_path != ''
		AND d.download_url != ''
		AND d.download_url = e.enclosure_url
		AND d.media_url = e.enclosure_url
		AND d.media_bytes = e.enclosure_bytes
		AND d.media_duration_ms = e.enclosure_duration_ms`

	var (
		total   int
		checker *offlineFileChecker
		from    string
		where   string
		orderBy string
		args    []any
	)

	switch stateFilter {
	case model.DownloadComplete, model.DownloadStale:
		wantComplete := stateFilter == model.DownloadComplete
		candidateWhere := "WHERE d.state IN ('complete', 'stale')"
		candidateOrder := `ORDER BY
				CASE d.state
					WHEN 'complete' THEN 4
					ELSE 5
				END,
				d.enqueued_at DESC,
				d.episode_id ASC`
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
			%s
			%s
		`, completeMediaMatchSQL, candidateWhere, candidateOrder)
		rows, err := tx.QueryContext(ctx, candidateSQL)
		if err != nil {
			return model.PodcastEpisodePage{}, err
		}
		checker = newOfflineFileChecker(s.statFile)
		pageIDs := make([]string, 0, limit)
		for rows.Next() {
			if err := ctx.Err(); err != nil {
				rows.Close()
				return model.PodcastEpisodePage{}, err
			}
			var id, state, path string
			var mediaOK int
			if err := rows.Scan(&id, &state, &path, &mediaOK); err != nil {
				rows.Close()
				return model.PodcastEpisodePage{}, err
			}
			// Only stat files on disk for complete rows whose media columns match.
			isValidComplete := state == model.DownloadComplete && mediaOK != 0 && checker.valid(path)
			if isValidComplete != wantComplete {
				continue
			}
			if total >= offset && len(pageIDs) < limit {
				pageIDs = append(pageIDs, id)
			}
			total++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return model.PodcastEpisodePage{}, err
		}
		rows.Close()
		if len(pageIDs) == 0 {
			return model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: total, Offset: offset}, nil
		}
		ids, err := json.Marshal(pageIDs)
		if err != nil {
			return model.PodcastEpisodePage{}, err
		}
		from = `FROM json_each(?) page
			CROSS JOIN podcast_episodes e ON e.id = page.value
			JOIN podcast_feeds f ON f.id = e.feed_id
			LEFT JOIN podcast_progress p ON p.episode_id = e.id
			JOIN podcast_downloads d ON d.episode_id = e.id`
		orderBy = "ORDER BY page.key"
		args = []any{string(ids)}

	default:
		from = `FROM podcast_downloads d
			JOIN podcast_episodes e ON e.id = d.episode_id
			JOIN podcast_feeds f ON f.id = e.feed_id
			LEFT JOIN podcast_progress p ON p.episode_id = e.id`
		countFrom := `FROM podcast_downloads d
			JOIN podcast_episodes e ON e.id = d.episode_id
			JOIN podcast_feeds f ON f.id = e.feed_id`
		if stateFilter == "" {
			where = "WHERE d.state != 'removed'"
		} else {
			where = "WHERE d.state = ?"
			args = append(args, stateFilter)
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) "+countFrom+" "+where, args...).Scan(&total); err != nil {
			return model.PodcastEpisodePage{}, err
		}
		if offset >= total {
			return model.PodcastEpisodePage{Items: []model.PodcastEpisodeDetail{}, Total: total, Offset: offset}, nil
		}
		checker = newOfflineFileChecker(s.statFile)
		orderBy = defaultOrder + " LIMIT ? OFFSET ?"
		args = append(args, limit, offset)
	}

	sqlStr := fmt.Sprintf(`
		SELECT e.json, f.json, p.position_ms, p.duration_ms, p.completed,
		       EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id),
		       EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id),
		       d.json
		%s %s %s
	`, from, where, orderBy)
	rows, err := tx.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	defer rows.Close()

	items := make([]model.PodcastEpisodeDetail, 0, min(limit, total))
	feedCache := make(map[string]feedMeta)
	for rows.Next() {
		d, err := scanEpisodeRow(rows, feedCache, checker)
		if err != nil {
			return model.PodcastEpisodePage{}, err
		}
		items = append(items, d)
	}
	if err := rows.Err(); err != nil {
		return model.PodcastEpisodePage{}, err
	}
	return model.PodcastEpisodePage{
		Items:   items,
		Total:   total,
		Offset:  offset,
		HasMore: offset+len(items) < total,
	}, nil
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

// ListPodcastDownloadUsage returns all non-removed downloads ordered oldest-first
// along with each episode's played completion and queue membership flags.
func (s *Store) ListPodcastDownloadUsage() ([]model.PodcastDownloadUsage, error) {
	rows, err := s.db.Query(`
		SELECT d.json,
		       COALESCE(p.completed, 0),
		       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = d.episode_id)
		FROM podcast_downloads d
		LEFT JOIN podcast_progress p ON p.episode_id = d.episode_id
		WHERE d.state != 'removed'
		ORDER BY d.enqueued_at ASC, d.episode_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.PodcastDownloadUsage, 0)
	for rows.Next() {
		var raw string
		var completed, inQueue int
		if err := rows.Scan(&raw, &completed, &inQueue); err != nil {
			return nil, err
		}
		var dl model.PodcastDownload
		if json.Unmarshal([]byte(raw), &dl) == nil {
			out = append(out, model.PodcastDownloadUsage{
				Download:  dl,
				Completed: completed != 0,
				InQueue:   inQueue != 0,
			})
		}
	}
	return out, rows.Err()
}

// GetPodcastDownloadUsage returns the live download row plus played/queue flags
// for a single episode.
func (s *Store) GetPodcastDownloadUsage(episodeID string) (model.PodcastDownloadUsage, bool, error) {
	var raw string
	var completed, inQueue int
	err := s.db.QueryRow(`
		SELECT d.json,
		       COALESCE(p.completed, 0),
		       EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = d.episode_id)
		FROM podcast_downloads d
		LEFT JOIN podcast_progress p ON p.episode_id = d.episode_id
		WHERE d.episode_id = ?
	`, episodeID).Scan(&raw, &completed, &inQueue)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastDownloadUsage{}, false, nil
	}
	if err != nil {
		return model.PodcastDownloadUsage{}, false, err
	}
	var dl model.PodcastDownload
	if err := json.Unmarshal([]byte(raw), &dl); err != nil {
		return model.PodcastDownloadUsage{}, false, err
	}
	return model.PodcastDownloadUsage{
		Download:  dl,
		Completed: completed != 0,
		InQueue:   inQueue != 0,
	}, true, nil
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
func (s *Store) HasSimilarSubscribedEpisode(ctx context.Context, excludeFeed, guid, media string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM podcast_episodes e JOIN podcast_feeds f ON f.id=e.feed_id
 WHERE f.subscribed=1 AND f.id<>? AND
 ((?<>'' AND e.identity=?) OR (?<>'' AND e.enclosure_url=?)))`, excludeFeed, guid, "guid:"+guid, media, media).Scan(&found)
	return found, err
}
