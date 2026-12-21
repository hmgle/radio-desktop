package app

import (
	"context"
	"encoding/json"
	"errors"

	"radio-desktop/internal/control"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
)

func speechControlError(err error) *control.APIError {
	switch {
	case errors.Is(err, podcast.ErrSubtitleBusy):
		return control.NewError(control.CodeBusyTranscribing, "transcription is using speech resources")
	case errors.Is(err, speech.ErrBusy):
		return control.NewError(control.CodeBusySpeech, "speech resources are busy")
	case errors.Is(err, speech.ErrIntegrity):
		return control.NewError(control.CodeIntegrityFailed, "speech files are missing, incomplete or corrupt")
	case errors.Is(err, speech.ErrSpace):
		return control.NewError(control.CodeInsufficientSpace, "insufficient space for speech files")
	case errors.Is(err, speech.ErrPlatform):
		return control.NewError(control.CodeUnsupported, "unsupported speech platform")
	case errors.Is(err, speech.ErrModel), errors.Is(err, speech.ErrSettings):
		return control.NewError(control.CodeInvalidArgument, "invalid speech model or settings")
	case errors.Is(err, speech.ErrRuntime):
		return control.NewError(control.CodeNotReady, "speech runtime is not ready")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, speech.ErrTimeout):
		return control.NewError(control.CodeTimeout, "speech operation interrupted")
	default:
		return control.NewError(control.CodeInternalError, "speech operation failed")
	}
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
