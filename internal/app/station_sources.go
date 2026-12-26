package app

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"radio-desktop/internal/model"
	"radio-desktop/internal/playlist"
	"radio-desktop/internal/store"
)

const (
	stationSourceRefreshInterval  = 24 * time.Hour
	stationSourceInitialDelay     = 15 * time.Second
	stationSourceCheckTick        = 15 * time.Minute
	stationSourceBaseErrorBackoff = 15 * time.Minute
)

type sourceRefreshFlight struct {
	done   chan struct{}
	cancel context.CancelFunc
	result model.StationSource
	err    error
}

func (s *Service) getPlaylistFetcher() *playlist.Fetcher {
	s.sourceMu.Lock()
	defer s.sourceMu.Unlock()
	if s.playlistFetcher == nil {
		var tr *http.Transport
		if s.network != nil {
			tr = s.network.Transport
		}
		s.playlistFetcher = playlist.NewFetcher(tr)
	}
	return s.playlistFetcher
}

// StartStationSources starts the background daily due-check scheduler for
// subscribed M3U playlist sources (runs on startup and periodically during tray
// residency). Kept outside the bound IPC surface.
func StartStationSources(s *Service) {
	s.runJob(func(ctx context.Context) {
		initDelay := stationSourceInitialDelay
		tickInterval := stationSourceCheckTick
		s.sourceMu.Lock()
		if s.sourceInitDelay > 0 {
			initDelay = s.sourceInitDelay
		}
		if s.sourceTickInterval > 0 {
			tickInterval = s.sourceTickInterval
		}
		s.sourceMu.Unlock()

		timer := time.NewTimer(initDelay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				s.checkDueStationSources(ctx)
				timer.Reset(tickInterval)
			}
		}
	})
}

func (s *Service) checkDueStationSources(ctx context.Context) {
	if s.store == nil || ctx.Err() != nil {
		return
	}
	sources, err := s.store.ListStationSources()
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("station sources due check: %v", err)
		}
		return
	}
	for _, entry := range sources {
		if ctx.Err() != nil {
			return
		}
		latest, found, err := s.store.GetStationSource(entry.ID)
		if err != nil || !found {
			continue
		}
		now := time.Now()
		s.sourceMu.Lock()
		_, running := s.sourceFlights[latest.ID]
		lastAttempt := s.sourceLastAttempt[latest.ID]
		s.sourceMu.Unlock()
		if running || !sourceDueForRefresh(latest, lastAttempt, now) {
			continue
		}
		if _, err := s.refreshStationSource(ctx, latest.ID, true); err != nil && ctx.Err() == nil && !errors.Is(err, store.ErrStationSourceNotFound) {
			log.Printf("station source auto-refresh %s: %v", latest.ID, err)
		}
	}
}

func sourceDueForRefresh(src model.StationSource, lastAttempt, now time.Time) bool {
	if !src.AutoRefresh {
		return false
	}
	if src.LastError != "" && src.Failures > 0 && !lastAttempt.IsZero() {
		shift := min(src.Failures-1, 6)
		backoff := min(stationSourceBaseErrorBackoff<<shift, stationSourceRefreshInterval)
		if now.Sub(lastAttempt) < backoff {
			return false
		}
	}
	if src.LastSyncedAt <= 0 {
		return true
	}
	return now.Sub(time.Unix(src.LastSyncedAt, 0)) >= stationSourceRefreshInterval
}

// ListStationSources returns all subscribed remote M3U playlist sources.
func (s *Service) ListStationSources() ([]model.StationSource, error) {
	return s.store.ListStationSources()
}

