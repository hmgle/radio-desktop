package app

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/liveaudio"
	"radio-desktop/internal/model"
)

const (
	recordingStateIdle      = "idle"
	recordingStateStarting  = "starting"
	recordingStateRecording = "recording"
	recordingStateSaving    = "saving"
	recordingStateFailed    = "failed"

	recordingTakeoverTimeout = 8 * time.Second
)

var (
	EventRecordingState  = mygo.NewEvent[RecordingState]("recordingState")
	ErrRecordingActive   = errors.New("radio:recordingAlreadyActive")
	ErrRecordingInactive = errors.New("radio:recordingNotActive")
	ErrRecordingNoRadio  = errors.New("radio:noPlayableURL")
)

type RecordingState struct {
	Revision      uint64 `json:"revision"`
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
	Error         string `json:"error,omitempty"`
	LastItemID    string `json:"lastItemId,omitempty"`
	LastPath      string `json:"lastPath,omitempty"`
	TemporaryLive bool   `json:"temporaryLive,omitempty"`
}

type RecordingResult struct {
	Item       *model.LocalAudioItem `json:"item,omitempty"`
	Path       string                `json:"path,omitempty"`
	Format     string                `json:"format,omitempty"`
	DurationMs int64                 `json:"durationMs"`
	SizeBytes  int64                 `json:"sizeBytes"`
	HadGap     bool                  `json:"hadGap,omitempty"`
	Warning    string                `json:"warning,omitempty"`
}

type recordingController struct {
	svc        *Service
	opMu       sync.Mutex
	mu         sync.Mutex
	state      RecordingState
	recGen     uint64
	activeRec  *liveaudio.LiveRecorder
	activePart string
	sessionID  uint64
	takeover   bool
	stateHook  func(RecordingState)
	diskFn     func(dir string) (uint64, error)
	writerFn   func(ctx context.Context, dir, stationName, ffmpegPath string, meta liveaudio.AudioMetadata, now time.Time) (liveaudio.RecordingWriter, error)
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
	if rc == nil {
		return
	}
	rc.mu.Lock()
	active := rc.activeRec != nil && (sessionID == 0 || rc.sessionID == sessionID)
	rc.mu.Unlock()
	if !active {
		return
	}
	if _, err := rc.stop(); err != nil && !errors.Is(err, ErrRecordingInactive) {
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
	return s.ensureRecorder().stop()
}

func (s *Service) SaveRadioClip(sessionID uint64, durationSecs int) (RecordingResult, error) {
	return s.ensureRecorder().saveClip(sessionID, durationSecs)
}

func (s *Service) RecordingsList(ctx context.Context, query, status, sortBy string) ([]model.LocalAudioItem, error) {
	return s.store.ListLocalAudioByOrigin(ctx, model.LocalAudioOriginRecording, query, status, sortBy)
}

func (s *Service) RecordingRemove(itemID string, deleteFile bool) error {
	if !model.IsLocalAudioID(itemID) {
		return ErrLocalAudioInvalid
	}
	item, err := s.store.GetLocalAudio(itemID)
	if err != nil {
		return err
	}
	if item.Origin != model.LocalAudioOriginRecording {
		return ErrLocalAudioInvalid
	}
	filePath := item.FilePath
	if err := s.LocalAudioRemove(itemID); err != nil {
		return err
	}
	if deleteFile && filePath != "" {
		if rmErr := os.Remove(filePath); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
	}
	return nil
}

func (s *Service) RecoverRecordings() ([]model.LocalAudioItem, error) {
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
	return rc.activeRec != nil || rc.state.Status == recordingStateStarting || rc.state.Status == recordingStateSaving
}

func (rc *recordingController) snapshot() RecordingState {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.state
}

func (rc *recordingController) emitStateLocked() {
	st := rc.state
	hook := rc.stateHook
	go emitHooked(rc.svc.ctx, hook, EventRecordingState, st)
}

func (rc *recordingController) onLiveRingChanged(sessionID uint64, ring *liveaudio.SharedRing) {
	rc.mu.Lock()
	rec := rc.activeRec
	recSID := rc.sessionID
	rc.mu.Unlock()
	if rec != nil && recSID == sessionID && ring != nil {
		rec.AttachRing(ring)
	}
}

func (rc *recordingController) stopForShutdown(timeout time.Duration) {
	rc.mu.Lock()
	rec := rc.activeRec
	rc.mu.Unlock()
	if rec == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = rc.stop()
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		log.Printf("recording shutdown finalize timed out after %s; recoverable .part remains on disk", timeout)
	}
}

