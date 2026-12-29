package speech

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"radio-desktop/internal/media"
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

func sanitizeWorkerEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "MYGO_AUTOMATION") {
			out = append(out, entry)
		}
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
		_, err = fmt.Fprintln(stdout, strings.TrimSpace(copyCString(api.getVersionStr())))
		return err
	case "--chunks", "--live":
		var cfg nativeWorkerConfig
		if err := json.Unmarshal([]byte(args[1]), &cfg); err != nil {
			return fmt.Errorf("invalid speech worker config: %w", err)
		}
		if args[0] == "--chunks" {
			return runNativeChunks(context.Background(), cfg, stdin, stdout)
		}
		return runNativeLive(context.Background(), cfg, stdin, stdout)
	default:
		return fmt.Errorf("unknown speech worker mode: %q", args[0])
	}
}

func newEventEmitter(epoch uint64, stdout io.Writer) func(workerEvent) error {
	return func(ev workerEvent) error {
		ev.V = 1
		ev.Epoch = epoch
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if len(raw)+1 > maxProtocolLineBytes && len(ev.Words) > 0 {
			ev.Words = nil
			raw, err = json.Marshal(ev)
			if err != nil {
				return err
			}
		}
		raw = append(raw, '\n')
		_, err = stdout.Write(raw)
		return err
	}
}

type chunkRequest struct {
	Path        string `json:"path,omitempty"`
	PCMSamples  int    `json:"pcm_samples,omitempty"`
	ClipStartMs *int64 `json:"clip_start_ms,omitempty"`
	ClipEndMs   *int64 `json:"clip_end_ms,omitempty"`
}

