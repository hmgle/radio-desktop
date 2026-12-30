package speech

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"unicode"

	"radio-desktop/internal/media"
)

const (
	framedHeaderSize        = 12
	maxFramedSamples        = nativeSampleRate * 10
	defaultLiveForceSegSecs = 5
	minLiveForceSegSecs     = 3
	maxLiveForceSegSecs     = 6
	defaultLiveOverlapMs    = 600
	minLiveOverlapMs        = 200
	maxLiveOverlapMs        = 1500
	liveForceHoldbackMaxMs  = 300
	liveForceMaxBufSecs     = 12
	livePreRollWindows      = 12
	livePreRollSamples      = livePreRollWindows * nativeVADWindow
)

func LiveForceSegmentSecs(delaySecs, maxSegSecs int) int {
	budget := delaySecs - 3
	if maxSegSecs > 0 && maxSegSecs < budget {
		budget = maxSegSecs
	}
	return min(defaultLiveForceSegSecs, max(minLiveForceSegSecs, budget))
}

func EncodeFramedPCM(startSample16k uint64, samples []float32, dst []byte) []byte {
	need := framedHeaderSize + len(samples)*4
	if cap(dst) < need {
		dst = make([]byte, need)
	} else {
		dst = dst[:need]
	}
	binary.LittleEndian.PutUint64(dst[0:8], startSample16k)
	binary.LittleEndian.PutUint32(dst[8:12], uint32(len(samples)))
	media.Float32sToLEBytes(dst[framedHeaderSize:], samples, false)
	return dst
}

type vadSegment struct {
	start   int64
	samples []float32
}

type liveVAD interface {
	AcceptWaveform([]float32)
	Detected() bool
	PopAll() []vadSegment
	Flush()
	Reset()
}

type liveDecoder interface {
	Decode([]float32) (decodedResult, error)
}

type nativeLiveAdapter struct{ eng *nativeEngine }

func (a *nativeLiveAdapter) AcceptWaveform(frame []float32) {
	if len(frame) > 0 {
		a.eng.api.vadAcceptWaveform(a.eng.vad, &frame[0], int32(len(frame)))
	}
}
func (a *nativeLiveAdapter) Detected() bool {
	return a.eng.api.vadDetected != nil && a.eng.api.vadDetected(a.eng.vad) != 0
}
func (a *nativeLiveAdapter) PopAll() (out []vadSegment) {
	a.eng.popVAD(true, func(start int64, _ int, s []float32) { out = append(out, vadSegment{start, s}) })
	return out
}
func (a *nativeLiveAdapter) Flush()                                    { a.eng.api.vadFlush(a.eng.vad) }
func (a *nativeLiveAdapter) Reset()                                    { a.eng.api.vadReset(a.eng.vad) }
func (a *nativeLiveAdapter) Decode(s []float32) (decodedResult, error) { return a.eng.decodeSamples(s) }

func samplesToMs(s int64) int64               { return s * 1000 / nativeSampleRate }
func absTokenMs(base int64, ts float32) int64 { return base + int64(math.Round(float64(ts)*1000.0)) }

func findTokenAtMs(timestamps []float32, base, targetMs int64) int {
	for i, ts := range timestamps {
		if absTokenMs(base, ts) >= targetMs {
			return i
		}
	}
	return len(timestamps)
}

type liveStreamProcessor struct {
	vad                                        liveVAD
	dec                                        liveDecoder
	emit                                       func(workerEvent) error
	forceSegSamples, overlapSamples            int
	maxSegDurMs, latestSample                  int64
	hasExpected, speechActive                  bool
	expectedSample, vadBaseSample, speechStart int64
	pending, overlapPrefix, speechBuf          []float32
	preRoll                                    *overlapRing
	overlapStart, overlapCutEnd                int64
	speechNewSamples                           int
	committedEndMs, prevAudioEndMs             int64
	lastEmittedText                            string
	pendingTail                                []Segment
	pendingTailEndMs                           int64
}

