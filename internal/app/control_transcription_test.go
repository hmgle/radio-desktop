package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/speech"
)

func checkPublicResult(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"secret", "://", "/Users/", "Detail", "licenseUrl", "episodeTitle", "permission denied"} {
		if strings.Contains(string(b), bad) {
			t.Fatalf("unexpected %q in %s", bad, b)
		}
	}
}

func TestControlSpeechReadiness(t *testing.T) {
	s := agentService(t)
	h := ControlExtendedHandler(s)
	for _, method := range []string{"speech.doctor", "speech.models"} {
		v, ok, err := h(t.Context(), method, nil)
		if !ok || err != nil {
			t.Fatal(method, err)
		}
		checkPublicResult(t, v)
		if method == "speech.doctor" {
			r := v.(control.SpeechStatus)
			if r.ModelID != speech.DefaultModelID || r.Ready || r.ModelOK {
				t.Fatal(r)
			}
		} else if len(v.(control.SpeechModels).Items) == 0 {
			t.Fatal(v)
		}
		if _, _, err := h(t.Context(), method, []byte(`{"modelId":"secret"}`)); control.ErrorCode(err) != control.CodeInvalidArgument {
			t.Fatal(err)
		}
	}
	checkPublicResult(t, speechStatus(speech.DoctorReport{ModelID: "/Users/secret", FfmpegDetail: "/Users/secret", RuntimeDetail: "/Users/secret", ModelDetail: "permission denied"}))
	for _, want := range []string{"speech.doctor", "speech.models", "transcription.status", "links.resolve"} {
		if !slices.Contains(ControlBackend(s).Capabilities(), want) {
			t.Fatal(want)
		}
	}
}

func TestControlCaptionAvailability(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("read fetched captions") }))
	defer remote.Close()
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "title", URL: "https://private.test/secret", Transcripts: []model.PodcastTranscriptRef{{URL: remote.URL + "/secret", Mime: "TEXT/VTT; charset=utf-8"}}}})
	ep := eps[0]
	h := ControlExtendedHandler(s)
	raw, _ := json.Marshal(control.EpisodeParams{EpisodeID: ep.ID})
	call := func(method string) any {
		t.Helper()
		v, ok, err := h(t.Context(), method, raw)
		if !ok || err != nil {
			t.Fatal(method, err)
		}
		checkPublicResult(t, v)
		return v
	}
	d := call("episodes.get").(control.EpisodeDetail)
	if !d.HasFeedTranscript || d.TranscriptCoverage != "none" {
		t.Fatal(d)
	}
	if p := call("transcript.get").(podcast.TranscriptPage); p.Status != "missing" {
		t.Fatal(p)
	}
	if _, _, err := h(t.Context(), "transcript.search", []byte(`{"query":"text"}`)); err != nil {
		t.Fatal(err)
	}
	ctrl := s.ensureSubtitles()
	ctrl.state = PodcastSubtitleState{EpisodeID: ep.ID, EpisodeTitle: "secret", Status: "failed", Error: "permission denied /Users/secret"}
	st := call("transcription.status").(control.TranscriptionStatus)
	if st.ErrorCode != "transcription_failed" || st.TranscriptAvailability != d.TranscriptAvailability {
		t.Fatal(st)
	}
	if err := s.store.SavePodcastEpisode(ep.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.store.UnsubscribePodcast(ep.FeedID); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"transcript.get", "transcription.status", "episodes.get"} {
		if _, _, err := h(t.Context(), method, raw); control.ErrorCode(err) != control.CodeNotFound {
			t.Fatal(method, err)
		}
	}
}
