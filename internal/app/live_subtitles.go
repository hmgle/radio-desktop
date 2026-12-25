package app

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/audio"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/icy"
	"radio-desktop/internal/liveaudio"
	"radio-desktop/internal/model"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/translate"
)

const (
	livePollInterval         = 250 * time.Millisecond
	liveCueRetentionMs       = 10 * 60 * 1000 // keep recent 10 minutes of cues in memory
	liveMaxCues              = 800
	liveASRChunkFrames48k    = 1536 // 512 samples at 16 kHz = exact Silero VAD window
	liveTranslateQueueCap    = 32
	liveMaxReconnects        = 6
	liveReconnectWindow      = 60 * time.Second
	liveAttemptsPerCand      = 3
	livePlaybackStateIdle    = "idle"
	livePlaybackStateConn    = "connecting"
	livePlaybackStateBuf     = "buffering"
	livePlaybackStatePlay    = "playing"
	livePlaybackStatePause   = "paused"
	livePlaybackStateFailed  = "failed"
	liveTailDrainGraceMargin = 2 * time.Second
)

var liveBackoffSchedule = []time.Duration{
	1 * time.Second,
	3 * time.Second,
	7 * time.Second,
}

// LiveSubtitleState reports the lifecycle, buffering, timeline clock, and ASR
// status of an active delayed synchronized live radio subtitle session.
type LiveSubtitleState struct {
	Revision         uint64 `json:"revision"`
	SessionID        uint64 `json:"sessionId"`
	StationUUID      string `json:"stationUuid"`
	StationName      string `json:"stationName"`
	Active           bool   `json:"active"`
	State            string `json:"state"` // "idle" | "connecting" | "buffering" | "playing" | "paused" | "failed"
	BufferedMs       int64  `json:"bufferedMs"`
	TargetDelayMs    int64  `json:"targetDelayMs"`
	PositionMs       int64  `json:"positionMs"`
	LagMs            int64  `json:"lagMs"`
	OverflowCount    uint64 `json:"overflowCount"`
	IngestKind       string `json:"ingestKind,omitempty"`
	ASRStatus        string `json:"asrStatus"` // "idle" | "loading" | "listening" | "decoding" | "failed"
	ASRError         string `json:"asrError,omitempty"`
	ModelID          string `json:"modelId,omitempty"`
	SlowModelWarning bool   `json:"slowModelWarning,omitempty"`
	Error            string `json:"error,omitempty"`
}

// LiveSubtitleCuesEvent streams live radio transcript cues.
type LiveSubtitleCuesEvent struct {
	SessionID uint64                       `json:"sessionId"`
	Reset     bool                         `json:"reset"`
	Cues      []model.PodcastTranscriptCue `json:"cues"`
}

// LiveSubtitleTranslationEvent streams low-latency single-cue translations for live radio.
type LiveSubtitleTranslationEvent struct {
	SessionID uint64            `json:"sessionId"`
	Reset     bool              `json:"reset"`
	PackID    string            `json:"packId,omitempty"`
	Entries   map[string]string `json:"entries"`
}

// LiveSubtitleSnapshot returns the full current state, cues, and translations.
type LiveSubtitleSnapshot struct {
	State             LiveSubtitleState            `json:"state"`
	Cues              []model.PodcastTranscriptCue `json:"cues"`
	TranslationPackID string                       `json:"translationPackId,omitempty"`
	Translations      map[string]string            `json:"translations"`
}

var (
	EventLiveSubtitleState       = mygo.NewEvent[LiveSubtitleState]("liveSubtitleState")
	EventLiveSubtitleCues        = mygo.NewEvent[LiveSubtitleCuesEvent]("liveSubtitleCues")
	EventLiveSubtitleTranslation = mygo.NewEvent[LiveSubtitleTranslationEvent]("liveSubtitleTranslation")
)

type liveRecognizerHandle interface {
	Feed(startSample16k uint64, samples []float32) bool
	Events() <-chan speech.LiveEvent
	Close() error
}

type liveIngestRequest struct {
	CandidateURL string
	RelayURL     string
	IsHLS        bool
	Tuning       liveaudio.Tuning
	SpeechCfg    speech.Config
}

type liveTranslateJob struct {
	gen uint64
	cue model.PodcastTranscriptCue
}

type liveSubtitleController struct {
	svc *Service

	// lifecycleMu serializes start() and stop() so a slow stop from session A
	// can never interleave with or overwrite a newly started session B.
	lifecycleMu sync.Mutex

	mu            sync.Mutex
	active        bool
	runID         uint64
	timelineGen   uint64
	cancel        context.CancelFunc
	doneCh        chan struct{}
	player        *liveaudio.DelayedPlayer
	volume        float64 // [0, 1]
	muted         bool
	desiredPaused bool
	state         LiveSubtitleState
	cues          []model.PodcastTranscriptCue
	translations  map[string]string
	transPackID   string
	translateCh   chan liveTranslateJob

	// Optional hooks for deterministic unit testing and ingest customization.
	ingestFactory     func(ctx context.Context, req liveIngestRequest) (liveaudio.Ingest, error)
	backendFactory    func(dec audio.Decoder) liveaudio.PlaybackBackend
	recognizerFactory func(ctx context.Context, cfg speech.Config, opts speech.LiveStartOptions) (liveRecognizerHandle, error)
	stateHook         func(LiveSubtitleState)
	cuesHook          func(LiveSubtitleCuesEvent)
	translationHook   func(LiveSubtitleTranslationEvent)
	retryBackoffs     []time.Duration
}

func newLiveSubtitleController(svc *Service) *liveSubtitleController {
	return &liveSubtitleController{
		svc:          svc,
		volume:       0.8,
		state:        LiveSubtitleState{State: livePlaybackStateIdle, ASRStatus: "idle"},
		translations: map[string]string{},
	}
}

func (s *Service) ensureLiveSubtitles() *liveSubtitleController {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.liveSubtitles == nil {
		s.liveSubtitles = newLiveSubtitleController(s)
	}
	return s.liveSubtitles
}

func (s *Service) stopLiveSubtitleSession() {
	s.mu.Lock()
	ctrl := s.liveSubtitles
	s.mu.Unlock()
	if ctrl != nil {
		ctrl.stop()
	}
}

