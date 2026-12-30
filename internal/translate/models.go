package translate

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"radio-desktop/internal/media"
)

//go:embed models.json
var embeddedManifest []byte

const (
	downloadStallTimeout = 25 * time.Second
	maxDownloadAttempts  = 3
	maxDecompressSlack   = 1024
)

var (
	manifestOnce sync.Once
	manifestData []ModelSpec
)

func Manifest() []ModelSpec {
	manifestOnce.Do(func() {
		if err := json.Unmarshal(embeddedManifest, &manifestData); err != nil {
			panic("invalid embedded translate manifest: " + err.Error())
		}
	})
	out := make([]ModelSpec, len(manifestData))
	for i, m := range manifestData {
		m.Files = append([]ModelFile(nil), m.Files...)
		out[i] = m
	}
	return out
}

func LookupSpec(packID string) (ModelSpec, error) { return findSpec(Manifest(), packID) }

func findSpec(specs []ModelSpec, packID string) (ModelSpec, error) {
	for _, spec := range specs {
		if spec.ID == packID {
			return spec, nil
		}
	}
	return ModelSpec{}, fmt.Errorf("%w: %s", ErrModel, packID)
}

func RootDir(dataDir string) string { return filepath.Join(dataDir, "translation") }
func ModelDir(dataDir, packID string) string {
	return filepath.Join(RootDir(dataDir), "models", packID)
}
func StagingDir(dataDir string) string { return filepath.Join(RootDir(dataDir), ".staging") }
func modelFilePath(dataDir, packID, rel string) string {
	return filepath.Join(ModelDir(dataDir, packID), filepath.FromSlash(rel))
}

type Manager struct {
	mu      sync.Mutex
	worker  *Worker
	specsFn func() []ModelSpec
}

func NewManager() *Manager { return &Manager{} }

func (m *Manager) specs() []ModelSpec {
	if m != nil && m.specsFn != nil {
		return m.specsFn()
	}
	return Manifest()
}

func (m *Manager) lookupSpec(packID string) (ModelSpec, error) { return findSpec(m.specs(), packID) }

func (m *Manager) ModelPresent(cfg Config, packID string) bool {
	spec, err := m.lookupSpec(packID)
	return err == nil && specPresent(cfg.DataDir, spec)
}

func specPresent(dataDir string, spec ModelSpec) bool {
	if strings.TrimSpace(dataDir) == "" || len(spec.Files) == 0 {
		return false
	}
	for _, f := range spec.Files {
		if ok, err := media.FilePresent(modelFilePath(dataDir, spec.ID, f.Path), f.Size); err != nil || !ok {
			return false
		}
	}
	return true
}

func (m *Manager) ModelPaths(cfg Config, packID string) (modelPath, srcVocabPath, trgVocabPath string, err error) {
	spec, err := m.lookupSpec(packID)
	if err != nil {
		return "", "", "", err
	}
	if !specPresent(cfg.DataDir, spec) {
		return "", "", "", fmt.Errorf("%w: %s", ErrModel, packID)
	}
	for _, f := range spec.Files {
		p := modelFilePath(cfg.DataDir, spec.ID, f.Path)
		switch f.Role {
		case "model":
			modelPath = p
		case "srcvocab":
			srcVocabPath = p
		case "trgvocab":
			trgVocabPath = p
		case "vocab":
			srcVocabPath, trgVocabPath = p, p
		}
	}
	if modelPath == "" || srcVocabPath == "" || trgVocabPath == "" {
		return "", "", "", fmt.Errorf("%w: incomplete manifest roles for %s", ErrModel, packID)
	}
	return
}

func (m *Manager) ListModels(cfg Config) ([]ModelInfo, error) {
	cfg = cfg.normalized()
	specs := m.specs()
	out := make([]ModelInfo, 0, len(specs))
	for _, s := range specs {
		var dl, inst int64
		for _, f := range s.Files {
			dl += f.CompressedSize
			inst += f.Size
		}
		out = append(out, ModelInfo{
			s.ID, s.Version, s.Architecture, s.SourceLanguage, s.TargetLanguage, s.VocabMode,
			dl, inst, s.License, s.LicenseURL, s.Provenance, specPresent(cfg.DataDir, s),
		})
	}
	return out, nil
}

func (m *Manager) Doctor(ctx context.Context, cfg Config) DoctorReport {
	cfg = cfg.normalized()
	rep := DoctorReport{Platform: runtime.GOOS + "/" + runtime.GOARCH, EnZhOK: m.ModelPresent(cfg, PackEnZh), ZhEnOK: m.ModelPresent(cfg, PackZhEn)}
	sel, err := selectWorkerBinary(ctx)
	if err != nil {
		rep.WorkerDetail = err.Error()
		return rep
	}
	rep.WorkerOK, rep.WorkerBackend, rep.WorkerSIMD, rep.Ready = true, sel.backend, sel.simd, rep.EnZhOK || rep.ZhEnOK
	return rep
}

func (m *Manager) VerifyModel(ctx context.Context, cfg Config, packID string) error {
	cfg = cfg.normalized()
	spec, err := m.lookupSpec(packID)
	if err != nil {
		return err
	}
	for _, f := range spec.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := media.VerifyFileSHA256(ctx, modelFilePath(cfg.DataDir, spec.ID, f.Path), f.Size, f.SHA256); err != nil {
			return fmt.Errorf("%w: %s (%v)", ErrIntegrity, f.Path, err)
		}
	}
	return nil
}

