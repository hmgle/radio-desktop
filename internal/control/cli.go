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
	for _, a := range args {
		if a == "--json" {
			jsonOut = true
			continue
		}
		cleaned = append(cleaned, a)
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
			return writeCLIError(stdout, stderr, jsonOut, NewError(CodeInternalError, err.Error()), 1)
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
	case "status":
		return runStatus(ctx, client, rest, stdout, stderr, jsonOut)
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
			params.IfIdle = true
		case a == "--session-id":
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
  status [--follow] [--json]               Print current playback status (or stream NDJSON with --follow)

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