func newLiveStreamProcessor(vad liveVAD, dec liveDecoder, forceSegSecs, overlapMs, maxSegSecs int, emit func(workerEvent) error) *liveStreamProcessor {
	if forceSegSecs < minLiveForceSegSecs {
		forceSegSecs = defaultLiveForceSegSecs
	}
	forceSegSecs = min(maxLiveForceSegSecs, forceSegSecs)
	if overlapMs < minLiveOverlapMs || overlapMs > maxLiveOverlapMs {
		overlapMs = defaultLiveOverlapMs
	}
	if maxSegSecs < MinSegmentSecs || maxSegSecs > MaxSegmentSecs {
		maxSegSecs = DefaultMaxSegmentSecs
	}
	return &liveStreamProcessor{
		vad: vad, dec: dec, emit: emit,
		forceSegSamples: forceSegSecs * nativeSampleRate,
		overlapSamples:  overlapMs * nativeSampleRate / 1000,
		maxSegDurMs:     int64(maxSegSecs) * 1000,
		preRoll:         newOverlapRing(livePreRollSamples),
	}
}

func (p *liveStreamProcessor) Feed(startSample int64, samples []float32) error {
	if len(samples) == 0 {
		return nil
	}
	p.latestSample = max(p.latestSample, startSample+int64(len(samples)))
	if !p.hasExpected {
		p.hasExpected, p.vadBaseSample, p.expectedSample = true, startSample, startSample
	} else if startSample != p.expectedSample {
		if err := p.flushAndReset(startSample); err != nil {
			return err
		}
		if err := p.emit(workerEvent{Type: "gap"}); err != nil {
			return err
		}
	}
	p.pending = append(p.pending, samples...)
	p.expectedSample = startSample + int64(len(samples))
	limit := len(p.pending) - (len(p.pending) % nativeVADWindow)
	if limit == 0 {
		return nil
	}
	frameStart := p.expectedSample - int64(len(p.pending))
	for pos := 0; pos < limit; pos += nativeVADWindow {
		if err := p.processWindow(frameStart+int64(pos), p.pending[pos:pos+nativeVADWindow]); err != nil {
			return err
		}
	}
	p.pending = p.pending[:copy(p.pending, p.pending[limit:])]
	return nil
}

func (p *liveStreamProcessor) Finish() error {
	if len(p.pending) > 0 {
		frameStart := p.expectedSample - int64(len(p.pending))
		var padded [nativeVADWindow]float32
		copy(padded[:], p.pending)
		p.pending = p.pending[:0]
		if err := p.processWindow(frameStart, padded[:]); err != nil {
			return err
		}
	}
	p.vad.Flush()
	if _, err := p.drainVAD(p.expectedSample); err != nil {
		return err
	}
	if p.speechActive && len(p.speechBuf) > 0 {
		if bufEndMs := samplesToMs(p.speechStart + int64(len(p.speechBuf))); bufEndMs-p.committedEndMs > 250 {
			if _, err := p.decodeRange(p.speechStart, p.speechBuf, p.committedEndMs, 0); err != nil {
				return err
			}
			p.committedEndMs, p.prevAudioEndMs = max(p.committedEndMs, bufEndMs), max(p.prevAudioEndMs, bufEndMs)
		}
	}
	if err := p.flushPendingTail(); err != nil {
		return err
	}
	p.resetSpeech(true)
	return p.emit(workerEvent{Type: "done"})
}

func (p *liveStreamProcessor) flushAndReset(nextStart int64) error {
	p.pending = p.pending[:0]
	p.vad.Flush()
	if _, err := p.drainVAD(p.expectedSample); err != nil {
		return err
	}
	if err := p.flushPendingTail(); err != nil {
		return err
	}
	p.vad.Reset()
	p.resetSpeech(true)
	p.preRoll.reset(nextStart)
	p.vadBaseSample, p.expectedSample, p.lastEmittedText, p.prevAudioEndMs = nextStart, nextStart, "", 0
	p.committedEndMs = max(p.committedEndMs, samplesToMs(nextStart))
	return nil
}

func (p *liveStreamProcessor) flushPendingTail() error {
	if len(p.pendingTail) == 0 {
		return nil
	}
	tail, tailEnd := p.pendingTail, p.pendingTailEndMs
	p.pendingTail, p.pendingTailEndMs = p.pendingTail[:0], 0
	for _, cue := range tail {
		if err := p.emitCue(cue); err != nil {
			return err
		}
	}
	p.committedEndMs = max(p.committedEndMs, tailEnd)
	return nil
}

func (p *liveStreamProcessor) resetSpeech(clearOverlap bool) {
	p.speechActive, p.speechStart, p.speechBuf, p.speechNewSamples = false, 0, p.speechBuf[:0], 0
	if clearOverlap {
		p.overlapPrefix, p.overlapStart, p.overlapCutEnd = p.overlapPrefix[:0], 0, 0
	}
}

