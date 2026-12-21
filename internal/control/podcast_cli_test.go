package control

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPodcastCommands(t *testing.T) {
	tr := newTestTransport(t, "cli.sock")
	srv := NewServer(tr, newFakeBackend(), func(ctx context.Context, method string, p json.RawMessage) (any, bool, error) {
		return map[string]any{"method": method, "params": p}, true, nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	for _, tc := range []struct{ args, want string }{
		{"speech doctor", "speech.doctor"}, {"speech models", "speech.models"}, {"speech models extra", ""}, {"speech install", ""},
		{"transcription start id", "transcription.start"}, {"transcription cancel id", "transcription.cancel"}, {"transcription fetch id", "transcription.fetch"},
		{"transcription start id --force", ""}, {"transcription fetch id extra", ""}, {"transcription cancel", ""},
		{"transcription status id", "transcription.status"}, {"transcription status", ""},
		{"resolve radiodesktop://station/id", "links.resolve"}, {"resolve", ""}, {"resolve link extra", ""},
		{"capabilities", "appVersion"}, {"feeds list news --limit 2", "feeds.list"}, {"feeds get show", "feedId"},
		{"episodes search test --feed-id f --view history --downloaded-only --status played", "episodes.query"},
		{"episodes search test", "episodes.search"}, {"episodes get id", "episodes.get"},
		{"episodes play a --session-id 5 --if-idle --start-at-ms 0", `"startAtMs":0`},
		{"podcasts search --country=US test --limit 3", "podcasts.search"}, {"podcasts preview opaque", "candidateId"},
		{"podcasts subscribe token", "previewId"}, {"transcripts search hello --episode-id a --episode-id b --scope recent --max-episodes 9", `"episodeIds":["a","b"]`},
		{"episodes play a --from-start --start-at-ms 20", ""}, {"episodes search --view unknown", ""}, {"podcasts preview --url https://private.test", ""}, {"transcripts search", ""}, {"episodes get", ""},
	} {
		var buf bytes.Buffer
		code := RunCLI(append(strings.Fields(tc.args), "--json"), CLIOptions{Transport: tr, Stdout: &buf, Stderr: &buf})
		if !json.Valid(buf.Bytes()) || strings.Contains(buf.String(), "private.test") || tc.want == "" && code != 2 || tc.want != "" && (code != 0 || !strings.Contains(buf.String(), tc.want)) {
			t.Fatalf("%s: %d %s", tc.args, code, buf.String())
		}
	}
}

func TestControlResponseBudgetAndCancellation(t *testing.T) {
	tr := newTestTransport(t, "budget.sock")
	srv := NewServer(tr, newFakeBackend(), func(ctx context.Context, method string, p json.RawMessage) (any, bool, error) {
		if method == "podcasts.preview" {
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
			return nil, true, nil
		}
		return strings.Repeat("x", MaxMessageBytes/2), true, nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	client := NewClient(tr)
	if _, err := client.Call(t.Context(), "feeds.list", nil, nil); ErrorCode(err) != CodeResponseTooLarge {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := client.Call(ctx, "podcasts.preview", nil, nil); ErrorCode(err) != CodeTimeout {
		t.Fatal(err)
	}
}

func TestSettingsPatchFlagForms(t *testing.T) {
	for _, prefix := range [][]string{{"settings", "update"}, {"feeds", "settings", "update", "id"}} {
		patch := `{"appearance":"dark"}`
		if prefix[0] == "feeds" {
			patch = `{"speed":1.5}`
		}
		for _, suffix := range [][]string{{"--patch", patch}, {"--patch=" + patch}} {
			if _, _, err := parsePodcastArgs(append(prefix, suffix...)); err != nil {
				t.Fatal(prefix, suffix, err)
			}
		}
		for _, suffix := range [][]string{{"--patch="}, {"--patch=" + patch, "--patch", patch}, {"--patch=" + patch, "--patch=" + patch}} {
			if _, _, err := parsePodcastArgs(append(prefix, suffix...)); err == nil {
				t.Fatal(prefix, suffix)
			}
		}
	}
}
