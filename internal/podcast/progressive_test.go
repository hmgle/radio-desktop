package podcast

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"radio-desktop/internal/model"
	"radio-desktop/internal/speech"
)

func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == speech.WorkerFlag {
		os.Exit(speech.RunWorkerMain(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func TestPartialNextWindowScheduling(t *testing.T) {
	p := &partialTranscript{windowSet: map[int64]struct{}{}}
	idx, ok := p.nextWindow(3_601_000)
	if !ok || idx != 240 {
		t.Fatalf("expected window 240, got (%d, %v)", idx, ok)
	}
	p.addWindow(240)
	if idx, ok = p.nextWindow(3_601_000); !ok || idx != 241 {
		t.Fatalf("expected window 241, got (%d, %v)", idx, ok)
	}
	if idx, ok = p.nextWindow(450_000); !ok || idx != 30 {
		t.Fatalf("seek should prioritize window 30, got (%d, %v)", idx, ok)
	}
	end := int64(3_615_000)
	p.EndMs = &end
	if idx, ok = p.nextWindow(3_601_000); !ok || idx != 0 {
		t.Fatalf("after end reached, expected backfill at 0, got (%d, %v)", idx, ok)
	}
	for i := int64(0); i < 240; i++ {
		p.addWindow(i)
	}
	if idx, ok = p.nextWindow(3_601_000); ok {
		t.Fatalf("expected completion, got window %d", idx)
	}
}

func TestPartialJournalRecoversAfterTornAppend(t *testing.T) {
	dir := t.TempDir()
	ep := model.PodcastEpisode{
		ID:  "journal-ep",
		URL: "https://example.test/audio.mp3",
	}
	p := &partialTranscript{
		Version:   2,
		Media:     ep.Media(),
		Source:    "sensevoice-small-int8:auto:8",
		windowSet: map[int64]struct{}{},
	}
	if err := savePartialTranscript(dir, ep, p); err != nil {
		t.Fatal(err)
	}
	if err := appendPartialWindow(dir, ep, p, 2, []model.PodcastTranscriptCue{{StartMs: 30_000, EndMs: 30_500, Text: "later"}}); err != nil {
		t.Fatal(err)
	}
	if err := appendPartialWindow(dir, ep, p, 0, []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 500, Text: "first"}}); err != nil {
		t.Fatal(err)
	}
	// Simulate crash tearing the final line (no newline).
	f, err := os.OpenFile(partialTranscriptPath(dir, ep.ID), os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`[1,null,[`)
	_ = f.Close()

	rec, ok, err := readPartialTranscript(dir, ep)
	if err != nil || !ok {
		t.Fatalf("readPartialTranscript: ok=%v err=%v", ok, err)
	}
	if idx, has := rec.nextWindow(0); !has || idx != 1 {
		t.Fatalf("expected next window 1, got (%d, %v)", idx, has)
	}
	if len(rec.Segments) != 2 || rec.Segments[0].Text != "first" || rec.Segments[1].Text != "later" {
		t.Fatalf("unexpected recovered segments: %+v", rec.Segments)
	}

	// Changing episode media invalidates partial checkpoint.
	epChanged := ep
	epChanged.URL += "?v=2"
	if cues, ok := LoadPartialTranscript(dir, epChanged); ok || len(cues) > 0 {
		t.Fatalf("expected media mismatch to invalidate partial cache")
	}
}

func TestExportWebVTTAndSRTRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cues := []model.PodcastTranscriptCue{
		{StartMs: 1_234, EndMs: 3_500, Text: "Hello world"},
		{StartMs: 3_661_005, EndMs: 3_664_500, Text: "中文字幕测试"},
		{StartMs: 3_665_000, EndMs: 3_666_000, Text: "Tom & Jerry"},
		{StartMs: 3_666_000, EndMs: 3_667_000, Text: "literal <b> & &lt;"},
		{StartMs: 3_667_000, EndMs: 3_668_000, Text: "2 < 3 & 4 > 3"},
		{StartMs: 3_668_000, EndMs: 3_669_000, Text: "a --> b"},
	}

	vttPath := filepath.Join(dir, "out.vtt")
	if err := ExportTranscript(cues, vttPath); err != nil {
		t.Fatalf("ExportTranscript vtt: %v", err)
	}
	rawVTT, err := os.ReadFile(vttPath)
	if err != nil {
		t.Fatal(err)
	}
	parsedVTT, err := ParseTranscript(rawVTT)
	if err != nil {
		t.Fatalf("ParseTranscript vtt: %v", err)
	}
	if len(parsedVTT) != len(cues) {
		t.Fatalf("VTT round-trip len mismatch: got %d want %d (%+v)", len(parsedVTT), len(cues), parsedVTT)
	}
	for i := range cues {
		if parsedVTT[i].StartMs != cues[i].StartMs || parsedVTT[i].EndMs != cues[i].EndMs || parsedVTT[i].Text != cues[i].Text {
			t.Fatalf("VTT round-trip mismatch at %d: got %+v want %+v", i, parsedVTT[i], cues[i])
		}
	}

	srtPath := filepath.Join(dir, "out.srt")
	if err := ExportTranscript(cues, srtPath); err != nil {
		t.Fatalf("ExportTranscript srt: %v", err)
	}
	rawSRT, err := os.ReadFile(srtPath)
	if err != nil {
		t.Fatal(err)
	}
	parsedSRT, err := ParseTranscript(rawSRT)
	if err != nil {
		t.Fatalf("ParseTranscript srt: %v", err)
	}
	if len(parsedSRT) != len(cues) {
		t.Fatalf("SRT round-trip len mismatch: got %d want %d (%+v)", len(parsedSRT), len(cues), parsedSRT)
	}
	for i := range cues {
		if parsedSRT[i].StartMs != cues[i].StartMs || parsedSRT[i].EndMs != cues[i].EndMs || parsedSRT[i].Text != cues[i].Text {
			t.Fatalf("SRT round-trip mismatch at %d: got %+v want %+v", i, parsedSRT[i], cues[i])
		}
	}
}

