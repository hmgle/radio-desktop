package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/store"
)

func agentService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "radio.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := New(st, nil)
	ConfigurePodcasts(s, dir)
	t.Cleanup(func() { Close(s); st.Close() })
	return s
}
func TestAgentLocalLibrary(t *testing.T) {
	s := agentService(t)
	remote := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("remote chapter requested") }))
	defer remote.Close()
	f, err := s.store.SubscribePodcast(model.PodcastPreview{Feed: model.PodcastFeed{URL: "https://private.test/feed", Title: "Story", Author: "Host"}, Episodes: []model.PodcastEpisode{{Title: "First (file:///home/secret) AI / Systems", URL: "https://private.test/audio", GUID: "secret", Description: "note https://private.test/?token=secret /home/secret", ChaptersURL: remote.URL, Chapters: []model.PodcastChapter{{Title: "intro"}}}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.SavePodcastShowSettings(f.ID, model.PodcastShowSettings{Speed: 1.5, SkipIntro: 10}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.SubscribePodcast(model.PodcastPreview{Feed: model.PodcastFeed{URL: "https://private.test/empty", Title: "Empty", InitialSyncPending: true}}, ""); err != nil {
		t.Fatal(err)
	}
	h := ControlExtendedHandler(s)
	call := func(method string, p any) any {
		t.Helper()
		raw, _ := json.Marshal(p)
		v, ok, err := h(t.Context(), method, raw)
		if !ok || err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), "private.test") || strings.Contains(string(b), "secret") {
			t.Fatalf("leaked: %s", b)
		}
		return v
	}
	page := call("feeds.list", control.SearchParams{Limit: 1}).(control.FeedPage)
	if page.Total != 2 || !page.HasMore || !page.Items[0].InitialSyncPending {
		t.Fatal(page)
	}
	if got := call("feeds.get", control.FeedParams{FeedID: f.ID}).(control.FeedSummary); got.EpisodeCount != 1 || got.UnplayedCount != 1 {
		t.Fatal(got)
	}
	ep := call("episodes.query", control.EpisodeSearchParams{FeedID: f.ID}).(control.EpisodePage).Items[0]
	d := call("episodes.get", control.EpisodeParams{EpisodeID: ep.ID}).(control.EpisodeDetail)
	if ep.Title != "First ([redacted]) AI / Systems" || d.Title != ep.Title {
		t.Fatal(ep.Title, d.Title)
	}
	if d.EffectiveRate != 1.5 || d.EffectiveStartMs != 10000 || len(d.Chapters) != 1 || !d.HasRemoteChapters {
		t.Fatal(d)
	}
	if err := s.store.SavePodcastEpisode(ep.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.store.UnsubscribePodcast(f.ID); err != nil {
		t.Fatal(err)
	}
	for _, view := range []string{"all", "history", "inbox", "saved", "continue"} {
		if got := call("episodes.query", control.EpisodeSearchParams{View: view, FeedID: f.ID}).(control.EpisodePage); got.Total != 0 {
			t.Fatal(got)
		}
	}
	for _, args := range []string{`{"status":"bad"}`, `{"feedKey":"x"}`, `{"feedId":null}`} {
		if _, _, err := h(context.Background(), "episodes.query", []byte(args)); control.ErrorCode(err) != control.CodeInvalidArgument {
			t.Fatal(args, err)
		}
	}
}

func TestControlPlaySubscribedEpisode(t *testing.T) {
	s := agentService(t)
	f, err := s.store.SubscribePodcast(model.PodcastPreview{Feed: model.PodcastFeed{URL: "https://example.org/show", Title: "show"}, Episodes: []model.PodcastEpisode{{Title: "one", URL: "https://example.org/mp3"}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.store.QuerySubscribedEpisodes(t.Context(), model.PodcastLibraryQuery{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := page.Items[0].ID
	h := ControlExtendedHandler(s)
	s.SetControlFrontendReady(true)
	s.ensureControl().dispatchFn = func(req ControlFrontendRequest) error {
		if !req.IfIdle || *req.StartAtMs != 321 || req.EpisodeID != id || *req.ExpectedSessionID != 7 {
			t.Fatal(req)
		}
		s.RespondControlRequest(ControlFrontendResponse{RequestID: req.RequestID, OK: true, Accepted: true})
		return nil
	}
	raw := []byte(`{"episodeId":"` + id + `","ifIdle":true,"expectedSessionId":7,"startAtMs":321}`)
	if _, ok, err := h(t.Context(), "episodes.play", raw); !ok || err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ frontend, code, hint string }{
		{control.CodeBusyPlaying, control.CodeBusyPlaying, "already active"},
		{control.CodeStaleSession, control.CodeStaleSession, "session changed"},
		{control.CodeInvalidArgument, control.CodeInvalidArgument, "start position"},
		{control.CodeTimeout, control.CodeTimeout, "timed out"},
		{control.CodeNotRunning, control.CodeNotRunning, "shutting down"},
		{"secret-code", control.CodeInternalError, "request failed"},
	} {
		s.ensureControl().dispatchFn = func(req ControlFrontendRequest) error {
			s.RespondControlRequest(ControlFrontendResponse{
				RequestID: req.RequestID, ErrorCode: tc.frontend, ErrorMessage: "file:///secret",
			})
			return nil
		}
		_, _, err := h(t.Context(), "episodes.play", raw)
		if control.ErrorCode(err) != tc.code || !strings.Contains(err.Error(), tc.hint) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: %v (%s)", tc.frontend, err, control.ErrorCode(err))
		}
	}
	s.SetControlFrontendReady(false)
	if _, _, err := h(t.Context(), "episodes.play", raw); control.ErrorCode(err) != control.CodeNotReady || !strings.Contains(err.Error(), "not ready") {
		t.Fatal(err)
	}
	if err := s.store.UnsubscribePodcast(f.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h(t.Context(), "episodes.play", raw); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatal(err)
	}
}

func TestSafeTextAndEpisodeTitles(t *testing.T) {
	for input, want := range map[string]string{
		"AI / Systems": "AI / Systems", "第1回 / 上": "第1回 / 上", "24 / 7": "24 / 7", "Why Go? A / B": "Why Go? A / B",
		"HTTP://private.test/path": "[redacted]", "file:///tmp/secret": "[redacted]",
		"/home/secret": "[redacted]", "here (/foo) end": "here ([redacted]) end",
		"keep\t~/secret here": "keep\t[redacted] here", `Open C:\Users\secret`: "Open [redacted]",
		"Listen (https://example.test/p?token=secret)": "Listen ([redacted])",
	} {
		if got := safeText(input, 384); got != want {
			t.Errorf("safeText(%q)=%q want %q", input, got, want)
		}
		if got := publicEpisodeTitle(model.PodcastEpisode{Title: input}, ""); got != want {
			t.Errorf("title %q=%q want %q", input, got, want)
		}
	}
}
