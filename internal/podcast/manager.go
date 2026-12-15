package podcast

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

const (
	maxConcurrentDownloads     = 2
	maxConcurrentRefreshes     = 4
	maxPeriodicRefreshSlots    = maxConcurrentRefreshes - 1
	defaultInitialRefreshDelay = 15 * time.Second
	defaultRefreshInterval     = 5 * time.Minute
)

// A flight covers both the HTTP request and its database transaction.
// Closing done publishes the result to other callers refreshing this feed.
type refreshFlight struct {
	done     chan struct{}
	revision uint64
	result   model.PodcastRefreshResult
	err      error
}

// Manager coordinates background podcast downloads, auto-cleanup, and
// periodic feed refreshes under the application's lifecycle context.
type Manager struct {
	store  *store.Store
	client *Client

	dataDir                string
	downloadDirFn          func() string
	maxStorageBytesFn      func() int64
	refreshHoursFn         func() int
	activeEpisodeIDFn      func() string
	isSubtitleActiveFn     func(episodeID string) bool
	coord                  *EpisodeCoordinator
	onChanged              func(reason string)
	onProgress             func(ev DownloadProgressEvent)
	onActiveDownloadsDelta func()

	initialRefreshDelay time.Duration
	refreshInterval     time.Duration

	mu            sync.Mutex
	ctx           context.Context
	cancel        context.CancelFunc
	started       bool
	wg            sync.WaitGroup
	active        map[string]context.CancelFunc
	wakeCh        chan struct{}
	refreshWakeCh chan struct{}
	pending       map[string]uint64
	running       map[string]uint64
	flights       map[string]*refreshFlight
	refreshSem    chan struct{}

	// Serializes download control transitions (enqueue/pause/cancel/remove)
	// against worker finalization (rename + CAS) without holding locks across
	// network I/O or callbacks.
	dlStateMu sync.Mutex
}

