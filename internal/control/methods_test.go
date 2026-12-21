package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"testing"
)

// Observe requests on the wire without depending on the implementation of
// either argument parser. An empty object suffices for all unary replies.
type methodProbe struct {
	Transport
	calls chan Request
}

func (p methodProbe) Dial(context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		var req Request
		line, err := readBoundedLine(bufio.NewReader(server), MaxMessageBytes)
		if err == nil && json.Unmarshal(line, &req) == nil {
			p.calls <- req
			_ = json.NewEncoder(server).Encode(Response{OK: true, Data: struct{}{}})
		}
	}()
	return client, nil
}

func TestRegisteredMethods(t *testing.T) {
	caps := MethodCapabilities()
	for _, guard := range []string{"guards.session", "guards.ifIdle"} {
		if !slices.Contains(caps, guard) {
			t.Error(guard)
		}
	}
	m := mcpServer{}
	seen := map[string]bool{}
	for _, tool := range m.allTools() {
		if seen[tool.Name] || toolMethods[tool.Name] == "" {
			t.Errorf("duplicate or unmapped tool %q", tool.Name)
		}
		seen[tool.Name] = true
	}
	for method, spec := range methods {
		if method != "hello" && (spec.capability == "" || !slices.Contains(caps, spec.capability)) {
			t.Error(method, "missing capability")
		}
		if method == "status.follow" || method == "playback.toggle" {
			if spec.tool != "" {
				t.Error(method, "unexpected MCP tool")
			}
			continue
		}
		if spec.timeout <= 0 || !seen[spec.tool] {
			t.Error(method, "missing budget or tool")
		}
		primary := toolMethods[spec.tool]
		if method == "episodes.query" {
			if primary != "episodes.search" || methods[primary].tier != spec.tier || methods[primary].slow != spec.slow {
				t.Error("incompatible search variants")
			}
		} else if primary != method {
			t.Error(method, "conflicting tool mapping", primary)
		}
	}
	tr := newTestTransport(t, "unknown.sock")
	srv := NewServer(tr, newFakeBackend(), func(context.Context, string, json.RawMessage) (any, bool, error) {
		t.Error("unknown method reached application")
		return nil, true, nil
	})
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if _, err := NewClient(tr).Call(t.Context(), "unknown", nil, nil); ErrorCode(err) != CodeUnsupported {
		t.Fatal(err)
	}
}

