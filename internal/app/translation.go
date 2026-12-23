package app

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/translate"
)

const (
	translationBatchSize       = 4
	translationWindowBefore    = 2
	translationWindowAfter     = 15
	translationSaveInterval    = 1200 * time.Millisecond
	maxCueTranslationAttempts  = 2
	maxConsecutiveEmptyBatches = 3
)

// PodcastTranslationUpdateEvent streams full or incremental cue translations to the frontend.
type PodcastTranslationUpdateEvent struct {
	Generation uint64            `json:"generation"`
	Revision   uint64            `json:"revision"`
	EpisodeID  string            `json:"episodeId"`
	PackID     string            `json:"packId"`
	Reset      bool              `json:"reset"`
	Entries    map[string]string `json:"entries"`
}

// PodcastTranslationState reports lifecycle and progress of the active subtitle translation job.
type PodcastTranslationState struct {
	Generation      uint64 `json:"generation"`
	Revision        uint64 `json:"revision"`
	EpisodeID       string `json:"episodeId"`
	PackID          string `json:"packId,omitempty"`
	Status          string `json:"status"` // "idle" | "loading" | "translating" | "done" | "model_missing" | "worker_missing" | "failed" | "cancelled"
	TranslatedCount int    `json:"translatedCount"`
	TotalCount      int    `json:"totalCount"`
	Error           string `json:"error,omitempty"`
}

// PodcastTranslationSnapshot returns cached/in-flight translations plus job state.
type PodcastTranslationSnapshot struct {
	Generation uint64                  `json:"generation"`
	EpisodeID  string                  `json:"episodeId"`
	PackID     string                  `json:"packId,omitempty"`
	Entries    map[string]string       `json:"entries"`
	Job        PodcastTranslationState `json:"job"`
}

var (
	EventPodcastTranslationUpdate = mygo.NewEvent[PodcastTranslationUpdateEvent]("podcastTranslationUpdate")
	EventPodcastTranslationState  = mygo.NewEvent[PodcastTranslationState]("podcastTranslationState")
	EventTranslateTaskProgress    = mygo.NewEvent[translate.TaskProgress]("translateTaskProgress")
)

type preparedCue struct {
	cue  model.PodcastTranscriptCue
	key  string
	skip bool
}

type cueSetDigest struct {
	count int
	sum   uint64
	xor   uint64
	mix   uint64
}

func parseHexKey64(hexKey string) uint64 {
	var v uint64
	for i := 0; i < len(hexKey) && i < 16; i++ {
		c := hexKey[i]
		var nibble uint64
		switch {
		case c >= '0' && c <= '9':
			nibble = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			nibble = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			nibble = uint64(c-'A') + 10
		}
		v = (v << 4) | nibble
	}
	return v
}

func (d *cueSetDigest) add(key string) {
	v := parseHexKey64(key)
	d.count++
	d.sum += v
	d.xor ^= v
	d.mix += v*0x9e3779b97f4a7c15 ^ (v >> 32)
}

// A start tracks an in-flight lookup until it either commits its monotonic
// sequence number, is cancelled, or is superseded by a newer valid start.
type translationStart struct {
	episodeID    string
	seq          uint64
	cancelled    bool
	bufferedCues []model.PodcastTranscriptCue
	hasReset     bool
	resetMedia   model.PodcastEpisodeMedia
	resetCues    []model.PodcastTranscriptCue
}

type translationController struct {
	mu                sync.Mutex
	active            bool
	pending           bool
	pendingGen        uint64
	pendingEpisodeID  string
	pendingPackID     string
	pendingIncoming   []model.PodcastTranscriptCue
	pendingCancel     context.CancelFunc
	currentGen        uint64
	nextStartSeq      uint64
	committedStartSeq uint64
	starts            map[*translationStart]struct{}
	jobGen            uint64
	revision          uint64
	episodeID         string
	packID            string
	media             model.PodcastEpisodeMedia
	cues              []preparedCue
	cuesDigest        cueSetDigest
	entries           map[string]string
	attempts          map[string]int
	failedKeys        map[string]bool
	translatableTotal int
	translatedCount   int
	forwardCursor     int
	backfillCursor    int
	lastAnchor        int
	followPosMs       atomic.Int64
	wakeCh            chan struct{}
	doneCh            chan struct{}
	cancel            context.CancelFunc
	state             PodcastTranslationState

	taskActive   bool
	taskRevision uint64
	taskCancel   context.CancelFunc
	taskState    translate.TaskProgress
	removingPack string
	verifying    int
}

func newTranslationController() *translationController {
	return &translationController{
		state: PodcastTranslationState{Status: "idle"},
	}
}

func (c *translationController) activeEpisodeID() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active {
		return c.episodeID
	}
	if c.pending {
		return c.pendingEpisodeID
	}
	return ""
}

func (c *translationController) hasActiveWork() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active || c.pending || c.taskActive
}

