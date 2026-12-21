package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

// CLIOptions configures input/output and transport for RunCLI (injectable for tests).
type CLIOptions struct {
	Transport Transport
	Stdout    io.Writer
	Stderr    io.Writer
	Identity  Identity
}

// RunCLI executes a `radio-desktop ctl ...` (or `radioctl ...`) invocation and
// returns a process exit code (0 success, 1 runtime/IPC error, 2 usage error).
func RunCLI(args []string, opts CLIOptions) int {
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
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
		a := args[i]
		if a == "--json" {
			if jsonOut {
				return writeCLIError(stdout, stderr, true, NewError(CodeInvalidArgument, "duplicate --json"), 2)
			}
			jsonOut = true
			continue
		}
		cleaned = append(cleaned, a)
		// A separate note value is literal, even if it looks like a global flag.
		if cleaned[0] == "bookmarks" && (a == "--note" || a == "-note") && i+1 < len(args) {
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
		tr, err = ResolveDefaultTransport(id, stderr)
		if err != nil {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInternalError, "cannot initialize control transport"), 1)
		}
	}
	client := NewClient(tr)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := cleaned[0]
	rest := cleaned[1:]

	switch cmd {
	case "play", "pause", "stop", "toggle":
		return runPlaybackSimple(ctx, client, cmd, rest, stdout, stderr, jsonOut)
	case "seek":
		return runSeekRelative(ctx, client, rest, stdout, stderr, jsonOut)
	case "seek-to":
		return runSeekAbsolute(ctx, client, rest, stdout, stderr, jsonOut)
	case "rate":
		return runRate(ctx, client, rest, stdout, stderr, jsonOut)
	case "volume":
		return runVolume(ctx, client, rest, stdout, stderr, jsonOut)
	case "mute":
		return runMute(ctx, client, true, rest, stdout, stderr, jsonOut)
	case "unmute":
		return runMute(ctx, client, false, rest, stdout, stderr, jsonOut)
	case "sleep":
		return runSleep(ctx, client, rest, stdout, stderr, jsonOut)
	case "status":
		return runStatus(ctx, client, rest, stdout, stderr, jsonOut)
	case "stations":
		if len(rest) > 0 && rest[0] != "play" && rest[0] != "search" {
			return runPodcastCommand(ctx, client, cleaned, stdout, stderr, jsonOut)
		}
		return runStations(ctx, client, rest, stdout, stderr, jsonOut)
	case "favorites":
		return runFavorites(ctx, client, rest, stdout, stderr, jsonOut)
	case "catalog", "history", "settings", "bookmarks", "speech", "transcription", "resolve", "capabilities", "feeds", "podcasts", "episodes", "transcripts":
		return runPodcastCommand(ctx, client, cleaned, stdout, stderr, jsonOut)
	case "queue":
		return runQueue(ctx, client, rest, stdout, stderr, jsonOut)
	case "downloads":
		if len(rest) > 0 && (rest[0] == "stats" || rest[0] == "remove") {
			return runPodcastCommand(ctx, client, cleaned, stdout, stderr, jsonOut)
		}
		return runDownloads(ctx, client, rest, stdout, stderr, jsonOut)
	case "transcript":
		return runTranscript(ctx, client, rest, stdout, stderr, jsonOut)
	default:
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown command %q (run with --help)", cmd)), 2)
	}
}

