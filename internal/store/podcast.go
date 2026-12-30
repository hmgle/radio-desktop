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
	ErrPodcastNotFound    = errors.New("radio:podcastNotFound")
	ErrPodcastURLConflict = errors.New("radio:podcastURLConflict")
	progressStatusMap     = map[string]string{
		"played":   "COALESCE(p.completed, 0) = 1",
		"unplayed": "COALESCE(p.completed, 0) = 0",
		"progress": "COALESCE(p.completed, 0) = 0 AND COALESCE(p.position_ms, 0) > 0",
	}
	podcastViewJoinMap = map[string]string{
		"saved":    " JOIN podcast_saved sv ON sv.episode_id = e.id",
		"inbox":    " JOIN podcast_inbox ib ON ib.episode_id = e.id",
		"continue": " JOIN podcast_progress p ON p.episode_id = e.id",
		"history":  " JOIN (SELECT episode_id, MAX(played_at) AS played_at FROM podcast_history GROUP BY episode_id) h ON h.episode_id = e.id",
	}
	podcastSortOrderMap = map[string]string{
		"oldest": "ORDER BY (e.published = '') ASC, e.published ASC, e.source_order ASC, e.id ASC",
		"title":  "ORDER BY e.title_lower ASC, e.id ASC",
	}
)

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339Nano) }
func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
func progressStatusClause(status string) string { return progressStatusMap[status] }

// ---- show settings ----

