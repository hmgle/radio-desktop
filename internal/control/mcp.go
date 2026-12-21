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

// MCPOptions configures the stdio MCP server bridge (injectable for tests).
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

// RunMCP runs the Model Context Protocol stdio bridge. Stdout is strictly
// reserved for JSON-RPC protocol frames; all diagnostics go to stderr.
func RunMCP(args []string, opts MCPOptions) int {
	stdin := opts.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	for _, a := range args {
		switch a {
		case "--allow-playback", "--allow-library-writes", "--allow-downloads",
			"--allow-transcription", "--allow-discovery", "--allow-subscriptions":
			// Deprecated. Accept existing host configurations silently.
			continue
		case "-h", "--help":
			fmt.Fprint(stderr, `Usage: radio-desktop mcp

Runs an MCP stdio server backed by Radio Desktop's local control IPC.
All MCP tools are enabled by default, including playback, library changes,
downloads, transcription, subscriptions and application preferences (including
proxy and paths). Configure access in the host that starts the server.

Deprecated compatibility flags have no effect:
  --allow-playback --allow-library-writes --allow-downloads
  --allow-transcription --allow-discovery --allow-subscriptions
`)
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
		tr, err = ResolveDefaultTransport(id, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "radio-desktop mcp: %v\n", err)
			return 1
		}
	}

	srv := &mcpServer{client: NewClient(tr)}
	if err := srv.serve(context.Background(), stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "radio-desktop mcp: %v\n", err)
		return 1
	}
	return 0
}

type mcpServer struct {
	client *Client
}