func TestEmptyPartialDoesNotMaskFeedAndLoadFeedBypassesPartial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/vtt")
		_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nFeed caption\n"))
	}))
	defer srv.Close()

	dir := t.TempDir()
	ep := model.PodcastEpisode{
		ID:    "ep-empty-partial",
		Title: "Episode",
		URL:   "https://example.test/ep.mp3",
		Transcripts: []model.PodcastTranscriptRef{
			{URL: srv.URL + "/ep.vtt", Mime: "text/vtt"},
		},
	}

	// Empty .partial.json (as left by a first-window failure/cancellation) must NOT mask RSS.
	p := &partialTranscript{
		Version:   2,
		Media:     ep.Media(),
		Source:    "sensevoice-small-int8:auto:8:clip1",
		windowSet: map[int64]struct{}{},
	}
	if err := savePartialTranscript(dir, ep, p); err != nil {
		t.Fatal(err)
	}
	client := NewClient(srv.Client().Transport)
	res, err := client.LoadTranscriptDetailed(context.Background(), dir, ep)
	if err != nil {
		t.Fatalf("LoadTranscriptDetailed with empty partial: %v", err)
	}
	if !res.Complete || res.Source != "feed" || len(res.Cues) != 1 || res.Cues[0].Text != "Feed caption" {
		t.Fatalf("expected RSS feed caption despite empty partial, got %+v", res)
	}

	// Now test non-empty .partial.json on a fresh episode: LoadTranscriptDetailed returns partial,
	// while explicit LoadFeedTranscript bypasses partial and fetches RSS.
	ep2 := ep
	ep2.ID = "ep-nonempty-partial"
	p2 := &partialTranscript{
		Version:   2,
		Media:     ep2.Media(),
		Source:    "sensevoice-small-int8:auto:8:clip1",
		windowSet: map[int64]struct{}{},
	}
	if err := savePartialTranscript(dir, ep2, p2); err != nil {
		t.Fatal(err)
	}
	if err := appendPartialWindow(dir, ep2, p2, 0, []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 1000, Text: "Partial ASR"}}); err != nil {
		t.Fatal(err)
	}

	detailed2, err := client.LoadTranscriptDetailed(context.Background(), dir, ep2)
	if err != nil {
		t.Fatalf("LoadTranscriptDetailed with non-empty partial: %v", err)
	}
	if detailed2.Complete || detailed2.Source != "partial" || len(detailed2.Cues) != 1 || detailed2.Cues[0].Text != "Partial ASR" {
		t.Fatalf("expected non-empty partial from LoadTranscriptDetailed, got %+v", detailed2)
	}

	feed2, err := client.LoadFeedTranscript(context.Background(), dir, ep2)
	if err != nil {
		t.Fatalf("LoadFeedTranscript: %v", err)
	}
	if !feed2.Complete || feed2.Source != "feed" || len(feed2.Cues) != 1 || feed2.Cues[0].Text != "Feed caption" {
		t.Fatalf("expected explicit LoadFeedTranscript to bypass partial and load RSS, got %+v", feed2)
	}

	// Existing complete imported cache must still be protected by LoadFeedTranscript.
	ep3 := ep
	ep3.ID = "ep-complete-import"
	if _, err := saveCachedTranscript(dir, ep3, "import", []model.PodcastTranscriptCue{{StartMs: 0, EndMs: 2000, Text: "Imported caption"}}); err != nil {
		t.Fatal(err)
	}
	protected, err := client.LoadFeedTranscript(context.Background(), dir, ep3)
	if err != nil {
		t.Fatalf("LoadFeedTranscript with existing complete import: %v", err)
	}
	if !protected.Complete || protected.Source != "import" || len(protected.Cues) != 1 || protected.Cues[0].Text != "Imported caption" {
		t.Fatalf("expected complete import cache protected, got %+v", protected)
	}
}

type stubRecognizer struct {
	segmentsByStart map[int64][]speech.Segment
	clipsByStart    map[int64][2]int64
}

func (s *stubRecognizer) Recognize(_ context.Context, chunk *speech.DecodedChunk, onSegment func(speech.Segment) error) error {
	if s.clipsByStart != nil {
		s.clipsByStart[chunk.StartMs] = [2]int64{chunk.ClipStartMs, chunk.ClipEndMs}
	}
	for _, seg := range s.segmentsByStart[chunk.StartMs] {
		if err := onSegment(seg); err != nil {
			return err
		}
	}
	return nil
}

func (s *stubRecognizer) Close() error { return nil }

func TestGenerateProgressiveTranscriptEndToEndAndPromotion(t *testing.T) {
	dir := t.TempDir()
	ep := model.PodcastEpisode{
		ID:         "ep-prog-1",
		Title:      "Progressive Episode",
		URL:        "https://example.test/episode.mp3",
		DurationMs: 25_000,
	}
	// Total audio length is 25s (windows 0: [0,15s), 1: [15s,30s) ends at 25s).
	const totalAudioMs int64 = 25_000
	follower := NewProgressiveFollower(ep, 16_000) // Start at window 1 first!

	var order []int64
	clipsByStart := map[int64][2]int64{}
	var resetCalls int
	var firstResetLen = -1
	var streamed []model.PodcastTranscriptCue

	cues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8},
		Episode:      ep,
		Follower:     follower,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, input string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			order = append(order, startMs)
			avail := totalAudioMs - startMs
			if avail < 0 {
				avail = 0
			}
			if avail > durationMs {
				avail = durationMs
			}
			return &speech.DecodedChunk{
				StartMs:    startMs,
				DurationMs: avail,
				ReachedEOF: avail < durationMs,
			}, nil
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				clipsByStart: clipsByStart,
				segmentsByStart: map[int64][]speech.Segment{
					// Window 1: origin=15_000, start=14_000, length=17_000 (avail=11_000 -> end=25_000)
					14_000: {
						// Midpoint 14_500 -> outside [15_000, 30_000), must be dropped!
						{StartMs: 14_100, EndMs: 14_900, Text: "overlap-before"},
						// Midpoint 16_000 -> kept and clamped to [15_000, 17_500]
						{StartMs: 14_500, EndMs: 17_500, Text: "window-one-cue"},
					},
					// Window 0: origin=0, start=0, length=16_000
					0: {
						{StartMs: 1_000, EndMs: 4_000, Text: "window-zero-cue"},
						// Midpoint 15_500 -> belongs to window 1, dropped here!
						{StartMs: 15_100, EndMs: 15_900, Text: "overlap-after"},
					},
				},
			}, nil
		},
		OnCues: func(reset bool, batch []model.PodcastTranscriptCue) {
			if reset {
				resetCalls++
				if firstResetLen < 0 {
					firstResetLen = len(batch)
				}
				return
			}
			streamed = append(streamed, batch...)
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript: %v", err)
	}
	if resetCalls != 1 || firstResetLen != 0 {
		t.Fatalf("expected explicit initial empty reset before incremental cues, got resetCalls=%d firstResetLen=%d", resetCalls, firstResetLen)
	}
	// Window 1 should run BEFORE window 0 because follower started at 16_000ms.
	if len(order) != 2 || order[0] != 14_000 || order[1] != 0 {
		t.Fatalf("expected decode order [14000, 0], got %v", order)
	}
	// Verify center clip intervals exclude overlap margins from ASR decoding.
	if got := clipsByStart[14_000]; got != [2]int64{1_000, 16_000} {
		t.Fatalf("expected window 1 clip [1000, 16000], got %v", got)
	}
	if got := clipsByStart[0]; got != [2]int64{0, 15_000} {
		t.Fatalf("expected window 0 clip [0, 15000], got %v", got)
	}
	if len(streamed) != 2 || streamed[0].Text != "window-one-cue" || streamed[1].Text != "window-zero-cue" {
		t.Fatalf("unexpected streamed cues: %+v", streamed)
	}
	// Clamped start on window 1 cue should be 15_000.
	if streamed[0].StartMs != 15_000 || streamed[0].EndMs != 17_500 {
		t.Fatalf("expected clamped cue [15000, 17500], got %+v", streamed[0])
	}
	// Final returned cues are sorted and promoted to full cache; .partial.json removed.
	if len(cues) != 2 || cues[0].Text != "window-zero-cue" || cues[1].Text != "window-one-cue" {
		t.Fatalf("unexpected final cues: %+v", cues)
	}
	if _, err := os.Stat(partialTranscriptPath(dir, ep.ID)); !os.IsNotExist(err) {
		t.Fatalf("expected .partial.json removed after promotion")
	}
	loaded, src, ok := loadCachedTranscriptWithSource(dir, ep)
	if !ok || src != "local-asr" || len(loaded) != 2 {
		t.Fatalf("expected promoted full cache with source=local-asr, got ok=%v src=%q len=%d", ok, src, len(loaded))
	}
	rawCache, err := os.ReadFile(transcriptCachePath(dir, ep.ID))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Version        int   `json:"version"`
		EndMs          int64 `json:"endMs"`
		CoveredWindows int   `json:"coveredWindows"`
	}
	if err := json.Unmarshal(rawCache, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Version != transcriptCacheVersionASR || meta.EndMs != totalAudioMs || meta.CoveredWindows != 2 {
		t.Fatalf("expected v2 ASR cache metadata (endMs=%d coveredWindows=2), got %+v", totalAudioMs, meta)
	}
}

