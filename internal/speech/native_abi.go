package speech

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// C ABI layouts matching upstream k2-fsa/sherpa-onnx v2.0.1 on 64-bit desktop targets.
type cSherpaFeatureConfig struct{ sampleRate, featureDim int32 }

type cSherpaOfflineSenseVoiceConfig struct {
	model, language *byte
	useITN          int32
}

type cSherpaOfflineQwen3ASRConfig struct {
	convFrontend, encoder, decoder, tokenizer *byte
	maxTotalLen, maxNewTokens                 int32
	temperature, topP                         float32
	seed                                      int32
	hotwords                                  *byte
}

type cSherpaOfflineModelConfig struct {
	_pad0            [12]uint64 // transducer(24) + paraformer(8) + nemoCTC(8) + whisper(48) + tdnn(8)
	tokens           *byte
	numThreads       int32
	debug            int32
	provider         *byte
	_pad1            [4]uint64 // modelType + modelingUnit + bpeVocab + telespeechCTC
	senseVoice       cSherpaOfflineSenseVoiceConfig
	_pad2            [29]uint64 // moonshine(40)+fireRed(16)+dolphin(8)+zipformer(8)+canary(40)+wenet(8)+omni(8)+medasr(8)+funasr(88)+fireRedCTC(8)
	qwen3ASR         cSherpaOfflineQwen3ASRConfig
	cohereTranscribe [4]uint64 // encoder+decoder+language+usePunct+useITN (32 bytes)
}

type cSherpaOfflineRecognizerConfig struct {
	featConfig     cSherpaFeatureConfig
	modelConfig    cSherpaOfflineModelConfig
	_lmConfig      [2]uint64
	decodingMethod *byte
	_tail          [11]uint64 // maxActivePaths..ctcFstDecoder (88 bytes)
}

type cSherpaOfflineRecognizerResult struct {
	text         *byte
	timestamps   *float32
	count        int32
	tokens       *byte
	tokensArr    **byte
	_pad0        [3]uint64 // json, lang, emotion
	event        *byte
	_pad1        [6]uint64 // durations..segmentTextsArr
	segmentCount int32
}

type cSherpaSileroVadConfig struct {
	model              *byte
	threshold          float32
	minSilenceDuration float32
	minSpeechDuration  float32
	windowSize         int32
	maxSpeechDuration  float32
}

type cSherpaVadModelConfig struct {
	sileroVad  cSherpaSileroVadConfig
	sampleRate int32
	numThreads int32
	provider   *byte
	debug      int32
	tenVad     cSherpaSileroVadConfig
}

type cSherpaSpeechSegment struct {
	start   int64
	samples *float32
	n       int32
}

type sherpaNativeAPI struct {
	getVersionStr                  func() *byte
	createOfflineRecognizer        func(*cSherpaOfflineRecognizerConfig) uintptr
	destroyOfflineRecognizer       func(uintptr)
	createOfflineStream            func(uintptr) uintptr
	destroyOfflineStream           func(uintptr)
	acceptWaveformOffline          func(stream uintptr, sampleRate int32, samples *float32, n int32)
	decodeOfflineStream            func(recognizer, stream uintptr)
	getOfflineStreamResult         func(stream uintptr) *cSherpaOfflineRecognizerResult
	destroyOfflineRecognizerResult func(*cSherpaOfflineRecognizerResult)
	createVAD                      func(*cSherpaVadModelConfig, float32) uintptr
	destroyVAD                     func(uintptr)
	vadAcceptWaveform              func(vad uintptr, samples *float32, n int32)
	vadEmpty                       func(uintptr) int32
	vadDetected                    func(uintptr) int32
	vadFront                       func(uintptr) *cSherpaSpeechSegment
	vadPop                         func(uintptr)
	vadFlush                       func(uintptr)
	vadReset                       func(uintptr)
	destroySpeechSegment           func(*cSherpaSpeechSegment)
}

var (
	sherpaLoadMu   sync.Mutex
	sherpaLoaded   bool
	sherpaLoadedAt string
	sherpaAPI      sherpaNativeAPI
)