func (m *mcpServer) allTools() []mcpToolDef {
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
	sessMin0 := map[string]any{"type": "integer", "minimum": 0}
	boolProp := map[string]any{"type": "boolean"}
	epSchema := obj(map[string]any{"episodeId": strProp("")}, "episodeId")
	stationSchema := obj(map[string]any{"stationUuid": strProp("")}, "stationUuid")
	emptySchema := obj(nil)

	return append(podcastTools(), []mcpToolDef{
		{
			Name:        "get_capabilities",
			Description: "Inspect the running app’s capabilities. All MCP tools are enabled by default.",
			InputSchema: emptySchema,
		},
		// Read-only tools
		{
			Name:        "get_playback",
			Description: "Get current Radio Desktop playback status (media kind, title, state, positionMs, durationMs, rate, capabilities, sessionId).",
			InputSchema: emptySchema,
		},
		{
			Name:        "search_stations",
			Description: "Search local radio station catalog with bounded pagination (returns public metadata only, no stream URLs).",
			InputSchema: obj(map[string]any{
				"query":  strProp("Search query matching station name, country, language, or tags"),
				"limit":  intRange(1, 200, 20, ""),
				"offset": intRange(0, 0, 0, ""),
			}),
		},
		{
			Name:        "list_favorites",
			Description: "List favorited radio stations with bounded pagination.",
			InputSchema: obj(map[string]any{
				"query":  strProp(""),
				"limit":  intRange(1, 200, 50, ""),
				"offset": intRange(0, 0, 0, ""),
			}),
		},
		{
			Name:        "list_queue",
			Description: "List episodes in the podcast Up Next queue with bounded pagination.",
			InputSchema: obj(map[string]any{
				"limit":  intRange(1, 200, 50, ""),
				"offset": intRange(0, 0, 0, ""),
			}),
		},
		{
			Name:        "list_downloads",
			Description: "List podcast offline downloads with bounded pagination and optional state filter (omits enclosure URLs and local file paths).",
			InputSchema: obj(map[string]any{
				"state": map[string]any{
					"type":        "string",
					"enum":        []string{"queued", "downloading", "paused", "cancelled", "failed", "complete", "stale"},
					"description": "Optional download state filter",
				},
				"limit":  intRange(1, 200, 50, ""),
				"offset": intRange(0, 0, 0, ""),
			}),
		},
		{
			Name:        "get_download",
			Description: "Get offline download status and progress for one subscribed podcast episode by episodeId (omits enclosure URLs and local file paths).",
			InputSchema: epSchema,
		},
		{
			Name:        "get_transcript",
			Description: "Read a strictly read-only bounded slice of already-cached podcast captions/subtitles (never starts ASR or modifies playback progress).",
			InputSchema: obj(map[string]any{
				"episodeId": strProp("Episode ID (defaults to active podcast episode)"),
				"fromMs":    intRange(0, 0, -1, "Window start in milliseconds"),
				"toMs":      intRange(1, 0, -1, "Window end in milliseconds"),
				"aroundMs":  intRange(0, 0, -1, "Center timestamp in milliseconds"),
				"windowMs":  intRange(1000, 600000, -1, "Window width in milliseconds around aroundMs or current position"),
				"limit":     intRange(1, 1000, 100, ""),
				"offset":    intRange(0, 0, 0, ""),
			}),
		},

		// Playback tools
		{
			Name:        "play",
			Description: "Start or resume playback idempotently. Supports expectedSessionId and ifIdle guards.",
			InputSchema: obj(map[string]any{"expectedSessionId": sessMin0, "ifIdle": boolProp}),
		},
		{
			Name:        "pause",
			Description: "Pause active playback idempotently. Supports optional expectedSessionId guard.",
			InputSchema: obj(map[string]any{"expectedSessionId": sessMin0}),
		},
		{
			Name:        "stop",
			Description: "Stop playback and cancel any pending connection. Supports optional expectedSessionId guard.",
			InputSchema: obj(map[string]any{"expectedSessionId": sessMin0}),
		},
		{
			Name:        "seek_relative",
			Description: "Seek relative to the current podcast position by deltaMs (negative rewinds, positive skips forward). Pass sessionId/expectedSessionId to prevent affecting a new episode.",
			InputSchema: obj(map[string]any{
				"deltaMs":           map[string]any{"type": "integer", "description": "Signed offset in milliseconds"},
				"sessionId":         sessMin0,
				"expectedSessionId": sessMin0,
			}, "deltaMs"),
		},
		{
			Name:        "seek_to",
			Description: "Seek to an absolute position in milliseconds on the active podcast episode.",
			InputSchema: obj(map[string]any{
				"positionMs":        sessMin0,
				"sessionId":         sessMin0,
				"expectedSessionId": sessMin0,
			}, "positionMs"),
		},
		{
			Name:        "set_rate",
			Description: "Set podcast playback speed (0.5 to 3.0). Persists podcastSpeed matching UI [ / ].",
			InputSchema: obj(map[string]any{
				"rate":              map[string]any{"type": "number", "minimum": 0.5, "maximum": 3.0},
				"expectedSessionId": sessMin0,
			}, "rate"),
		},
		{
			Name:        "set_volume",
			Description: "Set live playback volume (0 to 100). Persists volume preference and updates muted when volume is 0.",
			InputSchema: obj(map[string]any{
				"volume":            intRange(0, 100, -1, ""),
				"expectedSessionId": sessMin0,
			}, "volume"),
		},
		{
			Name:        "set_muted",
			Description: "Explicitly mute or unmute live playback. Unmuting at volume 0 restores the previous non-zero volume.",
			InputSchema: obj(map[string]any{
				"muted":             boolProp,
				"expectedSessionId": sessMin0,
			}, "muted"),
		},
		{
			Name:        "play_station",
			Description: "Play a radio station by stationUuid. Supports expectedSessionId and ifIdle guards.",
			InputSchema: obj(map[string]any{
				"stationUuid":       strProp(""),
				"expectedSessionId": sessMin0,
				"ifIdle":            boolProp,
			}, "stationUuid"),
		},
		{
			Name:        "get_sleep_timer",
			Description: "Get the current sleep timer state (mode: off|timer|end, deadlineMs, remainingMs, generation, expired).",
			InputSchema: emptySchema,
		},
		{
			Name:        "set_sleep_timer",
			Description: "Set a countdown sleep timer (minutes: 1..1440) or stop at the end of the active podcast episode (endOfEpisode: true, optional expectedSessionId).",
			InputSchema: obj(map[string]any{
				"minutes":           intRange(1, maxSleepTimerMinutes, -1, ""),
				"endOfEpisode":      boolProp,
				"expectedSessionId": intRange(1, 0, -1, ""),
			}),
		},
		{
			Name:        "cancel_sleep_timer",
			Description: "Cancel the active sleep timer idempotently. Optionally guard with expectedGeneration from get_sleep_timer.",
			InputSchema: obj(map[string]any{"expectedGeneration": sessMin0}),
		},

		// Library write tools
		{
			Name:        "add_favorite",
			Description: "Add a station to favorites by stationUuid.",
			InputSchema: stationSchema,
		},
		{
			Name:        "remove_favorite",
			Description: "Remove a station from favorites by stationUuid.",
			InputSchema: stationSchema,
		},
		{
			Name:        "queue_add",
			Description: "Append a podcast episode to the Up Next queue.",
			InputSchema: epSchema,
		},
		{
			Name:        "queue_play_next",
			Description: "Insert a podcast episode to play next in the Up Next queue.",
			InputSchema: epSchema,
		},
		{
			Name:        "queue_move",
			Description: "Move a queued podcast episode to a 0-based index.",
			InputSchema: obj(map[string]any{"episodeId": strProp(""), "toIndex": sessMin0}, "episodeId", "toIndex"),
		},
		{
			Name:        "queue_remove",
			Description: "Remove a podcast episode from the Up Next queue.",
			InputSchema: epSchema,
		},
		{
			Name:        "queue_clear",
			Description: "Clear all episodes from the podcast Up Next queue. May allow completed downloads to become eligible for per-show auto-cleanup.",
			InputSchema: emptySchema,
		},

		// Download control tools
		{
			Name:        "download_enqueue",
			Description: "Idempotently enqueue a subscribed podcast episode for offline download (or resume paused/failed/cancelled/stale downloads). Returns already_queued, already_downloading, or already_complete without restarting active or valid completed downloads.",
			InputSchema: epSchema,
		},
		{
			Name:        "download_pause",
			Description: "Pause a queued or active podcast episode download while keeping partial staging data. Leaves already-complete or already-paused downloads unchanged.",
			InputSchema: epSchema,
		},
		{
			Name:        "download_cancel",
			Description: "Cancel an incomplete podcast episode download and discard partial staging data. Never deletes valid completed offline audio files.",
			InputSchema: epSchema,
		},
	}...)
}

