package speech

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"unicode"
	"unsafe"
)

const (
	framedHeaderSize        = 12 // uint64 startSample16k (LE) + uint32 count (LE)
	maxFramedSamples        = nativeSampleRate * 10
	defaultLiveForceSegSecs = 5
	minLiveForceSegSecs     = 3
	maxLiveForceSegSecs     = 6
	defaultLiveOverlapMs    = 600
	minLiveOverlapMs        = 200
	maxLiveOverlapMs        = 1500
	liveForceHoldbackMaxMs  = 300
	liveForceMaxBufSecs     = 12
	livePreRollWindows      = 12 // 12 * 512 = 6144 samples (~384ms) to preserve utterance onset before VAD triggers
	livePreRollSamples      = livePreRollWindows * nativeVADWindow
)

// LiveForceSegmentSecs computes a safe forced-segmentation target in [3, 5]s
// from the configured playback delay and user max segment duration so captions
// always complete well before audio reaches the speaker.
func LiveForceSegmentSecs(delaySecs, maxSegSecs int) int {
	budget := delaySecs - 3
	if maxSegSecs > 0 && maxSegSecs < budget {
		budget = maxSegSecs
	}
	if budget < minLiveForceSegSecs {
		return minLiveForceSegSecs
	}
	if budget > defaultLiveForceSegSecs {
		return defaultLiveForceSegSecs
	}
	return budget
}

// EncodeFramedPCM serializes a 16 kHz mono float32 chunk with its absolute
// sample offset into dst[:0] using the little-endian <QI header format.
func EncodeFramedPCM(startSample16k uint64, samples []float32, dst []byte) []byte {
	need := framedHeaderSize + len(samples)*4
	if cap(dst) < need {
		dst = make([]byte, need)
	} else {
		dst = dst[:need]
	}
	binary.LittleEndian.PutUint64(dst[0:8], startSample16k)
	binary.LittleEndian.PutUint32(dst[8:12], uint32(len(samples)))
	for i, s := range samples {
		binary.LittleEndian.PutUint32(dst[framedHeaderSize+i*4:], math.Float32bits(s))
	}
	return dst
}

type vadSegment struct {
	start   int64
	samples []float32
}

type liveVAD interface {
	AcceptWaveform(frame []float32)
	Detected() bool
	PopAll() []vadSegment
	Flush()
	Reset()
}

type liveDecoder interface {
	Decode(samples []float32) (decodedResult, error)
}

type nativeLiveVAD struct {
	eng *nativeEngine
}

func (v *nativeLiveVAD) AcceptWaveform(frame []float32) {
	if len(frame) == 0 {
		return
	}
	v.eng.api.vadAcceptWaveform(v.eng.vad, &frame[0], int32(len(frame)))
}

func (v *nativeLiveVAD) Detected() bool {
	if v.eng.api.vadDetected == nil {
		return false
	}
	return v.eng.api.vadDetected(v.eng.vad) != 0
}

func (v *nativeLiveVAD) PopAll() []vadSegment {
	var out []vadSegment
	for v.eng.api.vadEmpty(v.eng.vad) == 0 {
		seg := v.eng.api.vadFront(v.eng.vad)
		if seg == nil {
			v.eng.api.vadPop(v.eng.vad)
			continue
		}
		var samples []float32
		if seg.n > 0 && seg.samples != nil {
			samples = make([]float32, int(seg.n))
			copy(samples, unsafe.Slice(seg.samples, int(seg.n)))
		}
		start := seg.start
		v.eng.api.destroySpeechSegment(seg)
		v.eng.api.vadPop(v.eng.vad)
		if len(samples) > 0 && start >= 0 {
			out = append(out, vadSegment{start: start, samples: samples})
		}
	}
	return out
}

func (v *nativeLiveVAD) Flush() { v.eng.api.vadFlush(v.eng.vad) }
func (v *nativeLiveVAD) Reset() { v.eng.api.vadReset(v.eng.vad) }

type nativeLiveDecoder struct {
	eng *nativeEngine
}

func (d *nativeLiveDecoder) Decode(samples []float32) (decodedResult, error) {
	return d.eng.decodeSamples(samples)
}

