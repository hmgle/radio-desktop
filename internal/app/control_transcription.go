package app

import (
	"context"
	"encoding/json"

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
	out := control.TranscriptionStatus{EpisodeID: ep.ID, Status: "idle", TranscriptAvailability: s.transcriptAvailability(ep)}
	ctrl := s.ensureSubtitles()
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	out.BusyElsewhere = ctrl.active && ctrl.episodeID != ep.ID
	if ctrl.preparing && ctrl.episodeID == ep.ID {
		out.Status = "preparing"
		return out
	}
	if st := ctrl.state; st.EpisodeID == ep.ID {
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
	return s.transcriptionStatus(ep.PodcastEpisode), nil
}
