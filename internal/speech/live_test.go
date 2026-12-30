package speech

import (
	"context"
	"encoding/binary"
	"math"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEncodeFramedPCM(t *testing.T) {
	samples := []float32{0.25, -0.5, 1.0}
	buf := EncodeFramedPCM(16000, samples, nil)
	if len(buf) != framedHeaderSize+len(samples)*4 {
		t.Fatalf("unexpected encoded length: %d", len(buf))
	}
	if got := binary.LittleEndian.Uint64(buf[0:8]); got != 16000 {
		t.Fatalf("start sample mismatch: got %d", got)
	}
	if got := binary.LittleEndian.Uint32(buf[8:12]); got != 3 {
		t.Fatalf("count mismatch: got %d", got)
	}
	for i, want := range samples {
		got := math.Float32frombits(binary.LittleEndian.Uint32(buf[framedHeaderSize+i*4:]))
		if got != want {
			t.Fatalf("sample %d: got %v want %v", i, got, want)
		}
	}
}

func TestClipAndSplitLiveResultTokenTimestampsCJKAndEnglish(t *testing.T) {
	// CJK sentence across a 600ms overlap boundary: [4400ms, 9400ms], clipStartMs=5000ms.
	// Tokens before 5000ms ("今天" at +0.1s/+0.35s => 4500/4750ms) must be stripped
	// cleanly without breaking or duplicating the rest ("新闻播报开始。").
	cjkRes := decodedResult{
		text:       "今天新闻播报开始。",
		tokens:     []string{"今", "天", "新", "闻", "播", "报", "开", "始", "。"},
		timestamps: []float32{0.10, 0.35, 0.70, 1.05, 1.50, 2.00, 2.60, 3.20, 3.60},
	}
	cues, usedTS := clipAndSplitLiveResult(4400, 9400, 5000, 8000, "今天", cjkRes)
	if !usedTS || len(cues) != 1 {
		t.Fatalf("expected 1 CJK cue with usedTS=true, got usedTS=%v %+v", usedTS, cues)
	}
	if cues[0].Text != "新闻播报开始。" {
		t.Fatalf("expected CJK overlap trimmed cleanly, got %q", cues[0].Text)
	}
	if cues[0].StartMs < 5000 {
		t.Fatalf("expected clipped start >= 5000ms, got %d", cues[0].StartMs)
	}

	// English subwords: never split inside a BPE word across the clip boundary.
	enRes := decodedResult{
		text:       "hello world news today",
		tokens:     []string{"hello", " world", " news", " today"},
		timestamps: []float32{0.10, 0.45, 0.90, 1.50},
	}
	enCues, enUsedTS := clipAndSplitLiveResult(4400, 7400, 5000, 8000, "hello world", enRes)
	if !enUsedTS || len(enCues) != 1 || enCues[0].Text != "news today" {
		t.Fatalf("expected English cue 'news today' (usedTS=true), got usedTS=%v %+v", enUsedTS, enCues)
	}
}

func TestClipAndSplitLiveResultFallbackDedupWithoutTimestamps(t *testing.T) {
	// Model without token timestamps (e.g. Qwen3-ASR): falls back to text dedup.
	res := decodedResult{
		text: "welcome to the BBC World Service newsroom",
	}
	cues, usedTS := clipAndSplitLiveResult(4400, 9400, 5000, 8000, "Good morning and welcome to the", res)
	if usedTS || len(cues) != 1 {
		t.Fatalf("expected 1 cue (usedTS=false), got usedTS=%v %+v", usedTS, cues)
	}
	if cues[0].Text != "BBC World Service newsroom" {
		t.Fatalf("expected deduped text 'BBC World Service newsroom', got %q", cues[0].Text)
	}

	// CJK fallback dedup.
	cjkRes := decodedResult{text: "世界新闻现在开始播报"}
	cjkCues, cjkUsedTS := clipAndSplitLiveResult(4400, 9400, 5000, 8000, "欢迎收听世界新闻", cjkRes)
	if cjkUsedTS || len(cjkCues) != 1 || cjkCues[0].Text != "现在开始播报" {
		t.Fatalf("expected CJK fallback dedup '现在开始播报', got usedTS=%v %+v", cjkUsedTS, cjkCues)
	}
}

type fakeLiveVAD struct {
	alwaysSpeech bool
	resetCount   int
}

func (v *fakeLiveVAD) AcceptWaveform([]float32) {}
func (v *fakeLiveVAD) Detected() bool           { return v.alwaysSpeech }
func (v *fakeLiveVAD) PopAll() []vadSegment     { return nil }
func (v *fakeLiveVAD) Flush()                   {}
func (v *fakeLiveVAD) Reset()                   { v.resetCount++ }

type fakeLiveDecoder struct {
	calls int
}

func (d *fakeLiveDecoder) Decode(samples []float32) (decodedResult, error) {
	d.calls++
	if d.calls == 1 {
		return decodedResult{
			text:       "first part of continuous speech",
			tokens:     []string{"first", " part", " of", " continuous", " speech"},
			timestamps: []float32{0.1, 0.8, 1.4, 2.0, 2.7},
		}, nil
	}
	return decodedResult{
		text:       "speech continues without pause",
		tokens:     []string{"speech", " continues", " without", " pause"},
		timestamps: []float32{0.1, 0.8, 1.6, 2.4},
	}, nil
}

func TestLiveStreamProcessorForcedCutAndGapReset(t *testing.T) {
	vad := &fakeLiveVAD{alwaysSpeech: true}
	dec := &fakeLiveDecoder{}
	var events []workerEvent
	proc := newLiveStreamProcessor(vad, dec, 3, 600, 6, func(ev workerEvent) error {
		events = append(events, ev)
		return nil
	})

	// Feed 6.5 seconds of uninterrupted speech (3200ms per forced cut):
	// must emit at least two forced segments even though VAD never pauses.
	chunk := make([]float32, nativeVADWindow)
	for i := range chunk {
		chunk[i] = 0.2
	}
	var offset int64
	for offset < nativeSampleRate*65/10 {
		if err := proc.Feed(offset, chunk); err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		offset += int64(len(chunk))
	}

	var segs []workerEvent
	for _, ev := range events {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
	}
	if len(segs) < 2 {
		t.Fatalf("expected >= 2 forced segments during continuous speech, got %d (%+v)", len(segs), segs)
	}
	if vad.resetCount < 2 {
		t.Fatalf("expected VAD resets on forced cuts, got %d", vad.resetCount)
	}
	// Second segment's overlapped prefix word "speech" (at +0.1s inside 0.6s overlap)
	// must be trimmed by token timestamp clipping.
	if strings.HasPrefix(segs[1].Text, "speech ") {
		t.Fatalf("expected overlapped word 'speech' clipped from second segment, got %q", segs[1].Text)
	}

	// Introduce a discontinuity gap: must emit a "gap" event.
	gapBefore := 0
	for _, ev := range events {
		if ev.Type == "gap" {
			gapBefore++
		}
	}
	if err := proc.Feed(offset+nativeSampleRate*5, chunk); err != nil {
		t.Fatalf("Feed after gap failed: %v", err)
	}
	gapAfter := 0
	for _, ev := range events {
		if ev.Type == "gap" {
			gapAfter++
		}
	}
	if gapAfter != gapBefore+1 {
		t.Fatalf("expected gap event emitted on sample discontinuity")
	}
}

func TestIsSlowForLive(t *testing.T) {
	if !IsSlowForLive("qwen3-asr-0.6b-int8") {
		t.Fatalf("expected qwen3-asr-0.6b-int8 flagged as slow for live")
	}
	if IsSlowForLive("sensevoice-small-int8") {
		t.Fatalf("expected sensevoice-small-int8 fast for live")
	}
}

type delayedTriggerVAD struct {
	windowsSeen   int
	triggerAfter  int
	pendingEmit   []vadSegment
	resetCount    int
	emitAfterWind int
}

func (v *delayedTriggerVAD) AcceptWaveform([]float32) {
	v.windowsSeen++
	if v.emitAfterWind > 0 && v.windowsSeen == v.emitAfterWind {
		v.pendingEmit = append(v.pendingEmit, vadSegment{
			start:   0,
			samples: make([]float32, nativeSampleRate*2),
		})
		for i := range v.pendingEmit[0].samples {
			v.pendingEmit[0].samples[i] = 0.2
		}
	}
}
func (v *delayedTriggerVAD) Detected() bool { return v.windowsSeen > v.triggerAfter }
func (v *delayedTriggerVAD) PopAll() []vadSegment {
	out := v.pendingEmit
	v.pendingEmit = nil
	return out
}
func (v *delayedTriggerVAD) Flush() {}
func (v *delayedTriggerVAD) Reset() { v.resetCount++ }

type captureDecoder struct {
	starts  []int
	lengths []int
	results []decodedResult
	idx     int
}

func (d *captureDecoder) Decode(samples []float32) (decodedResult, error) {
	d.lengths = append(d.lengths, len(samples))
	if d.idx < len(d.results) {
		res := d.results[d.idx]
		d.idx++
		return res, nil
	}
	return decodedResult{text: "fallback"}, nil
}

func TestLiveStreamProcessorPreservesPreRollOnFirstSpeech(t *testing.T) {
	// VAD does not report Detected() until after 10 windows (~320ms),
	// simulating Silero VAD's min_speech_duration delay at utterance onset.
	vad := &delayedTriggerVAD{triggerAfter: 10}
	dec := &captureDecoder{
		results: []decodedResult{
			{
				text:       "Good morning and welcome to the news",
				tokens:     []string{"Good", " morning", " and", " welcome", " to", " the", " news"},
				timestamps: []float32{0.05, 0.25, 0.6, 1.0, 1.5, 2.0, 2.5},
			},
		},
	}
	var segs []workerEvent
	proc := newLiveStreamProcessor(vad, dec, 3, 600, 6, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})

	chunk := make([]float32, nativeVADWindow)
	for i := range chunk {
		chunk[i] = 0.25
	}
	var offset int64
	for offset < nativeSampleRate*35/10 {
		if err := proc.Feed(offset, chunk); err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		offset += int64(len(chunk))
	}
	if len(segs) == 0 {
		t.Fatalf("expected forced segment to be emitted")
	}
	// Segment must begin near 0ms (pre-roll preserved), not 320ms+.
	if segs[0].StartMs > 100 {
		t.Fatalf("expected pre-roll to preserve start near 0ms, got StartMs=%d", segs[0].StartMs)
	}
	if !strings.HasPrefix(segs[0].Text, "Good morning") {
		t.Fatalf("expected opening words preserved, got %q", segs[0].Text)
	}
}