func parseGuardFlags(args []string) (PlaybackCommandParams, []string, error) {
	var params PlaybackCommandParams
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--if-idle":
			if params.IfIdle {
				return params, nil, NewError(CodeInvalidArgument, "duplicate --if-idle flag")
			}
			params.IfIdle = true
		case a == "--session-id":
			if params.ExpectedSessionID != nil {
				return params, nil, NewError(CodeInvalidArgument, "duplicate --session-id flag")
			}
			if i+1 >= len(args) {
				return params, nil, NewError(CodeInvalidArgument, "--session-id requires a value")
			}
			i++
			id, err := strconv.ParseUint(args[i], 10, 64)
			if err != nil {
				return params, nil, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --session-id %q", args[i]))
			}
			params.ExpectedSessionID = &id
		case strings.HasPrefix(a, "--session-id="):
			if params.ExpectedSessionID != nil {
				return params, nil, NewError(CodeInvalidArgument, "duplicate --session-id flag")
			}
			raw := strings.TrimPrefix(a, "--session-id=")
			id, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				return params, nil, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --session-id %q", raw))
			}
			params.ExpectedSessionID = &id
		case strings.HasPrefix(a, "--"):
			return params, nil, NewError(CodeInvalidArgument, fmt.Sprintf("unknown flag %q", a))
		default:
			positional = append(positional, a)
		}
	}
	return params, positional, nil
}

func runPlaybackSimple(ctx context.Context, client *Client, cmd string, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	params, pos, err := parseGuardFlags(args)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	if len(pos) > 0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("%s takes no positional arguments", cmd)), 2)
	}
	if params.IfIdle && cmd != "play" {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--if-idle is only valid for play"), 2)
	}
	var res PlaybackCommandResult
	if _, err := client.Call(ctx, "playback."+cmd, params, &res); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		return writeJSON(stdout, res)
	}
	if res.Status != nil {
		fmt.Fprintln(stdout, formatStatusLine(*res.Status))
	} else {
		fmt.Fprintln(stdout, "ok")
	}
	return 0
}

func runSeekRelative(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	// Parse --session-id without confusing negative offsets like "-15s" for flags.
	var params PlaybackCommandParams
	var offsetArg string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--session-id":
			if i+1 >= len(args) {
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--session-id requires a value"), 2)
			}
			i++
			id, err := strconv.ParseUint(args[i], 10, 64)
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --session-id %q", args[i])), 2)
			}
			params.ExpectedSessionID = &id
		case strings.HasPrefix(a, "--session-id="):
			raw := strings.TrimPrefix(a, "--session-id=")
			id, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --session-id %q", raw)), 2)
			}
			params.ExpectedSessionID = &id
		case strings.HasPrefix(a, "--"):
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown flag %q", a)), 2)
		default:
			if offsetArg != "" {
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "seek takes exactly one signed offset (e.g. +15s or -15s)"), 2)
			}
			offsetArg = a
		}
	}
	if offsetArg == "" {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "seek requires a signed offset (e.g. +15s or -15s)"), 2)
	}
	deltaMs, err := ParseSignedOffsetMs(offsetArg)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	params.DeltaMs = &deltaMs
	var res PlaybackCommandResult
	if _, err := client.Call(ctx, "playback.seek", params, &res); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		return writeJSON(stdout, res)
	}
	if res.Status != nil {
		fmt.Fprintln(stdout, formatStatusLine(*res.Status))
	}
	return 0
}

func runSeekAbsolute(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	params, pos, err := parseGuardFlags(args)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	if len(pos) != 1 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "seek-to requires one position (e.g. 90s or 01:30)"), 2)
	}
	posMs, err := ParsePositionMs(pos[0])
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	params.PositionMs = &posMs
	var res PlaybackCommandResult
	if _, err := client.Call(ctx, "playback.seek_to", params, &res); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		return writeJSON(stdout, res)
	}
	if res.Status != nil {
		fmt.Fprintln(stdout, formatStatusLine(*res.Status))
	}
	return 0
}

func runRate(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	params, pos, err := parseGuardFlags(args)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	if len(pos) != 1 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "rate requires a playback speed between 0.5 and 3.0"), 2)
	}
	r, err := strconv.ParseFloat(pos[0], 64)
	if err != nil || math.IsNaN(r) || math.IsInf(r, 0) || r < 0.5 || r > 3.0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid rate %q: must be between 0.5 and 3.0", pos[0])), 2)
	}
	params.Rate = &r
	var res PlaybackCommandResult
	if _, err := client.Call(ctx, "playback.rate", params, &res); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		return writeJSON(stdout, res)
	}
	if res.Status != nil {
		fmt.Fprintln(stdout, formatStatusLine(*res.Status))
	}
	return 0
}