// liveStreamProcessor feeds contiguous 16 kHz PCM into Silero VAD and combines
// natural pause-based utterances with bounded forced segmentation during
// continuous uninterrupted speech. Forced cuts retain a short overlap context
// and trim duplicate heads using per-token timestamps when reliable (or rune
// suffix/prefix overlap as fallback for timestamp-less models).
type liveStreamProcessor struct {
	vad              liveVAD
	dec              liveDecoder
	emit             func(workerEvent) error
	forceSegSamples  int
	overlapSamples   int
	maxSegDurMs      int64
	latestSample     int64
	hasExpected      bool
	expectedSample   int64
	vadBaseSample    int64
	pending          []float32
	preRollStart     int64
	preRoll          []float32
	overlapPrefix    []float32
	overlapStart     int64
	overlapCutEnd    int64
	speechActive     bool
	speechStart      int64
	speechBuf        []float32
	speechNewSamples int
	committedEndMs   int64
	prevAudioEndMs   int64
	lastEmittedText  string
	pendingTail      []Segment
	pendingTailEndMs int64
}

func newLiveStreamProcessor(
	vad liveVAD,
	dec liveDecoder,
	forceSegSecs int,
	overlapMs int,
	maxSegSecs int,
	emit func(workerEvent) error,
) *liveStreamProcessor {
	if forceSegSecs < minLiveForceSegSecs {
		forceSegSecs = defaultLiveForceSegSecs
	}
	if forceSegSecs > maxLiveForceSegSecs {
		forceSegSecs = maxLiveForceSegSecs
	}
	if overlapMs < minLiveOverlapMs || overlapMs > maxLiveOverlapMs {
		overlapMs = defaultLiveOverlapMs
	}
	if maxSegSecs < MinSegmentSecs || maxSegSecs > MaxSegmentSecs {
		maxSegSecs = DefaultMaxSegmentSecs
	}
	return &liveStreamProcessor{
		vad:             vad,
		dec:             dec,
		emit:            emit,
		forceSegSamples: forceSegSecs * nativeSampleRate,
		overlapSamples:  overlapMs * nativeSampleRate / 1000,
		maxSegDurMs:     int64(maxSegSecs) * 1000,
	}
}

func (p *liveStreamProcessor) Feed(startSample int64, samples []float32) error {
	if len(samples) == 0 {
		return nil
	}
	endSample := startSample + int64(len(samples))
	if endSample > p.latestSample {
		p.latestSample = endSample
	}
	if !p.hasExpected {
		p.hasExpected = true
		p.vadBaseSample = startSample
		p.expectedSample = startSample
	} else if startSample != p.expectedSample {
		// Never stitch across a discontinuity: flush prior speech, reset VAD
		// and active speech buffer, and re-anchor to the exact new offset.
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
		win := p.pending[pos : pos+nativeVADWindow]
		winStart := frameStart + int64(pos)
		if err := p.processWindow(winStart, win); err != nil {
			return err
		}
	}
	rem := len(p.pending) - limit
	if rem > 0 {
		copy(p.pending[:rem], p.pending[limit:])
	}
	p.pending = p.pending[:rem]
	return nil
}

func (p *liveStreamProcessor) Finish() error {
	if len(p.pending) > 0 {
		frameStart := p.expectedSample - int64(len(p.pending))
		padded := make([]float32, nativeVADWindow)
		copy(padded, p.pending)
		p.pending = p.pending[:0]
		if err := p.processWindow(frameStart, padded); err != nil {
			return err
		}
	}
	p.vad.Flush()
	if err := p.drainVAD(p.expectedSample); err != nil {
		return err
	}
	// If forced segmentation held trailing speech not emitted by VAD, decode
	// only when speechBuf extends meaningfully past what VAD Flush already
	// committed (avoiding double-decoding the same final utterance).
	if p.speechActive && len(p.speechBuf) > 0 {
		bufEndMs := (p.speechStart + int64(len(p.speechBuf))) * 1000 / nativeSampleRate
		if bufEndMs-p.committedEndMs > 250 {
			if _, err := p.decodeRange(p.speechStart, p.speechBuf, p.committedEndMs, 0); err != nil {
				return err
			}
			if bufEndMs > p.committedEndMs {
				p.committedEndMs = bufEndMs
			}
			if bufEndMs > p.prevAudioEndMs {
				p.prevAudioEndMs = bufEndMs
			}
		}
	}
	if err := p.flushPendingTail(); err != nil {
		return err
	}
	p.resetSpeechBuf()
	p.clearOverlapPrefix()
	return p.emit(workerEvent{Type: "done"})
}

func (p *liveStreamProcessor) flushAndReset(nextStart int64) error {
	p.pending = p.pending[:0]
	p.vad.Flush()
	if err := p.drainVAD(p.expectedSample); err != nil {
		return err
	}
	if err := p.flushPendingTail(); err != nil {
		return err
	}
	p.vad.Reset()
	p.resetSpeechBuf()
	p.clearOverlapPrefix()
	p.preRoll = p.preRoll[:0]
	p.preRollStart = nextStart
	p.vadBaseSample = nextStart
	p.expectedSample = nextStart
	p.lastEmittedText = ""
	p.prevAudioEndMs = 0
	if nextMs := nextStart * 1000 / nativeSampleRate; nextMs > p.committedEndMs {
		p.committedEndMs = nextMs
	}
	return nil
}