// PreviewStationSource validates and fetches a remote extended M3U playlist URL
// for preview before subscribing. If the trimmed exact URL is already subscribed,
// ExistingSource is populated without fetching again.
func (s *Service) PreviewStationSource(ctx context.Context, rawURL string) (model.StationSourcePreview, error) {
	trimmed, _, err := playlist.ValidatePlaylistURL(rawURL)
	if err != nil {
		return model.StationSourcePreview{}, mapPlaylistError(err)
	}
	if existing, found, err := s.store.FindStationSourceByURL(trimmed); err != nil {
		return model.StationSourcePreview{}, err
	} else if found {
		return model.StationSourcePreview{
			URL:            existing.URL,
			SuggestedName:  existing.Name,
			StationCount:   existing.StationCount,
			ExistingSource: &existing,
		}, nil
	}

	stations, err := s.getPlaylistFetcher().Fetch(ctx, trimmed)
	if err != nil {
		return model.StationSourcePreview{}, mapPlaylistError(err)
	}
	return model.StationSourcePreview{
		URL:           trimmed,
		SuggestedName: playlist.SuggestedName(trimmed),
		StationCount:  len(stations),
	}, nil
}

// SubscribeStationSource fetches a remote M3U playlist and saves it as a
// subscription source.
func (s *Service) SubscribeStationSource(ctx context.Context, name, rawURL string, autoRefresh bool) (model.StationSource, error) {
	trimmed, _, err := playlist.ValidatePlaylistURL(rawURL)
	if err != nil {
		return model.StationSource{}, mapPlaylistError(err)
	}
	if _, found, err := s.store.FindStationSourceByURL(trimmed); err != nil {
		return model.StationSource{}, err
	} else if found {
		return model.StationSource{}, errors.New("radio:playlistAlreadySubscribed")
	}

	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		cleanName = playlist.SuggestedName(trimmed)
	}

	stations, err := s.getPlaylistFetcher().Fetch(ctx, trimmed)
	if err != nil {
		return model.StationSource{}, mapPlaylistError(err)
	}

	src := model.StationSource{
		Name:        cleanName,
		URL:         trimmed,
		AutoRefresh: autoRefresh,
	}
	if err := s.store.CreateStationSource(&src, stations); err != nil {
		return model.StationSource{}, mapPlaylistError(err)
	}
	EventStationSourcesChanged.Broadcast(src.ID)
	EventRadioLibraryChanged.Broadcast(RadioLibraryChange{Kind: "subscriptions"})
	return src, nil
}

// RefreshStationSource manually refreshes one subscribed playlist source.
func (s *Service) RefreshStationSource(ctx context.Context, sourceID string) (model.StationSource, error) {
	return s.refreshStationSource(ctx, strings.TrimSpace(sourceID), false)
}

func (s *Service) refreshStationSource(ctx context.Context, sourceID string, requireDue bool) (model.StationSource, error) {
	if sourceID == "" {
		return model.StationSource{}, errors.New("radio:playlistNotFound")
	}

	s.sourceMu.Lock()
	if s.sourceFlights == nil {
		s.sourceFlights = make(map[string]*sourceRefreshFlight)
	}
	if s.sourceLastAttempt == nil {
		s.sourceLastAttempt = make(map[string]time.Time)
	}
	if existing, ok := s.sourceFlights[sourceID]; ok {
		s.sourceMu.Unlock()
		select {
		case <-existing.done:
			return existing.result, existing.err
		case <-ctx.Done():
			return model.StationSource{}, ctx.Err()
		}
	}

	prevAttempt := s.sourceLastAttempt[sourceID]
	if !s.beginJob() {
		s.sourceMu.Unlock()
		return model.StationSource{}, context.Canceled
	}
	refreshCtx, cancel := context.WithCancel(s.ctx)
	flight := &sourceRefreshFlight{
		done:   make(chan struct{}),
		cancel: cancel,
	}
	s.sourceFlights[sourceID] = flight
	if !requireDue {
		s.sourceLastAttempt[sourceID] = time.Now()
	}
	s.sourceMu.Unlock()

	go func() {
		defer s.workers.Done()
		defer func() {
			cancel()
			s.sourceMu.Lock()
			if s.sourceFlights[sourceID] == flight {
				delete(s.sourceFlights, sourceID)
			}
			s.sourceMu.Unlock()
			close(flight.done)
		}()

		src, found, err := s.store.GetStationSource(sourceID)
		if err != nil {
			flight.err = err
			return
		}
		if !found {
			flight.err = errors.New("radio:playlistNotFound")
			return
		}
		if requireDue {
			now := time.Now()
			if !sourceDueForRefresh(src, prevAttempt, now) {
				flight.result = src
				return
			}
			s.sourceMu.Lock()
			s.sourceLastAttempt[sourceID] = now
			s.sourceMu.Unlock()
		}

		incoming, err := s.getPlaylistFetcher().Fetch(refreshCtx, src.URL)
		if err != nil {
			if refreshCtx.Err() != nil {
				flight.err = refreshCtx.Err()
				return
			}
			mapped := mapPlaylistError(err)
			if _, recErr := s.store.RecordStationSourceError(sourceID, mapped.Error()); recErr == nil {
				EventStationSourcesChanged.Broadcast(sourceID)
			}
			flight.err = mapped
			return
		}

		existingRows, err := s.store.ListSourceStations(sourceID)
		if err != nil {
			flight.err = err
			return
		}
		matched, err := playlist.MatchSourceStations(sourceID, existingRows, incoming, nil)
		if err != nil {
			flight.err = err
			return
		}

		updated, err := s.store.SyncStationSource(refreshCtx, sourceID, time.Now().Unix(), matched.Upserts, matched.DeactivateUUIDs)
		if err != nil {
			if errors.Is(err, store.ErrStationSourceNotFound) {
				flight.err = errors.New("radio:playlistNotFound")
				return
			}
			flight.err = err
			return
		}

		flight.result = updated
		EventStationSourcesChanged.Broadcast(sourceID)
		EventRadioLibraryChanged.Broadcast(RadioLibraryChange{Kind: "subscriptions"})
	}()

	select {
	case <-flight.done:
		return flight.result, flight.err
	case <-ctx.Done():
		return model.StationSource{}, ctx.Err()
	}
}