func (m *Manager) InstallModel(ctx context.Context, cfg Config, packID string, emit func(TaskProgress)) error {
	cfg = cfg.normalized()
	if err := ValidateMirror(cfg.ModelMirror); err != nil {
		return err
	}
	spec, err := m.lookupSpec(packID)
	if err != nil {
		return err
	}
	destDir, stageDir := ModelDir(cfg.DataDir, spec.ID), filepath.Join(StagingDir(cfg.DataDir), spec.ID)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return err
	}
	var totalBytes, completedBytes int64
	for _, f := range spec.Files {
		totalBytes += f.CompressedSize
	}
	report := func(stage, file string, done int64) {
		if emit != nil {
			emit(TaskProgress{Kind: "model-install", PackID: spec.ID, Stage: stage, File: file, DoneBytes: done, TotalBytes: totalBytes, Running: true})
		}
	}
	client := media.DownloadHTTPClient(cfg.Transport)

	for _, f := range spec.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		finalPath := modelFilePath(cfg.DataDir, spec.ID, f.Path)
		if media.VerifyFileSHA256(ctx, finalPath, f.Size, f.SHA256) == nil {
			completedBytes += f.CompressedSize
			report("verifying", f.Path, completedBytes)
			continue
		}
		partPath := filepath.Join(stageDir, f.Path+".zst.part")
		urls := candidateURLs(f.URL, cfg.ModelMirror)
		var dlErr error
		for i, targetURL := range urls {
			dlErr = downloadWithResume(ctx, client, cfg.UserAgent, targetURL, partPath, f.CompressedSize, func(done int64) {
				report("downloading", f.Path, completedBytes+done)
			})
			if dlErr == nil {
				if media.VerifyFileSHA256(ctx, partPath, f.CompressedSize, f.CompressedSHA256) == nil {
					break
				}
				_ = os.Remove(partPath)
				dlErr = fmt.Errorf("%w: compressed %s mismatch", ErrIntegrity, f.Path)
			} else if errors.Is(dlErr, context.Canceled) || errors.Is(dlErr, context.DeadlineExceeded) {
				return dlErr
			} else if i+1 < len(urls) {
				_ = os.Remove(partPath)
			}
		}
		if dlErr != nil {
			return dlErr
		}
		completedBytes += f.CompressedSize
		report("extracting", f.Path, completedBytes)
		tmpOut := finalPath + ".tmp"
		_ = os.Remove(tmpOut)
		if err := decompressZstdAndVerify(ctx, partPath, tmpOut, f.Size, f.SHA256); err != nil {
			_ = os.Remove(tmpOut)
			_ = os.Remove(partPath)
			return fmt.Errorf("%w: decompressed %s (%v)", ErrIntegrity, f.Path, err)
		}
		if err := os.Rename(tmpOut, finalPath); err != nil {
			_ = os.Remove(tmpOut)
			return err
		}
		_ = os.Remove(partPath)
	}
	_ = os.Remove(stageDir)
	return nil
}

func (m *Manager) RemoveModel(cfg Config, packID string) (bool, error) {
	cfg = cfg.normalized()
	if _, err := m.lookupSpec(packID); err != nil {
		return false, err
	}
	m.UnloadIfLoaded(packID)
	changed := false
	for _, dir := range []string{ModelDir(cfg.DataDir, packID), filepath.Join(StagingDir(cfg.DataDir), packID)} {
		if _, err := os.Stat(dir); err == nil {
			if err := os.RemoveAll(dir); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	return changed, nil
}

func (m *Manager) StorageUsage(cfg Config) StorageUsage {
	cfg = cfg.normalized()
	u := StorageUsage{
		ModelsBytes: media.DirRegularBytes(filepath.Join(RootDir(cfg.DataDir), "models")),
		TempBytes:   media.DirRegularBytes(StagingDir(cfg.DataDir)),
	}
	if models, err := m.ListModels(cfg); err == nil {
		for _, item := range models {
			if item.Present {
				u.ModelsInstalled++
			}
		}
	}
	return u
}

func candidateURLs(primary, mirror string) []string {
	mirror = strings.TrimRight(strings.TrimSpace(mirror), "/")
	if mirror == "" {
		return []string{primary}
	}
	u, err1 := url.Parse(primary)
	mu, err2 := url.Parse(mirror)
	if err1 != nil || err2 != nil || mu.Host == "" {
		return []string{primary}
	}
	rewritten := mirror + "/" + filepath.Base(u.Path)
	if strings.EqualFold(u.Host, "huggingface.co") {
		mu.Path = strings.TrimRight(mu.Path, "/") + u.Path
		rewritten = mu.String()
	}
	if rewritten == primary {
		return []string{primary}
	}
	return []string{rewritten, primary}
}

func downloadWithResume(ctx context.Context, client *http.Client, userAgent, rawURL, partPath string, expectedSize int64, onProgress func(int64)) error {
	_, err := media.DownloadResumable(ctx, media.DownloadConfig{
		Client: client, UserAgent: userAgent, URL: rawURL, PartPath: partPath,
		ExpectedSize: expectedSize, StallTimeout: downloadStallTimeout, MaxAttempts: maxDownloadAttempts,
		ProgressMinStep: 100 * time.Millisecond, ErrTimeout: ErrTimeout, ErrIntegrity: ErrIntegrity, OnProgress: onProgress,
	})
	return err
}

func decompressZstdAndVerify(ctx context.Context, srcPath, dstPath string, expectedSize int64, expectedHex string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	dec, err := zstd.NewReader(in, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer dec.Close()
	return media.CopyVerified(ctx, dec, dstPath, 0o644, expectedSize, maxDecompressSlack, expectedHex)
}
