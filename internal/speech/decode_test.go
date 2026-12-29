package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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
	"testing/synctest"
	"time"
)

func readChunkSamples(t *testing.T, ch *DecodedChunk) []float32 {
	t.Helper()
	if len(ch.Samples) > 0 {
		for i, v := range ch.Samples {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				t.Fatalf("non-finite sample at %d", i)
			}
		}
		return ch.Samples
	}
	raw, err := os.ReadFile(ch.Path)
	if err != nil {
		t.Fatalf("read pcm %s: %v", ch.Path, err)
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

func (panickingAudioDecoder) SampleRate() int             { return 44100 }
func (panickingAudioDecoder) Channels() int               { return 2 }
func (panickingAudioDecoder) Read([]float32) (int, error) { panic("boom-read") }
func (panickingAudioDecoder) SetPosition(int64) error     { panic("boom-seek") }
func (panickingAudioDecoder) Len() int64                  { return 44100 * 10 }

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
			if r := rms(readChunkSamples(t, c0)); r < 0.04 {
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
			if r := rms(readChunkSamples(t, cJump)); r < 0.04 {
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
			w.Header().Set("Content-Length", strconv.Itoa(end+1))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(mp3Data[:end+1])
			return
		}
		var from int
		_, _ = fmt.Sscanf(rng, "bytes=%d-", &from)
		if from < 0 || from >= len(mp3Data) {
			from = 0
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, len(mp3Data)-1, len(mp3Data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(mp3Data)-from))
		w.WriteHeader(http.StatusPartialContent)
		writeLen := min(2048, len(mp3Data)-from)
		_, _ = w.Write(mp3Data[from : from+writeLen])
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
	if chunk.DurationMs < 1_900 || rms(readChunkSamples(t, chunk)) < 0.04 {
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

func TestHTTPRangeIntegrityCappedTruncatedStallAndRedaction(t *testing.T) {
	realFfmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to synthesize codec fixtures")
	}
	tmp := t.TempDir()
	mp3Path := generateFixture(t, realFfmpeg, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100", "-t", "24", "-ac", "2", "-c:a", "libmp3lame", "-b:a", "128k", filepath.Join(tmp, "cap.mp3"))
	m4aPath := generateFixture(t, realFfmpeg, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100", "-t", "24", "-ac", "2", "-c:a", "aac", "-b:a", "128k", "-movflags", "+faststart", filepath.Join(tmp, "cap.m4a"))
	mp3Data, err := os.ReadFile(mp3Path)
	if err != nil {
		t.Fatal(err)
	}
	m4aData, err := os.ReadFile(m4aPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{DataDir: t.TempDir(), FfmpegPath: filepath.Join(tmp, "missing-ffmpeg")}

	// 1. Valid capped 206 responses (64 KiB cap for MP3, 16 KiB < rangeBlockSize for M4A)
	// MUST transparently continue and decode the full 16s window without false EOF.
	for _, tc := range []struct {
		name string
		data []byte
		cap  int
	}{
		{"mp3-64k-cap", mp3Data, 64 * 1024},
		{"m4a-16k-cap", m4aData, 16 * 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var from int
				_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from)
				if from >= len(tc.data) {
					w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
					return
				}
				end := min(len(tc.data), from+tc.cap)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, end-1, len(tc.data)))
				w.Header().Set("Content-Length", strconv.Itoa(end-from))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(tc.data[from:end])
			}))
			defer srv.Close()

			ch, err := DecodeChunk(context.Background(), cfg, srv.URL+"/"+tc.name, 0, 16_000)
			if err != nil {
				t.Fatalf("capped 206 decode failed: %v", err)
			}
			defer ch.Close()
			if ch.ReachedEOF || ch.DurationMs < 15_900 {
				t.Fatalf("expected full 16s non-EOF chunk, got dur=%d eof=%v", ch.DurationMs, ch.ReachedEOF)
			}
		})
	}

	// 2. Truncated 206 (declares full remaining length, disconnects after 64 KiB)
	// MUST return a non-EOF network error and NEVER report ReachedEOF or ErrFfmpeg.
	t.Run("truncated-206-mp3", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var from int
			_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-", &from)
			if from >= len(mp3Data) {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			declEnd := min(len(mp3Data), from+65536)
			if strings.HasSuffix(r.Header.Get("Range"), "-") {
				declEnd = len(mp3Data)
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, declEnd-1, len(mp3Data)))
			w.Header().Set("Content-Length", strconv.Itoa(declEnd-from))
			w.WriteHeader(http.StatusPartialContent)
			writeEnd := min(declEnd, from+65536)
			_, _ = w.Write(mp3Data[from:writeEnd])
		}))
		defer srv.Close()

		ch, err := DecodeChunk(context.Background(), cfg, srv.URL+"/show.mp3?token=secret999", 0, 16_000)
		if err == nil {
			ch.Close()
			t.Fatalf("expected truncation error, got chunk dur=%d eof=%v", ch.DurationMs, ch.ReachedEOF)
		}
		if errors.Is(err, ErrFfmpeg) {
			t.Fatalf("truncated network stream must not report ErrFfmpeg: %v", err)
		}
		if strings.Contains(err.Error(), "secret999") {
			t.Fatalf("error leaked URL secret: %v", err)
		}
	})

	// 3. Truncated 200 OK (declares Content-Length, closes after 5%) MUST fail as network error.
	t.Run("truncated-200-ok", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(mp3Data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(mp3Data[:len(mp3Data)/20])
		}))
		defer srv.Close()

		ch, err := DecodeChunk(context.Background(), cfg, srv.URL+"/show.mp3?key=leakme", 0, 16_000)
		if err == nil {
			ch.Close()
			t.Fatalf("expected truncated 200 error, got dur=%d eof=%v", ch.DurationMs, ch.ReachedEOF)
		}
		if errors.Is(err, ErrFfmpeg) {
			t.Fatalf("truncated 200 must not report ErrFfmpeg: %v", err)
		}
		if strings.Contains(err.Error(), "leakme") {
			t.Fatalf("error leaked query parameter: %v", err)
		}
	})

	// 4. Mismatched Content-Range start or changed total MUST fail cleanly (not EOF, not ErrFfmpeg).
	t.Run("mismatched-content-range", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if n == 1 {
				end := min(65535, len(mp3Data)-1)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", end, len(mp3Data)))
				w.Header().Set("Content-Length", strconv.Itoa(end+1))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(mp3Data[:end+1])
				return
			}
			// Return wrong total size on second request.
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 65536-%d/%d", len(mp3Data)-1, len(mp3Data)+1234))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(mp3Data[65536:])
		}))
		defer srv.Close()

		ch, err := DecodeChunk(context.Background(), cfg, srv.URL+"/changed.mp3", 0, 16_000)
		if err == nil {
			ch.Close()
			t.Fatalf("expected Content-Range total mismatch error, got dur=%d eof=%v", ch.DurationMs, ch.ReachedEOF)
		}
		if errors.Is(err, ErrFfmpeg) {
			t.Fatalf("Content-Range mismatch must not report ErrFfmpeg: %v", err)
		}
	})

	// 5. Idle body read stall watchdog triggers ErrTimeout even when caller ctx has a long deadline.
	t.Run("body-stall-timeout", func(t *testing.T) {
		prev := httpMediaReadTimeout
		httpMediaReadTimeout = 150 * time.Millisecond
		t.Cleanup(func() { httpMediaReadTimeout = prev })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		started := time.Now()
		_, err := DecodeChunk(ctx, cfg, srv.URL+"/stalled.mp3?token=hidden", 0, 16_000)
		elapsed := time.Since(started)
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("expected ErrTimeout on stalled body read, got %v (elapsed=%v)", err, elapsed)
		}
		if errors.Is(err, ErrFfmpeg) {
			t.Fatalf("body stall timeout must not report ErrFfmpeg: %v", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("body stall watchdog took too long: %v", elapsed)
		}
		if strings.Contains(err.Error(), "hidden") {
			t.Fatalf("timeout error leaked query string: %v", err)
		}
	})

	// 6. RedactURLs must strip secrets even from Go net/http quoted URL errors.
	t.Run("url-redaction-on-dial-error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedURL := srv.URL + "/ep.mp3?sig=topsecret123"
		srv.Close()

		_, err := OpenWindowDecoder(context.Background(), cfg, closedURL)
		if err == nil {
			t.Fatalf("expected dial error on closed server")
		}
		if errors.Is(err, ErrFfmpeg) {
			t.Fatalf("dial error must not report ErrFfmpeg: %v", err)
		}
		if strings.Contains(err.Error(), "topsecret123") {
			t.Fatalf("dial error leaked URL secret: %v", err)
		}
	})
}

