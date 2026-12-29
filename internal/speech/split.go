package speech

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"radio-desktop/internal/model"
)

const (
	// maxResultTokens caps C-API token slices read from sherpa-onnx results.
	maxResultTokens = 16384

	splitMinPauseMs    = 450
	splitPauseMarginMs = 250
	splitPauseTrimMs   = 250
	splitLeadMarginMs  = 150
	splitTailMarginMs  = 500

	// DP scoring constants (integer weights for deterministic tie-breaking).
	splitCostBaseCue          = 1000
	splitCostTierSentence     = 0
	splitCostTierClause       = 350
	splitCostTierPauseMax     = 800
	splitCostTierPauseMin     = 450
	splitCostTierWordSafe     = 2200
	splitCostShortBase        = 1500
	splitCostShortQuadScale   = 8000
	splitCostBalanceQuadScale = 300
	splitCostOverLimitBase    = 1_000_000
	splitCostOverLimitPerMs   = 100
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
// intact utterance as a single Segment without modifying text or timing bounds.
// Reliable per-token timestamps also attach compact word/character highlight
// timings (Words) to both unsplit short segments and split segments.
func splitSegmentByTimestamps(segStartMs, segEndMs, maxDurMs int64, res decodedResult) []Segment {
	fullText := CleanText(res.text)
	if !HasSpeechContent(fullText) || segEndMs <= segStartMs {
		return nil
	}

	segDurSecs := float64(segEndMs-segStartMs) / 1000.0
	reliableTS := hasReliableTokenTimestamps(res, fullText, segDurSecs)
	var tokMs []int64
	if reliableTS {
		n := len(res.tokens)
		tokMs = make([]int64, n)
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
	}

	intactSegment := func(startMs, endMs int64) []Segment {
		var words model.CueWords
		if reliableTS {
			words = buildWordTimings(startMs, endMs, fullText, res.tokens, tokMs)
		}
		return []Segment{{
			StartMs: startMs,
			EndMs:   endMs,
			Text:    fullText,
			Words:   words,
		}}
	}

	if maxDurMs <= 0 || segEndMs-segStartMs <= maxDurMs || !reliableTS {
		return intactSegment(segStartMs, segEndMs)
	}

	n := len(res.tokens)

	hasSpeech := make([]bool, n)
	speechPrefix := make([]int, n+1)
	// prevSpeechMs[k] holds the timestamp of the last speech-content token in [0, k).
	prevSpeechMs := make([]int64, n+1)
	firstSpeechIdx := -1
	lastSpeechIdx := -1
	for i, tok := range res.tokens {
		speechPrefix[i+1] = speechPrefix[i]
		prevSpeechMs[i+1] = prevSpeechMs[i]
		if HasSpeechContent(tok) {
			hasSpeech[i] = true
			speechPrefix[i+1]++
			prevSpeechMs[i+1] = tokMs[i]
			if firstSpeechIdx < 0 {
				firstSpeechIdx = i
			}
			lastSpeechIdx = i
		}
	}
	if firstSpeechIdx < 0 || lastSpeechIdx < 0 {
		return nil
	}

	// Tighten excessive leading/trailing silence and drifted boundary punctuation
	// using the first and last speech-content token timestamps while preserving
	// all punctuation text intact.
	effStartMs := segStartMs
	if tokMs[firstSpeechIdx]-segStartMs > splitLeadMarginMs {
		effStartMs = tokMs[firstSpeechIdx] - splitLeadMarginMs
	}
	effEndMs := segEndMs
	if segEndMs-tokMs[lastSpeechIdx] > splitTailMarginMs {
		effEndMs = tokMs[lastSpeechIdx] + splitTailMarginMs
	}
	if effEndMs <= effStartMs {
		effStartMs = segStartMs
		effEndMs = segEndMs
	}
	if effEndMs-effStartMs <= maxDurMs {
		return intactSegment(effStartMs, effEndMs)
	}

	hasSpeechRange := func(lo, hi int) bool {
		return lo < hi && speechPrefix[hi]-speechPrefix[lo] > 0
	}

	// Collect all word-safe boundary indices in [0, n].
	cuts := make([]int, 0, n+1)
	cuts = append(cuts, 0)
	for c := 1; c < n; c++ {
		if !isWordSafeBoundary(res.tokens, c) {
			continue
		}
		if !hasSpeechRange(0, c) || !hasSpeechRange(c, n) {
			continue
		}
		cuts = append(cuts, c)
	}
	cuts = append(cuts, n)

	m := len(cuts) - 1
	if m <= 1 {
		return intactSegment(effStartMs, effEndMs)
	}

	pauseThreshMs := adaptivePauseThresholdMs(tokMs)

	// Precompute monotonic boundary start times and metadata.
	// Every internal cut k in (0, m) has bStartMs[k] <= effEndMs-1 so a final
	// piece ending at effEndMs always has positive duration.
	bStartMs := make([]int64, m+1)
	bStartMs[0] = effStartMs
	bStartMs[m] = effEndMs
	bTier := make([]int, m+1)
	bGapMs := make([]int64, m+1)
	bEffPrevMs := make([]int64, m+1)

	for k := 1; k < m; k++ {
		c := cuts[k]
		start := tokMs[c]
		if start < effStartMs {
			start = effStartMs
		}
		if start >= effEndMs {
			start = max(effStartMs, effEndMs-1)
		}
		bStartMs[k] = start

		// Guard against drifted internal punctuation tokens that land far into
		// trailing silence after the preceding word ended.
		effPrev := tokMs[c-1]
		if !hasSpeech[c-1] && effPrev-prevSpeechMs[c] > splitTailMarginMs {
			effPrev = prevSpeechMs[c] + splitTailMarginMs
		}
		if effPrev > start {
			effPrev = start
		}
		bEffPrevMs[k] = effPrev
		gap := max(int64(0), start-effPrev)
		bGapMs[k] = gap
		bTier[k] = classifyBoundaryTier(res.tokens[c-1], gap, pauseThreshMs)
	}

	pieceEndFor := func(i, j int) int64 {
		pStart := bStartMs[i]
		if j == m {
			return effEndMs
		}
		nextMs := bStartMs[j]
		effPrev := bEffPrevMs[j]
		gap := bGapMs[j]
		pEnd := nextMs
		isPunct := bTier[j] >= 2
		if gap > splitPauseTrimMs && (gap >= pauseThreshMs || isPunct || nextMs-pStart > maxDurMs) {
			pEnd = min(nextMs, effPrev+splitPauseTrimMs)
		}
		if pEnd <= pStart {
			pEnd = min(nextMs, pStart+1)
		}
		return pEnd
	}

	totalDur := effEndMs - effStartMs
	minCues := (totalDur + maxDurMs - 1) / maxDurMs
	if minCues < 1 {
		minCues = 1
	}
	idealDur := totalDur / minCues
	minGoodDur := min(maxDurMs/3, int64(1200))

	boundaryCost := func(k int) int64 {
		if k == m {
			return 0
		}
		switch bTier[k] {
		case 3:
			return splitCostTierSentence
		case 2:
			return splitCostTierClause
		case 1:
			bonus := (bGapMs[k] - pauseThreshMs) / 4
			return max(int64(splitCostTierPauseMin), int64(splitCostTierPauseMax)-bonus)
		default:
			return splitCostTierWordSafe
		}
	}

	transitionCost := func(i, j int, dur int64) int64 {
		cost := int64(splitCostBaseCue) + boundaryCost(j)
		if dur > maxDurMs {
			cost += int64(splitCostOverLimitBase) + (dur-maxDurMs)*splitCostOverLimitPerMs
		} else if dur < minGoodDur && minGoodDur > 0 {
			shortFrac := float64(minGoodDur-dur) / float64(minGoodDur)
			cost += int64(splitCostShortBase) + int64(float64(splitCostShortQuadScale)*shortFrac*shortFrac)
		}
		diff := float64(dur-idealDur) / float64(maxDurMs)
		cost += int64(float64(splitCostBalanceQuadScale) * diff * diff)
		return cost
	}

	const infCost = int64(math.MaxInt64 / 4)
	dp := make([]int64, m+1)
	nextCut := make([]int, m+1)
	nextEnd := make([]int64, m+1)
	for i := range m {
		dp[i] = infCost
		nextCut[i] = -1
	}
	dp[m] = 0

	for i := m - 1; i >= 0; i-- {
		pStart := bStartMs[i]
		hadPositiveSpan := false
		for j := i + 1; j <= m; j++ {
			if j < m && bStartMs[j] <= pStart {
				// Avoid zero-duration cues between co-timed boundaries; merging
				// forward costs zero additional time.
				continue
			}
			if !hasSpeechRange(cuts[i], cuts[j]) {
				continue
			}
			firstReachable := !hadPositiveSpan
			hadPositiveSpan = true
			pEnd := pieceEndFor(i, j)
			dur := pEnd - pStart
			if dur > maxDurMs && !firstReachable {
				// Allow over-limit cues only for the minimal indivisible atomic
				// word/number unit so content is never truncated or broken.
				if j < m && bEffPrevMs[j]-pStart > maxDurMs {
					break
				}
				continue
			}
			if dp[j] >= infCost {
				continue
			}
			candCost := transitionCost(i, j, dur) + dp[j]
			if candCost < dp[i] {
				dp[i] = candCost
				nextCut[i] = j
				nextEnd[i] = pEnd
			}
		}
	}

	if nextCut[0] < 0 {
		return intactSegment(effStartMs, effEndMs)
	}

	var out []Segment
	for i := 0; i < m; {
		j := nextCut[i]
		if j <= i || j > m {
			out = appendSplitSegment(out, bStartMs[i], effEndMs, effEndMs, res.tokens[cuts[i]:n], tokMs[cuts[i]:n])
			break
		}
		out = appendSplitSegment(out, bStartMs[i], nextEnd[i], effEndMs, res.tokens[cuts[i]:cuts[j]], tokMs[cuts[i]:cuts[j]])
		i = j
	}

	if len(out) == 0 {
		return intactSegment(segStartMs, segEndMs)
	}
	return out
}

func appendSplitSegment(out []Segment, startMs, endMs, boundEndMs int64, tokens []string, tokAbsMs []int64) []Segment {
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
		Words:   buildWordTimings(startMs, endMs, text, tokens, tokAbsMs),
	})
}

