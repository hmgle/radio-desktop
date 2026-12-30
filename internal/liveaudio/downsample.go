package liveaudio

const (
	firTapsLen         = 15
	firHistLen         = firTapsLen - 1
	firT0      float32 = 0.0011183
	firT1      float32 = -0.0038948
	firT2      float32 = -0.0160349
	firT3      float32 = -0.0203638
	firT4      float32 = 0.0209518
	firT5      float32 = 0.1244978
	firT6      float32 = 0.2445068
	firT7      float32 = 0.2984374
)

type Downsampler struct {
	history [firHistLen]float32
	monoBuf []float32
	phase   int
}

func NewDownsampler() *Downsampler { return &Downsampler{} }
func (d *Downsampler) Reset()      { clear(d.history[:]); d.phase = 0 }

func (d *Downsampler) ProcessStereoFloat32(stereo, dst []float32) []float32 {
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
	if first := DecimationFactor - 1 - d.phase; first < frames {
		if est := (frames-1-first)/DecimationFactor + 1; cap(out) < est {
			out = make([]float32, 0, est)
		}
		for f := first; f < frames; f += DecimationFactor {
			w := work[f : f+firTapsLen]
			_ = w[14]
			acc := w[7]*firT7 + (w[6]+w[8])*firT6 + (w[5]+w[9])*firT5 + (w[4]+w[10])*firT4 +
				(w[3]+w[11])*firT3 + (w[2]+w[12])*firT2 + (w[1]+w[13])*firT1 + (w[0]+w[14])*firT0
			out = append(out, min(float32(1), max(float32(-1), acc)))
		}
	}
	copy(d.history[:], work[frames:frames+firHistLen])
	d.phase = (d.phase + frames) % DecimationFactor
	return out
}

func AlignDownDecimation(frames48k int64) int64 {
	return max(int64(0), frames48k) / DecimationFactor * DecimationFactor
}

func AlignUpDecimation(frames48k int64) int64 {
	if frames48k <= 0 {
		return 0
	}
	return (frames48k + DecimationFactor - 1) / DecimationFactor * DecimationFactor
}
