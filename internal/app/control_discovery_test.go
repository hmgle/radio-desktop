package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"radio-desktop/internal/control"
	"radio-desktop/internal/podcast"
)

func TestDiscoveryEvidenceAndSubscription(t *testing.T) {
	s := agentService(t)
	s.discovery.client = podcast.NewClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		status := 200
		body := `{"results":[{"collectionId":123,"collectionName":"Story","trackName":"Chapter 1","feedUrl":"https://private.test/rss","episodeUrl":"https://private.test/audio"}]}`
		switch r.URL.Path {
		case "/rss":
			body = `<rss version="2.0"><channel><title>Story</title><description>Visit https://private.test/secret</description><item><title>Episode</title><guid>secret</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate><enclosure url="https://private.test/audio" type="audio/mpeg"/></item></channel></rss>`
		case "/blocked":
			return nil, podcast.ErrPublicTarget
		case "/bad":
			status = 502
		case "/lookup":
			body = `{"results":[{"wrapperType":"track","collectionName":"Story","trackCount":300},{"wrapperType":"podcastEpisode","trackName":"One","episodeUrl":"https://private.test/a.mp3"}]}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}))
	h := ControlExtendedHandler(s)
	call := func(method string, p any) any {
		t.Helper()
		raw, _ := json.Marshal(p)
		v, handled, err := h(t.Context(), method, raw)
		if !handled || err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), "private.test") || strings.Contains(string(b), "secret") {
			t.Fatalf("leaked: %s", b)
		}
		return v
	}
	res := call("podcasts.search", control.DirectoryParams{Query: "story", Country: "us"}).(control.DirectoryResult)
	if res.Country != "US" || len(res.Shows) != 1 || len(res.Episodes) != 1 || res.Shows[0].CandidateID != res.Episodes[0].Show.CandidateID {
		t.Fatal(res)
	}
	playbackID := res.Episodes[0].PlaybackID
	if playbackID == "" {
		t.Fatal("missing playback token")
	}
	if _, err := s.discovery.get(playbackID, candidateToken); control.ErrorCode(err) != control.CodeExpiredToken {
		t.Fatal(err)
	}
	id := res.Shows[0].CandidateID
	if _, _, err := h(t.Context(), "episodes.play_transient", []byte(`{"playbackId":"`+id+`"}`)); control.ErrorCode(err) != control.CodeExpiredToken {
		t.Fatal(err)
	}
	if _, _, err := h(t.Context(), "episodes.play_transient", []byte(`{"playbackId":"`+playbackID+`"}`)); control.ErrorCode(err) != control.CodeNotReady {
		t.Fatal(err)
	}
	if _, _, err := h(t.Context(), "podcasts.subscribe", []byte(`{"previewId":"`+id+`"}`)); control.ErrorCode(err) != control.CodeExpiredToken {
		t.Fatal(err)
	}
	p := call("podcasts.preview", control.CandidateParams{CandidateID: id}).(control.PreviewResult)
	if p.Source != "rss" || p.RSSStatus != "ok" || p.PreviewID == "" || p.SampleEpisodeCount != 1 || p.LatestPublished == "" {
		t.Fatal(p)
	}
	args := control.PreviewParams{PreviewID: p.PreviewID}
	first := call("podcasts.subscribe", args).(control.SubscriptionResult)
	if first.Action != "subscribed" || !first.InitialSyncPending || !first.Changed {
		t.Fatal(first)
	}
	before, _ := s.store.GetPodcastFeed(first.FeedID)
	second := call("podcasts.subscribe", args).(control.SubscriptionResult)
	after, _ := s.store.GetPodcastFeed(first.FeedID)
	if second.Action != "already_subscribed" || second.Changed || before.Revision != after.Revision || !after.PublicOnly {
		t.Fatal(second)
	}
	if err := s.store.UnsubscribePodcast(first.FeedID); err != nil {
		t.Fatal(err)
	}
	third := call("podcasts.subscribe", args).(control.SubscriptionResult)
	if third.Action != "resubscribed" || !third.Changed || third.FeedID != first.FeedID {
		t.Fatal(third)
	}
	bad := s.discovery.put(discoveryEntry{rss: "https://private.test/bad", apple: "https://podcasts.apple.com/us/podcast/id123"})
	fallback := call("podcasts.preview", control.CandidateParams{CandidateID: bad}).(control.PreviewResult)
	if fallback.Source != "apple_lookup" || fallback.RSSStatus != "unreachable" || !fallback.AlreadySubscribed || fallback.EpisodesCap != 200 {
		t.Fatal(fallback)
	}
	blocked := s.discovery.put(discoveryEntry{rss: "https://private.test/blocked", apple: "https://podcasts.apple.com/us/podcast/id123"})
	if got := call("podcasts.preview", control.CandidateParams{CandidateID: blocked}).(control.PreviewResult); got.RSSStatus != "invalid" || got.Source != "apple_lookup" {
		t.Fatal(got)
	}
	s.discovery.entries[id] = discoveryEntry{expires: time.Now().Add(-time.Second)}
	if _, err := s.discovery.get(id, candidateToken); control.ErrorCode(err) != control.CodeExpiredToken {
		t.Fatal(err)
	}
	for range 550 {
		s.discovery.put(discoveryEntry{})
	}
	if len(s.discovery.entries) > 512 {
		t.Fatal("cache not bounded")
	}
}

func TestBlockedDiscoveryTarget(t *testing.T) {
	s := agentService(t)
	blocked := discoveryEntry{rss: "http://127.0.0.1/private"}
	if _, err := s.previewCandidate(t.Context(), blocked); control.ErrorCode(err) != control.CodeInvalidFeed || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
}

func TestPublicDiscoveryAndGUIShareDirectory(t *testing.T) {
	s := agentService(t)
	tr := &http.Transport{}
	tr.RegisterProtocol("https", roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "itunes.apple.com" {
			t.Errorf("unexpected external request %s", r.URL)
		}
		var body string
		switch r.URL.Path {
		case "/search":
			body = `{"results":[{"collectionId":123,"collectionName":"Story","trackName":"Chapter","feedUrl":"https://198.18.0.98/private"}]}`
		case "/lookup":
			body = `{"results":[{"kind":"podcast","collectionName":"Story"},{"kind":"podcast-episode","trackName":"Chapter","episodeUrl":"https://example.org/audio"}]}`
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}))
	s.podcastClient = podcast.NewClient(tr)
	h := ControlExtendedHandler(s)
	ctx := t.Context()
	got, handled, err := h(ctx, "podcasts.search", []byte(`{"query":"评书","country":"CN","limit":20}`))
	if !handled || err != nil {
		t.Fatal(handled, err)
	}
	res := got.(control.DirectoryResult)
	gui, err := s.PodcastSearchGrouped(ctx, "评书", "CN", 20)
	if err != nil || len(gui.Shows) != 1 || len(gui.Episodes) != 1 || len(res.Shows) != 1 || len(res.Episodes) != 1 ||
		res.Shows[0].Title != gui.Shows[0].CollectionName || res.Episodes[0].Title != gui.Episodes[0].TrackName || res.PartialFailure {
		t.Fatal(gui, res, err)
	}
	raw, _ := json.Marshal(control.CandidateParams{CandidateID: res.Shows[0].CandidateID})
	got, _, err = h(ctx, "podcasts.preview", raw)
	if err != nil {
		t.Fatal(err)
	}
	preview := got.(control.PreviewResult)
	if !preview.Subscribable || preview.PreviewID == "" || preview.Source != "apple_lookup" || preview.RSSStatus != "invalid" {
		t.Fatal(preview)
	}
	raw, _ = json.Marshal(control.PreviewParams{PreviewID: preview.PreviewID})
	got, _, err = h(ctx, "podcasts.subscribe", raw)
	if err != nil {
		t.Fatal(err)
	}
	f, err := s.store.GetPodcastFeed(got.(control.SubscriptionResult).FeedID)
	if err != nil || !f.InitialSyncPending || !f.PublicOnly || f.URL != podcast.DirectoryShowURL("123", "CN") {
		t.Fatal(f, err)
	}
}

func TestDirectoryErrorsDoNotBecomeFeedErrors(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		failure       error
		code, message string
	}{
		{"redirect", 302, "", nil, control.CodeInternalError, "directory redirect rejected"},
		{"network", 0, "", errors.New("dial 10.1.2.3 via private.proxy"), control.CodeInternalError, "directory request failed"},
		{"http", 503, "", nil, control.CodeInternalError, "directory request failed"},
		{"json", 200, "{", nil, control.CodeInternalError, "invalid podcast directory response"},
		{"schema", 200, `{"other":[]}`, nil, control.CodeInternalError, "invalid podcast directory response"},
		{"rate", 429, "", nil, control.CodeRateLimited, "rate limited"},
		{"timeout", 0, "", context.DeadlineExceeded, control.CodeTimeout, "timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := agentService(t)
			s.podcastClient = podcast.NewClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if tc.failure != nil {
					return nil, tc.failure
				}
				return &http.Response{StatusCode: tc.status, Request: req, Header: http.Header{"Location": {"https://10.1.2.3/private"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			}))
			_, err := s.searchDirectory(t.Context(), "secret", "US", 10)
			if err == nil || control.ErrorCode(err) != tc.code || !strings.Contains(err.Error(), tc.message) {
				t.Fatal(err)
			}
			for _, private := range []string{"secret", "private", "10.1.2.3", "https://"} {
				if strings.Contains(err.Error(), private) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestBrowseErrors(t *testing.T) {
	s := agentService(t)
	h := ControlExtendedHandler(s)
	for _, tc := range []struct{ method, raw string }{
		{"podcasts.categories", `{"extra":1}`},
		{"podcasts.charts", `{"limit":101}`},
		{"podcasts.charts", `{"category":"bogus"}`},
		{"podcasts.charts", `{"random":null}`},
		{"podcasts.channel_shows", `{"artistId":"23","country":"USA"}`},
		{"podcasts.channel_shows", `{"artistId":"a23"}`},
		{"podcasts.discover", `{"url":"file:///private"}`},
		{"podcasts.discover", `{"url":"https://name:secret@example.org"}`},
	} {
		if _, _, err := h(t.Context(), tc.method, []byte(tc.raw)); control.ErrorCode(err) != control.CodeInvalidArgument {
			t.Fatal(tc, err)
		}
	}
	if _, _, err := h(t.Context(), "podcasts.discover", []byte(`{"url":"http://127.0.0.1/secret"}`)); control.ErrorCode(err) != control.CodeInvalidFeed || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
}
