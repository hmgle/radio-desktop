package control

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"radio-desktop/internal/model"
)

type methodSpec struct {
	capability string
	tool       string
	timeout    time.Duration
	slow       bool
	decode     func(json.RawMessage) (any, error)
}

func decEmpty(raw json.RawMessage) (any, error) { return &struct{}{}, DecodeParams(raw, &struct{}{}) }
func decOf[T any](raw json.RawMessage) (any, error) {
	var p T
	return p, DecodeParams(raw, &p)
}
func decPtrOf[T any](raw json.RawMessage) (any, error) {
	var p T
	return &p, DecodeParams(raw, &p)
}
func decValid[T interface{ Validate() error }](raw json.RawMessage) (any, error) {
	var p T
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	return p, p.Validate()
}
func decPtrValid[T interface{ Validate() error }](raw json.RawMessage) (any, error) {
	var p T
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	return &p, p.Validate()
}
func decByMethod[T any](fn func(string, json.RawMessage) (T, error), method string) func(json.RawMessage) (any, error) {
	return func(raw json.RawMessage) (any, error) { return fn(method, raw) }
}
func loc(cap, tool string, dec func(json.RawMessage) (any, error)) methodSpec {
	return methodSpec{capability: cap, tool: tool, timeout: 5 * time.Second, decode: dec}
}
func slw(cap, tool string, t time.Duration, dec func(json.RawMessage) (any, error)) methodSpec {
	return methodSpec{capability: cap, tool: tool, timeout: t, slow: true, decode: dec}
}

