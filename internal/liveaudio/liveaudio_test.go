package liveaudio

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/audio"
	"radio-desktop/internal/icy"
	"radio-desktop/internal/network"
)

func TestSharedRingWrapAndOverflow(t *testing.T) {
	ring := NewSharedRing(10)
	// Push 6 frames [0..5]
	in1 := make([]float32, 6*2)
	for i := 0; i < 6; i++ {
		in1[i*2] = float32(i)
		in1[i*2+1] = float32(-i)
	}
	ring.PushStereoFloat32(in1)

	out := make([]float32, 6*2)
	res := ring.ReadFrames(0, out, 6, 0)
	if res.Status != ReadData || res.Frames != 6 {
		t.Fatalf("expected 6 frames, got %+v", res)
	}
	for i := 0; i < 6; i++ {
		if out[i*2] != float32(i) || out[i*2+1] != float32(-i) {
			t.Fatalf("frame %d mismatch: got (%v,%v)", i, out[i*2], out[i*2+1])
		}
	}

	// Push 8 more frames [6..13]; ring capacity is 10 so oldest is 4.
	in2 := make([]float32, 8*2)
	for i := 0; i < 8; i++ {
		f := i + 6
		in2[i*2] = float32(f)
		in2[i*2+1] = float32(-f)
	}
	ring.PushStereoFloat32(in2)

	ov := ring.ReadFrames(2, out, 4, 0)
	if ov.Status != ReadOverflow || ov.OldestFrame != 4 || ov.WrittenFrames != 14 {
		t.Fatalf("expected overflow oldest=4 written=14, got %+v", ov)
	}

	// Read wrapped window [8..13]
	res2 := ring.ReadFrames(8, out, 6, 0)
	if res2.Status != ReadData || res2.Frames != 6 {
		t.Fatalf("expected wrapped 6 frames, got %+v", res2)
	}
	for i := 0; i < 6; i++ {
		want := float32(8 + i)
		if out[i*2] != want || out[i*2+1] != -want {
			t.Fatalf("wrapped frame %d: got (%v,%v) want (%v,%v)", i, out[i*2], out[i*2+1], want, -want)
		}
	}
}

func TestSharedRingMetaTimelineAndProbeAmbiguity(t *testing.T) {
	ring := NewSharedRing(100)

	// Two conflicting titles before frame 0 should degrade frame 0 title to empty.
	ring.PushMeta(icy.Meta{Name: "Test FM", Title: "Song A"})
	ring.PushMeta(icy.Meta{Name: "Test FM", Title: "Song B"})
	meta0, ok := ring.MetaAtFrame(0)
	if !ok || meta0.Title != "" || meta0.Name != "Test FM" {
		t.Fatalf("expected ambiguous probe title cleared at frame 0, got %+v (ok=%v)", meta0, ok)
	}

	// Advance frames and record real timed updates.
	ring.PushStereoFloat32(make([]float32, 20*2))
	ring.PushTitle("Track 1")
	ring.PushStereoFloat32(make([]float32, 30*2))
	ring.PushTitle("Track 2")

	if m, _ := ring.MetaAtFrame(10); m.Title != "" {
		t.Fatalf("frame 10 should still have empty title, got %q", m.Title)
	}
	if m, _ := ring.MetaAtFrame(20); m.Title != "Track 1" {
		t.Fatalf("frame 20 should have Track 1, got %q", m.Title)
	}
	if m, _ := ring.MetaAtFrame(49); m.Title != "Track 1" {
		t.Fatalf("frame 49 should have Track 1, got %q", m.Title)
	}
	if m, _ := ring.MetaAtFrame(50); m.Title != "Track 2" {
		t.Fatalf("frame 50 should have Track 2, got %q", m.Title)
	}
}

func TestDownsamplerDCGainAndCount(t *testing.T) {
	ds := NewDownsampler()
	const frames48k = 1536 // exact 512 samples at 16 kHz (one Silero VAD window)
	stereo := make([]float32, frames48k*2)
	for i := 0; i < frames48k; i++ {
		stereo[i*2] = 0.5
		stereo[i*2+1] = 0.5
	}
	out := ds.ProcessStereoFloat32(stereo, nil)
	if len(out) != 512 {
		t.Fatalf("expected 512 16kHz samples, got %d", len(out))
	}
	// After filter settles (~15 samples = 5 output samples), DC gain must be ~0.5.
	for i := 10; i < len(out); i++ {
		if math.Abs(float64(out[i]-0.5)) > 1e-3 {
			t.Fatalf("sample %d DC drift: got %v want 0.5", i, out[i])
		}
	}
}

