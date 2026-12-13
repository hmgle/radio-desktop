package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func readPCMFloat32(t *testing.T, p string) []float32 {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read pcm %s: %v", p, err)
	}
	if len(raw)%4 != 0 {
		t.Fatalf("pcm size %d not divisible by 4", len(raw))
	}
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : i*4+4]))
		if math.IsNaN(float64(out[i])) || math.IsInf(float64(out[i]), 0) {
			t.Fatalf("non-finite sample at %d", i)
		}
	}
	return out
}

func rms(samples []float32) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		sum += float64(s) * float64(s)
	}
	return math.Sqrt(sum / float64(len(samples)))
}

func TestMonoResamplerDownsamplesAndAttenuatesAliasing(t *testing.T) {
	// 48 kHz stereo -> 16 kHz mono: 440 Hz tone should pass cleanly, 18 kHz tone should be strongly attenuated.
	rsLow, err := newMonoResampler(48000, 2)
	if err != nil {
		t.Fatal(err)
	}
	inLow := make([]float32, 48000*2)
	for i := range 48000 {
		v := float32(0.8 * math.Sin(2*math.Pi*440*float64(i)/48000.0))
		inLow[i*2] = v
		inLow[i*2+1] = v
	}
	outLow := rsLow.push(nil, inLow)
	outLow = rsLow.flush(outLow)
	if len(outLow) < 15950 || len(outLow) > 16050 {
		t.Fatalf("expected ~16000 resampled frames, got %d", len(outLow))
	}
	if r := rms(outLow[500 : len(outLow)-500]); r < 0.45 {
		t.Fatalf("440 Hz tone unexpectedly attenuated: rms=%f", r)
	}

	rsHigh, err := newMonoResampler(48000, 1)
	if err != nil {
		t.Fatal(err)
	}
	inHigh := make([]float32, 48000)
	for i := range 48000 {
		inHigh[i] = float32(0.8 * math.Sin(2*math.Pi*18000*float64(i)/48000.0))
	}
	outHigh := rsHigh.push(nil, inHigh)
	outHigh = rsHigh.flush(outHigh)
	if r := rms(outHigh[500 : len(outHigh)-500]); r > 0.05 {
		t.Fatalf("18 kHz tone not attenuated enough (aliasing risk): rms=%f", r)
	}

	// Non-finite samples must be sanitized cleanly.
	rs16, err := newMonoResampler(16000, 2)
	if err != nil {
		t.Fatal(err)
	}
	outSan := rs16.push(nil, []float32{float32(math.NaN()), 0.5, float32(math.Inf(1)), -0.5})
	if len(outSan) != 2 || math.IsNaN(float64(outSan[0])) || math.IsInf(float64(outSan[1]), 0) {
		t.Fatalf("expected sanitized finite mono output, got %v", outSan)
	}
}

type panickingAudioDecoder struct{}

func (panickingAudioDecoder) SampleRate() int                 { return 44100 }
func (panickingAudioDecoder) Channels() int                   { return 2 }
func (panickingAudioDecoder) Read([]float32) (int, error)     { panic("boom-read") }
func (panickingAudioDecoder) SetPosition(int64) error         { panic("boom-seek") }
func (panickingAudioDecoder) Len() int64                      { return 44100 * 10 }

func TestDecoderPanicIsolation(t *testing.T) {
	dec := panickingAudioDecoder{}
	if _, err := safeReadMyGo(dec, make([]float32, 64)); err == nil || !strings.Contains(err.Error(), "boom-read") {
		t.Fatalf("expected isolated read panic error, got %v", err)
	}
	if err := safeSetPositionMyGo(dec, 100); err == nil || !strings.Contains(err.Error(), "boom-seek") {
		t.Fatalf("expected isolated seek panic error, got %v", err)
	}
}

func generateFixture(t *testing.T, ffmpegBin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(ffmpegBin, append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v failed: %v (%s)", args, err, string(out))
	}
	return args[len(args)-1]
}

