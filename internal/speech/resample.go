package speech

import (
	"encoding/binary"
	"errors"
	"math"

	"github.com/tphakala/simd/f32"
)

const (
	targetSampleRate   = 16000
	sincHalfTaps       = 4   // Kaiser-windowed sinc half-width in output samples (>62dB stopband)
	kaiserBeta         = 6.0 // Kaiser window shape parameter (~63dB stopband attenuation)
	maxExactPolyPhases = 512
	interpPolyPhases   = 256
	simdMixBlock       = 4096
)

// monoResampler converts interleaved multi-channel float32 samples at srcRate
// into 16 kHz mono float32 samples using a SIMD-accelerated Kaiser-windowed
// polyphase low-pass sinc filter.
type monoResampler struct {
	srcRate     int
	channels    int
	ratio       float64 // srcRate / targetSampleRate
	halfWin     int     // kernel half-width in source samples
	taps        int     // 2 * halfWin
	buf         []float32
	mixL        []float32
	mixR        []float32
	pos         float64 // fractional index into buf for next output sample
	exactPhases int
	stepNum     int
	phaseIdx    int
	intPos      int
	polyTable   []float32
}

func gcdInt(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func besselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	hx := x * 0.5
	for k := 1; k < 25; k++ {
		f := hx / float64(k)
		term *= f * f
		sum += term
		if term < 1e-12*sum {
			break
		}
	}
	return sum
}

func buildSincPhase(dst []float32, hw int, cutoff, frac float64) {
	invHW := 1.0 / float64(hw)
	twoPiCutoff := 2.0 * math.Pi * cutoff
	invI0 := 1.0 / besselI0(kaiserBeta)
	taps := 2 * hw
	var tmp [128]float64
	coeffs := tmp[:taps]
	var wsum float64
	for k := range taps {
		d := float64(k-hw+1) - frac
		ad := math.Abs(d)
		if ad >= float64(hw) {
			coeffs[k] = 0
			continue
		}
		u := d * invHW
		w := besselI0(kaiserBeta*math.Sqrt(max(0, 1.0-u*u))) * invI0
		var s float64
		if ad < 1e-9 {
			s = 2.0 * cutoff
		} else {
			s = math.Sin(twoPiCutoff*d) / (math.Pi * d)
		}
		c := w * s
		coeffs[k] = c
		wsum += c
	}
	if wsum > 1e-9 {
		inv := 1.0 / wsum
		for k := range taps {
			dst[k] = float32(coeffs[k] * inv)
		}
	} else {
		clear(dst[:taps])
	}
}

func newMonoResampler(srcRate, channels int) (*monoResampler, error) {
	if srcRate <= 0 || srcRate > 384000 {
		return nil, errors.New("unsupported audio sample rate")
	}
	if channels <= 0 || channels > 16 {
		return nil, errors.New("unsupported audio channel count")
	}
	ratio := float64(srcRate) / float64(targetSampleRate)
	halfWin := sincHalfTaps
	cutoff := 0.45
	if ratio > 1.0 {
		halfWin = min(64, int(math.Ceil(float64(sincHalfTaps)*ratio)))
		cutoff = 0.45 / ratio
	}
	taps := 2 * halfWin
	r := &monoResampler{
		srcRate:  srcRate,
		channels: channels,
		ratio:    ratio,
		halfWin:  halfWin,
		taps:     taps,
	}
	if srcRate != targetSampleRate {
		g := gcdInt(srcRate, targetSampleRate)
		num, den := srcRate/g, targetSampleRate/g
		if den <= maxExactPolyPhases {
			r.exactPhases = den
			r.stepNum = num
			r.polyTable = make([]float32, den*taps)
			for p := range den {
				buildSincPhase(r.polyTable[p*taps:(p+1)*taps], halfWin, cutoff, float64(p)/float64(den))
			}
		} else {
			r.polyTable = make([]float32, (interpPolyPhases+1)*taps)
			for p := 0; p <= interpPolyPhases; p++ {
				buildSincPhase(r.polyTable[p*taps:(p+1)*taps], halfWin, cutoff, float64(p)/float64(interpPolyPhases))
			}
		}
		r.buf = make([]float32, halfWin)
		r.pos = float64(halfWin)
		r.intPos = halfWin
	}
	return r, nil
}