func TestLiveStreamProcessorForcedCutFollowedByNaturalPauseDedup(t *testing.T) {
	// Force cut occurs around 3s (94 windows), then VAD emits a natural pause
	// segment at window 110 overlapping the forced boundary.
	vad := &delayedTriggerVAD{triggerAfter: 0, emitAfterWind: 110}
	dec := &captureDecoder{
		results: []decodedResult{
			{
				text:       "Good morning everyone",
				tokens:     []string{"Good", " morning", " everyone"},
				timestamps: []float32{0.1, 0.8, 1.8},
			},
			{
				text:       "everyone welcome to the show",
				tokens:     []string{"everyone", " welcome", " to", " the", " show"},
				timestamps: []float32{0.05, 0.45, 0.9, 1.2, 1.6},
			},
		},
	}
	var segs []workerEvent
	proc := newLiveStreamProcessor(vad, dec, 3, 600, 6, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})

	chunk := make([]float32, nativeVADWindow)
	for i := range chunk {
		chunk[i] = 0.2
	}
	var offset int64
	for w := 0; w < 115; w++ {
		if err := proc.Feed(offset, chunk); err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		offset += int64(len(chunk))
	}
	if len(segs) < 2 {
		t.Fatalf("expected >= 2 segments (forced + natural), got %+v", segs)
	}
	if segs[1].StartMs < segs[0].EndMs {
		t.Fatalf("natural segment after forced cut overlapped prior end: seg0=%+v seg1=%+v", segs[0], segs[1])
	}
	if strings.HasPrefix(strings.ToLower(segs[1].Text), "everyone") {
		t.Fatalf("expected overlapped word 'everyone' stripped from natural segment, got %q", segs[1].Text)
	}
	if segs[1].Text != "welcome to the show" {
		t.Fatalf("expected deduplicated natural segment 'welcome to the show', got %q", segs[1].Text)
	}
}