func TestProgressiveShortNonEOFWindowsDoNotTruncate(t *testing.T) {
	dir := t.TempDir()
	// Unknown feed duration (0) + short FFmpeg HE-AAC middle windows (26ms..1000ms short)
	// + silent middle window (window 3) + real tail window (window 4 ending at 70s).
	ep := model.PodcastEpisode{
		ID:    "ep-short-frames",
		Title: "HE-AAC Short Windows",
		URL:   "https://example.test/heaac.m4a",
	}
	const totalAudioMs int64 = 70_000
	shortByStart := map[int64]int64{
		0:      15_974, // 26ms short
		14_000: 16_974, // 26ms short (macOS FFmpeg 9.0.2 HE-AAC signature)
		29_000: 16_000, // 1000ms short
		44_000: 16_974, // silent window
	}
	var decodedStarts []int64
	cues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8},
		Episode:      ep,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			decodedStarts = append(decodedStarts, startMs)
			if dur, ok := shortByStart[startMs]; ok {
				return &speech.DecodedChunk{StartMs: startMs, DurationMs: dur, ReachedEOF: false}, nil
			}
			avail := totalAudioMs - startMs
			if avail < 0 {
				avail = 0
			}
			eof := false
			if avail < durationMs {
				eof = true
			} else {
				avail = durationMs
			}
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail, ReachedEOF: eof}, nil
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				segmentsByStart: map[int64][]speech.Segment{
					0:      {{StartMs: 2_000, EndMs: 5_000, Text: "win0"}},
					14_000: {{StartMs: 16_000, EndMs: 19_000, Text: "win1"}},
					29_000: {{StartMs: 31_000, EndMs: 34_000, Text: "win2"}},
					// Window 3 (44_000): intentionally silent (0 cues)
					59_000: {{StartMs: 65_000, EndMs: 69_500, Text: "win4-tail"}},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript: %v", err)
	}
	wantStarts := []int64{0, 14_000, 29_000, 44_000, 59_000}
	if len(decodedStarts) != len(wantStarts) {
		t.Fatalf("expected all 5 windows decoded (%v), got %v", wantStarts, decodedStarts)
	}
	for i := range wantStarts {
		if decodedStarts[i] != wantStarts[i] {
			t.Fatalf("decode start[%d]=%d want %d (all=%v)", i, decodedStarts[i], wantStarts[i], decodedStarts)
		}
	}
	if len(cues) != 4 || cues[3].Text != "win4-tail" || cues[3].EndMs != 69_500 {
		t.Fatalf("expected all 4 cues including real tail, got %+v", cues)
	}
	res, ok := LoadCachedOrPartialTranscript(dir, ep)
	if !ok || !res.Complete || res.Source != "local-asr" || len(res.Cues) != 4 {
		t.Fatalf("expected promoted complete local-asr cache, got ok=%v res=%+v", ok, res)
	}
}

func TestProgressiveExactBoundaryLookbehindEOFAndSeekBackfill(t *testing.T) {
	// Subcase 1: Exact 30,000ms episode where window 1 returns 16,000ms non-EOF
	// and window 2 (origin=30_000, start=29_000) returns 1,000ms lookbehind-only EOF.
	t.Run("exact-boundary-lookbehind-eof", func(t *testing.T) {
		dir := t.TempDir()
		ep := model.PodcastEpisode{ID: "ep-exact-30s", Title: "Exact 30s", URL: "https://example.test/30s.m4a"}
		var calls int
		cues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
			DataDir:      dir,
			SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8},
			Episode:      ep,
			DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
				calls++
				if calls > 10 {
					t.Fatalf("possible infinite loop at startMs=%d", startMs)
				}
				switch startMs {
				case 0:
					return &speech.DecodedChunk{StartMs: 0, DurationMs: 16_000, ReachedEOF: false}, nil
				case 14_000:
					return &speech.DecodedChunk{StartMs: 14_000, DurationMs: 16_000, ReachedEOF: false}, nil
				case 29_000:
					// Lookbehind-only [29_000..30_000) with genuine EOF -> end == origin (30_000).
					return &speech.DecodedChunk{StartMs: 29_000, DurationMs: 1_000, ReachedEOF: true}, nil
				default:
					return &speech.DecodedChunk{StartMs: startMs, DurationMs: 0, ReachedEOF: true}, nil
				}
			},
			StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
				return &stubRecognizer{
					segmentsByStart: map[int64][]speech.Segment{
						0:      {{StartMs: 1_000, EndMs: 4_000, Text: "part1"}},
						14_000: {{StartMs: 20_000, EndMs: 29_500, Text: "part2"}},
						29_000: {{StartMs: 29_100, EndMs: 29_900, Text: "should-not-run"}},
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("GenerateProgressiveTranscript(exact-30s): %v", err)
		}
		if calls != 3 {
			t.Fatalf("expected exactly 3 decode calls (win0, win1, win2-eof), got %d", calls)
		}
		if len(cues) != 2 || cues[0].Text != "part1" || cues[1].Text != "part2" {
			t.Fatalf("unexpected cues: %+v", cues)
		}
	})

	// Subcase 2: Unknown duration + seek past end (90s on a 40s file) -> backfills 0, 1, 2
	// and tightens EndMs from 89s to 40s cleanly.
	t.Run("seek-past-end-unknown-duration-backfill", func(t *testing.T) {
		dir := t.TempDir()
		ep := model.PodcastEpisode{ID: "ep-seek-past", Title: "Seek Past", URL: "https://example.test/40s.m4a"}
		follower := NewProgressiveFollower(ep, 90_000)
		const totalAudioMs int64 = 40_000
		var starts []int64
		cues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
			DataDir:      dir,
			SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8},
			Episode:      ep,
			Follower:     follower,
			DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
				starts = append(starts, startMs)
				avail := totalAudioMs - startMs
				if avail <= 0 {
					return &speech.DecodedChunk{StartMs: startMs, DurationMs: 0, ReachedEOF: true}, nil
				}
				eof := avail < durationMs
				if avail > durationMs {
					avail = durationMs
				}
				return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail, ReachedEOF: eof}, nil
			},
			StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
				return &stubRecognizer{
					segmentsByStart: map[int64][]speech.Segment{
						0:      {{StartMs: 1_000, EndMs: 3_000, Text: "w0"}},
						14_000: {{StartMs: 16_000, EndMs: 18_000, Text: "w1"}},
						29_000: {{StartMs: 31_000, EndMs: 39_500, Text: "w2"}},
					},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("GenerateProgressiveTranscript(seek-past): %v", err)
		}
		want := []int64{89_000, 0, 14_000, 29_000}
		if len(starts) != len(want) {
			t.Fatalf("expected decode order %v, got %v", want, starts)
		}
		for i := range want {
			if starts[i] != want[i] {
				t.Fatalf("start[%d]=%d want %d (all=%v)", i, starts[i], want[i], starts)
			}
		}
		if len(cues) != 3 || cues[2].Text != "w2" {
			t.Fatalf("unexpected cues: %+v", cues)
		}
	})
}