func (r *monoResampler) reset() {
	if r.srcRate == targetSampleRate {
		r.buf = r.buf[:0]
		r.pos = 0
		return
	}
	if cap(r.buf) >= r.halfWin {
		r.buf = r.buf[:r.halfWin]
		clear(r.buf)
	} else {
		r.buf = make([]float32, r.halfWin)
	}
	r.pos = float64(r.halfWin)
	r.intPos = r.halfWin
	r.phaseIdx = 0
}

func clampFiniteFloat32(v float32) float32 {
	if v-v != 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	if v < -1 {
		return -1
	}
	return v
}

func growFloat32(dst []float32, need int) []float32 {
	start := len(dst)
	if cap(dst)-start < need {
		grown := make([]float32, start+need, max(start+need, cap(dst)*2))
		copy(grown, dst)
		return grown
	}
	return dst[:start+need]
}

// push appends interleaved float32 samples (whole frames) and appends resampled
// 16 kHz mono samples to dst.
func (r *monoResampler) push(dst []float32, interleaved []float32) []float32 {
	frames := len(interleaved) / r.channels
	if frames == 0 {
		return dst
	}
	if r.srcRate == targetSampleRate {
		return r.appendMixedMono(dst, interleaved, frames)
	}
	r.buf = r.appendMixedMono(r.buf, interleaved, frames)
	return r.drain(dst)
}

func (r *monoResampler) appendMixedMono(dst []float32, interleaved []float32, frames int) []float32 {
	start := len(dst)
	dst = growFloat32(dst, frames)
	out := dst[start:]
	ch := r.channels
	switch ch {
	case 1:
		src := interleaved[:frames]
		if s := f32.Sum(src); s-s == 0 {
			f32.Clamp(out, src, -1, 1)
		} else {
			for i, v := range src {
				out[i] = clampFiniteFloat32(v)
			}
		}
	case 2:
		if len(r.mixL) < simdMixBlock {
			r.mixL = make([]float32, simdMixBlock)
			r.mixR = make([]float32, simdMixBlock)
		}
		for off := 0; off < frames; off += simdMixBlock {
			n := min(simdMixBlock, frames-off)
			l, ri := r.mixL[:n], r.mixR[:n]
			chunkOut := out[off : off+n]
			src := interleaved[off*2 : (off+n)*2]
			f32.Deinterleave2(l, ri, src)
			f32.Add(chunkOut, l, ri)
			if s := f32.Sum(chunkOut); s-s == 0 {
				f32.Scale(chunkOut, chunkOut, 0.5)
				f32.Clamp(chunkOut, chunkOut, -1, 1)
			} else {
				for i := range n {
					s0, s1 := src[i*2], src[i*2+1]
					if s0-s0 != 0 {
						s0 = 0
					}
					if s1-s1 != 0 {
						s1 = 0
					}
					chunkOut[i] = clampFiniteFloat32((s0 + s1) * 0.5)
				}
			}
		}
	default:
		invCh := 1.0 / float32(ch)
		for i := range frames {
			var sum float32
			for _, s := range interleaved[i*ch : (i+1)*ch] {
				if s-s == 0 {
					sum += s
				}
			}
			out[i] = clampFiniteFloat32(sum * invCh)
		}
	}
	return dst
}

// flush emits remaining buffered tail samples at end of stream.
func (r *monoResampler) flush(dst []float32) []float32 {
	if r.srcRate == targetSampleRate {
		return dst
	}
	endPos := len(r.buf)
	r.buf = append(r.buf, make([]float32, r.halfWin+1)...)
	dst = r.drainUntil(dst, endPos)
	r.reset()
	return dst
}

