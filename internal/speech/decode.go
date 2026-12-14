package speech

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/egoist/mygo/audio"
	_ "github.com/egoist/mygo/audio/aac"
	_ "github.com/egoist/mygo/audio/flac"
	_ "github.com/egoist/mygo/audio/mp3"
	_ "github.com/egoist/mygo/audio/mp4"
	_ "github.com/egoist/mygo/audio/vorbis"
)

// WindowDecoder decodes bounded [startMs, startMs+durationMs) windows into
// temporary 16 kHz mono float32le PCM files across a progressive transcription
// session without re-probing or re-reading the entire media on every window.
type WindowDecoder interface {
	DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error)
	Close() error
}

// OpenWindowDecoder opens the built-in pure-Go decoder (MP3, M4A/MP4 AAC-LC &
// ALAC, ADTS AAC, WAV, Ogg Vorbis, FLAC) with automatic fallback to external
// FFmpeg for unsupported formats (HLS, HE-AAC/SBR, Opus, >2ch, etc.).
func OpenWindowDecoder(ctx context.Context, cfg Config, input string) (WindowDecoder, error) {
	cfg = cfg.normalized()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input) == "" {
		return nil, errors.New("empty audio input")
	}
	if isHTTPURL(input) && looksLikeHLSURL(input) {
		return openFFmpegFallbackDecoder(ctx, cfg, input, "HLS playlist")
	}

	native, nativeErr := openNativeWindowDecoder(ctx, cfg, input)
	if nativeErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if shouldFallbackToFFmpeg(nativeErr) {
			return openFFmpegFallbackDecoder(ctx, cfg, input, nativeErr.Error())
		}
		return nil, nativeErr
	}
	return &fallbackWindowDecoder{
		cfg:    cfg,
		input:  input,
		native: native,
	}, nil
}

func isHTTPURL(raw string) bool {
	return strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://")
}

func looksLikeHLSURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	p := strings.ToLower(u.Path)
	return strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".m3u")
}

func shouldFallbackToFFmpeg(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, errHTTPStatus) || errors.Is(err, errMediaNetwork) || errors.Is(err, ErrTimeout) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return false
	}
	var pe *os.PathError
	if errors.As(err, &pe) && os.IsNotExist(err) {
		return false
	}
	return true
}

func openFFmpegFallbackDecoder(ctx context.Context, cfg Config, input, reason string) (WindowDecoder, error) {
	if _, _, err := checkTool(ctx, cfg.FfmpegPath, "-version", ErrFfmpeg); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: format unsupported by built-in decoder (%s)", ErrFfmpeg, CleanText(RedactURLs(reason)))
	}
	return &ffmpegWindowDecoder{cfg: cfg, input: input}, nil
}

type ffmpegWindowDecoder struct {
	cfg   Config
	input string
}

func (f *ffmpegWindowDecoder) DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error) {
	return decodeChunkFFmpeg(ctx, f.cfg, f.input, startMs, durationMs)
}

func (f *ffmpegWindowDecoder) Close() error { return nil }

type fallbackWindowDecoder struct {
	cfg      Config
	input    string
	native   WindowDecoder
	fallback WindowDecoder
}