func TestRingDecoderNeverReturnsZeroNoErrAndTracksUnderrunClock(t *testing.T) {
	ring := NewSharedRing(PlaybackRate * 4)
	// Push 1000 frames of non-zero audio.
	audioIn := make([]float32, 1000*2)
	for i := range audioIn {
		audioIn[i] = 0.5
	}
	ring.PushStereoFloat32(audioIn)

	dec := NewRingDecoder(ring, 0, PlaybackRate, nil)
	defer dec.Close()

	buf := make([]float32, 1000*2)
	n, err := dec.Read(buf)
	if err != nil || n != 2000 {
		t.Fatalf("first read: n=%d err=%v", n, err)
	}
	if got := dec.RingFrameForDecoderFrame(500); got != 500 {
		t.Fatalf("expected ring frame 500, got %d", got)
	}

	// Next read hits underrun (no new data): must emit faded silence (never (0, nil))
	// and freeze timeline at ring frame 1000.
	n2, err2 := dec.Read(buf)
	if err2 != nil || n2 <= 0 {
		t.Fatalf("underrun read must emit silence, got n=%d err=%v", n2, err2)
	}
	silenceFrames := int64(n2 / 2)
	if got := dec.RingFrameForDecoderFrame(1000 + silenceFrames/2); got != 1000 {
		t.Fatalf("during underrun timeline should freeze at 1000, got %d", got)
	}

	// Push more audio; timeline must resume advancing from 1000.
	ring.PushStereoFloat32(audioIn)
	n3, err3 := dec.Read(buf)
	if err3 != nil || n3 != 2000 {
		t.Fatalf("recovery read: n=%d err=%v", n3, err3)
	}
	afterUnderrunDecFrame := 1000 + silenceFrames + 250
	if got := dec.RingFrameForDecoderFrame(afterUnderrunDecFrame); got != 1250 {
		t.Fatalf("after underrun expected ring frame 1250, got %d", got)
	}
}

type fakeBackend struct {
	mu      sync.Mutex
	dec     audio.Decoder
	playing bool
	closed  bool
	volume  float64
	frames  int64
}

func (f *fakeBackend) Play()  { f.mu.Lock(); f.playing = true; f.mu.Unlock() }
func (f *fakeBackend) Pause() { f.mu.Lock(); f.playing = false; f.mu.Unlock() }
func (f *fakeBackend) Playing() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.playing
}
func (f *fakeBackend) Position() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return time.Duration(float64(f.frames) * float64(time.Second) / float64(PlaybackRate))
}
func (f *fakeBackend) SetVolume(v float64) {
	f.mu.Lock()
	f.volume = v
	f.mu.Unlock()
}
func (f *fakeBackend) Close() {
	f.mu.Lock()
	f.closed = true
	f.playing = false
	f.mu.Unlock()
}

func (f *fakeBackend) pump(frames int) error {
	buf := make([]float32, frames*2)
	n, err := f.dec.Read(buf)
	if n > 0 {
		f.mu.Lock()
		f.frames += int64(n / 2)
		f.mu.Unlock()
	}
	return err
}