func (c *translationController) getState() PodcastTranslationState {
	if c == nil {
		return PodcastTranslationState{Status: "idle"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *translationController) follow(episodeID string, positionMs int64) {
	if c == nil || episodeID == "" {
		return
	}
	if positionMs < 0 {
		positionMs = 0
	}
	c.mu.Lock()
	if !c.active || c.episodeID != episodeID {
		c.mu.Unlock()
		return
	}
	c.followPosMs.Store(positionMs)
	wake := c.wakeCh
	c.mu.Unlock()
	if wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (c *translationController) cancelAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.currentGen++
	for r := range c.starts {
		r.cancelled = true
	}
	c.starts = nil
	jobCancel, pendingCancel, taskCancel := c.cancel, c.pendingCancel, c.taskCancel
	c.cancel = nil
	c.taskCancel = nil
	c.active = false
	c.clearPendingLocked()
	c.mu.Unlock()
	if pendingCancel != nil {
		pendingCancel()
	}
	if jobCancel != nil {
		jobCancel()
	}
	if taskCancel != nil {
		taskCancel()
	}
}

func (s *Service) ensureTranslateManager() *translate.Manager {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.translateMgr == nil {
		s.translateMgr = translate.NewManager()
	}
	return s.translateMgr
}

func (s *Service) ensureTranslation() *translationController {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.translation == nil {
		s.translation = newTranslationController()
	}
	return s.translation
}

func (s *Service) translateConfig() translate.Config {
	st := s.GetSettings()
	transport := netproxy.Transport()
	if s.network != nil && s.network.Transport != nil {
		transport = s.network.Transport
	}
	return translate.Config{
		DataDir:     s.podcastDataDir(),
		ModelMirror: st.TranslationModelMirror,
		UserAgent:   buildinfo.UserAgent(),
		Transport:   transport,
	}
}

func (s *Service) emitTranslationUpdate(ev PodcastTranslationUpdateEvent) {
	if s.translationUpdateHook != nil {
		s.translationUpdateHook(ev)
	}
	if s.ctx.Err() == nil {
		_ = EventPodcastTranslationUpdate.Broadcast(ev)
	}
}

func (s *Service) emitTranslationState(st PodcastTranslationState) {
	if s.translationStateHook != nil {
		s.translationStateHook(st)
	}
	if s.ctx.Err() == nil {
		_ = EventPodcastTranslationState.Broadcast(st)
	}
}

func (s *Service) emitTranslateTask(p translate.TaskProgress) {
	if s.ctx.Err() == nil {
		_ = EventTranslateTaskProgress.Broadcast(p)
	}
}

// ---- Translation Runtime & Models IPC ----

// TranslateDoctor reports native translation worker availability/SIMD backend and model presence.
func (s *Service) TranslateDoctor(ctx context.Context) translate.DoctorReport {
	return s.ensureTranslateManager().Doctor(ctx, s.translateConfig())
}

// TranslateListModels returns metadata and install status for all translation model packs.
func (s *Service) TranslateListModels() ([]translate.ModelInfo, error) {
	return s.ensureTranslateManager().ListModels(s.translateConfig())
}

// TranslateGetTaskProgress returns the latest translation model download task progress.
func (s *Service) TranslateGetTaskProgress() translate.TaskProgress {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	return ctrl.taskState
}

// TranslateInstallModel downloads, decompresses, and dual-verifies packID.
func (s *Service) TranslateInstallModel(packID string) error {
	if !translate.ValidatePackID(packID) {
		return translate.ErrModel
	}
	if !s.beginJob() {
		return context.Canceled
	}
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	if ctrl.taskActive || ctrl.removingPack != "" || ctrl.verifying > 0 {
		ctrl.mu.Unlock()
		s.workers.Done()
		return translate.ErrBusy
	}
	taskCtx, taskCancel := context.WithCancel(s.ctx)
	ctrl.taskRevision++
	initial := translate.TaskProgress{
		TaskID:   ctrl.taskRevision,
		Revision: ctrl.taskRevision,
		Kind:     "model-install",
		PackID:   packID,
		Stage:    "starting",
		Running:  true,
	}
	ctrl.taskActive = true
	ctrl.taskCancel = taskCancel
	ctrl.taskState = initial
	ctrl.mu.Unlock()
	s.powerChanged()
	s.emitTranslateTask(initial)

	defer s.workers.Done()
	emit := func(p translate.TaskProgress) {
		ctrl.mu.Lock()
		ctrl.taskRevision++
		p.Revision = ctrl.taskRevision
		p.TaskID = initial.TaskID
		ctrl.taskState = p
		ctrl.mu.Unlock()
		s.emitTranslateTask(p)
	}

	err := s.ensureTranslateManager().InstallModel(taskCtx, s.translateConfig(), packID, emit)

	ctrl.mu.Lock()
	ctrl.taskRevision++
	final := ctrl.taskState
	final.Revision = ctrl.taskRevision
	final.Running = false
	if err != nil {
		if errors.Is(err, context.Canceled) {
			final.Stage = "cancelled"
			final.Error = ""
		} else {
			final.Stage = "failed"
			final.Error = err.Error()
		}
	} else {
		final.Stage = "done"
		final.Error = ""
	}
	ctrl.taskState = final
	ctrl.taskActive = false
	ctrl.taskCancel = nil
	ctrl.mu.Unlock()

	taskCancel()
	s.powerChanged()
	s.emitTranslateTask(final)
	if err == nil && s.ctx.Err() == nil {
		_ = EventPodcastChanged.Broadcast("translation")
		s.autoResumeTranslationAfterModelInstall(packID)
	}
	return err
}

// autoResumeTranslationAfterModelInstall automatically kicks off translation
// when translation display mode is enabled and the newly installed model pack
// satisfies the needed direction, without hijacking any live translation work.
func (s *Service) autoResumeTranslationAfterModelInstall(installedPackID string) {
	if s.GetSettings().SubtitleTranslationMode == translate.ModeOff {
		return
	}
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	if ctrl.active || ctrl.pending || ctrl.hasAnyLiveStartLocked() {
		ctrl.mu.Unlock()
		return
	}
	s.mu.Lock()
	epID := s.currentEpisodeID
	transient := s.transientEpisode != nil
	radioActive := s.currentUUID != "" || len(s.selected.Candidates) > 0
	s.mu.Unlock()

	dir := ""
	if !transient && epID != "" && !strings.HasPrefix(epID, "ephemeral:") {
		if ctrl.state.EpisodeID == epID && ctrl.state.Status == "model_missing" {
			if ctrl.state.PackID != "" && ctrl.state.PackID != installedPackID {
				ctrl.mu.Unlock()
				return
			}
			dir = ctrl.state.PackID
		}
	} else if !transient && !radioActive && ctrl.state.Status == "model_missing" && ctrl.state.EpisodeID != "" &&
		!strings.HasPrefix(ctrl.state.EpisodeID, "ephemeral:") &&
		(ctrl.state.PackID == "" || ctrl.state.PackID == installedPackID) {
		epID = ctrl.state.EpisodeID
		dir = ctrl.state.PackID
	} else {
		ctrl.mu.Unlock()
		return
	}

	req := ctrl.reserveStartLocked(epID)
	ctrl.mu.Unlock()
	go s.startTranslation(req, -1, dir)
}

// TranslateVerifyModel runs full SHA-256 verification on packID.
func (s *Service) TranslateVerifyModel(ctx context.Context, packID string) error {
	if !translate.ValidatePackID(packID) {
		return translate.ErrModel
	}
	if !s.beginJob() {
		return context.Canceled
	}
	defer s.workers.Done()
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	if ctrl.taskActive || ctrl.removingPack != "" {
		ctrl.mu.Unlock()
		return translate.ErrBusy
	}
	ctrl.verifying++
	ctrl.mu.Unlock()
	defer func() {
		ctrl.mu.Lock()
		ctrl.verifying--
		ctrl.mu.Unlock()
	}()
	return s.ensureTranslateManager().VerifyModel(ctx, s.translateConfig(), packID)
}

// TranslateRemoveModel deletes local files for packID when idle.
func (s *Service) TranslateRemoveModel(packID string) error {
	if !translate.ValidatePackID(packID) {
		return translate.ErrModel
	}
	if !s.beginJob() {
		return context.Canceled
	}
	defer s.workers.Done()
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	if ctrl.taskActive || ctrl.removingPack != "" || ctrl.verifying > 0 ||
		(ctrl.active && ctrl.packID == packID) ||
		(ctrl.pending && ctrl.pendingPackID == packID) {
		ctrl.mu.Unlock()
		return translate.ErrBusy
	}
	ctrl.removingPack = packID
	ctrl.mu.Unlock()

	_, err := s.ensureTranslateManager().RemoveModel(s.translateConfig(), packID)

	ctrl.mu.Lock()
	ctrl.removingPack = ""
	ctrl.mu.Unlock()
	if err == nil && s.ctx.Err() == nil {
		_ = EventPodcastChanged.Broadcast("translation")
	}
	return err
}

// TranslateCancelTask cancels an active translation model download.
func (s *Service) TranslateCancelTask() {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	stop := ctrl.taskCancel
	ctrl.taskCancel = nil
	ctrl.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// ---- Real-time Subtitle Translation IPC ----

// PodcastGetTranslationState returns the current subtitle translation job state.
func (s *Service) PodcastGetTranslationState() PodcastTranslationState {
	return s.ensureTranslation().getState()
}

func (s *Service) resolveTranslationPack(cues []model.PodcastTranscriptCue, directionOverride string) string {
	dir := strings.TrimSpace(directionOverride)
	if dir == "" {
		dir = s.GetSettings().SubtitleTranslationDirection
	}
	if translate.ValidatePackID(dir) {
		return dir
	}
	return translate.DetectDirection(cues, s.GetSettings().SubtitleLanguage)
}

func (s *Service) currentCuesForItem(ep model.PodcastEpisode) []model.PodcastTranscriptCue {
	if inFlight, _, ok := s.ensureSubtitles().getInFlightSnapshot(ep.ID); ok && len(inFlight) > 0 {
		return inFlight
	}
	if res, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), ep); ok && len(res.Cues) > 0 {
		return res.Cues
	}
	return nil
}

func (s *Service) sanitizedMediaForCache(m model.PodcastEpisodeMedia) model.PodcastEpisodeMedia {
	return translate.SanitizeCacheMedia(m, s.originalMediaURL)
}

// PodcastLoadTranslationSnapshot returns persisted or in-flight translations for episodeID.
func (s *Service) PodcastLoadTranslationSnapshot(episodeID, directionOverride string) (PodcastTranslationSnapshot, error) {
	if strings.TrimSpace(episodeID) == "" || strings.HasPrefix(episodeID, "ephemeral:") {
		return PodcastTranslationSnapshot{EpisodeID: episodeID, Entries: map[string]string{}, Job: PodcastTranslationState{Status: "idle"}}, nil
	}
	ep, err := s.lookupAudioEpisodeReadOnly(episodeID)
	if err != nil {
		return PodcastTranslationSnapshot{}, err
	}
	ctrl := s.ensureTranslation()
	cues := s.currentCuesForItem(ep)
	packID := s.resolveTranslationPack(cues, directionOverride)

	ctrl.mu.Lock()
	curGen := ctrl.currentGen
	if ctrl.active && ctrl.episodeID == ep.ID && (packID == "" || ctrl.packID == packID) {
		cp := cloneStringMap(ctrl.entries)
		st := ctrl.state
		activePack := ctrl.packID
		jobGen := ctrl.jobGen
		ctrl.mu.Unlock()
		return PodcastTranslationSnapshot{
			Generation: jobGen,
			EpisodeID:  ep.ID,
			PackID:     activePack,
			Entries:    cp,
			Job:        st,
		}, nil
	}
	st := ctrl.state
	ctrl.mu.Unlock()

	if st.EpisodeID != ep.ID || (packID != "" && st.PackID != "" && st.PackID != packID) {
		st = PodcastTranslationState{Generation: curGen, EpisodeID: ep.ID, PackID: packID, Status: "idle"}
	}
	media := s.sanitizedMediaForCache(ep.Media())
	entries, ok, _ := translate.LoadCache(s.podcastDataDir(), ep.ID, packID, media)
	if !ok || entries == nil {
		entries = map[string]string{}
	}
	return PodcastTranslationSnapshot{
		Generation: curGen,
		EpisodeID:  ep.ID,
		PackID:     packID,
		Entries:    entries,
		Job:        st,
	}, nil
}

// PodcastStartTranslation starts or retargets real-time subtitle translation for
// an eligible podcast episode or local audio item, independent of whether ASR is running.
// Repeated calls for the exact same (episodeID, packID, media, cue digest) coalesce
// idempotently without cancelling or restarting the active loop.
func (s *Service) PodcastStartTranslation(episodeID string, positionMs int64, directionOverride string) (PodcastTranslationState, error) {
	if strings.TrimSpace(episodeID) == "" || strings.HasPrefix(episodeID, "ephemeral:") {
		return PodcastTranslationState{Status: "idle"}, errors.New("radio:translateUnsupportedSource")
	}
	return s.startTranslation(s.reserveTranslationStart(episodeID), positionMs, directionOverride)
}

func (s *Service) reserveTranslationStart(episodeID string) *translationStart {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	req := ctrl.reserveStartLocked(episodeID)
	ctrl.mu.Unlock()
	return req
}

func (c *translationController) reserveStartLocked(episodeID string) *translationStart {
	c.nextStartSeq++
	req := &translationStart{episodeID: episodeID, seq: c.nextStartSeq}
	if c.starts == nil {
		c.starts = make(map[*translationStart]struct{})
	}
	c.starts[req] = struct{}{}
	return req
}

func (c *translationController) isStartLiveLocked(r *translationStart) bool {
	return r != nil && !r.cancelled && r.seq >= c.committedStartSeq
}

// commitStartLocked records seq as the highest accepted start and prunes any
// older superseded lookups so they cannot linger or block future restarts.
func (c *translationController) commitStartLocked(seq uint64) {
	if seq > c.committedStartSeq {
		c.committedStartSeq = seq
	}
	for r := range c.starts {
		if r.seq < c.committedStartSeq {
			r.cancelled = true
			delete(c.starts, r)
		}
	}
}

func (c *translationController) clearPendingLocked() {
	c.pending = false
	c.pendingGen = 0
	c.pendingEpisodeID = ""
	c.pendingPackID = ""
	c.pendingIncoming = nil
	c.pendingCancel = nil
}

func (c *translationController) hasAnyLiveStartLocked() bool {
	for r := range c.starts {
		if c.isStartLiveLocked(r) {
			return true
		}
	}
	return false
}

// scheduleAutoTranslation starts translation for the currently playing episode
// on background cue arrival only when no active, pending, or in-flight lookup
// already exists.
func (s *Service) scheduleAutoTranslation(episodeID string) {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if ctrl.active || ctrl.pending || ctrl.hasAnyLiveStartLocked() {
		return
	}
	s.mu.Lock()
	current := s.currentEpisodeID == episodeID
	s.mu.Unlock()
	if !current {
		return
	}
	req := ctrl.reserveStartLocked(episodeID)
	go s.startTranslation(req, -1, "")
}

// scheduleRestartAfterCancel restarts translation for episodeID with prevPack
// after an in-flight transcript reset cancel, only if neither the translation
// generation nor playback has moved on since the cancellation.
func (s *Service) scheduleRestartAfterCancel(episodeID, prevPack string, cancelGen, sessionBefore uint64) {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if ctrl.currentGen != cancelGen || ctrl.active || ctrl.pending || ctrl.hasAnyLiveStartLocked() {
		return
	}
	s.mu.Lock()
	sameSession := s.sessionID == sessionBefore || s.currentEpisodeID == episodeID
	s.mu.Unlock()
	if !sameSession {
		return
	}
	req := ctrl.reserveStartLocked(episodeID)
	go s.startTranslation(req, -1, prevPack)
}

func (s *Service) startTranslation(req *translationStart, positionMs int64, directionOverride string) (PodcastTranslationState, error) {
	episodeID := req.episodeID
	ctrl := s.ensureTranslation()
	defer func() {
		ctrl.mu.Lock()
		delete(ctrl.starts, req)
		ctrl.mu.Unlock()
	}()
	if !s.beginJob() {
		return PodcastTranslationState{}, context.Canceled
	}
	handedOff := false
	defer func() {
		if !handedOff {
			s.workers.Done()
		}
	}()

	if model.IsLocalAudioID(episodeID) {
		if _, busy := s.isLocalAudioBusy(episodeID); busy {
			return PodcastTranslationState{Status: "idle"}, ErrLocalAudioChanged
		}
	}

	ep, err := s.lookupAudioEpisodeReadOnly(episodeID)
	if err != nil {
		return PodcastTranslationState{}, err
	}
	cues := s.currentCuesForItem(ep)
	packID := s.resolveTranslationPack(cues, directionOverride)
	if !translate.ValidatePackID(packID) {
		packID = translate.PackEnZh
	}

	mgr := s.ensureTranslateManager()
	cfg := s.translateConfig()
	media := s.sanitizedMediaForCache(ep.Media())
	prepared, digest, translatableTotal := prepareCues(cues)

	// Only a non-cancelled lookup newer than any already-committed start can
	// reuse an active job or reserve a generation for cache read and worker probe.
	ctrl.mu.Lock()
	delete(ctrl.starts, req)
	if !ctrl.isStartLiveLocked(req) {
		st := ctrl.state
		ctrl.mu.Unlock()
		return st, nil
	}
	if req.hasReset {
		media = req.resetMedia
		prepared, digest, translatableTotal = prepareCues(req.resetCues)
	}
	if len(req.bufferedCues) > 0 {
		prepared, digest, translatableTotal, _ = mergeIncomingIntoPrepared(prepared, digest, translatableTotal, 0, nil, nil, req.bufferedCues)
	}
	if ctrl.active && ctrl.episodeID == ep.ID && ctrl.packID == packID && ctrl.media == media && ctrl.cuesDigest == digest {
		ctrl.commitStartLocked(req.seq)
		if positionMs >= 0 {
			ctrl.followPosMs.Store(positionMs)
			wake := ctrl.wakeCh
			st := ctrl.state
			ctrl.mu.Unlock()
			if wake != nil {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
			return st, nil
		}
		st := ctrl.state
		ctrl.mu.Unlock()
		return st, nil
	}
	// Reject busy pack BEFORE advancing committedStartSeq so a rejected call
	// cannot supersede another valid in-flight lookup.
	if ctrl.removingPack == packID {
		ctrl.mu.Unlock()
		return PodcastTranslationState{}, translate.ErrBusy
	}
	ctrl.commitStartLocked(req.seq)

	// Snapshot any valid already-translated entries from an active job being
	// replaced (e.g. episode or direction switch) so finished work is preserved.
	var prevSnapEntries map[string]string
	var prevSnapEp, prevSnapPack string
	var prevSnapMedia model.PodcastEpisodeMedia
	if ctrl.active && len(ctrl.entries) > 0 && (ctrl.episodeID != ep.ID || ctrl.packID != packID) {
		prevSnapEntries = cloneStringMap(ctrl.entries)
		prevSnapEp = ctrl.episodeID
		prevSnapPack = ctrl.packID
		prevSnapMedia = ctrl.media
	}

	ctrl.currentGen++
	myGen := ctrl.currentGen
	prepCtx, prepCancel := context.WithCancel(s.ctx)
	oldCancel := ctrl.cancel
	oldPendingCancel := ctrl.pendingCancel
	ctrl.active = false
	ctrl.pending = true
	ctrl.pendingGen = myGen
	ctrl.pendingEpisodeID = ep.ID
	ctrl.pendingPackID = packID
	ctrl.pendingIncoming = nil
	ctrl.pendingCancel = prepCancel
	ctrl.cancel = nil
	ctrl.wakeCh = nil
	ctrl.mu.Unlock()

	defer func() {
		prepCancel()
		ctrl.mu.Lock()
		if ctrl.pending && ctrl.pendingGen == myGen {
			ctrl.clearPendingLocked()
		}
		ctrl.mu.Unlock()
	}()

	if oldPendingCancel != nil {
		oldPendingCancel()
	}
	if oldCancel != nil {
		oldCancel()
	}
	if len(prevSnapEntries) > 0 {
		_ = s.saveTranslationCache(prevSnapEp, prevSnapPack, prevSnapMedia, prevSnapEntries)
	}

	// Load existing cache outside the lock; prune against precomputed cue keys.
	cached, ok, _ := translate.LoadCache(s.podcastDataDir(), ep.ID, packID, media)
	entries := make(map[string]string, len(cached))
	if ok {
		for k, v := range cached {
			if strings.TrimSpace(v) != "" {
				entries[k] = v
			}
		}
	}
	if len(prepared) > 0 {
		validSet := make(map[string]bool, len(prepared))
		for _, pc := range prepared {
			validSet[pc.key] = true
		}
		for k := range entries {
			if !validSet[k] {
				delete(entries, k)
			}
		}
	}
	translatedNow := countPreparedTranslated(prepared, entries)

	// Check model & worker availability before launching worker goroutine.
	var staticStatus, staticErr string
	if s.translateBatchFn == nil {
		if !mgr.ModelPresent(cfg, packID) {
			staticStatus = "model_missing"
			staticErr = translate.ErrModel.Error()
		} else {
			doctorFn := s.translateDoctorFn
			if doctorFn == nil {
				doctorFn = mgr.Doctor
			}
			if doc := doctorFn(prepCtx, cfg); !doc.WorkerOK {
				staticStatus = "worker_missing"
				staticErr = doc.WorkerDetail
			}
		}
	}

	if positionMs < 0 {
		positionMs = ep.PositionMs
	}

	// Re-acquire lock and verify our generation is still current (and prepCtx
	// was not cancelled) before publishing ANY state/update or starting the loop.
	ctrl.mu.Lock()
	if ctrl.currentGen != myGen || prepCtx.Err() != nil {
		st := ctrl.state
		ctrl.mu.Unlock()
		return st, nil
	}
	pendingAdded := ctrl.pendingIncoming
	ctrl.clearPendingLocked()
	if ctrl.removingPack == packID {
		ctrl.mu.Unlock()
		return PodcastTranslationState{}, translate.ErrBusy
	}
	if len(pendingAdded) > 0 {
		prepared, digest, translatableTotal, translatedNow = mergeIncomingIntoPrepared(
			prepared, digest, translatableTotal, translatedNow, entries, cached, pendingAdded,
		)
	}

	ctrl.revision++
	resetRev := ctrl.revision
	resetEv := PodcastTranslationUpdateEvent{
		Generation: myGen,
		Revision:   resetRev,
		EpisodeID:  ep.ID,
		PackID:     packID,
		Reset:      true,
		Entries:    cloneStringMap(entries),
	}

	if staticStatus != "" {
		ctrl.revision++
		st := PodcastTranslationState{
			Generation:      myGen,
			Revision:        ctrl.revision,
			EpisodeID:       ep.ID,
			PackID:          packID,
			Status:          staticStatus,
			TranslatedCount: translatedNow,
			TotalCount:      translatableTotal,
			Error:           staticErr,
		}
		ctrl.state = st
		ctrl.episodeID = ep.ID
		ctrl.packID = packID
		ctrl.mu.Unlock()
		s.emitTranslationUpdate(resetEv)
		s.emitTranslationState(st)
		return st, nil
	}

	if len(prepared) > 0 && translatedNow >= translatableTotal && !s.isSubtitleActive(ep.ID) {
		ctrl.revision++
		doneState := PodcastTranslationState{
			Generation:      myGen,
			Revision:        ctrl.revision,
			EpisodeID:       ep.ID,
			PackID:          packID,
			Status:          "done",
			TranslatedCount: translatedNow,
			TotalCount:      translatableTotal,
		}
		ctrl.state = doneState
		ctrl.episodeID = ep.ID
		ctrl.packID = packID
		ctrl.mu.Unlock()
		s.emitTranslationUpdate(resetEv)
		s.emitTranslationState(doneState)
		return doneState, nil
	}

	jobCtx, jobCancel := context.WithCancel(s.ctx)
	wakeCh := make(chan struct{}, 1)
	doneCh := make(chan struct{})
	ctrl.revision++
	initial := PodcastTranslationState{
		Generation:      myGen,
		Revision:        ctrl.revision,
		EpisodeID:       ep.ID,
		PackID:          packID,
		Status:          "loading",
		TranslatedCount: translatedNow,
		TotalCount:      translatableTotal,
	}

	ctrl.active = true
	ctrl.jobGen = myGen
	ctrl.episodeID = ep.ID
	ctrl.packID = packID
	ctrl.media = media
	ctrl.cues = prepared
	ctrl.cuesDigest = digest
	ctrl.entries = entries
	ctrl.attempts = make(map[string]int)
	ctrl.failedKeys = make(map[string]bool)
	ctrl.translatableTotal = translatableTotal
	ctrl.translatedCount = translatedNow
	ctrl.forwardCursor = 0
	ctrl.backfillCursor = 0
	ctrl.lastAnchor = -1
	ctrl.followPosMs.Store(positionMs)
	ctrl.wakeCh = wakeCh
	ctrl.doneCh = doneCh
	ctrl.cancel = jobCancel
	ctrl.state = initial
	ctrl.mu.Unlock()

	s.powerChanged()
	s.emitTranslationUpdate(resetEv)
	s.emitTranslationState(initial)

	handedOff = true
	go s.runTranslationLoop(jobCtx, jobCancel, myGen, ep.ID, packID, cfg, wakeCh, doneCh)
	return initial, nil
}

// Check the stored media while serialized with cache removal. A move can
// preserve the final batch even when the old path is no longer accessible.
// A deletion or replacement changes the DB before clearing the cache.
func (s *Service) saveTranslationCache(episodeID, packID string, expected model.PodcastEpisodeMedia, entries map[string]string) error {
	if !model.IsLocalAudioID(episodeID) {
		return translate.SaveCache(s.podcastDataDir(), episodeID, packID, expected, entries)
	}
	if s.store == nil {
		return nil
	}
	return translate.SaveCacheIf(s.podcastDataDir(), episodeID, packID, expected, entries, func() bool {
		it, err := s.store.GetLocalAudio(episodeID)
		return err == nil && s.sanitizedMediaForCache(it.Media()) == expected && checkLocalAudioFile(it) != ErrLocalAudioChanged
	})
}

func (s *Service) runTranslationLoop(
	jobCtx context.Context,
	jobCancel context.CancelFunc,
	jobGen uint64,
	episodeID, packID string,
	cfg translate.Config,
	wakeCh chan struct{},
	doneCh chan struct{},
) {
	defer close(doneCh)
	defer s.workers.Done()
	defer jobCancel()

	ctrl := s.ensureTranslation()
	mgr := s.ensureTranslateManager()

	batchFn := s.translateBatchFn
	if batchFn == nil {
		batchFn = func(ctx context.Context, c translate.Config, p string, items []translate.BatchItem) ([]translate.BatchItem, error) {
			return mgr.TranslateBatch(ctx, c, p, items)
		}
	}

	isOwnerLocked := func() bool {
		return ctrl.active && ctrl.currentGen == jobGen && ctrl.jobGen == jobGen && ctrl.wakeCh == wakeCh
	}

	dirty := false
	lastSave := time.Now()
	flushCache := func(force bool) {
		if !dirty {
			return
		}
		if !force && time.Since(lastSave) < translationSaveInterval {
			return
		}
		ctrl.mu.Lock()
		if !isOwnerLocked() {
			ctrl.mu.Unlock()
			return
		}
		snapshot := cloneStringMap(ctrl.entries)
		curMedia := ctrl.media
		ctrl.mu.Unlock()
		if err := s.saveTranslationCache(episodeID, packID, curMedia, snapshot); err == nil {
			dirty = false
			lastSave = time.Now()
		}
	}

	var terminalErr error
	consecutiveEmptyBatches := 0
	for {
		if err := jobCtx.Err(); err != nil {
			terminalErr = err
			break
		}

		ctrl.mu.Lock()
		if !isOwnerLocked() {
			ctrl.mu.Unlock()
			break
		}
		posMs := ctrl.followPosMs.Load()
		batch := nextTranslationBatchLocked(ctrl, posMs, translationBatchSize)
		ctrl.mu.Unlock()

		if len(batch) == 0 {
			flushCache(true)
			if !s.isSubtitleActive(episodeID) {
				break
			}
			// Wait for more incremental ASR cues, seek, or ASR completion.
			timer := time.NewTimer(250 * time.Millisecond)
			select {
			case <-wakeCh:
				timer.Stop()
			case <-timer.C:
			case <-jobCtx.Done():
				timer.Stop()
				terminalErr = jobCtx.Err()
			}
			if terminalErr != nil {
				break
			}
			continue
		}

		out, err := batchFn(jobCtx, cfg, packID, batch)
		if err != nil {
			terminalErr = err
			break
		}

		// Index returned items strictly against requested keys with non-empty text.
		reqKeys := make(map[string]bool, len(batch))
		for _, req := range batch {
			reqKeys[req.Key] = true
		}
		matched := make(map[string]string, len(batch))
		for _, item := range out {
			txt := strings.TrimSpace(item.Text)
			if item.Key != "" && reqKeys[item.Key] && txt != "" {
				matched[item.Key] = txt
			}
		}

		delta := make(map[string]string, len(matched))
		var updateEv PodcastTranslationUpdateEvent
		var st PodcastTranslationState
		var failedBatch bool

		ctrl.mu.Lock()
		if !isOwnerLocked() {
			ctrl.mu.Unlock()
			break
		}
		for _, req := range batch {
			if txt, ok := matched[req.Key]; ok {
				if ctrl.entries[req.Key] == "" {
					ctrl.translatedCount++
				}
				ctrl.entries[req.Key] = txt
				delete(ctrl.attempts, req.Key)
				delete(ctrl.failedKeys, req.Key)
				delta[req.Key] = txt
			} else {
				ctrl.attempts[req.Key]++
				if ctrl.attempts[req.Key] >= maxCueTranslationAttempts {
					ctrl.failedKeys[req.Key] = true
				}
			}
		}
		if len(delta) == 0 {
			consecutiveEmptyBatches++
			if consecutiveEmptyBatches >= maxConsecutiveEmptyBatches {
				failedBatch = true
			}
		} else {
			consecutiveEmptyBatches = 0
			ctrl.revision++
			updateEv = PodcastTranslationUpdateEvent{
				Generation: jobGen,
				Revision:   ctrl.revision,
				EpisodeID:  episodeID,
				PackID:     packID,
				Reset:      false,
				Entries:    delta,
			}
			ctrl.revision++
			ctrl.state.Generation = jobGen
			ctrl.state.Revision = ctrl.revision
			ctrl.state.Status = "translating"
			ctrl.state.TranslatedCount = ctrl.translatedCount
			ctrl.state.TotalCount = ctrl.translatableTotal
			st = ctrl.state
		}
		ctrl.mu.Unlock()

		if failedBatch {
			terminalErr = translate.ErrWorkerFailed
			break
		}
		if len(delta) > 0 {
			dirty = true
			s.emitTranslationUpdate(updateEv)
			s.emitTranslationState(st)
			flushCache(false)
		}
	}

	flushCache(true)

	ctrl.mu.Lock()
	if !isOwnerLocked() {
		ctrl.mu.Unlock()
		s.powerChanged()
		return
	}
	if terminalErr == nil && len(ctrl.failedKeys) > 0 && ctrl.translatedCount == 0 {
		terminalErr = translate.ErrWorkerFailed
	}
	ctrl.revision++
	final := ctrl.state
	final.Generation = jobGen
	final.Revision = ctrl.revision
	final.TranslatedCount = ctrl.translatedCount
	final.TotalCount = ctrl.translatableTotal
	switch {
	case terminalErr == nil:
		final.Status = "done"
		final.Error = ""
	case errors.Is(terminalErr, context.Canceled):
		final.Status = "cancelled"
		final.Error = ""
	case errors.Is(terminalErr, translate.ErrModel):
		final.Status = "model_missing"
		final.Error = terminalErr.Error()
	case errors.Is(terminalErr, translate.ErrWorkerMissing):
		final.Status = "worker_missing"
		final.Error = terminalErr.Error()
	default:
		final.Status = "failed"
		final.Error = terminalErr.Error()
	}
	ctrl.state = final
	ctrl.active = false
	ctrl.episodeID = ""
	ctrl.packID = ""
	ctrl.cues = nil
	ctrl.entries = nil
	ctrl.attempts = nil
	ctrl.failedKeys = nil
	ctrl.wakeCh = nil
	ctrl.cancel = nil
	ctrl.mu.Unlock()

	s.emitTranslationState(final)
	s.powerChanged()
}

// PodcastCancelTranslation cancels the active subtitle translation job,
// preserving any already-translated valid cues in the disk cache.
func (s *Service) PodcastCancelTranslation(episodeID string) {
	s.cancelActiveTranslation(episodeID)
}

func (s *Service) cancelActiveTranslation(episodeID string) chan struct{} {
	return s.cancelTranslationInternal(episodeID, false)
}

func (s *Service) cancelTranslationInternal(episodeID string, discardCache bool) chan struct{} {
	doneCh, _ := s.cancelTranslations(func(id string) bool { return episodeID == "" || id == episodeID }, discardCache)
	return doneCh
}

// A successful playback switch supersedes both the running job and any
// earlier lookup for a different episode. An old announcement cannot cancel
// work for the current session.
func (s *Service) cancelOtherTranslations(sessionID uint64) {
	_, _ = s.cancelTranslations(func(id string) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.sessionID == sessionID && s.currentEpisodeID != id
	}, false)
}

func (s *Service) cancelTranslations(matches func(string) bool, discardCache bool) (chan struct{}, uint64) {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	for r := range ctrl.starts {
		if matches(r.episodeID) {
			r.cancelled = true
			delete(ctrl.starts, r)
		}
	}
	matchesActive := ctrl.active && matches(ctrl.episodeID)
	matchesPending := ctrl.pending && matches(ctrl.pendingEpisodeID)
	if !matchesActive && !matchesPending {
		gen := ctrl.currentGen
		ctrl.mu.Unlock()
		return nil, gen
	}
	ctrl.currentGen++
	cancelGen := ctrl.currentGen
	var pendingCancel context.CancelFunc
	var pendingEp, pendingPack string
	if matchesPending {
		pendingCancel = ctrl.pendingCancel
		pendingEp = ctrl.pendingEpisodeID
		pendingPack = ctrl.pendingPackID
		ctrl.clearPendingLocked()
	}
	if !matchesActive {
		var final PodcastTranslationState
		emitCancelled := matchesPending
		if emitCancelled {
			ctrl.revision++
			final = PodcastTranslationState{
				Generation: ctrl.currentGen,
				Revision:   ctrl.revision,
				EpisodeID:  pendingEp,
				PackID:     pendingPack,
				Status:     "cancelled",
			}
			ctrl.state = final
		}
		ctrl.mu.Unlock()
		if pendingCancel != nil {
			pendingCancel()
		}
		if emitCancelled {
			s.emitTranslationState(final)
			s.powerChanged()
		}
		return nil, cancelGen
	}

	// Preserve already-translated valid entries on normal cancel (not on item removal/invalidation).
	var snapEntries map[string]string
	var snapEp, snapPack string
	var snapMedia model.PodcastEpisodeMedia
	if !discardCache && len(ctrl.entries) > 0 {
		snapEntries = cloneStringMap(ctrl.entries)
		snapEp = ctrl.episodeID
		snapPack = ctrl.packID
		snapMedia = ctrl.media
	}

	cancel := ctrl.cancel
	doneCh := ctrl.doneCh
	ctrl.revision++
	final := ctrl.state
	final.Generation = ctrl.currentGen
	final.Revision = ctrl.revision
	final.Status = "cancelled"
	final.Error = ""
	ctrl.state = final
	ctrl.active = false
	ctrl.episodeID = ""
	ctrl.packID = ""
	ctrl.cues = nil
	ctrl.entries = nil
	ctrl.attempts = nil
	ctrl.failedKeys = nil
	ctrl.wakeCh = nil
	ctrl.cancel = nil
	ctrl.mu.Unlock()

	if pendingCancel != nil {
		pendingCancel()
	}
	if cancel != nil {
		cancel()
	}
	if len(snapEntries) > 0 {
		_ = s.saveTranslationCache(snapEp, snapPack, snapMedia, snapEntries)
	}
	s.emitTranslationState(final)
	s.powerChanged()
	return doneCh, cancelGen
}

func (s *Service) cancelAndWaitTranslation(episodeID string) {
	s.cancelAndWaitTranslationInternal(episodeID, false)
}

func (s *Service) cancelAndWaitTranslationDiscard(episodeID string) {
	s.cancelAndWaitTranslationInternal(episodeID, true)
}

func (s *Service) cancelAndWaitTranslationInternal(episodeID string, discardCache bool) {
	doneCh := s.cancelTranslationInternal(episodeID, discardCache)
	if doneCh == nil {
		return
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-doneCh:
	case <-timer.C:
	}
}

// notifyTranslationCues synchronizes incremental ASR batches or full transcript
// resets (imports, RSS fetches, ASR finalization) across lookup, pending, and
// active translation phases without clobbering user intent or dropping cues.
func (s *Service) notifyTranslationCues(episodeID string, media model.PodcastEpisodeMedia, reset bool, incoming []model.PodcastTranscriptCue) {
	if episodeID == "" || strings.HasPrefix(episodeID, "ephemeral:") {
		return
	}
	ctrl := s.ensureTranslation()
	sanMedia := s.sanitizedMediaForCache(media)

	ctrl.mu.Lock()
	if ctrl.active && ctrl.episodeID == episodeID {
		if reset {
			_, newDigest, _ := prepareCues(incoming)
			if ctrl.media == sanMedia && ctrl.cuesDigest == newDigest {
				// Finalized transcript matches already-merged cues: just wake loop to finish.
				wake := ctrl.wakeCh
				ctrl.mu.Unlock()
				if wake != nil {
					select {
					case wake <- struct{}{}:
					default:
					}
				}
				return
			}
			// Transcript content or media changed (e.g. re-import or same-length replacement):
			// cancel the old generation immediately (discarding stale entries) so any
			// in-flight batch cannot commit stale results, then restart cleanly if
			// neither generation nor playback has moved on.
			prevPack := ctrl.packID
			s.mu.Lock()
			sessionBefore := s.sessionID
			s.mu.Unlock()
			ctrl.mu.Unlock()
			_, cancelGen := s.cancelTranslations(func(id string) bool { return id == episodeID }, true)
			if len(incoming) > 0 && s.GetSettings().SubtitleTranslationMode != translate.ModeOff {
				s.scheduleRestartAfterCancel(episodeID, prevPack, cancelGen, sessionBefore)
			}
			return
		}
		if len(incoming) > 0 {
			appendOrMergePreparedCuesLocked(ctrl, incoming)
			wake := ctrl.wakeCh
			ctrl.mu.Unlock()
			if wake != nil {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
			return
		}
		ctrl.mu.Unlock()
		return
	}

	if ctrl.pending && ctrl.pendingEpisodeID == episodeID {
		if reset {
			prevPack := ctrl.pendingPackID
			s.mu.Lock()
			sessionBefore := s.sessionID
			s.mu.Unlock()
			ctrl.mu.Unlock()
			_, cancelGen := s.cancelTranslations(func(id string) bool { return id == episodeID }, true)
			if len(incoming) > 0 && s.GetSettings().SubtitleTranslationMode != translate.ModeOff {
				s.scheduleRestartAfterCancel(episodeID, prevPack, cancelGen, sessionBefore)
			}
			return
		}
		if len(incoming) > 0 {
			ctrl.pendingIncoming = append(ctrl.pendingIncoming, incoming...)
		}
		ctrl.mu.Unlock()
		return
	}

	matchedLiveStart := false
	for r := range ctrl.starts {
		if ctrl.isStartLiveLocked(r) && r.episodeID == episodeID {
			matchedLiveStart = true
			if reset {
				r.hasReset = true
				r.resetMedia = sanMedia
				r.resetCues = append([]model.PodcastTranscriptCue(nil), incoming...)
				r.bufferedCues = nil
			} else if len(incoming) > 0 {
				r.bufferedCues = append(r.bufferedCues, incoming...)
			}
		}
	}
	ctrl.mu.Unlock()
	if matchedLiveStart {
		return
	}

	// If translation mode is enabled and this is the currently playing item,
	// auto-kick translation when new cues arrive (e.g. ASR started or subtitles imported).
	if len(incoming) > 0 && s.GetSettings().SubtitleTranslationMode != translate.ModeOff {
		s.scheduleAutoTranslation(episodeID)
	}
}

// PodcastExportTranscriptWithModeDialog exports subtitles in "original",
// "bilingual", or "translated" mode without silently dropping untranslated cues.
func (s *Service) PodcastExportTranscriptWithModeDialog(episodeID, mode, directionOverride string) (string, error) {
	ep, err := s.lookupAudioEpisodeReadOnly(episodeID)
	if err != nil {
		return "", err
	}
	cues := s.currentCuesForItem(ep)
	if len(cues) == 0 {
		return "", podcast.ErrSubtitleMissing
	}
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = "original"
	}
	if mode != "original" && mode != "bilingual" && mode != "translated" {
		return "", errors.New("radio:invalidSettings")
	}

	var entries map[string]string
	if mode != "original" {
		snap, err := s.PodcastLoadTranslationSnapshot(ep.ID, directionOverride)
		if err == nil {
			entries = snap.Entries
		}
	}

	suffix := ""
	if mode == "bilingual" {
		suffix = ".bilingual"
	} else if mode == "translated" {
		suffix = ".translated"
	}
	defaultName := sanitizeExportName(ep.Title) + suffix + ".vtt"
	target, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		DefaultPath: defaultName,
		Filters: []mygo.FileFilter{
			{Name: "WebVTT Subtitles (.vtt)", Extensions: []string{"vtt"}},
			{Name: "SubRip Subtitles (.srt)", Extensions: []string{"srt"}},
		},
	})
	if err != nil || target == "" {
		return "", err
	}
	// The save dialog can stay open across a replacement or removal.
	if model.IsLocalAudioID(ep.ID) {
		if err := s.validateLocalCaptionMedia(ep); err != nil {
			return "", err
		}
	}
	if err := podcast.ExportTranscriptWithTranslations(cues, entries, translate.CueKey, mode, target); err != nil {
		return "", err
	}
	return target, nil
}

