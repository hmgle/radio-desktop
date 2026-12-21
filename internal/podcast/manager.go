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

	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

const (
	maxConcurrentDownloads     = 2
	maxConcurrentRefreshes     = 4
	maxPeriodicRefreshSlots    = maxConcurrentRefreshes - 1
	defaultInitialRefreshDelay = 15 * time.Second
	defaultRefreshInterval     = 5 * time.Minute
	downloadBudgetLeaseStep    = 1 << 20 // 1 MiB lease increment for unknown-length streams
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
	// Protect the gap between resolving local playback and publishing the
	// active episode. Both this map and download transitions use dlStateMu.
	startingPlayback map[string]int
	dlStateMu        sync.Mutex

	// Serializes storage budget reservations and quota evictions across
	// concurrent downloads. Lock order: storageMu -> dlStateMu -> mu.
	storageMu       sync.Mutex
	reserved        map[string]budgetReservation
	lastObservedCap int64
	budgetEpoch     atomic.Uint64
}

type budgetReservation struct {
	bytes int64
	cap   int64
	epoch uint64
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

func allDownloadPaths(dlDir string, dl model.PodcastDownload) []string {
	completePaths, partialPaths := downloadFilePaths(dlDir, dl)
	all := make([]string, 0, len(completePaths)+len(partialPaths))
	for _, p := range completePaths {
		all = appendUniquePath(all, p)
	}
	for _, p := range partialPaths {
		all = appendUniquePath(all, p)
	}
	return all
}

func resetDownloadRemoved(dl *model.PodcastDownload) {
	dl.State = model.DownloadRemoved
	dl.Path = ""
	dl.Bytes = 0
	dl.TotalBytes = 0
	dl.BytesPerSecond = 0
	dl.Error = ""
	dl.RetryAt = ""
	dl.Generation++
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

func sameDirIdentity(dirA, dirB string) bool {
	ca, cb := filepath.Clean(dirA), filepath.Clean(dirB)
	if ca == cb {
		return true
	}
	if ia, errA := os.Stat(ca); errA == nil {
		if ib, errB := os.Stat(cb); errB == nil && os.SameFile(ia, ib) {
			return true
		}
	}
	if ra, errA := filepath.EvalSymlinks(ca); errA == nil {
		if rb, errB := filepath.EvalSymlinks(cb); errB == nil && filepath.Clean(ra) == filepath.Clean(rb) {
			return true
		}
	}
	return false
}

func sameFileIdentity(pathA, pathB string) bool {
	ca, cb := filepath.Clean(pathA), filepath.Clean(pathB)
	if ca == cb {
		return true
	}
	if ia, errA := os.Stat(ca); errA == nil {
		if ib, errB := os.Stat(cb); errB == nil && os.SameFile(ia, ib) {
			return true
		}
	}
	if filepath.Base(ca) == filepath.Base(cb) && sameDirIdentity(filepath.Dir(ca), filepath.Dir(cb)) {
		return true
	}
	return false
}

func appendUniquePath(dst []string, raw string) []string {
	if raw == "" {
		return dst
	}
	clean := filepath.Clean(raw)
	for _, existing := range dst {
		if sameFileIdentity(existing, clean) {
			return dst
		}
	}
	return append(dst, clean)
}

// downloadFilePaths returns deduplicated completed and staging file paths for dl
// across both the current download directory and any previous directory recorded
// in dl.Path (e.g. after changing PodcastDownloadDir).
func downloadFilePaths(currentDlDir string, dl model.PodcastDownload) (completePaths, partialPaths []string) {
	if dl.Path != "" {
		completePaths = appendUniquePath(completePaths, dl.Path)
		if oldDir := filepath.Dir(dl.Path); oldDir != "" && oldDir != "." && !sameDirIdentity(oldDir, currentDlDir) {
			partialPaths = appendUniquePath(partialPaths, stagingPath(oldDir, dl.EpisodeID))
		}
	}
	completePaths = appendUniquePath(completePaths, DownloadPath(currentDlDir, dl.EpisodeID))
	partialPaths = appendUniquePath(partialPaths, stagingPath(currentDlDir, dl.EpisodeID))
	return completePaths, partialPaths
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
		if dup {
			continue
		}
		seen = append(seen, info)
		total += info.Size()
	}
	return total
}

func downloadCompleteBytes(dlDir string, dl model.PodcastDownload) int64 {
	if dl.State != model.DownloadComplete {
		return 0
	}
	completePaths, _ := downloadFilePaths(dlDir, dl)
	return sumPathsBytes(completePaths)
}

func downloadPartialBytes(dlDir string, dl model.PodcastDownload) int64 {
	_, partialPaths := downloadFilePaths(dlDir, dl)
	return sumPathsBytes(partialPaths)
}

func downloadActualDiskBytes(dlDir string, dl model.PodcastDownload) int64 {
	completePaths, partialPaths := downloadFilePaths(dlDir, dl)
	all := make([]string, 0, len(completePaths)+len(partialPaths))
	for _, p := range completePaths {
		all = appendUniquePath(all, p)
	}
	for _, p := range partialPaths {
		all = appendUniquePath(all, p)
	}
	return sumPathsBytes(all)
}

func pathsHaveReclaimableEntry(paths []string) (hasNonEmptyRegular bool, hasNonRegularOrErr bool) {
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			hasNonRegularOrErr = true
			continue
		}
		if info.Mode().IsRegular() {
			if info.Size() > 0 {
				hasNonEmptyRegular = true
			}
		} else {
			hasNonRegularOrErr = true
		}
	}
	return hasNonEmptyRegular, hasNonRegularOrErr
}

