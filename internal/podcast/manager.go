package podcast

import (
	"cmp"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"radio-desktop/internal/media"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

const (
	maxConcurrentDownloads        = 2
	maxConcurrentRefreshes        = 4
	maxPeriodicRefreshSlots       = maxConcurrentRefreshes - 1
	defaultInitialRefreshDelay    = 15 * time.Second
	defaultRefreshInterval        = 5 * time.Minute
	defaultScheduleErrBaseBackoff = 5 * time.Second
	defaultScheduleErrMaxBackoff  = 30 * time.Second
	downloadBudgetLeaseStep       = 1 << 20
)

type refreshFlight struct {
	done     chan struct{}
	revision uint64
	result   model.PodcastRefreshResult
	err      error
}

type budgetReservation struct {
	bytes, cap int64
	epoch      uint64
}

type downloadOwner struct {
	ctx        context.Context
	episodeID  string
	generation int64
}

type evictCandidate struct {
	episodeID         string
	generation, bytes int64
}

type Manager struct {
	store                                         *store.Store
	client                                        *Client
	dataDir                                       string
	downloadDirFn, activeEpisodeIDFn              func() string
	maxStorageBytesFn                             func() int64
	refreshHoursFn                                func() int
	isSubtitleActiveFn                            func(episodeID string) bool
	coord                                         *EpisodeCoordinator
	onChanged                                     func(reason string)
	onProgress                                    func(ev DownloadProgressEvent)
	onActiveDownloadsDelta                        func()
	initialRefreshDelay, refreshInterval          time.Duration
	scheduleErrBaseBackoff, scheduleErrMaxBackoff time.Duration
	scheduledDownloadsFn                          func() ([]model.PodcastDownload, error)
	mu                                            sync.Mutex
	ctx                                           context.Context
	cancel                                        context.CancelFunc
	started                                       bool
	wg                                            sync.WaitGroup
	active                                        map[string]context.CancelFunc
	wakeCh, refreshWakeCh, refreshSem             chan struct{}
	pending, running                              map[string]uint64
	flights                                       map[string]*refreshFlight
	startingPlayback                              map[string]int
	dlStateMu, storageMu                          sync.Mutex // lock order: storageMu -> dlStateMu -> mu
	reserved                                      map[string]budgetReservation
	lastObservedCap                               int64
	budgetEpoch                                   atomic.Uint64
}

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

type DownloadMutationOutcome struct {
	Download model.PodcastDownload
	Action   string
	Changed  bool
}

var (
	ErrPlaying     = errors.New("episode is currently playing")
	ErrDownloading = errors.New("episode is queued or downloading")
)

func signalChan(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func NewManager(cfg ManagerConfig) *Manager {
	return &Manager{
		store: cfg.Store, client: cfg.Client, dataDir: cfg.DataDir,
		downloadDirFn: cfg.DownloadDir, maxStorageBytesFn: cfg.MaxStorageBytes,
		refreshHoursFn: cfg.RefreshHours, activeEpisodeIDFn: cfg.ActiveEpisodeID,
		isSubtitleActiveFn: cfg.IsSubtitleActive, coord: cfg.Coordinator,
		onChanged: cfg.OnChanged, onProgress: cfg.OnProgress, onActiveDownloadsDelta: cfg.OnActiveDownloadsChanged,
		active: make(map[string]context.CancelFunc), wakeCh: make(chan struct{}, 1),
		refreshWakeCh: make(chan struct{}, 1), refreshSem: make(chan struct{}, maxConcurrentRefreshes),
		initialRefreshDelay: defaultInitialRefreshDelay, refreshInterval: defaultRefreshInterval,
		pending: make(map[string]uint64), running: make(map[string]uint64),
		flights: make(map[string]*refreshFlight), reserved: make(map[string]budgetReservation),
	}
}

func (m *Manager) Start(parent context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.ctx, m.cancel, m.started = nil, nil, true
	m.ctx, m.cancel = context.WithCancel(parent)
	m.mu.Unlock()
	m.wg.Go(m.downloadLoop)
	m.wg.Go(m.refreshLoop)
	m.wg.Go(func() {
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
	})
	m.Wake()
}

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

func (m *Manager) Wake()                    { signalChan(m.wakeCh) }
func (m *Manager) ActiveDownloadCount() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.active) }
func (m *Manager) activeCancel(id string) context.CancelFunc {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[id]
}
func (m *Manager) isActive(id string) bool { return m.activeCancel(id) != nil }
func (m *Manager) isSubtitleBusy(id string) bool {
	return (m.coord != nil && m.coord.IsTranscriptionActive(id)) || (m.isSubtitleActiveFn != nil && m.isSubtitleActiveFn(id))
}
func (m *Manager) isEpisodeBusy(id, active string) bool {
	return id == active || m.isActive(id) || m.isSubtitleBusy(id)
}
func (m *Manager) releaseDownloadOp(id string) {
	if m.coord != nil {
		m.coord.Release(id, OpDownload)
	}
}
func (m *Manager) emitChanged(reason string) {
	if m.onChanged != nil {
		m.onChanged(reason)
	}
}
func (m *Manager) releaseDownloadBudget(id string) {
	m.storageMu.Lock()
	delete(m.reserved, id)
	m.storageMu.Unlock()
}
func (m *Manager) DownloadStorageSummary() (model.StorageSummary, error) {
	_, s, e := m.downloadUsage()
	return s, e
}
func (m *Manager) DownloadStats() (model.PodcastDownloadStats, error) {
	s, _, e := m.downloadUsage()
	return s, e
}
func (m *Manager) EnqueueDownload(id string) (model.PodcastDownload, error) {
	r, e := m.EnqueueDownloadWithOutcome(id)
	return r.Download, e
}
func (m *Manager) PauseDownload(id string) (model.PodcastDownload, error) {
	r, e := m.PauseDownloadWithOutcome(id)
	return r.Download, e
}
func (m *Manager) CancelDownload(id string) (model.PodcastDownload, error) {
	r, e := m.CancelDownloadWithOutcome(id)
	return r.Download, e
}
func (m *Manager) PauseDownloadWithOutcome(id string) (DownloadMutationOutcome, error) {
	return m.transitionDownloadWithOutcome(id, model.DownloadPaused, false)
}
func (m *Manager) CancelDownloadWithOutcome(id string) (DownloadMutationOutcome, error) {
	return m.transitionDownloadWithOutcome(id, model.DownloadCancelled, true)
}
func (m *Manager) RemoveDownload(id string) error { _, e := m.removeDownload(id, false); return e }
func (m *Manager) RemoveCompletedDownload(id string) (DownloadMutationOutcome, error) {
	return m.removeDownload(id, true)
}

