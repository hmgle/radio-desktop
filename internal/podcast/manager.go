package podcast

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

const (
	maxConcurrentDownloads = 2
	maxConcurrentRefreshes = 4
)

// Manager coordinates background podcast downloads, auto-cleanup, and
// periodic feed refreshes under the application's lifecycle context.
type Manager struct {
	store  *store.Store
	client *Client

	dataDir                string
	downloadDirFn          func() string
	refreshHoursFn         func() int
	activeEpisodeIDFn      func() string
	isSubtitleActiveFn     func(episodeID string) bool
	coord                  *EpisodeCoordinator
	onChanged              func(reason string)
	onProgress             func(ev DownloadProgressEvent)
	onActiveDownloadsDelta func()

	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	started bool
	wg      sync.WaitGroup
	active  map[string]context.CancelFunc
	wakeCh  chan struct{}
}

// ManagerConfig configures a podcast Manager.
type ManagerConfig struct {
	Store                    *store.Store
	Client                   *Client
	DataDir                  string
	DownloadDir              func() string
	RefreshHours             func() int
	ActiveEpisodeID          func() string
	IsSubtitleActive         func(episodeID string) bool
	Coordinator              *EpisodeCoordinator
	OnChanged                func(reason string)
	OnProgress               func(ev DownloadProgressEvent)
	OnActiveDownloadsChanged func()
}

// NewManager creates a podcast background manager (call Start to run loops).
func NewManager(cfg ManagerConfig) *Manager {
	return &Manager{
		store:                  cfg.Store,
		client:                 cfg.Client,
		dataDir:                cfg.DataDir,
		downloadDirFn:          cfg.DownloadDir,
		refreshHoursFn:         cfg.RefreshHours,
		activeEpisodeIDFn:      cfg.ActiveEpisodeID,
		isSubtitleActiveFn:     cfg.IsSubtitleActive,
		coord:                  cfg.Coordinator,
		onChanged:              cfg.OnChanged,
		onProgress:             cfg.OnProgress,
		onActiveDownloadsDelta: cfg.OnActiveDownloadsChanged,
		active:                 make(map[string]context.CancelFunc),
		wakeCh:                 make(chan struct{}, 1),
	}
}

// Start launches the download scheduler and periodic auto-refresh loops.
func (m *Manager) Start(parent context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.ctx, m.cancel = context.WithCancel(parent)
	m.started = true
	m.wg.Add(2)
	m.mu.Unlock()

	go m.downloadLoop()
	go m.refreshLoop()
	m.Wake()
}

// Close cancels all active podcast downloads and waits for goroutines to exit.
func (m *Manager) Close() {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return
	}
	cancel := m.cancel
	for _, fn := range m.active {
		fn()
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

// Wake nudges the download scheduler immediately after queue mutations.
func (m *Manager) Wake() {
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// ActiveDownloadCount returns the number of currently running download workers.
func (m *Manager) ActiveDownloadCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.active)
}

// IsDownloadActive reports whether episodeID currently has an active download worker.
func (m *Manager) IsDownloadActive(episodeID string) bool {
	return m.isActive(episodeID)
}

func (m *Manager) isSubtitleBusy(episodeID string) bool {
	if m.coord != nil && m.coord.IsTranscriptionActive(episodeID) {
		return true
	}
	return m.isSubtitleActiveFn != nil && m.isSubtitleActiveFn(episodeID)
}

func (m *Manager) acquireDownloadOp(episodeID string) error {
	if m.coord != nil {
		return m.coord.TryAcquire(episodeID, OpDownload)
	}
	if m.isSubtitleActiveFn != nil && m.isSubtitleActiveFn(episodeID) {
		return ErrSubtitleBusy
	}
	return nil
}

func (m *Manager) releaseDownloadOp(episodeID string) {
	if m.coord != nil {
		m.coord.Release(episodeID, OpDownload)
	}
}

func (m *Manager) downloadDir() string {
	if m.downloadDirFn != nil {
		if custom := m.downloadDirFn(); custom != "" {
			return custom
		}
	}
	return filepath.Join(m.dataDir, "podcasts")
}

// DownloadDir returns the resolved offline download root directory.
func (m *Manager) DownloadDir() string {
	return m.downloadDir()
}

func (m *Manager) emitChanged(reason string) {
	if m.onChanged != nil {
		m.onChanged(reason)
	}
}