func (p *liveStreamProcessor) clearPendingTail() {
	p.pendingTail = p.pendingTail[:0]
	p.pendingTailEndMs = 0
}

func (p *liveStreamProcessor) flushPendingTail() error {
	if len(p.pendingTail) == 0 {
		return nil
	}
	tail := p.pendingTail
	tailEnd := p.pendingTailEndMs
	p.clearPendingTail()
	for _, cue := range tail {
		if err := p.emitCue(cue); err != nil {
			return err
		}
	}
	if tailEnd > p.committedEndMs {
		p.committedEndMs = tailEnd
	}
	return nil
}

func (p *liveStreamProcessor) resetSpeechBuf() {
	p.speechActive = false
	p.speechStart = 0
	p.speechBuf = p.speechBuf[:0]
	p.speechNewSamples = 0
}

func (p *liveStreamProcessor) clearOverlapPrefix() {
	p.overlapPrefix = p.overlapPrefix[:0]
	p.overlapStart = 0
	p.overlapCutEnd = 0
}

func (p *liveStreamProcessor) pushPreRoll(winStart int64, win []float32) {
	if len(p.preRoll) == 0 {
		p.preRollStart = winStart
	}
	p.preRoll = append(p.preRoll, win...)
	if len(p.preRoll) > livePreRollSamples {
		drop := len(p.preRoll) - livePreRollSamples
		copy(p.preRoll, p.preRoll[drop:])
		p.preRoll = p.preRoll[:livePreRollSamples]
		p.preRollStart += int64(drop)
	}
}

func (p *liveStreamProcessor) processWindow(winStart int64, win []float32) error {
	p.vad.AcceptWaveform(win)
	emitted, err := p.drainVADCount(0)
	if err != nil {
		return err
	}
	if emitted > 0 {
		p.resetSpeechBuf()
		p.clearOverlapPrefix()
		p.preRoll = p.preRoll[:0]
		return nil
	}
	if p.vad.Detected() {
		if !p.speechActive {
			p.speechActive = true
			// Attach overlap context ONLY when fresh speech actually resumes
			// immediately after a forced cut (within a short continuity window);
			// silence alone never activates speechBuf or triggers a decode.
			if len(p.overlapPrefix) > 0 && winStart-p.overlapCutEnd <= int64(nativeSampleRate/2) {
				p.speechStart = p.overlapStart
				p.speechBuf = append(p.speechBuf[:0], p.overlapPrefix...)
				// Include any brief windows between overlapCutEnd and winStart from preRoll.
				if len(p.preRoll) > 0 {
					pre := p.preRoll
					start := p.preRollStart
					if start < p.overlapCutEnd {
						trim := int(min(int64(len(pre)), p.overlapCutEnd-start))
						pre = pre[trim:]
					}
					if len(pre) > 0 {
						p.speechBuf = append(p.speechBuf, pre...)
					}
				}
				p.speechBuf = append(p.speechBuf, win...)
				p.speechNewSamples = len(win)
				p.clearOverlapPrefix()
				p.preRoll = p.preRoll[:0]
			} else if len(p.preRoll) > 0 {
				if err := p.flushPendingTail(); err != nil {
					return err
				}
				p.clearOverlapPrefix()
				pre := p.preRoll
				start := p.preRollStart
				minStart := p.committedEndMs * nativeSampleRate / 1000
				if start < minStart {
					trim := int(min(int64(len(pre)), minStart-start))
					pre = pre[trim:]
					start += int64(trim)
				}
				if len(pre) > 0 {
					p.speechStart = start
					p.speechBuf = append(p.speechBuf[:0], pre...)
					p.speechBuf = append(p.speechBuf, win...)
					p.speechNewSamples = len(pre) + len(win)
				} else {
					p.speechStart = winStart
					p.speechBuf = append(p.speechBuf[:0], win...)
					p.speechNewSamples = len(win)
				}
				p.preRoll = p.preRoll[:0]
			} else {
				if err := p.flushPendingTail(); err != nil {
					return err
				}
				p.clearOverlapPrefix()
				p.speechStart = winStart
				p.speechBuf = append(p.speechBuf[:0], win...)
				p.speechNewSamples = len(win)
			}
		} else {
			p.speechBuf = append(p.speechBuf, win...)
			p.speechNewSamples += len(win)
		}
		maxCap := liveForceMaxBufSecs * nativeSampleRate
		if len(p.speechBuf) > maxCap {
			drop := len(p.speechBuf) - maxCap
			copy(p.speechBuf, p.speechBuf[drop:])
			p.speechBuf = p.speechBuf[:maxCap]
			p.speechStart += int64(drop)
		}
		if p.speechNewSamples >= p.forceSegSamples {
			if err := p.forceCut(winStart + int64(len(win))); err != nil {
				return err
			}
		}
	} else if p.speechActive {
		// Keep a short trailing silence tail while waiting for VAD min_silence_duration.
		p.speechBuf = append(p.speechBuf, win...)
		p.speechNewSamples += len(win)
		if p.speechNewSamples >= p.forceSegSamples+nativeSampleRate {
			if err := p.forceCut(winStart + int64(len(win))); err != nil {
				return err
			}
		}
	} else {
		// Discard stale overlap context once silence persists past the continuity window,
		// and emit any held-back right-edge tail from the previous forced cut with zero
		// extra ASR decodes.
		if len(p.overlapPrefix) > 0 && winStart-p.overlapCutEnd > int64(nativeSampleRate/2) {
			p.clearOverlapPrefix()
			if err := p.flushPendingTail(); err != nil {
				return err
			}
		}
		p.pushPreRoll(winStart, win)
	}
	return nil
}