// buildWordTimings aggregates reliable per-token timestamps into compact
// [relStartMs, endUTF16, ...] highlight units aligned to the final cleaned text.
// CJK characters remain per-character while Latin words, contractions, numbers,
// and adjacent punctuation stay grouped via isWordSafeBoundary.
// Returns nil whenever timings cannot be mapped cleanly or collapse to < 2 units.
func buildWordTimings(segStartMs, segEndMs int64, text string, tokens []string, tokAbsMs []int64) model.CueWords {
	n := len(tokens)
	durMs := segEndMs - segStartMs
	if durMs <= 0 || n < 2 || len(tokAbsMs) != n || text == "" {
		return nil
	}

	type tokGroup struct {
		start int
		end   int
	}

	// Partition tokens at word-safe boundaries.
	groups := make([]tokGroup, 0, n)
	gStart := 0
	for c := 1; c < n; c++ {
		if isWordSafeBoundary(tokens, c) {
			groups = append(groups, tokGroup{start: gStart, end: c})
			gStart = c
		}
	}
	groups = append(groups, tokGroup{start: gStart, end: n})

	// Merge punctuation/whitespace-only groups into adjacent speech groups so
	// trailing or leading symbols never blink independently.
	merged := make([]tokGroup, 0, len(groups))
	for i := 0; i < len(groups); i++ {
		g := groups[i]
		hasSpeech := false
		for k := g.start; k < g.end; k++ {
			if HasSpeechContent(tokens[k]) {
				hasSpeech = true
				break
			}
		}
		if hasSpeech {
			merged = append(merged, g)
			continue
		}
		if len(merged) > 0 {
			merged[len(merged)-1].end = g.end
		} else if i+1 < len(groups) {
			groups[i+1].start = g.start
		} else {
			return nil
		}
	}
	if len(merged) < 2 {
		return nil
	}

	// Replay CleanText across groups to obtain exact UTF-16 cumulative end indices
	// matching JavaScript String.prototype.slice().
	var cleaned strings.Builder
	cleaned.Grow(len(text))
	lastSpace := true
	var utf16Pos uint32

	type rawUnit struct {
		relMs    uint32
		endUTF16 uint32
	}
	units := make([]rawUnit, 0, len(merged))
	maxRel := uint32(min(durMs, int64(math.MaxUint32)))
	var prevRel uint32

	for _, g := range merged {
		unitAbsMs := tokAbsMs[g.start]
		for k := g.start; k < g.end; k++ {
			if HasSpeechContent(tokens[k]) {
				unitAbsMs = tokAbsMs[k]
				break
			}
		}
		for k := g.start; k < g.end; k++ {
			for _, r := range tokens[k] {
				if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
					if !lastSpace {
						cleaned.WriteByte(' ')
						utf16Pos++
						lastSpace = true
					}
					continue
				}
				if unicode.IsControl(r) {
					continue
				}
				cleaned.WriteRune(r)
				if r >= 0x10000 {
					utf16Pos += 2
				} else {
					utf16Pos++
				}
				lastSpace = false
			}
		}

		rel := unitAbsMs - segStartMs
		if rel < 0 {
			rel = 0
		}
		if rel > durMs {
			rel = durMs
		}
		relU := uint32(min(rel, int64(maxRel)))
		if relU < prevRel {
			relU = prevRel
		}
		prevRel = relU
		units = append(units, rawUnit{relMs: relU, endUTF16: utf16Pos})
	}

	reconstructed := cleaned.String()
	trimmedLen := utf16Pos
	if strings.HasSuffix(reconstructed, " ") {
		reconstructed = reconstructed[:len(reconstructed)-1]
		if trimmedLen > 0 {
			trimmedLen--
		}
	}
	if reconstructed != text || trimmedLen == 0 {
		return nil
	}

	rawWords := make([]uint32, 0, len(units)*2)
	var prevEnd uint32
	for _, u := range units {
		end := min(u.endUTF16, trimmedLen)
		if end <= prevEnd {
			continue
		}
		prevEnd = end
		rawWords = append(rawWords, u.relMs, end)
	}
	return model.SanitizeCueWords(text, durMs, rawWords)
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