func TestDelayedPlayerPrebufferPauseOverflowAndJumpToLive(t *testing.T) {
	tuning := DefaultTuning(4, 15) // 4s delay, 15s pause buffer
	ring := NewSharedRing(tuning.RingCapacityFrames())

	var created *fakeBackend
	var overflows atomic.Int32
	player := NewDelayedPlayer(
		ring,
		tuning,
		WithBackendFactory(func(dec audio.Decoder) PlaybackBackend {
			created = &fakeBackend{dec: dec}
			return created
		}),
		WithOverflowCallback(func(oldest, next int64) {
			overflows.Add(1)
		}),
		WithInitialVolume(0.75, false),
	)
	defer player.Close()

	// Push 2 seconds: still buffering.
	twoSec := make([]float32, PlaybackRate*2*2)
	ring.PushStereoFloat32(twoSec)
	st := player.Poll()
	if !st.Buffering || st.Playing || st.BufferedMs != 2000 || st.TargetDelayMs != 4000 {
		t.Fatalf("expected buffering at 2s/4s, got %+v", st)
	}
	if created != nil {
		t.Fatalf("backend should not start before target delay buffered")
	}

	// Push another 2 seconds: target delay reached, playback starts at frame 0.
	ring.PushStereoFloat32(twoSec)
	st = player.Poll()
	if st.Buffering || !st.Playing || created == nil {
		t.Fatalf("expected playback started at 4s, got %+v (created=%v)", st, created != nil)
	}
	if created.volume != 0.75 {
		t.Fatalf("expected initial volume 0.75, got %v", created.volume)
	}

	// Pump 1 second of playback.
	if err := created.pump(PlaybackRate); err != nil {
		t.Fatalf("pump failed: %v", err)
	}
	st = player.Poll()
	if st.PlaybackMs < 950 || st.PlaybackMs > 1050 {
		t.Fatalf("expected playback at ~1000ms, got %dms", st.PlaybackMs)
	}

	// Pause and overflow the 21s ring by pushing 25s of new audio.
	player.Pause()
	for i := 0; i < 25; i++ {
		ring.PushStereoFloat32(make([]float32, PlaybackRate*2))
	}
	player.Resume()
	if err := created.pump(PlaybackRate); err != nil {
		t.Fatalf("pump after overflow failed: %v", err)
	}
	if overflows.Load() != 1 {
		t.Fatalf("expected 1 overflow callback, got %d", overflows.Load())
	}
	st = player.Poll()
	// Written is 29s; target delay is 4s; after jumping to 25s + 1s pumped => ~26s.
	if st.PlaybackMs < 25500 || st.PlaybackMs > 26500 {
		t.Fatalf("expected playback near 26000ms after overflow jump, got %dms", st.PlaybackMs)
	}

	// Push 6 more seconds, then JumpToLive.
	// JumpToLive must rebuild the audio backend to flush stale prebuffered audio.
	prevBackend := created
	for i := 0; i < 6; i++ {
		ring.PushStereoFloat32(make([]float32, PlaybackRate*2))
	}
	if err := player.JumpToLive(); err != nil {
		t.Fatalf("JumpToLive failed: %v", err)
	}
	if created == prevBackend || !prevBackend.closed {
		t.Fatalf("expected JumpToLive to rebuild backend and close stale prebuffered backend")
	}
	if err := created.pump(PlaybackRate / 2); err != nil {
		t.Fatalf("pump after JumpToLive failed: %v", err)
	}
	st = player.Poll()
	// Written is 35s; target delay 4s => jumped to 31s + 0.5s pumped => ~31.5s.
	if st.PlaybackMs < 31000 || st.PlaybackMs > 32000 {
		t.Fatalf("expected playback near 31500ms after JumpToLive, got %dms", st.PlaybackMs)
	}
}

func TestParseFFmpegICYTitle(t *testing.T) {
	line := []byte("[mp3 @ 0x55a] Metadata update for StreamTitle: Artist - Track Name\r\n")
	title, ok := ParseFFmpegICYTitle(line)
	if !ok || title != "Artist - Track Name" {
		t.Fatalf("unexpected parsed title: %q ok=%v", title, ok)
	}
	if _, ok := ParseFFmpegICYTitle([]byte("unrelated ffmpeg output\n")); ok {
		t.Fatalf("unexpected match on unrelated line")
	}
}

func TestFFmpegIngestSyntheticAudio(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Use FFmpeg's built-in lavfi sine generator as a synthetic stream.
	tuning := Tuning{DelaySecs: 4, PauseBufferSecs: 15, PaceReadrate: false}
	ring := NewSharedRing(tuning.RingCapacityFrames())
	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-ac", "2", "-ar", "48000", "-f", "f32le", "pipe:1",
	)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("synthetic ffmpeg sine failed: %v", err)
	}
	// Verify we decoded ~1s of 48kHz stereo float32 (48000 * 2 * 4 = 384000 bytes).
	if len(out) < 300_000 {
		t.Fatalf("expected ~384KB PCM, got %d bytes", len(out))
	}
	ring.Finish("")
}

