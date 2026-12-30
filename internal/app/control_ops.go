package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
)

type LocalControlSetup struct {
	CLICommand string `json:"cliCommand"`
	MCPConfig  string `json:"mcpConfig"`
}

func (s *Service) GetLocalControlSetup() (*LocalControlSetup, error) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, nil
	}
	return localControlSetup(os.Executable())
}

func localControlSetup(path string, lookupErr error) (*LocalControlSetup, error) {
	if lookupErr != nil || !filepath.IsAbs(path) || !utf8.ValidString(path) || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return nil, errors.New("cannot determine the executable path for local control")
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return nil, errors.New("local control executable unavailable")
	}
	command := "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
	if mode, _ := control.ShouldDispatch([]string{path}); mode != control.DispatchCTL {
		command += " ctl"
	}
	var config strings.Builder
	enc := json.NewEncoder(&config)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	type mcpSrv struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	if err := enc.Encode(map[string]map[string]mcpSrv{"mcpServers": {"radio-desktop": {Command: path, Args: []string{"mcp"}}}}); err != nil {
		return nil, err
	}
	return &LocalControlSetup{CLICommand: command + " status --json", MCPConfig: strings.TrimSuffix(config.String(), "\n")}, nil
}

type settingsUpdateResult struct {
	Settings              Settings `json:"settings"`
	ChangedFields         []string `json:"changedFields"`
	RestartRequired       bool     `json:"restartRequired"`
	RestartRequiredFields []string `json:"restartRequiredFields"`
}

func (s *Service) controlUpdateSettings(ctx context.Context, raw json.RawMessage) (settingsUpdateResult, error) {
	var result settingsUpdateResult
	p, err := control.DecodeSettingsUpdate(raw)
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	before, after, err := s.updateSettings(p.Patch)
	if err != nil {
		if err == errInvalidSettings {
			return result, invalid("invalid application settings")
		}
		return result, control.NewError(control.CodeInternalError, "cannot save settings")
	}
	result.Settings, result.ChangedFields, result.RestartRequiredFields = after, []string{}, []string{}
	prev, next := reflect.ValueOf(before), reflect.ValueOf(after)
	for i := 0; i < next.NumField(); i++ {
		if prev.Field(i).Equal(next.Field(i)) {
			continue
		}
		name := next.Type().Field(i).Tag.Get("json")
		result.ChangedFields = append(result.ChangedFields, name)
		if name == "proxyMode" || name == "proxyURL" {
			result.RestartRequiredFields = append(result.RestartRequiredFields, name)
		}
	}
	slices.Sort(result.ChangedFields)
	slices.Sort(result.RestartRequiredFields)
	result.RestartRequired = len(result.RestartRequiredFields) > 0
	return result, nil
}

func toSleepTimerStatus(st SleepTimer, now time.Time) control.SleepTimerStatus {
	out := control.SleepTimerStatus{Mode: "off", Generation: st.Generation, Expired: st.Expired}
	if st.Mode == "end" {
		out.Mode = "end"
	} else if st.Deadline > 0 {
		out.Mode = "timer"
		dl, rem := st.Deadline, max(int64(0), st.Deadline-now.UnixMilli())
		out.DeadlineMs, out.RemainingMs = &dl, &rem
	}
	return out
}

var (
	sleepSetErrRules = []errRule{
		{errSleepStaleSession, control.CodeStaleSession, "playback session changed; inspect status before retrying"},
		{errSleepNoPodcast, control.CodeUnsupported, "end-of-episode sleep timer requires active podcast playback"},
		{context.Canceled, control.CodeNotRunning, "Radio Desktop is shutting down"},
	}
	speechErrRules = []errRule{
		{podcast.ErrSubtitleBusy, control.CodeBusyTranscribing, "transcription is using speech resources"},
		{speech.ErrBusy, control.CodeBusySpeech, "speech resources are busy"},
		{speech.ErrIntegrity, control.CodeIntegrityFailed, "speech files are missing, incomplete or corrupt"},
		{speech.ErrSpace, control.CodeInsufficientSpace, "insufficient space for speech files"},
		{speech.ErrPlatform, control.CodeUnsupported, "unsupported speech platform"},
		{speech.ErrModel, control.CodeInvalidArgument, "invalid speech model or settings"},
		{speech.ErrSettings, control.CodeInvalidArgument, "invalid speech model or settings"},
		{speech.ErrRuntime, control.CodeNotReady, "speech runtime is not ready"},
		{context.Canceled, control.CodeTimeout, "speech operation interrupted"},
		{context.DeadlineExceeded, control.CodeTimeout, "speech operation interrupted"},
		{speech.ErrTimeout, control.CodeTimeout, "speech operation interrupted"},
	}
	transcriptionErrRules = []errRule{
		{podcast.ErrSubtitleDownloadBusy, control.CodeBusyDownloading, "episode download is busy"},
		{podcast.ErrSubtitleBusy, control.CodeBusyTranscribing, "transcription or caption import is busy"},
		{errUnreadableTranscript, control.CodeTranscriptUnreadable, "cannot safely read the caption cache"},
		{context.DeadlineExceeded, control.CodeTimeout, "transcription preflight interrupted"},
		{context.Canceled, control.CodeTimeout, "transcription preflight interrupted"},
		{speech.ErrTimeout, control.CodeTimeout, "transcription preflight interrupted"},
		{speech.ErrPlatform, control.CodeUnsupported, "local speech recognition is unavailable on this platform"},
		{speech.ErrBusy, control.CodeBusySpeech, "speech resources are busy"},
		{speech.ErrModel, control.CodeNotReady, "check speech readiness and desktop settings"},
		{speech.ErrRuntime, control.CodeNotReady, "check speech readiness and desktop settings"},
		{speech.ErrIntegrity, control.CodeNotReady, "check speech readiness and desktop settings"},
		{speech.ErrSettings, control.CodeNotReady, "check speech readiness and desktop settings"},
	}
)

