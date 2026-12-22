package app

import (
	"context"
	"errors"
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
	translationBatchSize    = 4
	translationWindowBefore = 2
	translationWindowAfter  = 15
	translationSaveInterval = 1200 * time.Millisecond
)

// PodcastTranslationUpdateEvent streams full or incremental cue translations to the frontend.
type PodcastTranslationUpdateEvent struct {
	EpisodeID string            `json:"episodeId"`
	PackID    string            `json:"packId"`
	Reset     bool              `json:"reset"`
	Entries   map[string]string `json:"entries"`
}

// PodcastTranslationState reports lifecycle and progress of the active subtitle translation job.
type PodcastTranslationState struct {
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
	EpisodeID string                  `json:"episodeId"`
	PackID    string                  `json:"packId,omitempty"`
	Entries   map[string]string       `json:"entries"`
	Job       PodcastTranslationState `json:"job"`
}

var (
	EventPodcastTranslationUpdate = mygo.NewEvent[PodcastTranslationUpdateEvent]("podcastTranslationUpdate")
	EventPodcastTranslationState  = mygo.NewEvent[PodcastTranslationState]("podcastTranslationState")
	EventTranslateTaskProgress    = mygo.NewEvent[translate.TaskProgress]("translateTaskProgress")
)

type translationController struct {
	mu           sync.Mutex
	active       bool
	revision     uint64
	episodeID    string
	packID       string
	media        model.PodcastEpisodeMedia
	cues         []model.PodcastTranscriptCue
	entries      map[string]string
	followPosMs  atomic.Int64
	wakeCh       chan struct{}
	cancel       context.CancelFunc
	state        PodcastTranslationState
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
	if !c.active {
		return ""
	}
	return c.episodeID
}

func (c *translationController) hasActiveWork() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active || c.taskActive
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
	jobCancel, taskCancel := c.cancel, c.taskCancel
	c.cancel = nil
	c.taskCancel = nil
	c.mu.Unlock()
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
	}
	return err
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
	if ctrl.taskActive || ctrl.removingPack != "" || ctrl.verifying > 0 || (ctrl.active && ctrl.packID == packID) {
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
	ep, err := s.lookupAudioEpisode(episodeID)
	if err != nil {
		return PodcastTranslationSnapshot{}, err
	}
	ctrl := s.ensureTranslation()
	cues := s.currentCuesForItem(ep)
	packID := s.resolveTranslationPack(cues, directionOverride)

	ctrl.mu.Lock()
	if ctrl.active && ctrl.episodeID == ep.ID && (packID == "" || ctrl.packID == packID) {
		cp := make(map[string]string, len(ctrl.entries))
		for k, v := range ctrl.entries {
			cp[k] = v
		}
		st := ctrl.state
		activePack := ctrl.packID
		ctrl.mu.Unlock()
		return PodcastTranslationSnapshot{
			EpisodeID: ep.ID,
			PackID:    activePack,
			Entries:   cp,
			Job:       st,
		}, nil
	}
	st := ctrl.state
	ctrl.mu.Unlock()

	if st.EpisodeID != ep.ID {
		st = PodcastTranslationState{EpisodeID: ep.ID, PackID: packID, Status: "idle"}
	}
	media := s.sanitizedMediaForCache(ep.Media())
	entries, ok, _ := translate.LoadCache(s.podcastDataDir(), ep.ID, packID, media)
	if !ok || entries == nil {
		entries = map[string]string{}
	}
	return PodcastTranslationSnapshot{
		EpisodeID: ep.ID,
		PackID:    packID,
		Entries:   entries,
		Job:       st,
	}, nil
}

