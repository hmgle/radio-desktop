package control

import (
	"strings"
	"testing"
)

func TestCatalogCLIRejectsAmbiguousArguments(t *testing.T) {
	for _, cmd := range []string{
		"stations custom add x https://foo --homepage https://a --homepage=https://b",
		"stations tags --limit 2 --limit=1",
		"stations countries --source=all --source custom",
		"stations languages --prefix --limit 1",
		"podcasts charts --random=false --random", "podcasts channel-shows 42 --country us --country=gb",
		"stations play-url https://x --if-idle=false --if-idle",
		"episodes play-transient https://x --playback-id id",
		"episodes play-transient --playback-id id --title foo",
		"episodes play-transient https://x --start-at-ms 0 --start-at-ms=1",
		"episodes play-transient https://x --session-id 2 --session-id=2",
		"history clear x", "catalog sync --force",
	} {
		if _, _, err := parsePodcastArgs(strings.Fields(cmd)); ErrorCode(err) != CodeInvalidArgument {
			t.Fatal(cmd, err)
		}
	}
}

func TestTemporaryPlaybackValidation(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"url":null}`, `{"url":"file:///bad"}`, `{"url":"https://user:pass@x"}`,
		`{"url":"https://x","chapters":[null]}`, `{"url":"https://x","chapters":[{"positionMs":0,"title":null}]}`,
		`{"url":"https://x","chapters":[{"positionMs":0,"positionMs":1}]}`,
		`{"url":"https://x","bytes":-1}`, `{"url":"https://x","extra":1}`, `{"playbackId":"x","startAtMs":-1}`,
		`{"playbackId":"x","ifIdle":null}`, `{"playbackId":"x","url":""}`, `{"playbackId":"x","expectedSessionId":0}`,
	} {
		if _, err := DecodeTemporaryPlay("episodes.play_transient", []byte(raw)); ErrorCode(err) != CodeInvalidArgument {
			t.Fatal(raw, err)
		}
	}
	for _, raw := range []string{`{"url":"bad"}`, `{"url":"https://x","startAtMs":0}`, `{"url":"http://x","expectedSessionId":9007199254740992}`} {
		if _, err := DecodeTemporaryPlay("stations.play_url", []byte(raw)); ErrorCode(err) != CodeInvalidArgument {
			t.Fatal(raw, err)
		}
	}
}