// stopLiveSubtitleBeforeSession stops any live subtitle session strictly older
// than minSessionID so concurrent newer selections/starts are never disturbed.
func (s *Service) stopLiveSubtitleBeforeSession(minSessionID uint64) {
	s.mu.Lock()
	ctrl := s.liveSubtitles
	s.mu.Unlock()
	if ctrl != nil {
		ctrl.stopBeforeSession(minSessionID)
	}
}

func (s *Service) notifyLiveSubtitleSettings(next Settings) {
	s.mu.Lock()
	ctrl := s.liveSubtitles
	s.mu.Unlock()
	if ctrl != nil {
		ctrl.onSettingsChanged(next)
	}
}

// EffectiveLiveSubtitleModel resolves the speech model used for live radio
// subtitles: explicit live setting if configured, otherwise the global model.
func (s *Service) EffectiveLiveSubtitleModel(st Settings) string {
	if m := strings.TrimSpace(st.LiveSubtitleModel); m != "" {
		return m
	}
	if m := strings.TrimSpace(st.SubtitleModel); m != "" {
		return m
	}
	return speech.DefaultModelID
}

// StartLiveSubtitlePlayback activates delayed synchronized live playback and
// streaming local ASR for the currently selected radio station. Session
// validation and handoff are performed atomically under lifecycleMu -> s.mu so
// stale requests can never stop or overwrite a newer selection.
func (s *Service) StartLiveSubtitlePlayback(sessionID uint64) (LiveSubtitleSnapshot, error) {
	ctrl := s.ensureLiveSubtitles()
	snap, err := ctrl.startValidated(sessionID)
	if err != nil {
		return LiveSubtitleSnapshot{}, err
	}
	s.np.announce()
	s.powerChanged()
	s.uiChanged()
	return snap, nil
}

// StopLiveSubtitlePlayback stops delayed live playback and streaming ASR.
// When sessionID > 0, only stops if the active live session matches or is
// older than sessionID so an out-of-order stop for an earlier station cannot
// disturb a newly started live session.
func (s *Service) StopLiveSubtitlePlayback(sessionID uint64) error {
	s.mu.Lock()
	ctrl := s.liveSubtitles
	currentSessionID := s.sessionID
	s.mu.Unlock()
	if ctrl == nil {
		return nil
	}
	target := sessionID
	if target == 0 {
		target = currentSessionID
	}
	stoppedSession := ctrl.stopMatchingOrOlder(target)
	if stoppedSession != 0 && stoppedSession == currentSessionID {
		s.syncLiveServiceState(stoppedSession, livePlaybackStateIdle)
	}
	return nil
}

// ToggleLiveSubtitlePause toggles pause/resume on the active delayed live player.
// When sessionID > 0, stale requests targeting a different session are ignored.
func (s *Service) ToggleLiveSubtitlePause(sessionID uint64) (LiveSubtitleState, error) {
	ctrl := s.ensureLiveSubtitles()
	return ctrl.togglePause(sessionID)
}

// JumpLiveSubtitleToLive seeks the delayed live player back to the target live delay edge.
// When sessionID > 0, stale requests targeting a different session are ignored.
func (s *Service) JumpLiveSubtitleToLive(sessionID uint64) (LiveSubtitleState, error) {
	ctrl := s.ensureLiveSubtitles()
	return ctrl.jumpToLive(sessionID)
}

// SetLiveSubtitleVolume updates the native delayed live player's volume (0..100) and mute state.
func (s *Service) SetLiveSubtitleVolume(volume int, muted bool) error {
	if volume < 0 {
		volume = 0
	}
	if volume > 100 {
		volume = 100
	}
	ctrl := s.ensureLiveSubtitles()
	ctrl.setVolume(float64(volume)/100.0, muted)
	return nil
}

// GetLiveSubtitleSnapshot returns the latest delayed live playback & subtitle snapshot.
func (s *Service) GetLiveSubtitleSnapshot() LiveSubtitleSnapshot {
	s.mu.Lock()
	ctrl := s.liveSubtitles
	s.mu.Unlock()
	if ctrl == nil {
		return LiveSubtitleSnapshot{
			State:        LiveSubtitleState{State: livePlaybackStateIdle, ASRStatus: "idle"},
			Cues:         []model.PodcastTranscriptCue{},
			Translations: map[string]string{},
		}
	}
	return ctrl.snapshot()
}

// syncLiveServiceState mirrors the delayed live engine's playback state into
// Service.playbackState, OS NowPlaying, power keep-running, and UI/CLI status.
func (s *Service) syncLiveServiceState(sessionID uint64, state string) {
	if sessionID == 0 {
		return
	}
	mapped := state
	if mapped == livePlaybackStateBuf {
		mapped = livePlaybackStateConn
	}
	s.mu.Lock()
	if s.closing || s.sessionID != sessionID {
		s.mu.Unlock()
		return
	}
	if s.playbackState == mapped {
		s.mu.Unlock()
		return
	}
	s.playbackState = mapped
	switch mapped {
	case livePlaybackStatePlay, livePlaybackStateConn:
		s.np.setState(mygo.PlaybackPlaying)
	case livePlaybackStatePause:
		s.np.setState(mygo.PlaybackPaused)
	default: // idle, failed
		s.np.setState(mygo.PlaybackStopped)
	}
	s.mu.Unlock()

	s.np.announce()
	s.powerChanged()
	s.uiChanged()
}

func (c *liveSubtitleController) snapshot() LiveSubtitleSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	cues := make([]model.PodcastTranscriptCue, len(c.cues))
	copy(cues, c.cues)
	tr := make(map[string]string, len(c.translations))
	for k, v := range c.translations {
		tr[k] = v
	}
	return LiveSubtitleSnapshot{
		State:             c.state,
		Cues:              cues,
		TranslationPackID: c.transPackID,
		Translations:      tr,
	}
}

func (c *liveSubtitleController) setVolume(vol float64, muted bool) {
	c.mu.Lock()
	c.volume = vol
	c.muted = muted
	p := c.player
	c.mu.Unlock()
	if p != nil {
		p.SetVolume(vol, muted)
	}
}

