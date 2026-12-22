package translate

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

//go:embed models.json
var embeddedManifest []byte

const (
	downloadStallTimeout = 25 * time.Second
	maxDownloadAttempts  = 3
	maxDecompressSlack   = 1024 // guard against corrupted/trailing bytes beyond expected size
)

var (
	manifestOnce sync.Once
	manifestData []ModelSpec
)

// Manifest returns a deep copy of the embedded translation model manifest.
func Manifest() []ModelSpec {
	manifestOnce.Do(func() {
		if err := json.Unmarshal(embeddedManifest, &manifestData); err != nil {
			panic("invalid embedded translate manifest: " + err.Error())
		}
	})
	out := make([]ModelSpec, len(manifestData))
	for i, m := range manifestData {
		files := make([]ModelFile, len(m.Files))
		copy(files, m.Files)
		m.Files = files
		out[i] = m
	}
	return out
}

// LookupSpec returns the embedded ModelSpec for packID.
func LookupSpec(packID string) (ModelSpec, error) {
	for _, spec := range Manifest() {
		if spec.ID == packID {
			return spec, nil
		}
	}
	return ModelSpec{}, fmt.Errorf("%w: %s", ErrModel, packID)
}

// RootDir returns <dataDir>/translation.
func RootDir(dataDir string) string {
	return filepath.Join(dataDir, "translation")
}

// ModelDir returns <dataDir>/translation/models/<packID>.
func ModelDir(dataDir, packID string) string {
	return filepath.Join(RootDir(dataDir), "models", packID)
}

// StagingDir returns <dataDir>/translation/.staging.
func StagingDir(dataDir string) string {
	return filepath.Join(RootDir(dataDir), ".staging")
}

// Manager coordinates translation model installation, verification, removal,
// diagnostics, and worker lifecycle.
type Manager struct {
	mu      sync.Mutex
	worker  *Worker
	specsFn func() []ModelSpec // test hook; defaults to Manifest
}

// NewManager creates a Manager.
func NewManager() *Manager {
	return &Manager{}
}

func (m *Manager) specs() []ModelSpec {
	if m != nil && m.specsFn != nil {
		return m.specsFn()
	}
	return Manifest()
}

func (m *Manager) lookupSpec(packID string) (ModelSpec, error) {
	for _, spec := range m.specs() {
		if spec.ID == packID {
			return spec, nil
		}
	}
	return ModelSpec{}, fmt.Errorf("%w: %s", ErrModel, packID)
}

func modelFilePath(dataDir, packID, rel string) string {
	return filepath.Join(ModelDir(dataDir, packID), filepath.FromSlash(rel))
}

// ModelPresent reports whether all files for packID exist with expected sizes.
func (m *Manager) ModelPresent(cfg Config, packID string) bool {
	spec, err := m.lookupSpec(packID)
	if err != nil {
		return false
	}
	return specPresent(cfg.DataDir, spec)
}

func specPresent(dataDir string, spec ModelSpec) bool {
	if strings.TrimSpace(dataDir) == "" || len(spec.Files) == 0 {
		return false
	}
	for _, f := range spec.Files {
		info, err := os.Stat(modelFilePath(dataDir, spec.ID, f.Path))
		if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size {
			return false
		}
	}
	return true
}

// ModelPaths resolves (modelPath, srcVocabPath, trgVocabPath) for an installed
// full-vocab pack. For shared-vocab packs (zh-en), srcVocabPath == trgVocabPath.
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
			srcVocabPath = p
			trgVocabPath = p
		}
	}
	if modelPath == "" || srcVocabPath == "" || trgVocabPath == "" {
		return "", "", "", fmt.Errorf("%w: incomplete manifest roles for %s", ErrModel, packID)
	}
	return modelPath, srcVocabPath, trgVocabPath, nil
}

// ListModels returns metadata and local installation status for all packs.
func (m *Manager) ListModels(cfg Config) ([]ModelInfo, error) {
	cfg = cfg.normalized()
	specs := m.specs()
	out := make([]ModelInfo, 0, len(specs))
	for _, spec := range specs {
		var dlBytes, instBytes int64
		for _, f := range spec.Files {
			dlBytes += f.CompressedSize
			instBytes += f.Size
		}
		out = append(out, ModelInfo{
			ID:             spec.ID,
			Version:        spec.Version,
			Architecture:   spec.Architecture,
			SourceLanguage: spec.SourceLanguage,
			TargetLanguage: spec.TargetLanguage,
			VocabMode:      spec.VocabMode,
			DownloadBytes:  dlBytes,
			InstalledBytes: instBytes,
			License:        spec.License,
			LicenseURL:     spec.LicenseURL,
			Provenance:     spec.Provenance,
			Present:        specPresent(cfg.DataDir, spec),
		})
	}
	return out, nil
}

