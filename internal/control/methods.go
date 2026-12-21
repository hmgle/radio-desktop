package control

import (
	"maps"
	"slices"
	"time"
)

// The map literal makes duplicate RPC keys a compile error. Capability names
// retain the v1 groups and aliases, independently of MCP permissions.
type methodSpec struct {
	capability string
	tool       string
	tier       string
	timeout    time.Duration
	slow       bool
}

func local(capability, tool, tier string) methodSpec {
	return methodSpec{capability: capability, tool: tool, tier: tier, timeout: 5 * time.Second}
}

func slow(capability, tool, tier string, timeout time.Duration) methodSpec {
	return methodSpec{capability: capability, tool: tool, tier: tier, timeout: timeout, slow: true}
}

var methods = map[string]methodSpec{
	"hello":  local("", "get_capabilities", "readonly"),
	"status": local("playback", "get_playback", "readonly"),
	// Streaming bypasses unary dispatch and its deadline. Neither follow
	// nor the non-idempotent toggle is exposed as an MCP tool.
	"status.follow":        {capability: "status.follow"},
	"playback.toggle":      local("playback", "", ""),
	"playback.play":        local("playback", "play", "playback"),
	"playback.pause":       local("playback", "pause", "playback"),
	"playback.stop":        local("playback", "stop", "playback"),
	"playback.seek":        local("playback", "seek_relative", "playback"),
	"playback.seek_to":     local("playback", "seek_to", "playback"),
	"playback.rate":        local("playback", "set_rate", "playback"),
	"bookmarks.list":       local("bookmarks.list", "list_bookmarks", "readonly"),
	"bookmarks.add":        local("bookmarks.add", "add_bookmark", "write"),
	"bookmarks.edit":       local("bookmarks.edit", "edit_bookmark", "write"),
	"bookmarks.delete":     local("bookmarks.delete", "delete_bookmark", "write"),
	"links.resolve":        local("links.resolve", "resolve_link", "readonly"),
	"stations.search":      local("stations.search", "search_stations", "readonly"),
	"stations.play":        local("stations.play", "play_station", "playback"),
	"favorites.list":       local("favorites", "list_favorites", "readonly"),
	"favorites.add":        local("favorites", "add_favorite", "write"),
	"favorites.remove":     local("favorites", "remove_favorite", "write"),
	"feeds.list":           local("feeds.list", "list_feeds", "readonly"),
	"feeds.get":            local("feeds.get", "get_feed", "readonly"),
	"episodes.search":      local("episodes.search", "search_episodes", "readonly"),
	"episodes.query":       local("episodes.query", "search_episodes", "readonly"),
	"episodes.get":         local("episodes.get", "get_episode", "readonly"),
	"episodes.play":        local("episodes.play", "play_episode", "playback"),
	"queue.list":           local("queue", "list_queue", "readonly"),
	"queue.add":            local("queue", "queue_add", "write"),
	"queue.play_next":      local("queue", "queue_play_next", "write"),
	"queue.move":           local("queue", "queue_move", "write"),
	"queue.remove":         local("queue", "queue_remove", "write"),
	"downloads.list":       local("downloads", "list_downloads", "readonly"),
	"downloads.status":     local("downloads", "get_download", "readonly"),
	"downloads.enqueue":    local("downloads", "download_enqueue", "download"),
	"downloads.pause":      local("downloads", "download_pause", "download"),
	"downloads.cancel":     local("downloads", "download_cancel", "download"),
	"speech.models":        local("speech.models", "list_speech_models", "readonly"),
	"speech.doctor":        slow("speech.doctor", "speech_doctor", "readonly", 90*time.Second),
	"transcription.status": local("transcription.status", "get_transcription_status", "readonly"),
	"transcription.cancel": local("transcription.cancel", "cancel_transcription", "transcription"),
	"transcription.start":  slow("transcription.start", "start_transcription", "transcription", 90*time.Second),
	"transcription.fetch":  slow("transcription.fetch", "fetch_feed_transcript", "transcription", 90*time.Second),
	"transcript.get":       local("transcript.read", "get_transcript", "readonly"),
	"transcript.search":    slow("transcript.search", "search_transcripts", "readonly", 20*time.Second),
	"podcasts.search":      slow("podcasts.search", "search_podcasts", "discovery", 30*time.Second),
	"podcasts.preview":     slow("podcasts.preview", "preview_podcast", "discovery", 65*time.Second),
	"podcasts.subscribe":   slow("podcasts.subscribe", "subscribe_podcast", "subscriptions", 65*time.Second),
}

var toolMethods = func() map[string]string {
	out := make(map[string]string)
	for method, spec := range methods {
		// search_episodes selects the filtered variant after argument validation.
		if spec.tool != "" && method != "episodes.query" {
			out[spec.tool] = method
		}
	}
	return out
}()

func methodTimeout(method string) time.Duration {
	if spec, ok := methods[method]; ok {
		return spec.timeout
	}
	return 5 * time.Second
}

// MethodCapabilities returns a fresh, deterministic v1 hello list. Guards
// describe behavior shared across methods and have no standalone RPC.
func MethodCapabilities() []string {
	names := map[string]bool{"guards.session": true, "guards.ifIdle": true}
	for _, spec := range methods {
		if spec.capability != "" {
			names[spec.capability] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// RegisteredMethods lists all wire methods, including the status stream.
func RegisteredMethods() []string { return slices.Sorted(maps.Keys(methods)) }
