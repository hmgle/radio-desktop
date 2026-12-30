// Package translate implements offline neural machine translation via an isolated native Rust worker.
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

type Config struct {
	DataDir     string
	ModelMirror string
	UserAgent   string
	Transport   http.RoundTripper
}

func (c Config) normalized() Config {
	c.ModelMirror = strings.TrimSpace(c.ModelMirror)
	if strings.TrimSpace(c.UserAgent) == "" {
		c.UserAgent = "radio-desktop"
	}
	return c
}

func ValidateMode(mode string) bool {
	return mode == ModeOff || mode == ModeBilingual || mode == ModeTranslated
}
func ValidateDirection(dir string) bool {
	return dir == DirectionAuto || dir == DirectionEnZh || dir == DirectionZhEn
}
func ValidatePackID(packID string) bool { return packID == PackEnZh || packID == PackZhEn }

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

type ModelFile struct {
	Role             string `json:"role"`
	Path             string `json:"path"`
	URL              string `json:"url"`
	CompressedSize   int64  `json:"compressedSize"`
	CompressedSHA256 string `json:"compressedSha256"`
	Size             int64  `json:"size"`
	SHA256           string `json:"sha256"`
}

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

type TaskProgress struct {
	TaskID     uint64 `json:"taskId,omitempty"`
	Revision   uint64 `json:"revision"`
	Kind       string `json:"kind"`
	PackID     string `json:"packId,omitempty"`
	Stage      string `json:"stage,omitempty"`
	File       string `json:"file,omitempty"`
	DoneBytes  int64  `json:"doneBytes,omitempty"`
	TotalBytes int64  `json:"totalBytes,omitempty"`
	Running    bool   `json:"running"`
	Error      string `json:"error,omitempty"`
}

type StorageUsage struct {
	ModelsBytes     int64
	ModelsInstalled int
	TempBytes       int64
}

type BatchItem struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}
