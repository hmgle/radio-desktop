package control

import (
	"maps"
	"slices"
	"time"
)

// The map literal makes duplicate RPC keys a compile error. Capability names
// retain the v1 groups and aliases.
type methodSpec struct {
	capability string
	tool       string
	timeout    time.Duration
	slow       bool
}

func local(capability, tool string) methodSpec {
	return methodSpec{capability: capability, tool: tool, timeout: 5 * time.Second}
}

func slow(capability, tool string, timeout time.Duration) methodSpec {
	return methodSpec{capability: capability, tool: tool, timeout: timeout, slow: true}
}

var methods = map[string]methodSpec{
	"hello":  local("", "get_capabilities"),
	"status": local("playback", "get_playback"),
	// Streaming bypasses unary dispatch and its deadline. Neither follow
	// nor the non-idempotent toggle is exposed as an MCP tool.
	"status.follow":          {capability: "status.follow"},
	"playback.toggle":        local("playback", ""),
	"playback.play":          local("playback", "play"),
	"playback.pause":         local("playback", "pause"),
	"playback.stop":          local("playback", "stop"),
	"playback.seek":          local("playback", "seek_relative"),
	"playback.seek_to":       local("playback", "seek_to"),
	"playback.rate":          local("playback", "set_rate"),
	"playback.volume":        local("playback.volume", "set_volume"),
	"playback.mute":          local("playback.mute", "set_muted"),
	"settings.get":           local("settings.get", "get_settings"),
	"settings.update":        local("settings.update", "update_settings"),
	"sleep.get":              local("sleep", "get_sleep_timer"),
	"sleep.set":              local("sleep", "set_sleep_timer"),
	"sleep.cancel":           local("sleep", "cancel_sleep_timer"),
	"bookmarks.list":         local("bookmarks.list", "list_bookmarks"),
	"bookmarks.add":          local("bookmarks.add", "add_bookmark"),
	"bookmarks.edit":         local("bookmarks.edit", "edit_bookmark"),
	"bookmarks.delete":       local("bookmarks.delete", "delete_bookmark"),
	"links.resolve":          local("links.resolve", "resolve_link"),
	"stations.get":           local("stations.get", "get_station"),
	"stations.countries":     local("stations.countries", "list_station_countries"),
	"stations.languages":     local("stations.languages", "list_station_languages"),
	"stations.tags":          local("stations.tags", "list_station_tags"),
	"catalog.status":         local("catalog.status", "get_catalog_status"),
	"catalog.sync":           local("catalog.sync", "sync_catalog"),
	"stations.custom.add":    local("stations.custom.add", "add_custom_station"),
	"stations.custom.remove": local("stations.custom.remove", "remove_custom_station"),
	"history.remove":         local("history.remove", "remove_station_history"),
	"history.clear":          local("history.clear", "clear_station_history"),
	"podcasts.categories":    local("podcasts.categories", "list_podcast_categories"),
	"podcasts.charts":        slow("podcasts.charts", "get_podcast_charts", 30*time.Second),
	"podcasts.channel_shows": slow("podcasts.channel_shows", "list_channel_shows", 30*time.Second),
	"podcasts.discover":      slow("podcasts.discover", "discover_podcast", 65*time.Second),

	"stations.play_url":       local("stations.play_url", "play_url"),
	"episodes.play_transient": local("episodes.play_transient", "play_transient_episode"),

	"stations.search":        local("stations.search", "search_stations"),
	"stations.play":          local("stations.play", "play_station"),
	"favorites.list":         local("favorites", "list_favorites"),
	"favorites.add":          local("favorites", "add_favorite"),
	"favorites.remove":       local("favorites", "remove_favorite"),
	"feeds.list":             local("feeds.list", "list_feeds"),
	"feeds.refresh":          slow("feeds.refresh", "refresh_feeds", 5*time.Minute),
	"feeds.unsubscribe":      local("feeds.unsubscribe", "unsubscribe_feed"),
	"feeds.settings.get":     local("feeds.settings.get", "get_feed_settings"),
	"feeds.settings.update":  local("feeds.settings.update", "update_feed_settings"),
	"feeds.get":              local("feeds.get", "get_feed"),
	"episodes.search":        local("episodes.search", "search_episodes"),
	"episodes.query":         local("episodes.query", "search_episodes"),
	"episodes.get":           local("episodes.get", "get_episode"),
	"episodes.play":          local("episodes.play", "play_episode"),
	"episodes.save":          local("episodes.save", "save_episode"),
	"episodes.mark":          local("episodes.mark", "mark_episodes"),
	"episodes.dismiss_inbox": local("episodes.dismiss_inbox", "dismiss_inbox"),
	"queue.list":             local("queue", "list_queue"),
	"queue.add":              local("queue", "queue_add"),
	"queue.play_next":        local("queue", "queue_play_next"),
	"queue.move":             local("queue", "queue_move"),
	"queue.remove":           local("queue", "queue_remove"),
	"queue.clear":            local("queue.clear", "queue_clear"),
	"downloads.stats":        slow("downloads.stats", "get_download_stats", 30*time.Second),
	"downloads.remove":       slow("downloads.remove", "download_remove", 30*time.Second),
	"downloads.list":         local("downloads", "list_downloads"),
	"downloads.status":       local("downloads", "get_download"),
	"downloads.enqueue":      local("downloads", "download_enqueue"),
	"downloads.pause":        local("downloads", "download_pause"),
	"downloads.cancel":       local("downloads", "download_cancel"),
	"speech.task.status":     local("speech.task.status", "get_speech_task"),
	"speech.task.cancel":     local("speech.task.cancel", "cancel_speech_task"),
	"speech.runtime.setup":   local("speech.runtime.setup", "setup_speech_runtime"),
	"speech.model.prepare":   local("speech.model.prepare", "prepare_speech_model"),
	"speech.model.install":   local("speech.model.install", "install_speech_model"),
	"speech.model.verify":    slow("speech.model.verify", "verify_speech_model", 180*time.Second),
	"speech.model.remove":    slow("speech.model.remove", "remove_speech_model", 30*time.Second),
	"speech.models":          local("speech.models", "list_speech_models"),
	"speech.doctor":          slow("speech.doctor", "speech_doctor", 90*time.Second),
	"transcription.status":   local("transcription.status", "get_transcription_status"),
	"transcription.cancel":   local("transcription.cancel", "cancel_transcription"),
	"transcription.start":    slow("transcription.start", "start_transcription", 90*time.Second),
	"transcription.fetch":    slow("transcription.fetch", "fetch_feed_transcript", 90*time.Second),
	"transcript.get":         local("transcript.read", "get_transcript"),
	"transcript.search":      slow("transcript.search", "search_transcripts", 20*time.Second),
	"podcasts.search":        slow("podcasts.search", "search_podcasts", 30*time.Second),
	"podcasts.preview":       slow("podcasts.preview", "preview_podcast", 65*time.Second),
	"podcasts.subscribe":     slow("podcasts.subscribe", "subscribe_podcast", 65*time.Second),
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

var cachedMethodCapabilities = func() []string {
	names := map[string]bool{"guards.session": true, "guards.ifIdle": true}
	for _, spec := range methods {
		if spec.capability != "" {
			names[spec.capability] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}()

var cachedRegisteredMethods = slices.Sorted(maps.Keys(methods))

// MethodCapabilities returns the deterministic v1 hello list (precomputed once).
func MethodCapabilities() []string {
	return slices.Clone(cachedMethodCapabilities)
}

// RegisteredMethods lists all wire methods, including the status stream.
func RegisteredMethods() []string { return slices.Clone(cachedRegisteredMethods) }