func (m *Manager) EnqueueRefresh(feed model.PodcastFeed) {
	if feed.ID == "" || !feed.Subscribed {
		return
	}
	m.mu.Lock()
	if feed.Revision > max(m.running[feed.ID], m.pending[feed.ID]) {
		m.pending[feed.ID] = feed.Revision
	}
	m.mu.Unlock()
	signalChan(m.refreshWakeCh)
}

func (m *Manager) acquireDownloadOp(id string) error {
	if m.coord != nil {
		return m.coord.TryAcquire(id, OpDownload)
	}
	return pick[error](m.isSubtitleActiveFn != nil && m.isSubtitleActiveFn(id), ErrSubtitleBusy, nil)
}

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
		return max(int64(0), m.maxStorageBytesFn())
	}
	return 0
}

func (m *Manager) activeEpisodeID() string {
	if m.activeEpisodeIDFn != nil {
		return m.activeEpisodeIDFn()
	}
	return ""
}

func (m *Manager) emitProgress(dl model.PodcastDownload) {
	if m.onProgress != nil {
		m.onProgress(DownloadProgressEvent{dl.EpisodeID, dl.State, dl.Bytes, dl.TotalBytes, dl.BytesPerSecond, dl.Error})
	}
}

func (m *Manager) emitDownloads(dls ...model.PodcastDownload) {
	for _, dl := range dls {
		m.emitProgress(dl)
	}
	if len(dls) > 0 {
		m.emitChanged("downloads")
	}
}

func resetDownloadRemoved(dl *model.PodcastDownload) {
	dl.State, dl.Path, dl.Bytes, dl.TotalBytes, dl.BytesPerSecond, dl.Error, dl.RetryAt = model.DownloadRemoved, "", 0, 0, 0, "", ""
	dl.Generation++
}

// ---- Canonical path & disk accounting ----

type dirCanon struct {
	clean, real string
	info        os.FileInfo
}

func newDirCanon(dir string) dirCanon {
	clean := filepath.Clean(dir)
	real, err := filepath.EvalSymlinks(clean)
	info, _ := os.Stat(clean)
	return dirCanon{clean, filepath.Clean(pick(err == nil, real, clean)), info}
}

func (d dirCanon) sameDir(other string) bool {
	c := filepath.Clean(other)
	if c == d.clean || c == d.real {
		return true
	}
	if oi, err := os.Stat(c); d.info != nil && err == nil && os.SameFile(d.info, oi) {
		return true
	}
	r, err := filepath.EvalSymlinks(c)
	return err == nil && filepath.Clean(r) == d.real
}

