package podcast

import (
	"context"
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
		if parsedVTT[i] != cues[i] {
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
		if parsedSRT[i] != cues[i] {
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
			return &speech.DecodedChunk{StartMs: startMs, DurationMs: avail}, nil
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
