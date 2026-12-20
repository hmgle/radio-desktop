package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/directory"
	"radio-desktop/internal/model"
)

func TestLocalControlLinks(t *testing.T) {
	s := agentService(t)
	remote := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected directory request") }))
	defer remote.Close()
	s.dir = directory.New(directory.Options{APIURL: remote.URL})
	const uuid = "11111111-1111-1111-1111-111111111111"
	const stream = "https://private.test/secret"
	if err := s.store.PublishCatalog([]model.Station{{StationUUID: uuid, Name: "radio", URL: stream}}); err != nil {
		t.Fatal(err)
	}
	const feed = "https://anchor.fm/s/10bfbcf64/podcast/rss"
	const guid = "92b61401-c44a-48e9-a22e-dbe09b9344e1"
	f, err := s.store.SubscribePodcast(model.PodcastPreview{Feed: model.PodcastFeed{URL: feed, Title: "show"}, Episodes: []model.PodcastEpisode{{GUID: guid, Title: "one", URL: stream}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	id, ok, err := s.store.FindPodcastEpisodeID(f.ID, guid, "")
	if err != nil || !ok {
		t.Fatal(id, err)
	}
	h := ControlExtendedHandler(s)
	check := func(link string, want control.LinkMatch) {
		t.Helper()
		raw, _ := json.Marshal(control.LinkParams{Link: "radiodesktop://" + link})
		val, handled, err := h(t.Context(), "links.resolve", raw)
		got, _ := json.Marshal(val)
		expected, _ := json.Marshal(want)
		if !handled || err != nil || string(got) != string(expected) {
			t.Fatalf("%s: got %s %v want %s", link, got, err, expected)
		}
	}
	check("station/"+uuid, control.LinkMatch{Kind: "station", Matched: true, StationUUID: uuid})
	check("station/22222222-2222-2222-2222-222222222222", control.LinkMatch{Kind: "station"})
	check("station/custom?url="+stream, control.LinkMatch{Kind: "custom_station", Matched: true, StationUUID: uuid})
	check("station/custom?url="+stream+"2", control.LinkMatch{Kind: "custom_station"})
	check("podcast/show?fallback="+feed, control.LinkMatch{Kind: "podcast_show", Matched: true, FeedID: f.ID})
	const episode = "podcast/episode?feed=https%3A%2F%2Fanchor.fm%2Fs%2F10bfbcf64%2Fpodcast%2Frss&guid="
	ms := int64(754000)
	check(episode+guid+"&t=12m34s", control.LinkMatch{Kind: "podcast_episode", Matched: true, FeedID: f.ID, EpisodeID: id, StartAtMs: &ms})
	check("podcast/episode?feed="+feed+"&enclosure="+stream, control.LinkMatch{Kind: "podcast_episode", Matched: true, FeedID: f.ID, EpisodeID: id})
	check(episode+"unknown", control.LinkMatch{Kind: "podcast_episode", FeedID: f.ID})
	if err := s.store.UnsubscribePodcast(f.ID); err != nil {
		t.Fatal(err)
	}
	check(episode+guid, control.LinkMatch{Kind: "podcast_episode"})
	for _, link := range []string{stream, "radiodesktop://station/custom?url=http://localhost/secret", "radiodesktop://" + episode + "secret&t=9223372036854775807:50"} {
		raw, _ := json.Marshal(control.LinkParams{Link: link})
		if _, _, err := h(t.Context(), "links.resolve", raw); control.ErrorCode(err) != control.CodeInvalidArgument || strings.Contains(err.Error(), "secret") {
			t.Fatal(err)
		}
	}
}
