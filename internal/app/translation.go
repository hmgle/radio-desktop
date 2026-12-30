package app

import (
	"context"
	"errors"
	"maps"
	"sort"
	"strconv"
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
	translationBgBatchSize     = 20
	translationWindowBefore    = 2
	translationWindowAfter     = 15
	translationSaveInterval    = 10 * time.Second
	translationSaveCueCount    = 40
	maxCueTranslationAttempts  = 2
	maxConsecutiveEmptyBatches = 3
)

type PodcastTranslationUpdateEvent struct {
	Generation uint64            `json:"generation"`
	Revision   uint64            `json:"revision"`
	EpisodeID  string            `json:"episodeId"`
	PackID     string            `json:"packId"`
	Reset      bool              `json:"reset"`
	Entries    map[string]string `json:"entries"`
}

type PodcastTranslationState struct {
	Generation      uint64 `json:"generation"`
	Revision        uint64 `json:"revision"`
	EpisodeID       string `json:"episodeId"`
	PackID          string `json:"packId,omitempty"`
	Status          string `json:"status"`
	TranslatedCount int    `json:"translatedCount"`
	TotalCount      int    `json:"totalCount"`
	Error           string `json:"error,omitempty"`
}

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
	count         int
	sum, xor, mix uint64
}

func parseHexKey64(hexKey string) uint64 {
	v, _ := strconv.ParseUint(hexKey[:min(len(hexKey), 16)], 16, 64)
	return v
}

func (d *cueSetDigest) add(key string) {
	v := parseHexKey64(key)
	d.count++
	d.sum += v
	d.xor ^= v
	d.mix += v*0x9e3779b97f4a7c15 ^ (v >> 32)
}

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
	jobGen, revision  uint64
	episodeID, packID string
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
	wakeCh, doneCh    chan struct{}
	cancel            context.CancelFunc
	state             PodcastTranslationState

	task         modelTaskRunner[translate.TaskProgress]
	removingPack string
}

func newTranslationController() *translationController {
	return &translationController{state: PodcastTranslationState{Status: "idle"}}
}

func signalWake(ch chan struct{}) {
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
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
	return c.active || c.pending || c.task.active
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
	c.mu.Lock()
	if !c.active || c.episodeID != episodeID {
		c.mu.Unlock()
		return
	}
	c.followPosMs.Store(max(int64(0), positionMs))
	wake := c.wakeCh
	c.mu.Unlock()
	signalWake(wake)
}

func (c *translationController) clearActiveLocked(final PodcastTranslationState) {
	c.state, c.active, c.episodeID, c.packID = final, false, "", ""
	c.cues, c.entries, c.attempts, c.failedKeys, c.wakeCh, c.cancel = nil, nil, nil, nil, nil, nil
}

