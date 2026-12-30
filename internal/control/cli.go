package control

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

type CLIOptions struct {
	Transport Transport
	Stdout    io.Writer
	Stderr    io.Writer
	Identity  Identity
}

func RunCLI(args []string, opts CLIOptions) int {
	stdout, stderr := opts.Stdout, opts.Stderr
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printCLIHelp(stdout)
		return 0
	}
	jsonOut := false
	cleaned := make([]string, 0, len(args))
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
	tr := opts.Transport
	if tr == nil {
		id := opts.Identity
		if id.Identifier == "" && id.Name == "" {
			id = DefaultIdentity()
		}
		var err error
		if tr, err = ResolveDefaultTransport(id, stderr); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInternalError, "cannot initialize control transport"), 1)
		}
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
	if err := formatCLIOutput(stdout, method, raw); err != nil {
		return writeCLIError(stdout, stderr, false, toAPIError(err), 1)
	}
	return 0
}

type flagOpts struct {
	repeatable map[string]bool
	literal    map[string]bool
	singleDash bool
}

func uniqueFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	return parseFlags(fs, args, flagOpts{})
}

func parseFlags(fs *flag.FlagSet, args []string, opts flagOpts) ([]string, error) {
	fs.SetOutput(io.Discard)
	seen := map[string]bool{}
	var pos []string
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			return append(pos, args...), nil
		}
		var rawFlag string
		if strings.HasPrefix(arg, "--") {
			rawFlag = arg[2:]
		} else if opts.singleDash && len(arg) > 1 && arg[0] == '-' {
			rawFlag = arg[1:]
		} else {
			pos = append(pos, arg)
			continue
		}
		name, value, assigned := strings.Cut(rawFlag, "=")
		f := fs.Lookup(name)
		if f == nil || (seen[name] && !opts.repeatable[name]) {
			return nil, invalidArgument("unknown or duplicate flag --" + name)
		}
		seen[name] = true
		if !assigned {
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
				value = "true"
			} else if len(args) > 0 && (opts.literal[name] || !strings.HasPrefix(args[0], "--")) {
				value, args = args[0], args[1:]
			} else {
				return nil, invalidArgument("missing value for --" + name)
			}
		}
		if fs.Set(name, value) != nil {
			return nil, invalidArgument("invalid --" + name)
		}
	}
	return pos, nil
}

func addSessionFlag(fs *flag.FlagSet, dst **uint64) {
	fs.Func("session-id", "", func(raw string) error { id, err := strconv.ParseUint(raw, 10, 64); *dst = &id; return err })
}

func addPaginationFlags(fs *flag.FlagSet, limit, offset *int) {
	fs.Func("limit", "", func(raw string) error {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			return invalidArgument("invalid --limit")
		}
		*limit = v
		return nil
	})
	fs.Func("offset", "", func(raw string) error {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			return invalidArgument("invalid --offset")
		}
		*offset = v
		return nil
	})
}

func patchFlag(args []string) json.RawMessage {
	if len(args) == 2 && args[0] == "--patch" {
		return json.RawMessage(args[1])
	}
	if len(args) == 1 {
		if value, ok := strings.CutPrefix(args[0], "--patch="); ok {
			return json.RawMessage(value)
		}
	}
	return nil
}

func parsePodcastArgs(args []string) (string, any, error) { return parseCLIArgs(args) }

var noArgMethods = map[string]string{
	"capabilities": "hello", "status": "status", "sleep.get": "sleep.get", "queue.clear": "queue.clear",
	"catalog.status": "catalog.status", "catalog.sync": "catalog.sync", "history.clear": "history.clear",
	"settings.get": "settings.get", "downloads.stats": "downloads.stats", "speech.doctor": "speech.doctor",
	"speech.models": "speech.models", "podcasts.categories": "podcasts.categories",
	"speech.task.status": "speech.task.status", "speech.task.cancel": "speech.task.cancel",
	"speech.runtime.setup": "speech.runtime.setup",
}