// dominantFreqHz selects the strongest tone among candidates using Goertzel power.
func dominantFreqHz(samples []float32, candidates []float64) float64 {
	bestFreq := 0.0
	bestPower := -1.0
	for _, freq := range candidates {
		w := 2.0 * math.Pi * freq / float64(targetSampleRate)
		coeff := 2.0 * math.Cos(w)
		var s0, s1, s2 float64
		for _, x := range samples {
			s0 = float64(x) + coeff*s1 - s2
			s2 = s1
			s1 = s0
		}
		power := s1*s1 + s2*s2 - coeff*s1*s2
		if power > bestPower {
			bestPower = power
			bestFreq = freq
		}
	}
	return bestFreq
}

func TestProgressiveOverlapAndAccurateVBRNoTOCSeeking(t *testing.T) {
	realFfmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg required to synthesize non-uniform multi-tone fixtures")
	}
	tmp := t.TempDir()

	// Build a 50s non-uniform audio track: each 5-second band has a distinct tone
	// (300, 500, 700, 900, 1100, 1300, 1500, 1700, 1900, 2100 Hz) so any timing
	// drift > ~250ms immediately mismatches the expected frequency band.
	bandFreqs := []float64{300, 500, 700, 900, 1100, 1300, 1500, 1700, 1900, 2100}
	var ffArgs []string
	var concatInputs strings.Builder
	for i, freq := range bandFreqs {
		ffArgs = append(ffArgs, "-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=%.0f:sample_rate=44100:duration=5", freq))
		fmt.Fprintf(&concatInputs, "[%d:a]", i)
	}
	filter := fmt.Sprintf("%sconcat=n=%d:v=0:a=1[a]", concatInputs.String(), len(bandFreqs))
	baseWav := generateFixture(t, realFfmpeg, append(ffArgs, "-filter_complex", filter, "-map", "[a]", "-ac", "2", filepath.Join(tmp, "tones.wav"))...)

	vbrXing := generateFixture(t, realFfmpeg, "-i", baseWav, "-c:a", "libmp3lame", "-q:a", "4", filepath.Join(tmp, "vbr-xing.mp3"))
	vbrNoTOC := generateFixture(t, realFfmpeg, "-i", baseWav, "-c:a", "libmp3lame", "-q:a", "4", "-write_xing", "0", filepath.Join(tmp, "vbr-notoc.mp3"))
	cbrMP3 := generateFixture(t, realFfmpeg, "-i", baseWav, "-c:a", "libmp3lame", "-b:a", "128k", filepath.Join(tmp, "cbr.mp3"))

	cfg := Config{DataDir: t.TempDir(), FfmpegPath: filepath.Join(tmp, "missing-ffmpeg")}

	assertBandAt := func(t *testing.T, chunk *DecodedChunk, absTimeMs int64) {
		t.Helper()
		samples := readChunkSamples(t, chunk)
		relMs := absTimeMs - chunk.StartMs
		lo := int((relMs - 200) * targetSampleRate / 1000)
		hi := int((relMs + 200) * targetSampleRate / 1000)
		if lo < 0 || hi > len(samples) || hi <= lo {
			t.Fatalf("probe time %dms outside chunk [%d..%d ms]", absTimeMs, chunk.StartMs, chunk.StartMs+chunk.DurationMs)
		}
		bandIdx := int(absTimeMs / 5000)
		want := bandFreqs[bandIdx]
		got := dominantFreqHz(samples[lo:hi], bandFreqs)
		if got != want {
			t.Fatalf("at %dms (chunk start=%dms): dominant freq = %.0f Hz, want %.0f Hz", absTimeMs, chunk.StartMs, got, want)
		}
	}

	for _, fix := range []struct {
		name string
		path string
	}{
		{"vbr-xing", vbrXing},
		{"vbr-notoc", vbrNoTOC},
		{"cbr", cbrMP3},
	} {
		data, err := os.ReadFile(fix.path)
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"range", "norange"} {
			t.Run(fix.name+"-"+mode, func(t *testing.T) {
				var reqs atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					reqs.Add(1)
					if mode == "norange" {
						r.Header.Del("Range")
					}
					http.ServeContent(w, r, fix.name+".mp3", time.Time{}, bytes.NewReader(data))
				}))
				defer srv.Close()

				// A. Contiguous real progressive windows with 2s overlap:
				// [0,16s], [14s,31s], [29s,46s], [44s,61s] (EOF at 50s), plus past-EOF [55s,72s].
				dec, err := OpenWindowDecoder(context.Background(), cfg, srv.URL+"/"+fix.name+".mp3")
				if err != nil {
					t.Fatalf("OpenWindowDecoder: %v", err)
				}
				defer dec.Close()

				type winSpec struct {
					startMs int64
					durMs   int64
					probes  []int64
					wantEOF bool
					minDur  int64
					maxDur  int64
				}
				windows := []winSpec{
					{0, 16_000, []int64{1000, 6000, 11000, 15500}, false, 15_900, 16_000},
					{14_000, 17_000, []int64{14500, 16000, 21000, 26000, 30500}, false, 16_900, 17_000},
					{29_000, 17_000, []int64{29500, 31000, 36000, 41000, 45500}, false, 16_900, 17_000},
					{44_000, 17_000, []int64{44500, 46000, 49000}, true, 5_700, 6_300},
				}
				var reqsAfterWin0 int32
				for i, w := range windows {
					ch, err := dec.DecodeWindow(context.Background(), w.startMs, w.durMs)
					if err != nil {
						t.Fatalf("window %d (%dms): %v", i, w.startMs, err)
					}
					if ch.ReachedEOF != w.wantEOF || ch.DurationMs < w.minDur || ch.DurationMs > w.maxDur {
						ch.Close()
						t.Fatalf("window %d (%dms): dur=%d eof=%v, want dur in [%d,%d] eof=%v",
							i, w.startMs, ch.DurationMs, ch.ReachedEOF, w.minDur, w.maxDur, w.wantEOF)
					}
					for _, p := range w.probes {
						assertBandAt(t, ch, p)
					}
					ch.Close()
					if i == 0 {
						reqsAfterWin0 = reqs.Load()
					}
				}
				// All subsequent contiguous 2s-overlap windows MUST reuse the open stream with 0 new requests!
				if got := reqs.Load(); got != reqsAfterWin0 {
					t.Fatalf("contiguous 2s-overlap windows re-opened HTTP stream: reqs %d -> %d", reqsAfterWin0, got)
				}

				// Seeking past EOF must immediately return empty EOF with 0 extra HTTP requests.
				chPast, err := dec.DecodeWindow(context.Background(), 55_000, 17_000)
				if err != nil {
					t.Fatalf("past-EOF window: %v", err)
				}
				chPast.Close()
				if !chPast.ReachedEOF || chPast.DurationMs != 0 {
					t.Fatalf("expected empty EOF past end, got dur=%d eof=%v", chPast.DurationMs, chPast.ReachedEOF)
				}
				if got := reqs.Load(); got != reqsAfterWin0 {
					t.Fatalf("past-EOF window issued extra HTTP request: %d -> %d", reqsAfterWin0, got)
				}

				// Backward jump / backfill to [14s..31s] must hit exact content.
				chBack, err := dec.DecodeWindow(context.Background(), 14_000, 17_000)
				if err != nil {
					t.Fatalf("backward seek 14s: %v", err)
				}
				assertBandAt(t, chBack, 14500)
				assertBandAt(t, chBack, 16000)
				assertBandAt(t, chBack, 26000)
				chBack.Close()

				// B. Fresh decoder: direct forward jump to tail [44s..61s], then backfill to [0..16s].
				decJump, err := OpenWindowDecoder(context.Background(), cfg, srv.URL+"/"+fix.name+".mp3")
				if err != nil {
					t.Fatalf("OpenWindowDecoder jump: %v", err)
				}
				defer decJump.Close()

				chTail, err := decJump.DecodeWindow(context.Background(), 44_000, 17_000)
				if err != nil {
					t.Fatalf("direct jump to 44s: %v", err)
				}
				if !chTail.ReachedEOF || chTail.DurationMs < 5_700 || chTail.DurationMs > 6_300 {
					chTail.Close()
					t.Fatalf("direct jump 44s unexpected dur=%d eof=%v", chTail.DurationMs, chTail.ReachedEOF)
				}
				assertBandAt(t, chTail, 44500)
				assertBandAt(t, chTail, 46000)
				assertBandAt(t, chTail, 49000)
				chTail.Close()

				chFill, err := decJump.DecodeWindow(context.Background(), 0, 16_000)
				if err != nil {
					t.Fatalf("backfill 0s after jump: %v", err)
				}
				assertBandAt(t, chFill, 1000)
				assertBandAt(t, chFill, 6000)
				assertBandAt(t, chFill, 11000)
				assertBandAt(t, chFill, 15500)
				chFill.Close()
			})
		}
	}
}