type speechThenSilenceVAD struct {
	speechWindows int
	seen          int
}

func (v *speechThenSilenceVAD) AcceptWaveform([]float32) { v.seen++ }
func (v *speechThenSilenceVAD) Detected() bool           { return v.seen <= v.speechWindows }
func (v *speechThenSilenceVAD) PopAll() []vadSegment     { return nil }
func (v *speechThenSilenceVAD) Flush()                   {}
func (v *speechThenSilenceVAD) Reset()                   {}

func TestLiveStreamProcessorNoGhostDecodeDuringSilenceAfterForcedCut(t *testing.T) {
	// 5 seconds of continuous speech (~157 windows at 32ms) followed by 15 seconds
	// of pure silence. Only ONE decode/segment must occur; the 600ms overlap tail
	// must NEVER combine with silence to trigger a second ghost decode ("About.").
	const speechWindows = 157  // 5.024s
	const silenceWindows = 470 // ~15s
	vad := &speechThenSilenceVAD{speechWindows: speechWindows}
	dec := &captureDecoder{
		results: []decodedResult{
			{
				text:       "Good morning and welcome to the radio station about.",
				tokens:     []string{"Good", " morning", " and", " welcome", " to", " the", " radio", " station", " about", "."},
				timestamps: []float32{0.1, 0.4, 0.8, 1.2, 1.8, 2.2, 2.8, 3.5, 4.6, 4.9},
			},
			{
				text:       "About.",
				tokens:     []string{"About", "."},
				timestamps: []float32{0.1, 0.3},
			},
		},
	}
	var segs []workerEvent
	proc := newLiveStreamProcessor(vad, dec, 5, 600, 8, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})

	speechChunk := make([]float32, nativeVADWindow)
	for i := range speechChunk {
		speechChunk[i] = 0.2
	}
	silenceChunk := make([]float32, nativeVADWindow)

	var offset int64
	for i := 0; i < speechWindows; i++ {
		if err := proc.Feed(offset, speechChunk); err != nil {
			t.Fatalf("Feed speech failed: %v", err)
		}
		offset += nativeVADWindow
	}
	for i := 0; i < silenceWindows; i++ {
		if err := proc.Feed(offset, silenceChunk); err != nil {
			t.Fatalf("Feed silence failed: %v", err)
		}
		offset += nativeVADWindow
	}
	if err := proc.Finish(); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}

	if len(dec.lengths) != 1 {
		t.Fatalf("expected exactly 1 decode (no ghost decode during trailing silence), got %d", len(dec.lengths))
	}
	if len(segs) != 1 {
		t.Fatalf("expected exactly 1 segment, got %d (%+v)", len(segs), segs)
	}
	if segs[0].Text != "Good morning and welcome to the radio station about." {
		t.Fatalf("unexpected segment text: %q", segs[0].Text)
	}
}