func runNativeChunks(ctx context.Context, cfg nativeWorkerConfig, stdin io.Reader, stdout io.Writer) error {
	eng, err := newNativeEngine(ctx, cfg)
	if err != nil {
		return err
	}
	defer eng.close()

	emit := newEventEmitter(cfg.Epoch, stdout)
	if err := emit(workerEvent{Type: "ready"}); err != nil {
		return err
	}

	br := bufio.NewReaderSize(stdin, 64*1024)
	var rawBuf []byte
	var pcmBuf []float32
	for {
		line, err := media.ReadLineBounded(br, maxChunkRequestBytes, false)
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

		var pcm []float32
		if req.PCMSamples > 0 {
			byteLen := int64(req.PCMSamples) * 4
			if byteLen > maxPCMChunkBytes {
				return errors.New("oversized PCM chunk")
			}
			if cap(rawBuf) < int(byteLen) {
				rawBuf = make([]byte, byteLen)
			}
			raw := rawBuf[:byteLen]
			if _, err := io.ReadFull(br, raw); err != nil {
				return err
			}
			var ok bool
			pcmBuf, ok = media.LEBytesToFloat32s(pcmBuf, raw)
			if !ok {
				return errors.New("invalid PCM sample")
			}
			pcm = pcmBuf
		} else if req.Path != "" {
			pcm, err = readPCMFloat32File(req.Path)
			if err != nil {
				return err
			}
		} else {
			return errors.New("missing chunk path")
		}

		eng.api.vadReset(eng.vad)
		if err := processPCMSamples(eng, pcm, req.ClipStartMs, req.ClipEndMs, emit); err != nil {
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
	pcm, ok := media.LEBytesToFloat32s(nil, raw)
	if !ok {
		return nil, errors.New("invalid PCM sample")
	}
	return pcm, nil
}

func processPCMFile(eng *nativeEngine, pcmPath string, clipStartMs, clipEndMs *int64, emit func(workerEvent) error) error {
	pcm, err := readPCMFloat32File(pcmPath)
	if err != nil {
		return err
	}
	return processPCMSamples(eng, pcm, clipStartMs, clipEndMs, emit)
}

type collectedVADCore struct {
	start   int64
	end     int64
	samples []float32 // populated only when vadPadSamples == 0 (preserves VAD buffer directly)
}

func processPCMSamples(
	eng *nativeEngine,
	pcm []float32,
	clipStartMs, clipEndMs *int64,
	emit func(workerEvent) error,
) error {
	var (
		hasClip bool
		clipLo  int64
		clipHi  int64
	)
	if clipStartMs != nil && clipEndMs != nil {
		hasClip = true
		clipLo = (*clipStartMs * nativeSampleRate) / 1000
		clipHi = (*clipEndMs * nativeSampleRate) / 1000
	}

	var cores []collectedVADCore
	pcmLen := int64(len(pcm))
	var prevCoreEnd int64

	collect := func() {
		for eng.api.vadEmpty(eng.vad) == 0 {
			seg := eng.api.vadFront(eng.vad)
			if seg == nil {
				eng.api.vadPop(eng.vad)
				continue
			}
			start := seg.start
			n := int(seg.n)
			hasSamples := n > 0 && seg.samples != nil
			var rawSamples []float32
			if hasSamples && eng.vadPadSamples == 0 {
				rawSamples = make([]float32, n)
				copy(rawSamples, unsafe.Slice(seg.samples, n))
			}
			eng.api.destroySpeechSegment(seg)
			eng.api.vadPop(eng.vad)

			if !hasSamples || start < 0 {
				continue
			}
			segEnd := start + int64(n)

			if eng.vadPadSamples > 0 {
				coreStart := max(int64(0), start, prevCoreEnd)
				coreEnd := min(pcmLen, segEnd)
				if hasClip {
					coreStart = max(coreStart, clipLo)
					coreEnd = min(coreEnd, clipHi)
				}
				if coreEnd <= coreStart || isAllZeroSamples(pcm[coreStart:coreEnd]) {
					continue
				}
				cores = append(cores, collectedVADCore{start: coreStart, end: coreEnd})
				prevCoreEnd = coreEnd
				continue
			}

			if hasClip {
				effStart := max(start, clipLo)
				effEnd := min(segEnd, clipHi)
				if effEnd <= effStart {
					continue
				}
				rawSamples = rawSamples[effStart-start : effEnd-start]
				start, segEnd = effStart, effEnd
			}
			if isAllZeroSamples(rawSamples) {
				continue
			}
			cores = append(cores, collectedVADCore{start: start, end: segEnd, samples: rawSamples})
		}
	}

	// Pass full 512-sample windows directly without copying; zero-pad only a partial tail.
	fullEnd := len(pcm) - (len(pcm) % nativeVADWindow)
	for pos := 0; pos < fullEnd; pos += nativeVADWindow {
		eng.api.vadAcceptWaveform(eng.vad, &pcm[pos], nativeVADWindow)
		collect()
	}
	if fullEnd < len(pcm) {
		var tail [nativeVADWindow]float32
		copy(tail[:], pcm[fullEnd:])
		eng.api.vadAcceptWaveform(eng.vad, &tail[0], nativeVADWindow)
		collect()
	}
	eng.api.vadFlush(eng.vad)
	collect()

	minBound, maxBound := int64(0), pcmLen
	if hasClip {
		minBound = max(minBound, clipLo)
		maxBound = min(maxBound, clipHi)
	}
	pad := int64(eng.vadPadSamples)
	maxDurMs := int64(eng.maxSegSecs) * 1000
	const maxSliceSamples = nativeMaxSliceSecs * nativeSampleRate

	for i, core := range cores {
		start, samples := core.start, core.samples
		if eng.vadPadSamples > 0 {
			leftLimit := minBound
			if i > 0 {
				prevEnd := cores[i-1].end
				leftLimit = max(minBound, prevEnd+(core.start-prevEnd)/2)
			}
			rightLimit := maxBound
			if i+1 < len(cores) {
				nextStart := cores[i+1].start
				rightLimit = min(maxBound, core.end+(nextStart-core.end)/2)
			}
			extStart := max(leftLimit, core.start-pad)
			extEnd := min(rightLimit, core.end+pad)
			if extEnd <= extStart {
				continue
			}
			start, samples = extStart, pcm[extStart:extEnd]
		}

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
					Words:   seg.Words,
				}); err != nil {
					return err
				}
			}
			if err := emit(workerEvent{Type: "listening"}); err != nil {
				return err
			}
		}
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