func TestReadBodyOnceTimeoutWithSuccessfulRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, writer := io.Pipe()
		defer writer.Close()
		// Let the timeout win, then deliver a successful read before Close.
		cancel := func() { _, _ = writer.Write([]byte("x")) }
		var buf [1]byte
		n, err := readBodyOnce(t.Context(), body, cancel, buf[:])
		if n != 1 || buf[0] != 'x' || !errors.Is(err, ErrTimeout) {
			t.Fatalf("read = %d, %q, %v", n, buf, err)
		}
	})
}

func TestReadBodyOnceSuccessDisarmsWatchdogs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		body := io.NopCloser(strings.NewReader("ok"))
		var aborted atomic.Bool
		n, err := readBodyOnce(ctx, body, func() { aborted.Store(true) }, make([]byte, 2))
		cancel()
		time.Sleep(httpMediaReadTimeout + time.Second)
		synctest.Wait()
		if err != nil || n != 2 || aborted.Load() {
			t.Fatalf("read = %d, %v, aborted = %v", n, err, aborted.Load())
		}
	})
}

func makeSyntheticMP3(numFrames int, withXingTOC bool) []byte {
	// MPEG1 Layer III, 128 kbps, 44.1 kHz, stereo, no CRC, no padding -> 417 bytes/frame (~26.122ms/frame).
	const frameSize = 417
	var frame [frameSize]byte
	frame[0] = 0xff
	frame[1] = 0xfb
	frame[2] = 0x90
	frame[3] = 0x00

	totalFrames := numFrames
	if withXingTOC {
		totalFrames++
	}
	out := make([]byte, 0, totalFrames*frameSize)
	if withXingTOC {
		var xing [frameSize]byte
		copy(xing[:4], frame[:4])
		// MPEG1 stereo sideInfo = 32 bytes -> Xing tag at offset 4 + 32 = 36.
		copy(xing[36:40], "Xing")
		binary.BigEndian.PutUint32(xing[40:44], 0x07) // frames + bytes + TOC
		binary.BigEndian.PutUint32(xing[44:48], uint32(numFrames))
		binary.BigEndian.PutUint32(xing[48:52], uint32(numFrames*frameSize))
		for i := range 100 {
			xing[52+i] = byte(i * 256 / 100)
		}
		out = append(out, xing[:]...)
	}
	for range numFrames {
		out = append(out, frame[:]...)
	}
	return out
}