func downloadFilePathsCanon(canon dirCanon, dl model.PodcastDownload) ([]string, []string) {
	curC, curP := filepath.Clean(DownloadPath(canon.clean, dl.EpisodeID)), filepath.Clean(stagingPath(canon.clean, dl.EpisodeID))
	oldC := filepath.Clean(dl.Path)
	if dl.Path == "" || oldC == curC {
		return []string{curC}, []string{curP}
	}
	if oldDir := filepath.Dir(oldC); oldDir != "" && oldDir != "." {
		if canon.sameDir(oldDir) {
			if filepath.Base(oldC) == filepath.Base(curC) {
				return []string{curC}, []string{curP}
			}
			return []string{oldC, curC}, []string{curP}
		}
		if oldP := filepath.Clean(stagingPath(oldDir, dl.EpisodeID)); oldP != curP {
			return []string{oldC, curC}, []string{oldP, curP}
		}
	}
	return []string{oldC, curC}, []string{curP}
}

func allDownloadPathsCanon(canon dirCanon, dl model.PodcastDownload) []string {
	c, p := downloadFilePathsCanon(canon, dl)
	return append(c, p...)
}

func sumPathsBytes(paths []string) int64 {
	var total int64
	var seen []os.FileInfo
	for _, p := range paths {
		if info, err := os.Stat(p); p != "" && err == nil && info.Mode().IsRegular() &&
			!slices.ContainsFunc(seen, func(prev os.FileInfo) bool { return os.SameFile(prev, info) }) {
			seen = append(seen, info)
			total += info.Size()
		}
	}
	return total
}

func removeFilesStrict(paths []string) (freed int64, removedAny bool, firstErr error) {
	for _, p := range paths {
		info, err := os.Lstat(p)
		if err == nil {
			err = os.Remove(p)
		}
		if err != nil {
			if !os.IsNotExist(err) {
				firstErr = cmp.Or(firstErr, err)
			}
			continue
		}
		removedAny = true
		if info.Mode().IsRegular() {
			freed += info.Size()
		}
	}
	return
}

// ---- Storage Budget & Quota ----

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

func (m *Manager) isDownloadingOwnerLocked(id string, gen int64) bool {
	dl, found, err := m.store.GetPodcastDownload(id)
	return err == nil && found && dl.Generation == gen && dl.State == model.DownloadDownloading
}

func (m *Manager) isOwnerStillValidLocked(o *downloadOwner) bool {
	return o == nil || ((o.ctx == nil || o.ctx.Err() == nil) && m.isDownloadingOwnerLocked(o.episodeID, o.generation) && (o.ctx == nil || o.ctx.Err() == nil))
}

func (m *Manager) isOwnerStillValid(o *downloadOwner) bool {
	if o == nil || (o.ctx != nil && o.ctx.Err() != nil) {
		return o == nil
	}
	m.dlStateMu.Lock()
	defer m.dlStateMu.Unlock()
	return m.isOwnerStillValidLocked(o)
}

func (m *Manager) storageSnapshotLocked(excludeID string, epoch uint64) (otherBytes int64, evictable []evictCandidate, evictableTotal int64, err error) {
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return 0, nil, 0, err
	}
	canon, activeEp, seen := newDirCanon(m.DownloadDir()), m.activeEpisodeID(), make(map[string]struct{}, len(usage))
	for _, u := range usage {
		id := u.Download.EpisodeID
		seen[id] = struct{}{}
		if id == excludeID {
			continue
		}
		disk := sumPathsBytes(allDownloadPathsCanon(canon, u.Download))
		r := m.reserved[id]
		otherBytes += pick(r.epoch == epoch && r.bytes > disk, r.bytes, disk)
		if u.Download.State == model.DownloadComplete && u.Completed && !u.InQueue && !m.isEpisodeBusy(id, activeEp) && disk > 0 {
			evictable = append(evictable, evictCandidate{id, u.Download.Generation, disk})
			evictableTotal += disk
		}
	}
	for id, r := range m.reserved {
		if id != excludeID && !hasKey(seen, id) && r.epoch == epoch {
			otherBytes += r.bytes
		}
	}
	return
}

