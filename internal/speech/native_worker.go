package speech

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"
)

const (
	// WorkerFlag selects the isolated native speech worker mode when self-executing.
	WorkerFlag = "--speech-worker"

	nativeSampleRate           = 16000
	nativeVADWindow            = 512
	nativeVADContextPadMs      = 250
	nativeVADContextPadSamples = nativeVADContextPadMs * nativeSampleRate / 1000
	nativeMaxSliceSecs         = 20
	maxChunkRequestBytes       = 16384
	maxPCMChunkBytes           = 32*nativeSampleRate*4 + 2048
)

// workerCommandFactory allows tests to substitute worker invocation cleanly.
var workerCommandFactory = defaultWorkerCommand

func defaultWorkerCommand(args ...string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return buildWorkerCommandFor(runtime.GOOS, exe, args...)
}

// buildWorkerCommandFor resolves the isolated worker executable.
// On macOS packaged bundles (.app/Contents/MacOS/radio-desktop), it prefers
// the dedicated signed helper at Contents/Resources/bin/radio-speech-worker so
// the main GUI executable keeps strict Hardened Runtime library validation.
// On Linux, Windows, and macOS development runs without the helper, it falls
// back to self-executing with WorkerFlag.
func buildWorkerCommandFor(goos, exePath string, args ...string) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	if goos == "darwin" {
		if helper := bundledMacOSHelperPath(exePath); helper != "" {
			cmd = exec.Command(helper, args...)
		}
	}
	if cmd == nil {
		fullArgs := make([]string, 0, len(args)+1)
		fullArgs = append(fullArgs, WorkerFlag)
		fullArgs = append(fullArgs, args...)
		cmd = exec.Command(exePath, fullArgs...)
	}
	cmd.Env = sanitizeWorkerEnv(os.Environ())
	return cmd, nil
}

// sanitizeWorkerEnv strips parent-only automation hooks (such as MYGO_AUTOMATION)
// so self-executed speech workers never try to bind the GUI's automation socket
// or emit spurious init diagnostics on stderr.
func sanitizeWorkerEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		key := entry
		if eq := strings.IndexByte(entry, '='); eq >= 0 {
			key = entry[:eq]
		}
		if strings.EqualFold(key, "MYGO_AUTOMATION") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func bundledMacOSHelperPath(exePath string) string {
	if exePath == "" {
		return ""
	}
	resolved := exePath
	if real, err := filepath.EvalSymlinks(exePath); err == nil {
		resolved = real
	}
	macOSDir := filepath.Dir(resolved)
	if filepath.Base(macOSDir) != "MacOS" {
		return ""
	}
	contentsDir := filepath.Dir(macOSDir)
	if filepath.Base(contentsDir) != "Contents" {
		return ""
	}
	candidate := filepath.Join(contentsDir, "Resources", "bin", "radio-speech-worker")
	info, err := os.Lstat(candidate)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return ""
	}
	return candidate
}

// RunWorkerMain executes the isolated native sherpa-onnx worker CLI.
// Supported invocations:
//
//	--check-runtime <runtimeDir>
//	--chunks <jsonConfig>
func RunWorkerMain(args []string) int {
	if err := runWorkerCLI(args, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		return 1
	}
	return 0
}

func runWorkerCLI(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 2 {
		return errors.New("invalid speech worker arguments")
	}
	switch args[0] {
	case "--check-runtime":
		api, err := loadVerifiedSherpaAPI(context.Background(), args[1])
		if err != nil {
			return err
		}
		ver := strings.TrimSpace(copyCString(api.getVersionStr()))
		_, err = fmt.Fprintln(stdout, ver)
		return err
	case "--chunks":
		var cfg nativeWorkerConfig
		if err := json.Unmarshal([]byte(args[1]), &cfg); err != nil {
			return fmt.Errorf("invalid speech worker config: %w", err)
		}
		return runNativeChunks(context.Background(), cfg, stdin, stdout)
	case "--live":
		var cfg nativeWorkerConfig
		if err := json.Unmarshal([]byte(args[1]), &cfg); err != nil {
			return fmt.Errorf("invalid speech worker config: %w", err)
		}
		return runNativeLive(context.Background(), cfg, stdin, stdout)
	default:
		return fmt.Errorf("unknown speech worker mode: %q", args[0])
	}
}

