package speech

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxResultTokens caps C-API token slices read from sherpa-onnx results.
	maxResultTokens = 16384

	splitMinPauseMs       = 450
	splitPauseMarginMs    = 250
	splitPauseTrimMs      = 250
	splitLeadMarginMs     = 150
	splitTailMarginMs     = 500
	splitOrphanTailMs     = 1000
)

type decodedResult struct {
	text       string
	tokens     []string
	timestamps []float32
}

// splitSegmentByTimestamps splits a decoded utterance into bounded segments of
// at most maxDurMs using reliable per-token timestamps from the recognizer.
// When maxDurMs <= 0, the utterance already fits, or token timestamps are
// absent/unreliable (e.g. models without token timestamps), it returns the
// intact utterance as a single Segment without modifying text.
func splitSegmentByTimestamps(segStartMs, segEndMs, maxDurMs int64, res decodedResult) []Segment {
	fullText := CleanText(res.text)
	if !HasSpeechContent(fullText) || segEndMs <= segStartMs {
		return nil
	}
	if maxDurMs <= 0 || segEndMs-segStartMs <= maxDurMs {
		return []Segment{{
			StartMs: segStartMs,
			EndMs:   segEndMs,
			Text:    fullText,
		}}
	}

	segDurSecs := float64(segEndMs-segStartMs) / 1000.0
	if !hasReliableTokenTimestamps(res, fullText, segDurSecs) {
		return []Segment{{
			StartMs: segStartMs,
			EndMs:   segEndMs,
			Text:    fullText,
		}}
	}

	n := len(res.tokens)
	tokMs := make([]int64, n)
	for i, ts := range res.timestamps {
		ms := segStartMs + int64(math.Round(float64(ts)*1000.0))
		if ms < segStartMs {
			ms = segStartMs
		}
		if ms > segEndMs {
			ms = segEndMs
		}
		if i > 0 && ms < tokMs[i-1] {
			ms = tokMs[i-1]
		}
		tokMs[i] = ms
	}

	// Tighten excessive leading/trailing silence inside a long VAD segment using
	// the model's first/last token timestamps while keeping small speech margins.
	effStartMs := segStartMs
	if tokMs[0]-segStartMs > splitLeadMarginMs {
		effStartMs = tokMs[0] - splitLeadMarginMs
	}
	effEndMs := segEndMs
	if segEndMs-tokMs[n-1] > splitTailMarginMs {
		effEndMs = tokMs[n-1] + splitTailMarginMs
	}
	if effEndMs <= effStartMs {
		effStartMs = segStartMs
		effEndMs = segEndMs
	}
	if effEndMs-effStartMs <= maxDurMs {
		return []Segment{{
			StartMs: effStartMs,
			EndMs:   effEndMs,
			Text:    fullText,
		}}
	}

	// Precompute cumulative speech-content counts so left/right speech checks are O(1).
	speechPrefix := make([]int, n+1)
	for i, tok := range res.tokens {
		speechPrefix[i+1] = speechPrefix[i]
		if HasSpeechContent(tok) {
			speechPrefix[i+1]++
		}
	}
	hasSpeechRange := func(lo, hi int) bool {
		return lo < hi && speechPrefix[hi]-speechPrefix[lo] > 0
	}

	var out []Segment
	s := 0
	curStartMs := effStartMs
	minPrefDur := min(maxDurMs/3, int64(1500))
	pauseThreshMs := adaptivePauseThresholdMs(tokMs)

	for s < n {
		remDur := effEndMs - curStartMs
		if remDur <= maxDurMs {
			out = appendSplitSegment(out, curStartMs, effEndMs, effEndMs, res.tokens[s:n])
			break
		}

		cut, pieceEndMs, nextStartMs := chooseTokenSplit(
			res.tokens, tokMs, s, n, curStartMs, effEndMs, maxDurMs, minPrefDur, pauseThreshMs, hasSpeechRange,
		)
		if cut <= s || cut >= n {
			// No word-safe split point remains; emit tail intact to preserve all text.
			out = appendSplitSegment(out, curStartMs, effEndMs, effEndMs, res.tokens[s:n])
			break
		}
		out = appendSplitSegment(out, curStartMs, pieceEndMs, effEndMs, res.tokens[s:cut])
		s = cut
		curStartMs = nextStartMs
		if curStartMs >= effEndMs {
			curStartMs = max(segStartMs, effEndMs-1)
		}
	}

	if len(out) == 0 {
		return []Segment{{
			StartMs: segStartMs,
			EndMs:   segEndMs,
			Text:    fullText,
		}}
	}
	return out
}

