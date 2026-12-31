package app

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/liveaudio"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/translate"
)

const (
	recordingStateIdle      = "idle"
	recordingStateStarting  = "starting"
	recordingStateRecording = "recording"
	recordingStateSaving    = "saving"
	recordingStateFailed    = "failed"

	recordingTakeoverTimeout = 8 * time.Second
	recordingConfirmTimeout  = 15 * time.Second
)

var (
	EventRecordingState        = mygo.NewEvent[RecordingState]("recordingState")
	ErrRecordingActive         = errors.New("radio:recordingAlreadyActive")
	ErrRecordingInactive       = errors.New("radio:recordingNotActive")
	ErrRecordingNoRadio        = errors.New("radio:noPlayableURL")
	ErrRecordingNotManaged     = errors.New("radio:recordingNotManaged")
	ErrRecordingSavedUnindexed = errors.New("radio:recordingSavedUnindexed")
)

type RecordingState struct {
	Revision      uint64 `json:"revision"`
	RecordingID   uint64 `json:"recordingId,omitempty"`
	Active        bool   `json:"active"`
	Status        string `json:"status"`
	SessionID     uint64 `json:"sessionId"`
	StationUUID   string `json:"stationUuid"`
	StationName   string `json:"stationName"`
	Format        string `json:"format,omitempty"`
	DurationMs    int64  `json:"durationMs"`
	Bytes         int64  `json:"bytes"`
	HadGap        bool   `json:"hadGap,omitempty"`
	Warning       string `json:"warning,omitempty"`
	IndexFailed   bool   `json:"indexFailed,omitempty"`
	Error         string `json:"error,omitempty"`
	LastItemID    string `json:"lastItemId,omitempty"`
	LastPath      string `json:"lastPath,omitempty"`
	TemporaryLive bool   `json:"temporaryLive,omitempty"`
	TakeoverRunID uint64 `json:"takeoverRunId,omitempty"`
}

type RecordingResult struct {
	RecordingID uint64                `json:"recordingId,omitempty"`
	Item        *model.LocalAudioItem `json:"item,omitempty"`
	Path        string                `json:"path,omitempty"`
	Format      string                `json:"format,omitempty"`
	DurationMs  int64                 `json:"durationMs"`
	SizeBytes   int64                 `json:"sizeBytes"`
	HadGap      bool                  `json:"hadGap,omitempty"`
	Warning     string                `json:"warning,omitempty"`
	IndexFailed bool                  `json:"indexFailed,omitempty"`
}

type RecordingRecoveryResult struct {
	Recovered   []model.LocalAudioItem `json:"recovered"`
	FailedCount int                    `json:"failedCount"`
}

type recordingTask struct {
	gen         uint64
	sessionID   uint64
	stationName string
	cancelStart context.CancelFunc
	stopping    atomic.Bool
	done        chan struct{}
	doneOnce    sync.Once

	mu            sync.Mutex
	tookOver      bool
	takeoverRunID uint64
	rec           *liveaudio.LiveRecorder
	partPath      string
	ringGen       uint64
	result        RecordingResult
	resultErr     error
	finishedOK    bool
}

func (t *recordingTask) setTakeover(runID uint64) {
	t.mu.Lock()
	t.tookOver = true
	t.takeoverRunID = runID
	t.mu.Unlock()
}

func (t *recordingTask) takeoverInfo() (bool, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.tookOver, t.takeoverRunID
}

func (t *recordingTask) finishDone() {
	t.doneOnce.Do(func() { close(t.done) })
}

func (t *recordingTask) requestStop() {
	t.requestStopWithDeadline(time.Time{})
}

func (t *recordingTask) requestStopWithDeadline(deadline time.Time) {
	t.stopping.Store(true)
	if t.cancelStart != nil {
		t.cancelStart()
	}
	t.mu.Lock()
	rec := t.rec
	t.mu.Unlock()
	if rec != nil {
		if !deadline.IsZero() {
			rec.RequestStopWithDeadline(deadline)
		} else {
			rec.RequestStop()
		}
	}
}

func (t *recordingTask) forceTerminateKeepPart() {
	t.stopping.Store(true)
	if t.cancelStart != nil {
		t.cancelStart()
	}
	t.mu.Lock()
	rec := t.rec
	t.mu.Unlock()
	if rec != nil {
		rec.ForceTerminateKeepPart()
	}
}

type recordingController struct {
	svc             *Service
	mu              sync.Mutex
	state           RecordingState
	recGen          uint64
	task            *recordingTask
	shuttingDown    atomic.Bool
	confirmTimeout  time.Duration
	shutdownTimeout time.Duration
	stateHook       func(RecordingState)
	diskFn          func(dir string) (uint64, error)
	writerFn        func(ctx context.Context, dir, stationName, ffmpegPath string, meta liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error)
	afterVerifyHook func(filePath string)
}

