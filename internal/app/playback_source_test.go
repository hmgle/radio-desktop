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

func TestPauseDisconnectsSidecarAndResumeReconnects(t *testing.T) {
	requests := make(chan struct{}, 4)
	closed := make(chan struct{}, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		w.Header().Set("icy-metaint", "1024")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		closed <- struct{}{}
	}))
	defer srv.Close()
	s := New(nil, nil)
	defer s.StopPlayback()
	info, err := s.PlayURL(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.ReportPlaybackSource(info.SessionID, 1, 0)
	await := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatal(what)
		}
	}
	await(requests, "initial ICY request missing")
	s.ReportPlaybackState("paused", info.SessionID)
	await(closed, "pause did not disconnect ICY")
	s.ReportPlaybackState("paused", info.SessionID)
	if s.sidecar != nil {
		t.Fatal("repeated pause restarted sidecar")
	}
	s.ReportPlaybackState("connecting", info.SessionID)
	await(requests, "resume did not reconnect ICY")
	resumed := s.sidecar
	s.ReportPlaybackState("playing", info.SessionID)
	if s.sidecar != resumed || !s.PlayingNow() {
		t.Fatal("playing report duplicated the resumed sidecar")
	}
}