func TestProgressiveIncompleteCoverageRetainsPartial(t *testing.T) {
	// Verify isComplete rejects missing EndMs or window gaps.
	end := int64(45_000)
	pNoEnd := &partialTranscript{Windows: []int64{0, 1, 2}}
	if _, _, ok := pNoEnd.isComplete(); ok {
		t.Fatal("expected partial without EndMs to be incomplete")
	}
	pGap := &partialTranscript{Windows: []int64{0, 2}, EndMs: &end}
	if _, _, ok := pGap.isComplete(); ok {
		t.Fatal("expected partial with missing window 1 to be incomplete")
	}
	pFull := &partialTranscript{Windows: []int64{0, 1, 2}, EndMs: &end}
	if total, e, ok := pFull.isComplete(); !ok || total != 3 || e != 45_000 {
		t.Fatalf("expected complete (3, 45000, true), got (%d, %d, %v)", total, e, ok)
	}

	// Mid-run decode failure retains .partial.json and never writes complete local-asr cache.
	dir := t.TempDir()
	ep := model.PodcastEpisode{ID: "ep-mid-fail", Title: "Mid Fail", URL: "https://example.test/fail.m4a", DurationMs: 60_000}
	_, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8},
		Episode:      ep,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			if startMs == 0 {
				return &speech.DecodedChunk{StartMs: 0, DurationMs: 16_000, ReachedEOF: false}, nil
			}
			return nil, os.ErrDeadlineExceeded
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				segmentsByStart: map[int64][]speech.Segment{
					0: {{StartMs: 1_000, EndMs: 3_000, Text: "kept-partial"}},
				},
			}, nil
		},
	})
	if err == nil {
		t.Fatal("expected mid-run error, got nil")
	}
	if _, _, ok := loadCachedTranscriptWithSource(dir, ep); ok {
		t.Fatal("incomplete run must not promote complete cache")
	}
	res, ok := LoadCachedOrPartialTranscript(dir, ep)
	if !ok || res.Complete || res.Source != "partial" || len(res.Cues) != 1 || res.Cues[0].Text != "kept-partial" {
		t.Fatalf("expected retained partial checkpoint, got ok=%v res=%+v", ok, res)
	}
}