func (d *fallbackWindowDecoder) DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error) {
	if d.fallback != nil {
		return d.fallback.DecodeWindow(ctx, startMs, durationMs)
	}
	chunk, err := d.native.DecodeWindow(ctx, startMs, durationMs)
	if err == nil {
		return chunk, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !shouldFallbackToFFmpeg(err) {
		return nil, err
	}
	fb, fbErr := openFFmpegFallbackDecoder(ctx, d.cfg, d.input, err.Error())
	if fbErr != nil {
		return nil, fbErr
	}
	_ = d.native.Close()
	d.native = nil
	d.fallback = fb
	return d.fallback.DecodeWindow(ctx, startMs, durationMs)
}

func (d *fallbackWindowDecoder) Close() error {
	var err error
	if d.native != nil {
		err = d.native.Close()
		d.native = nil
	}
	if d.fallback != nil {
		if ferr := d.fallback.Close(); err == nil {
			err = ferr
		}
		d.fallback = nil
	}
	return err
}

func openNativeWindowDecoder(ctx context.Context, cfg Config, input string) (WindowDecoder, error) {
	if isHTTPURL(input) {
		hr, err := openHTTPRangeReader(ctx, cfg, input)
		if err != nil {
			return nil, err
		}
		if looksLikeMP3Probe(hr.initialBytes()) {
			mp3Dec, mp3Err := openRemoteMP3Decoder(ctx, cfg.DataDir, hr)
			if mp3Err == nil {
				return mp3Dec, nil
			}
			if hrErr := hr.lastErr(); hrErr != nil {
				_ = hr.Close()
				return nil, hrErr
			}
			if !shouldFallbackToFFmpeg(mp3Err) {
				_ = hr.Close()
				return nil, mp3Err
			}
			// If MP3 probe failed (e.g. ID3-prefixed FLAC/AAC), rewind and fall through to mygo/audio.
			hr.clearLastErr()
			if _, serr := hr.Seek(0, io.SeekStart); serr != nil {
				_ = hr.Close()
				return nil, mp3Err
			}
		}
		hr.clearLastErr()
		dec, err := safeOpenMyGoDecoder(hr)
		if err != nil {
			hrErr := hr.lastErr()
			_ = hr.Close()
			if hrErr != nil {
				return nil, hrErr
			}
			return nil, err
		}
		return newMyGoWindowDecoder(cfg.DataDir, dec, hr, hr)
	}

	f, err := os.Open(input)
	if err != nil {
		return nil, err
	}
	dec, err := safeOpenMyGoDecoder(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return newMyGoWindowDecoder(cfg.DataDir, dec, nil, f)
}

type mygoWindowDecoder struct {
	dataDir     string
	dec         audio.Decoder
	hr          *httpRangeReader
	closer      io.Closer
	rs          *monoResampler
	ring        *overlapRing
	cursorSamp  int64
	cursorValid bool
	cursorEOF   bool
	inScratch   []float32
}

func newMyGoWindowDecoder(dataDir string, dec audio.Decoder, hr *httpRangeReader, closer io.Closer) (*mygoWindowDecoder, error) {
	rs, err := newMonoResampler(dec.SampleRate(), dec.Channels())
	if err != nil {
		_ = closer.Close()
		return nil, err
	}
	return &mygoWindowDecoder{
		dataDir:   dataDir,
		dec:       dec,
		hr:        hr,
		closer:    closer,
		rs:        rs,
		ring:      newOverlapRing(targetSampleRate * 6),
		inScratch: make([]float32, 4096*max(dec.Channels(), 1)),
	}, nil
}

func (d *mygoWindowDecoder) Close() error {
	if d.closer != nil {
		err := d.closer.Close()
		d.closer = nil
		return err
	}
	return nil
}

func (d *mygoWindowDecoder) DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if durationMs <= 0 || durationMs > maxWindowDecodeMs || startMs < 0 {
		return nil, errors.New("invalid audio window")
	}
	if d.hr != nil {
		d.hr.setContext(ctx)
		d.hr.clearLastErr()
	}

	wantStart := startMs * targetSampleRate / 1000
	wantCount := int(durationMs * targetSampleRate / 1000)

	if d.cursorValid && d.cursorEOF && wantStart >= d.cursorSamp {
		return writePCMChunk(d.dataDir, startMs, nil, true)
	}

	// Reuse contiguous stream cursor + overlap ring whenever possible.
	const maxForwardSkip = 2 * targetSampleRate
	needSeek := !d.cursorValid || wantStart < d.ring.startSamp || wantStart > d.cursorSamp+maxForwardSkip
	if needSeek {
		targetFrame := startMs * int64(d.dec.SampleRate()) / 1000
		if totalFrames := d.dec.Len(); totalFrames >= 0 && targetFrame >= totalFrames {
			d.cursorValid = true
			d.cursorEOF = true
			d.cursorSamp = wantStart
			d.ring.reset(wantStart)
			return writePCMChunk(d.dataDir, startMs, nil, true)
		}
		if err := safeSetPositionMyGo(d.dec, targetFrame); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if hrErr := d.hr.lastErr(); hrErr != nil {
				return nil, hrErr
			}
			if errors.Is(err, io.EOF) {
				d.cursorValid = true
				d.cursorEOF = true
				d.cursorSamp = wantStart
				d.ring.reset(wantStart)
				return writePCMChunk(d.dataDir, startMs, nil, true)
			}
			return nil, err
		}
		d.rs.reset()
		d.ring.reset(wantStart)
		d.cursorSamp = wantStart
		d.cursorValid = true
		d.cursorEOF = false
	}

	var out []float32
	if d.ring.contains(wantStart) {
		cached := d.ring.sliceFrom(wantStart)
		if len(cached) >= wantCount {
			return writePCMChunk(d.dataDir, startMs, cached[:wantCount], false)
		}
		out = append(out, cached...)
	} else if wantStart > d.cursorSamp {
		if err := d.advance(ctx, wantStart-d.cursorSamp, nil); err != nil {
			return nil, err
		}
		// Recover any samples >= wantStart decoded during the final buffer read.
		if d.ring.contains(wantStart) {
			cached := d.ring.sliceFrom(wantStart)
			if len(cached) >= wantCount {
				return writePCMChunk(d.dataDir, startMs, cached[:wantCount], false)
			}
			out = append(out, cached...)
		}
	}

	needMore := wantCount - len(out)
	if needMore > 0 && !d.cursorEOF {
		if err := d.advance(ctx, int64(needMore), &out); err != nil {
			return nil, err
		}
	}
	if len(out) > wantCount {
		out = out[:wantCount]
	}
	reachedEOF := d.cursorEOF && len(out) < wantCount
	return writePCMChunk(d.dataDir, startMs, out, reachedEOF)
}