// ManagerConfig configures a podcast Manager.
type ManagerConfig struct {
	Store                    *store.Store
	Client                   *Client
	DataDir                  string
	DownloadDir              func() string
	MaxStorageBytes          func() int64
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
		maxStorageBytesFn:      cfg.MaxStorageBytes,
		refreshHoursFn:         cfg.RefreshHours,
		activeEpisodeIDFn:      cfg.ActiveEpisodeID,
		isSubtitleActiveFn:     cfg.IsSubtitleActive,
		coord:                  cfg.Coordinator,
		onChanged:              cfg.OnChanged,
		onProgress:             cfg.OnProgress,
		onActiveDownloadsDelta: cfg.OnActiveDownloadsChanged,
		active:                 make(map[string]context.CancelFunc),
		wakeCh:                 make(chan struct{}, 1),
		refreshWakeCh:          make(chan struct{}, 1),
		initialRefreshDelay:    defaultInitialRefreshDelay,
		refreshInterval:        defaultRefreshInterval,
		pending:                make(map[string]uint64),
		running:                make(map[string]uint64),
		flights:                make(map[string]*refreshFlight),
		refreshSem:             make(chan struct{}, maxConcurrentRefreshes),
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
	m.wg.Add(3)
	m.mu.Unlock()

	go m.downloadLoop()
	go m.refreshLoop()
	go m.periodicRefreshLoop()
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

// EnqueueRefresh requests an immediate sync of a committed subscription.
// A newer subscription revision needs its own sync even when the previous
// request is still running, since the store discards stale results.
func (m *Manager) EnqueueRefresh(feed model.PodcastFeed) {
	if feed.ID == "" || !feed.Subscribed {
		return
	}
	m.mu.Lock()
	if feed.Revision > max(m.running[feed.ID], m.pending[feed.ID]) {
		m.pending[feed.ID] = feed.Revision
	}
	m.mu.Unlock()
	m.wakeRefreshLoop()
}

func (m *Manager) wakeRefreshLoop() {
	select {
	case m.refreshWakeCh <- struct{}{}:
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

func (m *Manager) maxStorageBytes() int64 {
	if m.maxStorageBytesFn != nil {
		if v := m.maxStorageBytesFn(); v > 0 {
			return v
		}
	}
	return 0
}

func fileSizeRegular(path string) int64 {
	if path == "" {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return 0
	}
	return info.Size()
}

func downloadCompleteBytes(dlDir string, dl model.PodcastDownload) int64 {
	if dl.State != model.DownloadComplete {
		return 0
	}
	if dl.Path != "" {
		if sz := fileSizeRegular(dl.Path); sz > 0 {
			return sz
		}
	}
	return fileSizeRegular(DownloadPath(dlDir, dl.EpisodeID))
}

func downloadPartialBytes(dlDir string, dl model.PodcastDownload) int64 {
	if dl.State == model.DownloadComplete {
		return 0
	}
	return fileSizeRegular(stagingPath(dlDir, dl.EpisodeID))
}

func (m *Manager) activeEpisodeID() string {
	if m.activeEpisodeIDFn != nil {
		return m.activeEpisodeIDFn()
	}
	return ""
}

// enforceStorageLimit reclaims oldest played downloads when offline audio exceeds
// the configured storage cap (plus reserveBytes for an incoming download).
// Unplayed downloads are never silently evicted; if reserveBytes still cannot fit,
// ErrStorageLimitExceeded is returned.
func (m *Manager) enforceStorageLimit(reserveBytes int64, excludeEpisodeID string) error {
	maxBytes := m.maxStorageBytes()
	if maxBytes <= 0 {
		return nil
	}
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return nil
	}
	dlDir := m.downloadDir()
	var currentBytes int64
	type candidate struct {
		episodeID string
		bytes     int64
	}
	activeEp := m.activeEpisodeID()
	var evictable []candidate
	for _, u := range usage {
		cBytes := downloadCompleteBytes(dlDir, u.Download)
		pBytes := downloadPartialBytes(dlDir, u.Download)
		currentBytes += cBytes + pBytes
		if u.Download.State == model.DownloadComplete &&
			u.Completed &&
			!u.InQueue &&
			u.Download.EpisodeID != excludeEpisodeID &&
			u.Download.EpisodeID != activeEp &&
			!m.isActive(u.Download.EpisodeID) &&
			!m.isSubtitleBusy(u.Download.EpisodeID) &&
			cBytes > 0 {
			evictable = append(evictable, candidate{episodeID: u.Download.EpisodeID, bytes: cBytes})
		}
	}
	if currentBytes+reserveBytes <= maxBytes {
		return nil
	}
	for _, cand := range evictable {
		if currentBytes+reserveBytes <= maxBytes {
			break
		}
		if err := m.RemoveDownload(cand.episodeID); err == nil {
			currentBytes -= cand.bytes
		}
	}
	if reserveBytes > 0 && currentBytes+reserveBytes > maxBytes {
		return ErrStorageLimitExceeded
	}
	return nil
}

// DownloadStorageSummary inspects real disk usage and reclaimable counts for
// offline podcast audio downloads.
func (m *Manager) DownloadStorageSummary() (model.StorageSummary, error) {
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return model.StorageSummary{}, err
	}
	dlDir := m.downloadDir()
	_ = os.MkdirAll(dlDir, 0o755)
	avail, _ := availableDiskSpace(dlDir)
	activeEp := m.activeEpisodeID()

	out := model.StorageSummary{
		MaxStorageBytes: m.maxStorageBytes(),
		AvailableBytes:  int64(avail),
		DownloadDir:     dlDir,
		DataDir:         m.dataDir,
	}
	for _, u := range usage {
		dl := u.Download
		isBusy := dl.EpisodeID == activeEp || m.isActive(dl.EpisodeID) || m.isSubtitleBusy(dl.EpisodeID)
		if dl.State == model.DownloadComplete {
			sz := downloadCompleteBytes(dlDir, dl)
			out.AudioCompletedCount++
			out.AudioCompletedBytes += sz
			if u.Completed && !isBusy {
				out.PlayedAudioCount++
				out.PlayedAudioBytes += sz
			}
		} else {
			sz := downloadPartialBytes(dlDir, dl)
			out.AudioPartialBytes += sz
			if dl.State == model.DownloadDownloading || dl.State == model.DownloadQueued || m.isActive(dl.EpisodeID) {
				out.AudioActiveCount++
			} else if !isBusy {
				out.PartialReclaimCount++
				out.PartialReclaimBytes += sz
			}
		}
	}
	out.AudioBytes = out.AudioCompletedBytes + out.AudioPartialBytes
	return out, nil
}

// CleanupDownloads executes a rule-based cleanup of offline podcast audio files.
// Supported rules: "played", "stale_partials", "all_downloads".
func (m *Manager) CleanupDownloads(rule string) (model.StorageCleanupResult, error) {
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return model.StorageCleanupResult{}, err
	}
	dlDir := m.downloadDir()
	activeEp := m.activeEpisodeID()
	res := model.StorageCleanupResult{Rule: rule}

	for _, u := range usage {
		dl := u.Download
		var match bool
		switch rule {
		case "played":
			match = dl.State == model.DownloadComplete && u.Completed
		case "stale_partials":
			match = dl.State == model.DownloadPaused ||
				dl.State == model.DownloadFailed ||
				dl.State == model.DownloadCancelled ||
				dl.State == model.DownloadStale
		case "all_downloads":
			match = true
		default:
			return model.StorageCleanupResult{}, store.ErrPodcastNotFound
		}
		if !match {
			continue
		}
		if dl.EpisodeID == activeEp || m.isActive(dl.EpisodeID) || m.isSubtitleBusy(dl.EpisodeID) {
			res.SkippedActive++
			continue
		}
		sz := downloadCompleteBytes(dlDir, dl) + downloadPartialBytes(dlDir, dl)
		if err := m.RemoveDownload(dl.EpisodeID); err != nil {
			res.SkippedActive++
			continue
		}
		res.RemovedCount++
		res.FreedBytes += sz
	}
	return res, nil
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

	m.dlStateMu.Lock()
	existing, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		m.dlStateMu.Unlock()
		return model.PodcastDownload{}, err
	}
	if found && existing.OfflinePath(ep.PodcastEpisode) != "" {
		m.dlStateMu.Unlock()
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
		m.dlStateMu.Unlock()
		return model.PodcastDownload{}, err
	}
	cancel := m.activeCancel(episodeID)
	m.dlStateMu.Unlock()

	if cancel != nil {
		cancel()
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
	dlDir := m.downloadDir()

	m.dlStateMu.Lock()
	dl, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		m.dlStateMu.Unlock()
		return err
	}
	if !found {
		m.dlStateMu.Unlock()
		return nil
	}
	if dl.Path != "" {
		_ = os.Remove(dl.Path)
	}
	_ = os.Remove(DownloadPath(dlDir, episodeID))
	_ = os.Remove(stagingPath(dlDir, episodeID))

	dl.State = model.DownloadRemoved
	dl.Bytes = 0
	dl.TotalBytes = 0
	dl.BytesPerSecond = 0
	dl.Error = ""
	dl.RetryAt = ""
	dl.Generation++
	if err := m.store.SavePodcastDownload(dl); err != nil {
		m.dlStateMu.Unlock()
		return err
	}
	cancel := m.activeCancel(episodeID)
	m.dlStateMu.Unlock()

	if cancel != nil {
		cancel()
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
	dlDir := m.downloadDir()

	m.dlStateMu.Lock()
	dl, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		m.dlStateMu.Unlock()
		return model.PodcastDownload{}, err
	}
	if !found {
		m.dlStateMu.Unlock()
		return model.PodcastDownload{}, store.ErrPodcastNotFound
	}
	if dl.State == model.DownloadComplete {
		m.dlStateMu.Unlock()
		return dl, nil
	}
	dl.State = targetState
	dl.RetryAt = ""
	dl.BytesPerSecond = 0
	dl.Generation++
	if removeStaging {
		dl.Bytes = 0
		_ = os.Remove(stagingPath(dlDir, episodeID))
	}
	if err := m.store.SavePodcastDownload(dl); err != nil {
		m.dlStateMu.Unlock()
		return model.PodcastDownload{}, err
	}
	cancel := m.activeCancel(episodeID)
	m.dlStateMu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.emitProgress(dl)
	m.emitChanged("downloads")
	return dl, nil
}