func (p *liveStreamProcessor) forceCut(cutEndSample int64) error {
	if len(p.speechBuf) == 0 {
		return nil
	}
	clipStartMs := p.committedEndMs
	cutMs := cutEndSample * 1000 / nativeSampleRate
	// Hold back a short right-edge guard window when token timestamps are
	// reliable so words straddling cutEndSample (too short to decode at the
	// right edge of this slice) are decoded cleanly with full acoustic context
	// in the next overlapped slice instead of falling into a clip dead zone.
	holdbackMs := min(int64(liveForceHoldbackMaxMs), int64(p.overlapSamples*1000/nativeSampleRate)/2)
	holdbackEndMs := cutMs - holdbackMs
	if holdbackEndMs <= clipStartMs+250 {
		holdbackEndMs = 0
	}
	committedMs, err := p.decodeRange(p.speechStart, p.speechBuf, clipStartMs, holdbackEndMs)
	if err != nil {
		return err
	}
	if committedMs > p.committedEndMs {
		p.committedEndMs = committedMs
	}
	if cutMs > p.prevAudioEndMs {
		p.prevAudioEndMs = cutMs
	}

	// Retain enough overlap context before committedEndMs (at least overlapSamples
	// and covering cutEndSample - committedEndMs + 300ms, capped at maxLiveOverlapMs)
	// so the next slice always has full left acoustic context even when a held-back
	// word snapped committedEndMs slightly earlier.
	needSamples := p.overlapSamples
	if p.committedEndMs > 0 && cutMs > p.committedEndMs {
		withMargin := int((cutMs - p.committedEndMs + 300) * nativeSampleRate / 1000)
		if withMargin > needSamples {
			needSamples = withMargin
		}
	}
	maxOverlap := maxLiveOverlapMs * nativeSampleRate / 1000
	if needSamples > maxOverlap {
		needSamples = maxOverlap
	}
	keep := min(needSamples, len(p.speechBuf))
	if keep > 0 {
		p.overlapPrefix = append(p.overlapPrefix[:0], p.speechBuf[len(p.speechBuf)-keep:]...)
		p.overlapStart = cutEndSample - int64(keep)
		p.overlapCutEnd = cutEndSample
	} else {
		p.clearOverlapPrefix()
	}
	p.resetSpeechBuf()
	p.preRoll = p.preRoll[:0]
	p.vad.Reset()
	p.vadBaseSample = cutEndSample
	return nil
}

func (p *liveStreamProcessor) drainVAD(maxEndSample int64) error {
	_, err := p.drainVADCount(maxEndSample)
	return err
}

