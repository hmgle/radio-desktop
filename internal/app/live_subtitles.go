package app

import (
	"context"
	"errors"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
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

var (
	liveBackoffSchedule        = []time.Duration{1 * time.Second, 3 * time.Second, 7 * time.Second}
	ErrTimeshiftRequiresFFmpeg = errors.New("radio:timeshiftRequiresFfmpeg")
)

type LiveStartOptions struct {
	ASREnabled       bool
	TimeshiftEnabled bool
	HoldOutput       bool
	StartCandidate   int
}

type LiveSubtitleState struct {
	Revision         uint64 `json:"revision"`
	SessionID        uint64 `json:"sessionId"`
	StationUUID      string `json:"stationUuid"`
	StationName      string `json:"stationName"`
	Active           bool   `json:"active"`
	ASREnabled       bool   `json:"asrEnabled"`
	TimeshiftEnabled bool   `json:"timeshiftEnabled"`
	PendingTakeover  bool   `json:"pendingTakeover,omitempty"`
	State            string `json:"state"`
	BufferedMs       int64  `json:"bufferedMs"`
	TargetDelayMs    int64  `json:"targetDelayMs"`
	OldestMs         int64  `json:"oldestMs"`
	WrittenMs        int64  `json:"writtenMs"`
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
	svc                          *Service
	lifecycleMu, mu              sync.Mutex
	active, muted, desiredPaused bool
	asrDesired, timeshiftDesired bool
	holdOutput                   bool
	runID, timelineGen, asrGen   uint64
	ringGen, seekGen, asrRingGen uint64
	cancel                       context.CancelFunc
	sessionCtx                   context.Context
	doneCh                       chan struct{}
	asrCancel                    context.CancelFunc
	asrDone                      chan struct{}
	ingest                       liveaudio.Ingest
	ring                         *liveaudio.SharedRing
	player                       *liveaudio.DelayedPlayer
	currentTuning                liveaudio.Tuning
	currentSpeechCfg             speech.Config
	volume                       float64
	state                        LiveSubtitleState
	lastStateEmitTime            time.Time
	lastPublishedMeta            icy.Meta
	hasPublishedMeta             bool
	cues                         []model.PodcastTranscriptCue
	translations                 map[string]string
	transPackID                  string
	translateCh                  chan liveTranslateJob
	hasActiveRecorder            func() bool
	onRingChanged                func(sessionID uint64, ringGen uint64, ring *liveaudio.SharedRing)
	ingestFactory                func(ctx context.Context, req liveIngestRequest) (liveaudio.Ingest, error)
	backendFactory               func(dec audio.Decoder) liveaudio.PlaybackBackend
	recognizerFactory            func(ctx context.Context, cfg speech.Config, opts speech.LiveStartOptions) (liveRecognizerHandle, error)
	stateHook                    func(LiveSubtitleState)
	cuesHook                     func(LiveSubtitleCuesEvent)
	translationHook              func(LiveSubtitleTranslationEvent)
	retryBackoffs                []time.Duration
}

func newLiveSubtitleController(svc *Service) *liveSubtitleController {
	return &liveSubtitleController{svc: svc, volume: 0.8, seekGen: 1, state: LiveSubtitleState{State: livePlaybackStateIdle, ASRStatus: "idle"}, translations: map[string]string{}}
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
	return orStr(orStr(strings.TrimSpace(st.LiveSubtitleModel), strings.TrimSpace(st.SubtitleModel)), speech.DefaultModelID)
}
func (s *Service) StartLiveSubtitlePlayback(sessionID uint64) (LiveSubtitleSnapshot, error) {
	snap, err := s.ensureLiveSubtitles().startValidated(sessionID, LiveStartOptions{ASREnabled: true, TimeshiftEnabled: true})
	if err == nil {
		s.notifyPlaybackChanged()
	}
	return snap, err
}
func (s *Service) StartLiveTimeshiftPlayback(sessionID uint64) (LiveSubtitleSnapshot, error) {
	snap, err := s.ensureLiveSubtitles().startValidated(sessionID, LiveStartOptions{ASREnabled: false, TimeshiftEnabled: true})
	if err == nil {
		s.notifyPlaybackChanged()
	}
	return snap, err
}
func (s *Service) SetLiveASREnabled(sessionID uint64, enabled bool) (LiveSubtitleState, error) {
	return s.ensureLiveSubtitles().setASREnabled(sessionID, enabled)
}
func (s *Service) SeekLivePlaybackByMs(sessionID uint64, deltaMs int64) (LiveSubtitleState, error) {
	return s.ensureLiveSubtitles().seekByMs(sessionID, deltaMs)
}
func (s *Service) SeekLivePlaybackToMs(sessionID uint64, targetMs int64) (LiveSubtitleState, error) {
	return s.ensureLiveSubtitles().seekToMs(sessionID, targetMs)
}
func (s *Service) ConfirmLiveTakeover(sessionID uint64, runID uint64, paused bool) (LiveSubtitleState, error) {
	return s.ensureLiveSubtitles().confirmTakeover(sessionID, runID, paused)
}
func (s *Service) StopLiveSubtitlePlayback(sessionID uint64) error {
	s.mu.Lock()
	ctrl, cur := s.liveSubtitles, s.sessionID
	s.mu.Unlock()
	if ctrl == nil {
		return nil
	}
	target := pick(sessionID != 0, sessionID, cur)
	if stopped := ctrl.stopCond(func(c uint64) bool { return target == 0 || c <= target }); stopped != 0 && stopped == cur {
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
	clamped := min(100, max(0, volume))
	s.ensureLiveSubtitles().setVolume(float64(clamped)/100.0, muted)
	s.mu.Lock()
	changed := !s.volumeKnown || s.volume != clamped || !s.mutedKnown || s.muted != muted
	s.volume, s.volumeKnown = clamped, true
	s.muted, s.mutedKnown = muted, true
	s.mu.Unlock()
	if changed {
		s.scheduleVolumeControlStatus()
	}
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
	npState := mygo.PlaybackStopped
	if state == livePlaybackStatePlay || state == livePlaybackStateConn {
		npState = mygo.PlaybackPlaying
	} else if state == livePlaybackStatePause {
		npState = mygo.PlaybackPaused
	}
	s.np.setState(npState)
	s.mu.Unlock()
	s.notifyPlaybackChanged()
}

func (c *liveSubtitleController) snapshot() LiveSubtitleSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return LiveSubtitleSnapshot{c.state, append([]model.PodcastTranscriptCue{}, c.cues...), c.transPackID, maps.Clone(c.translations)}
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
func (c *liveSubtitleController) clearTimelineLocked() {
	c.cues, c.translations, c.transPackID, c.lastStateEmitTime = nil, map[string]string{}, "", time.Time{}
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
	c.svc.stopRecordingForSession(0)
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	return c.stopSerialized()
}
func (c *liveSubtitleController) stopCond(match func(curSession uint64) bool) uint64 {
	c.mu.Lock()
	curSession, hasSession := c.state.SessionID, c.active || c.state.Active || c.state.State != livePlaybackStateIdle
	c.mu.Unlock()
	if hasSession && match(curSession) {
		c.svc.stopRecordingForSession(curSession)
	}
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.mu.Lock()
	curSession, hasSession = c.state.SessionID, c.active || c.state.Active || c.state.State != livePlaybackStateIdle
	c.mu.Unlock()
	if !hasSession || !match(curSession) {
		return 0
	}
	return c.stopSerialized()
}

func (c *liveSubtitleController) activeMediaHandle(expectedSessionID uint64) (sessionID uint64, stationUUID, stationName string, ringGen uint64, ring *liveaudio.SharedRing, player *liveaudio.DelayedPlayer, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.active || (expectedSessionID != 0 && c.state.SessionID != expectedSessionID) {
		return 0, "", "", 0, nil, nil, false
	}
	return c.state.SessionID, c.state.StationUUID, c.state.StationName, c.ringGen, c.ring, c.player, true
}

func (c *liveSubtitleController) startValidated(sessionID uint64, opts LiveStartOptions) (LiveSubtitleSnapshot, error) {
	snap, _, err := c.startValidatedWithRunID(sessionID, opts)
	return snap, err
}

func (c *liveSubtitleController) startValidatedWithRunID(sessionID uint64, opts LiveStartOptions) (LiveSubtitleSnapshot, uint64, error) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()
	c.svc.mu.Lock()
	if c.svc.closing {
		c.svc.mu.Unlock()
		return LiveSubtitleSnapshot{}, 0, context.Canceled
	}
	if c.svc.selected.SessionID == 0 || len(c.svc.selected.Candidates) == 0 {
		c.svc.mu.Unlock()
		return LiveSubtitleSnapshot{}, 0, errors.New("radio:noPlayableURL")
	}
	if sessionID != 0 && sessionID != c.svc.sessionID {
		c.svc.mu.Unlock()
		return LiveSubtitleSnapshot{}, 0, errors.New("radio:staleSession")
	}
	info := c.svc.selected
	var sc *icy.Sidecar
	if !opts.HoldOutput {
		sc = c.svc.detachSidecarLocked()
		c.svc.playbackState = "connecting"
		c.svc.np.setState(mygo.PlaybackPlaying)
	}
	c.svc.mu.Unlock()
	stopSidecar(sc)
	return c.startSerialized(info, opts)
}

func (c *liveSubtitleController) isPendingTakeover(expectedSessionID, expectedRunID uint64) bool {
	if expectedSessionID == 0 || expectedRunID == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active && c.holdOutput && c.state.SessionID == expectedSessionID && c.runID == expectedRunID
}

// abortPendingTakeoverWithStatus atomically transitions a pending HoldOutput takeover session
// to cancelled under lifecycleMu (mutually exclusive with confirmTakeover).
// Returns:
//   - "confirmed" if this (sessionID, runID) was already confirmed (strict no-op; never stops it),
//   - "cancelled" if this call tore down the pending held session without disturbing WebView,
//   - "gone" if no active session matches (sessionID, runID).
func (c *liveSubtitleController) abortPendingTakeoverWithStatus(expectedSessionID, expectedRunID uint64) string {
	if expectedSessionID == 0 || expectedRunID == 0 {
		return "gone"
	}
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.mu.Lock()
	if c.active && !c.holdOutput && c.state.SessionID == expectedSessionID && c.runID == expectedRunID {
		c.mu.Unlock()
		return "confirmed"
	}
	if !c.active || !c.holdOutput || c.state.SessionID != expectedSessionID || c.runID != expectedRunID {
		c.mu.Unlock()
		return "gone"
	}
	cancel, done, asrCancel, asrDone := c.cancel, c.doneCh, c.asrCancel, c.asrDone
	c.cancel, c.sessionCtx, c.doneCh, c.asrCancel, c.asrDone = nil, nil, nil, nil, nil
	c.asrRingGen = 0
	c.hasPublishedMeta, c.lastPublishedMeta = false, icy.Meta{}
	c.active, c.desiredPaused, c.asrDesired, c.timeshiftDesired, c.holdOutput = false, false, false, false, false
	c.ingest, c.ring, c.player, c.translateCh = nil, nil, nil, nil
	c.clearTimelineLocked()
	c.state = LiveSubtitleState{Revision: c.state.Revision, State: livePlaybackStateIdle, ASRStatus: "idle"}
	c.mu.Unlock()

	if asrCancel != nil {
		asrCancel()
	}
	if cancel != nil {
		cancel()
	}
	if asrDone != nil {
		<-asrDone
	}
	if done != nil {
		<-done
	}
	c.svc.ensureSubtitles().setLiveActive(false)
	return "cancelled"
}

func (c *liveSubtitleController) abortPendingTakeover(expectedSessionID, expectedRunID uint64) bool {
	return c.abortPendingTakeoverWithStatus(expectedSessionID, expectedRunID) == "cancelled"
}

func (c *liveSubtitleController) confirmTakeover(expectedSessionID, expectedRunID uint64, paused bool) (LiveSubtitleState, error) {
	if expectedSessionID == 0 || expectedRunID == 0 {
		return c.snapshot().State, errors.New("radio:staleTakeover")
	}
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.mu.Lock()
	if c.active && !c.holdOutput && c.state.SessionID == expectedSessionID && c.runID == expectedRunID {
		// Already confirmed for this exact session/run (idempotent on IPC retry).
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	if !c.active || !c.holdOutput || c.state.SessionID != expectedSessionID || c.runID != expectedRunID {
		st := c.state
		c.mu.Unlock()
		return st, errors.New("radio:staleTakeover")
	}
	runID, sessionID, p, ring := c.runID, c.state.SessionID, c.player, c.ring
	c.holdOutput = false
	c.desiredPaused = paused
	c.state.PendingTakeover = false
	c.mu.Unlock()

	c.svc.mu.Lock()
	sc := c.svc.detachSidecarLocked()
	c.svc.mu.Unlock()
	stopSidecar(sc)

	var pst liveaudio.PlayerState
	if p != nil {
		pst = p.ReleaseHold(paused)
		if ring != nil {
			if meta, ok := ring.MetaAtFrame(pst.PlaybackFrame); ok {
				c.publishDelayedMetaIfChanged(runID, 0, sessionID, meta)
			}
		}
		targetSvcState := pick(paused, livePlaybackStatePause, livePlaybackStatePlay)
		if !paused && pst.Buffering {
			targetSvcState = livePlaybackStateConn
		}
		c.svc.syncLiveServiceState(sessionID, targetSvcState)
		return c.applyPlayerState(runID, sessionID, pst, "", true, 0), nil
	}
	c.mu.Lock()
	c.state.State = pick(paused, livePlaybackStatePause, livePlaybackStateConn)
	c.state.Revision++
	st := c.state
	c.mu.Unlock()
	c.svc.syncLiveServiceState(sessionID, st.State)
	c.emitState(st)
	return st, nil
}

func (c *liveSubtitleController) emitReset(sessionID uint64, st LiveSubtitleState) {
	c.emitState(st)
	c.emitCues(LiveSubtitleCuesEvent{sessionID, true, []model.PodcastTranscriptCue{}})
	c.emitTranslation(LiveSubtitleTranslationEvent{SessionID: sessionID, Reset: true, Entries: map[string]string{}})
}

func (c *liveSubtitleController) stopSerialized() uint64 {
	c.mu.Lock()
	cancel, done, asrCancel, asrDone := c.cancel, c.doneCh, c.asrCancel, c.asrDone
	stoppedRunID, stoppedSessionID := c.runID, c.state.SessionID
	wasActive := c.active || c.state.Active || c.state.State != livePlaybackStateIdle
	c.cancel, c.sessionCtx, c.doneCh, c.asrCancel, c.asrDone = nil, nil, nil, nil, nil
	c.asrRingGen = 0
	c.hasPublishedMeta, c.lastPublishedMeta = false, icy.Meta{}
	c.active, c.desiredPaused, c.asrDesired, c.timeshiftDesired, c.holdOutput = false, false, false, false, false
	c.ingest, c.ring, c.player, c.translateCh = nil, nil, nil, nil
	c.mu.Unlock()
	if asrCancel != nil {
		asrCancel()
	}
	if cancel != nil {
		cancel()
	}
	if asrDone != nil {
		<-asrDone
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
		c.clearTimelineLocked()
		c.state.Revision++
		c.state = LiveSubtitleState{Revision: c.state.Revision, SessionID: stoppedSessionID, State: livePlaybackStateIdle, ASRStatus: "idle"}
		st := c.state
		c.mu.Unlock()
		c.emitReset(stoppedSessionID, st)
	}
	return stoppedSessionID
}

func (c *liveSubtitleController) tuningForOptions(st Settings, opts LiveStartOptions) liveaudio.Tuning {
	bufSecs := max(liveaudio.ClampTimeshiftBufferSecs(st.TimeshiftBufferSecs), liveaudio.ClampPauseBufferSecs(st.LiveSubtitlePauseBufferSecs))
	if opts.ASREnabled {
		return liveaudio.DefaultTuning(st.LiveSubtitleDelaySecs, bufSecs)
	}
	t := liveaudio.TimeshiftTuning(st.TimeshiftBufferSecs)
	t.PauseBufferSecs = liveaudio.ClampTimeshiftBufferSecs(st.TimeshiftBufferSecs)
	return t
}

func (c *liveSubtitleController) startSerialized(info PlayInfo, opts LiveStartOptions) (LiveSubtitleSnapshot, uint64, error) {
	c.stopSerialized()
	settings := c.svc.GetSettings()
	modelID := c.svc.EffectiveLiveSubtitleModel(settings)
	tuning := c.tuningForOptions(settings, opts)
	ctx, cancel := context.WithCancel(c.svc.ctx)
	doneCh, trCh := make(chan struct{}), make(chan liveTranslateJob, liveTranslateQueueCap)

	asrStatus := "idle"
	stateModelID := ""
	slowWarn := false
	if opts.ASREnabled {
		asrStatus = "loading"
		stateModelID = modelID
		slowWarn = speech.IsSlowForLive(modelID)
	}

	c.mu.Lock()
	c.runID++
	runID := c.runID
	c.timelineGen++
	c.seekGen = 1
	c.asrRingGen = 0
	c.hasPublishedMeta, c.lastPublishedMeta = false, icy.Meta{}
	c.active, c.desiredPaused, c.cancel, c.doneCh, c.translateCh = true, false, cancel, doneCh, trCh
	c.asrDesired, c.timeshiftDesired, c.holdOutput = opts.ASREnabled, opts.TimeshiftEnabled || opts.ASREnabled, opts.HoldOutput
	c.currentTuning = tuning
	c.clearTimelineLocked()
	c.state.Revision++
	c.state = LiveSubtitleState{
		Revision: c.state.Revision, SessionID: info.SessionID, StationUUID: info.Station.StationUUID,
		StationName: info.Station.Name, Active: true, ASREnabled: opts.ASREnabled, TimeshiftEnabled: c.timeshiftDesired,
		PendingTakeover: opts.HoldOutput,
		State:           livePlaybackStateConn, TargetDelayMs: liveaudio.FramesToMs(tuning.DelayFrames()),
		ASRStatus: asrStatus, ModelID: stateModelID, SlowModelWarning: slowWarn,
	}
	snap := LiveSubtitleSnapshot{State: c.state, Cues: []model.PodcastTranscriptCue{}, Translations: map[string]string{}}
	c.mu.Unlock()

	if !opts.HoldOutput {
		c.emitReset(info.SessionID, snap.State)
	}
	go c.runSession(ctx, runID, info, opts.StartCandidate, trCh, doneCh)
	return snap, runID, nil
}

func (c *liveSubtitleController) setASREnabled(expectedSessionID uint64, enabled bool) (LiveSubtitleState, error) {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	settings := c.svc.GetSettings()
	modelID := c.svc.EffectiveLiveSubtitleModel(settings)

	c.mu.Lock()
	if !c.active || (expectedSessionID != 0 && c.state.SessionID != expectedSessionID) {
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	if c.asrDesired == enabled {
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	runID, sessionID := c.runID, c.state.SessionID
	c.asrDesired = enabled
	c.timelineGen++
	if !enabled {
		asrCancel, asrDone := c.asrCancel, c.asrDone
		c.asrCancel, c.asrDone = nil, nil
		c.asrRingGen = 0
		c.asrGen++
		c.currentTuning.DelaySecs = liveaudio.DefaultTimeshiftDelaySecs
		p := c.player
		c.clearTimelineLocked()
		c.state.ASREnabled = false
		c.state.ASRStatus = "idle"
		c.state.ASRError = ""
		c.state.ModelID = ""
		c.state.SlowModelWarning = false
		c.state.TargetDelayMs = liveaudio.FramesToMs(liveaudio.SecsToFrames(liveaudio.DefaultTimeshiftDelaySecs))
		c.state.Revision++
		st := c.state
		c.mu.Unlock()

		if p != nil {
			p.SetTargetDelaySecs(liveaudio.DefaultTimeshiftDelaySecs, true, liveaudio.SecsToFrames(2), false)
		}
		if asrCancel != nil {
			asrCancel()
		}
		if asrDone != nil {
			<-asrDone
		}
		c.releaseLiveActiveIfCurrent(runID)
		c.emitReset(sessionID, st)
		return st, nil
	}

	// Enabling ASR on an active live session (hot start aligned with adjusted playback frame).
	speechCfg := c.svc.speechConfig()
	speechCfg.Model = modelID
	if modelID == "qwen3-asr-0.6b-int8" {
		speechCfg.Language = "auto"
	}
	c.currentSpeechCfg = speechCfg
	c.currentTuning.DelaySecs = liveaudio.ClampDelaySecs(settings.LiveSubtitleDelaySecs)
	p := c.player
	c.state.ASREnabled = true
	c.state.ASRStatus = "loading"
	c.state.ASRError = ""
	c.state.ModelID = modelID
	c.state.SlowModelWarning = speech.IsSlowForLive(modelID)
	c.state.TargetDelayMs = liveaudio.FramesToMs(c.currentTuning.DelayFrames())
	c.state.Revision++
	st := c.state
	c.mu.Unlock()

	effectiveFrame := int64(-1)
	if p != nil {
		effectiveFrame = p.SetTargetDelaySecs(settings.LiveSubtitleDelaySecs, false, 0, true)
	}

	c.mu.Lock()
	if c.active && c.runID == runID && c.asrDesired && c.sessionCtx != nil && c.ring != nil && c.asrCancel == nil {
		// Only attach if runSession did not already attach an ASR instance while SetTargetDelaySecs ran.
		c.attachASRLocked(c.sessionCtx, runID, sessionID, c.ring, c.player, c.currentTuning, speechCfg, c.translateCh, true, effectiveFrame)
	}
	c.mu.Unlock()

	if p != nil {
		st = c.applyPlayerState(runID, sessionID, p.Poll(), "", true, 0)
		return st, nil
	}
	c.emitState(st)
	return st, nil
}

func (c *liveSubtitleController) attachASRLocked(parent context.Context, runID, sessionID uint64, ring *liveaudio.SharedRing, player *liveaudio.DelayedPlayer, tuning liveaudio.Tuning, cfg speech.Config, trCh chan liveTranslateJob, hotStart bool, hotStartFrame int64) {
	if c.asrCancel != nil && c.asrRingGen == c.ringGen {
		return
	}
	if c.asrCancel != nil {
		c.asrCancel()
	}
	c.asrGen++
	gen := c.asrGen
	c.asrRingGen = c.ringGen
	asrCtx, asrCancel := context.WithCancel(parent)
	asrDone := make(chan struct{})
	c.asrCancel, c.asrDone = asrCancel, asrDone
	go func() {
		defer close(asrDone)
		c.runASRLoop(asrCtx, runID, gen, sessionID, ring, player, tuning, cfg, trCh, hotStart, hotStartFrame)
	}()
}

func (c *liveSubtitleController) detachASR(gracefulEOF bool, sessionCtx context.Context) {
	c.mu.Lock()
	asrCancel, asrDone := c.asrCancel, c.asrDone
	c.asrCancel, c.asrDone = nil, nil
	c.asrRingGen = 0
	if !gracefulEOF {
		c.asrGen++
	}
	c.mu.Unlock()
	if asrDone == nil {
		return
	}
	if gracefulEOF {
		grace := time.NewTimer(3 * time.Second)
		select {
		case <-asrDone:
			grace.Stop()
			if asrCancel != nil {
				asrCancel()
			}
		case <-sessionCtx.Done():
			grace.Stop()
			if asrCancel != nil {
				asrCancel()
			}
			<-asrDone
		case <-grace.C:
			if asrCancel != nil {
				asrCancel()
			}
			<-asrDone
		}
		c.mu.Lock()
		c.asrGen++
		c.mu.Unlock()
		return
	}
	if asrCancel != nil {
		asrCancel()
	}
	<-asrDone
}

func (c *liveSubtitleController) publishMetaForSeek(runID, seekGen, sessionID uint64, ring *liveaudio.SharedRing, frame int64) {
	if ring == nil {
		return
	}
	if meta, ok := ring.MetaAtFrame(frame); ok {
		c.publishDelayedMetaIfChanged(runID, seekGen, sessionID, meta)
	} else {
		c.clearDelayedMetaIfPublished(runID, seekGen, sessionID)
	}
}

func (c *liveSubtitleController) seekByMs(expectedSessionID uint64, deltaMs int64) (LiveSubtitleState, error) {
	c.mu.Lock()
	if !c.active || c.player == nil || (expectedSessionID != 0 && c.state.SessionID != expectedSessionID) {
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	c.seekGen++
	runID, seekGen, sessionID, p, ring := c.runID, c.seekGen, c.state.SessionID, c.player, c.ring
	c.mu.Unlock()

	pst, err := p.SeekByMs(deltaMs)
	if err != nil {
		return c.snapshot().State, err
	}
	c.publishMetaForSeek(runID, seekGen, sessionID, ring, pst.PlaybackFrame)
	return c.applyPlayerState(runID, sessionID, pst, "", true, seekGen), nil
}

func (c *liveSubtitleController) seekToMs(expectedSessionID uint64, targetMs int64) (LiveSubtitleState, error) {
	c.mu.Lock()
	if !c.active || c.player == nil || (expectedSessionID != 0 && c.state.SessionID != expectedSessionID) {
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	c.seekGen++
	runID, seekGen, sessionID, p, ring := c.runID, c.seekGen, c.state.SessionID, c.player, c.ring
	c.mu.Unlock()

	pst, err := p.SeekToFrame(liveaudio.MsToFrames(targetMs))
	if err != nil {
		return c.snapshot().State, err
	}
	c.publishMetaForSeek(runID, seekGen, sessionID, ring, pst.PlaybackFrame)
	return c.applyPlayerState(runID, sessionID, pst, "", true, seekGen), nil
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
		c.state.State = pick(nextPaused, livePlaybackStatePause, livePlaybackStateConn)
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
	return c.applyPlayerState(runID, sessionID, p.Poll(), "", true, 0), nil
}

func (c *liveSubtitleController) jumpToLive(expectedSessionID uint64) (LiveSubtitleState, error) {
	c.mu.Lock()
	if !c.active || c.player == nil || (expectedSessionID != 0 && c.state.SessionID != expectedSessionID) {
		st := c.state
		c.mu.Unlock()
		return st, nil
	}
	c.seekGen++
	runID, seekGen, sessionID, p, ring := c.runID, c.seekGen, c.state.SessionID, c.player, c.ring
	c.desiredPaused = false
	c.mu.Unlock()
	if err := p.JumpToLive(); err != nil {
		return c.snapshot().State, err
	}
	pst := p.Poll()
	c.publishMetaForSeek(runID, seekGen, sessionID, ring, pst.PlaybackFrame)
	c.svc.syncLiveServiceState(sessionID, livePlaybackStatePlay)
	return c.applyPlayerState(runID, sessionID, pst, "", true, seekGen), nil
}

func (c *liveSubtitleController) runSession(ctx context.Context, runID uint64, info PlayInfo, startCand int, trCh chan liveTranslateJob, doneCh chan struct{}) {
	sessionCtx, sessionCancel := context.WithCancel(ctx)
	c.mu.Lock()
	if c.active && c.runID == runID {
		c.sessionCtx = sessionCtx
	}
	c.mu.Unlock()
	trDone := make(chan struct{})
	go func() { defer close(trDone); c.runTranslationLoop(sessionCtx, runID, info.SessionID, trCh) }()
	defer func() {
		sessionCancel()
		c.detachASR(false, sessionCtx)
		<-trDone
		c.releaseLiveActiveIfCurrent(runID)
		close(doneCh)
	}()

	candidates := info.Candidates
	if startCand > 0 && startCand < len(candidates) {
		reordered := make([]string, 0, len(candidates))
		reordered = append(reordered, candidates[startCand])
		reordered = append(reordered, candidates[:startCand]...)
		reordered = append(reordered, candidates[startCand+1:]...)
		candidates = reordered
	}

	candIdx, candFails, reportedStarted := 0, 0, false
	var reconnects []time.Time
	retry := func(errMsg string) bool {
		candFails++
		return c.waitRetry(sessionCtx, runID, info.SessionID, &candIdx, &candFails, &reconnects, len(candidates), errMsg)
	}

	for sessionCtx.Err() == nil {
		if candIdx >= len(candidates) {
			c.setFailed(runID, info.SessionID, "radio:errorDisconnected")
			return
		}
		candidate := candidates[candIdx]
		c.resetTimelineForReconnect(runID, info.SessionID)

		settings := c.svc.GetSettings()
		modelID := c.svc.EffectiveLiveSubtitleModel(settings)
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
					if !retry("radio:errorNetwork") {
						return
					}
					continue
				}
			} else {
				relayURL = rurl
			}
		}

		c.mu.Lock()
		activeTuning := c.currentTuning
		c.currentSpeechCfg = speechCfg
		c.mu.Unlock()

		ingest, err := c.openIngest(sessionCtx, liveIngestRequest{candidate, relayURL, isHLS, activeTuning, speechCfg})
		if err != nil {
			if sessionCtx.Err() != nil {
				return
			}
			log.Printf("live ingest start failed (%s): %s", hostOf(candidate), speech.RedactURLs(err.Error()))
			if errors.Is(err, ErrTimeshiftRequiresFFmpeg) {
				candIdx++
				candFails = 0
				if candIdx >= len(candidates) {
					c.setFailed(runID, info.SessionID, ErrTimeshiftRequiresFFmpeg.Error())
					return
				}
				continue
			}
			if !retry(err.Error()) {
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
		// Re-read latest tuning/ASR state after openIngest so hot-toggles during connecting apply immediately.
		activeTuning = c.currentTuning
		if c.currentSpeechCfg.Model != "" {
			speechCfg = c.currentSpeechCfg
		}
		opts := []liveaudio.PlayerOption{
			liveaudio.WithInitialVolume(c.volume, c.muted),
			liveaudio.WithInitialPaused(c.desiredPaused),
			liveaudio.WithHoldOutput(c.holdOutput),
		}
		if !c.asrDesired {
			opts = append(opts, liveaudio.WithOverflowToOldest(liveaudio.SecsToFrames(2)))
		}
		if c.backendFactory != nil {
			opts = append(opts, liveaudio.WithBackendFactory(c.backendFactory))
		}
		c.mu.Unlock()

		player := liveaudio.NewDelayedPlayer(ingest.Ring(), activeTuning, opts...)
		c.mu.Lock()
		if !c.active || c.runID != runID {
			c.mu.Unlock()
			player.Close()
			_ = ingest.Close()
			return
		}
		c.ringGen++
		curRingGen := c.ringGen
		c.ingest, c.ring, c.player, c.state.IngestKind = ingest, ingest.Ring(), player, string(ingest.Kind())
		if c.asrDesired {
			c.attachASRLocked(sessionCtx, runID, info.SessionID, ingest.Ring(), player, c.currentTuning, speechCfg, trCh, false, -1)
		}
		ringHook := c.onRingChanged
		c.mu.Unlock()
		if ringHook != nil {
			ringHook(info.SessionID, curRingGen, ingest.Ring())
		}

		hadAudio, errMsg := c.drivePlaybackLoop(sessionCtx, runID, info, ingest, player, &reportedStarted)
		c.detachASR(sessionCtx.Err() == nil && ingest.Ring().Snapshot().EOF, sessionCtx)
		player.Close()
		if gs, ok := ingest.(liveaudio.GracefulStopper); ok && c.hasRecorderActive() {
			_ = gs.StopGraceful()
		} else {
			_ = ingest.Close()
		}
		c.mu.Lock()
		if c.player == player {
			c.player = nil
		}
		if c.ingest == ingest {
			c.ingest, c.ring = nil, nil
		}
		c.mu.Unlock()
		if sessionCtx.Err() != nil {
			return
		}
		if hadAudio {
			candFails = 0
		}
		if !retry(errMsg) {
			return
		}
	}
}

func (c *liveSubtitleController) hasRecorderActive() bool {
	c.mu.Lock()
	fn := c.hasActiveRecorder
	c.mu.Unlock()
	return fn != nil && fn()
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
	urlToOpen := orStr(req.RelayURL, req.CandidateURL)
	var env []string
	if strings.HasPrefix(urlToOpen, "http://127.0.0.1:") {
		for _, entry := range os.Environ() {
			key, _, _ := strings.Cut(entry, "=")
			switch strings.ToLower(key) {
			case "http_proxy", "https_proxy", "all_proxy", "no_proxy":
			default:
				env = append(env, entry)
			}
		}
		env = append(env, "NO_PROXY=127.0.0.1,localhost")
	}
	ffmpegPath := req.SpeechCfg.ResolvedFFmpegPath()
	if _, err := exec.LookPath(ffmpegPath); err != nil {
		return nil, ErrTimeshiftRequiresFFmpeg
	}
	return liveaudio.StartFFmpegIngest(ctx, liveaudio.FFmpegConfig{FfmpegPath: ffmpegPath, URL: urlToOpen, UserAgent: buildinfo.UserAgent(), Env: env, Tuning: req.Tuning})
}

func (c *liveSubtitleController) drivePlaybackLoop(ctx context.Context, runID uint64, info PlayInfo, ingest liveaudio.Ingest, player *liveaudio.DelayedPlayer, reportedStarted *bool) (hadAudio bool, errMsg string) {
	ticker := time.NewTicker(livePollInterval)
	defer ticker.Stop()
	var eofDrainDeadline time.Time
	stallStart, lastWritten := time.Now(), int64(0)
	for {
		select {
		case <-ctx.Done():
			return hadAudio, ""
		case <-ticker.C:
			c.mu.Lock()
			pollSeekGen := c.seekGen
			c.mu.Unlock()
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
			if pst.Playing || pst.Paused {
				if meta, ok := ingest.Ring().MetaAtFrame(pst.PlaybackFrame); ok {
					c.publishDelayedMetaIfChanged(runID, pollSeekGen, info.SessionID, meta)
				} else {
					c.clearDelayedMetaIfPublished(runID, pollSeekGen, info.SessionID)
				}
			}
			c.applyPlayerState(runID, info.SessionID, pst, string(ingest.Kind()), false, pollSeekGen)
			if snap.EOF {
				if !c.hasRecorderActive() {
					if tail := snap.WrittenFrames - pst.PlaybackFrame; pst.Playing && tail > liveaudio.PlaybackRate/10 {
						if eofDrainDeadline.IsZero() {
							eofDrainDeadline = time.Now().Add(time.Duration(liveaudio.FramesToMs(tail))*time.Millisecond + liveTailDrainGraceMargin)
						}
						if time.Now().Before(eofDrainDeadline) {
							continue
						}
					}
				}
				return hadAudio, snap.Error
			}
			if (!pst.Paused || c.hasRecorderActive()) && time.Since(stallStart) > 25*time.Second {
				return hadAudio, "radio:errorNetwork"
			}
		}
	}
}

func (c *liveSubtitleController) publishDelayedMetaIfChanged(runID, seekGen, sessionID uint64, meta icy.Meta) {
	c.mu.Lock()
	if !c.active || c.runID != runID || c.holdOutput || (seekGen != 0 && c.seekGen != seekGen) {
		c.mu.Unlock()
		return
	}
	if c.hasPublishedMeta && c.lastPublishedMeta == meta {
		c.mu.Unlock()
		return
	}
	c.lastPublishedMeta = meta
	c.hasPublishedMeta = true
	c.mu.Unlock()
	c.publishDelayedMeta(sessionID, meta)
}

func (c *liveSubtitleController) clearDelayedMetaIfPublished(runID, seekGen, sessionID uint64) {
	c.mu.Lock()
	if !c.active || c.runID != runID || c.holdOutput || (seekGen != 0 && c.seekGen != seekGen) || !c.hasPublishedMeta {
		c.mu.Unlock()
		return
	}
	if c.lastPublishedMeta == (icy.Meta{}) {
		c.mu.Unlock()
		return
	}
	c.lastPublishedMeta = icy.Meta{}
	c.mu.Unlock()
	c.publishDelayedMeta(sessionID, icy.Meta{})
}

func (c *liveSubtitleController) publishDelayedMeta(sessionID uint64, meta icy.Meta) {
	pub := meta
	pub.ArtworkURL = c.svc.mediaURL(meta.ArtworkURL)
	_ = EventICYMeta.Broadcast(PlaybackMeta{sessionID, 1, pub})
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

func (c *liveSubtitleController) runASRLoop(ctx context.Context, runID, asrGen, sessionID uint64, ring *liveaudio.SharedRing, player *liveaudio.DelayedPlayer, tuning liveaudio.Tuning, cfg speech.Config, trCh chan liveTranslateJob, hotStart bool, hotStartFrame int64) {
	c.setASRStatusForGen(runID, asrGen, "loading", "")
	c.svc.ensureSubtitles().setLiveActive(true)
	defer c.releaseLiveActiveIfCurrent(runID)

	c.mu.Lock()
	recFactory := c.recognizerFactory
	c.mu.Unlock()
	opts := speech.LiveStartOptions{Epoch: runID, DelaySecs: liveaudio.ClampDelaySecs(tuning.DelaySecs)}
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
			c.setASRStatusForGen(runID, asrGen, "failed", err.Error())
		}
		return
	}

	loopCtx, loopCancel := context.WithCancel(ctx)
	eventsDone := make(chan struct{})
	defer func() { loopCancel(); _ = rec.Close(); <-eventsDone }()
	c.setASRStatusForGen(runID, asrGen, "listening", "")

	go func() {
		defer close(eventsDone)
		defer loopCancel()
		for ev := range rec.Events() {
			if ctx.Err() != nil {
				return
			}
			switch ev.Type {
			case speech.LiveEventListening:
				c.setASRStatusForGen(runID, asrGen, "listening", "")
			case speech.LiveEventDecoding:
				c.setASRStatusForGen(runID, asrGen, "decoding", "")
			case speech.LiveEventSegment:
				c.appendCueForGen(runID, asrGen, sessionID, model.PodcastTranscriptCue{StartMs: ev.Segment.StartMs, EndMs: ev.Segment.EndMs, Text: ev.Segment.Text, Words: ev.Segment.Words}, trCh)
			case speech.LiveEventError:
				if ev.Err != nil && ctx.Err() == nil {
					c.releaseLiveActiveIfCurrent(runID)
					c.setASRStatusForGen(runID, asrGen, "failed", ev.Err.Error())
				}
				return
			case speech.LiveEventDone:
				return
			}
		}
	}()

	ds, stereoBuf := liveaudio.NewDownsampler(), make([]float32, liveASRChunkFrames48k*liveaudio.PlaybackChannels)
	var monoBuf []float32
	cursor := liveaudio.AlignDownDecimation(ring.OldestFrame())
	if hotStart {
		snap := ring.Snapshot()
		nearLive := max(snap.OldestFrame, snap.WrittenFrames-liveaudio.SecsToFrames(liveaudio.DefaultTimeshiftDelaySecs))
		target := nearLive
		if hotStartFrame >= 0 {
			target = max(snap.OldestFrame, min(nearLive, hotStartFrame))
		}
		cursor = liveaudio.AlignUpDecimation(target)
	}
	ctxFeeder, hasCtxFeeder := rec.(interface {
		FeedContext(context.Context, uint64, []float32) bool
	})
	finisher, hasFinisher := rec.(interface{ Finish(context.Context) error })
	feedSamples := func(start uint64, samples []float32) bool {
		if len(samples) == 0 {
			return true
		}
		if hasCtxFeeder {
			return ctxFeeder.FeedContext(loopCtx, start, samples)
		}
		return rec.Feed(start, samples)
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
				fCtx, fCancel := context.WithTimeout(loopCtx, 3*time.Second)
				_ = finisher.Finish(fCtx)
				fCancel()
			}
			return
		case liveaudio.ReadCancelled:
			return
		}
	}
}

func (c *liveSubtitleController) appendCue(runID, sessionID uint64, cue model.PodcastTranscriptCue, trCh chan liveTranslateJob) {
	c.appendCueForGen(runID, 0, sessionID, cue, trCh)
}

func (c *liveSubtitleController) appendCueForGen(runID, asrGen, sessionID uint64, cue model.PodcastTranscriptCue, trCh chan liveTranslateJob) {
	if strings.TrimSpace(cue.Text) == "" || cue.EndMs <= cue.StartMs {
		return
	}
	c.mu.Lock()
	if !c.active || c.runID != runID || (asrGen != 0 && (!c.asrDesired || c.asrGen != asrGen)) {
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
			c.cues, trimmed = c.cues[:len(c.cues)-drop], true
		}
	}
	if len(c.cues) > liveMaxCues+liveCueTrimHysteresisCount {
		copy(c.cues, c.cues[len(c.cues)-liveMaxCues:])
		c.cues, trimmed = c.cues[:liveMaxCues], true
	}
	var payload []model.PodcastTranscriptCue
	if trimmed {
		payload = append([]model.PodcastTranscriptCue(nil), c.cues...)
	} else {
		payload = []model.PodcastTranscriptCue{cue}
	}
	c.mu.Unlock()

	c.emitCues(LiveSubtitleCuesEvent{sessionID, trimmed, payload})
	if c.svc.GetSettings().SubtitleTranslationMode != translate.ModeOff && trCh != nil {
		c.enqueueTranslation(trCh, gen, cue)
	}
}

func (c *liveSubtitleController) enqueueTranslation(ch chan liveTranslateJob, gen uint64, cue model.PodcastTranscriptCue) {
	if !translate.ShouldSkipTranslation(cue.Text) {
		sendLatest(ch, liveTranslateJob{gen, cue})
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
		batchFn := c.svc.translateBatchFn
		if batchFn == nil {
			batchFn = c.svc.ensureTranslateManager().TranslateBatch
		}
		res, err := batchFn(ctx, c.svc.translateConfig(), packID, items)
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

func (c *liveSubtitleController) applyPlayerState(runID, sessionID uint64, pst liveaudio.PlayerState, ingestKind string, forceEmit bool, expectedSeekGen uint64) LiveSubtitleState {
	c.mu.Lock()
	if !c.active || c.runID != runID || (expectedSeekGen != 0 && expectedSeekGen != c.seekGen) {
		out := c.state
		c.mu.Unlock()
		return out
	}
	prev, next := c.state, c.state
	holding := c.holdOutput
	next.IngestKind = orStr(ingestKind, next.IngestKind)
	next.ASREnabled, next.TimeshiftEnabled, next.PendingTakeover = c.asrDesired, c.timeshiftDesired, holding
	next.BufferedMs, next.TargetDelayMs, next.OldestMs, next.WrittenMs, next.PositionMs, next.LagMs, next.OverflowCount = pst.BufferedMs, pst.TargetDelayMs, pst.OldestMs, pst.WrittenMs, pst.PlaybackMs, pst.LagMs, pst.OverflowCount
	switch {
	case pst.Paused || c.desiredPaused:
		next.State = livePlaybackStatePause
	case pst.Playing:
		next.State, next.Error = livePlaybackStatePlay, ""
	case pst.Buffering:
		next.State = pick(pst.WrittenFrame > 0, livePlaybackStateBuf, livePlaybackStateConn)
	}
	stateChanged := next.State != prev.State
	important := forceEmit || stateChanged || next.LagMs != prev.LagMs || next.OverflowCount != prev.OverflowCount ||
		next.IngestKind != prev.IngestKind || next.PendingTakeover != prev.PendingTakeover || (next.State != livePlaybackStatePlay && next.BufferedMs != prev.BufferedMs)
	posChanged := next.PositionMs != prev.PositionMs || next.BufferedMs != prev.BufferedMs
	now := time.Now()
	shouldEmit := !holding && (important || (posChanged && (c.lastStateEmitTime.IsZero() || now.Sub(c.lastStateEmitTime) >= liveStateHeartbeatInterval)))
	if important || posChanged {
		if shouldEmit {
			next.Revision++
			c.lastStateEmitTime = now
		}
		c.state = next
	}
	out := c.state
	c.mu.Unlock()
	if stateChanged && !holding {
		c.svc.syncLiveServiceState(sessionID, out.State)
	}
	if shouldEmit {
		c.emitState(out)
	}
	return out
}

func (c *liveSubtitleController) setASRStatusForGen(runID, asrGen uint64, status, errMsg string) {
	c.mu.Lock()
	if !c.active || c.runID != runID || !c.asrDesired || (asrGen != 0 && c.asrGen != asrGen) || (c.state.ASRStatus == status && c.state.ASRError == errMsg) {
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
	holding := c.holdOutput
	c.active, c.desiredPaused, c.asrDesired, c.timeshiftDesired, c.holdOutput, c.player, c.ingest, c.ring = false, false, false, false, false, nil, nil, nil
	c.state.Revision++
	c.state.Active, c.state.ASREnabled, c.state.TimeshiftEnabled, c.state.PendingTakeover, c.state.State, c.state.ASRStatus, c.state.Error = false, false, false, false, livePlaybackStateFailed, "idle", errMsg
	st := c.state
	c.mu.Unlock()
	c.svc.ensureSubtitles().setLiveActive(false)
	if !holding {
		c.svc.syncLiveServiceState(sessionID, livePlaybackStateFailed)
		c.emitState(st)
	}
}

func (c *liveSubtitleController) resetTimelineForReconnect(runID, sessionID uint64) {
	c.mu.Lock()
	if !c.active || c.runID != runID {
		c.mu.Unlock()
		return
	}
	holding := c.holdOutput
	c.timelineGen++
	c.hasPublishedMeta, c.lastPublishedMeta = false, icy.Meta{}
	c.clearTimelineLocked()
	c.state.Revision++
	c.state.State = pick(c.desiredPaused, livePlaybackStatePause, livePlaybackStateConn)
	c.state.BufferedMs, c.state.OldestMs, c.state.WrittenMs, c.state.PositionMs, c.state.LagMs, c.state.OverflowCount, c.state.Error = 0, 0, 0, 0, 0, 0, ""
	st := c.state
	c.mu.Unlock()
	if !holding {
		c.publishDelayedMeta(sessionID, icy.Meta{})
		c.svc.syncLiveServiceState(sessionID, st.State)
		c.emitReset(sessionID, st)
	}
}

func (c *liveSubtitleController) waitRetry(ctx context.Context, runID, sessionID uint64, candIdx, candFails *int, reconnects *[]time.Time, totalCandidates int, errMsg string) bool {
	now, filtered := time.Now(), (*reconnects)[:0]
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
			c.setFailed(runID, sessionID, orStr(errMsg, "radio:errorDisconnected"))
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
	emitHooked(c.svc.ctx, hook, event, ev)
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