func (c *liveSubtitleController) onSettingsChanged(st Settings) {
	c.mu.Lock()
	if !c.active {
		c.mu.Unlock()
		return
	}
	sessionID := c.state.SessionID
	c.timelineGen++
	gen := c.timelineGen
	if st.SubtitleTranslationMode == translate.ModeOff {
		c.translations = map[string]string{}
		c.transPackID = ""
		c.mu.Unlock()
		c.emitTranslation(LiveSubtitleTranslationEvent{
			SessionID: sessionID,
			Reset:     true,
			Entries:   map[string]string{},
		})
		return
	}
	c.translations = map[string]string{}
	c.transPackID = ""
	recent := make([]model.PodcastTranscriptCue, 0, min(len(c.cues), 8))
	if len(c.cues) > 0 {
		start := max(0, len(c.cues)-8)
		recent = append(recent, c.cues[start:]...)
	}
	ch := c.translateCh
	c.mu.Unlock()

	c.emitTranslation(LiveSubtitleTranslationEvent{
		SessionID: sessionID,
		Reset:     true,
		Entries:   map[string]string{},
	})
	if ch != nil {
		for _, cue := range recent {
			c.enqueueTranslation(ch, gen, cue)
		}
	}
}

// stop cancels the active session (if any), waits for its goroutines to finish
// cleanly under lifecycleMu, and emits idle only if no newer run superseded it.
// Returns the stopped sessionID (or 0 if none was active).
func (c *liveSubtitleController) stop() uint64 {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	return c.stopSerialized()
}

func (c *liveSubtitleController) stopBeforeSession(minSessionID uint64) uint64 {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.mu.Lock()
	curSession := c.state.SessionID
	hasSession := c.active || c.state.Active || c.state.State != livePlaybackStateIdle
	c.mu.Unlock()
	if !hasSession || (minSessionID > 0 && curSession >= minSessionID) {
		return 0
	}
	return c.stopSerialized()
}

func (c *liveSubtitleController) stopMatchingOrOlder(maxSessionID uint64) uint64 {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.mu.Lock()
	curSession := c.state.SessionID
	hasSession := c.active || c.state.Active || c.state.State != livePlaybackStateIdle
	c.mu.Unlock()
	if !hasSession {
		return 0
	}
	if maxSessionID > 0 && curSession > maxSessionID {
		return 0
	}
	return c.stopSerialized()
}

// startValidated acquires lifecycleMu, validates session ownership against
// Service under s.mu (strict lock order: lifecycleMu -> s.mu -> c.mu), stops
// any prior run, and commits the new live session atomically.
func (c *liveSubtitleController) startValidated(sessionID uint64) (LiveSubtitleSnapshot, error) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.svc.mu.Lock()
	if c.svc.closing {
		c.svc.mu.Unlock()
		return LiveSubtitleSnapshot{}, context.Canceled
	}
	if c.svc.selected.SessionID == 0 || len(c.svc.selected.Candidates) == 0 {
		c.svc.mu.Unlock()
		return LiveSubtitleSnapshot{}, errors.New("radio:noPlayableURL")
	}
	if sessionID != 0 && sessionID != c.svc.sessionID {
		c.svc.mu.Unlock()
		return LiveSubtitleSnapshot{}, errors.New("radio:staleSession")
	}
	info := c.svc.selected
	sc := c.svc.detachSidecarLocked()
	c.svc.playbackState = "connecting"
	c.svc.np.setState(mygo.PlaybackPlaying)
	c.svc.mu.Unlock()

	stopSidecar(sc)
	return c.startSerialized(info)
}

func (c *liveSubtitleController) stopSerialized() uint64 {
	c.mu.Lock()
	cancel := c.cancel
	done := c.doneCh
	stoppedRunID := c.runID
	stoppedSessionID := c.state.SessionID
	wasActive := c.active || c.state.Active || c.state.State != livePlaybackStateIdle
	c.cancel = nil
	c.doneCh = nil
	c.active = false
	c.desiredPaused = false
	c.player = nil
	c.translateCh = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}

	c.svc.ensureSubtitles().setLiveActive(false)

	if wasActive {
		c.mu.Lock()
		if c.runID != stoppedRunID {
			c.mu.Unlock()
			return stoppedSessionID
		}
		c.cues = nil
		c.translations = map[string]string{}
		c.transPackID = ""
		c.state.Revision++
		c.state = LiveSubtitleState{
			Revision:  c.state.Revision,
			SessionID: stoppedSessionID,
			Active:    false,
			State:     livePlaybackStateIdle,
			ASRStatus: "idle",
		}
		st := c.state
		c.mu.Unlock()
		c.emitState(st)
		c.emitCues(LiveSubtitleCuesEvent{SessionID: stoppedSessionID, Reset: true, Cues: []model.PodcastTranscriptCue{}})
		c.emitTranslation(LiveSubtitleTranslationEvent{SessionID: stoppedSessionID, Reset: true, Entries: map[string]string{}})
	}
	return stoppedSessionID
}

func (c *liveSubtitleController) startSerialized(info PlayInfo) (LiveSubtitleSnapshot, error) {
	c.stopSerialized()

	settings := c.svc.GetSettings()
	modelID := c.svc.EffectiveLiveSubtitleModel(settings)
	tuning := liveaudio.DefaultTuning(settings.LiveSubtitleDelaySecs, settings.LiveSubtitlePauseBufferSecs)

	ctx, cancel := context.WithCancel(c.svc.ctx)
	doneCh := make(chan struct{})
	trCh := make(chan liveTranslateJob, liveTranslateQueueCap)

	c.mu.Lock()
	c.runID++
	runID := c.runID
	c.timelineGen++
	c.active = true
	c.desiredPaused = false
	c.cancel = cancel
	c.doneCh = doneCh
	c.translateCh = trCh
	c.cues = nil
	c.translations = map[string]string{}
	c.transPackID = ""
	c.state.Revision++
	c.state = LiveSubtitleState{
		Revision:         c.state.Revision,
		SessionID:        info.SessionID,
		StationUUID:      info.Station.StationUUID,
		StationName:      info.Station.Name,
		Active:           true,
		State:            livePlaybackStateConn,
		TargetDelayMs:    liveaudio.FramesToMs(tuning.DelayFrames()),
		ASRStatus:        "loading",
		ModelID:          modelID,
		SlowModelWarning: speech.IsSlowForLive(modelID),
	}
	snap := LiveSubtitleSnapshot{
		State:        c.state,
		Cues:         []model.PodcastTranscriptCue{},
		Translations: map[string]string{},
	}
	c.mu.Unlock()

	c.emitState(snap.State)
	c.emitCues(LiveSubtitleCuesEvent{SessionID: info.SessionID, Reset: true, Cues: []model.PodcastTranscriptCue{}})
	c.emitTranslation(LiveSubtitleTranslationEvent{SessionID: info.SessionID, Reset: true, Entries: map[string]string{}})

	go c.runSession(ctx, runID, info, tuning, modelID, trCh, doneCh)
	return snap, nil
}

