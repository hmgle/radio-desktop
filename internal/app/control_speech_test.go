package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
)

func TestControlSpeechFailuresAndLifetime(t *testing.T) {
	s := agentService(t)
	h := ControlExtendedHandler(s)
	for err, code := range map[error]string{
		speech.ErrBusy: control.CodeBusySpeech, speech.ErrIntegrity: control.CodeIntegrityFailed, speech.ErrSpace: control.CodeInsufficientSpace,
		speech.ErrTimeout: control.CodeTimeout, speech.ErrPlatform: control.CodeUnsupported, speech.ErrRuntime: control.CodeNotReady,
		errors.New("private"): control.CodeInternalError,
	} {
		initial, runErr := s.runSpeechTask("setup", "", func(ctx context.Context, emit func(speech.TaskProgress)) error {
			emit(speech.TaskProgress{Kind: "setup", Stage: "downloading", File: "/private/path", Running: true, DoneBytes: 12, TotalBytes: 42})
			return fmt.Errorf("%w: https://private/secret", err)
		}, false)
		if !errors.Is(runErr, err) {
			t.Fatal(runErr)
		}
		out, _, callErr := h(t.Context(), "speech.task.status", nil)
		if callErr != nil {
			t.Fatal(callErr)
		}
		task := out.(control.SpeechTask)
		raw, _ := json.Marshal(task)
		if strings.Contains(string(raw), "private") || task.Running || task.ErrorCode != code || task.Stage != "failed" || task.TaskID != initial.TaskID || task.DoneBytes != 12 || task.TotalBytes != 42 {
			t.Fatal(string(raw))
		}
	}
	_, err := s.runSpeechTask("setup", "", func(context.Context, func(speech.TaskProgress)) error { return nil }, false)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := h(t.Context(), "speech.task.status", nil)
	if err != nil || out.(control.SpeechTask).Stage != "done" || out.(control.SpeechTask).ErrorCode != "" {
		t.Fatal(out, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := h(ctx, "speech.runtime.setup", nil); control.ErrorCode(err) != control.CodeTimeout {
		t.Fatal(err)
	}
	Close(s)
	if _, _, err := h(t.Context(), "speech.runtime.setup", nil); control.ErrorCode(err) != control.CodeNotRunning {
		t.Fatal(err)
	}
}

func TestControlSpeechDuringASR(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{GUID: "a", URL: "https://example.org/a.mp3"}})
	s.subtitleCheckFn = func(context.Context, speech.Config) error { return nil }
	s.subtitleGenerateFn = func(ctx context.Context, _ podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, err := s.PodcastStartTranscription(eps[0].ID, 0); err != nil {
		t.Fatal(err)
	}
	h := ControlExtendedHandler(s)
	for method, raw := range map[string]string{"speech.model.remove": `{"modelId":"sensevoice-small-int8"}`, "speech.runtime.setup": "{}", "speech.model.prepare": "{}"} {
		if _, _, err := h(t.Context(), method, []byte(raw)); control.ErrorCode(err) != control.CodeBusyTranscribing {
			t.Fatal(method, err)
		}
	}
	out, _, err := h(t.Context(), "speech.task.cancel", nil)
	if err != nil || out.(map[string]any)["changed"] != false || !s.isSubtitleActive(eps[0].ID) {
		t.Fatal(out, err)
	}
}