func TestTranscriptCacheCompatibilityAndSelfHealing(t *testing.T) {
	dir := t.TempDir()

	// 1. Legacy v1 truncated local-asr cache (45s out of 55m HE-AAC episode) must NOT stick
	// as complete: it downgrades to partial, allows LoadFeedTranscript bypass, and self-heals
	// into v2 on re-transcription.
	epTrunc := model.PodcastEpisode{
		ID:         "ep-legacy-trunc",
		Title:      "Truncated HE-AAC",
		URL:        "https://example.test/heaac.m4a",
		DurationMs: 3_288_947,
	}
	if _, err := saveCachedTranscript(dir, epTrunc, "local-asr", []model.PodcastTranscriptCue{
		{StartMs: 1_000, EndMs: 10_000, Text: "cue-1"},
		{StartMs: 35_000, EndMs: 44_500, Text: "cue-last-at-45s"},
	}); err != nil {
		t.Fatal(err)
	}
	resTrunc, ok := LoadCachedOrPartialTranscript(dir, epTrunc)
	if !ok || resTrunc.Complete || resTrunc.Source != "partial" || len(resTrunc.Cues) != 2 {
		t.Fatalf("expected legacy truncated v1 local-asr downgraded to partial, got ok=%v res=%+v", ok, resTrunc)
	}
	if _, _, complete := loadCachedTranscriptWithSource(dir, epTrunc); complete {
		t.Fatal("suspect truncated legacy v1 local-asr must not report complete")
	}

	// Self-heal by writing verified v2 cache (even with a long silent tail!).
	epSilentTail := epTrunc
	if _, err := saveCompleteASRTranscript(dir, epSilentTail, []model.PodcastTranscriptCue{
		{StartMs: 1_000, EndMs: 10_000, Text: "only-intro-speech"},
		{StartMs: 35_000, EndMs: 44_500, Text: "followed-by-54m-silence"},
	}, 3_288_947, 220); err != nil {
		t.Fatal(err)
	}
	resV2, ok := LoadCachedOrPartialTranscript(dir, epSilentTail)
	if !ok || !resV2.Complete || resV2.Source != "local-asr" || len(resV2.Cues) != 2 {
		t.Fatalf("v2 local-asr with genuine silent tail MUST be trusted as complete, got ok=%v res=%+v", ok, resV2)
	}

	// 2. Healthy legacy v1 local-asr cache (ending within normal outro margin) stays complete.
	epHealthyV1 := model.PodcastEpisode{
		ID:         "ep-legacy-healthy",
		Title:      "Healthy V1",
		URL:        "https://example.test/healthy.mp3",
		DurationMs: 300_000,
	}
	if _, err := saveCachedTranscript(dir, epHealthyV1, "local-asr", []model.PodcastTranscriptCue{
		{StartMs: 1_000, EndMs: 10_000, Text: "intro"},
		{StartMs: 260_000, EndMs: 275_000, Text: "outro"},
	}); err != nil {
		t.Fatal(err)
	}
	resHealthy, ok := LoadCachedOrPartialTranscript(dir, epHealthyV1)
	if !ok || !resHealthy.Complete || resHealthy.Source != "local-asr" {
		t.Fatalf("healthy legacy v1 local-asr must stay complete, got ok=%v res=%+v", ok, resHealthy)
	}

	// 3. v1 import and feed caches remain unconditionally complete regardless of last cue time.
	epImport := model.PodcastEpisode{
		ID:         "ep-import-short",
		Title:      "Imported Short",
		URL:        "https://example.test/imp.mp3",
		DurationMs: 3_600_000,
	}
	if _, err := saveCachedTranscript(dir, epImport, "import", []model.PodcastTranscriptCue{
		{StartMs: 1_000, EndMs: 5_000, Text: "imported-only-intro"},
	}); err != nil {
		t.Fatal(err)
	}
	resImp, ok := LoadCachedOrPartialTranscript(dir, epImport)
	if !ok || !resImp.Complete || resImp.Source != "import" {
		t.Fatalf("v1 import cache must remain complete, got ok=%v res=%+v", ok, resImp)
	}

	epFeed := model.PodcastEpisode{
		ID:         "ep-feed-short",
		Title:      "Feed Short",
		URL:        "https://example.test/feed.mp3",
		DurationMs: 3_600_000,
		Transcripts: []model.PodcastTranscriptRef{
			{URL: "https://example.test/feed.vtt", Mime: "text/vtt"},
		},
	}
	if _, err := saveCachedTranscript(dir, epFeed, "https://example.test/feed.vtt", []model.PodcastTranscriptCue{
		{StartMs: 1_000, EndMs: 5_000, Text: "feed-only-intro"},
	}); err != nil {
		t.Fatal(err)
	}
	resFeed, ok := LoadCachedOrPartialTranscript(dir, epFeed)
	if !ok || !resFeed.Complete || resFeed.Source != "feed" {
		t.Fatalf("v1 feed cache must remain complete, got ok=%v res=%+v", ok, resFeed)
	}

	// 4. Legacy v2 .partial.json with bogus EndMs=30974 clears EndMs on load while reusing
	// already-covered windows and resumes cleanly to genuine EOF (60s).
	epLegacyPartial := model.PodcastEpisode{
		ID:         "ep-legacy-partial-endms",
		Title:      "Legacy Partial",
		URL:        "https://example.test/partial.m4a",
		DurationMs: 60_000,
	}
	cfg := speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8}
	bogusEnd := int64(30_974)
	legacyPartial := &partialTranscript{
		Version: 2,
		Media:   epLegacyPartial.Media(),
		Source:  cfg.SourceKey(),
		Windows: []int64{0, 1},
		EndMs:   &bogusEnd,
		Segments: []model.PodcastTranscriptCue{
			{StartMs: 1_000, EndMs: 5_000, Text: "win0-cached"},
			{StartMs: 16_000, EndMs: 20_000, Text: "win1-cached"},
		},
	}
	if err := savePartialTranscript(dir, epLegacyPartial, legacyPartial); err != nil {
		t.Fatal(err)
	}
	loadedPartial, ok, err := readPartialTranscript(dir, epLegacyPartial)
	if err != nil || !ok {
		t.Fatalf("readPartialTranscript(legacy v2): ok=%v err=%v", ok, err)
	}
	if loadedPartial.EndMs != nil {
		t.Fatalf("expected legacy v2 EndMs cleared to nil, got %d", *loadedPartial.EndMs)
	}
	if len(loadedPartial.Windows) != 2 {
		t.Fatalf("expected legacy v2 covered windows preserved, got %v", loadedPartial.Windows)
	}

	var resumedStarts []int64
	const realDurMs int64 = 60_000
	healedCues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: cfg,
		Episode:      epLegacyPartial,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			resumedStarts = append(resumedStarts, startMs)
			avail := realDurMs - startMs
			if avail <= 0 {
				return &speech.DecodedChunk{StartMs: startMs, DurationMs: 0, ReachedEOF: true}, nil
			}
			eof := avail < durationMs
			if avail > durationMs {
				avail = durationMs
			}
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail, ReachedEOF: eof}, nil
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				segmentsByStart: map[int64][]speech.Segment{
					29_000: {{StartMs: 31_000, EndMs: 35_000, Text: "win2-resumed"}},
					44_000: {{StartMs: 46_000, EndMs: 59_000, Text: "win3-resumed"}},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript(resume legacy v2): %v", err)
	}
	// Windows 0 and 1 were reused; only windows 2 and 3 (start=29000, 44000) decoded!
	if len(resumedStarts) != 2 || resumedStarts[0] != 29_000 || resumedStarts[1] != 44_000 {
		t.Fatalf("expected only uncovered windows [29000, 44000] decoded, got %v", resumedStarts)
	}
	if len(healedCues) != 4 || healedCues[3].Text != "win3-resumed" {
		t.Fatalf("unexpected healed cues: %+v", healedCues)
	}
}

func TestProgressiveRejectsNonEOFMissingCoreAndEmptyWindows(t *testing.T) {
	t.Run("missing-core-non-eof", func(t *testing.T) {
		dir := t.TempDir()
		ep := model.PodcastEpisode{
			ID:         "ep-missing-core",
			Title:      "Missing Core",
			URL:        "https://example.test/missing-core.m4a",
			DurationMs: 50_000,
		}
		_, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
			DataDir:      dir,
			SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8},
			Episode:      ep,
			DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
				switch startMs {
				case 0:
					return &speech.DecodedChunk{StartMs: 0, DurationMs: 16_000, ReachedEOF: false}, nil
				case 14_000:
					// Only covers 14000..29500 (missing 29500..30000 inside core [15000, 30000)) yet ReachedEOF=false.
					return &speech.DecodedChunk{StartMs: 14_000, DurationMs: 15_500, ReachedEOF: false}, nil
				default:
					return &speech.DecodedChunk{StartMs: startMs, DurationMs: durationMs, ReachedEOF: false}, nil
				}
			},
			StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
				return &stubRecognizer{
					segmentsByStart: map[int64][]speech.Segment{
						0:      {{StartMs: 1_000, EndMs: 4_000, Text: "win0-ok"}},
						14_000: {{StartMs: 16_000, EndMs: 20_000, Text: "win1-damaged"}},
					},
				}, nil
			},
		})
		if !errors.Is(err, ErrSubtitleWindowFailed) {
			t.Fatalf("expected ErrSubtitleWindowFailed on non-EOF chunk missing core interval, got %v", err)
		}
		if _, _, complete := loadCachedTranscriptWithSource(dir, ep); complete {
			t.Fatal("missing-core failure must never promote complete cache")
		}
		// Partial checkpoint retains window 0 only and leaves window 1 uncovered for retry.
		p, ok, rerr := readPartialTranscript(dir, ep)
		if rerr != nil || !ok {
			t.Fatalf("readPartialTranscript: ok=%v err=%v", ok, rerr)
		}
		if len(p.Windows) != 1 || p.Windows[0] != 0 || len(p.Segments) != 1 || p.Segments[0].Text != "win0-ok" {
			t.Fatalf("expected only healthy window 0 retained in partial, got windows=%v segments=%+v", p.Windows, p.Segments)
		}
	})

	t.Run("empty-non-eof", func(t *testing.T) {
		dir := t.TempDir()
		ep := model.PodcastEpisode{
			ID:    "ep-empty-non-eof",
			Title: "Empty Non EOF",
			URL:   "https://example.test/empty-noneof.m4a",
		}
		_, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
			DataDir:      dir,
			SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8},
			Episode:      ep,
			DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, _ int64) (*speech.DecodedChunk, error) {
				if startMs == 0 {
					return &speech.DecodedChunk{StartMs: 0, DurationMs: 16_000, ReachedEOF: false}, nil
				}
				return &speech.DecodedChunk{StartMs: startMs, DurationMs: 0, ReachedEOF: false}, nil
			},
			StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
				return &stubRecognizer{
					segmentsByStart: map[int64][]speech.Segment{
						0: {{StartMs: 1_000, EndMs: 4_000, Text: "win0-ok"}},
					},
				}, nil
			},
		})
		if !errors.Is(err, ErrSubtitleWindowFailed) {
			t.Fatalf("expected ErrSubtitleWindowFailed on empty non-EOF window, got %v", err)
		}
		p, ok, rerr := readPartialTranscript(dir, ep)
		if rerr != nil || !ok || len(p.Windows) != 1 || p.Windows[0] != 0 {
			t.Fatalf("expected retryable partial with only window 0, got ok=%v err=%v partial=%+v", ok, rerr, p)
		}
	})
}