func newRecordingController(svc *Service) *recordingController {
	return &recordingController{
		svc:   svc,
		state: RecordingState{Status: recordingStateIdle},
	}
}

func (s *Service) ensureRecorder() *recordingController {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recorder == nil {
		rc := newRecordingController(s)
		s.recorder = rc
		if s.liveSubtitles == nil {
			s.liveSubtitles = newLiveSubtitleController(s)
		}
		s.liveSubtitles.mu.Lock()
		s.liveSubtitles.hasActiveRecorder = rc.isActive
		s.liveSubtitles.onRingChanged = rc.onLiveRingChanged
		s.liveSubtitles.mu.Unlock()
	}
	return s.recorder
}

func (s *Service) hasActiveRecording() bool {
	s.mu.Lock()
	rc := s.recorder
	s.mu.Unlock()
	return rc != nil && rc.isActive()
}

func (s *Service) stopRecordingForSession(sessionID uint64) {
	s.mu.Lock()
	rc := s.recorder
	s.mu.Unlock()
	if rc == nil || rc.shuttingDown.Load() {
		return
	}
	if _, err := rc.stopMatchingSession(sessionID, 5*time.Second); err != nil && !errors.Is(err, ErrRecordingInactive) {
		log.Printf("recording stop on session change: %v", err)
	}
}

func (s *Service) effectiveRecordingDir() string {
	if override := strings.TrimSpace(s.recordingDirOverride); override != "" {
		return override
	}
	if custom := strings.TrimSpace(s.GetSettings().RecordingDir); custom != "" {
		return custom
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, "Music", "Radio Desktop", "Recordings")
	}
	return filepath.Join(s.dataDir, "recordings")
}

// --- Public Service bindings ---

func (s *Service) GetRecordingState() RecordingState {
	return s.ensureRecorder().snapshot()
}

func (s *Service) StartRadioRecording(sessionID uint64, mode string, preRollSecs int) (RecordingState, error) {
	return s.ensureRecorder().start(sessionID, mode, preRollSecs)
}

func (s *Service) StopRadioRecording() (RecordingResult, error) {
	return s.ensureRecorder().stopMatchingSession(0, 15*time.Second)
}

// CancelPendingTakeoverRecording atomically cancels ONLY an unconfirmed temporary takeover
// matching (sessionID, takeoverRunID). Returns "confirmed" (no-op) if takeover was already
// confirmed, "cancelled" if the pending takeover was aborted, or "gone" if no longer active.
func (s *Service) CancelPendingTakeoverRecording(sessionID uint64, takeoverRunID uint64) (string, error) {
	return s.ensureRecorder().cancelPendingTakeover(sessionID, takeoverRunID)
}

func (s *Service) SaveRadioClip(sessionID uint64, durationSecs int) (RecordingResult, error) {
	return s.ensureRecorder().saveClip(sessionID, durationSecs)
}

func (s *Service) RecordingsList(ctx context.Context, query, status, sortBy string) ([]model.LocalAudioItem, error) {
	return s.store.ListLocalAudioByOrigin(ctx, model.LocalAudioOriginRecording, query, status, sortBy)
}

// RecordingRemove removes a recording from the library. When deleteFile is true, physical deletion
// requires app-managed ownership (never deleting relocated user files), verifies regular file
// identity (size + mtime), and deletes the file BEFORE removing the DB row so failures stay retryable.
func (s *Service) RecordingRemove(itemID string, deleteFile bool) error {
	if !model.IsLocalAudioID(itemID) {
		return ErrLocalAudioInvalid
	}
	if !deleteFile {
		item, err := s.store.GetLocalAudio(itemID)
		if err != nil {
			return err
		}
		if item.Origin != model.LocalAudioOriginRecording {
			return ErrLocalAudioInvalid
		}
		return s.LocalAudioRemove(itemID)
	}

	if !s.beginLocalAudioOp(itemID, "removing") {
		return ErrLocalAudioChanged
	}
	defer s.endLocalAudioOp(itemID)

	item, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return err
	}
	if item.Origin != model.LocalAudioOriginRecording {
		return ErrLocalAudioInvalid
	}
	if !item.Managed {
		return ErrRecordingNotManaged
	}

	s.revokeLocalFile(itemID)
	s.stopActiveLocalPlayback(itemID, true)
	s.cancelAndWaitTranscription(itemID)
	s.cancelAndWaitTranslationDiscard(itemID)

	// Verify file identity using Lstat (refusing symlinks and replaced files) BEFORE deleting.
	if item.FilePath != "" {
		linfo, lerr := os.Lstat(item.FilePath)
		if lerr != nil {
			if !os.IsNotExist(lerr) {
				return lerr
			}
		} else {
			if !linfo.Mode().IsRegular() || linfo.Size() != item.SizeBytes || linfo.ModTime().UnixNano() != item.MtimeNs {
				return ErrLocalAudioChanged
			}
			// Delete physical file BEFORE deleting DB record so a failed delete preserves retryable state.
			if rmErr := os.Remove(item.FilePath); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
		}
	}

	deleted, err := s.store.DeleteLocalAudio(itemID)
	if err != nil {
		return err
	}
	s.revokeLocalFile(itemID)
	s.stopActiveLocalPlayback(itemID, true)
	if deleted {
		_ = podcast.RemoveTranscriptCaches(s.podcastDataDir(), itemID)
		_ = translate.RemoveItemCaches(s.podcastDataDir(), itemID)
		emitHooked(s.ctx, nil, EventLocalAudioChanged, LocalAudioChangeEvent{Action: "removed", ItemID: itemID, MediaChanged: true})
		emitHooked(s.ctx, nil, EventPodcastChanged, "storage")
	}
	return nil
}

