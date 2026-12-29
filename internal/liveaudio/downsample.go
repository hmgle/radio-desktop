package liveaudio

// 15-tap Hamming-windowed sinc low-pass FIR filter (fc = 7.2 kHz at fs = 48 kHz),
// normalized to unity DC gain for anti-aliased 3:1 decimation to 16 kHz.
const (
	firTapsLen = 15
	firHistLen = firTapsLen - 1 // 14

	firT0 float32 = 0.0011183
	firT1 float32 = -0.0038948
	firT2 float32 = -0.0160349
	firT3 float32 = -0.0203638
	firT4 float32 = 0.0209518
	firT5 float32 = 0.1244978
	firT6 float32 = 0.2445068
	firT7 float32 = 0.2984374
)

// Downsampler performs anti-aliased 3:1 decimation from 48 kHz interleaved
// stereo float32 PCM to 16 kHz mono float32 PCM.
type Downsampler struct {
	history [firHistLen]float32
	monoBuf []float32
	phase   int
}

// NewDownsampler creates a fresh 48 kHz stereo -> 16 kHz mono decimator.
func NewDownsampler() *Downsampler {
	return &Downsampler{}
}

// Reset clears filter state (call after timeline discontinuities / gaps).
func (d *Downsampler) Reset() {
	clear(d.history[:])
	d.phase = 0
}

// ProcessStereoFloat32 appends decimated 16 kHz mono samples into dst[:0] and
// returns the resulting slice. Input should contain a multiple of 3 stereo frames
// (6 float32 samples) so every call produces exactly frames/3 samples.
func (d *Downsampler) ProcessStereoFloat32(stereo []float32, dst []float32) []float32 {
	out := dst[:0]
	frames := len(stereo) / PlaybackChannels
	if frames <= 0 {
		return out
	}

	need := firHistLen + frames
	if cap(d.monoBuf) < need {
		d.monoBuf = make([]float32, need)
	}
	work := d.monoBuf[:need]
	copy(work[:firHistLen], d.history[:])

	_ = stereo[frames*2-1]
	for f := range frames {
		work[firHistLen+f] = (stereo[f*2] + stereo[f*2+1]) * 0.5
	}

	first := DecimationFactor - 1 - d.phase
	if first < frames {
		est := (frames-1-first)/DecimationFactor + 1
		if cap(out) < est {
			out = make([]float32, 0, est)
		}
		for f := first; f < frames; f += DecimationFactor {
			w := work[f : f+firTapsLen]
			_ = w[14]
			acc := w[7]*firT7 +
				(w[6]+w[8])*firT6 +
				(w[5]+w[9])*firT5 +
				(w[4]+w[10])*firT4 +
				(w[3]+w[11])*firT3 +
				(w[2]+w[12])*firT2 +
				(w[1]+w[13])*firT1 +
				(w[0]+w[14])*firT0
			if acc > 1 {
				acc = 1
			} else if acc < -1 {
				acc = -1
			}
			out = append(out, acc)
		}
	}

	copy(d.history[:], work[frames:frames+firHistLen])
	d.phase = (d.phase + frames) % DecimationFactor
	return out
}

// AlignDownDecimation rounds a 48 kHz frame index down to a multiple of 3.
func AlignDownDecimation(frames48k int64) int64 {
	if frames48k <= 0 {
		return 0
	}
	return frames48k - (frames48k % DecimationFactor)
}

// AlignUpDecimation rounds a 48 kHz frame index up to a multiple of 3.
func AlignUpDecimation(frames48k int64) int64 {
	if frames48k <= 0 {
		return 0
	}
	rem := frames48k % DecimationFactor
	if rem == 0 {
		return frames48k
	}
	return frames48k + (DecimationFactor - rem)
}
