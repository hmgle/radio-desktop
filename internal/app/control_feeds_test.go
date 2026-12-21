package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
)

func TestFeedMaintenance(t *testing.T) {
	s := agentService(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			http.Error(w, "secret", 502)
			return
		}
		_, _ = w.Write([]byte(`<rss version="2.0"><channel><title>Show</title><item><guid>episode</guid><title>One</title><enclosure url="https://example.org/test.mp3" type="audio/mpeg" length="100"/></item></channel></rss>`))
	}))
	defer srv.Close()
	subscribe := func(path string) string {
		f, err := s.store.SubscribePodcast(model.PodcastPreview{Feed: model.PodcastFeed{URL: srv.URL + path + "?token=secret", Title: "show"}}, "")
		if err != nil {
			t.Fatal(err)
		}
		return f.ID
	}
	id := subscribe("/ok")
	subscribe("/bad")
	h := ControlExtendedHandler(s)
	call := func(method, raw string) string {
		t.Helper()
		out, _, err := h(t.Context(), method, []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(out)
		return string(data)
	}
	got := call("feeds.refresh", `{"feedId":""}`)
	for _, want := range []string{`"total":2`, `"newEpisodes":1`, `"error":"refresh_failed"`} {
		if !strings.Contains(got, want) || strings.Contains(got, "secret") || strings.Contains(got, srv.URL) {
			t.Fatal(got)
		}
	}
	param := `{"feedId":"` + id + `"}`
	if got := call("feeds.refresh", param); !strings.Contains(got, `"newEpisodes":0`) || !strings.Contains(got, `"total":1`) {
		t.Fatal(got)
	}
	var wg sync.WaitGroup
	for _, patch := range []string{`{"speed":1.75,"sort":"title"}`, `{"autoDownload":true,"skipIntro":15}`, `{"autoCleanup":true,"completionSeconds":20}`} {
		wg.Go(func() {
			_, _, err := h(t.Context(), "feeds.settings.update", []byte(`{"feedId":"`+id+`","patch":`+patch+`}`))
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	call("feeds.settings.update", `{"feedId":"`+id+`","patch":{"speed":0,"autoDownload":false}}`)
	var cfg model.PodcastShowSettings
	if json.Unmarshal([]byte(call("feeds.settings.get", param)), &cfg) != nil || cfg != (model.PodcastShowSettings{Sort: "title", SkipIntro: 15, AutoCleanup: true, CompletionSeconds: 20}) {
		t.Fatal(cfg)
	}
	call("feeds.unsubscribe", param)
	for _, m := range []string{"feeds.unsubscribe", "feeds.refresh", "feeds.settings.get", "feeds.settings.update"} {
		raw := param
		if m == "feeds.settings.update" {
			raw = `{"feedId":"` + id + `","patch":{"speed":2}}`
		}
		if _, _, err := h(t.Context(), m, []byte(raw)); control.ErrorCode(err) != control.CodeNotFound {
			t.Fatal(m, err)
		}
	}
}
