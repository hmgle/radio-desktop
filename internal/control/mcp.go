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
	return append(podcastTools(), []mcpToolDef{
		{
			Name:        "get_capabilities",
			Description: "Inspect the running app’s capabilities. All MCP tools are enabled by default.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		},
		// Read-only tools
		{
			Name:        "get_playback",
			Description: "Get current Radio Desktop playback status (media kind, title, state, positionMs, durationMs, rate, capabilities, sessionId).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		},
		{
			Name:        "search_stations",
			Description: "Search local radio station catalog with bounded pagination (returns public metadata only, no stream URLs).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":  map[string]any{"type": "string", "description": "Search query matching station name, country, language, or tags"},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 20},
					"offset": map[string]any{"type": "integer", "minimum": 0, "default": 0},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "list_favorites",
			Description: "List favorited radio stations with bounded pagination.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":  map[string]any{"type": "string"},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
					"offset": map[string]any{"type": "integer", "minimum": 0, "default": 0},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "list_queue",
			Description: "List episodes in the podcast Up Next queue with bounded pagination.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
					"offset": map[string]any{"type": "integer", "minimum": 0, "default": 0},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "list_downloads",
			Description: "List podcast offline downloads with bounded pagination and optional state filter (omits enclosure URLs and local file paths).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"state": map[string]any{
						"type":        "string",
						"enum":        []string{"queued", "downloading", "paused", "cancelled", "failed", "complete", "stale"},
						"description": "Optional download state filter",
					},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
					"offset": map[string]any{"type": "integer", "minimum": 0, "default": 0},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "get_download",
			Description: "Get offline download status and progress for one subscribed podcast episode by episodeId (omits enclosure URLs and local file paths).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string"},
				},
				"required":             []string{"episodeId"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "get_transcript",
			Description: "Read a strictly read-only bounded slice of already-cached podcast captions/subtitles (never starts ASR or modifies playback progress).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string", "description": "Episode ID (defaults to active podcast episode)"},
					"fromMs":    map[string]any{"type": "integer", "minimum": 0, "description": "Window start in milliseconds"},
					"toMs":      map[string]any{"type": "integer", "minimum": 1, "description": "Window end in milliseconds"},
					"aroundMs":  map[string]any{"type": "integer", "minimum": 0, "description": "Center timestamp in milliseconds"},
					"windowMs":  map[string]any{"type": "integer", "minimum": 1000, "maximum": 600000, "description": "Window width in milliseconds around aroundMs or current position"},
					"limit":     map[string]any{"type": "integer", "minimum": 1, "maximum": 1000, "default": 100},
					"offset":    map[string]any{"type": "integer", "minimum": 0, "default": 0},
				},
				"additionalProperties": false,
			},
		},

		// Playback tools
		{
			Name:        "play",
			Description: "Start or resume playback idempotently. Supports expectedSessionId and ifIdle guards.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
					"ifIdle":            map[string]any{"type": "boolean"},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "pause",
			Description: "Pause active playback idempotently. Supports optional expectedSessionId guard.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "stop",
			Description: "Stop playback and cancel any pending connection. Supports optional expectedSessionId guard.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "seek_relative",
			Description: "Seek relative to the current podcast position by deltaMs (negative rewinds, positive skips forward). Pass sessionId/expectedSessionId to prevent affecting a new episode.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"deltaMs":           map[string]any{"type": "integer", "description": "Signed offset in milliseconds"},
					"sessionId":         map[string]any{"type": "integer", "minimum": 0},
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
				},
				"required":             []string{"deltaMs"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "seek_to",
			Description: "Seek to an absolute position in milliseconds on the active podcast episode.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"positionMs":        map[string]any{"type": "integer", "minimum": 0},
					"sessionId":         map[string]any{"type": "integer", "minimum": 0},
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
				},
				"required":             []string{"positionMs"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "set_rate",
			Description: "Set podcast playback speed (0.5 to 3.0). Persists podcastSpeed matching UI [ / ].",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"rate":              map[string]any{"type": "number", "minimum": 0.5, "maximum": 3.0},
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
				},
				"required":             []string{"rate"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "set_volume",
			Description: "Set live playback volume (0 to 100). Persists volume preference and updates muted when volume is 0.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"volume":            map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
				},
				"required":             []string{"volume"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "set_muted",
			Description: "Explicitly mute or unmute live playback. Unmuting at volume 0 restores the previous non-zero volume.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"muted":             map[string]any{"type": "boolean"},
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
				},
				"required":             []string{"muted"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "play_station",
			Description: "Play a radio station by stationUuid. Supports expectedSessionId and ifIdle guards.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"stationUuid":       map[string]any{"type": "string"},
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 0},
					"ifIdle":            map[string]any{"type": "boolean"},
				},
				"required":             []string{"stationUuid"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "get_sleep_timer",
			Description: "Get the current sleep timer state (mode: off|timer|end, deadlineMs, remainingMs, generation, expired).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		},
		{
			Name:        "set_sleep_timer",
			Description: "Set a countdown sleep timer (minutes: 1..1440) or stop at the end of the active podcast episode (endOfEpisode: true, optional expectedSessionId).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"minutes":           map[string]any{"type": "integer", "minimum": 1, "maximum": maxSleepTimerMinutes},
					"endOfEpisode":      map[string]any{"type": "boolean"},
					"expectedSessionId": map[string]any{"type": "integer", "minimum": 1},
				},
				"additionalProperties": false,
			},
		},
		{
			Name:        "cancel_sleep_timer",
			Description: "Cancel the active sleep timer idempotently. Optionally guard with expectedGeneration from get_sleep_timer.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"expectedGeneration": map[string]any{"type": "integer", "minimum": 0},
				},
				"additionalProperties": false,
			},
		},

		// Library write tools
		{
			Name:        "add_favorite",
			Description: "Add a station to favorites by stationUuid.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"stationUuid": map[string]any{"type": "string"},
				},
				"required":             []string{"stationUuid"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "remove_favorite",
			Description: "Remove a station from favorites by stationUuid.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"stationUuid": map[string]any{"type": "string"},
				},
				"required":             []string{"stationUuid"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "queue_add",
			Description: "Append a podcast episode to the Up Next queue.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string"},
				},
				"required":             []string{"episodeId"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "queue_play_next",
			Description: "Insert a podcast episode to play next in the Up Next queue.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string"},
				},
				"required":             []string{"episodeId"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "queue_move",
			Description: "Move a queued podcast episode to a 0-based index.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string"},
					"toIndex":   map[string]any{"type": "integer", "minimum": 0},
				},
				"required":             []string{"episodeId", "toIndex"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "queue_remove",
			Description: "Remove a podcast episode from the Up Next queue.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string"},
				},
				"required":             []string{"episodeId"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "queue_clear",
			Description: "Clear all episodes from the podcast Up Next queue. May allow completed downloads to become eligible for per-show auto-cleanup.",
			InputSchema: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},

		// Download control tools
		{
			Name:        "download_enqueue",
			Description: "Idempotently enqueue a subscribed podcast episode for offline download (or resume paused/failed/cancelled/stale downloads). Returns already_queued, already_downloading, or already_complete without restarting active or valid completed downloads.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string"},
				},
				"required":             []string{"episodeId"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "download_pause",
			Description: "Pause a queued or active podcast episode download while keeping partial staging data. Leaves already-complete or already-paused downloads unchanged.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string"},
				},
				"required":             []string{"episodeId"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "download_cancel",
			Description: "Cancel an incomplete podcast episode download and discard partial staging data. Never deletes valid completed offline audio files.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"episodeId": map[string]any{"type": "string"},
				},
				"required":             []string{"episodeId"},
				"additionalProperties": false,
			},
		},
	}...)
}

