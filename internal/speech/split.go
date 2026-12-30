package speech

import (
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"radio-desktop/internal/model"
)

const (
	maxResultTokens           = 16384
	splitMinPauseMs           = 450
	splitPauseMarginMs        = 250
	splitPauseTrimMs          = 250
	splitLeadMarginMs         = 150
	splitTailMarginMs         = 500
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

func splitSegmentByTimestamps(segStartMs, segEndMs, maxDurMs int64, res decodedResult) []Segment {
	fullText := CleanText(res.text)
	if !HasSpeechContent(fullText) || segEndMs <= segStartMs {
		return nil
	}
	reliableTS := hasReliableTokenTimestamps(res, fullText, float64(segEndMs-segStartMs)/1000.0)
	var tokMs []int64
	if reliableTS {
		tokMs = make([]int64, len(res.tokens))
		for i, ts := range res.timestamps {
			ms := min(segEndMs, max(segStartMs, absTokenMs(segStartMs, ts)))
			if i > 0 {
				ms = max(ms, tokMs[i-1])
			}
			tokMs[i] = ms
		}
	}
	intact := func(s, e int64) []Segment {
		var words model.CueWords
		if reliableTS {
			words = buildWordTimings(s, e, fullText, res.tokens, tokMs)
		}
		return []Segment{{s, e, fullText, words}}
	}
	if maxDurMs <= 0 || segEndMs-segStartMs <= maxDurMs || !reliableTS {
		return intact(segStartMs, segEndMs)
	}

	n := len(res.tokens)
	speechPrefix, prevSpeechMs := make([]int, n+1), make([]int64, n+1)
	firstSpeech, lastSpeech := -1, -1
	for i, tok := range res.tokens {
		speechPrefix[i+1], prevSpeechMs[i+1] = speechPrefix[i], prevSpeechMs[i]
		if HasSpeechContent(tok) {
			speechPrefix[i+1]++
			prevSpeechMs[i+1] = tokMs[i]
			if firstSpeech < 0 {
				firstSpeech = i
			}
			lastSpeech = i
		}
	}
	if firstSpeech < 0 {
		return nil
	}

	effStartMs, effEndMs := max(segStartMs, tokMs[firstSpeech]-splitLeadMarginMs), min(segEndMs, tokMs[lastSpeech]+splitTailMarginMs)
	if effEndMs <= effStartMs {
		effStartMs, effEndMs = segStartMs, segEndMs
	}
	if effEndMs-effStartMs <= maxDurMs {
		return intact(effStartMs, effEndMs)
	}

	type cutPoint struct {
		tok, tier                 int
		startMs, gapMs, effPrevMs int64
	}
	cuts := make([]cutPoint, 1, n+1)
	cuts[0] = cutPoint{startMs: effStartMs}
	for c := 1; c < n; c++ {
		if isWordSafeBoundary(res.tokens, c) && speechPrefix[c] > 0 && speechPrefix[n]-speechPrefix[c] > 0 {
			cuts = append(cuts, cutPoint{tok: c})
		}
	}
	cuts = append(cuts, cutPoint{tok: n, startMs: effEndMs})
	m := len(cuts) - 1
	if m <= 1 {
		return intact(effStartMs, effEndMs)
	}

	pauseThreshMs := adaptivePauseThresholdMs(tokMs)
	for k := 1; k < m; k++ {
		c := cuts[k].tok
		start := min(max(effStartMs, effEndMs-1), max(effStartMs, tokMs[c]))
		effPrev := tokMs[c-1]
		if speechPrefix[c] == speechPrefix[c-1] && effPrev-prevSpeechMs[c] > splitTailMarginMs {
			effPrev = prevSpeechMs[c] + splitTailMarginMs
		}
		effPrev = min(effPrev, start)
		gap := max(int64(0), start-effPrev)
		cuts[k] = cutPoint{c, classifyBoundaryTier(res.tokens[c-1], gap, pauseThreshMs), start, gap, effPrev}
	}

	totalDur := effEndMs - effStartMs
	idealDur := totalDur / max(int64(1), (totalDur+maxDurMs-1)/maxDurMs)
	minGoodDur := min(maxDurMs/3, int64(1200))

	const infCost = int64(math.MaxInt64 / 4)
	dp, nextEnd, nextCut := make([]int64, m+1), make([]int64, m+1), make([]int, m+1)
	for i := range m {
		dp[i], nextCut[i] = infCost, -1
	}

	for i := m - 1; i >= 0; i-- {
		pStart, hadPositive := cuts[i].startMs, false
		for j := i + 1; j <= m; j++ {
			cj := cuts[j]
			if (j < m && cj.startMs <= pStart) || speechPrefix[cj.tok]-speechPrefix[cuts[i].tok] <= 0 {
				continue
			}
			firstReachable := !hadPositive
			hadPositive = true
			pEnd := effEndMs
			if j < m {
				pEnd = cj.startMs
				if cj.gapMs > splitPauseTrimMs && (cj.gapMs >= pauseThreshMs || cj.tier >= 2 || cj.startMs-pStart > maxDurMs) {
					pEnd = min(cj.startMs, cj.effPrevMs+splitPauseTrimMs)
				}
				if pEnd <= pStart {
					pEnd = min(cj.startMs, pStart+1)
				}
			}
			dur := pEnd - pStart
			if dur > maxDurMs && !firstReachable {
				if j < m && cj.effPrevMs-pStart > maxDurMs {
					break
				}
				continue
			}
			if dp[j] >= infCost {
				continue
			}
			cost := int64(splitCostBaseCue)
			if j < m {
				switch cj.tier {
				case 3:
					cost += splitCostTierSentence
				case 2:
					cost += splitCostTierClause
				case 1:
					cost += max(int64(splitCostTierPauseMin), int64(splitCostTierPauseMax)-(cj.gapMs-pauseThreshMs)/4)
				default:
					cost += splitCostTierWordSafe
				}
			}
			if dur > maxDurMs {
				cost += int64(splitCostOverLimitBase) + (dur-maxDurMs)*splitCostOverLimitPerMs
			} else if dur < minGoodDur && minGoodDur > 0 {
				sf := float64(minGoodDur-dur) / float64(minGoodDur)
				cost += int64(splitCostShortBase) + int64(float64(splitCostShortQuadScale)*sf*sf)
			}
			diff := float64(dur-idealDur) / float64(maxDurMs)
			if cand := cost + int64(float64(splitCostBalanceQuadScale)*diff*diff) + dp[j]; cand < dp[i] {
				dp[i], nextCut[i], nextEnd[i] = cand, j, pEnd
			}
		}
	}
	if nextCut[0] < 0 {
		return intact(effStartMs, effEndMs)
	}

	var out []Segment
	for i := 0; i < m; {
		j := nextCut[i]
		if j <= i || j > m {
			out = appendSplitSegment(out, cuts[i].startMs, effEndMs, effEndMs, res.tokens[cuts[i].tok:n], tokMs[cuts[i].tok:n])
			break
		}
		out = appendSplitSegment(out, cuts[i].startMs, nextEnd[i], effEndMs, res.tokens[cuts[i].tok:cuts[j].tok], tokMs[cuts[i].tok:cuts[j].tok])
		i = j
	}
	if len(out) == 0 {
		return intact(segStartMs, segEndMs)
	}
	return out
}

func appendSplitSegment(out []Segment, startMs, endMs, boundEndMs int64, tokens []string, tokAbsMs []int64) []Segment {
	text := CleanText(strings.Join(tokens, ""))
	if !HasSpeechContent(text) {
		return out
	}
	if len(out) > 0 {
		startMs = max(startMs, out[len(out)-1].EndMs)
	}
	endMs = min(endMs, boundEndMs)
	if endMs <= startMs {
		if startMs < boundEndMs {
			endMs = startMs + 1
		} else if startMs > 0 {
			startMs, endMs = boundEndMs-1, boundEndMs
		}
	}
	return append(out, Segment{startMs, endMs, text, buildWordTimings(startMs, endMs, text, tokens, tokAbsMs)})
}

func buildWordTimings(segStartMs, segEndMs int64, text string, tokens []string, tokAbsMs []int64) model.CueWords {
	n, durMs := len(tokens), segEndMs-segStartMs
	if durMs <= 0 || n < 2 || len(tokAbsMs) != n || text == "" {
		return nil
	}
	type tokGroup struct{ start, end int }
	merged := make([]tokGroup, 0, n)
	pendingStart := -1
	for gStart := 0; gStart < n; {
		gEnd := gStart + 1
		for gEnd < n && !isWordSafeBoundary(tokens, gEnd) {
			gEnd++
		}
		hasSpeech := false
		for k := gStart; k < gEnd; k++ {
			if HasSpeechContent(tokens[k]) {
				hasSpeech = true
				break
			}
		}
		if hasSpeech {
			if pendingStart >= 0 {
				gStart, pendingStart = pendingStart, -1
			}
			merged = append(merged, tokGroup{gStart, gEnd})
		} else if len(merged) > 0 {
			merged[len(merged)-1].end = gEnd
		} else if pendingStart < 0 {
			pendingStart = gStart
		}
		gStart = gEnd
	}
	if len(merged) < 2 {
		return nil
	}

	var cleaned strings.Builder
	cleaned.Grow(len(text))
	lastSpace := true
	var utf16Pos, prevRel, prevEnd uint32
	maxRel := uint32(min(durMs, int64(math.MaxUint32)))
	rawWords := make([]uint32, 0, len(merged)*2)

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
		relU := max(prevRel, uint32(min(max(int64(0), min(durMs, unitAbsMs-segStartMs)), int64(maxRel))))
		prevRel = relU
		rawWords = append(rawWords, relU, utf16Pos)
	}

	reconstructed, trimmedLen := cleaned.String(), utf16Pos
	if strings.HasSuffix(reconstructed, " ") {
		reconstructed = reconstructed[:len(reconstructed)-1]
		if trimmedLen > 0 {
			trimmedLen--
		}
	}
	if reconstructed != text || trimmedLen == 0 {
		return nil
	}
	out := rawWords[:0]
	for i := 0; i < len(rawWords); i += 2 {
		if end := min(rawWords[i+1], trimmedLen); end > prevEnd {
			prevEnd = end
			out = append(out, rawWords[i], end)
		}
	}
	return model.SanitizeCueWords(text, durMs, out)
}

