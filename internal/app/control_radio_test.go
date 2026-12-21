package app

import "testing"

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