func (p *liveStreamProcessor) drainVADCount(maxEndSample int64) (int, error) {
	segs := p.vad.PopAll()
	if len(segs) == 0 {
		return 0, nil
	}
	count := 0
	for _, seg := range segs {
		absStart := p.vadBaseSample + seg.start
		samples := seg.samples
		if maxEndSample > 0 {
			if absStart >= maxEndSample {
				continue
			}
			if absStart+int64(len(samples)) > maxEndSample {
				samples = samples[:maxEndSample-absStart]
			}
		}
		if len(samples) == 0 {
			continue
		}
		clipStartMs := p.committedEndMs
		absEnd := absStart + int64(len(samples))
		segEndMs := absEnd * 1000 / nativeSampleRate
		if segEndMs <= clipStartMs {
			continue
		}
		// If a natural pause ends speech while speechBuf already holds earlier
		// pre-cut overlap or pre-roll audio, prepend that acoustic prefix so
		// words straddling the forced cut decode cleanly and clip once via
		// clipAndSplitLiveResult.
		decodeStart := absStart
		decodeSamples := samples
		if count == 0 && p.speechActive && len(p.speechBuf) > 0 && p.speechStart < absStart {
			prefixLen := int(min(absStart-p.speechStart, int64(len(p.speechBuf))))
			if prefixLen > 0 {
				combined := make([]float32, prefixLen+len(samples))
				copy(combined, p.speechBuf[:prefixLen])
				copy(combined[prefixLen:], samples)
				decodeStart = p.speechStart
				decodeSamples = combined
			}
		} else {
			if len(p.pendingTail) > 0 {
				if err := p.flushPendingTail(); err != nil {
					return count, err
				}
				clipStartMs = p.committedEndMs
			}
			// Also attach contiguous pre-roll when a short utterance pops directly
			// from Silero VAD without an intervening Detected() window.
			if count == 0 && !p.speechActive && len(p.preRoll) > 0 {
				preEnd := p.preRollStart + int64(len(p.preRoll))
				if p.preRollStart < absStart && preEnd >= absStart {
					minStart := clipStartMs * nativeSampleRate / 1000
					preStart := max(p.preRollStart, minStart)
					if preStart < absStart {
						lo := int(preStart - p.preRollStart)
						hi := int(absStart - p.preRollStart)
						if lo < hi && hi <= len(p.preRoll) {
							prefix := p.preRoll[lo:hi]
							combined := make([]float32, len(prefix)+len(samples))
							copy(combined, prefix)
							copy(combined[len(prefix):], samples)
							decodeStart = preStart
							decodeSamples = combined
						}
					}
				}
			}
		}
		if _, err := p.decodeRange(decodeStart, decodeSamples, clipStartMs, 0); err != nil {
			return count, err
		}
		if segEndMs > p.committedEndMs {
			p.committedEndMs = segEndMs
		}
		if segEndMs > p.prevAudioEndMs {
			p.prevAudioEndMs = segEndMs
		}
		count++
	}
	return count, nil
}

func (p *liveStreamProcessor) emitCue(cue Segment) error {
	lagMs := max(int64(0), (p.latestSample*1000/nativeSampleRate)-cue.EndMs)
	if err := p.emit(workerEvent{
		Type:    "segment",
		StartMs: cue.StartMs,
		EndMs:   cue.EndMs,
		Text:    cue.Text,
		LagMs:   lagMs,
	}); err != nil {
		return err
	}
	p.lastEmittedText = cue.Text
	return nil
}

func (p *liveStreamProcessor) decodeRange(startSample int64, samples []float32, clipStartMs, holdbackEndMs int64) (int64, error) {
	const maxSliceSamples = nativeMaxSliceSecs * nativeSampleRate
	committedMs := clipStartMs
	for cut := 0; cut < len(samples); cut += maxSliceSamples {
		endIdx := min(cut+maxSliceSamples, len(samples))
		slice := samples[cut:endIdx]
		if isAllZeroSamples(slice) {
			continue
		}
		if err := p.emit(workerEvent{Type: "decoding"}); err != nil {
			return committedMs, err
		}
		res, err := p.dec.Decode(slice)
		if err != nil {
			return committedMs, err
		}
		segStartMs := (startSample + int64(cut)) * 1000 / nativeSampleRate
		segEndMs := max(segStartMs+1, (startSample+int64(endIdx))*1000/nativeSampleRate)
		effectiveClip := clipStartMs
		if effectiveClip < segStartMs {
			effectiveClip = segStartMs
		}
		sliceHoldback := int64(0)
		if endIdx == len(samples) && holdbackEndMs > effectiveClip && holdbackEndMs < segEndMs {
			sliceHoldback = holdbackEndMs
		}
		overlapEndMs := max(effectiveClip, p.prevAudioEndMs)
		oldTail := append([]Segment(nil), p.pendingTail...)
		oldTailEndMs := p.pendingTailEndMs
		cues, tail, nextCommitMs := clipAndSplitLiveResultWithHoldback(
			segStartMs, segEndMs, effectiveClip, overlapEndMs, sliceHoldback, p.maxSegDurMs, p.lastEmittedText, res,
		)
		if nextCommitMs > committedMs {
			committedMs = nextCommitMs
		}
		if len(tail) > 0 {
			p.pendingTail = append(p.pendingTail[:0], tail...)
			p.pendingTailEndMs = segEndMs
		} else {
			p.clearPendingTail()
		}
		// Keep a previously held-back tail only when this overlapped decode
		// returned empty or skipped completely past the held-back window.
		if len(oldTail) > 0 && (len(cues) == 0 || cues[0].StartMs > oldTailEndMs+150) {
			for _, tc := range oldTail {
				if err := p.emitCue(tc); err != nil {
					return committedMs, err
				}
			}
			if oldTailEndMs > committedMs {
				committedMs = oldTailEndMs
			}
		}
		for _, cue := range cues {
			if err := p.emitCue(cue); err != nil {
				return committedMs, err
			}
		}
		if err := p.emit(workerEvent{Type: "listening"}); err != nil {
			return committedMs, err
		}
	}
	return committedMs, nil
}

