package app

import (
	"context"
	"encoding/json"
	"errors"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

type feedRefreshSummary struct {
	FeedID      string `json:"feedId"`
	OK          bool   `json:"ok"`
	NewEpisodes int    `json:"newEpisodes"`
	Error       string `json:"error,omitempty"`
}

func (s *Service) controlFeedMaintenance(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	p, err := control.DecodeFeedMaintenance(method, raw)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := p.FeedID
	switch method {
	case "feeds.refresh":
		if s.podcastMgr == nil {
			return nil, control.NewError(control.CodeNotReady, "podcast manager is not ready")
		}
		results, err := s.PodcastRefresh(ctx, id)
		if errors.Is(err, store.ErrPodcastNotFound) || err == nil && id != "" && len(results) == 0 {
			return nil, control.NewError(control.CodeNotFound, "subscription not found")
		}
		if err != nil {
			return nil, err
		}
		items := make([]feedRefreshSummary, len(results))
		for i, r := range results {
			items[i] = feedRefreshSummary{FeedID: r.FeedID, OK: r.OK, NewEpisodes: r.NewEpisodes}
			if !r.OK {
				items[i].Error = "refresh_failed"
			}
		}
		return map[string]any{"items": items, "total": len(items)}, nil
	case "feeds.unsubscribe":
		err = s.PodcastUnsubscribe(id)
		if err == nil {
			return map[string]any{"feedId": id, "subscribed": false, "changed": true}, nil
		}
	case "feeds.settings.get":
		if _, err := s.controlFeed(ctx, id); err != nil {
			return nil, err
		}
		return s.PodcastGetShowSettings(id)
	case "feeds.settings.update":
		var cfg model.PodcastShowSettings
		cfg, err = s.store.PatchPodcastShowSettings(ctx, id, func(cfg *model.PodcastShowSettings) error { return control.DecodeParams(p.Patch, cfg) })
		if err == nil {
			s.notifyShowSettings(id)
			return cfg, nil
		}
	}
	if errors.Is(err, store.ErrPodcastNotFound) {
		return nil, control.NewError(control.CodeNotFound, "subscription not found")
	}
	return nil, err
}
