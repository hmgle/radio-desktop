package liveaudio

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"radio-desktop/internal/media"
)

type IngestKind string

const (
	IngestFFmpeg             IngestKind = "ffmpeg"
	IngestNativeGo           IngestKind = "native-mp3"
	defaultFFmpegTimeoutSecs            = 20
	defaultMaxStderrBytes               = 16 * 1024
)

type Ingest interface {
	Kind() IngestKind
	Ring() *SharedRing
	StartedAt() time.Time
	Close() error
}

// GracefulStopper stops producing new frames and finishes the ring with EOF
// instead of cancelling it, allowing active readers (such as recorders) to drain
// buffered PCM cleanly.
type GracefulStopper interface {
	StopGraceful() error
}

type baseIngest struct {
	kind      IngestKind
	ring      *SharedRing
	startedAt time.Time
	mu        sync.Mutex
	cancel    context.CancelFunc
	onClose   func()
	closed    bool
	graceful  atomic.Bool
	wg        sync.WaitGroup
}

func (b *baseIngest) Kind() IngestKind     { return b.kind }
func (b *baseIngest) Ring() *SharedRing    { return b.ring }
func (b *baseIngest) StartedAt() time.Time { return b.startedAt }

func (b *baseIngest) closeWithMode(graceful bool) error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.wg.Wait()
		return nil
	}
	b.closed = true
	if graceful {
		b.graceful.Store(true)
	}
	cancel, onClose := b.cancel, b.onClose
	b.mu.Unlock()
	if !graceful {
		b.ring.Cancel()
	}
	if cancel != nil {
		cancel()
	}
	if onClose != nil {
		onClose()
	}
	b.wg.Wait()
	if graceful {
		b.ring.Finish("")
	}
	return nil
}

func (b *baseIngest) Close() error        { return b.closeWithMode(false) }
func (b *baseIngest) StopGraceful() error { return b.closeWithMode(true) }

func pumpAligned(r io.Reader, align, chunkBytes int, onChunk func([]byte) bool) error {
	rawBuf, carry := make([]byte, align+chunkBytes), 0
	for {
		n, err := r.Read(rawBuf[carry:])
		if n > 0 {
			total := carry + n
			aligned := total - (total % align)
			if aligned > 0 && !onChunk(rawBuf[:aligned]) {
				return nil
			}
			carry = copy(rawBuf, rawBuf[aligned:total])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

type FFmpegConfig struct {
	FfmpegPath, URL, UserAgent string
	TimeoutSecs                int
	Env                        []string
	Tuning                     Tuning
	ConfigureCmd               func(*exec.Cmd)
	MaxStderrBytes             int
}

var ffmpegStreamTitleMarker = []byte("] Metadata update for StreamTitle: ")

type FFmpegIngest struct{ baseIngest }

func StartFFmpegIngest(parent context.Context, cfg FFmpegConfig) (*FFmpegIngest, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, errors.New("liveaudio: empty stream URL")
	}
	ffmpegBin := strings.TrimSpace(cfg.FfmpegPath)
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	timeoutSecs := cfg.TimeoutSecs
	if timeoutSecs <= 0 {
		timeoutSecs = defaultFFmpegTimeoutSecs
	}
	maxStderr := cfg.MaxStderrBytes
	if maxStderr <= 0 {
		maxStderr = defaultMaxStderrBytes
	}

	ring := NewSharedRing(cfg.Tuning.RingCapacityFrames())
	ctx, cancel := context.WithCancel(parent)
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "verbose"}
	if strings.HasPrefix(cfg.URL, "http://") || strings.HasPrefix(cfg.URL, "https://") {
		args = append(args, "-rw_timeout", strconv.FormatInt(int64(timeoutSecs)*1_000_000, 10))
		if cfg.UserAgent != "" {
			args = append(args, "-user_agent", cfg.UserAgent)
		}
	}
	if cfg.Tuning.PaceReadrate {
		args = append(args, "-readrate", "1")
	}
	args = append(args, "-i", cfg.URL, "-map", "0:a:0", "-vn",
		"-ac", strconv.Itoa(PlaybackChannels), "-ar", strconv.Itoa(PlaybackRate), "-f", "f32le", "pipe:1")

	cmd := exec.CommandContext(ctx, ffmpegBin, args...)
	if len(cfg.Env) > 0 {
		cmd.Env = cfg.Env
	}
	if cfg.ConfigureCmd != nil {
		cfg.ConfigureCmd(cmd)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("liveaudio: start ffmpeg: %w", err)
	}

	ing := &FFmpegIngest{baseIngest{
		kind: IngestFFmpeg, ring: ring, startedAt: time.Now(), cancel: cancel,
		onClose: func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		},
	}}
	var stderrMu sync.Mutex
	var stderrDiag []byte

	ing.wg.Add(2)
	go func() {
		defer ing.wg.Done()
		br := bufio.NewReaderSize(stderr, 16*1024)
		for {
			line, rerr := media.ReadLineBounded(br, 16*1024, true)
			if title, ok := ParseFFmpegICYTitle(line); ok {
				ring.PushTitle(title)
			} else if len(line) > 0 && (!bytes.HasPrefix(line, []byte("[")) || bytes.Contains(line, []byte("Error ")) || bytes.Contains(line, []byte("error"))) {
				stderrMu.Lock()
				if stderrDiag = append(stderrDiag, line...); len(stderrDiag) > maxStderr {
					stderrDiag = stderrDiag[len(stderrDiag)-maxStderr:]
				}
				stderrMu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}()
	go func() {
		defer ing.wg.Done()
		floatBuf := make([]float32, 2050)
		readErr := pumpAligned(stdout, PlaybackChannels*4, 8192, func(aligned []byte) bool {
			out, finite := media.LEBytesToFloat32s(floatBuf, aligned)
			floatBuf = out
			for i, v := range out {
				if !finite && v-v != 0 {
					out[i] = 0
				} else {
					out[i] = min(float32(1), max(float32(-1), v))
				}
			}
			ring.PushStereoFloat32(out)
			return true
		})
		waitErr := cmd.Wait()
		switch {
		case ing.graceful.Load():
			ring.Finish("")
		case ctx.Err() != nil:
			ring.Cancel()
		case readErr != nil:
			ring.Finish(readErr.Error())
		case waitErr != nil:
			stderrMu.Lock()
			diag := strings.TrimSpace(string(stderrDiag))
			stderrMu.Unlock()
			if diag == "" {
				diag = waitErr.Error()
			}
			ring.Finish(diag)
		default:
			ring.Finish("")
		}
	}()
	return ing, nil
}

func ParseFFmpegICYTitle(line []byte) (string, bool) {
	idx := bytes.Index(line, ffmpegStreamTitleMarker)
	if idx < 0 {
		return "", false
	}
	return strings.TrimSpace(string(bytes.TrimRight(line[idx+len(ffmpegStreamTitleMarker):], "\r\n"))), true
}
