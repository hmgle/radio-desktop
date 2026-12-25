package liveaudio

// 15-tap Hamming-windowed sinc low-pass FIR filter (fc = 7.2 kHz at fs = 48 kHz),
// normalized to unity DC gain for anti-aliased 3:1 decimation to 16 kHz.
var firTaps = [15]float32{
	0.0011183,
	-0.0038948,
	-0.0160349,
	-0.0203638,
	0.0209518,
	0.1244978,
	0.2445068,
	0.2984374,
	0.2445068,
	0.1244978,
	0.0209518,
	-0.0203638,
	-0.0160349,
	-0.0038948,
	0.0011183,
}

// Downsampler performs anti-aliased 3:1 decimation from 48 kHz interleaved
// stereo float32 PCM to 16 kHz mono float32 PCM.
type Downsampler struct {
	history [len(firTaps)]float32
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
	for f := 0; f < frames; f++ {
		l := stereo[f*2]
		r := stereo[f*2+1]
		mono := (l + r) * 0.5
		copy(d.history[:], d.history[1:])
		d.history[len(firTaps)-1] = mono
		d.phase++
		if d.phase == DecimationFactor {
			d.phase = 0
			var acc float32
			for i, tap := range firTaps {
				acc += d.history[i] * tap
			}
			if acc > 1 {
				acc = 1
			} else if acc < -1 {
				acc = -1
			}
			out = append(out, acc)
		}
	}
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