func TestClientMethodCoverage(t *testing.T) {
	// status.follow has its own streaming tests. Toggle is CLI-only.
	cases := map[string]struct{ cli, args, tier string }{
		"hello":                {"capabilities", "{}", "readonly"},
		"status":               {"status", "{}", "readonly"},
		"playback.toggle":      {"toggle", "", ""},
		"playback.play":        {"play", "{}", "playback"},
		"playback.pause":       {"pause", "{}", "playback"},
		"playback.stop":        {"stop", "{}", "playback"},
		"playback.seek":        {"seek +5s", `{"deltaMs":5000}`, "playback"},
		"playback.seek_to":     {"seek-to 3", `{"positionMs":3000}`, "playback"},
		"playback.rate":        {"rate 2", `{"rate":2}`, "playback"},
		"bookmarks.list":       {"bookmarks list id", `{"episodeId":"id"}`, "readonly"},
		"bookmarks.add":        {"bookmarks add id --at 0", `{"episodeId":"id","positionMs":0}`, "write"},
		"bookmarks.edit":       {"bookmarks edit id --note hello", `{"bookmarkId":"id","note":"hello"}`, "write"},
		"bookmarks.delete":     {"bookmarks delete id", `{"bookmarkId":"id"}`, "write"},
		"links.resolve":        {"resolve link", `{"link":"link"}`, "readonly"},
		"stations.search":      {"stations search jazz", `{"query":"jazz"}`, "readonly"},
		"stations.play":        {"stations play id", `{"stationUuid":"id"}`, "playback"},
		"favorites.list":       {"favorites list", "{}", "readonly"},
		"favorites.add":        {"favorites add id", `{"stationUuid":"id"}`, "write"},
		"favorites.remove":     {"favorites remove id", `{"stationUuid":"id"}`, "write"},
		"feeds.list":           {"feeds list", "{}", "readonly"},
		"feeds.get":            {"feeds get id", `{"feedId":"id"}`, "readonly"},
		"episodes.search":      {"episodes search", "{}", "readonly"},
		"episodes.query":       {"episodes search --feed-id id", `{"feedId":"id"}`, "readonly"},
		"episodes.get":         {"episodes get id", `{"episodeId":"id"}`, "readonly"},
		"episodes.play":        {"episodes play id", `{"episodeId":"id"}`, "playback"},
		"queue.list":           {"queue list", "{}", "readonly"},
		"queue.add":            {"queue add id", `{"episodeId":"id"}`, "write"},
		"queue.remove":         {"queue remove id", `{"episodeId":"id"}`, "write"},
		"queue.move":           {"queue move id 1", `{"episodeId":"id","toIndex":1}`, "write"},
		"queue.play_next":      {"queue play-next id", `{"episodeId":"id"}`, "write"},
		"downloads.list":       {"downloads list", "{}", "readonly"},
		"downloads.enqueue":    {"downloads add id", `{"episodeId":"id"}`, "download"},
		"downloads.status":     {"downloads status id", `{"episodeId":"id"}`, "readonly"},
		"downloads.pause":      {"downloads pause id", `{"episodeId":"id"}`, "download"},
		"downloads.cancel":     {"downloads cancel id", `{"episodeId":"id"}`, "download"},
		"transcript.search":    {"transcripts search test", `{"query":"test"}`, "readonly"},
		"transcript.get":       {"transcript id", `{"episodeId":"id"}`, "readonly"},
		"speech.models":        {"speech models", "{}", "readonly"},
		"speech.doctor":        {"speech doctor", "{}", "readonly"},
		"transcription.start":  {"transcription start id", `{"episodeId":"id"}`, "transcription"},
		"transcription.cancel": {"transcription cancel id", `{"episodeId":"id"}`, "transcription"},
		"transcription.status": {"transcription status id", `{"episodeId":"id"}`, "readonly"},
		"transcription.fetch":  {"transcription fetch id", `{"episodeId":"id"}`, "transcription"},
		"podcasts.search":      {"podcasts search test", `{"query":"test"}`, "discovery"},
		"podcasts.preview":     {"podcasts preview id", `{"candidateId":"id"}`, "discovery"},
		"podcasts.subscribe":   {"podcasts subscribe id", `{"previewId":"id"}`, "subscriptions"},
	}
	if len(cases) != len(methods)-1 {
		t.Error("update client coverage for every unary method")
	}
	for method, tc := range cases {
		t.Run(method, func(t *testing.T) {
			spec, ok := methods[method]
			if !ok || spec.tier != tc.tier {
				t.Fatal(spec)
			}
			tr := methodProbe{calls: make(chan Request, 2)}
			check := func() {
				t.Helper()
				select {
				case req := <-tr.calls:
					if req.Method != method {
						t.Fatal(req.Method)
					}
					// Exercise the built-in RPC handlers with the actual wire
					// parameters. The app tests cover the extended handlers.
					if method == "hello" || method == "status" || strings.HasPrefix(method, "playback.") {
						raw, err := json.Marshal(req.Params)
						if err != nil {
							t.Fatal(err)
						}
						server := NewServer(tr, newFakeBackend(), nil)
						resp := server.dispatch(t.Context(), rawRequest{ID: req.ID, Method: method, Params: raw})
						if !resp.OK {
							t.Fatal(method, resp.Error)
						}
					}
				default:
					t.Fatal("no RPC sent")
				}
			}
			var out bytes.Buffer
			if RunCLI(append(strings.Fields(tc.cli), "--json"), CLIOptions{Transport: tr, Stdout: &out, Stderr: &out}) != 0 {
				t.Fatal(out.String())
			}
			check()
			if spec.tool == "" {
				return
			}
			for _, tier := range []string{"readonly", "write", "playback", "discovery", "subscriptions", "download", "transcription"} {
				m := mcpServer{client: NewClient(tr), allowPlayback: tier == "playback", allowLibraryWrites: tier == "write", allowDownloads: tier == "download", allowTranscription: tier == "transcription", allowDiscovery: tier == "discovery", allowSubscriptions: tier == "subscriptions"}
				visible := slices.ContainsFunc(m.visibleTools(), func(tool mcpToolDef) bool { return tool.Name == spec.tool })
				allowed := tc.tier == "readonly" || tc.tier == tier
				if visible != allowed {
					t.Fatal(tier, visible)
				}
				res := m.invokeTool(t.Context(), spec.tool, []byte(tc.args))
				if allowed {
					if res["isError"] != false {
						t.Fatal(res)
					}
					check()
				} else if raw, _ := json.Marshal(res); !bytes.Contains(raw, []byte(CodePermissionDenied)) || len(tr.calls) != 0 {
					t.Fatal(tier, res)
				}
			}
		})
	}
}