func (m *Manager) emitProgress(dl model.PodcastDownload) {
	if m.onProgress != nil {
		m.onProgress(DownloadProgressEvent{
			EpisodeID:      dl.EpisodeID,
			State:          dl.State,
			Bytes:          dl.Bytes,
			TotalBytes:     dl.TotalBytes,
			BytesPerSecond: dl.BytesPerSecond,
			Error:          dl.Error,
		})
	}
}

// ---- Download Controls ----

// EnqueueDownload queues an episode for offline download (or resumes a paused/failed one).
func (m *Manager) EnqueueDownload(episodeID string) (model.PodcastDownload, error) {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return model.PodcastDownload{}, err
	}
	defer m.releaseDownloadOp(episodeID)
	ep, err := m.store.GetPodcastEpisode(episodeID)
	if err != nil {
		return model.PodcastDownload{}, err
	}
	existing, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		return model.PodcastDownload{}, err
	}
	if found && existing.OfflinePath(ep.PodcastEpisode) != "" {
		return existing, nil
	}
	dl := existing
	if !found {
		dl = model.PodcastDownload{EpisodeID: episodeID}
	}
	dl.State = model.DownloadQueued
	dl.Error = ""
	dl.Retries = 0
	dl.RetryAt = ""
	dl.BytesPerSecond = 0
	dl.EnqueuedAt = time.Now().UTC().Format(time.RFC3339Nano)
	dl.Generation++
	if err := m.store.SavePodcastDownload(dl); err != nil {
		return model.PodcastDownload{}, err
	}
	m.emitProgress(dl)
	m.emitChanged("downloads")
	m.Wake()
	return dl, nil
}

// PauseDownload pauses a queued or active download, keeping any .part staging file.
func (m *Manager) PauseDownload(episodeID string) (model.PodcastDownload, error) {
	return m.transitionDownload(episodeID, model.DownloadPaused, false)
}

// CancelDownload cancels a queued/active download and removes its .part staging file.
func (m *Manager) CancelDownload(episodeID string) (model.PodcastDownload, error) {
	return m.transitionDownload(episodeID, model.DownloadCancelled, true)
}

// RemoveDownload removes both the downloaded audio file and any staging file.
func (m *Manager) RemoveDownload(episodeID string) error {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return err
	}
	defer m.releaseDownloadOp(episodeID)
	m.cancelActive(episodeID)
	dl, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if dl.Path != "" {
		_ = os.Remove(dl.Path)
	}
	_ = os.Remove(DownloadPath(m.downloadDir(), episodeID))
	_ = os.Remove(stagingPath(m.downloadDir(), episodeID))

	dl.State = model.DownloadRemoved
	dl.Bytes = 0
	dl.TotalBytes = 0
	dl.BytesPerSecond = 0
	dl.Error = ""
	dl.RetryAt = ""
	dl.Generation++
	if err := m.store.SavePodcastDownload(dl); err != nil {
		return err
	}
	m.emitProgress(dl)
	m.emitChanged("downloads")
	return nil
}

func (m *Manager) transitionDownload(episodeID, targetState string, removeStaging bool) (model.PodcastDownload, error) {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return model.PodcastDownload{}, err
	}
	defer m.releaseDownloadOp(episodeID)
	m.cancelActive(episodeID)
	dl, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		return model.PodcastDownload{}, err
	}
	if !found {
		return model.PodcastDownload{}, store.ErrPodcastNotFound
	}
	if dl.State == model.DownloadComplete {
		return dl, nil
	}
	dl.State = targetState
	dl.RetryAt = ""
	dl.BytesPerSecond = 0
	dl.Generation++
	if removeStaging {
		dl.Bytes = 0
		_ = os.Remove(stagingPath(m.downloadDir(), episodeID))
	}
	if err := m.store.SavePodcastDownload(dl); err != nil {
		return model.PodcastDownload{}, err
	}
	m.emitProgress(dl)
	m.emitChanged("downloads")
	return dl, nil
}

