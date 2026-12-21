package control

import (
	"encoding/json"
	"flag"
	"net/url"
	"strconv"
	"strings"

	"radio-desktop/internal/model"
)

type PlayGuards struct {
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
	IfIdle            bool    `json:"ifIdle,omitempty"`
}
type StreamParams struct {
	PlayGuards
	URL string `json:"url"`
}
type TransientParams struct {
	PlayGuards
	model.PodcastTransientEpisode
}
type PlaybackIDParams struct {
	PlayGuards
	PlaybackID string `json:"playbackId"`
	StartAtMs  *int64 `json:"startAtMs,omitempty"`
}

func DecodeTemporaryPlay(method string, raw json.RawMessage) (any, error) {
	if method == "stations.play_url" {
		var p StreamParams
		if err := DecodeParams(raw, &p); err != nil {
			return nil, err
		}
		p.URL = strings.TrimSpace(p.URL)
		if !validStreamURL(p.URL) {
			return nil, invalidArgument("expected HTTP(S) stream URL")
		}
		return p, validatePlayPosition(p.ExpectedSessionID, nil)
	}
	// The token and direct forms have disjoint metadata. Never let callers
	// accidentally combine one episode's identity with another's enclosure.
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
		p.PlaybackID = strings.TrimSpace(p.PlaybackID)
		if p.PlaybackID == "" {
			return nil, invalidArgument("playbackId required")
		}
		return p, validatePlayPosition(p.ExpectedSessionID, p.StartAtMs)
	}
	p := form.TransientParams
	p.URL = strings.TrimSpace(p.URL)
	if p.URL == "" {
		return nil, invalidArgument("url or playbackId required")
	}
	for _, v := range []string{p.URL, p.FeedURL, p.SubscriptionURL, p.FeedImage, p.Website, p.ChaptersURL} {
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.User != nil || !validStreamURL(v) {
			return nil, invalidArgument("expected HTTP(S) podcast URLs without credentials")
		}
	}
	if p.DurationMs < 0 || p.DurationMs > 1<<53-1 || p.Bytes < 0 || p.Bytes > 1<<53-1 {
		return nil, invalidArgument("invalid durationMs or bytes")
	}
	if p.Chapters != nil {
		var payload struct {
			Chapters []json.RawMessage `json:"chapters"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, invalidArgument("invalid chapters")
		}
		for _, chapter := range payload.Chapters {
			var ch struct {
				Title      string `json:"title"`
				PositionMs *int64 `json:"positionMs"`
			}
			if err := DecodeParams(chapter, &ch); err != nil || ch.PositionMs == nil || *ch.PositionMs < 0 || *ch.PositionMs > 1<<53-1 {
				return nil, invalidArgument("invalid chapter")
			}
		}
	}
	return p, validatePlayPosition(p.ExpectedSessionID, p.StartAtMs)
}

func parseTemporaryPlay(method string, args []string) (string, any, error) {
	fs := flag.NewFlagSet(method, flag.ContinueOnError)
	values := map[string]any{}
	fs.Func("session-id", "", func(v string) error {
		n, err := strconv.ParseUint(v, 10, 64)
		values["expectedSessionId"] = n
		return err
	})
	idle := fs.Bool("if-idle", false, "")
	if method == "episodes.play_transient" {
		for name, key := range map[string]string{
			"playback-id": "playbackId", "title": "title", "feed-title": "feedTitle",
			"feed-url": "feedUrl", "subscription-url": "subscriptionUrl", "feed-author": "feedAuthor",
			"feed-image": "feedImage", "local-feed-id": "localFeedId", "guid": "guid",
			"published": "published", "description": "description", "website": "website",
			"mime": "mime", "chapters-url": "chaptersUrl",
		} {
			fs.Func(name, "", func(v string) error { values[key] = v; return nil })
		}
		for name, key := range map[string]string{"start-at-ms": "startAtMs", "bytes": "bytes", "duration-ms": "durationMs"} {
			fs.Func(name, "", func(v string) error { n, err := strconv.ParseInt(v, 10, 64); values[key] = n; return err })
		}
		fs.Func("chapters", "", func(v string) error { values["chapters"] = json.RawMessage(v); return nil })
	}
	pos, err := uniqueFlags(fs, args)
	if err != nil {
		return "", nil, err
	}
	if len(pos) > 1 {
		return "", nil, invalidArgument("expected a single URL or --playback-id")
	}
	if len(pos) == 1 {
		values["url"] = pos[0]
	}
	if *idle {
		values["ifIdle"] = true
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return "", nil, invalidArgument("invalid playback arguments")
	}
	p, err := DecodeTemporaryPlay(method, raw)
	return method, p, err
}