func (m *Manager) evictLocked(otherBytes, maxBytes, minRequired, evictableTotal int64, evictable []evictCandidate, owner *downloadOwner) (int64, []model.PodcastDownload, error) {
	var evicted []model.PodcastDownload
	remaining := evictableTotal
	for _, c := range evictable {
		if otherBytes+minRequired <= maxBytes {
			break
		}
		if !m.isOwnerStillValid(owner) {
			return otherBytes, evicted, context.Canceled
		}
		remaining -= c.bytes
		removed, freed, _, dl, rmErr := m.removeDownloadIfMatching(c.episodeID, c.generation, "quota_evict", owner)
		if errors.Is(rmErr, context.Canceled) {
			return otherBytes, evicted, context.Canceled
		}
		if removed && rmErr == nil {
			otherBytes -= freed
			evicted = append(evicted, dl)
		}
		if owner != nil && otherBytes-remaining+minRequired > maxBytes {
			break
		}
	}
	return otherBytes, evicted, nil
}

func (m *Manager) ensureDownloadBudget(ctx context.Context, episodeID string, generation, minRequired, idealTarget int64) (int64, int64, uint64, error) {
	owner := &downloadOwner{ctx, episodeID, generation}
	if !m.isOwnerStillValid(owner) {
		return 0, 0, 0, context.Canceled
	}
	idealTarget = max(idealTarget, minRequired)
	var evictedDLs []model.PodcastDownload
	defer func() { m.emitDownloads(evictedDLs...) }()

	m.storageMu.Lock()
	defer m.storageMu.Unlock()
	maxBytes := m.maxStorageBytes()
	epoch := m.syncBudgetCapLocked(maxBytes)
	fail := func(err error) (int64, int64, uint64, error) {
		delete(m.reserved, episodeID)
		return 0, maxBytes, epoch, err
	}
	switch {
	case maxBytes <= 0:
		return fail(nil)
	case !m.isOwnerStillValid(owner):
		return fail(context.Canceled)
	case minRequired > maxBytes:
		return fail(ErrStorageLimitExceeded)
	}
	otherBytes, evictable, evictableTotal, err := m.storageSnapshotLocked(episodeID, epoch)
	if err != nil {
		return 0, maxBytes, epoch, err
	}
	if otherBytes+minRequired > maxBytes {
		if otherBytes-evictableTotal+minRequired > maxBytes {
			return fail(ErrStorageLimitExceeded)
		}
		if otherBytes, evictedDLs, err = m.evictLocked(otherBytes, maxBytes, minRequired, evictableTotal, evictable, owner); err != nil {
			return fail(err)
		}
	}
	if !m.isOwnerStillValid(owner) {
		return fail(context.Canceled)
	}
	if otherBytes+minRequired > maxBytes {
		return fail(ErrStorageLimitExceeded)
	}
	granted := min(idealTarget, maxBytes-otherBytes)
	m.reserved[episodeID] = budgetReservation{granted, maxBytes, epoch}
	return granted, maxBytes, epoch, nil
}

func (m *Manager) enforceStorageLimitIdle() error {
	var evictedDLs []model.PodcastDownload
	var retErr error
	m.storageMu.Lock()
	maxBytes := m.maxStorageBytes()
	epoch := m.syncBudgetCapLocked(maxBytes)
	if maxBytes > 0 {
		if otherBytes, evictable, evictableTotal, err := m.storageSnapshotLocked("", epoch); err != nil {
			retErr = err
		} else if otherBytes > maxBytes {
			_, evictedDLs, retErr = m.evictLocked(otherBytes, maxBytes, 0, evictableTotal, evictable, nil)
		}
	}
	m.storageMu.Unlock()
	m.emitDownloads(evictedDLs...)
	return retErr
}

func matchesCleanupRule(u model.PodcastDownloadUsage, rule string) bool {
	s := u.Download.State
	switch rule {
	case "played":
		return s == model.DownloadComplete && u.Completed
	case "quota_evict", "auto_cleanup":
		return s == model.DownloadComplete && u.Completed && !u.InQueue
	case "stale_partials":
		return s == model.DownloadPaused || s == model.DownloadFailed || s == model.DownloadCancelled || s == model.DownloadStale
	case "all_downloads":
		return s != model.DownloadQueued && s != model.DownloadDownloading && s != model.DownloadRemoved
	}
	return false
}