func loadVerifiedSherpaAPI(ctx context.Context, runtimeDir string) (*sherpaNativeAPI, error) {
	if runtimeDir == "" {
		return nil, fmt.Errorf("%w: empty runtime directory", ErrRuntime)
	}
	spec, ok := PlatformRuntimeSpec(CurrentPlatformLabel())
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrPlatform, CurrentPlatformLabel())
	}
	if err := verifyNativeRuntimeFiles(ctx, runtimeDir, spec, nil); err != nil {
		return nil, err
	}

	sherpaLoadMu.Lock()
	defer sherpaLoadMu.Unlock()
	if sherpaLoaded {
		if sherpaLoadedAt != runtimeDir {
			return nil, fmt.Errorf("%w: native runtime already loaded from %s", ErrRuntime, sherpaLoadedAt)
		}
		return &sherpaAPI, nil
	}

	var apiHandle uintptr
	var apiName string
	for _, lf := range spec.Files {
		h, err := openSharedLibrary(filepath.Join(runtimeDir, lf.Name))
		if err != nil {
			return nil, fmt.Errorf("%w: load %s: %v", ErrRuntime, lf.Name, err)
		}
		if strings.Contains(lf.Name, "sherpa-onnx-c-api") {
			apiHandle, apiName = h, lf.Name
		}
	}
	if apiHandle == 0 {
		return nil, fmt.Errorf("%w: sherpa-onnx C API library missing from manifest", ErrRuntime)
	}

	for _, b := range []struct {
		sym string
		dst any
	}{
		{"SherpaOnnxGetVersionStr", &sherpaAPI.getVersionStr},
		{"SherpaOnnxCreateOfflineRecognizer", &sherpaAPI.createOfflineRecognizer},
		{"SherpaOnnxDestroyOfflineRecognizer", &sherpaAPI.destroyOfflineRecognizer},
		{"SherpaOnnxCreateOfflineStream", &sherpaAPI.createOfflineStream},
		{"SherpaOnnxDestroyOfflineStream", &sherpaAPI.destroyOfflineStream},
		{"SherpaOnnxAcceptWaveformOffline", &sherpaAPI.acceptWaveformOffline},
		{"SherpaOnnxDecodeOfflineStream", &sherpaAPI.decodeOfflineStream},
		{"SherpaOnnxGetOfflineStreamResult", &sherpaAPI.getOfflineStreamResult},
		{"SherpaOnnxDestroyOfflineRecognizerResult", &sherpaAPI.destroyOfflineRecognizerResult},
		{"SherpaOnnxCreateVoiceActivityDetector", &sherpaAPI.createVAD},
		{"SherpaOnnxDestroyVoiceActivityDetector", &sherpaAPI.destroyVAD},
		{"SherpaOnnxVoiceActivityDetectorAcceptWaveform", &sherpaAPI.vadAcceptWaveform},
		{"SherpaOnnxVoiceActivityDetectorEmpty", &sherpaAPI.vadEmpty},
		{"SherpaOnnxVoiceActivityDetectorDetected", &sherpaAPI.vadDetected},
		{"SherpaOnnxVoiceActivityDetectorFront", &sherpaAPI.vadFront},
		{"SherpaOnnxVoiceActivityDetectorPop", &sherpaAPI.vadPop},
		{"SherpaOnnxVoiceActivityDetectorFlush", &sherpaAPI.vadFlush},
		{"SherpaOnnxVoiceActivityDetectorReset", &sherpaAPI.vadReset},
		{"SherpaOnnxDestroySpeechSegment", &sherpaAPI.destroySpeechSegment},
	} {
		addr, err := resolveSharedSymbol(apiHandle, b.sym)
		if err != nil || addr == 0 {
			return nil, fmt.Errorf("%w: %s missing symbol %s", ErrRuntime, apiName, b.sym)
		}
		purego.RegisterFunc(b.dst, addr)
	}

	if ver := strings.TrimSpace(copyCString(sherpaAPI.getVersionStr())); ver != NativeRuntimeVersion {
		return nil, fmt.Errorf("%w: unexpected sherpa-onnx version %q (want %q)", ErrRuntime, ver, NativeRuntimeVersion)
	}
	sherpaLoaded, sherpaLoadedAt = true, runtimeDir
	return &sherpaAPI, nil
}

