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

// C ABI structures matching upstream k2-fsa/sherpa-onnx v2.0.1
// (sherpa-onnx/c-api/c-api.h) on 64-bit desktop targets.

type cSherpaFeatureConfig struct {
	sampleRate int32
	featureDim int32
}

type cSherpaOfflineTransducerConfig struct {
	encoder *byte
	decoder *byte
	joiner  *byte
}

type cSherpaSingleModelConfig struct {
	model *byte
}

type cSherpaOfflineWhisperConfig struct {
	encoder                 *byte
	decoder                 *byte
	language                *byte
	task                    *byte
	tailPaddings            int32
	enableTokenTimestamps   int32
	enableSegmentTimestamps int32
}

type cSherpaOfflineCanaryConfig struct {
	encoder *byte
	decoder *byte
	srcLang *byte
	tgtLang *byte
	usePnc  int32
}

type cSherpaOfflineCohereConfig struct {
	encoder  *byte
	decoder  *byte
	language *byte
	usePunct int32
	useITN   int32
}

type cSherpaOfflineFireRedAsrConfig struct {
	encoder *byte
	decoder *byte
}

type cSherpaOfflineMoonshineConfig struct {
	preprocessor    *byte
	encoder         *byte
	uncachedDecoder *byte
	cachedDecoder   *byte
	mergedDecoder   *byte
}

type cSherpaOfflineLMConfig struct {
	model *byte
	scale float32
}

type cSherpaOfflineSenseVoiceConfig struct {
	model    *byte
	language *byte
	useITN   int32
}

type cSherpaOfflineFunASRNanoConfig struct {
	encoderAdaptor *byte
	llm            *byte
	embedding      *byte
	tokenizer      *byte
	systemPrompt   *byte
	userPrompt     *byte
	maxNewTokens   int32
	temperature    float32
	topP           float32
	seed           int32
	language       *byte
	itn            int32
	hotwords       *byte
}

type cSherpaOfflineQwen3ASRConfig struct {
	convFrontend *byte
	encoder      *byte
	decoder      *byte
	tokenizer    *byte
	maxTotalLen  int32
	maxNewTokens int32
	temperature  float32
	topP         float32
	seed         int32
	hotwords     *byte
}

type cSherpaOfflineModelConfig struct {
	transducer       cSherpaOfflineTransducerConfig
	paraformer       cSherpaSingleModelConfig
	nemoCTC          cSherpaSingleModelConfig
	whisper          cSherpaOfflineWhisperConfig
	tdnn             cSherpaSingleModelConfig
	tokens           *byte
	numThreads       int32
	debug            int32
	provider         *byte
	modelType        *byte
	modelingUnit     *byte
	bpeVocab         *byte
	telespeechCTC    *byte
	senseVoice       cSherpaOfflineSenseVoiceConfig
	moonshine        cSherpaOfflineMoonshineConfig
	fireRedAsr       cSherpaOfflineFireRedAsrConfig
	dolphin          cSherpaSingleModelConfig
	zipformerCTC     cSherpaSingleModelConfig
	canary           cSherpaOfflineCanaryConfig
	wenetCTC         cSherpaSingleModelConfig
	omnilingual      cSherpaSingleModelConfig
	medasr           cSherpaSingleModelConfig
	funasrNano       cSherpaOfflineFunASRNanoConfig
	fireRedAsrCTC    cSherpaSingleModelConfig
	qwen3ASR         cSherpaOfflineQwen3ASRConfig
	cohereTranscribe cSherpaOfflineCohereConfig
}

type cSherpaHomophoneReplacerConfig struct {
	dictDir  *byte
	lexicon  *byte
	ruleFsts *byte
}

type cSherpaOfflineCtcFstDecoderConfig struct {
	graph     *byte
	maxActive int32
}

type cSherpaOfflineRecognizerConfig struct {
	featConfig     cSherpaFeatureConfig
	modelConfig    cSherpaOfflineModelConfig
	lmConfig       cSherpaOfflineLMConfig
	decodingMethod *byte
	maxActivePaths int32
	hotwordsFile   *byte
	hotwordsScore  float32
	ruleFsts       *byte
	ruleFars       *byte
	blankPenalty   float32
	hr             cSherpaHomophoneReplacerConfig
	ctcFstDecoder  cSherpaOfflineCtcFstDecoderConfig
}

