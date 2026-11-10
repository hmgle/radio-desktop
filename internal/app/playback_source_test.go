package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"radio-desktop/internal/icy"
	"radio-desktop/internal/model"
)

func TestSidecarFollowsSelectedCandidate(t *testing.T) {
	requests := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Path
		w.Header().Set("icy-metaint", "1024")
		w.Header().Set("icy-name", "Selected FM")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	s := New(nil, nil)
	defer s.StopPlayback()
	info := PlayInfo{Station: model.Station{Name: "Default FM"}, Candidates: []string{srv.URL + "/one", srv.URL + "/two"}}
	s.selectPlayback(&info)
	if s.sidecar != nil {
		t.Fatal("sidecar started before the frontend selected a candidate")
	}
	s.ReportPlaybackSource(info.SessionID, 1, 1)
	select {
	case path := <-requests:
		if path != "/two" {
			t.Fatalf("sidecar chose %s", path)
		}
	case <-time.After(time.Second):
		t.Fatal("sidecar did not start")
	}
	s.metaMu.Lock()
	epoch := s.metaEpoch
	s.metaMu.Unlock()
	s.applySidecarMeta(epoch, info.SessionID, 1, icy.Meta{Title: "Old song"})
	s.ReportPlaybackSource(info.SessionID, 2, -1)
	s.applySidecarMeta(epoch, info.SessionID, 1, icy.Meta{Title: "Late old song"})
	if got := s.np.buildInfo(nil).Title; got != "Default FM" {
		t.Fatalf("source change retained stale metadata: %q", got)
	}
	s.ReportPlaybackSource(info.SessionID, 1, 0)
	s.ReportPlaybackSource(info.SessionID-1, 3, 0)
	s.ReportPlaybackSource(info.SessionID, 3, 5)
	if s.sidecar != nil || s.candidate != -1 || s.sourceID != 2 {
		t.Fatal("stale or invalid source report restarted sidecar")
	}
}
