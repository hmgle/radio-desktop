package liveaudio

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mp3 "github.com/hajimehoshi/go-mp3"

	"radio-desktop/internal/icy"
)

var ErrUnsupportedNativeFormat = errors.New("liveaudio: format unsupported by native MP3 decoder")

const (
	maxICYMetaIntBytes     = 16 << 20
	nativeMP3BurstMargin   = 2 * time.Second
	defaultMP3ProbeTimeout = 10 * time.Second
	defaultMP3ProbeMaxByte = 512 * 1024
	defaultMP3ReadTimeout  = 25 * time.Second
)

type NativeMP3Config struct {
	URL, UserAgent string
	Transport      *http.Transport
	Tuning         Tuning
	ProbeTimeout   time.Duration
	ProbeMaxBytes  int64
	ReadTimeout    time.Duration
}

type NativeMP3Ingest struct{ baseIngest }

func StartNativeMP3Ingest(parent context.Context, cfg NativeMP3Config) (*NativeMP3Ingest, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, errors.New("liveaudio: empty stream URL")
	}
	ctx, cancel := context.WithCancel(parent)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.URL, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Icy-MetaData", "1")
	req.Header.Set("Accept-Encoding", "identity")
	if u, perr := url.Parse(cfg.URL); perr == nil && u.Hostname() == "127.0.0.1" {
		req.Header.Set("X-Radio-Inline-Icy", "1")
	}
	if cfg.UserAgent != "" {
		req.Header.Set("User-Agent", cfg.UserAgent)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.Transport != nil {
		transport = cfg.Transport.Clone()
	}
	transport.ResponseHeaderTimeout = 15 * time.Second
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	fail := func(err error) (*NativeMP3Ingest, error) { _ = resp.Body.Close(); cancel(); return nil, err }
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Errorf("liveaudio: HTTP %d", resp.StatusCode))
	}
	if !looksLikeNativeMP3ContentType(resp.Header.Get("Content-Type")) {
		return fail(ErrUnsupportedNativeFormat)
	}

	metaint, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("icy-metaint")))
	if metaint < 0 || metaint > maxICYMetaIntBytes {
		metaint = 0
	}
	ring := NewSharedRing(cfg.Tuning.RingCapacityFrames())
	baseMeta := icy.Meta{
		Name:       strings.TrimSpace(resp.Header.Get("icy-name")),
		Genre:      strings.TrimSpace(resp.Header.Get("icy-genre")),
		ArtworkURL: strings.TrimSpace(resp.Header.Get("icy-cover")),
	}
	if baseMeta != (icy.Meta{}) {
		ring.PushMeta(baseMeta)
	}
	readTimeout := cfg.ReadTimeout
	if readTimeout <= 0 {
		readTimeout = defaultMP3ReadTimeout
	}
	var timedOut atomic.Bool
	bodyReader := newIdleTimeoutReader(resp.Body, readTimeout, func() {
		timedOut.Store(true)
		_ = resp.Body.Close()
	})
	var audioSrc io.Reader = bodyReader
	if metaint > 0 {
		audioSrc = newICYDemuxReader(bodyReader, metaint, baseMeta, ring.PushMeta)
	}

	probeTimeout := cfg.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = defaultMP3ProbeTimeout
	}
	probeMaxBytes := cfg.ProbeMaxBytes
	if probeMaxBytes <= 0 {
		probeMaxBytes = defaultMP3ProbeMaxByte
	}
	probeReader := newProbeBudgetReader(audioSrc, probeMaxBytes)
	var probeTimedOut atomic.Bool
	probeTimer := time.AfterFunc(probeTimeout, func() {
		probeTimedOut.Store(true)
		cancel()
		_ = resp.Body.Close()
	})
	dec, err := mp3.NewDecoder(struct{ io.Reader }{probeReader})
	probeTimer.Stop()
	probeReader.disableBudget()
	if err != nil {
		if probeTimedOut.Load() {
			return fail(fmt.Errorf("liveaudio: native MP3 first-frame probe timed out after %s", probeTimeout))
		}
		return fail(fmt.Errorf("%w: %v", ErrUnsupportedNativeFormat, err))
	}
	srcRate := dec.SampleRate()
	if srcRate <= 0 {
		return fail(ErrUnsupportedNativeFormat)
	}

	ing := &NativeMP3Ingest{baseIngest{
		kind: IngestNativeGo, ring: ring, startedAt: time.Now(),
		cancel: cancel, onClose: func() { _ = resp.Body.Close() },
	}}
	ing.wg.Add(1)
	go func() {
		defer ing.wg.Done()
		defer func() { bodyReader.Close(); _ = resp.Body.Close(); transport.CloseIdleConnections() }()
		resampler := newStereoLinearResampler(srcRate, PlaybackRate)
		inFloat := make([]float32, 4100)
		var outFloat []float32
		burstAllowance := cfg.Tuning.DelayFrames() + int64(nativeMP3BurstMargin/time.Second)*PlaybackRate
		var pacedStart time.Time

		readErr := pumpAligned(dec, 4, 8192, func(chunk []byte) bool {
			if ctx.Err() != nil {
				return false
			}
			samples := len(chunk) / 2
			if cap(inFloat) < samples {
				inFloat = make([]float32, samples)
			}
			in := inFloat[:samples]
			_ = chunk[len(chunk)-1]
			const inv32768 = float32(1.0 / 32768.0)
			for i := range samples {
				in[i] = float32(int16(binary.LittleEndian.Uint16(chunk[i*2:i*2+2]))) * inv32768
			}
			outFloat = resampler.Process(in, outFloat)
			ring.PushStereoFloat32(outFloat)

			if cfg.Tuning.PaceReadrate {
				if written := ring.WrittenFrames(); written > burstAllowance {
					if pacedStart.IsZero() {
						pacedStart = time.Now()
					}
					targetElapsed := time.Duration(float64(written-burstAllowance) * float64(time.Second) / float64(PlaybackRate))
					if sleep := min(100*time.Millisecond, targetElapsed-time.Since(pacedStart)); sleep > 5*time.Millisecond {
						timer := time.NewTimer(sleep)
						select {
						case <-ctx.Done():
							timer.Stop()
							return false
						case <-timer.C:
						}
					}
				}
			}
			return true
		})
		if ing.graceful.Load() {
			ring.Finish("")
		} else if ctx.Err() != nil {
			ring.Cancel()
		} else if timedOut.Load() {
			ring.Finish("radio:errorNetwork")
		} else if readErr != nil {
			ring.Finish(readErr.Error())
		} else {
			ring.Finish("")
		}
	}()
	return ing, nil
}

