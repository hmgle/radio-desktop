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

	"radio-desktop/internal/media"
)

const (
	WorkerFlag                 = "--speech-worker"
	nativeSampleRate           = 16000
	nativeVADWindow            = 512
	nativeVADContextPadMs      = 250
	nativeVADContextPadSamples = nativeVADContextPadMs * nativeSampleRate / 1000
	nativeMaxSliceSecs         = 20
	maxChunkRequestBytes       = 16384
	maxPCMChunkBytes           = 32*nativeSampleRate*4 + 2048
)

var workerCommandFactory = defaultWorkerCommand

func defaultWorkerCommand(args ...string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return buildWorkerCommandFor(runtime.GOOS, exe, args...)
}

func buildWorkerCommandFor(goos, exePath string, args ...string) (*exec.Cmd, error) {
	var cmd *exec.Cmd
	if goos == "darwin" {
		if helper := bundledMacOSHelperPath(exePath); helper != "" {
			cmd = exec.Command(helper, args...)
		}
	}
	if cmd == nil {
		cmd = exec.Command(exePath, append([]string{WorkerFlag}, args...)...)
	}
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if key, _, _ := strings.Cut(entry, "="); !strings.EqualFold(key, "MYGO_AUTOMATION") {
			out = append(out, entry)
		}
	}
	cmd.Env = out
	return cmd, nil
}

func bundledMacOSHelperPath(exePath string) string {
	if exePath == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = real
	}
	macOSDir := filepath.Dir(exePath)
	contentsDir := filepath.Dir(macOSDir)
	if filepath.Base(macOSDir) != "MacOS" || filepath.Base(contentsDir) != "Contents" {
		return ""
	}
	candidate := filepath.Join(contentsDir, "Resources", "bin", "radio-speech-worker")
	if info, err := os.Lstat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
		return candidate
	}
	return ""
}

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
	if args[0] == "--check-runtime" {
		api, err := loadVerifiedSherpaAPI(context.Background(), args[1])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, strings.TrimSpace(copyCString(api.getVersionStr())))
		return err
	}
	if args[0] != "--chunks" && args[0] != "--live" {
		return fmt.Errorf("unknown speech worker mode: %q", args[0])
	}
	var cfg nativeWorkerConfig
	if err := json.Unmarshal([]byte(args[1]), &cfg); err != nil {
		return fmt.Errorf("invalid speech worker config: %w", err)
	}
	eng, err := newNativeEngine(context.Background(), cfg)
	if err != nil {
		return err
	}
	defer eng.close()
	emit := newEventEmitter(cfg.Epoch, stdout)
	readyEv := workerEvent{Type: "ready"}
	if args[0] == "--chunks" {
		readyEv.Capabilities = []string{"pcm_samples"}
	}
	if err := emit(readyEv); err != nil {
		return err
	}
	if args[0] == "--chunks" {
		return runNativeChunks(eng, stdin, emit)
	}
	return runNativeLive(eng, cfg, stdin, emit)
}

func newEventEmitter(epoch uint64, stdout io.Writer) func(workerEvent) error {
	return func(ev workerEvent) error {
		ev.V, ev.Epoch = 1, epoch
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if len(raw)+1 > maxProtocolLineBytes && len(ev.Words) > 0 {
			ev.Words = nil
			if raw, err = json.Marshal(ev); err != nil {
				return err
			}
		}
		_, err = stdout.Write(append(raw, '\n'))
		return err
	}
}

type chunkRequest struct {
	Path        string `json:"path,omitempty"`
	PCMSamples  int    `json:"pcm_samples,omitempty"`
	ClipStartMs *int64 `json:"clip_start_ms,omitempty"`
	ClipEndMs   *int64 `json:"clip_end_ms,omitempty"`
}