// clipAndSplitLiveResult removes overlap-prefix tokens that belong before
// clipStartMs using reliable per-token timestamps (safe for CJK without spaces),
// falling back to text overlap deduplication once when token timestamps are absent.
// The second return value reports whether reliable per-token timestamps performed
// the overlap cut.
func clipAndSplitLiveResult(
	segStartMs, segEndMs, clipStartMs, maxDurMs int64,
	prevText string,
	res decodedResult,
) ([]Segment, bool) {
	cues, _, _ := clipAndSplitLiveResultWithHoldback(segStartMs, segEndMs, clipStartMs, clipStartMs, 0, maxDurMs, prevText, res)
	usedTS := clipStartMs > segStartMs &&
		segEndMs > segStartMs &&
		HasSpeechContent(CleanText(res.text)) &&
		hasReliableTokenTimestamps(res, CleanText(res.text), float64(segEndMs-segStartMs)/1000.0)
	return cues, usedTS
}

// clipAndSplitLiveResultWithHoldback clips overlap-prefix tokens before
// clipStartMs (aligning against prevText within the true overlap window
// [segStartMs, overlapEndMs] when reliable timestamps exist) and, when
// holdbackEndMs > 0 with reliable token timestamps, splits tokens at
// holdbackEndMs into committed head cues and a held-back tail so words
// straddling a forced cut are re-decoded cleanly in the next slice.
// Returns (headCues, heldTailCues, committedEndMs).
func clipAndSplitLiveResultWithHoldback(
	segStartMs, segEndMs, clipStartMs, overlapEndMs, holdbackEndMs, maxDurMs int64,
	prevText string,
	res decodedResult,
) ([]Segment, []Segment, int64) {
	fullText := CleanText(res.text)
	if !HasSpeechContent(fullText) || segEndMs <= segStartMs {
		if holdbackEndMs > 0 {
			return nil, nil, holdbackEndMs
		}
		return nil, nil, segEndMs
	}

	segDurSecs := float64(segEndMs-segStartMs) / 1000.0
	reliableTS := hasReliableTokenTimestamps(res, fullText, segDurSecs)

	if !reliableTS {
		if clipStartMs <= segStartMs {
			return splitSegmentByTimestamps(segStartMs, segEndMs, maxDurMs, res), nil, segEndMs
		}
		// Fallback for models without per-token timestamps: strip matching overlap
		// prefix against prevText once and clamp start to clipStartMs.
		deduped := dedupOverlapText(prevText, fullText)
		if !HasSpeechContent(deduped) {
			return nil, nil, segEndMs
		}
		startMs := min(clipStartMs, segEndMs-1)
		return []Segment{{
			StartMs: startMs,
			EndMs:   segEndMs,
			Text:    deduped,
		}}, nil, segEndMs
	}

	// Reliable per-token timestamps path.
	n := len(res.tokens)
	keepIdx := 0
	if clipStartMs > segStartMs {
		keepIdx = alignOverlapKeepIdx(res.tokens, res.timestamps, segStartMs, clipStartMs, overlapEndMs, prevText)
		if keepIdx >= n {
			if holdbackEndMs > 0 {
				return nil, nil, holdbackEndMs
			}
			return nil, nil, segEndMs
		}
	}

	tokens := res.tokens[keepIdx:]
	timestamps := res.timestamps[keepIdx:]

	buildSegments := func(toks []string, tss []float32, minStartMs, endMs int64) []Segment {
		if len(toks) == 0 {
			return nil
		}
		text := CleanText(strings.Join(toks, ""))
		if !HasSpeechContent(text) {
			return nil
		}
		startMs := segStartMs + int64(math.Round(float64(tss[0])*1000.0))
		if startMs < minStartMs {
			startMs = minStartMs
		}
		if endMs <= startMs {
			endMs = startMs + 1
		}
		if endMs > segEndMs {
			endMs = segEndMs
		}
		if startMs >= endMs {
			startMs = max(segStartMs, endMs-1)
		}
		shiftSecs := float32(float64(startMs-segStartMs) / 1000.0)
		shifted := make([]float32, len(toks))
		for i := range toks {
			v := tss[i] - shiftSecs
			if v < 0 {
				v = 0
			}
			shifted[i] = v
		}
		return splitSegmentByTimestamps(startMs, endMs, maxDurMs, decodedResult{
			text:       text,
			tokens:     toks,
			timestamps: shifted,
		})
	}

	minHeadStart := segStartMs
	if clipStartMs > minHeadStart {
		minHeadStart = clipStartMs
	}
	if holdbackEndMs <= 0 || holdbackEndMs >= segEndMs {
		return buildSegments(tokens, timestamps, minHeadStart, segEndMs), nil, segEndMs
	}

	// Split at holdbackEndMs snapped backward to a word-safe boundary so
	// partially spoken words at the right edge stay whole in the next slice.
	splitIdx := len(tokens)
	for i, ts := range timestamps {
		absMs := segStartMs + int64(math.Round(float64(ts)*1000.0))
		if absMs >= holdbackEndMs {
			splitIdx = i
			break
		}
	}
	// Do not let pure trailing punctuation (e.g. "." emitted at slice end)
	// drag the preceding completed word into the holdback tail.
	if splitIdx < len(tokens) && !HasSpeechContent(CleanText(strings.Join(tokens[splitIdx:], ""))) {
		splitIdx = len(tokens)
	}
	if splitIdx < len(tokens) {
		for splitIdx > 0 && !isWordSafeBoundary(tokens, splitIdx) {
			splitIdx--
		}
	}

	committedMs := holdbackEndMs
	if splitIdx < len(tokens) {
		heldStartMs := segStartMs + int64(math.Round(float64(timestamps[splitIdx])*1000.0))
		if heldStartMs < holdbackEndMs {
			if splitIdx > 0 {
				prevEndMs := segStartMs + int64(math.Round(float64(timestamps[splitIdx-1])*1000.0))
				committedMs = max(prevEndMs+1, heldStartMs-50)
				if committedMs > heldStartMs {
					committedMs = heldStartMs
				}
			} else {
				committedMs = heldStartMs
			}
		}
	}
	if committedMs < minHeadStart {
		committedMs = minHeadStart
	}

	headEndMs := max(minHeadStart+1, committedMs)
	headCues := buildSegments(tokens[:splitIdx], timestamps[:splitIdx], minHeadStart, headEndMs)
	var tailCues []Segment
	if splitIdx < len(tokens) {
		tailCues = buildSegments(tokens[splitIdx:], timestamps[splitIdx:], committedMs, segEndMs)
	}
	return headCues, tailCues, committedMs
}