func (m *Manager) removeDownloadIfMatching(episodeID string, expectedGen int64, rule string, owner *downloadOwner) (removed bool, freed int64, skippedActive bool, updated model.PodcastDownload, err error) {
	if m.acquireDownloadOp(episodeID) != nil {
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
	if (expectedGen > 0 && dl.Generation != expectedGen) || m.isEpisodeBusy(episodeID, m.activeEpisodeID()) ||
		m.startingPlayback[episodeID] > 0 || dl.State == model.DownloadQueued || dl.State == model.DownloadDownloading {
		return false, 0, true, model.PodcastDownload{}, nil
	}
	if !matchesCleanupRule(u, rule) {
		return false, 0, false, model.PodcastDownload{}, nil
	}
	if rule == "auto_cleanup" {
		ep, eerr := m.store.GetPodcastEpisode(episodeID)
		if eerr != nil {
			if errors.Is(eerr, store.ErrPodcastNotFound) {
				return false, 0, false, model.PodcastDownload{}, nil
			}
			return false, 0, false, model.PodcastDownload{}, eerr
		}
		if cfg, serr := m.store.PodcastShowSettings(ep.FeedID); serr != nil || !cfg.AutoCleanup {
			return false, 0, false, model.PodcastDownload{}, serr
		}
	}
	allPaths := allDownloadPathsCanon(canon, dl)
	// Auto-cleanup may be retrying after the unlink succeeded but the DB write failed.
	// Manual cleanup only counts downloads with files on disk.
	if rule != "auto_cleanup" && !slices.ContainsFunc(allPaths, func(p string) bool {
		info, serr := os.Stat(p)
		return (serr == nil && (!info.Mode().IsRegular() || info.Size() > 0)) || (serr != nil && !os.IsNotExist(serr))
	}) {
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

func (m *Manager) downloadUsage() (model.PodcastDownloadStats, model.StorageSummary, error) {
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return model.PodcastDownloadStats{}, model.StorageSummary{}, err
	}
	dlDir := m.DownloadDir()
	_ = os.MkdirAll(dlDir, 0o755)
	canon, activeEp := newDirCanon(dlDir), m.activeEpisodeID()
	avail, _ := media.AvailableDiskSpace(dlDir)
	stats := model.PodcastDownloadStats{Downloads: len(usage), Directory: dlDir, AvailableBytes: int64(avail)}
	out := model.StorageSummary{MaxStorageBytes: m.maxStorageBytes(), AvailableBytes: int64(avail), DownloadDir: dlDir, DataDir: m.dataDir}
	for _, u := range usage {
		dl, isBusy := u.Download, m.isEpisodeBusy(u.Download.EpisodeID, activeEp)
		cPaths, pPaths := downloadFilePathsCanon(canon, dl)
		if dl.State == model.DownloadComplete {
			cSz, pSz := sumPathsBytes(cPaths), sumPathsBytes(pPaths)
			if cSz > 0 {
				out.AudioCompletedCount, out.AudioCompletedBytes = out.AudioCompletedCount+1, out.AudioCompletedBytes+cSz
			}
			out.AudioPartialBytes += pSz
			if u.Completed && !isBusy && cSz+pSz > 0 {
				out.PlayedAudioCount, out.PlayedAudioBytes = out.PlayedAudioCount+1, out.PlayedAudioBytes+cSz+pSz
			}
		} else {
			sz := sumPathsBytes(append(cPaths, pPaths...))
			out.AudioPartialBytes += sz
			if dl.State == model.DownloadDownloading || dl.State == model.DownloadQueued || m.isActive(dl.EpisodeID) {
				out.AudioActiveCount, stats.ActiveBytes = out.AudioActiveCount+1, stats.ActiveBytes+sz
			} else if !isBusy && sz > 0 {
				out.PartialReclaimCount, out.PartialReclaimBytes = out.PartialReclaimCount+1, out.PartialReclaimBytes+sz
			}
		}
	}
	out.AudioBytes = out.AudioCompletedBytes + out.AudioPartialBytes
	stats.Bytes, stats.Completed, stats.CompletedBytes = out.AudioBytes, out.AudioCompletedCount, out.AudioCompletedBytes
	stats.Active, stats.PlayedReclaimable, stats.PlayedReclaimableBytes = out.AudioActiveCount, out.PlayedAudioCount, out.PlayedAudioBytes
	return stats, out, nil
}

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
		switch {
		case rmErr != nil:
			firstErr = cmp.Or(firstErr, rmErr)
		case skipped:
			res.SkippedActive++
		case removed:
			res.RemovedCount, res.FreedBytes = res.RemovedCount+1, res.FreedBytes+freed
			removedDLs = append(removedDLs, updated)
		}
	}
	m.emitDownloads(removedDLs...)
	return res, firstErr
}

// ---- Download Queue Mutations ----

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

func (m *Manager) withDownloadLock(id string, fn func() (DownloadMutationOutcome, func(), error)) (DownloadMutationOutcome, error) {
	if err := m.acquireDownloadOp(id); err != nil {
		return DownloadMutationOutcome{}, err
	}
	defer m.releaseDownloadOp(id)
	m.dlStateMu.Lock()
	res, post, err := fn()
	m.dlStateMu.Unlock()
	if post != nil {
		post()
	}
	return res, err
}