func (c *translationController) clearPendingLocked() {
	c.pending, c.pendingGen, c.pendingEpisodeID, c.pendingPackID, c.pendingIncoming, c.pendingCancel = false, 0, "", "", nil, nil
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
	jobCancel, pendingCancel, taskCancel := c.cancel, c.pendingCancel, c.task.cancel
	c.cancel, c.task.cancel, c.active = nil, nil, false
	c.clearPendingLocked()
	c.mu.Unlock()
	for _, fn := range []context.CancelFunc{pendingCancel, jobCancel, taskCancel} {
		if fn != nil {
			fn()
		}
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
	if s.translation != nil {
		return s.translation
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.translation == nil {
		s.translation = newTranslationController()
	}
	return s.translation
}

func (s *Service) translateConfig() translate.Config {
	st := s.GetSettings()
	tr := netproxy.Transport()
	if s.network != nil && s.network.Transport != nil {
		tr = s.network.Transport
	}
	return translate.Config{DataDir: s.podcastDataDir(), ModelMirror: st.TranslationModelMirror, UserAgent: buildinfo.UserAgent(), Transport: tr}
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

func (s *Service) TranslateDoctor(ctx context.Context) translate.DoctorReport {
	return s.ensureTranslateManager().Doctor(ctx, s.translateConfig())
}
func (s *Service) TranslateListModels() ([]translate.ModelInfo, error) {
	return s.ensureTranslateManager().ListModels(s.translateConfig())
}
func (s *Service) TranslateGetTaskProgress() translate.TaskProgress {
	ctrl := s.ensureTranslation()
	p, _, _ := ctrl.task.snapshot(&ctrl.mu, false)
	return p
}
func (s *Service) TranslateCancelTask() {
	ctrl := s.ensureTranslation()
	ctrl.task.snapshot(&ctrl.mu, true)
}

func (s *Service) TranslateInstallModel(packID string) error {
	if !translate.ValidatePackID(packID) {
		return translate.ErrModel
	}
	ctrl := s.ensureTranslation()
	hooks := modelTaskHooks[translate.TaskProgress]{
		makeInitial: func(id uint64) translate.TaskProgress {
			return translate.TaskProgress{TaskID: id, Revision: id, Kind: "model-install", PackID: packID, Stage: "starting", Running: true}
		},
		stamp: func(p *translate.TaskProgress, taskID, rev uint64) { p.TaskID, p.Revision = taskID, rev },
		finalize: func(p *translate.TaskProgress, rev uint64, err error) {
			p.Revision, p.Running = rev, false
			p.Stage, p.Error = taskFinalStage(err)
		},
		emit: s.emitTranslateTask,
	}
	_, err := ctrl.task.run(s, &ctrl.mu, func() error {
		if ctrl.task.active || ctrl.removingPack != "" || ctrl.task.verifying > 0 {
			return translate.ErrBusy
		}
		return nil
	}, hooks, func(ctx context.Context, emit func(translate.TaskProgress)) error {
		return s.ensureTranslateManager().InstallModel(ctx, s.translateConfig(), packID, emit)
	}, false, func(err error) {
		if err == nil && s.ctx.Err() == nil {
			_ = EventPodcastChanged.Broadcast("translation")
			s.autoResumeTranslationAfterModelInstall(packID)
		}
	})
	return err
}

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
	epID, transient, radioActive := s.currentEpisodeID, s.transientEpisode != nil, s.currentUUID != "" || len(s.selected.Candidates) > 0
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
		!strings.HasPrefix(ctrl.state.EpisodeID, "ephemeral:") && (ctrl.state.PackID == "" || ctrl.state.PackID == installedPackID) {
		epID, dir = ctrl.state.EpisodeID, ctrl.state.PackID
	} else {
		ctrl.mu.Unlock()
		return
	}
	req := ctrl.reserveStartLocked(epID)
	ctrl.mu.Unlock()
	go s.startTranslation(req, -1, dir)
}

func (s *Service) TranslateVerifyModel(ctx context.Context, packID string) error {
	if !translate.ValidatePackID(packID) {
		return translate.ErrModel
	}
	ctrl := s.ensureTranslation()
	return ctrl.task.verify(s, &ctrl.mu, func() bool { return ctrl.removingPack != "" }, translate.ErrBusy, func() error {
		return s.ensureTranslateManager().VerifyModel(ctx, s.translateConfig(), packID)
	})
}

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
	if ctrl.task.active || ctrl.removingPack != "" || ctrl.task.verifying > 0 ||
		(ctrl.active && ctrl.packID == packID) || (ctrl.pending && ctrl.pendingPackID == packID) {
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

func (s *Service) PodcastLoadTranslationSnapshot(episodeID, directionOverride string) (PodcastTranslationSnapshot, error) {
	if strings.TrimSpace(episodeID) == "" || strings.HasPrefix(episodeID, "ephemeral:") {
		return PodcastTranslationSnapshot{EpisodeID: episodeID, Entries: map[string]string{}, Job: PodcastTranslationState{Status: "idle"}}, nil
	}
	ep, err := s.lookupAudioEpisodeReadOnly(episodeID)
	if err != nil {
		return PodcastTranslationSnapshot{}, err
	}
	ctrl := s.ensureTranslation()
	packID := s.resolveTranslationPack(s.currentCuesForItem(ep), directionOverride)

	ctrl.mu.Lock()
	curGen := ctrl.currentGen
	if ctrl.active && ctrl.episodeID == ep.ID && (packID == "" || ctrl.packID == packID) {
		snap := PodcastTranslationSnapshot{Generation: ctrl.jobGen, EpisodeID: ep.ID, PackID: ctrl.packID, Entries: maps.Clone(ctrl.entries), Job: ctrl.state}
		ctrl.mu.Unlock()
		return snap, nil
	}
	st := ctrl.state
	ctrl.mu.Unlock()

	if st.EpisodeID != ep.ID || (packID != "" && st.PackID != "" && st.PackID != packID) {
		st = PodcastTranslationState{Generation: curGen, EpisodeID: ep.ID, PackID: packID, Status: "idle"}
	}
	entries, ok, _ := translate.LoadCache(s.podcastDataDir(), ep.ID, packID, s.sanitizedMediaForCache(ep.Media()))
	if !ok || entries == nil {
		entries = map[string]string{}
	}
	return PodcastTranslationSnapshot{Generation: curGen, EpisodeID: ep.ID, PackID: packID, Entries: entries, Job: st}, nil
}

func (s *Service) reserveTranslationStart(episodeID string) *translationStart {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	return ctrl.reserveStartLocked(episodeID)
}

func (s *Service) PodcastStartTranslation(episodeID string, positionMs int64, directionOverride string) (PodcastTranslationState, error) {
	if strings.TrimSpace(episodeID) == "" || strings.HasPrefix(episodeID, "ephemeral:") {
		return PodcastTranslationState{Status: "idle"}, errors.New("radio:translateUnsupportedSource")
	}
	return s.startTranslation(s.reserveTranslationStart(episodeID), positionMs, directionOverride)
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

func (c *translationController) commitStartLocked(seq uint64) {
	c.committedStartSeq = max(c.committedStartSeq, seq)
	for r := range c.starts {
		if r.seq < c.committedStartSeq {
			r.cancelled = true
			delete(c.starts, r)
		}
	}
}

func (c *translationController) hasAnyLiveStartLocked() bool {
	for r := range c.starts {
		if c.isStartLiveLocked(r) {
			return true
		}
	}
	return false
}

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
	if current {
		go s.startTranslation(ctrl.reserveStartLocked(episodeID), -1, "")
	}
}

func (s *Service) scheduleRestartAfterCancel(episodeID, prevPack string, cancelGen, sessionBefore uint64) {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if ctrl.currentGen != cancelGen || ctrl.active || ctrl.pending || ctrl.hasAnyLiveStartLocked() {
		return
	}
	s.mu.Lock()
	same := s.sessionID == sessionBefore || s.currentEpisodeID == episodeID
	s.mu.Unlock()
	if same {
		go s.startTranslation(ctrl.reserveStartLocked(episodeID), -1, prevPack)
	}
}

func (s *Service) startTranslation(req *translationStart, positionMs int64, directionOverride string) (PodcastTranslationState, error) {
	episodeID, ctrl := req.episodeID, s.ensureTranslation()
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
	mgr, cfg, media := s.ensureTranslateManager(), s.translateConfig(), s.sanitizedMediaForCache(ep.Media())
	prepared, digest, translatableTotal := prepareCues(cues)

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
		st := ctrl.state
		var wake chan struct{}
		if positionMs >= 0 {
			ctrl.followPosMs.Store(positionMs)
			wake = ctrl.wakeCh
		}
		ctrl.mu.Unlock()
		signalWake(wake)
		return st, nil
	}
	if ctrl.removingPack == packID {
		ctrl.mu.Unlock()
		return PodcastTranslationState{}, translate.ErrBusy
	}
	ctrl.commitStartLocked(req.seq)

	var prevEntries map[string]string
	var prevEp, prevPack string
	var prevMedia model.PodcastEpisodeMedia
	if ctrl.active && len(ctrl.entries) > 0 && (ctrl.episodeID != ep.ID || ctrl.packID != packID) {
		prevEntries, prevEp, prevPack, prevMedia = maps.Clone(ctrl.entries), ctrl.episodeID, ctrl.packID, ctrl.media
	}

	ctrl.currentGen++
	myGen := ctrl.currentGen
	prepCtx, prepCancel := context.WithCancel(s.ctx)
	oldCancel, oldPendingCancel := ctrl.cancel, ctrl.pendingCancel
	ctrl.active, ctrl.pending, ctrl.pendingGen = false, true, myGen
	ctrl.pendingEpisodeID, ctrl.pendingPackID, ctrl.pendingIncoming, ctrl.pendingCancel = ep.ID, packID, nil, prepCancel
	ctrl.cancel, ctrl.wakeCh = nil, nil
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
	if len(prevEntries) > 0 {
		_ = s.saveTranslationCache(prevEp, prevPack, prevMedia, prevEntries)
	}

	cached, ok, _ := translate.LoadCache(s.podcastDataDir(), ep.ID, packID, media)
	entries := make(map[string]string, len(cached))
	if ok {
		validSet := make(map[string]bool, len(prepared))
		for _, pc := range prepared {
			validSet[pc.key] = true
		}
		for k, v := range cached {
			if strings.TrimSpace(v) != "" && (len(prepared) == 0 || validSet[k]) {
				entries[k] = v
			}
		}
	}
	translatedNow := countPreparedTranslated(prepared, entries)

	var staticStatus, staticErr string
	if s.translateBatchFn == nil {
		if !mgr.ModelPresent(cfg, packID) {
			staticStatus, staticErr = "model_missing", translate.ErrModel.Error()
		} else {
			doctorFn := s.translateDoctorFn
			if doctorFn == nil {
				doctorFn = mgr.Doctor
			}
			if doc := doctorFn(prepCtx, cfg); !doc.WorkerOK {
				staticStatus, staticErr = "worker_missing", doc.WorkerDetail
			}
		}
	}
	if positionMs < 0 {
		positionMs = ep.PositionMs
	}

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
	resetEv := PodcastTranslationUpdateEvent{Generation: myGen, Revision: ctrl.revision, EpisodeID: ep.ID, PackID: packID, Reset: true, Entries: maps.Clone(entries)}

	if staticStatus != "" || (len(prepared) > 0 && translatedNow >= translatableTotal && !s.isSubtitleActive(ep.ID)) {
		if staticStatus == "" {
			staticStatus = "done"
		}
		ctrl.revision++
		st := PodcastTranslationState{Generation: myGen, Revision: ctrl.revision, EpisodeID: ep.ID, PackID: packID, Status: staticStatus, TranslatedCount: translatedNow, TotalCount: translatableTotal, Error: staticErr}
		ctrl.state, ctrl.episodeID, ctrl.packID = st, ep.ID, packID
		ctrl.mu.Unlock()
		s.emitTranslationUpdate(resetEv)
		s.emitTranslationState(st)
		return st, nil
	}

	jobCtx, jobCancel := context.WithCancel(s.ctx)
	wakeCh, doneCh := make(chan struct{}, 1), make(chan struct{})
	ctrl.revision++
	initial := PodcastTranslationState{Generation: myGen, Revision: ctrl.revision, EpisodeID: ep.ID, PackID: packID, Status: "loading", TranslatedCount: translatedNow, TotalCount: translatableTotal}

	ctrl.active, ctrl.jobGen, ctrl.episodeID, ctrl.packID, ctrl.media = true, myGen, ep.ID, packID, media
	ctrl.cues, ctrl.cuesDigest, ctrl.entries = prepared, digest, entries
	ctrl.attempts, ctrl.failedKeys = make(map[string]int), make(map[string]bool)
	ctrl.translatableTotal, ctrl.translatedCount = translatableTotal, translatedNow
	ctrl.forwardCursor, ctrl.backfillCursor, ctrl.lastAnchor = 0, 0, -1
	ctrl.followPosMs.Store(positionMs)
	ctrl.wakeCh, ctrl.doneCh, ctrl.cancel, ctrl.state = wakeCh, doneCh, jobCancel, initial
	ctrl.mu.Unlock()

	s.powerChanged()
	s.emitTranslationUpdate(resetEv)
	s.emitTranslationState(initial)
	handedOff = true
	go s.runTranslationLoop(jobCtx, jobCancel, myGen, ep.ID, packID, cfg, wakeCh, doneCh)
	return initial, nil
}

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
	jobCtx context.Context, jobCancel context.CancelFunc, jobGen uint64,
	episodeID, packID string, cfg translate.Config, wakeCh, doneCh chan struct{},
) {
	defer close(doneCh)
	defer s.workers.Done()
	defer jobCancel()

	ctrl, mgr := s.ensureTranslation(), s.ensureTranslateManager()
	batchFn := s.translateBatchFn
	if batchFn == nil {
		batchFn = mgr.TranslateBatch
	}
	isOwnerLocked := func() bool {
		return ctrl.active && ctrl.currentGen == jobGen && ctrl.jobGen == jobGen && ctrl.wakeCh == wakeCh
	}

	dirtyCues, lastSave := 0, time.Now()
	flushCache := func(force bool) {
		if dirtyCues == 0 || (!force && dirtyCues < translationSaveCueCount && time.Since(lastSave) < translationSaveInterval) {
			return
		}
		ctrl.mu.Lock()
		if !isOwnerLocked() {
			ctrl.mu.Unlock()
			return
		}
		snapshot, curMedia := maps.Clone(ctrl.entries), ctrl.media
		ctrl.mu.Unlock()
		if s.saveTranslationCache(episodeID, packID, curMedia, snapshot) == nil {
			dirtyCues, lastSave = 0, time.Now()
		}
	}

	var terminalErr error
	consecutiveEmpty := 0
	for {
		if terminalErr = jobCtx.Err(); terminalErr != nil {
			break
		}
		ctrl.mu.Lock()
		if !isOwnerLocked() {
			ctrl.mu.Unlock()
			break
		}
		batch := nextTranslationBatchLocked(ctrl, ctrl.followPosMs.Load(), translationBatchSize, translationBgBatchSize)
		ctrl.mu.Unlock()

		if len(batch) == 0 {
			flushCache(true)
			if !s.isSubtitleActive(episodeID) {
				break
			}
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
		reqKeys := make(map[string]bool, len(batch))
		for _, req := range batch {
			reqKeys[req.Key] = true
		}
		matched := make(map[string]string, len(batch))
		for _, item := range out {
			if txt := strings.TrimSpace(item.Text); item.Key != "" && reqKeys[item.Key] && txt != "" {
				matched[item.Key] = txt
			}
		}

		delta := make(map[string]string, len(matched))
		var updateEv PodcastTranslationUpdateEvent
		var st PodcastTranslationState
		failedBatch := false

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
			} else if ctrl.attempts[req.Key]++; ctrl.attempts[req.Key] >= maxCueTranslationAttempts {
				ctrl.failedKeys[req.Key] = true
			}
		}
		if len(delta) == 0 {
			consecutiveEmpty++
			failedBatch = consecutiveEmpty >= maxConsecutiveEmptyBatches
		} else {
			consecutiveEmpty = 0
			ctrl.revision++
			updateEv = PodcastTranslationUpdateEvent{Generation: jobGen, Revision: ctrl.revision, EpisodeID: episodeID, PackID: packID, Entries: delta}
			ctrl.revision++
			ctrl.state = PodcastTranslationState{Generation: jobGen, Revision: ctrl.revision, EpisodeID: episodeID, PackID: packID, Status: "translating", TranslatedCount: ctrl.translatedCount, TotalCount: ctrl.translatableTotal}
			st = ctrl.state
		}
		ctrl.mu.Unlock()

		if failedBatch {
			terminalErr = translate.ErrWorkerFailed
			break
		}
		if len(delta) > 0 {
			dirtyCues += len(delta)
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
	final := PodcastTranslationState{Generation: jobGen, Revision: ctrl.revision, EpisodeID: episodeID, PackID: packID, TranslatedCount: ctrl.translatedCount, TotalCount: ctrl.translatableTotal}
	switch {
	case terminalErr == nil:
		final.Status = "done"
	case errors.Is(terminalErr, context.Canceled):
		final.Status = "cancelled"
	case errors.Is(terminalErr, translate.ErrModel):
		final.Status, final.Error = "model_missing", terminalErr.Error()
	case errors.Is(terminalErr, translate.ErrWorkerMissing):
		final.Status, final.Error = "worker_missing", terminalErr.Error()
	default:
		final.Status, final.Error = "failed", terminalErr.Error()
	}
	ctrl.clearActiveLocked(final)
	ctrl.mu.Unlock()

	s.emitTranslationState(final)
	s.powerChanged()
}

func (s *Service) PodcastCancelTranslation(episodeID string) { s.cancelActiveTranslation(episodeID) }
func (s *Service) cancelActiveTranslation(episodeID string) chan struct{} {
	doneCh, _ := s.cancelTranslations(func(id string) bool { return episodeID == "" || id == episodeID }, false)
	return doneCh
}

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
	matchesActive, matchesPending := ctrl.active && matches(ctrl.episodeID), ctrl.pending && matches(ctrl.pendingEpisodeID)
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
		pendingCancel, pendingEp, pendingPack = ctrl.pendingCancel, ctrl.pendingEpisodeID, ctrl.pendingPackID
		ctrl.clearPendingLocked()
	}
	if !matchesActive {
		ctrl.revision++
		final := PodcastTranslationState{Generation: ctrl.currentGen, Revision: ctrl.revision, EpisodeID: pendingEp, PackID: pendingPack, Status: "cancelled"}
		ctrl.state = final
		ctrl.mu.Unlock()
		if pendingCancel != nil {
			pendingCancel()
		}
		s.emitTranslationState(final)
		s.powerChanged()
		return nil, cancelGen
	}

	var snapEntries map[string]string
	var snapEp, snapPack string
	var snapMedia model.PodcastEpisodeMedia
	if !discardCache && len(ctrl.entries) > 0 {
		snapEntries, snapEp, snapPack, snapMedia = maps.Clone(ctrl.entries), ctrl.episodeID, ctrl.packID, ctrl.media
	}
	cancel, doneCh := ctrl.cancel, ctrl.doneCh
	ctrl.revision++
	final := ctrl.state
	final.Generation, final.Revision, final.Status, final.Error = ctrl.currentGen, ctrl.revision, "cancelled", ""
	ctrl.clearActiveLocked(final)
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

func (s *Service) cancelAndWaitTranslation(episodeID string)        { s.cancelAndWaitTranslationInternal(episodeID, false) }
func (s *Service) cancelAndWaitTranslationDiscard(episodeID string) { s.cancelAndWaitTranslationInternal(episodeID, true) }

func (s *Service) cancelAndWaitTranslationInternal(episodeID string, discardCache bool) {
	doneCh, _ := s.cancelTranslations(func(id string) bool { return episodeID == "" || id == episodeID }, discardCache)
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

func (s *Service) notifyTranslationCues(episodeID string, media model.PodcastEpisodeMedia, reset bool, incoming []model.PodcastTranscriptCue) {
	if episodeID == "" || strings.HasPrefix(episodeID, "ephemeral:") {
		return
	}
	ctrl, sanMedia := s.ensureTranslation(), s.sanitizedMediaForCache(media)
	ctrl.mu.Lock()
	cancelAndMaybeRestart := func(prevPack string) {
		s.mu.Lock()
		sessionBefore := s.sessionID
		s.mu.Unlock()
		ctrl.mu.Unlock()
		_, cancelGen := s.cancelTranslations(func(id string) bool { return id == episodeID }, true)
		if len(incoming) > 0 && s.GetSettings().SubtitleTranslationMode != translate.ModeOff {
			s.scheduleRestartAfterCancel(episodeID, prevPack, cancelGen, sessionBefore)
		}
	}
	if ctrl.active && ctrl.episodeID == episodeID {
		if reset {
			_, newDigest, _ := prepareCues(incoming)
			if ctrl.media == sanMedia && ctrl.cuesDigest == newDigest {
				wake := ctrl.wakeCh
				ctrl.mu.Unlock()
				signalWake(wake)
				return
			}
			cancelAndMaybeRestart(ctrl.packID)
			return
		}
		if len(incoming) > 0 {
			appendOrMergePreparedCuesWithCacheLocked(ctrl, incoming, nil)
			wake := ctrl.wakeCh
			ctrl.mu.Unlock()
			signalWake(wake)
			return
		}
		ctrl.mu.Unlock()
		return
	}
	if ctrl.pending && ctrl.pendingEpisodeID == episodeID {
		if reset {
			cancelAndMaybeRestart(ctrl.pendingPackID)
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
				r.hasReset, r.resetMedia, r.resetCues, r.bufferedCues = true, sanMedia, append([]model.PodcastTranscriptCue(nil), incoming...), nil
			} else if len(incoming) > 0 {
				r.bufferedCues = append(r.bufferedCues, incoming...)
			}
		}
	}
	ctrl.mu.Unlock()
	if !matchedLiveStart && len(incoming) > 0 && s.GetSettings().SubtitleTranslationMode != translate.ModeOff {
		s.scheduleAutoTranslation(episodeID)
	}
}

func (s *Service) PodcastExportTranscriptWithModeDialog(episodeID, mode, directionOverride string) (string, error) {
	ep, err := s.lookupAudioEpisodeReadOnly(episodeID)
	if err != nil {
		return "", err
	}
	cues := s.currentCuesForItem(ep)
	if len(cues) == 0 {
		return "", podcast.ErrSubtitleMissing
	}
	if mode = strings.TrimSpace(mode); mode == "" {
		mode = "original"
	}
	if mode != "original" && mode != "bilingual" && mode != "translated" {
		return "", errors.New("radio:invalidSettings")
	}
	var entries map[string]string
	suffix := ""
	if mode != "original" {
		suffix = "." + mode
		if snap, err := s.PodcastLoadTranslationSnapshot(ep.ID, directionOverride); err == nil {
			entries = snap.Entries
		}
	}
	target, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		DefaultPath: sanitizeExportName(ep.Title) + suffix + ".vtt",
		Filters: []mygo.FileFilter{
			{Name: "WebVTT Subtitles (.vtt)", Extensions: []string{"vtt"}},
			{Name: "SubRip Subtitles (.srt)", Extensions: []string{"srt"}},
		},
	})
	if err != nil || target == "" {
		return "", err
	}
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
		k, skip := translate.CueKey(c), translate.ShouldSkipTranslation(c.Text)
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
	if a.EndMs < b.EndMs {
		return -1
	}
	if a.EndMs > b.EndMs {
		return 1
	}
	return 0
}

