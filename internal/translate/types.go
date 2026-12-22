// Package translate implements offline neural machine translation for podcast
// and local audio captions using an isolated native Rust worker built on
// fxtranslate (Mozilla Firefox Translations base-memory models, full vocab).
package translate

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

const (
	ModeOff        = "off"
	ModeBilingual  = "bilingual"
	ModeTranslated = "translated"

	DirectionAuto = "auto"
	DirectionEnZh = "en-zh"
	DirectionZhEn = "zh-en"

	PackEnZh = "en-zh"
	PackZhEn = "zh-en"

	VocabModeFull = "full"
)

// Domain errors using stable "radio:" i18n keys rendered by the frontend.
var (
	ErrWorkerMissing = errors.New("radio:translateWorkerMissing")
	ErrWorkerFailed  = errors.New("radio:translateWorkerFailed")
	ErrModel         = errors.New("radio:translateModelMissing")
	ErrIntegrity     = errors.New("radio:translateIntegrity")
	ErrBusy          = errors.New("radio:translateBusy")
	ErrSettings      = errors.New("radio:translateSettings")
	ErrTimeout       = errors.New("radio:translateTimeout")
	ErrSpace         = errors.New("radio:translateSpace")
)

// Config configures translation storage, mirror URL, and HTTP transport.
type Config struct {
	DataDir     string
	ModelMirror string
	UserAgent   string
	Transport   http.RoundTripper
}

func (c Config) normalized() Config {
	out := c
	out.ModelMirror = strings.TrimSpace(out.ModelMirror)
	if strings.TrimSpace(out.UserAgent) == "" {
		out.UserAgent = "radio-desktop"
	}
	return out
}

// ValidateMode reports whether mode is one of off, bilingual, translated.
func ValidateMode(mode string) bool {
	switch mode {
	case ModeOff, ModeBilingual, ModeTranslated:
		return true
	default:
		return false
	}
}

// ValidateDirection reports whether direction is one of auto, en-zh, zh-en.
func ValidateDirection(dir string) bool {
	switch dir {
	case DirectionAuto, DirectionEnZh, DirectionZhEn:
		return true
	default:
		return false
	}
}

// ValidatePackID reports whether packID is a known translation pack.
func ValidatePackID(packID string) bool {
	return packID == PackEnZh || packID == PackZhEn
}

// ValidateMirror checks an optional custom mirror URL prefix.
func ValidateMirror(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" {
		return ErrSettings
	}
	return nil
}

// ModelSpec defines a translation model pack from the embedded manifest.
type ModelSpec struct {
	ID             string      `json:"id"`
	Version        string      `json:"version"`
	Architecture   string      `json:"architecture"`
	SourceLanguage string      `json:"sourceLanguage"`
	TargetLanguage string      `json:"targetLanguage"`
	VocabMode      string      `json:"vocabMode"`
	License        string      `json:"license"`
	LicenseURL     string      `json:"licenseUrl"`
	Provenance     string      `json:"provenance"`
	Files          []ModelFile `json:"files"`
}

// ModelFile defines one compressed/uncompressed file in a model pack.
type ModelFile struct {
	Role             string `json:"role"` // "model" | "srcvocab" | "trgvocab" | "vocab"
	Path             string `json:"path"`
	URL              string `json:"url"`
	CompressedSize   int64  `json:"compressedSize"`
	CompressedSHA256 string `json:"compressedSha256"`
	Size             int64  `json:"size"`
	SHA256           string `json:"sha256"`
}

// ModelInfo describes a translation pack and its local install state for the UI.
type ModelInfo struct {
	ID             string `json:"id"`
	Version        string `json:"version"`
	Architecture   string `json:"architecture"`
	SourceLanguage string `json:"sourceLanguage"`
	TargetLanguage string `json:"targetLanguage"`
	VocabMode      string `json:"vocabMode"`
	DownloadBytes  int64  `json:"downloadBytes"`
	InstalledBytes int64  `json:"installedBytes"`
	License        string `json:"license"`
	LicenseURL     string `json:"licenseUrl"`
	Provenance     string `json:"provenance"`
	Present        bool   `json:"present"`
}

// DoctorReport summarizes translation worker & model readiness for Settings UI.
type DoctorReport struct {
	Platform      string `json:"platform"`
	WorkerOK      bool   `json:"workerOk"`
	WorkerBackend string `json:"workerBackend,omitempty"`
	WorkerSIMD    bool   `json:"workerSimd"`
	WorkerDetail  string `json:"workerDetail,omitempty"`
	EnZhOK        bool   `json:"enZhOk"`
	ZhEnOK        bool   `json:"zhEnOk"`
	Ready         bool   `json:"ready"`
}

// TaskProgress reports live download/decompress/verify progress for translation packs.
type TaskProgress struct {
	TaskID     uint64 `json:"taskId,omitempty"`
	Revision   uint64 `json:"revision"`
	Kind       string `json:"kind"` // "model-install" | ""
	PackID     string `json:"packId,omitempty"`
	Stage      string `json:"stage,omitempty"` // "starting" | "downloading" | "extracting" | "verifying" | "done" | "failed" | "cancelled"
	File       string `json:"file,omitempty"`
	DoneBytes  int64  `json:"doneBytes,omitempty"`
	TotalBytes int64  `json:"totalBytes,omitempty"`
	Running    bool   `json:"running"`
	Error      string `json:"error,omitempty"`
}

// StorageUsage reports actual disk usage under <dataDir>/translation.
type StorageUsage struct {
	ModelsBytes     int64
	ModelsInstalled int
	TempBytes       int64
}

// BatchItem is one cue sent to or returned from the translation worker.
type BatchItem struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}
