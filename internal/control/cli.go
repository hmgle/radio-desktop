package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"unicode"
)

type CLIOptions struct {
	Transport      Transport
	Stdout, Stderr io.Writer
	Identity       Identity
}

func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func defaultWriters(stdout, stderr io.Writer) (io.Writer, io.Writer) {
	return pick[io.Writer](stdout != nil, stdout, os.Stdout), pick[io.Writer](stderr != nil, stderr, os.Stderr)
}
func resolveTransport(tr Transport, id Identity, stderr io.Writer) (Transport, error) {
	if tr != nil {
		return tr, nil
	}
	if id.Identifier == "" && id.Name == "" {
		id = DefaultIdentity()
	}
	return ResolveDefaultTransport(id, stderr)
}

func RunCLI(args []string, opts CLIOptions) int {
	stdout, stderr := defaultWriters(opts.Stdout, opts.Stderr)
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printCLIHelp(stdout)
		return 0
	}
	jsonOut, cleaned := false, make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == "--json" {
			if jsonOut {
				return writeCLIError(stdout, stderr, true, NewError(CodeInvalidArgument, "duplicate --json"), 2)
			}
			jsonOut = true
			continue
		}
		cleaned = append(cleaned, args[i])
		if cleaned[0] == "bookmarks" && (args[i] == "--note" || args[i] == "-note") && i+1 < len(args) {
			i++
			cleaned = append(cleaned, args[i])
		}
	}
	if len(cleaned) == 0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "missing command"), 2)
	}
	tr, err := resolveTransport(opts.Transport, opts.Identity, stderr)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInternalError, "cannot initialize control transport"), 1)
	}
	client := NewClient(tr)
	defer client.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cleaned[0] == "status" && len(cleaned) > 1 {
		for _, a := range cleaned[1:] {
			if a != "--follow" && a != "-f" {
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown flag %q", a)), 2)
			}
		}
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		if err := client.FollowStatus(ctx, func(st PlaybackStatus) error {
			if jsonOut {
				return enc.Encode(st)
			}
			_, err := fmt.Fprintln(stdout, formatStatusLine(st))
			return err
		}); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		return 0
	}

	method, params, err := parseCLIArgs(cleaned)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	var raw json.RawMessage
	if _, err := client.Call(ctx, method, params, &raw); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		_, _ = stdout.Write(append(raw, '\n'))
		return 0
	}
	if err := formatCLIOutput(stdout, method, params, raw); err != nil {
		return writeCLIError(stdout, stderr, false, toAPIError(err), 1)
	}
	return 0
}

type cliFlagOpts struct {
	aliases                                         map[string]string
	allow, posTime, nonEmpty, positive, nonNeg, lit map[string]bool
	singleDash                                      bool
	onRaw                                           func(name, val string) error
}

func flagSet(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}
func camelToKebab(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) && i > 0 && (unicode.IsLower(rune(s[i-1])) || (i+1 < len(s) && unicode.IsLower(rune(s[i+1])))) {
			b.WriteByte('-')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func parseFlagsInto(args []string, dst any, opts cliFlagOpts) ([]string, map[string]bool, error) {
	rv := reflect.ValueOf(dst).Elem()
	fields := structFieldIndex(rv.Type())
	byFlag := make(map[string][]int, len(fields)+len(opts.aliases))
	for k, idx := range fields {
		if kebab := camelToKebab(k); opts.allow == nil || opts.allow[kebab] {
			byFlag[kebab] = idx
		}
	}
	for f, k := range opts.aliases {
		if idx, ok := fields[k]; ok {
			byFlag[f] = idx
		}
	}
	seen, pos := map[string]bool{}, []string(nil)
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			return append(pos, args...), seen, nil
		}
		rawFlag := ""
		if strings.HasPrefix(arg, "--") {
			rawFlag = arg[2:]
		} else if opts.singleDash && len(arg) > 1 && arg[0] == '-' {
			rawFlag = arg[1:]
		} else {
			pos = append(pos, arg)
			continue
		}
		name, val, assigned := strings.Cut(rawFlag, "=")
		idx, ok := byFlag[name]
		if !ok {
			return nil, nil, invalidArgument("unknown flag --" + name)
		}
		fv := rv.FieldByIndex(idx)
		if seen[name] && !(fv.Kind() == reflect.Slice && fv.Type().Elem().Kind() == reflect.String) {
			return nil, nil, invalidArgument("duplicate flag --" + name)
		}
		seen[name] = true
		if !assigned {
			if fv.Kind() == reflect.Bool {
				val = "true"
			} else if len(args) > 0 && (opts.lit[name] || !strings.HasPrefix(args[0], "--")) {
				val, args = args[0], args[1:]
			} else {
				return nil, nil, invalidArgument("missing value for --" + name)
			}
		}
		if opts.onRaw != nil && opts.onRaw(name, val) != nil {
			return nil, nil, invalidArgument("invalid --" + name)
		}
		if err := setFlagValue(fv, name, val, opts); err != nil {
			return nil, nil, err
		}
	}
	return pos, seen, nil
}