func prepareCues(cues []model.PodcastTranscriptCue) ([]preparedCue, cueSetDigest, int) {
	out := make([]preparedCue, len(cues))
	var digest cueSetDigest
	total := 0
	for i, c := range cues {
		k := translate.CueKey(c)
		skip := translate.ShouldSkipTranslation(c.Text)
		out[i] = preparedCue{cue: c, key: k, skip: skip}
		digest.add(k)
		if !skip {
			total++
		}
	}
	return out, digest, total
}

func countPreparedTranslated(cues []preparedCue, entries map[string]string) int {
	done := 0
	for _, pc := range cues {
		if !pc.skip && entries[pc.key] != "" {
			done++
		}
	}
	return done
}

func comparePreparedCueTime(a, b model.PodcastTranscriptCue) int {
	if a.StartMs != b.StartMs {
		if a.StartMs < b.StartMs {
			return -1
		}
		return 1
	}
	if a.EndMs != b.EndMs {
		if a.EndMs < b.EndMs {
			return -1
		}
		return 1
	}
	return 0
}

func mergeIncomingIntoPrepared(
	cues []preparedCue,
	digest cueSetDigest,
	total int,
	translated int,
	entries map[string]string,
	cached map[string]string,
	incoming []model.PodcastTranscriptCue,
) ([]preparedCue, cueSetDigest, int, int) {
	if len(incoming) == 0 {
		return cues, digest, total, translated
	}
	tmp := translationController{
		cues:              cues,
		cuesDigest:        digest,
		translatableTotal: total,
		translatedCount:   translated,
		entries:           entries,
	}
	appendOrMergePreparedCuesWithCacheLocked(&tmp, incoming, cached)
	return tmp.cues, tmp.cuesDigest, tmp.translatableTotal, tmp.translatedCount
}

