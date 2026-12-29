package podcast

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"radio-desktop/internal/media"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

const (
	maxConcurrentDownloads     = 2
	maxConcurrentRefreshes     = 4
	maxPeriodicRefreshSlots    = maxConcurrentRefreshes - 1
	defaultInitialRefreshDelay = 15 * time.Second
	defaultRefreshInterval     = 5 * time.Minute
	downloadBudgetLeaseStep    = 1 << 20
)

type refreshFlight struct {
	done     chan struct{}
	revision uint64
	result   model.PodcastRefreshResult
	err      error
}

// Manager coordinates background podcast downloads, auto-cleanup, and periodic feed refreshes.
type Manager struct {
	store                                *store.Store
	client                               *Client
	dataDir                              string
	downloadDirFn                        func() string
	maxStorageBytesFn                    func() int64
	refreshHoursFn                       func() int
	activeEpisodeIDFn                    func() string
	isSubtitleActiveFn                   func(episodeID string) bool
	coord                                *EpisodeCoordinator
	onChanged                            func(reason string)
	onProgress                           func(ev DownloadProgressEvent)
	onActiveDownloadsDelta               func()
	initialRefreshDelay, refreshInterval time.Duration
	mu                                   sync.Mutex
	ctx                                  context.Context
	cancel                               context.CancelFunc
	started                              bool
	wg                                   sync.WaitGroup
	active                               map[string]context.CancelFunc
	wakeCh, refreshWakeCh, refreshSem    chan struct{}
	pending, running                     map[string]uint64
	flights                              map[string]*refreshFlight
	startingPlayback                     map[string]int
	dlStateMu, storageMu                 sync.Mutex // lock order: storageMu -> dlStateMu -> mu
	reserved                             map[string]budgetReservation
	lastObservedCap                      int64
	budgetEpoch                          atomic.Uint64
}

