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

type WindowDecoder interface {
	DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error)
	Close() error
}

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
		if ctx.Err() != nil || !shouldFallbackToFFmpeg(nativeErr) {
			return nil, ctxErr(ctx, nativeErr)
		}
		return openFFmpegFallbackDecoder(ctx, cfg, input, nativeErr.Error())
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
	var pe *os.PathError
	return !errors.As(err, &netErr) && !(errors.As(err, &pe) && os.IsNotExist(err))
}

func openFFmpegFallbackDecoder(ctx context.Context, cfg Config, input, reason string) (WindowDecoder, error) {
	if _, _, err := checkFFmpeg(ctx, cfg); err != nil {
		return nil, ctxErr(ctx, fmt.Errorf("%w: format unsupported by built-in decoder (%s)", ErrFfmpeg, CleanText(RedactURLs(reason))))
	}
	return &ffmpegWindowDecoder{cfg, input}, nil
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
	cfg              Config
	input            string
	native, fallback WindowDecoder
}

func (d *fallbackWindowDecoder) DecodeWindow(ctx context.Context, startMs, durationMs int64) (*DecodedChunk, error) {
	if d.fallback != nil {
		return d.fallback.DecodeWindow(ctx, startMs, durationMs)
	}
	chunk, err := d.native.DecodeWindow(ctx, startMs, durationMs)
	if err == nil || ctx.Err() != nil || !shouldFallbackToFFmpeg(err) {
		return chunk, ctxErr(ctx, err)
	}
	fb, fbErr := openFFmpegFallbackDecoder(ctx, d.cfg, d.input, err.Error())
	if fbErr != nil {
		return nil, fbErr
	}
	_ = d.native.Close()
	d.native, d.fallback = nil, fb
	return d.fallback.DecodeWindow(ctx, startMs, durationMs)
}

func (d *fallbackWindowDecoder) Close() error {
	var err error
	for _, slot := range []*WindowDecoder{&d.native, &d.fallback} {
		if *slot != nil {
			if cerr := (*slot).Close(); err == nil {
				err = cerr
			}
			*slot = nil
		}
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
			if hrErr := hr.lastErr(); hrErr != nil || !shouldFallbackToFFmpeg(mp3Err) {
				_ = hr.Close()
				if hrErr != nil {
					return nil, hrErr
				}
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

type windowSession struct {
	ring                   *overlapRing
	maxForwardSkip         int64
	cursorSamp             int64
	cursorValid, cursorEOF bool
	stepScratch            []float32
}

func newWindowSession(ringSecs, maxForwardSkipSecs int) windowSession {
	return windowSession{ring: newOverlapRing(targetSampleRate * ringSecs), maxForwardSkip: int64(maxForwardSkipSecs) * targetSampleRate}
}

func (s *windowSession) setCursor(wantStart int64, eof bool) {
	s.ring.reset(wantStart)
	s.cursorSamp, s.cursorValid, s.cursorEOF = wantStart, true, eof
}

func (s *windowSession) decode(ctx context.Context, startMs, durationMs int64, seekFn func(int64) error, stepFn func([]float32) ([]float32, bool, error)) (*DecodedChunk, error) {
	wantStart, wantCount := startMs*targetSampleRate/1000, int(durationMs*targetSampleRate/1000)
	if wantCount <= 0 {
		return nil, errors.New("invalid audio window")
	}
	if s.cursorValid && s.cursorEOF && wantStart >= s.cursorSamp {
		return newMemoryPCMChunk(startMs, nil, true)
	}
	if !s.cursorValid || wantStart < s.ring.startSamp || wantStart > s.cursorSamp+s.maxForwardSkip {
		if err := seekFn(wantStart); err != nil {
			return nil, err
		}
		if s.cursorValid && s.cursorEOF && wantStart >= s.cursorSamp {
			return newMemoryPCMChunk(startMs, nil, true)
		}
	}
	var out []float32
	if !s.ring.contains(wantStart) && wantStart > s.cursorSamp && !s.cursorEOF {
		if err := s.advance(ctx, wantStart-s.cursorSamp, nil, stepFn); err != nil {
			return nil, err
		}
	}
	if s.ring.contains(wantStart) {
		cached := s.ring.sliceFrom(wantStart)
		if len(cached) >= wantCount {
			return newMemoryPCMChunk(startMs, cached[:wantCount], false)
		}
		out = cached
	}
	if needMore := wantCount - len(out); needMore > 0 && !s.cursorEOF {
		if len(out) == 0 {
			out = make([]float32, 0, wantCount)
		}
		if err := s.advance(ctx, int64(needMore), &out, stepFn); err != nil {
			return nil, err
		}
	}
	out = out[:min(len(out), wantCount)]
	return newMemoryPCMChunk(startMs, out, s.cursorEOF && len(out) < wantCount)
}

func (s *windowSession) advance(ctx context.Context, count int64, dst *[]float32, stepFn func([]float32) ([]float32, bool, error)) error {
	var collected int64
	outBuf := s.stepScratch
	defer func() { s.stepScratch = outBuf }()
	for collected < count && !s.cursorEOF {
		if err := ctx.Err(); err != nil {
			return err
		}
		var eof bool
		var err error
		if outBuf, eof, err = stepFn(outBuf[:0]); err != nil {
			return err
		}
		if eof {
			s.cursorEOF = true
		}
		if len(outBuf) > 0 {
			s.ring.append(outBuf)
			s.cursorSamp += int64(len(outBuf))
			take := outBuf[:min(int64(len(outBuf)), count-collected)]
			if dst != nil {
				*dst = append(*dst, take...)
			}
			collected += int64(len(take))
		}
	}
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
	return &mygoWindowDecoder{dec, hr, closer, rs, newWindowSession(6, 2), make([]float32, 4096*max(dec.Channels(), 1))}, nil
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
				if hrErr := d.hr.lastErr(); hrErr != nil {
					return ctxErr(ctx, hrErr)
				}
				if errors.Is(err, io.EOF) && ctx.Err() == nil {
					d.sess.setCursor(wantStart, true)
					return nil
				}
				return ctxErr(ctx, err)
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
				return outBuf, false, ctxErr(ctx, hrErr)
			}
			if rerr == io.EOF {
				return d.rs.flush(outBuf), true, nil
			}
			if rerr != nil {
				d.sess.cursorValid = false
				return outBuf, false, ctxErr(ctx, rerr)
			}
			return outBuf, false, nil
		},
	)
}

func recoverCall[T any](op string, fn func() (T, error)) (res T, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			var zero T
			res, err = zero, fmt.Errorf("%s panic: %v", op, rec)
		}
	}()
	return fn()
}

func safeOpenMyGoDecoder(r io.ReadSeeker) (audio.Decoder, error) {
	return recoverCall("audio decoder open", func() (audio.Decoder, error) { d, _, err := audio.NewDecoder(r); return d, err })
}
func safeSetPositionMyGo(dec audio.Decoder, frame int64) error {
	_, err := recoverCall("audio decoder seek", func() (struct{}, error) { return struct{}{}, dec.SetPosition(frame) })
	return err
}
func safeReadMyGo(dec audio.Decoder, buf []float32) (int, error) {
	return recoverCall("audio decoder read", func() (int, error) { return dec.Read(buf) })
}