func setFlagValue(fv reflect.Value, name, val string, opts cliFlagOpts) error {
	bad := invalidArgument("invalid --" + name)
	if fv.Kind() == reflect.Pointer {
		elem := reflect.New(fv.Type().Elem())
		if err := setFlagValue(elem.Elem(), name, val, opts); err != nil {
			return err
		}
		fv.Set(elem)
		return nil
	}
	switch fv.Kind() {
	case reflect.Bool:
		b, err := strconv.ParseBool(val)
		if err != nil {
			return bad
		}
		fv.SetBool(b)
	case reflect.String:
		if opts.nonEmpty[name] && strings.TrimSpace(val) == "" {
			return bad
		}
		fv.SetString(val)
	case reflect.Int:
		v, err := strconv.Atoi(val)
		if err != nil || (opts.positive[name] && v <= 0) || (opts.nonNeg[name] && v < 0) {
			return bad
		}
		fv.SetInt(int64(v))
	case reflect.Int64:
		var (
			v   int64
			err error
		)
		if opts.posTime[name] {
			v, err = ParsePositionMs(val)
		} else {
			v, err = strconv.ParseInt(val, 10, 64)
		}
		if err != nil {
			return bad
		}
		fv.SetInt(v)
	case reflect.Uint64:
		v, err := strconv.ParseUint(val, 10, 64)
		if err != nil {
			return bad
		}
		fv.SetUint(v)
	case reflect.Slice:
		if fv.Type().Elem().Kind() == reflect.String {
			if strings.TrimSpace(val) == "" {
				return bad
			}
			fv.Set(reflect.Append(fv, reflect.ValueOf(val)))
			return nil
		}
		if json.Unmarshal([]byte(val), fv.Addr().Interface()) != nil {
			return bad
		}
	default:
		return bad
	}
	return nil
}

func patchFlag(args []string) json.RawMessage {
	if len(args) == 2 && args[0] == "--patch" {
		return json.RawMessage(args[1])
	}
	if len(args) == 1 {
		if v, ok := strings.CutPrefix(args[0], "--patch="); ok {
			return json.RawMessage(v)
		}
	}
	return nil
}
func parsePodcastArgs(args []string) (string, any, error) { return parseCLIArgs(args) }

type oneArgSpec struct {
	method string
	noDash bool
	build  func(string) (any, error)
}

func oneStation(id string) (any, error) {
	p := FavoriteMutationParams{id}
	return p, validateStationIDPtr(&p)
}
func oneEpisode(id string) (any, error)  { return EpisodeParams{id}, nil }
func oneQueue(id string) (any, error)    { return QueueMutationParams{EpisodeID: id}, nil }
func oneDownload(id string) (any, error) { return DownloadEpisodeParams{id}, nil }
func oneSave(saved bool) func(string) (any, error) {
	return func(id string) (any, error) { p := EpisodeSaveParams{id, &saved}; return p, p.Validate() }
}