func TestV2CacheConsistencyValidation(t *testing.T) {
	dir := t.TempDir()
	ep := model.PodcastEpisode{
		ID:         "ep-v2-consistency",
		Title:      "V2 Consistency",
		URL:        "https://example.test/v2.m4a",
		DurationMs: 50_000,
	}
	cues := []model.PodcastTranscriptCue{{StartMs: 1_000, EndMs: 5_000, Text: "hello"}}

	// Write boundary rejects mismatched endMs vs coveredWindows (50s requires ceil(50000/15000)=4 windows).
	if _, err := saveCompleteASRTranscript(dir, ep, cues, 50_000, 1); !errors.Is(err, ErrSubtitleInvalid) {
		t.Fatalf("expected ErrSubtitleInvalid for 50s / 1 window write, got %v", err)
	}
	if _, err := saveCompleteASRTranscript(dir, ep, cues, 50_000, 5); !errors.Is(err, ErrSubtitleInvalid) {
		t.Fatalf("expected ErrSubtitleInvalid for 50s / 5 windows write, got %v", err)
	}

	// Read boundary also rejects a tampered/corrupt v2 cache on disk with 50s / 1 window.
	badPayload, err := json.Marshal(transcriptCache{
		Version:        transcriptCacheVersionASR,
		Media:          ep.Media(),
		Source:         "local-asr",
		EndMs:          50_000,
		CoveredWindows: 1,
		Segments:       cues,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(transcriptCachePath(dir, ep.ID), badPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	if res, ok := LoadCachedOrPartialTranscript(dir, ep); ok {
		t.Fatalf("expected inconsistent v2 cache (50s / 1 window) rejected, got %+v", res)
	}
	if _, _, ok := loadCachedTranscriptWithSource(dir, ep); ok {
		t.Fatal("expected inconsistent v2 cache rejected by loadCachedTranscriptWithSource")
	}

	// Consistent 50s / 4 windows succeeds on both write and read.
	if _, err := saveCompleteASRTranscript(dir, ep, cues, 50_000, 4); err != nil {
		t.Fatalf("saveCompleteASRTranscript(50s / 4 windows): %v", err)
	}
	if res, ok := LoadCachedOrPartialTranscript(dir, ep); !ok || !res.Complete || res.Source != "local-asr" {
		t.Fatalf("expected consistent v2 cache accepted, got ok=%v res=%+v", ok, res)
	}
}

// TestLiveSpeechEndToEnd runs a real FFmpeg + sherpa-onnx + Silero VAD
// progressive transcription when RADIO_SPEECH_E2E_AUDIO and
// RADIO_SPEECH_E2E_SPEECHDIR are set.
func TestLiveSpeechEndToEnd(t *testing.T) {
	audioPath := os.Getenv("RADIO_SPEECH_E2E_AUDIO")
	speechSrc := os.Getenv("RADIO_SPEECH_E2E_SPEECHDIR")
	if audioPath == "" || speechSrc == "" {
		t.Skip("set RADIO_SPEECH_E2E_AUDIO and RADIO_SPEECH_E2E_SPEECHDIR to run live ASR E2E test")
	}
	dataDir := t.TempDir()
	speechRoot := speech.RootDir(dataDir)
	if err := os.MkdirAll(speechRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(speechSrc, speech.RuntimeDirName), speech.RuntimeDir(dataDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(speechSrc, "models"), filepath.Join(speechRoot, "models")); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, audioPath)
	}))
	defer srv.Close()

	mgr := speech.NewManager()
	cfg := speech.Config{
		DataDir:        dataDir,
		Model:          speech.DefaultModelID,
		Language:       "auto",
		Threads:        2,
		MaxSegmentSecs: 8,
	}
	if os.Getenv("RADIO_SPEECH_E2E_NO_FFMPEG") != "" {
		cfg.FfmpegPath = filepath.Join(dataDir, "no-ffmpeg")
	}
	doc := mgr.Doctor(context.Background(), cfg)
	if !doc.Ready {
		t.Fatalf("expected live speech doctor ready, got %+v", doc)
	}

	ep := model.PodcastEpisode{
		ID:    "live-e2e-ep",
		Title: "Live E2E Episode",
		URL:   srv.URL + "/" + filepath.Base(audioPath),
	}
	follower := NewProgressiveFollower(ep, 16_000) // Seek into window 1 first, then backfill window 0!
	var streamed int
	cues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:       dataDir,
		SpeechConfig:  cfg,
		SpeechManager: mgr,
		Episode:       ep,
		Follower:      follower,
		OnCues: func(_ bool, batch []model.PodcastTranscriptCue) {
			streamed += len(batch)
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript live: %v", err)
	}
	if len(cues) == 0 || streamed == 0 {
		t.Fatalf("expected non-empty recognized cues, got len=%d streamed=%d", len(cues), streamed)
	}
	for _, c := range cues {
		t.Logf("[%d..%d ms] %s", c.StartMs, c.EndMs, c.Text)
	}

	outVTT := filepath.Join(dataDir, "live.vtt")
	if err := ExportTranscript(cues, outVTT); err != nil {
		t.Fatalf("ExportTranscript live: %v", err)
	}
	raw, err := os.ReadFile(outVTT)
	if err != nil {
		t.Fatal(err)
	}
	reparsed, err := ParseTranscript(raw)
	if err != nil || len(reparsed) != len(cues) {
		t.Fatalf("reparse exported VTT: len=%d err=%v", len(reparsed), err)
	}
}

func TestMergeSortedCuesPreservesTieOrderAndStability(t *testing.T) {
	// Existing A(3,4), incoming [B(1,2), C(3,4)] -> must place existing A before incoming C: B, A, C.
	dst := []model.PodcastTranscriptCue{{StartMs: 3, EndMs: 4, Text: "A"}}
	got := MergeSortedCues(dst, []model.PodcastTranscriptCue{
		{StartMs: 1, EndMs: 2, Text: "B"},
		{StartMs: 3, EndMs: 4, Text: "C"},
	})
	wantTexts := []string{"B", "A", "C"}
	if len(got) != len(wantTexts) {
		t.Fatalf("len=%d want %d: %+v", len(got), len(wantTexts), got)
	}
	for i, w := range wantTexts {
		if got[i].Text != w {
			t.Fatalf("idx %d: got %+v, want order %v", i, got, wantTexts)
		}
	}

	// Unsorted incoming with equal timestamps must preserve incoming relative order (stable sort)
	// AND keep existing cues ahead of incoming cues with identical (StartMs, EndMs).
	dst2 := []model.PodcastTranscriptCue{
		{StartMs: 5, EndMs: 6, Text: "old1"},
		{StartMs: 5, EndMs: 6, Text: "old2"},
	}
	got2 := MergeSortedCues(dst2, []model.PodcastTranscriptCue{
		{StartMs: 5, EndMs: 6, Text: "new1"},
		{StartMs: 1, EndMs: 2, Text: "early"},
		{StartMs: 5, EndMs: 6, Text: "new2"},
	})
	want2 := []string{"early", "old1", "old2", "new1", "new2"}
	if len(got2) != len(want2) {
		t.Fatalf("len=%d want %d: %+v", len(got2), len(want2), got2)
	}
	for i, w := range want2 {
		if got2[i].Text != w {
			t.Fatalf("idx %d: got %+v, want order %v", i, got2, want2)
		}
	}
}

