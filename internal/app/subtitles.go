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

// PodcastSubtitleCuesEvent streams incremental or full cue updates for an episode.
type PodcastSubtitleCuesEvent struct {
	EpisodeID string                       `json:"episodeId"`
	Reset     bool                         `json:"reset"`
	Cues      []model.PodcastTranscriptCue `json:"cues"`
	Source    string                       `json:"source"`
	Complete  bool                         `json:"complete"`
}

// PodcastSubtitleState reports the lifecycle & window coverage of the active
// podcast transcription job. Revision is strictly monotonic across transitions
// so late RPC snapshots can never regress newer event states.
type PodcastSubtitleState struct {
	Revision       uint64 `json:"revision"`
	EpisodeID      string `json:"episodeId"`
	EpisodeTitle   string `json:"episodeTitle"`
	Status         string `json:"status"` // "idle" | "loading" | "generating" | "done" | "failed" | "cancelled"
	PositionMs     int64  `json:"positionMs"`
	CoveredWindows int    `json:"coveredWindows"`
	TotalWindows   int    `json:"totalWindows"`
	CueCount       int    `json:"cueCount"`
	Error          string `json:"error,omitempty"`
}

// PodcastTranscriptSnapshot combines loaded cues with provenance and active job state.
type PodcastTranscriptSnapshot struct {
	EpisodeID string                       `json:"episodeId"`
	Cues      []model.PodcastTranscriptCue `json:"cues"`
	Source    string                       `json:"source"`
	Complete  bool                         `json:"complete"`
	Job       PodcastSubtitleState         `json:"job"`
}

// Events pushed to the frontend for live subtitles and speech runtime/model tasks.
var (
	EventPodcastSubtitleCues  = mygo.NewEvent[PodcastSubtitleCuesEvent]("podcastSubtitleCues")
	EventPodcastSubtitleState = mygo.NewEvent[PodcastSubtitleState]("podcastSubtitleState")
	EventSpeechTaskProgress   = mygo.NewEvent[speech.TaskProgress]("speechTaskProgress")
)

type subtitleController struct {
	mu           sync.Mutex
	active       bool
	preparing    bool
	revision     uint64
	episodeID    string
	media        model.PodcastEpisodeMedia
	cancel       context.CancelFunc
	doneCh       chan struct{}
	follower     *podcast.ProgressiveFollower
	state        PodcastSubtitleState
	inFlightCues []model.PodcastTranscriptCue

	// mu also covers resource reservations across ASR preflight and handoff.
	liveActive   bool
	removing     bool
	verifying    int
	taskErr      error
	taskActive   bool
	taskRevision uint64
	taskCancel   context.CancelFunc
	taskState    speech.TaskProgress
}

func newSubtitleController() *subtitleController {
	return &subtitleController{
		state: PodcastSubtitleState{Status: "idle"},
	}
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
	if c == nil {
		return
	}
	c.mu.Lock()
	c.liveActive = active
	c.mu.Unlock()
}

func (c *subtitleController) hasActiveWork() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active || c.taskActive || c.liveActive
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
	out := make([]model.PodcastTranscriptCue, len(c.inFlightCues))
	copy(out, c.inFlightCues)
	return out, c.state, true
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
	subCancel, tCancel := c.cancel, c.taskCancel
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
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.subtitles == nil {
		s.subtitles = newSubtitleController()
	}
	return s.subtitles
}

func (s *Service) ensureEpisodeCoordinator() *podcast.EpisodeCoordinator {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.podcastCoord == nil {
		s.podcastCoord = podcast.NewEpisodeCoordinator()
	}
	return s.podcastCoord
}

func (s *Service) isSubtitleActive(episodeID string) bool {
	s.mu.Lock()
	ctrl := s.subtitles
	coord := s.podcastCoord
	s.mu.Unlock()
	if coord != nil && coord.IsTranscriptionActive(episodeID) {
		return true
	}
	return ctrl != nil && ctrl.isSubtitleActive(episodeID)
}