var (
	cliBadArg    = invalidArgument("invalid command or arguments (see ctl --help)")
	sessionAlias = map[string]string{"session-id": "expectedSessionId"}
	pageOpts     = cliFlagOpts{allow: flagSet("limit", "offset"), positive: flagSet("limit"), nonNeg: flagSet("offset")}
	noArgMethods = map[string]string{
		"capabilities": "hello", "status": "status", "sleep.get": "sleep.get", "queue.clear": "queue.clear",
		"catalog.status": "catalog.status", "catalog.sync": "catalog.sync", "history.clear": "history.clear",
		"settings.get": "settings.get", "downloads.stats": "downloads.stats", "speech.doctor": "speech.doctor",
		"speech.models": "speech.models", "podcasts.categories": "podcasts.categories",
		"speech.task.status": "speech.task.status", "speech.task.cancel": "speech.task.cancel", "speech.runtime.setup": "speech.runtime.setup",
	}
	oneArgMethods = map[string]oneArgSpec{
		"resolve":      {"links.resolve", true, func(v string) (any, error) { return LinkParams{v}, nil }},
		"stations.get": {"stations.get", false, oneStation}, "history.remove": {"history.remove", false, oneStation},
		"favorites.add": {"favorites.add", false, oneStation}, "favorites.remove": {"favorites.remove", false, oneStation},
		"stations.custom.remove": {"stations.custom.remove", false, oneStation},
		"queue.add":              {"queue.add", false, oneQueue}, "queue.play-next": {"queue.play_next", false, oneQueue}, "queue.remove": {"queue.remove", false, oneQueue},
		"downloads.status": {"downloads.status", false, oneDownload}, "downloads.add": {"downloads.enqueue", false, oneDownload},
		"downloads.pause": {"downloads.pause", false, oneDownload}, "downloads.cancel": {"downloads.cancel", false, oneDownload},
		"downloads.remove": {"downloads.remove", true, oneEpisode}, "feeds.get": {"feeds.get", false, func(v string) (any, error) { return FeedParams{v}, nil }},
		"episodes.get": {"episodes.get", false, oneEpisode}, "episodes.save": {"episodes.save", false, oneSave(true)}, "episodes.unsave": {"episodes.save", false, oneSave(false)},
		"transcription.start": {"transcription.start", false, oneEpisode}, "transcription.fetch": {"transcription.fetch", false, oneEpisode},
		"transcription.cancel": {"transcription.cancel", false, oneEpisode}, "transcription.status": {"transcription.status", false, oneEpisode},
		"podcasts.preview":   {"podcasts.preview", false, func(v string) (any, error) { return CandidateParams{v}, nil }},
		"podcasts.subscribe": {"podcasts.subscribe", false, func(v string) (any, error) { return PreviewParams{v}, nil }},
		"podcasts.discover":  {"podcasts.discover", false, func(v string) (any, error) { p := &DiscoverParams{v}; return p, validateBrowse(p) }},
	}
)