// alignOverlapKeepIdx determines where new speech begins in an overlapped
// decode with reliable per-token timestamps. It aligns trailing content runes
// of prevText against tokens inside the true shared audio window
// [segStartMs, overlapEndMs+60ms] so multi-word English overlaps ("to enjoy")
// and CJK overlaps ("黄城") trim cleanly without ever touching brand-new audio
// past overlapEndMs (preserving legitimate repetitions like "非常" + "非常非常好").
// When no reliable suffix alignment exists, it falls back to the timestamp cut
// at clipStartMs snapped to a word-safe boundary.
func alignOverlapKeepIdx(
	tokens []string,
	timestamps []float32,
	segStartMs, clipStartMs, overlapEndMs int64,
	prevText string,
) int {
	n := len(tokens)
	tsKeep := n
	for i, ts := range timestamps {
		absMs := segStartMs + int64(math.Round(float64(ts)*1000.0))
		if absMs >= clipStartMs {
			tsKeep = i
			break
		}
	}
	if tsKeep < n {
		for tsKeep > 0 && !isWordSafeBoundary(tokens, tsKeep) {
			if tsKeep+1 < n && isWordSafeBoundary(tokens, tsKeep+1) {
				tsKeep++
				break
			}
			tsKeep--
		}
	}

	if prevText == "" {
		return tsKeep
	}
	if overlapEndMs < clipStartMs {
		overlapEndMs = clipStartMs
	}
	// Limit alignment strictly to tokens from the shared audio window plus
	// 1 CTC frame (60ms) of timing tolerance.
	const ctcToleranceMs = 60
	overlapLimit := 0
	for i, ts := range timestamps {
		absMs := segStartMs + int64(math.Round(float64(ts)*1000.0))
		if absMs <= overlapEndMs+ctcToleranceMs {
			overlapLimit = i + 1
		} else {
			break
		}
	}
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
	tokStart := make([]int, overlapLimit)
	tokEnd := make([]int, overlapLimit)
	for i := 0; i < overlapLimit; i++ {
		tokStart[i] = len(ovRunes)
		for _, r := range strings.ToLower(tokens[i]) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				ovRunes = append(ovRunes, r)
			}
		}
		tokEnd[i] = len(ovRunes)
	}

	bestLen := 0
	bestStart := n
	bestEnd := -1
	for start := 0; start < overlapLimit; start++ {
		if start > 0 {
			if !isWordSafeBoundary(tokens, start) {
				continue
			}
			prevAbsMs := segStartMs + int64(math.Round(float64(timestamps[start-1])*1000.0))
			if prevAbsMs >= clipStartMs {
				break
			}
		}
		for end := start + 1; end <= overlapLimit; end++ {
			if end < n && !isWordSafeBoundary(tokens, end) {
				continue
			}
			rStart, rEnd := tokStart[start], tokEnd[end-1]
			matchLen := rEnd - rStart
			if matchLen < 2 || matchLen > len(prevRunes) {
				continue
			}
			if matchLen < bestLen || (matchLen == bestLen && start >= bestStart) {
				continue
			}
			prevOff := len(prevRunes) - matchLen
			if !prevStartOK[prevOff] {
				continue
			}
			matched := true
			for k := 0; k < matchLen; k++ {
				if prevRunes[prevOff+k] != ovRunes[rStart+k] {
					matched = false
					break
				}
			}
			if matched {
				bestLen = matchLen
				bestStart = start
				bestEnd = end
			}
		}
	}
	if bestEnd > 0 {
		// Advance past any pure punctuation token immediately trailing the matched overlap.
		for bestEnd < n {
			if HasSpeechContent(CleanText(tokens[bestEnd])) {
				break
			}
			bestEnd++
		}
		return bestEnd
	}
	return tsKeep
}

