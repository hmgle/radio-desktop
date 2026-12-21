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
	targetSampleRate   = 16000
	sincHalfTaps       = 8 // half-width in output-rate samples (16 taps total at 1x, scaled by downsampling ratio)
	maxExactPolyPhases = 512
	interpPolyPhases   = 256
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

// pushStereoS16LE fuses stereo S16LE decoding, mono downmix, and resampling
// directly into r.buf without an intermediate stereo float32 buffer or NaN checks.
func (r *monoResampler) pushStereoS16LE(dst []float32, pcm []byte) []float32 {
	frames := len(pcm) / 4
	if frames == 0 {
		return dst
	}
	const inv65536 = float32(1.0 / 65536.0)
	if r.srcRate == targetSampleRate {
		start := len(dst)
		if cap(dst)-start < frames {
			grown := make([]float32, start, start+frames)
			copy(grown, dst)
			dst = grown
		}
		dst = dst[:start+frames]
		_ = pcm[frames*4-1]
		for i := range frames {
			o := i * 4
			l := int32(int16(binary.LittleEndian.Uint16(pcm[o : o+2])))
			ri := int32(int16(binary.LittleEndian.Uint16(pcm[o+2 : o+4])))
			dst[start+i] = float32(l+ri) * inv65536
		}
		return dst
	}
	start := len(r.buf)
	if cap(r.buf)-start < frames {
		grown := make([]float32, start, max(start+frames, cap(r.buf)*2))
		copy(grown, r.buf)
		r.buf = grown
	}
	r.buf = r.buf[:start+frames]
	_ = pcm[frames*4-1]
	for i := range frames {
		o := i * 4
		l := int32(int16(binary.LittleEndian.Uint16(pcm[o : o+2])))
		ri := int32(int16(binary.LittleEndian.Uint16(pcm[o+2 : o+4])))
		r.buf[start+i] = float32(l+ri) * inv65536
	}
	return r.drain(dst, false)
}

func dot4(a, b []float32) float32 {
	n := len(a)
	if n == 0 {
		return 0
	}
	_ = a[n-1]
	_ = b[n-1]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+7 < n; i += 8 {
		s0 += a[i]*b[i] + a[i+4]*b[i+4]
		s1 += a[i+1]*b[i+1] + a[i+5]*b[i+5]
		s2 += a[i+2]*b[i+2] + a[i+6]*b[i+6]
		s3 += a[i+3]*b[i+3] + a[i+7]*b[i+7]
	}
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

// dotSymmetric exploits exact Hann-sinc symmetry for frac==0 (den==1, e.g.
// 48kHz/32kHz -> 16kHz): ker[hw-1-j] == ker[hw-1+j] and ker[2*hw-1] == 0.
func dotSymmetric(a, ker []float32, hw int) float32 {
	_ = a[2*hw-2]
	_ = ker[2*hw-2]
	c := hw - 1
	var s0, s1, s2, s3 float32
	sum := a[c] * ker[c]
	j := 1
	for ; j+3 < hw; j += 4 {
		s0 += (a[c-j] + a[c+j]) * ker[c+j]
		s1 += (a[c-j-1] + a[c+j+1]) * ker[c+j+1]
		s2 += (a[c-j-2] + a[c+j+2]) * ker[c+j+2]
		s3 += (a[c-j-3] + a[c+j+3]) * ker[c+j+3]
	}
	sum += (s0 + s1) + (s2 + s3)
	for ; j < hw; j++ {
		sum += (a[c-j] + a[c+j]) * ker[c+j]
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
				out := clampFiniteFloat32(dotSymmetric(buf[base:base+taps], ker, hw))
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
	if r.pos < limitF {
		est := int((limitF-r.pos)/r.ratio) + 1
		if cap(dst)-len(dst) < est {
			grown := make([]float32, len(dst), len(dst)+est)
			copy(grown, dst)
			dst = grown
		}
	}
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
// decoder in a true O(len(s)) circular buffer so adjacent progressive windows
// reuse already-decoded samples with zero sliding-window memmove overhead.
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
	if !o.contains(sampleIdx) {
		return nil
	}
	off := int(sampleIdx - o.startSamp)
	n := o.count - off
	out := make([]float32, n)
	if n == 0 {
		return out
	}
	start := (o.head + off) % o.maxSamples
	first := min(n, o.maxSamples-start)
	copy(out[:first], o.buf[start:start+first])
	if first < n {
		copy(out[first:], o.buf[:n-first])
	}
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