func parseCLIArgs(args []string) (string, any, error) {
	if len(args) == 0 {
		return "", nil, cliBadArg
	}
	for n := 1; n <= min(3, len(args)); n++ {
		key := strings.Join(args[:n], ".")
		if m, ok := noArgMethods[key]; ok {
			if len(args) != n {
				return "", nil, cliBadArg
			}
			return m, pick[any](n == 1, nil, struct{}{}), nil
		}
		if spec, ok := oneArgMethods[key]; ok {
			tail := args[n:]
			if len(tail) != 1 || strings.HasPrefix(tail[0], "--") || (spec.noDash && strings.HasPrefix(tail[0], "-")) || strings.TrimSpace(tail[0]) == "" {
				return "", nil, cliBadArg
			}
			p, err := spec.build(tail[0])
			return spec.method, p, err
		}
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "play", "pause", "stop", "toggle", "seek", "seek-to", "rate", "volume", "mute", "unmute":
		return parsePlaybackCLI(cmd, rest)
	case "sleep":
		return parseSleepCLI(rest)
	case "transcript":
		var p TranscriptQueryParams
		pos, _, err := parseFlagsInto(rest, &p, cliFlagOpts{
			allow: flagSet("limit", "offset"), aliases: map[string]string{"from": "fromMs", "to": "toMs", "around": "aroundMs", "window": "windowMs"},
			posTime: flagSet("from", "to", "around", "window"), positive: flagSet("limit"), nonNeg: flagSet("offset"),
		})
		if err != nil || len(pos) > 1 {
			return "", nil, invalidArgument("transcript accepts at most one episode_id and valid flags")
		}
		if len(pos) == 1 {
			p.EpisodeID = pos[0]
		}
		return "transcript.get", p, nil
	case "bookmarks":
		return parseBookmarkCommand(args)
	}
	if len(args) < 2 {
		return "", nil, cliBadArg
	}
	method, tail := cmd+"."+args[1], args[2:]
	switch method {
	case "stations.play-url", "episodes.play-transient":
		return parseTemporaryPlay(strings.ReplaceAll(method, "-", "_"), tail)
	case "stations.search", "favorites.list", "queue.list", "feeds.list":
		var p SearchParams
		if pos, _, err := parseFlagsInto(tail, &p, pageOpts); err == nil && (method != "queue.list" || len(pos) == 0) {
			p.Query = strings.Join(pos, " ")
			if method == "feeds.list" {
				p.Query = strings.TrimSpace(p.Query)
			}
			return method, p, nil
		}
	case "stations.play":
		var p PlaybackCommandParams
		if pos, _, err := parseFlagsInto(tail, &p, cliFlagOpts{allow: flagSet("if-idle"), aliases: sessionAlias}); err == nil && len(pos) == 1 {
			p.StationUUID = pos[0]
			return method, p, nil
		}
	case "stations.custom":
		if len(tail) >= 1 && tail[0] == "add" {
			var p CustomStationParams
			if pos, _, err := parseFlagsInto(tail[1:], &p, cliFlagOpts{allow: flagSet("homepage")}); err == nil && len(pos) == 2 {
				p.Name, p.URL = pos[0], pos[1]
				return "stations.custom.add", p, validateCustomStationPtr(&p)
			}
		}
	case "stations.countries", "stations.languages", "stations.tags":
		p := FacetParams{Limit: 50}
		if pos, _, err := parseFlagsInto(tail, &p, cliFlagOpts{positive: flagSet("limit"), nonNeg: flagSet("offset")}); err == nil && len(pos) == 0 {
			res, err := validateFacetParams(p)
			return method, res, err
		}
	case "queue.move":
		if len(tail) == 2 {
			if idx, err := strconv.Atoi(tail[1]); err == nil && idx >= 0 {
				return method, QueueMutationParams{tail[0], &idx}, nil
			}
		}
	case "downloads.list":
		var p DownloadListParams
		if pos, _, err := parseFlagsInto(tail, &p, cliFlagOpts{positive: flagSet("limit"), nonNeg: flagSet("offset")}); err == nil && len(pos) == 0 {
			if p.State = strings.TrimSpace(p.State); !IsValidDownloadStateFilter(p.State) {
				return "", nil, invalidArgument(fmt.Sprintf("invalid --state %q", p.State))
			}
			return method, p, nil
		}
	case "settings.update":
		patch, err := decodeSettingsPatch(patchFlag(tail))
		return method, SettingsParams{patch}, err
	case "podcasts.charts":
		p := &ChartParams{Limit: 25}
		if pos, _, err := parseFlagsInto(tail, p, cliFlagOpts{}); err != nil || len(pos) != 0 {
			return "", nil, invalidArgument("unexpected number of discovery arguments")
		}
		return method, p, validateBrowse(p)
	case "podcasts.channel-shows":
		p := &ChannelParams{Limit: 50}
		pos, _, err := parseFlagsInto(tail, p, cliFlagOpts{allow: flagSet("country", "limit")})
		if err != nil || len(pos) != 1 {
			return "", nil, invalidArgument("unexpected number of discovery arguments")
		}
		p.ArtistID = pos[0]
		return "podcasts.channel_shows", p, validateBrowse(p)
	case "podcasts.search":
		var p DirectoryParams
		if pos, _, err := parseFlagsInto(tail, &p, cliFlagOpts{allow: flagSet("limit", "country"), positive: flagSet("limit"), nonEmpty: flagSet("country")}); err == nil {
			if q := strings.TrimSpace(strings.Join(pos, " ")); q != "" && p.Limit <= 25 {
				p.Query = q
				return method, p, nil
			}
		}
	case "episodes.search":
		var p EpisodeSearchParams
		if pos, _, err := parseFlagsInto(tail, &p, cliFlagOpts{
			allow:    flagSet("limit", "offset", "feed-id", "view", "status", "downloaded-only"),
			positive: flagSet("limit"), nonNeg: flagSet("offset"), nonEmpty: flagSet("feed-id", "view", "status"),
		}); err == nil {
			p.Query = strings.TrimSpace(strings.Join(pos, " "))
			return p.Method(), p, p.Validate()
		}
	case "transcripts.search":
		var p TranscriptSearchParams
		if pos, _, err := parseFlagsInto(tail, &p, cliFlagOpts{
			allow: flagSet("limit", "offset", "feed-id", "scope", "max-episodes"), aliases: map[string]string{"episode-id": "episodeIds"},
			positive: flagSet("limit", "max-episodes"), nonNeg: flagSet("offset"), nonEmpty: flagSet("feed-id", "scope"),
		}); err == nil {
			if q := strings.TrimSpace(strings.Join(pos, " ")); q != "" && p.MaxEpisodes <= 200 {
				p.Query = q
				return "transcript.search", p, nil
			}
		}
	case "episodes.play":
		var p PlayEpisodeParams
		if pos, _, err := parseFlagsInto(tail, &p, cliFlagOpts{allow: flagSet("from-start", "if-idle", "start-at-ms"), aliases: sessionAlias}); err == nil && len(pos) == 1 && strings.TrimSpace(pos[0]) != "" {
			p.EpisodeID = strings.TrimSpace(pos[0])
			return method, p, p.Validate()
		}
	case "speech.model":
		if len(tail) == 1 || len(tail) == 2 {
			switch m := "speech.model." + tail[0]; m {
			case "speech.model.install", "speech.model.verify", "speech.model.remove", "speech.model.prepare":
				var p SpeechModelParams
				if len(tail) == 2 {
					p.ModelID = &tail[1]
				}
				return m, p, p.validate(m)
			}
		}
	case "feeds.settings":
		if len(tail) == 0 || (tail[0] != "get" && tail[0] != "update") {
			return "", nil, cliBadArg
		}
		method, tail = "feeds.settings."+tail[0], tail[1:]
		fallthrough
	case "feeds.refresh", "feeds.unsubscribe":
		var rawPatch json.RawMessage
		var p FeedMaintenanceParams
		if method == "feeds.settings.update" {
			if len(tail) < 2 {
				return "", nil, cliBadArg
			}
			rawPatch, tail = patchFlag(tail[1:]), tail[:1]
		}
		if len(tail) == 1 && !strings.HasPrefix(tail[0], "-") {
			p.FeedID = tail[0]
		} else if len(tail) != 0 || method != "feeds.refresh" {
			return "", nil, cliBadArg
		}
		return method, p, p.validate(method, rawPatch)
	case "episodes.mark":
		var f struct {
			Played   bool `json:"played"`
			Unplayed bool `json:"unplayed"`
		}
		if ids, _, err := parseFlagsInto(tail, &f, cliFlagOpts{}); err == nil {
			if f.Played == f.Unplayed {
				return "", nil, invalidArgument("episodes mark requires exactly one of --played or --unplayed")
			}
			p := EpisodeMarkParams{ids, &f.Played}
			return method, p, p.Validate()
		}
	case "episodes.dismiss-inbox":
		if ids, _, err := parseFlagsInto(tail, &struct{}{}, cliFlagOpts{}); err == nil {
			p := EpisodeDismissInboxParams{ids}
			return "episodes.dismiss_inbox", p, p.Validate()
		}
	}
	return "", nil, cliBadArg
}