func (s *Service) RecoverRecordings() (RecordingRecoveryResult, error) {
	return s.ensureRecorder().recoverInterrupted()
}

func (s *Service) SelectRecordingDirDialog() (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Directory: true, CreateDirectories: true})
	if err != nil || len(paths) == 0 || strings.TrimSpace(paths[0]) == "" {
		return "", err
	}
	dir := strings.TrimSpace(paths[0])
	if _, err := s.UpdateSettings(SettingsPatch{RecordingDir: &dir}); err != nil {
		return "", err
	}
	return dir, nil
}

// --- Controller implementation ---

func (rc *recordingController) isActive() bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.task != nil
}

func (rc *recordingController) snapshot() RecordingState {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.state
}

func (rc *recordingController) emitStateLocked() {
	if rc.shuttingDown.Load() {
		return
	}
	st := rc.state
	hook := rc.stateHook
	go emitHooked(rc.svc.ctx, hook, EventRecordingState, st)
}

func (rc *recordingController) notifyPower() {
	// Never synchronously invoke main-thread callbacks during shutdown (prevents OnWillQuit deadlock).
	if rc.shuttingDown.Load() {
		return
	}
	rc.svc.powerChanged()
}

func (rc *recordingController) onLiveRingChanged(sessionID uint64, ringGen uint64, ring *liveaudio.SharedRing) {
	rc.mu.Lock()
	task := rc.task
	rc.mu.Unlock()
	if task == nil || task.sessionID != sessionID || ring == nil {
		return
	}
	task.mu.Lock()
	rec := task.rec
	if ringGen > task.ringGen {
		task.ringGen = ringGen
	}
	task.mu.Unlock()
	if rec != nil {
		rec.AttachRing(ring)
	}
}