type chunkRequest struct {
	Path        string `json:"path"`
	ClipStartMs *int64 `json:"clip_start_ms,omitempty"`
	ClipEndMs   *int64 `json:"clip_end_ms,omitempty"`
}

func runNativeChunks(ctx context.Context, cfg nativeWorkerConfig, stdin io.Reader, stdout io.Writer) error {
	eng, err := newNativeEngine(ctx, cfg)
	if err != nil {
		return err
	}
	defer eng.close()

	emit := func(ev workerEvent) error {
		ev.V = 1
		ev.Epoch = cfg.Epoch
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		_, err = stdout.Write(raw)
		return err
	}

	if err := emit(workerEvent{Type: "ready"}); err != nil {
		return err
	}

	br := bufio.NewReaderSize(stdin, 8192)
	for {
		line, err := readBoundedLine(br, maxChunkRequestBytes)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		var req chunkRequest
		if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
			return fmt.Errorf("invalid chunk request: %w", err)
		}
		if req.Path == "" {
			return errors.New("missing chunk path")
		}
		info, err := os.Stat(req.Path)
		if err != nil {
			return err
		}
		if info.Size() > maxPCMChunkBytes {
			return errors.New("oversized PCM chunk")
		}
		if info.Size()%4 != 0 {
			return errors.New("truncated PCM sample")
		}
		eng.api.vadReset(eng.vad)
		if err := processPCMFile(eng, req.Path, req.ClipStartMs, req.ClipEndMs, emit); err != nil {
			return err
		}
	}
}

func readPCMFloat32File(pcmPath string) ([]float32, error) {
	f, err := os.Open(pcmPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxPCMChunkBytes {
		return nil, errors.New("oversized PCM chunk")
	}
	if info.Size()%4 != 0 {
		return nil, errors.New("truncated PCM sample")
	}

	raw, err := io.ReadAll(io.LimitReader(f, maxPCMChunkBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxPCMChunkBytes {
		return nil, errors.New("oversized PCM chunk")
	}
	if len(raw)%4 != 0 {
		return nil, errors.New("truncated PCM sample")
	}
	nSamples := len(raw) / 4
	pcm := make([]float32, nSamples)
	for i := range nSamples {
		v := math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4 : i*4+4]))
		if v-v != 0 {
			return nil, errors.New("invalid PCM sample")
		}
		pcm[i] = v
	}
	return pcm, nil
}