func (m *Manager) activeCancel(episodeID string) context.CancelFunc {
	m.mu.Lock()
	cancel := m.active[episodeID]
	m.mu.Unlock()
	return cancel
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
	_ = m.enforceStorageLimit(0, "")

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
		if m.isSubtitleBusy(item.EpisodeID) {
			continue
		}
		if err := m.acquireDownloadOp(item.EpisodeID); err != nil {
			continue
		}

		// Serialize ClaimPodcastDownload + m.active registration under dlStateMu -> mu
		// so Pause/Cancel/Remove/Enqueue can never interleave between DB claim and
		// worker registration or collide on the same Generation.
		m.dlStateMu.Lock()
		m.mu.Lock()
		busy := len(m.active) >= maxConcurrentDownloads
		_, running := m.active[item.EpisodeID]
		m.mu.Unlock()
		if busy || running {
			m.dlStateMu.Unlock()
			m.releaseDownloadOp(item.EpisodeID)
			continue
		}
		claimed, ok, err := m.store.ClaimPodcastDownload(item)
		if err != nil || !ok {
			m.dlStateMu.Unlock()
			m.releaseDownloadOp(item.EpisodeID)
			continue
		}
		dlCtx, dlCancel := context.WithCancel(m.ctx)
		m.mu.Lock()
		m.active[item.EpisodeID] = dlCancel
		m.wg.Add(1)
		m.mu.Unlock()
		m.dlStateMu.Unlock()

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
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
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
	return m.refreshList(ctx, feeds, maxConcurrentRefreshes)
}

