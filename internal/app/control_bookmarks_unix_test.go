//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
)

func TestBookmarkClientsOverIPC(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{{Title: "Episode", URL: "https://example.org/secret"}})
	ep := eps[0]
	if err := s.store.SavePodcastProgress(ep.ID, ep.Media(), 48000, 100000, false); err != nil {
		t.Fatal(err)
	}
	if err := s.store.UnsubscribePodcast(ep.FeedID); err != nil {
		t.Fatal(err)
	}
	checkWire := func(raw []byte) {
		t.Helper()
		for _, field := range []string{"https://example.org/secret", "noteRedacted", "noteTruncated", "[redacted]"} {
			if bytes.Contains(raw, []byte(field)) {
				t.Fatal("unexpected field", field)
			}
		}
	}
	s.mu.Lock()
	s.currentEpisodeID, s.sessionID, s.playbackState = ep.ID, 12, "playing"
	s.mu.Unlock()
	s.ensureControl().dispatchFn = func(ControlFrontendRequest) error {
		t.Error("unexpected frontend command")
		return errors.New("unexpected command")
	}
	s.SetControlFrontendReady(true)
	before := s.backendStatusSnapshot()
	tr := serveTestDesktop(t, s)
	cli := func(args ...string) json.RawMessage {
		t.Helper()
		var buf bytes.Buffer
		code := control.RunCLI(append([]string{"--json", "bookmarks"}, args...), control.CLIOptions{Transport: tr, Stdout: &buf, Stderr: &buf})
		if code != 0 || !json.Valid(buf.Bytes()) {
			t.Fatal(code, buf.String())
		}
		raw := json.RawMessage(buf.Bytes())
		checkWire(raw)
		return raw
	}
	type args = map[string]any
	mcp := func(name string, params args, want string) {
		t.Helper()
		var in, out bytes.Buffer
		if err := json.NewEncoder(&in).Encode(args{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": args{"name": name, "arguments": params}}); err != nil {
			t.Fatal(err)
		}
		code := control.RunMCP(nil, control.MCPOptions{Transport: tr, Stdin: &in, Stdout: &out, Stderr: &out})
		if code != 0 || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), want) {
			t.Fatal(name, code, out.String())
		}
		checkWire(out.Bytes())
	}
	mcp("get_capabilities", args{}, `"bookmarks.delete"`)
	list := args{"episodeId": ep.ID}
	add := args{"episodeId": ep.ID, "positionMs": 60000, "note": "--json"}
	mcp("list_bookmarks", list, `"total":0`)
	var result control.BookmarkResult
	if err := json.Unmarshal(cli("add", ep.ID, "--at", "1:00", "--note", "--json"), &result); err != nil || !result.Changed || result.Bookmark == nil {
		t.Fatal(result, err)
	}
	id := result.Bookmark.ID
	mcp("list_bookmarks", list, `"note":"--json"`)
	mcp("add_bookmark", add, `"action":"already_exists"`)
	note := "重点 https://notes.example/one /Users/me/notes " + strings.Repeat("字", 600)
	edit := args{"bookmarkId": id, "note": note}
	mcp("edit_bookmark", edit, note)
	mcp("list_bookmarks", list, note)
	if raw := cli("list", ep.ID); !bytes.Contains(raw, []byte(note)) {
		t.Fatal(string(raw))
	}
	cli("edit", id, "--note", "")
	mcp("list_bookmarks", list, `"note":""`)
	mcp("delete_bookmark", args{"bookmarkId": id}, `"action":"deleted"`)
	mcp("add_bookmark", add, `"action":"added"`)
	var page control.BookmarkPage
	if err := json.Unmarshal(cli("list", ep.ID), &page); err != nil || len(page.Items) != 1 {
		t.Fatal(err, page)
	}
	cli("delete", page.Items[0].ID)
	mcp("list_bookmarks", list, `"total":0`)
	after := s.backendStatusSnapshot()
	before.SampledAt = after.SampledAt
	saved, err := s.store.GetPodcastEpisode(ep.ID)
	if err != nil || saved.PositionMs != 48000 || !reflect.DeepEqual(before, after) {
		t.Fatal(err, saved.PositionMs, before, after)
	}
}