func TestLiveStreamProcessorTimestampClipPreservesLegitimateRepetition(t *testing.T) {
	// After a forced cut ending with "非常", the next slice starts at 4400ms with
	// clip=5000ms and decodes "非常非常好" with reliable per-token timestamps.
	// Timestamp clipping trims the first "非常" (4450ms, 4700ms) leaving "非常好".
	// Text dedup MUST NOT run a second time and strip the real second "非常".
	dec := &captureDecoder{
		results: []decodedResult{
			{
				text:       "非常非常好",
				tokens:     []string{"非", "常", "非", "常", "好"},
				timestamps: []float32{0.05, 0.30, 0.85, 1.10, 1.45},
			},
		},
	}
	var segs []workerEvent
	proc := newLiveStreamProcessor(&fakeLiveVAD{}, dec, 5, 600, 8, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})
	proc.lastEmittedText = "非常"

	audio := make([]float32, 2*nativeSampleRate)
	for i := range audio {
		audio[i] = 0.2
	}
	startSample := int64(4400 * nativeSampleRate / 1000)
	if _, err := proc.decodeRange(startSample, audio, 5000, 0); err != nil {
		t.Fatalf("decodeRange failed: %v", err)
	}
	if len(segs) != 1 {
		t.Fatalf("expected 1 segment, got %+v", segs)
	}
	if segs[0].Text != "非常好" {
		t.Fatalf("expected timestamp clip to preserve legitimate repetition '非常好', got %q", segs[0].Text)
	}
}

func TestLiveStreamProcessorFallbackDedupRunsOnceAndNonOverlapNeverDeduped(t *testing.T) {
	audio := make([]float32, 2*nativeSampleRate)
	for i := range audio {
		audio[i] = 0.2
	}

	// 4A: Timestamp-less model with real audio overlap (4400ms, clip=5000ms):
	// "非常" + "非常非常好" must dedup ONCE to "非常好", never twice to "好".
	var segsA []workerEvent
	decA := &captureDecoder{results: []decodedResult{{text: "非常非常好"}}}
	procA := newLiveStreamProcessor(&fakeLiveVAD{}, decA, 5, 600, 8, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segsA = append(segsA, ev)
		}
		return nil
	})
	procA.lastEmittedText = "非常"
	if _, err := procA.decodeRange(int64(4400*nativeSampleRate/1000), audio, 5000, 0); err != nil {
		t.Fatalf("decodeRange (4A) failed: %v", err)
	}
	if len(segsA) != 1 || segsA[0].Text != "非常好" {
		t.Fatalf("expected single fallback dedup '非常好', got %+v", segsA)
	}

	// 4B: Non-overlapping segment (segStartMs=5000ms, clip=5000ms) with reliable
	// timestamps: zero audio overlap means text must NOT be deduped to "好".
	var segsB []workerEvent
	decB := &captureDecoder{
		results: []decodedResult{{
			text:       "非常好",
			tokens:     []string{"非", "常", "好"},
			timestamps: []float32{0.05, 0.45, 1.10},
		}},
	}
	procB := newLiveStreamProcessor(&fakeLiveVAD{}, decB, 5, 600, 8, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segsB = append(segsB, ev)
		}
		return nil
	})
	procB.lastEmittedText = "非常"
	if _, err := procB.decodeRange(int64(5000*nativeSampleRate/1000), audio, 5000, 0); err != nil {
		t.Fatalf("decodeRange (4B) failed: %v", err)
	}
	if len(segsB) != 1 || segsB[0].Text != "非常好" {
		t.Fatalf("expected non-overlapping segment to preserve '非常好', got %+v", segsB)
	}
}