func (c *liveSubtitleController) togglePause(expectedSessionID uint64) (LiveSubtitleState, error) {
	c.mu.Lock()
	if !c.active || (expectedSessionID != 0 && c.state.SessionID != expectedSessionID) {
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	runID := c.runID
	sessionID := c.state.SessionID
	nextPaused := !c.desiredPaused
	c.desiredPaused = nextPaused
	p := c.player
	if p == nil {
		if nextPaused {
			c.state.State = livePlaybackStatePause
		} else {
			c.state.State = livePlaybackStateConn
		}
		c.state.Revision++
		st := c.state
		c.mu.Unlock()
		if nextPaused {
			c.svc.syncLiveServiceState(sessionID, livePlaybackStatePause)
		} else {
			c.svc.syncLiveServiceState(sessionID, livePlaybackStateConn)
		}
		c.emitState(st)
		return st, nil
	}
	c.mu.Unlock()

	if nextPaused {
		p.Pause()
		c.svc.syncLiveServiceState(sessionID, livePlaybackStatePause)
	} else {
		p.Resume()
		c.svc.syncLiveServiceState(sessionID, livePlaybackStatePlay)
	}

	pst := p.Poll()
	return c.applyPlayerState(runID, sessionID, pst, "", true), nil
}

func (c *liveSubtitleController) jumpToLive(expectedSessionID uint64) (LiveSubtitleState, error) {
	c.mu.Lock()
	if !c.active || c.player == nil || (expectedSessionID != 0 && c.state.SessionID != expectedSessionID) {
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	runID := c.runID
	sessionID := c.state.SessionID
	c.desiredPaused = false
	p := c.player
	c.mu.Unlock()

	if err := p.JumpToLive(); err != nil {
		return c.snapshot().State, err
	}
	c.svc.syncLiveServiceState(sessionID, livePlaybackStatePlay)
	pst := p.Poll()
	return c.applyPlayerState(runID, sessionID, pst, "", true), nil
}

func (c *liveSubtitleController) runSession(
	ctx context.Context,
	runID uint64,
	info PlayInfo,
	tuning liveaudio.Tuning,
	modelID string,
	trCh chan liveTranslateJob,
	doneCh chan struct{},
) {
	// Cancel translation loop on EVERY exit path (failure exhaustion, cancel,
	// or normal exit) BEFORE waiting on trDone, then release doneCh and locks.
	sessionCtx, sessionCancel := context.WithCancel(ctx)
	trDone := make(chan struct{})
	go func() {
		defer close(trDone)
		c.runTranslationLoop(sessionCtx, runID, info.SessionID, trCh)
	}()
	defer func() {
		sessionCancel()
		<-trDone
		c.mu.Lock()
		if c.runID == runID {
			c.svc.ensureSubtitles().setLiveActive(false)
		}
		c.mu.Unlock()
		close(doneCh)
	}()

	candIdx := 0
	candFails := 0
	var reconnects []time.Time
	reportedStarted := false

	for {
		if sessionCtx.Err() != nil {
			return
		}
		if candIdx >= len(info.Candidates) {
			c.setFailed(runID, info.SessionID, "radio:errorDisconnected")
			return
		}
		candidate := info.Candidates[candIdx]
		c.resetTimelineForReconnect(runID, info.SessionID)

		speechCfg := c.svc.speechConfig()
		speechCfg.Model = modelID
		if modelID == "sensevoice-small-yue-int8" {
			speechCfg.Language = "yue"
		} else if modelID == "qwen3-asr-0.6b-int8" {
			speechCfg.Language = "auto"
		}

		isHLS := info.Station.HLS == 1 || isHLSStreamURL(candidate)
		relayURL := ""
		if c.svc.network != nil {
			rurl, rerr := c.svc.network.RelayStreamURL(candidate, isHLS)
			if rerr != nil {
				// In explicit manual/direct proxy modes, never bypass the relay
				// policy by silently falling back to an unproxied URL.
				if c.svc.networkCfg.Mode != "" && c.svc.networkCfg.Mode != "auto" {
					log.Printf("live subtitle relay error (%s): %v", hostOf(candidate), speech.RedactURLs(rerr.Error()))
					candFails++
					if !c.waitRetry(sessionCtx, runID, info.SessionID, &candIdx, &candFails, &reconnects, len(info.Candidates), "radio:errorNetwork") {
						return
					}
					continue
				}
				relayURL = candidate
			} else {
				relayURL = rurl
			}
		} else {
			relayURL = candidate
		}

		ingest, err := c.openIngest(sessionCtx, liveIngestRequest{
			CandidateURL: candidate,
			RelayURL:     relayURL,
			IsHLS:        isHLS,
			Tuning:       tuning,
			SpeechCfg:    speechCfg,
		})
		if err != nil {
			if sessionCtx.Err() != nil {
				return
			}
			log.Printf("live subtitle ingest start failed (%s): %s", hostOf(candidate), speech.RedactURLs(err.Error()))
			candFails++
			if !c.waitRetry(sessionCtx, runID, info.SessionID, &candIdx, &candFails, &reconnects, len(info.Candidates), err.Error()) {
				return
			}
			continue
		}

		c.mu.Lock()
		if !c.active || c.runID != runID {
			c.mu.Unlock()
			_ = ingest.Close()
			return
		}
		vol, muted, paused := c.volume, c.muted, c.desiredPaused
		backendFactory := c.backendFactory
		c.mu.Unlock()

		var opts []liveaudio.PlayerOption
		opts = append(opts,
			liveaudio.WithInitialVolume(vol, muted),
			liveaudio.WithInitialPaused(paused),
		)
		if backendFactory != nil {
			opts = append(opts, liveaudio.WithBackendFactory(backendFactory))
		}
		player := liveaudio.NewDelayedPlayer(ingest.Ring(), tuning, opts...)

		c.mu.Lock()
		if !c.active || c.runID != runID {
			c.mu.Unlock()
			player.Close()
			_ = ingest.Close()
			return
		}
		c.player = player
		c.state.IngestKind = string(ingest.Kind())
		c.mu.Unlock()

		// Launch asynchronous ASR worker independently of playback.
		asrCtx, asrCancel := context.WithCancel(sessionCtx)
		asrDone := make(chan struct{})
		go func() {
			defer close(asrDone)
			c.runASRLoop(asrCtx, runID, info.SessionID, ingest.Ring(), player, tuning, speechCfg, trCh)
		}()

		hadAudio, errMsg := c.drivePlaybackLoop(sessionCtx, runID, info, ingest, player, &reportedStarted)

		if sessionCtx.Err() == nil && ingest.Ring().Snapshot().EOF {
			// Upstream reached normal EOF: give runASRLoop a bounded grace
			// window to finish flushing the final utterance before tearing down.
			grace := time.NewTimer(3 * time.Second)
			select {
			case <-asrDone:
				grace.Stop()
				asrCancel()
			case <-sessionCtx.Done():
				grace.Stop()
				asrCancel()
				<-asrDone
			case <-grace.C:
				asrCancel()
				<-asrDone
			}
		} else {
			asrCancel()
			<-asrDone
		}
		player.Close()
		_ = ingest.Close()

		c.mu.Lock()
		if c.player == player {
			c.player = nil
		}
		c.mu.Unlock()

		if sessionCtx.Err() != nil {
			return
		}
		if hadAudio {
			candFails = 0
		}
		candFails++
		if !c.waitRetry(sessionCtx, runID, info.SessionID, &candIdx, &candFails, &reconnects, len(info.Candidates), errMsg) {
			return
		}
	}
}

func (c *liveSubtitleController) openIngest(ctx context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
	c.mu.Lock()
	factory := c.ingestFactory
	c.mu.Unlock()
	if factory != nil {
		return factory(ctx, req)
	}
	return c.defaultOpenIngest(ctx, req)
}

func (c *liveSubtitleController) defaultOpenIngest(ctx context.Context, req liveIngestRequest) (liveaudio.Ingest, error) {
	// Prefer zero-dependency pure-Go MP3 ingest (with inline ICY demux) for
	// non-HLS streams, automatically falling back to FFmpeg over the local
	// loopback relay for AAC/HE-AAC/Ogg/Opus/HLS streams.
	if !req.IsHLS {
		var transport *http.Transport
		if c.svc.network != nil {
			transport = c.svc.network.Transport
		}
		native, nativeErr := liveaudio.StartNativeMP3Ingest(ctx, liveaudio.NativeMP3Config{
			URL:       req.CandidateURL,
			UserAgent: buildinfo.UserAgent(),
			Transport: transport,
			Tuning:    req.Tuning,
		})
		if nativeErr == nil {
			return native, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		log.Printf("live native MP3 ingest fallback to ffmpeg (%s): %s", hostOf(req.CandidateURL), speech.RedactURLs(nativeErr.Error()))
	}

	urlToOpen := req.RelayURL
	if urlToOpen == "" {
		urlToOpen = req.CandidateURL
	}
	var env []string
	if strings.HasPrefix(urlToOpen, "http://127.0.0.1:") {
		// Ensure loopback relay connections never inherit an external HTTP proxy.
		env = stripProxyEnv(os.Environ())
	}
	ffmpegPath := strings.TrimSpace(req.SpeechCfg.FfmpegPath)
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	return liveaudio.StartFFmpegIngest(ctx, liveaudio.FFmpegConfig{
		FfmpegPath: speech.ResolveToolPath(ffmpegPath),
		URL:        urlToOpen,
		UserAgent:  buildinfo.UserAgent(),
		Env:        env,
		Tuning:     req.Tuning,
	})
}

func stripProxyEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToLower(key) {
		case "http_proxy", "https_proxy", "all_proxy", "no_proxy":
			continue
		}
		out = append(out, entry)
	}
	return append(out, "NO_PROXY=127.0.0.1,localhost")
}

func (c *liveSubtitleController) drivePlaybackLoop(
	ctx context.Context,
	runID uint64,
	info PlayInfo,
	ingest liveaudio.Ingest,
	player *liveaudio.DelayedPlayer,
	reportedStarted *bool,
) (hadAudio bool, errMsg string) {
	ticker := time.NewTicker(livePollInterval)
	defer ticker.Stop()

	var lastMeta icy.Meta
	hasMeta := false
	stallStart := time.Now()
	lastWritten := int64(0)
	var eofDrainDeadline time.Time

	for {
		select {
		case <-ctx.Done():
			return hadAudio, ""
		case <-ticker.C:
			pst := player.Poll()
			snap := ingest.Ring().Snapshot()

			if snap.WrittenFrames > lastWritten {
				lastWritten = snap.WrittenFrames
				stallStart = time.Now()
				hadAudio = true
			}

			if pst.Playing && !*reportedStarted {
				*reportedStarted = true
				if info.Station.StationUUID != "" {
					go func(uuid string) { _ = c.svc.ReportStarted(uuid) }(info.Station.StationUUID)
				}
			}

			// Emit frame-synchronized ICY metadata aligned to what is actually heard.
			if pst.Playing || pst.Paused {
				if meta, ok := ingest.Ring().MetaAtFrame(pst.PlaybackFrame); ok && (!hasMeta || meta != lastMeta) {
					lastMeta = meta
					hasMeta = true
					c.publishDelayedMeta(info.SessionID, meta)
				}
			}

			c.applyPlayerState(runID, info.SessionID, pst, string(ingest.Kind()), false)

			if snap.EOF {
				// If audio was actively playing and buffered tail frames remain,
				// drain them before triggering reconnect so audio is not cut off.
				// When paused, wait while buffered frames remain or reconnect silently
				// without auto-resuming once unpaused/exhausted.
				tailRemainingFrames := snap.WrittenFrames - pst.PlaybackFrame
				if pst.Playing && tailRemainingFrames > liveaudio.PlaybackRate/10 {
					if eofDrainDeadline.IsZero() {
						tailDur := time.Duration(liveaudio.FramesToMs(tailRemainingFrames))*time.Millisecond + liveTailDrainGraceMargin
						eofDrainDeadline = time.Now().Add(tailDur)
					}
					if time.Now().Before(eofDrainDeadline) {
						continue
					}
				}
				return hadAudio, snap.Error
			}
			if !pst.Paused && time.Since(stallStart) > 25*time.Second {
				return hadAudio, "radio:errorNetwork"
			}
		}
	}
}

func (c *liveSubtitleController) publishDelayedMeta(sessionID uint64, meta icy.Meta) {
	publicMeta := meta
	publicMeta.ArtworkURL = c.svc.mediaURL(meta.ArtworkURL)
	_ = EventICYMeta.Broadcast(PlaybackMeta{
		SessionID: sessionID,
		SourceID:  1,
		Meta:      publicMeta,
	})
	c.svc.np.setMeta(meta.Title, meta.ArtworkURL)
	c.svc.np.announce()
}

func (c *liveSubtitleController) runASRLoop(
	ctx context.Context,
	runID uint64,
	sessionID uint64,
	ring *liveaudio.SharedRing,
	player *liveaudio.DelayedPlayer,
	tuning liveaudio.Tuning,
	cfg speech.Config,
	trCh chan liveTranslateJob,
) {
	c.setASRStatus(runID, "loading", "")

	// Reserve speech write lock only while ASR is actively initializing or running.
	// If ASR fails (e.g. missing model), release the lock immediately so the user
	// can install the model in Settings while radio playback continues.
	c.svc.ensureSubtitles().setLiveActive(true)
	defer func() {
		c.mu.Lock()
		isCurrent := c.runID == runID
		c.mu.Unlock()
		if isCurrent {
			c.svc.ensureSubtitles().setLiveActive(false)
		}
	}()

	c.mu.Lock()
	recFactory := c.recognizerFactory
	c.mu.Unlock()

	var rec liveRecognizerHandle
	var err error
	opts := speech.LiveStartOptions{
		Epoch:     runID,
		DelaySecs: tuning.DelaySecs,
	}
	if recFactory != nil {
		rec, err = recFactory(ctx, cfg, opts)
	} else {
		rec, err = c.svc.ensureSpeechManager().OpenLiveRecognizer(ctx, cfg, opts)
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		// Release liveActive BEFORE publishing ASRStatus="failed" so any caller
		// reacting to the failed state can immediately install models.
		c.mu.Lock()
		isCurrent := c.runID == runID
		c.mu.Unlock()
		if isCurrent {
			c.svc.ensureSubtitles().setLiveActive(false)
		}
		c.setASRStatus(runID, "failed", err.Error())
		return
	}

	// Consume ASR events in parallel so reading stdout never stalls feeding stdin.
	// Use a dedicated child loopCtx so any worker error, EOF, or event-channel
	// closure immediately unblocks FeedContext and releases liveActive without
	// affecting playback.
	loopCtx, loopCancel := context.WithCancel(ctx)
	eventsDone := make(chan struct{})
	defer func() {
		loopCancel()
		_ = rec.Close()
		<-eventsDone
	}()
	c.setASRStatus(runID, "listening", "")

	go func() {
		defer close(eventsDone)
		defer loopCancel()
		for ev := range rec.Events() {
			if ctx.Err() != nil {
				return
			}
			switch ev.Type {
			case speech.LiveEventListening:
				c.setASRStatus(runID, "listening", "")
			case speech.LiveEventDecoding:
				c.setASRStatus(runID, "decoding", "")
			case speech.LiveEventSegment:
				c.appendCue(runID, sessionID, model.PodcastTranscriptCue{
					StartMs: ev.Segment.StartMs,
					EndMs:   ev.Segment.EndMs,
					Text:    ev.Segment.Text,
				}, trCh)
			case speech.LiveEventError:
				if ev.Err != nil && ctx.Err() == nil {
					c.mu.Lock()
					isCurrent := c.runID == runID
					c.mu.Unlock()
					if isCurrent {
						c.svc.ensureSubtitles().setLiveActive(false)
					}
					c.setASRStatus(runID, "failed", ev.Err.Error())
				}
				return
			case speech.LiveEventDone:
				return
			}
		}
	}()

	ds := liveaudio.NewDownsampler()
	stereoBuf := make([]float32, liveASRChunkFrames48k*liveaudio.PlaybackChannels)
	var monoBuf []float32
	cursor := liveaudio.AlignDownDecimation(ring.OldestFrame())

	type contextFeeder interface {
		FeedContext(ctx context.Context, startSample16k uint64, samples []float32) bool
	}
	type gracefulFinisher interface {
		Finish(ctx context.Context) error
	}
	ctxFeeder, hasCtxFeeder := rec.(contextFeeder)
	finisher, hasFinisher := rec.(gracefulFinisher)

	feedSamples := func(startSample16k uint64, samples []float32) bool {
		if len(samples) == 0 {
			return true
		}
		if hasCtxFeeder {
			return ctxFeeder.FeedContext(loopCtx, startSample16k, samples)
		}
		return rec.Feed(startSample16k, samples)
	}

	for {
		if loopCtx.Err() != nil {
			return
		}
		// Drop genuinely expired audio that the listener already passed > 2s ago.
		if player != nil {
			pst := player.Poll()
			if pst.Playing {
				expireFloor := pst.PlaybackFrame - int64(2*liveaudio.PlaybackRate)
				if expireFloor > cursor {
					jumpTo := max(liveaudio.AlignUpDecimation(ring.OldestFrame()), liveaudio.AlignUpDecimation(pst.PlaybackFrame-liveaudio.PlaybackRate))
					if jumpTo > cursor {
						cursor = jumpTo
						ds.Reset()
					}
				}
			}
		}

		res := ring.ReadFrames(cursor, stereoBuf, liveASRChunkFrames48k, 100*time.Millisecond)
		switch res.Status {
		case liveaudio.ReadData:
			usableFrames := int(liveaudio.AlignDownDecimation(int64(res.Frames)))
			if usableFrames == 0 {
				// If upstream hit EOF with 1-2 trailing frames (< 3), zero-pad
				// to one decimation step so the final sample is not lost.
				if ring.Snapshot().EOF && res.Frames > 0 {
					var padded [liveaudio.DecimationFactor * liveaudio.PlaybackChannels]float32
					copy(padded[:], stereoBuf[:res.Frames*liveaudio.PlaybackChannels])
					monoBuf = ds.ProcessStereoFloat32(padded[:], monoBuf)
					startSample16k := uint64(cursor / liveaudio.DecimationFactor)
					cursor += int64(res.Frames)
					if !feedSamples(startSample16k, monoBuf) {
						return
					}
					continue
				}
				time.Sleep(10 * time.Millisecond)
				continue
			}
			monoBuf = ds.ProcessStereoFloat32(stereoBuf[:usableFrames*liveaudio.PlaybackChannels], monoBuf)
			startSample16k := uint64(cursor / liveaudio.DecimationFactor)
			cursor += int64(usableFrames)
			if !feedSamples(startSample16k, monoBuf) {
				return
			}
		case liveaudio.ReadOverflow:
			cursor = liveaudio.AlignUpDecimation(res.OldestFrame)
			ds.Reset()
		case liveaudio.ReadTimeout:
			continue
		case liveaudio.ReadEOF:
			// Normal upstream EOF: flush the worker gracefully with a bounded
			// wait so trailing buffered speech emits its final segment.
			if hasFinisher && loopCtx.Err() == nil {
				finishCtx, finishCancel := context.WithTimeout(loopCtx, 3*time.Second)
				_ = finisher.Finish(finishCtx)
				finishCancel()
			}
			return
		case liveaudio.ReadCancelled:
			return
		}
	}
}

func (c *liveSubtitleController) appendCue(
	runID uint64,
	sessionID uint64,
	cue model.PodcastTranscriptCue,
	trCh chan liveTranslateJob,
) {
	if strings.TrimSpace(cue.Text) == "" || cue.EndMs <= cue.StartMs {
		return
	}
	c.mu.Lock()
	if !c.active || c.runID != runID {
		c.mu.Unlock()
		return
	}
	gen := c.timelineGen
	c.cues = append(c.cues, cue)
	trimmed := false
	cutoffMs := cue.EndMs - liveCueRetentionMs
	if cutoffMs > 0 {
		drop := 0
		for drop < len(c.cues) && c.cues[drop].EndMs < cutoffMs {
			drop++
		}
		if drop > 0 {
			copy(c.cues, c.cues[drop:])
			c.cues = c.cues[:len(c.cues)-drop]
			trimmed = true
		}
	}
	if len(c.cues) > liveMaxCues {
		drop := len(c.cues) - liveMaxCues
		copy(c.cues, c.cues[drop:])
		c.cues = c.cues[:liveMaxCues]
		trimmed = true
	}
	var payload []model.PodcastTranscriptCue
	if trimmed {
		payload = make([]model.PodcastTranscriptCue, len(c.cues))
		copy(payload, c.cues)
	} else {
		payload = []model.PodcastTranscriptCue{cue}
	}
	c.mu.Unlock()

	c.emitCues(LiveSubtitleCuesEvent{
		SessionID: sessionID,
		Reset:     trimmed,
		Cues:      payload,
	})

	if c.svc.GetSettings().SubtitleTranslationMode != translate.ModeOff && trCh != nil {
		c.enqueueTranslation(trCh, gen, cue)
	}
}

func (c *liveSubtitleController) enqueueTranslation(ch chan liveTranslateJob, gen uint64, cue model.PodcastTranscriptCue) {
	if translate.ShouldSkipTranslation(cue.Text) {
		return
	}
	job := liveTranslateJob{gen: gen, cue: cue}
	select {
	case ch <- job:
	default:
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- job:
		default:
		}
	}
}

