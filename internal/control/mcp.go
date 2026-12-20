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
	Transport          Transport
	Stdin              io.Reader
	Stdout             io.Writer
	Stderr             io.Writer
	Identity           Identity
	AllowPlayback      bool
	AllowLibraryWrites bool
	AllowTranscription bool
	AllowDownloads     bool
	AllowDiscovery     bool
	AllowSubscriptions bool
}

type mcpToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Tier        string         `json:"-"`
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
		case "--allow-playback":
			opts.AllowPlayback = true
		case "--allow-library-writes":
			opts.AllowLibraryWrites = true
		case "--allow-discovery":
			opts.AllowDiscovery = true
		case "--allow-subscriptions":
			opts.AllowSubscriptions = true
		case "--allow-transcription":
			opts.AllowTranscription = true
		case "--allow-downloads":
			opts.AllowDownloads = true
		case "-h", "--help":
			fmt.Fprint(stderr, `Usage: radio-desktop mcp [--allow-playback] [--allow-library-writes] [--allow-downloads] [--allow-transcription] [--allow-discovery] [--allow-subscriptions]

Runs an MCP stdio server backed by Radio Desktop's local control IPC.
By default only read-only tools are exposed. Pass --allow-playback to enable
explicit playback controls (no toggle), --allow-library-writes to enable
favorites and queue edits, and --allow-downloads to enable podcast download
enqueue, pause, and cancel actions. --allow-discovery enables Apple search
and public feed previews. --allow-subscriptions enables writes by preview ID.
--allow-transcription permits fetching feed captions and starting or cancelling
local ASR. Model installation and removal remain in the desktop app.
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

	srv := &mcpServer{
		client:             NewClient(tr),
		allowPlayback:      opts.AllowPlayback,
		allowLibraryWrites: opts.AllowLibraryWrites,
		allowTranscription: opts.AllowTranscription,
		allowDownloads:     opts.AllowDownloads,
		allowDiscovery:     opts.AllowDiscovery,
		allowSubscriptions: opts.AllowSubscriptions,
	}
	if err := srv.serve(context.Background(), stdin, stdout); err != nil {
		fmt.Fprintf(stderr, "radio-desktop mcp: %v\n", err)
		return 1
	}
	return 0
}

type mcpServer struct {
	client             *Client
	allowPlayback      bool
	allowLibraryWrites bool
	allowTranscription bool
	allowDownloads     bool
	allowDiscovery     bool
	allowSubscriptions bool
}

func (m *mcpServer) allTools() []mcpToolDef {
	return append(podcastTools(), []mcpToolDef{
		{
			Name:        "get_capabilities",
			Description: "Inspect running app capabilities and this MCP server's enabled permissions.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
			Tier:        "readonly",
		},
		// Read-only tier (default)
		{
			Name:        "get_playback",
			Description: "Get current Radio Desktop playback status (media kind, title, state, positionMs, durationMs, rate, capabilities, sessionId).",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
			Tier:        "readonly",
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
			Tier: "readonly",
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
			Tier: "readonly",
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
			Tier: "readonly",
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
			Tier: "readonly",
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
			Tier: "readonly",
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
			Tier: "readonly",
		},

		// Playback tier (--allow-playback; explicit idempotent controls, no toggle)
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
			Tier: "playback",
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
			Tier: "playback",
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
			Tier: "playback",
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
			Tier: "playback",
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
			Tier: "playback",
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
			Tier: "playback",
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
			Tier: "playback",
		},

		// Library write tier (--allow-library-writes)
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
			Tier: "write",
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
			Tier: "write",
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
			Tier: "write",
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
			Tier: "write",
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
			Tier: "write",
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
			Tier: "write",
		},

		// Download control tier (--allow-downloads; separate from --allow-library-writes because downloads initiate network transfers, disk writes, and quota enforcement)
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
			Tier: "download",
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
			Tier: "download",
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
			Tier: "download",
		},
	}...)
}

func (m *mcpServer) isTierPermitted(tier string) bool {
	switch tier {
	case "readonly":
		return true
	case "playback":
		return m.allowPlayback
	case "write":
		return m.allowLibraryWrites
	case "discovery":
		return m.allowDiscovery
	case "subscriptions":
		return m.allowSubscriptions
	case "transcription":
		return m.allowTranscription
	case "download":
		return m.allowDownloads
	default:
		return false
	}
}

func (m *mcpServer) visibleTools() []mcpToolDef {
	all := m.allTools()
	out := make([]mcpToolDef, 0, len(all))
	for _, t := range all {
		if m.isTierPermitted(t.Tier) {
			out = append(out, t)
		}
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
			switch call.Name {
			case "search_podcasts", "preview_podcast", "subscribe_podcast", "search_transcripts",
				"speech_doctor", "start_transcription", "fetch_feed_transcript":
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
				"tools": m.visibleTools(),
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
	tool, ok := m.findTool(name)
	if !ok {
		return mcpToolResult(nil, NewError(CodeUnsupported, "unknown tool"))
	}
	if !m.isTierPermitted(tool.Tier) {
		flag := "--allow-playback"
		switch tool.Tier {
		case "discovery":
			flag = "--allow-discovery"
		case "subscriptions":
			flag = "--allow-subscriptions"
		case "write":
			flag = "--allow-library-writes"
		case "transcription":
			flag = "--allow-transcription"
		case "download":
			flag = "--allow-downloads"
		}
		return mcpToolResult(nil, NewError(CodePermissionDenied, fmt.Sprintf("tool %q requires %s", name, flag)))
	}

	var rpcMethod string
	var rpcParams any

	switch name {
	case "get_capabilities":
		var hello HelloResult
		if _, err := m.client.Call(ctx, "hello", nil, &hello); err != nil {
			return mcpToolResult(nil, toAPIError(err))
		}
		return mcpToolResult(struct {
			HelloResult
			Permissions map[string]bool `json:"permissions"`
		}{hello, map[string]bool{
			"playback":      m.allowPlayback,
			"transcription": m.allowTranscription,
			"downloads":     m.allowDownloads,
			"libraryWrites": m.allowLibraryWrites,
			"discovery":     m.allowDiscovery,
			"subscriptions": m.allowSubscriptions,
		}}, nil)
	case "get_playback":
		rpcMethod = "status"
	case "speech_doctor", "list_speech_models", "get_transcription_status",
		"start_transcription", "cancel_transcription", "fetch_feed_transcript",
		"resolve_link", "search_transcripts", "play_episode", "search_podcasts",
		"preview_podcast", "subscribe_podcast", "list_feeds", "get_feed", "get_episode", "search_episodes":
		switch name {
		case "speech_doctor":
			rpcMethod, rpcParams = "speech.doctor", &struct{}{}
		case "list_speech_models":
			rpcMethod, rpcParams = "speech.models", &struct{}{}
		case "start_transcription":
			rpcMethod, rpcParams = "transcription.start", &EpisodeParams{}
		case "cancel_transcription":
			rpcMethod, rpcParams = "transcription.cancel", &EpisodeParams{}
		case "fetch_feed_transcript":
			rpcMethod, rpcParams = "transcription.fetch", &EpisodeParams{}
		case "get_transcription_status":
			rpcMethod, rpcParams = "transcription.status", &EpisodeParams{}
		case "resolve_link":
			rpcMethod, rpcParams = "links.resolve", &LinkParams{}
		case "search_transcripts":
			rpcMethod, rpcParams = "transcript.search", &TranscriptSearchParams{}
		case "play_episode":
			rpcMethod, rpcParams = "episodes.play", &PlayEpisodeParams{}
		case "search_podcasts":
			rpcMethod, rpcParams = "podcasts.search", &DirectoryParams{}
		case "preview_podcast":
			rpcMethod, rpcParams = "podcasts.preview", &CandidateParams{}
		case "subscribe_podcast":
			rpcMethod, rpcParams = "podcasts.subscribe", &PreviewParams{}
		case "list_feeds":
			rpcMethod, rpcParams = "feeds.list", &SearchParams{}
		case "get_feed":
			rpcMethod, rpcParams = "feeds.get", &FeedParams{}
		case "get_episode":
			rpcMethod, rpcParams = "episodes.get", &EpisodeParams{}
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
		switch name {
		case "search_stations":
			rpcMethod = "stations.search"
		case "list_favorites":
			rpcMethod = "favorites.list"
		case "list_queue":
			rpcMethod = "queue.list"
		}
	case "get_transcript":
		var p TranscriptQueryParams
		if len(rawArgs) > 0 && string(rawArgs) != "null" {
			if err := json.Unmarshal(rawArgs, &p); err != nil {
				return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
			}
		}
		rpcMethod = "transcript.get"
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
		switch name {
		case "play":
			rpcMethod = "playback.play"
		case "pause":
			rpcMethod = "playback.pause"
		case "stop":
			rpcMethod = "playback.stop"
		case "seek_relative":
			rpcMethod = "playback.seek"
		case "seek_to":
			rpcMethod = "playback.seek_to"
		case "set_rate":
			rpcMethod = "playback.rate"
		case "play_station":
			rpcMethod = "stations.play"
		}
	case "add_favorite", "remove_favorite":
		var p FavoriteMutationParams
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
		}
		if name == "add_favorite" {
			rpcMethod = "favorites.add"
		} else {
			rpcMethod = "favorites.remove"
		}
		rpcParams = p
	case "queue_add", "queue_play_next", "queue_move", "queue_remove":
		var p QueueMutationParams
		if err := json.Unmarshal(rawArgs, &p); err != nil {
			return mcpToolResult(nil, NewError(CodeInvalidArgument, err.Error()))
		}
		rpcMethod = strings.Replace(name, "_", ".", 1)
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
		rpcMethod = "downloads.list"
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
		switch name {
		case "get_download":
			rpcMethod = "downloads.status"
		case "download_enqueue":
			rpcMethod = "downloads.enqueue"
		case "download_pause":
			rpcMethod = "downloads.pause"
		case "download_cancel":
			rpcMethod = "downloads.cancel"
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