func runVolume(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	params, pos, err := parseGuardFlags(args)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	if params.IfIdle {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--if-idle is not valid for volume"), 2)
	}
	if len(pos) != 1 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "volume requires an integer level between 0 and 100"), 2)
	}
	v, err := strconv.Atoi(pos[0])
	if err != nil || v < 0 || v > 100 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid volume %q (expected 0..100)", pos[0])), 2)
	}
	var res PlaybackCommandResult
	if _, err := client.Call(ctx, "playback.volume", VolumeCommandParams{Volume: &v, ExpectedSessionID: params.ExpectedSessionID}, &res); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		return writeJSON(stdout, res)
	}
	if res.Status != nil && res.Status.Volume != nil && res.Status.Muted != nil {
		fmt.Fprintf(stdout, "volume=%d muted=%t\n", *res.Status.Volume, *res.Status.Muted)
	} else {
		fmt.Fprintf(stdout, "volume=%d\n", v)
	}
	return 0
}

func runMute(ctx context.Context, client *Client, muted bool, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	params, pos, err := parseGuardFlags(args)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	if params.IfIdle {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--if-idle is not valid for mute/unmute"), 2)
	}
	if len(pos) > 0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "mute/unmute takes no positional arguments"), 2)
	}
	var res PlaybackCommandResult
	if _, err := client.Call(ctx, "playback.mute", MuteCommandParams{Muted: &muted, ExpectedSessionID: params.ExpectedSessionID}, &res); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		return writeJSON(stdout, res)
	}
	if res.Status != nil && res.Status.Volume != nil && res.Status.Muted != nil {
		fmt.Fprintf(stdout, "volume=%d muted=%t\n", *res.Status.Volume, *res.Status.Muted)
	} else if muted {
		fmt.Fprintln(stdout, "muted")
	} else {
		fmt.Fprintln(stdout, "unmuted")
	}
	return 0
}

func runStatus(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	follow := false
	for _, a := range args {
		if a == "--follow" || a == "-f" {
			follow = true
			continue
		}
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown flag %q", a)), 2)
	}
	if follow {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		err := client.FollowStatus(ctx, func(st PlaybackStatus) error {
			if jsonOut {
				return enc.Encode(st)
			}
			_, werr := fmt.Fprintln(stdout, formatStatusLine(st))
			return werr
		})
		if err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		return 0
	}
	var st PlaybackStatus
	if _, err := client.Call(ctx, "status", nil, &st); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		return writeJSON(stdout, st)
	}
	fmt.Fprintln(stdout, formatStatusLine(st))
	return 0
}

func writeJSON(w io.Writer, v any) int {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return 0
}

func writeCLIError(stdout, stderr io.Writer, jsonOut bool, apiErr *APIError, exitCode int) int {
	if apiErr == nil {
		apiErr = NewError(CodeInternalError, "unknown error")
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(map[string]any{
			"ok":    false,
			"error": apiErr,
		})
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
			parts = append(parts, fmt.Sprintf("%s/%s", formatDurationShort(*st.PositionMs), formatDurationShort(*st.DurationMs)))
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
	if ms < 0 {
		ms = 0
	}
	sec := ms / 1000
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func parsePaginationFlags(args []string) (limit, offset int, positional []string, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--limit":
			if i+1 >= len(args) {
				return 0, 0, nil, NewError(CodeInvalidArgument, "--limit requires a value")
			}
			i++
			v, perr := strconv.Atoi(args[i])
			if perr != nil || v <= 0 {
				return 0, 0, nil, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --limit %q", args[i]))
			}
			limit = v
		case strings.HasPrefix(a, "--limit="):
			raw := strings.TrimPrefix(a, "--limit=")
			v, perr := strconv.Atoi(raw)
			if perr != nil || v <= 0 {
				return 0, 0, nil, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --limit %q", raw))
			}
			limit = v
		case a == "--offset":
			if i+1 >= len(args) {
				return 0, 0, nil, NewError(CodeInvalidArgument, "--offset requires a value")
			}
			i++
			v, perr := strconv.Atoi(args[i])
			if perr != nil || v < 0 {
				return 0, 0, nil, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --offset %q", args[i]))
			}
			offset = v
		case strings.HasPrefix(a, "--offset="):
			raw := strings.TrimPrefix(a, "--offset=")
			v, perr := strconv.Atoi(raw)
			if perr != nil || v < 0 {
				return 0, 0, nil, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --offset %q", raw))
			}
			offset = v
		case strings.HasPrefix(a, "--"):
			return 0, 0, nil, NewError(CodeInvalidArgument, fmt.Sprintf("unknown flag %q", a))
		default:
			positional = append(positional, a)
		}
	}
	return limit, offset, positional, nil
}

