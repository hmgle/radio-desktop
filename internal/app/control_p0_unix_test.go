//go:build unix

package app

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
)

func TestP0CapabilitiesOverIPC(t *testing.T) {
	s, _, eps := setupPodcastTestService(t, []model.PodcastEpisode{
		{GUID: "g1", Title: "Ep One", URL: "https://example.org/p0-1.mp3", DurationMs: 120_000},
		{GUID: "g2", Title: "Ep Two", URL: "https://example.org/p0-2.mp3", DurationMs: 180_000},
	})
	ep1, ep2 := eps[0], eps[1]
	if err := s.PodcastQueueAdd(ep1.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PodcastQueueAdd(ep2.ID); err != nil {
		t.Fatal(err)
	}

	// Simulate mounted frontend for volume/mute/queue.clear.
	curVol := 80
	curMuted := false
	s.mu.Lock()
	s.currentEpisodeID = ep1.ID
	s.sessionID = 21
	s.playbackState = "playing"
	s.mu.Unlock()
	s.ensureControl().dispatchFn = func(req ControlFrontendRequest) error {
		go func() {
			switch req.Method {
			case "playback.volume":
				curVol = *req.Volume
				curMuted = curVol == 0
			case "playback.mute":
				curMuted = *req.Muted
				if !curMuted && curVol == 0 {
					curVol = 80
				}
			case "queue.clear":
				_ = s.PodcastQueueClear()
			}
			v, m := curVol, curMuted
			st := s.backendStatusSnapshot()
			st.Source = "frontend"
			st.Volume = &v
			st.Muted = &m
			s.RespondControlRequest(ControlFrontendResponse{
				RequestID: req.RequestID,
				OK:        true,
				Accepted:  true,
				Status:    &st,
			})
		}()
		return nil
	}
	s.SetControlFrontendReady(true)

	tr := serveTestDesktop(t, s)
	cli := func(args ...string) string {
		t.Helper()
		var buf bytes.Buffer
		code := control.RunCLI(append([]string{"--json"}, args...), control.CLIOptions{Transport: tr, Stdout: &buf, Stderr: &buf})
		if code != 0 || !json.Valid(buf.Bytes()) {
			t.Fatalf("cli %v failed: code=%d out=%s", args, code, buf.String())
		}
		return buf.String()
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
			t.Fatalf("mcp %s failed: code=%d want=%q out=%s", name, code, want, out.String())
		}
	}

	// Capabilities include all P0 additions.
	mcp("get_capabilities", args{}, `"episodes.save"`)
	mcp("get_capabilities", args{}, `"queue.clear"`)
	mcp("get_capabilities", args{}, `"sleep"`)
	mcp("get_capabilities", args{}, `"playback.volume"`)
	mcp("get_capabilities", args{}, `"playback.mute"`)

	// Save / unsave alternating CLI and MCP.
	if out := cli("episodes", "save", ep1.ID); !strings.Contains(out, `"saved":true`) || !strings.Contains(out, `"changed":true`) {
		t.Fatal(out)
	}
	mcp("save_episode", args{"episodeId": ep1.ID, "saved": true}, `"changed":false`)
	mcp("save_episode", args{"episodeId": ep1.ID, "saved": false}, `"saved":false`)

	// Mark played / unplayed & dismiss inbox.
	if out := cli("episodes", "mark", "--played", ep1.ID, ep2.ID); !strings.Contains(out, `"updated":2`) {
		t.Fatal(out)
	}
	mcp("mark_episodes", args{"episodeIds": []string{ep1.ID}, "played": false}, `"updated":1`)
	mcp("dismiss_inbox", args{"episodeIds": []string{ep1.ID, "missing-ep"}}, `"missingIds":["missing-ep"]`)
	if out := cli("episodes", "dismiss-inbox", ep2.ID); !strings.Contains(out, `"requested":1`) {
		t.Fatal(out)
	}

	// Queue clear executes directly in SQLite (no frontend dispatch).
	mcp("queue_clear", args{}, `"cleared":2`)
	if out := cli("queue", "clear"); !strings.Contains(out, `"cleared":0`) {
		t.Fatal(out)
	}

	// Sleep timer countdown, end-of-episode, and cancel.
	if out := cli("sleep", "set", "--minutes", "25"); !strings.Contains(out, `"mode":"timer"`) {
		t.Fatal(out)
	}
	mcp("get_sleep_timer", args{}, `"mode":"timer"`)
	mcp("set_sleep_timer", args{"endOfEpisode": true, "expectedSessionId": 21}, `"mode":"end"`)
	if out := cli("sleep", "cancel"); !strings.Contains(out, `"action":"canceled"`) {
		t.Fatal(out)
	}
	mcp("cancel_sleep_timer", args{}, `"action":"already_off"`)

	// Volume & mute round-trip via CLI and MCP reflected in status.
	if out := cli("volume", "35"); !strings.Contains(out, `"volume":35`) || !strings.Contains(out, `"muted":false`) {
		t.Fatal(out)
	}
	mcp("set_muted", args{"muted": true}, `"muted":true`)
	mcp("get_playback", args{}, `"volume":35`)
	if out := cli("unmute"); !strings.Contains(out, `"muted":false`) {
		t.Fatal(out)
	}
	mcp("set_volume", args{"volume": 60}, `"volume":60`)
}