func mergeIncomingIntoPrepared(
	cues []preparedCue, digest cueSetDigest, total, translated int,
	entries, cached map[string]string, incoming []model.PodcastTranscriptCue,
) ([]preparedCue, cueSetDigest, int, int) {
	if len(incoming) == 0 {
		return cues, digest, total, translated
	}
	tmp := translationController{cues: cues, cuesDigest: digest, translatableTotal: total, translatedCount: translated, entries: entries}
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

func appendOrMergePreparedCuesWithCacheLocked(ctrl *translationController, incoming []model.PodcastTranscriptCue, cached map[string]string) {
	if len(incoming) == 0 {
		return
	}
	n := len(ctrl.cues)
	inPrepared := make([]preparedCue, len(incoming))
	sortedIn := true
	for i, c := range incoming {
		if i > 0 && comparePreparedCueTime(incoming[i-1], c) > 0 {
			sortedIn = false
		}
		inPrepared[i] = preparedCue{cue: c, key: translate.CueKey(c), skip: translate.ShouldSkipTranslation(c.Text)}
	}
	if !sortedIn {
		sort.SliceStable(inPrepared, func(i, j int) bool { return comparePreparedCueTime(inPrepared[i].cue, inPrepared[j].cue) < 0 })
	}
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

	type cueSig struct {
		startMs, endMs int64
		text           string
	}
	existingRaw := make([]model.PodcastTranscriptCue, n)
	keyMap := make(map[string]preparedCue, n+len(inPrepared))
	seenSig := make(map[cueSig]bool, n)
	existingKeys := make(map[string]int, n)
	for i, pc := range ctrl.cues {
		existingRaw[i] = pc.cue
		keyMap[pc.key] = pc
		existingKeys[pc.key]++
		seenSig[cueSig{pc.cue.StartMs, pc.cue.EndMs, pc.cue.Text}] = true
	}
	inRaw := make([]model.PodcastTranscriptCue, 0, len(inPrepared))
	for _, pc := range inPrepared {
		sig := cueSig{pc.cue.StartMs, pc.cue.EndMs, pc.cue.Text}
		if seenSig[sig] {
			continue
		}
		seenSig[sig] = true
		inRaw = append(inRaw, pc.cue)
		if _, ok := keyMap[pc.key]; !ok {
			keyMap[pc.key] = pc
		}
	}
	if len(inRaw) == 0 {
		return
	}
	mergedRaw := podcast.MergeSortedCues(existingRaw, inRaw)
	merged := make([]preparedCue, len(mergedRaw))
	firstInsertIdx := -1
	for i, c := range mergedRaw {
		k := translate.CueKey(c)
		pc, ok := keyMap[k]
		if !ok {
			pc = preparedCue{cue: c, key: k, skip: translate.ShouldSkipTranslation(c.Text)}
		}
		merged[i] = pc
		if existingKeys[k] > 0 {
			existingKeys[k]--
		} else {
			if firstInsertIdx < 0 {
				firstInsertIdx = i
			}
			recordPreparedCueLocked(ctrl, pc, cached)
		}
	}
	ctrl.cues = merged
	if firstInsertIdx >= 0 {
		ctrl.forwardCursor = min(ctrl.forwardCursor, firstInsertIdx)
		ctrl.backfillCursor = min(ctrl.backfillCursor, firstInsertIdx)
		ctrl.lastAnchor = -1
	}
}

func nextTranslationBatchLocked(ctrl *translationController, positionMs int64, nearMax, bgMax int) []translate.BatchItem {
	cues, n := ctrl.cues, len(ctrl.cues)
	if n == 0 || nearMax <= 0 {
		return nil
	}
	anchor := findPreparedAnchorCueIndex(cues, positionMs)
	winStart, winEnd := max(0, anchor-translationWindowBefore), min(n, anchor+translationWindowAfter+1)
	if anchor != ctrl.lastAnchor {
		ctrl.lastAnchor = anchor
		ctrl.forwardCursor = min(ctrl.forwardCursor, winEnd)
	}

	out := make([]translate.BatchItem, 0, nearMax)
	seen := make(map[string]bool, nearMax)
	isPending := func(pc preparedCue) bool {
		return !pc.skip && !ctrl.failedKeys[pc.key] && ctrl.entries[pc.key] == "" && !seen[pc.key]
	}
	collect := func(lo, hi, limit int, cursor *int) {
		added := 0
		for i := lo; i < hi && len(out) < limit; i++ {
			if pc := cues[i]; !isPending(pc) {
				if cursor != nil && i == *cursor {
					*cursor++
				}
				continue
			} else {
				seen[pc.key] = true
				out = append(out, translate.BatchItem{Key: pc.key, Text: pc.cue.Text})
				added++
			}
		}
		if cursor != nil && added == 0 && lo <= *cursor && *cursor < hi {
			*cursor = hi
		}
	}

	collect(anchor, winEnd, nearMax, nil)
	collect(winStart, anchor, nearMax, nil)
	limit := nearMax
	if len(out) == 0 && bgMax > nearMax {
		limit = bgMax
	}
	if len(out) < limit {
		collect(max(winEnd, ctrl.forwardCursor), n, limit, &ctrl.forwardCursor)
	}
	if len(out) < limit {
		collect(ctrl.backfillCursor, winStart, limit, &ctrl.backfillCursor)
	}
	return out
}

func findPreparedAnchorCueIndex(cues []preparedCue, positionMs int64) int {
	if len(cues) == 0 || positionMs <= 0 {
		return 0
	}
	lo, hi, ans := 0, len(cues)-1, 0
	for lo <= hi {
		if mid := (lo + hi) / 2; cues[mid].cue.StartMs <= positionMs {
			ans, lo = mid, mid+1
		} else {
			hi = mid - 1
		}
	}
	return ans
}

func cloneStringMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return maps.Clone(m)
}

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
	return ep.PodcastEpisode, err
}