func runStations(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	if len(args) == 0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "stations requires a subcommand: search | play"), 2)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "search":
		limit, offset, pos, err := parsePaginationFlags(rest)
		if err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
		}
		var page StationPage
		if _, err := client.Call(ctx, "stations.search", SearchParams{
			Query:  strings.Join(pos, " "),
			Limit:  limit,
			Offset: offset,
		}, &page); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, page)
		}
		for _, st := range page.Items {
			fmt.Fprintf(stdout, "%s\t%s\t%s\n", st.StationUUID, st.Name, st.Country)
		}
		return 0
	case "play":
		params, pos, err := parseGuardFlags(rest)
		if err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
		}
		if len(pos) != 1 {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "stations play requires <station_uuid>"), 2)
		}
		params.StationUUID = pos[0]
		var res PlaybackCommandResult
		if _, err := client.Call(ctx, "stations.play", params, &res); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, res)
		}
		if res.Status != nil {
			fmt.Fprintln(stdout, formatStatusLine(*res.Status))
		}
		return 0
	default:
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown stations subcommand %q", sub)), 2)
	}
}

func runFavorites(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	if len(args) == 0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "favorites requires a subcommand: list | add | remove"), 2)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		limit, offset, pos, err := parsePaginationFlags(rest)
		if err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
		}
		var page StationPage
		if _, err := client.Call(ctx, "favorites.list", SearchParams{
			Query:  strings.Join(pos, " "),
			Limit:  limit,
			Offset: offset,
		}, &page); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, page)
		}
		for _, st := range page.Items {
			fmt.Fprintf(stdout, "%s\t%s\n", st.StationUUID, st.Name)
		}
		return 0
	case "add", "remove":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "--") {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("favorites %s requires <station_uuid>", sub)), 2)
		}
		var res FavoriteMutationResult
		if _, err := client.Call(ctx, "favorites."+sub, FavoriteMutationParams{StationUUID: rest[0]}, &res); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "%s favorite=%v\n", res.StationUUID, res.Favorite)
		return 0
	default:
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown favorites subcommand %q", sub)), 2)
	}
}