var methods = map[string]methodSpec{
	"hello":                   loc("", "get_capabilities", decEmpty),
	"status":                  loc("playback", "get_playback", decEmpty),
	"status.follow":           {capability: "status.follow"},
	"playback.toggle":         loc("playback", "", nil),
	"playback.play":           loc("playback", "play", nil),
	"playback.pause":          loc("playback", "pause", nil),
	"playback.stop":           loc("playback", "stop", nil),
	"playback.seek":           loc("playback", "seek_relative", nil),
	"playback.seek_to":        loc("playback", "seek_to", nil),
	"playback.rate":           loc("playback", "set_rate", nil),
	"playback.volume":         loc("playback.volume", "set_volume", decVolume),
	"playback.mute":           loc("playback.mute", "set_muted", decMute),
	"settings.get":            loc("settings.get", "get_settings", decEmpty),
	"settings.update":         loc("settings.update", "update_settings", func(r json.RawMessage) (any, error) { return DecodeSettingsUpdate(r) }),
	"sleep.get":               loc("sleep", "get_sleep_timer", decEmpty),
	"sleep.set":               loc("sleep", "set_sleep_timer", decPtrValid[SleepSetParams]),
	"sleep.cancel":            loc("sleep", "cancel_sleep_timer", decPtrOf[SleepCancelParams]),
	"bookmarks.list":          loc("bookmarks.list", "list_bookmarks", decPtrValid[BookmarkListParams]),
	"bookmarks.add":           loc("bookmarks.add", "add_bookmark", decPtrValid[BookmarkAddParams]),
	"bookmarks.edit":          loc("bookmarks.edit", "edit_bookmark", decPtrValid[BookmarkEditParams]),
	"bookmarks.delete":        loc("bookmarks.delete", "delete_bookmark", decPtrValid[BookmarkDeleteParams]),
	"links.resolve":           loc("links.resolve", "resolve_link", decOf[LinkParams]),
	"stations.get":            loc("stations.get", "get_station", decStationID),
	"stations.countries":      loc("stations.countries", "list_station_countries", decFacet),
	"stations.languages":      loc("stations.languages", "list_station_languages", decFacet),
	"stations.tags":           loc("stations.tags", "list_station_tags", decFacet),
	"catalog.status":          loc("catalog.status", "get_catalog_status", decEmpty),
	"catalog.sync":            loc("catalog.sync", "sync_catalog", decEmpty),
	"stations.custom.add":     loc("stations.custom.add", "add_custom_station", decCustomStation),
	"stations.custom.remove":  loc("stations.custom.remove", "remove_custom_station", decStationID),
	"history.remove":          loc("history.remove", "remove_station_history", decStationID),
	"history.clear":           loc("history.clear", "clear_station_history", decEmpty),
	"podcasts.categories":     loc("podcasts.categories", "list_podcast_categories", decEmpty),
	"podcasts.charts":         slw("podcasts.charts", "get_podcast_charts", 30*time.Second, decByMethod(DecodeBrowseParams, "podcasts.charts")),
	"podcasts.channel_shows":  slw("podcasts.channel_shows", "list_channel_shows", 30*time.Second, decByMethod(DecodeBrowseParams, "podcasts.channel_shows")),
	"podcasts.discover":       slw("podcasts.discover", "discover_podcast", 65*time.Second, decByMethod(DecodeBrowseParams, "podcasts.discover")),
	"stations.play_url":       loc("stations.play_url", "play_url", decByMethod(DecodeTemporaryPlay, "stations.play_url")),
	"episodes.play_transient": loc("episodes.play_transient", "play_transient_episode", decByMethod(DecodeTemporaryPlay, "episodes.play_transient")),
	"stations.search":         loc("stations.search", "search_stations", decOf[SearchParams]),
	"stations.play":           loc("stations.play", "play_station", nil),
	"favorites.list":          loc("favorites", "list_favorites", decOf[SearchParams]),
	"favorites.add":           loc("favorites", "add_favorite", decOf[FavoriteMutationParams]),
	"favorites.remove":        loc("favorites", "remove_favorite", decOf[FavoriteMutationParams]),
	"feeds.list":              loc("feeds.list", "list_feeds", decOf[SearchParams]),
	"feeds.refresh":           slw("feeds.refresh", "refresh_feeds", 5*time.Minute, decByMethod(DecodeFeedMaintenance, "feeds.refresh")),
	"feeds.unsubscribe":       loc("feeds.unsubscribe", "unsubscribe_feed", decByMethod(DecodeFeedMaintenance, "feeds.unsubscribe")),
	"feeds.settings.get":      loc("feeds.settings.get", "get_feed_settings", decByMethod(DecodeFeedMaintenance, "feeds.settings.get")),
	"feeds.settings.update":   loc("feeds.settings.update", "update_feed_settings", decByMethod(DecodeFeedMaintenance, "feeds.settings.update")),
	"feeds.get":               loc("feeds.get", "get_feed", decOf[FeedParams]),
	"episodes.search":         loc("episodes.search", "search_episodes", decValid[EpisodeSearchParams]),
	"episodes.query":          loc("episodes.query", "search_episodes", decValid[EpisodeSearchParams]),
	"episodes.get":            loc("episodes.get", "get_episode", decEpID),
	"episodes.play":           loc("episodes.play", "play_episode", decValid[PlayEpisodeParams]),
	"episodes.save":           loc("episodes.save", "save_episode", decPtrValid[EpisodeSaveParams]),
	"episodes.mark":           loc("episodes.mark", "mark_episodes", decPtrValid[EpisodeMarkParams]),
	"episodes.dismiss_inbox":  loc("episodes.dismiss_inbox", "dismiss_inbox", decPtrValid[EpisodeDismissInboxParams]),
	"queue.list":              loc("queue", "list_queue", decOf[SearchParams]),
	"queue.add":               loc("queue", "queue_add", decOf[QueueMutationParams]),
	"queue.play_next":         loc("queue", "queue_play_next", decOf[QueueMutationParams]),
	"queue.move":              loc("queue", "queue_move", decOf[QueueMutationParams]),
	"queue.remove":            loc("queue", "queue_remove", decOf[QueueMutationParams]),
	"queue.clear":             loc("queue.clear", "queue_clear", decEmpty),
	"downloads.stats":         slw("downloads.stats", "get_download_stats", 30*time.Second, decEmpty),
	"downloads.remove":        slw("downloads.remove", "download_remove", 30*time.Second, decEpID),
	"downloads.list":          loc("downloads", "list_downloads", decDlList),
	"downloads.status":        loc("downloads", "get_download", decDlEp),
	"downloads.enqueue":       loc("downloads", "download_enqueue", decDlEp),
	"downloads.pause":         loc("downloads", "download_pause", decDlEp),
	"downloads.cancel":        loc("downloads", "download_cancel", decDlEp),
	"speech.task.status":      loc("speech.task.status", "get_speech_task", decEmpty),
	"speech.task.cancel":      loc("speech.task.cancel", "cancel_speech_task", decEmpty),
	"speech.runtime.setup":    loc("speech.runtime.setup", "setup_speech_runtime", decEmpty),
	"speech.model.prepare":    loc("speech.model.prepare", "prepare_speech_model", decByMethod(DecodeSpeechParams, "speech.model.prepare")),
	"speech.model.install":    loc("speech.model.install", "install_speech_model", decByMethod(DecodeSpeechParams, "speech.model.install")),
	"speech.model.verify":     slw("speech.model.verify", "verify_speech_model", 180*time.Second, decByMethod(DecodeSpeechParams, "speech.model.verify")),
	"speech.model.remove":     slw("speech.model.remove", "remove_speech_model", 30*time.Second, decByMethod(DecodeSpeechParams, "speech.model.remove")),
	"speech.models":           loc("speech.models", "list_speech_models", decEmpty),
	"speech.doctor":           slw("speech.doctor", "speech_doctor", 90*time.Second, decEmpty),
	"transcription.status":    loc("transcription.status", "get_transcription_status", decEpID),
	"transcription.cancel":    loc("transcription.cancel", "cancel_transcription", decEpID),
	"transcription.start":     slw("transcription.start", "start_transcription", 90*time.Second, decEpID),
	"transcription.fetch":     slw("transcription.fetch", "fetch_feed_transcript", 90*time.Second, decEpID),
	"transcript.get":          loc("transcript.read", "get_transcript", decOf[TranscriptQueryParams]),
	"transcript.search":       slw("transcript.search", "search_transcripts", 20*time.Second, decTranscriptSearch),
	"podcasts.search":         slw("podcasts.search", "search_podcasts", 30*time.Second, decOf[DirectoryParams]),
	"podcasts.preview":        slw("podcasts.preview", "preview_podcast", 65*time.Second, decOf[CandidateParams]),
	"podcasts.subscribe":      slw("podcasts.subscribe", "subscribe_podcast", 65*time.Second, decOf[PreviewParams]),
}

