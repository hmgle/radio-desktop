package app

import (
	"context"
	"net/http"
	"time"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/directory"
	"radio-desktop/internal/network"
	"radio-desktop/internal/playlist"
)

// StartNetwork initializes the persisted policy before any requests or UI
// callbacks start. Saved network settings take effect on the next launch.
func StartNetwork(s *Service) (*network.Session, error) {
	v := s.GetSettings()
	cfg := network.Config{Mode: v.ProxyMode, URL: v.ProxyURL}
	n, err := network.New(cfg)
	if err != nil {
		return nil, err
	}
	s.network = n
	s.networkCfg = cfg
	s.dir = directory.New(directory.Options{UserAgent: buildinfo.UserAgent(), Transport: n.Transport})
	s.playlistFetcher = playlist.NewFetcher(n.Transport)
	s.np.httpClient = &http.Client{Transport: n.Transport, Timeout: 10 * time.Second}
	return n, nil
}

func (s *Service) mediaURL(raw string) string {
	return s.network.ResourceURL(raw)
}

func (s *Service) preparePlayInfo(info PlayInfo) PlayInfo {
	info.Station.Favicon = s.mediaURL(info.Station.Favicon)
	if s.network != nil {
		info.NativeCandidates = make([]string, len(info.Candidates))
		for i, raw := range info.Candidates {
			info.NativeCandidates[i] = s.network.StreamURL(raw, info.Station.HLS == 1)
		}
	}
	return info
}

// playbackTarget resolves only the selected session. For downloaded episodes
// candidate zero is the local file, which must never go through a proxy.
func (s *Service) playbackTarget(sessionID uint64, candidate int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.network == nil || sessionID == 0 || sessionID != s.sessionID || candidate < 0 {
		return ""
	}
	if candidate < len(s.selected.Candidates) {
		return s.selected.Candidates[candidate]
	}
	if candidate != s.episodeRemoteIndex {
		return ""
	}
	if s.transientEpisode != nil {
		return s.transientEpisode.URL
	}
	return s.currentEpisodeMedia.URL
}

// ResolvePlaybackFallback probes the selected upstream after native playback fails.
func (s *Service) ResolvePlaybackFallback(ctx context.Context, sessionID uint64, candidate int) network.PlaybackFallback {
	raw := s.playbackTarget(sessionID, candidate)
	failed := network.PlaybackFallback{Kind: "network-error"}
	if raw == "" {
		return failed
	}
	result := s.network.ResolvePlaybackFallback(ctx, raw)
	if ctx.Err() != nil || s.playbackTarget(sessionID, candidate) != raw {
		return failed
	}
	return result
}

// PlaybackRelayFailure retrieves the current load's diagnostic without another GET.
func (s *Service) PlaybackRelayFailure(sessionID uint64, candidate int, loadID uint64) network.PlaybackFallback {
	raw := s.playbackTarget(sessionID, candidate)
	if raw == "" {
		return network.PlaybackFallback{}
	}
	return s.network.RelayFailure(raw, sessionID, loadID)
}