// removeFilesStrict deletes every existing path in paths, returning actual freed
// regular-file bytes and the first non-ErrNotExist error encountered.
func removeFilesStrict(paths []string) (freed int64, firstErr error) {
	for _, p := range paths {
		info, statErr := os.Stat(p)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				continue
			}
			if firstErr == nil {
				firstErr = statErr
			}
			continue
		}
		var sz int64
		if info.Mode().IsRegular() {
			sz = info.Size()
		}
		if err := os.Remove(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		freed += sz
	}
	return freed, firstErr
}

func (m *Manager) activeEpisodeID() string {
	if m.activeEpisodeIDFn != nil {
		return m.activeEpisodeIDFn()
	}
	return ""
}

func (m *Manager) releaseDownloadBudget(episodeID string) {
	m.storageMu.Lock()
	delete(m.reserved, episodeID)
	m.storageMu.Unlock()
}

func (m *Manager) currentBudgetEpoch() uint64 {
	return m.budgetEpoch.Load()
}

// syncBudgetCapLocked updates the tracked cap and invalidates stale reservations
// whenever a quota is newly enabled or tightened so idle enforcement never
// evicts other files based on a doomed worker's pre-change reservation, and
// active workers re-validate before writing.
func (m *Manager) syncBudgetCapLocked(maxBytes int64) uint64 {
	prev := m.lastObservedCap
	if maxBytes != prev {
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

func (m *Manager) isOwnerStillValidLocked(owner *downloadOwner) bool {
	if owner == nil {
		return true
	}
	if owner.ctx != nil && owner.ctx.Err() != nil {
		return false
	}
	latest, found, err := m.store.GetPodcastDownload(owner.episodeID)
	if err != nil || !found || latest.Generation != owner.generation || latest.State != model.DownloadDownloading {
		return false
	}
	return owner.ctx == nil || owner.ctx.Err() == nil
}

func (m *Manager) isOwnerStillValid(owner *downloadOwner) bool {
	if owner == nil {
		return true
	}
	if owner.ctx != nil && owner.ctx.Err() != nil {
		return false
	}
	m.dlStateMu.Lock()
	ok := m.isOwnerStillValidLocked(owner)
	m.dlStateMu.Unlock()
	return ok
}

type evictCandidate struct {
	episodeID  string
	generation int64
	bytes      int64
}

func (m *Manager) storageSnapshotLocked(excludeEpisodeID string, epoch uint64) (otherBytes int64, evictable []evictCandidate, evictableTotal int64, err error) {
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return 0, nil, 0, err
	}
	dlDir := m.downloadDir()
	activeEp := m.activeEpisodeID()
	seen := make(map[string]bool, len(usage))
	for _, u := range usage {
		id := u.Download.EpisodeID
		seen[id] = true
		if id == excludeEpisodeID {
			continue
		}
		diskBytes := downloadActualDiskBytes(dlDir, u.Download)
		if r, ok := m.reserved[id]; ok && r.epoch == epoch && r.bytes > diskBytes {
			otherBytes += r.bytes
		} else {
			otherBytes += diskBytes
		}
		if u.Download.State == model.DownloadComplete &&
			u.Completed &&
			!u.InQueue &&
			id != activeEp &&
			!m.isActive(id) &&
			!m.isSubtitleBusy(id) &&
			diskBytes > 0 {
			evictable = append(evictable, evictCandidate{
				episodeID:  id,
				generation: u.Download.Generation,
				bytes:      diskBytes,
			})
			evictableTotal += diskBytes
		}
	}
	for id, r := range m.reserved {
		if id == excludeEpisodeID || seen[id] || r.epoch != epoch {
			continue
		}
		otherBytes += r.bytes
	}
	return otherBytes, evictable, evictableTotal, nil
}

// ensureDownloadBudget guarantees episodeID has at least minRequired total bytes
// reserved within the configured storage cap, granting up to idealTarget if it
// fits without extra evictions. The requesting worker's context, generation, and
// downloading state are verified before any eviction or reservation so a canceled
// or superseded worker can never evict other episodes.
func (m *Manager) ensureDownloadBudget(ctx context.Context, episodeID string, generation int64, minRequired, idealTarget int64) (granted int64, grantedCap int64, grantedEpoch uint64, err error) {
	owner := &downloadOwner{ctx: ctx, episodeID: episodeID, generation: generation}
	if !m.isOwnerStillValid(owner) {
		return 0, 0, 0, context.Canceled
	}
	maxBytes := m.maxStorageBytes()
	if maxBytes <= 0 {
		m.storageMu.Lock()
		epoch := m.syncBudgetCapLocked(0)
		delete(m.reserved, episodeID)
		m.storageMu.Unlock()
		return 0, 0, epoch, nil
	}
	if idealTarget < minRequired {
		idealTarget = minRequired
	}
	if minRequired > maxBytes {
		return 0, maxBytes, m.currentBudgetEpoch(), ErrStorageLimitExceeded
	}

	var evictedDLs []model.PodcastDownload
	emitEvicted := func() {
		for _, dl := range evictedDLs {
			m.emitProgress(dl)
		}
		if len(evictedDLs) > 0 {
			m.emitChanged("downloads")
		}
	}

	m.storageMu.Lock()
	// Re-read cap under storageMu so concurrent cap transitions serialize cleanly.
	maxBytes = m.maxStorageBytes()
	epoch := m.syncBudgetCapLocked(maxBytes)
	if maxBytes <= 0 {
		delete(m.reserved, episodeID)
		m.storageMu.Unlock()
		return 0, 0, epoch, nil
	}
	if !m.isOwnerStillValid(owner) {
		delete(m.reserved, episodeID)
		m.storageMu.Unlock()
		return 0, maxBytes, epoch, context.Canceled
	}
	if minRequired > maxBytes {
		delete(m.reserved, episodeID)
		m.storageMu.Unlock()
		return 0, maxBytes, epoch, ErrStorageLimitExceeded
	}

	otherBytes, evictable, evictableTotal, snapErr := m.storageSnapshotLocked(episodeID, epoch)
	if snapErr != nil {
		m.storageMu.Unlock()
		return 0, maxBytes, epoch, snapErr
	}
	// Fast path: idealTarget fits without evicting anything.
	if otherBytes+idealTarget <= maxBytes {
		if !m.isOwnerStillValid(owner) {
			delete(m.reserved, episodeID)
			m.storageMu.Unlock()
			return 0, maxBytes, epoch, context.Canceled
		}
		m.reserved[episodeID] = budgetReservation{bytes: idealTarget, cap: maxBytes, epoch: epoch}
		m.storageMu.Unlock()
		return idealTarget, maxBytes, epoch, nil
	}
	// Fits minRequired without evicting anything: grant exact available headroom.
	if otherBytes+minRequired <= maxBytes {
		if !m.isOwnerStillValid(owner) {
			delete(m.reserved, episodeID)
			m.storageMu.Unlock()
			return 0, maxBytes, epoch, context.Canceled
		}
		avail := maxBytes - otherBytes
		m.reserved[episodeID] = budgetReservation{bytes: avail, cap: maxBytes, epoch: epoch}
		m.storageMu.Unlock()
		return avail, maxBytes, epoch, nil
	}
	// All-or-nothing pre-check: if evicting every eligible played episode still
	// cannot fit minRequired, reject immediately and preserve all played files.
	if otherBytes-evictableTotal+minRequired > maxBytes {
		delete(m.reserved, episodeID)
		m.storageMu.Unlock()
		return 0, maxBytes, epoch, ErrStorageLimitExceeded
	}

	remainingEvictable := evictableTotal
	for _, cand := range evictable {
		if otherBytes+minRequired <= maxBytes {
			break
		}
		if !m.isOwnerStillValid(owner) {
			delete(m.reserved, episodeID)
			m.storageMu.Unlock()
			emitEvicted()
			return 0, maxBytes, epoch, context.Canceled
		}
		remainingEvictable -= cand.bytes
		removed, freed, _, dl, rmErr := m.removeDownloadIfMatching(cand.episodeID, cand.generation, "quota_evict", owner)
		if errors.Is(rmErr, context.Canceled) {
			delete(m.reserved, episodeID)
			m.storageMu.Unlock()
			emitEvicted()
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
		m.storageMu.Unlock()
		emitEvicted()
		return 0, maxBytes, epoch, context.Canceled
	}
	if otherBytes+minRequired > maxBytes {
		delete(m.reserved, episodeID)
		m.storageMu.Unlock()
		emitEvicted()
		return 0, maxBytes, epoch, ErrStorageLimitExceeded
	}
	avail := min(idealTarget, maxBytes-otherBytes)
	if avail < minRequired {
		avail = minRequired
	}
	m.reserved[episodeID] = budgetReservation{bytes: avail, cap: maxBytes, epoch: epoch}
	m.storageMu.Unlock()
	emitEvicted()
	return avail, maxBytes, epoch, nil
}

// enforceStorageLimitIdle evicts oldest eligible played episodes whenever total
// committed offline audio exceeds the configured cap (e.g. after lowering the
// cap or completing an episode). Stale reservations from an earlier cap are
// invalidated first so doomed workers cannot trigger false evictions.
func (m *Manager) enforceStorageLimitIdle() {
	var evictedDLs []model.PodcastDownload

	m.storageMu.Lock()
	maxBytes := m.maxStorageBytes()
	epoch := m.syncBudgetCapLocked(maxBytes)
	if maxBytes <= 0 {
		m.storageMu.Unlock()
		return
	}
	otherBytes, evictable, _, err := m.storageSnapshotLocked("", epoch)
	if err != nil || otherBytes <= maxBytes {
		m.storageMu.Unlock()
		return
	}
	for _, cand := range evictable {
		if otherBytes <= maxBytes {
			break
		}
		removed, freed, _, dl, rmErr := m.removeDownloadIfMatching(cand.episodeID, cand.generation, "quota_evict", nil)
		if removed && rmErr == nil {
			otherBytes -= freed
			evictedDLs = append(evictedDLs, dl)
		}
	}
	m.storageMu.Unlock()

	for _, dl := range evictedDLs {
		m.emitProgress(dl)
	}
	if len(evictedDLs) > 0 {
		m.emitChanged("downloads")
	}
}

func matchesCleanupRule(u model.PodcastDownloadUsage, rule string) bool {
	dl := u.Download
	switch rule {
	case "played":
		return dl.State == model.DownloadComplete && u.Completed
	case "quota_evict", "auto_cleanup":
		return dl.State == model.DownloadComplete && u.Completed && !u.InQueue
	case "stale_partials":
		return dl.State == model.DownloadPaused ||
			dl.State == model.DownloadFailed ||
			dl.State == model.DownloadCancelled ||
			dl.State == model.DownloadStale
	case "all_downloads":
		return dl.State != model.DownloadQueued &&
			dl.State != model.DownloadDownloading &&
			dl.State != model.DownloadRemoved
	default:
		return false
	}
}

// removeDownloadIfMatching re-validates live DB state, generation, active
// playback/download/transcription protection, and cleanup rule under dlStateMu
// before deleting files. When owner != nil, it also atomically verifies the
// requesting worker is still active under dlStateMu before deleting anything.
// On os.Remove error, the DB record is preserved in its previous retryable state
// and the error is returned.
func (m *Manager) removeDownloadIfMatching(episodeID string, expectedGen int64, rule string, owner *downloadOwner) (removed bool, freed int64, skippedActive bool, updated model.PodcastDownload, err error) {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return false, 0, true, model.PodcastDownload{}, nil
	}
	defer m.releaseDownloadOp(episodeID)
	dlDir := m.downloadDir()

	m.dlStateMu.Lock()
	if !m.isOwnerStillValidLocked(owner) {
		m.dlStateMu.Unlock()
		return false, 0, false, model.PodcastDownload{}, context.Canceled
	}
	u, found, gerr := m.store.GetPodcastDownloadUsage(episodeID)
	if gerr != nil {
		m.dlStateMu.Unlock()
		return false, 0, false, model.PodcastDownload{}, gerr
	}
	if !found || u.Download.State == model.DownloadRemoved {
		m.dlStateMu.Unlock()
		return false, 0, false, model.PodcastDownload{}, nil
	}
	dl := u.Download
	if expectedGen > 0 && dl.Generation != expectedGen {
		m.dlStateMu.Unlock()
		return false, 0, true, model.PodcastDownload{}, nil
	}
	if episodeID == m.activeEpisodeID() || m.startingPlayback[episodeID] > 0 || m.isActive(episodeID) || m.isSubtitleBusy(episodeID) ||
		dl.State == model.DownloadQueued || dl.State == model.DownloadDownloading {
		m.dlStateMu.Unlock()
		return false, 0, true, model.PodcastDownload{}, nil
	}
	if !matchesCleanupRule(u, rule) {
		m.dlStateMu.Unlock()
		return false, 0, false, model.PodcastDownload{}, nil
	}
	if rule == "auto_cleanup" {
		ep, eerr := m.store.GetPodcastEpisode(episodeID)
		if eerr != nil {
			m.dlStateMu.Unlock()
			return false, 0, false, model.PodcastDownload{}, nil
		}
		cfg, serr := m.store.PodcastShowSettings(ep.FeedID)
		if serr != nil || !cfg.AutoCleanup {
			m.dlStateMu.Unlock()
			return false, 0, false, model.PodcastDownload{}, serr
		}
	}

	completePaths, partialPaths := downloadFilePaths(dlDir, dl)
	allPaths := make([]string, 0, len(completePaths)+len(partialPaths))
	for _, p := range completePaths {
		allPaths = appendUniquePath(allPaths, p)
	}
	for _, p := range partialPaths {
		allPaths = appendUniquePath(allPaths, p)
	}

	if hasNonEmpty, hasNonRegOrErr := pathsHaveReclaimableEntry(allPaths); !hasNonEmpty && !hasNonRegOrErr {
		m.dlStateMu.Unlock()
		return false, 0, false, model.PodcastDownload{}, nil
	}

	freedBytes, rmErr := removeFilesStrict(allPaths)
	if rmErr != nil {
		m.dlStateMu.Unlock()
		return false, freedBytes, false, model.PodcastDownload{}, rmErr
	}

	dl.State = model.DownloadRemoved
	dl.Path = ""
	dl.Bytes = 0
	dl.TotalBytes = 0
	dl.BytesPerSecond = 0
	dl.Error = ""
	dl.RetryAt = ""
	dl.Generation++
	if serr := m.store.SavePodcastDownload(dl); serr != nil {
		m.dlStateMu.Unlock()
		return false, freedBytes, false, model.PodcastDownload{}, serr
	}
	m.dlStateMu.Unlock()
	return true, freedBytes, false, dl, nil
}

// DownloadStorageSummary inspects real disk usage and reclaimable counts for
// offline podcast audio downloads.
func (m *Manager) DownloadStorageSummary() (model.StorageSummary, error) {
	_, summary, err := m.downloadUsage()
	return summary, err
}

// downloadUsage derives both desktop views from the same disk scan.
func (m *Manager) downloadUsage() (model.PodcastDownloadStats, model.StorageSummary, error) {
	usage, err := m.store.ListPodcastDownloadUsage()
	if err != nil {
		return model.PodcastDownloadStats{}, model.StorageSummary{}, err
	}
	dlDir := m.downloadDir()
	_ = os.MkdirAll(dlDir, 0o755)
	avail, _ := availableDiskSpace(dlDir)
	activeEp := m.activeEpisodeID()

	stats := model.PodcastDownloadStats{Downloads: len(usage), Directory: dlDir, AvailableBytes: int64(avail)}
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
			cSz := downloadCompleteBytes(dlDir, dl)
			pSz := downloadPartialBytes(dlDir, dl)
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
			sz := downloadActualDiskBytes(dlDir, dl)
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
	stats.Bytes = out.AudioBytes
	stats.Completed = out.AudioCompletedCount
	stats.CompletedBytes = out.AudioCompletedBytes
	stats.Active = out.AudioActiveCount
	stats.PlayedReclaimable = out.PlayedAudioCount
	stats.PlayedReclaimableBytes = out.PlayedAudioBytes
	return stats, out, nil
}

// CleanupDownloads executes a rule-based cleanup of offline podcast audio files.
// Supported rules: "played", "stale_partials", "all_downloads".
func (m *Manager) CleanupDownloads(rule string) (model.StorageCleanupResult, error) {
	switch rule {
	case "played", "stale_partials", "all_downloads":
	default:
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
			continue
		}
		if skipped {
			res.SkippedActive++
			continue
		}
		if removed {
			res.RemovedCount++
			res.FreedBytes += freed
			removedDLs = append(removedDLs, updated)
		}
	}
	for _, dl := range removedDLs {
		m.emitProgress(dl)
	}
	if res.RemovedCount > 0 {
		m.emitChanged("downloads")
	}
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

// DownloadMutationOutcome reports the resulting download record and whether an
// idempotent download mutation changed state.
type DownloadMutationOutcome struct {
	Download model.PodcastDownload
	Action   string
	Changed  bool
}

// EnqueueDownload queues an episode for offline download (or resumes a paused/failed one).
func (m *Manager) EnqueueDownload(episodeID string) (model.PodcastDownload, error) {
	res, err := m.EnqueueDownloadWithOutcome(episodeID)
	return res.Download, err
}

// EnqueueDownloadWithOutcome idempotently queues an episode for offline
// download (or resumes a paused/failed/cancelled/stale download). Repeat calls
// while already queued, actively downloading, or validly complete on disk
// return immediately without cancelling workers or mutating queue order.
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
		if existing.OfflinePath(ep.PodcastEpisode) != "" {
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{
				Download: existing,
				Action:   "already_complete",
				Changed:  false,
			}, nil
		}
		if existing.State == model.DownloadDownloading {
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{
				Download: existing,
				Action:   "already_downloading",
				Changed:  false,
			}, nil
		}
		if existing.State == model.DownloadQueued {
			m.dlStateMu.Unlock()
			m.Wake()
			return DownloadMutationOutcome{
				Download: existing,
				Action:   "already_queued",
				Changed:  false,
			}, nil
		}
	}
	dl := existing
	if !found {
		dl = model.PodcastDownload{EpisodeID: episodeID}
	} else if existing.State == model.DownloadComplete {
		// Previous complete file is missing or stale; reset progress counters
		// while preserving Path so downloadOne can clean up any stale old file.
		dl.Bytes = 0
		dl.TotalBytes = 0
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
	return DownloadMutationOutcome{
		Download: dl,
		Action:   "enqueued",
		Changed:  true,
	}, nil
}