type budgetReservation struct {
	bytes, cap int64
	epoch      uint64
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
		store: cfg.Store, client: cfg.Client, dataDir: cfg.DataDir,
		downloadDirFn: cfg.DownloadDir, maxStorageBytesFn: cfg.MaxStorageBytes,
		refreshHoursFn: cfg.RefreshHours, activeEpisodeIDFn: cfg.ActiveEpisodeID,
		isSubtitleActiveFn: cfg.IsSubtitleActive, coord: cfg.Coordinator,
		onChanged: cfg.OnChanged, onProgress: cfg.OnProgress,
		onActiveDownloadsDelta: cfg.OnActiveDownloadsChanged,
		active:                 make(map[string]context.CancelFunc),
		wakeCh:                 make(chan struct{}, 1),
		refreshWakeCh:          make(chan struct{}, 1),
		refreshSem:             make(chan struct{}, maxConcurrentRefreshes),
		initialRefreshDelay:    defaultInitialRefreshDelay,
		refreshInterval:        defaultRefreshInterval,
		pending:                make(map[string]uint64),
		running:                make(map[string]uint64),
		flights:                make(map[string]*refreshFlight),
		reserved:               make(map[string]budgetReservation),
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
func (m *Manager) EnqueueRefresh(feed model.PodcastFeed) {
	if feed.ID == "" || !feed.Subscribed {
		return
	}
	m.mu.Lock()
	if feed.Revision > max(m.running[feed.ID], m.pending[feed.ID]) {
		m.pending[feed.ID] = feed.Revision
	}
	m.mu.Unlock()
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

func resetDownloadRemoved(dl *model.PodcastDownload) {
	dl.State, dl.Path, dl.Bytes, dl.TotalBytes, dl.BytesPerSecond, dl.Error, dl.RetryAt = model.DownloadRemoved, "", 0, 0, 0, "", ""
	dl.Generation++
}

func (m *Manager) isSubtitleBusy(id string) bool {
	return (m.coord != nil && m.coord.IsTranscriptionActive(id)) || (m.isSubtitleActiveFn != nil && m.isSubtitleActiveFn(id))
}

func (m *Manager) acquireDownloadOp(id string) error {
	if m.coord != nil {
		return m.coord.TryAcquire(id, OpDownload)
	}
	if m.isSubtitleActiveFn != nil && m.isSubtitleActiveFn(id) {
		return ErrSubtitleBusy
	}
	return nil
}

func (m *Manager) releaseDownloadOp(id string) {
	if m.coord != nil {
		m.coord.Release(id, OpDownload)
	}
}

// DownloadDir returns the resolved offline download root directory.
func (m *Manager) DownloadDir() string {
	if m.downloadDirFn != nil {
		if custom := m.downloadDirFn(); custom != "" {
			return custom
		}
	}
	return filepath.Join(m.dataDir, "podcasts")
}

func (m *Manager) maxStorageBytes() int64 {
	if m.maxStorageBytesFn != nil {
		if v := m.maxStorageBytesFn(); v > 0 {
			return v
		}
	}
	return 0
}

func (m *Manager) activeEpisodeID() string {
	if m.activeEpisodeIDFn != nil {
		return m.activeEpisodeIDFn()
	}
	return ""
}

// dirCanon caches canonical path and FileInfo for dlDir once per scan.
type dirCanon struct {
	clean, real string
	info        os.FileInfo
}

func newDirCanon(dir string) dirCanon {
	clean := filepath.Clean(dir)
	real, err := filepath.EvalSymlinks(clean)
	if err != nil {
		real = clean
	}
	info, _ := os.Stat(clean)
	return dirCanon{clean: clean, real: filepath.Clean(real), info: info}
}

func (d dirCanon) sameDir(other string) bool {
	c := filepath.Clean(other)
	if c == d.clean || c == d.real {
		return true
	}
	if d.info != nil {
		if oi, err := os.Stat(c); err == nil && os.SameFile(d.info, oi) {
			return true
		}
	}
	if r, err := filepath.EvalSymlinks(c); err == nil && filepath.Clean(r) == d.real {
		return true
	}
	return false
}

func downloadFilePathsCanon(canon dirCanon, dl model.PodcastDownload) (completePaths, partialPaths []string) {
	curComplete := filepath.Clean(DownloadPath(canon.clean, dl.EpisodeID))
	curPartial := filepath.Clean(stagingPath(canon.clean, dl.EpisodeID))
	if dl.Path == "" {
		return []string{curComplete}, []string{curPartial}
	}
	cleanOld := filepath.Clean(dl.Path)
	if cleanOld == curComplete {
		return []string{curComplete}, []string{curPartial}
	}
	oldDir := filepath.Dir(cleanOld)
	if oldDir != "" && oldDir != "." && canon.sameDir(oldDir) {
		if filepath.Base(cleanOld) == filepath.Base(curComplete) {
			return []string{curComplete}, []string{curPartial}
		}
		return []string{cleanOld, curComplete}, []string{curPartial}
	}
	completePaths = []string{cleanOld, curComplete}
	if oldDir != "" && oldDir != "." {
		if oldPart := filepath.Clean(stagingPath(oldDir, dl.EpisodeID)); oldPart != curPartial {
			return completePaths, []string{oldPart, curPartial}
		}
	}
	return completePaths, []string{curPartial}
}

func allDownloadPathsCanon(canon dirCanon, dl model.PodcastDownload) []string {
	c, p := downloadFilePathsCanon(canon, dl)
	return append(c, p...)
}

func sumPathsBytes(paths []string) int64 {
	var total int64
	var seen []os.FileInfo
	for _, p := range paths {
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		dup := false
		for _, prev := range seen {
			if os.SameFile(prev, info) {
				dup = true
				break
			}
		}
		if !dup {
			seen = append(seen, info)
			total += info.Size()
		}
	}
	return total
}

func removeFilesStrict(paths []string) (freed int64, removedAny bool, firstErr error) {
	for _, p := range paths {
		info, statErr := os.Lstat(p)
		if statErr != nil {
			if !os.IsNotExist(statErr) && firstErr == nil {
				firstErr = statErr
			}
			continue
		}
		var sz int64
		if info.Mode().IsRegular() {
			sz = info.Size()
		}
		if err := os.Remove(p); err != nil {
			if !os.IsNotExist(err) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		removedAny = true
		freed += sz
	}
	return freed, removedAny, firstErr
}

func (m *Manager) releaseDownloadBudget(episodeID string) {
	m.storageMu.Lock()
	delete(m.reserved, episodeID)
	m.storageMu.Unlock()
}

func (m *Manager) currentBudgetEpoch() uint64 { return m.budgetEpoch.Load() }

func (m *Manager) syncBudgetCapLocked(maxBytes int64) uint64 {
	if prev := m.lastObservedCap; maxBytes != prev {
		m.lastObservedCap = maxBytes
		if maxBytes <= 0 {
			clear(m.reserved)
		} else if prev == 0 || maxBytes < prev {
			m.budgetEpoch.Add(1)
			clear(m.reserved)
		}
	}
	return m.budgetEpoch.Load()
}

type downloadOwner struct {
	ctx        context.Context
	episodeID  string
	generation int64
}

func (m *Manager) isDownloadingOwnerLocked(episodeID string, generation int64) bool {
	latest, found, err := m.store.GetPodcastDownload(episodeID)
	return err == nil && found && latest.Generation == generation && latest.State == model.DownloadDownloading
}

func (m *Manager) isOwnerStillValidLocked(owner *downloadOwner) bool {
	if owner == nil {
		return true
	}
	if owner.ctx != nil && owner.ctx.Err() != nil {
		return false
	}
	return m.isDownloadingOwnerLocked(owner.episodeID, owner.generation) && (owner.ctx == nil || owner.ctx.Err() == nil)
}

func (m *Manager) isOwnerStillValid(owner *downloadOwner) bool {
	if owner == nil {
		return true
	}
	if owner.ctx != nil && owner.ctx.Err() != nil {
		return false
	}
	m.dlStateMu.Lock()
	defer m.dlStateMu.Unlock()
	return m.isOwnerStillValidLocked(owner)
}

type evictCandidate struct {
	episodeID         string
	generation, bytes int64
}

func (m *Manager) storageSnapshotLocked(excludeEpisodeID string, epoch uint64) (otherBytes int64, evictable []evictCandidate, evictableTotal int64, err error) {
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return 0, nil, 0, err
	}
	canon, activeEp := newDirCanon(m.DownloadDir()), m.activeEpisodeID()
	seen := make(map[string]bool, len(usage))
	for _, u := range usage {
		id := u.Download.EpisodeID
		seen[id] = true
		if id == excludeEpisodeID {
			continue
		}
		diskBytes := sumPathsBytes(allDownloadPathsCanon(canon, u.Download))
		if r, ok := m.reserved[id]; ok && r.epoch == epoch && r.bytes > diskBytes {
			otherBytes += r.bytes
		} else {
			otherBytes += diskBytes
		}
		if u.Download.State == model.DownloadComplete && u.Completed && !u.InQueue &&
			id != activeEp && !m.isActive(id) && !m.isSubtitleBusy(id) && diskBytes > 0 {
			evictable = append(evictable, evictCandidate{id, u.Download.Generation, diskBytes})
			evictableTotal += diskBytes
		}
	}
	for id, r := range m.reserved {
		if id != excludeEpisodeID && !seen[id] && r.epoch == epoch {
			otherBytes += r.bytes
		}
	}
	return otherBytes, evictable, evictableTotal, nil
}

func (m *Manager) emitDownloads(dls []model.PodcastDownload) {
	for _, dl := range dls {
		m.emitProgress(dl)
	}
	if len(dls) > 0 {
		m.emitChanged("downloads")
	}
}

func (m *Manager) ensureDownloadBudget(ctx context.Context, episodeID string, generation, minRequired, idealTarget int64) (granted, grantedCap int64, grantedEpoch uint64, err error) {
	owner := &downloadOwner{ctx: ctx, episodeID: episodeID, generation: generation}
	if !m.isOwnerStillValid(owner) {
		return 0, 0, 0, context.Canceled
	}
	idealTarget = max(idealTarget, minRequired)

	var evictedDLs []model.PodcastDownload
	defer func() { m.emitDownloads(evictedDLs) }()

	m.storageMu.Lock()
	defer m.storageMu.Unlock()

	maxBytes := m.maxStorageBytes()
	epoch := m.syncBudgetCapLocked(maxBytes)
	if maxBytes <= 0 {
		delete(m.reserved, episodeID)
		return 0, 0, epoch, nil
	}
	if !m.isOwnerStillValid(owner) {
		delete(m.reserved, episodeID)
		return 0, maxBytes, epoch, context.Canceled
	}
	if minRequired > maxBytes {
		delete(m.reserved, episodeID)
		return 0, maxBytes, epoch, ErrStorageLimitExceeded
	}
	otherBytes, evictable, evictableTotal, snapErr := m.storageSnapshotLocked(episodeID, epoch)
	if snapErr != nil {
		return 0, maxBytes, epoch, snapErr
	}
	grant := func(bytes int64) (int64, int64, uint64, error) {
		if !m.isOwnerStillValid(owner) {
			delete(m.reserved, episodeID)
			return 0, maxBytes, epoch, context.Canceled
		}
		m.reserved[episodeID] = budgetReservation{bytes: bytes, cap: maxBytes, epoch: epoch}
		return bytes, maxBytes, epoch, nil
	}
	if otherBytes+idealTarget <= maxBytes {
		return grant(idealTarget)
	}
	if otherBytes+minRequired <= maxBytes {
		return grant(maxBytes - otherBytes)
	}
	if otherBytes-evictableTotal+minRequired > maxBytes {
		delete(m.reserved, episodeID)
		return 0, maxBytes, epoch, ErrStorageLimitExceeded
	}
	remainingEvictable := evictableTotal
	for _, cand := range evictable {
		if otherBytes+minRequired <= maxBytes {
			break
		}
		if !m.isOwnerStillValid(owner) {
			delete(m.reserved, episodeID)
			return 0, maxBytes, epoch, context.Canceled
		}
		remainingEvictable -= cand.bytes
		removed, freed, _, dl, rmErr := m.removeDownloadIfMatching(cand.episodeID, cand.generation, "quota_evict", owner)
		if errors.Is(rmErr, context.Canceled) {
			delete(m.reserved, episodeID)
			return 0, maxBytes, epoch, context.Canceled
		}
		if removed && rmErr == nil {
			otherBytes -= freed
			evictedDLs = append(evictedDLs, dl)
		}
		if otherBytes-remainingEvictable+minRequired > maxBytes {
			break
		}
	}
	if !m.isOwnerStillValid(owner) {
		delete(m.reserved, episodeID)
		return 0, maxBytes, epoch, context.Canceled
	}
	if otherBytes+minRequired > maxBytes {
		delete(m.reserved, episodeID)
		return 0, maxBytes, epoch, ErrStorageLimitExceeded
	}
	return grant(max(minRequired, min(idealTarget, maxBytes-otherBytes)))
}

func (m *Manager) enforceStorageLimitIdle() {
	var evictedDLs []model.PodcastDownload
	m.storageMu.Lock()
	maxBytes := m.maxStorageBytes()
	epoch := m.syncBudgetCapLocked(maxBytes)
	if maxBytes > 0 {
		if otherBytes, evictable, _, err := m.storageSnapshotLocked("", epoch); err == nil && otherBytes > maxBytes {
			for _, cand := range evictable {
				if otherBytes <= maxBytes {
					break
				}
				if removed, freed, _, dl, rmErr := m.removeDownloadIfMatching(cand.episodeID, cand.generation, "quota_evict", nil); removed && rmErr == nil {
					otherBytes -= freed
					evictedDLs = append(evictedDLs, dl)
				}
			}
		}
	}
	m.storageMu.Unlock()
	m.emitDownloads(evictedDLs)
}

func matchesCleanupRule(u model.PodcastDownloadUsage, rule string) bool {
	dl := u.Download
	switch rule {
	case "played":
		return dl.State == model.DownloadComplete && u.Completed
	case "quota_evict", "auto_cleanup":
		return dl.State == model.DownloadComplete && u.Completed && !u.InQueue
	case "stale_partials":
		return dl.State == model.DownloadPaused || dl.State == model.DownloadFailed ||
			dl.State == model.DownloadCancelled || dl.State == model.DownloadStale
	case "all_downloads":
		return dl.State != model.DownloadQueued && dl.State != model.DownloadDownloading && dl.State != model.DownloadRemoved
	default:
		return false
	}
}

func (m *Manager) removeDownloadIfMatching(episodeID string, expectedGen int64, rule string, owner *downloadOwner) (removed bool, freed int64, skippedActive bool, updated model.PodcastDownload, err error) {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return false, 0, true, model.PodcastDownload{}, nil
	}
	defer m.releaseDownloadOp(episodeID)
	canon := newDirCanon(m.DownloadDir())

	m.dlStateMu.Lock()
	defer m.dlStateMu.Unlock()
	if !m.isOwnerStillValidLocked(owner) {
		return false, 0, false, model.PodcastDownload{}, context.Canceled
	}
	u, found, gerr := m.store.GetPodcastDownloadUsage(episodeID)
	if gerr != nil || !found || u.Download.State == model.DownloadRemoved {
		return false, 0, false, model.PodcastDownload{}, gerr
	}
	dl := u.Download
	if (expectedGen > 0 && dl.Generation != expectedGen) ||
		episodeID == m.activeEpisodeID() || m.startingPlayback[episodeID] > 0 || m.isActive(episodeID) || m.isSubtitleBusy(episodeID) ||
		dl.State == model.DownloadQueued || dl.State == model.DownloadDownloading {
		return false, 0, true, model.PodcastDownload{}, nil
	}
	if !matchesCleanupRule(u, rule) {
		return false, 0, false, model.PodcastDownload{}, nil
	}
	if rule == "auto_cleanup" {
		ep, eerr := m.store.GetPodcastEpisode(episodeID)
		if eerr != nil {
			return false, 0, false, model.PodcastDownload{}, nil
		}
		if cfg, serr := m.store.PodcastShowSettings(ep.FeedID); serr != nil || !cfg.AutoCleanup {
			return false, 0, false, model.PodcastDownload{}, serr
		}
	}

	allPaths := allDownloadPathsCanon(canon, dl)
	reclaimable := false
	for _, p := range allPaths {
		if info, statErr := os.Stat(p); statErr == nil {
			if !info.Mode().IsRegular() || info.Size() > 0 {
				reclaimable = true
				break
			}
		} else if !os.IsNotExist(statErr) {
			reclaimable = true
			break
		}
	}
	if !reclaimable {
		return false, 0, false, model.PodcastDownload{}, nil
	}
	freedBytes, _, rmErr := removeFilesStrict(allPaths)
	if rmErr != nil {
		return false, freedBytes, false, model.PodcastDownload{}, rmErr
	}
	resetDownloadRemoved(&dl)
	if serr := m.store.SavePodcastDownload(dl); serr != nil {
		return false, freedBytes, false, model.PodcastDownload{}, serr
	}
	return true, freedBytes, false, dl, nil
}

// DownloadStorageSummary inspects real disk usage and reclaimable counts for offline podcast audio.
func (m *Manager) DownloadStorageSummary() (model.StorageSummary, error) {
	_, summary, err := m.downloadUsage()
	return summary, err
}

// DownloadStats summarizes offline download counts and disk usage.
func (m *Manager) DownloadStats() (model.PodcastDownloadStats, error) {
	stats, _, err := m.downloadUsage()
	return stats, err
}

func (m *Manager) downloadUsage() (model.PodcastDownloadStats, model.StorageSummary, error) {
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return model.PodcastDownloadStats{}, model.StorageSummary{}, err
	}
	dlDir := m.DownloadDir()
	_ = os.MkdirAll(dlDir, 0o755)
	canon := newDirCanon(dlDir)
	avail, _ := media.AvailableDiskSpace(dlDir)
	activeEp := m.activeEpisodeID()

	stats := model.PodcastDownloadStats{Downloads: len(usage), Directory: dlDir, AvailableBytes: int64(avail)}
	out := model.StorageSummary{MaxStorageBytes: m.maxStorageBytes(), AvailableBytes: int64(avail), DownloadDir: dlDir, DataDir: m.dataDir}
	for _, u := range usage {
		dl := u.Download
		isBusy := dl.EpisodeID == activeEp || m.isActive(dl.EpisodeID) || m.isSubtitleBusy(dl.EpisodeID)
		cPaths, pPaths := downloadFilePathsCanon(canon, dl)
		if dl.State == model.DownloadComplete {
			cSz, pSz := sumPathsBytes(cPaths), sumPathsBytes(pPaths)
			if cSz > 0 {
				out.AudioCompletedCount++
				out.AudioCompletedBytes += cSz
			}
			out.AudioPartialBytes += pSz
			if u.Completed && !isBusy && (cSz+pSz) > 0 {
				out.PlayedAudioCount++
				out.PlayedAudioBytes += cSz + pSz
			}
		} else {
			sz := sumPathsBytes(append(cPaths, pPaths...))
			out.AudioPartialBytes += sz
			if dl.State == model.DownloadDownloading || dl.State == model.DownloadQueued || m.isActive(dl.EpisodeID) {
				out.AudioActiveCount++
				stats.ActiveBytes += sz
			} else if !isBusy && sz > 0 {
				out.PartialReclaimCount++
				out.PartialReclaimBytes += sz
			}
		}
	}
	out.AudioBytes = out.AudioCompletedBytes + out.AudioPartialBytes
	stats.Bytes, stats.Completed, stats.CompletedBytes = out.AudioBytes, out.AudioCompletedCount, out.AudioCompletedBytes
	stats.Active, stats.PlayedReclaimable, stats.PlayedReclaimableBytes = out.AudioActiveCount, out.PlayedAudioCount, out.PlayedAudioBytes
	return stats, out, nil
}

