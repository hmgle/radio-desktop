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
	"time"

	"radio-desktop/internal/media"
)

// IngestKind identifies which backend decoder is feeding SharedRing.
type IngestKind string

const (
	IngestFFmpeg   IngestKind = "ffmpeg"
	IngestNativeGo IngestKind = "native-mp3"
)

// Ingest streams decoded 48 kHz stereo PCM into a SharedRing.
type Ingest interface {
	Kind() IngestKind
	Ring() *SharedRing
	StartedAt() time.Time
	Close() error
}

// FFmpegConfig configures an FFmpeg-backed live ingest process.
type FFmpegConfig struct {
	FfmpegPath     string
	URL            string
	UserAgent      string
	TimeoutSecs    int
	Env            []string // optional subprocess environment (e.g. proxy isolation)
	Tuning         Tuning
	ConfigureCmd   func(*exec.Cmd) // optional platform process-group configuration
	MaxStderrBytes int
}

const (
	defaultFFmpegTimeoutSecs = 20
	defaultMaxStderrBytes    = 16 * 1024
)

var ffmpegStreamTitleMarker = []byte("] Metadata update for StreamTitle: ")

// FFmpegIngest runs a single FFmpeg process decoding an arbitrary live stream
// (MP3, AAC, HE-AAC, Ogg, Opus, HLS) into 48 kHz stereo float32 PCM while
// parsing in-band ICY StreamTitle updates from stderr.
type FFmpegIngest struct {
	ring      *SharedRing
	startedAt time.Time

	mu     sync.Mutex
	cmd    *exec.Cmd
	cancel context.CancelFunc
	closed bool
	wg     sync.WaitGroup
}

// StartFFmpegIngest spawns FFmpeg to decode cfg.URL into a newly allocated SharedRing.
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

	args := []string{
		"-hide_banner",
		"-nostdin",
		"-loglevel", "verbose",
	}
	if strings.HasPrefix(cfg.URL, "http://") || strings.HasPrefix(cfg.URL, "https://") {
		args = append(args,
			"-rw_timeout", strconv.FormatInt(int64(timeoutSecs)*1_000_000, 10),
		)
		if cfg.UserAgent != "" {
			args = append(args, "-user_agent", cfg.UserAgent)
		}
	}
	if cfg.Tuning.PaceReadrate {
		args = append(args, "-readrate", "1")
	}
	args = append(args,
		"-i", cfg.URL,
		"-map", "0:a:0",
		"-vn",
		"-ac", strconv.Itoa(PlaybackChannels),
		"-ar", strconv.Itoa(PlaybackRate),
		"-f", "f32le",
		"pipe:1",
	)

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

	ing := &FFmpegIngest{
		ring:      ring,
		startedAt: time.Now(),
		cmd:       cmd,
		cancel:    cancel,
	}

	var stderrMu sync.Mutex
	var stderrDiag []byte

	ing.wg.Add(2)
	go func() {
		defer ing.wg.Done()
		br := bufio.NewReaderSize(stderr, 16*1024)
		for {
			line, rerr := media.ReadLineBounded(br, 16*1024, true)
			if len(line) > 0 {
				if title, ok := ParseFFmpegICYTitle(line); ok {
					ring.PushTitle(title)
				} else if !bytes.HasPrefix(line, []byte("[")) || bytes.Contains(line, []byte("Error ")) || bytes.Contains(line, []byte("error")) {
					stderrMu.Lock()
					stderrDiag = append(stderrDiag, line...)
					if len(stderrDiag) > maxStderr {
						stderrDiag = stderrDiag[len(stderrDiag)-maxStderr:]
					}
					stderrMu.Unlock()
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	go func() {
		defer ing.wg.Done()
		const bytesPerFrame = PlaybackChannels * 4
		rawBuf := make([]byte, bytesPerFrame+8192)
		carryLen := 0
		floatBuf := make([]float32, len(rawBuf)/4)
		var readErr error
		for {
			n, rerr := stdout.Read(rawBuf[carryLen:])
			if n > 0 {
				total := carryLen + n
				aligned := total - (total % bytesPerFrame)
				if aligned > 0 {
					out, finite := media.LEBytesToFloat32s(floatBuf, rawBuf[:aligned])
					floatBuf = out
					if !finite {
						for i, v := range out {
							if v-v != 0 {
								out[i] = 0
							} else if v > 1 {
								out[i] = 1
							} else if v < -1 {
								out[i] = -1
							}
						}
					} else {
						for i, v := range out {
							if v > 1 {
								out[i] = 1
							} else if v < -1 {
								out[i] = -1
							}
						}
					}
					ring.PushStereoFloat32(out)
				}
				rem := total - aligned
				if rem > 0 {
					copy(rawBuf[:rem], rawBuf[aligned:total])
				}
				carryLen = rem
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					readErr = rerr
				}
				break
			}
		}

		waitErr := cmd.Wait()
		if ctx.Err() != nil {
			ring.Cancel()
			return
		}
		if readErr != nil {
			ring.Finish(readErr.Error())
			return
		}
		if waitErr != nil {
			stderrMu.Lock()
			diag := strings.TrimSpace(string(stderrDiag))
			stderrMu.Unlock()
			if diag != "" {
				ring.Finish(diag)
			} else {
				ring.Finish(waitErr.Error())
			}
			return
		}
		ring.Finish("")
	}()

	return ing, nil
}

func (f *FFmpegIngest) Kind() IngestKind     { return IngestFFmpeg }
func (f *FFmpegIngest) Ring() *SharedRing    { return f.ring }
func (f *FFmpegIngest) StartedAt() time.Time { return f.startedAt }

// Close cancels and waits for FFmpeg and its reader goroutines to exit.
func (f *FFmpegIngest) Close() error {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		f.wg.Wait()
		return nil
	}
	f.closed = true
	cancel := f.cancel
	cmd := f.cmd
	f.mu.Unlock()

	f.ring.Cancel()
	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	f.wg.Wait()
	return nil
}

// ParseFFmpegICYTitle extracts the StreamTitle from an FFmpeg verbose stderr line.
func ParseFFmpegICYTitle(line []byte) (string, bool) {
	idx := bytes.Index(line, ffmpegStreamTitleMarker)
	if idx < 0 {
		return "", false
	}
	raw := bytes.TrimRight(line[idx+len(ffmpegStreamTitleMarker):], "\r\n")
	title := strings.TrimSpace(string(raw))
	return title, true
}