func (p *liveStreamProcessor) processWindow(winStart int64, win []float32) error {
	p.vad.AcceptWaveform(win)
	if emitted, err := p.drainVAD(0); err != nil || emitted > 0 {
		if err == nil {
			p.resetSpeech(true)
			p.preRoll.reset(0)
		}
		return err
	}
	if p.vad.Detected() {
		if !p.speechActive {
			p.speechActive = true
			if len(p.overlapPrefix) > 0 && winStart-p.overlapCutEnd <= int64(nativeSampleRate/2) {
				p.speechStart = p.overlapStart
				p.speechBuf = append(p.speechBuf[:0], p.overlapPrefix...)
				if p.preRoll.count > 0 {
					p.speechBuf = p.preRoll.appendFrom(p.speechBuf, max(p.preRoll.startSamp, p.overlapCutEnd))
				}
				p.speechBuf, p.speechNewSamples = append(p.speechBuf, win...), len(win)
			} else {
				if err := p.flushPendingTail(); err != nil {
					return err
				}
				p.speechStart, p.speechBuf = winStart, p.speechBuf[:0]
				if from := max(p.preRoll.startSamp, p.committedEndMs*nativeSampleRate/1000); p.preRoll.contains(from) && from < p.preRoll.endSamp() {
					p.speechStart, p.speechBuf = from, p.preRoll.appendFrom(p.speechBuf, from)
				}
				p.speechBuf = append(p.speechBuf, win...)
				p.speechNewSamples = len(p.speechBuf)
			}
			p.overlapPrefix, p.overlapStart, p.overlapCutEnd = p.overlapPrefix[:0], 0, 0
			p.preRoll.reset(0)
		} else {
			p.speechBuf = append(p.speechBuf, win...)
			p.speechNewSamples += len(win)
		}
		if maxCap := liveForceMaxBufSecs * nativeSampleRate; len(p.speechBuf) > maxCap {
			drop := len(p.speechBuf) - maxCap
			p.speechBuf = p.speechBuf[:copy(p.speechBuf, p.speechBuf[drop:])]
			p.speechStart += int64(drop)
		}
		if p.speechNewSamples >= p.forceSegSamples {
			return p.forceCut(winStart + int64(len(win)))
		}
	} else if p.speechActive {
		p.speechBuf = append(p.speechBuf, win...)
		p.speechNewSamples += len(win)
		if p.speechNewSamples >= p.forceSegSamples+nativeSampleRate {
			return p.forceCut(winStart + int64(len(win)))
		}
	} else {
		if len(p.overlapPrefix) > 0 && winStart-p.overlapCutEnd > int64(nativeSampleRate/2) {
			p.overlapPrefix, p.overlapStart, p.overlapCutEnd = p.overlapPrefix[:0], 0, 0
			if err := p.flushPendingTail(); err != nil {
				return err
			}
		}
		if p.preRoll.count == 0 {
			p.preRoll.reset(winStart)
		}
		p.preRoll.append(win)
	}
	return nil
}

func (p *liveStreamProcessor) forceCut(cutEndSample int64) error {
	if len(p.speechBuf) == 0 {
		return nil
	}
	clipStartMs, cutMs := p.committedEndMs, samplesToMs(cutEndSample)
	holdbackEndMs := cutMs - min(int64(liveForceHoldbackMaxMs), samplesToMs(int64(p.overlapSamples))/2)
	if holdbackEndMs <= clipStartMs+250 {
		holdbackEndMs = 0
	}
	committedMs, err := p.decodeRange(p.speechStart, p.speechBuf, clipStartMs, holdbackEndMs)
	if err != nil {
		return err
	}
	p.committedEndMs, p.prevAudioEndMs = max(p.committedEndMs, committedMs), max(p.prevAudioEndMs, cutMs)

	needSamples := p.overlapSamples
	if p.committedEndMs > 0 && cutMs > p.committedEndMs {
		needSamples = max(needSamples, int((cutMs-p.committedEndMs+300)*nativeSampleRate/1000))
	}
	keep := min(min(needSamples, maxLiveOverlapMs*nativeSampleRate/1000), len(p.speechBuf))
	if keep > 0 {
		p.overlapPrefix = append(p.overlapPrefix[:0], p.speechBuf[len(p.speechBuf)-keep:]...)
		p.overlapStart, p.overlapCutEnd = cutEndSample-int64(keep), cutEndSample
	}
	p.resetSpeech(keep == 0)
	p.preRoll.reset(cutEndSample)
	p.vad.Reset()
	p.vadBaseSample = cutEndSample
	return nil
}

