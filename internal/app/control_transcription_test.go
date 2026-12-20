package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	for _, want := range []string{"speech.doctor", "speech.models", "transcription.status", "transcription.start", "transcription.cancel", "transcription.fetch", "links.resolve"} {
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
	if _, err := s.startTranscription(t.Context(), ep.ID, 0, true); control.ErrorCode(err) != control.CodeNotFound {
		t.Fatal(err)
	}
	for _, method := range []string{"transcript.get", "transcription.status", "transcription.start", "transcription.cancel", "transcription.fetch", "episodes.get"} {
		if _, _, err := h(t.Context(), method, raw); control.ErrorCode(err) != control.CodeNotFound {
			t.Fatal(method, err)
		}
	}
}

func transcriptionCall(t *testing.T, s *Service, action, id, code string) any {
	t.Helper()
	raw, _ := json.Marshal(control.EpisodeParams{EpisodeID: id})
	got, ok, err := ControlExtendedHandler(s)(t.Context(), "transcription."+action, raw)
	if !ok || code == "" && err != nil || code != "" && (err == nil || control.ErrorCode(err) != code) {
		t.Fatalf("%s: %v %v", action, got, err)
	}
	checkPublicResult(t, got)
	if err != nil {
		checkPublicResult(t, err)
	}
	return got
}

func TestControlTranscriptionLifecycle(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "A", URL: "https://private.test/secret"}, {Title: "B", URL: "https://private.test/other"}})
	ep, other := eps[0], eps[1]
	if err := s.store.SavePodcastProgress(ep.ID, ep.Media(), 48000, 100000, false); err != nil {
		t.Fatal(err)
	}
	coord := s.ensureEpisodeCoordinator()
	if err := coord.TryAcquire(ep.ID, podcast.OpDownload); err != nil {
		t.Fatal(err)
	}
	transcriptionCall(t, s, "start", ep.ID, control.CodeBusyDownloading)
	coord.Release(ep.ID, podcast.OpDownload)
	transcriptionCall(t, s, "fetch", ep.ID, "feed_transcript_missing")
	s.subtitleCheckFn = func(context.Context, speech.Config) error {
		return fmt.Errorf("%w: permission denied /Users/secret", speech.ErrModel)
	}
	transcriptionCall(t, s, "start", ep.ID, control.CodeNotReady)
	s.subtitleCheckFn = func(context.Context, speech.Config) error { return errors.New("permission denied /Users/secret") }
	transcriptionCall(t, s, "start", ep.ID, control.CodeInternalError)
	checking, proceed, started, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.subtitleCheckFn = func(ctx context.Context, _ speech.Config) error {
		close(checking)
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.subtitleGenerateFn = func(ctx context.Context, p podcast.ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
		if p.Follower.PositionMs() != 0 {
			t.Errorf("followed playback position")
		}
		p.OnProgress(podcast.ProgressiveProgress{CoveredWindows: 2, TotalWindows: 9, CueCount: 5, PositionMs: 30000})
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.subtitleStateHook = func(st PodcastSubtitleState) {
		if st.Status == "cancelled" {
			close(done)
		}
	}
	raw, _ := json.Marshal(control.EpisodeParams{EpisodeID: ep.ID})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan any, 1)
	go func() {
		v, _, err := ControlExtendedHandler(s)(ctx, "transcription.start", raw)
		if err != nil {
			t.Errorf("start: %v", err)
		}
		result <- v
	}()
	await := func(ch chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out")
		}
	}
	await(checking)
	status := func(id string) control.TranscriptionStatus {
		return transcriptionCall(t, s, "status", id, "").(control.TranscriptionStatus)
	}
	if st := status(ep.ID); st.Status != "preparing" {
		t.Fatal(st)
	}
	duplicate := func() {
		if v := transcriptionCall(t, s, "start", ep.ID, "").(control.TranscriptionResult); v.Action != "already_transcribing" || v.Changed {
			t.Fatal(v)
		}
	}
	duplicate()
	transcriptionCall(t, s, "start", other.ID, control.CodeBusyTranscribing)
	transcriptionCall(t, s, "fetch", ep.ID, control.CodeBusyTranscribing)
	transcriptionCall(t, s, "cancel", other.ID, control.CodeBusyTranscribing)
	if st := status(other.ID); !st.BusyElsewhere || st.Status != "idle" {
		t.Fatal(st)
	}
	close(proceed)
	if v := (<-result).(control.TranscriptionResult); !v.Changed || v.Action != "started" {
		t.Fatal(v)
	}
	cancel()
	await(started)
	duplicate()
	if st := status(ep.ID); st.Status != "generating" || st.CoveredWindows != 2 || st.TotalWindows != 9 || st.CueCount != 5 || st.PositionMs != 30000 {
		t.Fatal(st)
	}
	if v := transcriptionCall(t, s, "cancel", ep.ID, "").(control.TranscriptionResult); !v.Changed || v.Action != "cancel_requested" {
		t.Fatal(v)
	}
	await(done)
	if v := transcriptionCall(t, s, "cancel", ep.ID, "").(control.TranscriptionResult); v.Changed || status(ep.ID).Status != "cancelled" {
		t.Fatal(v)
	}
	if after, err := s.store.GetPodcastEpisode(ep.ID); err != nil || after.PositionMs != 48000 || s.currentEpisodeID != "" {
		t.Fatal(after, err)
	}
}