func appendSplitSegment(out []Segment, startMs, endMs, boundEndMs int64, tokens []string) []Segment {
	text := CleanText(strings.Join(tokens, ""))
	if !HasSpeechContent(text) {
		return out
	}
	if len(out) > 0 && startMs < out[len(out)-1].EndMs {
		startMs = out[len(out)-1].EndMs
	}
	if endMs > boundEndMs {
		endMs = boundEndMs
	}
	if endMs <= startMs {
		if startMs < boundEndMs {
			endMs = startMs + 1
		} else if startMs > 0 {
			startMs = boundEndMs - 1
			endMs = boundEndMs
		}
	}
	return append(out, Segment{
		StartMs: startMs,
		EndMs:   endMs,
		Text:    text,
	})
}

func hasReliableTokenTimestamps(res decodedResult, cleanFullText string, segDurSecs float64) bool {
	n := len(res.tokens)
	if n < 2 || len(res.timestamps) != n {
		return false
	}
	var prev float32 = -1
	for i, ts := range res.timestamps {
		f := float64(ts)
		if math.IsNaN(f) || math.IsInf(f, 0) || f < -0.05 || f > segDurSecs+0.50 {
			return false
		}
		if i > 0 && ts < prev-0.001 {
			return false
		}
		prev = ts
	}
	if res.timestamps[n-1]-res.timestamps[0] <= 0.05 {
		return false
	}
	return CleanText(strings.Join(res.tokens, "")) == cleanFullText
}

type splitCandidate struct {
	cut         int
	pieceEndMs  int64
	nextStartMs int64
	tier        int // 3=sentence punct, 2=clause punct, 1=pause, 0=word-safe fallback
	gapMs       int64
	durMs       int64
	tailMs      int64
}