func TestLiveStreamProcessorForcedCutHoldbackPreservesBoundaryWordAndHandlesJitter(t *testing.T) {
	// Simulates the real SenseVoice forced-cut boundary:
	// - Cut 1 at ~5.15s ends with "about" (at 4.75s); "places" starts at 5.09s
	//   (too short before 5.15s to decode in slice 1).
	// - Slice 2 starts with 600ms overlap at ~4.55s and decodes "About places to visit"
	//   with "About" at +0.20s (~4.75s) and "places" at +0.54s (~5.09s).
	// Right-edge holdback commits before the cut edge so "places" is NOT clipped.
	vad := &fakeLiveVAD{alwaysSpeech: true}
	dec := &captureDecoder{
		results: []decodedResult{
			{
				text:       "speak at length about",
				tokens:     []string{"speak", " at", " length", " about"},
				timestamps: []float32{1.0, 2.0, 3.0, 4.75},
			},
			{
				text:       "About places to visit on holiday",
				tokens:     []string{"About", " places", " to", " visit", " on", " holiday"},
				timestamps: []float32{0.20, 0.54, 0.96, 1.30, 1.80, 2.30},
			},
		},
	}
	var segs []workerEvent
	proc := newLiveStreamProcessor(vad, dec, 5, 600, 8, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})

	chunk := make([]float32, nativeVADWindow)
	for i := range chunk {
		chunk[i] = 0.2
	}
	var offset int64
	for offset < nativeSampleRate*105/10 {
		if err := proc.Feed(offset, chunk); err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		offset += nativeVADWindow
	}
	if len(segs) < 2 {
		t.Fatalf("expected >= 2 segments, got %+v", segs)
	}
	joined := strings.ToLower(segs[0].Text + " " + segs[1].Text)
	if !strings.Contains(joined, "places") {
		t.Fatalf("expected boundary word 'places' preserved across forced cut, got %+v", segs)
	}
	if strings.Contains(joined, "about about") {
		t.Fatalf("expected no duplicated 'about' across boundary, got %+v", segs)
	}

	// CTC jitter test: "going to" emitted right before clip=3580ms, next slice
	// has "To" jittered +10ms to 3588ms -> single jittered word stripped.
	jitterRes := decodedResult{
		text:       "going To speak at length",
		tokens:     []string{"going", " To", " speak", " at", " length"},
		timestamps: []float32{0.10, 0.588, 0.85, 1.20, 1.50},
	}
	jitterCues, usedTS := clipAndSplitLiveResult(3000, 6000, 3580, 8000, "where we are going to", jitterRes)
	if !usedTS || len(jitterCues) != 1 || jitterCues[0].Text != "speak at length" {
		t.Fatalf("expected jittered boundary word 'To' stripped, got usedTS=%v %+v", usedTS, jitterCues)
	}

	// Multi-word English overlap inside shared audio window [9832, 10432]:
	// prev ended with "would like to enjoy." (commit=10132, cut=10432);
	// next slice decodes "Like to enjoy the sunshine" with "to" at 10132ms
	// and "enjoy" at 10312ms -> trims "Like to enjoy", keeps "the sunshine".
	multiRes := decodedResult{
		text:       "Like to enjoy the sunshine",
		tokens:     []string{"Like", " to", " enjoy", " the", " sunshine"},
		timestamps: []float32{0.06, 0.30, 0.48, 0.84, 1.15},
	}
	multiCues, _, _ := clipAndSplitLiveResultWithHoldback(9832, 15572, 10132, 10432, 0, 8000, "and would like to enjoy.", multiRes)
	if len(multiCues) != 1 || multiCues[0].Text != "the sunshine" {
		t.Fatalf("expected multi-word overlap 'Like to enjoy' trimmed, got %+v", multiCues)
	}

	// CJK overlap crossing clipStartMs inside shared audio window [24616, 25216]:
	// prev ended with "以黄城。" (commit=24916, cut=25216);
	// next slice decodes "黄城夫获罪。" with "城" at 25036ms -> trims "黄城", keeps "夫获罪。".
	cjkOvRes := decodedResult{
		text:       "黄城夫获罪。",
		tokens:     []string{"黄", "城", "夫", "获", "罪", "。"},
		timestamps: []float32{0.12, 0.42, 0.66, 0.88, 1.10, 1.25},
	}
	cjkOvCues, _, _ := clipAndSplitLiveResultWithHoldback(24616, 26000, 24916, 25216, 0, 8000, "而家奉帝君法治呢以黄城。", cjkOvRes)
	if len(cjkOvCues) != 1 || cjkOvCues[0].Text != "夫获罪。" {
		t.Fatalf("expected CJK overlap '黄城' trimmed, got %+v", cjkOvCues)
	}

	// Legitimate repetition even when second "非常" falls inside the holdback window
	// [5000, 5300]: prevText only emitted ONE "非常", so alignment strips only the
	// first "非常" and preserves "非常好".
	repRes := decodedResult{
		text:       "非常非常好",
		tokens:     []string{"非", "常", "非", "常", "好"},
		timestamps: []float32{0.05, 0.30, 0.65, 0.85, 1.20},
	}
	repCues, _, _ := clipAndSplitLiveResultWithHoldback(4400, 6400, 5000, 5300, 0, 8000, "非常", repRes)
	if len(repCues) != 1 || repCues[0].Text != "非常好" {
		t.Fatalf("expected legitimate repetition '非常好' preserved, got %+v", repCues)
	}

	// When overlapLimit == 0 (all tokens start strictly after overlapEndMs+60ms),
	// alignment must NOT expand past index 0 and strip new speech outside the
	// shared audio window (both single-token and multi-subword words).
	noOvSingle := decodedResult{
		text:       "very good",
		tokens:     []string{"very", " good"},
		timestamps: []float32{0.90, 1.30},
	}
	noOvSingleCues, _, _ := clipAndSplitLiveResultWithHoldback(4400, 6400, 4700, 5000, 0, 8000, "very", noOvSingle)
	if len(noOvSingleCues) != 1 || noOvSingleCues[0].Text != "very good" {
		t.Fatalf("expected non-overlapping 'very good' preserved when overlapLimit==0, got %+v", noOvSingleCues)
	}

	noOvSubword := decodedResult{
		text:       "radio news",
		tokens:     []string{"ra", "dio", " news"},
		timestamps: []float32{0.93, 1.20, 1.50},
	}
	noOvSubwordCues, _, _ := clipAndSplitLiveResultWithHoldback(4400, 6400, 4700, 5000, 0, 8000, "radio", noOvSubword)
	if len(noOvSubwordCues) != 1 || noOvSubwordCues[0].Text != "radio news" {
		t.Fatalf("expected non-overlapping subword 'radio news' preserved when overlapLimit==0, got %+v", noOvSubwordCues)
	}

	// Control: when "very" actually falls inside the overlap (0.2s -> 4600ms <= 5000ms),
	// it must still be trimmed to "good".
	inOvSingle := decodedResult{
		text:       "very good",
		tokens:     []string{"very", " good"},
		timestamps: []float32{0.20, 1.30},
	}
	inOvSingleCues, _, _ := clipAndSplitLiveResultWithHoldback(4400, 6400, 4700, 5000, 0, 8000, "very", inOvSingle)
	if len(inOvSingleCues) != 1 || inOvSingleCues[0].Text != "good" {
		t.Fatalf("expected overlapping 'very' at 4600ms trimmed to 'good', got %+v", inOvSingleCues)
	}
}