func runQueue(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	if len(args) == 0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "queue requires a subcommand: list | add | play-next | move | remove | clear"), 2)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		limit, offset, pos, err := parsePaginationFlags(rest)
		if err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
		}
		if len(pos) > 0 {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "queue list takes no positional arguments"), 2)
		}
		var page EpisodePage
		if _, err := client.Call(ctx, "queue.list", SearchParams{Limit: limit, Offset: offset}, &page); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, page)
		}
		for i, ep := range page.Items {
			fmt.Fprintf(stdout, "%d\t%s\t%s\n", page.Offset+i, ep.ID, ep.Title)
		}
		return 0
	case "add", "play-next", "remove":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "--") {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("queue %s requires <episode_id>", sub)), 2)
		}
		method := "queue." + strings.ReplaceAll(sub, "-", "_")
		var res QueueMutationResult
		if _, err := client.Call(ctx, method, QueueMutationParams{EpisodeID: rest[0]}, &res); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "%s %s (queue=%d)\n", res.Action, res.EpisodeID, res.Total)
		return 0
	case "move":
		if len(rest) != 2 {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "queue move requires <episode_id> <index>"), 2)
		}
		idx, err := strconv.Atoi(rest[1])
		if err != nil || idx < 0 {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid queue index %q", rest[1])), 2)
		}
		var res QueueMutationResult
		if _, err := client.Call(ctx, "queue.move", QueueMutationParams{EpisodeID: rest[0], ToIndex: &idx}, &res); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "moved %s to %d (queue=%d)\n", res.EpisodeID, idx, res.Total)
		return 0
	case "clear":
		if len(rest) > 0 {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "queue clear takes no arguments"), 2)
		}
		var res QueueClearResult
		if _, err := client.Call(ctx, "queue.clear", struct{}{}, &res); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "cleared %d (queue=%d)\n", res.Cleared, res.Total)
		return 0
	default:
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown queue subcommand %q", sub)), 2)
	}
}