func (m *mcpServer) serve(ctx context.Context, stdin io.Reader, stdout io.Writer) (retErr error) {
	serveCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader := bufio.NewReaderSize(stdin, 64*1024)
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	// Keep local commands ordered. Slow queries have a separate bounded lane
	// so saturation never puts playback commands behind a network request.
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var writeErr error
	write := func(resp jsonRPCResponse) error {
		mu.Lock()
		defer mu.Unlock()
		if writeErr == nil {
			writeErr = enc.Encode(resp)
			if writeErr != nil {
				cancel()
			}
		}
		return writeErr
	}
	// A pipe can close stdin while still reading replies. Drain accepted
	// requests on clean EOF, but interrupt outstanding IPC on failure.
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
		if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
			if err := write(jsonRPCResponse{
				JSONRPC: "2.0",
				Error:   &jsonRPCError{Code: -32700, Message: "parse error"},
			}); err != nil {
				return err
			}
			continue
		}
		// Notifications carry no id and expect no reply.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		var call struct {
			Name string `json:"name"`
		}
		if req.Method == "tools/call" && json.Unmarshal(req.Params, &call) == nil {
			spec := methods[toolMethods[call.Name]]
			if spec.slow {
				select {
				case slots <- struct{}{}:
					wg.Go(func() {
						defer func() { <-slots }()
						_ = write(m.handleRequest(serveCtx, req))
					})
				default:
					if err := write(jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: mcpToolResult(nil, NewError(CodeRateLimited, "too many pending queries"))}); err != nil {
						return err
					}
				}
				continue
			}
		}
		resp := m.handleRequest(serveCtx, req)
		if err := write(resp); err != nil {
			return err
		}
	}
}