func (p *liveStreamProcessor) drainVAD(maxEndSample int64) (int, error) {
	count := 0
	for _, seg := range p.vad.PopAll() {
		absStart, samples := p.vadBaseSample+seg.start, seg.samples
		if maxEndSample > 0 {
			if absStart >= maxEndSample {
				continue
			}
			samples = samples[:min(int64(len(samples)), maxEndSample-absStart)]
		}
		clipStartMs, segEndMs := p.committedEndMs, samplesToMs(absStart+int64(len(samples)))
		if len(samples) == 0 || segEndMs <= clipStartMs {
			continue
		}
		decodeStart, decodeSamples := absStart, samples
		if count == 0 && p.speechActive && len(p.speechBuf) > 0 && p.speechStart < absStart {
			if prefixLen := int(min(absStart-p.speechStart, int64(len(p.speechBuf)))); prefixLen > 0 {
				combined := make([]float32, prefixLen+len(samples))
				copy(combined, p.speechBuf[:prefixLen])
				copy(combined[prefixLen:], samples)
				decodeStart, decodeSamples = p.speechStart, combined
			}
		} else if len(p.pendingTail) > 0 {
			if err := p.flushPendingTail(); err != nil {
				return count, err
			}
			clipStartMs = p.committedEndMs
		}
		if _, err := p.decodeRange(decodeStart, decodeSamples, clipStartMs, 0); err != nil {
			return count, err
		}
		p.committedEndMs, p.prevAudioEndMs = max(p.committedEndMs, segEndMs), max(p.prevAudioEndMs, segEndMs)
		count++
	}
	return count, nil
}

func (p *liveStreamProcessor) emitCue(cue Segment) error {
	if err := p.emit(workerEvent{
		Type: "segment", StartMs: cue.StartMs, EndMs: cue.EndMs, Text: cue.Text, Words: cue.Words,
		LagMs: max(int64(0), samplesToMs(p.latestSample)-cue.EndMs),
	}); err != nil {
		return err
	}
	p.lastEmittedText = cue.Text
	return nil
}

func (p *liveStreamProcessor) decodeRange(startSample int64, samples []float32, clipStartMs, holdbackEndMs int64) (int64, error) {
	committedMs := clipStartMs
	err := decodeSlices(startSample, samples, p.dec.Decode, p.emit, func(segStartMs, segEndMs int64, isLast bool, res decodedResult) error {
		effectiveClip := max(clipStartMs, segStartMs)
		sliceHoldback := int64(0)
		if isLast && holdbackEndMs > effectiveClip && holdbackEndMs < segEndMs {
			sliceHoldback = holdbackEndMs
		}
		oldTail, oldTailEndMs := append([]Segment(nil), p.pendingTail...), p.pendingTailEndMs
		cues, tail, nextCommitMs := clipAndSplitLiveResultWithHoldback(
			segStartMs, segEndMs, effectiveClip, max(effectiveClip, p.prevAudioEndMs), sliceHoldback, p.maxSegDurMs, p.lastEmittedText, res,
		)
		committedMs = max(committedMs, nextCommitMs)
		if len(tail) > 0 {
			p.pendingTail, p.pendingTailEndMs = append(p.pendingTail[:0], tail...), segEndMs
		} else {
			p.pendingTail, p.pendingTailEndMs = p.pendingTail[:0], 0
		}
		if len(oldTail) > 0 && (len(cues) == 0 || cues[0].StartMs > oldTailEndMs+150) {
			for _, tc := range oldTail {
				if err := p.emitCue(tc); err != nil {
					return err
				}
			}
			committedMs = max(committedMs, oldTailEndMs)
		}
		for _, cue := range cues {
			if err := p.emitCue(cue); err != nil {
				return err
			}
		}
		return nil
	})
	return committedMs, err
}

func clipAndSplitLiveResult(segStartMs, segEndMs, clipStartMs, maxDurMs int64, prevText string, res decodedResult) ([]Segment, bool) {
	cues, _, _ := clipAndSplitLiveResultWithHoldback(segStartMs, segEndMs, clipStartMs, clipStartMs, 0, maxDurMs, prevText, res)
	clean := CleanText(res.text)
	return cues, clipStartMs > segStartMs && segEndMs > segStartMs && HasSpeechContent(clean) &&
		hasReliableTokenTimestamps(res, clean, float64(segEndMs-segStartMs)/1000.0)
}