func hasReliableTokenTimestamps(res decodedResult, cleanFullText string, segDurSecs float64) bool {
	n := len(res.tokens)
	if n < 2 || len(res.timestamps) != n {
		return false
	}
	var prev float32 = -1
	for i, ts := range res.timestamps {
		f := float64(ts)
		if math.IsNaN(f) || math.IsInf(f, 0) || f < -0.05 || f > segDurSecs+0.50 || (i > 0 && ts < prev-0.001) {
			return false
		}
		prev = ts
	}
	return res.timestamps[n-1]-res.timestamps[0] > 0.05 && CleanText(strings.Join(res.tokens, "")) == cleanFullText
}

func isWordSafeBoundary(tokens []string, cut int) bool {
	if cut <= 0 || cut >= len(tokens) {
		return false
	}
	prev, next := tokens[cut-1], tokens[cut]
	if prev == "" || next == "" {
		return true
	}
	lastR, _ := utf8.DecodeLastRuneInString(prev)
	firstR, _ := utf8.DecodeRuneInString(next)
	if unicode.IsSpace(lastR) || unicode.IsSpace(firstR) {
		return true
	}
	if (lastR == '.' || lastR == ',') && firstR >= '0' && firstR <= '9' {
		return false
	}
	if lastR >= '0' && lastR <= '9' && (firstR == '.' || firstR == ',') && cut+1 < len(tokens) {
		if nn, _ := utf8.DecodeRuneInString(tokens[cut+1]); nn >= '0' && nn <= '9' {
			return false
		}
	}
	if firstR == '\'' || firstR == '’' || firstR == '-' || ((lastR == '\'' || lastR == '’' || lastR == '-') && isLatinOrDigit(firstR)) {
		return false
	}
	if isOpeningPunct(lastR) || (unicode.IsPunct(firstR) && !isOpeningPunct(firstR)) {
		return false
	}
	return !(isLatinOrDigit(lastR) && isLatinOrDigit(firstR))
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
	slices.Sort(steps)
	return max(int64(splitMinPauseMs), steps[len(steps)/2]+splitPauseMarginMs)
}

func classifyBoundaryTier(prevTok string, gapMs, pauseThreshMs int64) int {
	if trimmed := strings.TrimRightFunc(prevTok, unicode.IsSpace); trimmed != "" {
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

func isLatinOrDigit(r rune) bool { return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r) }
func isOpeningPunct(r rune) bool { return strings.ContainsRune("([{“‘（《「『【〈〔", r) }