func TestBuiltInDecoderLocalAndRemoteWithoutFFmpeg(t *testing.T) {
	realFfmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to synthesize real codec fixtures")
	}

	tmp := t.TempDir()
	// Create 36s stereo 44.1 kHz audio fixtures across common podcast formats.
	srcArgs := []string{"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100", "-t", "36", "-ac", "2"}
	mp3CBR := generateFixture(t, realFfmpeg, append(append([]string{}, srcArgs...), "-c:a", "libmp3lame", "-b:a", "128k", filepath.Join(tmp, "podcast-cbr.mp3"))...)
	mp3VBR := generateFixture(t, realFfmpeg, append(append([]string{}, srcArgs...), "-c:a", "libmp3lame", "-q:a", "4", filepath.Join(tmp, "podcast-vbr.mp3"))...)
	m4aFast := generateFixture(t, realFfmpeg, append(append([]string{}, srcArgs...), "-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", filepath.Join(tmp, "podcast-fast.m4a"))...)
	m4aTail := generateFixture(t, realFfmpeg, append(append([]string{}, srcArgs...), "-c:a", "aac", "-b:a", "128k", filepath.Join(tmp, "podcast-tail.m4a"))...)
	wavFile := generateFixture(t, realFfmpeg, append(append([]string{}, srcArgs...), "-c:a", "pcm_s16le", filepath.Join(tmp, "podcast.wav"))...)
	oggFile := generateFixture(t, realFfmpeg, append(append([]string{}, srcArgs...), "-c:a", "libvorbis", filepath.Join(tmp, "podcast.ogg"))...)
	flacFile := generateFixture(t, realFfmpeg, append(append([]string{}, srcArgs...), "-c:a", "flac", filepath.Join(tmp, "podcast.flac"))...)

	// Explicitly poison FfmpegPath so any unintended FFmpeg call fails loudly.
	noFfmpegCfg := Config{
		DataDir:    t.TempDir(),
		FfmpegPath: filepath.Join(tmp, "nonexistent-ffmpeg"),
	}

	// 1. Local file decoding across all supported built-in formats.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"local-mp3-cbr", mp3CBR},
		{"local-mp3-vbr", mp3VBR},
		{"local-m4a-faststart", m4aFast},
		{"local-m4a-end-moov", m4aTail},
		{"local-wav", wavFile},
		{"local-ogg-vorbis", oggFile},
		{"local-flac", flacFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dec, err := OpenWindowDecoder(context.Background(), noFfmpegCfg, tc.path)
			if err != nil {
				t.Fatalf("OpenWindowDecoder(%s): %v", tc.name, err)
			}
			defer dec.Close()

			// Contiguous window 0 [0..16s] and window 1 [14s..31s] (with 1s overlap).
			c0, err := dec.DecodeWindow(context.Background(), 0, 16_000)
			if err != nil {
				t.Fatalf("window 0: %v", err)
			}
			defer c0.Close()
			if c0.DurationMs < 15_900 || c0.ReachedEOF {
				t.Fatalf("window 0 unexpected duration=%d eof=%v", c0.DurationMs, c0.ReachedEOF)
			}
			if r := rms(readPCMFloat32(t, c0.Path)); r < 0.04 {
				t.Fatalf("window 0 unexpected silent rms=%f", r)
			}

			c1, err := dec.DecodeWindow(context.Background(), 14_000, 17_000)
			if err != nil {
				t.Fatalf("window 1: %v", err)
			}
			defer c1.Close()
			if c1.DurationMs < 16_900 || c1.ReachedEOF {
				t.Fatalf("window 1 unexpected duration=%d eof=%v", c1.DurationMs, c1.ReachedEOF)
			}

			// Tail window [29s..46s] should hit genuine EOF around 36s (~7s decoded).
			cTail, err := dec.DecodeWindow(context.Background(), 29_000, 17_000)
			if err != nil {
				t.Fatalf("tail window: %v", err)
			}
			defer cTail.Close()
			if !cTail.ReachedEOF || cTail.DurationMs < 6_500 || cTail.DurationMs > 7_500 {
				t.Fatalf("tail window unexpected duration=%d eof=%v", cTail.DurationMs, cTail.ReachedEOF)
			}

			// Random backward seek back to [5s..9s].
			cBack, err := dec.DecodeWindow(context.Background(), 5_000, 4_000)
			if err != nil {
				t.Fatalf("backward seek: %v", err)
			}
			defer cBack.Close()
			if cBack.DurationMs < 3_900 || cBack.ReachedEOF {
				t.Fatalf("backward seek unexpected duration=%d eof=%v", cBack.DurationMs, cBack.ReachedEOF)
			}
		})
	}

	// 2. Remote HTTP Range decoding for MP3 (CBR & VBR) and M4A (faststart & end-moov),
	// verifying NO full-file download on jump seek and stream reuse on contiguous windows.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"remote-range-mp3-cbr", mp3CBR},
		{"remote-range-mp3-vbr", mp3VBR},
		{"remote-range-m4a-faststart", m4aFast},
		{"remote-range-m4a-end-moov", m4aTail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			var bytesServed atomic.Int64
			var reqCount atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqCount.Add(1)
				rng := r.Header.Get("Range")
				if strings.HasPrefix(rng, "bytes=") {
					spec := strings.TrimPrefix(rng, "bytes=")
					parts := strings.SplitN(spec, "-", 2)
					start, err := strconv.ParseInt(parts[0], 10, 64)
					if err != nil || start < 0 || start >= int64(len(data)) {
						w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
						return
					}
					end := int64(len(data)) - 1
					if parts[1] != "" {
						if e, err := strconv.ParseInt(parts[1], 10, 64); err == nil && e < end {
							end = e
						}
					}
					slice := data[start : end+1]
					w.Header().Set("Accept-Ranges", "bytes")
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
					w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
					w.WriteHeader(http.StatusPartialContent)
					n, _ := w.Write(slice)
					bytesServed.Add(int64(n))
					return
				}
				w.WriteHeader(http.StatusOK)
				n, _ := w.Write(data)
				bytesServed.Add(int64(n))
			}))
			defer srv.Close()

			dec, err := OpenWindowDecoder(context.Background(), noFfmpegCfg, srv.URL+"/"+tc.name)
			if err != nil {
				t.Fatalf("OpenWindowDecoder(%s): %v", tc.name, err)
			}
			defer dec.Close()

			// Jump directly to 20s and decode 4s.
			cJump, err := dec.DecodeWindow(context.Background(), 20_000, 4_000)
			if err != nil {
				t.Fatalf("jump window: %v", err)
			}
			defer cJump.Close()
			if cJump.DurationMs < 3_900 || cJump.ReachedEOF {
				t.Fatalf("jump window duration=%d eof=%v", cJump.DurationMs, cJump.ReachedEOF)
			}
			if r := rms(readPCMFloat32(t, cJump.Path)); r < 0.04 {
				t.Fatalf("jump window silent rms=%f", r)
			}
			// Verify contiguous next window [23s..27s] reuses open stream/cache with minimal extra HTTP traffic.
			reqsBefore := reqCount.Load()
			cCont, err := dec.DecodeWindow(context.Background(), 23_000, 4_000)
			if err != nil {
				t.Fatalf("contiguous window: %v", err)
			}
			defer cCont.Close()
			if cCont.DurationMs < 3_900 {
				t.Fatalf("contiguous window short duration=%d", cCont.DurationMs)
			}
			if strings.Contains(tc.name, "mp3") && reqCount.Load() != reqsBefore {
				t.Fatalf("expected remote MP3 contiguous window to reuse open stream (reqs %d -> %d)", reqsBefore, reqCount.Load())
			}
			// For M4A, verify we did NOT read the whole file on a single jump + contiguous window.
			if strings.Contains(tc.name, "m4a") && bytesServed.Load() >= int64(len(data)) {
				t.Fatalf("expected M4A range decode to fetch less than full file (%d >= %d)", bytesServed.Load(), len(data))
			}
		})
	}

	// 3. No-Range remote server (always 200 OK) for MP3 and M4A: sequential + seek + spool cleanup.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"remote-norange-mp3", mp3CBR},
		{"remote-norange-m4a", m4aFast},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
			}))
			defer srv.Close()

			cfg := Config{DataDir: t.TempDir(), FfmpegPath: filepath.Join(tmp, "nonexistent-ffmpeg")}
			dec, err := OpenWindowDecoder(context.Background(), cfg, srv.URL+"/"+tc.name)
			if err != nil {
				t.Fatalf("OpenWindowDecoder no-range: %v", err)
			}
			c0, err := dec.DecodeWindow(context.Background(), 0, 5_000)
			if err != nil {
				_ = dec.Close()
				t.Fatalf("no-range window 0: %v", err)
			}
			c0.Close()
			c1, err := dec.DecodeWindow(context.Background(), 10_000, 4_000)
			if err != nil {
				_ = dec.Close()
				t.Fatalf("no-range jump window: %v", err)
			}
			c1.Close()
			if err := dec.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			// Spool temp file must be cleaned up on Close.
			entries, _ := os.ReadDir(TempDir(cfg.DataDir))
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "captions-spool-") {
					t.Fatalf("expected spool file cleaned up on Close, found %s", e.Name())
				}
			}
		})
	}
}