// Manual and periodic batches share the same worker pool limit and notify
// the UI once. Reserve one slot for new subscriptions during periodic work.
func (m *Manager) refreshList(ctx context.Context, feeds []model.PodcastFeed, workers int) ([]model.PodcastRefreshResult, error) {
	jobs := make(chan int, len(feeds))
	for i := range feeds {
		jobs <- i
	}
	close(jobs)

	results := make([]model.PodcastRefreshResult, len(feeds))
	errs := make([]error, len(feeds))
	var wg sync.WaitGroup
	for range min(workers, len(feeds)) {
		wg.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				results[i], errs[i] = m.refreshOne(ctx, feeds[i].ID, feeds[i].Revision)
			}
		})
	}
	wg.Wait()

	completed := results[:0]
	firstErr := ctx.Err()
	for i, result := range results {
		if firstErr == nil {
			firstErr = errs[i]
		}
		if result.FeedID != "" {
			completed = append(completed, result)
		}
	}
	if len(completed) > 0 {
		m.emitChanged("feeds")
		m.Wake()
	}
	return completed, firstErr
}

func (m *Manager) refreshOne(ctx context.Context, id string, revision uint64) (model.PodcastRefreshResult, error) {
	for ctx.Err() == nil {
		m.mu.Lock()
		if current := m.flights[id]; current != nil {
			m.mu.Unlock()
			// Wait without occupying a network slot. If the owner canceled
			// or refreshed an older subscription, try again as a new owner.
			select {
			case <-ctx.Done():
				return model.PodcastRefreshResult{}, ctx.Err()
			case <-current.done:
				if current.err == nil && current.revision >= revision {
					return current.result, nil
				}
				continue
			}
		}
		flight := &refreshFlight{done: make(chan struct{})}
		m.flights[id] = flight
		m.mu.Unlock()

		flight.result, flight.revision, flight.err = m.fetchAndMerge(ctx, id)
		m.mu.Lock()
		delete(m.flights, id)
		close(flight.done)
		m.mu.Unlock()
		return flight.result, flight.err
	}
	return model.PodcastRefreshResult{}, ctx.Err()
}