func looksLikeNativeMP3ContentType(raw string) bool {
	mime, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(raw)), ";")
	switch mime {
	case "", "audio/mpeg", "audio/mp3", "audio/x-mpeg", "audio/x-mp3", "application/octet-stream", "binary/octet-stream":
		return true
	}
	return false
}

// idleTimeoutReader enforces a continuous read-activity deadline on streaming HTTP bodies
// so half-open TCP connections that stop sending data cannot hang forever.
type idleTimeoutReader struct {
	src     io.Reader
	timeout time.Duration
	onStall func()
	mu      sync.Mutex
	timer   *time.Timer
	closed  bool
}

func newIdleTimeoutReader(src io.Reader, timeout time.Duration, onStall func()) *idleTimeoutReader {
	r := &idleTimeoutReader{src: src, timeout: timeout, onStall: onStall}
	return r
}

func (r *idleTimeoutReader) arm() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.timeout <= 0 {
		return
	}
	if r.timer == nil {
		r.timer = time.AfterFunc(r.timeout, func() {
			r.mu.Lock()
			closed := r.closed
			r.mu.Unlock()
			if !closed && r.onStall != nil {
				r.onStall()
			}
		})
	} else {
		r.timer.Reset(r.timeout)
	}
}

func (r *idleTimeoutReader) disarm() {
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
}

func (r *idleTimeoutReader) Close() {
	r.mu.Lock()
	r.closed = true
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
}

func (r *idleTimeoutReader) Read(p []byte) (int, error) {
	r.arm()
	n, err := r.src.Read(p)
	r.disarm()
	return n, err
}

