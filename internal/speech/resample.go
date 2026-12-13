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
	targetSampleRate = 16000
	sincHalfTaps     = 8 // half-width in output-rate samples (16 taps total at 1x, scaled by downsampling ratio)
)

// monoResampler converts interleaved multi-channel float32 samples at srcRate
// into 16 kHz mono float32 samples using a Hann-windowed low-pass sinc filter
// to prevent aliasing when downsampling 44.1/48 kHz podcast audio.
type monoResampler struct {
	srcRate  int
	channels int
	ratio    float64 // srcRate / targetSampleRate
	halfWin  int     // kernel half-width in source samples
	cutoff   float64 // normalized cutoff in cycles per source sample
	buf      []float32
	pos      float64 // fractional index into buf for next output sample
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
	r := &monoResampler{
		srcRate:  srcRate,
		channels: channels,
		ratio:    ratio,
		halfWin:  halfWin,
		cutoff:   cutoff,
	}
	if srcRate != targetSampleRate {
		// Pre-pad left history with zeros so sample 0 starts cleanly aligned.
		r.buf = make([]float32, halfWin)
		r.pos = float64(halfWin)
	}
	return r, nil
}

func (r *monoResampler) reset() {
	if r.srcRate == targetSampleRate {
		r.buf = r.buf[:0]
		r.pos = 0
		return
	}
	r.buf = r.buf[:0]
	for range r.halfWin {
		r.buf = append(r.buf, 0)
	}
	r.pos = float64(r.halfWin)
}

// push appends interleaved float32 samples (whole frames) and appends resampled
// 16 kHz mono samples to dst.
func (r *monoResampler) push(dst []float32, interleaved []float32) []float32 {
	frames := len(interleaved) / r.channels
	if frames == 0 {
		return dst
	}
	if r.srcRate == targetSampleRate {
		for i := range frames {
			dst = append(dst, mixFrameMono(interleaved[i*r.channels:(i+1)*r.channels]))
		}
		return dst
	}
	for i := range frames {
		r.buf = append(r.buf, mixFrameMono(interleaved[i*r.channels:(i+1)*r.channels]))
	}
	return r.drain(dst, false)
}

// flush emits remaining buffered tail samples at end of stream.
func (r *monoResampler) flush(dst []float32) []float32 {
	if r.srcRate == targetSampleRate {
		return dst
	}
	endPos := float64(len(r.buf))
	for range r.halfWin + 1 {
		r.buf = append(r.buf, 0)
	}
	dst = r.drainUntil(dst, endPos)
	r.reset()
	return dst
}

func (r *monoResampler) drain(dst []float32, _ bool) []float32 {
	limit := float64(len(r.buf) - r.halfWin - 1)
	if limit <= r.pos {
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

func (r *monoResampler) drainUntil(dst []float32, limit float64) []float32 {
	hw := r.halfWin
	invHW := 1.0 / float64(hw)
	twoPiCutoff := 2.0 * math.Pi * r.cutoff
	for r.pos < limit {
		center := int(math.Floor(r.pos))
		lo := max(0, center-hw+1)
		hi := min(len(r.buf)-1, center+hw)
		var acc, wsum float64
		for i := lo; i <= hi; i++ {
			d := float64(i) - r.pos
			ad := math.Abs(d)
			if ad >= float64(hw) {
				continue
			}
			// Hann-windowed low-pass sinc kernel.
			w := 0.5 * (1.0 + math.Cos(math.Pi*d*invHW))
			var s float64
			if ad < 1e-9 {
				s = 2.0 * r.cutoff
			} else {
				s = math.Sin(twoPiCutoff*d) / (math.Pi * d)
			}
			coeff := w * s
			acc += float64(r.buf[i]) * coeff
			wsum += coeff
		}
		var out float32
		if wsum > 1e-9 {
			out = float32(acc / wsum)
		}
		if math.IsNaN(float64(out)) || math.IsInf(float64(out), 0) {
			out = 0
		} else if out > 1 {
			out = 1
		} else if out < -1 {
			out = -1
		}
		dst = append(dst, out)
		r.pos += r.ratio
	}
	return dst
}

func mixFrameMono(frame []float32) float32 {
	var sum float32
	for _, s := range frame {
		if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) {
			continue
		}
		sum += s
	}
	v := sum / float32(len(frame))
	if v > 1 {
		return 1
	}
	if v < -1 {
		return -1
	}
	return v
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
		if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) {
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