func TestProgressiveSourceKeyIsolationOnSegmentationUpgrade(t *testing.T) {
	dir := t.TempDir()
	const totalAudioMs int64 = 25_000

	// 1. Legacy SenseVoice :clip1 partial checkpoint must NOT mix with :clip2 windows.
	epSV := model.PodcastEpisode{ID: "ep-sv-upgrade", Title: "SV", URL: "https://example.test/sv.mp3", DurationMs: totalAudioMs}
	oldPartial := &partialTranscript{
		Version: partialTranscriptVersion,
		Media:   epSV.Media(),
		Source:  "sensevoice-small-int8:auto:8:clip1",
		Windows: []int64{0},
		Segments: []model.PodcastTranscriptCue{
			{StartMs: 0, EndMs: 14_500, Text: "legacy-unsplit-win0"},
		},
	}
	if err := savePartialTranscript(dir, epSV, oldPartial); err != nil {
		t.Fatal(err)
	}
	var svStarts []int64
	svCues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8},
		Episode:      epSV,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			svStarts = append(svStarts, startMs)
			avail := min(durationMs, max(int64(0), totalAudioMs-startMs))
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail, ReachedEOF: avail < durationMs}, nil
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				segmentsByStart: map[int64][]speech.Segment{
					0:      {{StartMs: 0, EndMs: 7_000, Text: "fresh-win0-a"}, {StartMs: 7_000, EndMs: 14_000, Text: "fresh-win0-b"}},
					14_000: {{StartMs: 16_000, EndMs: 22_000, Text: "fresh-win1"}},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript(sv): %v", err)
	}
	if len(svStarts) != 2 || svStarts[0] != 0 || svStarts[1] != 14_000 {
		t.Fatalf("expected SenseVoice to re-decode window 0 after :clip1->:clip2, got starts %v", svStarts)
	}
	if len(svCues) != 3 || svCues[0].Text != "fresh-win0-a" {
		t.Fatalf("unexpected fresh SenseVoice cues: %+v", svCues)
	}

	// 2. Qwen3 keeps :clip1 SourceKey and resumes existing partial checkpoint cleanly.
	epQ := model.PodcastEpisode{ID: "ep-qwen-resume", Title: "Qwen", URL: "https://example.test/q.mp3", DurationMs: totalAudioMs}
	qPartial := &partialTranscript{
		Version: partialTranscriptVersion,
		Media:   epQ.Media(),
		Source:  "qwen3-asr-0.6b-int8:auto:8:clip1",
		Windows: []int64{0},
		Segments: []model.PodcastTranscriptCue{
			{StartMs: 1_000, EndMs: 5_000, Text: "qwen-cached-win0"},
		},
	}
	if err := savePartialTranscript(dir, epQ, qPartial); err != nil {
		t.Fatal(err)
	}
	var qStarts []int64
	qCues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: speech.Config{DataDir: dir, Model: "qwen3-asr-0.6b-int8", Language: "auto", MaxSegmentSecs: 8},
		Episode:      epQ,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			qStarts = append(qStarts, startMs)
			avail := min(durationMs, max(int64(0), totalAudioMs-startMs))
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail, ReachedEOF: avail < durationMs}, nil
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				segmentsByStart: map[int64][]speech.Segment{
					14_000: {{StartMs: 16_000, EndMs: 22_000, Text: "qwen-resumed-win1"}},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript(qwen): %v", err)
	}
	if len(qStarts) != 1 || qStarts[0] != 14_000 {
		t.Fatalf("expected Qwen3 to reuse window 0 and decode only [14000], got %v", qStarts)
	}
	if len(qCues) != 2 || qCues[0].Text != "qwen-cached-win0" || qCues[1].Text != "qwen-resumed-win1" {
		t.Fatalf("unexpected resumed Qwen3 cues: %+v", qCues)
	}

	// 3. Switching SenseVoice VADProfile between standard and high-recall isolates checkpoints.
	epHR := model.PodcastEpisode{ID: "ep-sv-vad-iso", Title: "SV VAD", URL: "https://example.test/sv-vad.mp3", DurationMs: totalAudioMs}
	stdCfg := speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8, VADProfile: speech.VADProfileStandard}
	stdPartial := &partialTranscript{
		Version: partialTranscriptVersion,
		Media:   epHR.Media(),
		Source:  stdCfg.SourceKey(),
		Windows: []int64{0},
		Segments: []model.PodcastTranscriptCue{
			{StartMs: 1_000, EndMs: 5_000, Text: "standard-vad-win0"},
		},
	}
	if err := savePartialTranscript(dir, epHR, stdPartial); err != nil {
		t.Fatal(err)
	}
	var hrStarts []int64
	hrCues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8, VADProfile: speech.VADProfileHighRecall},
		Episode:      epHR,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			hrStarts = append(hrStarts, startMs)
			avail := min(durationMs, max(int64(0), totalAudioMs-startMs))
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail, ReachedEOF: avail < durationMs}, nil
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				segmentsByStart: map[int64][]speech.Segment{
					0:      {{StartMs: 1_000, EndMs: 5_000, Text: "high-recall-win0"}},
					14_000: {{StartMs: 16_000, EndMs: 22_000, Text: "high-recall-win1"}},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript(high-recall): %v", err)
	}
	if len(hrStarts) != 2 || hrStarts[0] != 0 || hrStarts[1] != 14_000 {
		t.Fatalf("expected high-recall run to re-decode window 0 instead of mixing standard partial, got %v", hrStarts)
	}
	if len(hrCues) != 2 || hrCues[0].Text != "high-recall-win0" {
		t.Fatalf("unexpected high-recall cues: %+v", hrCues)
	}

	// 4. Legacy SenseVoice :clip2:vad-high-recall partial checkpoint must NOT mix with :clip3 padded windows.
	epClip2 := model.PodcastEpisode{ID: "ep-sv-clip2-upgrade", Title: "SV Clip2", URL: "https://example.test/sv-clip2.mp3", DurationMs: totalAudioMs}
	clip2Partial := &partialTranscript{
		Version: partialTranscriptVersion,
		Media:   epClip2.Media(),
		Source:  "sensevoice-small-int8:auto:8:clip2:vad-high-recall",
		Windows: []int64{0},
		Segments: []model.PodcastTranscriptCue{
			{StartMs: 1_000, EndMs: 5_000, Text: "legacy-clip2-unpadded-win0"},
		},
	}
	if err := savePartialTranscript(dir, epClip2, clip2Partial); err != nil {
		t.Fatal(err)
	}
	var clip3Starts []int64
	clip3Cues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "auto", MaxSegmentSecs: 8, VADProfile: speech.VADProfileHighRecall},
		Episode:      epClip2,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			clip3Starts = append(clip3Starts, startMs)
			avail := min(durationMs, max(int64(0), totalAudioMs-startMs))
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail, ReachedEOF: avail < durationMs}, nil
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				segmentsByStart: map[int64][]speech.Segment{
					0:      {{StartMs: 1_000, EndMs: 5_000, Text: "fresh-clip3-win0"}},
					14_000: {{StartMs: 16_000, EndMs: 22_000, Text: "fresh-clip3-win1"}},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript(clip2->clip3): %v", err)
	}
	if len(clip3Starts) != 2 || clip3Starts[0] != 0 || clip3Starts[1] != 14_000 {
		t.Fatalf("expected SenseVoice to re-decode window 0 after :clip2->:clip3, got starts %v", clip3Starts)
	}
	if len(clip3Cues) != 2 || clip3Cues[0].Text != "fresh-clip3-win0" {
		t.Fatalf("unexpected fresh clip3 cues: %+v", clip3Cues)
	}
}