type probeBudgetReader struct {
	src       io.Reader
	mu        sync.Mutex
	budgeting bool
	remaining int64
}

func newProbeBudgetReader(src io.Reader, maxBytes int64) *probeBudgetReader {
	return &probeBudgetReader{src: src, budgeting: maxBytes > 0, remaining: maxBytes}
}

func (r *probeBudgetReader) disableBudget() { r.mu.Lock(); r.budgeting = false; r.mu.Unlock() }

func (r *probeBudgetReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	budgeting, rem := r.budgeting, r.remaining
	r.mu.Unlock()
	if !budgeting {
		return r.src.Read(p)
	}
	if rem <= 0 {
		return 0, ErrUnsupportedNativeFormat
	}
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := r.src.Read(p)
	if n > 0 {
		r.mu.Lock()
		r.remaining -= int64(n)
		r.mu.Unlock()
	}
	return n, err
}

type icyDemuxReader struct {
	src                io.Reader
	metaint, remaining int
	current            icy.Meta
	onMeta             func(icy.Meta)
	blockBuf           []byte
}

func newICYDemuxReader(src io.Reader, metaint int, base icy.Meta, onMeta func(icy.Meta)) *icyDemuxReader {
	return &icyDemuxReader{src: src, metaint: metaint, remaining: metaint, current: base, onMeta: onMeta}
}

func (r *icyDemuxReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining == 0 {
		var lenByte [1]byte
		if _, err := io.ReadFull(r.src, lenByte[:]); err != nil {
			return 0, err
		}
		if n := int(lenByte[0]) * 16; n > 0 {
			if cap(r.blockBuf) < n {
				r.blockBuf = make([]byte, n)
			}
			block := r.blockBuf[:n]
			if _, err := io.ReadFull(r.src, block); err != nil {
				return 0, err
			}
			attrs, next := icy.ParseBlock(block), r.current
			if title, ok := attrs["StreamTitle"]; ok {
				next.Title = title
			}
			if art := strings.TrimSpace(attrs["StreamArtwork"]); art != "" {
				next.ArtworkURL = art
			}
			if next != r.current {
				r.current = next
				if r.onMeta != nil {
					r.onMeta(next)
				}
			}
		}
		r.remaining = r.metaint
	}
	n, err := r.src.Read(p[:min(len(p), r.remaining)])
	r.remaining -= n
	return n, err
}

type stereoLinearResampler struct {
	srcRate, dstRate int
	ratio, pos       float64
	hasPrev          bool
	prevL, prevR     float32
}

func newStereoLinearResampler(srcRate, dstRate int) *stereoLinearResampler {
	return &stereoLinearResampler{srcRate: srcRate, dstRate: dstRate, ratio: float64(srcRate) / float64(dstRate)}
}

func (r *stereoLinearResampler) Process(in, dst []float32) []float32 {
	out := dst[:0]
	inFrames := len(in) / 2
	if inFrames <= 0 {
		return out
	}
	if r.srcRate == r.dstRate {
		return append(out, in[:inFrames*2]...)
	}
	if !r.hasPrev {
		r.prevL, r.prevR, r.hasPrev, r.pos = in[0], in[1], true, 0
	}
	if limit := float64(inFrames - 1); r.pos < limit {
		if est := (int((limit-r.pos)/r.ratio) + 2) * 2; cap(out) < est {
			out = make([]float32, 0, est)
		}
		_ = in[inFrames*2-1]
		pos, ratio := r.pos, r.ratio
		for pos < 0 {
			frac := float32(pos + 1)
			out = append(out, r.prevL+(in[0]-r.prevL)*frac, r.prevR+(in[1]-r.prevR)*frac)
			pos += ratio
		}
		for pos < limit {
			i0 := int(pos)
			frac, off := float32(pos-float64(i0)), i0*2
			l0, r0 := in[off], in[off+1]
			out = append(out, l0+(in[off+2]-l0)*frac, r0+(in[off+3]-r0)*frac)
			pos += ratio
		}
		r.pos = pos
	}
	r.prevL, r.prevR = in[(inFrames-1)*2], in[(inFrames-1)*2+1]
	r.pos -= float64(inFrames)
	return out
}