// PauseDownload pauses a queued or active download, keeping any .part staging file.
func (m *Manager) PauseDownload(episodeID string) (model.PodcastDownload, error) {
	res, err := m.PauseDownloadWithOutcome(episodeID)
	return res.Download, err
}

// PauseDownloadWithOutcome idempotently pauses a queued or active download,
// keeping any .part staging file and leaving already-complete or already-paused
// downloads unchanged.
func (m *Manager) PauseDownloadWithOutcome(episodeID string) (DownloadMutationOutcome, error) {
	return m.transitionDownloadWithOutcome(episodeID, model.DownloadPaused, false)
}

// CancelDownload cancels a queued/active download and removes its .part staging file.
func (m *Manager) CancelDownload(episodeID string) (model.PodcastDownload, error) {
	res, err := m.CancelDownloadWithOutcome(episodeID)
	return res.Download, err
}

// CancelDownloadWithOutcome idempotently cancels an incomplete download and
// removes its .part staging file. Valid completed downloads are never deleted.
func (m *Manager) CancelDownloadWithOutcome(episodeID string) (DownloadMutationOutcome, error) {
	return m.transitionDownloadWithOutcome(episodeID, model.DownloadCancelled, true)
}

// RemoveDownload removes both the downloaded audio file and any staging file.
func (m *Manager) RemoveDownload(episodeID string) error {
	_, err := m.removeDownload(episodeID, false)
	return err
}