var toolMethods = func() map[string]string {
	out := make(map[string]string, len(methods))
	for m, spec := range methods {
		if spec.tool != "" && m != "episodes.query" {
			out[spec.tool] = m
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

var (
	cachedMethodCapabilities = func() []string {
		names := map[string]bool{"guards.session": true, "guards.ifIdle": true}
		for _, spec := range methods {
			if spec.capability != "" {
				names[spec.capability] = true
			}
		}
		return slices.Sorted(maps.Keys(names))
	}()
	cachedRegisteredMethods = slices.Sorted(maps.Keys(methods))
	structFieldCache        sync.Map
	rawMessageType          = reflect.TypeFor[json.RawMessage]()
	nullLiteral             = []byte("null")
)

func MethodCapabilities() []string { return slices.Clone(cachedMethodCapabilities) }
func RegisteredMethods() []string  { return slices.Clone(cachedRegisteredMethods) }

func structFieldIndex(t reflect.Type) map[string][]int {
	if v, ok := structFieldCache.Load(t); ok {
		return v.(map[string][]int)
	}
	fields := map[string][]int{}
	collectStructFields(t, nil, fields)
	actual, _ := structFieldCache.LoadOrStore(t, fields)
	return actual.(map[string][]int)
}

func collectStructFields(t reflect.Type, prefix []int, out map[string][]int) {
	var embeds []struct {
		typ reflect.Type
		idx []int
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if (!f.IsExported() && !f.Anonymous) || tag == "-" {
			continue
		}
		idx := append(slices.Clone(prefix), i)
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" && f.Type.Kind() == reflect.Struct {
			embeds = append(embeds, struct {
				typ reflect.Type
				idx []int
			}{f.Type, idx})
			continue
		}
		if name == "" {
			name = f.Name
		}
		if _, exists := out[name]; !exists {
			out[name] = idx
		}
	}
	for _, e := range embeds {
		collectStructFields(e.typ, e.idx, out)
	}
}

func DecodeParams(raw json.RawMessage, dst any) error { _, err := decodeParamsCount(raw, dst); return err }

func decodeParamsCount(raw json.RawMessage, dst any) (int, error) {
	bad := NewError(CodeInvalidArgument, "invalid or unknown argument")
	if len(raw) == 0 {
		return 0, nil
	}
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() || rv.Elem().Kind() != reflect.Struct {
		return 0, bad
	}
	rv = rv.Elem()
	fields := structFieldIndex(rv.Type())
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return 0, bad
	}
	var seen map[string]bool
	count := 0
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return 0, bad
		}
		if seen == nil {
			seen = make(map[string]bool, 4)
		} else if seen[key] {
			return 0, bad
		}
		seen[key] = true
		idx, ok := fields[key]
		if !ok {
			return 0, bad
		}
		var val json.RawMessage
		if dec.Decode(&val) != nil {
			return 0, bad
		}
		trimmed := bytes.TrimSpace(val)
		if len(trimmed) == 0 || bytes.Equal(trimmed, nullLiteral) {
			return 0, bad
		}
		fv := rv.FieldByIndex(idx)
		if fv.Type() == rawMessageType {
			fv.SetBytes(trimmed)
		} else if json.Unmarshal(trimmed, fv.Addr().Interface()) != nil {
			return 0, bad
		}
		count++
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return 0, bad
	}
	if _, err := dec.Token(); err != io.EOF {
		return 0, bad
	}
	return count, nil
}

