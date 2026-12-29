package speech

import (
	"math"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestSplitSegmentByTimestampsEnglishBPEAndPunctuation(t *testing.T) {
	// Mirrors real SenseVoice Small INT8 output structure (leading space on new words,
	// subword continuations without leading space, punctuation tokens).
	tokens := []string{
		"Today", " we", " are", " test", "ing", " speech", " re", "cog", "nition", ".",
		" When", " some", "one", " speak", "s", " for", " 3", ".", "14", " second", "s", ",",
		" it", " don", "'", "t", " break", " word", "s", " or", " 1", ",", "000", ".",
	}
	timestamps := []float32{
		0.12, 0.42, 0.60, 0.78, 0.96, 1.32, 1.80, 2.04, 2.28, 2.58,
		3.00, 3.30, 3.54, 3.90, 4.08, 4.38, 4.68, 4.86, 5.04, 5.40, 5.64, 5.88,
		6.24, 6.54, 6.72, 6.84, 7.20, 7.62, 7.80, 8.16, 8.46, 8.64, 8.88, 9.48,
	}
	text := strings.Join(tokens, "")
	res := decodedResult{text: text, tokens: tokens, timestamps: timestamps}

	for _, maxSec := range []int64{4, 6, 8} {
		maxMs := maxSec * 1000
		got := splitSegmentByTimestamps(1000, 11000, maxMs, res)
		if len(got) < 2 {
			t.Fatalf("maxSec=%d: expected split into >=2 segments, got %+v", maxSec, got)
		}
		var joined []string
		for i, seg := range got {
			if seg.StartMs < 1000 || seg.EndMs > 11000 || seg.EndMs <= seg.StartMs {
				t.Fatalf("maxSec=%d seg[%d] out of bounds: %+v", maxSec, i, seg)
			}
			if seg.EndMs-seg.StartMs > maxMs {
				t.Fatalf("maxSec=%d seg[%d] dur=%dms > %dms: %+v", maxSec, i, seg.EndMs-seg.StartMs, maxMs, seg)
			}
			if i > 0 && seg.StartMs < got[i-1].EndMs {
				t.Fatalf("maxSec=%d overlapping segments %+v and %+v", maxSec, got[i-1], seg)
			}
			if strings.Contains(seg.Text, "test ing") || strings.Contains(seg.Text, "speak s") ||
				strings.Contains(seg.Text, "3. 14") || strings.Contains(seg.Text, "1, 000") ||
				strings.Contains(seg.Text, "don 't") {
				t.Fatalf("maxSec=%d broke word/number inside %q", maxSec, seg.Text)
			}
			joined = append(joined, seg.Text)
		}
		if gotJoined := CleanText(strings.Join(joined, " ")); gotJoined != CleanText(text) {
			t.Fatalf("maxSec=%d text mismatch:\ngot:  %q\nwant: %q", maxSec, gotJoined, CleanText(text))
		}
	}
}

func TestSplitSegmentByTimestampsChineseSentenceAndClausePriority(t *testing.T) {
	// 14.4s Mandarin continuous utterance with sentence boundary at 4.1s and clause at 8.9s.
	tokens := []string{
		"今", "天", "我", "们", "测", "试", "连", "续", "语", "音", "。",
		"如", "果", "超", "过", "八", "秒", "没", "有", "停", "顿", "，",
		"按", "时", "间", "戳", "断", "句", "可", "以", "保", "留", "完", "整", "。",
	}
	timestamps := []float32{
		0.12, 0.42, 0.78, 1.14, 1.50, 1.86, 2.22, 2.58, 2.94, 3.30, 3.96,
		4.32, 4.80, 5.28, 5.76, 6.24, 6.72, 7.20, 7.68, 8.16, 8.58, 8.94,
		9.36, 9.84, 10.32, 10.80, 11.28, 11.76, 12.18, 12.60, 13.02, 13.44, 13.80, 14.10, 14.34,
	}
	text := strings.Join(tokens, "")
	got := splitSegmentByTimestamps(0, 14_400, 8_000, decodedResult{
		text:       text,
		tokens:     tokens,
		timestamps: timestamps,
	})
	if len(got) != 3 {
		t.Fatalf("expected 3 natural clauses, got %d: %+v", len(got), got)
	}
	wantTexts := []string{
		"今天我们测试连续语音。",
		"如果超过八秒没有停顿，",
		"按时间戳断句可以保留完整。",
	}
	for i, want := range wantTexts {
		if got[i].Text != want {
			t.Fatalf("seg[%d].Text = %q, want %q", i, got[i].Text, want)
		}
		if got[i].EndMs-got[i].StartMs > 8_000 {
			t.Fatalf("seg[%d] exceeds 8s: %+v", i, got[i])
		}
	}
}

func TestSplitSegmentByTimestampsUnpunctuatedPauseAndBalance(t *testing.T) {
	// When transcripts emit no punctuation, splitter must
	// prefer a pause gap first, and otherwise balance evenly across <= maxDurMs.
	tokens := make([]string, 20)
	ts := make([]float32, 20)
	for i := range 20 {
		tokens[i] = "字"
		if i < 10 {
			ts[i] = float32(i) * 0.45 // 0.00 .. 4.05
		} else {
			// 0.95s pause between token 9 (4.05s) and token 10 (5.00s)
			ts[i] = 5.00 + float32(i-10)*0.45 // 5.00 .. 9.05
		}
	}
	text := strings.Join(tokens, "")
	got := splitSegmentByTimestamps(0, 9_600, 8_000, decodedResult{
		text:       text,
		tokens:     tokens,
		timestamps: ts,
	})
	if len(got) != 2 {
		t.Fatalf("expected 2 segments split at pause, got %+v", got)
	}
	if len([]rune(got[0].Text)) != 10 || len([]rune(got[1].Text)) != 10 {
		t.Fatalf("expected split right at 10/10 pause boundary, got %+v", got)
	}
	if got[0].EndMs > 4_400 || got[1].StartMs < 5_000 {
		t.Fatalf("expected pause gap preserved between cues, got %+v", got)
	}

	// Uniform unpunctuated speech (no pause >= 240ms) should still balance cleanly near midpoint.
	tsUniform := make([]float32, 20)
	for i := range 20 {
		tsUniform[i] = float32(i)*0.45 + 0.10 // 0.10 .. 8.65
	}
	gotBal := splitSegmentByTimestamps(0, 9_000, 8_000, decodedResult{
		text:       text,
		tokens:     tokens,
		timestamps: tsUniform,
	})
	if len(gotBal) != 2 {
		t.Fatalf("expected 2 balanced segments, got %+v", gotBal)
	}
	if gotBal[0].EndMs-gotBal[0].StartMs > 6_000 || gotBal[1].EndMs-gotBal[1].StartMs > 6_000 {
		t.Fatalf("expected balanced split (~4.5s each), got %+v", gotBal)
	}
}

func TestSplitSegmentByTimestampsFallbacksOnMissingOrBadTimestamps(t *testing.T) {
	cases := []struct {
		name string
		res  decodedResult
	}{
		{
			name: "nil-timestamps-like-qwen3",
			res:  decodedResult{text: "Long utterance without token timestamps"},
		},
		{
			name: "length-mismatch",
			res:  decodedResult{text: "hello world", tokens: []string{"hello", " world"}, timestamps: []float32{0.1}},
		},
		{
			name: "text-mismatch",
			res:  decodedResult{text: "hello world", tokens: []string{"hello", " there"}, timestamps: []float32{0.1, 5.0}},
		},
		{
			name: "non-monotonic",
			res:  decodedResult{text: "hello world", tokens: []string{"hello", " world"}, timestamps: []float32{5.0, 2.0}},
		},
		{
			name: "nan-timestamp",
			res:  decodedResult{text: "hello world", tokens: []string{"hello", " world"}, timestamps: []float32{0.1, float32(math.NaN())}},
		},
		{
			name: "all-zero-timestamps",
			res:  decodedResult{text: "hello world", tokens: []string{"hello", " world"}, timestamps: []float32{0, 0}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := splitSegmentByTimestamps(0, 12_000, 8_000, tc.res)
			if len(got) != 1 || got[0].StartMs != 0 || got[0].EndMs != 12_000 || got[0].Text != tc.res.text {
				t.Fatalf("expected intact fallback segment, got %+v", got)
			}
		})
	}
}

func TestSplitSegmentByTimestampsSupportsTwoSecondTarget(t *testing.T) {
	tokens := []string{"One", " two", " three", " four", " five", " six", " seven", " eight", " nine", " ten"}
	ts := []float32{0.1, 0.7, 1.3, 1.9, 2.5, 3.1, 3.7, 4.3, 4.9, 5.5}
	res := decodedResult{text: strings.Join(tokens, ""), tokens: tokens, timestamps: ts}

	got := splitSegmentByTimestamps(0, 6_000, 2_000, res)
	if len(got) < 3 {
		t.Fatalf("expected >=3 segments for 6s audio with 2s max, got %+v", got)
	}
	for i, seg := range got {
		if seg.EndMs-seg.StartMs > 2_000 {
			t.Fatalf("seg[%d] dur=%dms > 2000ms: %+v", i, seg.EndMs-seg.StartMs, seg)
		}
	}
}

func TestSplitSegmentByTimestampsAvoidsShortPunctPreemptionAndTailOrphan(t *testing.T) {
	// Reproduces reviewer case 2a: "好。" at 120ms must not preempt the comma at 1.32s.
	tokens := []string{"好", "。", "我", "们", "先", "来", "，", "继", "续", "测", "试", "。"}
	ts := []float32{0, 0.06, 0.12, 0.42, 0.78, 1.08, 1.2, 1.32, 1.62, 2.04, 2.4, 2.7}
	res := decodedResult{text: strings.Join(tokens, ""), tokens: tokens, timestamps: ts}

	got := splitSegmentByTimestamps(0, 2_940, 2_000, res)
	if len(got) != 2 {
		t.Fatalf("expected 2 balanced clauses without 120ms flash, got %+v", got)
	}
	if got[0].Text != "好。我们先来，" || got[1].Text != "继续测试。" {
		t.Fatalf("unexpected split texts: %+v", got)
	}
	for i, seg := range got {
		dur := seg.EndMs - seg.StartMs
		if dur < 1_000 || dur > 2_000 {
			t.Fatalf("seg[%d] duration %dms outside [1000, 2000]: %+v", i, dur, seg)
		}
	}

	// Standalone short reply ("好。") already within maxDurMs must be preserved intact.
	shortReply := splitSegmentByTimestamps(0, 240, 2_000, decodedResult{
		text:       "好。",
		tokens:     []string{"好", "。"},
		timestamps: []float32{0.0, 0.12},
	})
	if len(shortReply) != 1 || shortReply[0].Text != "好。" {
		t.Fatalf("standalone short reply must stay intact, got %+v", shortReply)
	}

	// Reproduces reviewer case 2b: 3.12s unpunctuated tail ("进行思辨。") under 3s limit
	// must rebalance instead of leaving a 240ms single-character "辨。" orphan.
	tailTokens := []string{"这", "个", "问", "题", "需", "要", "进", "行", "思", "辨", "。"}
	tailTS := []float32{0.0, 0.30, 0.60, 0.90, 1.20, 1.50, 1.80, 2.10, 2.40, 2.88, 3.00}
	gotTail := splitSegmentByTimestamps(5_530, 8_650, 3_000, decodedResult{
		text:       strings.Join(tailTokens, ""),
		tokens:     tailTokens,
		timestamps: tailTS,
	})
	if len(gotTail) != 2 {
		t.Fatalf("expected 2 balanced segments for 3.12s span, got %+v", gotTail)
	}
	for i, seg := range gotTail {
		dur := seg.EndMs - seg.StartMs
		if dur < 1_000 || dur > 3_000 {
			t.Fatalf("tail seg[%d] duration %dms leaves orphan or exceeds 3s: %+v", i, dur, seg)
		}
	}
	if gotTail[0].Text+gotTail[1].Text != strings.Join(tailTokens, "") {
		t.Fatalf("tail text mismatch: %+v", gotTail)
	}
}

func TestSplitSegmentByTimestampsHandlesTrailingPunctDriftAndAtomicNumbers(t *testing.T) {
	// Reproduces reviewer case 3a: ["I", "."] at [0.12, 2.04] over 2100ms under 2s limit.
	gotI := splitSegmentByTimestamps(0, 2_100, 2_000, decodedResult{
		text:       "I.",
		tokens:     []string{"I", "."},
		timestamps: []float32{0.12, 2.04},
	})
	if len(gotI) != 1 || gotI[0].Text != "I." {
		t.Fatalf("expected single intact 'I.' segment, got %+v", gotI)
	}
	if dur := gotI[0].EndMs - gotI[0].StartMs; dur > 2_000 {
		t.Fatalf("drifted trailing '.' caused avoidable overflow: %dms (%+v)", dur, gotI[0])
	}

	// Reproduces reviewer case 3b: 8020ms utterance ending in drifted "从。" at [5.76, 7.98] under 2s limit.
	longTokens := []string{
		"一", "二", "三", "四", "五", "，",
		"六", "七", "八", "九", "十", "，",
		"十", "一", "十", "二", "，", "从", "。",
	}
	longTS := []float32{
		0.12, 0.42, 0.72, 1.02, 1.32, 1.62,
		1.98, 2.28, 2.58, 2.88, 3.18, 3.48,
		3.84, 4.14, 4.44, 4.74, 5.04, 5.76, 7.98,
	}
	gotDrift := splitSegmentByTimestamps(0, 8_020, 2_000, decodedResult{
		text:       strings.Join(longTokens, ""),
		tokens:     longTokens,
		timestamps: longTS,
	})
	var recon strings.Builder
	for i, seg := range gotDrift {
		if dur := seg.EndMs - seg.StartMs; dur > 2_000 {
			t.Fatalf("seg[%d] exceeds 2s despite trailing punct drift fix: dur=%dms (%+v)", i, dur, seg)
		}
		if i > 0 && seg.StartMs < gotDrift[i-1].EndMs {
			t.Fatalf("overlapping segments: %+v vs %+v", gotDrift[i-1], seg)
		}
		recon.WriteString(seg.Text)
	}
	if recon.String() != strings.Join(longTokens, "") {
		t.Fatalf("reconstructed text %q != %q", recon.String(), strings.Join(longTokens, ""))
	}

	// Reproduces reviewer case 3c: atomic long digit sequence "123456789" spanning >2s
	// must stay intact without breaking digits, dropping text, or fabricating timestamps.
	numTokens := []string{"我", "们", "用", "了", "1", "2", "3", "4", "5", "6", "7", "8", "9", "元", "。"}
	numTS := []float32{0, 0.18, 0.36, 0.6, 0.9, 1.2, 1.5, 1.8, 2.1, 2.4, 2.7, 3.0, 3.3, 3.6, 3.84}
	gotNum := splitSegmentByTimestamps(0, 4_000, 2_000, decodedResult{
		text:       strings.Join(numTokens, ""),
		tokens:     numTokens,
		timestamps: numTS,
	})
	var foundIntactNum bool
	var numRecon strings.Builder
	for i, seg := range gotNum {
		if seg.StartMs < 0 || seg.EndMs > 4_000 || seg.EndMs <= seg.StartMs {
			t.Fatalf("num seg[%d] out of bounds: %+v", i, seg)
		}
		if i > 0 && seg.StartMs < gotNum[i-1].EndMs {
			t.Fatalf("num segs overlap: %+v vs %+v", gotNum[i-1], seg)
		}
		if strings.Contains(seg.Text, "123456789") {
			foundIntactNum = true
		}
		numRecon.WriteString(seg.Text)
	}
	if !foundIntactNum {
		t.Fatalf("expected '123456789' kept intact in a single cue, got %+v", gotNum)
	}
	if numRecon.String() != "我们用了123456789元。" {
		t.Fatalf("reconstructed %q, want %q", numRecon.String(), "我们用了123456789元。")
	}

	// Internal drifted punctuation must also anchor to the last speech token so
	// it cannot push the preceding clause over maxDurMs.
	intTokens := []string{"第", "一", "句", "。", "第", "二", "句", "。"}
	intTS := []float32{0.0, 0.3, 0.6, 2.5, 2.6, 2.9, 3.2, 3.5}
	gotInt := splitSegmentByTimestamps(0, 3_600, 2_000, decodedResult{
		text:       strings.Join(intTokens, ""),
		tokens:     intTokens,
		timestamps: intTS,
	})
	if len(gotInt) != 2 || gotInt[0].Text != "第一句。" || gotInt[1].Text != "第二句。" {
		t.Fatalf("unexpected internal drifted punct split: %+v", gotInt)
	}
	for i, seg := range gotInt {
		if dur := seg.EndMs - seg.StartMs; dur > 2_000 {
			t.Fatalf("internal drifted punct seg[%d] exceeded 2s: %dms (%+v)", i, dur, seg)
		}
	}

	// Co-timed leading token before an indivisible long digit sequence must still
	// split the remaining tail cleanly instead of failing DP reachability.
	coTokens := []string{"看", "1", "2", "3", "4", "5", "6", "7", "8", "9", "元", "，", "谢", "谢", "。"}
	coTS := []float32{0.0, 0.0, 0.3, 0.6, 0.9, 1.2, 1.5, 1.8, 2.1, 2.4, 2.7, 2.9, 3.2, 3.6, 4.0}
	gotCo := splitSegmentByTimestamps(0, 4_200, 2_000, decodedResult{
		text:       strings.Join(coTokens, ""),
		tokens:     coTokens,
		timestamps: coTS,
	})
	if len(gotCo) < 2 {
		t.Fatalf("expected co-timed atomic prefix still to split trailing clause, got %+v", gotCo)
	}
	var coRecon strings.Builder
	for i, seg := range gotCo {
		if seg.EndMs <= seg.StartMs || seg.StartMs < 0 || seg.EndMs > 4_200 {
			t.Fatalf("co-timed seg[%d] invalid bounds: %+v", i, seg)
		}
		if i > 0 && seg.StartMs < gotCo[i-1].EndMs {
			t.Fatalf("co-timed segs overlap: %+v vs %+v", gotCo[i-1], seg)
		}
		coRecon.WriteString(seg.Text)
	}
	if coRecon.String() != strings.Join(coTokens, "") {
		t.Fatalf("co-timed reconstructed %q != %q", coRecon.String(), strings.Join(coTokens, ""))
	}
}

func TestSplitSegmentByTimestampsAllValidSettingsTwoToEightSeconds(t *testing.T) {
	tokens := []string{
		"今", "天", "我", "们", "测", "试", "连", "续", "语", "音", "。",
		"如", "果", "超", "过", "八", "秒", "没", "有", "停", "顿", "，",
		"按", "时", "间", "戳", "断", "句", "可", "以", "保", "留", "完", "整", "。",
	}
	ts := []float32{
		0.12, 0.42, 0.78, 1.14, 1.50, 1.86, 2.22, 2.58, 2.94, 3.30, 3.96,
		4.32, 4.80, 5.28, 5.76, 6.24, 6.72, 7.20, 7.68, 8.16, 8.58, 8.94,
		9.36, 9.84, 10.32, 10.80, 11.28, 11.76, 12.18, 12.60, 13.02, 13.44, 13.80, 14.10, 14.34,
	}
	full := strings.Join(tokens, "")
	res := decodedResult{text: full, tokens: tokens, timestamps: ts}

	for maxSec := int64(MinSegmentSecs); maxSec <= MaxSegmentSecs; maxSec++ {
		maxMs := maxSec * 1000
		got := splitSegmentByTimestamps(1_000, 15_400, maxMs, res)
		if len(got) < 2 {
			t.Fatalf("maxSec=%d: expected >=2 cues, got %+v", maxSec, got)
		}
		var recon strings.Builder
		for i, seg := range got {
			if seg.StartMs < 1_000 || seg.EndMs > 15_400 || seg.EndMs <= seg.StartMs {
				t.Fatalf("maxSec=%d seg[%d] out of window: %+v", maxSec, i, seg)
			}
			if dur := seg.EndMs - seg.StartMs; dur > maxMs {
				t.Fatalf("maxSec=%d seg[%d] dur=%dms > %dms: %+v", maxSec, i, dur, maxMs, seg)
			}
			if i > 0 && seg.StartMs < got[i-1].EndMs {
				t.Fatalf("maxSec=%d overlap: %+v vs %+v", maxSec, got[i-1], seg)
			}
			recon.WriteString(seg.Text)
		}
		if recon.String() != full {
			t.Fatalf("maxSec=%d text mismatch: got %q want %q", maxSec, recon.String(), full)
		}
	}
}

func sliceUTF16(s string, start, end uint32) string {
	u := utf16.Encode([]rune(s))
	return string(utf16.Decode(u[start:end]))
}

func TestSplitSegmentByTimestampsWordTimingsShortAndSplit(t *testing.T) {
	// 1. Short sentence (<= maxDurMs) must STILL attach word timings on fast path.
	enTokens := []string{"Today", " we", " test", "ing", " 3", ".", "14", " don", "'", "t", " fail", "!"}
	enTS := []float32{0.10, 0.36, 0.60, 0.78, 1.10, 1.24, 1.38, 1.72, 1.84, 1.92, 2.20, 2.40}
	enText := strings.Join(enTokens, "")
	gotShort := splitSegmentByTimestamps(1_000, 4_000, 8_000, decodedResult{
		text:       enText,
		tokens:     enTokens,
		timestamps: enTS,
	})
	if len(gotShort) != 1 {
		t.Fatalf("expected 1 short segment, got %+v", gotShort)
	}
	words := gotShort[0].Words
	if len(words) == 0 || len(words)%2 != 0 {
		t.Fatalf("expected valid Words on short segment, got %v", words)
	}
	var pieces []string
	var prevEnd uint32
	for i := 0; i < len(words); i += 2 {
		if i > 0 && words[i] <= words[i-2] {
			t.Fatalf("expected strictly increasing relMs, got %v", words)
		}
		pieces = append(pieces, sliceUTF16(gotShort[0].Text, prevEnd, words[i+1]))
		prevEnd = words[i+1]
	}
	wantPieces := []string{"Today", " we", " testing", " 3.14", " don't", " fail!"}
	if strings.Join(pieces, "|") != strings.Join(wantPieces, "|") {
		t.Fatalf("short EN pieces = %q, want %q", pieces, wantPieces)
	}
	if words[0] != 100 || words[2] != 360 || words[4] != 600 {
		t.Fatalf("unexpected relative start timings: %v", words)
	}

	// 2. CJK with opening/closing quotes, astral rune, and co-timed merge.
	cjkTokens := []string{"“", "今", "天", "”", "𠀀", "好", "。"}
	cjkTS := []float32{0.06, 0.12, 0.12, 0.30, 0.60, 0.90, 1.02}
	cjkText := strings.Join(cjkTokens, "")
	gotCJK := splitSegmentByTimestamps(0, 1_500, 8_000, decodedResult{
		text:       cjkText,
		tokens:     cjkTokens,
		timestamps: cjkTS,
	})
	if len(gotCJK) != 1 || len(gotCJK[0].Words) == 0 {
		t.Fatalf("expected CJK Words, got %+v", gotCJK)
	}
	var cjkPieces []string
	prevEnd = 0
	for i := 0; i < len(gotCJK[0].Words); i += 2 {
		cjkPieces = append(cjkPieces, sliceUTF16(gotCJK[0].Text, prevEnd, gotCJK[0].Words[i+1]))
		prevEnd = gotCJK[0].Words[i+1]
	}
	// "今" and "天" share 0.12s so they merge into one co-timed unit ("“今天”");
	// "𠀀" is a 2-unit UTF-16 surrogate pair; "。" attaches to "好".
	wantCJK := []string{"“今天”", "𠀀", "好。"}
	if strings.Join(cjkPieces, "|") != strings.Join(wantCJK, "|") {
		t.Fatalf("CJK pieces = %q, want %q (words=%v)", cjkPieces, wantCJK, gotCJK[0].Words)
	}

	// 3. Split segments each receive re-anchored Words aligned to their own StartMs and Text.
	splitTokens := []string{"一", "二", "三", "。", "四", "五", "六", "。"}
	splitTS := []float32{0.10, 0.50, 0.90, 1.10, 2.20, 2.60, 3.00, 3.20}
	gotSplit := splitSegmentByTimestamps(5_000, 8_500, 2_000, decodedResult{
		text:       strings.Join(splitTokens, ""),
		tokens:     splitTokens,
		timestamps: splitTS,
	})
	if len(gotSplit) != 2 {
		t.Fatalf("expected 2 split segments, got %+v", gotSplit)
	}
	for idx, seg := range gotSplit {
		if len(seg.Words) < 4 {
			t.Fatalf("split seg[%d] missing Words: %+v", idx, seg)
		}
		var recon strings.Builder
		var pe uint32
		for i := 0; i < len(seg.Words); i += 2 {
			recon.WriteString(sliceUTF16(seg.Text, pe, seg.Words[i+1]))
			pe = seg.Words[i+1]
		}
		if recon.String() != seg.Text {
			t.Fatalf("split seg[%d] word slices %q != %q", idx, recon.String(), seg.Text)
		}
	}

	// 4. Models without token timestamps (Qwen3) must leave Words nil.
	gotNoTS := splitSegmentByTimestamps(0, 3_000, 8_000, decodedResult{text: "Hello world"})
	if len(gotNoTS) != 1 || gotNoTS[0].Words != nil {
		t.Fatalf("expected nil Words without timestamps, got %+v", gotNoTS)
	}
}