func (s *Store) PodcastShowSettings(feedID string) (model.PodcastShowSettings, error) {
	raw, ok, err := s.GetMeta("podcast_settings:" + feedID)
	var cfg model.PodcastShowSettings
	if err == nil && ok {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	return cfg, err
}
func (s *Store) PodcastShowSettingsBatch(ctx context.Context, feedIDs []string) (map[string]model.PodcastShowSettings, error) {
	ids := dedupeEpisodeIDs(feedIDs)
	out := make(map[string]model.PodcastShowSettings, len(ids))
	const prefix = "podcast_settings:"
	return out, forChunks(ids, 400, func(batch []string) error {
		keys := make([]string, len(batch))
		for i, id := range batch {
			keys[i] = prefix + id
		}
		ph, args := inPlaceholders(keys)
		return eachRow(ctx, s.db, "SELECT key, value FROM meta WHERE key IN ("+ph+")", args, func(sc sqlScanner) error {
			var k, raw string
			if err := sc.Scan(&k, &raw); err != nil {
				return err
			}
			var cfg model.PodcastShowSettings
			if json.Unmarshal([]byte(raw), &cfg) == nil {
				out[strings.TrimPrefix(k, prefix)] = cfg
			}
			return nil
		})
	})
}
func (s *Store) SavePodcastShowSettings(feedID string, cfg model.PodcastShowSettings) (model.PodcastShowSettings, error) {
	if err := cfg.Validate(); err != nil {
		return model.PodcastShowSettings{}, err
	}
	return s.writePodcastShowSettings(context.Background(), feedID, func(cur *model.PodcastShowSettings) { *cur = cfg })
}
func (s *Store) PatchPodcastShowSettings(ctx context.Context, feedID string, patch model.PodcastShowSettingsPatch) (model.PodcastShowSettings, error) {
	return s.writePodcastShowSettings(ctx, feedID, patch.Apply)
}
func (s *Store) writePodcastShowSettings(ctx context.Context, feedID string, mutate func(*model.PodcastShowSettings)) (model.PodcastShowSettings, error) {
	return withTxVal(s, ctx, false, func(tx *sql.Tx) (model.PodcastShowSettings, error) {
		if feed, err := loadPodcastFeed(tx, feedID, false); err != nil {
			return model.PodcastShowSettings{}, err
		} else if !feed.Subscribed {
			return model.PodcastShowSettings{}, ErrPodcastNotFound
		}
		key := "podcast_settings:" + feedID
		var cfg model.PodcastShowSettings
		var raw string
		if err := tx.QueryRow("SELECT value FROM meta WHERE key = ?", key).Scan(&raw); err == nil {
			if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
				return model.PodcastShowSettings{}, err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return model.PodcastShowSettings{}, err
		}
		mutate(&cfg)
		if err := cfg.Validate(); err != nil {
			return model.PodcastShowSettings{}, err
		}
		data, err := json.Marshal(cfg)
		if err != nil {
			return model.PodcastShowSettings{}, err
		}
		_, err = tx.Exec("INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(data))
		return cfg, err
	})
}

// ---- feeds & subscriptions ----

func (s *Store) ListPodcastFeeds(ctx context.Context, query string) ([]model.PodcastFeed, error) {
	return s.listPodcastFeeds(ctx, query, "")
}
func (s *Store) SubscribedFeed(ctx context.Context, id string) (model.PodcastFeed, error) {
	if id == "" {
		return model.PodcastFeed{}, ErrPodcastNotFound
	}
	if feeds, err := s.listPodcastFeeds(ctx, "", id); err != nil {
		return model.PodcastFeed{}, err
	} else if len(feeds) == 0 {
		return model.PodcastFeed{}, ErrPodcastNotFound
	} else {
		return feeds[0], nil
	}
}
func (s *Store) listPodcastFeeds(ctx context.Context, query, id string) ([]model.PodcastFeed, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	sqlStr, args := `SELECT f.json, COALESCE(t.total, 0) - COALESCE(c.played, 0), COALESCE(t.total, 0), COALESCE(m.value, '')
		FROM podcast_feeds f
		LEFT JOIN (SELECT feed_id, COUNT(*) AS total FROM podcast_episodes GROUP BY feed_id) t ON t.feed_id = f.id
		LEFT JOIN (SELECT e.feed_id, COUNT(*) AS played FROM podcast_progress p JOIN podcast_episodes e ON e.id = p.episode_id WHERE p.completed = 1 GROUP BY e.feed_id) c ON c.feed_id = f.id
		LEFT JOIN meta m ON m.key = 'podcast_settings:' || f.id WHERE f.subscribed = 1 ORDER BY f.id`, []any(nil)
	if id != "" {
		sqlStr, args = `SELECT f.json,
			(SELECT COUNT(*) FROM podcast_episodes e WHERE e.feed_id = f.id) - (SELECT COUNT(*) FROM podcast_episodes e JOIN podcast_progress p ON p.episode_id = e.id WHERE e.feed_id = f.id AND p.completed = 1),
			(SELECT COUNT(*) FROM podcast_episodes e WHERE e.feed_id = f.id), COALESCE(m.value, '')
			FROM podcast_feeds f LEFT JOIN meta m ON m.key = 'podcast_settings:' || f.id WHERE f.subscribed = 1 AND f.id = ?`, []any{id}
	}
	feeds, err := queryList(ctx, s.db, 0, func(sc sqlScanner) (model.PodcastFeed, bool, error) {
		var raw, settingsRaw string
		var unplayed, total int
		if err := sc.Scan(&raw, &unplayed, &total, &settingsRaw); err != nil {
			return model.PodcastFeed{}, false, err
		}
		var f model.PodcastFeed
		if json.Unmarshal([]byte(raw), &f) != nil || (q != "" && !strings.Contains(strings.ToLower(f.Title), q) && !strings.Contains(strings.ToLower(f.Author), q)) {
			return f, false, nil
		}
		f.UnplayedCount, f.EpisodeCount = unplayed, total
		if settingsRaw != "" {
			var cfg model.PodcastShowSettings
			if json.Unmarshal([]byte(settingsRaw), &cfg) == nil {
				f.Sort = cfg.Sort
			}
		}
		return f, true, nil
	}, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	if id == "" && len(feeds) > 0 {
		aliasByFeed := make(map[string][]string)
		if err := eachRow(ctx, s.db, "SELECT a.feed_id, a.url FROM podcast_aliases a JOIN podcast_feeds f ON f.id = a.feed_id WHERE f.subscribed = 1 ORDER BY a.feed_id, a.url", nil, func(sc sqlScanner) error {
			var fid, u string
			err := sc.Scan(&fid, &u)
			aliasByFeed[fid] = append(aliasByFeed[fid], u)
			return err
		}); err != nil {
			return nil, err
		}
		for i := range feeds {
			if aliases := aliasByFeed[feeds[i].ID]; len(aliases) > 0 {
				feeds[i].AliasURLs = aliases
			}
		}
	}
	sortFeedsByTitle(feeds)
	return feeds, nil
}
func compareLower(a, b string) int {
	for i := range min(len(a), len(b)) {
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
			return cmp.Compare(ca, cb)
		}
	}
	return cmp.Compare(len(a), len(b))
}
func sortFeedsByTitle(feeds []model.PodcastFeed) {
	if len(feeds) < 2 {
		return
	}
	type sortKey struct {
		idx       int
		title, id string
	}
	keys := make([]sortKey, len(feeds))
	for i := range feeds {
		keys[i] = sortKey{i, feeds[i].Title, feeds[i].ID}
	}
	slices.SortFunc(keys, func(a, b sortKey) int {
		if c := compareLower(a.title, b.title); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	for i := range keys {
		if keys[i].idx == i || keys[i].idx < 0 {
			continue
		}
		saved, cur := feeds[i], i
		for {
			next := keys[cur].idx
			keys[cur].idx = -1
			if next == i {
				feeds[cur] = saved
				break
			}
			feeds[cur], cur = feeds[next], next
		}
	}
}
func queryStringSlice(q sqlQuerier, query string, args ...any) ([]string, error) {
	return queryList(context.Background(), q, 0, func(sc sqlScanner) (string, bool, error) {
		var v string
		err := sc.Scan(&v)
		return v, v != "", err
	}, query, args...)
}
func loadFeedAliases(q sqlQuerier, feedID string) ([]string, error) {
	return queryStringSlice(q, "SELECT url FROM podcast_aliases WHERE feed_id = ? ORDER BY url", feedID)
}
func loadPodcastFeed(q sqlQuerier, feedID string, withAliases bool) (model.PodcastFeed, error) {
	var raw string
	if err := q.QueryRow("SELECT json FROM podcast_feeds WHERE id = ?", feedID).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return model.PodcastFeed{}, ErrPodcastNotFound
	} else if err != nil {
		return model.PodcastFeed{}, err
	}
	var f model.PodcastFeed
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return model.PodcastFeed{}, err
	}
	if withAliases {
		if aliases, err := loadFeedAliases(q, feedID); err == nil {
			f.AliasURLs = aliases
		}
	}
	return f, nil
}
func loadPodcastFeedByURL(q sqlQuerier, rawURL string, withAliases bool) (model.PodcastFeed, bool, error) {
	var id string
	if err := q.QueryRow("SELECT id FROM podcast_feeds WHERE url = ? UNION SELECT feed_id FROM podcast_aliases WHERE url = ? LIMIT 1", rawURL, rawURL).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return model.PodcastFeed{}, false, nil
	} else if err != nil {
		return model.PodcastFeed{}, false, err
	}
	f, err := loadPodcastFeed(q, id, withAliases)
	return f, err == nil, err
}
func (s *Store) GetPodcastFeed(feedID string) (model.PodcastFeed, error) {
	return loadPodcastFeed(s.db, feedID, true)
}
func (s *Store) PodcastFeedByURL(rawURL string) (model.PodcastFeed, bool, error) {
	return loadPodcastFeedByURL(s.db, rawURL, true)
}
func (s *Store) SubscribedPodcastURLMap() (map[string]string, error) {
	out := make(map[string]string)
	return out, eachRow(context.Background(), s.db, "SELECT url, id FROM podcast_feeds WHERE subscribed = 1 UNION ALL SELECT a.url, f.id FROM podcast_aliases a JOIN podcast_feeds f ON f.id = a.feed_id WHERE f.subscribed = 1", nil, func(sc sqlScanner) error {
		var u, id string
		if err := sc.Scan(&u, &id); err != nil {
			return err
		}
		if _, exists := out[u]; !exists {
			out[u] = id
		}
		return nil
	})
}
func (s *Store) SubscribePodcast(preview model.PodcastPreview, requestedURL string) (model.PodcastFeed, error) {
	return s.subscribePodcast(preview, requestedURL, nil)
}
func (s *Store) SubscribePodcastWithAliases(preview model.PodcastPreview, requestedURL string, extraAliases ...string) (model.PodcastFeed, error) {
	return s.subscribePodcast(preview, requestedURL, nil, extraAliases...)
}
func (s *Store) SubscribePublicFeed(seed model.PodcastFeed, aliases ...string) (model.PodcastFeed, string, error) {
	seed.InitialSyncPending, seed.PublicOnly = true, true
	action := "subscribed"
	feed, err := s.subscribePodcast(model.PodcastPreview{Feed: seed}, seed.URL, &action, aliases...)
	return feed, action, err
}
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
	var owner string
	return owner, eachRow(context.Background(), tx, "SELECT id, url FROM podcast_feeds WHERE url LIKE '%apple.com%' UNION ALL SELECT feed_id, url FROM podcast_aliases WHERE url LIKE '%apple.com%'", nil, func(sc sqlScanner) error {
		var feedID, raw string
		if err := sc.Scan(&feedID, &raw); err != nil || !ids[model.ApplePodcastID(raw)] {
			return err
		}
		if owner != "" && owner != feedID {
			return ErrPodcastURLConflict
		}
		owner = feedID
		return nil
	})
}
func mergeFeedMetadata(dst *model.PodcastFeed, fb model.PodcastFeed) {
	for _, p := range [5]struct {
		d *string
		s string
	}{{&dst.Title, fb.Title}, {&dst.Author, fb.Author}, {&dst.Description, fb.Description}, {&dst.Image, fb.Image}, {&dst.Website, fb.Website}} {
		if *p.d == "" {
			*p.d = p.s
		}
	}
}
func insertFeedAliasesTx(tx *sql.Tx, feedID string, aliases []string) error {
	r := sqlRunner{ctx: context.Background(), q: tx}
	for _, alias := range aliases {
		if alias != "" {
			r.exec("INSERT OR IGNORE INTO podcast_aliases(url, feed_id) VALUES(?, ?)", alias, feedID)
		}
	}
	return r.err
}
func checkFeedURLOwnerTx(tx *sql.Tx, feedID, feedURL string) error {
	if feedURL == "" {
		return nil
	}
	if owner, found, err := loadPodcastFeedByURL(tx, feedURL, false); err != nil {
		return err
	} else if found && owner.ID != feedID {
		return ErrPodcastURLConflict
	}
	return nil
}
func (s *Store) subscribePodcast(preview model.PodcastPreview, requestedURL string, action *string, extraAliases ...string) (model.PodcastFeed, error) {
	return withTxVal(s, context.Background(), false, func(tx *sql.Tx) (model.PodcastFeed, error) {
		candidates := append([]string{requestedURL, preview.Feed.URL}, extraAliases...)
		var existing model.PodcastFeed
		var ok bool
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			if found, match, err := loadPodcastFeedByURL(tx, cand, false); err != nil {
				return model.PodcastFeed{}, err
			} else if match {
				if ok && existing.ID != found.ID {
					return model.PodcastFeed{}, ErrPodcastURLConflict
				}
				existing, ok = found, true
				if action == nil {
					break
				}
			}
		}
		if owner, err := appleFeedOwnerTx(tx, candidates); err != nil {
			return model.PodcastFeed{}, err
		} else if owner != "" {
			if ok && owner != existing.ID {
				return model.PodcastFeed{}, ErrPodcastURLConflict
			}
			if !ok {
				if existing, err = loadPodcastFeed(tx, owner, false); err != nil {
					return model.PodcastFeed{}, err
				}
				ok = true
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
			feed.PublicOnly, feed.ID, feed.Revision = feed.PublicOnly || existing.PublicOnly, existing.ID, existing.Revision+1
			mergeFeedMetadata(&feed, existing)
		} else {
			feed.ID, feed.Revision = uuid.NewString(), 1
		}
		feed.Subscribed, feed.Error, feed.Failures = true, "", 0
		if feed.InitialSyncPending {
			feed.RefreshedAt = ""
		} else if feed.RefreshedAt == "" {
			feed.RefreshedAt = nowRFC3339()
		}
		r := sqlRunner{ctx: context.Background(), q: tx}
		r.do(func() error { return checkFeedURLOwnerTx(tx, feed.ID, feed.URL) })
		r.do(func() error { return writePodcastFeedTx(tx, feed) })
		r.do(func() error { return insertFeedAliasesTx(tx, feed.ID, candidates) })
		r.do(func() error { var err error; feed.AliasURLs, err = loadFeedAliases(tx, feed.ID); return err })
		r.do(func() error { _, err := mergePodcastEpisodesTx(tx, feed.ID, preview.Episodes, false); return err })
		return feed, r.err
	})
}
func (s *Store) ResubscribePodcast(feedID string, extraAliases ...string) (model.PodcastFeed, error) {
	return withTxVal(s, context.Background(), false, func(tx *sql.Tx) (model.PodcastFeed, error) {
		feed, err := loadPodcastFeed(tx, feedID, false)
		if err != nil {
			return model.PodcastFeed{}, err
		}
		r := sqlRunner{ctx: context.Background(), q: tx}
		if !feed.Subscribed {
			feed.Subscribed, feed.InitialSyncPending, feed.Error, feed.Failures, feed.RefreshedAt = true, true, "", 0, ""
			feed.Revision++
			r.do(func() error { return writePodcastFeedTx(tx, feed) })
		}
		r.do(func() error { return insertFeedAliasesTx(tx, feed.ID, extraAliases) })
		r.do(func() error { var err error; feed.AliasURLs, err = loadFeedAliases(tx, feed.ID); return err })
		return feed, r.err
	})
}
func (s *Store) UnsubscribePodcast(feedID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		feed, err := loadPodcastFeed(tx, feedID, false)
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
func (s *Store) RefreshMergePodcast(old model.PodcastFeed, preview *model.PodcastPreview) (int, error) {
	return withTxVal(s, context.Background(), false, func(tx *sql.Tx) (int, error) {
		current, err := loadPodcastFeed(tx, old.ID, false)
		if err != nil || !current.Subscribed || current.Revision != old.Revision {
			return 0, err
		}
		baseline, feed := !current.InitialSyncPending, current
		if preview != nil {
			feed = preview.Feed
			mergeFeedMetadata(&feed, current)
		}
		feed.PublicOnly, feed.ID, feed.Subscribed, feed.InitialSyncPending = current.PublicOnly, old.ID, true, false
		feed.Error, feed.Failures, feed.Revision, feed.RefreshedAt = "", 0, old.Revision+1, nowRFC3339()
		r := sqlRunner{ctx: context.Background(), q: tx}
		r.do(func() error { return checkFeedURLOwnerTx(tx, feed.ID, feed.URL) })
		r.do(func() error { return writePodcastFeedTx(tx, feed) })
		r.do(func() error { return insertFeedAliasesTx(tx, feed.ID, []string{feed.URL}) })
		if r.err != nil || preview == nil {
			return 0, r.err
		}
		if err := insertFeedAliasesTx(tx, feed.ID, preview.Feed.AliasURLs); err != nil {
			return 0, err
		}
		return mergePodcastEpisodesTx(tx, feed.ID, preview.Episodes, baseline)
	})
}
func (s *Store) RecordPodcastRefreshError(old model.PodcastFeed, errMsg string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		current, err := loadPodcastFeed(tx, old.ID, false)
		if err != nil || !current.Subscribed || current.Revision != old.Revision {
			return err
		}
		current.Error, current.RefreshedAt = errMsg, nowRFC3339()
		current.Failures++
		return writePodcastFeedTx(tx, current)
	})
}
func writePodcastFeedTx(tx *sql.Tx, feed model.PodcastFeed) error {
	canonical := feed
	canonical.UnplayedCount, canonical.EpisodeCount, canonical.Sort, canonical.AliasURLs = 0, 0, "", nil
	raw, err := json.Marshal(canonical)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO podcast_feeds(id, url, subscribed, json) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET url=excluded.url, subscribed=excluded.subscribed, json=excluded.json",
		feed.ID, feed.URL, boolToInt(feed.Subscribed), string(raw))
	return err
}
func parseEpisodeTime(raw string) (time.Time, bool) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	t, err := time.Parse(time.RFC3339, raw)
	return t, err == nil
}
func mergePodcastEpisodesTx(tx *sql.Tx, feedID string, episodes []model.PodcastEpisode, baseline bool) (int, error) {
	var settings model.PodcastShowSettings
	var settingsRaw string
	if tx.QueryRow("SELECT value FROM meta WHERE key = ?", "podcast_settings:"+feedID).Scan(&settingsRaw) == nil {
		_ = json.Unmarshal([]byte(settingsRaw), &settings)
	}
	type existingRow struct{ id, raw string }
	existing := make(map[string]existingRow)
	var oldestExistingTime time.Time
	hasOldest := false
	if err := eachRow(context.Background(), tx, "SELECT identity, id, published, json FROM podcast_episodes WHERE feed_id = ?", []any{feedID}, func(sc sqlScanner) error {
		var ident, id, pub, raw string
		if err := sc.Scan(&ident, &id, &pub, &raw); err != nil {
			return err
		}
		existing[ident] = existingRow{id, raw}
		if t, ok := parseEpisodeTime(pub); ok && (!hasOldest || t.Before(oldestExistingTime)) {
			oldestExistingTime, hasOldest = t, true
		}
		return nil
	}); err != nil {
		return 0, err
	}
	upsert, err := tx.Prepare(`INSERT INTO podcast_episodes(id, feed_id, identity, title_lower, published, source_order, enclosure_url, enclosure_bytes, enclosure_duration_ms, json) VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(feed_id, identity) DO UPDATE SET title_lower=excluded.title_lower, published=excluded.published, source_order=excluded.source_order,
		enclosure_url=excluded.enclosure_url, enclosure_bytes=excluded.enclosure_bytes, enclosure_duration_ms=excluded.enclosure_duration_ms, json=excluded.json`)
	if err != nil {
		return 0, err
	}
	defer upsert.Close()

	newCount := 0
	for i, ep := range episodes {
		identity := "url:" + ep.URL
		if ep.GUID != "" {
			identity = "guid:" + ep.GUID
		}
		ep.FeedID, ep.PositionMs, ep.ObservedDurationMs, ep.Completed = feedID, 0, 0, false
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
				(oldEp.URL != ep.URL || (oldEp.Bytes > 0 && ep.Bytes > 0 && oldEp.Bytes != ep.Bytes) || (oldEp.DurationMs > 0 && ep.DurationMs > 0 && oldEp.DurationMs != ep.DurationMs)) {
				if _, err := tx.Exec("UPDATE podcast_progress SET completed = 0, duration_ms = 0, position_ms = CASE WHEN ? > 0 THEN MIN(position_ms, ?) ELSE position_ms END WHERE episode_id = ?", ep.DurationMs, ep.DurationMs, ep.ID); err != nil {
					return 0, err
				}
			}
		}
		if _, err := upsert.Exec(ep.ID, feedID, identity, strings.ToLower(ep.Title), ep.Published, ep.SourceOrder, ep.URL, ep.Bytes, ep.DurationMs, newRaw); err != nil {
			return 0, err
		}
		existing[identity] = existingRow{ep.ID, newRaw}
		if exists || !baseline {
			continue
		}
		if hasOldest {
			if t, ok := parseEpisodeTime(ep.Published); ok && t.Before(oldestExistingTime) {
				continue
			}
		}
		newCount++
		if _, err := tx.Exec("INSERT OR IGNORE INTO podcast_inbox(episode_id) VALUES(?)", ep.ID); err != nil {
			return 0, err
		}
		if settings.AutoDownload {
			if err := savePodcastDownloadTx(tx, model.PodcastDownload{EpisodeID: ep.ID, State: model.DownloadQueued, EnqueuedAt: nowRFC3339(), Generation: 1}); err != nil {
				return 0, err
			}
		}
	}
	return newCount, nil
}