func TestRemoteMP3FastRangeSeekByteReduction(t *testing.T) {
	// 32,000 frames @ 44.1kHz (~836s, ~13.3 MiB). Seeking to 760s (~91%) should
	// jump directly via HTTP Range instead of scanning 12+ MiB linearly.
	for _, tc := range []struct {
		name    string
		xingTOC bool
	}{
		{"cbr", false},
		{"xing-toc", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := makeSyntheticMP3(32_000, tc.xingTOC)
			var bytesServed atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				// Cap each 206 response at 64 KiB so loopback TCP kernel send buffers
				// do not inflate bytesServed past what the decoder actually consumes.
				end = min(end, start+64*1024-1)
				slice := data[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				n, _ := w.Write(slice)
				bytesServed.Add(int64(n))
			}))
			defer srv.Close()

			cfg := Config{DataDir: t.TempDir(), FfmpegPath: filepath.Join(t.TempDir(), "missing-ffmpeg")}
			dec, err := OpenWindowDecoder(context.Background(), cfg, srv.URL+"/long.mp3")
			if err != nil {
				t.Fatalf("OpenWindowDecoder: %v", err)
			}
			defer dec.Close()

			ch, err := dec.DecodeWindow(context.Background(), 760_000, 2_000)
			if err != nil {
				t.Fatalf("DecodeWindow(760s): %v", err)
			}
			defer ch.Close()
			if ch.ReachedEOF || ch.DurationMs < 1_900 {
				t.Fatalf("unexpected chunk dur=%d eof=%v", ch.DurationMs, ch.ReachedEOF)
			}
			if ch.Path != "" || len(ch.Samples) == 0 {
				t.Fatalf("expected in-memory samples with no temp file")
			}

			_ = dec.Close()
			served := bytesServed.Load()
			// Linear scan to 760s would transfer ~12.1 MiB; fast Range jump fetches ~128 KiB (>90x reduction).
			if served > int64(len(data))/50 {
				t.Fatalf("%s fast seek transferred too many bytes: %d / %d (%.2f%%)",
					tc.name, served, len(data), float64(served)*100/float64(len(data)))
			}
			t.Logf("%s seek to 760s: transferred %d / %d bytes (%.2f%%, %.1fx reduction)",
				tc.name, served, len(data), float64(served)*100/float64(len(data)), float64(len(data))/float64(max(served, 1)))
		})
	}
}

func BenchmarkRemoteMP3FastRangeSeek(b *testing.B) {
	data := makeSyntheticMP3(16_000, false)
	var totalBytes atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		// Cap each 206 segment at 64 KiB so bytesServed accurately reflects decoded consumption.
		end = min(end, start+64*1024-1)
		slice := data[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
		w.WriteHeader(http.StatusPartialContent)
		n, _ := w.Write(slice)
		totalBytes.Add(int64(n))
	}))
	defer srv.Close()

	cfg := Config{DataDir: b.TempDir(), FfmpegPath: filepath.Join(b.TempDir(), "missing-ffmpeg")}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		dec, err := OpenWindowDecoder(context.Background(), cfg, srv.URL+"/bench.mp3")
		if err != nil {
			b.Fatal(err)
		}
		ch, err := dec.DecodeWindow(context.Background(), 380_000, 2_000)
		if err != nil {
			_ = dec.Close()
			b.Fatal(err)
		}
		ch.Close()
		_ = dec.Close()
	}
	b.ReportMetric(float64(totalBytes.Load())/float64(b.N), "net-B/op")
}
