//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
)

func TestMaintenanceClientsOverIPC(t *testing.T) {
	s := agentService(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) }))
	defer srv.Close()
	sub := func(path string) string {
		f, err := s.store.SubscribePodcast(model.PodcastPreview{
			Feed:     model.PodcastFeed{Title: "Show", URL: srv.URL + path + "?secret"},
			Episodes: []model.PodcastEpisode{{GUID: path, URL: srv.URL + path + ".mp3", Title: "Episode", DurationMs: 60000}},
		}, "")
		if err != nil {
			t.Fatal(err)
		}
		return f.ID
	}
	f, other := sub("/a"), sub("/b")
	page, err := s.PodcastLibrary(t.Context(), model.PodcastLibraryQuery{View: "all", FeedID: f, Limit: 1})
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	ep := page.Items[0]
	if _, err := s.PodcastAddBookmark(ep.ID, 1000, "note"); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SavePodcastProgress(ep.ID, ep.Media(), 2000, 60000, false); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "retained.audio")
	if err := os.WriteFile(file, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SavePodcastDownload(model.PodcastDownload{EpisodeID: ep.ID, State: model.DownloadComplete, Path: file, URL: ep.URL, Media: ep.Media()}); err != nil {
		t.Fatal(err)
	}
	tr := serveTestDesktop(t, s)
	check := func(out, want string) {
		t.Helper()
		if !json.Valid([]byte(out)) || !strings.Contains(out, want) || strings.Contains(out, "secret") || strings.Contains(out, file) {
			t.Fatal(want, out)
		}
	}
	cli := func(want string, args ...string) {
		t.Helper()
		var buf bytes.Buffer
		if code := control.RunCLI(append(args, "--json"), control.CLIOptions{Transport: tr, Stdout: &buf, Stderr: &buf}); code != 0 {
			t.Fatal(args, code, buf.String())
		}
		check(buf.String(), want)
	}
	type obj = map[string]any
	mcp := func(want, name string, args obj) {
		t.Helper()
		var in, out bytes.Buffer
		if err := json.NewEncoder(&in).Encode(obj{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": obj{"name": name, "arguments": args}}); err != nil {
			t.Fatal(err)
		}
		if code := control.RunMCP(nil, control.MCPOptions{Transport: tr, Stdin: &in, Stdout: &out, Stderr: &out}); code != 0 || !strings.Contains(out.String(), `"isError":false`) {
			t.Fatal(name, code, out.String())
		}
		check(out.String(), want)
	}
	cli(`"total":2`, "feeds", "refresh")
	mcp(`"ok":true`, "refresh_feeds", obj{"feedId": f})
	cli(`"skipIntro":12`, "feeds", "settings", "update", f, "--patch", `{"skipIntro":12}`)
	mcp(`"skipIntro":12`, "get_feed_settings", obj{"feedId": f})
	mcp(`"speed":2`, "update_feed_settings", obj{"feedId": f, "patch": obj{"speed": 2}})
	cli(`"speed":2`, "feeds", "settings", "get", f)
	cli(`"restartRequired":true`, "settings", "update", "--patch", `{"proxyMode":"direct"}`)
	mcp(`"proxyMode":"direct"`, "get_settings", obj{})
	mcp(`"changedFields":["subtitleUvPath"]`, "update_settings", obj{"patch": obj{"subtitleUvPath": "/custom/uv"}})
	cli(`"subtitleUvPath":"/custom/uv"`, "settings", "get")
	cli(`"changed":true`, "feeds", "unsubscribe", f)
	mcp(`"subscribed":false`, "unsubscribe_feed", obj{"feedId": other})
	cli(`"total":0`, "feeds", "list")
	cli(`"note":"note"`, "bookmarks", "list", ep.ID)
	if kept, err := s.PodcastGetEpisode(ep.ID); err != nil || kept.PositionMs != 2000 {
		t.Fatal(kept, err)
	}
	cli(`"completed":1`, "downloads", "stats")
	mcp(`"completedBytes":4`, "get_download_stats", obj{})
	mcp(`"changed":true`, "download_remove", obj{"episodeId": ep.ID})
	cli(`"changed":false`, "downloads", "remove", ep.ID)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