func (rc *recordingController) registerRecordingItem(filePath, stationName string) (*model.LocalAudioItem, error) {
	p, err := probeLocalAudioFile(filePath)
	if err != nil {
		return nil, err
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
		Mime:       p.mime,
		SizeBytes:  p.sizeBytes,
		MtimeNs:    p.mtimeNs,
		DurationMs: p.durationMs,
	})
	if err != nil {
		return nil, err
	}
	emitHooked(rc.svc.ctx, nil, EventLocalAudioChanged, LocalAudioChangeEvent{Action: "recording-saved", ItemID: saved.ID})
	return &saved, nil
}

func (rc *recordingController) start(expectedSessionID uint64, mode string, preRollSecs int) (RecordingState, error) {
	rc.opMu.Lock()
	defer rc.opMu.Unlock()

	rc.mu.Lock()
	if rc.activeRec != nil || rc.state.Status == recordingStateStarting || rc.state.Status == recordingStateSaving {
		st := rc.state
		rc.mu.Unlock()
		return st, ErrRecordingActive
	}
	rc.mu.Unlock()

	rc.svc.mu.Lock()
	if rc.svc.closing {
		rc.svc.mu.Unlock()
		return rc.snapshot(), context.Canceled
	}
	curSelected := rc.svc.selected
	curSID := rc.svc.sessionID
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

	ctrl := rc.svc.ensureLiveSubtitles()
	ctrl.mu.Lock()
	ctrl.hasActiveRecorder = rc.isActive
	ctrl.onRingChanged = rc.onLiveRingChanged
	ctrl.mu.Unlock()

	_, _, _, ring, player, liveActive := ctrl.activeMediaHandle(targetSID)
	tookOver := false

	rc.mu.Lock()
	rc.state.Revision++
	rc.state = RecordingState{
		Revision:    rc.state.Revision,
		Active:      true,
		Status:      recordingStateStarting,
		SessionID:   targetSID,
		StationUUID: stationUUID,
		StationName: stationName,
	}
	rc.emitStateLocked()
	rc.mu.Unlock()
	rc.svc.powerChanged()

	failStart := func(err error) (RecordingState, error) {
		if tookOver {
			_ = rc.svc.StopLiveSubtitlePlayback(targetSID)
		}
		rc.mu.Lock()
		rc.state.Revision++
		rc.state = RecordingState{
			Revision:    rc.state.Revision,
			Active:      false,
			Status:      recordingStateFailed,
			SessionID:   targetSID,
			StationUUID: stationUUID,
			StationName: stationName,
			Error:       err.Error(),
		}
		st := rc.state
		rc.emitStateLocked()
		rc.mu.Unlock()
		rc.svc.powerChanged()
		return st, err
	}

	// Decision D1: if Go live engine is not active, temporarily take over playback on Go engine
	// and wait for first PCM before starting the recorder (without changing global timeshift setting).
	if !liveActive {
		if _, err := ctrl.startValidated(targetSID, LiveStartOptions{ASREnabled: false, TimeshiftEnabled: true}); err != nil {
			return failStart(err)
		}
		tookOver = true
		mode = "now"
		preRollSecs = 0
	}

	if ring == nil || ring.WrittenFrames() == 0 {
		deadline := time.Now().Add(recordingTakeoverTimeout)
		for {
			_, _, _, r, p, ok := ctrl.activeMediaHandle(targetSID)
			if !ok {
				st := ctrl.snapshot().State
				errMsg := orStr(st.Error, "radio:errorDisconnected")
				return failStart(errors.New(errMsg))
			}
			if r != nil && r.WrittenFrames() > 0 {
				ring, player = r, p
				break
			}
			if time.Now().After(deadline) {
				return failStart(errors.New("radio:errorNetwork"))
			}
			time.Sleep(25 * time.Millisecond)
		}
	}

	// Determine start/end frame bounds and immediately snapshot pre-roll before starting encoder.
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
	title := stationName
	if meta, ok := ring.MetaAtFrame(startFrame); ok && strings.TrimSpace(meta.Title) != "" {
		title = meta.Title
	}
	meta := liveaudio.AudioMetadata{
		Title:       title,
		StationName: stationName,
		Comment:     "Recorded by Radio Desktop",
	}

	openWriter := rc.writerFn
	if openWriter == nil {
		openWriter = liveaudio.OpenRecordingWriter
	}
	writer, err := openWriter(context.Background(), dir, stationName, ffmpegPath, meta, time.Now())
	if err != nil {
		return failStart(err)
	}

	rc.mu.Lock()
	rc.recGen++
	gen := rc.recGen
	rc.mu.Unlock()

	rec, err := liveaudio.StartLiveRecorder(liveaudio.LiveRecorderConfig{
		Writer:          writer,
		OutputDir:       dir,
		InitialRing:     ring,
		StartFrame:      startFrame,
		SnapshotEnd:     snapEnd,
		PreRollSnapshot: preRoll,
		DiskSpaceFunc:   rc.diskFn,
		OnProgress: func(p liveaudio.RecorderProgress) {
			rc.mu.Lock()
			if rc.recGen != gen || rc.state.Status != recordingStateRecording {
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
			rc.onRecorderFinished(gen, stationName, res)
		},
	})
	if err != nil {
		return failStart(err)
	}

	rc.mu.Lock()
	if rc.recGen == gen && rc.state.Status == recordingStateStarting {
		rc.activeRec = rec
		rc.activePart = writer.PartPath()
		rc.sessionID = targetSID
		rc.takeover = tookOver
		rc.state.Revision++
		rc.state = RecordingState{
			Revision:      rc.state.Revision,
			Active:        true,
			Status:        recordingStateRecording,
			SessionID:     targetSID,
			StationUUID:   stationUUID,
			StationName:   stationName,
			Format:        writer.Format(),
			DurationMs:    liveaudio.FramesToMs(int64(len(preRoll) / liveaudio.PlaybackChannels)),
			TemporaryLive: tookOver,
		}
		rc.emitStateLocked()
	}
	st := rc.state
	rc.mu.Unlock()
	rc.svc.powerChanged()
	return st, nil
}

func (rc *recordingController) onRecorderFinished(gen uint64, stationName string, res liveaudio.RecorderResult) {
	var savedItem *model.LocalAudioItem
	if res.Err == nil && res.File.Path != "" {
		if item, err := rc.registerRecordingItem(res.File.Path, stationName); err == nil {
			savedItem = item
		} else {
			log.Printf("register recording item (%s): %v", res.File.Path, err)
		}
	}

	rc.mu.Lock()
	if rc.recGen != gen {
		rc.mu.Unlock()
		return
	}
	rc.activeRec = nil
	rc.activePart = ""
	rc.sessionID = 0
	rc.state.Revision++
	if res.Err != nil {
		rc.state = RecordingState{
			Revision:    rc.state.Revision,
			Active:      false,
			Status:      recordingStateFailed,
			StationUUID: rc.state.StationUUID,
			StationName: rc.state.StationName,
			HadGap:      res.HadGap,
			Warning:     res.Warning,
			Error:       res.Err.Error(),
		}
	} else {
		itemID := ""
		if savedItem != nil {
			itemID = savedItem.ID
		}
		rc.state = RecordingState{
			Revision:    rc.state.Revision,
			Active:      false,
			Status:      recordingStateIdle,
			StationUUID: rc.state.StationUUID,
			StationName: rc.state.StationName,
			Format:      res.File.Format,
			DurationMs:  res.File.DurationMs,
			Bytes:       res.File.SizeBytes,
			HadGap:      res.HadGap,
			Warning:     res.Warning,
			LastItemID:  itemID,
			LastPath:    res.File.Path,
		}
	}
	rc.emitStateLocked()
	rc.mu.Unlock()
	rc.svc.powerChanged()
}

func (rc *recordingController) stop() (RecordingResult, error) {
	rc.opMu.Lock()
	defer rc.opMu.Unlock()

	rc.mu.Lock()
	rec := rc.activeRec
	if rec == nil {
		rc.mu.Unlock()
		return RecordingResult{}, ErrRecordingInactive
	}
	rc.state.Revision++
	rc.state.Status = recordingStateSaving
	rc.emitStateLocked()
	rc.mu.Unlock()

	res := rec.Stop()
	// Wait briefly until onRecorderFinished updates state (Stop returns after run() calls OnFinish).
	rc.mu.Lock()
	lastID := rc.state.LastItemID
	rc.mu.Unlock()

	var item *model.LocalAudioItem
	if lastID != "" {
		if got, err := rc.svc.store.GetLocalAudio(lastID); err == nil {
			item = &got
		}
	}
	if res.Err != nil {
		return RecordingResult{HadGap: res.HadGap, Warning: res.Warning}, res.Err
	}
	return RecordingResult{
		Item:       item,
		Path:       res.File.Path,
		Format:     res.File.Format,
		DurationMs: res.File.DurationMs,
		SizeBytes:  res.File.SizeBytes,
		HadGap:     res.HadGap,
		Warning:    res.Warning,
	}, nil
}

func (rc *recordingController) saveClip(expectedSessionID uint64, durationSecs int) (RecordingResult, error) {
	if durationSecs <= 0 {
		durationSecs = liveaudio.DefaultClipSecs
	}
	durationSecs = min(liveaudio.MaxTimeshiftBufferSecs, max(5, durationSecs))

	ctrl := rc.svc.ensureLiveSubtitles()
	_, _, stationName, ring, player, ok := ctrl.activeMediaHandle(expectedSessionID)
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

	var fileInfo liveaudio.RecordingFileInfo
	var err error
	if rc.writerFn != nil {
		w, werr := rc.writerFn(context.Background(), dir, stationName, ffmpegPath, meta, time.Now())
		if werr != nil {
			return RecordingResult{}, werr
		}
		if werr = w.WriteStereoFloat32(samples); werr != nil {
			w.Abort()
			return RecordingResult{}, werr
		}
		fileInfo, err = w.Finish()
	} else {
		fileInfo, err = liveaudio.WriteClipPCM(context.Background(), dir, stationName, ffmpegPath, meta, samples, time.Now())
	}
	if err != nil {
		return RecordingResult{}, err
	}

	item, regErr := rc.registerRecordingItem(fileInfo.Path, stationName)
	if regErr != nil {
		log.Printf("register clip item (%s): %v", fileInfo.Path, regErr)
	}
	return RecordingResult{
		Item:       item,
		Path:       fileInfo.Path,
		Format:     fileInfo.Format,
		DurationMs: fileInfo.DurationMs,
		SizeBytes:  fileInfo.SizeBytes,
	}, nil
}

func (rc *recordingController) recoverInterrupted() ([]model.LocalAudioItem, error) {
	rc.mu.Lock()
	activePart := rc.activePart
	rc.mu.Unlock()
	dir := rc.svc.effectiveRecordingDir()
	ffmpegPath := rc.svc.speechConfig().ResolvedFFmpegPath()
	paths, err := liveaudio.RecoverInterruptedRecordings(context.Background(), dir, ffmpegPath, activePart)
	if err != nil || len(paths) == 0 {
		return []model.LocalAudioItem{}, err
	}
	out := make([]model.LocalAudioItem, 0, len(paths))
	for _, p := range paths {
		if item, rerr := rc.registerRecordingItem(p, ""); rerr == nil && item != nil {
			out = append(out, *item)
		}
	}
	return out, nil
}
