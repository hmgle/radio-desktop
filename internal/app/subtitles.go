package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/netproxy"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
)

type PodcastSubtitleCuesEvent struct {
	EpisodeID string                       `json:"episodeId"`
	Reset     bool                         `json:"reset"`
	Cues      []model.PodcastTranscriptCue `json:"cues"`
	Source    string                       `json:"source"`
	Complete  bool                         `json:"complete"`
}

type PodcastSubtitleState struct {
	Revision       uint64 `json:"revision"`
	EpisodeID      string `json:"episodeId"`
	EpisodeTitle   string `json:"episodeTitle"`
	Status         string `json:"status"`
	PositionMs     int64  `json:"positionMs"`
	CoveredWindows int    `json:"coveredWindows"`
	TotalWindows   int    `json:"totalWindows"`
	CueCount       int    `json:"cueCount"`
	Error          string `json:"error,omitempty"`
}

type PodcastTranscriptSnapshot struct {
	EpisodeID string                       `json:"episodeId"`
	Cues      []model.PodcastTranscriptCue `json:"cues"`
	Source    string                       `json:"source"`
	Complete  bool                         `json:"complete"`
	Job       PodcastSubtitleState         `json:"job"`
}

var (
	EventPodcastSubtitleCues  = mygo.NewEvent[PodcastSubtitleCuesEvent]("podcastSubtitleCues")
	EventPodcastSubtitleState = mygo.NewEvent[PodcastSubtitleState]("podcastSubtitleState")
	EventSpeechTaskProgress   = mygo.NewEvent[speech.TaskProgress]("speechTaskProgress")
	errAlreadyTranscribing    = errors.New("already transcribing")
	errAlreadyComplete        = errors.New("already complete")
	errUnreadableTranscript   = errors.New("unreadable transcript")
)

func taskFinalStage(err error) (string, string) {
	switch {
	case err == nil:
		return "done", ""
	case errors.Is(err, context.Canceled):
		return "cancelled", ""
	default:
		return "failed", err.Error()
	}
}

type modelTaskHooks[P any] struct {
	makeInitial func(taskID uint64) P
	stamp       func(p *P, taskID, rev uint64)
	finalize    func(p *P, rev uint64, err error)
	emit        func(P)
}

type modelTaskRunner[P any] struct {
	active    bool
	revision  uint64
	cancel    context.CancelFunc
	state     P
	err       error
	verifying int
}

func (r *modelTaskRunner[P]) run(
	s *Service, mu *sync.Mutex, conflict func() error, hooks modelTaskHooks[P],
	work func(context.Context, func(P)) error, async bool, onDone func(error),
) (P, error) {
	var zero P
	if !s.beginJob() {
		return zero, context.Canceled
	}
	mu.Lock()
	if err := conflict(); err != nil {
		mu.Unlock()
		s.workers.Done()
		return zero, err
	}
	taskCtx, taskCancel := context.WithCancel(s.ctx)
	r.revision++
	taskID := r.revision
	initial := hooks.makeInitial(taskID)
	r.active, r.cancel, r.state, r.err = true, taskCancel, initial, nil
	mu.Unlock()
	s.powerChanged()
	hooks.emit(initial)

	exec := func() error {
		defer s.workers.Done()
		err := work(taskCtx, func(p P) {
			mu.Lock()
			r.revision++
			hooks.stamp(&p, taskID, r.revision)
			r.state = p
			mu.Unlock()
			hooks.emit(p)
		})
		mu.Lock()
		r.revision++
		final := r.state
		hooks.finalize(&final, r.revision, err)
		r.state, r.err, r.active, r.cancel = final, err, false, nil
		mu.Unlock()
		taskCancel()
		s.powerChanged()
		hooks.emit(final)
		if onDone != nil {
			onDone(err)
		}
		return err
	}
	if async {
		go exec()
		return initial, nil
	}
	return initial, exec()
}

