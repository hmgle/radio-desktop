package app

import (
	"context"
	"errors"
	"log"
	"maps"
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
	livePollInterval           = 250 * time.Millisecond
	liveStateHeartbeatInterval = 1 * time.Second
	liveCueRetentionMs         = 10 * 60 * 1000
	liveCueTrimHysteresisMs    = 2 * 60 * 1000
	liveMaxCues                = 800
	liveCueTrimHysteresisCount = 100
	liveASRChunkFrames48k      = 1536
	liveTranslateQueueCap      = 32
	liveTranslateBatchMax      = 8
	liveMaxReconnects          = 6
	liveReconnectWindow        = 60 * time.Second
	liveAttemptsPerCand        = 3
	livePlaybackStateIdle      = "idle"
	livePlaybackStateConn      = "connecting"
	livePlaybackStateBuf       = "buffering"
	livePlaybackStatePlay      = "playing"
	livePlaybackStatePause     = "paused"
	livePlaybackStateFailed    = "failed"
	liveTailDrainGraceMargin   = 2 * time.Second
)

var liveBackoffSchedule = []time.Duration{1 * time.Second, 3 * time.Second, 7 * time.Second}

type LiveSubtitleState struct {
	Revision         uint64 `json:"revision"`
	SessionID        uint64 `json:"sessionId"`
	StationUUID      string `json:"stationUuid"`
	StationName      string `json:"stationName"`
	Active           bool   `json:"active"`
	State            string `json:"state"`
	BufferedMs       int64  `json:"bufferedMs"`
	TargetDelayMs    int64  `json:"targetDelayMs"`
	PositionMs       int64  `json:"positionMs"`
	LagMs            int64  `json:"lagMs"`
	OverflowCount    uint64 `json:"overflowCount"`
	IngestKind       string `json:"ingestKind,omitempty"`
	ASRStatus        string `json:"asrStatus"`
	ASRError         string `json:"asrError,omitempty"`
	ModelID          string `json:"modelId,omitempty"`
	SlowModelWarning bool   `json:"slowModelWarning,omitempty"`
	Error            string `json:"error,omitempty"`
}

type LiveSubtitleCuesEvent struct {
	SessionID uint64                       `json:"sessionId"`
	Reset     bool                         `json:"reset"`
	Cues      []model.PodcastTranscriptCue `json:"cues"`
}

type LiveSubtitleTranslationEvent struct {
	SessionID uint64            `json:"sessionId"`
	Reset     bool              `json:"reset"`
	PackID    string            `json:"packId,omitempty"`
	Entries   map[string]string `json:"entries"`
}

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
	CandidateURL, RelayURL string
	IsHLS                  bool
	Tuning                 liveaudio.Tuning
	SpeechCfg              speech.Config
}

type liveTranslateJob struct {
	gen uint64
	cue model.PodcastTranscriptCue
}

type liveSubtitleController struct {
	svc               *Service
	lifecycleMu, mu   sync.Mutex
	active            bool
	runID             uint64
	timelineGen       uint64
	cancel            context.CancelFunc
	doneCh            chan struct{}
	player            *liveaudio.DelayedPlayer
	volume            float64
	muted             bool
	desiredPaused     bool
	state             LiveSubtitleState
	lastStateEmitTime time.Time
	cues              []model.PodcastTranscriptCue
	translations      map[string]string
	transPackID       string
	translateCh       chan liveTranslateJob

	ingestFactory     func(ctx context.Context, req liveIngestRequest) (liveaudio.Ingest, error)
	backendFactory    func(dec audio.Decoder) liveaudio.PlaybackBackend
	recognizerFactory func(ctx context.Context, cfg speech.Config, opts speech.LiveStartOptions) (liveRecognizerHandle, error)
	stateHook         func(LiveSubtitleState)
	cuesHook          func(LiveSubtitleCuesEvent)
	translationHook   func(LiveSubtitleTranslationEvent)
	retryBackoffs     []time.Duration
}

func newLiveSubtitleController(svc *Service) *liveSubtitleController {
	return &liveSubtitleController{svc: svc, volume: 0.8, state: LiveSubtitleState{State: livePlaybackStateIdle, ASRStatus: "idle"}, translations: map[string]string{}}
}