type cStringArena struct{ bufs [][]byte }

func (a *cStringArena) add(s string) *byte {
	if s == "" {
		return nil
	}
	b := make([]byte, len(s)+1)
	copy(b, s)
	a.bufs = append(a.bufs, b)
	return &b[0]
}

func copyCString(p *byte) string {
	if p == nil {
		return ""
	}
	n := 0
	for n < 1<<20 && *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
		n++
	}
	if n == 0 {
		return ""
	}
	return string(unsafe.Slice(p, n))
}

type nativeEngine struct {
	api           *sherpaNativeAPI
	recognizer    uintptr
	vad           uintptr
	maxSegSecs    int
	vadPadSamples int
}

type nativeWorkerConfig struct {
	Epoch            uint64 `json:"epoch"`
	RuntimeDir       string `json:"runtime_dir"`
	Model            string `json:"model"`
	ModelDir         string `json:"model_dir"`
	VAD              string `json:"vad"`
	Language         string `json:"language"`
	Threads          int    `json:"threads"`
	MaxSegmentSecs   int    `json:"max_segment_secs"`
	VADProfile       string `json:"vad_profile,omitempty"`
	ForceSegmentSecs int    `json:"force_segment_secs,omitempty"`
	OverlapMs        int    `json:"overlap_ms,omitempty"`
}

func sileroVADParams(modelID, profile string) (threshold, minSilence, minSpeech float32) {
	if EffectiveVADProfile(modelID, profile) == VADProfileHighRecall {
		return 0.30, 0.5, 0.12
	}
	return 0.5, 0.5, 0.25
}

func sileroMaxSpeechDuration(modelID string, maxSegSecs int) float32 {
	if supportsTokenTimestampSplit(modelID) {
		return float32(DefaultMaxSegmentSecs)
	}
	return float32(maxSegSecs)
}

func newNativeEngine(ctx context.Context, cfg nativeWorkerConfig) (*nativeEngine, error) {
	api, err := loadVerifiedSherpaAPI(ctx, cfg.RuntimeDir)
	if err != nil {
		return nil, err
	}
	var arena cStringArena
	recCfg := cSherpaOfflineRecognizerConfig{
		featConfig:     cSherpaFeatureConfig{sampleRate: nativeSampleRate, featureDim: 80},
		decodingMethod: arena.add("greedy_search"),
	}
	mc := &recCfg.modelConfig
	mc.numThreads = int32(EffectiveThreads(cfg.Threads))
	mc.provider = arena.add("cpu")

	switch cfg.Model {
	case "sensevoice-small-int8":
		lang := cfg.Language
		if lang == "" {
			lang = DefaultLanguage
		}
		mc.tokens = arena.add(filepath.Join(cfg.ModelDir, "tokens.txt"))
		mc.senseVoice = cSherpaOfflineSenseVoiceConfig{
			model:    arena.add(filepath.Join(cfg.ModelDir, "model.int8.onnx")),
			language: arena.add(lang),
			useITN:   1,
		}
	case "qwen3-asr-0.6b-int8":
		recCfg.featConfig.featureDim = 128
		mc.qwen3ASR = cSherpaOfflineQwen3ASRConfig{
			convFrontend: arena.add(filepath.Join(cfg.ModelDir, "conv_frontend.onnx")),
			encoder:      arena.add(filepath.Join(cfg.ModelDir, "encoder.int8.onnx")),
			decoder:      arena.add(filepath.Join(cfg.ModelDir, "decoder.int8.onnx")),
			tokenizer:    arena.add(filepath.Join(cfg.ModelDir, "tokenizer")),
			maxTotalLen:  768, maxNewTokens: 256, temperature: 1e-6, topP: 0.8, seed: 42,
		}
	default:
		return nil, fmt.Errorf("%w: unsupported model %q", ErrModel, cfg.Model)
	}

	rec := api.createOfflineRecognizer(&recCfg)
	if rec == 0 {
		runtime.KeepAlive(arena)
		return nil, errors.New("failed to initialize sherpa-onnx offline recognizer")
	}

	maxSeg := cfg.MaxSegmentSecs
	if maxSeg < MinSegmentSecs || maxSeg > MaxSegmentSecs {
		maxSeg = DefaultMaxSegmentSecs
	}
	vadTh, vadSil, vadSp := sileroVADParams(cfg.Model, cfg.VADProfile)
	vadCfg := cSherpaVadModelConfig{
		sileroVad: cSherpaSileroVadConfig{
			model: arena.add(cfg.VAD), threshold: vadTh, minSilenceDuration: vadSil,
			minSpeechDuration: vadSp, windowSize: nativeVADWindow, maxSpeechDuration: sileroMaxSpeechDuration(cfg.Model, maxSeg),
		},
		sampleRate: nativeSampleRate, numThreads: 1, provider: arena.add("cpu"),
	}
	vad := api.createVAD(&vadCfg, 40.0)
	runtime.KeepAlive(arena)
	if vad == 0 {
		api.destroyOfflineRecognizer(rec)
		return nil, errors.New("failed to initialize silero voice activity detector")
	}

	padSamples := 0
	if supportsVADContextPadding(cfg.Model) {
		padSamples = nativeVADContextPadSamples
	}
	return &nativeEngine{api: api, recognizer: rec, vad: vad, maxSegSecs: maxSeg, vadPadSamples: padSamples}, nil
}