func (m *mcpServer) serve(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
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
		}
		return writeErr
	}
	defer wg.Wait()

	for {
		line, err := readBoundedLine(reader, MaxMessageBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				wg.Wait()
				return writeErr
			}
			return err
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var req jsonRPCRequest
		if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
			_ = write(jsonRPCResponse{
				JSONRPC: "2.0",
				Error:   &jsonRPCError{Code: -32700, Message: "parse error"},
			})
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
						_ = write(m.handleRequest(ctx, req))
					})
				default:
					if err := write(jsonRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: mcpToolResult(nil, NewError(CodeRateLimited, "too many pending queries"))}); err != nil {
						return err
					}
				}
				continue
			}
		}
		resp := m.handleRequest(ctx, req)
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
					"version": "0.7.5",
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
	payload, _ := json.Marshal(data)
	return map[string]any{
		"isError":           false,
		"structuredContent": data,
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
	case "get_capabilities":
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
	case "get_playback": // No parameters.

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
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			if err := json.Unmarshal(rawArgs, &p); err != nil {
				return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
			}
		}
		rpcParams = p
	case "get_transcript":
		var p TranscriptQueryParams
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			if err := json.Unmarshal(rawArgs, &p); err != nil {
				return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
			}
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
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			if err := json.Unmarshal(rawArgs, &args); err != nil {
				return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
			}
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
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
		}
		rpcParams = p
	case "queue_add", "queue_play_next", "queue_move", "queue_remove":
		var p QueueMutationParams
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
		}
		rpcParams = p
	case "list_downloads":
		var p DownloadListParams
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			if err := json.Unmarshal(rawArgs, &p); err != nil {
				return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
			}
		}
		if !IsValidDownloadStateFilter(p.State) {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, fmt.Sprintf("invalid state %q (expected queued|downloading|paused|cancelled|failed|complete|stale)", p.State)))
		}
		rpcParams = p
	case "get_download", "download_enqueue", "download_pause", "download_cancel":
		var p DownloadEpisodeParams
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			if err := json.Unmarshal(rawArgs, &p); err != nil {
				return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
			}
		}
		if strings.TrimSpace(p.EpisodeID) == "" {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, "episodeId is required"))
		}
		rpcParams = p
	default:
		return mcpToolResult(nil, NewError(CodeUnsupported, name))
	}

	var result any
	if _, err := m.client.Call(ctx, rpcMethod, rpcParams, &result); err != nil {
		return mcpToolResult(nil, toAPIError(err))
	}
	return mcpToolResult(result, nil)
}
