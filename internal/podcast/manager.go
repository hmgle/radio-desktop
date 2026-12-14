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
	maxConcurrentDownloads     = 2
	maxConcurrentRefreshes     = 4
	maxPeriodicRefreshSlots    = maxConcurrentRefreshes - 1
	defaultInitialRefreshDelay = 15 * time.Second
	defaultRefreshInterval     = 5 * time.Minute
)

type refreshFlight struct {
	feedID           string
	done             chan struct{}
	loaded           bool
	baseRevision     uint64
	wantRevision     uint64
	backgroundWanted bool
	skipped          bool
	result           model.PodcastRefreshResult
	err              error
}

type bgRefreshJob struct {
	feedID   string
	periodic bool
	flight   *refreshFlight
}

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

	initialRefreshDelay time.Duration
	refreshInterval     time.Duration

	mu             sync.Mutex
	ctx            context.Context
	cancel         context.CancelFunc
	started        bool
	wg             sync.WaitGroup
	active         map[string]context.CancelFunc
	wakeCh         chan struct{}
	refreshWakeCh  chan struct{}
	immediateQueue []string
	immediateSet   map[string]uint64
	periodicQueue  []string
	periodicSet    map[string]struct{}
	flights        map[string]*refreshFlight
	bgActive       int
	periodicActive int
	refreshSem     chan struct{}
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
		refreshWakeCh:          make(chan struct{}, 1),
		initialRefreshDelay:    defaultInitialRefreshDelay,
		refreshInterval:        defaultRefreshInterval,
		immediateSet:           make(map[string]uint64),
		periodicSet:            make(map[string]struct{}),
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

// EnqueueRefresh schedules an immediate asynchronous background refresh for a
// single subscribed feed (e.g., right after an instant/partial subscription).
// It runs independently of the periodic auto-refresh interval, deduplicates
// same-revision requests, and guarantees a follow-up refresh when a newer feed
// revision arrives while an older refresh is already in flight.
func (m *Manager) EnqueueRefresh(feedID string) {
	if feedID == "" || m.store == nil {
		return
	}
	cur, err := m.store.GetPodcastFeed(feedID)
	if err != nil || !cur.Subscribed {
		return
	}
	m.mu.Lock()
	delete(m.periodicSet, feedID)
	if flight := m.flights[feedID]; flight != nil {
		flight.backgroundWanted = true
		if cur.Revision > flight.wantRevision {
			flight.wantRevision = cur.Revision
		}
		m.mu.Unlock()
		return
	}
	m.enqueueImmediateLocked(feedID, cur.Revision)
	m.mu.Unlock()
	m.wakeRefreshLoop()
}

func (m *Manager) wakeRefreshLoop() {
	select {
	case m.refreshWakeCh <- struct{}{}:
	default:
	}
}

func (m *Manager) enqueueImmediateLocked(feedID string, targetRev uint64) {
	delete(m.periodicSet, feedID)
	if existingRev, ok := m.immediateSet[feedID]; ok {
		if targetRev > existingRev {
			m.immediateSet[feedID] = targetRev
		}
		return
	}
	m.immediateSet[feedID] = targetRev
	m.immediateQueue = append(m.immediateQueue, feedID)
}

func (m *Manager) popImmediateLocked() (string, uint64, bool) {
	for len(m.immediateQueue) > 0 {
		id := m.immediateQueue[0]
		m.immediateQueue[0] = ""
		m.immediateQueue = m.immediateQueue[1:]
		if rev, ok := m.immediateSet[id]; ok {
			delete(m.immediateSet, id)
			if len(m.immediateQueue) == 0 {
				m.immediateQueue = nil
			}
			return id, rev, true
		}
	}
	m.immediateQueue = nil
	return "", 0, false
}

func (m *Manager) enqueuePeriodicLocked(feedID string) {
	if _, ok := m.periodicSet[feedID]; ok {
		return
	}
	m.periodicSet[feedID] = struct{}{}
	m.periodicQueue = append(m.periodicQueue, feedID)
}

func (m *Manager) popPeriodicLocked() (string, bool) {
	for len(m.periodicQueue) > 0 {
		id := m.periodicQueue[0]
		m.periodicQueue[0] = ""
		m.periodicQueue = m.periodicQueue[1:]
		if _, ok := m.periodicSet[id]; ok {
			delete(m.periodicSet, id)
			if len(m.periodicQueue) == 0 {
				m.periodicQueue = nil
			}
			return id, true
		}
	}
	m.periodicQueue = nil
	return "", false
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
	return m.refreshList(ctx, feeds)
}