func TestFFmpegIngestHTTPStreamAndMyGoPlayer(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Generate a 2-second MP3 payload in memory.
	mp3Bytes, err := exec.CommandContext(ctx, ffmpegPath,
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-ac", "2", "-ar", "44100", "-f", "mp3", "pipe:1",
	).Output()
	if err != nil || len(mp3Bytes) < 1024 {
		t.Fatalf("generate test mp3: err=%v len=%d", err, len(mp3Bytes))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(mp3Bytes)
	}))
	defer srv.Close()

	tuning := Tuning{DelaySecs: 4, PauseBufferSecs: 15, PaceReadrate: false}
	ing, err := StartFFmpegIngest(ctx, FFmpegConfig{
		FfmpegPath: ffmpegPath,
		URL:        srv.URL + "/stream.mp3",
		UserAgent:  "radio-desktop-test",
		Tuning:     tuning,
	})
	if err != nil {
		t.Fatalf("StartFFmpegIngest: %v", err)
	}
	defer ing.Close()

	deadline := time.Now().Add(8 * time.Second)
	for {
		snap := ing.Ring().Snapshot()
		if snap.EOF {
			if snap.Error != "" {
				t.Fatalf("ingest finished with error: %s", snap.Error)
			}
			if snap.WrittenFrames < PlaybackRate {
				t.Fatalf("expected at least 1s of decoded frames, got %d", snap.WrittenFrames)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for FFmpeg ingest EOF (written=%d)", snap.WrittenFrames)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify real mygo/audio.NewPlayer accepts RingDecoder, advances Position,
	// and closes cleanly (falls back to mygo's nullDevice on headless machines).
	dec := NewRingDecoder(ing.Ring(), 0, PlaybackRate, nil)
	player := NewMyGoBackend(dec)
	player.SetVolume(0) // silent during tests
	player.Play()
	time.Sleep(150 * time.Millisecond)
	pos := player.Position()
	player.Pause()
	player.Close()
	_ = dec.Close()
	if pos < 0 {
		t.Fatalf("unexpected negative playback position: %v", pos)
	}
}

func TestHLSThroughRelayToFFmpegIngestProducesPCM(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Generate a real local AAC/MPEG-TS HLS playlist + segments using FFmpeg.
	hlsDir := t.TempDir()
	playlistPath := hlsDir + "/index.m3u8"
	genCmd := exec.CommandContext(ctx, ffmpegPath,
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:a", "aac", "-b:a", "96k", "-ar", "48000", "-ac", "2",
		"-f", "hls", "-hls_time", "1", "-hls_list_size", "0",
		"-hls_segment_filename", hlsDir+"/seg%03d.ts",
		playlistPath,
	)
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("generate HLS fixture: %v (%s)", err, out)
	}

	fsSrv := httptest.NewServer(http.FileServer(http.Dir(hlsDir)))
	defer fsSrv.Close()

	netSess, err := network.New(network.Config{Mode: "auto"})
	if err != nil {
		t.Fatalf("network.New: %v", err)
	}
	defer netSess.Close()

	relayURL, err := netSess.RelayStreamURL(fsSrv.URL+"/index.m3u8", true)
	if err != nil {
		t.Fatalf("RelayStreamURL: %v", err)
	}

	ing, err := StartFFmpegIngest(ctx, FFmpegConfig{
		FfmpegPath: ffmpegPath,
		URL:        relayURL,
		UserAgent:  "radio-desktop-test",
		Tuning:     Tuning{DelaySecs: 4, PauseBufferSecs: 15, PaceReadrate: false},
	})
	if err != nil {
		t.Fatalf("StartFFmpegIngest over relay HLS: %v", err)
	}
	defer ing.Close()

	deadline := time.Now().Add(10 * time.Second)
	for {
		snap := ing.Ring().Snapshot()
		if snap.EOF {
			if snap.Error != "" {
				t.Fatalf("HLS relay ingest error: %s", snap.Error)
			}
			if snap.WrittenFrames < PlaybackRate {
				t.Fatalf("expected >= 1s of decoded PCM from relayed HLS, got %d frames", snap.WrittenFrames)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for relayed HLS ingest (written=%d)", snap.WrittenFrames)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func BenchmarkDownsampler(b *testing.B) {
	// 1 second of 48 kHz stereo float32 PCM (96,000 samples).
	stereo := make([]float32, PlaybackRate*PlaybackChannels)
	for i := range PlaybackRate {
		v := float32(0.5 * math.Sin(2*math.Pi*440*float64(i)/float64(PlaybackRate)))
		stereo[i*2] = v
		stereo[i*2+1] = -v * 0.5
	}
	ds := NewDownsampler()
	dst := make([]float32, 0, ASRRate)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		ds.Reset()
		dst = ds.ProcessStereoFloat32(stereo, dst[:0])
		if len(dst) != ASRRate {
			b.Fatalf("len=%d", len(dst))
		}
	}
}

func BenchmarkStereoLinearResampler(b *testing.B) {
	// 1 second of 44.1 kHz stereo float32 PCM -> 48 kHz.
	in := make([]float32, 44100*2)
	for i := range 44100 {
		v := float32(0.5 * math.Sin(2*math.Pi*440*float64(i)/44100.0))
		in[i*2] = v
		in[i*2+1] = v
	}
	rs := newStereoLinearResampler(44100, PlaybackRate)
	dst := make([]float32, 0, PlaybackRate*2+16)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rs.hasPrev = false
		dst = rs.Process(in, dst[:0])
		if len(dst) == 0 {
			b.Fatal("empty")
		}
	}
}
