package speech

import (
	"context"
	"encoding/binary"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
)

func readPCMFile(t *testing.T, path string) []float32 {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw)%4 != 0 {
		t.Fatalf("pcm byte len %d not multiple of 4", len(raw))
	}
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : i*4+4]))
	}
	return out
}

// TestInvariantC1_ForwardSkipOvershootPreservesAlignment reproduces counterexample C1:
// when a sequential forward skip overshoots wantStart by part of a scratch buffer,
// DecodeWindow must recover [wantStart, cursorSamp) from overlapRing instead of
// dropping samples, shifting timestamps early, or returning 0 samples at EOF.
func TestInvariantC1_ForwardSkipOvershootPreservesAlignment(t *testing.T) {
	// Generate a 3-second 16 kHz mono WAV containing a unique ramp value per sample
	// (ramp(i) = float32(i) / 48000.0) so any sample shift is immediately detectable.
	const totalSamples = 48000 // 3.0s at 16 kHz
	wav := makeRampWAV16kMono(totalSamples)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wav)
	}))
	defer srv.Close()

	dec, err := openNativeWindowDecoder(context.Background(), Config{DataDir: t.TempDir()}, srv.URL)
	if err != nil {
		t.Fatalf("openNativeWindowDecoder: %v", err)
	}
	defer dec.Close()

	// Window 1: [0ms, 500ms) -> cursor advances to >= 8000 samples.
	c1, err := dec.DecodeWindow(context.Background(), 0, 500)
	if err != nil {
		t.Fatalf("DecodeWindow 1: %v", err)
	}
	defer os.Remove(c1.Path)

	// Window 2: forward-skip within maxForwardSkip (2s) to 1500ms (sample 24000),
	// which is not a multiple of the 4096-sample scratch buffer (24000 % 4096 == 3520),
	// forcing advance() to overshoot by 576 samples into d.ring.
	c2, err := dec.DecodeWindow(context.Background(), 1500, 500)
	if err != nil {
		t.Fatalf("DecodeWindow 2: %v", err)
	}
	defer os.Remove(c2.Path)
	if c2.ReachedEOF {
		t.Fatalf("unexpected EOF on middle window")
	}
	s2 := readPCMFile(t, c2.Path)
	if len(s2) != 8000 {
		t.Fatalf("window 2 len = %d, want 8000", len(s2))
	}
	// Sample 0 of window 2 must match original sample 24000 (16-bit PCM quantization tolerance).
	wantFirst := float32(24000) / float32(totalSamples)
	if diff := math.Abs(float64(s2[0] - wantFirst)); diff > 0.001 {
		t.Fatalf("C1 timestamp shift detected: sample[0]=%f, want ~%f (diff=%f)", s2[0], wantFirst, diff)
	}

	// Window 3: forward-skip near EOF (2900ms = sample 46400, 1600 samples left < 4096 scratch).
	// Before the C1 fix, advance() hit EOF during the skip overshoot and DecodeWindow returned
	// 0 samples with ReachedEOF=true, silently truncating the tail.
	c3, err := dec.DecodeWindow(context.Background(), 2900, 500)
	if err != nil {
		t.Fatalf("DecodeWindow 3: %v", err)
	}
	if c3.Path != "" {
		defer os.Remove(c3.Path)
	}
	if !c3.ReachedEOF {
		t.Fatalf("expected ReachedEOF=true on tail window")
	}
	if c3.Path == "" {
		t.Fatalf("C1 tail truncation detected: returned empty PCM instead of final 1600 samples")
	}
	s3 := readPCMFile(t, c3.Path)
	if len(s3) != 1600 {
		t.Fatalf("tail window len = %d, want 1600", len(s3))
	}
	wantTailFirst := float32(46400) / float32(totalSamples)
	if diff := math.Abs(float64(s3[0] - wantTailFirst)); diff > 0.001 {
		t.Fatalf("C1 tail shift detected: sample[0]=%f, want ~%f", s3[0], wantTailFirst)
	}
}

func makeRampWAV16kMono(numSamples int) []byte {
	dataSize := numSamples * 2
	buf := make([]byte, 44+dataSize)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)     // PCM
	binary.LittleEndian.PutUint16(buf[22:24], 1)     // mono
	binary.LittleEndian.PutUint32(buf[24:28], 16000) // sample rate
	binary.LittleEndian.PutUint32(buf[28:32], 32000) // byte rate
	binary.LittleEndian.PutUint16(buf[32:34], 2)     // block align
	binary.LittleEndian.PutUint16(buf[34:36], 16)    // bits/sample
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))
	for i := range numSamples {
		val := float64(i) / float64(numSamples)
		pcm := int16(math.Round(val * 32767.0))
		binary.LittleEndian.PutUint16(buf[44+i*2:46+i*2], uint16(pcm))
	}
	return buf
}