func parsePlaybackCLI(cmd string, args []string) (string, any, error) {
	var params PlaybackCommandParams
	var allow map[string]bool
	if cmd == "play" {
		allow = flagSet("if-idle")
	} else {
		allow = flagSet()
	}
	pos, _, err := parseFlagsInto(args, &params, cliFlagOpts{allow: allow, aliases: sessionAlias})
	if err != nil {
		return "", nil, err
	}
	switch cmd {
	case "play", "pause", "stop", "toggle", "mute", "unmute":
		if len(pos) > 0 {
			return "", nil, invalidArgument(cmd + " takes no positional arguments")
		}
		if cmd == "mute" || cmd == "unmute" {
			muted := cmd == "mute"
			return "playback.mute", MuteCommandParams{&muted, params.ExpectedSessionID}, nil
		}
		return "playback." + cmd, params, nil
	case "seek":
		if len(pos) != 1 {
			return "", nil, invalidArgument("seek requires one signed offset")
		}
		delta, err := ParseSignedOffsetMs(pos[0])
		params.DeltaMs = &delta
		return "playback.seek", params, err
	case "seek-to":
		if len(pos) != 1 {
			return "", nil, invalidArgument("seek-to requires one position")
		}
		posMs, err := ParsePositionMs(pos[0])
		params.PositionMs = &posMs
		return "playback.seek_to", params, err
	case "rate":
		if len(pos) != 1 {
			return "", nil, invalidArgument("rate requires a playback speed between 0.5 and 3.0")
		}
		r, err := strconv.ParseFloat(pos[0], 64)
		if err != nil || math.IsNaN(r) || math.IsInf(r, 0) || r < 0.5 || r > 3.0 {
			return "", nil, invalidArgument("rate must be between 0.5 and 3.0")
		}
		params.Rate = &r
		return "playback.rate", params, nil
	default:
		if len(pos) != 1 {
			return "", nil, invalidArgument("volume requires an integer level 0..100")
		}
		v, err := strconv.Atoi(pos[0])
		if err != nil || v < 0 || v > 100 {
			return "", nil, invalidArgument("volume must be 0..100")
		}
		return "playback.volume", VolumeCommandParams{&v, params.ExpectedSessionID}, nil
	}
}

func parseSleepCLI(args []string) (string, any, error) {
	if len(args) > 0 && args[0] == "set" {
		var p SleepSetParams
		if pos, _, err := parseFlagsInto(args[1:], &p, cliFlagOpts{allow: flagSet("minutes", "end-of-episode"), aliases: sessionAlias}); err != nil || len(pos) > 0 {
			return "", nil, invalidArgument("invalid sleep set arguments")
		}
		return "sleep.set", p, p.Validate()
	}
	if len(args) > 0 && args[0] == "cancel" {
		var p SleepCancelParams
		if pos, _, err := parseFlagsInto(args[1:], &p, cliFlagOpts{allow: flagSet(), aliases: map[string]string{"generation": "expectedGeneration"}}); err != nil || len(pos) > 0 {
			return "", nil, invalidArgument("invalid sleep cancel arguments")
		}
		return "sleep.cancel", p, nil
	}
	return "", nil, invalidArgument("sleep requires a subcommand: get | set | cancel")
}

