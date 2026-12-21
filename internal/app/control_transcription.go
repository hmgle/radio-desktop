package app

import (
	"context"
	"encoding/json"
	"errors"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
)

func speechStatus(r speech.DoctorReport) control.SpeechStatus {
	out := control.SpeechStatus{
		Platform: r.Platform, PlatformSupported: r.PlatformSupported,
		FfmpegOK: r.FfmpegOK, RuntimeOK: r.RuntimeOK, RuntimeUnchecked: r.RuntimeUnchecked,
		ModelOK: r.ModelOK, Ready: r.Ready,
	}
	if speech.ValidateModel(r.ModelID) == nil {
		out.ModelID = r.ModelID
	}
	return out
}

func (s *Service) transcriptAvailability(ep model.PodcastEpisode) control.TranscriptAvailability {
	out := control.TranscriptAvailability{TranscriptCoverage: "none", HasFeedTranscript: podcast.HasFeedTranscript(ep)}
	cache, found, err := podcast.CachedSearchCues(s.podcastDataDir(), ep)
	if err != nil {
		out.TranscriptCoverage = "unreadable"
	} else if found {
		out.TranscriptSource = cache.Source
		out.TranscriptCoverage = "partial"
		if cache.Complete {
			out.TranscriptCoverage = "complete"
		}
	}
	return out
}

func (s *Service) transcriptionStatus(ep model.PodcastEpisode) control.TranscriptionStatus {
	// Snapshot the job before reading disk. A terminal state is published
	// after the final cache write, so "done" cannot accompany a stale read
	// from just before that write. Keep disk I/O outside the controller lock.
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	st := ctrl.state
	preparing := ctrl.preparing && ctrl.episodeID == ep.ID
	busyElsewhere := ctrl.active && ctrl.episodeID != ep.ID
	ctrl.mu.Unlock()

	out := control.TranscriptionStatus{
		EpisodeID: ep.ID, Status: "idle", BusyElsewhere: busyElsewhere,
		TranscriptAvailability: s.transcriptAvailability(ep),
	}
	if preparing {
		out.Status = "preparing"
		return out
	}
	if st.EpisodeID == ep.ID {
		out.Status = st.Status
		out.PositionMs = st.PositionMs
		out.CoveredWindows = st.CoveredWindows
		out.TotalWindows = st.TotalWindows
		out.CueCount = st.CueCount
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
		out := control.SpeechModels{Items: make([]control.SpeechModel, 0, len(rows))}
		for _, r := range rows {
			out.Items = append(out.Items, control.SpeechModel{ID: r.ID, Present: r.Present, Bytes: r.Bytes, Languages: r.Languages})
		}
		return out, nil
	}
	var p control.EpisodeParams
	if err := control.DecodeParams(raw, &p); err != nil {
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

func (s *Service) changeTranscription(ctx context.Context, method string, ep model.PodcastEpisodeDetail) (control.TranscriptionResult, error) {
	out := control.TranscriptionResult{EpisodeID: ep.ID}
	if method == "transcription.cancel" {
		changed, err := s.cancelTranscription(ep.ID)
		if err != nil {
			return out, transcriptionError(err)
		}
		out.Action = "not_running"
		if changed {
			out.Action = "cancel_requested"
			out.Changed = true
		}
		return out, nil
	}

	// Reserve before checking the cache so concurrent requests cannot both
	// report creating it. Feed captions share the import slot, not the CPU.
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
	switch method {
	case "transcription.fetch":
		_, err := s.ensurePodcastClient().LoadFeedTranscript(ctx, s.podcastDataDir(), ep.PodcastEpisode)
		if err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if errors.Is(err, podcast.ErrSubtitleMissing) {
				return out, control.NewError(control.CodeFeedTranscriptMissing, "no supported feed captions")
			}
			return out, control.NewError(control.CodeFeedTranscriptFailed, "cannot fetch or cache feed captions")
		}
		out.Action = "fetched"
		out.Changed = true
	case "transcription.start":
		_, err := s.startTranscription(ctx, ep.ID, 0, true)
		switch {
		case errors.Is(err, errAlreadyComplete):
			out.Action = "already_complete"
		case errors.Is(err, errAlreadyTranscribing):
			out.Action = "already_transcribing"
		case err != nil:
			return out, transcriptionError(err)
		default:
			out.Action = "started"
			out.Changed = true
		}
	}
	return out, nil
}

func transcriptionError(err error) error {
	switch {
	case control.ErrorCode(err) == control.CodeNotFound:
		return control.NewError(control.CodeNotFound, "subscribed episode not found")
	case errors.Is(err, podcast.ErrSubtitleDownloadBusy):
		return control.NewError(control.CodeBusyDownloading, "episode download is busy")
	case errors.Is(err, podcast.ErrSubtitleBusy):
		return control.NewError(control.CodeBusyTranscribing, "transcription or caption import is busy")
	case errors.Is(err, errUnreadableTranscript):
		return control.NewError(control.CodeTranscriptUnreadable, "cannot safely read the caption cache")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled), errors.Is(err, speech.ErrTimeout):
		return control.NewError(control.CodeTimeout, "transcription preflight interrupted")
	case errors.Is(err, speech.ErrPlatform):
		return control.NewError(control.CodeUnsupported, "local speech recognition is unavailable on this platform")
	case errors.Is(err, speech.ErrBusy):
		return control.NewError(control.CodeBusySpeech, "speech resources are busy")
	case errors.Is(err, speech.ErrModel), errors.Is(err, speech.ErrRuntime), errors.Is(err, speech.ErrIntegrity), errors.Is(err, speech.ErrSettings):
		return control.NewError(control.CodeNotReady, "check speech readiness and desktop settings")
	default:
		return control.NewError(control.CodeInternalError, "cannot start transcription")
	}
}
