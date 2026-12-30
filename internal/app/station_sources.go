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

func StartStationSources(s *Service) {
	s.runJob(func(ctx context.Context) {
		initDelay, tickInterval := stationSourceInitialDelay, stationSourceCheckTick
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
		s.sourceMu.Lock()
		_, running := s.sourceFlights[latest.ID]
		lastAttempt := s.sourceLastAttempt[latest.ID]
		s.sourceMu.Unlock()
		if running || !sourceDueForRefresh(latest, lastAttempt, time.Now()) {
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
		backoff := min(stationSourceBaseErrorBackoff<<min(src.Failures-1, 6), stationSourceRefreshInterval)
		if now.Sub(lastAttempt) < backoff {
			return false
		}
	}
	return src.LastSyncedAt <= 0 || now.Sub(time.Unix(src.LastSyncedAt, 0)) >= stationSourceRefreshInterval
}

func (s *Service) ListStationSources() ([]model.StationSource, error) {
	return s.store.ListStationSources()
}

func (s *Service) PreviewStationSource(ctx context.Context, rawURL string) (model.StationSourcePreview, error) {
	trimmed, _, err := playlist.ValidatePlaylistURL(rawURL)
	if err != nil {
		return model.StationSourcePreview{}, mapPlaylistError(err)
	}
	if existing, found, err := s.store.FindStationSourceByURL(trimmed); err != nil {
		return model.StationSourcePreview{}, err
	} else if found {
		return model.StationSourcePreview{
			URL: existing.URL, SuggestedName: existing.Name,
			StationCount: existing.StationCount, ExistingSource: &existing,
		}, nil
	}
	stations, err := s.getPlaylistFetcher().Fetch(ctx, trimmed)
	if err != nil {
		return model.StationSourcePreview{}, mapPlaylistError(err)
	}
	return model.StationSourcePreview{
		URL: trimmed, SuggestedName: playlist.SuggestedName(trimmed), StationCount: len(stations),
	}, nil
}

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
	src := model.StationSource{Name: cleanName, URL: trimmed, AutoRefresh: autoRefresh}
	if err := s.store.CreateStationSource(&src, stations); err != nil {
		return model.StationSource{}, mapPlaylistError(err)
	}
	s.broadcastStationSourceChange(src.ID, true)
	return src, nil
}

func (s *Service) broadcastStationSourceChange(sourceID string, withLibrary bool) {
	EventStationSourcesChanged.Broadcast(sourceID)
	if withLibrary {
		EventRadioLibraryChanged.Broadcast(RadioLibraryChange{Kind: "subscriptions"})
	}
}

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
	flight := &sourceRefreshFlight{done: make(chan struct{}), cancel: cancel}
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
		flight.result, flight.err = s.runStationSourceRefresh(refreshCtx, sourceID, requireDue, prevAttempt)
	}()

	select {
	case <-flight.done:
		return flight.result, flight.err
	case <-ctx.Done():
		return model.StationSource{}, ctx.Err()
	}
}

func (s *Service) runStationSourceRefresh(ctx context.Context, sourceID string, requireDue bool, prevAttempt time.Time) (model.StationSource, error) {
	src, found, err := s.store.GetStationSource(sourceID)
	if err != nil {
		return model.StationSource{}, err
	}
	if !found {
		return model.StationSource{}, errors.New("radio:playlistNotFound")
	}
	if requireDue {
		now := time.Now()
		if !sourceDueForRefresh(src, prevAttempt, now) {
			return src, nil
		}
		s.sourceMu.Lock()
		s.sourceLastAttempt[sourceID] = now
		s.sourceMu.Unlock()
	}
	incoming, err := s.getPlaylistFetcher().Fetch(ctx, src.URL)
	if err != nil {
		if ctx.Err() != nil {
			return model.StationSource{}, ctx.Err()
		}
		mapped := mapPlaylistError(err)
		if _, recErr := s.store.RecordStationSourceError(sourceID, mapped.Error()); recErr == nil {
			s.broadcastStationSourceChange(sourceID, false)
		}
		return model.StationSource{}, mapped
	}
	existingRows, err := s.store.ListSourceStations(sourceID)
	if err != nil {
		return model.StationSource{}, err
	}
	matched, err := playlist.MatchSourceStations(sourceID, existingRows, incoming, nil)
	if err != nil {
		return model.StationSource{}, err
	}
	updated, err := s.store.SyncStationSource(ctx, sourceID, time.Now().Unix(), matched.Upserts, matched.DeactivateUUIDs)
	if err != nil {
		if errors.Is(err, store.ErrStationSourceNotFound) {
			return model.StationSource{}, errors.New("radio:playlistNotFound")
		}
		return model.StationSource{}, err
	}
	s.broadcastStationSourceChange(sourceID, true)
	return updated, nil
}

func (s *Service) SetStationSourceAutoRefresh(sourceID string, enabled bool) (model.StationSource, error) {
	updated, err := s.store.SetStationSourceAutoRefresh(strings.TrimSpace(sourceID), enabled)
	if err != nil {
		return model.StationSource{}, mapPlaylistError(err)
	}
	s.broadcastStationSourceChange(updated.ID, false)
	return updated, nil
}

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
	s.broadcastStationSourceChange(sourceID, true)
	return nil
}

var playlistErrorMap = []struct {
	target error
	code   string
}{
	{playlist.ErrInvalidURL, "radio:invalidURL"},
	{playlist.ErrNotM3U, "radio:playlistNotM3U"},
	{playlist.ErrHLSPlaylist, "radio:playlistIsHLS"},
	{playlist.ErrEmptyPlaylist, "radio:playlistEmpty"},
	{playlist.ErrTooLarge, "radio:playlistTooLarge"},
	{playlist.ErrTooManyEntries, "radio:playlistTooManyEntries"},
	{playlist.ErrTooManyRedirect, "radio:playlistTooManyRedirects"},
	{playlist.ErrRedirectBlocked, "radio:playlistRedirectBlocked"},
	{store.ErrStationSourceExists, "radio:playlistAlreadySubscribed"},
	{store.ErrStationSourceNotFound, "radio:playlistNotFound"},
}

func mapPlaylistError(err error) error {
	if err == nil {
		return nil
	}
	for _, entry := range playlistErrorMap {
		if errors.Is(err, entry.target) {
			return errors.New(entry.code)
		}
	}
	return fmt.Errorf("radio:playlistFetchFailed: %w", err)
}