func parseBookmarkCommand(args []string) (string, any, error) {
	if len(args) < 3 || strings.TrimSpace(args[2]) == "" || strings.HasPrefix(args[2], "-") {
		return "", nil, cliBadArg
	}
	method, id, opts := "bookmarks."+args[1], args[2], cliFlagOpts{lit: flagSet("note"), singleDash: true}
	var req BookmarkRequest
	switch method {
	case "bookmarks.list":
		req, opts.allow = &BookmarkListParams{EpisodeID: id}, flagSet("limit", "offset")
	case "bookmarks.add":
		req, opts.allow, opts.aliases, opts.posTime = &BookmarkAddParams{EpisodeID: id}, flagSet("note", "allow-duplicate"), map[string]string{"at": "positionMs"}, flagSet("at")
	case "bookmarks.edit":
		req, opts.allow = &BookmarkEditParams{BookmarkID: id}, flagSet("note")
	case "bookmarks.delete":
		req, opts.allow = &BookmarkDeleteParams{BookmarkID: id}, flagSet()
	default:
		return "", nil, cliBadArg
	}
	if pos, _, err := parseFlagsInto(args[3:], req, opts); err != nil || len(pos) != 0 {
		return "", nil, cliBadArg
	}
	return method, req, req.Validate()
}

func parseTemporaryPlay(method string, args []string) (string, any, error) {
	var form struct {
		TransientParams
		PlaybackID *string `json:"playbackId"`
	}
	var rawChapters []json.RawMessage
	opts := cliFlagOpts{aliases: sessionAlias, allow: flagSet("if-idle")}
	if method == "episodes.play_transient" {
		opts.allow = flagSet("if-idle", "playback-id", "start-at-ms", "title", "feed-title", "feed-url", "subscription-url", "feed-author", "feed-image", "local-feed-id", "guid", "published", "description", "website", "mime", "chapters-url", "bytes", "duration-ms", "chapters")
		opts.onRaw = func(name, val string) error {
			if name == "chapters" {
				return json.Unmarshal([]byte(val), &rawChapters)
			}
			return nil
		}
	}
	pos, seen, err := parseFlagsInto(args, &form, opts)
	if err != nil || len(pos) > 1 {
		return "", nil, invalidArgument("expected a single URL or --playback-id")
	}
	if method == "stations.play_url" {
		sp := StreamParams{PlayGuards: form.PlayGuards}
		if len(pos) == 1 {
			sp.URL = pos[0]
		}
		res, err := validateStreamParams(sp)
		return method, res, err
	}
	if form.PlaybackID != nil {
		for k := range seen {
			if k != "playback-id" && k != "session-id" && k != "if-idle" && k != "start-at-ms" {
				return "", nil, invalidArgument("only guards and startAtMs may accompany playbackId")
			}
		}
		if len(pos) > 0 {
			return "", nil, invalidArgument("only guards and startAtMs may accompany playbackId")
		}
		id := strings.TrimSpace(*form.PlaybackID)
		if id == "" {
			return "", nil, invalidArgument("playbackId required")
		}
		return method, PlaybackIDParams{form.PlayGuards, id, form.StartAtMs}, validatePlayPosition(form.ExpectedSessionID, form.StartAtMs)
	}
	if len(pos) == 1 {
		form.URL = pos[0]
	}
	res, err := validateTransientParams(form.TransientParams, rawChapters)
	return method, res, err
}

func fmtAs[T any](raw json.RawMessage, fn func(T)) bool {
	var v T
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	fn(v)
	return true
}

