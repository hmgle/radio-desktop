package app

import (
	"context"
	"encoding/json"
	"errors"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

// Only explicit detail requests include original (possibly private) URLs.
// Never return the webview's local media proxy address.
func stationDetail(st model.Station) any {
	return struct {
		control.StationSummary
		URL           string `json:"url"`
		URLResolved   string `json:"urlResolved"`
		Homepage      string `json:"homepage"`
		Favicon       string `json:"favicon"`
		State         string `json:"state"`
		LanguageCodes string `json:"languageCodes"`
		HLS           uint8  `json:"hls"`
		Votes         uint64 `json:"votes"`
		ClickCount    uint64 `json:"clickCount"`
		Inactive      bool   `json:"inactive"`
	}{toStationSummary(st), st.URL, st.URLResolved, st.Homepage, st.Favicon, st.State, st.LanguageCodes, st.HLS, st.Votes, st.ClickCount, st.Inactive}
}

func (s *Service) controlRadio(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	params, err := control.DecodeRadioRequest(method, raw)
	if err != nil {
		return nil, err
	}
	switch method {
	case "catalog.status":
		return s.GetStatus()
	case "catalog.sync":
		if s.dir == nil {
			return nil, control.NewError(control.CodeNotReady, "directory client unavailable")
		}
		started := s.startSync(true, broadcastSyncDone)
		s.mu.Lock()
		syncing, closing := s.syncing, s.closing
		s.mu.Unlock()
		if closing && !started {
			return nil, control.NewError(control.CodeNotRunning, "Radio Desktop is shutting down")
		}
		return map[string]bool{"started": started, "syncing": syncing}, nil
	case "stations.get":
		st, ok, err := s.store.GetStation(params.(control.FavoriteMutationParams).StationUUID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, control.NewError(control.CodeNotFound, "station not found")
		}
		return stationDetail(st), nil
	case "stations.custom.add":
		p := params.(control.CustomStationParams)
		st, err := s.AddCustomStation(p.Name, p.URL, p.Homepage)
		if err != nil {
			return nil, err
		}
		return stationDetail(st), nil
	case "stations.custom.remove":
		id := params.(control.FavoriteMutationParams).StationUUID
		err := s.RemoveCustomStation(id)
		if errors.Is(err, store.ErrCustomStationNotFound) {
			return nil, control.NewError(control.CodeNotFound, "custom station not found")
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"stationUuid": id, "changed": true}, nil
	case "history.clear", "history.remove":
		var id *string
		if method == "history.remove" {
			p := params.(control.FavoriteMutationParams)
			id = &p.StationUUID
		}
		n, err := s.deleteHistory(id)
		if err != nil {
			return nil, err
		}
		return map[string]any{"removed": n, "changed": n > 0}, nil
	default:
		p := params.(control.FacetParams)
		query := s.store.CountriesPage
		switch method {
		case "stations.languages":
			query = s.store.LanguagesPage
		case "stations.tags":
			query = s.store.TagsPage
		}
		items, err := query(ctx, p.Prefix, p.Source, p.Limit+1, p.Offset)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": items[:min(p.Limit, len(items))], "has_more": len(items) > p.Limit, "limit": p.Limit, "offset": p.Offset}, nil
	}
}