func processPCMFile(
	eng *nativeEngine,
	pcmPath string,
	clipStartMs, clipEndMs *int64,
	emit func(workerEvent) error,
) error {
	pcm, err := readPCMFloat32File(pcmPath)
	if err != nil {
		return err
	}

	var (
		hasClip        bool
		clipLo         int64
		clipHi         int64
		prevEmittedEnd int64
	)
	if clipStartMs != nil && clipEndMs != nil {
		hasClip = true
		clipLo = (*clipStartMs * nativeSampleRate) / 1000
		clipHi = (*clipEndMs * nativeSampleRate) / 1000
	}

	drain := func() error {
		for eng.api.vadEmpty(eng.vad) == 0 {
			seg := eng.api.vadFront(eng.vad)
			if seg == nil {
				eng.api.vadPop(eng.vad)
				continue
			}
			start := seg.start
			n := int(seg.n)
			var samples []float32
			if n > 0 && seg.samples != nil {
				samples = make([]float32, n)
				copy(samples, unsafe.Slice(seg.samples, n))
			}
			eng.api.destroySpeechSegment(seg)
			eng.api.vadPop(eng.vad)

			if len(samples) == 0 || start < 0 || isAllZeroSamples(samples) {
				continue
			}
			segEnd := start + int64(len(samples))
			if hasClip {
				effStart := max(start, clipLo)
				effEnd := min(segEnd, clipHi)
				if effEnd <= effStart {
					continue
				}
				samples = samples[effStart-start : effEnd-start]
				start = effStart
				segEnd = effEnd
			}

			// Attach bounded acoustic context padding around Silero VAD cuts so
			// soft/unstressed utterance onsets and word tails decode cleanly
			// without overlapping prior segments or crossing clip boundaries.
			if eng.vadPadSamples > 0 && len(pcm) > 0 {
				pad := int64(eng.vadPadSamples)
				minBound := prevEmittedEnd
				maxBound := int64(len(pcm))
				if hasClip {
					if clipLo > minBound {
						minBound = clipLo
					}
					if clipHi < maxBound {
						maxBound = clipHi
					}
				}
				extStart := start
				if start <= int64(len(pcm)) {
					cand := max(minBound, start-pad)
					if cand < start {
						extStart = cand
					}
				}
				extEnd := segEnd
				if segEnd < maxBound {
					cand := min(maxBound, segEnd+pad)
					if cand > segEnd {
						extEnd = cand
					}
				}
				if extStart < start || extEnd > segEnd {
					leftLen := int(start - extStart)
					rightLen := int(extEnd - segEnd)
					padded := make([]float32, leftLen+len(samples)+rightLen)
					if leftLen > 0 {
						copy(padded[:leftLen], pcm[extStart:start])
					}
					copy(padded[leftLen:leftLen+len(samples)], samples)
					if rightLen > 0 {
						copy(padded[leftLen+len(samples):], pcm[segEnd:extEnd])
					}
					samples = padded
					start = extStart
					segEnd = extEnd
				}
			}
			if segEnd > prevEmittedEnd {
				prevEmittedEnd = segEnd
			}

			maxDurMs := int64(eng.maxSegSecs) * 1000
			const maxSliceSamples = nativeMaxSliceSecs * nativeSampleRate
			for cut := 0; cut < len(samples); cut += maxSliceSamples {
				endIdx := min(cut+maxSliceSamples, len(samples))
				slice := samples[cut:endIdx]
				if isAllZeroSamples(slice) {
					continue
				}
				if err := emit(workerEvent{Type: "decoding"}); err != nil {
					return err
				}
				res, err := eng.decodeSamples(slice)
				if err != nil {
					return err
				}
				startMs := (start + int64(cut)) * 1000 / nativeSampleRate
				endMs := max(startMs+1, (start+int64(endIdx))*1000/nativeSampleRate)
				for _, seg := range splitSegmentByTimestamps(startMs, endMs, maxDurMs, res) {
					if err := emit(workerEvent{
						Type:    "segment",
						StartMs: seg.StartMs,
						EndMs:   seg.EndMs,
						Text:    seg.Text,
						LagMs:   0,
					}); err != nil {
						return err
					}
				}
				if err := emit(workerEvent{Type: "listening"}); err != nil {
					return err
				}
			}
		}
		return nil
	}

	frame := make([]float32, nativeVADWindow)
	for pos := 0; pos < len(pcm); pos += nativeVADWindow {
		nSamples := copy(frame, pcm[pos:])
		for i := nSamples; i < nativeVADWindow; i++ {
			frame[i] = 0
		}
		eng.api.vadAcceptWaveform(eng.vad, &frame[0], nativeVADWindow)
		if err := drain(); err != nil {
			return err
		}
	}

	eng.api.vadFlush(eng.vad)
	if err := drain(); err != nil {
		return err
	}
	return emit(workerEvent{Type: "done"})
}

func isAllZeroSamples(samples []float32) bool {
	for _, s := range samples {
		if s != 0 {
			return false
		}
	}
	return true
}