func (e *nativeEngine) close() {
	if e == nil || e.api == nil {
		return
	}
	if e.vad != 0 {
		e.api.destroyVAD(e.vad)
		e.vad = 0
	}
	if e.recognizer != 0 {
		e.api.destroyOfflineRecognizer(e.recognizer)
		e.recognizer = 0
	}
}

func (e *nativeEngine) popVAD(copySamples bool, fn func(start int64, n int, samples []float32)) {
	for e.api.vadEmpty(e.vad) == 0 {
		seg := e.api.vadFront(e.vad)
		if seg == nil {
			e.api.vadPop(e.vad)
			continue
		}
		start, n := seg.start, int(seg.n)
		var samples []float32
		hasSamples := n > 0 && seg.samples != nil
		if hasSamples && copySamples {
			samples = make([]float32, n)
			copy(samples, unsafe.Slice(seg.samples, n))
		}
		e.api.destroySpeechSegment(seg)
		e.api.vadPop(e.vad)
		if hasSamples && start >= 0 {
			fn(start, n, samples)
		}
	}
}

func (e *nativeEngine) decodeSamples(samples []float32) (decodedResult, error) {
	if e == nil || e.api == nil {
		return decodedResult{}, errors.New("native speech recognizer is not initialized")
	}
	if len(samples) == 0 {
		return decodedResult{}, nil
	}
	stream := e.api.createOfflineStream(e.recognizer)
	if stream == 0 {
		return decodedResult{}, errors.New("sherpa-onnx failed to create offline stream")
	}
	defer e.api.destroyOfflineStream(stream)
	e.api.acceptWaveformOffline(stream, nativeSampleRate, &samples[0], int32(len(samples)))
	e.api.decodeOfflineStream(e.recognizer, stream)
	res := e.api.getOfflineStreamResult(stream)
	if res == nil {
		return decodedResult{}, errors.New("sherpa-onnx returned nil offline recognizer result")
	}
	defer e.api.destroyOfflineRecognizerResult(res)

	out := decodedResult{text: strings.TrimSpace(copyCString(res.text))}
	if res.count > 0 && res.count <= maxResultTokens && res.timestamps != nil && res.tokensArr != nil {
		n := int(res.count)
		out.timestamps = append([]float32(nil), unsafe.Slice(res.timestamps, n)...)
		rawToks := unsafe.Slice(res.tokensArr, n)
		out.tokens = make([]string, n)
		for i := range n {
			out.tokens[i] = copyCString(rawToks[i])
		}
	}
	return out, nil
}