// PodcastStartTranslation starts or retargets real-time subtitle translation for
// an eligible podcast episode or local audio item, independent of whether ASR is running.
func (s *Service) PodcastStartTranslation(episodeID string, positionMs int64, directionOverride string) (PodcastTranslationState, error) {
	if strings.TrimSpace(episodeID) == "" || strings.HasPrefix(episodeID, "ephemeral:") {
		return PodcastTranslationState{Status: "idle"}, errors.New("radio:translateUnsupportedSource")
	}
	if !s.beginJob() {
		return PodcastTranslationState{}, context.Canceled
	}
	handedOff := false
	defer func() {
		if !handedOff {
			s.workers.Done()
		}
	}()

	ep, err := s.lookupAudioEpisode(episodeID)
	if err != nil {
		return PodcastTranslationState{}, err
	}
	cues := s.currentCuesForItem(ep)
	packID := s.resolveTranslationPack(cues, directionOverride)
	if !translate.ValidatePackID(packID) {
		packID = translate.PackEnZh
	}

	ctrl := s.ensureTranslation()
	mgr := s.ensureTranslateManager()
	cfg := s.translateConfig()
	media := s.sanitizedMediaForCache(ep.Media())

	// Cancel any existing translation job (different episode or different direction).
	s.cancelActiveTranslation("")

	// Load existing cache immediately so already-translated cues render without delay.
	cached, ok, _ := translate.LoadCache(s.podcastDataDir(), ep.ID, packID, media)
	entries := make(map[string]string, len(cached))
	if ok {
		for k, v := range cached {
			entries[k] = v
		}
	}
	// Prune entries against currently known cues when cues are already available.
	validSet := make(map[string]bool, len(cues))
	for _, cue := range cues {
		validSet[translate.CueKey(cue)] = true
	}
	if len(cues) > 0 {
		for k := range entries {
			if !validSet[k] {
				delete(entries, k)
			}
		}
	}

	// Emit cached snapshot immediately (even if model is missing, cached lines still display).
	s.emitTranslationUpdate(PodcastTranslationUpdateEvent{
		EpisodeID: ep.ID,
		PackID:    packID,
		Reset:     true,
		Entries:   cloneStringMap(entries),
	})

	translatableTotal, translatedNow := countTranslationCoverage(cues, entries)

	// Check model & worker availability before launching worker goroutine.
	if s.translateBatchFn == nil {
		if !mgr.ModelPresent(cfg, packID) {
			st := s.publishStaticTranslationState(ep.ID, packID, "model_missing", translatedNow, translatableTotal, translate.ErrModel.Error())
			return st, nil
		}
		if doc := mgr.Doctor(s.ctx, cfg); !doc.WorkerOK {
			st := s.publishStaticTranslationState(ep.ID, packID, "worker_missing", translatedNow, translatableTotal, doc.WorkerDetail)
			return st, nil
		}
	}

	if positionMs < 0 {
		positionMs = ep.PositionMs
	}
	jobCtx, jobCancel := context.WithCancel(s.ctx)
	wakeCh := make(chan struct{}, 1)

	ctrl.mu.Lock()
	if ctrl.removingPack == packID {
		ctrl.mu.Unlock()
		jobCancel()
		return PodcastTranslationState{}, translate.ErrBusy
	}
	ctrl.revision++
	jobRev := ctrl.revision
	status := "loading"
	if len(cues) > 0 && translatedNow >= translatableTotal && !s.isSubtitleActive(ep.ID) {
		status = "done"
	}
	initial := PodcastTranslationState{
		Revision:        jobRev,
		EpisodeID:       ep.ID,
		PackID:          packID,
		Status:          status,
		TranslatedCount: translatedNow,
		TotalCount:      translatableTotal,
	}
	if status == "done" {
		ctrl.state = initial
		ctrl.active = false
		ctrl.mu.Unlock()
		jobCancel()
		s.emitTranslationState(initial)
		return initial, nil
	}

	ctrl.active = true
	ctrl.episodeID = ep.ID
	ctrl.packID = packID
	ctrl.media = media
	ctrl.cues = append([]model.PodcastTranscriptCue(nil), cues...)
	ctrl.entries = entries
	ctrl.followPosMs.Store(positionMs)
	ctrl.wakeCh = wakeCh
	ctrl.cancel = jobCancel
	ctrl.state = initial
	ctrl.mu.Unlock()

	s.powerChanged()
	s.emitTranslationState(initial)

	handedOff = true
	go s.runTranslationLoop(jobCtx, jobCancel, jobRev, ep.ID, packID, media, cfg, wakeCh)
	return initial, nil
}

func (s *Service) publishStaticTranslationState(episodeID, packID, status string, translated, total int, errStr string) PodcastTranslationState {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	ctrl.revision++
	st := PodcastTranslationState{
		Revision:        ctrl.revision,
		EpisodeID:       episodeID,
		PackID:          packID,
		Status:          status,
		TranslatedCount: translated,
		TotalCount:      total,
		Error:           errStr,
	}
	ctrl.state = st
	ctrl.mu.Unlock()
	s.emitTranslationState(st)
	return st
}