func chooseTokenSplit(
	tokens []string,
	tokMs []int64,
	s, n int,
	curStartMs, effEndMs, maxDurMs, minPrefDur, pauseThreshMs int64,
	hasSpeechRange func(lo, hi int) bool,
) (cut int, pieceEndMs int64, nextStartMs int64) {
	remDur := effEndMs - curStartMs
	var valid []splitCandidate
	var firstSafe *splitCandidate

	for c := s + 1; c < n; c++ {
		if !isWordSafeBoundary(tokens, c) {
			continue
		}
		if !hasSpeechRange(s, c) || !hasSpeechRange(c, n) {
			continue
		}
		pEnd, nStart, gap := computeSplitBounds(tokens[c-1], tokMs, c, curStartMs, effEndMs, maxDurMs, pauseThreshMs)
		dur := pEnd - curStartMs
		cand := splitCandidate{
			cut:         c,
			pieceEndMs:  pEnd,
			nextStartMs: nStart,
			tier:        classifyBoundaryTier(tokens[c-1], gap, pauseThreshMs),
			gapMs:       gap,
			durMs:       dur,
			tailMs:      effEndMs - nStart,
		}
		if firstSafe == nil {
			cp := cand
			firstSafe = &cp
		}
		if dur <= maxDurMs {
			valid = append(valid, cand)
		} else if tokMs[c-1]-curStartMs > maxDurMs {
			break
		}
	}

	if len(valid) == 0 {
		if firstSafe != nil {
			return firstSafe.cut, firstSafe.pieceEndMs, firstSafe.nextStartMs
		}
		return 0, 0, 0
	}

	// Helper selecting the best candidate from a filtered list: prefer avoiding
	// tiny orphan tails (< splitOrphanTailMs) when another candidate in the same
	// tier still keeps the remaining tail <= maxDurMs.
	pickLatestBalanced := func(cands []splitCandidate) splitCandidate {
		best := cands[len(cands)-1]
		if best.tailMs < splitOrphanTailMs {
			for i := len(cands) - 2; i >= 0; i-- {
				if cands[i].tailMs >= splitOrphanTailMs && cands[i].tailMs <= maxDurMs {
					return cands[i]
				}
			}
		}
		return best
	}

	// Tier 3 (sentence punctuation) and Tier 2 (clause punctuation), preferring
	// cuts >= minPrefDur first, then any valid cut in the same tier.
	for _, tier := range []int{3, 2} {
		var preferred, fallback []splitCandidate
		for _, cand := range valid {
			if cand.tier != tier {
				continue
			}
			if cand.durMs >= minPrefDur {
				preferred = append(preferred, cand)
			} else {
				fallback = append(fallback, cand)
			}
		}
		if len(preferred) > 0 {
			best := pickLatestBalanced(preferred)
			return best.cut, best.pieceEndMs, best.nextStartMs
		}
		if len(fallback) > 0 {
			best := pickLatestBalanced(fallback)
			return best.cut, best.pieceEndMs, best.nextStartMs
		}
	}

	// Tier 1 (pause gap >= splitPauseThresholdMs): pick largest gap among
	// candidates >= minPrefDur (avoiding tiny orphan tails when possible).
	var pausePref []splitCandidate
	for _, cand := range valid {
		if cand.tier == 1 && cand.durMs >= minPrefDur {
			pausePref = append(pausePref, cand)
		}
	}
	if len(pausePref) > 0 {
		best := pausePref[0]
		for _, cand := range pausePref[1:] {
			if cand.gapMs > best.gapMs || (cand.gapMs == best.gapMs && cand.durMs > best.durMs) {
				best = cand
			}
		}
		return best.cut, best.pieceEndMs, best.nextStartMs
	}

	// Tier 0 fallback: when two pieces suffice (remDur <= 2*maxDurMs), choose a
	// balanced word-safe boundary near remDur/2 so unpunctuated speech (e.g. Yue)
	// avoids lopsided 7.9s + 0.3s splits; otherwise take the latest valid cut.
	if remDur <= 2*maxDurMs {
		target := remDur / 2
		var best splitCandidate
		found := false
		bestDist := int64(math.MaxInt64)
		for _, cand := range valid {
			if cand.tailMs > maxDurMs {
				continue
			}
			dist := cand.durMs - target
			if dist < 0 {
				dist = -dist
			}
			if !found || dist < bestDist {
				best = cand
				bestDist = dist
				found = true
			}
		}
		if found {
			return best.cut, best.pieceEndMs, best.nextStartMs
		}
	}

	best := pickLatestBalanced(valid)
	return best.cut, best.pieceEndMs, best.nextStartMs
}

func computeSplitBounds(prevTok string, tokMs []int64, cut int, curStartMs, effEndMs, maxDurMs, pauseThreshMs int64) (pieceEndMs, nextStartMs, gapMs int64) {
	prevMs := tokMs[cut-1]
	nextMs := tokMs[cut]
	gapMs = max(int64(0), nextMs-prevMs)

	isPunct := classifyBoundaryTier(prevTok, 0, pauseThreshMs) >= 2
	if gapMs > splitPauseTrimMs && (gapMs >= pauseThreshMs || isPunct || nextMs-curStartMs > maxDurMs) {
		pieceEndMs = min(nextMs, prevMs+splitPauseTrimMs)
	} else {
		pieceEndMs = nextMs
	}
	if pieceEndMs <= curStartMs {
		pieceEndMs = curStartMs + 1
	}
	maxInternalEnd := effEndMs
	if effEndMs-curStartMs >= 2 {
		maxInternalEnd = effEndMs - 1
	}
	if pieceEndMs > maxInternalEnd {
		pieceEndMs = maxInternalEnd
	}

	nextStartMs = max(pieceEndMs, nextMs)
	if nextStartMs > maxInternalEnd {
		nextStartMs = maxInternalEnd
	}
	return pieceEndMs, nextStartMs, gapMs
}