func formatCLIOutput(w io.Writer, method string, params any, raw json.RawMessage) error {
	var ok bool
	switch method {
	case "status":
		ok = fmtAs(raw, func(st PlaybackStatus) { fmt.Fprintln(w, formatStatusLine(st)) })
	case "playback.play", "playback.pause", "playback.stop", "playback.toggle":
		ok = fmtAs(raw, func(r PlaybackCommandResult) {
			if r.Status != nil {
				fmt.Fprintln(w, formatStatusLine(*r.Status))
			} else {
				fmt.Fprintln(w, "ok")
			}
		})
	case "playback.seek", "playback.seek_to", "playback.rate", "stations.play":
		ok = fmtAs(raw, func(r PlaybackCommandResult) {
			if r.Status != nil {
				fmt.Fprintln(w, formatStatusLine(*r.Status))
			}
		})
	case "playback.volume":
		ok = fmtAs(raw, func(r PlaybackCommandResult) {
			if r.Status != nil && r.Status.Volume != nil && r.Status.Muted != nil {
				fmt.Fprintf(w, "volume=%d muted=%t\n", *r.Status.Volume, *r.Status.Muted)
			} else if p, has := params.(VolumeCommandParams); has && p.Volume != nil {
				fmt.Fprintf(w, "volume=%d\n", *p.Volume)
			}
		})
	case "playback.mute":
		ok = fmtAs(raw, func(r PlaybackCommandResult) {
			if r.Status != nil && r.Status.Volume != nil && r.Status.Muted != nil {
				fmt.Fprintf(w, "volume=%d muted=%t\n", *r.Status.Volume, *r.Status.Muted)
			} else if p, has := params.(MuteCommandParams); has && p.Muted != nil {
				if *p.Muted {
					fmt.Fprintln(w, "muted")
				} else {
					fmt.Fprintln(w, "unmuted")
				}
			}
		})
	case "sleep.get":
		ok = fmtAs(raw, func(st SleepTimerStatus) { fmt.Fprintln(w, formatSleepStatusLine(st)) })
	case "sleep.set":
		ok = fmtAs(raw, func(r SleepMutationResult) {
			fmt.Fprintln(w, formatSleepStatusLine(r.Timer))
		})
	case "sleep.cancel":
		ok = fmtAs(raw, func(r SleepMutationResult) {
			fmt.Fprintf(w, "%s (%s)\n", r.Action, formatSleepStatusLine(r.Timer))
		})
	case "stations.search":
		ok = fmtAs(raw, func(p StationPage) {
			for _, st := range p.Items {
				fmt.Fprintf(w, "%s\t%s\t%s\n", st.StationUUID, st.Name, st.Country)
			}
		})
	case "favorites.list":
		ok = fmtAs(raw, func(p StationPage) {
			for _, st := range p.Items {
				fmt.Fprintf(w, "%s\t%s\n", st.StationUUID, st.Name)
			}
		})
	case "favorites.add", "favorites.remove":
		ok = fmtAs(raw, func(r FavoriteMutationResult) { fmt.Fprintf(w, "%s favorite=%v\n", r.StationUUID, r.Favorite) })
	case "episodes.search", "episodes.query", "queue.list":
		ok = fmtAs(raw, func(p EpisodePage) {
			for i, ep := range p.Items {
				if method == "queue.list" {
					fmt.Fprintf(w, "%d\t%s\t%s\n", p.Offset+i, ep.ID, ep.Title)
				} else {
					fmt.Fprintf(w, "%s\t%s\t%s\n", ep.ID, ep.FeedTitle, ep.Title)
				}
			}
		})
	case "queue.add", "queue.play_next", "queue.remove":
		ok = fmtAs(raw, func(r QueueMutationResult) { fmt.Fprintf(w, "%s %s (queue=%d)\n", r.Action, r.EpisodeID, r.Total) })
	case "queue.move":
		ok = fmtAs(raw, func(r QueueMutationResult) {
			if p, has := params.(QueueMutationParams); has && p.ToIndex != nil {
				fmt.Fprintf(w, "moved %s to %d (queue=%d)\n", r.EpisodeID, *p.ToIndex, r.Total)
			} else {
				fmt.Fprintf(w, "%s %s (queue=%d)\n", r.Action, r.EpisodeID, r.Total)
			}
		})
	case "queue.clear":
		ok = fmtAs(raw, func(r QueueClearResult) { fmt.Fprintf(w, "cleared %d (queue=%d)\n", r.Cleared, r.Total) })
	case "downloads.list":
		ok = fmtAs(raw, func(p DownloadPage) {
			for _, dl := range p.Items {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl), dl.FeedTitle, dl.Title)
			}
		})
	case "downloads.status":
		ok = fmtAs(raw, func(dl DownloadSummary) {
			if dl.Error != "" {
				fmt.Fprintf(w, "%s\t%s\t%s\terror=%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl), dl.Error)
			} else {
				fmt.Fprintf(w, "%s\t%s\t%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl))
			}
		})
	case "downloads.enqueue", "downloads.pause", "downloads.cancel":
		ok = fmtAs(raw, func(r DownloadMutationResult) {
			fmt.Fprintf(w, "%s %s (state=%s)\n", r.Action, r.EpisodeID, r.Download.State)
		})
	case "transcript.get":
		var p struct {
			Status string `json:"status"`
			Items  []struct {
				StartMs int64  `json:"start_ms"`
				Text    string `json:"text"`
			} `json:"items"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		if len(p.Items) == 0 {
			fmt.Fprintf(w, "(%s)\n", p.Status)
		}
		for _, it := range p.Items {
			fmt.Fprintf(w, "[%s] %s\n", formatDurationShort(it.StartMs), it.Text)
		}
		return nil
	}
	if ok {
		return nil
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(raw)
}

func writeCLIError(stdout, stderr io.Writer, jsonOut bool, apiErr *APIError, exitCode int) int {
	if apiErr == nil {
		apiErr = NewError(CodeInternalError, "unknown error")
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(map[string]any{"ok": false, "error": apiErr})
		return exitCode
	}
	fmt.Fprintf(stderr, "error [%s]: %s\n", apiErr.Code, apiErr.Message)
	return exitCode
}

func formatStatusLine(st PlaybackStatus) string {
	parts := []string{st.State}
	if st.Title != nil && *st.Title != "" {
		parts = append(parts, *st.Title)
	}
	if st.ShowTitle != nil && *st.ShowTitle != "" && (st.Title == nil || *st.ShowTitle != *st.Title) {
		parts = append(parts, "("+*st.ShowTitle+")")
	}
	if st.PositionMs != nil {
		pos := formatDurationShort(*st.PositionMs)
		if st.DurationMs != nil && *st.DurationMs > 0 {
			pos += "/" + formatDurationShort(*st.DurationMs)
		}
		parts = append(parts, pos)
	}
	if st.Rate != nil && *st.Rate != 1.0 {
		parts = append(parts, fmt.Sprintf("%.2gx", *st.Rate))
	}
	return strings.Join(parts, " · ")
}

func formatDurationShort(ms int64) string {
	sec := max(int64(0), ms) / 1000
	if h := sec / 3600; h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, (sec%3600)/60, sec%60)
	}
	return fmt.Sprintf("%02d:%02d", (sec%3600)/60, sec%60)
}

func formatSleepStatusLine(st SleepTimerStatus) string {
	switch st.Mode {
	case "timer":
		if st.RemainingMs != nil {
			return fmt.Sprintf("timer remaining=%s gen=%d", formatDurationShort(*st.RemainingMs), st.Generation)
		}
		return fmt.Sprintf("timer gen=%d", st.Generation)
	case "end":
		return fmt.Sprintf("end-of-episode gen=%d", st.Generation)
	default:
		if st.Expired {
			return fmt.Sprintf("off (expired) gen=%d", st.Generation)
		}
		return fmt.Sprintf("off gen=%d", st.Generation)
	}
}

func formatDownloadProgress(dl DownloadSummary) string {
	if dl.TotalBytes > 0 {
		return fmt.Sprintf("%d/%d", dl.Bytes, dl.TotalBytes)
	}
	if dl.Bytes > 0 {
		return fmt.Sprintf("%dB", dl.Bytes)
	}
	return "-"
}

func printCLIHelp(w io.Writer) {
	fmt.Fprint(w, `Usage: radio-desktop ctl <command> [args] [--json] | radioctl <command> [args] [--json]
Playback: play|pause|stop|toggle|seek <+15s|-15s>|seek-to <pos>|rate <0.5..3.0>|volume <0..100>|mute|unmute [--session-id ID] [--if-idle]
Sleep:    sleep get | sleep set --minutes <1..1440>|--end-of-episode [--session-id ID] | sleep cancel [--generation N]
Status:   status [--follow] [--json] | capabilities | resolve <radiodesktop://...>
Radio:    catalog status|sync | stations get|search|play|play-url|countries|languages|tags|custom add|remove | favorites list|add|remove | history remove|clear
Podcasts: feeds list|get|refresh|unsubscribe|settings get|update | episodes search|get|play|play-transient|save|unsave|mark|dismiss-inbox
          bookmarks list|add|edit|delete | queue list|add|play-next|move|remove|clear | downloads list|status|add|pause|cancel|remove|stats
          transcript [id] [--from|--to|--around|--window T] | transcripts search <q> | podcasts categories|charts|channel-shows|discover|search|preview|subscribe
Speech:   speech doctor|models | speech task status|cancel | speech runtime setup | speech model prepare|install|verify|remove [id] | transcription fetch|start|cancel|status <id>
Settings: settings get | settings update --patch JSON
MCP:      radio-desktop mcp  (All MCP tools are enabled by default)
Flags:    --json  |  -h, --help
`)
}