// TestInvariantC2_SpoolStreamAbortConcurrentWithClose reproduces counterexample C2:
// calling spoolStreamReader.Abort() concurrently with closeLiveResp() must be race-free.
func TestInvariantC2_SpoolStreamAbortConcurrentWithClose(t *testing.T) {
	payload := make([]byte, 64*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Non-Range 200 OK response forces the spool path.
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	for range 25 {
		hr, err := openHTTPRangeReader(context.Background(), Config{DataDir: t.TempDir()}, srv.URL)
		if err != nil {
			t.Fatalf("openHTTPRangeReader: %v", err)
		}
		stream, err := hr.openRangeStream(context.Background(), 0)
		if err != nil {
			t.Fatalf("openRangeStream: %v", err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			buf := make([]byte, 4096)
			for {
				if _, err := stream.Read(buf); err != nil {
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for range 10 {
				stream.Abort()
			}
		}()
		wg.Wait()
		_ = stream.Close()
		_ = hr.Close()
	}
}

// TestInvariantV6_ResamplerBoundsAndAccuracy verifies V6 across diverse sample rates,
// channel counts, and pathological float32 inputs (NaN, ±Inf, out-of-range spikes).
func TestInvariantV6_ResamplerBoundsAndAccuracy(t *testing.T) {
	rates := []int{8000, 16000, 22050, 24000, 32000, 44100, 48000, 96000, 44101}
	rng := rand.New(rand.NewPCG(42, 99))

	for _, rate := range rates {
		for _, ch := range []int{1, 2, 6} {
			r, err := newMonoResampler(rate, ch)
			if err != nil {
				t.Fatalf("newMonoResampler(%d, %d): %v", rate, ch, err)
			}
			frames := rate / 10 // 100ms
			in := make([]float32, frames*ch)
			for i := range in {
				switch i % 37 {
				case 0:
					in[i] = float32(math.NaN())
				case 1:
					in[i] = float32(math.Inf(1))
				case 2:
					in[i] = float32(math.Inf(-1))
				case 3:
					in[i] = 42.0
				case 4:
					in[i] = -42.0
				default:
					in[i] = float32(rng.Float64()*2 - 1)
				}
			}
			out := r.push(nil, in)
			out = r.flush(out)
			if len(out) == 0 {
				t.Fatalf("rate=%d ch=%d produced empty output", rate, ch)
			}
			for i, s := range out {
				if math.IsNaN(float64(s)) || math.IsInf(float64(s), 0) || s < -1 || s > 1 {
					t.Fatalf("V6 violated at rate=%d ch=%d idx=%d: sample=%v", rate, ch, i, s)
				}
			}
		}
	}

	// Verify polyphase output matches direct reference Hann-sinc on a clean 440 Hz sine wave.
	for _, rate := range []int{48000, 44100, 44101} {
		r, err := newMonoResampler(rate, 2)
		if err != nil {
			t.Fatal(err)
		}
		frames := rate / 5 // 200ms
		in := make([]float32, frames*2)
		for i := range frames {
			v := float32(0.75 * math.Sin(2*math.Pi*440*float64(i)/float64(rate)))
			in[i*2] = v
			in[i*2+1] = v
		}
		out := r.flush(r.push(nil, in))
		wantLen := int(math.Ceil(float64(frames) * 16000.0 / float64(rate)))
		if math.Abs(float64(len(out)-wantLen)) > 2 {
			t.Fatalf("rate=%d len=%d want ~%d", rate, len(out), wantLen)
		}
		// Steady-state interior samples (skip edge transient) must track 0.75*sin(2*pi*440*t).
		var maxErr float64
		for i := 40; i < len(out)-40; i++ {
			want := 0.75 * math.Sin(2*math.Pi*440*float64(i)/16000.0)
			if d := math.Abs(float64(out[i]) - want); d > maxErr {
				maxErr = d
			}
		}
		if maxErr > 0.015 {
			t.Fatalf("rate=%d sine max error = %f > 0.015", rate, maxErr)
		}
	}
}

func TestInvariantSP1_PutBlockOverwriteAtCapacityDoesNotEvictOtherBlock(t *testing.T) {
	r := &httpRangeReader{blocks: make(map[int64]*rangeBlock)}
	for i := int64(0); i < rangeMaxBlocks; i++ {
		r.putBlock(i, []byte{byte(i)})
	}
	// Overwriting an existing block at capacity must not evict block 0.
	r.putBlock(1, []byte{99})
	if len(r.blocks) != rangeMaxBlocks {
		t.Fatalf("len(blocks) = %d, want %d", len(r.blocks), rangeMaxBlocks)
	}
	if _, ok := r.blocks[0]; !ok {
		t.Fatal("overwriting existing block at capacity evicted unrelated block 0")
	}
	// Post-close putBlock must not panic on nil map.
	_ = r.Close()
	r.putBlock(0, []byte{1})
}

func TestInvariantSP2_CircularOverlapRingMatchesExactWindow(t *testing.T) {
	ring := newOverlapRing(8)
	ring.reset(100)
	// Append in irregular chunks wrapping around the circular buffer multiple times.
	var next float32 = 100
	for _, n := range []int{3, 4, 5, 2, 10, 3} {
		chunk := make([]float32, n)
		for i := range chunk {
			chunk[i] = next
			next++
		}
		ring.append(chunk)
	}
	wantEnd := int64(next)
	wantStart := wantEnd - 8
	if ring.startSamp != wantStart || ring.endSamp() != wantEnd {
		t.Fatalf("ring range [%d, %d), want [%d, %d)", ring.startSamp, ring.endSamp(), wantStart, wantEnd)
	}
	got := ring.sliceFrom(wantStart + 3)
	if len(got) != 5 {
		t.Fatalf("len(sliceFrom) = %d, want 5", len(got))
	}
	for i, v := range got {
		if v != float32(wantStart+3+int64(i)) {
			t.Fatalf("got[%d] = %v, want %v", i, v, float32(wantStart+3+int64(i)))
		}
	}
}