// ---- episodes & library queries ----

type offlineFileChecker struct {
	statFn             func(string) (os.FileInfo, error)
	pathOK, missingDir map[string]bool
	missingDirCounts   map[string]int
}
type feedMeta struct{ title, author, image string }

func newOfflineFileChecker(statFn func(string) (os.FileInfo, error)) *offlineFileChecker {
	if statFn == nil {
		statFn = os.Stat
	}
	return &offlineFileChecker{statFn, make(map[string]bool), make(map[string]bool), make(map[string]int)}
}
func (c *offlineFileChecker) valid(path string) bool {
	if path == "" {
		return false
	}
	if ok, seen := c.pathOK[path]; seen {
		return ok
	}
	dir, _ := filepath.Split(path)
	if c.missingDir[dir] {
		c.pathOK[path] = false
		return false
	}
	info, err := c.statFn(path)
	ok := err == nil && !info.IsDir() && info.Size() > 0
	c.pathOK[path] = ok
	if !ok && errors.Is(err, os.ErrNotExist) && dir != "" && dir != path {
		if _, checked := c.missingDir[dir]; !checked {
			c.missingDirCounts[dir]++
			if c.missingDirCounts[dir] >= 2 {
				dinfo, derr := c.statFn(dir)
				c.missingDir[dir] = errors.Is(derr, os.ErrNotExist) || (derr == nil && !dinfo.IsDir())
			}
		}
	}
	return ok
}
func (c *offlineFileChecker) available(dl model.PodcastDownload, ep model.PodcastEpisode) bool {
	if c == nil {
		return dl.OfflinePath(ep) != ""
	}
	return dl.MatchesMedia(ep) && c.valid(dl.Path)
}