func (s *Service) runTranslationLoop(
	jobCtx context.Context,
	jobCancel context.CancelFunc,
	jobRev uint64,
	episodeID, packID string,
	media model.PodcastEpisodeMedia,
	cfg translate.Config,
	wakeCh chan struct{},
) {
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
		if ctrl.state.Revision < jobRev || !ctrl.active || ctrl.episodeID != episodeID || ctrl.packID != packID {
			ctrl.mu.Unlock()
			return
		}
		snapshot := cloneStringMap(ctrl.entries)
		curMedia := ctrl.media
		ctrl.mu.Unlock()
		if err := translate.SaveCache(s.podcastDataDir(), episodeID, packID, curMedia, snapshot); err == nil {
			dirty = false
			lastSave = time.Now()
		}
	}

	var terminalErr error
	for {
		if err := jobCtx.Err(); err != nil {
			terminalErr = err
			break
		}

		ctrl.mu.Lock()
		if !ctrl.active || ctrl.episodeID != episodeID || ctrl.packID != packID {
			ctrl.mu.Unlock()
			break
		}
		cues := ctrl.cues
		entries := ctrl.entries
		posMs := ctrl.followPosMs.Load()
		batch := nextTranslationBatch(cues, entries, posMs, translationBatchSize)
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

		delta := make(map[string]string, len(out))
		ctrl.mu.Lock()
		if !ctrl.active || ctrl.episodeID != episodeID || ctrl.packID != packID {
			ctrl.mu.Unlock()
			break
		}
		for _, item := range out {
			txt := strings.TrimSpace(item.Text)
			if item.Key != "" && txt != "" {
				ctrl.entries[item.Key] = txt
				delta[item.Key] = txt
			}
		}
		total, done := countTranslationCoverage(ctrl.cues, ctrl.entries)
		ctrl.revision++
		ctrl.state.Revision = ctrl.revision
		ctrl.state.Status = "translating"
		ctrl.state.TranslatedCount = done
		ctrl.state.TotalCount = total
		st := ctrl.state
		ctrl.mu.Unlock()

		if len(delta) > 0 {
			dirty = true
			s.emitTranslationUpdate(PodcastTranslationUpdateEvent{
				EpisodeID: episodeID,
				PackID:    packID,
				Reset:     false,
				Entries:   delta,
			})
			s.emitTranslationState(st)
			flushCache(false)
		}
	}

	flushCache(true)

	ctrl.mu.Lock()
	isOwner := ctrl.active && ctrl.episodeID == episodeID && ctrl.packID == packID && ctrl.wakeCh == wakeCh
	if !isOwner {
		ctrl.mu.Unlock()
		s.powerChanged()
		return
	}
	total, done := countTranslationCoverage(ctrl.cues, ctrl.entries)
	ctrl.revision++
	final := ctrl.state
	final.Revision = ctrl.revision
	final.TranslatedCount = done
	final.TotalCount = total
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
	ctrl.wakeCh = nil
	ctrl.cancel = nil
	ctrl.mu.Unlock()

	s.emitTranslationState(final)
	s.powerChanged()
}

// PodcastCancelTranslation cancels the active subtitle translation job.
func (s *Service) PodcastCancelTranslation(episodeID string) {
	s.cancelActiveTranslation(episodeID)
}