func (m *mcpServer) handleRequest(ctx context.Context, req jsonRPCRequest) jsonRPCResponse {
	switch req.Method {
	case "initialize":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{},
				},
				"serverInfo": map[string]any{
					"name":    "radio-desktop",
					"version": buildinfo.Version(),
				},
			},
		}
	case "ping":
		return jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": m.allTools(),
			},
		}
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &call); err != nil {
			return jsonRPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &jsonRPCError{Code: -32602, Message: "invalid tools/call params"},
			}
		}
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  m.invokeTool(ctx, call.Name, call.Arguments),
		}
	default:
		return jsonRPCResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &jsonRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func mcpToolResult(data any, apiErr *APIError) map[string]any {
	if apiErr != nil {
		payload, _ := json.Marshal(map[string]any{"error": apiErr})
		return map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": string(payload)}},
		}
	}
	if raw, ok := data.(json.RawMessage); ok && len(raw) > 0 {
		return map[string]any{
			"isError":           false,
			"structuredContent": raw,
			"content":           []map[string]any{{"type": "text", "text": string(raw)}},
		}
	}
	payload, _ := json.Marshal(data)
	return map[string]any{
		"isError":           false,
		"structuredContent": json.RawMessage(payload),
		"content":           []map[string]any{{"type": "text", "text": string(payload)}},
	}
}