func (r *monoResampler) drain(dst []float32) []float32 {
	limit := len(r.buf) - r.halfWin - 1
	if r.exactPhases > 0 {
		if r.intPos >= limit {
			return dst
		}
		dst = r.drainUntil(dst, limit)
		if drop := r.intPos - r.halfWin; drop > 0 && drop < len(r.buf) {
			copy(r.buf, r.buf[drop:])
			r.buf = r.buf[:len(r.buf)-drop]
			r.intPos -= drop
		}
		return dst
	}
	if float64(limit) <= r.pos {
		return dst
	}
	dst = r.drainUntil(dst, limit)
	if drop := int(math.Floor(r.pos)) - r.halfWin; drop > 0 && drop < len(r.buf) {
		copy(r.buf, r.buf[drop:])
		r.buf = r.buf[:len(r.buf)-drop]
		r.pos -= float64(drop)
	}
	return dst
}

// pushStereoS16LE fuses stereo S16LE decoding, mono downmix, and resampling
// directly into r.buf without an intermediate stereo float32 buffer.
func (r *monoResampler) pushStereoS16LE(dst []float32, pcm []byte) []float32 {
	frames := len(pcm) / 4
	if frames == 0 {
		return dst
	}
	const inv65536 = float32(1.0 / 65536.0)
	var target *[]float32
	if r.srcRate == targetSampleRate {
		target = &dst
	} else {
		target = &r.buf
	}
	start := len(*target)
	*target = growFloat32(*target, frames)
	out := (*target)[start:]
	_ = pcm[frames*4-1]
	for i := range frames {
		o := i * 4
		l := int32(int16(binary.LittleEndian.Uint16(pcm[o : o+2])))
		ri := int32(int16(binary.LittleEndian.Uint16(pcm[o+2 : o+4])))
		out[i] = float32(l+ri) * inv65536
	}
	if r.srcRate == targetSampleRate {
		return dst
	}
	return r.drain(dst)
}

func (r *monoResampler) drainUntil(dst []float32, limit int) []float32 {
	hw := r.halfWin
	taps := r.taps
	buf := r.buf
	table := r.polyTable
	startLen := len(dst)

	if r.exactPhases > 0 {
		intPos := r.intPos
		if intPos >= limit {
			return dst
		}
		phaseIdx := r.phaseIdx
		den := r.exactPhases
		stepNum := r.stepNum
		stepWhole := stepNum / den
		stepRem := stepNum % den

		if den == 1 {
			nOut := (limit-intPos-1)/stepWhole + 1
			dst = growFloat32(dst, nOut)
			out := dst[startLen : startLen+nOut]
			startBase := intPos - hw + 1
			sigEnd := startBase + (nOut-1)*stepWhole + taps
			f32.ConvolveDecimate(out, buf[startBase:sigEnd], table[:taps], stepWhole, 0)
			f32.Clamp(out, out, -1, 1)
			r.intPos = intPos + nOut*stepWhole
			return dst
		}

		est := ((limit-intPos)*den + stepNum - 1) / stepNum
		dst = growFloat32(dst, est)
		out := dst[startLen:startLen]
		for intPos < limit {
			base := intPos - hw + 1
			off := phaseIdx * taps
			out = append(out, f32.DotProductUnsafe(buf[base:base+taps], table[off:off+taps]))
			intPos += stepWhole
			phaseIdx += stepRem
			if phaseIdx >= den {
				phaseIdx -= den
				intPos++
			}
		}
		f32.Clamp(out, out, -1, 1)
		r.intPos = intPos
		r.phaseIdx = phaseIdx
		return dst[:startLen+len(out)]
	}

	limitF := float64(limit)
	if r.pos >= limitF {
		return dst
	}
	est := int((limitF-r.pos)/r.ratio) + 2
	dst = growFloat32(dst, est)
	out := dst[startLen:startLen]
	for r.pos < limitF {
		center := int(math.Floor(r.pos))
		frac := r.pos - float64(center)
		fIdx := frac * float64(interpPolyPhases)
		p0 := int(fIdx)
		alpha := float32(fIdx - float64(p0))

		base := center - hw + 1
		src := buf[base : base+taps]
		acc0 := f32.DotProductUnsafe(src, table[p0*taps:(p0+1)*taps])
		acc1 := f32.DotProductUnsafe(src, table[(p0+1)*taps:(p0+2)*taps])
		out = append(out, acc0*(1.0-alpha)+acc1*alpha)
		r.pos += r.ratio
	}
	f32.Clamp(out, out, -1, 1)
	return dst[:startLen+len(out)]
}