// Doctor inspects worker availability/SIMD backend and installed model packs.
func (m *Manager) Doctor(ctx context.Context, cfg Config) DoctorReport {
	cfg = cfg.normalized()
	rep := DoctorReport{
		Platform: runtime.GOOS + "/" + runtime.GOARCH,
		EnZhOK:   m.ModelPresent(cfg, PackEnZh),
		ZhEnOK:   m.ModelPresent(cfg, PackZhEn),
	}
	sel, err := selectWorkerBinary(ctx)
	if err != nil {
		rep.WorkerDetail = err.Error()
		return rep
	}
	rep.WorkerOK = true
	rep.WorkerBackend = sel.backend
	rep.WorkerSIMD = sel.simd
	rep.Ready = rep.WorkerOK && (rep.EnZhOK || rep.ZhEnOK)
	return rep
}

// VerifyModel performs full SHA-256 verification of every installed file in packID.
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
		p := modelFilePath(cfg.DataDir, spec.ID, f.Path)
		if err := verifyFileSHA256(ctx, p, f.Size, f.SHA256); err != nil {
			return fmt.Errorf("%w: %s (%v)", ErrIntegrity, f.Path, err)
		}
	}
	return nil
}

// InstallModel downloads, decompresses, double-verifies (compressed + decompressed
// SHA-256 and exact byte sizes), and atomically installs all files for packID.
func (m *Manager) InstallModel(ctx context.Context, cfg Config, packID string, emit func(TaskProgress)) error {
	cfg = cfg.normalized()
	if err := ValidateMirror(cfg.ModelMirror); err != nil {
		return err
	}
	spec, err := m.lookupSpec(packID)
	if err != nil {
		return err
	}

	destDir := ModelDir(cfg.DataDir, spec.ID)
	stageDir := filepath.Join(StagingDir(cfg.DataDir), spec.ID)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return err
	}

	var totalBytes int64
	for _, f := range spec.Files {
		totalBytes += f.CompressedSize
	}
	report := func(stage, file string, done int64) {
		if emit != nil {
			emit(TaskProgress{
				Kind:       "model-install",
				PackID:     spec.ID,
				Stage:      stage,
				File:       file,
				DoneBytes:  done,
				TotalBytes: totalBytes,
				Running:    true,
			})
		}
	}

	var completedBytes int64
	client := &http.Client{Transport: cfg.Transport}

	for _, f := range spec.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		finalPath := modelFilePath(cfg.DataDir, spec.ID, f.Path)
		if verifyFileSHA256(ctx, finalPath, f.Size, f.SHA256) == nil {
			completedBytes += f.CompressedSize
			report("verifying", f.Path, completedBytes)
			continue
		}

		partPath := filepath.Join(stageDir, f.Path+".zst.part")
		urls := candidateURLs(f.URL, cfg.ModelMirror)
		var dlErr error
		for i, targetURL := range urls {
			dlErr = downloadWithResume(ctx, client, cfg.UserAgent, targetURL, partPath, f.CompressedSize, func(fileDone int64) {
				report("downloading", f.Path, completedBytes+fileDone)
			})
			if dlErr == nil {
				if verr := verifyFileSHA256(ctx, partPath, f.CompressedSize, f.CompressedSHA256); verr != nil {
					_ = os.Remove(partPath)
					dlErr = fmt.Errorf("%w: compressed %s mismatch", ErrIntegrity, f.Path)
					if i+1 < len(urls) {
						continue
					}
					return dlErr
				}
				break
			}
			if errors.Is(dlErr, context.Canceled) || errors.Is(dlErr, context.DeadlineExceeded) {
				return dlErr
			}
			// If mirror failed, fall back to primary URL; reset partial on mirror switch.
			if i+1 < len(urls) {
				_ = os.Remove(partPath)
				continue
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

// RemoveModel deletes local model files and staging artifacts for packID.
func (m *Manager) RemoveModel(cfg Config, packID string) (bool, error) {
	cfg = cfg.normalized()
	if _, err := m.lookupSpec(packID); err != nil {
		return false, err
	}
	m.UnloadIfLoaded(packID)

	modelDir := ModelDir(cfg.DataDir, packID)
	stageDir := filepath.Join(StagingDir(cfg.DataDir), packID)
	changed := false
	for _, dir := range []string{modelDir, stageDir} {
		if _, err := os.Stat(dir); err == nil {
			if err := os.RemoveAll(dir); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	return changed, nil
}

// StorageUsage scans <dataDir>/translation without acquiring exclusive locks.
func (m *Manager) StorageUsage(cfg Config) StorageUsage {
	cfg = cfg.normalized()
	u := StorageUsage{
		ModelsBytes: dirRegularBytes(filepath.Join(RootDir(cfg.DataDir), "models")),
		TempBytes:   dirRegularBytes(StagingDir(cfg.DataDir)),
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

func dirRegularBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func candidateURLs(primary, mirror string) []string {
	mirror = strings.TrimRight(strings.TrimSpace(mirror), "/")
	if mirror == "" {
		return []string{primary}
	}
	rewritten := rewriteMirrorURL(primary, mirror)
	if rewritten == "" || rewritten == primary {
		return []string{primary}
	}
	return []string{rewritten, primary}
}

func rewriteMirrorURL(primary, mirror string) string {
	u, err := url.Parse(primary)
	if err != nil {
		return ""
	}
	mu, err := url.Parse(mirror)
	if err != nil || mu.Host == "" {
		return ""
	}
	if strings.EqualFold(u.Host, "huggingface.co") {
		basePath := strings.TrimRight(mu.Path, "/")
		mu.Path = basePath + u.Path
		return mu.String()
	}
	return strings.TrimRight(mirror, "/") + "/" + filepath.Base(u.Path)
}

type downloadAttemptOutcome struct {
	retry      bool
	resetPart  bool
	resetOn416 bool
	err        error
}

// parseContentRange validates an HTTP 206 Content-Range header of the form
// "bytes <start>-<end>/<total|*>".
func parseContentRange(header string) (start, end, total int64, hasTotal bool, ok bool) {
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, "bytes ") {
		return 0, 0, 0, false, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(header, "bytes "))
	rangePart, totalPart, found := strings.Cut(spec, "/")
	if !found {
		return 0, 0, 0, false, false
	}
	startStr, endStr, found := strings.Cut(rangePart, "-")
	if !found {
		return 0, 0, 0, false, false
	}
	var err error
	start, err = strconv.ParseInt(strings.TrimSpace(startStr), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, false, false
	}
	end, err = strconv.ParseInt(strings.TrimSpace(endStr), 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, false, false
	}
	totalPart = strings.TrimSpace(totalPart)
	if totalPart != "*" {
		total, err = strconv.ParseInt(totalPart, 10, 64)
		if err != nil || total <= end {
			return 0, 0, 0, false, false
		}
		hasTotal = true
	}
	return start, end, total, hasTotal, true
}

func downloadWithResume(
	ctx context.Context,
	client *http.Client,
	userAgent, rawURL, partPath string,
	expectedSize int64,
	onProgress func(done int64),
) error {
	resetOn416Used := false
	var lastErr error

	for attempt := 0; attempt < maxDownloadAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		out := downloadAttempt(ctx, client, userAgent, rawURL, partPath, expectedSize, onProgress, resetOn416Used)
		if out.err == nil {
			return nil
		}
		lastErr = out.err
		if errors.Is(out.err, context.Canceled) || errors.Is(out.err, context.DeadlineExceeded) {
			return out.err
		}
		if out.resetPart {
			_ = os.Remove(partPath)
		}
		if out.resetOn416 {
			resetOn416Used = true
		}
		if !out.retry {
			return out.err
		}
	}
	return lastErr
}

func downloadAttempt(
	ctx context.Context,
	client *http.Client,
	userAgent, rawURL, partPath string,
	expectedSize int64,
	onProgress func(done int64),
	resetOn416Used bool,
) downloadAttemptOutcome {
	var existing int64
	if info, err := os.Stat(partPath); err == nil && info.Mode().IsRegular() {
		existing = info.Size()
		if existing == expectedSize && expectedSize > 0 {
			if onProgress != nil {
				onProgress(existing)
			}
			return downloadAttemptOutcome{}
		}
		if expectedSize > 0 && existing > expectedSize {
			_ = os.Remove(partPath)
			existing = 0
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return downloadAttemptOutcome{err: err}
	}
	req.Header.Set("User-Agent", userAgent)
	sentRange := existing > 0
	if sentRange {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", existing))
	}

	resp, err := client.Do(req)
	if err != nil {
		return downloadAttemptOutcome{retry: true, err: err}
	}
	defer resp.Body.Close()

	flags := os.O_CREATE | os.O_WRONLY
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, end, total, hasTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok {
			return downloadAttemptOutcome{
				retry:     sentRange,
				resetPart: true,
				err:       fmt.Errorf("%w: invalid Content-Range header", ErrIntegrity),
			}
		}
		if start != existing {
			return downloadAttemptOutcome{
				retry:     sentRange,
				resetPart: true,
				err:       fmt.Errorf("%w: Content-Range start %d != requested %d", ErrIntegrity, start, existing),
			}
		}
		if expectedSize > 0 {
			if hasTotal && total != expectedSize {
				return downloadAttemptOutcome{
					resetPart: true,
					err:       fmt.Errorf("%w: Content-Range total %d != expected %d", ErrIntegrity, total, expectedSize),
				}
			}
			if end+1 > expectedSize {
				return downloadAttemptOutcome{
					resetPart: true,
					err:       fmt.Errorf("%w: Content-Range end %d exceeds expected %d", ErrIntegrity, end, expectedSize),
				}
			}
		}
		if existing == 0 {
			flags |= os.O_TRUNC
		} else {
			flags |= os.O_APPEND
		}
	case http.StatusOK:
		existing = 0
		flags |= os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable:
		if sentRange && !resetOn416Used {
			// Discard stale partial file once and retry cleanly from byte 0.
			return downloadAttemptOutcome{
				retry:      true,
				resetPart:  true,
				resetOn416: true,
				err:        fmt.Errorf("HTTP %d downloading model", resp.StatusCode),
			}
		}
		// Never retry 416 when no Range header was sent (or after one reset).
		return downloadAttemptOutcome{
			resetPart: sentRange,
			err:       fmt.Errorf("HTTP %d downloading model", resp.StatusCode),
		}
	default:
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return downloadAttemptOutcome{
			retry: retryable,
			err:   fmt.Errorf("HTTP %d downloading model", resp.StatusCode),
		}
	}

	f, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		return downloadAttemptOutcome{err: err}
	}
	defer f.Close()

	buf := make([]byte, 64*1024)
	done := existing
	var lastEmit time.Time
	for {
		n, rerr := readWithStallTimeout(ctx, resp.Body, buf, downloadStallTimeout)
		if n > 0 {
			if expectedSize > 0 && done+int64(n) > expectedSize {
				return downloadAttemptOutcome{
					resetPart: true,
					err:       fmt.Errorf("%w: download exceeded expected size", ErrIntegrity),
				}
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return downloadAttemptOutcome{err: werr}
			}
			done += int64(n)
			if onProgress != nil && time.Since(lastEmit) >= 100*time.Millisecond {
				lastEmit = time.Now()
				onProgress(done)
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			_ = f.Sync()
			return downloadAttemptOutcome{retry: true, err: rerr}
		}
	}
	if err := f.Sync(); err != nil {
		return downloadAttemptOutcome{err: err}
	}
	if expectedSize > 0 && done < expectedSize {
		return downloadAttemptOutcome{
			retry: true,
			err:   fmt.Errorf("%w: truncated download (%d/%d bytes)", io.ErrUnexpectedEOF, done, expectedSize),
		}
	}
	if onProgress != nil {
		onProgress(done)
	}
	return downloadAttemptOutcome{}
}

func readWithStallTimeout(ctx context.Context, r io.Reader, buf []byte, timeout time.Duration) (int, error) {
	type res struct {
		n   int
		err error
	}
	ch := make(chan res, 1)
	go func() {
		n, err := r.Read(buf)
		ch <- res{n, err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case out := <-ch:
		return out.n, out.err
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-timer.C:
		return 0, ErrTimeout
	}
}

func verifyFileSHA256(ctx context.Context, filePath string, expectedSize int64, expectedHex string) error {
	info, err := os.Stat(filePath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return fmt.Errorf("size %d != expected %d", info.Size(), expectedSize)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 128*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return rerr
		}
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, expectedHex) {
		return fmt.Errorf("sha256 mismatch")
	}
	return nil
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

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()

	h := sha256.New()
	mw := io.MultiWriter(out, h)
	limit := expectedSize + maxDecompressSlack
	var written int64
	buf := make([]byte, 128*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := dec.Read(buf)
		if n > 0 {
			written += int64(n)
			if expectedSize > 0 && written > limit {
				return errors.New("decompressed stream exceeded expected size")
			}
			if _, werr := mw.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return rerr
		}
	}
	if expectedSize > 0 && written != expectedSize {
		return fmt.Errorf("decompressed size %d != expected %d", written, expectedSize)
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expectedHex) {
		return errors.New("decompressed sha256 mismatch")
	}
	return out.Sync()
}