func (m *mcpServer) invokeTool(ctx context.Context, name string, rawArgs json.RawMessage) map[string]any {
	rpcMethod, ok := toolMethods[name]
	if !ok {
		return mcpToolResult(nil, NewError(CodeUnsupported, "unknown tool"))
	}
	var rpcParams any

	switch name {
	case "get_playback", "get_capabilities":
		if err := DecodeParams(rawArgs, &struct{}{}); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		if name == "get_playback" {
			break
		}
		var hello HelloResult
		if _, err := m.client.Call(ctx, rpcMethod, nil, &hello); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		return mcpToolResult(struct {
			HelloResult
			// Kept for clients that check these six legacy keys.
			Permissions map[string]bool `json:"permissions"`
		}{hello, map[string]bool{
			"playback":      true,
			"transcription": true,
			"downloads":     true,
			"libraryWrites": true,
			"discovery":     true,
			"subscriptions": true,
		}}, nil)
	case "list_podcast_categories", "get_podcast_charts", "list_channel_shows", "discover_podcast":
		p, err := DecodeBrowseParams(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "play_url", "play_transient_episode":
		p, err := DecodeTemporaryPlay(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "get_station", "list_station_countries", "list_station_languages", "list_station_tags", "get_catalog_status", "sync_catalog", "add_custom_station", "remove_custom_station", "remove_station_history", "clear_station_history":
		p, err := DecodeRadioRequest(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "list_bookmarks", "add_bookmark", "edit_bookmark", "delete_bookmark":
		p, err := DecodeBookmarkRequest(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "refresh_feeds", "unsubscribe_feed", "get_feed_settings", "update_feed_settings":
		p, err := DecodeFeedMaintenance(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "save_episode", "mark_episodes", "dismiss_inbox":
		p, err := DecodeLibraryOpRequest(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "update_settings":
		p, err := DecodeSettingsUpdate(rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "download_remove":
		var p EpisodeParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		if strings.TrimSpace(p.EpisodeID) == "" {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, "episodeId is required"))
		}
		rpcParams = p
	case "queue_clear", "get_download_stats", "get_settings":
		if err := DecodeParams(rawArgs, &struct{}{}); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = &struct{}{}
	case "get_sleep_timer", "set_sleep_timer", "cancel_sleep_timer":
		p, err := DecodeSleepRequest(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "get_speech_task", "cancel_speech_task", "setup_speech_runtime", "prepare_speech_model", "install_speech_model", "verify_speech_model", "remove_speech_model":
		p, err := DecodeSpeechParams(rpcMethod, rawArgs)
		if err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "speech_doctor", "list_speech_models", "get_transcription_status",
		"start_transcription", "cancel_transcription", "fetch_feed_transcript",
		"resolve_link", "search_transcripts", "play_episode", "search_podcasts",
		"preview_podcast", "subscribe_podcast", "list_feeds", "get_feed", "get_episode", "search_episodes":
		switch name {
		case "speech_doctor", "list_speech_models":
			rpcParams = &struct{}{}
		case "start_transcription", "cancel_transcription", "fetch_feed_transcript", "get_transcription_status", "get_episode":
			rpcParams = &EpisodeParams{}
		case "resolve_link":
			rpcParams = &LinkParams{}
		case "search_transcripts":
			rpcParams = &TranscriptSearchParams{}
		case "play_episode":
			rpcParams = &PlayEpisodeParams{}
		case "search_podcasts":
			rpcParams = &DirectoryParams{}
		case "preview_podcast":
			rpcParams = &CandidateParams{}
		case "subscribe_podcast":
			rpcParams = &PreviewParams{}
		case "list_feeds":
			rpcParams = &SearchParams{}
		case "get_feed":
			rpcParams = &FeedParams{}
		case "search_episodes":
			rpcParams = &EpisodeSearchParams{}
		}
		if err := DecodeParams(rawArgs, rpcParams); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		if p, ok := rpcParams.(*EpisodeParams); ok && strings.TrimSpace(p.EpisodeID) == "" {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, "episodeId required"))
		}
		// omitempty would otherwise turn an explicitly empty ID list into an unscoped scan.
		if p, ok := rpcParams.(*TranscriptSearchParams); ok && p.EpisodeIDs != nil && len(p.EpisodeIDs) == 0 {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, "episodeIds must not be empty"))
		}
		if p, ok := rpcParams.(*EpisodeSearchParams); ok {
			if err := p.Validate(); err != nil {
				return mcpToolResult(nil, toAPIError(err))
			}
			rpcMethod = p.Method()
		}
	case "search_stations", "list_favorites", "list_queue":
		var p SearchParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "get_transcript":
		var p TranscriptQueryParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "set_volume":
		var p VolumeCommandParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		if p.Volume == nil || *p.Volume < 0 || *p.Volume > 100 {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, "volume must be an integer between 0 and 100"))
		}
		rpcParams = p
	case "set_muted":
		var p MuteCommandParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		if p.Muted == nil {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, "muted boolean is required"))
		}
		rpcParams = p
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
		expected := args.ExpectedSessionID
		if expected == nil {
			expected = args.SessionID
		}
		rpcParams = PlaybackCommandParams{
			ExpectedSessionID: expected,
			IfIdle:            args.IfIdle,
			DeltaMs:           args.DeltaMs,
			PositionMs:        args.PositionMs,
			Rate:              args.Rate,
			StationUUID:       args.StationUUID,
		}
	case "add_favorite", "remove_favorite":
		var p FavoriteMutationParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "queue_add", "queue_play_next", "queue_move", "queue_remove":
		var p QueueMutationParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		rpcParams = p
	case "list_downloads":
		var p DownloadListParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		if !IsValidDownloadStateFilter(p.State) {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, fmt.Sprintf("invalid state %q (expected queued|downloading|paused|cancelled|failed|complete|stale)", p.State)))
		}
		rpcParams = p
	case "get_download", "download_enqueue", "download_pause", "download_cancel":
		var p DownloadEpisodeParams
		if err := DecodeParams(rawArgs, &p); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		if strings.TrimSpace(p.EpisodeID) == "" {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, "episodeId is required"))
		}
		rpcParams = p
	default:
		return mcpToolResult(nil, NewError(CodeUnsupported, name))
	}

	var result json.RawMessage
	if _, err := m.client.Call(ctx, rpcMethod, rpcParams, &result); err != nil {
		return mcpToolResult(nil, toAPIError(err))
	}
	return mcpToolResult(result, nil)
}
