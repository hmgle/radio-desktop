// Package speech implements optional local speech recognition using an
// isolated native sherpa-onnx subprocess worker (purego C API + Silero VAD)
// and SHA-256-verified ONNX models.
package speech

import (
	"errors"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"radio-desktop/internal/model"
)

const (
	DefaultModelID        = "sensevoice-small-int8"
	DefaultLanguage       = "auto"
	DefaultMaxSegmentSecs = 8
	MinSegmentSecs        = 2
	MaxSegmentSecs        = 8
	VADProfileStandard    = "standard"
	VADProfileHighRecall  = "high-recall"
	DefaultVADProfile     = VADProfileHighRecall
	MaxThreads            = 32
	RuntimeDirName        = NativeRuntimeDirName
	VADModelID            = "silero-vad"
)

// Domain errors using stable "radio:" i18n keys rendered by the frontend.
var (
	ErrPlatform  = errors.New("radio:subtitlePlatform")
	ErrRuntime   = errors.New("radio:subtitleRuntime")
	ErrModel     = errors.New("radio:subtitleModel")
	ErrIntegrity = errors.New("radio:subtitleIntegrity")
	ErrSpace     = errors.New("radio:subtitleSpace")
	ErrBusy      = errors.New("radio:subtitleBusy")
	ErrSettings  = errors.New("radio:subtitleSettings")
	ErrFfmpeg    = errors.New("radio:subtitleFfmpeg")
	ErrTimeout   = errors.New("radio:subtitleTimeout")
)

// Config specifies runtime paths, model preferences, and HTTP transport policy.
type Config struct {
	DataDir        string
	Model          string
	Language       string
	Threads        int
	MaxSegmentSecs int
	VADProfile     string
	ModelMirror    string
	FfmpegPath     string
	UserAgent      string
	Transport      http.RoundTripper
	ProxyMode      string
	ProxyURL       string
}

func (c Config) normalized() Config {
	out := c
	if strings.TrimSpace(out.Model) == "" {
		out.Model = DefaultModelID
	}
	if strings.TrimSpace(out.Language) == "" {
		out.Language = DefaultLanguage
	}
	if out.MaxSegmentSecs < MinSegmentSecs || out.MaxSegmentSecs > MaxSegmentSecs {
		out.MaxSegmentSecs = DefaultMaxSegmentSecs
	}
	out.VADProfile = EffectiveVADProfile(out.Model, out.VADProfile)
	out.ModelMirror = strings.TrimSpace(out.ModelMirror)
	if out.UserAgent == "" {
		out.UserAgent = "radio-desktop"
	}
	return out
}

// EffectiveThreads returns the thread count to pass to sherpa-onnx.
// 0 chooses half the logical CPU cores clamped to [1, 4].
func EffectiveThreads(threads int) int {
	if threads > 0 {
		if threads > MaxThreads {
			return MaxThreads
		}
		return threads
	}
	n := runtime.NumCPU() / 2
	if n < 1 {
		return 1
	}
	if n > 4 {
		return 4
	}
	return n
}

// EffectiveVADProfile returns the active Silero VAD sensitivity profile for modelID.
// High-recall detection is the default for the official SenseVoice model and is
// strictly scoped to it so other models (Qwen3) always retain conservative defaults.
func EffectiveVADProfile(modelID, profile string) string {
	if strings.TrimSpace(modelID) == "" {
		modelID = DefaultModelID
	}
	p := strings.TrimSpace(profile)
	if p == "" {
		p = DefaultVADProfile
	}
	if modelID == DefaultModelID && p == VADProfileHighRecall {
		return VADProfileHighRecall
	}
	return VADProfileStandard
}

// ValidateVADProfile reports whether profile is a supported Silero VAD sensitivity preset.
func ValidateVADProfile(profile string) error {
	switch strings.TrimSpace(profile) {
	case "", VADProfileStandard, VADProfileHighRecall:
		return nil
	default:
		return ErrSettings
	}
}

func supportsTokenTimestampSplit(modelID string) bool {
	if strings.TrimSpace(modelID) == "" {
		modelID = DefaultModelID
	}
	return modelID == DefaultModelID
}

func supportsVADContextPadding(modelID string) bool {
	if strings.TrimSpace(modelID) == "" {
		modelID = DefaultModelID
	}
	return modelID == DefaultModelID
}

// IsSlowForLive reports whether modelID is an autoregressive or heavy model
// that may exceed live subtitle delay budgets on typical CPUs.
func IsSlowForLive(modelID string) bool {
	if strings.TrimSpace(modelID) == "" {
		modelID = DefaultModelID
	}
	return modelID == "qwen3-asr-0.6b-int8"
}