// CleanupDownloads executes a rule-based cleanup ("played", "stale_partials", "all_downloads").
func (m *Manager) CleanupDownloads(rule string) (model.StorageCleanupResult, error) {
	if rule != "played" && rule != "stale_partials" && rule != "all_downloads" {
		return model.StorageCleanupResult{}, store.ErrPodcastNotFound
	}
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return model.StorageCleanupResult{}, err
	}
	res := model.StorageCleanupResult{Rule: rule}
	var removedDLs []model.PodcastDownload
	var firstErr error
	for _, u := range usage {
		dl := u.Download
		if rule == "all_downloads" && (dl.State == model.DownloadQueued || dl.State == model.DownloadDownloading) {
			res.SkippedActive++
			continue
		}
		if !matchesCleanupRule(u, rule) {
			continue
		}
		removed, freed, skipped, updated, rmErr := m.removeDownloadIfMatching(dl.EpisodeID, dl.Generation, rule, nil)
		if rmErr != nil {
			if firstErr == nil {
				firstErr = rmErr
			}
		} else if skipped {
			res.SkippedActive++
		} else if removed {
			res.RemovedCount++
			res.FreedBytes += freed
			removedDLs = append(removedDLs, updated)
		}
	}
	m.emitDownloads(removedDLs)
	return res, firstErr
}

