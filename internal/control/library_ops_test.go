package control

import (
	"slices"
	"testing"
)

func TestDecodeLibraryOpRequestValidation(t *testing.T) {
	if _, err := DecodeLibraryOpRequest("episodes.save", []byte(`{"episodeId":"ep1"}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument when saved missing, got %v", err)
	}
	if _, err := DecodeLibraryOpRequest("episodes.save", []byte(`{"episodeId":"ep1","saved":false,"extra":1}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for unknown key, got %v", err)
	}
	req, err := DecodeLibraryOpRequest("episodes.save", []byte(`{"episodeId":"ep1","saved":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := req.(*EpisodeSaveParams); p.EpisodeID != "ep1" || p.Saved == nil || *p.Saved {
		t.Fatalf("unexpected save params: %+v", p)
	}

	if _, err := DecodeLibraryOpRequest("episodes.mark", []byte(`{"episodeIds":[],"played":true}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for empty episodeIds, got %v", err)
	}
	if _, err := DecodeLibraryOpRequest("episodes.mark", []byte(`{"episodeIds":["ep1"]}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for missing played, got %v", err)
	}
	if _, err := DecodeLibraryOpRequest("episodes.mark", []byte(`{"episodeIds":["  "],"played":false}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for blank episodeId, got %v", err)
	}
	if _, err := DecodeLibraryOpRequest("episodes.dismiss_inbox", []byte(`{"episodeIds":[]}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for empty dismiss episodeIds, got %v", err)
	}
	longID := make([]byte, maxEpisodeIDBytes+1)
	for i := range longID {
		longID[i] = 'a'
	}
	if _, err := DecodeLibraryOpRequest("episodes.dismiss_inbox", []byte(`{"episodeIds":["`+string(longID)+`"]}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for oversized episodeId, got %v", err)
	}
}

func TestParseLibraryOpCLICommands(t *testing.T) {
	method, p, err := parsePodcastArgs([]string{"episodes", "save", "ep-1"})
	if err != nil || method != "episodes.save" {
		t.Fatalf("save: method=%q err=%v", method, err)
	}
	sp := p.(EpisodeSaveParams)
	if sp.EpisodeID != "ep-1" || sp.Saved == nil || !*sp.Saved {
		t.Fatalf("unexpected save params: %+v", sp)
	}

	method, p, err = parsePodcastArgs([]string{"episodes", "unsave", "ep-1"})
	if err != nil || method != "episodes.save" {
		t.Fatalf("unsave: method=%q err=%v", method, err)
	}
	sp = p.(EpisodeSaveParams)
	if sp.EpisodeID != "ep-1" || sp.Saved == nil || *sp.Saved {
		t.Fatalf("unexpected unsave params: %+v", sp)
	}

	method, p, err = parsePodcastArgs([]string{"episodes", "mark", "--unplayed", "ep-1", "ep-2"})
	if err != nil || method != "episodes.mark" {
		t.Fatalf("mark: method=%q err=%v", method, err)
	}
	mp := p.(EpisodeMarkParams)
	if mp.Played == nil || *mp.Played || !slices.Equal(mp.EpisodeIDs, []string{"ep-1", "ep-2"}) {
		t.Fatalf("unexpected mark params: %+v", mp)
	}
	if _, _, err := parsePodcastArgs([]string{"episodes", "mark", "ep-1"}); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected error without --played/--unplayed, got %v", err)
	}
	if _, _, err := parsePodcastArgs([]string{"episodes", "mark", "--played", "--unplayed", "ep-1"}); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected error with both flags, got %v", err)
	}

	method, p, err = parsePodcastArgs([]string{"episodes", "dismiss-inbox", "ep-1", "ep-2"})
	if err != nil || method != "episodes.dismiss_inbox" {
		t.Fatalf("dismiss-inbox: method=%q err=%v", method, err)
	}
	dp := p.(EpisodeDismissInboxParams)
	if !slices.Equal(dp.EpisodeIDs, []string{"ep-1", "ep-2"}) {
		t.Fatalf("unexpected dismiss params: %+v", dp)
	}
}