func (s *Service) speechConfig() speech.Config {
	st := s.GetSettings()
	var transport http.RoundTripper = netproxy.Transport()
	proxyMode := st.ProxyMode
	proxyURL := st.ProxyURL
	if s.network != nil {
		if s.network.Transport != nil {
			transport = s.network.Transport
		}
		// Match StartNetwork's fixed process-lifetime proxy policy so edited-but-unrestarted
		// proxy settings cannot split downloads/FFmpeg from the app's HTTP transport.
		proxyMode = s.networkCfg.Mode
		proxyURL = s.networkCfg.URL
	}
	return speech.Config{
		DataDir:        s.podcastDataDir(),
		Model:          st.SubtitleModel,
		Language:       st.SubtitleLanguage,
		Threads:        st.SubtitleThreads,
		MaxSegmentSecs: st.SubtitleMaxSegmentSecs,
		VADProfile:     st.SubtitleVADProfile,
		ModelMirror:    st.SubtitleModelMirror,
		FfmpegPath:     st.SubtitleFfmpegPath,
		UserAgent:      buildinfo.UserAgent(),
		Transport:      transport,
		ProxyMode:      proxyMode,
		ProxyURL:       proxyURL,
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

// ---- Speech Runtime & Models IPC ----

// SpeechDoctor inspects platform support, ffmpeg, native sherpa-onnx runtime, and selected model.
func (s *Service) SpeechDoctor(ctx context.Context) speech.DoctorReport {
	// Register as a reader under ctrl.mu so async setup/install tasks do not race
	// into spurious ErrBusy while Doctor holds the shared filesystem lock.
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	ctrl.verifying++
	ctrl.mu.Unlock()
	defer func() {
		ctrl.mu.Lock()
		ctrl.verifying--
		ctrl.mu.Unlock()
	}()
	return s.ensureSpeechManager().Doctor(ctx, s.speechConfig())
}

// SpeechListModels lists all selectable local speech models and their local install status.
func (s *Service) SpeechListModels() ([]speech.ModelInfo, error) {
	return s.ensureSpeechManager().ListModels(s.speechConfig())
}

// SpeechGetTaskProgress returns the latest runtime setup or model download progress.
func (s *Service) SpeechGetTaskProgress() speech.TaskProgress {
	p, _, _ := s.speechTaskSnapshot(false)
	return p
}

// Called with c.mu held. Resource file locks remain the cross-process guard.
func (c *subtitleController) speechWriteConflict() error {
	if c.active || c.liveActive {
		return podcast.ErrSubtitleBusy
	}
	if c.taskActive || c.removing || c.verifying > 0 {
		return speech.ErrBusy
	}
	return nil
}

type speechWork func(context.Context, func(speech.TaskProgress)) error

// Reserve and publish before returning to the caller. Desktop bindings wait
// for completion, whereas control clients receive the accepted snapshot.
func (s *Service) runSpeechTask(kind, modelID string, work speechWork, async bool) (speech.TaskProgress, error) {
	if !s.beginJob() {
		return speech.TaskProgress{}, context.Canceled
	}
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	if err := ctrl.speechWriteConflict(); err != nil {
		ctrl.mu.Unlock()
		s.workers.Done()
		return speech.TaskProgress{}, err
	}
	taskCtx, taskCancel := context.WithCancel(s.ctx)
	ctrl.taskRevision++
	initial := speech.TaskProgress{TaskID: ctrl.taskRevision, Revision: ctrl.taskRevision, Kind: kind, ModelID: modelID, Stage: "starting", Running: true}
	ctrl.taskActive = true
	ctrl.taskCancel = taskCancel
	ctrl.taskState = initial
	ctrl.taskErr = nil
	ctrl.mu.Unlock()
	s.powerChanged()
	s.emitSpeechTask(initial)
	run := func() error {
		defer s.workers.Done()
		emit := func(p speech.TaskProgress) {
			ctrl.mu.Lock()
			ctrl.taskRevision++
			p.Revision = ctrl.taskRevision
			p.TaskID = initial.TaskID
			ctrl.taskState = p
			ctrl.mu.Unlock()
			s.emitSpeechTask(p)
		}

		err := work(taskCtx, emit)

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
		ctrl.taskErr = err
		ctrl.taskActive = false
		ctrl.taskCancel = nil
		ctrl.mu.Unlock()

		taskCancel()
		s.powerChanged()
		s.emitSpeechTask(final)
		return err
	}
	if async {
		go run()
		return initial, nil
	}
	return initial, run()
}

func (s *Service) startSpeechTask(kind, modelID string, async bool) (speech.TaskProgress, error) {
	mgr := s.ensureSpeechManager()
	cfg := s.speechConfig()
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

// SpeechSetupRuntime downloads and verifies the native sherpa-onnx runtime.
func (s *Service) SpeechSetupRuntime() error {
	_, err := s.startSpeechTask("setup", "", false)
	return err
}

// SpeechPrepare downloads and verifies any missing native runtime and the selected model (+ silero-vad).
func (s *Service) SpeechPrepare(modelID string) error {
	_, err := s.startSpeechTask("prepare", modelID, false)
	return err
}

// SpeechInstallModel downloads and verifies modelID plus silero-vad.
func (s *Service) SpeechInstallModel(modelID string) error {
	_, err := s.startSpeechTask("model-install", modelID, false)
	return err
}

// SpeechVerifyModel runs full SHA-256 verification on modelID and silero-vad.
func (s *Service) SpeechVerifyModel(ctx context.Context, modelID string) error {
	if !s.beginJob() {
		return context.Canceled
	}
	defer s.workers.Done()
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	if ctrl.taskActive || ctrl.removing {
		ctrl.mu.Unlock()
		return speech.ErrBusy
	}
	ctrl.verifying++
	ctrl.mu.Unlock()
	defer func() { ctrl.mu.Lock(); ctrl.verifying--; ctrl.mu.Unlock() }()
	return s.ensureSpeechManager().VerifyModel(ctx, s.speechConfig(), modelID)
}

// SpeechRemoveModel deletes local files for modelID (retaining shared silero-vad).
func (s *Service) SpeechRemoveModel(modelID string) error {
	_, err := s.removeSpeechModel(modelID)
	return err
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
	// Even a partial filesystem failure can change model presence.
	if !errors.Is(err, speech.ErrBusy) && s.ctx.Err() == nil {
		_ = EventPodcastChanged.Broadcast("speech")
	}
	return changed, err
}

// SpeechCancelTask cancels any running runtime setup or model download.
func (s *Service) SpeechCancelTask() { s.speechTaskSnapshot(true) }

// Capture the exact task targeted by cancellation. The worker owns the
// terminal transition and keeps the reservation until cleanup finishes.
func (s *Service) speechTaskSnapshot(cancel bool) (speech.TaskProgress, error, bool) {
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	p, err := ctrl.taskState, ctrl.taskErr
	var stop context.CancelFunc
	if cancel {
		stop = ctrl.taskCancel
		ctrl.taskCancel = nil
	}
	ctrl.mu.Unlock()
	if stop != nil {
		stop()
	}
	return p, err, stop != nil
}

// ---- Podcast Live Subtitles IPC ----

// PodcastGetSubtitleState returns the current progressive transcription job state.
func (s *Service) PodcastGetSubtitleState() PodcastSubtitleState {
	return s.ensureSubtitles().getState()
}

// PodcastLoadTranscriptDetailed returns cached, partial, in-flight, or RSS-linked captions.
func (s *Service) PodcastLoadTranscriptDetailed(ctx context.Context, episodeID string) (PodcastTranscriptSnapshot, error) {
	return s.loadTranscriptSnapshot(ctx, episodeID, false)
}

// PodcastLoadFeedTranscript fetches RSS captions while protecting existing
// complete caches (e.g. explicit imports) and bypassing partial ASR checkpoints.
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
		return PodcastTranscriptSnapshot{
			EpisodeID: episodeID,
			Cues:      inFlight,
			Source:    "partial",
			Complete:  false,
			Job:       job,
		}, nil
	}
	// Feed captions write the same cache as imports and ASR. Reserve it
	// through the fetch so a late response cannot race a new transcription.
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
	// Read job state AFTER the potentially slow network fetch so late responses
	// do not report a stale pre-fetch status.
	return PodcastTranscriptSnapshot{
		EpisodeID: episodeID,
		Cues:      res.Cues,
		Source:    res.Source,
		Complete:  res.Complete,
		Job:       ctrl.getState(),
	}, nil
}

// PodcastStartTranscription launches progressive seekable ASR for episodeID.
func (s *Service) PodcastStartTranscription(episodeID string, startPositionMs int64) (PodcastSubtitleState, error) {
	return s.startTranscription(s.ctx, episodeID, startPositionMs, false)
}

var (
	errAlreadyTranscribing  = errors.New("already transcribing")
	errAlreadyComplete      = errors.New("already complete")
	errUnreadableTranscript = errors.New("unreadable transcript")
)

// Only the interactive UI may explicitly regenerate a complete transcript.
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
		// Control clients remain scoped to subscribed podcasts only.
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

	ctrl := s.ensureSubtitles()
	coord := s.ensureEpisodeCoordinator()

	// Reserve the single global transcription slot AND the per-episode
	// OpTranscription lock BEFORE running CheckAvailable so concurrent
	// downloads, removals, auto-cleanup, or imports cannot race during preflight.
	jobCtx, jobCancel := context.WithCancel(s.ctx)
	ctrl.mu.Lock()
	if ctrl.active {
		st := ctrl.state
		err := podcast.ErrSubtitleBusy
		if protectComplete && ctrl.episodeID == ep.ID {
			err = errAlreadyTranscribing
		}
		ctrl.mu.Unlock()
		jobCancel()
		return st, err
	}
	if ctrl.taskActive || ctrl.removing {
		ctrl.mu.Unlock()
		jobCancel()
		return PodcastSubtitleState{}, speech.ErrBusy
	}
	if err := coord.TryAcquire(ep.ID, podcast.OpTranscription); err != nil {
		ctrl.mu.Unlock()
		jobCancel()
		return PodcastSubtitleState{}, err
	}
	ctrl.active = true
	ctrl.preparing = true
	ctrl.episodeID = ep.ID
	ctrl.media = ep.Media()
	ctrl.cancel = jobCancel
	ctrl.mu.Unlock()

	releaseSlot := func() {
		coord.Release(ep.ID, podcast.OpTranscription)
		ctrl.mu.Lock()
		ctrl.active = false
		ctrl.preparing = false
		ctrl.episodeID = ""
		ctrl.media = model.PodcastEpisodeMedia{}
		ctrl.cancel = nil
		ctrl.doneCh = nil
		ctrl.follower = nil
		ctrl.inFlightCues = nil
		ctrl.mu.Unlock()
		jobCancel()
	}

	// An import, feed fetch or earlier job could have finished since the
	// initial control query. Recheck while holding the episode reservation.
	if protectComplete {
		cache, found, err := podcast.CachedSearchCues(s.podcastDataDir(), ep.PodcastEpisode)
		if err != nil {
			releaseSlot()
			return PodcastSubtitleState{}, errUnreadableTranscript
		}
		if found && cache.Complete {
			releaseSlot()
			return PodcastSubtitleState{}, errAlreadyComplete
		}
	}

	cfg := s.speechConfig()
	mgr := s.ensureSpeechManager()
	checkFn := s.subtitleCheckFn
	if checkFn == nil {
		checkFn = func(ctx context.Context, c speech.Config) error {
			return mgr.CheckAvailable(ctx, c)
		}
	}
	// Honor the caller deadline during preflight only. The accepted job
	// belongs to the desktop and survives IPC request teardown.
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

	// Only fall back to persisted ep.PositionMs when caller omits position (< 0);
	// explicit 0 must prioritize the start of the episode.
	if startPositionMs < 0 {
		startPositionMs = ep.PositionMs
	}
	follower := podcast.NewProgressiveFollower(ep.PodcastEpisode, startPositionMs)

	ctrl.mu.Lock()
	ctrl.revision++
	initialState := PodcastSubtitleState{
		Revision:     ctrl.revision,
		EpisodeID:    ep.ID,
		EpisodeTitle: ep.Title,
		Status:       "loading",
		PositionMs:   follower.PositionMs(),
	}
	doneCh := make(chan struct{})
	ctrl.preparing = false
	ctrl.doneCh = doneCh
	ctrl.follower = follower
	ctrl.state = initialState
	ctrl.inFlightCues = nil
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
			verifyLocalFn = func() error {
				return s.verifyLocalAudioForTranscription(ep.ID, expected)
			}
		}

		cues, genErr := generateFn(jobCtx, podcast.ProgressiveParams{
			DataDir:            s.podcastDataDir(),
			Store:              s.store,
			SpeechConfig:       cfg,
			SpeechManager:      mgr,
			Episode:            ep.PodcastEpisode,
			Follower:           follower,
			ResolveRemoteURL:   resolveRemote,
			LocalInputPath:     localInputPath,
			VerifyLocalMediaFn: verifyLocalFn,
			OnCues: func(reset bool, batch []model.PodcastTranscriptCue) {
				ctrl.mu.Lock()
				if reset {
					cp := make([]model.PodcastTranscriptCue, len(batch))
					copy(cp, batch)
					ctrl.inFlightCues = cp
				} else if len(batch) > 0 {
					ctrl.inFlightCues = insertSortedCues(ctrl.inFlightCues, batch)
				}
				ctrl.revision++
				ctrl.state.Revision = ctrl.revision
				ctrl.state.CueCount = len(ctrl.inFlightCues)
				if !reset && ctrl.state.Status == "loading" {
					ctrl.state.Status = "generating"
				}
				st := ctrl.state
				ctrl.mu.Unlock()

				emitBatch := batch
				if emitBatch == nil {
					emitBatch = []model.PodcastTranscriptCue{}
				}
				s.emitSubtitleCues(PodcastSubtitleCuesEvent{
					EpisodeID: ep.ID,
					Reset:     reset,
					Cues:      emitBatch,
					Source:    "partial",
					Complete:  false,
				})
				s.notifyTranslationCues(ep.ID, ep.Media(), reset, emitBatch)
				s.emitSubtitleState(st)
			},
			OnProgress: func(p podcast.ProgressiveProgress) {
				ctrl.mu.Lock()
				ctrl.revision++
				ctrl.state.Revision = ctrl.revision
				ctrl.state.Status = "generating"
				ctrl.state.PositionMs = p.PositionMs
				ctrl.state.CoveredWindows = p.CoveredWindows
				ctrl.state.TotalWindows = p.TotalWindows
				ctrl.state.CueCount = p.CueCount
				st := ctrl.state
				ctrl.mu.Unlock()
				s.emitSubtitleState(st)
			},
		})

		// Prepare the authoritative post-job cues while OpTranscription is still
		// held so no concurrent import can interleave before restoration.
		// All-silent ASR (genErr == nil && len(cues) == 0) does not overwrite an
		// existing complete cache on disk, so restore whatever actually persisted.
		var finalCuesEv PodcastSubtitleCuesEvent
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
			finalCuesEv = PodcastSubtitleCuesEvent{
				EpisodeID: ep.ID,
				Reset:     true,
				Cues:      restoredCues,
				Source:    restored.Source,
				Complete:  restored.Complete,
			}
		} else {
			finalCuesEv = PodcastSubtitleCuesEvent{
				EpisodeID: ep.ID,
				Reset:     true,
				Cues:      cues,
				Source:    "local-asr",
				Complete:  true,
			}
		}

		// 1. Emit final Reset:true cues while OpTranscription and ctrl.active are
		// still held (and ctrl.inFlightCues is still populated), so no concurrent
		// import or new job can race ahead and get overwritten by finalCuesEv.
		// If a local audio file changed/vanished during ASR, immediately tear down
		// stale playback and translation without self-waiting on doneCh.
		localStillValid := localItem == nil || (!errors.Is(genErr, podcast.ErrSubtitleChanged) && s.verifyLocalAudioForTranscription(ep.ID, *localItem) == nil)
		if localStillValid {
			s.emitSubtitleCues(finalCuesEv)
			s.notifyTranslationCues(ep.ID, ep.Media(), true, finalCuesEv.Cues)
		} else {
			s.handleLocalAudioChangedDuringASR(ep.ID)
		}

		// 2. Release OpTranscription BEFORE clearing ctrl.active so any caller
		// observing Status=="done"/cancelled/failed can immediately start a new
		// job without hitting a spurious ErrSubtitleBusy.
		coord.Release(ep.ID, podcast.OpTranscription)

		// 3. Atomically publish terminal state and mark the slot inactive so any
		// reader observing the terminal state reads persisted cues instead of an
		// empty in-flight snapshot.
		ctrl.mu.Lock()
		ctrl.revision++
		final := ctrl.state
		final.Revision = ctrl.revision
		if genErr != nil {
			if errors.Is(genErr, context.Canceled) {
				final.Status = "cancelled"
				final.Error = ""
			} else {
				final.Status = "failed"
				final.Error = genErr.Error()
			}
			final.CueCount = len(finalCuesEv.Cues)
		} else {
			final.Status = "done"
			final.CueCount = len(finalCuesEv.Cues)
			final.Error = ""
			if final.TotalWindows > 0 {
				final.CoveredWindows = final.TotalWindows
			}
		}
		ctrl.state = final
		ctrl.active = false
		ctrl.preparing = false
		ctrl.episodeID = ""
		ctrl.media = model.PodcastEpisodeMedia{}
		ctrl.cancel = nil
		ctrl.doneCh = nil
		ctrl.follower = nil
		ctrl.inFlightCues = nil
		ctrl.mu.Unlock()

		// 4. Emit terminal state after the slot and coordinator lock are released.
		s.emitSubtitleState(final)

		s.powerChanged()
		if s.podcastMgr != nil {
			s.podcastMgr.Wake()
		}
	}()

	return initialState, nil
}

