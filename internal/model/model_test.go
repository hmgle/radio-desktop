package model

import (
	"reflect"
	"strings"
	"testing"
)

func TestStationCandidatesAndSearch(t *testing.T) {
	s := Station{Name: "Jazz FM", Country: "France", URLResolved: "https://example.com/live", URL: "ftp://example.com/live"}
	got := s.StreamCandidates([]string{"https://example.com/live", "http://example.com/backup", "javascript:alert(1)"})
	want := []string{"https://example.com/live", "http://example.com/backup"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("candidates = %v", got)
	}
	if !strings.Contains(s.SearchText(), "jazz fm france") {
		t.Fatalf("search = %q", s.SearchText())
	}
}

func TestStationIDs(t *testing.T) {
	if !ValidUUID("aaaaaaaa-1111-2222-3333-444444444444") || ValidUUID("aaaaaaaa-1111-2222-3333-44444444444g") {
		t.Fatal("invalid UUID validation")
	}
	a, err := NewCustomUUID()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewCustomUUID()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || !strings.HasPrefix(a, "custom-") {
		t.Fatalf("custom IDs = %q, %q", a, b)
	}
}

func TestStationTokensAreUnique(t *testing.T) {
	s := Station{Language: "French, french, English", LanguageCodes: "french,en", Tags: "jazz, Jazz, news"}
	if got := s.Languages(); !reflect.DeepEqual(got, []string{"french", "english", "en"}) {
		t.Fatalf("languages = %v", got)
	}
	if got := s.TagList(); !reflect.DeepEqual(got, []string{"jazz", "news"}) {
		t.Fatalf("tags = %v", got)
	}
}

func TestCueWordTimingsSanitizeAndRebase(t *testing.T) {
	// Surrogate pair (😀 is 2 UTF-16 code units, 你/好 are 1 each).
	if got := UTF16Len("你好😀"); got != 4 {
		t.Fatalf("UTF16Len = %d, want 4", got)
	}

	// Valid words with co-timed merge and out-of-range end clamp.
	got := SanitizeCueWords("Hello world!", 1000, []uint32{100, 5, 100, 6, 1500, 12})
	want := []uint32{100, 6, 1000, 12}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SanitizeCueWords = %v, want %v", got, want)
	}

	// Malformed inputs fail open to nil.
	for name, bad := range map[string][]uint32{
		"odd":           {0, 5, 100},
		"single":        {0, 12},
		"nonMonotonic":  {200, 5, 100, 12},
		"badEnd":        {0, 5, 100, 11},
		"duplicateEnd":  {0, 5, 100, 5, 200, 12},
		"allCollapsed":  {100, 5, 100, 12},
		"exceedTextLen": {0, 5, 100, 13},
	} {
		if w := SanitizeCueWords("Hello world!", 1000, bad); w != nil {
			t.Fatalf("%s: expected nil, got %v", name, w)
		}
	}

	// Rebase shifts relative timestamps when leading edge is clipped.
	rebased := RebaseCueWords("Hello world!", 1000, 1150, 1900, []uint32{100, 5, 500, 12})
	wantRebased := []uint32{0, 5, 350, 12}
	if !reflect.DeepEqual(rebased, wantRebased) {
		t.Fatalf("RebaseCueWords = %v, want %v", rebased, wantRebased)
	}

	// StripCueWords removes optional timings without mutating source slice.
	src := []PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "Hello world!", Words: []uint32{0, 5, 500, 12}}}
	if !HasAnyCueWords(src) {
		t.Fatal("expected HasAnyCueWords true")
	}
	stripped := StripCueWords(src)
	if HasAnyCueWords(stripped) || len(src[0].Words) == 0 {
		t.Fatalf("StripCueWords mutated source or failed to strip: src=%+v stripped=%+v", src, stripped)
	}
}
