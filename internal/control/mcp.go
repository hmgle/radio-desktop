package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"radio-desktop/internal/buildinfo"
)

const mcpProtocolVersion = "2025-11-25"

type MCPOptions struct {
	Transport Transport
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	Identity  Identity
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func RunMCP(args []string, opts MCPOptions) int {
	stdin, stdout, stderr := opts.Stdin, opts.Stdout, opts.Stderr
	if stdin == nil {
		stdin = os.Stdin
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	for _, a := range args {
		switch a {
		case "--allow-playback", "--allow-library-writes", "--allow-downloads",
			"--allow-transcription", "--allow-discovery", "--allow-subscriptions":
		case "-h", "--help":
			fmt.Fprint(stderr, "Usage: radio-desktop mcp\n\nRuns an MCP stdio server backed by Radio Desktop's local control IPC.\nAll MCP tools are enabled by default. Deprecated --allow-* flags have no effect.\n")
			return 0
		default:
			fmt.Fprintf(stderr, "radio-desktop mcp: unknown flag %q\n", a)
			return 2
		}
	}
	tr := opts.Transport
	if tr == nil {
		id := opts.Identity
		if id.Identifier == "" && id.Name == "" {
			id = DefaultIdentity()
		}
		var err error
		if tr, err = ResolveDefaultTransport(id, stderr); err != nil {
			fmt.Fprintf(stderr, "radio-desktop mcp: %v\n", err)
			return 1
		}
	}
	srv := &mcpServer{client: NewClient(tr)}
	defer srv.client.Close()
	if err := srv.serve(context.Background(), stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "radio-desktop mcp: %v\n", err)
		return 1
	}
	return 0
}

type mcpServer struct{ client *Client }

var (
	mcpToolsOnce       sync.Once
	cachedMCPTools     []mcpToolDef
	cachedToolsListRaw json.RawMessage
)

func buildMCPTools() []mcpToolDef {
	obj := func(props map[string]any, req ...string) map[string]any {
		if props == nil {
			props = map[string]any{}
		}
		s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(req) > 0 {
			s["required"] = req
		}
		return s
	}
	intRange := func(lo, hi, def int, desc string) map[string]any {
		p := map[string]any{"type": "integer", "minimum": lo}
		if hi > 0 {
			p["maximum"] = hi
		}
		if def >= 0 {
			p["default"] = def
		}
		if desc != "" {
			p["description"] = desc
		}
		return p
	}
	strProp := func(desc string) map[string]any {
		if desc == "" {
			return map[string]any{"type": "string"}
		}
		return map[string]any{"type": "string", "description": desc}
	}
	sessMin0, boolProp := map[string]any{"type": "integer", "minimum": 0}, map[string]any{"type": "boolean"}
	epSchema := obj(map[string]any{"episodeId": strProp("")}, "episodeId")
	stationSchema := obj(map[string]any{"stationUuid": strProp("")}, "stationUuid")
	emptySchema, sessSchema := obj(nil), obj(map[string]any{"expectedSessionId": sessMin0})

	return append(podcastTools(), []mcpToolDef{
		{
			Name: "get_capabilities",
			Description: "Inspect the running app’s capabilities. All MCP tools are enabled by default.", InputSchema: emptySchema,
		}, {
			Name: "get_playback",
			Description: "Get current Radio Desktop playback status (media kind, title, state, positionMs, durationMs, rate, capabilities, sessionId).", InputSchema: emptySchema,
		}, {
			Name: "search_stations",
			Description: "Search local radio station catalog with bounded pagination (returns public metadata only, no stream URLs).",
			InputSchema: obj(map[string]any{"query": strProp("Search query matching station name, country, language, or tags"), "limit": intRange(1, 200, 20, ""), "offset": intRange(0, 0, 0, "")}),
		}, {
			Name: "list_favorites",
			Description: "List favorited radio stations with bounded pagination.",
			InputSchema: obj(map[string]any{"query": strProp(""), "limit": intRange(1, 200, 50, ""), "offset": intRange(0, 0, 0, "")}),
		}, {
			Name: "list_queue",
			Description: "List episodes in the podcast Up Next queue with bounded pagination.",
			InputSchema: obj(map[string]any{"limit": intRange(1, 200, 50, ""), "offset": intRange(0, 0, 0, "")}),
		}, {
			Name: "list_downloads",
			Description: "List podcast offline downloads with bounded pagination and optional state filter (omits enclosure URLs and local file paths).",
			InputSchema: obj(map[string]any{"state": map[string]any{"type": "string", "enum": []string{"queued", "downloading", "paused", "cancelled", "failed", "complete", "stale"}, "description": "Optional download state filter"}, "limit": intRange(1, 200, 50, ""), "offset": intRange(0, 0, 0, "")}),
		}, {
			Name: "get_download",
			Description: "Get offline download status and progress for one subscribed podcast episode by episodeId (omits enclosure URLs and local file paths).", InputSchema: epSchema,
		}, {
			Name: "get_transcript",
			Description: "Read a strictly read-only bounded slice of already-cached podcast captions/subtitles (never starts ASR or modifies playback progress).",
			InputSchema: obj(map[string]any{"episodeId": strProp("Episode ID (defaults to active podcast episode)"), "fromMs": intRange(0, 0, -1, "Window start in milliseconds"), "toMs": intRange(1, 0, -1, "Window end in milliseconds"), "aroundMs": intRange(0, 0, -1, "Center timestamp in milliseconds"), "windowMs": intRange(1000, 600000, -1, "Window width in milliseconds around aroundMs or current position"), "limit": intRange(1, 1000, 100, ""), "offset": intRange(0, 0, 0, "")}),
		}, {
			Name: "play",
			Description: "Start or resume playback idempotently. Supports expectedSessionId and ifIdle guards.",
			InputSchema: obj(map[string]any{"expectedSessionId": sessMin0, "ifIdle": boolProp}),
		}, {
			Name: "pause",
			Description: "Pause active playback idempotently. Supports optional expectedSessionId guard.", InputSchema: sessSchema,
		}, {
			Name: "stop",
			Description: "Stop playback and cancel any pending connection. Supports optional expectedSessionId guard.", InputSchema: sessSchema,
		}, {
			Name: "seek_relative",
			Description: "Seek relative to the current podcast position by deltaMs (negative rewinds, positive skips forward). Pass sessionId/expectedSessionId to prevent affecting a new episode.",
			InputSchema: obj(map[string]any{"deltaMs": map[string]any{"type": "integer", "description": "Signed offset in milliseconds"}, "sessionId": sessMin0, "expectedSessionId": sessMin0}, "deltaMs"),
		}, {
			Name: "seek_to",
			Description: "Seek to an absolute position in milliseconds on the active podcast episode.",
			InputSchema: obj(map[string]any{"positionMs": sessMin0, "sessionId": sessMin0, "expectedSessionId": sessMin0}, "positionMs"),
		}, {
			Name: "set_rate",
			Description: "Set podcast playback speed (0.5 to 3.0). Persists podcastSpeed matching UI [ / ].",
			InputSchema: obj(map[string]any{"rate": map[string]any{"type": "number", "minimum": 0.5, "maximum": 3.0}, "expectedSessionId": sessMin0}, "rate"),
		}, {
			Name: "set_volume",
			Description: "Set live playback volume (0 to 100). Persists volume preference and updates muted when volume is 0.",
			InputSchema: obj(map[string]any{"volume": intRange(0, 100, -1, ""), "expectedSessionId": sessMin0}, "volume"),
		}, {
			Name: "set_muted",
			Description: "Explicitly mute or unmute live playback. Unmuting at volume 0 restores the previous non-zero volume.",
			InputSchema: obj(map[string]any{"muted": boolProp, "expectedSessionId": sessMin0}, "muted"),
		}, {
			Name: "play_station",
			Description: "Play a radio station by stationUuid. Supports expectedSessionId and ifIdle guards.",
			InputSchema: obj(map[string]any{"stationUuid": strProp(""), "expectedSessionId": sessMin0, "ifIdle": boolProp}, "stationUuid"),
		}, {
			Name: "get_sleep_timer",
			Description: "Get the current sleep timer state (mode: off|timer|end, deadlineMs, remainingMs, generation, expired).", InputSchema: emptySchema,
		}, {
			Name: "set_sleep_timer",
			Description: "Set a countdown sleep timer (minutes: 1..1440) or stop at the end of the active podcast episode (endOfEpisode: true, optional expectedSessionId).",
			InputSchema: obj(map[string]any{"minutes": intRange(1, maxSleepTimerMinutes, -1, ""), "endOfEpisode": boolProp, "expectedSessionId": intRange(1, 0, -1, "")}),
		}, {
			Name: "cancel_sleep_timer",
			Description: "Cancel the active sleep timer idempotently. Optionally guard with expectedGeneration from get_sleep_timer.",
			InputSchema: obj(map[string]any{"expectedGeneration": sessMin0}),
		}, {
			Name: "add_favorite",
			Description: "Add a station to favorites by stationUuid.", InputSchema: stationSchema,
		}, {
			Name: "remove_favorite",
			Description: "Remove a station from favorites by stationUuid.", InputSchema: stationSchema,
		}, {
			Name: "queue_add",
			Description: "Append a podcast episode to the Up Next queue.", InputSchema: epSchema,
		}, {
			Name: "queue_play_next",
			Description: "Insert a podcast episode to play next in the Up Next queue.", InputSchema: epSchema,
		}, {
			Name: "queue_move",
			Description: "Move a queued podcast episode to a 0-based index.",
			InputSchema: obj(map[string]any{"episodeId": strProp(""), "toIndex": sessMin0}, "episodeId", "toIndex"),
		}, {
			Name: "queue_remove",
			Description: "Remove a podcast episode from the Up Next queue.", InputSchema: epSchema,
		}, {
			Name: "queue_clear",
			Description: "Clear all episodes from the podcast Up Next queue. May allow completed downloads to become eligible for per-show auto-cleanup.", InputSchema: emptySchema,
		}, {
			Name: "download_enqueue",
			Description: "Idempotently enqueue a subscribed podcast episode for offline download (or resume paused/failed/cancelled/stale downloads). Returns already_queued, already_downloading, or already_complete without restarting active or valid completed downloads.", InputSchema: epSchema,
		}, {
			Name: "download_pause",
			Description: "Pause a queued or active podcast episode download while keeping partial staging data. Leaves already-complete or already-paused downloads unchanged.", InputSchema: epSchema,
		}, {
			Name: "download_cancel",
			Description: "Cancel an incomplete podcast episode download and discard partial staging data. Never deletes valid completed offline audio files.", InputSchema: epSchema,
		},
	}...)
}

func (m *mcpServer) allTools() []mcpToolDef {
	mcpToolsOnce.Do(func() {
		cachedMCPTools = buildMCPTools()
		cachedToolsListRaw, _ = json.Marshal(map[string]any{"tools": cachedMCPTools})
	})
	return cachedMCPTools
}

func (m *mcpServer) serve(ctx context.Context, stdin io.Reader, stdout io.Writer) (retErr error) {
	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader := bufio.NewReaderSize(stdin, 64*1024)
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var writeErr error
	write := func(resp jsonRPCResponse) error {
		mu.Lock()
		defer mu.Unlock()
		if writeErr == nil {
			if writeErr = enc.Encode(resp); writeErr != nil {
				cancel()
			}
		}
		return writeErr
	}
	defer func() {
		if retErr != nil {
			cancel()
		}
		wg.Wait()
		if retErr == nil {
			retErr = writeErr
		}
	}()

	for {
		line, err := readBoundedLine(reader, MaxMessageBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var req jsonRPCRequest
		if json.Unmarshal([]byte(trimmed), &req) != nil {
			if err := write(jsonRPCResponse{JSONRPC: "2.0", Error: &jsonRPCError{Code: -32700, Message: "parse error"}}); err != nil {
				return err
			}
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		var call struct {
			Name string `json:"name"`
		}
		if req.Method == "tools/call" && json.Unmarshal(req.Params, &call) == nil && methods[toolMethods[call.Name]].slow {
			select {
			case slots <- struct{}{}:
				wg.Go(func() { defer func() { <-slots }(); _ = write(m.handleRequest(serveCtx, req)) })
			default:
				if err := write(jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: mcpToolResult(nil, NewError(CodeRateLimited, "too many pending queries"))}); err != nil {
					return err
				}
			}
			continue
		}
		if err := write(m.handleRequest(serveCtx, req)); err != nil {
			return err
		}
	}
}

func (m *mcpServer) handleRequest(ctx context.Context, req jsonRPCRequest) jsonRPCResponse {
	switch req.Method {
	case "initialize":
		return jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "radio-desktop", "version": buildinfo.Version()},
		}}
	case "ping":
		return jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		_ = m.allTools()
		return jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: cachedToolsListRaw}
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(req.Params, &call) != nil {
			return jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &jsonRPCError{Code: -32602, Message: "invalid tools/call params"}}
		}
		return jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: m.invokeTool(ctx, call.Name, call.Arguments)}
	default:
		return jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &jsonRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}}
	}
}