const (
	episodeDetailSelectCols     = `SELECT e.feed_id, e.json, f.json, p.position_ms, p.duration_ms, p.completed, EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id), EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id), EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id), d.json`
	episodeDetailSingleFeedCols = `SELECT e.json, p.position_ms, p.duration_ms, p.completed, EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id), EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id), EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id), d.json`
	completeMediaMatchSQL       = `d.state = 'complete' AND d.file_path != '' AND d.download_url != '' AND d.download_url = e.enclosure_url AND d.media_url = e.enclosure_url AND d.media_bytes = e.enclosure_bytes AND d.media_duration_ms = e.enclosure_duration_ms`
	downloadOrderSQL            = ` ORDER BY CASE d.state WHEN 'downloading' THEN 0 WHEN 'queued' THEN 1 WHEN 'paused' THEN 2 WHEN 'failed' THEN 3 WHEN 'complete' THEN 4 ELSE 5 END, d.enqueued_at DESC, d.episode_id ASC`
	downloadUsageSelectSQL      = `SELECT d.json, COALESCE(p.completed, 0), EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = d.episode_id) FROM podcast_downloads d LEFT JOIN podcast_progress p ON p.episode_id = d.episode_id`
)

func scanEpisodeDetail(sc sqlScanner, feedCache map[string]feedMeta, checker *offlineFileChecker, singleFeed *feedMeta) (model.PodcastEpisodeDetail, error) {
	var feedID, epRaw, feedRaw string
	var posMs, obsDurMs, completed sql.NullInt64
	var saved, queued, inInbox int
	var dlRaw sql.NullString
	var meta feedMeta
	if singleFeed != nil {
		if err := sc.Scan(&epRaw, &posMs, &obsDurMs, &completed, &saved, &queued, &inInbox, &dlRaw); err != nil {
			return model.PodcastEpisodeDetail{}, err
		}
		meta = *singleFeed
	} else {
		if err := sc.Scan(&feedID, &epRaw, &feedRaw, &posMs, &obsDurMs, &completed, &saved, &queued, &inInbox, &dlRaw); err != nil {
			return model.PodcastEpisodeDetail{}, err
		}
		var ok bool
		if meta, ok = feedCache[feedID]; !ok {
			var feed model.PodcastFeed
			_ = json.Unmarshal([]byte(feedRaw), &feed)
			meta = feedMeta{feed.Title, feed.Author, feed.Image}
			if feedCache != nil {
				feedCache[feedID] = meta
			}
		}
	}
	var ep model.PodcastEpisode
	if err := json.Unmarshal([]byte(epRaw), &ep); err != nil {
		return model.PodcastEpisodeDetail{}, err
	}
	if posMs.Valid {
		ep.PositionMs, ep.ObservedDurationMs, ep.Completed = posMs.Int64, obsDurMs.Int64, completed.Int64 != 0
	}
	detail := model.PodcastEpisodeDetail{
		PodcastEpisode: ep, FeedTitle: meta.title, FeedAuthor: meta.author, FeedImage: meta.image,
		Saved: saved != 0, Queued: queued != 0, InInbox: inInbox != 0,
	}
	if dlRaw.Valid && dlRaw.String != "" {
		var dl model.PodcastDownload
		if json.Unmarshal([]byte(dlRaw.String), &dl) == nil && dl.State != "" && dl.State != model.DownloadRemoved {
			detail.DownloadBytes, detail.DownloadTotalBytes, detail.DownloadSpeed, detail.DownloadError, detail.DownloadState = dl.Bytes, dl.TotalBytes, dl.BytesPerSecond, dl.Error, dl.State
			if dl.State == model.DownloadComplete {
				if checker.available(dl, ep) {
					detail.OfflineAvailable = true
				} else {
					detail.DownloadState = model.DownloadStale
				}
			}
		}
	}
	return detail, nil
}
func queryEpisodeDetails(ctx context.Context, q sqlQuerier, capHint int, checker *offlineFileChecker, singleFeed *feedMeta, query string, args ...any) ([]model.PodcastEpisodeDetail, error) {
	var feedCache map[string]feedMeta
	if singleFeed == nil {
		feedCache = make(map[string]feedMeta)
	}
	return queryList(ctx, q, capHint, func(sc sqlScanner) (model.PodcastEpisodeDetail, bool, error) {
		d, err := scanEpisodeDetail(sc, feedCache, checker, singleFeed)
		return d, true, err
	}, query, args...)
}
func makeEpisodePage(items []model.PodcastEpisodeDetail, total, offset int, feedTitle string) model.PodcastEpisodePage {
	if items == nil {
		items = []model.PodcastEpisodeDetail{}
	}
	return model.PodcastEpisodePage{Items: items, Total: total, Offset: offset, HasMore: offset+len(items) < total, FeedTitle: feedTitle}
}
func collectFilteredDownloadPage(ctx context.Context, tx *sql.Tx, checker *offlineFileChecker, limit, offset int, feedTitle string, singleFeed *feedMeta, query string, args []any, keep func(sqlScanner) (string, bool, error)) (model.PodcastEpisodePage, error) {
	pageIDs, total := make([]string, 0, limit), 0
	if err := eachRow(ctx, tx, query, args, func(sc sqlScanner) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if id, ok, err := keep(sc); err != nil || !ok {
			return err
		} else {
			if total >= offset && len(pageIDs) < limit {
				pageIDs = append(pageIDs, id)
			}
			total++
		}
		return nil
	}); err != nil {
		return model.PodcastEpisodePage{}, err
	}
	if len(pageIDs) == 0 || offset >= total {
		return makeEpisodePage(nil, total, offset, feedTitle), nil
	}
	idsJSON, err := json.Marshal(pageIDs)
	if err != nil {
		return model.PodcastEpisodePage{}, err
	}
	cols, feedJoin := episodeDetailSelectCols, "JOIN podcast_feeds f ON f.id = e.feed_id"
	if singleFeed != nil {
		cols, feedJoin = episodeDetailSingleFeedCols, ""
	}
	items, err := queryEpisodeDetails(ctx, tx, len(pageIDs), checker, singleFeed,
		cols+" FROM json_each(?) page CROSS JOIN podcast_episodes e ON e.id = page.value "+feedJoin+" LEFT JOIN podcast_progress p ON p.episode_id = e.id JOIN podcast_downloads d ON d.episode_id = e.id ORDER BY page.key", string(idsJSON))
	return makeEpisodePage(items, total, offset, feedTitle), err
}
func (s *Store) GetPodcastEpisode(episodeID string) (model.PodcastEpisodeDetail, error) {
	d, err := scanEpisodeDetail(s.db.QueryRow(episodeDetailSelectCols+" FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id LEFT JOIN podcast_progress p ON p.episode_id = e.id LEFT JOIN podcast_downloads d ON d.episode_id = e.id WHERE e.id = ?", episodeID), nil, nil, nil)
	if errors.Is(err, sql.ErrNoRows) {
		return model.PodcastEpisodeDetail{}, ErrPodcastNotFound
	}
	return d, err
}
func (s *Store) FindPodcastEpisodeID(feedID, guid, audioURL string) (string, bool, error) {
	feedID, guid, audioURL = strings.TrimSpace(feedID), strings.TrimSpace(guid), strings.TrimSpace(audioURL)
	if feedID == "" {
		return "", false, nil
	}
	lookup := func(ident string) (string, bool, error) {
		return queryOne(context.Background(), s.db, func(sc sqlScanner) (string, error) { var id string; return id, sc.Scan(&id) },
			"SELECT id FROM podcast_episodes WHERE feed_id = ? AND identity = ? LIMIT 1", feedID, ident)
	}
	if guid != "" {
		if id, ok, err := lookup("guid:" + guid); err != nil || ok {
			return id, ok, err
		}
	}
	if audioURL == "" {
		return "", false, nil
	}
	if id, ok, err := lookup("url:" + audioURL); err != nil || ok {
		return id, ok, err
	}
	var matchID string
	err := eachRow(context.Background(), s.db, "SELECT id, json FROM podcast_episodes WHERE feed_id = ? AND enclosure_url = ? ORDER BY published DESC, source_order ASC, id ASC", []any{feedID, audioURL}, func(sc sqlScanner) error {
		if matchID != "" {
			return nil
		}
		var id, raw string
		if err := sc.Scan(&id, &raw); err != nil {
			return err
		}
		var ep model.PodcastEpisode
		if json.Unmarshal([]byte(raw), &ep) == nil && ep.URL == audioURL && (guid == "" || ep.GUID == "" || ep.GUID == guid) {
			matchID = id
		}
		return nil
	})
	return matchID, matchID != "", err
}
func (s *Store) QueryPodcastLibrary(ctx context.Context, q model.PodcastLibraryQuery) (model.PodcastEpisodePage, error) {
	return s.queryPodcastLibrary(ctx, q, false, nil)
}
func (s *Store) QuerySubscribedEpisodes(ctx context.Context, q model.PodcastLibraryQuery, ids []string) (model.PodcastEpisodePage, error) {
	return s.queryPodcastLibrary(ctx, q, true, ids)
}
func (s *Store) queryPodcastLibrary(ctx context.Context, q model.PodcastLibraryQuery, subscribed bool, ids []string) (model.PodcastEpisodePage, error) {
	return withTxVal(s, ctx, true, func(tx *sql.Tx) (model.PodcastEpisodePage, error) {
		view, limit, offset := q.View, q.Limit, max(0, q.Offset)
		if view == "" {
			view = "all"
		}
		if limit <= 0 {
			limit = 100
		} else if limit > 500 {
			limit = 500
		}
		var feedTitle string
		var singleFeed *feedMeta
		if q.FeedID != "" && !subscribed {
			feed, err := loadPodcastFeed(tx, q.FeedID, false)
			if err != nil {
				return model.PodcastEpisodePage{}, err
			}
			feedTitle, singleFeed = feed.Title, &feedMeta{feed.Title, feed.Author, feed.Image}
		}

		var clauses []string
		var args []any
		from := "FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id"
		if singleFeed != nil && view != "inbox" {
			from = "FROM podcast_episodes e"
		}
		if subscribed || view == "inbox" || (view != "saved" && view != "continue" && view != "history" && q.FeedID == "") {
			clauses = append(clauses, "f.subscribed = 1")
		}
		if subscribed {
			if len(ids) > 0 {
				raw, err := json.Marshal(ids)
				if err != nil {
					return model.PodcastEpisodePage{}, err
				}
				clauses, args = append(clauses, "e.id IN (SELECT value FROM json_each(?))"), append(args, string(raw))
			}
			if view == "queue" {
				from += " JOIN podcast_queue pq ON pq.episode_id = e.id"
			}
		}
		from += podcastViewJoinMap[view]
		if view == "continue" {
			clauses = append(clauses, "p.completed = 0 AND p.position_ms > 0")
		} else if !q.DownloadedOnly || q.Status != "" {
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
			clauses, args = append(clauses, "e.feed_id = ?"), append(args, q.FeedID)
		}
		if needle := strings.ToLower(strings.TrimSpace(q.Query)); needle != "" {
			if canUseFTSQuery(needle) {
				matched, err := ftsMatchRowIDs(ctx, tx, "podcast_episodes_fts", needle)
				if err != nil || len(matched) == 0 {
					return makeEpisodePage(nil, 0, offset, feedTitle), err
				}
				if len(matched) <= ftsSparseCap {
					ph, ridArgs := inPlaceholders(matched)
					clauses, args = append(clauses, "e.rowid IN ("+ph+")", "instr(e.title_lower, ?) > 0"), append(args, append(ridArgs, needle)...)
				} else {
					clauses, args = append(clauses, "e.rowid IN (SELECT rowid FROM podcast_episodes_fts WHERE podcast_episodes_fts MATCH ?)"), append(args, ftsPhraseQuery(needle))
				}
			} else {
				clauses, args = append(clauses, "instr(e.title_lower, ?) > 0"), append(args, needle)
			}
		}
		if cond := progressStatusClause(q.Status); cond != "" {
			clauses = append(clauses, cond)
		}
		where := ""
		if len(clauses) > 0 {
			where = "WHERE " + strings.Join(clauses, " AND ")
		}
		orderBy := podcastSortOrderMap[q.Sort]
		if orderBy == "" {
			orderBy = "ORDER BY e.published DESC, e.source_order ASC, e.id ASC"
		}
		if subscribed && view == "queue" {
			orderBy = "ORDER BY pq.position ASC"
		} else if view == "history" {
			orderBy = "ORDER BY h.played_at DESC, e.id ASC"
		} else if view == "continue" {
			orderBy = "ORDER BY p.updated_at DESC, e.id ASC"
		}
		if q.DownloadedOnly {
			checker := newOfflineFileChecker(s.statFile)
			return collectFilteredDownloadPage(ctx, tx, checker, limit, offset, feedTitle, singleFeed, "SELECT e.id, d.file_path "+from+" "+where+" "+orderBy, args, func(sc sqlScanner) (string, bool, error) {
				var id, path string
				err := sc.Scan(&id, &path)
				return id, err == nil && checker.valid(path), err
			})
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
			return model.PodcastEpisodePage{}, err
		}
		if offset >= total {
			return makeEpisodePage(nil, total, offset, feedTitle), nil
		}
		cols := episodeDetailSelectCols
		if singleFeed != nil {
			cols = episodeDetailSingleFeedCols
		}
		items, err := queryEpisodeDetails(ctx, tx, min(limit, total-offset), nil, singleFeed, cols+" "+from+" "+where+" "+orderBy+" LIMIT ? OFFSET ?", append(args, limit, offset)...)
		return makeEpisodePage(items, total, offset, feedTitle), err
	})
}