func (m *Manager) refreshList(ctx context.Context, feeds []model.PodcastFeed) ([]model.PodcastRefreshResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(feeds) == 0 {
		return []model.PodcastRefreshResult{}, nil
	}

	if len(feeds) == 1 {
		res, err := m.refreshOneManual(ctx, feeds[0])
		if err != nil {
			return nil, err
		}
		m.emitChanged("feeds")
		m.Wake()
		return []model.PodcastRefreshResult{res}, nil
	}

	workers := min(len(feeds), maxConcurrentRefreshes)
	jobs := make(chan int, len(feeds))
	for i := range feeds {
		jobs <- i
	}
	close(jobs)

	slots := make([]model.PodcastRefreshResult, len(feeds))
	filled := make([]bool, len(feeds))
	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = ctx.Err()
					}
					errMu.Unlock()
					return
				}
				res, err := m.refreshOneManual(ctx, feeds[idx])
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					if ctx.Err() != nil {
						return
					}
					continue
				}
				slots[idx] = res
				filled[idx] = true
			}
		}()
	}
	wg.Wait()

	results := make([]model.PodcastRefreshResult, 0, len(feeds))
	for i := range feeds {
		if filled[i] {
			results = append(results, slots[i])
		}
	}
	if len(results) > 0 {
		m.emitChanged("feeds")
		m.Wake()
	}
	if ctx.Err() != nil {
		return results, ctx.Err()
	}
	if firstErr != nil {
		return results, firstErr
	}
	return results, nil
}

func (m *Manager) refreshOneManual(ctx context.Context, feed model.PodcastFeed) (model.PodcastRefreshResult, error) {
	reloadedForImmediate := false
	for {
		if ctx.Err() != nil {
			return model.PodcastRefreshResult{}, ctx.Err()
		}
		m.mu.Lock()
		existing := m.flights[feed.ID]
		if existing == nil {
			if targetRev, ok := m.immediateSet[feed.ID]; ok && targetRev > feed.Revision && !reloadedForImmediate {
				m.mu.Unlock()
				reloadedForImmediate = true
				latest, err := m.store.GetPodcastFeed(feed.ID)
				if err != nil {
					if errors.Is(err, store.ErrPodcastNotFound) {
						return model.PodcastRefreshResult{
							FeedID: feed.ID,
							Title:  feed.Title,
							URL:    feed.URL,
							OK:     true,
						}, nil
					}
					return model.PodcastRefreshResult{}, err
				}
				if !latest.Subscribed {
					return model.PodcastRefreshResult{
						FeedID: latest.ID,
						Title:  latest.Title,
						URL:    latest.URL,
						OK:     true,
					}, nil
				}
				feed = latest
				continue
			}
			flight := &refreshFlight{
				feedID:       feed.ID,
				done:         make(chan struct{}),
				loaded:       true,
				baseRevision: feed.Revision,
			}
			if targetRev, ok := m.immediateSet[feed.ID]; ok {
				delete(m.immediateSet, feed.ID)
				flight.backgroundWanted = true
				flight.wantRevision = targetRev
			}
			delete(m.periodicSet, feed.ID)
			m.flights[feed.ID] = flight
			m.mu.Unlock()
			return m.executeOwnedFlight(ctx, flight, &feed, false)
		}
		m.mu.Unlock()

		// Wait for the in-flight refresh (including store writeback) without
		// holding m.mu or a refreshSem slot so callers can never deadlock.
		select {
		case <-existing.done:
		case <-ctx.Done():
			return model.PodcastRefreshResult{}, ctx.Err()
		}

		if existing.err == nil && !existing.skipped && existing.loaded && existing.baseRevision >= feed.Revision {
			return existing.result, nil
		}

		latest, err := m.store.GetPodcastFeed(feed.ID)
		if err != nil {
			if errors.Is(err, store.ErrPodcastNotFound) {
				return model.PodcastRefreshResult{
					FeedID: feed.ID,
					Title:  feed.Title,
					URL:    feed.URL,
					OK:     true,
				}, nil
			}
			return model.PodcastRefreshResult{}, err
		}
		if !latest.Subscribed {
			return model.PodcastRefreshResult{
				FeedID: latest.ID,
				Title:  latest.Title,
				URL:    latest.URL,
				OK:     true,
			}, nil
		}
		feed = latest
	}
}