func parseCLIArgs(args []string) (string, any, error) {
	bad := invalidArgument("invalid command or arguments (see ctl --help)")
	if len(args) == 0 {
		return "", nil, bad
	}
	cmd, rest := args[0], args[1:]
	for n := 1; n <= min(3, len(args)); n++ {
		if m, ok := noArgMethods[strings.Join(args[:n], ".")]; ok {
			if len(args) != n {
				return "", nil, bad
			}
			if n == 1 {
				return m, nil, nil
			}
			return m, struct{}{}, nil
		}
	}

	switch cmd {
	case "play", "pause", "stop", "toggle", "seek", "seek-to", "rate", "volume", "mute", "unmute":
		return parsePlaybackCLI(cmd, rest)
	case "sleep":
		return parseSleepCLI(rest)
	case "transcript":
		return parseTranscriptCLI(rest)
	case "resolve":
		if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" || strings.HasPrefix(rest[0], "-") {
			return "", nil, bad
		}
		return "links.resolve", LinkParams{Link: rest[0]}, nil
	case "bookmarks":
		return parseBookmarkCommand(args)
	}
	if len(args) < 2 {
		return "", nil, bad
	}
	sub, tail := args[1], args[2:]
	method := cmd + "." + sub

	switch method {
	case "stations.play-url":
		return parseTemporaryPlay("stations.play_url", tail)
	case "episodes.play-transient":
		return parseTemporaryPlay("episodes.play_transient", tail)
	case "stations.search", "favorites.list", "queue.list":
		var p SearchParams
		fs := flag.NewFlagSet(method, flag.ContinueOnError)
		addPaginationFlags(fs, &p.Limit, &p.Offset)
		pos, err := uniqueFlags(fs, tail)
		if err != nil || (method == "queue.list" && len(pos) > 0) {
			return "", nil, bad
		}
		p.Query = strings.Join(pos, " ")
		return method, p, nil
	case "stations.play":
		p, pos, err := parseGuardFlags(tail, true)
		if err != nil || len(pos) != 1 {
			return "", nil, bad
		}
		p.StationUUID = pos[0]
		return method, p, nil
	case "stations.get", "history.remove", "favorites.add", "favorites.remove":
		if len(tail) != 1 || strings.HasPrefix(tail[0], "--") {
			return "", nil, bad
		}
		p, err := validateStationID(FavoriteMutationParams{StationUUID: tail[0]})
		return method, p, err
	case "stations.custom":
		if len(tail) == 2 && tail[0] == "remove" && !strings.HasPrefix(tail[1], "--") {
			p, err := validateStationID(FavoriteMutationParams{StationUUID: tail[1]})
			return "stations.custom.remove", p, err
		}
		if len(tail) >= 1 && tail[0] == "add" {
			var custom CustomStationParams
			fs := flag.NewFlagSet("stations.custom.add", flag.ContinueOnError)
			fs.StringVar(&custom.Homepage, "homepage", "", "")
			pos, err := uniqueFlags(fs, tail[1:])
			if err != nil || len(pos) != 2 {
				return "", nil, bad
			}
			custom.Name, custom.URL = pos[0], pos[1]
			p, err := validateCustomStation(custom)
			return "stations.custom.add", p, err
		}
		return "", nil, bad
	case "stations.countries", "stations.languages", "stations.tags":
		facet := FacetParams{Limit: 50}
		fs := flag.NewFlagSet(method, flag.ContinueOnError)
		fs.StringVar(&facet.Source, "source", "", "")
		fs.StringVar(&facet.Prefix, "prefix", "", "")
		fs.IntVar(&facet.Limit, "limit", 50, "")
		fs.IntVar(&facet.Offset, "offset", 0, "")
		pos, err := uniqueFlags(fs, tail)
		if err != nil || len(pos) != 0 || facet.Limit == 0 {
			return "", nil, bad
		}
		p, err := validateFacetParams(facet)
		return method, p, err
	case "queue.add", "queue.play-next", "queue.remove", "downloads.status", "downloads.add", "downloads.pause", "downloads.cancel":
		if len(tail) != 1 || strings.HasPrefix(tail[0], "--") {
			return "", nil, bad
		}
		if cmd == "queue" {
			return "queue." + strings.ReplaceAll(sub, "-", "_"), QueueMutationParams{EpisodeID: tail[0]}, nil
		}
		if sub == "add" {
			method = "downloads.enqueue"
		}
		return method, DownloadEpisodeParams{EpisodeID: tail[0]}, nil
	case "queue.move":
		if len(tail) != 2 {
			return "", nil, bad
		}
		idx, err := strconv.Atoi(tail[1])
		if err != nil || idx < 0 {
			return "", nil, bad
		}
		return method, QueueMutationParams{EpisodeID: tail[0], ToIndex: &idx}, nil
	case "downloads.list":
		var p DownloadListParams
		fs := flag.NewFlagSet(method, flag.ContinueOnError)
		fs.StringVar(&p.State, "state", "", "")
		addPaginationFlags(fs, &p.Limit, &p.Offset)
		if pos, err := uniqueFlags(fs, tail); err != nil || len(pos) > 0 {
			return "", nil, bad
		}
		p.State = strings.TrimSpace(p.State)
		if !IsValidDownloadStateFilter(p.State) {
			return "", nil, invalidArgument(fmt.Sprintf("invalid --state %q", p.State))
		}
		return method, p, nil
	case "downloads.remove":
		if len(tail) != 1 || strings.HasPrefix(tail[0], "-") || strings.TrimSpace(tail[0]) == "" {
			return "", nil, bad
		}
		return method, EpisodeParams{EpisodeID: tail[0]}, nil
	case "settings.update":
		patch, err := decodeSettingsPatch(patchFlag(tail))
		return method, SettingsParams{Patch: patch}, err
	case "podcasts.charts", "podcasts.channel-shows", "podcasts.discover":
		return parseBrowseArgs(method, tail)
	case "speech.model":
		if len(tail) < 1 || len(tail) > 2 {
			return "", nil, bad
		}
		m := "speech.model." + tail[0]
		switch m {
		case "speech.model.install", "speech.model.verify", "speech.model.remove", "speech.model.prepare":
			var p SpeechModelParams
			if len(tail) == 2 {
				p.ModelID = &tail[1]
			}
			return m, p, p.validate(m)
		}
		return "", nil, bad
	case "feeds.settings":
		if len(tail) == 0 || (tail[0] != "get" && tail[0] != "update") {
			return "", nil, bad
		}
		method, tail = "feeds.settings."+tail[0], tail[1:]
		fallthrough
	case "feeds.refresh", "feeds.unsubscribe":
		var rawPatch json.RawMessage
		var p FeedMaintenanceParams
		if method == "feeds.settings.update" {
			if len(tail) < 2 {
				return "", nil, bad
			}
			rawPatch, tail = patchFlag(tail[1:]), tail[:1]
		}
		if len(tail) == 1 && !strings.HasPrefix(tail[0], "-") {
			p.FeedID = tail[0]
		} else if len(tail) != 0 || method != "feeds.refresh" {
			return "", nil, bad
		}
		return method, p, p.validate(method, rawPatch)
	case "episodes.mark":
		var played, unplayed bool
		fs := flag.NewFlagSet(method, flag.ContinueOnError)
		fs.BoolVar(&played, "played", false, "")
		fs.BoolVar(&unplayed, "unplayed", false, "")
		ids, err := uniqueFlags(fs, tail)
		if err != nil {
			return "", nil, bad
		}
		if played == unplayed {
			return "", nil, invalidArgument("episodes mark requires exactly one of --played or --unplayed")
		}
		p := EpisodeMarkParams{EpisodeIDs: ids, Played: &played}
		return method, p, p.Validate()
	case "episodes.dismiss-inbox":
		ids, err := uniqueFlags(flag.NewFlagSet(method, flag.ContinueOnError), tail)
		if err != nil {
			return "", nil, bad
		}
		p := EpisodeDismissInboxParams{EpisodeIDs: ids}
		return "episodes.dismiss_inbox", p, p.Validate()
	}

	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	var search SearchParams
	var episodes EpisodeSearchParams
	var play PlayEpisodeParams
	var transcript TranscriptSearchParams
	var directory DirectoryParams
	var one bool
	opts := flagOpts{}

	switch method {
	case "feeds.list", "episodes.search", "transcripts.search":
		fs.IntVar(&search.Limit, "limit", 0, "")
		fs.IntVar(&search.Offset, "offset", 0, "")
		if method == "episodes.search" {
			fs.StringVar(&episodes.FeedID, "feed-id", "", "")
			fs.StringVar(&episodes.View, "view", "", "")
			fs.StringVar(&episodes.Status, "status", "", "")
			fs.BoolVar(&episodes.DownloadedOnly, "downloaded-only", false, "")
		} else if method == "transcripts.search" {
			fs.StringVar(&transcript.FeedID, "feed-id", "", "")
			fs.StringVar(&transcript.Scope, "scope", "", "")
			fs.IntVar(&transcript.MaxEpisodes, "max-episodes", 0, "")
			opts.repeatable = map[string]bool{"episode-id": true}
			fs.Func("episode-id", "", func(id string) error {
				if strings.TrimSpace(id) == "" {
					return bad
				}
				transcript.EpisodeIDs = append(transcript.EpisodeIDs, id)
				return nil
			})
		}
	case "podcasts.search":
		fs.IntVar(&directory.Limit, "limit", 0, "")
		fs.StringVar(&directory.Country, "country", "", "")
	case "episodes.play":
		one = true
		fs.BoolVar(&play.FromStart, "from-start", false, "")
		fs.BoolVar(&play.IfIdle, "if-idle", false, "")
		fs.Func("start-at-ms", "", func(raw string) error { n, err := strconv.ParseInt(raw, 10, 64); play.StartAtMs = &n; return err })
		addSessionFlag(fs, &play.ExpectedSessionID)
	case "episodes.save", "episodes.unsave", "transcription.start", "transcription.fetch", "transcription.cancel", "transcription.status",
		"feeds.get", "episodes.get", "podcasts.preview", "podcasts.subscribe":
		one = true
	default:
		return "", nil, bad
	}

	pos, err := parseFlags(fs, tail, opts)
	if err != nil {
		return "", nil, bad
	}
	q := strings.TrimSpace(strings.Join(pos, " "))
	if one && (len(pos) != 1 || q == "") || search.Limit < 0 || search.Offset < 0 {
		return "", nil, bad
	}
	var invalidFlag bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "feed-id", "scope", "view", "status", "country":
			invalidFlag = invalidFlag || strings.TrimSpace(f.Value.String()) == ""
		case "limit", "max-episodes":
			invalidFlag = invalidFlag || f.Value.String() == "0"
		}
	})
	if invalidFlag {
		return "", nil, bad
	}
	search.Query = q
	switch method {
	case "episodes.play":
		play.EpisodeID = q
		return method, play, play.Validate()
	case "episodes.search":
		episodes.SearchParams = search
		return episodes.Method(), episodes, episodes.Validate()
	case "feeds.list":
		return method, search, nil
	case "feeds.get":
		return method, FeedParams{FeedID: q}, nil
	case "episodes.save", "episodes.unsave":
		saved := method == "episodes.save"
		p := EpisodeSaveParams{EpisodeID: q, Saved: &saved}
		return "episodes.save", p, p.Validate()
	case "transcription.start", "transcription.fetch", "transcription.cancel", "transcription.status", "episodes.get":
		return method, EpisodeParams{EpisodeID: q}, nil
	case "podcasts.preview":
		return method, CandidateParams{CandidateID: q}, nil
	case "podcasts.subscribe":
		return method, PreviewParams{PreviewID: q}, nil
	case "podcasts.search":
		if q == "" || directory.Limit < 0 || directory.Limit > 25 {
			return "", nil, bad
		}
		directory.Query = q
		return method, directory, nil
	case "transcripts.search":
		if q == "" || transcript.MaxEpisodes < 0 || transcript.MaxEpisodes > 200 {
			return "", nil, bad
		}
		transcript.SearchParams = search
		return "transcript.search", transcript, nil
	}
	return "", nil, bad
}