func (m *Manager) EnqueueDownloadWithOutcome(episodeID string) (DownloadMutationOutcome, error) {
	return m.withDownloadLock(episodeID, func() (DownloadMutationOutcome, func(), error) {
		ep, err := m.store.GetPodcastEpisode(episodeID)
		if err != nil {
			return DownloadMutationOutcome{}, nil, err
		}
		existing, found, gerr := m.store.GetPodcastDownload(episodeID)
		if gerr != nil {
			return DownloadMutationOutcome{}, nil, gerr
		}
		if found {
			switch {
			case existing.OfflinePath(ep.PodcastEpisode) != "":
				return DownloadMutationOutcome{existing, "already_complete", false}, nil, nil
			case existing.State == model.DownloadDownloading:
				return DownloadMutationOutcome{existing, "already_downloading", false}, nil, nil
			case existing.State == model.DownloadQueued:
				return DownloadMutationOutcome{existing, "already_queued", false}, m.Wake, nil
			}
		}
		dl := pick(found, existing, model.PodcastDownload{EpisodeID: episodeID})
		if found && existing.State == model.DownloadComplete {
			dl.Bytes, dl.TotalBytes = 0, 0
		}
		dl.State, dl.Error, dl.Retries, dl.RetryAt, dl.BytesPerSecond = model.DownloadQueued, "", 0, "", 0
		dl.EnqueuedAt, dl.Generation = time.Now().UTC().Format(time.RFC3339Nano), dl.Generation+1
		if serr := m.store.SavePodcastDownload(dl); serr != nil {
			return DownloadMutationOutcome{}, nil, serr
		}
		cancel := m.activeCancel(episodeID)
		return DownloadMutationOutcome{dl, "enqueued", true}, func() {
			if cancel != nil {
				cancel()
			}
			m.emitDownloads(dl)
			m.Wake()
		}, nil
	})
}

func (m *Manager) removeDownload(episodeID string, completedOnly bool) (DownloadMutationOutcome, error) {
	canon := newDirCanon(m.DownloadDir())
	return m.withDownloadLock(episodeID, func() (DownloadMutationOutcome, func(), error) {
		dl, found, gerr := m.store.GetPodcastDownload(episodeID)
		if gerr != nil {
			return DownloadMutationOutcome{}, nil, gerr
		}
		if completedOnly {
			if episodeID == m.activeEpisodeID() || m.startingPlayback[episodeID] > 0 {
				return DownloadMutationOutcome{}, nil, ErrPlaying
			}
			if m.isActive(episodeID) || dl.State == model.DownloadQueued || dl.State == model.DownloadDownloading {
				return DownloadMutationOutcome{}, nil, ErrDownloading
			}
		}
		if !found || dl.State == model.DownloadRemoved || (completedOnly && dl.State != model.DownloadComplete) {
			return DownloadMutationOutcome{dl, "no_completed_download", false}, nil, nil
		}
		allPaths, cancel := allDownloadPathsCanon(canon, dl), m.activeCancel(episodeID)
		if cancel == nil {
			if _, _, rmErr := removeFilesStrict(allPaths); rmErr != nil {
				return DownloadMutationOutcome{}, nil, rmErr
			}
		}
		resetDownloadRemoved(&dl)
		if serr := m.store.SavePodcastDownload(dl); serr != nil {
			return DownloadMutationOutcome{}, nil, serr
		}
		return DownloadMutationOutcome{dl, "removed", true}, func() {
			if cancel != nil {
				cancel()
				for _, p := range allPaths {
					_ = os.Remove(p)
				}
			}
			m.emitDownloads(dl)
		}, nil
	})
}