func decodePatch(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return invalidArgument("non-empty patch required")
	}
	if n, err := decodeParamsCount(raw, dst); err != nil {
		return err
	} else if n == 0 {
		return invalidArgument("non-empty patch required")
	}
	return nil
}

func decodeSettingsPatch(raw json.RawMessage) (model.SettingsPatch, error) {
	var patch model.SettingsPatch
	return patch, decodePatch(raw, &patch)
}

func DecodeMethod(method string, raw json.RawMessage) (any, error) { return decodeMethodParams(method, raw) }

func decodeMethodParams(method string, raw json.RawMessage) (any, error) {
	if spec, ok := methods[method]; ok && spec.decode != nil {
		return spec.decode(raw)
	}
	return nil, NewError(CodeUnsupported, method)
}

func decEpID(raw json.RawMessage) (any, error) {
	var p EpisodeParams
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.EpisodeID) == "" {
		return nil, invalidArgument("episodeId is required")
	}
	return p, nil
}

func decDlEp(raw json.RawMessage) (any, error) {
	v, err := decEpID(raw)
	if err != nil {
		return nil, err
	}
	return DownloadEpisodeParams{EpisodeID: v.(EpisodeParams).EpisodeID}, nil
}

func decVolume(raw json.RawMessage) (any, error) {
	var p VolumeCommandParams
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	if p.Volume == nil || *p.Volume < 0 || *p.Volume > 100 {
		return nil, invalidArgument("volume must be an integer between 0 and 100")
	}
	return p, nil
}

func decMute(raw json.RawMessage) (any, error) {
	var p MuteCommandParams
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	if p.Muted == nil {
		return nil, invalidArgument("muted boolean is required")
	}
	return p, nil
}

func decDlList(raw json.RawMessage) (any, error) {
	var p DownloadListParams
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	if !IsValidDownloadStateFilter(p.State) {
		return nil, invalidArgument("invalid state")
	}
	return p, nil
}

func decTranscriptSearch(raw json.RawMessage) (any, error) {
	var p TranscriptSearchParams
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	if p.EpisodeIDs != nil && len(p.EpisodeIDs) == 0 {
		return nil, invalidArgument("episodeIds must not be empty")
	}
	return p, nil
}