func (r *modelTaskRunner[P]) snapshot(mu *sync.Mutex, cancel bool) (P, error, bool) {
	mu.Lock()
	p, err := r.state, r.err
	var stop context.CancelFunc
	if cancel {
		stop, r.cancel = r.cancel, nil
	}
	mu.Unlock()
	if stop != nil {
		stop()
	}
	return p, err, stop != nil
}

func (r *modelTaskRunner[P]) verify(s *Service, mu *sync.Mutex, busyCheck func() bool, busyErr error, fn func() error) error {
	if !s.beginJob() {
		return context.Canceled
	}
	defer s.workers.Done()
	mu.Lock()
	if r.active || busyCheck() {
		mu.Unlock()
		return busyErr
	}
	r.verifying++
	mu.Unlock()
	defer func() { mu.Lock(); r.verifying--; mu.Unlock() }()
	return fn()
}

type subtitleController struct {
	mu                 sync.Mutex
	active, preparing  bool
	revision           uint64
	episodeID          string
	media              model.PodcastEpisodeMedia
	cancel             context.CancelFunc
	doneCh             chan struct{}
	follower           *podcast.ProgressiveFollower
	state              PodcastSubtitleState
	inFlightCues       []model.PodcastTranscriptCue
	liveActive         bool
	removing           bool
	task               modelTaskRunner[speech.TaskProgress]
}

func newSubtitleController() *subtitleController {
	return &subtitleController{state: PodcastSubtitleState{Status: "idle"}}
}

func (c *subtitleController) clearActiveLocked() {
	c.active, c.preparing, c.episodeID, c.media = false, false, "", model.PodcastEpisodeMedia{}
	c.cancel, c.doneCh, c.follower, c.inFlightCues = nil, nil, nil, nil
}

func (c *subtitleController) isSubtitleActive(episodeID string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active && c.episodeID == episodeID
}

func (c *subtitleController) activeEpisodeID() string {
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

func (c *subtitleController) setLiveActive(active bool) {
	if c != nil {
		c.mu.Lock()
		c.liveActive = active
		c.mu.Unlock()
	}
}

func (c *subtitleController) hasActiveWork() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active || c.task.active || c.liveActive
}