func parseGuardFlags(args []string, allowIdle bool) (PlaybackCommandParams, []string, error) {
	var p PlaybackCommandParams
	fs := flag.NewFlagSet("guard", flag.ContinueOnError)
	addSessionFlag(fs, &p.ExpectedSessionID)
	if allowIdle {
		fs.BoolVar(&p.IfIdle, "if-idle", false, "")
	}
	pos, err := uniqueFlags(fs, args)
	return p, pos, err
}

func parsePlaybackCLI(cmd string, args []string) (string, any, error) {
	params, pos, err := parseGuardFlags(args, cmd == "play")
	if err != nil {
		return "", nil, err
	}
	switch cmd {
	case "play", "pause", "stop", "toggle":
		if len(pos) > 0 {
			return "", nil, invalidArgument(cmd + " takes no positional arguments")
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
	case "volume":
		if len(pos) != 1 {
			return "", nil, invalidArgument("volume requires an integer level 0..100")
		}
		v, err := strconv.Atoi(pos[0])
		if err != nil || v < 0 || v > 100 {
			return "", nil, invalidArgument("volume must be 0..100")
		}
		return "playback.volume", VolumeCommandParams{Volume: &v, ExpectedSessionID: params.ExpectedSessionID}, nil
	default:
		if len(pos) > 0 {
			return "", nil, invalidArgument("mute/unmute takes no positional arguments")
		}
		muted := cmd == "mute"
		return "playback.mute", MuteCommandParams{Muted: &muted, ExpectedSessionID: params.ExpectedSessionID}, nil
	}
}

func parseSleepCLI(args []string) (string, any, error) {
	if len(args) == 0 {
		return "", nil, invalidArgument("sleep requires a subcommand: get | set | cancel")
	}
	fs := flag.NewFlagSet("sleep."+args[0], flag.ContinueOnError)
	switch args[0] {
	case "set":
		var p SleepSetParams
		fs.Func("minutes", "", func(raw string) error { v, err := strconv.Atoi(raw); p.Minutes = &v; return err })
		fs.BoolVar(&p.EndOfEpisode, "end-of-episode", false, "")
		addSessionFlag(fs, &p.ExpectedSessionID)
		if pos, err := uniqueFlags(fs, args[1:]); err != nil || len(pos) > 0 {
			return "", nil, invalidArgument("invalid sleep set arguments")
		}
		return "sleep.set", p, p.Validate()
	case "cancel":
		var p SleepCancelParams
		fs.Func("generation", "", func(raw string) error { g, err := strconv.ParseUint(raw, 10, 64); p.ExpectedGeneration = &g; return err })
		if pos, err := uniqueFlags(fs, args[1:]); err != nil || len(pos) > 0 {
			return "", nil, invalidArgument("invalid sleep cancel arguments")
		}
		return "sleep.cancel", p, nil
	default:
		return "", nil, invalidArgument("unknown sleep subcommand")
	}
}

func parseTranscriptCLI(args []string) (string, any, error) {
	var p TranscriptQueryParams
	fs := flag.NewFlagSet("transcript", flag.ContinueOnError)
	addPaginationFlags(fs, &p.Limit, &p.Offset)
	for _, spec := range []struct {
		name string
		dst  **int64
	}{{"from", &p.FromMs}, {"to", &p.ToMs}, {"around", &p.AroundMs}, {"window", &p.WindowMs}} {
		dst := spec.dst
		fs.Func(spec.name, "", func(raw string) error { ms, err := ParsePositionMs(raw); *dst = &ms; return err })
	}
	pos, err := uniqueFlags(fs, args)
	if err != nil || len(pos) > 1 {
		return "", nil, invalidArgument("transcript accepts at most one episode_id and valid flags")
	}
	if len(pos) == 1 {
		p.EpisodeID = pos[0]
	}
	return "transcript.get", p, nil
}

func parseBrowseArgs(method string, args []string) (string, any, error) {
	method = strings.ReplaceAll(method, "-", "_")
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	var chart ChartParams
	var channel ChannelParams
	count := 1
	switch method {
	case "podcasts.charts":
		count = 0
		fs.StringVar(&chart.Country, "country", "", "")
		fs.StringVar(&chart.Category, "category", "", "")
		fs.IntVar(&chart.Limit, "limit", 25, "")
		fs.BoolVar(&chart.Random, "random", false, "")
	case "podcasts.channel_shows":
		fs.StringVar(&channel.Country, "country", "", "")
		fs.IntVar(&channel.Limit, "limit", 50, "")
	}
	pos, err := uniqueFlags(fs, args)
	if err != nil || len(pos) != count {
		return "", nil, invalidArgument("unexpected number of discovery arguments")
	}
	var params any = &chart
	if method == "podcasts.channel_shows" {
		channel.ArtistID = pos[0]
		params = &channel
	} else if method == "podcasts.discover" {
		params = &DiscoverParams{URL: pos[0]}
	}
	return method, params, validateBrowse(params)
}

func parseBookmarkCommand(args []string) (string, any, error) {
	bad := invalidArgument("invalid bookmark command or arguments (see ctl --help)")
	if len(args) < 3 || strings.TrimSpace(args[2]) == "" || strings.HasPrefix(args[2], "-") {
		return "", nil, bad
	}
	method, id := "bookmarks."+args[1], args[2]
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	var req BookmarkRequest
	var note *string
	setNote := func(raw string) error { note = &raw; return nil }
	switch method {
	case "bookmarks.list":
		p := &BookmarkListParams{EpisodeID: id}
		fs.Func("limit", "", func(raw string) error { v, err := strconv.Atoi(raw); p.Limit = &v; return err })
		fs.IntVar(&p.Offset, "offset", 0, "")
		req = p
	case "bookmarks.add":
		p := &BookmarkAddParams{EpisodeID: id}
		fs.Func("at", "", func(raw string) error { at, err := ParsePositionMs(raw); p.PositionMs = &at; return err })
		fs.Func("note", "", setNote)
		fs.BoolVar(&p.AllowDuplicate, "allow-duplicate", false, "")
		req = p
	case "bookmarks.edit":
		req = &BookmarkEditParams{BookmarkID: id}
		fs.Func("note", "", setNote)
	case "bookmarks.delete":
		req = &BookmarkDeleteParams{BookmarkID: id}
	default:
		return "", nil, bad
	}
	if pos, err := parseFlags(fs, args[3:], flagOpts{literal: map[string]bool{"note": true}, singleDash: true}); err != nil || len(pos) != 0 {
		return "", nil, bad
	}
	if p, ok := req.(*BookmarkAddParams); ok && note != nil {
		p.Note = *note
	} else if p, ok := req.(*BookmarkEditParams); ok {
		p.Note = note
	}
	return method, req, req.Validate()
}

func parseTemporaryPlay(method string, args []string) (string, any, error) {
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	var guards PlayGuards
	addSessionFlag(fs, &guards.ExpectedSessionID)
	fs.BoolVar(&guards.IfIdle, "if-idle", false, "")
	var p TransientParams
	var playbackID *string
	var rawChapters []json.RawMessage
	hasDirectMeta := false
	if method == "episodes.play_transient" {
		fs.Func("playback-id", "", func(v string) error { playbackID = &v; return nil })
		fs.Func("start-at-ms", "", func(v string) error { n, err := strconv.ParseInt(v, 10, 64); p.StartAtMs = &n; return err })
		for name, dst := range map[string]*string{
			"title": &p.Title, "feed-title": &p.FeedTitle, "feed-url": &p.FeedURL,
			"subscription-url": &p.SubscriptionURL, "feed-author": &p.FeedAuthor,
			"feed-image": &p.FeedImage, "local-feed-id": &p.LocalFeedID, "guid": &p.GUID,
			"published": &p.Published, "description": &p.Description, "website": &p.Website,
			"mime": &p.Mime, "chapters-url": &p.ChaptersURL,
		} {
			d := dst
			fs.Func(name, "", func(v string) error { hasDirectMeta = true; *d = v; return nil })
		}
		for name, dst := range map[string]*int64{"bytes": &p.Bytes, "duration-ms": &p.DurationMs} {
			d := dst
			fs.Func(name, "", func(v string) error { hasDirectMeta = true; n, err := strconv.ParseInt(v, 10, 64); *d = n; return err })
		}
		fs.Func("chapters", "", func(v string) error {
			hasDirectMeta = true
			if err := json.Unmarshal([]byte(v), &p.Chapters); err != nil {
				return err
			}
			return json.Unmarshal([]byte(v), &rawChapters)
		})
	}
	pos, err := uniqueFlags(fs, args)
	if err != nil || len(pos) > 1 {
		return "", nil, invalidArgument("expected a single URL or --playback-id")
	}
	if method == "stations.play_url" {
		sp := StreamParams{PlayGuards: guards}
		if len(pos) == 1 {
			sp.URL = pos[0]
		}
		res, err := validateStreamParams(sp)
		return method, res, err
	}
	if playbackID != nil {
		if len(pos) > 0 || hasDirectMeta {
			return "", nil, invalidArgument("only guards and startAtMs may accompany playbackId")
		}
		id := strings.TrimSpace(*playbackID)
		if id == "" {
			return "", nil, invalidArgument("playbackId required")
		}
		return method, PlaybackIDParams{PlayGuards: guards, PlaybackID: id, StartAtMs: p.StartAtMs}, validatePlayPosition(guards.ExpectedSessionID, p.StartAtMs)
	}
	p.PlayGuards = guards
	if len(pos) == 1 {
		p.URL = pos[0]
	}
	res, err := validateTransientParams(p, rawChapters)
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

func formatCLIOutput(w io.Writer, method string, raw json.RawMessage) error {
	handled := false
	switch method {
	case "status":
		handled = fmtAs(raw, func(st PlaybackStatus) { fmt.Fprintln(w, formatStatusLine(st)) })
	case "playback.play", "playback.pause", "playback.stop", "playback.toggle", "playback.seek", "playback.seek_to", "playback.rate", "stations.play":
		handled = fmtAs(raw, func(res PlaybackCommandResult) {
			if res.Status != nil {
				fmt.Fprintln(w, formatStatusLine(*res.Status))
			} else {
				fmt.Fprintln(w, "ok")
			}
		})
	case "playback.volume", "playback.mute":
		handled = fmtAs(raw, func(res PlaybackCommandResult) {
			if res.Status != nil && res.Status.Volume != nil && res.Status.Muted != nil {
				fmt.Fprintf(w, "volume=%d muted=%t\n", *res.Status.Volume, *res.Status.Muted)
			}
		})
	case "sleep.get":
		handled = fmtAs(raw, func(st SleepTimerStatus) { fmt.Fprintln(w, formatSleepStatusLine(st)) })
	case "sleep.set", "sleep.cancel":
		handled = fmtAs(raw, func(res SleepMutationResult) {
			if method == "sleep.cancel" {
				fmt.Fprintf(w, "%s (%s)\n", res.Action, formatSleepStatusLine(res.Timer))
			} else {
				fmt.Fprintln(w, formatSleepStatusLine(res.Timer))
			}
		})
	case "stations.search", "favorites.list":
		handled = fmtAs(raw, func(page StationPage) {
			for _, st := range page.Items {
				if method == "stations.search" {
					fmt.Fprintf(w, "%s\t%s\t%s\n", st.StationUUID, st.Name, st.Country)
				} else {
					fmt.Fprintf(w, "%s\t%s\n", st.StationUUID, st.Name)
				}
			}
		})
	case "favorites.add", "favorites.remove":
		handled = fmtAs(raw, func(res FavoriteMutationResult) { fmt.Fprintf(w, "%s favorite=%v\n", res.StationUUID, res.Favorite) })
	case "episodes.search", "episodes.query", "queue.list":
		handled = fmtAs(raw, func(page EpisodePage) {
			for i, ep := range page.Items {
				if method == "queue.list" {
					fmt.Fprintf(w, "%d\t%s\t%s\n", page.Offset+i, ep.ID, ep.Title)
				} else {
					fmt.Fprintf(w, "%s\t%s\t%s\n", ep.ID, ep.FeedTitle, ep.Title)
				}
			}
		})
	case "queue.add", "queue.play_next", "queue.remove", "queue.move":
		handled = fmtAs(raw, func(res QueueMutationResult) { fmt.Fprintf(w, "%s %s (queue=%d)\n", res.Action, res.EpisodeID, res.Total) })
	case "queue.clear":
		handled = fmtAs(raw, func(res QueueClearResult) { fmt.Fprintf(w, "cleared %d (queue=%d)\n", res.Cleared, res.Total) })
	case "downloads.list":
		handled = fmtAs(raw, func(page DownloadPage) {
			for _, dl := range page.Items {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl), dl.FeedTitle, dl.Title)
			}
		})
	case "downloads.status":
		handled = fmtAs(raw, func(dl DownloadSummary) {
			if dl.Error != "" {
				fmt.Fprintf(w, "%s\t%s\t%s\terror=%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl), dl.Error)
			} else {
				fmt.Fprintf(w, "%s\t%s\t%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl))
			}
		})
	case "downloads.enqueue", "downloads.pause", "downloads.cancel":
		handled = fmtAs(raw, func(res DownloadMutationResult) { fmt.Fprintf(w, "%s %s (state=%s)\n", res.Action, res.EpisodeID, res.Download.State) })
	case "transcript.get":
		var page struct {
			Status string `json:"status"`
			Items  []struct {
				StartMs int64  `json:"start_ms"`
				Text    string `json:"text"`
			} `json:"items"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return err
		}
		if len(page.Items) == 0 {
			fmt.Fprintf(w, "(%s)\n", page.Status)
		}
		for _, item := range page.Items {
			fmt.Fprintf(w, "[%s] %s\n", formatDurationShort(item.StartMs), item.Text)
		}
		return nil
	}
	if handled {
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
		if st.DurationMs != nil && *st.DurationMs > 0 {
			parts = append(parts, formatDurationShort(*st.PositionMs)+"/"+formatDurationShort(*st.DurationMs))
		} else {
			parts = append(parts, formatDurationShort(*st.PositionMs))
		}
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