func isWordSafeBoundary(tokens []string, cut int) bool {
	if cut <= 0 || cut >= len(tokens) {
		return false
	}
	prev := tokens[cut-1]
	next := tokens[cut]
	if prev == "" || next == "" {
		return true
	}
	lastR, _ := utf8.DecodeLastRuneInString(prev)
	firstR, _ := utf8.DecodeRuneInString(next)

	// Explicit whitespace between tokens always denotes a word boundary.
	if unicode.IsSpace(lastR) || unicode.IsSpace(firstR) {
		return true
	}
	// Never split inside numeric decimals or thousands separators (3.14, 1,000).
	if (lastR == '.' || lastR == ',') && isASCIIDigit(firstR) {
		return false
	}
	if isASCIIDigit(lastR) && (firstR == '.' || firstR == ',') && cut+1 < len(tokens) {
		if nn, _ := utf8.DecodeRuneInString(tokens[cut+1]); isASCIIDigit(nn) {
			return false
		}
	}
	// Never split contractions or hyphenated words (don't, co-op).
	if firstR == '\'' || firstR == '’' || firstR == '-' {
		return false
	}
	if (lastR == '\'' || lastR == '’' || lastR == '-') && isLatinOrDigit(firstR) {
		return false
	}
	// Keep opening quotes/brackets attached to the following word and
	// closing/trailing punctuation attached to the preceding word.
	if isOpeningPunct(lastR) {
		return false
	}
	if unicode.IsPunct(firstR) && !isOpeningPunct(firstR) {
		return false
	}
	// Never split inside a Latin/alphanumeric BPE subword sequence.
	if isLatinOrDigit(lastR) && isLatinOrDigit(firstR) {
		return false
	}
	return true
}

func adaptivePauseThresholdMs(tokMs []int64) int64 {
	if len(tokMs) < 3 {
		return splitMinPauseMs
	}
	steps := make([]int64, 0, len(tokMs)-1)
	for i := 1; i < len(tokMs); i++ {
		if d := tokMs[i] - tokMs[i-1]; d > 0 {
			steps = append(steps, d)
		}
	}
	if len(steps) == 0 {
		return splitMinPauseMs
	}
	// Insertion sort on small token slice avoids extra imports and allocations.
	for i := 1; i < len(steps); i++ {
		v := steps[i]
		j := i - 1
		for j >= 0 && steps[j] > v {
			steps[j+1] = steps[j]
			j--
		}
		steps[j+1] = v
	}
	median := steps[len(steps)/2]
	return max(int64(splitMinPauseMs), median+splitPauseMarginMs)
}

func classifyBoundaryTier(prevTok string, gapMs, pauseThreshMs int64) int {
	trimmed := strings.TrimRightFunc(prevTok, unicode.IsSpace)
	if trimmed != "" {
		lastR, _ := utf8.DecodeLastRuneInString(trimmed)
		switch lastR {
		case '。', '！', '？', '.', '!', '?', '；', ';', '…':
			return 3
		case '，', ',', '、', '：', ':', '—':
			return 2
		}
	}
	if gapMs >= pauseThreshMs {
		return 1
	}
	return 0
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func isLatinOrDigit(r rune) bool {
	return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r)
}

func isOpeningPunct(r rune) bool {
	switch r {
	case '(', '[', '{', '“', '‘', '（', '《', '「', '『', '【', '〈', '〔':
		return true
	default:
		return false
	}
}