func runNativeChunks(eng *nativeEngine, stdin io.Reader, emit func(workerEvent) error) error {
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
		switch {
		case req.PCMSamples > 0:
			byteLen := int64(req.PCMSamples) * 4
			if byteLen > maxPCMChunkBytes {
				return errors.New("oversized PCM chunk")
			}
			if cap(rawBuf) < int(byteLen) {
				rawBuf = make([]byte, byteLen)
			}
			if _, err := io.ReadFull(br, rawBuf[:byteLen]); err != nil {
				return err
			}
			var ok bool
			if pcmBuf, ok = media.LEBytesToFloat32s(pcmBuf, rawBuf[:byteLen]); !ok {
				return errors.New("invalid PCM sample")
			}
			pcm = pcmBuf
		case req.Path != "":
			if pcm, err = readPCMFloat32File(req.Path); err != nil {
				return err
			}
		default:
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

func decodeSlices(startSample int64, samples []float32, decode func([]float32) (decodedResult, error), emit func(workerEvent) error, onDecoded func(segStartMs, segEndMs int64, isLast bool, res decodedResult) error) error {
	const maxSlice = nativeMaxSliceSecs * nativeSampleRate
	for cut := 0; cut < len(samples); cut += maxSlice {
		endIdx := min(cut+maxSlice, len(samples))
		slice := samples[cut:endIdx]
		if isAllZeroSamples(slice) {
			continue
		}
		if err := emit(workerEvent{Type: "decoding"}); err != nil {
			return err
		}
		res, err := decode(slice)
		if err != nil {
			return err
		}
		segStartMs := samplesToMs(startSample + int64(cut))
		if err := onDecoded(segStartMs, max(segStartMs+1, samplesToMs(startSample+int64(endIdx))), endIdx == len(samples), res); err != nil {
			return err
		}
		if err := emit(workerEvent{Type: "listening"}); err != nil {
			return err
		}
	}
	return nil
}

func processPCMSamples(eng *nativeEngine, pcm []float32, clipStartMs, clipEndMs *int64, emit func(workerEvent) error) error {
	hasClip := clipStartMs != nil && clipEndMs != nil
	var clipLo, clipHi int64
	if hasClip {
		clipLo, clipHi = (*clipStartMs*nativeSampleRate)/1000, (*clipEndMs*nativeSampleRate)/1000
	}
	type vadCore struct {
		start, end int64
		samples    []float32
	}
	var cores []vadCore
	pcmLen, prevCoreEnd := int64(len(pcm)), int64(0)
	collect := func() {
		eng.popVAD(eng.vadPadSamples == 0, func(start int64, n int, rawSamples []float32) {
			segEnd := start + int64(n)
			if eng.vadPadSamples > 0 {
				cs, ce := max(int64(0), start, prevCoreEnd), min(pcmLen, segEnd)
				if hasClip {
					cs, ce = max(cs, clipLo), min(ce, clipHi)
				}
				if ce > cs && !isAllZeroSamples(pcm[cs:ce]) {
					cores = append(cores, vadCore{start: cs, end: ce})
					prevCoreEnd = ce
				}
				return
			}
			if hasClip {
				es, ee := max(start, clipLo), min(segEnd, clipHi)
				if ee <= es {
					return
				}
				rawSamples, start, segEnd = rawSamples[es-start:ee-start], es, ee
			}
			if !isAllZeroSamples(rawSamples) {
				cores = append(cores, vadCore{start, segEnd, rawSamples})
			}
		})
	}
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
		minBound, maxBound = max(minBound, clipLo), min(maxBound, clipHi)
	}
	pad, maxDurMs := int64(eng.vadPadSamples), int64(eng.maxSegSecs)*1000
	for i, core := range cores {
		start, samples := core.start, core.samples
		if eng.vadPadSamples > 0 {
			left, right := minBound, maxBound
			if i > 0 {
				left = max(minBound, cores[i-1].end+(core.start-cores[i-1].end)/2)
			}
			if i+1 < len(cores) {
				right = min(maxBound, core.end+(cores[i+1].start-core.end)/2)
			}
			if es, ee := max(left, core.start-pad), min(right, core.end+pad); ee > es {
				start, samples = es, pcm[es:ee]
			} else {
				continue
			}
		}
		if err := decodeSlices(start, samples, eng.decodeSamples, emit, func(segStartMs, segEndMs int64, _ bool, res decodedResult) error {
			for _, seg := range splitSegmentByTimestamps(segStartMs, segEndMs, maxDurMs, res) {
				if err := emit(workerEvent{Type: "segment", StartMs: seg.StartMs, EndMs: seg.EndMs, Text: seg.Text, Words: seg.Words}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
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
