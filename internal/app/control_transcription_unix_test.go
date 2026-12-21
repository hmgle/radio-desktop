//go:build unix

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/speech"
)

// Exercise the same running desktop through both clients. Only the publisher
// is simulated, so this also verifies the cache handoff between requests.
func TestShareLinkToTranscriptOverIPC(t *testing.T) {
	var requests atomic.Int32
	publisher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "WEBVTT\n\n00:00.000 --> 00:03.000\nA short quote /Users/secret https://private.test/secret\n")
	}))
	defer publisher.Close()
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{
		Title: "Interview", GUID: "episode-secret", URL: "https://audio.example.org/secret",
		Transcripts: []model.PodcastTranscriptRef{{URL: publisher.URL + "/secret", Mime: "text/vtt"}},
	}})
	s.subtitleCheckFn = func(context.Context, speech.Config) error {
		t.Error("unexpected ASR preflight")
		return speech.ErrModel
	}
	tr := serveTestDesktop(t, s)
	cli := func(want string, args ...string) {
		t.Helper()
		var buf bytes.Buffer
		code := control.RunCLI(append(args, "--json"), control.CLIOptions{Transport: tr, Stdout: &buf, Stderr: &buf})
		if code != 0 || !json.Valid(buf.Bytes()) || !strings.Contains(buf.String(), want) {
			t.Fatalf("%v: %d %s", args, code, buf.String())
		}
		checkPublicResult(t, json.RawMessage(buf.Bytes()))
	}
	id := eps[0].ID
	cli(id, "resolve", "radiodesktop://podcast/episode?feed=https%3A%2F%2Fexample.test%2Ffeed.xml&guid=episode-secret&t=1")
	cli(`"hasFeedTranscript":true`, "episodes", "get", id)
	cli(`"coverage":"none"`, "transcript", id)
	cli(`"items":`, "speech", "models")
	mcp := func(name, want string, flags ...string) {
		t.Helper()
		var out bytes.Buffer
		req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{"episodeId":"` + id + `"}}}` + "\n"
		code := control.RunMCP(flags, control.MCPOptions{Transport: tr, Stdin: strings.NewReader(req), Stdout: &out, Stderr: &out})
		if code != 0 || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), want) {
			t.Fatalf("%s: %d %s", name, code, out.String())
		}
		checkPublicResult(t, json.RawMessage(out.Bytes()))
	}
	mcp("fetch_feed_transcript", control.CodePermissionDenied)
	if requests.Load() != 0 {
		t.Fatal("unapproved network access")
	}
	mcp("fetch_feed_transcript", `"action":"fetched"`, "--allow-transcription")
	cli(`"transcriptSource":"feed"`, "transcription", "status", id)
	cli(`"action":"already_complete"`, "transcription", "start", id)
	mcp("get_transcript", "A short quote")
	if requests.Load() != 1 {
		t.Fatal(requests.Load())
	}
}

func serveTestDesktop(t *testing.T, s *Service) control.Transport {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "rdc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	tr, err := control.NewUnixTransport(filepath.Join(dir, "test.sock"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	server := control.NewServer(tr, ControlBackend(s), ControlExtendedHandler(s))
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	return tr
}