func mcpToolResult(data any, apiErr *APIError) map[string]any {
	if apiErr != nil {
		payload, _ := json.Marshal(map[string]any{"error": apiErr})
		return map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": string(payload)}}}
	}
	raw, ok := data.(json.RawMessage)
	if !ok || len(raw) == 0 {
		raw, _ = json.Marshal(data)
	}
	return map[string]any{"isError": false, "structuredContent": raw, "content": []map[string]any{{"type": "text", "text": string(raw)}}}
}

var legacyMCPPermissions = map[string]bool{
	"playback": true, "transcription": true, "downloads": true,
	"libraryWrites": true, "discovery": true, "subscriptions": true,
}

func (m *mcpServer) invokeTool(ctx context.Context, name string, rawArgs json.RawMessage) map[string]any {
	rpcMethod, ok := toolMethods[name]
	if !ok {
		return mcpToolResult(nil, NewError(CodeUnsupported, "unknown tool"))
	}
	var rpcParams any
	switch name {
	case "get_capabilities":
		if err := DecodeParams(rawArgs, &struct{}{}); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		var hello HelloResult
		if _, err := m.client.Call(ctx, rpcMethod, nil, &hello); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		return mcpToolResult(struct {
			HelloResult
			Permissions map[string]bool `json:"permissions"`
		}{hello, legacyMCPPermissions}, nil)
	case "play", "pause", "stop", "seek_relative", "seek_to", "set_rate", "play_station":
		var args struct {
			ExpectedSessionID *uint64  `json:"expectedSessionId"`
			SessionID         *uint64  `json:"sessionId"`
			IfIdle            bool     `json:"ifIdle"`
			DeltaMs           *int64   `json:"deltaMs"`
			PositionMs        *int64   `json:"positionMs"`
			Rate              *float64 `json:"rate"`
			StationUUID       string   `json:"stationUuid"`
		}
		if err := DecodeParams(rawArgs, &args); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		exp := args.ExpectedSessionID
		if exp == nil {
			exp = args.SessionID
		}
		rpcParams = PlaybackCommandParams{
			ExpectedSessionID: exp, IfIdle: args.IfIdle, DeltaMs: args.DeltaMs,
			PositionMs: args.PositionMs, Rate: args.Rate, StationUUID: args.StationUUID,
		}
	default:
		p, err := decodeMethodParams(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		if ep, ok := p.(EpisodeSearchParams); ok {
			rpcMethod = ep.Method()
		}
		rpcParams = p
	}
	var result json.RawMessage
	if _, err := m.client.Call(ctx, rpcMethod, rpcParams, &result); err != nil {
		return mcpToolResult(nil, toAPIError(err))
	}
	return mcpToolResult(result, nil)
}
