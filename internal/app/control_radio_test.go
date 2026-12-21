package app

import (
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
)

func TestRemovePlayingCustomStation(t *testing.T) {
	s := agentService(t)
	st, err := s.AddCustomStation("Local", "http://localhost:9000/live", "")
	if err != nil {
		t.Fatal(err)
	}
	id := st.StationUUID
	if err = s.AddFavorite(id); err != nil {
		t.Fatal(err)
	}
	info, err := s.PlayStation(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RemoveCustomStation(id); err != nil {
		t.Fatal(err)
	}
	status, err := s.GetStatus()
	if err != nil || status.LastStationUUID != "" {
		t.Fatal(status, err)
	}
	if err = s.AddFavorite(id); err == nil {
		t.Fatal("delayed favorite accepted after removal")
	}
	if favorite, err := s.store.IsFavorite(id); err != nil || favorite {
		t.Fatal(favorite, err)
	}
	if err = s.ReportStarted(id); err != nil {
		t.Fatal(err)
	}
	if n, err := s.deleteHistory(&id); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.selected.Station
	if current.Custom || current.Favorite || current.StationUUID != "" || s.currentUUID != "" || current.URL != st.URL || s.sessionID != info.SessionID {
		t.Fatal(current)
	}
}

func TestRadioCatalogErrors(t *testing.T) {
	s := agentService(t)
	if err := s.store.PublishCatalog([]model.Station{{StationUUID: "a", Tags: "rock,roots,row", CountryCode: "DE", Language: "German", Name: "Foo"}}); err != nil {
		t.Fatal(err)
	}
	h := ControlExtendedHandler(s)
	for _, tc := range []struct{ method, raw, code string }{
		{"stations.get", `{"stationUuid":"gone"}`, control.CodeNotFound},
		{"stations.custom.remove", `{"stationUuid":"a"}`, control.CodeNotFound},
		{"stations.custom.add", `{"name":" ","url":"https://ok.test"}`, control.CodeInvalidArgument},
		{"stations.custom.add", `{"name":"Bad","url":"https://:80"}`, control.CodeInvalidArgument},
		{"stations.custom.add", `{"name":"Bad","url":"file:///bad"}`, control.CodeInvalidArgument},
		{"stations.custom.add", `{"name":"Bad","url":"https://x:65536"}`, control.CodeInvalidArgument},
		{"history.clear", `{"stationUuid":"a"}`, control.CodeInvalidArgument},
		{"history.remove", `{"stationUuid":null}`, control.CodeInvalidArgument},
		{"catalog.status", `null`, control.CodeInvalidArgument},
		{"catalog.sync", `{}`, control.CodeNotReady},
		{"stations.tags", `{"limit":0}`, control.CodeInvalidArgument},
		{"stations.languages", `{"source":"podcast-queue"}`, control.CodeInvalidArgument},
		{"stations.countries", `{"offset":-1}`, control.CodeInvalidArgument},
	} {
		if _, _, err := h(t.Context(), tc.method, []byte(tc.raw)); control.ErrorCode(err) != tc.code {
			t.Fatal(tc, err)
		}
	}
}