func TestBuiltInDecoderDoesNotTreatNetworkErrorAsEOFAndCancelsPromptly(t *testing.T) {
	realFfmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to synthesize fixture")
	}
	tmp := t.TempDir()
	m4aPath := generateFixture(t, realFfmpeg, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100", "-t", "30", "-ac", "2", "-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", filepath.Join(tmp, "ep.m4a"))
	data, err := os.ReadFile(m4aPath)
	if err != nil {
		t.Fatal(err)
	}

	// Part A: Server serves initial header range, then returns 500 on later ranges -> MUST error, never ReachedEOF!
	var failSubsequent atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failSubsequent.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		rng := r.Header.Get("Range")
		spec := strings.TrimPrefix(rng, "bytes=")
		parts := strings.SplitN(spec, "-", 2)
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end := int64(len(data)) - 1
		if len(parts) == 2 && parts[1] != "" {
			if e, err := strconv.ParseInt(parts[1], 10, 64); err == nil && e < end {
				end = e
			}
		}
		slice := data[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(slice)
	}))
	defer srv.Close()

	cfg := Config{DataDir: t.TempDir(), FfmpegPath: filepath.Join(tmp, "nonexistent-ffmpeg")}
	dec, err := OpenWindowDecoder(context.Background(), cfg, srv.URL+"/ep.m4a")
	if err != nil {
		t.Fatalf("OpenWindowDecoder: %v", err)
	}
	defer dec.Close()

	failSubsequent.Store(true)
	chunk, err := dec.DecodeWindow(context.Background(), 20_000, 5_000)
	if err == nil {
		chunk.Close()
		t.Fatalf("expected non-EOF HTTP 500 error, got chunk=%+v", chunk)
	}
	if errors.Is(err, ErrFfmpeg) {
		t.Fatalf("HTTP 500 should not silently become ErrFfmpeg, got %v", err)
	}

	// Part B: Stalled remote MP3 stream cancels promptly when ctx is canceled.
	mp3Path := generateFixture(t, realFfmpeg, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100", "-t", "20", "-ac", "1", "-c:a", "libmp3lame", "-b:a", "128k", filepath.Join(tmp, "slow.mp3"))
	mp3Data, err := os.ReadFile(mp3Path)
	if err != nil {
		t.Fatal(err)
	}
	stallSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		if strings.Contains(rng, "0-65535") {
			end := min(65535, len(mp3Data)-1)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", end, len(mp3Data)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(mp3Data[:end+1])
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(mp3Data)-1, len(mp3Data)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(mp3Data[:2048])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer stallSrv.Close()

	mp3Dec, err := OpenWindowDecoder(context.Background(), cfg, stallSrv.URL+"/slow.mp3")
	if err != nil {
		t.Fatalf("OpenWindowDecoder slow mp3: %v", err)
	}
	defer mp3Dec.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = mp3Dec.DecodeWindow(ctx, 0, 10_000)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancel on stalled stream, got %v", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatalf("cancellation took too long: %v", time.Since(started))
	}
}