func TestControlProtectsCaptions(t *testing.T) {
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/fail" {
			http.Error(w, "permission denied /Users/secret", 500)
			return
		}
		_, _ = w.Write([]byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\ntext https://private.test/secret /Users/secret\n"))
	}))
	defer remote.Close()
	s, dir, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "A", URL: "https://private.test/secret", Transcripts: []model.PodcastTranscriptRef{{URL: remote.URL + "/secret", Mime: "text/vtt"}}}})
	ep := eps[0]
	s.subtitleCheckFn = func(context.Context, speech.Config) error {
		t.Error("unexpected ASR preflight")
		return errors.New("unexpected")
	}
	base := filepath.Join(dir, "podcasts", "transcripts", fmt.Sprintf("%x", sha256.Sum256([]byte(ep.ID))))
	if err := os.MkdirAll(filepath.Dir(base), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(suffix, source string) {
		b, _ := json.Marshal(map[string]any{"version": 1, "media": ep.Media(), "source": source, "windows": []int{0}, "segments": []model.PodcastTranscriptCue{{StartMs: 1, EndMs: 20, Text: "existing"}}})
		if err := os.WriteFile(base+suffix, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".partial.json", "secret")
	status := func() control.TranscriptionStatus {
		return transcriptionCall(t, s, "status", ep.ID, "").(control.TranscriptionStatus)
	}
	if st := status(); st.TranscriptCoverage != "partial" || st.TranscriptSource != "local-asr" {
		t.Fatal(st)
	}
	if v := transcriptionCall(t, s, "fetch", ep.ID, "").(control.TranscriptionResult); !v.Changed || v.Action != "fetched" {
		t.Fatal(v)
	}
	raw, _ := json.Marshal(control.EpisodeParams{EpisodeID: ep.ID})
	page, _, err := ControlExtendedHandler(s)(t.Context(), "transcript.get", raw)
	if err != nil {
		t.Fatal(err)
	}
	checkPublicResult(t, page)
	for _, src := range []string{"feed", "import", "local-asr"} {
		if src != "feed" {
			write(".json", src)
		}
		if st := status(); st.TranscriptCoverage != "complete" || st.TranscriptSource != src {
			t.Fatal(st)
		}
		before, _ := os.ReadFile(base + ".json")
		for _, action := range []string{"start", "fetch"} {
			if v := transcriptionCall(t, s, action, ep.ID, "").(control.TranscriptionResult); v.Action != "already_complete" || v.Changed {
				t.Fatal(v)
			}
		}
		if _, err := s.startTranscription(t.Context(), ep.ID, 0, true); !errors.Is(err, errAlreadyComplete) {
			t.Fatal(err)
		}
		after, _ := os.ReadFile(base + ".json")
		if string(before) != string(after) {
			t.Fatal("cache overwritten")
		}
	}
	if err := os.WriteFile(base+".json", []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "fetch"} {
		transcriptionCall(t, s, action, ep.ID, "transcript_unreadable")
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	bad, _, episodes := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "B", URL: "https://private.test/secret", Transcripts: []model.PodcastTranscriptRef{{URL: remote.URL + "/fail?token=secret", Mime: "text/srt"}}}})
	transcriptionCall(t, bad, "fetch", episodes[0].ID, "feed_transcript_failed")
}

func TestControlPreflightDeadline(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "A", URL: "https://private.test/secret"}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.subtitleCheckFn = func(job context.Context, _ speech.Config) error {
		cancel()
		select {
		case <-job.Done():
			return job.Err()
		case <-time.After(time.Second):
			t.Fatal("preflight ignored cancellation")
			return nil
		}
	}
	raw, _ := json.Marshal(control.EpisodeParams{EpisodeID: eps[0].ID})
	_, _, err := ControlExtendedHandler(s)(ctx, "transcription.start", raw)
	if control.ErrorCode(err) != control.CodeTimeout || s.isSubtitleActive(eps[0].ID) {
		t.Fatal(err)
	}
	for _, args := range []string{`{}`, `{"episodeId":null}`, `{"episodeId":" "}`, `{"episodeId":"id","force":true}`} {
		for _, action := range []string{"start", "status", "cancel", "fetch"} {
			if _, _, err := ControlExtendedHandler(s)(t.Context(), "transcription."+action, []byte(args)); control.ErrorCode(err) != control.CodeInvalidArgument {
				t.Fatal(action, args, err)
			}
		}
	}
}