// ---- progress, history, saved, inbox, queue, bookmarks ----

func (s *Store) withMatchingEpisodeMediaTx(episodeID string, expectedMedia model.PodcastEpisodeMedia, fn func(*sql.Tx) error) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		media, found, err := lookupAudioMediaTx(tx, episodeID)
		if err != nil || !found || (expectedMedia.URL != "" && media != expectedMedia) {
			return err
		}
		return fn(tx)
	})
}
func (s *Store) SavePodcastProgress(episodeID string, expectedMedia model.PodcastEpisodeMedia, positionMs, durationMs int64, completed bool) error {
	return s.withMatchingEpisodeMediaTx(episodeID, expectedMedia, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at) VALUES(?,?,?,?,?)
			ON CONFLICT(episode_id) DO UPDATE SET position_ms=excluded.position_ms,
			duration_ms=CASE WHEN excluded.duration_ms > 0 THEN excluded.duration_ms ELSE podcast_progress.duration_ms END,
			completed=CASE WHEN excluded.completed != 0 THEN 1 ELSE podcast_progress.completed END, updated_at=excluded.updated_at`,
			episodeID, max(0, positionMs), max(0, durationMs), boolToInt(completed), nowRFC3339())
		return err
	})
}
func (s *Store) ResetPodcastProgress(episodeID string, expectedMedia model.PodcastEpisodeMedia, positionMs int64) error {
	return s.withMatchingEpisodeMediaTx(episodeID, expectedMedia, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO podcast_progress(episode_id, position_ms, duration_ms, completed, updated_at) VALUES(?,?,0,0,?)
			ON CONFLICT(episode_id) DO UPDATE SET position_ms=excluded.position_ms, completed=0, updated_at=excluded.updated_at`,
			episodeID, max(0, positionMs), nowRFC3339())
		return err
	})
}
func (s *Store) MarkPodcastEpisodesBatch(episodeIDs []string, played bool) (int, error) {
	rep, err := s.markPodcastEpisodes(context.Background(), episodeIDs, played, false)
	return rep.Updated, err
}
func (s *Store) AddPodcastPlay(episodeID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		r := sqlRunner{ctx: context.Background(), q: tx}
		r.exec("INSERT INTO podcast_history(episode_id, played_at) SELECT id, ?2 FROM podcast_episodes WHERE id = ?1", episodeID, nowRFC3339())
		r.do(func() error { return trimHistoryTx(tx, "podcast_history", 2000) })
		return r.err
	})
}
func (s *Store) SavePodcastEpisode(episodeID string, saved bool) error {
	_, err := s.SetPodcastEpisodeSaved(context.Background(), episodeID, saved)
	return err
}
func (s *Store) IsPodcastSaved(episodeID string) (bool, error) {
	return rowExists(context.Background(), s.db, "SELECT EXISTS(SELECT 1 FROM podcast_saved WHERE episode_id = ?)", episodeID)
}
func (s *Store) DismissPodcastInbox(episodeID string) error {
	_, err := s.db.Exec("DELETE FROM podcast_inbox WHERE episode_id = ?", episodeID)
	return err
}
func (s *Store) ListPodcastQueue() ([]model.PodcastEpisodeDetail, error) {
	return queryEpisodeDetails(context.Background(), s.db, 0, nil, nil,
		`SELECT e.feed_id, e.json, f.json, p.position_ms, p.duration_ms, p.completed, EXISTS(SELECT 1 FROM podcast_saved s WHERE s.episode_id = e.id), 1, EXISTS(SELECT 1 FROM podcast_inbox i WHERE i.episode_id = e.id), d.json
		FROM podcast_queue q JOIN podcast_episodes e ON e.id = q.episode_id JOIN podcast_feeds f ON f.id = e.feed_id LEFT JOIN podcast_progress p ON p.episode_id = e.id LEFT JOIN podcast_downloads d ON d.episode_id = e.id ORDER BY q.position ASC`)
}
func (s *Store) PodcastQueueCount() (int, error) {
	var n int
	return n, s.db.QueryRow("SELECT COUNT(*) FROM podcast_queue").Scan(&n)
}
func (s *Store) mutateQueueTx(requireEpisodeID string, fn func(ids []string) ([]string, bool, error)) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		if requireEpisodeID != "" {
			if err := requirePodcastEpisodeTx(context.Background(), tx, requireEpisodeID); err != nil {
				return err
			}
		}
		ids, err := queryStringSlice(tx, "SELECT episode_id FROM podcast_queue ORDER BY position ASC")
		if err != nil {
			return err
		}
		out, changed, err := fn(ids)
		if err != nil || !changed {
			return err
		}
		r := sqlRunner{ctx: context.Background(), q: tx}
		r.exec("DELETE FROM podcast_queue")
		for i, id := range out {
			r.exec("INSERT INTO podcast_queue(episode_id, position) VALUES(?, ?)", id, i)
		}
		return r.err
	})
}
func (s *Store) PodcastQueueAdd(episodeID string) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error {
		if err := requirePodcastEpisodeTx(context.Background(), tx, episodeID); err != nil {
			return err
		}
		_, err := tx.Exec("INSERT OR IGNORE INTO podcast_queue(episode_id, position) VALUES(?, COALESCE((SELECT MAX(position) + 1 FROM podcast_queue), 0))", episodeID)
		return err
	})
}
func (s *Store) PodcastQueueNext(episodeID, afterEpisodeID string) error {
	return s.mutateQueueTx(episodeID, func(ids []string) ([]string, bool, error) {
		if afterEpisodeID == episodeID {
			if slices.Contains(ids, episodeID) {
				return nil, false, nil
			}
			afterEpisodeID = ""
		}
		filtered := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == episodeID })
		insertAt := 0
		if afterEpisodeID != "" {
			if idx := slices.Index(filtered, afterEpisodeID); idx >= 0 {
				insertAt = idx + 1
			}
		}
		return slices.Insert(filtered, insertAt, episodeID), true, nil
	})
}
func (s *Store) PodcastQueueRemove(episodeID string) error {
	_, err := s.db.Exec("DELETE FROM podcast_queue WHERE episode_id = ?", episodeID)
	return err
}
func (s *Store) PodcastQueueClear() error {
	_, err := s.ClearPodcastQueueWithCount(context.Background())
	return err
}
func (s *Store) PodcastQueueMove(episodeID string, toIndex int) error {
	return s.mutateQueueTx("", func(ids []string) ([]string, bool, error) {
		idx := slices.Index(ids, episodeID)
		if idx < 0 {
			return nil, false, ErrPodcastNotFound
		}
		filtered := slices.Delete(ids, idx, idx+1)
		return slices.Insert(filtered, max(0, min(toIndex, len(filtered))), episodeID), true, nil
	})
}
func (s *Store) PodcastQueueConsume(episodeID string) (string, error) {
	return withTxVal(s, context.Background(), false, func(tx *sql.Tx) (string, error) {
		var pos int
		if err := tx.QueryRow("SELECT position FROM podcast_queue WHERE episode_id = ?", episodeID).Scan(&pos); errors.Is(err, sql.ErrNoRows) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		var nextID string
		if err := tx.QueryRow("SELECT episode_id FROM podcast_queue WHERE position > ? ORDER BY position ASC LIMIT 1", pos).Scan(&nextID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		_, err := tx.Exec("DELETE FROM podcast_queue WHERE episode_id = ?", episodeID)
		return nextID, err
	})
}
func (s *Store) ListPodcastBookmarks(episodeID string) ([]model.PodcastBookmark, error) {
	return queryList(context.Background(), s.db, 0, scanBookmark, "SELECT id, episode_id, position_ms, note FROM podcast_bookmarks WHERE episode_id = ? ORDER BY position_ms ASC, id ASC", episodeID)
}

// ---- downloads ----

func savePodcastDownloadTx(tx *sql.Tx, dl model.PodcastDownload) error {
	raw, err := json.Marshal(dl)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO podcast_downloads(episode_id, state, enqueued_at, download_url, media_url, media_bytes, media_duration_ms, file_path, json)
		VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(episode_id) DO UPDATE SET state=excluded.state, enqueued_at=excluded.enqueued_at,
		download_url=excluded.download_url, media_url=excluded.media_url, media_bytes=excluded.media_bytes,
		media_duration_ms=excluded.media_duration_ms, file_path=excluded.file_path, json=excluded.json`,
		dl.EpisodeID, dl.State, dl.EnqueuedAt, dl.URL, dl.Media.URL, dl.Media.Bytes, dl.Media.DurationMs, dl.Path, string(raw))
	return err
}
func scanDownloadJSON(sc sqlScanner) (model.PodcastDownload, error) {
	var raw string
	var dl model.PodcastDownload
	if err := sc.Scan(&raw); err != nil {
		return dl, err
	}
	return dl, json.Unmarshal([]byte(raw), &dl)
}
func (s *Store) GetPodcastDownload(episodeID string) (model.PodcastDownload, bool, error) {
	return queryOne(context.Background(), s.db, scanDownloadJSON, "SELECT json FROM podcast_downloads WHERE episode_id = ?", episodeID)
}
func (s *Store) SavePodcastDownload(dl model.PodcastDownload) error {
	return s.withTx(context.Background(), func(tx *sql.Tx) error { return savePodcastDownloadTx(tx, dl) })
}
func (s *Store) updateDownloadTx(episodeID string, fn func(model.PodcastDownload) (model.PodcastDownload, bool)) (model.PodcastDownload, bool, error) {
	var updated model.PodcastDownload
	var changed bool
	err := s.withTx(context.Background(), func(tx *sql.Tx) error {
		cur, ok, err := queryOne(context.Background(), tx, scanDownloadJSON, "SELECT json FROM podcast_downloads WHERE episode_id = ?", episodeID)
		if err != nil || !ok {
			return err
		}
		if next, apply := fn(cur); apply {
			if err := savePodcastDownloadTx(tx, next); err != nil {
				return err
			}
			updated, changed = next, true
		}
		return nil
	})
	return updated, changed, err
}
func (s *Store) UpdatePodcastDownloadCAS(dl model.PodcastDownload) (bool, error) {
	_, ok, err := s.updateDownloadTx(dl.EpisodeID, func(cur model.PodcastDownload) (model.PodcastDownload, bool) {
		return dl, cur.Generation == dl.Generation && cur.State == model.DownloadDownloading
	})
	return ok, err
}
func (s *Store) ClaimPodcastDownload(expected model.PodcastDownload) (model.PodcastDownload, bool, error) {
	return s.updateDownloadTx(expected.EpisodeID, func(cur model.PodcastDownload) (model.PodcastDownload, bool) {
		if cur.Generation != expected.Generation || (cur.State != model.DownloadQueued && cur.State != model.DownloadDownloading) {
			return model.PodcastDownload{}, false
		}
		cur.State, cur.Error, cur.RetryAt, cur.BytesPerSecond = model.DownloadDownloading, "", "", 0
		cur.Generation++
		return cur, true
	})
}
func (s *Store) ListPodcastDownloads() ([]model.PodcastEpisodeDetail, error) {
	return queryEpisodeDetails(context.Background(), s.db, 0, nil, nil,
		episodeDetailSelectCols+" FROM podcast_downloads d JOIN podcast_episodes e ON e.id = d.episode_id JOIN podcast_feeds f ON f.id = e.feed_id LEFT JOIN podcast_progress p ON p.episode_id = e.id WHERE d.state != 'removed'"+downloadOrderSQL)
}
func (s *Store) QueryPodcastDownloads(ctx context.Context, stateFilter string, limit, offset int) (model.PodcastEpisodePage, error) {
	if limit <= 0 {
		limit = 50
	} else if limit > 200 {
		limit = 200
	}
	offset, stateFilter = max(0, offset), strings.TrimSpace(stateFilter)
	if stateFilter == model.DownloadRemoved {
		return makeEpisodePage(nil, 0, offset, ""), nil
	}
	return withTxVal(s, ctx, true, func(tx *sql.Tx) (model.PodcastEpisodePage, error) {
		const baseFrom = "FROM podcast_downloads d JOIN podcast_episodes e ON e.id = d.episode_id JOIN podcast_feeds f ON f.id = e.feed_id"
		if stateFilter == model.DownloadComplete || stateFilter == model.DownloadStale {
			wantComplete := stateFilter == model.DownloadComplete
			cWhere, cOrder := "WHERE d.state IN ('complete', 'stale')", "ORDER BY CASE d.state WHEN 'complete' THEN 4 ELSE 5 END, d.enqueued_at DESC, d.episode_id ASC"
			if wantComplete {
				cWhere, cOrder = "WHERE "+completeMediaMatchSQL, "ORDER BY d.enqueued_at DESC, d.episode_id ASC"
			}
			checker := newOfflineFileChecker(s.statFile)
			q := fmt.Sprintf("SELECT d.episode_id, d.state, d.file_path, CASE WHEN %s THEN 1 ELSE 0 END %s %s %s", completeMediaMatchSQL, baseFrom, cWhere, cOrder)
			return collectFilteredDownloadPage(ctx, tx, checker, limit, offset, "", nil, q, nil, func(sc sqlScanner) (string, bool, error) {
				var id, state, path string
				var mediaOK int
				err := sc.Scan(&id, &state, &path, &mediaOK)
				return id, err == nil && (state == model.DownloadComplete && mediaOK != 0 && checker.valid(path)) == wantComplete, err
			})
		}
		where, args := "WHERE d.state != 'removed'", []any(nil)
		if stateFilter != "" {
			where, args = "WHERE d.state = ?", []any{stateFilter}
		}
		var total int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) "+baseFrom+" "+where, args...).Scan(&total); err != nil {
			return model.PodcastEpisodePage{}, err
		}
		if offset >= total {
			return makeEpisodePage(nil, total, offset, ""), nil
		}
		items, err := queryEpisodeDetails(ctx, tx, min(limit, total-offset), newOfflineFileChecker(s.statFile), nil,
			episodeDetailSelectCols+" "+baseFrom+" LEFT JOIN podcast_progress p ON p.episode_id = e.id "+where+downloadOrderSQL+" LIMIT ? OFFSET ?", append(args, limit, offset)...)
		return makeEpisodePage(items, total, offset, ""), err
	})
}
func (s *Store) ListRawPodcastDownloads() ([]model.PodcastDownload, error) {
	return queryList(context.Background(), s.db, 0, func(sc sqlScanner) (model.PodcastDownload, bool, error) {
		var raw string
		if err := sc.Scan(&raw); err != nil {
			return model.PodcastDownload{}, false, err
		}
		var dl model.PodcastDownload
		return dl, json.Unmarshal([]byte(raw), &dl) == nil, nil
	}, "SELECT json FROM podcast_downloads WHERE state != 'removed' ORDER BY enqueued_at ASC, episode_id ASC")
}
func scanDownloadUsage(sc sqlScanner) (model.PodcastDownloadUsage, error) {
	var raw string
	var completed, inQueue int
	if err := sc.Scan(&raw, &completed, &inQueue); err != nil {
		return model.PodcastDownloadUsage{}, err
	}
	var dl model.PodcastDownload
	if err := json.Unmarshal([]byte(raw), &dl); err != nil {
		return model.PodcastDownloadUsage{}, err
	}
	return model.PodcastDownloadUsage{Download: dl, Completed: completed != 0, InQueue: inQueue != 0}, nil
}
func (s *Store) ListPodcastDownloadUsage() ([]model.PodcastDownloadUsage, error) {
	return queryList(context.Background(), s.db, 0, func(sc sqlScanner) (model.PodcastDownloadUsage, bool, error) {
		u, err := scanDownloadUsage(sc)
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
			return u, false, nil
		}
		return u, err == nil, err
	}, downloadUsageSelectSQL+" WHERE d.state != 'removed' ORDER BY d.enqueued_at ASC, d.episode_id ASC")
}
func (s *Store) GetPodcastDownloadUsage(episodeID string) (model.PodcastDownloadUsage, bool, error) {
	return queryOne(context.Background(), s.db, scanDownloadUsage, downloadUsageSelectSQL+" WHERE d.episode_id = ?", episodeID)
}
func (s *Store) ScheduledPodcastDownloads() ([]model.PodcastDownload, error) {
	return queryList(context.Background(), s.db, 0, func(sc sqlScanner) (model.PodcastDownload, bool, error) {
		var raw string
		var cleanup int
		if err := sc.Scan(&raw, &cleanup); err != nil {
			return model.PodcastDownload{}, false, err
		}
		var dl model.PodcastDownload
		if json.Unmarshal([]byte(raw), &dl) != nil {
			return dl, false, nil
		}
		dl.Cleanup = cleanup != 0
		return dl, true, nil
	}, `SELECT d.json, (d.state = 'complete') FROM podcast_downloads d JOIN podcast_episodes e ON e.id = d.episode_id
		LEFT JOIN podcast_progress p ON p.episode_id = e.id LEFT JOIN meta m ON m.key = 'podcast_settings:' || e.feed_id
		WHERE d.state IN ('queued', 'downloading')
		   OR (d.state = 'complete' AND COALESCE(p.completed, 0) = 1 AND m.value IS NOT NULL AND json_extract(m.value, '$.autoCleanup') = 1 AND NOT EXISTS(SELECT 1 FROM podcast_queue q WHERE q.episode_id = e.id))
		ORDER BY d.enqueued_at ASC, d.rowid ASC`)
}
func (s *Store) HasSimilarSubscribedEpisode(ctx context.Context, excludeFeed, guid, media string) (bool, error) {
	if guid != "" {
		if found, err := rowExists(ctx, s.db, "SELECT EXISTS(SELECT 1 FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id WHERE e.identity = ? AND f.subscribed = 1 AND f.id <> ?)", "guid:"+guid, excludeFeed); err != nil || found {
			return found, err
		}
	}
	if media != "" {
		return rowExists(ctx, s.db, "SELECT EXISTS(SELECT 1 FROM podcast_episodes e JOIN podcast_feeds f ON f.id = e.feed_id WHERE e.enclosure_url = ? AND f.subscribed = 1 AND f.id <> ?)", media, excludeFeed)
	}
	return false, nil
}