func (m *Manager) emitChanged(reason string) {
	if m.onChanged != nil {
		m.onChanged(reason)
	}
}

func (m *Manager) emitProgress(dl model.PodcastDownload) {
	if m.onProgress != nil {
		m.onProgress(DownloadProgressEvent{
			EpisodeID: dl.EpisodeID, State: dl.State, Bytes: dl.Bytes,
			TotalBytes: dl.TotalBytes, BytesPerSecond: dl.BytesPerSecond, Error: dl.Error,
		})
	}
}

// DownloadMutationOutcome reports the resulting download record and whether state changed.
type DownloadMutationOutcome struct {
	Download model.PodcastDownload
	Action   string
	Changed  bool
}

var (
	ErrPlaying     = errors.New("episode is currently playing")
	ErrDownloading = errors.New("episode is queued or downloading")
)

// EnqueueDownload queues an episode for offline download (or resumes a paused/failed one).
func (m *Manager) EnqueueDownload(episodeID string) (model.PodcastDownload, error) {
	res, err := m.EnqueueDownloadWithOutcome(episodeID)
	return res.Download, err
}

// EnqueueDownloadWithOutcome idempotently queues an episode for offline download.
func (m *Manager) EnqueueDownloadWithOutcome(episodeID string) (DownloadMutationOutcome, error) {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return DownloadMutationOutcome{}, err
	}
	defer m.releaseDownloadOp(episodeID)
	ep, err := m.store.GetPodcastEpisode(episodeID)
	if err != nil {
		return DownloadMutationOutcome{}, err
	}

	m.dlStateMu.Lock()
	existing, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{}, err
	}
	if found {
		switch {
		case existing.OfflinePath(ep.PodcastEpisode) != "":
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{Download: existing, Action: "already_complete"}, nil
		case existing.State == model.DownloadDownloading:
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{Download: existing, Action: "already_downloading"}, nil
		case existing.State == model.DownloadQueued:
			m.dlStateMu.Unlock()
			m.Wake()
			return DownloadMutationOutcome{Download: existing, Action: "already_queued"}, nil
		}
	}
	dl := existing
	if !found {
		dl = model.PodcastDownload{EpisodeID: episodeID}
	} else if existing.State == model.DownloadComplete {
		dl.Bytes, dl.TotalBytes = 0, 0
	}
	dl.State, dl.Error, dl.Retries, dl.RetryAt, dl.BytesPerSecond = model.DownloadQueued, "", 0, "", 0
	dl.EnqueuedAt = time.Now().UTC().Format(time.RFC3339Nano)
	dl.Generation++
	if err := m.store.SavePodcastDownload(dl); err != nil {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{}, err
	}
	cancel := m.activeCancel(episodeID)
	m.dlStateMu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.emitProgress(dl)
	m.emitChanged("downloads")
	m.Wake()
	return DownloadMutationOutcome{Download: dl, Action: "enqueued", Changed: true}, nil
}