func recordPreparedCueLocked(ctrl *translationController, pc preparedCue, cached map[string]string) {
	ctrl.cuesDigest.add(pc.key)
	if pc.skip {
		return
	}
	ctrl.translatableTotal++
	if ctrl.entries == nil {
		return
	}
	if ctrl.entries[pc.key] == "" && len(cached) > 0 {
		if v := cached[pc.key]; strings.TrimSpace(v) != "" {
			ctrl.entries[pc.key] = v
		}
	}
	if ctrl.entries[pc.key] != "" {
		ctrl.translatedCount++
	}
}

// appendOrMergePreparedCuesLocked incrementally merges incoming ASR cues into
// ctrl.cues without recomputing keys/digests/counts over existing cues.
// Pure in-order tail appends run in O(k) time and amortized O(k) memory.
func appendOrMergePreparedCuesLocked(ctrl *translationController, incoming []model.PodcastTranscriptCue) {
	appendOrMergePreparedCuesWithCacheLocked(ctrl, incoming, nil)
}

func appendOrMergePreparedCuesWithCacheLocked(ctrl *translationController, incoming []model.PodcastTranscriptCue, cached map[string]string) {
	if len(incoming) == 0 {
		return
	}
	n := len(ctrl.cues)

	// O(1) fast path for single in-order append (common live ASR streaming case).
	if len(incoming) == 1 && (n == 0 || comparePreparedCueTime(ctrl.cues[n-1].cue, incoming[0]) < 0) {
		c := incoming[0]
		pc := preparedCue{
			cue:  c,
			key:  translate.CueKey(c),
			skip: translate.ShouldSkipTranslation(c.Text),
		}
		ctrl.cues = append(ctrl.cues, pc)
		recordPreparedCueLocked(ctrl, pc, cached)
		return
	}

	// Prepare ONLY incoming cues (never re-hash existing cues).
	inPrepared := make([]preparedCue, len(incoming))
	sortedIn := true
	for i, c := range incoming {
		if i > 0 && comparePreparedCueTime(incoming[i-1], c) > 0 {
			sortedIn = false
		}
		inPrepared[i] = preparedCue{
			cue:  c,
			key:  translate.CueKey(c),
			skip: translate.ShouldSkipTranslation(c.Text),
		}
	}
	if !sortedIn {
		sort.SliceStable(inPrepared, func(i, j int) bool {
			return comparePreparedCueTime(inPrepared[i].cue, inPrepared[j].cue) < 0
		})
	}

	// Fast path for strictly disjoint tail batch append.
	if n == 0 || comparePreparedCueTime(ctrl.cues[n-1].cue, inPrepared[0].cue) < 0 {
		for i, pc := range inPrepared {
			if i > 0 && comparePreparedCueTime(inPrepared[i-1].cue, pc.cue) == 0 && inPrepared[i-1].cue.Text == pc.cue.Text {
				continue
			}
			ctrl.cues = append(ctrl.cues, pc)
			recordPreparedCueLocked(ctrl, pc, cached)
		}
		return
	}

	// Out-of-order / backfill merge: O(N+k) two-pointer merge reusing existing precomputed keys.
	existing := ctrl.cues
	merged := make([]preparedCue, 0, len(existing)+len(inPrepared))
	firstInsertIdx := -1
	i, j := 0, 0
	isDupAtTail := func(cand preparedCue) bool {
		for back := len(merged) - 1; back >= 0; back-- {
			if comparePreparedCueTime(merged[back].cue, cand.cue) != 0 {
				break
			}
			if merged[back].cue.Text == cand.cue.Text {
				return true
			}
		}
		return false
	}
	recordAdded := func(pc preparedCue) {
		if firstInsertIdx < 0 {
			firstInsertIdx = len(merged)
		}
		merged = append(merged, pc)
		recordPreparedCueLocked(ctrl, pc, cached)
	}
	for i < len(existing) && j < len(inPrepared) {
		if comparePreparedCueTime(existing[i].cue, inPrepared[j].cue) <= 0 {
			merged = append(merged, existing[i])
			i++
		} else {
			if !isDupAtTail(inPrepared[j]) {
				recordAdded(inPrepared[j])
			}
			j++
		}
	}
	for i < len(existing) {
		merged = append(merged, existing[i])
		i++
	}
	for j < len(inPrepared) {
		if !isDupAtTail(inPrepared[j]) {
			recordAdded(inPrepared[j])
		}
		j++
	}
	ctrl.cues = merged
	if firstInsertIdx >= 0 {
		if firstInsertIdx < ctrl.forwardCursor {
			ctrl.forwardCursor = firstInsertIdx
		}
		if firstInsertIdx < ctrl.backfillCursor {
			ctrl.backfillCursor = firstInsertIdx
		}
		ctrl.lastAnchor = -1
	}
}