// stopForShutdown shares a single bounded deadline across starting/recording/saving,
// suppresses main-thread power callbacks, and force-terminates stuck encoders while preserving .part.
func (rc *recordingController) stopForShutdown(timeout time.Duration) {
	rc.shuttingDown.Store(true)
	rc.mu.Lock()
	task := rc.task
	overrideTimeout := rc.shutdownTimeout
	rc.mu.Unlock()
	if task == nil {
		return
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if overrideTimeout > 0 && overrideTimeout < timeout {
		timeout = overrideTimeout
	}
	deadline := time.Now().Add(timeout)
	task.requestStopWithDeadline(deadline)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-task.done:
		return
	case <-timer.C:
		log.Printf("recording shutdown finalize timed out after %s; terminating encoder and preserving .part", timeout)
		task.forceTerminateKeepPart()
		select {
		case <-task.done:
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (rc *recordingController) registerRecordingItem(filePath, stationName string, expected liveaudio.RecordingIdentity) (*model.LocalAudioItem, error) {
	// Require verified SHA-256 identity before granting Managed=true physical deletion ownership.
	if expected.SHA256 == "" || expected.SizeBytes <= 0 {
		return nil, ErrLocalAudioChanged
	}
	verifiedInfo, verr := liveaudio.VerifyRegularFileIdentity(filePath, expected)
	if verr != nil {
		return nil, verr
	}
	if hook := rc.afterVerifyHook; hook != nil {
		hook(filePath)
	}

	p, err := probeLocalAudioFile(filePath)
	if err != nil {
		return nil, err
	}
	// Confirm via os.SameFile that the probed path is still the EXACT same regular file inode
	// that passed SHA-256 verification (catches same-size + same-mtime replacements and symlinks).
	linfoAfter, aerr := os.Lstat(filePath)
	if aerr != nil || !linfoAfter.Mode().IsRegular() || !os.SameFile(verifiedInfo, linfoAfter) ||
		linfoAfter.Size() != verifiedInfo.Size() || !linfoAfter.ModTime().Equal(verifiedInfo.ModTime()) ||
		p.sizeBytes != verifiedInfo.Size() || p.mtimeNs != verifiedInfo.ModTime().UnixNano() {
		return nil, ErrLocalAudioChanged
	}

	title := strings.TrimSpace(stationName)
	if title != "" {
		title = title + " · " + time.Now().Format("2006-01-02 15:04")
	} else {
		title = p.title
	}
	saved, _, err := rc.svc.store.InsertOrGetLocalAudio(model.LocalAudioItem{
		FilePath:   p.canonPath,
		FileName:   p.fileName,
		Title:      title,
		Origin:     model.LocalAudioOriginRecording,
		Managed:    true,
		Mime:       p.mime,
		SizeBytes:  p.sizeBytes,
		MtimeNs:    p.mtimeNs,
		DurationMs: p.durationMs,
	})
	if err != nil {
		return nil, err
	}
	if !rc.shuttingDown.Load() {
		emitHooked(rc.svc.ctx, nil, EventLocalAudioChanged, LocalAudioChangeEvent{Action: "recording-saved", ItemID: saved.ID})
	}
	return &saved, nil
}

func (rc *recordingController) start(expectedSessionID uint64, mode string, preRollSecs int) (RecordingState, error) {
	if rc.shuttingDown.Load() {
		return rc.snapshot(), context.Canceled
	}

	rc.svc.mu.Lock()
	if rc.svc.closing {
		rc.svc.mu.Unlock()
		return rc.snapshot(), context.Canceled
	}
	curSelected := rc.svc.selected
	curSID := rc.svc.sessionID
	curCandidate := rc.svc.candidate
	rc.svc.mu.Unlock()

	if curSelected.SessionID == 0 || len(curSelected.Candidates) == 0 {
		return rc.snapshot(), ErrRecordingNoRadio
	}
	if expectedSessionID != 0 && expectedSessionID != curSID {
		return rc.snapshot(), errors.New("radio:staleSession")
	}
	targetSID := curSID
	stationUUID := curSelected.Station.StationUUID
	stationName := orStr(strings.TrimSpace(curSelected.Station.Name), "Radio")

	startCtx, cancelStart := context.WithCancel(rc.svc.ctx)
	rc.mu.Lock()
	if rc.shuttingDown.Load() {
		rc.mu.Unlock()
		cancelStart()
		return rc.snapshot(), context.Canceled
	}
	if rc.task != nil {
		st := rc.state
		rc.mu.Unlock()
		cancelStart()
		return st, ErrRecordingActive
	}
	rc.recGen++
	gen := rc.recGen
	task := &recordingTask{
		gen:         gen,
		sessionID:   targetSID,
		stationName: stationName,
		cancelStart: cancelStart,
		done:        make(chan struct{}),
	}
	rc.task = task
	rc.state.Revision++
	rc.state = RecordingState{
		Revision:    rc.state.Revision,
		RecordingID: gen,
		Active:      true,
		Status:      recordingStateStarting,
		SessionID:   targetSID,
		StationUUID: stationUUID,
		StationName: stationName,
	}
	rc.emitStateLocked()
	rc.mu.Unlock()
	rc.notifyPower()

	ctrl := rc.svc.ensureLiveSubtitles()
	ctrl.mu.Lock()
	ctrl.hasActiveRecorder = rc.isActive
	ctrl.onRingChanged = rc.onLiveRingChanged
	ctrl.mu.Unlock()

	isTaskStillValid := func() bool {
		if task.stopping.Load() || rc.shuttingDown.Load() || startCtx.Err() != nil {
			return false
		}
		rc.svc.mu.Lock()
		validSess := !rc.svc.closing && rc.svc.sessionID == targetSID
		rc.svc.mu.Unlock()
		if !validSess {
			return false
		}
		rc.mu.Lock()
		stillCurrent := rc.task == task
		rc.mu.Unlock()
		return stillCurrent
	}

	failStart := func(err error, writer liveaudio.RecordingWriter) (RecordingState, error) {
		cancelStart()
		if writer != nil {
			writer.Abort()
		}
		rc.mu.Lock()
		if rc.task == task {
			rc.task = nil
		}
		rc.state.Revision++
		status := recordingStateFailed
		errText := ""
		if err != nil {
			errText = err.Error()
		}
		if errors.Is(err, context.Canceled) {
			status = recordingStateIdle
			errText = ""
		}
		rc.state = RecordingState{
			Revision:    rc.state.Revision,
			RecordingID: task.gen,
			Active:      false,
			Status:      status,
			SessionID:   targetSID,
			StationUUID: stationUUID,
			StationName: stationName,
			Error:       errText,
		}
		st := rc.state
		rc.emitStateLocked()
		rc.mu.Unlock()
		// Clean up only the unconfirmed pending takeover session BEFORE closing task.done
		// without touching WebView playback state, Now Playing, or re-entering stopRecordingForSession.
		if tookOver, runID := task.takeoverInfo(); tookOver {
			ctrl.abortPendingTakeover(targetSID, runID)
		}
		task.mu.Lock()
		task.resultErr = err
		task.mu.Unlock()
		task.finishDone()
		rc.notifyPower()
		return st, err
	}

	_, _, _, ringGen, ring, player, liveActive := ctrl.activeMediaHandle(targetSID)

	// Decision D1 (Two-phase takeover): if Go engine is not active, pre-warm Go ingest with
	// HoldOutput=true so WebView keeps playing uninterrupted until PCM + writer are both ready.
	if !liveActive {
		_, runID, err := ctrl.startValidatedWithRunID(targetSID, LiveStartOptions{
			ASREnabled:       false,
			TimeshiftEnabled: true,
			HoldOutput:       true,
			StartCandidate:   curCandidate,
		})
		if err != nil {
			return failStart(err, nil)
		}
		task.setTakeover(runID)
		mode = "now"
		preRollSecs = 0
	}

	// Wait for first PCM while respecting cancellation/session change/shutdown.
	if ring == nil || ring.WrittenFrames() == 0 {
		deadline := time.Now().Add(recordingTakeoverTimeout)
		ticker := time.NewTicker(25 * time.Millisecond)
		for {
			if !isTaskStillValid() {
				ticker.Stop()
				return failStart(context.Canceled, nil)
			}
			_, _, _, rg, r, p, ok := ctrl.activeMediaHandle(targetSID)
			if !ok {
				ticker.Stop()
				st := ctrl.snapshot().State
				return failStart(errors.New(orStr(st.Error, "radio:errorDisconnected")), nil)
			}
			if r != nil && r.WrittenFrames() > 0 {
				ringGen, ring, player = rg, r, p
				break
			}
			if time.Now().After(deadline) {
				ticker.Stop()
				return failStart(errors.New("radio:errorNetwork"), nil)
			}
			select {
			case <-startCtx.Done():
				ticker.Stop()
				return failStart(context.Canceled, nil)
			case <-ticker.C:
			}
		}
		ticker.Stop()
	}

	if !isTaskStillValid() {
		return failStart(context.Canceled, nil)
	}

	// Anchor start/pre-roll snapshot IMMEDIATELY BEFORE openWriter() so FFmpeg startup/probe latency
	// cannot drift "now", "preroll", or "playback" boundaries or lose pre-roll on reconnect.
	startRingGen, startRing := ringGen, ring
	snap := ring.Snapshot()
	var startFrame, snapEnd int64
	var preRoll []float32
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "preroll":
		wantFrames := liveaudio.SecsToFrames(max(1, preRollSecs))
		reqStart := max(int64(0), snap.WrittenFrames-wantFrames)
		startFrame, snapEnd, preRoll = ring.CopyRange(reqStart, snap.WrittenFrames)
	case "playback":
		playFrame := snap.WrittenFrames
		if player != nil {
			pst := player.Poll()
			if pst.PlaybackFrame > 0 || pst.Playing || pst.Paused {
				playFrame = pst.PlaybackFrame
			}
		}
		startFrame, snapEnd, preRoll = ring.CopyRange(playFrame, snap.WrittenFrames)
	default: // "now"
		startFrame, snapEnd = snap.WrittenFrames, snap.WrittenFrames
	}

	dir := rc.svc.effectiveRecordingDir()
	ffmpegPath := rc.svc.speechConfig().ResolvedFFmpegPath()
	metaTitle := stationName
	if meta, ok := ring.MetaAtFrame(snap.WrittenFrames); ok && strings.TrimSpace(meta.Title) != "" {
		metaTitle = meta.Title
	}
	meta := liveaudio.AudioMetadata{
		Title:       metaTitle,
		StationName: stationName,
		Comment:     "Recorded by Radio Desktop",
	}

	openWriter := rc.writerFn
	if openWriter == nil {
		openWriter = liveaudio.OpenRecordingWriter
	}
	writer, err := openWriter(startCtx, dir, stationName, ffmpegPath, meta, time.Now())
	if err != nil {
		return failStart(err, nil)
	}

	// Re-validate session & check whether a reconnect swapped or is swapping rings during openWriter().
	if !isTaskStillValid() {
		return failStart(context.Canceled, writer)
	}
	_, _, _, latestRG, latestRing, _, ok := ctrl.activeMediaHandle(targetSID)
	if !ok {
		return failStart(errors.New("radio:errorDisconnected"), writer)
	}

	// Preserve any tail PCM that arrived on startRing between user click and disconnect
	// (using CopyRange so even a cancelled old ring's unread frames are never lost).
	initialHadGap := false
	attachRingGen := startRingGen
	initialRing := startRing
	if latestRing == nil {
		// Reconnect is actively in progress: drain any tail frames already in startRing into preRoll,
		// advance snapEnd past them, and let LiveRecorder wait on startRing for the incoming ring.
		if _, tailEnd, tailPCM := startRing.CopyRange(snapEnd, startRing.WrittenFrames()); len(tailPCM) > 0 {
			preRoll = append(preRoll, tailPCM...)
			snapEnd = tailEnd
		}
		initialHadGap = true
	} else if latestRG > startRingGen || latestRing != startRing {
		// Reconnect already completed during openWriter(): append startRing's entire remaining
		// post-click tail into preRoll, then continue seamlessly on latestRing with HadGap=true.
		if _, _, tailPCM := startRing.CopyRange(snapEnd, startRing.WrittenFrames()); len(tailPCM) > 0 {
			preRoll = append(preRoll, tailPCM...)
		}
		initialRing = latestRing
		startFrame = latestRing.OldestFrame()
		snapEnd = startFrame
		attachRingGen = latestRG
		initialHadGap = true
	}

	rec, err := liveaudio.StartLiveRecorder(liveaudio.LiveRecorderConfig{
		Writer:          writer,
		OutputDir:       dir,
		InitialRing:     initialRing,
		StartFrame:      startFrame,
		SnapshotEnd:     snapEnd,
		PreRollSnapshot: preRoll,
		InitialHadGap:   initialHadGap,
		DiskSpaceFunc:   rc.diskFn,
		OnProgress: func(p liveaudio.RecorderProgress) {
			rc.mu.Lock()
			if rc.task != task || rc.state.Status != recordingStateRecording {
				rc.mu.Unlock()
				return
			}
			rc.state.Revision++
			rc.state.DurationMs = p.DurationMs
			rc.state.Bytes = p.Bytes
			rc.state.Format = p.Format
			rc.state.HadGap = p.HadGap
			if p.Warning != "" {
				rc.state.Warning = p.Warning
			}
			rc.emitStateLocked()
			rc.mu.Unlock()
		},
		OnFinish: func(res liveaudio.RecorderResult) {
			rc.onRecorderFinished(task, res)
		},
	})
	if err != nil {
		return failStart(err, nil) // StartLiveRecorder aborts writer on disk full; check below
	}

	task.mu.Lock()
	task.rec = rec
	task.partPath = writer.PartPath()
	task.ringGen = attachRingGen
	task.mu.Unlock()

	// If a reconnect produced an even newer ring right as StartLiveRecorder launched, attach it monotonically.
	if _, _, _, newestRG, newestRing, _, ok := ctrl.activeMediaHandle(targetSID); ok && newestRing != nil && newestRG > attachRingGen {
		shouldAttach := false
		task.mu.Lock()
		if newestRG > task.ringGen {
			task.ringGen = newestRG
			shouldAttach = true
		}
		task.mu.Unlock()
		if shouldAttach {
			rec.AttachRing(newestRing)
		}
	}

	// If a stop/shutdown raced right before rec was attached to task, immediately trigger stop now
	// and release any unconfirmed pending takeover so no held Go session can leak.
	tookOver, takeoverRunID := task.takeoverInfo()
	if task.stopping.Load() || rc.shuttingDown.Load() {
		rec.RequestStop()
		if tookOver {
			ctrl.abortPendingTakeover(targetSID, takeoverRunID)
		}
		return rc.snapshot(), context.Canceled
	}

	rc.mu.Lock()
	if rc.task == task && rc.state.Status == recordingStateStarting {
		rc.state.Revision++
		rc.state = RecordingState{
			Revision:      rc.state.Revision,
			RecordingID:   task.gen,
			Active:        true,
			Status:        recordingStateRecording,
			SessionID:     targetSID,
			StationUUID:   stationUUID,
			StationName:   stationName,
			Format:        writer.Format(),
			DurationMs:    0, // updated from confirmed Writer.FramesWritten() via OnProgress
			HadGap:        initialHadGap,
			TemporaryLive: tookOver,
			TakeoverRunID: takeoverRunID,
		}
		rc.emitStateLocked()
	}
	st := rc.state
	confirmDur := rc.confirmTimeout
	rc.mu.Unlock()
	if tookOver {
		if confirmDur <= 0 {
			confirmDur = recordingConfirmTimeout
		}
		go func(sid, runID uint64, t *recordingTask, wait time.Duration) {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-t.done:
				return
			case <-rc.svc.ctx.Done():
				return
			case <-timer.C:
				// Atomically cancel ONLY if still unconfirmed (no TOCTOU against ConfirmLiveTakeover).
				if status, _ := rc.cancelPendingTakeover(sid, runID); status == "cancelled" {
					log.Printf("recording pending takeover (session=%d run=%d) unconfirmed after %s; aborted", sid, runID, wait)
				}
			}
		}(targetSID, takeoverRunID, task, confirmDur)
	}
	rc.notifyPower()
	return st, nil
}

func (rc *recordingController) onRecorderFinished(task *recordingTask, res liveaudio.RecorderResult) {
	// If recording used a temporary takeover that was never confirmed by the frontend, tear it down now.
	if tookOver, runID := task.takeoverInfo(); tookOver {
		rc.svc.ensureLiveSubtitles().abortPendingTakeover(task.sessionID, runID)
	}

	var savedItem *model.LocalAudioItem
	indexFailed := false
	if res.Err == nil && res.File.Path != "" {
		if item, err := rc.registerRecordingItem(res.File.Path, task.stationName, res.File.Identity); err == nil {
			savedItem = item
			liveaudio.MarkRecordingIndexed(res.File.ManifestPath)
		} else {
			log.Printf("register recording item (%s): %v", res.File.Path, err)
			indexFailed = true
		}
	}

	task.mu.Lock()
	task.resultErr = res.Err
	task.result = RecordingResult{
		RecordingID: task.gen,
		Item:        savedItem,
		Path:        res.File.Path,
		Format:      res.File.Format,
		DurationMs:  res.File.DurationMs,
		SizeBytes:   res.File.SizeBytes,
		HadGap:      res.HadGap,
		Warning:     res.Warning,
		IndexFailed: indexFailed,
	}
	task.finishedOK = res.Err == nil
	task.mu.Unlock()

	rc.mu.Lock()
	if rc.task == task {
		rc.task = nil
		rc.state.Revision++
		if res.Err != nil {
			rc.state = RecordingState{
				Revision:    rc.state.Revision,
				RecordingID: task.gen,
				Active:      false,
				Status:      recordingStateFailed,
				StationUUID: rc.state.StationUUID,
				StationName: rc.state.StationName,
				HadGap:      res.HadGap,
				Warning:     res.Warning,
				IndexFailed: indexFailed,
				Error:       res.Err.Error(),
			}
		} else {
			itemID := ""
			if savedItem != nil {
				itemID = savedItem.ID
			}
			rc.state = RecordingState{
				Revision:    rc.state.Revision,
				RecordingID: task.gen,
				Active:      false,
				Status:      recordingStateIdle,
				StationUUID: rc.state.StationUUID,
				StationName: rc.state.StationName,
				Format:      res.File.Format,
				DurationMs:  res.File.DurationMs,
				Bytes:       res.File.SizeBytes,
				HadGap:      res.HadGap,
				Warning:     res.Warning,
				IndexFailed: indexFailed,
				LastItemID:  itemID,
				LastPath:    res.File.Path,
			}
		}
		rc.emitStateLocked()
	}
	rc.mu.Unlock()

	task.finishDone()
	rc.notifyPower()
}

func (rc *recordingController) cancelPendingTakeover(sessionID, takeoverRunID uint64) (string, error) {
	if sessionID == 0 || takeoverRunID == 0 {
		return "gone", nil
	}
	// Atomically check/cancel takeover on the single authority (serialized under lifecycleMu with confirmTakeover).
	// If already confirmed, NEVER stop the active recording!
	status := rc.svc.ensureLiveSubtitles().abortPendingTakeoverWithStatus(sessionID, takeoverRunID)
	if status == "confirmed" {
		return "confirmed", nil
	}

	rc.mu.Lock()
	task := rc.task
	matched := false
	if task != nil && task.sessionID == sessionID {
		if tookOver, runID := task.takeoverInfo(); tookOver && runID == takeoverRunID {
			matched = true
		}
	}
	if !matched {
		rc.mu.Unlock()
		return status, nil
	}
	if rc.state.Status == recordingStateRecording {
		rc.state.Revision++
		rc.state.Status = recordingStateSaving
		rc.emitStateLocked()
	}
	rc.mu.Unlock()

	timeout := 5 * time.Second
	task.requestStopWithDeadline(time.Now().Add(timeout))
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-task.done:
	case <-timer.C:
		task.forceTerminateKeepPart()
		select {
		case <-task.done:
		case <-time.After(300 * time.Millisecond):
		}
	}
	return status, nil
}