func (s *Service) cancelActiveTranslation(episodeID string) {
	ctrl := s.ensureTranslation()
	ctrl.mu.Lock()
	if !ctrl.active {
		ctrl.mu.Unlock()
		return
	}
	if episodeID != "" && ctrl.episodeID != episodeID {
		ctrl.mu.Unlock()
		return
	}
	cancel := ctrl.cancel
	ctrl.cancel = nil
	ctrl.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// notifyTranslationCues synchronizes incremental ASR batches or full transcript
// resets (imports, RSS fetches, ASR finalization) with any active translation job.
func (s *Service) notifyTranslationCues(episodeID string, media model.PodcastEpisodeMedia, reset bool, incoming []model.PodcastTranscriptCue) {
	if episodeID == "" || strings.HasPrefix(episodeID, "ephemeral:") {
		return
	}
	ctrl := s.ensureTranslation()
	sanMedia := s.sanitizedMediaForCache(media)

	ctrl.mu.Lock()
	if ctrl.active && ctrl.episodeID == episodeID {
		if reset {
			ctrl.cues = append([]model.PodcastTranscriptCue(nil), incoming...)
			if ctrl.media != sanMedia {
				ctrl.media = sanMedia
				ctrl.entries = make(map[string]string)
			} else {
				valid := make(map[string]bool, len(incoming))
				for _, c := range incoming {
					valid[translate.CueKey(c)] = true
				}
				for k := range ctrl.entries {
					if !valid[k] {
						delete(ctrl.entries, k)
					}
				}
			}
			snapshot := cloneStringMap(ctrl.entries)
			packID := ctrl.packID
			wake := ctrl.wakeCh
			ctrl.mu.Unlock()
			s.emitTranslationUpdate(PodcastTranslationUpdateEvent{
				EpisodeID: episodeID,
				PackID:    packID,
				Reset:     true,
				Entries:   snapshot,
			})
			if wake != nil {
				select {
				case wake <- struct{}{}:
				default:
				}
			}
			return
		}
		if len(incoming) > 0 {
			ctrl.cues = insertSortedCues(ctrl.cues, incoming)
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
	ctrl.mu.Unlock()

	// If translation mode is enabled and this is the currently playing item,
	// auto-kick translation when new cues arrive (e.g. ASR started or subtitles imported).
	if len(incoming) > 0 && s.GetSettings().SubtitleTranslationMode != translate.ModeOff {
		s.mu.Lock()
		isCurrent := s.currentEpisodeID == episodeID
		s.mu.Unlock()
		if isCurrent {
			go func() {
				_, _ = s.PodcastStartTranslation(episodeID, -1, "")
			}()
		}
	}
}

// PodcastExportTranscriptWithModeDialog exports subtitles in "original",
// "bilingual", or "translated" mode without silently dropping untranslated cues.
func (s *Service) PodcastExportTranscriptWithModeDialog(episodeID, mode, directionOverride string) (string, error) {
	ep, err := s.lookupAudioEpisode(episodeID)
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
	if err := podcast.ExportTranscriptWithTranslations(cues, entries, translate.CueKey, mode, target); err != nil {
		return "", err
	}
	return target, nil
}

// nextTranslationBatch selects up to maxItems untranslated cues prioritizing:
// 1. cues inside [anchor - 2, anchor + 15] around positionMs,
// 2. cues forward from anchor + 16 to end,
// 3. earlier backfill cues from 0 to anchor - 3.
func nextTranslationBatch(cues []model.PodcastTranscriptCue, entries map[string]string, positionMs int64, maxItems int) []translate.BatchItem {
	n := len(cues)
	if n == 0 || maxItems <= 0 {
		return nil
	}
	anchor := findAnchorCueIndex(cues, positionMs)
	winStart := max(0, anchor-translationWindowBefore)
	winEnd := min(n, anchor+translationWindowAfter+1)

	out := make([]translate.BatchItem, 0, maxItems)
	seen := make(map[string]bool, maxItems)
	collectRange := func(lo, hi int) {
		for i := lo; i < hi && len(out) < maxItems; i++ {
			cue := cues[i]
			if translate.ShouldSkipTranslation(cue.Text) {
				continue
			}
			key := translate.CueKey(cue)
			if entries[key] != "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, translate.BatchItem{Key: key, Text: cue.Text})
		}
	}

	collectRange(anchor, winEnd)
	collectRange(winStart, anchor)
	collectRange(winEnd, n)
	collectRange(0, winStart)
	return out
}

func findAnchorCueIndex(cues []model.PodcastTranscriptCue, positionMs int64) int {
	if len(cues) == 0 {
		return 0
	}
	if positionMs <= 0 {
		return 0
	}
	lo, hi := 0, len(cues)-1
	ans := 0
	for lo <= hi {
		mid := (lo + hi) / 2
		if cues[mid].StartMs <= positionMs {
			ans = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return ans
}

func countTranslationCoverage(cues []model.PodcastTranscriptCue, entries map[string]string) (total, translated int) {
	for _, c := range cues {
		if translate.ShouldSkipTranslation(c.Text) {
			continue
		}
		total++
		if entries[translate.CueKey(c)] != "" {
			translated++
		}
	}
	return total, translated
}

func cloneStringMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// lookupAudioEpisode resolves either a podcast episode or a local audio item
// as a PodcastEpisode for subtitle, ASR, and translation reuse.
func (s *Service) lookupAudioEpisode(id string) (model.PodcastEpisode, error) {
	if model.IsLocalAudioID(id) {
		item, _, err := s.refreshLocalAudioFile(id)
		if err != nil && !errors.Is(err, ErrLocalAudioMissing) {
			return model.PodcastEpisode{}, err
		}
		if item.ID == "" {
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