func clipAndSplitLiveResultWithHoldback(segStartMs, segEndMs, clipStartMs, overlapEndMs, holdbackEndMs, maxDurMs int64, prevText string, res decodedResult) ([]Segment, []Segment, int64) {
	fullText, fallbackCommit := CleanText(res.text), segEndMs
	if holdbackEndMs > 0 {
		fallbackCommit = holdbackEndMs
	}
	if !HasSpeechContent(fullText) || segEndMs <= segStartMs {
		return nil, nil, fallbackCommit
	}
	if !hasReliableTokenTimestamps(res, fullText, float64(segEndMs-segStartMs)/1000.0) {
		if clipStartMs <= segStartMs {
			return splitSegmentByTimestamps(segStartMs, segEndMs, maxDurMs, res), nil, segEndMs
		}
		if deduped := dedupOverlapText(prevText, fullText); HasSpeechContent(deduped) {
			return []Segment{{StartMs: min(clipStartMs, segEndMs-1), EndMs: segEndMs, Text: deduped}}, nil, segEndMs
		}
		return nil, nil, segEndMs
	}

	keepIdx := 0
	if clipStartMs > segStartMs {
		if keepIdx = alignOverlapKeepIdx(res.tokens, res.timestamps, segStartMs, clipStartMs, overlapEndMs, prevText); keepIdx >= len(res.tokens) {
			return nil, nil, fallbackCommit
		}
	}
	tokens, timestamps := res.tokens[keepIdx:], res.timestamps[keepIdx:]

	buildSegments := func(toks []string, tss []float32, minStartMs, endMs int64) []Segment {
		text := CleanText(strings.Join(toks, ""))
		if len(toks) == 0 || !HasSpeechContent(text) {
			return nil
		}
		startMs := max(minStartMs, absTokenMs(segStartMs, tss[0]))
		endMs = min(segEndMs, max(startMs+1, endMs))
		if startMs >= endMs {
			startMs = max(segStartMs, endMs-1)
		}
		shift := float32(float64(startMs-segStartMs) / 1000.0)
		shifted := make([]float32, len(toks))
		for i, ts := range tss {
			shifted[i] = max(float32(0), ts-shift)
		}
		return splitSegmentByTimestamps(startMs, endMs, maxDurMs, decodedResult{text, toks, shifted})
	}

	minHeadStart := max(segStartMs, clipStartMs)
	if holdbackEndMs <= 0 || holdbackEndMs >= segEndMs {
		return buildSegments(tokens, timestamps, minHeadStart, segEndMs), nil, segEndMs
	}

	splitIdx := findTokenAtMs(timestamps, segStartMs, holdbackEndMs)
	if splitIdx < len(tokens) && !HasSpeechContent(CleanText(strings.Join(tokens[splitIdx:], ""))) {
		splitIdx = len(tokens)
	}
	for splitIdx < len(tokens) && splitIdx > 0 && !isWordSafeBoundary(tokens, splitIdx) {
		splitIdx--
	}
	committedMs := holdbackEndMs
	if splitIdx < len(tokens) {
		if heldStartMs := absTokenMs(segStartMs, timestamps[splitIdx]); heldStartMs < holdbackEndMs {
			committedMs = heldStartMs
			if splitIdx > 0 {
				committedMs = min(heldStartMs, max(absTokenMs(segStartMs, timestamps[splitIdx-1])+1, heldStartMs-50))
			}
		}
	}
	committedMs = max(minHeadStart, committedMs)
	headCues := buildSegments(tokens[:splitIdx], timestamps[:splitIdx], minHeadStart, max(minHeadStart+1, committedMs))
	var tailCues []Segment
	if splitIdx < len(tokens) {
		tailCues = buildSegments(tokens[splitIdx:], timestamps[splitIdx:], committedMs, segEndMs)
	}
	return headCues, tailCues, committedMs
}