func (d *mygoWindowDecoder) advance(ctx context.Context, count int64, dst *[]float32) error {
	var collected int64
	var outBuf []float32
	for collected < count && !d.cursorEOF {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := safeReadMyGo(d.dec, d.inScratch)
		if n > 0 {
			outBuf = d.rs.push(outBuf[:0], d.inScratch[:n])
		} else {
			outBuf = outBuf[:0]
		}
		if hrErr := d.hr.lastErr(); hrErr != nil {
			d.cursorValid = false
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return hrErr
		}
		if rerr == io.EOF {
			outBuf = d.rs.flush(outBuf)
			d.cursorEOF = true
		} else if rerr != nil {
			d.cursorValid = false
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return rerr
		}
		if len(outBuf) > 0 {
			d.ring.append(outBuf)
			d.cursorSamp += int64(len(outBuf))
			take := outBuf
			if collected+int64(len(take)) > count {
				take = take[:count-collected]
			}
			if dst != nil {
				*dst = append(*dst, take...)
			}
			collected += int64(len(take))
		}
	}
	return nil
}

func safeOpenMyGoDecoder(r io.ReadSeeker) (dec audio.Decoder, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			dec = nil
			err = fmt.Errorf("audio decoder open panic: %v", rec)
		}
	}()
	d, _, err := audio.NewDecoder(r)
	return d, err
}

func safeSetPositionMyGo(dec audio.Decoder, frame int64) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("audio decoder seek panic: %v", rec)
		}
	}()
	return dec.SetPosition(frame)
}

func safeReadMyGo(dec audio.Decoder, buf []float32) (n int, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			n = 0
			err = fmt.Errorf("audio decoder read panic: %v", rec)
		}
	}()
	return dec.Read(buf)
}
