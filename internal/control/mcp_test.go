package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"radio-desktop/internal/buildinfo"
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
	if code != 0 || stderr.Len() != 0 {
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

func (m *mcpServer) findTool(name string) (mcpToolDef, bool) {
	for _, t := range m.allTools() {
		if t.Name == name {
			return t, true
		}
	}
	return mcpToolDef{}, false
}

func TestMCPAllToolsAndLegacyFlags(t *testing.T) {
	tr := newTestTransport(t, "legacy.sock")
	srv := NewServer(tr, newFakeBackend(), func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
		return "added", method == "bookmarks.add", nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	requests := []string{
		`{"id":1,"method":"tools/list"}`,
		`{"id":2,"method":"tools/call","params":{"name":"get_capabilities"}}`,
		`{"id":3,"method":"tools/call","params":{"name":"add_bookmark","arguments":{"episodeId":"id","positionMs":0}}}`,
		`{"id":4,"method":"tools/call","params":{"name":"no_such_tool"}}`,
	}
	defaults := runMCPExchange(t, tr, nil, requests)
	if len(defaults) != len(requests) {
		t.Fatal(len(defaults))
	}
	var list struct {
		Tools []mcpToolDef `json:"tools"`
	}
	raw, _ := json.Marshal(defaults[0].Result)
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, tool := range list.Tools {
		if seen[tool.Name] || toolMethods[tool.Name] == "" {
			t.Fatal(tool.Name)
		}
		seen[tool.Name] = true
	}
	if len(seen) != len(toolMethods) {
		t.Fatal("incomplete tools/list", seen)
	}
	write, _ := json.Marshal(defaults[2].Result)
	unknown, _ := json.Marshal(defaults[3].Result)
	if !bytes.Contains(write, []byte(`"structuredContent":"added"`)) || !bytes.Contains(unknown, []byte(CodeUnsupported)) {
		t.Fatal(string(write), string(unknown))
	}
	flags := []string{"--allow-playback", "--allow-library-writes", "--allow-downloads", "--allow-transcription", "--allow-discovery", "--allow-subscriptions"}
	want, _ := json.Marshal(defaults)
	for _, flag := range append(flags, "all") {
		args := []string{flag}
		if flag == "all" {
			args = flags
		}
		got, _ := json.Marshal(runMCPExchange(t, tr, args, requests))
		if !bytes.Equal(got, want) {
			t.Fatalf("%v changed responses", args)
		}
	}
	var stderr bytes.Buffer
	opts := MCPOptions{Transport: tr, Stderr: &stderr}
	if RunMCP([]string{"--help"}, opts) != 0 || !strings.Contains(stderr.String(), "All MCP tools are enabled by default") || !strings.Contains(stderr.String(), "no effect") {
		t.Fatal(stderr.String())
	}
	stderr.Reset()
	if RunMCP([]string{"--allow-unknown"}, opts) != 2 || !strings.Contains(stderr.String(), "unknown flag") {
		t.Fatal(stderr.String())
	}
}

func TestMCPDefaultToolsNoToggleAndReconnect(t *testing.T) {
	tr := newTestTransport(t, "mcp.sock")
	fb := newFakeBackend()
	srv := NewServer(tr, fb, func(_ context.Context, method string, _ json.RawMessage) (any, bool, error) {
		return "added", method == "favorites.add", nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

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

	initResult := resps[0].Result.(map[string]any)
	server := initResult["serverInfo"].(map[string]any)
	if got := server["version"]; got != buildinfo.Version() {
		t.Fatalf("MCP version = %v, want %s", got, buildinfo.Version())
	}

	rawTools, _ := json.Marshal(resps[1].Result)
	if strings.Contains(string(rawTools), `"toggle"`) || !strings.Contains(string(rawTools), `"pause"`) || !strings.Contains(string(rawTools), `"add_favorite"`) {
		t.Fatal(string(rawTools))
	}
	// get_playback succeeded.
	rawStatus, _ := json.Marshal(resps[2].Result)
	if strings.Contains(string(rawStatus), `"isError":true`) || !strings.Contains(string(rawStatus), `"Episode One"`) {
		t.Fatalf("unexpected get_playback result: %s", string(rawStatus))
	}

	for _, idx := range []int{3, 4} {
		raw, _ := json.Marshal(resps[idx].Result)
		if !bytes.Contains(raw, []byte(`"isError":false`)) {
			t.Fatal(string(raw))
		}
	}
	resps = runMCPExchange(t, tr, nil, []string{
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

	// App stops -> returns isError:true not_running without crashing; restarts -> reconnects cleanly.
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

func TestMCPDownloadTools(t *testing.T) {
	tr := newTestTransport(t, "mcp-dl.sock")
	ext := func(_ context.Context, method string, params json.RawMessage) (any, bool, error) {
		switch method {
		case "downloads.list":
			return DownloadPage{PageMeta: PageMeta{Total: 0, Offset: 0, Limit: 50}, Items: []DownloadSummary{}}, true, nil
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

	resps := runMCPExchange(t, tr, nil, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_downloads","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_download","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"download_enqueue","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"download_pause","arguments":{"episodeId":"ep-17"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"download_cancel","arguments":{"episodeId":"ep-17"}}}`,
	})
	for i, want := range []string{`"items":[]`, `"state":"none"`, `"action":"enqueued"`, `"action":"paused"`, `"action":"cancelled"`} {
		raw, _ := json.Marshal(resps[i+1].Result)
		if !bytes.Contains(raw, []byte(want)) {
			t.Fatal(i, string(raw))
		}
	}
}

func TestCapabilitiesAndMethodBudgets(t *testing.T) {
	for method, seconds := range map[string]time.Duration{
		"transcription.start": 90, "transcription.fetch": 90, "transcription.cancel": 5, "transcription.status": 5, "speech.doctor": 90, "status": 5, "transcript.search": 20, "podcasts.search": 30,
		"speech.model.verify": 180, "speech.model.remove": 30, "speech.model.prepare": 5,
		"speech.runtime.setup": 5, "speech.model.install": 5, "speech.task.status": 5, "speech.task.cancel": 5,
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
	out := runMCPExchange(t, tr, nil, []string{`{"id":1,"method":"tools/call","params":{"name":"get_capabilities"}}`})
	b, _ := json.Marshal(out[0].Result)
	for _, want := range []string{`"permissions":`, `"playback":true`, `"discovery":true`, `"subscriptions":true`, `"libraryWrites":true`, `"downloads":true`, `"transcription":true`, `"capabilities":[`, `"protocolVersion":1`} {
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

const slowRequest = `{"id":1,"method":"tools/call","params":{"name":"get_podcast_charts","arguments":{}}}` + "\n"

func TestMCPEOFDrainsSlowRequest(t *testing.T) {
	tr := methodProbe{calls: make(chan Request, 1)}
	out := runMCPExchange(t, tr, nil, []string{slowRequest})
	if len(out) != 1 {
		t.Fatalf("expected one reply, got %v", out)
	}
	data, _ := json.Marshal(out[0].Result)
	if !bytes.Contains(data, []byte(`"isError":false`)) {
		t.Fatalf("request cancelled at EOF: %s", data)
	}
}

type waitingTransport struct{ Transport }

func (waitingTransport) Dial(ctx context.Context) (net.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestMCPInputErrorCancelsSlowRequest(t *testing.T) {
	srv := &mcpServer{client: NewClient(waitingTransport{})}
	in := io.MultiReader(strings.NewReader(slowRequest), iotest.ErrReader(io.ErrClosedPipe))
	done := make(chan error, 1)
	go func() { done <- srv.serve(t.Context(), in, io.Discard) }()
	select {
	case err := <-done:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending request was not cancelled")
	}
}

func TestDiscoveryAndResponsivePlayback(t *testing.T) {
	testSlowTool(t, "get_podcast_charts", "podcasts.charts", `{}`)
	testSlowTool(t, "list_channel_shows", "podcasts.channel_shows", `{"artistId":"123"}`)
	testSlowTool(t, "discover_podcast", "podcasts.discover", `{"url":"https://feed.example"}`)
	testSlowTool(t, "search_podcasts", "podcasts.search", `{"query":"story"}`)
	testSlowTool(t, "preview_podcast", "podcasts.preview", `{"candidateId":"id"}`)
	testSlowTool(t, "subscribe_podcast", "podcasts.subscribe", `{"previewId":"id"}`)
	testSlowTool(t, "search_transcripts", "transcript.search", `{"query":"story"}`)
}

func testSlowTool(t *testing.T, name, methodName, args string) {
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
		done <- RunMCP(nil, MCPOptions{Transport: tr, Stdin: in, Stdout: out})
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
		if !ok || tool.InputSchema["additionalProperties"] != false {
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

func TestTranscriptionSchema(t *testing.T) {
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
	for name, method := range map[string]string{"start_transcription": "transcription.start", "cancel_transcription": "transcription.cancel", "fetch_feed_transcript": "transcription.fetch"} {
		tool, ok := (&mcpServer{}).findTool(name)
		schema, _ := json.Marshal(tool.InputSchema)
		if !ok || string(schema) != `{"additionalProperties":false,"properties":{"episodeId":{"minLength":1,"type":"string"}},"required":["episodeId"],"type":"object"}` {
			t.Fatal(name, string(schema))
		}
		for _, args := range []string{`{"episodeId":"id"}`, `{}`, `{"episodeId":null}`, `{"episodeId":"id","model":"secret"}`} {
			resp := runMCPExchange(t, tr, nil, []string{`{"id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`})
			raw, _ := json.Marshal(resp[0].Result)
			want := method
			if args != `{"episodeId":"id"}` {
				want = CodeInvalidArgument
			}
			if !strings.Contains(string(raw), want) || strings.Contains(string(raw), "secret") {
				t.Fatal(name, string(raw))
			}
		}
	}
}

func TestSlowSpeechToolsKeepPlaybackResponsive(t *testing.T) {
	for name, method := range map[string]string{
		"speech_doctor": "speech.doctor", "start_transcription": "transcription.start",
		"fetch_feed_transcript": "transcription.fetch", "verify_speech_model": "speech.model.verify",
		"remove_speech_model": "speech.model.remove",
	} {
		t.Run(name, func(t *testing.T) {
			args := `{"episodeId":"id"}`
			switch name {
			case "speech_doctor":
				args = `{}`
			case "verify_speech_model", "remove_speech_model":
				args = `{"modelId":"sensevoice-small-int8"}`
			}
			testSlowTool(t, name, method, args)
		})
	}
}

func TestMCPReadOnlyToolsRejectExtraArgumentsBeforeDial(t *testing.T) {
	for _, tool := range []string{"get_playback", "get_capabilities"} {
		for _, raw := range []string{`{"unknown":true}`, `null`, `[]`} {
			tr := methodProbe{calls: make(chan Request, 1)}
			m := mcpServer{client: NewClient(tr)}
			got := m.invokeTool(t.Context(), tool, []byte(raw))
			if got["isError"] != true || len(tr.calls) != 0 {
				t.Errorf("%s(%s) = %v, calls = %d", tool, raw, got, len(tr.calls))
			}
		}
	}
}