func (c *subtitleController) getState() PodcastSubtitleState {
	if c == nil {
		return PodcastSubtitleState{Status: "idle"}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *subtitleController) getInFlightSnapshot(episodeID string) ([]model.PodcastTranscriptCue, PodcastSubtitleState, bool) {
	if c == nil {
		return nil, PodcastSubtitleState{Status: "idle"}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.active || c.preparing || c.episodeID != episodeID {
		return nil, c.state, false
	}
	return append([]model.PodcastTranscriptCue{}, c.inFlightCues...), c.state, true
}

func (c *subtitleController) follow(episodeID string, media model.PodcastEpisodeMedia, positionMs int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	follower := c.follower
	c.mu.Unlock()
	if follower != nil {
		follower.Follow(episodeID, media, positionMs)
	}
}

func (c *subtitleController) cancelAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	subCancel, tCancel := c.cancel, c.task.cancel
	c.mu.Unlock()
	if subCancel != nil {
		subCancel()
	}
	if tCancel != nil {
		tCancel()
	}
}

func (s *Service) ensureSpeechManager() *speech.Manager {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.speechMgr == nil {
		s.speechMgr = speech.NewManager()
	}
	return s.speechMgr
}

func (s *Service) ensureSubtitles() *subtitleController {
	if s.subtitles != nil {
		return s.subtitles
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subtitles == nil {
		s.subtitles = newSubtitleController()
	}
	return s.subtitles
}

func (s *Service) ensureEpisodeCoordinator() *podcast.EpisodeCoordinator {
	if s.podcastCoord != nil {
		return s.podcastCoord
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.podcastCoord == nil {
		s.podcastCoord = podcast.NewEpisodeCoordinator()
	}
	return s.podcastCoord
}

func (s *Service) isSubtitleActive(episodeID string) bool {
	return (s.podcastCoord != nil && s.podcastCoord.IsTranscriptionActive(episodeID)) ||
		(s.subtitles != nil && s.subtitles.isSubtitleActive(episodeID))
}

func (s *Service) speechConfig() speech.Config {
	st := s.GetSettings()
	var tr http.RoundTripper = netproxy.Transport()
	proxyMode, proxyURL := st.ProxyMode, st.ProxyURL
	if s.network != nil {
		if s.network.Transport != nil {
			tr = s.network.Transport
		}
		proxyMode, proxyURL = s.networkCfg.Mode, s.networkCfg.URL
	}
	return speech.Config{
		DataDir: s.podcastDataDir(), Model: st.SubtitleModel, Language: st.SubtitleLanguage,
		Threads: st.SubtitleThreads, MaxSegmentSecs: st.SubtitleMaxSegmentSecs,
		VADProfile: st.SubtitleVADProfile, ModelMirror: st.SubtitleModelMirror,
		FfmpegPath: st.SubtitleFfmpegPath, UserAgent: buildinfo.UserAgent(),
		Transport: tr, ProxyMode: proxyMode, ProxyURL: proxyURL,
	}
}

func (s *Service) emitSubtitleState(st PodcastSubtitleState) {
	if s.subtitleStateHook != nil {
		s.subtitleStateHook(st)
	}
	if s.ctx.Err() == nil {
		_ = EventPodcastSubtitleState.Broadcast(st)
	}
}

func (s *Service) emitSubtitleCues(ev PodcastSubtitleCuesEvent) {
	if s.subtitleCuesHook != nil {
		s.subtitleCuesHook(ev)
	}
	if s.ctx.Err() == nil {
		_ = EventPodcastSubtitleCues.Broadcast(ev)
	}
}

func (s *Service) emitSpeechTask(p speech.TaskProgress) {
	if s.ctx.Err() == nil {
		_ = EventSpeechTaskProgress.Broadcast(p)
	}
}

func (s *Service) SpeechDoctor(ctx context.Context) speech.DoctorReport {
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	ctrl.task.verifying++
	ctrl.mu.Unlock()
	defer func() { ctrl.mu.Lock(); ctrl.task.verifying--; ctrl.mu.Unlock() }()
	return s.ensureSpeechManager().Doctor(ctx, s.speechConfig())
}

func (s *Service) SpeechListModels() ([]speech.ModelInfo, error) {
	return s.ensureSpeechManager().ListModels(s.speechConfig())
}
func (s *Service) SpeechGetTaskProgress() speech.TaskProgress { p, _, _ := s.speechTaskSnapshot(false); return p }
func (s *Service) SpeechCancelTask()                          { s.speechTaskSnapshot(true) }
func (s *Service) speechTaskSnapshot(cancel bool) (speech.TaskProgress, error, bool) {
	ctrl := s.ensureSubtitles()
	return ctrl.task.snapshot(&ctrl.mu, cancel)
}

func (c *subtitleController) speechWriteConflict() error {
	if c.active || c.liveActive {
		return podcast.ErrSubtitleBusy
	}
	if c.task.active || c.removing || c.task.verifying > 0 {
		return speech.ErrBusy
	}
	return nil
}

type speechWork func(context.Context, func(speech.TaskProgress)) error

func (s *Service) runSpeechTask(kind, modelID string, work speechWork, async bool) (speech.TaskProgress, error) {
	ctrl := s.ensureSubtitles()
	hooks := modelTaskHooks[speech.TaskProgress]{
		makeInitial: func(id uint64) speech.TaskProgress {
			return speech.TaskProgress{TaskID: id, Revision: id, Kind: kind, ModelID: modelID, Stage: "starting", Running: true}
		},
		stamp: func(p *speech.TaskProgress, taskID, rev uint64) { p.TaskID, p.Revision = taskID, rev },
		finalize: func(p *speech.TaskProgress, rev uint64, err error) {
			p.Revision, p.Running = rev, false
			p.Stage, p.Error = taskFinalStage(err)
		},
		emit: s.emitSpeechTask,
	}
	return ctrl.task.run(s, &ctrl.mu, ctrl.speechWriteConflict, hooks, work, async, nil)
}

func (s *Service) startSpeechTask(kind, modelID string, async bool) (speech.TaskProgress, error) {
	mgr, cfg := s.ensureSpeechManager(), s.speechConfig()
	if kind == "prepare" && strings.TrimSpace(modelID) == "" {
		modelID = cfg.Model
	}
	if kind != "setup" {
		if err := speech.ValidateModel(modelID); err != nil {
			return speech.TaskProgress{}, err
		}
	}
	return s.runSpeechTask(kind, modelID, func(ctx context.Context, emit func(speech.TaskProgress)) error {
		switch kind {
		case "setup":
			return mgr.SetupRuntime(ctx, cfg, emit)
		case "prepare":
			return mgr.PrepareAll(ctx, cfg, modelID, emit)
		case "model-install":
			return mgr.InstallModel(ctx, cfg, modelID, emit)
		default:
			return speech.ErrSettings
		}
	}, async)
}

func (s *Service) SpeechSetupRuntime() error             { _, err := s.startSpeechTask("setup", "", false); return err }
func (s *Service) SpeechPrepare(modelID string) error    { _, err := s.startSpeechTask("prepare", modelID, false); return err }
func (s *Service) SpeechInstallModel(modelID string) error { _, err := s.startSpeechTask("model-install", modelID, false); return err }
func (s *Service) SpeechRemoveModel(modelID string) error { _, err := s.removeSpeechModel(modelID); return err }

func (s *Service) SpeechVerifyModel(ctx context.Context, modelID string) error {
	ctrl := s.ensureSubtitles()
	return ctrl.task.verify(s, &ctrl.mu, func() bool { return ctrl.removing }, speech.ErrBusy, func() error {
		return s.ensureSpeechManager().VerifyModel(ctx, s.speechConfig(), modelID)
	})
}

func (s *Service) removeSpeechModel(modelID string) (bool, error) {
	if !s.beginJob() {
		return false, context.Canceled
	}
	defer s.workers.Done()
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	if err := ctrl.speechWriteConflict(); err != nil {
		ctrl.mu.Unlock()
		return false, err
	}
	ctrl.removing = true
	ctrl.mu.Unlock()
	changed, err := s.ensureSpeechManager().RemoveModelWithOutcome(s.speechConfig(), modelID)
	ctrl.mu.Lock()
	ctrl.removing = false
	ctrl.mu.Unlock()
	if !errors.Is(err, speech.ErrBusy) && s.ctx.Err() == nil {
		_ = EventPodcastChanged.Broadcast("speech")
	}
	return changed, err
}

func (s *Service) PodcastGetSubtitleState() PodcastSubtitleState { return s.ensureSubtitles().getState() }

func (s *Service) PodcastLoadTranscriptDetailed(ctx context.Context, episodeID string) (PodcastTranscriptSnapshot, error) {
	return s.loadTranscriptSnapshot(ctx, episodeID, false)
}
func (s *Service) PodcastLoadFeedTranscript(ctx context.Context, episodeID string) (PodcastTranscriptSnapshot, error) {
	return s.loadTranscriptSnapshot(ctx, episodeID, true)
}

func (s *Service) loadTranscriptSnapshot(ctx context.Context, episodeID string, preferFeed bool) (PodcastTranscriptSnapshot, error) {
	ep, err := s.lookupAudioEpisodeReadOnly(episodeID)
	if err != nil {
		return PodcastTranscriptSnapshot{}, err
	}
	ctrl := s.ensureSubtitles()
	if inFlight, job, ok := ctrl.getInFlightSnapshot(episodeID); ok {
		return PodcastTranscriptSnapshot{EpisodeID: episodeID, Cues: inFlight, Source: "partial", Job: job}, nil
	}
	coord := s.ensureEpisodeCoordinator()
	if err := coord.TryAcquire(ep.ID, podcast.OpImport); err != nil {
		return PodcastTranscriptSnapshot{}, err
	}
	defer coord.Release(ep.ID, podcast.OpImport)
	var res podcast.TranscriptResult
	if model.IsLocalAudioID(ep.ID) {
		loaded, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), ep)
		if !ok {
			return PodcastTranscriptSnapshot{EpisodeID: episodeID, Job: ctrl.getState()}, podcast.ErrSubtitleMissing
		}
		res = loaded
	} else if preferFeed {
		res, err = s.ensurePodcastClient().LoadFeedTranscript(ctx, s.podcastDataDir(), ep)
	} else {
		res, err = s.ensurePodcastClient().LoadTranscriptDetailed(ctx, s.podcastDataDir(), ep)
	}
	if err != nil {
		return PodcastTranscriptSnapshot{EpisodeID: episodeID, Job: ctrl.getState()}, err
	}
	return PodcastTranscriptSnapshot{EpisodeID: episodeID, Cues: res.Cues, Source: res.Source, Complete: res.Complete, Job: ctrl.getState()}, nil
}

func (s *Service) PodcastStartTranscription(episodeID string, startPositionMs int64) (PodcastSubtitleState, error) {
	return s.startTranscription(s.ctx, episodeID, startPositionMs, false)
}

func (s *Service) startTranscription(ctx context.Context, episodeID string, startPositionMs int64, protectComplete bool) (PodcastSubtitleState, error) {
	if !s.beginJob() {
		return PodcastSubtitleState{}, context.Canceled
	}
	handedOff := false
	defer func() {
		if !handedOff {
			s.workers.Done()
		}
	}()

	var ep model.PodcastEpisodeDetail
	var localItem *model.LocalAudioItem
	var err error
	if protectComplete {
		ep, err = s.subscribedEpisode(ctx, episodeID)
	} else if model.IsLocalAudioID(episodeID) {
		if op, busy := s.isLocalAudioBusy(episodeID); busy {
			return PodcastSubtitleState{}, s.localAudioBusyErr(op)
		}
		refreshed, _, lerr := s.refreshLocalAudioFile(episodeID)
		if lerr != nil {
			return PodcastSubtitleState{}, lerr
		}
		if op, busy := s.isLocalAudioBusy(episodeID); busy {
			return PodcastSubtitleState{}, s.localAudioBusyErr(op)
		}
		localItem = &refreshed
		ep = refreshed.ToPodcastEpisodeDetail("Local Audio")
	} else {
		ep, err = s.store.GetPodcastEpisode(episodeID)
	}
	if err != nil {
		return PodcastSubtitleState{}, err
	}

	ctrl, coord := s.ensureSubtitles(), s.ensureEpisodeCoordinator()
	jobCtx, jobCancel := context.WithCancel(s.ctx)
	ctrl.mu.Lock()
	if ctrl.active {
		st, err := ctrl.state, podcast.ErrSubtitleBusy
		if protectComplete && ctrl.episodeID == ep.ID {
			err = errAlreadyTranscribing
		}
		ctrl.mu.Unlock()
		jobCancel()
		return st, err
	}
	if ctrl.task.active || ctrl.removing {
		ctrl.mu.Unlock()
		jobCancel()
		return PodcastSubtitleState{}, speech.ErrBusy
	}
	if err := coord.TryAcquire(ep.ID, podcast.OpTranscription); err != nil {
		ctrl.mu.Unlock()
		jobCancel()
		return PodcastSubtitleState{}, err
	}
	ctrl.active, ctrl.preparing, ctrl.episodeID, ctrl.media, ctrl.cancel = true, true, ep.ID, ep.Media(), jobCancel
	ctrl.mu.Unlock()

	releaseSlot := func() {
		coord.Release(ep.ID, podcast.OpTranscription)
		ctrl.mu.Lock()
		ctrl.clearActiveLocked()
		ctrl.mu.Unlock()
		jobCancel()
	}

	if protectComplete {
		if cache, found, err := podcast.CachedSearchCues(s.podcastDataDir(), ep.PodcastEpisode); err != nil {
			releaseSlot()
			return PodcastSubtitleState{}, errUnreadableTranscript
		} else if found && cache.Complete {
			releaseSlot()
			return PodcastSubtitleState{}, errAlreadyComplete
		}
	}

	cfg, mgr := s.speechConfig(), s.ensureSpeechManager()
	checkFn := s.subtitleCheckFn
	if checkFn == nil {
		checkFn = mgr.CheckAvailable
	}
	stop := context.AfterFunc(ctx, jobCancel)
	err = checkFn(jobCtx, cfg)
	stop()
	if ctx.Err() != nil {
		err = ctx.Err()
	} else if jobCtx.Err() != nil {
		err = jobCtx.Err()
	}
	if err != nil {
		releaseSlot()
		return PodcastSubtitleState{}, err
	}

	if startPositionMs < 0 {
		startPositionMs = ep.PositionMs
	}
	follower := podcast.NewProgressiveFollower(ep.PodcastEpisode, startPositionMs)
	doneCh := make(chan struct{})
	ctrl.mu.Lock()
	ctrl.revision++
	initialState := PodcastSubtitleState{Revision: ctrl.revision, EpisodeID: ep.ID, EpisodeTitle: ep.Title, Status: "loading", PositionMs: follower.PositionMs()}
	ctrl.preparing, ctrl.doneCh, ctrl.follower, ctrl.state, ctrl.inFlightCues = false, doneCh, follower, initialState, nil
	ctrl.mu.Unlock()

	s.powerChanged()
	s.emitSubtitleState(initialState)
	generateFn := s.subtitleGenerateFn
	if generateFn == nil {
		generateFn = podcast.GenerateProgressiveTranscript
	}

	handedOff = true
	go func() {
		defer close(doneCh)
		defer s.workers.Done()
		defer jobCancel()
		var resolveRemote func(string) string
		if s.network != nil {
			resolveRemote = s.network.MediaURL
		}
		var localInputPath string
		var verifyLocalFn func() error
		if localItem != nil {
			expected := *localItem
			localInputPath = expected.FilePath
			verifyLocalFn = func() error { return s.verifyLocalAudioForTranscription(ep.ID, expected) }
		}
		cues, genErr := generateFn(jobCtx, podcast.ProgressiveParams{
			DataDir: s.podcastDataDir(), Store: s.store, SpeechConfig: cfg, SpeechManager: mgr,
			Episode: ep.PodcastEpisode, Follower: follower, ResolveRemoteURL: resolveRemote,
			LocalInputPath: localInputPath, VerifyLocalMediaFn: verifyLocalFn,
			OnCues: func(reset bool, batch []model.PodcastTranscriptCue) {
				ctrl.mu.Lock()
				if reset {
					ctrl.inFlightCues = append([]model.PodcastTranscriptCue(nil), batch...)
				} else if len(batch) > 0 {
					ctrl.inFlightCues = podcast.MergeSortedCues(ctrl.inFlightCues, batch)
				}
				ctrl.revision++
				ctrl.state.Revision, ctrl.state.CueCount = ctrl.revision, len(ctrl.inFlightCues)
				if !reset && ctrl.state.Status == "loading" {
					ctrl.state.Status = "generating"
				}
				st := ctrl.state
				ctrl.mu.Unlock()
				if batch == nil {
					batch = []model.PodcastTranscriptCue{}
				}
				s.emitSubtitleCues(PodcastSubtitleCuesEvent{EpisodeID: ep.ID, Reset: reset, Cues: batch, Source: "partial"})
				s.notifyTranslationCues(ep.ID, ep.Media(), reset, batch)
				s.emitSubtitleState(st)
			},
			OnProgress: func(p podcast.ProgressiveProgress) {
				ctrl.mu.Lock()
				ctrl.revision++
				ctrl.state.Revision, ctrl.state.Status = ctrl.revision, "generating"
				ctrl.state.PositionMs, ctrl.state.CoveredWindows, ctrl.state.TotalWindows, ctrl.state.CueCount = p.PositionMs, p.CoveredWindows, p.TotalWindows, p.CueCount
				st := ctrl.state
				ctrl.mu.Unlock()
				s.emitSubtitleState(st)
			},
		})

		finalCuesEv := PodcastSubtitleCuesEvent{EpisodeID: ep.ID, Reset: true, Cues: cues, Source: "local-asr", Complete: true}
		if genErr != nil || len(cues) == 0 {
			latestEp := ep.PodcastEpisode
			if refreshed, rerr := s.lookupAudioEpisodeReadOnly(ep.ID); rerr == nil {
				latestEp = refreshed
			}
			restored, ok := podcast.LoadCachedOrPartialTranscript(s.podcastDataDir(), latestEp)
			restoredCues := restored.Cues
			if !ok || restoredCues == nil {
				restoredCues = []model.PodcastTranscriptCue{}
			}
			finalCuesEv = PodcastSubtitleCuesEvent{EpisodeID: ep.ID, Reset: true, Cues: restoredCues, Source: restored.Source, Complete: restored.Complete}
		}

		if localItem == nil || (!errors.Is(genErr, podcast.ErrSubtitleChanged) && s.verifyLocalAudioForTranscription(ep.ID, *localItem) == nil) {
			s.emitSubtitleCues(finalCuesEv)
			s.notifyTranslationCues(ep.ID, ep.Media(), true, finalCuesEv.Cues)
		} else {
			s.handleLocalAudioChangedDuringASR(ep.ID)
		}

		coord.Release(ep.ID, podcast.OpTranscription)
		ctrl.mu.Lock()
		ctrl.revision++
		final := ctrl.state
		final.Revision, final.CueCount = ctrl.revision, len(finalCuesEv.Cues)
		final.Status, final.Error = taskFinalStage(genErr)
		if genErr == nil && final.TotalWindows > 0 {
			final.CoveredWindows = final.TotalWindows
		}
		ctrl.state = final
		ctrl.clearActiveLocked()
		ctrl.mu.Unlock()

		s.emitSubtitleState(final)
		s.powerChanged()
		if s.podcastMgr != nil {
			s.podcastMgr.Wake()
		}
	}()
	return initialState, nil
}

func (s *Service) PodcastCancelTranscription(episodeID string) error {
	_, err := s.cancelTranscription(episodeID)
	return err
}

func (s *Service) cancelTranscription(episodeID string) (bool, error) {
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	if !ctrl.active {
		ctrl.mu.Unlock()
		return false, nil
	}
	if episodeID != "" && ctrl.episodeID != episodeID {
		ctrl.mu.Unlock()
		return false, podcast.ErrSubtitleBusy
	}
	cancel := ctrl.cancel
	ctrl.cancel = nil
	ctrl.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return cancel != nil, nil
}

func (s *Service) cancelAndWaitTranscription(episodeID string) {
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	if !ctrl.active || (episodeID != "" && ctrl.episodeID != episodeID) {
		ctrl.mu.Unlock()
		return
	}
	cancel, doneCh := ctrl.cancel, ctrl.doneCh
	ctrl.cancel = nil
	ctrl.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		select {
		case <-doneCh:
		case <-timer.C:
		}
	}
}

func (s *Service) PodcastSubtitleFollow(episodeID string, positionMs int64) {
	s.ensureTranslation().follow(episodeID, positionMs)
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	active, follower, media := ctrl.active && !ctrl.preparing && ctrl.episodeID == episodeID, ctrl.follower, ctrl.media
	ctrl.mu.Unlock()
	if active && follower != nil {
		follower.Follow(episodeID, media, positionMs)
	}
}

func (s *Service) PodcastExportTranscriptDialog(episodeID string) (string, error) {
	return s.PodcastExportTranscriptWithModeDialog(episodeID, "original", "")
}

func sanitizeExportName(title string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(title) {
		if strings.ContainsRune(`/\\:*?"<>|`, r) {
			b.WriteByte('_')
		} else if r >= 0x20 {
			b.WriteRune(r)
		}
		if b.Len() >= 80 {
			break
		}
	}
	if out := strings.Trim(strings.TrimSpace(b.String()), "."); out != "" {
		return out
	}
	return "subtitles"
}

func insertSortedCues(dst, incoming []model.PodcastTranscriptCue) []model.PodcastTranscriptCue {
	return podcast.MergeSortedCues(dst, incoming)
}