func TestLiveStreamProcessorPreservesPendingTailWhenNextDecodeEmptyOrSkipsWindow(t *testing.T) {
	runCase := func(second decodedResult) []string {
		vad := &fakeLiveVAD{alwaysSpeech: true}
		dec := &captureDecoder{
			results: []decodedResult{
				{
					text:       "Hello world",
					tokens:     []string{"Hello", " world"},
					timestamps: []float32{0.30, 4.85},
				},
				second,
			},
		}
		var texts []string
		proc := newLiveStreamProcessor(vad, dec, 5, 600, 8, func(ev workerEvent) error {
			if ev.Type == "segment" {
				texts = append(texts, ev.Text)
			}
			return nil
		})
		chunk := make([]float32, nativeVADWindow)
		for i := range chunk {
			chunk[i] = 0.2
		}
		var offset int64
		for i := 0; i < 157; i++ {
			if err := proc.Feed(offset, chunk); err != nil {
				t.Fatalf("Feed initial speech failed: %v", err)
			}
			offset += nativeVADWindow
		}
		more := make([]float32, nativeSampleRate)
		for i := range more {
			more[i] = 0.2
		}
		if err := proc.Feed(offset, more); err != nil {
			t.Fatalf("Feed continuation failed: %v", err)
		}
		if err := proc.Finish(); err != nil {
			t.Fatalf("Finish failed: %v", err)
		}
		return texts
	}

	// 2A: Second decode returns empty -> held-back "world" must still be emitted.
	if got := runCase(decodedResult{}); strings.Join(got, " / ") != "Hello / world" {
		t.Fatalf("empty second decode lost pending tail: got %v", got)
	}

	// 2B: Second decode skips past held-back window (starts at ~5274ms > 5024+150ms) ->
	// emit held-back "world" before "Today we".
	gotSkipped := runCase(decodedResult{
		text:       "Today we",
		tokens:     []string{"Today", " we"},
		timestamps: []float32{0.85, 1.15},
	})
	if strings.Join(gotSkipped, " / ") != "Hello / world / Today we" {
		t.Fatalf("skipped-window second decode lost pending tail: got %v", gotSkipped)
	}

	// 2C: Second decode covers held-back window (starts at ~4850ms) -> supersede without duplicating.
	gotCovered := runCase(decodedResult{
		text:       "world today",
		tokens:     []string{"world", " today"},
		timestamps: []float32{0.43, 0.85},
	})
	if strings.Join(gotCovered, " / ") != "Hello / world today" {
		t.Fatalf("covered second decode should supersede pending tail cleanly: got %v", gotCovered)
	}
}