func (m *Manager) PauseDownload(episodeID string) (model.PodcastDownload, error) {
	res, err := m.PauseDownloadWithOutcome(episodeID)
	return res.Download, err
}

func (m *Manager) PauseDownloadWithOutcome(episodeID string) (DownloadMutationOutcome, error) {
	return m.transitionDownloadWithOutcome(episodeID, model.DownloadPaused, false)
}

func (m *Manager) CancelDownload(episodeID string) (model.PodcastDownload, error) {
	res, err := m.CancelDownloadWithOutcome(episodeID)
	return res.Download, err
}

func (m *Manager) CancelDownloadWithOutcome(episodeID string) (DownloadMutationOutcome, error) {
	return m.transitionDownloadWithOutcome(episodeID, model.DownloadCancelled, true)
}

func (m *Manager) RemoveDownload(episodeID string) error {
	_, err := m.removeDownload(episodeID, false)
	return err
}

func (m *Manager) RemoveCompletedDownload(episodeID string) (DownloadMutationOutcome, error) {
	return m.removeDownload(episodeID, true)
}

// ReservePlayback protects an offline file until activeEpisodeID takes over.
func (m *Manager) ReservePlayback(id string) func() {
	m.dlStateMu.Lock()
	if m.startingPlayback == nil {
		m.startingPlayback = make(map[string]int)
	}
	m.startingPlayback[id]++
	m.dlStateMu.Unlock()
	return func() {
		m.dlStateMu.Lock()
		if m.startingPlayback[id]--; m.startingPlayback[id] == 0 {
			delete(m.startingPlayback, id)
		}
		m.dlStateMu.Unlock()
	}
}

