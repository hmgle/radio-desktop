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
	"time"

	mp3 "github.com/hajimehoshi/go-mp3"

	"radio-desktop/internal/icy"
)

// ErrUnsupportedNativeFormat indicates the stream is not plain MP3 and should
// fall back to FFmpeg ingest (e.g. AAC, HE-AAC, Ogg, Opus, HLS).
var ErrUnsupportedNativeFormat = errors.New("liveaudio: format unsupported by native MP3 decoder")

const (
	maxICYMetaIntBytes     = 16 << 20
	nativeMP3BurstMargin   = 2 * time.Second
	defaultMP3ProbeTimeout = 10 * time.Second
	defaultMP3ProbeMaxByte = 512 * 1024 // cap bytes scanned before first valid MP3 frame
)

// NativeMP3Config configures a zero-dependency pure-Go MP3 live ingest.
type NativeMP3Config struct {
	URL           string
	UserAgent     string
	Transport     *http.Transport
	Tuning        Tuning
	ProbeTimeout  time.Duration // optional override for first-frame probe timeout
	ProbeMaxBytes int64         // optional override for max bytes scanned during probe
}

// NativeMP3Ingest decodes live MP3 streams directly in Go without FFmpeg,
// demuxing in-band ICY metadata aligned to the exact written PCM frame and
// resampling to 48 kHz stereo float32 for SharedRing.
type NativeMP3Ingest struct {
	ring      *SharedRing
	startedAt time.Time

	mu     sync.Mutex
	cancel context.CancelFunc
	body   io.Closer
	closed bool
	wg     sync.WaitGroup
}

