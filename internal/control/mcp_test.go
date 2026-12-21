package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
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
	tr := newTestTransport(t, "mcp.sock")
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

func TestMCPDownloadPermissionIsolation(t *testing.T) {
	tr := newTestTransport(t, "mcp-dl.sock")
	ext := func(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
		switch method {
		case "downloads.list":
			return DownloadPage{Items: []DownloadSummary{}, Total: 0, Offset: 0, Limit: 50}, true, nil
		case "downloads.status":
			return DownloadSummary{EpisodeID: "ep-17", State: "none", OfflineAvailable: false}, true, nil
		case "downloads.enqueue":
			return DownloadMutationResult{
				EpisodeID: "ep-17",
				Action:    "enqueued",
				Changed:   true,
				Download:  DownloadSummary{EpisodeID: "ep-17", State: "queued"},
			}, true, nil
		case "downloads.pause":
			return DownloadMutationResult{
				EpisodeID: "ep-17",
				Action:    "paused",
				Changed:   true,
				Download:  DownloadSummary{EpisodeID: "ep-17", State: "paused"},
			}, true, nil
		case "downloads.cancel":
			return DownloadMutationResult{
				EpisodeID: "ep-17",
				Action:    "cancelled",
				Changed:   true,
				Download:  DownloadSummary{EpisodeID: "ep-17", State: "cancelled"},
			}, true, nil
		default:
			return nil, false, nil
		}
	}
	srv := NewServer(tr, newFakeBackend(), ext)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// 1. Default read-only mode: exposes list_downloads + get_download, hides & rejects download mutations.
	resps := runMCPExchange(t, tr, nil, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_downloads","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_download","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"download_enqueue","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"download_pause","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"download_cancel","arguments":{"episodeId":"ep-17"}}}`,
	})
	rawTools, _ := json.Marshal(resps[0].Result)
	for _, want := range []string{`"list_downloads"`, `"get_download"`} {
		if !strings.Contains(string(rawTools), want) {
			t.Fatalf("read-only tools/list missing %s: %s", want, string(rawTools))
		}
	}
	for _, hidden := range []string{`"download_enqueue"`, `"download_pause"`, `"download_cancel"`, `"download_remove"`} {
		if strings.Contains(string(rawTools), hidden) {
			t.Fatalf("read-only tools/list leaked %s: %s", hidden, string(rawTools))
		}
	}
	for _, idx := range []int{1, 2} {
		raw, _ := json.Marshal(resps[idx].Result)
		if strings.Contains(string(raw), `"isError":true`) {
			t.Fatalf("read-only download query[%d] failed: %s", idx, string(raw))
		}
	}
	for _, idx := range []int{3, 4, 5} {
		raw, _ := json.Marshal(resps[idx].Result)
		if !strings.Contains(string(raw), `"isError":true`) || !strings.Contains(string(raw), CodePermissionDenied) || !strings.Contains(string(raw), "--allow-downloads") {
			t.Fatalf("default mode mutation[%d] must require --allow-downloads, got %s", idx, string(raw))
		}
	}

	// 2. --allow-library-writes MUST NOT unlock download mutations (strict separation).
	resps = runMCPExchange(t, tr, []string{"--allow-library-writes"}, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"download_enqueue","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"download_pause","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"download_cancel","arguments":{"episodeId":"ep-17"}}}`,
	})
	rawTools, _ = json.Marshal(resps[0].Result)
	if !strings.Contains(string(rawTools), `"queue_add"`) {
		t.Fatalf("--allow-library-writes missing queue_add: %s", string(rawTools))
	}
	for _, hidden := range []string{`"download_enqueue"`, `"download_pause"`, `"download_cancel"`} {
		if strings.Contains(string(rawTools), hidden) {
			t.Fatalf("--allow-library-writes must not expose %s: %s", hidden, string(rawTools))
		}
	}
	for _, idx := range []int{1, 2, 3} {
		raw, _ := json.Marshal(resps[idx].Result)
		if !strings.Contains(string(raw), `"isError":true`) || !strings.Contains(string(raw), CodePermissionDenied) || !strings.Contains(string(raw), "--allow-downloads") {
			t.Fatalf("--allow-library-writes must deny download mutation[%d] with --allow-downloads, got %s", idx, string(raw))
		}
	}

	// 3. --allow-downloads ONLY unlocks download_enqueue/pause/cancel (not library writes, not playback, no remove).
	resps = runMCPExchange(t, tr, []string{"--allow-downloads"}, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"download_enqueue","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"download_pause","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"download_cancel","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"queue_add","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"pause","arguments":{}}}`,
	})
	rawTools, _ = json.Marshal(resps[0].Result)
	for _, want := range []string{`"download_enqueue"`, `"download_pause"`, `"download_cancel"`} {
		if !strings.Contains(string(rawTools), want) {
			t.Fatalf("--allow-downloads missing %s: %s", want, string(rawTools))
		}
	}
	for _, hidden := range []string{`"queue_add"`, `"add_favorite"`, `"play"`, `"download_remove"`} {
		if strings.Contains(string(rawTools), hidden) {
			t.Fatalf("--allow-downloads leaked %s: %s", hidden, string(rawTools))
		}
	}
	for _, idx := range []int{1, 2, 3} {
		raw, _ := json.Marshal(resps[idx].Result)
		if strings.Contains(string(raw), `"isError":true`) {
			t.Fatalf("--allow-downloads call[%d] failed: %s", idx, string(raw))
		}
	}
	for _, idx := range []int{4, 5} {
		raw, _ := json.Marshal(resps[idx].Result)
		if !strings.Contains(string(raw), `"isError":true`) || !strings.Contains(string(raw), CodePermissionDenied) {
			t.Fatalf("--allow-downloads must deny non-download mutation[%d], got %s", idx, string(raw))
		}
	}
}

func TestCapabilitiesAndMethodBudgets(t *testing.T) {
	for method, seconds := range map[string]time.Duration{
		"transcription.start": 90, "transcription.fetch": 90, "transcription.cancel": 5, "transcription.status": 5, "speech.doctor": 90, "status": 5, "transcript.search": 20, "podcasts.search": 30,
		"podcasts.preview": 65, "podcasts.subscribe": 65,
	} {
		want := seconds * time.Second
		if got := methodTimeout(method); got != want {
			t.Errorf("%s server timeout = %v, want %v", method, got, want)
		}
		if got := clientTimeout(method); got != want+2*time.Second {
			t.Errorf("%s client timeout = %v, want %v", method, got, want+2*time.Second)
		}
	}
	tr := newTestTransport(t, "caps.sock")
	srv := NewServer(tr, newFakeBackend(), nil)
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	out := runMCPExchange(t, tr, []string{"--allow-playback"}, []string{`{"id":1,"method":"tools/call","params":{"name":"get_capabilities"}}`})
	b, _ := json.Marshal(out[0].Result)
	for _, want := range []string{`"permissions":`, `"playback":true`, `"discovery":false`, `"subscriptions":false`, `"capabilities":[`, `"protocolVersion":1`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
}

func TestFilteredSearchRejectsOldDesktop(t *testing.T) {
	tr := newTestTransport(t, "old.sock")
	srv := NewServer(tr, newFakeBackend(), func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
		return []string{"unfiltered"}, method == "episodes.search", nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	out := runMCPExchange(t, tr, nil, []string{`{"id":1,"method":"tools/call","params":{"name":"search_episodes","arguments":{"feedId":"f"}}}`})
	b, _ := json.Marshal(out[0].Result)
	if !strings.Contains(string(b), "unsupported") || strings.Contains(string(b), "unfiltered") {
		t.Fatal(string(b))
	}
}

func TestDiscoveryPermissionsAndResponsivePlayback(t *testing.T) {
	for _, mode := range []string{"discovery", "subscriptions", "write", "download", "readonly"} {
		m := mcpServer{allowDiscovery: mode == "discovery", allowSubscriptions: mode == "subscriptions", allowLibraryWrites: mode == "write", allowDownloads: mode == "download"}
		for _, name := range []string{"search_podcasts", "preview_podcast", "subscribe_podcast"} {
			tool, _ := m.findTool(name)
			if m.isTierPermitted(tool.Tier) != (tool.Tier == mode) {
				t.Fatal(mode, name)
			}
			if mode != tool.Tier {
				b, _ := json.Marshal(m.invokeTool(t.Context(), name, nil))
				if !strings.Contains(string(b), CodePermissionDenied) {
					t.Fatal(string(b))
				}
			}
		}
	}
	testSlowTool(t, "--allow-discovery", "search_podcasts", "podcasts.search", `{"query":"story"}`)
	testSlowTool(t, "--allow-discovery", "preview_podcast", "podcasts.preview", `{"candidateId":"id"}`)
	testSlowTool(t, "--allow-subscriptions", "subscribe_podcast", "podcasts.subscribe", `{"previewId":"id"}`)
	testSlowTool(t, "--allow-playback", "search_transcripts", "transcript.search", `{"query":"story"}`)
}

func testSlowTool(t *testing.T, flag, name, methodName, args string) {
	t.Helper()
	tr := newTestTransport(t, "slow.sock")
	started, release := make(chan struct{}), make(chan struct{})
	srv := NewServer(tr, newFakeBackend(), func(ctx context.Context, method string, _ json.RawMessage) (any, bool, error) {
		deadline, _ := ctx.Deadline()
		if method != methodName || time.Until(deadline) < methodTimeout(methodName)-time.Second {
			t.Error("wrong deadline or method", method)
		}
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return "done", true, nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	in, send := io.Pipe()
	recv, out := io.Pipe()
	defer send.Close()
	defer recv.Close()
	done := make(chan int, 1)
	go func() {
		done <- RunMCP([]string{flag}, MCPOptions{Transport: tr, Stdin: in, Stdout: out})
	}()
	io.WriteString(send, `{"id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`+"\n")
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal(name, "not started")
	}
	go func() {
		io.WriteString(send, `{"id":2,"method":"tools/call","params":{"name":"get_playback"}}`+"\n")
		send.Close()
	}()
	timer := time.AfterFunc(2*time.Second, func() { close(release) })
	dec := json.NewDecoder(recv)
	var resp jsonRPCResponse
	if err := dec.Decode(&resp); err != nil || string(resp.ID) != "2" {
		t.Fatal(err, string(resp.ID))
	}
	if timer.Stop() {
		close(release)
	}
	if err := dec.Decode(&resp); err != nil || string(resp.ID) != "1" {
		t.Fatal(err, string(resp.ID))
	}
	if code := <-done; code != 0 {
		t.Fatal(code)
	}
}