func (m *Manager) removeDownload(episodeID string, completedOnly bool) (DownloadMutationOutcome, error) {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return DownloadMutationOutcome{}, err
	}
	defer m.releaseDownloadOp(episodeID)
	canon := newDirCanon(m.DownloadDir())

	m.dlStateMu.Lock()
	dl, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{}, err
	}
	if completedOnly {
		if episodeID == m.activeEpisodeID() || m.startingPlayback[episodeID] > 0 {
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{}, ErrPlaying
		}
		if m.isActive(episodeID) || dl.State == model.DownloadQueued || dl.State == model.DownloadDownloading {
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{}, ErrDownloading
		}
	}
	if !found || dl.State == model.DownloadRemoved || (completedOnly && dl.State != model.DownloadComplete) {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{Download: dl, Action: "no_completed_download"}, nil
	}
	allPaths := allDownloadPathsCanon(canon, dl)
	cancel := m.activeCancel(episodeID)
	if cancel == nil {
		if _, _, rmErr := removeFilesStrict(allPaths); rmErr != nil {
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{}, rmErr
		}
	}
	resetDownloadRemoved(&dl)
	if err := m.store.SavePodcastDownload(dl); err != nil {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{}, err
	}
	m.dlStateMu.Unlock()

	if cancel != nil {
		cancel()
		for _, p := range allPaths {
			_ = os.Remove(p)
		}
	}
	m.emitProgress(dl)
	m.emitChanged("downloads")
	return DownloadMutationOutcome{Download: dl, Action: "removed", Changed: true}, nil
}