func (s *Service) ensureLiveSubtitles() *liveSubtitleController {
	if s.liveSubtitles != nil {
		return s.liveSubtitles
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.liveSubtitles == nil {
		s.liveSubtitles = newLiveSubtitleController(s)
	}
	return s.liveSubtitles
}

func (s *Service) stopLiveSubtitleSession() {
	if s.liveSubtitles != nil {
		s.liveSubtitles.stop()
	}
}
func (s *Service) stopLiveSubtitleBeforeSession(minSessionID uint64) {
	if s.liveSubtitles != nil {
		s.liveSubtitles.stopCond(func(cur uint64) bool { return minSessionID == 0 || cur < minSessionID })
	}
}
func (s *Service) notifyLiveSubtitleSettings(next Settings) {
	if s.liveSubtitles != nil {
		s.liveSubtitles.onSettingsChanged(next)
	}
}

func (s *Service) EffectiveLiveSubtitleModel(st Settings) string {
	for _, m := range []string{st.LiveSubtitleModel, st.SubtitleModel} {
		if m = strings.TrimSpace(m); m != "" {
			return m
		}
	}
	return speech.DefaultModelID
}

func (s *Service) StartLiveSubtitlePlayback(sessionID uint64) (LiveSubtitleSnapshot, error) {
	snap, err := s.ensureLiveSubtitles().startValidated(sessionID)
	if err != nil {
		return LiveSubtitleSnapshot{}, err
	}
	s.np.announce()
	s.powerChanged()
	s.uiChanged()
	return snap, nil
}

func (s *Service) StopLiveSubtitlePlayback(sessionID uint64) error {
	s.mu.Lock()
	ctrl, currentSessionID := s.liveSubtitles, s.sessionID
	s.mu.Unlock()
	if ctrl == nil {
		return nil
	}
	target := sessionID
	if target == 0 {
		target = currentSessionID
	}
	if stopped := ctrl.stopCond(func(cur uint64) bool { return target == 0 || cur <= target }); stopped != 0 && stopped == currentSessionID {
		s.syncLiveServiceState(stopped, livePlaybackStateIdle)
	}
	return nil
}

func (s *Service) ToggleLiveSubtitlePause(sessionID uint64) (LiveSubtitleState, error) {
	return s.ensureLiveSubtitles().togglePause(sessionID)
}
func (s *Service) JumpLiveSubtitleToLive(sessionID uint64) (LiveSubtitleState, error) {
	return s.ensureLiveSubtitles().jumpToLive(sessionID)
}
func (s *Service) SetLiveSubtitleVolume(volume int, muted bool) error {
	s.ensureLiveSubtitles().setVolume(float64(min(100, max(0, volume)))/100.0, muted)
	return nil
}
func (s *Service) GetLiveSubtitleSnapshot() LiveSubtitleSnapshot {
	if s.liveSubtitles != nil {
		return s.liveSubtitles.snapshot()
	}
	return LiveSubtitleSnapshot{State: LiveSubtitleState{State: livePlaybackStateIdle, ASRStatus: "idle"}, Cues: []model.PodcastTranscriptCue{}, Translations: map[string]string{}}
}

func (s *Service) syncLiveServiceState(sessionID uint64, state string) {
	if sessionID == 0 {
		return
	}
	if state == livePlaybackStateBuf {
		state = livePlaybackStateConn
	}
	s.mu.Lock()
	if s.closing || s.sessionID != sessionID || s.playbackState == state {
		s.mu.Unlock()
		return
	}
	s.playbackState = state
	switch state {
	case livePlaybackStatePlay, livePlaybackStateConn:
		s.np.setState(mygo.PlaybackPlaying)
	case livePlaybackStatePause:
		s.np.setState(mygo.PlaybackPaused)
	default:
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
	cues := append([]model.PodcastTranscriptCue{}, c.cues...)
	return LiveSubtitleSnapshot{State: c.state, Cues: cues, TranslationPackID: c.transPackID, Translations: maps.Clone(c.translations)}
}

func (c *liveSubtitleController) setVolume(vol float64, muted bool) {
	c.mu.Lock()
	c.volume, c.muted = vol, muted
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
	c.translations, c.transPackID = map[string]string{}, ""
	var recent []model.PodcastTranscriptCue
	var ch chan liveTranslateJob
	if st.SubtitleTranslationMode != translate.ModeOff {
		if len(c.cues) > 0 {
			recent = append(recent, c.cues[max(0, len(c.cues)-8):]...)
		}
		ch = c.translateCh
	}
	c.mu.Unlock()
	c.emitTranslation(LiveSubtitleTranslationEvent{SessionID: sessionID, Reset: true, Entries: map[string]string{}})
	if ch != nil {
		for _, cue := range recent {
			c.enqueueTranslation(ch, gen, cue)
		}
	}
}

func (c *liveSubtitleController) stop() uint64 {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	return c.stopSerialized()
}

func (c *liveSubtitleController) stopCond(match func(curSession uint64) bool) uint64 {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.mu.Lock()
	curSession, hasSession := c.state.SessionID, c.active || c.state.Active || c.state.State != livePlaybackStateIdle
	c.mu.Unlock()
	if !hasSession || !match(curSession) {
		return 0
	}
	return c.stopSerialized()
}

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
	info, sc := c.svc.selected, c.svc.detachSidecarLocked()
	c.svc.playbackState = "connecting"
	c.svc.np.setState(mygo.PlaybackPlaying)
	c.svc.mu.Unlock()
	stopSidecar(sc)
	return c.startSerialized(info)
}

func (c *liveSubtitleController) emitReset(sessionID uint64, st LiveSubtitleState) {
	c.emitState(st)
	c.emitCues(LiveSubtitleCuesEvent{SessionID: sessionID, Reset: true, Cues: []model.PodcastTranscriptCue{}})
	c.emitTranslation(LiveSubtitleTranslationEvent{SessionID: sessionID, Reset: true, Entries: map[string]string{}})
}

func (c *liveSubtitleController) stopSerialized() uint64 {
	c.mu.Lock()
	cancel, done, stoppedRunID, stoppedSessionID := c.cancel, c.doneCh, c.runID, c.state.SessionID
	wasActive := c.active || c.state.Active || c.state.State != livePlaybackStateIdle
	c.cancel, c.doneCh, c.active, c.desiredPaused, c.player, c.translateCh = nil, nil, false, false, nil, nil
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
		c.cues, c.translations, c.transPackID, c.lastStateEmitTime = nil, map[string]string{}, "", time.Time{}
		c.state.Revision++
		c.state = LiveSubtitleState{Revision: c.state.Revision, SessionID: stoppedSessionID, State: livePlaybackStateIdle, ASRStatus: "idle"}
		st := c.state
		c.mu.Unlock()
		c.emitReset(stoppedSessionID, st)
	}
	return stoppedSessionID
}