// extractContentRunes returns lowercased letter/digit runes along with a
// parallel slice marking positions that are valid word-start boundaries
// (always true for non-Latin runes like CJK, and true after non-Latin/digit
// separators for Latin words).
func extractContentRunes(s string) ([]rune, []bool) {
	var runes []rune
	var startOK []bool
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

// dedupOverlapText removes a leading prefix of next that duplicates a trailing
// suffix of prev (case-insensitive for Latin text, rune-based for CJK).
func dedupOverlapText(prev, next string) string {
	prev = CleanText(prev)
	next = CleanText(next)
	if prev == "" || next == "" {
		return next
	}
	pr := []rune(strings.ToLower(prev))
	nr := []rune(strings.ToLower(next))
	origNext := []rune(next)
	maxCheck := min(len(pr), len(nr))
	if maxCheck > 40 {
		maxCheck = 40
	}
	for k := maxCheck; k >= 2; k-- {
		match := true
		for i := 0; i < k; i++ {
			if pr[len(pr)-k+i] != nr[i] {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		// Avoid slicing inside an ASCII/Latin word.
		if k < len(origNext) && isLatinOrDigit(origNext[k-1]) && isLatinOrDigit(origNext[k]) {
			continue
		}
		rest := strings.TrimLeftFunc(string(origNext[k:]), func(r rune) bool {
			return unicode.IsSpace(r) || r == ',' || r == '，' || r == '、'
		})
		return CleanText(rest)
	}
	return next
}

func runNativeLive(ctx context.Context, cfg nativeWorkerConfig, stdin io.Reader, stdout io.Writer) error {
	eng, err := newNativeEngine(ctx, cfg)
	if err != nil {
		return err
	}
	defer eng.close()

	emit := func(ev workerEvent) error {
		ev.V = 1
		ev.Epoch = cfg.Epoch
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		_, err = stdout.Write(raw)
		return err
	}

	if err := emit(workerEvent{Type: "ready"}); err != nil {
		return err
	}

	proc := newLiveStreamProcessor(
		&nativeLiveVAD{eng: eng},
		&nativeLiveDecoder{eng: eng},
		cfg.ForceSegmentSecs,
		cfg.OverlapMs,
		cfg.MaxSegmentSecs,
		emit,
	)

	br := bufio.NewReaderSize(stdin, 64*1024)
	var hdr [framedHeaderSize]byte
	var rawBuf []byte
	var samples []float32
	for {
		_, err := io.ReadFull(br, hdr[:])
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		start := binary.LittleEndian.Uint64(hdr[0:8])
		count := binary.LittleEndian.Uint32(hdr[8:12])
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
		raw := rawBuf[:byteLen]
		if _, err := io.ReadFull(br, raw); err != nil {
			return err
		}
		if cap(samples) < int(count) {
			samples = make([]float32, int(count))
		}
		samples = samples[:int(count)]
		valid := true
		for i := 0; i < int(count); i++ {
			v := math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : i*4+4]))
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				valid = false
				break
			}
			samples[i] = v
		}
		if !valid {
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