func decStationID(raw json.RawMessage) (any, error) {
	var p FavoriteMutationParams
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	return validateStationID(p)
}

func decCustomStation(raw json.RawMessage) (any, error) {
	var p CustomStationParams
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	return validateCustomStation(p)
}

func decFacet(raw json.RawMessage) (any, error) {
	p := FacetParams{Limit: 50}
	if err := DecodeParams(raw, &p); err != nil {
		return nil, err
	}
	return validateFacetParams(p)
}

func validateStationID(p FavoriteMutationParams) (FavoriteMutationParams, error) {
	if p.StationUUID = strings.TrimSpace(p.StationUUID); p.StationUUID == "" {
		return p, invalidArgument("stationUuid required")
	}
	return p, nil
}

func validateCustomStation(p CustomStationParams) (CustomStationParams, error) {
	p.Name, p.URL, p.Homepage = strings.TrimSpace(p.Name), strings.TrimSpace(p.URL), strings.TrimSpace(p.Homepage)
	if p.Name == "" || !validStreamURL(p.URL) || (p.Homepage != "" && !validStreamURL(p.Homepage)) {
		return p, invalidArgument("expected name, HTTP(S) stream URL and optional HTTP(S) homepage")
	}
	return p, nil
}

func validateFacetParams(p FacetParams) (FacetParams, error) {
	switch p.Source {
	case "", "all", "favorites", "history", "custom":
	default:
		return p, invalidArgument("invalid station source")
	}
	if p.Limit < 1 || p.Limit > 200 || p.Offset < 0 {
		return p, invalidArgument("expected limit 1..200 and nonnegative offset")
	}
	return p, nil
}

func DecodeBookmarkRequest(method string, raw json.RawMessage) (BookmarkRequest, error) {
	if !strings.HasPrefix(method, "bookmarks.") {
		return nil, NewError(CodeUnsupported, "unsupported bookmark method")
	}
	v, err := decodeMethodParams(method, raw)
	if err != nil {
		return nil, err
	}
	return v.(BookmarkRequest), nil
}

func DecodeLibraryOpRequest(method string, raw json.RawMessage) (LibraryOpRequest, error) {
	switch method {
	case "episodes.save", "episodes.mark", "episodes.dismiss_inbox":
		v, err := decodeMethodParams(method, raw)
		if err != nil {
			return nil, err
		}
		return v.(LibraryOpRequest), nil
	}
	return nil, NewError(CodeUnsupported, "unsupported library operation")
}

func DecodeSleepRequest(method string, raw json.RawMessage) (any, error) {
	if !strings.HasPrefix(method, "sleep.") {
		return nil, NewError(CodeUnsupported, "unsupported sleep method")
	}
	return decodeMethodParams(method, raw)
}

func DecodeSpeechParams(method string, raw json.RawMessage) (SpeechModelParams, error) {
	var p SpeechModelParams
	switch method {
	case "speech.task.status", "speech.task.cancel", "speech.runtime.setup":
		return p, DecodeParams(raw, &struct{}{})
	case "speech.model.prepare", "speech.model.install", "speech.model.verify", "speech.model.remove":
		if err := DecodeParams(raw, &p); err != nil {
			return p, err
		}
		return p, p.validate(method)
	}
	return p, NewError(CodeUnsupported, "unsupported speech method")
}

func DecodeBrowseParams(method string, raw json.RawMessage) (any, error) {
	var p any
	switch method {
	case "podcasts.categories":
		p = &struct{}{}
	case "podcasts.charts":
		p = &ChartParams{Limit: 25}
	case "podcasts.channel_shows":
		p = &ChannelParams{Limit: 50}
	case "podcasts.discover":
		p = &DiscoverParams{}
	default:
		return nil, invalidArgument("unknown discovery method")
	}
	if err := DecodeParams(raw, p); err != nil {
		return nil, err
	}
	return p, validateBrowse(p)
}

