package control

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func runMCPExchange(t *testing.T, tr Transport, args []string, requests []string) []jsonRPCResponse {
	t.Helper()
	var stdout, stderr bytes.Buffer
	stdin := strings.NewReader(strings.Join(requests, "\n") + "\n")
	code := RunMCP(args, MCPOptions{
		Transport: tr,
		Stdin:     stdin,
		Stdout:    &stdout,
		Stderr:    &stderr,
	})
	if code != 0 {
		t.Fatalf("RunMCP exited %d, stderr=%s", code, stderr.String())
	}
	var out []jsonRPCResponse
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var resp jsonRPCResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("invalid JSON-RPC line %q: %v", line, err)
		}
		out = append(out, resp)
	}
	return out
}

func TestMCPPermissionsNoToggleAndReconnect(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "mcp.sock")
	tr, err := NewUnixTransport(sock, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	fb := newFakeBackend()
	srv := NewServer(tr, fb, nil)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// 1. Default read-only mode: exposes only read-only tools, denies playback & writes.
	resps := runMCPExchange(t, tr, nil, []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_playback","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"pause","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"add_favorite","arguments":{"stationUuid":"u1"}}}`,
	})
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses (notification skipped), got %d", len(resps))
	}

	rawTools, _ := json.Marshal(resps[1].Result)
	if strings.Contains(string(rawTools), `"toggle"`) || strings.Contains(string(rawTools), `"pause"`) || strings.Contains(string(rawTools), `"add_favorite"`) {
		t.Fatalf("read-only tools/list leaked mutating tool: %s", string(rawTools))
	}
	if !strings.Contains(string(rawTools), `"get_playback"`) || !strings.Contains(string(rawTools), `"get_transcript"`) {
		t.Fatalf("read-only tools/list missing expected tools: %s", string(rawTools))
	}

	// get_playback succeeded.
	rawStatus, _ := json.Marshal(resps[2].Result)
	if strings.Contains(string(rawStatus), `"isError":true`) || !strings.Contains(string(rawStatus), `"Episode One"`) {
		t.Fatalf("unexpected get_playback result: %s", string(rawStatus))
	}

	// pause & add_favorite denied with permission_denied.
	for _, idx := range []int{3, 4} {
		raw, _ := json.Marshal(resps[idx].Result)
		if !strings.Contains(string(raw), `"isError":true`) || !strings.Contains(string(raw), CodePermissionDenied) {
			t.Fatalf("resp[%d] expected permission_denied, got %s", idx, string(raw))
		}
	}

	// 2. --allow-playback exposes explicit play/pause/stop/seek_relative, still NO toggle.
	resps = runMCPExchange(t, tr, []string{"--allow-playback"}, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"seek_relative","arguments":{"deltaMs":-15000,"sessionId":42}}}`,
	})
	rawTools, _ = json.Marshal(resps[0].Result)
	if strings.Contains(string(rawTools), `"toggle"`) {
		t.Fatalf("MCP must never expose toggle: %s", string(rawTools))
	}
	if !strings.Contains(string(rawTools), `"seek_relative"`) || !strings.Contains(string(rawTools), `"pause"`) {
		t.Fatalf("missing playback tools: %s", string(rawTools))
	}
	rawSeek, _ := json.Marshal(resps[1].Result)
	if strings.Contains(string(rawSeek), `"isError":true`) || !strings.Contains(string(rawSeek), `"positionMs":45000`) {
		t.Fatalf("seek_relative failed: %s", string(rawSeek))
	}

	// 3. App stops -> returns isError:true not_running without crashing; restarts -> reconnects cleanly.
	srv.Close()
	respsDown := runMCPExchange(t, tr, nil, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_playback","arguments":{}}}`,
	})
	rawDown, _ := json.Marshal(respsDown[0].Result)
	if !strings.Contains(string(rawDown), `"isError":true`) || !strings.Contains(string(rawDown), CodeNotRunning) {
		t.Fatalf("expected not_running tool error while app stopped, got %s", string(rawDown))
	}

	srv2 := NewServer(tr, newFakeBackend(), nil)
	if err := srv2.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	respsUp := runMCPExchange(t, tr, nil, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_playback","arguments":{}}}`,
	})
	rawUp, _ := json.Marshal(respsUp[0].Result)
	if strings.Contains(string(rawUp), `"isError":true`) || !strings.Contains(string(rawUp), `"Episode One"`) {
		t.Fatalf("expected clean reconnect after restart, got %s", string(rawUp))
	}
}