func (m *Manager) cancelActive(episodeID string) {
	m.mu.Lock()
	cancel := m.active[episodeID]
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// DownloadStats summarizes offline download counts and disk usage.
func (m *Manager) DownloadStats() (model.PodcastDownloadStats, error) {
	rows, err := m.store.ListRawPodcastDownloads()
	if err != nil {
		return model.PodcastDownloadStats{}, err
	}
	dir := m.downloadDir()
	_ = os.MkdirAll(dir, 0o755)
	avail, _ := availableDiskSpace(dir)
	stats := model.PodcastDownloadStats{
		Downloads:      len(rows),
		AvailableBytes: int64(avail),
		Directory:      dir,
	}
	for _, d := range rows {
		stats.Bytes += d.Bytes
		if d.State == model.DownloadComplete {
			stats.Completed++
		}
	}
	return stats, nil
}

// ---- Background Loops ----

func (m *Manager) downloadLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		m.scheduleTick()
		select {
		case <-m.ctx.Done():
			return
		case <-m.wakeCh:
		case <-ticker.C:
		}
	}
}

func (m *Manager) scheduleTick() {
	if m.ctx.Err() != nil {
		return
	}
	items, err := m.store.ScheduledPodcastDownloads()
	if err != nil {
		return
	}
	now := time.Now().UTC()
	activeEp := ""
	if m.activeEpisodeIDFn != nil {
		activeEp = m.activeEpisodeIDFn()
	}

	for _, item := range items {
		if m.ctx.Err() != nil {
			return
		}
		if item.Cleanup {
			if item.EpisodeID == activeEp || m.isActive(item.EpisodeID) || m.isSubtitleBusy(item.EpisodeID) {
				continue
			}
			if err := m.RemoveDownload(item.EpisodeID); err != nil {
				log.Printf("podcast auto-cleanup %s: %v", item.EpisodeID, err)
			}
			continue
		}
		if item.RetryAt != "" {
			if retryTime, perr := time.Parse(time.RFC3339Nano, item.RetryAt); perr == nil && now.Before(retryTime) {
				continue
			}
		}
		m.mu.Lock()
		busy := len(m.active) >= maxConcurrentDownloads
		_, running := m.active[item.EpisodeID]
		m.mu.Unlock()
		if busy || running || m.isSubtitleBusy(item.EpisodeID) {
			continue
		}
		if err := m.acquireDownloadOp(item.EpisodeID); err != nil {
			continue
		}

		claimed, ok, err := m.store.ClaimPodcastDownload(item)
		if err != nil || !ok {
			m.releaseDownloadOp(item.EpisodeID)
			continue
		}
		dlCtx, dlCancel := context.WithCancel(m.ctx)
		m.mu.Lock()
		m.active[item.EpisodeID] = dlCancel
		m.wg.Add(1)
		m.mu.Unlock()
		if m.onActiveDownloadsDelta != nil {
			m.onActiveDownloadsDelta()
		}

		go func(dl model.PodcastDownload) {
			defer func() {
				dlCancel()
				m.mu.Lock()
				delete(m.active, dl.EpisodeID)
				m.mu.Unlock()
				m.releaseDownloadOp(dl.EpisodeID)
				if m.onActiveDownloadsDelta != nil {
					m.onActiveDownloadsDelta()
				}
				m.wg.Done()
				if m.ctx.Err() == nil {
					m.Wake()
				}
			}()
			_ = m.downloadOne(dlCtx, dl)
		}(claimed)
	}
}

func (m *Manager) isActive(episodeID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.active[episodeID]
	return ok
}

// ---- Feed Refresh ----

// RefreshFeeds refreshes one feed (when feedID != "") or all subscribed feeds
// concurrently (up to 4 workers), recording per-feed outcomes and emitting
// podcast change notifications.
func (m *Manager) RefreshFeeds(ctx context.Context, feedID string) ([]model.PodcastRefreshResult, error) {
	var feeds []model.PodcastFeed
	if feedID != "" {
		f, err := m.store.GetPodcastFeed(feedID)
		if err != nil {
			return nil, err
		}
		feeds = []model.PodcastFeed{f}
	} else {
		var err error
		feeds, err = m.store.ListPodcastFeeds(ctx, "")
		if err != nil {
			return nil, err
		}
	}
	return m.refreshList(ctx, feeds)
}

