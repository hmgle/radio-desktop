// Package speech implements optional local speech recognition using an isolated
// native sherpa-onnx subprocess worker (purego C API + Silero VAD).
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
	if strings.TrimSpace(c.Model) == "" {
		c.Model = DefaultModelID
	}
	if strings.TrimSpace(c.Language) == "" {
		c.Language = DefaultLanguage
	}
	if c.MaxSegmentSecs < MinSegmentSecs || c.MaxSegmentSecs > MaxSegmentSecs {
		c.MaxSegmentSecs = DefaultMaxSegmentSecs
	}
	c.VADProfile = EffectiveVADProfile(c.Model, c.VADProfile)
	c.ModelMirror = strings.TrimSpace(c.ModelMirror)
	if c.UserAgent == "" {
		c.UserAgent = "radio-desktop"
	}
	return c
}

func EffectiveThreads(threads int) int {
	if threads > 0 {
		return min(MaxThreads, threads)
	}
	return min(4, max(1, runtime.NumCPU()/2))
}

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

func ValidateVADProfile(profile string) error {
	switch strings.TrimSpace(profile) {
	case "", VADProfileStandard, VADProfileHighRecall:
		return nil
	default:
		return ErrSettings
	}
}

func supportsTokenTimestampSplit(modelID string) bool { return isSenseVoiceModel(modelID) }
func supportsVADContextPadding(modelID string) bool   { return isSenseVoiceModel(modelID) }
func isSenseVoiceModel(modelID string) bool {
	m := strings.TrimSpace(modelID)
	return m == "" || m == DefaultModelID
}

func IsSlowForLive(modelID string) bool { return strings.TrimSpace(modelID) == "qwen3-asr-0.6b-int8" }

func (c Config) SourceKey() string {
	n := c.normalized()
	tag := "clip1"
	if isSenseVoiceModel(n.Model) {
		tag = "clip3"
	}
	key := n.Model + ":" + n.Language + ":" + strconv.Itoa(n.MaxSegmentSecs) + ":" + tag
	if n.VADProfile == VADProfileHighRecall {
		key += ":vad-high-recall"
	}
	return key
}

type ModelSpec struct {
	ID         string      `json:"id"`
	License    string      `json:"license"`
	LicenseURL string      `json:"license_url"`
	Files      []ModelFile `json:"files"`
}

type ModelFile struct {
	Path   string `json:"path"`
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type ModelInfo struct {
	ID         string   `json:"id"`
	Bytes      int64    `json:"bytes"`
	License    string   `json:"license"`
	LicenseURL string   `json:"licenseUrl"`
	Present    bool     `json:"present"`
	Languages  []string `json:"languages"`
}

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

type TaskProgress struct {
	TaskID     uint64 `json:"taskId,omitempty"`
	Revision   uint64 `json:"revision"`
	Kind       string `json:"kind"`
	ModelID    string `json:"modelId,omitempty"`
	Stage      string `json:"stage,omitempty"`
	File       string `json:"file,omitempty"`
	DoneBytes  int64  `json:"doneBytes,omitempty"`
	TotalBytes int64  `json:"totalBytes,omitempty"`
	Running    bool   `json:"running"`
	Error      string `json:"error,omitempty"`
}

type Segment struct {
	StartMs int64          `json:"startMs"`
	EndMs   int64          `json:"endMs"`
	Text    string         `json:"text"`
	Words   model.CueWords `json:"words,omitempty"`
}

func ValidateModel(id string) error {
	_, err := RequiredModels(id)
	return err
}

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

func HasSpeechContent(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

func RedactURLs(s string) string {
	fields := strings.Fields(s)
	changed := false
	for i, f := range fields {
		left := strings.TrimLeft(f, `"'(<[`)
		prefix := f[:len(f)-len(left)]
		if lower := strings.ToLower(left); strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			trimmed := strings.TrimRight(left, `,.;:)'">]`)
			if u, err := url.Parse(trimmed); err == nil && u.Host != "" {
				fields[i] = prefix + u.Scheme + "://" + u.Host + "/…" + left[len(trimmed):]
				changed = true
			}
		}
	}
	if !changed {
		return s
	}
	return strings.Join(fields, " ")
}