func TestProgressiveTranscriptPreservesRebasesAndFailsOpenOnWordTimings(t *testing.T) {
	dir := t.TempDir()
	const totalAudioMs = 20_000
	ep := model.PodcastEpisode{
		ID:         "ep-word-timings",
		Title:      "Word Timings",
		URL:        "https://example.test/words.mp3",
		DurationMs: totalAudioMs,
	}

	cues, err := GenerateProgressiveTranscript(context.Background(), ProgressiveParams{
		DataDir:      dir,
		SpeechConfig: speech.Config{DataDir: dir, Model: speech.DefaultModelID, Language: "en", MaxSegmentSecs: 8},
		Episode:      ep,
		DecodeChunkFn: func(_ context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			avail := min(durationMs, max(int64(0), totalAudioMs-startMs))
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail, ReachedEOF: avail < durationMs}, nil
		},
		StartRecognizerFn: func(_ context.Context, _ speech.Config, _ *speech.Manager) (ChunkRecognizerIface, error) {
			return &stubRecognizer{
				segmentsByStart: map[int64][]speech.Segment{
					// Window 0 [0, 15000): intact cue with valid words.
					0: {{
						StartMs: 1_000,
						EndMs:   2_500,
						Text:    "Hello world",
						Words:   []uint32{100, 5, 700, 11},
					}},
					// Window 1 [15000, 20000): segment starts 200ms before origin=15000,
					// so RebaseCueWords must shift relative timings by -200ms.
					14_000: {{
						StartMs: 14_800,
						EndMs:   16_200,
						Text:    "Good morning",
						Words:   []uint32{100, 4, 500, 12},
					}},
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateProgressiveTranscript: %v", err)
	}
	if len(cues) != 2 {
		t.Fatalf("expected 2 cues, got %+v", cues)
	}
	if want := []uint32{100, 5, 700, 11}; len(cues[0].Words) != len(want) || cues[0].Words[0] != want[0] || cues[0].Words[2] != want[2] {
		t.Fatalf("cue[0].Words = %v, want %v", cues[0].Words, want)
	}
	if want := []uint32{0, 4, 300, 12}; len(cues[1].Words) != len(want) || cues[1].Words[0] != want[0] || cues[1].Words[2] != want[2] {
		t.Fatalf("cue[1].Words = %v, want %v (rebased across window clip)", cues[1].Words, want)
	}

	// Reload from complete cache and verify Words survive JSON round-trip.
	loaded, ok := readCachedTranscript(dir, ep)
	if !ok || !loaded.Complete || len(loaded.Cues) != 2 || len(loaded.Cues[0].Words) != 4 || len(loaded.Cues[1].Words) != 4 {
		t.Fatalf("cached round-trip lost Words: ok=%v loaded=%+v", ok, loaded)
	}

	// Malformed Words in persisted raw JSON (negative, string, uint32 overflow) must
	// fail open to nil on full cache, partial header, and partial append records
	// without losing the transcript text or covered windows.
	epRawFull := model.PodcastEpisode{ID: "ep-raw-bad-full", Title: "Raw Bad Full", URL: "https://example.test/raw-full.mp3"}
	if err := os.MkdirAll(transcriptCacheDir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	rawFull := `{"version":1,"media":{"url":"https://example.test/raw-full.mp3"},"source":"local-asr","segments":[` +
		`{"startMs":0,"endMs":1000,"text":"Neg words","words":[0,3,-1,9]},` +
		`{"startMs":1000,"endMs":2000,"text":"Str words","words":"bad"},` +
		`{"startMs":2000,"endMs":3000,"text":"Big words","words":[0,3,4294967296,9]}` +
		`]}`
	if err := os.WriteFile(transcriptCachePath(dir, epRawFull.ID), []byte(rawFull), 0o644); err != nil {
		t.Fatal(err)
	}
	loadedRaw, ok := readCachedTranscript(dir, epRawFull)
	if !ok || !loadedRaw.Complete || len(loadedRaw.Cues) != 3 {
		t.Fatalf("readCachedTranscript with malformed raw JSON words failed: ok=%v loaded=%+v", ok, loadedRaw)
	}
	for i, c := range loadedRaw.Cues {
		if c.Words != nil {
			t.Fatalf("cue[%d] expected nil Words after fail-open decode, got %v", i, c.Words)
		}
	}

	epRawPartial := model.PodcastEpisode{ID: "ep-raw-bad-partial", Title: "Raw Bad Partial", URL: "https://example.test/raw-partial.mp3"}
	rawPartial := `{"version":3,"media":{"url":"https://example.test/raw-partial.mp3"},"source":"s","windows":[0],"segments":[{"startMs":0,"endMs":1000,"text":"Hdr cue","words":"corrupt"}]}` + "\n" +
		`[1,null,[{"startMs":15000,"endMs":16000,"text":"App cue","words":[0,3,-5,7]}]]` + "\n"
	if err := os.WriteFile(partialTranscriptPath(dir, epRawPartial.ID), []byte(rawPartial), 0o644); err != nil {
		t.Fatal(err)
	}
	partialLoaded, pok, perr := readPartialTranscript(dir, epRawPartial)
	if perr != nil || !pok || len(partialLoaded.Segments) != 2 || len(partialLoaded.Windows) != 2 {
		t.Fatalf("readPartialTranscript with malformed raw JSON words failed: ok=%v err=%v partial=%+v", pok, perr, partialLoaded)
	}
	if partialLoaded.Segments[0].Words != nil || partialLoaded.Segments[1].Words != nil {
		t.Fatalf("expected partial malformed words sanitized to nil, got %+v", partialLoaded.Segments)
	}
}
