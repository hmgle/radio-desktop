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
	"time"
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
			if primary != "episodes.search" || methods[primary].slow != spec.slow {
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
	cases := map[string]struct{ cli, args string }{
		"hello":                  {"capabilities", "{}"},
		"status":                 {"status", "{}"},
		"playback.toggle":        {"toggle", ""},
		"playback.play":          {"play", "{}"},
		"playback.pause":         {"pause", "{}"},
		"playback.stop":          {"stop", "{}"},
		"playback.seek":          {"seek +5s", `{"deltaMs":5000}`},
		"playback.seek_to":       {"seek-to 3", `{"positionMs":3000}`},
		"playback.rate":          {"rate 2", `{"rate":2}`},
		"playback.volume":        {"volume 45", `{"volume":45}`},
		"playback.mute":          {"mute", `{"muted":true}`},
		"settings.get":           {"settings get", "{}"},
		"settings.update":        {"settings update --patch {\"appearance\":\"dark\"}", `{"patch":{"appearance":"dark"}}`},
		"sleep.get":              {"sleep get", "{}"},
		"sleep.set":              {"sleep set --minutes 25", `{"minutes":25}`},
		"sleep.cancel":           {"sleep cancel", "{}"},
		"bookmarks.list":         {"bookmarks list id", `{"episodeId":"id"}`},
		"bookmarks.add":          {"bookmarks add id --at 0", `{"episodeId":"id","positionMs":0}`},
		"bookmarks.edit":         {"bookmarks edit id --note hello", `{"bookmarkId":"id","note":"hello"}`},
		"bookmarks.delete":       {"bookmarks delete id", `{"bookmarkId":"id"}`},
		"links.resolve":          {"resolve link", `{"link":"link"}`},
		"stations.get":           {"stations get x", `{"stationUuid":"x"}`},
		"stations.countries":     {"stations countries --prefix rock --source history --limit=5 --offset 1", `{"prefix":"rock","source":"history","limit":5,"offset":1}`},
		"stations.languages":     {"stations languages --prefix rock --source history --limit=5 --offset 1", `{"prefix":"rock","source":"history","limit":5,"offset":1}`},
		"stations.tags":          {"stations tags --prefix rock --source history --limit=5 --offset 1", `{"prefix":"rock","source":"history","limit":5,"offset":1}`},
		"catalog.status":         {"catalog status", `{}`},
		"catalog.sync":           {"catalog sync", `{}`},
		"stations.custom.add":    {"stations custom add Foo https://radio.test", `{"name":"Foo","url":"https://radio.test"}`},
		"stations.custom.remove": {"stations custom remove x", `{"stationUuid":"x"}`},
		"history.remove":         {"history remove x", `{"stationUuid":"x"}`},
		"history.clear":          {"history clear", `{}`},
		"podcasts.categories":    {"podcasts categories", `{}`},
		"podcasts.charts":        {"podcasts charts --category arts --country us --limit 10 --random", `{"country":"us","category":"arts","limit":10,"random":true}`},
		"podcasts.channel_shows": {"podcasts channel-shows 123 --limit 10", `{"artistId":"123","limit":10}`},
		"podcasts.discover":      {"podcasts discover https://example.com", `{"url":"https://example.com"}`},

		"stations.play_url":       {"stations play-url https://radio.test --if-idle --session-id 2", `{"url":"https://radio.test","ifIdle":true,"expectedSessionId":2}`},
		"episodes.play_transient": {"episodes play-transient https://shows.test/a --start-at-ms 0 --title Audio", `{"url":"https://shows.test/a","startAtMs":0,"title":"Audio"}`},

		"stations.search":        {"stations search jazz", `{"query":"jazz"}`},
		"stations.play":          {"stations play id", `{"stationUuid":"id"}`},
		"favorites.list":         {"favorites list", "{}"},
		"favorites.add":          {"favorites add id", `{"stationUuid":"id"}`},
		"favorites.remove":       {"favorites remove id", `{"stationUuid":"id"}`},
		"feeds.list":             {"feeds list", "{}"},
		"feeds.refresh":          {"feeds refresh", "{}"},
		"feeds.unsubscribe":      {"feeds unsubscribe id", `{"feedId":"id"}`},
		"feeds.settings.get":     {"feeds settings get id", `{"feedId":"id"}`},
		"feeds.settings.update":  {"feeds settings update id --patch {\"speed\":2}", `{"feedId":"id","patch":{"speed":2}}`},
		"feeds.get":              {"feeds get id", `{"feedId":"id"}`},
		"episodes.search":        {"episodes search", "{}"},
		"episodes.query":         {"episodes search --feed-id id", `{"feedId":"id"}`},
		"episodes.get":           {"episodes get id", `{"episodeId":"id"}`},
		"episodes.play":          {"episodes play id", `{"episodeId":"id"}`},
		"episodes.save":          {"episodes save id", `{"episodeId":"id","saved":true}`},
		"episodes.mark":          {"episodes mark --played id", `{"episodeIds":["id"],"played":true}`},
		"episodes.dismiss_inbox": {"episodes dismiss-inbox id", `{"episodeIds":["id"]}`},
		"queue.list":             {"queue list", "{}"},
		"queue.add":              {"queue add id", `{"episodeId":"id"}`},
		"queue.remove":           {"queue remove id", `{"episodeId":"id"}`},
		"queue.move":             {"queue move id 1", `{"episodeId":"id","toIndex":1}`},
		"queue.play_next":        {"queue play-next id", `{"episodeId":"id"}`},
		"queue.clear":            {"queue clear", "{}"},
		"downloads.stats":        {"downloads stats", "{}"},
		"downloads.remove":       {"downloads remove id", `{"episodeId":"id"}`},
		"downloads.list":         {"downloads list", "{}"},
		"downloads.enqueue":      {"downloads add id", `{"episodeId":"id"}`},
		"downloads.status":       {"downloads status id", `{"episodeId":"id"}`},
		"downloads.pause":        {"downloads pause id", `{"episodeId":"id"}`},
		"downloads.cancel":       {"downloads cancel id", `{"episodeId":"id"}`},
		"transcript.search":      {"transcripts search test", `{"query":"test"}`},
		"transcript.get":         {"transcript id", `{"episodeId":"id"}`},
		"speech.task.status":     {"speech task status", `{}`},
		"speech.task.cancel":     {"speech task cancel", `{}`},
		"speech.runtime.setup":   {"speech runtime setup", `{}`},
		"speech.model.prepare":   {"speech model prepare", `{}`},
		"speech.model.install":   {"speech model install sensevoice-small-int8", `{"modelId":"sensevoice-small-int8"}`},
		"speech.model.verify":    {"speech model verify sensevoice-small-int8", `{"modelId":"sensevoice-small-int8"}`},
		"speech.model.remove":    {"speech model remove sensevoice-small-int8", `{"modelId":"sensevoice-small-int8"}`},
		"speech.models":          {"speech models", "{}"},
		"speech.doctor":          {"speech doctor", "{}"},
		"transcription.start":    {"transcription start id", `{"episodeId":"id"}`},
		"transcription.cancel":   {"transcription cancel id", `{"episodeId":"id"}`},
		"transcription.status":   {"transcription status id", `{"episodeId":"id"}`},
		"transcription.fetch":    {"transcription fetch id", `{"episodeId":"id"}`},
		"podcasts.search":        {"podcasts search test", `{"query":"test"}`},
		"podcasts.preview":       {"podcasts preview id", `{"candidateId":"id"}`},
		"podcasts.subscribe":     {"podcasts subscribe id", `{"previewId":"id"}`},
	}
	if len(cases) != len(methods)-1 {
		t.Error("update client coverage for every unary method")
	}
	for method, tc := range cases {
		t.Run(method, func(t *testing.T) {
			spec, ok := methods[method]
			if !ok {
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
			m := mcpServer{client: NewClient(tr)}
			if res := m.invokeTool(t.Context(), spec.tool, []byte(tc.args)); res["isError"] != false {
				t.Fatal(res)
			}
			check()
		})
	}
}

func TestFeedMaintenanceValidation(t *testing.T) {
	for _, patch := range []string{`{}`, `null`, `{"speed":null}`, `{"other":1}`, `{"speed":0.1}`, `{"skipBack":-1}`, `{"skipForward":86401}`, `{"skipIntro":"1"}`, `{"skipOutro":-1}`, `{"sort":"bad"}`, `{"completionSeconds":-1}`, `{"autoDownload":1}`, `{"autoCleanup":"true"}`} {
		if _, err := DecodeFeedMaintenance("feeds.settings.update", []byte(`{"feedId":"id","patch":`+patch+`}`)); ErrorCode(err) != CodeInvalidArgument {
			t.Fatal(patch, err)
		}
	}
	for _, cmd := range []string{"feeds settings update id --patch {} --patch {}", "feeds settings get", "feeds unsubscribe", "feeds refresh id id", "feeds refresh --all"} {
		if _, _, err := parsePodcastArgs(strings.Fields(cmd)); err == nil {
			t.Fatal(cmd)
		}
	}
	if !methods["feeds.refresh"].slow {
		t.Fatal("refresh must use slow lane")
	}
}

func TestMaintenanceRejectsInvalidArgumentsBeforeDial(t *testing.T) {
	m := mcpServer{}
	for _, method := range []string{"settings.get", "settings.update", "feeds.refresh", "feeds.unsubscribe", "feeds.settings.get", "feeds.settings.update", "downloads.stats", "downloads.remove"} {
		spec := methods[method]
		if spec.capability != method || spec.slow != (method == "feeds.refresh" || method == "downloads.stats" || method == "downloads.remove") {
			t.Fatal(method, spec)
		}
		for _, raw := range []string{`null`, `{"unknown":true}`, `{"feedId":null}`, `{"episodeId":null}`, `{"patch":null}`} {
			if got := m.invokeTool(t.Context(), spec.tool, []byte(raw)); got["isError"] != true {
				t.Fatal(method, raw, got)
			}
		}
	}
	for _, patch := range []string{`{"language":null,"language":"en"}`, `{"language":"en","language":"system"}`, `{"language":"en"} {}`, `{"Language":"en"}`, `{}`, `null`} {
		if _, _, err := parsePodcastArgs([]string{"settings", "update", "--patch", patch}); err == nil {
			t.Fatal(patch)
		}
	}
	if _, _, err := parsePodcastArgs([]string{"settings", "update", "--patch", `{"language":"en"}`, "--patch", `{"language":"en"}`}); err == nil {
		t.Fatal("duplicate --patch")
	}
}

func TestSpeechMaintenanceValidation(t *testing.T) {
	m := mcpServer{}
	for _, method := range []string{"speech.task.status", "speech.task.cancel", "speech.runtime.setup", "speech.model.prepare", "speech.model.install", "speech.model.verify", "speech.model.remove"} {
		spec := methods[method]
		if spec.capability != method || spec.slow != (method == "speech.model.verify" || method == "speech.model.remove") {
			t.Fatal(method, spec)
		}
		invalid := []string{`null`, `{"modelId":null}`, `{"other":true}`, `{"modelId":"../bad"}`, `{"modelId":"silero-vad"}`, `{"modelId":""}`, `{"modelId":"sensevoice-small-int8","modelId":"sensevoice-small-int8"}`}
		if !strings.HasPrefix(method, "speech.model.") {
			invalid = append(invalid, `{"modelId":"sensevoice-small-int8"}`)
		} else if method != "speech.model.prepare" {
			invalid = append(invalid, "{}")
		}
		for _, raw := range invalid {
			if _, err := DecodeSpeechParams(method, []byte(raw)); ErrorCode(err) != CodeInvalidArgument {
				t.Fatal(method, raw, err)
			}
			if res := m.invokeTool(t.Context(), spec.tool, []byte(raw)); res["isError"] != true {
				t.Fatal(method, raw, res)
			}
		}
	}
	for _, cmd := range []string{"speech model", "speech model install", "speech model verify --json", "speech model remove silero-vad", "speech model prepare a b", "speech runtime setup id", "speech task cancel --all", "speech task status x"} {
		if _, _, err := parsePodcastArgs(strings.Fields(cmd)); err == nil {
			t.Fatal(cmd)
		}
	}
}

func TestMCPToolSchemasStrictAndMethodPoliciesConsistent(t *testing.T) {
	m := mcpServer{}
	for _, tool := range m.allTools() {
		if strings.TrimSpace(tool.Description) == "" {
			t.Errorf("MCP tool %q has empty description", tool.Name)
		}
		if tool.Name == "toggle" || tool.Name == "follow" {
			t.Errorf("MCP tool %q must remain CLI-only", tool.Name)
		}
		if got, _ := tool.InputSchema["type"].(string); got != "object" {
			t.Errorf("MCP tool %q inputSchema.type = %q, want object", tool.Name, got)
		}
		if ap, ok := tool.InputSchema["additionalProperties"].(bool); !ok || ap {
			t.Errorf("MCP tool %q must set additionalProperties=false", tool.Name)
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		if reqRaw, ok := tool.InputSchema["required"]; ok {
			reqList, ok := reqRaw.([]string)
			if !ok {
				t.Errorf("MCP tool %q required field has unexpected type %T", tool.Name, reqRaw)
			}
			for _, field := range reqList {
				if _, exists := props[field]; !exists {
					t.Errorf("MCP tool %q requires undeclared property %q", tool.Name, field)
				}
			}
		}
	}
	for method, spec := range methods {
		if method == "status.follow" {
			if spec.timeout != 0 || spec.slow {
				t.Errorf("streaming method %q should have zero timeout and slow=false, got %+v", method, spec)
			}
			continue
		}
		if spec.slow && spec.timeout <= 5*time.Second {
			t.Errorf("slow method %q timeout = %v, want > 5s", method, spec.timeout)
		}
		if !spec.slow && spec.timeout != 5*time.Second {
			t.Errorf("local method %q timeout = %v, want 5s", method, spec.timeout)
		}
	}
}

func TestMethodListsAreIndependent(t *testing.T) {
	for name, list := range map[string]func() []string{"capabilities": MethodCapabilities, "methods": RegisteredMethods} {
		first := list()
		want := first[0]
		first[0] = "changed"
		if list()[0] != want {
			t.Errorf("%s exposed cached slice", name)
		}
		first[0] = want
	}
}