type cSherpaOfflineRecognizerResult struct {
	text              *byte
	timestamps        *float32
	count             int32
	tokens            *byte
	tokensArr         **byte
	json              *byte
	lang              *byte
	emotion           *byte
	event             *byte
	durations         *float32
	ysLogProbs        *float32
	segmentTimestamps *float32
	segmentDurations  *float32
	segmentTexts      *byte
	segmentTextsArr   **byte
	segmentCount      int32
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
	getVersionStr func() *byte

	createOfflineRecognizer        func(*cSherpaOfflineRecognizerConfig) uintptr
	destroyOfflineRecognizer       func(uintptr)
	createOfflineStream            func(uintptr) uintptr
	destroyOfflineStream           func(uintptr)
	acceptWaveformOffline          func(stream uintptr, sampleRate int32, samples *float32, n int32)
	decodeOfflineStream            func(recognizer, stream uintptr)
	getOfflineStreamResult         func(stream uintptr) *cSherpaOfflineRecognizerResult
	destroyOfflineRecognizerResult func(*cSherpaOfflineRecognizerResult)

	createVAD            func(*cSherpaVadModelConfig, float32) uintptr
	destroyVAD           func(uintptr)
	vadAcceptWaveform    func(vad uintptr, samples *float32, n int32)
	vadEmpty             func(uintptr) int32
	vadDetected          func(uintptr) int32
	vadFront             func(uintptr) *cSherpaSpeechSegment
	vadPop               func(uintptr)
	vadFlush             func(uintptr)
	vadReset             func(uintptr)
	destroySpeechSegment func(*cSherpaSpeechSegment)
}

var (
	sherpaLoadMu   sync.Mutex
	sherpaLoaded   bool
	sherpaLoadedAt string
	sherpaAPI      sherpaNativeAPI
)

// loadVerifiedSherpaAPI verifies every pinned native library in runtimeDir
// against the compile-time SHA-256 manifest before opening it with purego.
// It must only be invoked inside the isolated speech worker subprocess.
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
		libPath := filepath.Join(runtimeDir, lf.Name)
		h, err := openSharedLibrary(libPath)
		if err != nil {
			return nil, fmt.Errorf("%w: load %s: %v", ErrRuntime, lf.Name, err)
		}
		if strings.Contains(lf.Name, "sherpa-onnx-c-api") {
			apiHandle = h
			apiName = lf.Name
		}
	}
	if apiHandle == 0 {
		return nil, fmt.Errorf("%w: sherpa-onnx C API library missing from manifest", ErrRuntime)
	}

	bindings := []struct {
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
	}
	for _, b := range bindings {
		addr, err := resolveSharedSymbol(apiHandle, b.sym)
		if err != nil || addr == 0 {
			return nil, fmt.Errorf("%w: %s missing symbol %s", ErrRuntime, apiName, b.sym)
		}
		purego.RegisterFunc(b.dst, addr)
	}

	ver := strings.TrimSpace(copyCString(sherpaAPI.getVersionStr()))
	if ver != NativeRuntimeVersion {
		return nil, fmt.Errorf("%w: unexpected sherpa-onnx version %q (want %q)", ErrRuntime, ver, NativeRuntimeVersion)
	}

	sherpaLoaded = true
	sherpaLoadedAt = runtimeDir
	return &sherpaAPI, nil
}

type cStringArena struct {
	bufs [][]byte
}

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
	const maxLen = 1 << 20
	n := 0
	for n < maxLen && *(*byte)(unsafe.Add(unsafe.Pointer(p), n)) != 0 {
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

// sileroMaxSpeechDuration keeps Silero VAD's soft chunk target fixed at the
// validated 8-second setting for SenseVoice models that enforce the user's
// 2-8s caption limit after ASR via token timestamps, avoiding premature VAD
// audio cuts that degrade recognition accuracy at 2-7s settings.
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
		featConfig: cSherpaFeatureConfig{
			sampleRate: nativeSampleRate,
			featureDim: 80,
		},
		decodingMethod: arena.add("greedy_search"),
	}
	mc := &recCfg.modelConfig
	mc.numThreads = int32(EffectiveThreads(cfg.Threads))
	mc.provider = arena.add("cpu")

	switch cfg.Model {
	case "sensevoice-small-int8", "sensevoice-small-yue-int8":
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
			maxTotalLen:  768,
			maxNewTokens: 256,
			temperature:  1e-6,
			topP:         0.8,
			seed:         42,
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
	vadThreshold, vadMinSilence, vadMinSpeech := sileroVADParams(cfg.Model, cfg.VADProfile)
	vadCfg := cSherpaVadModelConfig{
		sileroVad: cSherpaSileroVadConfig{
			model:              arena.add(cfg.VAD),
			threshold:          vadThreshold,
			minSilenceDuration: vadMinSilence,
			minSpeechDuration:  vadMinSpeech,
			windowSize:         nativeVADWindow,
			maxSpeechDuration:  sileroMaxSpeechDuration(cfg.Model, maxSeg),
		},
		sampleRate: nativeSampleRate,
		numThreads: 1,
		provider:   arena.add("cpu"),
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

	return &nativeEngine{
		api:           api,
		recognizer:    rec,
		vad:           vad,
		maxSegSecs:    maxSeg,
		vadPadSamples: padSamples,
	}, nil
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

	out := decodedResult{
		text: strings.TrimSpace(copyCString(res.text)),
	}
	if res.count > 0 && res.count <= maxResultTokens && res.timestamps != nil && res.tokensArr != nil {
		n := int(res.count)
		rawTS := unsafe.Slice(res.timestamps, n)
		rawToks := unsafe.Slice(res.tokensArr, n)
		out.timestamps = make([]float32, n)
		copy(out.timestamps, rawTS)
		out.tokens = make([]string, n)
		for i := range n {
			out.tokens[i] = copyCString(rawToks[i])
		}
	}
	return out, nil
}