func (m *Manager) fetchAndMerge(ctx context.Context, id string) (model.PodcastRefreshResult, uint64, error) {
	select {
	case m.refreshSem <- struct{}{}:
		defer func() { <-m.refreshSem }()
	case <-ctx.Done():
		return model.PodcastRefreshResult{}, 0, ctx.Err()
	}

	// Re-read after waiting for a slot. The subscription may have changed
	// while queued, including cancellation or a change of feed URL.
	feed, err := m.store.GetPodcastFeed(id)
	if err != nil || !feed.Subscribed {
		return model.PodcastRefreshResult{}, feed.Revision, err
	}
	result := model.PodcastRefreshResult{FeedID: id, Title: feed.Title, URL: feed.URL}
	preview, _, err := m.client.RefreshFeed(ctx, feed)
	if ctx.Err() != nil {
		return model.PodcastRefreshResult{}, feed.Revision, ctx.Err()
	}
	if err == nil {
		// A nil preview is the conditional GET's 304 response.
		result.NewEpisodes, err = m.store.RefreshMergePodcast(feed, preview)
	}
	if err != nil {
		result.Error = err.Error()
		_ = m.store.RecordPodcastRefreshError(feed, result.Error)
	} else {
		result.OK = true
	}
	return result, feed.Revision, nil
}

func shouldRecoverInitialSync(f model.PodcastFeed) bool {
	return f.Subscribed && f.InitialSyncPending && f.RefreshedAt == "" && f.Failures == 0 && f.Error == ""
}

func (m *Manager) refreshLoop() {
	defer m.wg.Done()
	// Resume interrupted subscriptions even if periodic refresh is off.
	feeds, err := m.store.ListPodcastFeeds(m.ctx, "")
	if err == nil {
		for _, f := range feeds {
			if shouldRecoverInitialSync(f) {
				m.EnqueueRefresh(f)
			}
		}
	}
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-m.refreshWakeCh:
			m.mu.Lock()
			for id, rev := range m.pending {
				if len(m.running) == maxConcurrentRefreshes {
					break
				}
				if _, busy := m.running[id]; busy {
					continue
				}
				delete(m.pending, id)
				m.running[id] = rev
				m.wg.Go(func() { m.syncSubscription(id, rev) })
			}
			m.mu.Unlock()
		}
	}
}

func (m *Manager) syncSubscription(id string, revision uint64) {
	result, err := m.refreshOne(m.ctx, id, revision)
	m.mu.Lock()
	delete(m.running, id)
	_, superseded := m.pending[id]
	m.mu.Unlock()
	m.wakeRefreshLoop()
	if err == nil && result.FeedID != "" && !superseded {
		m.emitChanged("feeds")
		m.Wake()
	}
}

func (m *Manager) periodicRefreshLoop() {
	defer m.wg.Done()
	timer := time.NewTimer(m.initialRefreshDelay)
	defer timer.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-timer.C:
			m.checkDueRefreshes()
			timer.Reset(m.refreshInterval)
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
	if err != nil {
		return
	}
	now := time.Now().UTC()
	var due []model.PodcastFeed
	m.mu.Lock()
	for _, f := range feeds {
		if m.running[f.ID] == 0 && m.pending[f.ID] == 0 && m.flights[f.ID] == nil && feedDueForRefresh(f, hours, now) {
			due = append(due, f)
		}
	}
	m.mu.Unlock()
	_, _ = m.refreshList(m.ctx, due, maxPeriodicRefreshSlots)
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