func (m *Manager) executeOwnedFlight(
	execCtx context.Context,
	flight *refreshFlight,
	initialFeed *model.PodcastFeed,
	emitOnFinish bool,
) (model.PodcastRefreshResult, error) {
	var (
		res       model.PodcastRefreshResult
		abortErr  error
		written   bool
		skipped   bool
		emittedOK bool
	)
	defer func() {
		requeued := m.finishFlight(flight, res, abortErr, written, skipped)
		if emitOnFinish && emittedOK && !requeued {
			m.emitChanged("feeds")
			m.Wake()
		}
	}()

	select {
	case m.refreshSem <- struct{}{}:
		defer func() { <-m.refreshSem }()
	case <-execCtx.Done():
		abortErr = execCtx.Err()
		return model.PodcastRefreshResult{}, abortErr
	}

	var feed model.PodcastFeed
	if initialFeed != nil {
		feed = *initialFeed
	} else {
		f, err := m.store.GetPodcastFeed(flight.feedID)
		if err != nil {
			if errors.Is(err, store.ErrPodcastNotFound) {
				skipped = true
				return model.PodcastRefreshResult{}, nil
			}
			abortErr = err
			return model.PodcastRefreshResult{}, err
		}
		m.mu.Lock()
		flight.baseRevision = f.Revision
		flight.loaded = true
		m.mu.Unlock()
		if !f.Subscribed {
			skipped = true
			return model.PodcastRefreshResult{}, nil
		}
		feed = f
	}

	p, notMod, err := m.client.RefreshFeed(execCtx, feed)
	if execCtx.Err() != nil {
		abortErr = execCtx.Err()
		return model.PodcastRefreshResult{}, abortErr
	}
	if err != nil {
		// Parent context cancellation is handled above via execCtx.Err();
		// a single feed's per-request timeout records its failure and lets
		// remaining subscriptions continue refreshing.
		_ = m.store.RecordPodcastRefreshError(feed, err.Error())
		res = model.PodcastRefreshResult{
			FeedID: feed.ID,
			Title:  feed.Title,
			URL:    feed.URL,
			OK:     false,
			Error:  err.Error(),
		}
		emittedOK = true
		return res, nil
	}

	var previewPtr *model.PodcastPreview
	if !notMod {
		previewPtr = p
	}
	newCount, merr := m.store.RefreshMergePodcast(feed, previewPtr)
	if merr != nil {
		_ = m.store.RecordPodcastRefreshError(feed, merr.Error())
		res = model.PodcastRefreshResult{
			FeedID: feed.ID,
			Title:  feed.Title,
			URL:    feed.URL,
			OK:     false,
			Error:  merr.Error(),
		}
		emittedOK = true
		return res, nil
	}

	written = true
	res = model.PodcastRefreshResult{
		FeedID:      feed.ID,
		Title:       feed.Title,
		URL:         feed.URL,
		OK:          true,
		NewEpisodes: newCount,
	}
	emittedOK = true
	return res, nil
}

func (m *Manager) finishFlight(
	flight *refreshFlight,
	res model.PodcastRefreshResult,
	abortErr error,
	written, skipped bool,
) (requeued bool) {
	m.mu.Lock()
	wantRev := flight.wantRevision
	baseRev := flight.baseRevision
	loaded := flight.loaded
	bgWanted := flight.backgroundWanted
	m.mu.Unlock()

	needRequeue := false
	requeueRev := wantRev

	if abortErr != nil && bgWanted {
		needRequeue = true
	} else if loaded && wantRev > baseRev {
		if abortErr == nil && written && wantRev == baseRev+1 && m.store != nil {
			// Distinguish our own RefreshMergePodcast bump (baseRev -> baseRev+1)
			// from an external mutation (e.g. re-subscribe) that bumped baseRev -> baseRev+1
			// and turned our RefreshMergePodcast into a no-op.
			if cur, err := m.store.GetPodcastFeed(flight.feedID); err == nil {
				if cur.Subscribed && (cur.Revision > baseRev+1 || cur.InitialSyncPending || cur.RefreshedAt == "") {
					needRequeue = true
					if cur.Revision > requeueRev {
						requeueRev = cur.Revision
					}
				}
			}
		} else if !written || wantRev > baseRev+1 {
			needRequeue = true
		}
	}

	m.mu.Lock()
	if flight.wantRevision > wantRev {
		if flight.wantRevision > requeueRev {
			requeueRev = flight.wantRevision
		}
		if !loaded || flight.wantRevision > baseRev {
			needRequeue = true
		}
	}
	if abortErr != nil && flight.backgroundWanted {
		needRequeue = true
	}

	flight.result = res
	flight.err = abortErr
	flight.skipped = skipped

	if m.flights[flight.feedID] == flight {
		delete(m.flights, flight.feedID)
	}
	if needRequeue && (m.ctx == nil || m.ctx.Err() == nil) {
		m.enqueueImmediateLocked(flight.feedID, requeueRev)
		requeued = true
	}
	close(flight.done)
	m.mu.Unlock()

	if requeued {
		m.wakeRefreshLoop()
	}
	return requeued
}