// PodcastCancelTranscription cancels the active podcast transcription job.
// If episodeID is non-empty, only cancels when it matches the active job.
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
	cancel := ctrl.cancel
	doneCh := ctrl.doneCh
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

// PodcastSubtitleFollow updates the prioritized playback timestamp for both
// active progressive transcription AND active real-time subtitle translation
// (including when no ASR job is running, e.g. RSS/imported/completed captions).
func (s *Service) PodcastSubtitleFollow(episodeID string, positionMs int64) {
	s.ensureTranslation().follow(episodeID, positionMs)
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	active := ctrl.active && !ctrl.preparing && ctrl.episodeID == episodeID
	follower := ctrl.follower
	media := ctrl.media
	ctrl.mu.Unlock()
	if active && follower != nil {
		follower.Follow(episodeID, media, positionMs)
	}
}

// PodcastExportTranscriptDialog exports an episode's loaded/partial/in-flight
// cues to a user-selected UTF-8 .vtt or .srt file. Returns "" if cancelled.
func (s *Service) PodcastExportTranscriptDialog(episodeID string) (string, error) {
	return s.PodcastExportTranscriptWithModeDialog(episodeID, "original", "")
}

func sanitizeExportName(title string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(title) {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte('_')
		default:
			if r >= 0x20 {
				b.WriteRune(r)
			}
		}
		if b.Len() >= 80 {
			break
		}
	}
	out := strings.Trim(strings.TrimSpace(b.String()), ".")
	if out == "" {
		return "subtitles"
	}
	return out
}

func insertSortedCues(dst []model.PodcastTranscriptCue, incoming []model.PodcastTranscriptCue) []model.PodcastTranscriptCue {
	return podcast.MergeSortedCues(dst, incoming)
}