func (rc *recordingController) stopMatchingSession(sessionID uint64, timeout time.Duration) (RecordingResult, error) {
	rc.mu.Lock()
	task := rc.task
	if task == nil || (sessionID != 0 && task.sessionID != sessionID) {
		rc.mu.Unlock()
		return RecordingResult{}, ErrRecordingInactive
	}
	if rc.state.Status == recordingStateRecording {
		rc.state.Revision++
		rc.state.Status = recordingStateSaving
		rc.emitStateLocked()
	}
	rc.mu.Unlock()

	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)
	task.requestStopWithDeadline(deadline)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-task.done:
	case <-timer.C:
		task.forceTerminateKeepPart()
		select {
		case <-task.done:
		case <-time.After(300 * time.Millisecond):
		}
		return RecordingResult{}, liveaudio.ErrRecordingFinalizeSlow
	}

	task.mu.Lock()
	res, err := task.result, task.resultErr
	task.mu.Unlock()
	return res, err
}

func (rc *recordingController) saveClip(expectedSessionID uint64, durationSecs int) (RecordingResult, error) {
	if durationSecs <= 0 {
		durationSecs = liveaudio.DefaultClipSecs
	}
	durationSecs = min(liveaudio.MaxTimeshiftBufferSecs, max(2, durationSecs))

	ctrl := rc.svc.ensureLiveSubtitles()
	_, _, stationName, _, ring, player, ok := ctrl.activeMediaHandle(expectedSessionID)
	if !ok || ring == nil {
		return RecordingResult{}, liveaudio.ErrNoAudioToRecord
	}

	// Clip anchors at the listener's current PlaybackFrame so rewound listening clips what was just heard.
	snap := ring.Snapshot()
	endFrame := snap.WrittenFrames
	if player != nil {
		pst := player.Poll()
		if pst.PlaybackFrame > 0 || pst.Playing || pst.Paused {
			endFrame = pst.PlaybackFrame
		}
	}
	wantFrames := liveaudio.SecsToFrames(durationSecs)
	reqStart := max(int64(0), endFrame-wantFrames)
	actualStart, _, samples := ring.CopyRange(reqStart, endFrame)
	if len(samples) < liveaudio.PlaybackChannels {
		return RecordingResult{}, liveaudio.ErrNoAudioToRecord
	}

	stationName = orStr(strings.TrimSpace(stationName), "Radio")
	title := stationName
	if meta, ok := ring.MetaAtFrame(actualStart); ok && strings.TrimSpace(meta.Title) != "" {
		title = meta.Title
	}
	dir := rc.svc.effectiveRecordingDir()
	ffmpegPath := rc.svc.speechConfig().ResolvedFFmpegPath()
	meta := liveaudio.AudioMetadata{
		Title:       title,
		StationName: stationName,
		Comment:     "Clip saved by Radio Desktop",
	}

	clipCtx, cancel := context.WithTimeout(rc.svc.ctx, 15*time.Second)
	defer cancel()

	var fileInfo liveaudio.RecordingFileInfo
	var err error
	if rc.writerFn != nil {
		w, werr := rc.writerFn(clipCtx, dir, stationName, ffmpegPath, meta, time.Now())
		if werr != nil {
			return RecordingResult{}, werr
		}
		fileInfo, err = liveaudio.WriteClipWithWriter(clipCtx, w, samples)
	} else {
		fileInfo, err = liveaudio.WriteClipPCM(clipCtx, dir, stationName, ffmpegPath, meta, samples, time.Now())
	}
	if err != nil {
		return RecordingResult{}, err
	}

	item, regErr := rc.registerRecordingItem(fileInfo.Path, stationName, fileInfo.Identity)
	if regErr == nil {
		liveaudio.MarkRecordingIndexed(fileInfo.ManifestPath)
	} else {
		log.Printf("register clip item (%s): %v", fileInfo.Path, regErr)
	}
	return RecordingResult{
		Item:        item,
		Path:        fileInfo.Path,
		Format:      fileInfo.Format,
		DurationMs:  fileInfo.DurationMs,
		SizeBytes:   fileInfo.SizeBytes,
		IndexFailed: regErr != nil,
	}, nil
}

