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
// 16 kHz mono float32 PCM chunks across a progressive transcription session
// without re-probing or re-reading the entire media on every window.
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
	return &fallbackWindowDecoder{cfg: cfg, input: input, native: native}, nil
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
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, errHTTPStatus) || errors.Is(err, errMediaNetwork) || errors.Is(err, ErrTimeout) {
		return false
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return false
	}
	var pe *os.PathError
	return !(errors.As(err, &pe) && os.IsNotExist(err))
}

func openFFmpegFallbackDecoder(ctx context.Context, cfg Config, input, reason string) (WindowDecoder, error) {
	if _, _, err := checkFFmpeg(ctx, cfg); err != nil {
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
	if err == nil || ctx.Err() != nil || !shouldFallbackToFFmpeg(err) {
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return chunk, err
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
			mp3Dec, mp3Err := openRemoteMP3Decoder(ctx, hr)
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
		return newMyGoWindowDecoder(dec, hr, hr)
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
	return newMyGoWindowDecoder(dec, nil, f)
}

// windowSession implements the shared contiguous overlap-ring windowing engine
// used by both mygoWindowDecoder and remoteMP3Decoder.
type windowSession struct {
	ring           *overlapRing
	maxForwardSkip int64
	cursorSamp     int64
	cursorValid    bool
	cursorEOF      bool
	stepScratch    []float32
}

func newWindowSession(ringSecs, maxForwardSkipSecs int) windowSession {
	return windowSession{
		ring:           newOverlapRing(targetSampleRate * ringSecs),
		maxForwardSkip: int64(maxForwardSkipSecs) * targetSampleRate,
	}
}

func (s *windowSession) setCursor(wantStart int64, eof bool) {
	s.ring.reset(wantStart)
	s.cursorSamp = wantStart
	s.cursorValid = true
	s.cursorEOF = eof
}

func (s *windowSession) decode(
	ctx context.Context,
	startMs, durationMs int64,
	seekFn func(wantStart int64) error,
	stepFn func(out []float32) ([]float32, bool, error),
) (*DecodedChunk, error) {
	wantStart := startMs * targetSampleRate / 1000
	wantCount := int(durationMs * targetSampleRate / 1000)
	if wantCount <= 0 {
		return nil, errors.New("invalid audio window")
	}
	if s.cursorValid && s.cursorEOF && wantStart >= s.cursorSamp {
		return newMemoryPCMChunk(startMs, nil, true)
	}

	needSeek := !s.cursorValid || wantStart < s.ring.startSamp || wantStart > s.cursorSamp+s.maxForwardSkip
	if needSeek {
		if err := seekFn(wantStart); err != nil {
			return nil, err
		}
		if s.cursorValid && s.cursorEOF && wantStart >= s.cursorSamp {
			return newMemoryPCMChunk(startMs, nil, true)
		}
	}

	var out []float32
	if s.ring.contains(wantStart) {
		cached := s.ring.sliceFrom(wantStart)
		if len(cached) >= wantCount {
			return newMemoryPCMChunk(startMs, cached[:wantCount], false)
		}
		out = cached
	} else if wantStart > s.cursorSamp && !s.cursorEOF {
		if err := s.advance(ctx, wantStart-s.cursorSamp, nil, stepFn); err != nil {
			return nil, err
		}
		// Recover any samples >= wantStart decoded during the final buffer overshoot.
		if s.ring.contains(wantStart) {
			cached := s.ring.sliceFrom(wantStart)
			if len(cached) >= wantCount {
				return newMemoryPCMChunk(startMs, cached[:wantCount], false)
			}
			out = cached
		}
	}

	if needMore := wantCount - len(out); needMore > 0 && !s.cursorEOF {
		if len(out) == 0 {
			out = make([]float32, 0, wantCount)
		}
		if err := s.advance(ctx, int64(needMore), &out, stepFn); err != nil {
			return nil, err
		}
	}
	if len(out) > wantCount {
		out = out[:wantCount]
	}
	return newMemoryPCMChunk(startMs, out, s.cursorEOF && len(out) < wantCount)
}

func (s *windowSession) advance(
	ctx context.Context,
	count int64,
	dst *[]float32,
	stepFn func(out []float32) ([]float32, bool, error),
) error {
	var collected int64
	outBuf := s.stepScratch
	for collected < count && !s.cursorEOF {
		if err := ctx.Err(); err != nil {
			s.stepScratch = outBuf
			return err
		}
		var eof bool
		var err error
		outBuf, eof, err = stepFn(outBuf[:0])
		if err != nil {
			s.stepScratch = outBuf
			return err
		}
		if eof {
			s.cursorEOF = true
		}
		if len(outBuf) > 0 {
			s.ring.append(outBuf)
			s.cursorSamp += int64(len(outBuf))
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
	s.stepScratch = outBuf
	return nil
}

type mygoWindowDecoder struct {
	dec       audio.Decoder
	hr        *httpRangeReader
	closer    io.Closer
	rs        *monoResampler
	sess      windowSession
	inScratch []float32
}

func newMyGoWindowDecoder(dec audio.Decoder, hr *httpRangeReader, closer io.Closer) (*mygoWindowDecoder, error) {
	rs, err := newMonoResampler(dec.SampleRate(), dec.Channels())
	if err != nil {
		_ = closer.Close()
		return nil, err
	}
	return &mygoWindowDecoder{
		dec:       dec,
		hr:        hr,
		closer:    closer,
		rs:        rs,
		sess:      newWindowSession(6, 2),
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

	return d.sess.decode(ctx, startMs, durationMs,
		func(wantStart int64) error {
			targetFrame := startMs * int64(d.dec.SampleRate()) / 1000
			if totalFrames := d.dec.Len(); totalFrames >= 0 && targetFrame >= totalFrames {
				d.sess.setCursor(wantStart, true)
				return nil
			}
			if err := safeSetPositionMyGo(d.dec, targetFrame); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if hrErr := d.hr.lastErr(); hrErr != nil {
					return hrErr
				}
				if errors.Is(err, io.EOF) {
					d.sess.setCursor(wantStart, true)
					return nil
				}
				return err
			}
			d.rs.reset()
			d.sess.setCursor(wantStart, false)
			return nil
		},
		func(outBuf []float32) ([]float32, bool, error) {
			n, rerr := safeReadMyGo(d.dec, d.inScratch)
			if n > 0 {
				outBuf = d.rs.push(outBuf, d.inScratch[:n])
			}
			if hrErr := d.hr.lastErr(); hrErr != nil {
				d.sess.cursorValid = false
				if ctx.Err() != nil {
					return outBuf, false, ctx.Err()
				}
				return outBuf, false, hrErr
			}
			if rerr == io.EOF {
				return d.rs.flush(outBuf), true, nil
			}
			if rerr != nil {
				d.sess.cursorValid = false
				if ctx.Err() != nil {
					return outBuf, false, ctx.Err()
				}
				return outBuf, false, rerr
			}
			return outBuf, false, nil
		},
	)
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
