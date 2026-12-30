package podcast

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"radio-desktop/internal/model"
)

func TestQueryCachedTranscriptContract(t *testing.T) {
	dir := t.TempDir()
	ep := model.PodcastEpisode{
		ID:         "ep-transcript-1",
		URL:        "https://example.com/ep1.mp3",
		DurationMs: 60_000,
	}

	// Missing cache returns coverage=none, status=missing.
	page, err := QueryCachedTranscript(dir, ep, TranscriptQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Coverage != "none" || page.Status != "missing" || page.Source != nil || len(page.Items) != 0 {
		t.Fatalf("unexpected missing page: %+v", page)
	}

	// Invalid range rejected.
	from, to := int64(20_000), int64(10_000)
	if _, err := QueryCachedTranscript(dir, ep, TranscriptQuery{FromMs: &from, ToMs: &to}); err != ErrInvalidTimeRange {
		t.Fatalf("expected ErrInvalidTimeRange, got %v", err)
	}

	// Partial ASR cache: window 0 (0..15s) covered with one cue; window 1 (15..30s) covered with silence; window 2 (30..45s) uncovered.
	endMs := int64(60_000)
	pt := partialTranscript{
		Version: partialTranscriptVersion,
		Media:   ep.Media(),
		Source:  "local-asr",
		Windows: []int64{0, 1},
		EndMs:   &endMs,
		Segments: []model.PodcastTranscriptCue{
			{StartMs: 1_000, EndMs: 4_000, Text: "Hello world"},
			{StartMs: 5_000, EndMs: 8_000, Text: "Second line"},
		},
	}
	raw, _ := json.Marshal(pt)
	if err := os.MkdirAll(filepath.Dir(partialTranscriptPath(dir, ep.ID)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partialTranscriptPath(dir, ep.ID), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Paginated slice in covered window 0.
	f0, t0 := int64(0), int64(15_000)
	p0, err := QueryCachedTranscript(dir, ep, TranscriptQuery{FromMs: &f0, ToMs: &t0, Limit: 1, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if p0.Coverage != "partial" || p0.Status != "ok" || p0.Total != 2 || len(p0.Items) != 1 || !p0.HasMore {
		t.Fatalf("unexpected window 0 page: %+v", p0)
	}
	if len(p0.CoveredRangesMs) != 1 || p0.CoveredRangesMs[0] != [2]int64{0, 30_000} {
		t.Fatalf("unexpected covered ranges: %+v", p0.CoveredRangesMs)
	}

	// Covered ASR window with no cues => no_speech.
	f1, t1 := int64(15_000), int64(30_000)
	p1, err := QueryCachedTranscript(dir, ep, TranscriptQuery{FromMs: &f1, ToMs: &t1})
	if err != nil {
		t.Fatal(err)
	}
	if p1.Status != "no_speech" || p1.Total != 0 {
		t.Fatalf("expected no_speech, got %+v", p1)
	}

	// Uncovered window => uncovered.
	f2, t2 := int64(30_000), int64(45_000)
	p2, err := QueryCachedTranscript(dir, ep, TranscriptQuery{FromMs: &f2, ToMs: &t2})
	if err != nil {
		t.Fatal(err)
	}
	if p2.Status != "uncovered" {
		t.Fatalf("expected uncovered, got %+v", p2)
	}

	// Complete feed cache with gap => status "ok" (never claims silence for feed captions).
	if _, err := saveCachedTranscript(dir, ep, "https://example.com/t.vtt", []model.PodcastTranscriptCue{
		{StartMs: 1_000, EndMs: 2_000, Text: "Intro"},
	}); err != nil {
		t.Fatal(err)
	}
	fGap, tGap := int64(20_000), int64(25_000)
	pGap, err := QueryCachedTranscript(dir, ep, TranscriptQuery{FromMs: &fGap, ToMs: &tGap})
	if err != nil {
		t.Fatal(err)
	}
	if pGap.Coverage != "complete" || pGap.Status != "ok" || pGap.Source == nil || *pGap.Source != "feed" {
		t.Fatalf("feed gap should be status=ok, got %+v", pGap)
	}

	// Corrupt cache file returns explicit error.
	if err := os.WriteFile(transcriptCachePath(dir, ep.ID), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := QueryCachedTranscript(dir, ep, TranscriptQuery{}); err != ErrSubtitleInvalid {
		t.Fatalf("expected ErrSubtitleInvalid on corrupt cache, got %v", err)
	}
}

func TestQueryCachedTranscriptNDJSONPartialAndSourceKeyNormalization(t *testing.T) {
	dir := t.TempDir()
	ep := model.PodcastEpisode{
		ID:         "ep-ndjson-partial",
		URL:        "https://example.com/ep-ndjson.mp3",
		DurationMs: 60_000,
	}
	endMs := int64(60_000)
	// Simulate real GenerateProgressiveTranscript NDJSON checkpoint: header with
	// SpeechConfig SourceKey followed by appended [idx, endMs, cues] lines.
	pt := &partialTranscript{
		Version: partialTranscriptVersion,
		Media:   ep.Media(),
		Source:  "sherpa-onnx:whisper-tiny:auto",
		Windows: []int64{0},
		EndMs:   &endMs,
		Segments: []model.PodcastTranscriptCue{
			{StartMs: 1_000, EndMs: 4_000, Text: "Window zero"},
		},
	}
	pt.ensureSet()
	if err := savePartialTranscript(dir, ep, pt); err != nil {
		t.Fatal(err)
	}
	// Append silent window 1 via appendPartialWindow (writes NDJSON line).
	if err := appendPartialWindow(dir, ep, pt, 1, nil); err != nil {
		t.Fatal(err)
	}
	f0, t0 := int64(0), int64(15_000)
	p0, err := QueryCachedTranscript(dir, ep, TranscriptQuery{FromMs: &f0, ToMs: &t0})
	if err != nil {
		t.Fatalf("QueryCachedTranscript failed on NDJSON partial file: %v", err)
	}
	if p0.Coverage != "partial" || p0.Status != "ok" || p0.Source == nil || *p0.Source != "local-asr" || len(p0.Items) != 1 {
		t.Fatalf("unexpected NDJSON window 0 page: %+v", p0)
	}
	// Silent covered window 1 must report status="no_speech", NOT "ok".
	f1, t1 := int64(15_000), int64(30_000)
	p1, err := QueryCachedTranscript(dir, ep, TranscriptQuery{FromMs: &f1, ToMs: &t1})
	if err != nil {
		t.Fatalf("QueryCachedTranscript window 1 failed: %v", err)
	}
	if p1.Status != "no_speech" || p1.Source == nil || *p1.Source != "local-asr" {
		t.Fatalf("expected no_speech + local-asr for silent NDJSON window, got %+v", p1)
	}
	res, ok, err := CachedSearchCues(dir, ep)
	if err != nil || !ok || res.Source != "local-asr" || len(res.Cues) != 1 {
		t.Fatalf("CachedSearchCues on NDJSON partial = (%+v, %v, %v)", res, ok, err)
	}
}

func TestTranscriptMemLRUEvictionZerosSlotsAndEnforcesByteBudget(t *testing.T) {
	transcriptMemMu.Lock()
	origLRU, origBytes, origLimit := transcriptMemLRU, transcriptMemBytes, transcriptMemLimit
	transcriptMemLRU, transcriptMemBytes, transcriptMemLimit = nil, 0, int64(transcriptMemMaxBytes)
	transcriptMemMu.Unlock()
	defer func() {
		transcriptMemMu.Lock()
		transcriptMemLRU, transcriptMemBytes, transcriptMemLimit = origLRU, origBytes, origLimit
		transcriptMemMu.Unlock()
	}()

	makeEntry := func(id string, textBytes int) transcriptCacheMemEntry {
		return transcriptCacheMemEntry{
			key: transcriptFileKey{path: "/tmp/transcript-" + id + ".json", size: int64(textBytes), modNano: 1},
			complete: &transcriptCache{
				Version: transcriptCacheVersionASR,
				Segments: []model.PodcastTranscriptCue{
					{StartMs: 0, EndMs: 1000, Text: strings.Repeat("x", textBytes)},
				},
			},
			prefixMaxEndMs: []int64{1000},
		}
	}

	// 1. Entry count eviction (> transcriptMemMaxEntries) zeroes vacated backing slots.
	for i := range transcriptMemMaxEntries + 4 {
		storeTranscriptMem(makeEntry(fmt.Sprintf("cap-%02d", i), 64))
	}
	transcriptMemMu.Lock()
	if len(transcriptMemLRU) != transcriptMemMaxEntries {
		transcriptMemMu.Unlock()
		t.Fatalf("len(transcriptMemLRU) = %d, want %d", len(transcriptMemLRU), transcriptMemMaxEntries)
	}
	fullCap := transcriptMemLRU[:cap(transcriptMemLRU)]
	for i := len(transcriptMemLRU); i < len(fullCap); i++ {
		if fullCap[i].complete != nil || fullCap[i].partial != nil || fullCap[i].prefixMaxEndMs != nil || fullCap[i].key.path != "" {
			transcriptMemMu.Unlock()
			t.Fatalf("evicted backing slot %d was not zeroed: %+v", i, fullCap[i])
		}
	}
	transcriptMemMu.Unlock()

	// 2. Invalidation also zeroes vacated backing slots and adjusts byte accounting.
	invalidateTranscriptMem("/tmp/transcript-cap-10.json")
	transcriptMemMu.Lock()
	fullCap = transcriptMemLRU[:cap(transcriptMemLRU)]
	for i := len(transcriptMemLRU); i < len(fullCap); i++ {
		if fullCap[i].complete != nil || fullCap[i].partial != nil || fullCap[i].prefixMaxEndMs != nil || fullCap[i].key.path != "" {
			transcriptMemMu.Unlock()
			t.Fatalf("invalidated backing slot %d was not zeroed: %+v", i, fullCap[i])
		}
	}
	transcriptMemLRU, transcriptMemBytes = nil, 0
	transcriptMemLimit = 4096
	transcriptMemMu.Unlock()

	// 3. Byte budget enforces eviction below entry-count limit and respects LRU recency.
	e1 := makeEntry("big-1", 1500)
	e2 := makeEntry("big-2", 1500)
	e3 := makeEntry("big-3", 1500)
	storeTranscriptMem(e1)
	storeTranscriptMem(e2)
	// Promote e1 so e2 becomes the oldest entry.
	if _, ok := lookupTranscriptMem(e1.key); !ok {
		t.Fatal("expected e1 hit before byte-budget eviction")
	}
	storeTranscriptMem(e3)

	if _, ok := lookupTranscriptMem(e2.key); ok {
		t.Fatal("expected LRU entry e2 evicted by byte budget")
	}
	if _, ok := lookupTranscriptMem(e1.key); !ok {
		t.Fatal("expected promoted entry e1 retained within byte budget")
	}
	if _, ok := lookupTranscriptMem(e3.key); !ok {
		t.Fatal("expected newest entry e3 retained within byte budget")
	}
	transcriptMemMu.Lock()
	gotBytes, gotLen := transcriptMemBytes, len(transcriptMemLRU)
	transcriptMemMu.Unlock()
	if gotLen != 2 || gotBytes > 4096 {
		t.Fatalf("post-budget cache = (len=%d, bytes=%d), want len=2 and bytes<=4096", gotLen, gotBytes)
	}
}