func (rc *recordingController) recoverInterrupted() (RecordingRecoveryResult, error) {
	rc.mu.Lock()
	activePart := ""
	if rc.task != nil {
		rc.task.mu.Lock()
		activePart = rc.task.partPath
		rc.task.mu.Unlock()
	}
	rc.mu.Unlock()
	dir := rc.svc.effectiveRecordingDir()
	ffmpegPath := rc.svc.speechConfig().ResolvedFFmpegPath()
	rep, err := liveaudio.RecoverInterruptedRecordings(context.Background(), dir, ffmpegPath, activePart)
	if err != nil {
		return RecordingRecoveryResult{Recovered: []model.LocalAudioItem{}}, err
	}
	out := make([]model.LocalAudioItem, 0, len(rep.Recovered))
	failedCount := len(rep.Failed)
	for _, p := range rep.Recovered {
		if item, rerr := rc.registerRecordingItem(p, "", rep.Identities[p]); rerr == nil && item != nil {
			liveaudio.MarkRecordingIndexed(rep.ManifestPaths[p])
			out = append(out, *item)
		} else {
			log.Printf("register recovered recording (%s): %v", p, rerr)
			failedCount++
		}
	}
	return RecordingRecoveryResult{Recovered: out, FailedCount: failedCount}, nil
}