func TestBuiltInDecoderFallsBackToFFmpegForUnsupportedFormats(t *testing.T) {
	realFfmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to test Opus/HLS fallback")
	}
	tmp := t.TempDir()
	// Ogg Opus is not handled by built-in Vorbis decoder -> exercises FFmpeg fallback.
	opusPath := generateFixture(t, realFfmpeg, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "3", "-ac", "1", "-c:a", "libopus", filepath.Join(tmp, "sample.opus"))

	// Without FFmpeg, unsupported Opus returns ErrFfmpeg clearly.
	noFfmpegCfg := Config{DataDir: t.TempDir(), FfmpegPath: filepath.Join(tmp, "missing-ffmpeg")}
	if _, err := OpenWindowDecoder(context.Background(), noFfmpegCfg, opusPath); !errors.Is(err, ErrFfmpeg) {
		t.Fatalf("expected ErrFfmpeg for Opus without ffmpeg, got %v", err)
	}

	// With FFmpeg available, Opus transparently falls back and decodes cleanly.
	withFfmpegCfg := Config{DataDir: t.TempDir(), FfmpegPath: realFfmpeg}
	dec, err := OpenWindowDecoder(context.Background(), withFfmpegCfg, opusPath)
	if err != nil {
		t.Fatalf("expected FFmpeg fallback for Opus, got %v", err)
	}
	defer dec.Close()
	chunk, err := dec.DecodeWindow(context.Background(), 0, 2_000)
	if err != nil {
		t.Fatalf("Opus fallback DecodeWindow: %v", err)
	}
	defer chunk.Close()
	if chunk.DurationMs < 1_900 || rms(readPCMFloat32(t, chunk.Path)) < 0.04 {
		t.Fatalf("unexpected Opus fallback output: dur=%d", chunk.DurationMs)
	}

	// HLS playlist URL without FFmpeg must return ErrFfmpeg immediately.
	hlsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n"))
	}))
	defer hlsSrv.Close()
	if _, err := OpenWindowDecoder(context.Background(), noFfmpegCfg, hlsSrv.URL+"/stream"); !errors.Is(err, ErrFfmpeg) {
		t.Fatalf("expected ErrFfmpeg for HLS without ffmpeg, got %v", err)
	}
	// Verify #EXTM3U body sniff even without mpegurl Content-Type.
	if !looksLikeHLSPlaylist(bytes.Join([][]byte{{0xef, 0xbb, 0xbf}, []byte("#EXTM3U\n")}, nil)) {
		t.Fatalf("expected BOM-prefixed #EXTM3U detected as HLS")
	}
}
