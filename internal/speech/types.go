// Package speech implements optional local speech recognition using an
// isolated uv-managed Python 3.12 runtime (sherpa-onnx + Silero VAD) and
// SHA-256-verified ONNX models, mirroring radio-cli's speech subsystem.
package speech

import (
	"errors"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"unicode"
)

const (
	DefaultModelID        = "sensevoice-small-int8"
	DefaultLanguage       = "auto"
	DefaultMaxSegmentSecs = 8
	MinSegmentSecs        = 2
	MaxSegmentSecs        = 8
	MaxThreads            = 32
	RuntimeDirName        = "runtime-2.0.1-v1"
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
	ErrUv        = errors.New("radio:subtitleUv")
	ErrTimeout   = errors.New("radio:subtitleTimeout")
)

// Config specifies runtime paths, model preferences, and HTTP transport policy.
type Config struct {
	DataDir        string
	Model          string
	Language       string
	Threads        int
	MaxSegmentSecs int
	ModelMirror    string
	UvPath         string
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
	if strings.TrimSpace(out.UvPath) == "" {
		out.UvPath = "uv"
	} else {
		out.UvPath = strings.TrimSpace(out.UvPath)
	}
	if strings.TrimSpace(out.FfmpegPath) == "" {
		out.FfmpegPath = "ffmpeg"
	} else {
		out.FfmpegPath = strings.TrimSpace(out.FfmpegPath)
	}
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

// SourceKey returns the cache compatibility key for partial transcription checkpoints.
func (c Config) SourceKey() string {
	n := c.normalized()
	return n.Model + ":" + n.Language + ":" + itoa(n.MaxSegmentSecs) + ":clip1"
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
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
	UvOK              bool   `json:"uvOk"`
	UvDetail          string `json:"uvDetail,omitempty"`
	FfmpegOK          bool   `json:"ffmpegOk"`
	FfmpegDetail      string `json:"ffmpegDetail,omitempty"`
	RuntimeOK         bool   `json:"runtimeOk"`
	RuntimeUnchecked  bool   `json:"runtimeUnchecked,omitempty"`
	RuntimeDetail     string `json:"runtimeDetail,omitempty"`
	ModelID           string `json:"modelId"`
	ModelOK           bool   `json:"modelOk"`
	ModelDetail       string `json:"modelDetail,omitempty"`
	Ready             bool   `json:"ready"`
}

// TaskProgress reports live progress for runtime setup or model installation.
type TaskProgress struct {
	Revision   uint64 `json:"revision"`
	Kind       string `json:"kind"` // "setup" | "model-install" | ""
	ModelID    string `json:"modelId,omitempty"`
	Stage      string `json:"stage,omitempty"`
	File       string `json:"file,omitempty"`
	DoneBytes  int64  `json:"doneBytes,omitempty"`
	TotalBytes int64  `json:"totalBytes,omitempty"`
	Running    bool   `json:"running"`
	Error      string `json:"error,omitempty"`
}

// Segment is one recognized speech utterance in media time (milliseconds).
type Segment struct {
	StartMs int64  `json:"startMs"`
	EndMs   int64  `json:"endMs"`
	Text    string `json:"text"`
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
	switch modelID {
	case "qwen3-asr-0.6b-int8":
		if lang != "auto" {
			return ErrSettings
		}
		return nil
	case "sensevoice-small-yue-int8":
		if lang != "yue" {
			return ErrSettings
		}
		return nil
	default:
		switch lang {
		case "auto", "zh", "yue", "en", "ja", "ko":
			return nil
		default:
			return ErrSettings
		}
	}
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

// RedactURLs replaces URLs in diagnostic strings with their scheme+host only.
func RedactURLs(s string) string {
	fields := strings.Fields(s)
	changed := false
	for i, f := range fields {
		lower := strings.ToLower(f)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			trimmed := strings.TrimRight(f, ",.;:)")
			suffix := f[len(trimmed):]
			if u, err := url.Parse(trimmed); err == nil && u.Host != "" {
				fields[i] = u.Scheme + "://" + u.Host + "/…" + suffix
				changed = true
			}
		}
	}
	if !changed {
		return s
	}
	return strings.Join(fields, " ")
}