// StartNativeMP3Ingest connects to cfg.URL, verifies MP3 stream compatibility,
// opens go-mp3 in streaming mode, and begins pushing 48 kHz stereo float32 PCM
// into SharedRing. Returns ErrUnsupportedNativeFormat when the upstream stream
// is not MP3 so callers can fall back to FFmpeg transparently.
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
	if u, perr := url.Parse(cfg.URL); perr == nil && u.Hostname() == "127.0.0.1" {
		// Opt into relay Icy-MetaData forwarding only for our local loopback relay;
		// never send this internal header to public stream servers.
		req.Header.Set("X-Radio-Inline-Icy", "1")
	}
	req.Header.Set("Accept-Encoding", "identity")
	if cfg.UserAgent != "" {
		req.Header.Set("User-Agent", cfg.UserAgent)
	}

	var transport *http.Transport
	if cfg.Transport != nil {
		transport = cfg.Transport.Clone()
	} else {
		transport = http.DefaultTransport.(*http.Transport).Clone()
	}
	transport.ResponseHeaderTimeout = 15 * time.Second
	client := &http.Client{Transport: transport}

	resp, err := client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("liveaudio: HTTP %d", resp.StatusCode)
	}

	if !looksLikeNativeMP3ContentType(resp.Header.Get("Content-Type")) {
		_ = resp.Body.Close()
		cancel()
		return nil, ErrUnsupportedNativeFormat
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
	if baseMeta.Name != "" || baseMeta.Genre != "" || baseMeta.ArtworkURL != "" {
		ring.PushMeta(baseMeta)
	}

	var audioSrc io.Reader = resp.Body
	if metaint > 0 {
		audioSrc = newICYDemuxReader(resp.Body, metaint, baseMeta, func(m icy.Meta) {
			ring.PushMeta(m)
		})
	}

	probeTimeout := cfg.ProbeTimeout
	if probeTimeout <= 0 {
		probeTimeout = defaultMP3ProbeTimeout
	}
	probeMaxBytes := cfg.ProbeMaxBytes
	if probeMaxBytes <= 0 {
		probeMaxBytes = defaultMP3ProbeMaxByte
	}

	// Bound first-frame probing by both wall-clock timeout and byte budget so a
	// server that responds 200 OK without sending valid MP3 frames cannot hang
	// mp3.NewDecoder forever before the playback watchdog starts.
	probeReader := newProbeBudgetReader(audioSrc, probeMaxBytes)
	probeTimedOut := false
	var probeMu sync.Mutex
	probeTimer := time.AfterFunc(probeTimeout, func() {
		probeMu.Lock()
		probeTimedOut = true
		probeMu.Unlock()
		cancel()
		_ = resp.Body.Close()
	})

	// Hide any io.Seeker implementation so go-mp3 operates strictly in streaming mode.
	dec, err := mp3.NewDecoder(struct{ io.Reader }{probeReader})
	probeTimer.Stop()
	probeReader.disableBudget()

	if err != nil {
		_ = resp.Body.Close()
		cancel()
		probeMu.Lock()
		timedOut := probeTimedOut
		probeMu.Unlock()
		if timedOut {
			return nil, fmt.Errorf("liveaudio: native MP3 first-frame probe timed out after %s", probeTimeout)
		}
		return nil, fmt.Errorf("%w: %v", ErrUnsupportedNativeFormat, err)
	}
	srcRate := dec.SampleRate()
	if srcRate <= 0 {
		_ = resp.Body.Close()
		cancel()
		return nil, ErrUnsupportedNativeFormat
	}

	ing := &NativeMP3Ingest{
		ring:      ring,
		startedAt: time.Now(),
		cancel:    cancel,
		body:      resp.Body,
	}

	ing.wg.Add(1)
	go func() {
		defer ing.wg.Done()
		defer func() {
			_ = resp.Body.Close()
			transport.CloseIdleConnections()
		}()
		resampler := newStereoLinearResampler(srcRate, PlaybackRate)
		rawBuf := make([]byte, 4+8192)
		inFloat := make([]float32, len(rawBuf)/2)
		var outFloat []float32
		carryLen := 0
		burstAllowance := cfg.Tuning.DelayFrames() + int64(nativeMP3BurstMargin/time.Second)*PlaybackRate
		var pacedStart time.Time

		for {
			if ctx.Err() != nil {
				ring.Cancel()
				return
			}
			n, rerr := dec.Read(rawBuf[carryLen:])
			if n > 0 {
				total := carryLen + n
				aligned := total - (total % 4)
				if aligned > 0 {
					samples := aligned / 2
					if cap(inFloat) < samples {
						inFloat = make([]float32, samples)
					}
					in := inFloat[:samples]
					chunk := rawBuf[:aligned]
					_ = chunk[aligned-1]
					const inv32768 = float32(1.0 / 32768.0)
					for i := range samples {
						s := int16(binary.LittleEndian.Uint16(chunk[i*2 : i*2+2]))
						in[i] = float32(s) * inv32768
					}
					outFloat = resampler.Process(in, outFloat)
					ring.PushStereoFloat32(outFloat)

					// Mild burst-on-connect guard: allow initial delay buffer to fill
					// immediately, then avoid letting a fast pre-buffer burst overrun
					// the bounded pause ring.
					if cfg.Tuning.PaceReadrate {
						written := ring.WrittenFrames()
						if written > burstAllowance {
							if pacedStart.IsZero() {
								pacedStart = time.Now()
							}
							excessFrames := written - burstAllowance
							targetElapsed := time.Duration(float64(excessFrames) * float64(time.Second) / float64(PlaybackRate))
							if sleep := targetElapsed - time.Since(pacedStart); sleep > 5*time.Millisecond {
								if sleep > 100*time.Millisecond {
									sleep = 100 * time.Millisecond
								}
								timer := time.NewTimer(sleep)
								select {
								case <-ctx.Done():
									timer.Stop()
									ring.Cancel()
									return
								case <-timer.C:
								}
							}
						}
					}
				}
				rem := total - aligned
				if rem > 0 {
					copy(rawBuf[:rem], rawBuf[aligned:total])
				}
				carryLen = rem
			}
			if rerr != nil {
				if ctx.Err() != nil {
					ring.Cancel()
					return
				}
				if errors.Is(rerr, io.EOF) {
					ring.Finish("")
				} else {
					ring.Finish(rerr.Error())
				}
				return
			}
		}
	}()

	return ing, nil
}

func (n *NativeMP3Ingest) Kind() IngestKind     { return IngestNativeGo }
func (n *NativeMP3Ingest) Ring() *SharedRing    { return n.ring }
func (n *NativeMP3Ingest) StartedAt() time.Time { return n.startedAt }

func (n *NativeMP3Ingest) Close() error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		n.wg.Wait()
		return nil
	}
	n.closed = true
	cancel := n.cancel
	body := n.body
	n.mu.Unlock()

	n.ring.Cancel()
	if cancel != nil {
		cancel()
	}
	if body != nil {
		_ = body.Close()
	}
	n.wg.Wait()
	return nil
}

func looksLikeNativeMP3ContentType(raw string) bool {
	mime, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(raw)), ";")
	switch mime {
	case "", "audio/mpeg", "audio/mp3", "audio/x-mpeg", "audio/x-mp3", "application/octet-stream", "binary/octet-stream":
		return true
	default:
		return false
	}
}