func TestResolveLinkTool(t *testing.T) {
	tr := newTestTransport(t, "link.sock")
	srv := NewServer(tr, newFakeBackend(), func(_ context.Context, method string, raw json.RawMessage) (any, bool, error) {
		if method != "links.resolve" || string(raw) != `{"link":"radiodesktop://station/example"}` {
			t.Errorf("%s %s", method, raw)
		}
		return LinkMatch{Kind: "station"}, true, nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	resps := runMCPExchange(t, tr, nil, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"resolve_link","arguments":{"link":"radiodesktop://station/example"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"resolve_link","arguments":{"url":"secret"}}}`,
	})
	for i, want := range []string{`"matched":false`, CodeInvalidArgument} {
		raw, _ := json.Marshal(resps[i].Result)
		if !strings.Contains(string(raw), want) || strings.Contains(string(raw), "secret") {
			t.Fatal(string(raw))
		}
	}
}

func TestMCPSpeechQueries(t *testing.T) {
	tr := newTestTransport(t, "speech.sock")
	srv := NewServer(tr, newFakeBackend(), func(_ context.Context, method string, raw json.RawMessage) (any, bool, error) {
		return map[string]any{"method": method, "params": raw}, true, nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	m := mcpServer{client: NewClient(tr)}
	for name, method := range map[string]string{"speech_doctor": "speech.doctor", "list_speech_models": "speech.models", "get_transcription_status": "transcription.status"} {
		tool, ok := m.findTool(name)
		if !ok || tool.Tier != "readonly" || tool.InputSchema["additionalProperties"] != false {
			t.Fatal(tool)
		}
		var raw json.RawMessage
		if method == "transcription.status" {
			raw = []byte(`{"episodeId":"ep"}`)
		}
		b, _ := json.Marshal(m.invokeTool(t.Context(), name, raw))
		if !strings.Contains(string(b), method) {
			t.Fatal(string(b))
		}
		b, _ = json.Marshal(m.invokeTool(t.Context(), name, []byte(`{"url":"secret"}`)))
		if !strings.Contains(string(b), CodeInvalidArgument) || strings.Contains(string(b), "secret") {
			t.Fatal(string(b))
		}
	}
}

func TestTranscriptionPermissionAndSchema(t *testing.T) {
	tr := newTestTransport(t, "jobs.sock")
	srv := NewServer(tr, newFakeBackend(), func(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
		if string(raw) != `{"episodeId":"id"}` {
			t.Errorf("unexpected args %s", raw)
		}
		return map[string]any{"method": method}, true, nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	others := []string{"--allow-playback", "--allow-library-writes", "--allow-downloads", "--allow-discovery", "--allow-subscriptions"}
	for _, flags := range [][]string{nil, others, {"--allow-transcription"}} {
		allowed := len(flags) == 1
		out := runMCPExchange(t, tr, flags, []string{`{"id":1,"method":"tools/list"}`, `{"id":2,"method":"tools/call","params":{"name":"get_capabilities"}}`})
		list, _ := json.Marshal(out[0].Result)
		caps, _ := json.Marshal(out[1].Result)
		if strings.Contains(string(caps), `"transcription":true`) != allowed || !strings.Contains(string(caps), `"transcription":`) {
			t.Fatal(string(caps))
		}
		for _, name := range []string{"speech_doctor", "list_speech_models", "resolve_link", "get_transcription_status"} {
			if !strings.Contains(string(list), `"name":"`+name+`"`) {
				t.Fatal(name)
			}
		}
		if strings.Contains(string(list), "install_model") || strings.Contains(string(list), "remove_model") || allowed && strings.Contains(string(list), "download_enqueue") {
			t.Fatal(string(list))
		}
		for name, method := range map[string]string{"start_transcription": "transcription.start", "cancel_transcription": "transcription.cancel", "fetch_feed_transcript": "transcription.fetch"} {
			if strings.Contains(string(list), `"name":"`+name+`"`) != allowed {
				t.Fatal(name, flags)
			}
			tool, ok := (&mcpServer{}).findTool(name)
			schema, _ := json.Marshal(tool.InputSchema)
			if !ok || tool.Tier != "transcription" || string(schema) != `{"additionalProperties":false,"properties":{"episodeId":{"minLength":1,"type":"string"}},"required":["episodeId"],"type":"object"}` {
				t.Fatal(name, string(schema))
			}
			for _, args := range []string{`{"episodeId":"id"}`, `{}`, `{"episodeId":null}`, `{"episodeId":"id","model":"secret"}`} {
				resp := runMCPExchange(t, tr, flags, []string{`{"id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`})
				raw, _ := json.Marshal(resp[0].Result)
				want := method
				if !allowed {
					want = CodePermissionDenied
					if !strings.Contains(string(raw), "--allow-transcription") {
						t.Fatal(string(raw))
					}
				} else if args != `{"episodeId":"id"}` {
					want = CodeInvalidArgument
				}
				if !strings.Contains(string(raw), want) || strings.Contains(string(raw), "secret") {
					t.Fatal(flags, name, string(raw))
				}
			}
		}
	}
}

func TestSlowSpeechToolsKeepPlaybackResponsive(t *testing.T) {
	for name, method := range map[string]string{"speech_doctor": "speech.doctor", "start_transcription": "transcription.start", "fetch_feed_transcript": "transcription.fetch"} {
		t.Run(name, func(t *testing.T) {
			args := `{"episodeId":"id"}`
			if name == "speech_doctor" {
				args = `{}`
			}
			testSlowTool(t, "--allow-transcription", name, method, args)
		})
	}
}
