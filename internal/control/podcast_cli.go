package control

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
)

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

// Parse flags on either side of the query, matching the existing ctl syntax.
func parsePodcastArgs(args []string) (string, any, error) {
	bad := invalidArgument("invalid podcast command or arguments (see ctl --help)")
	if len(args) == 1 && args[0] == "capabilities" {
		return "hello", nil, nil
	}
	if len(args) < 2 {
		return "", nil, bad
	}
	if args[0] == "stations" && args[1] == "play-url" {
		return parseTemporaryPlay("stations.play_url", args[2:])
	}
	if args[0] == "episodes" && args[1] == "play-transient" {
		return parseTemporaryPlay("episodes.play_transient", args[2:])
	}
	if args[0] == "catalog" || args[0] == "history" || args[0] == "stations" {
		return parseRadioArgs(args)
	}
	if args[0] == "bookmarks" {
		return parseBookmarkCommand(args)
	}
	if args[0] == "resolve" {
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" || strings.HasPrefix(args[1], "-") {
			return "", nil, bad
		}
		return "links.resolve", LinkParams{Link: args[1]}, nil
	}
	method := args[0] + "." + args[1]
	switch method {
	case "podcasts.categories", "podcasts.charts", "podcasts.channel-shows", "podcasts.discover":
		return parseBrowseArgs(method, args[2:])
	}
	if args[0] == "speech" && len(args) >= 3 {
		method += "." + args[2]
		switch method {
		case "speech.task.status", "speech.task.cancel", "speech.runtime.setup":
			if len(args) != 3 {
				return "", nil, bad
			}
			return method, struct{}{}, nil
		case "speech.model.install", "speech.model.verify", "speech.model.remove", "speech.model.prepare":
			var p SpeechModelParams
			if len(args) == 4 {
				p.ModelID = &args[3]
			} else if len(args) != 3 {
				return "", nil, bad
			}
			return method, p, p.validate(method)
		default:
			return "", nil, bad
		}
	}
	if method == "feeds.settings" && len(args) >= 3 {
		method += "." + args[2]
		args = args[1:]
	}
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var search SearchParams
	var episodes EpisodeSearchParams
	var play PlayEpisodeParams
	var transcript TranscriptSearchParams
	var directory DirectoryParams
	var one bool
	switch method {
	case "feeds.refresh", "feeds.unsubscribe", "feeds.settings.get", "feeds.settings.update":
		var rawPatch json.RawMessage
		var p FeedMaintenanceParams
		rest := args[2:]
		if method == "feeds.settings.update" {
			if len(rest) < 2 {
				return "", nil, bad
			}
			rawPatch = patchFlag(rest[1:])
			rest = rest[:1]
		}
		if len(rest) == 1 && !strings.HasPrefix(rest[0], "-") {
			p.FeedID = rest[0]
		} else if len(rest) != 0 || method != "feeds.refresh" {
			return "", nil, bad
		}
		err := p.validate(method, rawPatch)
		return method, p, err
	case "settings.update":
		patch, err := decodeSettingsPatch(patchFlag(args[2:]))
		return method, SettingsParams{Patch: patch}, err
	case "downloads.remove":
		if len(args) != 3 || strings.HasPrefix(args[2], "-") || strings.TrimSpace(args[2]) == "" {
			return "", nil, bad
		}
		return method, EpisodeParams{EpisodeID: args[2]}, nil
	case "settings.get", "downloads.stats", "speech.doctor", "speech.models":
		if len(args) != 2 {
			return "", nil, bad
		}
		return method, nil, nil
	case "feeds.list", "episodes.search", "transcripts.search":
		fs.IntVar(&search.Limit, "limit", 0, "")
		fs.IntVar(&search.Offset, "offset", 0, "")
		if method == "episodes.search" {
			fs.StringVar(&episodes.FeedID, "feed-id", "", "")
			fs.StringVar(&episodes.View, "view", "", "")
			fs.StringVar(&episodes.Status, "status", "", "")
			fs.BoolVar(&episodes.DownloadedOnly, "downloaded-only", false, "")
		}
		if method == "transcripts.search" {
			fs.StringVar(&transcript.FeedID, "feed-id", "", "")
			fs.StringVar(&transcript.Scope, "scope", "", "")
			fs.IntVar(&transcript.MaxEpisodes, "max-episodes", 0, "")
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
		fs.Func("start-at-ms", "", func(raw string) error {
			n, err := strconv.ParseInt(raw, 10, 64)
			play.StartAtMs = &n
			return err
		})
		fs.Func("session-id", "", func(raw string) error {
			n, err := strconv.ParseUint(raw, 10, 64)
			play.ExpectedSessionID = &n
			return err
		})
	case "episodes.save", "episodes.unsave":
		one = true
	case "episodes.mark":
		var played, unplayed bool
		var playedCount, unplayedCount int
		fs.BoolFunc("played", "", func(raw string) error {
			if playedCount > 0 {
				return bad
			}
			v, err := strconv.ParseBool(raw)
			if err != nil {
				return bad
			}
			playedCount++
			played = v
			return nil
		})
		fs.BoolFunc("unplayed", "", func(raw string) error {
			if unplayedCount > 0 {
				return bad
			}
			v, err := strconv.ParseBool(raw)
			if err != nil {
				return bad
			}
			unplayedCount++
			unplayed = v
			return nil
		})
		var ids []string
		for rest := args[2:]; len(rest) > 0; {
			if rest[0] == "--" {
				ids = append(ids, rest[1:]...)
				break
			}
			if !strings.HasPrefix(rest[0], "--") {
				ids = append(ids, rest[0])
				rest = rest[1:]
				continue
			}
			if err := fs.Parse(rest); err != nil {
				return "", nil, bad
			}
			rest = fs.Args()
		}
		if played == unplayed {
			return "", nil, invalidArgument("episodes mark requires exactly one of --played or --unplayed")
		}
		p := EpisodeMarkParams{EpisodeIDs: ids, Played: &played}
		return "episodes.mark", p, p.Validate()
	case "episodes.dismiss-inbox":
		var ids []string
		for rest := args[2:]; len(rest) > 0; {
			if rest[0] == "--" {
				ids = append(ids, rest[1:]...)
				break
			}
			if strings.HasPrefix(rest[0], "--") {
				return "", nil, bad
			}
			ids = append(ids, rest[0])
			rest = rest[1:]
		}
		p := EpisodeDismissInboxParams{EpisodeIDs: ids}
		return "episodes.dismiss_inbox", p, p.Validate()
	case "transcription.start", "transcription.fetch", "transcription.cancel", "transcription.status", "feeds.get", "episodes.get", "podcasts.preview", "podcasts.subscribe":
		one = true
	default:
		return "", nil, bad
	}
	var pos []string
	for rest := args[2:]; len(rest) > 0; {
		if rest[0] == "--" {
			pos = append(pos, rest[1:]...)
			break
		}
		if !strings.HasPrefix(rest[0], "--") {
			pos = append(pos, rest[0])
			rest = rest[1:]
			continue
		}
		if err := fs.Parse(rest); err != nil {
			return "", nil, bad
		}
		rest = fs.Args()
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

func runPodcastCommand(ctx context.Context, client *Client, args []string, stdout, stderr io.Writer, jsonOut bool) int {
	method, p, err := parsePodcastArgs(args)
	if err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 2)
	}
	var out json.RawMessage
	if _, err := client.Call(ctx, method, p, &out); err != nil {
		return writeCLIError(stdout, stderr, jsonOut, toAPIError(err), 1)
	}
	if jsonOut {
		return writeJSON(stdout, out)
	}
	if method == "episodes.search" || method == "episodes.query" {
		var page EpisodePage
		if json.Unmarshal(out, &page) != nil {
			return writeCLIError(stdout, stderr, false, NewError(CodeInternalError, "invalid episode page"), 1)
		}
		for _, ep := range page.Items {
			fmt.Fprintf(stdout, "%s\t%s\t%s\n", ep.ID, ep.FeedTitle, ep.Title)
		}
		return 0
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return 1
	}
	return 0
}