func DecodeRadioRequest(method string, raw json.RawMessage) (any, error) {
	switch method {
	case "catalog.status", "catalog.sync", "history.clear":
		return struct{}{}, DecodeParams(raw, &struct{}{})
	case "stations.get", "stations.custom.remove", "history.remove", "stations.custom.add",
		"stations.countries", "stations.languages", "stations.tags":
		return decodeMethodParams(method, raw)
	}
	return nil, invalidArgument("unknown radio command")
}

func DecodeFeedMaintenance(method string, raw json.RawMessage) (FeedMaintenanceParams, error) {
	var p FeedMaintenanceParams
	var rawPatch json.RawMessage
	if method == "feeds.settings.update" {
		var args struct {
			FeedParams
			Patch json.RawMessage `json:"patch"`
		}
		if err := DecodeParams(raw, &args); err != nil {
			return p, err
		}
		p.FeedID, rawPatch = args.FeedID, args.Patch
	} else {
		var id FeedParams
		if err := DecodeParams(raw, &id); err != nil {
			return p, err
		}
		p.FeedID = id.FeedID
	}
	return p, p.validate(method, rawPatch)
}

func DecodeSettingsUpdate(raw json.RawMessage) (SettingsParams, error) {
	var p struct {
		Patch json.RawMessage `json:"patch"`
	}
	if err := DecodeParams(raw, &p); err != nil {
		return SettingsParams{}, err
	}
	patch, err := decodeSettingsPatch(p.Patch)
	return SettingsParams{Patch: patch}, err
}

func validateStreamParams(p StreamParams) (StreamParams, error) {
	if p.URL = strings.TrimSpace(p.URL); !validStreamURL(p.URL) {
		return p, invalidArgument("expected HTTP(S) stream URL")
	}
	return p, validatePlayPosition(p.ExpectedSessionID, nil)
}

func validateTransientParams(p TransientParams, rawChapters []json.RawMessage) (TransientParams, error) {
	if p.URL = strings.TrimSpace(p.URL); p.URL == "" {
		return p, invalidArgument("url or playbackId required")
	}
	for _, v := range []string{p.URL, p.FeedURL, p.SubscriptionURL, p.FeedImage, p.Website, p.ChaptersURL} {
		if v == "" {
			continue
		}
		if u, err := url.Parse(v); err != nil || u.User != nil || !validStreamURL(v) {
			return p, invalidArgument("expected HTTP(S) podcast URLs without credentials")
		}
	}
	if p.DurationMs < 0 || p.DurationMs > 1<<53-1 || p.Bytes < 0 || p.Bytes > 1<<53-1 {
		return p, invalidArgument("invalid durationMs or bytes")
	}
	for _, chapter := range rawChapters {
		var ch struct {
			Title      string `json:"title"`
			PositionMs *int64 `json:"positionMs"`
		}
		if err := DecodeParams(chapter, &ch); err != nil || ch.PositionMs == nil || *ch.PositionMs < 0 || *ch.PositionMs > 1<<53-1 {
			return p, invalidArgument("invalid chapter")
		}
	}
	return p, validatePlayPosition(p.ExpectedSessionID, p.StartAtMs)
}

func DecodeTemporaryPlay(method string, raw json.RawMessage) (any, error) {
	if method == "stations.play_url" {
		var p StreamParams
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		return validateStreamParams(p)
	}
	var form struct {
		TransientParams
		PlaybackID *string `json:"playbackId"`
	}
	if err := DecodeParams(raw, &form); err != nil {
		return nil, err
	}
	if form.PlaybackID != nil {
		var p PlaybackIDParams
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		if p.PlaybackID = strings.TrimSpace(p.PlaybackID); p.PlaybackID == "" {
			return nil, invalidArgument("playbackId required")
		}
		return p, validatePlayPosition(p.ExpectedSessionID, p.StartAtMs)
	}
	var rawChapters []json.RawMessage
	if form.Chapters != nil {
		var payload struct {
			Chapters []json.RawMessage `json:"chapters"`
		}
		if json.Unmarshal(raw, &payload) != nil {
			return nil, invalidArgument("invalid chapters")
		}
		rawChapters = payload.Chapters
	}
	return validateTransientParams(form.TransientParams, rawChapters)
}