// probeBudgetReader caps total bytes read during initial MP3 frame probing,
// then switches to unlimited pass-through once decoding begins.
type probeBudgetReader struct {
	src       io.Reader
	mu        sync.Mutex
	budgeting bool
	remaining int64
}

func newProbeBudgetReader(src io.Reader, maxBytes int64) *probeBudgetReader {
	return &probeBudgetReader{
		src:       src,
		budgeting: maxBytes > 0,
		remaining: maxBytes,
	}
}

func (r *probeBudgetReader) disableBudget() {
	r.mu.Lock()
	r.budgeting = false
	r.mu.Unlock()
}

func (r *probeBudgetReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	budgeting := r.budgeting
	rem := r.remaining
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

// icyDemuxReader strips in-band ICY metadata blocks every metaint audio bytes
// so the downstream audio decoder only sees pure MP3 frames while onMeta is
// invoked at the exact stream boundary.
type icyDemuxReader struct {
	src        io.Reader
	metaint    int
	remaining  int
	headerMeta icy.Meta
	current    icy.Meta
	onMeta     func(icy.Meta)
	blockBuf   []byte
}

func newICYDemuxReader(src io.Reader, metaint int, base icy.Meta, onMeta func(icy.Meta)) *icyDemuxReader {
	return &icyDemuxReader{
		src:        src,
		metaint:    metaint,
		remaining:  metaint,
		headerMeta: base,
		current:    base,
		onMeta:     onMeta,
	}
}

func (r *icyDemuxReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining == 0 {
		if err := r.consumeMetaBlock(); err != nil {
			return 0, err
		}
		r.remaining = r.metaint
	}
	limit := min(len(p), r.remaining)
	n, err := r.src.Read(p[:limit])
	r.remaining -= n
	return n, err
}

func (r *icyDemuxReader) consumeMetaBlock() error {
	var lenByte [1]byte
	if _, err := io.ReadFull(r.src, lenByte[:]); err != nil {
		return err
	}
	n := int(lenByte[0]) * 16
	if n == 0 {
		return nil
	}
	if cap(r.blockBuf) < n {
		r.blockBuf = make([]byte, n)
	}
	block := r.blockBuf[:n]
	if _, err := io.ReadFull(r.src, block); err != nil {
		return err
	}
	attrs := icy.ParseBlock(block)
	next := r.current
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
	return nil
}

// stereoLinearResampler converts interleaved stereo float32 PCM from srcRate to dstRate.
type stereoLinearResampler struct {
	srcRate int
	dstRate int
	ratio   float64 // srcRate / dstRate
	pos     float64
	hasPrev bool
	prevL   float32
	prevR   float32
}

func newStereoLinearResampler(srcRate, dstRate int) *stereoLinearResampler {
	return &stereoLinearResampler{
		srcRate: srcRate,
		dstRate: dstRate,
		ratio:   float64(srcRate) / float64(dstRate),
	}
}

func (r *stereoLinearResampler) Process(in []float32, dst []float32) []float32 {
	out := dst[:0]
	inFrames := len(in) / 2
	if inFrames <= 0 {
		return out
	}
	if r.srcRate == r.dstRate {
		return append(out, in[:inFrames*2]...)
	}

	if !r.hasPrev {
		r.prevL = in[0]
		r.prevR = in[1]
		r.hasPrev = true
		r.pos = 0
	}

	limit := float64(inFrames - 1)
	if r.pos < limit {
		est := (int((limit-r.pos)/r.ratio) + 2) * 2
		if cap(out) < est {
			out = make([]float32, 0, est)
		}
		_ = in[inFrames*2-1]
		pos := r.pos
		ratio := r.ratio
		for pos < 0 {
			frac := float32(pos + 1)
			out = append(out, r.prevL+(in[0]-r.prevL)*frac, r.prevR+(in[1]-r.prevR)*frac)
			pos += ratio
		}
		for pos < limit {
			i0 := int(pos)
			frac := float32(pos - float64(i0))
			off := i0 * 2
			l0, r0 := in[off], in[off+1]
			out = append(out, l0+(in[off+2]-l0)*frac, r0+(in[off+3]-r0)*frac)
			pos += ratio
		}
		r.pos = pos
	}

	r.prevL = in[(inFrames-1)*2]
	r.prevR = in[(inFrames-1)*2+1]
	r.pos -= float64(inFrames)
	return out
}