func (c *liveSubtitleController) runTranslationLoop(
	ctx context.Context,
	runID uint64,
	sessionID uint64,
	ch <-chan liveTranslateJob,
) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-ch:
			cue := job.cue
			st := c.svc.GetSettings()
			if st.SubtitleTranslationMode == translate.ModeOff {
				continue
			}

			c.mu.Lock()
			if !c.active || c.runID != runID || c.timelineGen != job.gen {
				c.mu.Unlock()
				continue
			}
			key := translate.CueKey(cue)
			_, exists := c.translations[key]
			var sample []model.PodcastTranscriptCue
			if !exists && (st.SubtitleTranslationDirection == "" || st.SubtitleTranslationDirection == translate.DirectionAuto) {
				sample = make([]model.PodcastTranscriptCue, 0, min(len(c.cues), 12))
				if len(c.cues) > 0 {
					start := max(0, len(c.cues)-12)
					sample = append(sample, c.cues[start:]...)
				} else {
					sample = append(sample, cue)
				}
			}
			c.mu.Unlock()
			if exists {
				continue
			}

			packID := st.SubtitleTranslationDirection
			if packID == "" || packID == translate.DirectionAuto {
				packID = translate.DetectDirection(sample, st.SubtitleLanguage)
			}
			if packID != translate.DirectionEnZh && packID != translate.DirectionZhEn {
				continue
			}

			trCfg := c.svc.translateConfig()
			items := []translate.BatchItem{{Key: key, Text: cue.Text}}
			var res []translate.BatchItem
			var err error
			if c.svc.translateBatchFn != nil {
				res, err = c.svc.translateBatchFn(ctx, trCfg, packID, items)
			} else {
				res, err = c.svc.ensureTranslateManager().TranslateBatch(ctx, trCfg, packID, items)
			}
			if err != nil || len(res) == 0 || ctx.Err() != nil {
				continue
			}
			translated := strings.TrimSpace(res[0].Text)
			if translated == "" {
				continue
			}

			c.mu.Lock()
			// Drop late translations if session ended, restarted, or direction/reconnect generation moved on.
			if !c.active || c.runID != runID || c.timelineGen != job.gen {
				c.mu.Unlock()
				continue
			}
			c.transPackID = packID
			c.translations[key] = translated
			if len(c.translations) > liveMaxCues*2 {
				keep := make(map[string]struct{}, len(c.cues))
				for _, existing := range c.cues {
					keep[translate.CueKey(existing)] = struct{}{}
				}
				for k := range c.translations {
					if _, ok := keep[k]; !ok {
						delete(c.translations, k)
					}
				}
			}
			c.mu.Unlock()

			c.emitTranslation(LiveSubtitleTranslationEvent{
				SessionID: sessionID,
				Reset:     false,
				PackID:    packID,
				Entries:   map[string]string{key: translated},
			})
		}
	}
}

