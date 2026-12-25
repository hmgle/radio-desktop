package liveaudio

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"radio-desktop/internal/icy"
)

func buildICYStream(audio []byte, metaint int, title string) []byte {
	var out bytes.Buffer
	metaStr := "StreamTitle='" + title + "';"
	blocks := (len(metaStr) + 15) / 16
	metaPadded := make([]byte, blocks*16)
	copy(metaPadded, metaStr)

	sentTitle := false
	for off := 0; off < len(audio); off += metaint {
		end := min(len(audio), off+metaint)
		out.Write(audio[off:end])
		if end-off == metaint {
			if !sentTitle {
				out.WriteByte(byte(blocks))
				out.Write(metaPadded)
				sentTitle = true
			} else {
				out.WriteByte(0)
			}
		}
	}
	return out.Bytes()
}

func TestICYDemuxReaderStripsMetadataAndFiresCallback(t *testing.T) {
	payload := bytes.Repeat([]byte("ABCDEFGH"), 16) // 128 bytes
	stream := buildICYStream(payload, 32, "World News Update")

	var got []icy.Meta
	r := newICYDemuxReader(bytes.NewReader(stream), 32, icy.Meta{Name: "Test FM"}, func(m icy.Meta) {
		got = append(got, m)
	})
	stripped, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(stripped, payload) {
		t.Fatalf("demuxed audio mismatch: len=%d want=%d", len(stripped), len(payload))
	}
	if len(got) != 1 || got[0].Title != "World News Update" || got[0].Name != "Test FM" {
		t.Fatalf("unexpected ICY callbacks: %+v", got)
	}
}

func TestNativeMP3IngestWithInlineICYAndResampling(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg needed to synthesize MP3 test fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Synthesize a 44.1 kHz MP3 fixture so resampling to 48 kHz is also exercised.
	mp3Bytes, err := exec.CommandContext(ctx, ffmpegPath,
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-ac", "2", "-ar", "44100", "-f", "mp3", "pipe:1",
	).Output()
	if err != nil || len(mp3Bytes) < 2048 {
		t.Fatalf("synthesize mp3 fixture: err=%v len=%d", err, len(mp3Bytes))
	}

	const metaint = 4096
	icyStream := buildICYStream(mp3Bytes, metaint, "Morning Briefing")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Icy-MetaData") != "1" {
			t.Errorf("expected Icy-MetaData=1 header")
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("icy-metaint", strconv.Itoa(metaint))
		w.Header().Set("icy-name", "PureGo FM")
		_, _ = w.Write(icyStream)
	}))
	defer srv.Close()

	ing, err := StartNativeMP3Ingest(ctx, NativeMP3Config{
		URL:       srv.URL + "/live.mp3",
		UserAgent: "radio-desktop-test",
		Tuning:    Tuning{DelaySecs: 4, PauseBufferSecs: 15, PaceReadrate: false},
	})
	if err != nil {
		t.Fatalf("StartNativeMP3Ingest: %v", err)
	}
	defer ing.Close()

	if ing.Kind() != IngestNativeGo {
		t.Fatalf("expected kind %q, got %q", IngestNativeGo, ing.Kind())
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		snap := ing.Ring().Snapshot()
		if snap.EOF {
			if snap.Error != "" {
				t.Fatalf("native MP3 ingest error: %s", snap.Error)
			}
			// 2s resampled to 48 kHz should be ~96000 frames.
			if snap.WrittenFrames < PlaybackRate*3/2 {
				t.Fatalf("expected ~96000 resampled 48kHz frames, got %d", snap.WrittenFrames)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for native MP3 ingest EOF (written=%d)", snap.WrittenFrames)
		}
		time.Sleep(20 * time.Millisecond)
	}

	meta, ok := ing.Ring().MetaAtFrame(ing.Ring().WrittenFrames())
	if !ok || meta.Title != "Morning Briefing" || meta.Name != "PureGo FM" {
		t.Fatalf("expected synchronized ICY metadata from native MP3 ingest, got %+v (ok=%v)", meta, ok)
	}
}

func TestNativeMP3IngestRejectsNonMP3ForFFmpegFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/aacp")
		_, _ = w.Write([]byte("not-mp3-aac-stream"))
	}))
	defer srv.Close()

	_, err := StartNativeMP3Ingest(context.Background(), NativeMP3Config{
		URL:    srv.URL + "/live.aac",
		Tuning: DefaultTuning(8, 60),
	})
	if err == nil {
		t.Fatalf("expected error for audio/aacp stream")
	}
	if err != ErrUnsupportedNativeFormat {
		t.Fatalf("expected ErrUnsupportedNativeFormat, got %v", err)
	}
}

func TestNativeMP3IngestTimesOutWhenServerHangsAfter200(t *testing.T) {
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	}))
	defer func() {
		close(unblock)
		srv.Close()
	}()

	start := time.Now()
	_, err := StartNativeMP3Ingest(context.Background(), NativeMP3Config{
		URL:          srv.URL + "/hang.mp3",
		Tuning:       DefaultTuning(8, 60),
		ProbeTimeout: 150 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("expected timeout error when server sends 200 without audio")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("probe took too long to time out: %v", elapsed)
	}
}

func TestNativeMP3IngestBoundsProbeBytesOnGarbageStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		garbage := bytes.Repeat([]byte("NOT_MP3_DATA_"), 4096)
		for i := 0; i < 64; i++ {
			if _, err := w.Write(garbage); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	_, err := StartNativeMP3Ingest(context.Background(), NativeMP3Config{
		URL:           srv.URL + "/garbage.mp3",
		Tuning:        DefaultTuning(8, 60),
		ProbeTimeout:  2 * time.Second,
		ProbeMaxBytes: 32 * 1024,
	})
	if err == nil {
		t.Fatalf("expected error on non-MP3 garbage stream")
	}
}