var (
	ErrPlaying     = errors.New("episode is currently playing")
	ErrDownloading = errors.New("episode is queued or downloading")
)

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
		m.startingPlayback[id]--
		if m.startingPlayback[id] == 0 {
			delete(m.startingPlayback, id)
		}
		m.dlStateMu.Unlock()
	}
}

// RemoveCompletedDownload never cancels work or discards paused staging data.
func (m *Manager) RemoveCompletedDownload(episodeID string) (DownloadMutationOutcome, error) {
	return m.removeDownload(episodeID, true)
}

func (m *Manager) removeDownload(episodeID string, completedOnly bool) (DownloadMutationOutcome, error) {
	if err := m.acquireDownloadOp(episodeID); err != nil {
		return DownloadMutationOutcome{}, err
	}
	defer m.releaseDownloadOp(episodeID)
	dlDir := m.downloadDir()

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
	if !found || dl.State == model.DownloadRemoved || completedOnly && dl.State != model.DownloadComplete {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{Download: dl, Action: "no_completed_download"}, nil
	}
	allPaths := allDownloadPaths(dlDir, dl)
	cancel := m.activeCancel(episodeID)
	if cancel == nil {
		if _, rmErr := removeFilesStrict(allPaths); rmErr != nil {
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

func removePartialFilesStrict(paths []string) (removedAny bool, firstErr error) {
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removedAny = true
	}
	return removedAny, firstErr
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
	dlDir := m.downloadDir()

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
		return DownloadMutationOutcome{
			Download: dl,
			Action:   action,
			Changed:  false,
		}, nil
	}
	if dl.State == targetState {
		if !removeStaging {
			m.dlStateMu.Unlock()
			return DownloadMutationOutcome{
				Download: dl,
				Action:   "already_" + targetState,
				Changed:  false,
			}, nil
		}
		_, partialPaths := downloadFilePaths(dlDir, dl)
		removedAny, rmErr := removePartialFilesStrict(partialPaths)
		if dl.Bytes != 0 || dl.ETag != "" || dl.Modified != "" {
			dl.Bytes = 0
			dl.ETag = ""
			dl.Modified = ""
			if err := m.store.SavePodcastDownload(dl); err != nil {
				m.dlStateMu.Unlock()
				return DownloadMutationOutcome{}, err
			}
		}
		m.dlStateMu.Unlock()
		if rmErr != nil {
			if removedAny {
				m.emitChanged("downloads")
			}
			return DownloadMutationOutcome{
				Download: dl,
				Action:   "already_" + targetState,
				Changed:  removedAny,
			}, rmErr
		}
		if removedAny {
			m.emitProgress(dl)
			m.emitChanged("downloads")
			return DownloadMutationOutcome{
				Download: dl,
				Action:   targetState,
				Changed:  true,
			}, nil
		}
		return DownloadMutationOutcome{
			Download: dl,
			Action:   "already_" + targetState,
			Changed:  false,
		}, nil
	}
	if targetState == model.DownloadPaused && dl.State != model.DownloadQueued && dl.State != model.DownloadDownloading {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{
			Download: dl,
			Action:   "noop",
			Changed:  false,
		}, nil
	}
	dl.State = targetState
	dl.RetryAt = ""
	dl.BytesPerSecond = 0
	dl.Generation++
	if removeStaging {
		dl.Bytes = 0
		dl.ETag = ""
		dl.Modified = ""
	}
	if err := m.store.SavePodcastDownload(dl); err != nil {
		m.dlStateMu.Unlock()
		return DownloadMutationOutcome{}, err
	}
	cancel := m.activeCancel(episodeID)
	var partialPaths []string
	if removeStaging {
		_, partialPaths = downloadFilePaths(dlDir, dl)
	}
	var rmErr error
	if removeStaging && cancel == nil {
		_, rmErr = removePartialFilesStrict(partialPaths)
	}
	m.dlStateMu.Unlock()

	if cancel != nil {
		cancel()
		if removeStaging {
			_, rmErr = removePartialFilesStrict(partialPaths)
		}
	}
	m.emitProgress(dl)
	m.emitChanged("downloads")
	if rmErr != nil {
		return DownloadMutationOutcome{
			Download: dl,
			Action:   targetState,
			Changed:  true,
		}, rmErr
	}
	return DownloadMutationOutcome{
		Download: dl,
		Action:   targetState,
		Changed:  true,
	}, nil
}

func (m *Manager) activeCancel(episodeID string) context.CancelFunc {
	m.mu.Lock()
	cancel := m.active[episodeID]
	m.mu.Unlock()
	return cancel
}

// DownloadStats summarizes offline download counts and disk usage.
func (m *Manager) DownloadStats() (model.PodcastDownloadStats, error) {
	stats, _, err := m.downloadUsage()
	return stats, err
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
	m.enforceStorageLimitIdle()

	for _, item := range items {
		if m.ctx.Err() != nil {
			return
		}
		if item.Cleanup {
			if item.EpisodeID == activeEp || m.isActive(item.EpisodeID) || m.isSubtitleBusy(item.EpisodeID) {
				continue
			}
			removed, _, _, updated, err := m.removeDownloadIfMatching(item.EpisodeID, item.Generation, "auto_cleanup", nil)
			if err != nil {
				log.Printf("podcast auto-cleanup %s: %v", item.EpisodeID, err)
			} else if removed {
				m.emitProgress(updated)
				m.emitChanged("downloads")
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

// Only persist known summaries. Wrapped HTTP and storage errors may contain
// private URLs, resolved addresses or proxy details.
func publicRefreshError(err error) string {
	for _, known := range []error{
		context.Canceled, context.DeadlineExceeded, ErrRateLimited,
		ErrDirectoryRedirect, ErrDirectoryRequest, ErrDirectoryResponse,
		ErrPublicTarget, ErrInvalidURL, ErrInvalidFeed, ErrLimit, ErrNoPublicFeed,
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