func (c *liveSubtitleController) applyPlayerState(runID, sessionID uint64, pst liveaudio.PlayerState, ingestKind string, forceEmit bool) LiveSubtitleState {
	c.mu.Lock()
	if !c.active || c.runID != runID {
		out := c.state
		c.mu.Unlock()
		return out
	}
	prev := c.state
	next := prev
	if ingestKind != "" {
		next.IngestKind = ingestKind
	}
	next.BufferedMs = pst.BufferedMs
	next.TargetDelayMs = pst.TargetDelayMs
	next.PositionMs = pst.PlaybackMs
	next.LagMs = pst.LagMs
	next.OverflowCount = pst.OverflowCount
	switch {
	case pst.Paused || c.desiredPaused:
		next.State = livePlaybackStatePause
	case pst.Playing:
		next.State = livePlaybackStatePlay
		next.Error = ""
	case pst.Buffering:
		if pst.WrittenFrame > 0 {
			next.State = livePlaybackStateBuf
		} else {
			next.State = livePlaybackStateConn
		}
	}
	stateChanged := next.State != prev.State
	changed := forceEmit ||
		stateChanged ||
		next.BufferedMs != prev.BufferedMs ||
		next.PositionMs != prev.PositionMs ||
		next.LagMs != prev.LagMs ||
		next.OverflowCount != prev.OverflowCount ||
		next.IngestKind != prev.IngestKind
	if changed {
		next.Revision++
		c.state = next
	}
	out := c.state
	c.mu.Unlock()

	if stateChanged {
		c.svc.syncLiveServiceState(sessionID, out.State)
	}
	if changed {
		c.emitState(out)
	}
	return out
}