func (c *liveSubtitleController) startSerialized(info PlayInfo) (LiveSubtitleSnapshot, error) {
	c.stopSerialized()
	settings := c.svc.GetSettings()
	modelID := c.svc.EffectiveLiveSubtitleModel(settings)
	tuning := liveaudio.DefaultTuning(settings.LiveSubtitleDelaySecs, settings.LiveSubtitlePauseBufferSecs)
	ctx, cancel := context.WithCancel(c.svc.ctx)
	doneCh, trCh := make(chan struct{}), make(chan liveTranslateJob, liveTranslateQueueCap)

	c.mu.Lock()
	c.runID++
	runID := c.runID
	c.timelineGen++
	c.active, c.desiredPaused, c.cancel, c.doneCh, c.translateCh = true, false, cancel, doneCh, trCh
	c.cues, c.translations, c.transPackID, c.lastStateEmitTime = nil, map[string]string{}, "", time.Time{}
	c.state.Revision++
	c.state = LiveSubtitleState{
		Revision: c.state.Revision, SessionID: info.SessionID, StationUUID: info.Station.StationUUID,
		StationName: info.Station.Name, Active: true, State: livePlaybackStateConn,
		TargetDelayMs: liveaudio.FramesToMs(tuning.DelayFrames()), ASRStatus: "loading",
		ModelID: modelID, SlowModelWarning: speech.IsSlowForLive(modelID),
	}
	snap := LiveSubtitleSnapshot{State: c.state, Cues: []model.PodcastTranscriptCue{}, Translations: map[string]string{}}
	c.mu.Unlock()

	c.emitReset(info.SessionID, snap.State)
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
	runID, sessionID, nextPaused, p := c.runID, c.state.SessionID, !c.desiredPaused, c.player
	c.desiredPaused = nextPaused
	if p == nil {
		if nextPaused {
			c.state.State = livePlaybackStatePause
		} else {
			c.state.State = livePlaybackStateConn
		}
		c.state.Revision++
		st := c.state
		c.mu.Unlock()
		c.svc.syncLiveServiceState(sessionID, st.State)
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
	return c.applyPlayerState(runID, sessionID, p.Poll(), "", true), nil
}

func (c *liveSubtitleController) jumpToLive(expectedSessionID uint64) (LiveSubtitleState, error) {
	c.mu.Lock()
	if !c.active || c.player == nil || (expectedSessionID != 0 && c.state.SessionID != expectedSessionID) {
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	runID, sessionID, p := c.runID, c.state.SessionID, c.player
	c.desiredPaused = false
	c.mu.Unlock()
	if err := p.JumpToLive(); err != nil {
		return c.snapshot().State, err
	}
	c.svc.syncLiveServiceState(sessionID, livePlaybackStatePlay)
	return c.applyPlayerState(runID, sessionID, p.Poll(), "", true), nil
}

func (c *liveSubtitleController) runSession(
	ctx context.Context, runID uint64, info PlayInfo, tuning liveaudio.Tuning,
	modelID string, trCh chan liveTranslateJob, doneCh chan struct{},
) {
	sessionCtx, sessionCancel := context.WithCancel(ctx)
	trDone := make(chan struct{})
	go func() { defer close(trDone); c.runTranslationLoop(sessionCtx, runID, info.SessionID, trCh) }()
	defer func() {
		sessionCancel()
		<-trDone
		c.releaseLiveActiveIfCurrent(runID)
		close(doneCh)
	}()

	candIdx, candFails, reportedStarted := 0, 0, false
	var reconnects []time.Time

	for sessionCtx.Err() == nil {
		if candIdx >= len(info.Candidates) {
			c.setFailed(runID, info.SessionID, "radio:errorDisconnected")
			return
		}
		candidate := info.Candidates[candIdx]
		c.resetTimelineForReconnect(runID, info.SessionID)

		speechCfg := c.svc.speechConfig()
		speechCfg.Model = modelID
		if modelID == "qwen3-asr-0.6b-int8" {
			speechCfg.Language = "auto"
		}
		isHLS, relayURL := info.Station.HLS == 1 || isHLSStreamURL(candidate), candidate
		if c.svc.network != nil {
			if rurl, rerr := c.svc.network.RelayStreamURL(candidate, isHLS); rerr != nil {
				if c.svc.networkCfg.Mode != "" && c.svc.networkCfg.Mode != "auto" {
					log.Printf("live subtitle relay error (%s): %v", hostOf(candidate), speech.RedactURLs(rerr.Error()))
					candFails++
					if !c.waitRetry(sessionCtx, runID, info.SessionID, &candIdx, &candFails, &reconnects, len(info.Candidates), "radio:errorNetwork") {
						return
					}
					continue
				}
			} else {
				relayURL = rurl
			}
		}

		ingest, err := c.openIngest(sessionCtx, liveIngestRequest{CandidateURL: candidate, RelayURL: relayURL, IsHLS: isHLS, Tuning: tuning, SpeechCfg: speechCfg})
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
		opts := []liveaudio.PlayerOption{liveaudio.WithInitialVolume(c.volume, c.muted), liveaudio.WithInitialPaused(c.desiredPaused)}
		if c.backendFactory != nil {
			opts = append(opts, liveaudio.WithBackendFactory(c.backendFactory))
		}
		c.mu.Unlock()

		player := liveaudio.NewDelayedPlayer(ingest.Ring(), tuning, opts...)
		c.mu.Lock()
		if !c.active || c.runID != runID {
			c.mu.Unlock()
			player.Close()
			_ = ingest.Close()
			return
		}
		c.player, c.state.IngestKind = player, string(ingest.Kind())
		c.mu.Unlock()

		asrCtx, asrCancel := context.WithCancel(sessionCtx)
		asrDone := make(chan struct{})
		go func() {
			defer close(asrDone)
			c.runASRLoop(asrCtx, runID, info.SessionID, ingest.Ring(), player, tuning, speechCfg, trCh)
		}()

		hadAudio, errMsg := c.drivePlaybackLoop(sessionCtx, runID, info, ingest, player, &reportedStarted)
		if sessionCtx.Err() == nil && ingest.Ring().Snapshot().EOF {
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
	if !req.IsHLS {
		var tr *http.Transport
		if c.svc.network != nil {
			tr = c.svc.network.Transport
		}
		if native, err := liveaudio.StartNativeMP3Ingest(ctx, liveaudio.NativeMP3Config{URL: req.CandidateURL, UserAgent: buildinfo.UserAgent(), Transport: tr, Tuning: req.Tuning}); err == nil {
			return native, nil
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		} else {
			log.Printf("live native MP3 ingest fallback to ffmpeg (%s): %s", hostOf(req.CandidateURL), speech.RedactURLs(err.Error()))
		}
	}
	urlToOpen := req.RelayURL
	if urlToOpen == "" {
		urlToOpen = req.CandidateURL
	}
	var env []string
	if strings.HasPrefix(urlToOpen, "http://127.0.0.1:") {
		env = stripProxyEnv(os.Environ())
	}
	return liveaudio.StartFFmpegIngest(ctx, liveaudio.FFmpegConfig{FfmpegPath: req.SpeechCfg.ResolvedFFmpegPath(), URL: urlToOpen, UserAgent: buildinfo.UserAgent(), Env: env, Tuning: req.Tuning})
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
	ctx context.Context, runID uint64, info PlayInfo, ingest liveaudio.Ingest,
	player *liveaudio.DelayedPlayer, reportedStarted *bool,
) (hadAudio bool, errMsg string) {
	ticker := time.NewTicker(livePollInterval)
	defer ticker.Stop()
	var lastMeta icy.Meta
	var eofDrainDeadline time.Time
	hasMeta, stallStart, lastWritten := false, time.Now(), int64(0)

	for {
		select {
		case <-ctx.Done():
			return hadAudio, ""
		case <-ticker.C:
			pst, snap := player.Poll(), ingest.Ring().Snapshot()
			if snap.WrittenFrames > lastWritten {
				lastWritten, stallStart, hadAudio = snap.WrittenFrames, time.Now(), true
			}
			if pst.Playing && !*reportedStarted {
				*reportedStarted = true
				if info.Station.StationUUID != "" {
					go func(uuid string) { _ = c.svc.ReportStarted(uuid) }(info.Station.StationUUID)
				}
			}
			if (pst.Playing || pst.Paused) {
				if meta, ok := ingest.Ring().MetaAtFrame(pst.PlaybackFrame); ok && (!hasMeta || meta != lastMeta) {
					lastMeta, hasMeta = meta, true
					c.publishDelayedMeta(info.SessionID, meta)
				}
			}
			c.applyPlayerState(runID, info.SessionID, pst, string(ingest.Kind()), false)
			if snap.EOF {
				if tail := snap.WrittenFrames - pst.PlaybackFrame; pst.Playing && tail > liveaudio.PlaybackRate/10 {
					if eofDrainDeadline.IsZero() {
						eofDrainDeadline = time.Now().Add(time.Duration(liveaudio.FramesToMs(tail))*time.Millisecond + liveTailDrainGraceMargin)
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
	pub := meta
	pub.ArtworkURL = c.svc.mediaURL(meta.ArtworkURL)
	_ = EventICYMeta.Broadcast(PlaybackMeta{SessionID: sessionID, SourceID: 1, Meta: pub})
	c.svc.np.setMeta(meta.Title, meta.ArtworkURL)
	c.svc.np.announce()
}

func (c *liveSubtitleController) releaseLiveActiveIfCurrent(runID uint64) {
	c.mu.Lock()
	isCurrent := c.runID == runID
	c.mu.Unlock()
	if isCurrent {
		c.svc.ensureSubtitles().setLiveActive(false)
	}
}

func (c *liveSubtitleController) runASRLoop(
	ctx context.Context, runID, sessionID uint64, ring *liveaudio.SharedRing,
	player *liveaudio.DelayedPlayer, tuning liveaudio.Tuning, cfg speech.Config, trCh chan liveTranslateJob,
) {
	c.setASRStatus(runID, "loading", "")
	c.svc.ensureSubtitles().setLiveActive(true)
	defer c.releaseLiveActiveIfCurrent(runID)

	c.mu.Lock()
	recFactory := c.recognizerFactory
	c.mu.Unlock()
	opts := speech.LiveStartOptions{Epoch: runID, DelaySecs: tuning.DelaySecs}
	var rec liveRecognizerHandle
	var err error
	if recFactory != nil {
		rec, err = recFactory(ctx, cfg, opts)
	} else {
		rec, err = c.svc.ensureSpeechManager().OpenLiveRecognizer(ctx, cfg, opts)
	}
	if err != nil {
		if ctx.Err() == nil {
			c.releaseLiveActiveIfCurrent(runID)
			c.setASRStatus(runID, "failed", err.Error())
		}
		return
	}

	loopCtx, loopCancel := context.WithCancel(ctx)
	eventsDone := make(chan struct{})
	defer func() { loopCancel(); _ = rec.Close(); <-eventsDone }()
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
				c.appendCue(runID, sessionID, model.PodcastTranscriptCue{StartMs: ev.Segment.StartMs, EndMs: ev.Segment.EndMs, Text: ev.Segment.Text, Words: ev.Segment.Words}, trCh)
			case speech.LiveEventError:
				if ev.Err != nil && ctx.Err() == nil {
					c.releaseLiveActiveIfCurrent(runID)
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

	ctxFeeder, hasCtxFeeder := rec.(interface{ FeedContext(context.Context, uint64, []float32) bool })
	finisher, hasFinisher := rec.(interface{ Finish(context.Context) error })
	feedSamples := func(startSample16k uint64, samples []float32) bool {
		if len(samples) == 0 {
			return true
		}
		if hasCtxFeeder {
			return ctxFeeder.FeedContext(loopCtx, startSample16k, samples)
		}
		return rec.Feed(startSample16k, samples)
	}

	for loopCtx.Err() == nil {
		if player != nil {
			if pst := player.Poll(); pst.Playing && pst.PlaybackFrame-int64(2*liveaudio.PlaybackRate) > cursor {
				if jumpTo := max(liveaudio.AlignUpDecimation(ring.OldestFrame()), liveaudio.AlignUpDecimation(pst.PlaybackFrame-liveaudio.PlaybackRate)); jumpTo > cursor {
					cursor = jumpTo
					ds.Reset()
				}
			}
		}
		res := ring.ReadFrames(cursor, stereoBuf, liveASRChunkFrames48k, 100*time.Millisecond)
		switch res.Status {
		case liveaudio.ReadData:
			usable := int(liveaudio.AlignDownDecimation(int64(res.Frames)))
			if usable == 0 {
				if ring.Snapshot().EOF && res.Frames > 0 {
					var padded [liveaudio.DecimationFactor * liveaudio.PlaybackChannels]float32
					copy(padded[:], stereoBuf[:res.Frames*liveaudio.PlaybackChannels])
					monoBuf = ds.ProcessStereoFloat32(padded[:], monoBuf)
					start := uint64(cursor / liveaudio.DecimationFactor)
					cursor += int64(res.Frames)
					if !feedSamples(start, monoBuf) {
						return
					}
					continue
				}
				time.Sleep(10 * time.Millisecond)
				continue
			}
			monoBuf = ds.ProcessStereoFloat32(stereoBuf[:usable*liveaudio.PlaybackChannels], monoBuf)
			start := uint64(cursor / liveaudio.DecimationFactor)
			cursor += int64(usable)
			if !feedSamples(start, monoBuf) {
				return
			}
		case liveaudio.ReadOverflow:
			cursor = liveaudio.AlignUpDecimation(res.OldestFrame)
			ds.Reset()
		case liveaudio.ReadEOF:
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

func (c *liveSubtitleController) appendCue(runID, sessionID uint64, cue model.PodcastTranscriptCue, trCh chan liveTranslateJob) {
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
	if cutoffMs := cue.EndMs - liveCueRetentionMs; cutoffMs > 0 && len(c.cues) > 0 && c.cues[0].EndMs < cutoffMs-liveCueTrimHysteresisMs {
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
	if len(c.cues) > liveMaxCues+liveCueTrimHysteresisCount {
		drop := len(c.cues) - liveMaxCues
		copy(c.cues, c.cues[drop:])
		c.cues = c.cues[:liveMaxCues]
		trimmed = true
	}
	payload := []model.PodcastTranscriptCue{cue}
	if trimmed {
		payload = append([]model.PodcastTranscriptCue{}, c.cues...)
	}
	c.mu.Unlock()

	c.emitCues(LiveSubtitleCuesEvent{SessionID: sessionID, Reset: trimmed, Cues: payload})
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

func (c *liveSubtitleController) runTranslationLoop(ctx context.Context, runID, sessionID uint64, ch <-chan liveTranslateJob) {
	for {
		var first liveTranslateJob
		select {
		case <-ctx.Done():
			return
		case first = <-ch:
		}
		st := c.svc.GetSettings()
		if st.SubtitleTranslationMode == translate.ModeOff {
			continue
		}
		batchJobs := append(make([]liveTranslateJob, 0, liveTranslateBatchMax), first)
	drain:
		for len(batchJobs) < liveTranslateBatchMax {
			select {
			case next := <-ch:
				if next.gen == first.gen {
					batchJobs = append(batchJobs, next)
				} else {
					first, batchJobs = next, append(batchJobs[:0], next)
				}
			default:
				break drain
			}
		}

		c.mu.Lock()
		if !c.active || c.runID != runID || c.timelineGen != first.gen {
			c.mu.Unlock()
			continue
		}
		items, seen := make([]translate.BatchItem, 0, len(batchJobs)), make(map[string]bool, len(batchJobs))
		for _, job := range batchJobs {
			if key := translate.CueKey(job.cue); !seen[key] && c.translations[key] == "" {
				seen[key] = true
				items = append(items, translate.BatchItem{Key: key, Text: job.cue.Text})
			}
		}
		var sample []model.PodcastTranscriptCue
		if len(items) > 0 && (st.SubtitleTranslationDirection == "" || st.SubtitleTranslationDirection == translate.DirectionAuto) {
			if len(c.cues) > 0 {
				sample = append(sample, c.cues[max(0, len(c.cues)-12):]...)
			} else {
				sample = append(sample, first.cue)
			}
		}
		c.mu.Unlock()
		if len(items) == 0 {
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
		batchFn := c.svc.translateBatchFn
		if batchFn == nil {
			batchFn = c.svc.ensureTranslateManager().TranslateBatch
		}
		res, err := batchFn(ctx, trCfg, packID, items)
		if err != nil || len(res) == 0 || ctx.Err() != nil {
			continue
		}
		entries := make(map[string]string, len(res))
		for _, item := range res {
			if txt := strings.TrimSpace(item.Text); item.Key != "" && seen[item.Key] && txt != "" {
				entries[item.Key] = txt
			}
		}
		if len(entries) == 0 {
			continue
		}

		c.mu.Lock()
		if !c.active || c.runID != runID || c.timelineGen != first.gen {
			c.mu.Unlock()
			continue
		}
		c.transPackID = packID
		maps.Copy(c.translations, entries)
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
		c.emitTranslation(LiveSubtitleTranslationEvent{SessionID: sessionID, PackID: packID, Entries: entries})
	}
}

func (c *liveSubtitleController) applyPlayerState(runID, sessionID uint64, pst liveaudio.PlayerState, ingestKind string, forceEmit bool) LiveSubtitleState {
	c.mu.Lock()
	if !c.active || c.runID != runID {
		out := c.state
		c.mu.Unlock()
		return out
	}
	prev, next := c.state, c.state
	if ingestKind != "" {
		next.IngestKind = ingestKind
	}
	next.BufferedMs, next.TargetDelayMs, next.PositionMs, next.LagMs, next.OverflowCount = pst.BufferedMs, pst.TargetDelayMs, pst.PlaybackMs, pst.LagMs, pst.OverflowCount
	switch {
	case pst.Paused || c.desiredPaused:
		next.State = livePlaybackStatePause
	case pst.Playing:
		next.State, next.Error = livePlaybackStatePlay, ""
	case pst.Buffering:
		if pst.WrittenFrame > 0 {
			next.State = livePlaybackStateBuf
		} else {
			next.State = livePlaybackStateConn
		}
	}
	stateChanged := next.State != prev.State
	important := forceEmit || stateChanged || next.LagMs != prev.LagMs || next.OverflowCount != prev.OverflowCount ||
		next.IngestKind != prev.IngestKind || (next.State != livePlaybackStatePlay && next.BufferedMs != prev.BufferedMs)
	posChanged := next.PositionMs != prev.PositionMs || next.BufferedMs != prev.BufferedMs
	now := time.Now()
	shouldEmit := important || (posChanged && (c.lastStateEmitTime.IsZero() || now.Sub(c.lastStateEmitTime) >= liveStateHeartbeatInterval))
	if important || posChanged {
		if shouldEmit {
			next.Revision++
			c.lastStateEmitTime = now
		}
		c.state = next
	}
	out := c.state
	c.mu.Unlock()
	if stateChanged {
		c.svc.syncLiveServiceState(sessionID, out.State)
	}
	if shouldEmit {
		c.emitState(out)
	}
	return out
}

func (c *liveSubtitleController) setASRStatus(runID uint64, status, errMsg string) {
	c.mu.Lock()
	if !c.active || c.runID != runID || (c.state.ASRStatus == status && c.state.ASRError == errMsg) {
		c.mu.Unlock()
		return
	}
	c.state.Revision++
	c.state.ASRStatus, c.state.ASRError = status, errMsg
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
	c.active, c.desiredPaused, c.player = false, false, nil
	c.state.Revision++
	c.state.Active, c.state.State, c.state.ASRStatus, c.state.Error = false, livePlaybackStateFailed, "idle", errMsg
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
	c.cues, c.translations, c.transPackID, c.lastStateEmitTime = nil, map[string]string{}, "", time.Time{}
	c.state.Revision++
	if c.desiredPaused {
		c.state.State = livePlaybackStatePause
	} else {
		c.state.State = livePlaybackStateConn
	}
	c.state.BufferedMs, c.state.PositionMs, c.state.LagMs, c.state.OverflowCount, c.state.Error = 0, 0, 0, 0, ""
	st := c.state
	c.mu.Unlock()
	c.publishDelayedMeta(sessionID, icy.Meta{})
	c.svc.syncLiveServiceState(sessionID, st.State)
	c.emitReset(sessionID, st)
}

func (c *liveSubtitleController) waitRetry(
	ctx context.Context, runID, sessionID uint64, candIdx, candFails *int,
	reconnects *[]time.Time, totalCandidates int, errMsg string,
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
		*candFails, *reconnects = liveAttemptsPerCand, nil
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
	timer := time.NewTimer(schedule[min(len(*reconnects)-1, len(schedule)-1)])
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func emitLiveEvent[T any](c *liveSubtitleController, ev T, getHook func() func(T), event *mygo.Event[T]) {
	c.mu.Lock()
	hook := getHook()
	c.mu.Unlock()
	if hook != nil {
		hook(ev)
	}
	if c.svc.ctx.Err() == nil {
		_ = event.Broadcast(ev)
	}
}

func (c *liveSubtitleController) emitState(st LiveSubtitleState) {
	emitLiveEvent(c, st, func() func(LiveSubtitleState) { return c.stateHook }, EventLiveSubtitleState)
}
func (c *liveSubtitleController) emitCues(ev LiveSubtitleCuesEvent) {
	emitLiveEvent(c, ev, func() func(LiveSubtitleCuesEvent) { return c.cuesHook }, EventLiveSubtitleCues)
}
func (c *liveSubtitleController) emitTranslation(ev LiveSubtitleTranslationEvent) {
	emitLiveEvent(c, ev, func() func(LiveSubtitleTranslationEvent) { return c.translationHook }, EventLiveSubtitleTranslation)
}