func (m *Manager) transitionDownloadWithOutcome(episodeID, targetState string, removeStaging bool) (DownloadMutationOutcome, error) {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return DownloadMutationOutcome{}, err
	}
	defer m.releaseDownloadOp(episodeID)
	ep, err := m.store.GetPodcastEpisode(episodeID)
	if err != nil {
		return DownloadMutationOutcome{}, err
	}
	canon := newDirCanon(m.DownloadDir())

	m.dlStateMu.Lock()
	dl, found, err := m.store.GetPodcastDownload(episodeID)
	if err != nil {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{}, err
	}
	if !found || dl.State == model.DownloadRemoved {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{}, store.ErrPodcastNotFound
	}
	if dl.State == model.DownloadComplete {
		action := "noop"
		if dl.OfflinePath(ep.PodcastEpisode) != "" {
			action = "already_complete"
		}
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{Download: dl, Action: action}, nil
	}
	if dl.State == targetState {
		if !removeStaging {
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{Download: dl, Action: "already_" + targetState}, nil
		}
		_, partialPaths := downloadFilePathsCanon(canon, dl)
		_, removedAny, rmErr := removeFilesStrict(partialPaths)
		if dl.Bytes != 0 || dl.ETag != "" || dl.Modified != "" {
			dl.Bytes, dl.ETag, dl.Modified = 0, "", ""
			if err := m.store.SavePodcastDownload(dl); err != nil {
				m.dlStateMu.Unlock()
				return DownloadMutationOutcome{}, err
			}
		}
		m.dlStateMu.Unlock()
		if removedAny {
			if rmErr == nil {
				m.emitProgress(dl)
			}
			m.emitChanged("downloads")
			action := targetState
			if rmErr != nil {
				action = "already_" + targetState
			}
			return DownloadMutationOutcome{Download: dl, Action: action, Changed: true}, rmErr
		}
		return DownloadMutationOutcome{Download: dl, Action: "already_" + targetState}, rmErr
	}
	if targetState == model.DownloadPaused && dl.State != model.DownloadQueued && dl.State != model.DownloadDownloading {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{Download: dl, Action: "noop"}, nil
	}
	dl.State, dl.RetryAt, dl.BytesPerSecond = targetState, "", 0
	dl.Generation++
	if removeStaging {
		dl.Bytes, dl.ETag, dl.Modified = 0, "", ""
	}
	if err := m.store.SavePodcastDownload(dl); err != nil {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{}, err
	}
	cancel := m.activeCancel(episodeID)
	var partialPaths []string
	var rmErr error
	if removeStaging {
		_, partialPaths = downloadFilePathsCanon(canon, dl)
		if cancel == nil {
			_, _, rmErr = removeFilesStrict(partialPaths)
		}
	}
	m.dlStateMu.Unlock()

	if cancel != nil {
		cancel()
		if removeStaging {
			_, _, rmErr = removeFilesStrict(partialPaths)
		}
	}
	m.emitProgress(dl)
	m.emitChanged("downloads")
	return DownloadMutationOutcome{Download: dl, Action: targetState, Changed: true}, rmErr
}

func (m *Manager) activeCancel(id string) context.CancelFunc {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[id]
}

func (m *Manager) isActive(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.active[id]
	return ok
}

// ---- Background Loops ----

func (m *Manager) downloadLoop() {
	defer m.wg.Done()
	var retryTimer *time.Timer
	var retryCh <-chan time.Time
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	enforceQuota := true
	for {
		if nextRetry := m.scheduleTick(enforceQuota); !nextRetry.IsZero() {
			wait := max(time.Until(nextRetry), time.Millisecond)
			if retryTimer == nil {
				retryTimer = time.NewTimer(wait)
			} else {
				if !retryTimer.Stop() {
					select {
					case <-retryTimer.C:
					default:
					}
				}
				retryTimer.Reset(wait)
			}
			retryCh = retryTimer.C
		} else {
			if retryTimer != nil {
				retryTimer.Stop()
			}
			retryCh = nil
		}
		select {
		case <-m.ctx.Done():
			return
		case <-m.wakeCh:
			enforceQuota = true
		case <-retryCh:
			enforceQuota = false
		}
	}
}

