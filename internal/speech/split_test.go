package speech

import (
	"math"
	"strings"
	"testing"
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
	// Models like sensevoice-small-yue-int8 emit no punctuation; splitter must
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