func alignOverlapKeepIdx(tokens []string, timestamps []float32, segStartMs, clipStartMs, overlapEndMs int64, prevText string) int {
	n, tsKeep := len(tokens), findTokenAtMs(timestamps, segStartMs, clipStartMs)
	for tsKeep < n && tsKeep > 0 && !isWordSafeBoundary(tokens, tsKeep) {
		if tsKeep+1 < n && isWordSafeBoundary(tokens, tsKeep+1) {
			tsKeep++
			break
		}
		tsKeep--
	}
	if prevText == "" {
		return tsKeep
	}
	overlapLimit := findTokenAtMs(timestamps, segStartMs, max(overlapEndMs, clipStartMs)+61)
	if overlapLimit == 0 {
		return tsKeep
	}
	for overlapLimit < n && !isWordSafeBoundary(tokens, overlapLimit) {
		overlapLimit++
	}
	prevRunes, prevStartOK := extractContentRunes(prevText)
	if len(prevRunes) < 2 {
		return tsKeep
	}

	var ovRunes []rune
	tokStart, tokEnd := make([]int, overlapLimit), make([]int, overlapLimit)
	for i := range overlapLimit {
		tokStart[i] = len(ovRunes)
		for _, r := range strings.ToLower(tokens[i]) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				ovRunes = append(ovRunes, r)
			}
		}
		tokEnd[i] = len(ovRunes)
	}

	bestLen, bestStart, bestEnd := 0, n, -1
	for start := range overlapLimit {
		if start > 0 {
			if !isWordSafeBoundary(tokens, start) {
				continue
			}
			if absTokenMs(segStartMs, timestamps[start-1]) >= clipStartMs {
				break
			}
		}
		for end := start + 1; end <= overlapLimit; end++ {
			if end < n && !isWordSafeBoundary(tokens, end) {
				continue
			}
			rStart, matchLen := tokStart[start], tokEnd[end-1]-tokStart[start]
			if matchLen < 2 || matchLen > len(prevRunes) || matchLen < bestLen || (matchLen == bestLen && start >= bestStart) || !prevStartOK[len(prevRunes)-matchLen] {
				continue
			}
			if prevOff := len(prevRunes) - matchLen; slices.Equal(prevRunes[prevOff:], ovRunes[rStart:rStart+matchLen]) {
				bestLen, bestStart, bestEnd = matchLen, start, end
			}
		}
	}
	if bestEnd > 0 {
		for bestEnd < n && !HasSpeechContent(CleanText(tokens[bestEnd])) {
			bestEnd++
		}
		return bestEnd
	}
	return tsKeep
}

func extractContentRunes(s string) (runes []rune, startOK []bool) {
	prevWasLatin := false
	for _, r := range strings.ToLower(CleanText(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			latin := isLatinOrDigit(r)
			runes = append(runes, r)
			startOK = append(startOK, !latin || !prevWasLatin)
			prevWasLatin = latin
		} else {
			prevWasLatin = false
		}
	}
	return runes, startOK
}

func dedupOverlapText(prev, next string) string {
	prev, next = CleanText(prev), CleanText(next)
	if prev == "" || next == "" {
		return next
	}
	pr, nr, origNext := []rune(strings.ToLower(prev)), []rune(strings.ToLower(next)), []rune(next)
	for k := min(40, len(pr), len(nr)); k >= 2; k-- {
		if !slices.Equal(pr[len(pr)-k:], nr[:k]) || (k < len(origNext) && isLatinOrDigit(origNext[k-1]) && isLatinOrDigit(origNext[k])) {
			continue
		}
		return CleanText(strings.TrimLeftFunc(string(origNext[k:]), func(r rune) bool {
			return unicode.IsSpace(r) || r == ',' || r == '，' || r == '、'
		}))
	}
	return next
}

func runNativeLive(eng *nativeEngine, cfg nativeWorkerConfig, stdin io.Reader, emit func(workerEvent) error) error {
	ad := &nativeLiveAdapter{eng}
	proc := newLiveStreamProcessor(ad, ad, cfg.ForceSegmentSecs, cfg.OverlapMs, cfg.MaxSegmentSecs, emit)
	br := bufio.NewReaderSize(stdin, 64*1024)
	var hdr [framedHeaderSize]byte
	var rawBuf []byte
	var samples []float32
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		start, count := binary.LittleEndian.Uint64(hdr[0:8]), binary.LittleEndian.Uint32(hdr[8:12])
		if count == 0 {
			break
		}
		if count > maxFramedSamples {
			return errors.New("oversized live PCM frame")
		}
		byteLen := int(count) * 4
		if cap(rawBuf) < byteLen {
			rawBuf = make([]byte, byteLen)
		}
		if _, err := io.ReadFull(br, rawBuf[:byteLen]); err != nil {
			return err
		}
		var valid bool
		if samples, valid = media.LEBytesToFloat32s(samples, rawBuf[:byteLen]); !valid {
			if err := emit(workerEvent{Type: "gap"}); err != nil {
				return err
			}
			continue
		}
		if err := proc.Feed(int64(start), samples); err != nil {
			return err
		}
	}
	return proc.Finish()
}
