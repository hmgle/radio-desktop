package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"radio-desktop/internal/control"
	"radio-desktop/internal/store"
)

func (s *Service) controlLibraryOp(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	req, err := control.DecodeLibraryOpRequest(method, raw)
	if err != nil {
		return nil, err
	}
	switch p := req.(type) {
	case *control.EpisodeSaveParams:
		epID := strings.TrimSpace(p.EpisodeID)
		changed, err := s.store.SetPodcastEpisodeSaved(ctx, epID, *p.Saved)
		if err != nil {
			if errors.Is(err, store.ErrPodcastNotFound) {
				return nil, control.NewError(control.CodeNotFound, "episode not found")
			}
			return nil, err
		}
		if changed {
			_ = EventPodcastChanged.Broadcast("episodes")
			s.mu.Lock()
			active := s.currentEpisodeID != "" && s.currentEpisodeID == epID
			s.mu.Unlock()
			if active {
				s.uiChanged()
			}
		}
		return control.EpisodeSaveResult{
			EpisodeID: epID,
			Saved:     *p.Saved,
			Changed:   changed,
		}, nil

	case *control.EpisodeMarkParams:
		report, err := s.store.MarkPodcastEpisodesWithReport(ctx, p.EpisodeIDs, *p.Played)
		if err != nil {
			return nil, err
		}
		if report.Updated > 0 {
			_ = EventPodcastChanged.Broadcast("episodes")
			if s.podcastMgr != nil {
				s.podcastMgr.Wake()
			}
		}
		return control.EpisodeMarkResult{
			Played:     *p.Played,
			Requested:  report.Requested,
			Updated:    report.Updated,
			Changed:    report.Updated > 0,
			MissingIDs: report.MissingIDs,
		}, nil

	case *control.EpisodeDismissInboxParams:
		report, err := s.store.DismissPodcastInboxBatch(ctx, p.EpisodeIDs)
		if err != nil {
			return nil, err
		}
		if report.Dismissed > 0 {
			_ = EventPodcastChanged.Broadcast("episodes")
		}
		return control.EpisodeDismissInboxResult{
			Requested:  report.Requested,
			Dismissed:  report.Dismissed,
			Changed:    report.Dismissed > 0,
			MissingIDs: report.MissingIDs,
		}, nil

	default:
		return nil, control.NewError(control.CodeUnsupported, "unsupported library operation")
	}
}

func (s *Service) controlQueueClear(ctx context.Context, raw json.RawMessage) (control.QueueClearResult, error) {
	if err := control.DecodeParams(raw, &struct{}{}); err != nil {
		return control.QueueClearResult{}, err
	}
	before, err := s.store.ListPodcastQueue()
	if err != nil {
		return control.QueueClearResult{}, err
	}
	cleared := len(before)
	if _, err := s.callFrontendControl(ctx, ControlFrontendRequest{Method: "queue.clear"}); err != nil {
		if control.ErrorCode(err) != control.CodeNotReady {
			return control.QueueClearResult{}, err
		}
		cleared, err = s.store.ClearPodcastQueueWithCount(ctx)
		if err != nil {
			return control.QueueClearResult{}, err
		}
		if cleared > 0 {
			_ = EventPodcastChanged.Broadcast("queue")
			if s.podcastMgr != nil {
				s.podcastMgr.Wake()
			}
		}
	} else if cleared > 0 && s.podcastMgr != nil {
		s.podcastMgr.Wake()
	}
	return control.QueueClearResult{
		Action:  "clear",
		Cleared: cleared,
		Changed: cleared > 0,
		Total:   0,
	}, nil
}