func (m *Manager) transitionDownloadWithOutcome(episodeID, targetState string, removeStaging bool) (DownloadMutationOutcome, error) {
	canon := newDirCanon(m.DownloadDir())
	var postRmErr error
	res, err := m.withDownloadLock(episodeID, func() (DownloadMutationOutcome, func(), error) {
		ep, epErr := m.store.GetPodcastEpisode(episodeID)
		if epErr != nil {
			return DownloadMutationOutcome{}, nil, epErr
		}
		dl, found, gerr := m.store.GetPodcastDownload(episodeID)
		if gerr != nil {
			return DownloadMutationOutcome{}, nil, gerr
		}
		if !found || dl.State == model.DownloadRemoved {
			return DownloadMutationOutcome{}, nil, store.ErrPodcastNotFound
		}
		if dl.State == model.DownloadComplete {
			return DownloadMutationOutcome{dl, pick(dl.OfflinePath(ep.PodcastEpisode) != "", "already_complete", "noop"), false}, nil, nil
		}
		if dl.State == targetState {
			if !removeStaging {
				return DownloadMutationOutcome{dl, "already_" + targetState, false}, nil, nil
			}
			_, pPaths := downloadFilePathsCanon(canon, dl)
			_, removedAny, rmErr := removeFilesStrict(pPaths)
			if dl.Bytes != 0 || dl.ETag != "" || dl.Modified != "" {
				dl.Bytes, dl.ETag, dl.Modified = 0, "", ""
				if serr := m.store.SavePodcastDownload(dl); serr != nil {
					return DownloadMutationOutcome{}, nil, serr
				}
			}
			if !removedAny {
				return DownloadMutationOutcome{dl, "already_" + targetState, false}, nil, rmErr
			}
			action := targetState
			if rmErr != nil {
				action = "already_" + targetState
			}
			return DownloadMutationOutcome{dl, action, true}, func() {
				if rmErr == nil {
					m.emitProgress(dl)
				}
				m.emitChanged("downloads")
			}, rmErr
		}
		if targetState == model.DownloadPaused && dl.State != model.DownloadQueued && dl.State != model.DownloadDownloading {
			return DownloadMutationOutcome{dl, "noop", false}, nil, nil
		}
		dl.State, dl.RetryAt, dl.BytesPerSecond, dl.Generation = targetState, "", 0, dl.Generation+1
		if removeStaging {
			dl.Bytes, dl.ETag, dl.Modified = 0, "", ""
		}
		if serr := m.store.SavePodcastDownload(dl); serr != nil {
			return DownloadMutationOutcome{}, nil, serr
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
		return DownloadMutationOutcome{dl, targetState, true}, func() {
			if cancel != nil {
				cancel()
				if removeStaging {
					_, _, postRmErr = removeFilesStrict(partialPaths)
				}
			}
			m.emitDownloads(dl)
		}, rmErr
	})
	return res, cmp.Or(err, postRmErr)
}

// ---- Background Loops ----

func (m *Manager) scheduleErrBackoff(consecutiveErrs int) time.Duration {
	base := m.scheduleErrBaseBackoff
	if base <= 0 {
		base = defaultScheduleErrBaseBackoff
	}
	maxWait := m.scheduleErrMaxBackoff
	if maxWait <= 0 {
		maxWait = defaultScheduleErrMaxBackoff
	}
	shift := min(max(0, consecutiveErrs-1), 10)
	wait := base << shift
	if wait <= 0 || wait > maxWait {
		return maxWait
	}
	return wait
}

func (m *Manager) downloadLoop() {
	var retryTimer *time.Timer
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	consecutiveErrs := 0
	for enforceQuota := true; ; {
		nextRetry, hadErr := m.scheduleTick(enforceQuota)
		retryQuota := false
		if hadErr {
			consecutiveErrs++
			retryQuota = enforceQuota
			backoffAt := time.Now().UTC().Add(m.scheduleErrBackoff(consecutiveErrs))
			if nextRetry.IsZero() || backoffAt.Before(nextRetry) {
				nextRetry = backoffAt
			}
		} else {
			consecutiveErrs = 0
		}
		var retryCh <-chan time.Time
		if !nextRetry.IsZero() {
			wait := max(time.Until(nextRetry), time.Millisecond)
			if retryTimer == nil {
				retryTimer = time.NewTimer(wait)
			} else {
				retryTimer.Reset(wait)
			}
			retryCh = retryTimer.C
		} else if retryTimer != nil {
			retryTimer.Stop()
		}
		select {
		case <-m.ctx.Done():
			return
		case <-m.wakeCh:
			enforceQuota = true
		case <-retryCh:
			enforceQuota = retryQuota
		}
	}
}

func (m *Manager) scheduleTick(enforceQuota bool) (time.Time, bool) {
	if m.ctx.Err() != nil {
		return time.Time{}, false
	}
	queryFn := m.scheduledDownloadsFn
	if queryFn == nil {
		queryFn = m.store.ScheduledPodcastDownloads
	}
	items, err := queryFn()
	if err != nil {
		log.Printf("podcast schedule query: %v", err)
		return time.Time{}, true
	}
	hadErr := false
	now, activeEp := time.Now().UTC(), m.activeEpisodeID()
	if enforceQuota {
		if qerr := m.enforceStorageLimitIdle(); qerr != nil {
			log.Printf("podcast quota enforce: %v", qerr)
			hadErr = true
		}
	}
	var earliestRetry time.Time
	for _, item := range items {
		if m.ctx.Err() != nil {
			return time.Time{}, false
		}
		if item.Cleanup {
			if !m.isEpisodeBusy(item.EpisodeID, activeEp) {
				if removed, _, _, updated, err := m.removeDownloadIfMatching(item.EpisodeID, item.Generation, "auto_cleanup", nil); err != nil {
					log.Printf("podcast auto-cleanup %s: %v", item.EpisodeID, err)
					hadErr = true
				} else if removed {
					m.emitDownloads(updated)
				}
			}
			continue
		}
		if retryTime, perr := time.Parse(time.RFC3339Nano, item.RetryAt); item.RetryAt != "" && perr == nil && now.Before(retryTime) {
			if earliestRetry.IsZero() || retryTime.Before(earliestRetry) {
				earliestRetry = retryTime
			}
			continue
		}
		if m.isSubtitleBusy(item.EpisodeID) || m.acquireDownloadOp(item.EpisodeID) != nil {
			continue
		}
		m.dlStateMu.Lock()
		m.mu.Lock()
		_, running := m.active[item.EpisodeID]
		busy := len(m.active) >= maxConcurrentDownloads || running
		m.mu.Unlock()
		var claimed model.PodcastDownload
		var ok bool
		var claimErr error
		if !busy {
			claimed, ok, claimErr = m.store.ClaimPodcastDownload(item)
			if claimErr != nil {
				log.Printf("podcast claim %s: %v", item.EpisodeID, claimErr)
				hadErr = true
			}
		}
		if !ok {
			m.dlStateMu.Unlock()
			m.releaseDownloadOp(item.EpisodeID)
			continue
		}
		dlCtx, dlCancel := context.WithCancel(m.ctx)
		m.mu.Lock()
		m.active[item.EpisodeID] = dlCancel
		m.mu.Unlock()
		m.dlStateMu.Unlock()
		if m.onActiveDownloadsDelta != nil {
			m.onActiveDownloadsDelta()
		}
		m.wg.Go(func() {
			defer func() {
				dlCancel()
				m.mu.Lock()
				delete(m.active, claimed.EpisodeID)
				m.mu.Unlock()
				m.releaseDownloadOp(claimed.EpisodeID)
				if m.onActiveDownloadsDelta != nil {
					m.onActiveDownloadsDelta()
				}
				if m.ctx.Err() == nil {
					m.Wake()
				}
			}()
			_ = m.downloadOne(dlCtx, claimed)
		})
	}
	return earliestRetry, hadErr
}

// ---- Feed Refresh ----

func (m *Manager) RefreshFeeds(ctx context.Context, feedID string) ([]model.PodcastRefreshResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var feeds []model.PodcastFeed
	var err error
	if feedID != "" {
		f, gerr := m.store.GetPodcastFeed(feedID)
		feeds, err = []model.PodcastFeed{f}, gerr
	} else {
		feeds, err = m.store.ListPodcastFeeds(ctx, "")
	}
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
	for i, r := range results {
		firstErr = cmp.Or(firstErr, errs[i])
		if r.FeedID != "" {
			completed = append(completed, r)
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
		if cur := m.flights[id]; cur != nil {
			m.mu.Unlock()
			select {
			case <-ctx.Done():
				return model.PodcastRefreshResult{}, ctx.Err()
			case <-cur.done:
				if cur.err == nil && cur.revision >= revision {
					return cur.result, nil
				}
				continue
			}
		}
		fl := &refreshFlight{done: make(chan struct{})}
		m.flights[id] = fl
		m.mu.Unlock()
		fl.result, fl.revision, fl.err = m.fetchAndMerge(ctx, id)
		m.mu.Lock()
		delete(m.flights, id)
		close(fl.done)
		m.mu.Unlock()
		return fl.result, fl.err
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
				m.wg.Go(func() {
					result, err := m.refreshOne(m.ctx, id, rev)
					m.mu.Lock()
					delete(m.running, id)
					_, superseded := m.pending[id]
					m.mu.Unlock()
					signalChan(m.refreshWakeCh)
					if err == nil && result.FeedID != "" && !superseded {
						m.emitChanged("feeds")
						m.Wake()
					}
				})
			}
			m.mu.Unlock()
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
		if m.running[f.ID] == 0 && m.pending[f.ID] == 0 && m.flights[f.ID] == nil {
			at, perr := time.Parse(time.RFC3339Nano, f.RefreshedAt)
			if f.RefreshedAt == "" || perr != nil ||
				(f.Error != "" && now.Sub(at) >= min(24*time.Hour, (5*time.Minute)<<min(f.Failures, 8))) ||
				(f.Error == "" && now.Sub(at) >= time.Duration(hours)*time.Hour) {
				due = append(due, f)
			}
		}
	}
	m.mu.Unlock()
	_, _ = m.refreshList(m.ctx, due, maxPeriodicRefreshSlots)
}
