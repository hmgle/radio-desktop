package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
)

func TestSearchTranscriptCoverage(t *testing.T) {
	s := agentService(t)
	f, err := s.store.SubscribePodcast(model.PodcastPreview{Feed: model.PodcastFeed{Title: "show", URL: "https://example.org/rss"}, Episodes: []model.PodcastEpisode{{Title: "A", URL: "https://example.org/1"}, {Title: "B", URL: "https://example.org/2"}, {Title: "C", URL: "https://example.org/3"}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.store.QuerySubscribedEpisodes(t.Context(), model.PodcastLibraryQuery{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ep := page.Items[0]
	path := filepath.Join(t.TempDir(), "cue.vtt")
	cue := "https://private.example/secret " + strings.Repeat("İ界", 500) + " Hello world " + strings.Repeat("好", 400)
	if err := os.WriteFile(path, []byte("WEBVTT\n\n00:00.000 --> 00:01.000\n"+cue+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := podcast.ImportTranscript(s.dataDir, ep.PodcastEpisode, path); err != nil {
		t.Fatal(err)
	}
	partial := page.Items[1]
	b, _ := json.Marshal(map[string]any{"version": 3, "media": partial.Media(), "windows": []int{0}, "segments": []model.PodcastTranscriptCue{{StartMs: 10, EndMs: 30, Text: "HELLO"}}})
	path = filepath.Join(s.dataDir, "podcasts", "transcripts", fmt.Sprintf("%x.partial.json", sha256.Sum256([]byte(partial.ID))))
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	p := control.TranscriptSearchParams{FeedID: f.ID, SearchParams: control.SearchParams{Query: "hello", Limit: 1}}
	out, err := s.searchTranscripts(t.Context(), p)
	if err != nil || out.ScannedEpisodes != 3 || out.PartialEpisodes != 1 || out.UncachedEpisodes != 1 || out.MatchedEpisodes != 2 || out.Total != 2 || !out.HasMore || out.Items[0].Source != "import" {
		t.Fatal(out, err)
	}
	if text := out.Items[0].Text; !strings.Contains(text, "Hello world") || !utf8.ValidString(text) || len(text) > 768 || strings.Contains(text, "secret") {
		t.Errorf("unexpected excerpt: %.80s", text)
	}
	hidden := p
	hidden.Query = "secret"
	if got, err := s.searchTranscripts(t.Context(), hidden); err != nil || got.Total != 0 {
		t.Errorf("redacted text was searchable: total=%d err=%v", got.Total, err)
	}
	p.MaxEpisodes = 1
	if out, err = s.searchTranscripts(t.Context(), p); err != nil || !out.Truncated || out.Total != 1 {
		t.Fatal(out, err)
	}
	p.Scope = "queue"
	if err := s.store.PodcastQueueAdd(partial.ID); err != nil {
		t.Fatal(err)
	}
	if out, err = s.searchTranscripts(t.Context(), p); err != nil || out.PartialEpisodes != 1 || out.Items[0].Source != "local-asr" {
		t.Fatal(out, err)
	}
	p.EpisodeIDs = []string{ep.ID}
	if out, err = s.searchTranscripts(t.Context(), p); err != nil || out.ScannedEpisodes != 0 {
		t.Fatal(out, err)
	}
}