func (m *Manager) scheduleTick(enforceQuota bool) time.Time {
	if m.ctx.Err() != nil {
		return time.Time{}
	}
	items, err := m.store.ScheduledPodcastDownloads()
	if err != nil {
		return time.Time{}
	}
	now, activeEp := time.Now().UTC(), m.activeEpisodeID()
	if enforceQuota {
		m.enforceStorageLimitIdle()
	}

	var earliestRetry time.Time
	for _, item := range items {
		if m.ctx.Err() != nil {
			return time.Time{}
		}
		if item.Cleanup {
			if item.EpisodeID == activeEp || m.isActive(item.EpisodeID) || m.isSubtitleBusy(item.EpisodeID) {
				continue
			}
			if removed, _, _, updated, err := m.removeDownloadIfMatching(item.EpisodeID, item.Generation, "auto_cleanup", nil); err != nil {
				log.Printf("podcast auto-cleanup %s: %v", item.EpisodeID, err)
			} else if removed {
				m.emitProgress(updated)
				m.emitChanged("downloads")
			}
			continue
		}
		if item.RetryAt != "" {
			if retryTime, perr := time.Parse(time.RFC3339Nano, item.RetryAt); perr == nil && now.Before(retryTime) {
				if earliestRetry.IsZero() || retryTime.Before(earliestRetry) {
					earliestRetry = retryTime
				}
				continue
			}
		}
		if m.isSubtitleBusy(item.EpisodeID) || m.acquireDownloadOp(item.EpisodeID) != nil {
			continue
		}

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
	return earliestRetry
}

// ---- Feed Refresh ----

// RefreshFeeds refreshes one feed (when feedID != "") or all subscribed feeds concurrently.
func (m *Manager) RefreshFeeds(ctx context.Context, feedID string) ([]model.PodcastRefreshResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if feedID != "" {
		f, err := m.store.GetPodcastFeed(feedID)
		if err != nil {
			return nil, err
		}
		return m.refreshList(ctx, []model.PodcastFeed{f}, maxConcurrentRefreshes)
	}
	feeds, err := m.store.ListPodcastFeeds(ctx, "")
	if err != nil {
		return nil, err
	}
	return m.refreshList(ctx, feeds, maxConcurrentRefreshes)
}

func (m *Manager) refreshList(ctx context.Context, feeds []model.PodcastFeed, workers int) ([]model.PodcastRefreshResult, error) {
	jobs := make(chan int, len(feeds))
	for i := range feeds {
		jobs <- i
	}
	close(jobs)
	results, errs := make([]model.PodcastRefreshResult, len(feeds)), make([]error, len(feeds))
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
	completed, firstErr := results[:0], ctx.Err()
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
		result.NewEpisodes, err = m.store.RefreshMergePodcast(feed, preview)
	}
	if err != nil {
		if feed.PublicOnly {
			result.Error = publicRefreshError(err)
		} else {
			result.Error = err.Error()
		}
		_ = m.store.RecordPodcastRefreshError(feed, result.Error)
	} else {
		result.OK = true
	}
	return result, feed.Revision, nil
}

func publicRefreshError(err error) string {
	for _, known := range []error{
		context.Canceled, context.DeadlineExceeded, ErrRateLimited, ErrDirectoryRedirect,
		ErrDirectoryRequest, ErrDirectoryResponse, ErrPublicTarget, ErrInvalidURL,
		ErrInvalidFeed, ErrLimit, ErrNoPublicFeed,
	} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "podcast refresh failed"
}

func shouldRecoverInitialSync(f model.PodcastFeed) bool {
	return f.Subscribed && f.InitialSyncPending && f.RefreshedAt == "" && f.Failures == 0 && f.Error == ""
}

func (m *Manager) refreshLoop() {
	defer m.wg.Done()
	if feeds, err := m.store.ListPodcastFeeds(m.ctx, ""); err == nil {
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
	select {
	case m.refreshWakeCh <- struct{}{}:
	default:
	}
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
	at, err := time.Parse(time.RFC3339Nano, f.RefreshedAt)
	if f.RefreshedAt == "" || err != nil {
		return true
	}
	if f.Error != "" {
		return now.Sub(at) >= min(24*time.Hour, (5*time.Minute)<<min(f.Failures, 8))
	}
	return now.Sub(at) >= time.Duration(refreshHours)*time.Hour
}