func (c *liveSubtitleController) setASRStatus(runID uint64, status, errMsg string) {
	c.mu.Lock()
	if !c.active || c.runID != runID {
		c.mu.Unlock()
		return
	}
	if c.state.ASRStatus == status && c.state.ASRError == errMsg {
		c.mu.Unlock()
		return
	}
	c.state.Revision++
	c.state.ASRStatus = status
	c.state.ASRError = errMsg
	st := c.state
	c.mu.Unlock()
	c.emitState(st)
}

func (c *liveSubtitleController) setFailed(runID, sessionID uint64, errMsg string) {
	c.mu.Lock()
	if c.runID != runID {
		c.mu.Unlock()
		return
	}
	c.active = false
	c.desiredPaused = false
	c.player = nil
	c.state.Revision++
	c.state.Active = false
	c.state.State = livePlaybackStateFailed
	c.state.ASRStatus = "idle"
	c.state.Error = errMsg
	st := c.state
	c.mu.Unlock()

	c.svc.ensureSubtitles().setLiveActive(false)
	c.svc.syncLiveServiceState(sessionID, livePlaybackStateFailed)
	c.emitState(st)
}

func (c *liveSubtitleController) resetTimelineForReconnect(runID, sessionID uint64) {
	c.mu.Lock()
	if !c.active || c.runID != runID {
		c.mu.Unlock()
		return
	}
	c.timelineGen++
	c.cues = nil
	c.translations = map[string]string{}
	c.transPackID = ""
	c.state.Revision++
	if c.desiredPaused {
		c.state.State = livePlaybackStatePause
	} else {
		c.state.State = livePlaybackStateConn
	}
	c.state.BufferedMs = 0
	c.state.PositionMs = 0
	c.state.LagMs = 0
	c.state.OverflowCount = 0
	c.state.Error = ""
	st := c.state
	c.mu.Unlock()

	// Clear stale ICY title/artwork from the prior connection.
	c.publishDelayedMeta(sessionID, icy.Meta{})
	c.svc.syncLiveServiceState(sessionID, st.State)
	c.emitState(st)
	c.emitCues(LiveSubtitleCuesEvent{SessionID: sessionID, Reset: true, Cues: []model.PodcastTranscriptCue{}})
	c.emitTranslation(LiveSubtitleTranslationEvent{SessionID: sessionID, Reset: true, Entries: map[string]string{}})
}

