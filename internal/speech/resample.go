package speech

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

const (
	targetSampleRate    = 16000
	sincHalfTaps        = 8 // half-width in output-rate samples (16 taps total at 1x, scaled by downsampling ratio)
	maxExactPolyPhases  = 512
	interpPolyPhases    = 256
)

// monoResampler converts interleaved multi-channel float32 samples at srcRate
// into 16 kHz mono float32 samples using a Hann-windowed low-pass sinc filter
// to prevent aliasing when downsampling 44.1/48 kHz podcast audio.
type monoResampler struct {
	srcRate  int
	channels int
	ratio    float64 // srcRate / targetSampleRate
	halfWin  int     // kernel half-width in source samples
	taps     int     // 2 * halfWin
	cutoff   float64 // normalized cutoff in cycles per source sample
	buf      []float32
	pos      float64 // fractional index into buf for next output sample

	// Precomputed polyphase FIR filter table (normalized float32 weights).
	// When exactPhases > 0, phase advances by exact rational ratio stepNum/exactPhases.
	// Otherwise, table has interpPolyPhases+1 rows for linear interpolation.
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

func buildSincPhase(dst []float32, hw int, cutoff, frac float64) {
	invHW := 1.0 / float64(hw)
	twoPiCutoff := 2.0 * math.Pi * cutoff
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
		w := 0.5 * (1.0 + math.Cos(math.Pi*d*invHW))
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
		for k := range taps {
			dst[k] = 0
		}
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
		halfWin = int(math.Ceil(float64(sincHalfTaps) * ratio))
		if halfWin > 64 {
			halfWin = 64
		}
		cutoff = 0.45 / ratio
	}
	taps := 2 * halfWin
	r := &monoResampler{
		srcRate:  srcRate,
		channels: channels,
		ratio:    ratio,
		halfWin:  halfWin,
		taps:     taps,
		cutoff:   cutoff,
	}
	if srcRate != targetSampleRate {
		g := gcdInt(srcRate, targetSampleRate)
		num := srcRate / g
		den := targetSampleRate / g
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
		// Pre-pad left history with zeros so sample 0 starts cleanly aligned.
		r.buf = make([]float32, halfWin)
		r.pos = float64(halfWin)
		r.intPos = halfWin
		r.phaseIdx = 0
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

// push appends interleaved float32 samples (whole frames) and appends resampled
// 16 kHz mono samples to dst.
func (r *monoResampler) push(dst []float32, interleaved []float32) []float32 {
	ch := r.channels
	frames := len(interleaved) / ch
	if frames == 0 {
		return dst
	}
	if r.srcRate == targetSampleRate {
		dst = appendMixedMono(dst, interleaved, frames, ch)
		return dst
	}
	r.buf = appendMixedMono(r.buf, interleaved, frames, ch)
	return r.drain(dst, false)
}

func appendMixedMono(dst []float32, interleaved []float32, frames, ch int) []float32 {
	start := len(dst)
	if cap(dst)-start < frames {
		grown := make([]float32, start+frames, max(start+frames, cap(dst)*2))
		copy(grown, dst)
		dst = grown
	} else {
		dst = dst[:start+frames]
	}
	out := dst[start:]
	switch ch {
	case 1:
		src := interleaved[:frames]
		for i, s := range src {
			out[i] = clampFiniteFloat32(s)
		}
	case 2:
		src := interleaved[:frames*2]
		for i := range frames {
			s0 := src[i*2]
			s1 := src[i*2+1]
			if s0-s0 != 0 {
				s0 = 0
			}
			if s1-s1 != 0 {
				s1 = 0
			}
			v := (s0 + s1) * 0.5
			if v > 1 {
				v = 1
			} else if v < -1 {
				v = -1
			}
			out[i] = v
		}
	default:
		invCh := 1.0 / float32(ch)
		for i := range frames {
			frame := interleaved[i*ch : (i+1)*ch]
			var sum float32
			for _, s := range frame {
				if s-s != 0 {
					continue
				}
				sum += s
			}
			v := sum * invCh
			if v > 1 {
				v = 1
			} else if v < -1 {
				v = -1
			}
			out[i] = v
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
	pad := r.halfWin + 1
	r.buf = append(r.buf, make([]float32, pad)...)
	dst = r.drainUntil(dst, endPos)
	r.reset()
	return dst
}

func (r *monoResampler) drain(dst []float32, _ bool) []float32 {
	limit := len(r.buf) - r.halfWin - 1
	if r.exactPhases > 0 {
		if r.intPos >= limit {
			return dst
		}
		dst = r.drainUntil(dst, limit)
		drop := r.intPos - r.halfWin
		if drop > 0 && drop < len(r.buf) {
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
	// Compact already-consumed history while keeping halfWin samples before r.pos.
	drop := int(math.Floor(r.pos)) - r.halfWin
	if drop > 0 && drop < len(r.buf) {
		copy(r.buf, r.buf[drop:])
		r.buf = r.buf[:len(r.buf)-drop]
		r.pos -= float64(drop)
	}
	return dst
}

func dot4(a, b []float32) float32 {
	var s0, s1, s2, s3 float32
	n := len(a)
	i := 0
	for ; i+3 < n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func (r *monoResampler) drainUntil(dst []float32, limit int) []float32 {
	hw := r.halfWin
	taps := r.taps
	buf := r.buf
	table := r.polyTable

	if r.exactPhases > 0 {
		intPos := r.intPos
		phaseIdx := r.phaseIdx
		den := r.exactPhases
		stepNum := r.stepNum
		stepWhole := stepNum / den
		stepRem := stepNum % den

		// Pre-size dst to avoid repeated slice growth inside the inner loop.
		if intPos < limit {
			est := ((limit-intPos)*den + stepNum - 1) / stepNum
			if cap(dst)-len(dst) < est {
				grown := make([]float32, len(dst), len(dst)+est)
				copy(grown, dst)
				dst = grown
			}
		}

		if den == 1 {
			ker := table[:taps]
			for intPos < limit {
				base := intPos - hw + 1
				out := clampFiniteFloat32(dot4(buf[base:base+taps], ker))
				dst = append(dst, out)
				intPos += stepWhole
			}
		} else {
			for intPos < limit {
				base := intPos - hw + 1
				off := phaseIdx * taps
				out := clampFiniteFloat32(dot4(buf[base:base+taps], table[off:off+taps]))
				dst = append(dst, out)
				intPos += stepWhole
				phaseIdx += stepRem
				if phaseIdx >= den {
					phaseIdx -= den
					intPos++
				}
			}
		}
		r.intPos = intPos
		r.phaseIdx = phaseIdx
		return dst
	}

	limitF := float64(limit)
	for r.pos < limitF {
		center := int(math.Floor(r.pos))
		frac := r.pos - float64(center)
		fIdx := frac * float64(interpPolyPhases)
		p0 := int(fIdx)
		alpha := float32(fIdx - float64(p0))
		oneMinusAlpha := 1.0 - alpha

		base := center - hw + 1
		src := buf[base : base+taps]
		k0 := table[p0*taps : (p0+1)*taps]
		k1 := table[(p0+1)*taps : (p0+2)*taps]

		acc0 := dot4(src, k0)
		acc1 := dot4(src, k1)
		out := clampFiniteFloat32(acc0*oneMinusAlpha + acc1*alpha)
		dst = append(dst, out)
		r.pos += r.ratio
	}
	return dst
}

// overlapRing retains the most recent 16 kHz mono samples from a streaming
// decoder so adjacent progressive windows (which overlap by 1s of VAD context)
// reuse already-decoded samples without re-seeking or re-fetching.
type overlapRing struct {
	maxSamples int
	startSamp  int64
	samples    []float32
}

func newOverlapRing(maxSamples int) *overlapRing {
	return &overlapRing{maxSamples: maxSamples}
}

func (o *overlapRing) reset(startSamp int64) {
	o.startSamp = startSamp
	o.samples = o.samples[:0]
}

func (o *overlapRing) endSamp() int64 {
	return o.startSamp + int64(len(o.samples))
}

func (o *overlapRing) append(s []float32) {
	if len(s) == 0 {
		return
	}
	o.samples = append(o.samples, s...)
	if len(o.samples) > o.maxSamples {
		drop := len(o.samples) - o.maxSamples
		copy(o.samples, o.samples[drop:])
		o.samples = o.samples[:o.maxSamples]
		o.startSamp += int64(drop)
	}
}

func (o *overlapRing) contains(sampleIdx int64) bool {
	return len(o.samples) > 0 && sampleIdx >= o.startSamp && sampleIdx <= o.endSamp()
}

func (o *overlapRing) sliceFrom(sampleIdx int64) []float32 {
	if !o.contains(sampleIdx) {
		return nil
	}
	off := int(sampleIdx - o.startSamp)
	out := make([]float32, len(o.samples)-off)
	copy(out, o.samples[off:])
	return out
}

func writePCMChunk(dataDir string, startMs int64, samples []float32, reachedEOF bool) (*DecodedChunk, error) {
	if len(samples) == 0 {
		if reachedEOF {
			return &DecodedChunk{
				StartMs:    startMs,
				DurationMs: 0,
				ReachedEOF: true,
			}, nil
		}
		return nil, errors.New("invalid decoded audio window")
	}
	tmpDir := TempDir(dataDir)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, err
	}
	pcmPath := filepath.Join(tmpDir, "captions-"+uuid.NewString()+".pcm")
	f, err := os.OpenFile(pcmPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if f != nil {
			_ = f.Close()
		}
		if !keep {
			_ = os.Remove(pcmPath)
		}
	}()

	raw := make([]byte, len(samples)*4)
	for i, s := range samples {
		if s-s != 0 {
			s = 0
		}
		binary.LittleEndian.PutUint32(raw[i*4:i*4+4], math.Float32bits(s))
	}
	if _, err := f.Write(raw); err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		f = nil
		return nil, err
	}
	f = nil
	keep = true

	durMs := int64(len(samples)) * 1000 / targetSampleRate
	if durMs == 0 && len(samples) > 0 {
		durMs = 1
	}
	return &DecodedChunk{
		Path:       pcmPath,
		StartMs:    startMs,
		DurationMs: durMs,
		ReachedEOF: reachedEOF,
	}, nil
}