func (s *Service) controlSleep(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	req, err := control.DecodeSleepRequest(method, raw)
	if err != nil {
		return nil, err
	}
	switch p := req.(type) {
	case *struct{}:
		return toSleepTimerStatus(s.GetSleepTimer(), time.Now()), nil
	case *control.SleepSetParams:
		var st SleepTimer
		if p.EndOfEpisode {
			st, err = s.setSleepTimerEndChecked(p.ExpectedSessionID)
		} else {
			st, err = s.SetSleepTimer(*p.Minutes)
		}
		if err != nil {
			return nil, mapControlError(err, sleepSetErrRules, control.CodeInvalidArgument, "invalid sleep timer settings")
		}
		return control.SleepMutationResult{Action: "set", Changed: true, Timer: toSleepTimerStatus(st, time.Now())}, nil
	case *control.SleepCancelParams:
		st, changed, err := s.cancelSleepTimer(p.ExpectedGeneration)
		if err != nil {
			if errors.Is(err, errSleepStaleSession) {
				return nil, control.NewError(control.CodeStaleSession, "sleep timer generation changed; inspect status before cancelling")
			}
			if errors.Is(err, context.Canceled) {
				return nil, control.NewError(control.CodeNotRunning, "Radio Desktop is shutting down")
			}
			return nil, err
		}
		action := "already_off"
		if changed {
			action = "canceled"
		}
		return control.SleepMutationResult{Action: action, Changed: changed, Timer: toSleepTimerStatus(st, time.Now())}, nil
	default:
		return nil, control.NewError(control.CodeUnsupported, "unsupported sleep method")
	}
}

func speechControlError(err error) *control.APIError {
	return mapControlError(err, speechErrRules, control.CodeInternalError, "speech operation failed")
}

func speechTaskResult(p speech.TaskProgress, err error) control.SpeechTask {
	out := control.SpeechTask{TaskID: p.TaskID, Revision: p.Revision, Kind: p.Kind, ModelID: p.ModelID, Running: p.Running, Stage: p.Stage, DoneBytes: p.DoneBytes, TotalBytes: p.TotalBytes}
	if out.Stage == "" {
		out.Stage = "idle"
	}
	if out.Stage == "failed" {
		out.ErrorCode = speechControlError(err).Code
	}
	return out
}

func (s *Service) controlSpeech(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	p, err := control.DecodeSpeechParams(method, raw)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, speechControlError(err)
	}
	var id string
	if p.ModelID != nil {
		id = *p.ModelID
	}
	switch method {
	case "speech.task.status", "speech.task.cancel":
		progress, failure, changed := s.speechTaskSnapshot(method == "speech.task.cancel")
		task := speechTaskResult(progress, failure)
		if method == "speech.task.status" {
			return task, nil
		}
		return map[string]any{"changed": changed, "task": task}, nil
	case "speech.model.verify":
		if err := s.SpeechVerifyModel(ctx, id); err != nil {
			return nil, speechControlError(err)
		}
		return map[string]any{"modelId": id, "verified": true}, nil
	case "speech.model.remove":
		changed, err := s.removeSpeechModel(id)
		if err != nil {
			return nil, speechControlError(err)
		}
		return map[string]any{"modelId": id, "changed": changed, "selected": s.GetSettings().SubtitleModel == id}, nil
	}
	kind := map[string]string{"speech.runtime.setup": "setup", "speech.model.prepare": "prepare", "speech.model.install": "model-install"}[method]
	initial, err := s.startSpeechTask(kind, id, true)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, control.NewError(control.CodeNotRunning, "Radio Desktop is shutting down")
		}
		return nil, speechControlError(err)
	}
	return speechTaskResult(initial, nil), nil
}

func speechStatus(r speech.DoctorReport) control.SpeechStatus {
	out := control.SpeechStatus{Platform: r.Platform, PlatformSupported: r.PlatformSupported, FfmpegOK: r.FfmpegOK, RuntimeOK: r.RuntimeOK, RuntimeUnchecked: r.RuntimeUnchecked, ModelOK: r.ModelOK, Ready: r.Ready}
	if speech.ValidateModel(r.ModelID) == nil {
		out.ModelID = r.ModelID
	}
	return out
}