// overlapRing retains the most recent 16 kHz mono samples in an O(len(s))
// circular buffer for both streaming decode windows and live VAD pre-roll.
type overlapRing struct {
	maxSamples int
	startSamp  int64
	head       int
	count      int
	buf        []float32
}

func newOverlapRing(maxSamples int) *overlapRing {
	return &overlapRing{maxSamples: maxSamples}
}

func (o *overlapRing) reset(startSamp int64) {
	o.startSamp = startSamp
	o.head = 0
	o.count = 0
}

func (o *overlapRing) endSamp() int64 {
	return o.startSamp + int64(o.count)
}

func (o *overlapRing) append(s []float32) {
	if len(s) == 0 || o.maxSamples <= 0 {
		return
	}
	if len(o.buf) < o.maxSamples {
		o.buf = make([]float32, o.maxSamples)
	}
	if len(s) >= o.maxSamples {
		drop := int64(o.count + len(s) - o.maxSamples)
		copy(o.buf, s[len(s)-o.maxSamples:])
		o.startSamp += drop
		o.head = 0
		o.count = o.maxSamples
		return
	}
	writePos := (o.head + o.count) % o.maxSamples
	first := min(len(s), o.maxSamples-writePos)
	copy(o.buf[writePos:writePos+first], s[:first])
	if first < len(s) {
		copy(o.buf[:len(s)-first], s[first:])
	}
	if o.count+len(s) > o.maxSamples {
		drop := o.count + len(s) - o.maxSamples
		o.head = (o.head + drop) % o.maxSamples
		o.startSamp += int64(drop)
		o.count = o.maxSamples
	} else {
		o.count += len(s)
	}
}

func (o *overlapRing) contains(sampleIdx int64) bool {
	return o.count > 0 && sampleIdx >= o.startSamp && sampleIdx <= o.endSamp()
}

func (o *overlapRing) sliceFrom(sampleIdx int64) []float32 {
	return o.appendFrom(nil, sampleIdx)
}

func (o *overlapRing) appendFrom(dst []float32, sampleIdx int64) []float32 {
	if !o.contains(sampleIdx) {
		return dst
	}
	off := int(sampleIdx - o.startSamp)
	n := o.count - off
	if n == 0 {
		return dst
	}
	base := len(dst)
	dst = growFloat32(dst, n)
	out := dst[base : base+n]
	start := (o.head + off) % o.maxSamples
	first := min(n, o.maxSamples-start)
	copy(out[:first], o.buf[start:start+first])
	if first < n {
		copy(out[first:], o.buf[:n-first])
	}
	return dst
}

// newMemoryPCMChunk wraps decoded 16 kHz mono float32 samples directly in memory
// without creating a temporary .pcm file on disk.
func newMemoryPCMChunk(startMs int64, samples []float32, reachedEOF bool) (*DecodedChunk, error) {
	if len(samples) == 0 {
		if reachedEOF {
			return &DecodedChunk{StartMs: startMs, DurationMs: 0, ReachedEOF: true}, nil
		}
		return nil, errors.New("invalid decoded audio window")
	}
	durMs := int64(len(samples)) * 1000 / targetSampleRate
	if durMs == 0 {
		durMs = 1
	}
	return &DecodedChunk{
		Samples:    samples,
		StartMs:    startMs,
		DurationMs: durMs,
		ReachedEOF: reachedEOF,
	}, nil
}