func (c *liveSubtitleController) waitRetry(
	ctx context.Context,
	runID uint64,
	sessionID uint64,
	candIdx *int,
	candFails *int,
	reconnects *[]time.Time,
	totalCandidates int,
	errMsg string,
) bool {
	now := time.Now()
	filtered := (*reconnects)[:0]
	for _, ts := range *reconnects {
		if now.Sub(ts) < liveReconnectWindow {
			filtered = append(filtered, ts)
		}
	}
	*reconnects = filtered
	if len(*reconnects) >= liveMaxReconnects {
		*candFails = liveAttemptsPerCand
		*reconnects = nil
	}
	if *candFails >= liveAttemptsPerCand {
		*candIdx++
		*candFails = 0
		if *candIdx >= totalCandidates {
			if errMsg == "" {
				errMsg = "radio:errorDisconnected"
			}
			c.setFailed(runID, sessionID, errMsg)
			return false
		}
	}
	*reconnects = append(*reconnects, now)
	c.mu.Lock()
	schedule := c.retryBackoffs
	c.mu.Unlock()
	if len(schedule) == 0 {
		schedule = liveBackoffSchedule
	}
	delay := schedule[min(len(*reconnects)-1, len(schedule)-1)]
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *liveSubtitleController) emitState(st LiveSubtitleState) {
	c.mu.Lock()
	hook := c.stateHook
	c.mu.Unlock()
	if hook != nil {
		hook(st)
	}
	if c.svc.ctx.Err() == nil {
		_ = EventLiveSubtitleState.Broadcast(st)
	}
}

func (c *liveSubtitleController) emitCues(ev LiveSubtitleCuesEvent) {
	c.mu.Lock()
	hook := c.cuesHook
	c.mu.Unlock()
	if hook != nil {
		hook(ev)
	}
	if c.svc.ctx.Err() == nil {
		_ = EventLiveSubtitleCues.Broadcast(ev)
	}
}

func (c *liveSubtitleController) emitTranslation(ev LiveSubtitleTranslationEvent) {
	c.mu.Lock()
	hook := c.translationHook
	c.mu.Unlock()
	if hook != nil {
		hook(ev)
	}
	if c.svc.ctx.Err() == nil {
		_ = EventLiveSubtitleTranslation.Broadcast(ev)
	}
}