func (s *Service) transcriptAvailability(ep model.PodcastEpisode) control.TranscriptAvailability {
	out := control.TranscriptAvailability{TranscriptCoverage: "none", HasFeedTranscript: podcast.HasFeedTranscript(ep)}
	if cache, found, err := podcast.CachedSearchCues(s.podcastDataDir(), ep); err != nil {
		out.TranscriptCoverage = "unreadable"
	} else if found {
		out.TranscriptSource, out.TranscriptCoverage = cache.Source, "partial"
		if cache.Complete {
			out.TranscriptCoverage = "complete"
		}
	}
	return out
}

func (s *Service) transcriptionStatus(ep model.PodcastEpisode) control.TranscriptionStatus {
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	st, preparing, busyElsewhere := ctrl.state, ctrl.preparing && ctrl.episodeID == ep.ID, ctrl.active && ctrl.episodeID != ep.ID
	ctrl.mu.Unlock()
	out := control.TranscriptionStatus{EpisodeID: ep.ID, Status: "idle", BusyElsewhere: busyElsewhere, TranscriptAvailability: s.transcriptAvailability(ep)}
	if preparing {
		out.Status = "preparing"
		return out
	}
	if st.EpisodeID == ep.ID {
		out.Status, out.PositionMs, out.CoveredWindows, out.TotalWindows, out.CueCount = st.Status, st.PositionMs, st.CoveredWindows, st.TotalWindows, st.CueCount
		if st.Status == "failed" {
			out.ErrorCode = "transcription_failed"
		}
	}
	return out
}

func (s *Service) controlTranscription(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "speech.doctor", "speech.models":
		if err := control.DecodeParams(raw, &struct{}{}); err != nil {
			return nil, err
		}
		if method == "speech.doctor" {
			report := s.SpeechDoctor(ctx)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return speechStatus(report), nil
		}
		rows, err := s.SpeechListModels()
		if err != nil {
			return nil, control.NewError(control.CodeInternalError, "cannot list speech models")
		}
		items := make([]control.SpeechModel, len(rows))
		for i, r := range rows {
			items[i] = control.SpeechModel{ID: r.ID, Present: r.Present, Bytes: r.Bytes, Languages: r.Languages}
		}
		return control.SpeechModels{Items: items}, nil
	}
	p, err := decodeStrict[control.EpisodeParams](raw)
	if err != nil {
		return nil, err
	}
	ep, err := s.subscribedEpisode(ctx, p.EpisodeID)
	if err != nil {
		return nil, err
	}
	if method == "transcription.status" {
		return s.transcriptionStatus(ep.PodcastEpisode), nil
	}
	return s.changeTranscription(ctx, method, ep)
}

func transcriptionError(err error) error {
	if control.ErrorCode(err) == control.CodeNotFound {
		return control.NewError(control.CodeNotFound, "subscribed episode not found")
	}
	return mapControlError(err, transcriptionErrRules, control.CodeInternalError, "cannot start transcription")
}

func (s *Service) changeTranscription(ctx context.Context, method string, ep model.PodcastEpisodeDetail) (control.TranscriptionResult, error) {
	out := control.TranscriptionResult{EpisodeID: ep.ID}
	if method == "transcription.cancel" {
		changed, err := s.cancelTranscription(ep.ID)
		if err != nil {
			return out, transcriptionError(err)
		}
		out.Action = "not_running"
		if changed {
			out.Action, out.Changed = "cancel_requested", true
		}
		return out, nil
	}
	if method == "transcription.fetch" {
		coord := s.ensureEpisodeCoordinator()
		if err := coord.TryAcquire(ep.ID, podcast.OpImport); err != nil {
			return out, transcriptionError(err)
		}
		defer coord.Release(ep.ID, podcast.OpImport)
	}
	switch s.transcriptAvailability(ep.PodcastEpisode).TranscriptCoverage {
	case "complete":
		out.Action = "already_complete"
		return out, nil
	case "unreadable":
		return out, transcriptionError(errUnreadableTranscript)
	}
	if method == "transcription.fetch" {
		if _, err := s.ensurePodcastClient().LoadFeedTranscript(ctx, s.podcastDataDir(), ep.PodcastEpisode); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if errors.Is(err, podcast.ErrSubtitleMissing) {
				return out, control.NewError(control.CodeFeedTranscriptMissing, "no supported feed captions")
			}
			return out, control.NewError(control.CodeFeedTranscriptFailed, "cannot fetch or cache feed captions")
		}
		out.Action, out.Changed = "fetched", true
		return out, nil
	}
	_, err := s.startTranscription(ctx, ep.ID, 0, true)
	switch {
	case errors.Is(err, errAlreadyComplete):
		out.Action = "already_complete"
	case errors.Is(err, errAlreadyTranscribing):
		out.Action = "already_transcribing"
	case err != nil:
		return out, transcriptionError(err)
	default:
		out.Action, out.Changed = "started", true
	}
	return out, nil
}