func (m *Manager) dispatchBackgroundRefreshes() {
	if m.ctx.Err() != nil {
		return
	}
	var jobs []bgRefreshJob
	m.mu.Lock()
	for m.bgActive < maxConcurrentRefreshes && len(m.immediateSet) > 0 {
		id, targetRev, ok := m.popImmediateLocked()
		if !ok {
			break
		}
		delete(m.periodicSet, id)
		if existing := m.flights[id]; existing != nil {
			existing.backgroundWanted = true
			if targetRev > existing.wantRevision {
				existing.wantRevision = targetRev
			}
			continue
		}
		flight := &refreshFlight{
			feedID:           id,
			done:             make(chan struct{}),
			wantRevision:     targetRev,
			backgroundWanted: true,
		}
		m.flights[id] = flight
		m.bgActive++
		m.wg.Add(1)
		jobs = append(jobs, bgRefreshJob{feedID: id, periodic: false, flight: flight})
	}
	for m.bgActive < maxConcurrentRefreshes && m.periodicActive < maxPeriodicRefreshSlots && len(m.periodicSet) > 0 {
		id, ok := m.popPeriodicLocked()
		if !ok {
			break
		}
		if _, inImm := m.immediateSet[id]; inImm || m.flights[id] != nil {
			continue
		}
		flight := &refreshFlight{
			feedID: id,
			done:   make(chan struct{}),
		}
		m.flights[id] = flight
		m.bgActive++
		m.periodicActive++
		m.wg.Add(1)
		jobs = append(jobs, bgRefreshJob{feedID: id, periodic: true, flight: flight})
	}
	m.mu.Unlock()

	for _, job := range jobs {
		go m.runBackgroundJob(job)
	}
}

func (m *Manager) runBackgroundJob(job bgRefreshJob) {
	defer func() {
		m.mu.Lock()
		m.bgActive--
		if job.periodic {
			m.periodicActive--
		}
		m.mu.Unlock()
		if m.ctx.Err() == nil {
			m.wakeRefreshLoop()
		}
		m.wg.Done()
	}()
	_, _ = m.executeOwnedFlight(m.ctx, job.flight, nil, true)
}

func (m *Manager) refreshLoop() {
	defer m.wg.Done()

	// Recover unfinished initial syncs left behind by a prior shutdown even
	// when periodic auto-refresh is disabled, without retrying feeds that
	// already completed an attempt or recorded an error.
	m.recoverPendingInitialSyncs()
	m.dispatchBackgroundRefreshes()

	initialDelay := m.initialRefreshDelay
	if initialDelay <= 0 {
		initialDelay = defaultInitialRefreshDelay
	}
	initial := time.NewTimer(initialDelay)
	defer initial.Stop()
	initialDone := false
	for !initialDone {
		select {
		case <-m.ctx.Done():
			return
		case <-m.refreshWakeCh:
			m.dispatchBackgroundRefreshes()
		case <-initial.C:
			initialDone = true
		}
	}

	interval := m.refreshInterval
	if interval <= 0 {
		interval = defaultRefreshInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	m.enqueueDueRefreshes()
	m.dispatchBackgroundRefreshes()

	for {
		select {
		case <-m.ctx.Done():
			return
		case <-m.refreshWakeCh:
			m.dispatchBackgroundRefreshes()
		case <-ticker.C:
			m.enqueueDueRefreshes()
			m.dispatchBackgroundRefreshes()
		}
	}
}

func shouldRecoverInitialSync(f model.PodcastFeed) bool {
	return f.Subscribed && f.InitialSyncPending && f.RefreshedAt == "" && f.Failures == 0 && f.Error == ""
}

func (m *Manager) recoverPendingInitialSyncs() {
	if m.ctx.Err() != nil || m.store == nil {
		return
	}
	feeds, err := m.store.ListPodcastFeeds(m.ctx, "")
	if err != nil || len(feeds) == 0 {
		return
	}
	m.mu.Lock()
	for _, f := range feeds {
		if !shouldRecoverInitialSync(f) {
			continue
		}
		if flight := m.flights[f.ID]; flight != nil {
			flight.backgroundWanted = true
			if f.Revision > flight.wantRevision {
				flight.wantRevision = f.Revision
			}
			continue
		}
		m.enqueueImmediateLocked(f.ID, f.Revision)
	}
	m.mu.Unlock()
}

func (m *Manager) enqueueDueRefreshes() {
	if m.ctx.Err() != nil || m.store == nil {
		return
	}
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
	m.mu.Lock()
	for _, f := range feeds {
		if !feedDueForRefresh(f, hours, now) {
			continue
		}
		if _, inImm := m.immediateSet[f.ID]; inImm {
			continue
		}
		if m.flights[f.ID] != nil {
			continue
		}
		m.enqueuePeriodicLocked(f.ID)
	}
	m.mu.Unlock()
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