func runTranscript(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	var p TranscriptQueryParams
	for i := 0; i < len(args); i++ {
		a := args[i]
		nextVal := func(flag string) (string, error) {
			if eq := strings.IndexByte(a, '='); eq >= 0 {
				return a[eq+1:], nil
			}
			if i+1 >= len(args) {
				return "", NewError(CodeInvalidArgument, flag+" requires a value")
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--from" || strings.HasPrefix(a, "--from="):
			raw, err := nextVal("--from")
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			ms, err := ParsePositionMs(raw)
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			p.FromMs = &ms
		case a == "--to" || strings.HasPrefix(a, "--to="):
			raw, err := nextVal("--to")
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			ms, err := ParsePositionMs(raw)
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			p.ToMs = &ms
		case a == "--around" || strings.HasPrefix(a, "--around="):
			raw, err := nextVal("--around")
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			ms, err := ParsePositionMs(raw)
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			p.AroundMs = &ms
		case a == "--window" || strings.HasPrefix(a, "--window="):
			raw, err := nextVal("--window")
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			ms, err := ParsePositionMs(raw)
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			p.WindowMs = &ms
		case a == "--limit" || strings.HasPrefix(a, "--limit="):
			raw, err := nextVal("--limit")
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			v, perr := strconv.Atoi(raw)
			if perr != nil || v <= 0 {
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --limit %q", raw)), 2)
			}
			p.Limit = v
		case a == "--offset" || strings.HasPrefix(a, "--offset="):
			raw, err := nextVal("--offset")
			if err != nil {
				return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
			}
			v, perr := strconv.Atoi(raw)
			if perr != nil || v < 0 {
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --offset %q", raw)), 2)
			}
			p.Offset = v
		case strings.HasPrefix(a, "--"):
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown flag %q", a)), 2)
		default:
			if p.EpisodeID != "" {
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "transcript accepts at most one episode_id"), 2)
			}
			p.EpisodeID = a
		}
	}

	var raw json.RawMessage
	if _, err := client.Call(ctx, "transcript.get", p, &raw); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		_, _ = stdout.Write(raw)
		_, _ = stdout.Write([]byte("\n"))
		return 0
	}
	var page struct {
		Status string `json:"status"`
		Items  []struct {
			StartMs int64  `json:"start_ms"`
			Text    string `json:"text"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInternalError, err.Error()), 1)
	}
	if len(page.Items) == 0 {
		fmt.Fprintf(stdout, "(%s)\n", page.Status)
		return 0
	}
	for _, item := range page.Items {
		fmt.Fprintf(stdout, "[%s] %s\n", formatDurationShort(item.StartMs), item.Text)
	}
	return 0
}

func runDownloads(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	if len(args) == 0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "downloads requires a subcommand: list | status | add | pause | cancel | stats | remove"), 2)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "list":
		var p DownloadListParams
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch {
			case a == "--state":
				if i+1 >= len(rest) {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--state requires a value"), 2)
				}
				i++
				p.State = strings.TrimSpace(rest[i])
			case strings.HasPrefix(a, "--state="):
				p.State = strings.TrimSpace(strings.TrimPrefix(a, "--state="))
			case a == "--limit":
				if i+1 >= len(rest) {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--limit requires a value"), 2)
				}
				i++
				v, perr := strconv.Atoi(rest[i])
				if perr != nil || v <= 0 {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --limit %q", rest[i])), 2)
				}
				p.Limit = v
			case strings.HasPrefix(a, "--limit="):
				raw := strings.TrimPrefix(a, "--limit=")
				v, perr := strconv.Atoi(raw)
				if perr != nil || v <= 0 {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --limit %q", raw)), 2)
				}
				p.Limit = v
			case a == "--offset":
				if i+1 >= len(rest) {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--offset requires a value"), 2)
				}
				i++
				v, perr := strconv.Atoi(rest[i])
				if perr != nil || v < 0 {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --offset %q", rest[i])), 2)
				}
				p.Offset = v
			case strings.HasPrefix(a, "--offset="):
				raw := strings.TrimPrefix(a, "--offset=")
				v, perr := strconv.Atoi(raw)
				if perr != nil || v < 0 {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --offset %q", raw)), 2)
				}
				p.Offset = v
			case strings.HasPrefix(a, "--"):
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown flag %q", a)), 2)
			default:
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "downloads list takes no positional arguments"), 2)
			}
		}
		if !IsValidDownloadStateFilter(p.State) {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --state %q (expected queued|downloading|paused|cancelled|failed|complete|stale)", p.State)), 2)
		}
		var page DownloadPage
		if _, err := client.Call(ctx, "downloads.list", p, &page); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, page)
		}
		for _, dl := range page.Items {
			fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl), dl.FeedTitle, dl.Title)
		}
		return 0
	case "status":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "--") {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "downloads status requires <episode_id>"), 2)
		}
		var dl DownloadSummary
		if _, err := client.Call(ctx, "downloads.status", DownloadEpisodeParams{EpisodeID: rest[0]}, &dl); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, dl)
		}
		if dl.Error != "" {
			fmt.Fprintf(stdout, "%s\t%s\t%s\terror=%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl), dl.Error)
		} else {
			fmt.Fprintf(stdout, "%s\t%s\t%s\n", dl.EpisodeID, dl.State, formatDownloadProgress(dl))
		}
		return 0
	case "add", "pause", "cancel":
		if len(rest) != 1 || strings.HasPrefix(rest[0], "--") {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("downloads %s requires <episode_id>", sub)), 2)
		}
		method := "downloads." + sub
		if sub == "add" {
			method = "downloads.enqueue"
		}
		var res DownloadMutationResult
		if _, err := client.Call(ctx, method, DownloadEpisodeParams{EpisodeID: rest[0]}, &res); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "%s %s (state=%s)\n", res.Action, res.EpisodeID, res.Download.State)
		return 0
	default:
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown downloads subcommand %q", sub)), 2)
	}
}

func runSleep(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	if len(args) == 0 {
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "sleep requires a subcommand: get | set | cancel"), 2)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "get":
		if len(rest) > 0 {
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "sleep get takes no arguments"), 2)
		}
		var st SleepTimerStatus
		if _, err := client.Call(ctx, "sleep.get", struct{}{}, &st); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, st)
		}
		fmt.Fprintln(stdout, formatSleepStatusLine(st))
		return 0
	case "set":
		var p SleepSetParams
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch {
			case a == "--minutes" || strings.HasPrefix(a, "--minutes="):
				if p.Minutes != nil {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "duplicate --minutes flag"), 2)
				}
				raw := ""
				if eq := strings.IndexByte(a, '='); eq >= 0 {
					raw = a[eq+1:]
				} else {
					if i+1 >= len(rest) {
						return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--minutes requires a value"), 2)
					}
					i++
					raw = rest[i]
				}
				v, err := strconv.Atoi(raw)
				if err != nil {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --minutes %q", raw)), 2)
				}
				p.Minutes = &v
			case a == "--end-of-episode":
				if p.EndOfEpisode {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "duplicate --end-of-episode flag"), 2)
				}
				p.EndOfEpisode = true
			case a == "--session-id" || strings.HasPrefix(a, "--session-id="):
				if p.ExpectedSessionID != nil {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "duplicate --session-id flag"), 2)
				}
				raw := ""
				if eq := strings.IndexByte(a, '='); eq >= 0 {
					raw = a[eq+1:]
				} else {
					if i+1 >= len(rest) {
						return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--session-id requires a value"), 2)
					}
					i++
					raw = rest[i]
				}
				id, err := strconv.ParseUint(raw, 10, 64)
				if err != nil {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --session-id %q", raw)), 2)
				}
				p.ExpectedSessionID = &id
			default:
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown sleep set argument %q", a)), 2)
			}
		}
		if err := p.Validate(); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
		}
		var res SleepMutationResult
		if _, err := client.Call(ctx, "sleep.set", p, &res); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, res)
		}
		fmt.Fprintln(stdout, formatSleepStatusLine(res.Timer))
		return 0
	case "cancel":
		var p SleepCancelParams
		for i := 0; i < len(rest); i++ {
			a := rest[i]
			switch {
			case a == "--generation" || strings.HasPrefix(a, "--generation="):
				if p.ExpectedGeneration != nil {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "duplicate --generation flag"), 2)
				}
				raw := ""
				if eq := strings.IndexByte(a, '='); eq >= 0 {
					raw = a[eq+1:]
				} else {
					if i+1 >= len(rest) {
						return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, "--generation requires a value"), 2)
					}
					i++
					raw = rest[i]
				}
				gen, err := strconv.ParseUint(raw, 10, 64)
				if err != nil {
					return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("invalid --generation %q", raw)), 2)
				}
				p.ExpectedGeneration = &gen
			default:
				return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown sleep cancel argument %q", a)), 2)
			}
		}
		var res SleepMutationResult
		if _, err := client.Call(ctx, "sleep.cancel", p, &res); err != nil {
			return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
		}
		if jsonOut {
			return writeJSON(stdout, res)
		}
		fmt.Fprintf(stdout, "%s (%s)\n", res.Action, formatSleepStatusLine(res.Timer))
		return 0
	default:
		return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInvalidArgument, fmt.Sprintf("unknown sleep subcommand %q", sub)), 2)
	}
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
	fmt.Fprint(w, `Usage: radio-desktop ctl <command> [args] [--json]
       radioctl <command> [args] [--json]

Playback commands:
  play [--if-idle] [--session-id ID]       Start or resume playback
  pause [--session-id ID]                  Pause playback
  stop [--session-id ID]                   Stop playback and cancel connecting
  toggle [--session-id ID]                 Toggle play/pause
  seek <+15s|-15s> [--session-id ID]       Relative seek on podcasts (signed offset required)
  seek-to <90s|01:30> [--session-id ID]    Absolute seek on podcasts
  rate <0.5..3.0> [--session-id ID]        Set podcast playback speed (persists podcastSpeed, matching UI [ / ])
  volume <0..100> [--session-id ID]        Set live playback volume (persists volume preference)
  mute [--session-id ID]                   Mute live playback
  unmute [--session-id ID]                 Unmute live playback
  sleep get                                Inspect current sleep timer
  sleep set --minutes <1..1440>            Start or replace countdown sleep timer
  sleep set --end-of-episode [--session-id ID]
                                           Stop playback at the end of the active podcast episode
  sleep cancel [--generation N]            Cancel the active sleep timer
  status [--follow] [--json]               Print current playback status (or stream NDJSON with --follow)

Library & query commands (read-only queries run in Go without waking the WebView):
  catalog status|sync                    Read persisted state or trigger background sync
  stations get <uuid>
  stations countries|languages|tags [--prefix TEXT] [--source all|favorites|history|custom] [--limit N] [--offset N]
  stations custom add <name> <url> [--homepage URL]
  stations custom remove <uuid>
  history remove <uuid> | history clear
  stations search <query> [--limit N] [--offset N]
  stations play-url <url> [--if-idle] [--session-id ID]
  episodes play-transient <url> [--title TEXT] [--feed-url URL] [--guid GUID] [--start-at-ms N] [--if-idle] [--session-id ID]
  episodes play-transient --playback-id ID [--start-at-ms N] [--if-idle] [--session-id ID]
  stations play <uuid> [--if-idle] [--session-id ID]
  favorites list [--limit N] [--offset N]
  favorites add|remove <uuid>
  capabilities
  bookmarks list <episode_id> [--limit N] [--offset N]
  bookmarks add <episode_id> --at <seconds|duration|MM:SS|HH:MM:SS> [--note TEXT] [--allow-duplicate]
  bookmarks edit <bookmark_id> --note TEXT  Replace the full note (empty clears it)
  bookmarks delete <bookmark_id>
  speech task status|cancel               Inspect or cancel a runtime/model task
  speech runtime setup                    Start native runtime setup
  speech model prepare [model_id]         Start combined runtime and model setup
  speech model install <model_id>         Start model and shared VAD installation
  speech model verify|remove <model_id>   Verify or delete a model
  speech doctor|models                     Check local ASR readiness or list selectable models
  transcription fetch <episode_id>         Fetch and cache RSS captions without starting ASR
  transcription start|cancel <episode_id>  Start local ASR from zero or request cancellation
  transcription status <episode_id>        Inspect job progress and local caption coverage
  resolve <radiodesktop://...>             Match a share link locally without network access
  feeds list [query] [--limit N] [--offset N]
  settings get
  settings update --patch '{"appearance":"dark"}'
  feeds refresh [feed_id]
  feeds unsubscribe <feed_id>
  feeds settings get <feed_id>
  feeds settings update <feed_id> --patch '{"speed":1.5,"autoDownload":true}'
  feeds get <feed_id>
  episodes search [query] [--feed-id ID] [--view all|inbox|continue|history|saved]
                  [--status all|unplayed|progress|played] [--downloaded-only] [--limit N] [--offset N]
  episodes get <episode_id>
  episodes play <episode_id> [--start-at-ms N | --from-start] [--if-idle] [--session-id ID]
  episodes save|unsave <episode_id>
  episodes mark --played|--unplayed <episode_id> [episode_id ...]
  episodes dismiss-inbox <episode_id> [episode_id ...]
  transcripts search <query> [--feed-id ID] [--episode-id ID ...] [--scope all|queue|recent]
                     [--max-episodes N] [--limit N] [--offset N]
  podcasts categories
  podcasts charts [--country CC] [--category ID_OR_SLUG] [--limit N] [--random]
  podcasts channel-shows <artist_id> [--country CC] [--limit N]
  podcasts discover <url>
  podcasts search <query> [--country CC] [--limit N]   Send search terms to Apple
  podcasts preview <candidate_id>                     Fetch public feed evidence
  podcasts subscribe <preview_id>                     Save subscription and start sync
  queue list [--limit N] [--offset N]
  queue add|play-next|remove <episode_id>
  queue move <episode_id> <index>
  queue clear
  downloads stats
  downloads remove <episode_id>
  downloads list [--state STATE] [--limit N] [--offset N]
  downloads status <episode_id>
  downloads add|pause|cancel <episode_id>
  transcript [episode_id] [--from TIME] [--to TIME] [--around TIME] [--window TIME] [--limit N] [--offset N]

MCP stdio bridge:
  radio-desktop mcp                        All MCP tools are enabled by default

Global flags:
  --json                                   Emit machine-readable JSON on stdout
  -h, --help                               Show this help
`)
}

// Placeholder error check helper used by Stage 2 MCP/CLI extensions.
func isAPIErrorCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code
}