func TestLiveStreamProcessorFlushesHeldBackTailOnTrailingSilenceWithoutExtraDecode(t *testing.T) {
	// Speech ends right at 5.024s with a real word ("world.") inside the last
	// 300ms holdback window (4.85s >= 4.724s), followed by 2 seconds of silence.
	// The held-back word must flush once silence passes the continuity window
	// with ZERO extra ASR decodes.
	const speechWindows = 157
	const silenceWindows = 64
	vad := &speechThenSilenceVAD{speechWindows: speechWindows}
	dec := &captureDecoder{
		results: []decodedResult{
			{
				text:       "Hello to the world.",
				tokens:     []string{"Hello", " to", " the", " world", "."},
				timestamps: []float32{0.2, 1.0, 2.0, 4.85, 4.95},
			},
		},
	}
	var segs []workerEvent
	proc := newLiveStreamProcessor(vad, dec, 5, 600, 8, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})

	speechChunk := make([]float32, nativeVADWindow)
	for i := range speechChunk {
		speechChunk[i] = 0.2
	}
	silenceChunk := make([]float32, nativeVADWindow)
	var offset int64
	for i := 0; i < speechWindows; i++ {
		if err := proc.Feed(offset, speechChunk); err != nil {
			t.Fatalf("Feed speech failed: %v", err)
		}
		offset += nativeVADWindow
	}
	for i := 0; i < silenceWindows; i++ {
		if err := proc.Feed(offset, silenceChunk); err != nil {
			t.Fatalf("Feed silence failed: %v", err)
		}
		offset += nativeVADWindow
	}
	if err := proc.Finish(); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if len(dec.lengths) != 1 {
		t.Fatalf("expected exactly 1 decode (no extra decode for held tail), got %d", len(dec.lengths))
	}
	if len(segs) != 2 || segs[0].Text != "Hello to the" || segs[1].Text != "world." {
		t.Fatalf("expected held-back tail flushed on silence, got %+v", segs)
	}
}

func TestLiveStreamProcessorFinishDoesNotDoubleDecodeFlushedVADSegment(t *testing.T) {
	// Feed 2.048s (64 * 512 samples) of non-zero speech with VAD detecting but
	// not emitting until Finish() calls vad.Flush(). Finish() must decode that
	// tail ONCE via drainVAD, not a second time via speechBuf fallback.
	const totalSamples = 64 * nativeVADWindow
	vad := &delayedTriggerVAD{triggerAfter: 0}
	dec := &captureDecoder{
		results: []decodedResult{
			{
				text:       "Final words.",
				tokens:     []string{"Final", " words", "."},
				timestamps: []float32{0.1, 0.8, 1.4},
			},
			{
				text:       "Final words!",
				tokens:     []string{"Final", " words", "!"},
				timestamps: []float32{0.1, 0.8, 1.4},
			},
		},
	}
	var segs []workerEvent
	proc := newLiveStreamProcessor(vad, dec, 5, 600, 8, func(ev workerEvent) error {
		if ev.Type == "segment" {
			segs = append(segs, ev)
		}
		return nil
	})

	chunk := make([]float32, nativeVADWindow)
	for i := range chunk {
		chunk[i] = 0.2
	}
	for i := 0; i < 64; i++ {
		if err := proc.Feed(int64(i*nativeVADWindow), chunk); err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
	}

	// Simulate Silero VAD Flush() producing the complete [0, totalSamples) segment.
	flushed := make([]float32, totalSamples)
	for i := range flushed {
		flushed[i] = 0.2
	}
	vad.pendingEmit = []vadSegment{{start: 0, samples: flushed}}

	if err := proc.Finish(); err != nil {
		t.Fatalf("Finish failed: %v", err)
	}
	if len(dec.lengths) != 1 {
		t.Fatalf("expected Finish to decode flushed tail once, got %d decodes (%v)", len(dec.lengths), dec.lengths)
	}
	if len(segs) != 1 || segs[0].Text != "Final words." {
		t.Fatalf("expected 1 segment 'Final words.', got %+v", segs)
	}
}