func (m *Manager) refreshList(ctx context.Context, feeds []model.PodcastFeed) ([]model.PodcastRefreshResult, error) {
	results := make([]model.PodcastRefreshResult, 0, len(feeds))
	if len(feeds) == 0 {
		return results, nil
	}
	for start := 0; start < len(feeds); start += maxConcurrentRefreshes {
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		end := min(start+maxConcurrentRefreshes, len(feeds))
		batch := feeds[start:end]
		type fetchOutcome struct {
			preview *model.PodcastPreview
			notMod  bool
			err     error
		}
		outcomes := make([]fetchOutcome, len(batch))
		var wg sync.WaitGroup
		for i, f := range batch {
			wg.Add(1)
			go func(idx int, feed model.PodcastFeed) {
				defer wg.Done()
				if IsApplePodcastURL(feed.URL) {
					var (
						p      *model.PodcastPreview
						notMod bool
						err    error
					)
					if urls, derr := m.client.Discover(ctx, feed.URL); derr == nil && len(urls) > 0 {
						p, notMod, err = m.client.Fetch(ctx, urls[0], &feed)
					} else {
						err = derr
					}
					if (err != nil || (!notMod && p == nil)) &&
						!errors.Is(err, context.Canceled) &&
						!errors.Is(err, context.DeadlineExceeded) &&
						!errors.Is(err, ErrRateLimited) {
						if ap, _, aerr := m.client.FetchAppleShow(ctx, feed.URL, maxAppleLookupEpisodes); aerr == nil && ap != nil {
							ap.Feed.URL = feed.URL
							p, notMod, err = ap, false, nil
						} else if err == nil {
							err = aerr
						}
					}
					outcomes[idx] = fetchOutcome{preview: p, notMod: notMod, err: err}
					return
				}
				p, notMod, err := m.client.Fetch(ctx, feed.URL, &feed)
				outcomes[idx] = fetchOutcome{preview: p, notMod: notMod, err: err}
			}(i, f)
		}
		wg.Wait()

		for i, f := range batch {
			if ctx.Err() != nil {
				return results, ctx.Err()
			}
			out := outcomes[i]
			if out.err != nil {
				// Parent context cancellation is already handled above via ctx.Err();
				// a single feed's per-request timeout must record its failure and
				// let the remaining subscriptions continue refreshing.
				_ = m.store.RecordPodcastRefreshError(f, out.err.Error())
				results = append(results, model.PodcastRefreshResult{
					FeedID: f.ID,
					Title:  f.Title,
					URL:    f.URL,
					OK:     false,
					Error:  out.err.Error(),
				})
				continue
			}
			var previewPtr *model.PodcastPreview
			if !out.notMod {
				previewPtr = out.preview
			}
			newCount, err := m.store.RefreshMergePodcast(f, previewPtr)
			if err != nil {
				_ = m.store.RecordPodcastRefreshError(f, err.Error())
				results = append(results, model.PodcastRefreshResult{
					FeedID: f.ID,
					Title:  f.Title,
					URL:    f.URL,
					OK:     false,
					Error:  err.Error(),
				})
				continue
			}
			results = append(results, model.PodcastRefreshResult{
				FeedID:      f.ID,
				Title:       f.Title,
				URL:         f.URL,
				OK:          true,
				NewEpisodes: newCount,
			})
		}
	}
	m.emitChanged("feeds")
	m.Wake()
	return results, nil
}

func (m *Manager) refreshLoop() {
	defer m.wg.Done()
	// Wait briefly after startup before checking due feeds.
	initial := time.NewTimer(15 * time.Second)
	select {
	case <-m.ctx.Done():
		initial.Stop()
		return
	case <-initial.C:
	}

	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		m.checkDueRefreshes()
		select {
		case <-m.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *Manager) checkDueRefreshes() {
	hours := 6
	if m.refreshHoursFn != nil {
		hours = m.refreshHoursFn()
	}
	if hours <= 0 {
		return
	}
	feeds, err := m.store.ListPodcastFeeds(m.ctx, "")
	if err != nil || len(feeds) == 0 {
		return
	}
	now := time.Now().UTC()
	var due []model.PodcastFeed
	for _, f := range feeds {
		if feedDueForRefresh(f, hours, now) {
			due = append(due, f)
		}
	}
	if len(due) > 0 {
		_, _ = m.refreshList(m.ctx, due)
	}
}

func feedDueForRefresh(f model.PodcastFeed, refreshHours int, now time.Time) bool {
	if f.RefreshedAt == "" {
		return true
	}
	at, err := time.Parse(time.RFC3339Nano, f.RefreshedAt)
	if err != nil {
		return true
	}
	elapsed := now.Sub(at)
	if f.Error != "" {
		shift := min(f.Failures, 8)
		backoff := min(24*time.Hour, (5*time.Minute)<<shift)
		return elapsed >= backoff
	}
	return elapsed >= time.Duration(refreshHours)*time.Hour
}