// SetStationSourceAutoRefresh toggles daily automatic updates for one source.
func (s *Service) SetStationSourceAutoRefresh(sourceID string, enabled bool) (model.StationSource, error) {
	updated, err := s.store.SetStationSourceAutoRefresh(strings.TrimSpace(sourceID), enabled)
	if err != nil {
		return model.StationSource{}, mapPlaylistError(err)
	}
	EventStationSourcesChanged.Broadcast(updated.ID)
	return updated, nil
}

// UnsubscribeStationSource removes a subscription source, cancels any in-flight
// refresh for it, and preserves favorited/history stations as inactive archived rows.
func (s *Service) UnsubscribeStationSource(sourceID string) error {
	sourceID = strings.TrimSpace(sourceID)
	s.sourceMu.Lock()
	if flight, ok := s.sourceFlights[sourceID]; ok {
		flight.cancel()
	}
	delete(s.sourceLastAttempt, sourceID)
	s.sourceMu.Unlock()

	if err := s.store.UnsubscribeStationSource(sourceID); err != nil {
		return mapPlaylistError(err)
	}
	EventStationSourcesChanged.Broadcast(sourceID)
	EventRadioLibraryChanged.Broadcast(RadioLibraryChange{Kind: "subscriptions"})
	return nil
}

func mapPlaylistError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, playlist.ErrInvalidURL):
		return errors.New("radio:invalidURL")
	case errors.Is(err, playlist.ErrNotM3U):
		return errors.New("radio:playlistNotM3U")
	case errors.Is(err, playlist.ErrHLSPlaylist):
		return errors.New("radio:playlistIsHLS")
	case errors.Is(err, playlist.ErrEmptyPlaylist):
		return errors.New("radio:playlistEmpty")
	case errors.Is(err, playlist.ErrTooLarge):
		return errors.New("radio:playlistTooLarge")
	case errors.Is(err, playlist.ErrTooManyEntries):
		return errors.New("radio:playlistTooManyEntries")
	case errors.Is(err, playlist.ErrTooManyRedirect):
		return errors.New("radio:playlistTooManyRedirects")
	case errors.Is(err, playlist.ErrRedirectBlocked):
		return errors.New("radio:playlistRedirectBlocked")
	case errors.Is(err, store.ErrStationSourceExists):
		return errors.New("radio:playlistAlreadySubscribed")
	case errors.Is(err, store.ErrStationSourceNotFound):
		return errors.New("radio:playlistNotFound")
	default:
		return fmt.Errorf("radio:playlistFetchFailed: %w", err)
	}
}