func TestLiveRecognizerConcurrentFeedFinishCloseAndUnexpectedExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sh fake live worker test")
	}
	samples := make([]float32, nativeVADWindow)
	for i := range samples {
		samples[i] = 0.2
	}

	// 1. Concurrent Feed + FeedContext + Finish + Close with active draining worker.
	t.Run("concurrent-feed-finish-close", func(t *testing.T) {
		for range 5 {
			dataDir := t.TempDir()
			lock, err := acquireLock(RootDir(dataDir), false)
			if err != nil {
				t.Fatal(err)
			}
			script := `printf '%s\n' '{"v":1,"epoch":7,"type":"ready"}'; cat >/dev/null; printf '%s\n' '{"v":1,"epoch":7,"type":"done"}'`
			rec, err := spawnLiveRecognizer(context.Background(), exec.Command("sh", "-c", script), lock, 7)
			if err != nil {
				t.Fatalf("spawnLiveRecognizer: %v", err)
			}

			var wg sync.WaitGroup
			wg.Add(3)
			go func() {
				defer wg.Done()
				for i := range uint64(200) {
					rec.Feed(i*nativeVADWindow, samples)
				}
			}()
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
				for i := range uint64(100) {
					rec.FeedContext(ctx, i*nativeVADWindow, samples)
				}
			}()
			go func() {
				defer wg.Done()
				time.Sleep(10 * time.Millisecond)
				ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
				defer cancel()
				_ = rec.Finish(ctx)
			}()

			time.Sleep(15 * time.Millisecond)
			_ = rec.Close()
			wg.Wait()
		}
	})

	// 2. Unexpected worker crash with stderr while Feed is actively writing.
	t.Run("unexpected-worker-exit-during-feed", func(t *testing.T) {
		dataDir := t.TempDir()
		lock, err := acquireLock(RootDir(dataDir), false)
		if err != nil {
			t.Fatal(err)
		}
		script := `printf '%s\n' '{"v":1,"epoch":3,"type":"ready"}'; sleep 0.03; echo "boom-live-stderr" >&2; exit 2`
		rec, err := spawnLiveRecognizer(context.Background(), exec.Command("sh", "-c", script), lock, 3)
		if err != nil {
			t.Fatalf("spawnLiveRecognizer: %v", err)
		}
		defer rec.Close()

		stopFeed := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := uint64(0); ; i++ {
				select {
				case <-stopFeed:
					return
				default:
				}
				if !rec.Feed(i*nativeVADWindow, samples) {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()

		var sawErr error
		timeout := time.After(3 * time.Second)
	drain:
		for {
			select {
			case ev, ok := <-rec.Events():
				if !ok {
					break drain
				}
				if ev.Type == LiveEventError {
					sawErr = ev.Err
				}
			case <-timeout:
				t.Fatal("timed out waiting for LiveEventError after worker crash")
			}
		}
		close(stopFeed)
		wg.Wait()
		if sawErr == nil || !strings.Contains(sawErr.Error(), "boom-live-stderr") {
			t.Fatalf("expected LiveEventError with stderr diagnostic, got %v", sawErr)
		}
	})

	// 3. Stalled worker (never drains stdin) + Close unblocks promptly without deadlock.
	t.Run("stalled-worker-close-unblocks", func(t *testing.T) {
		dataDir := t.TempDir()
		lock, err := acquireLock(RootDir(dataDir), false)
		if err != nil {
			t.Fatal(err)
		}
		script := `printf '%s\n' '{"v":1,"epoch":9,"type":"ready"}'; sleep 30`
		rec, err := spawnLiveRecognizer(context.Background(), exec.Command("sh", "-c", script), lock, 9)
		if err != nil {
			t.Fatalf("spawnLiveRecognizer: %v", err)
		}
		big := make([]float32, 32768)
		for i := range uint64(8) {
			rec.Feed(i*32768, big)
		}
		time.Sleep(30 * time.Millisecond)

		started := time.Now()
		_ = rec.Close()
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("Close on stalled live worker took too long: %v", elapsed)
		}
	})
}
