package speech

import (
	"math"
	"testing"
)

func makeStereoSine(rate, seconds int) []float32 {
	frames := rate * seconds
	out := make([]float32, frames*2)
	for i := range frames {
		t := float64(i) / float64(rate)
		s := float32(0.5 * math.Sin(2*math.Pi*440*t))
		out[i*2] = s
		out[i*2+1] = -s * 0.5
	}
	return out
}

func BenchmarkMonoResampler(b *testing.B) {
	cases := []struct {
		name     string
		srcRate  int
		channels int
		seconds  int
	}{
		{"48kHz_stereo_15s", 48000, 2, 15},
		{"44.1kHz_stereo_15s", 44100, 2, 15},
		{"22.05kHz_stereo_15s", 22050, 2, 15},
	}
	for _, tc := range cases {
		pcm := makeStereoSine(tc.srcRate, tc.seconds)
		b.Run(tc.name, func(b *testing.B) {
			r, err := newMonoResampler(tc.srcRate, tc.channels)
			if err != nil {
				b.Fatal(err)
			}
			dst := make([]float32, 0, targetSampleRate*tc.seconds+64)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				r.reset()
				out := r.push(dst[:0], pcm)
				out = r.flush(out)
				if len(out) == 0 {
					b.Fatal("empty output")
				}
			}
		})
	}
}