// nextTranslationBatchLocked selects up to maxItems untranslated cues using
// precomputed keys and cursors so long transcripts remain O(N) total instead of O(N²).
// Priority:
// 1. [anchor, winEnd) around positionMs
// 2. [winStart, anchor)
// 3. forward [max(winEnd, forwardCursor), n)
// 4. backfill [backfillCursor, winStart)
func nextTranslationBatchLocked(ctrl *translationController, positionMs int64, maxItems int) []translate.BatchItem {
	cues := ctrl.cues
	n := len(cues)
	if n == 0 || maxItems <= 0 {
		return nil
	}
	anchor := findPreparedAnchorCueIndex(cues, positionMs)
	if anchor != ctrl.lastAnchor {
		ctrl.lastAnchor = anchor
		ctrl.forwardCursor = min(n, anchor+translationWindowAfter+1)
		ctrl.backfillCursor = 0
	}
	winStart := max(0, anchor-translationWindowBefore)
	winEnd := min(n, anchor+translationWindowAfter+1)

	out := make([]translate.BatchItem, 0, maxItems)
	seen := make(map[string]bool, maxItems)
	isPending := func(pc preparedCue) bool {
		if pc.skip || ctrl.failedKeys[pc.key] || ctrl.entries[pc.key] != "" || seen[pc.key] {
			return false
		}
		return true
	}
	collectRange := func(lo, hi int) {
		for i := lo; i < hi && len(out) < maxItems; i++ {
			pc := cues[i]
			if !isPending(pc) {
				continue
			}
			seen[pc.key] = true
			out = append(out, translate.BatchItem{Key: pc.key, Text: pc.cue.Text})
		}
	}

	collectRange(anchor, winEnd)
	collectRange(winStart, anchor)

	if len(out) < maxItems {
		startFwd := max(winEnd, ctrl.forwardCursor)
		i := startFwd
		addedFwd := 0
		for i < n && len(out) < maxItems {
			pc := cues[i]
			if !isPending(pc) {
				if i == ctrl.forwardCursor {
					ctrl.forwardCursor++
				}
				i++
				continue
			}
			seen[pc.key] = true
			out = append(out, translate.BatchItem{Key: pc.key, Text: pc.cue.Text})
			addedFwd++
			i++
		}
		if addedFwd == 0 && startFwd <= ctrl.forwardCursor {
			ctrl.forwardCursor = n
		}
	}

	if len(out) < maxItems {
		i := ctrl.backfillCursor
		addedBack := 0
		for i < winStart && len(out) < maxItems {
			pc := cues[i]
			if !isPending(pc) {
				if i == ctrl.backfillCursor {
					ctrl.backfillCursor++
				}
				i++
				continue
			}
			seen[pc.key] = true
			out = append(out, translate.BatchItem{Key: pc.key, Text: pc.cue.Text})
			addedBack++
			i++
		}
		if addedBack == 0 {
			ctrl.backfillCursor = winStart
		}
	}

	return out
}

func findPreparedAnchorCueIndex(cues []preparedCue, positionMs int64) int {
	if len(cues) == 0 || positionMs <= 0 {
		return 0
	}
	lo, hi := 0, len(cues)-1
	ans := 0
	for lo <= hi {
		mid := (lo + hi) / 2
		if cues[mid].cue.StartMs <= positionMs {
			ans = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return ans
}

func cloneStringMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// Check the original before serving captions or starting translation. This
// read-only path must never cancel or wait for the calling ASR worker.
func (s *Service) lookupAudioEpisodeReadOnly(id string) (model.PodcastEpisode, error) {
	if model.IsLocalAudioID(id) {
		item, err := s.store.GetLocalAudio(id)
		if err != nil {
			return model.PodcastEpisode{}, err
		}
		if err := checkLocalAudioFile(item); err != nil {
			return model.PodcastEpisode{}, err
		}
		return item.ToPodcastEpisode(), nil
	}
	ep, err := s.store.GetPodcastEpisode(id)
	if err != nil {
		return model.PodcastEpisode{}, err
	}
	return ep.PodcastEpisode, nil
}