// SourceKey returns the cache compatibility key for partial transcription checkpoints.
func (c Config) SourceKey() string {
	n := c.normalized()
	tag := "clip1"
	switch {
	case supportsVADContextPadding(n.Model):
		tag = "clip3"
	case supportsTokenTimestampSplit(n.Model):
		tag = "clip2"
	}
	key := n.Model + ":" + n.Language + ":" + strconv.Itoa(n.MaxSegmentSecs) + ":" + tag
	if n.VADProfile == VADProfileHighRecall {
		key += ":vad-high-recall"
	}
	return key
}

// ModelSpec defines a model entry from the embedded manifest.
type ModelSpec struct {
	ID         string      `json:"id"`
	License    string      `json:"license"`
	LicenseURL string      `json:"license_url"`
	Files      []ModelFile `json:"files"`
}

// ModelFile defines a single file within a model entry.
type ModelFile struct {
	Path   string `json:"path"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// ModelInfo describes a selectable speech model and its local install state.
type ModelInfo struct {
	ID         string   `json:"id"`
	Bytes      int64    `json:"bytes"`
	License    string   `json:"license"`
	LicenseURL string   `json:"licenseUrl"`
	Present    bool     `json:"present"`
	Languages  []string `json:"languages"`
}

// DoctorReport summarizes local speech recognition readiness for the Settings UI.
type DoctorReport struct {
	Platform          string `json:"platform"`
	PlatformSupported bool   `json:"platformSupported"`
	FfmpegOK          bool   `json:"ffmpegOk"`
	FfmpegDetail      string `json:"ffmpegDetail,omitempty"`
	RuntimeOK         bool   `json:"runtimeOk"`
	RuntimeUnchecked  bool   `json:"runtimeUnchecked,omitempty"`
	RuntimeDetail     string `json:"runtimeDetail,omitempty"`
	RuntimeBytes      int64  `json:"runtimeBytes,omitempty"`
	ModelID           string `json:"modelId"`
	ModelOK           bool   `json:"modelOk"`
	ModelDetail       string `json:"modelDetail,omitempty"`
	Ready             bool   `json:"ready"`
}

// TaskProgress reports live progress for runtime setup, model installation, or combined preparation.
type TaskProgress struct {
	TaskID     uint64 `json:"taskId,omitempty"` // initial revision, stable across progress events
	Revision   uint64 `json:"revision"`
	Kind       string `json:"kind"` // "setup" | "model-install" | "prepare" | ""
	ModelID    string `json:"modelId,omitempty"`
	Stage      string `json:"stage,omitempty"`
	File       string `json:"file,omitempty"`
	DoneBytes  int64  `json:"doneBytes,omitempty"`
	TotalBytes int64  `json:"totalBytes,omitempty"`
	Running    bool   `json:"running"`
	Error      string `json:"error,omitempty"`
}

// Segment is one recognized speech utterance in media time (milliseconds).
// Words optionally carries flat [relStartMs, endUTF16, ...] highlight units.
type Segment struct {
	StartMs int64          `json:"startMs"`
	EndMs   int64          `json:"endMs"`
	Text    string         `json:"text"`
	Words   model.CueWords `json:"words,omitempty"`
}

// ValidateModel reports whether id is a selectable ASR model in the embedded manifest.
func ValidateModel(id string) error {
	if _, err := RequiredModels(id); err != nil {
		return err
	}
	return nil
}

// ValidateLanguage reports whether lang is valid for the given model id.
func ValidateLanguage(modelID, lang string) error {
	if modelID == "" {
		modelID = DefaultModelID
	}
	if lang == "" {
		lang = DefaultLanguage
	}
	if !slices.Contains(modelLanguages(modelID), lang) {
		return ErrSettings
	}
	return nil
}

// ValidateMirrorURL validates an optional HTTP(S) base URL for model downloads.
func ValidateMirrorURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ErrSettings
	}
	return nil
}

// CleanText strips control/format characters and collapses whitespace.
func CleanText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := true
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(b.String())
}

// HasSpeechContent reports whether s contains at least one Unicode letter or
// number, filtering out whitespace-, symbol-, and punctuation-only ASR noise
// while preserving valid short utterances such as "嗯", "对", "OK", or "1".
func HasSpeechContent(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

// RedactURLs replaces URLs in diagnostic strings with their scheme+host only.
func RedactURLs(s string) string {
	fields := strings.Fields(s)
	changed := false
	for i, f := range fields {
		leftTrim := strings.TrimLeft(f, `"'(<[`)
		prefix := f[:len(f)-len(leftTrim)]
		lower := strings.ToLower(leftTrim)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			trimmed := strings.TrimRight(leftTrim, `,.;:)'">]`)
			suffix := leftTrim[len(trimmed):]
			if u, err := url.Parse(trimmed); err == nil && u.Host != "" {
				fields[i] = prefix + u.Scheme + "://" + u.Host + "/…" + suffix
				changed = true
			}
		}
	}
	if !changed {
		return s
	}
	return strings.Join(fields, " ")
}
