package speech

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
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

//go:embed models.json
var embeddedManifest []byte

const (
	diskSafetyReserve    = 64 << 20 // 64 MiB matching radio-cli
	downloadStallTimeout = 20 * time.Second
	runtimeCheckTimeout  = 15 * time.Second
	toolProbeTimeout     = 5 * time.Second
)

var (
	manifestOnce sync.Once
	manifestData []ModelSpec
)

// Manifest returns a copy of the embedded speech model manifest.
func Manifest() []ModelSpec {
	manifestOnce.Do(func() {
		if err := json.Unmarshal(embeddedManifest, &manifestData); err != nil {
			panic("invalid embedded speech manifest: " + err.Error())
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

// RequiredModels returns [selectedModel, silero-vad] for id.
func RequiredModels(id string) ([]ModelSpec, error) {
	return requiredFrom(Manifest(), id)
}

func requiredFrom(models []ModelSpec, id string) ([]ModelSpec, error) {
	var selected, vad *ModelSpec
	for i := range models {
		if models[i].ID == VADModelID {
			vad = &models[i]
		} else if models[i].ID == id {
			selected = &models[i]
		}
	}
	if selected == nil {
		return nil, fmt.Errorf("%w: %s", ErrModel, id)
	}
	if vad == nil {
		return nil, errors.New("embedded speech manifest missing silero-vad")
	}
	return []ModelSpec{*selected, *vad}, nil
}

// RootDir returns <dataDir>/speech.
func RootDir(dataDir string) string {
	return filepath.Join(dataDir, "speech")
}

// RuntimeDir returns <dataDir>/speech/runtime-native-2.0.1-v1.
func RuntimeDir(dataDir string) string {
	return NativeRuntimeDir(dataDir)
}

// ModelDir returns <dataDir>/speech/models/<id>.
func ModelDir(dataDir, id string) string {
	return filepath.Join(RootDir(dataDir), "models", id)
}

// TempDir returns <dataDir>/speech/tmp for transient decoded PCM chunks.
func TempDir(dataDir string) string {
	return filepath.Join(RootDir(dataDir), "tmp")
}

// StorageUsage reports actual disk footprint of speech models, native runtime,
// and temporary decoded PCM chunks under <dataDir>/speech.
type StorageUsage struct {
	ModelsBytes     int64
	ModelsInstalled int
	RuntimeBytes    int64
	TempBytes       int64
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

// StorageUsage scans the speech directories without taking exclusive locks.
func (m *Manager) StorageUsage(cfg Config) StorageUsage {
	cfg = cfg.normalized()
	root := RootDir(cfg.DataDir)
	var runtimeBytes int64
	if entries, err := os.ReadDir(root); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && strings.HasPrefix(entry.Name(), "runtime") {
				runtimeBytes += dirRegularBytes(filepath.Join(root, entry.Name()))
			}
		}
	}
	u := StorageUsage{
		ModelsBytes:  dirRegularBytes(filepath.Join(root, "models")),
		RuntimeBytes: runtimeBytes,
		TempBytes:    dirRegularBytes(TempDir(cfg.DataDir)),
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

func modelFilePath(dataDir, modelID, rel string) string {
	return filepath.Join(ModelDir(dataDir, modelID), filepath.FromSlash(rel))
}

func partialPath(dest string) string {
	return dest + ".part"
}

func modelLanguages(id string) []string {
	switch id {
	case "sensevoice-small-int8":
		return []string{"auto", "zh", "yue", "en", "ja", "ko"}
	case "sensevoice-small-yue-int8":
		return []string{"yue"}
	case "qwen3-asr-0.6b-int8":
		return []string{"auto"}
	default:
		return []string{"auto"}
	}
}

// VerificationCache caches successful SHA-256 checks within a process lifetime
// keyed by fileStamp. It is never persisted across runs.
type VerificationCache struct {
	mu     sync.Mutex
	files  map[string]cachedDigest
	hashes int // test instrumentation
}

type cachedDigest struct {
	stamp  fileStamp
	sha256 string
}

// NewVerificationCache creates an empty in-memory digest cache.
func NewVerificationCache() *VerificationCache {
	return &VerificationCache{files: make(map[string]cachedDigest)}
}

func (c *VerificationCache) valid(ctx context.Context, filePath string, spec ModelFile) (bool, error) {
	return c.validAt(ctx, filePath, spec, time.Now())
}

func (c *VerificationCache) validAt(ctx context.Context, filePath string, spec ModelFile, started time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	stamp, ok, err := readFileStamp(filePath)
	if err != nil {
		return false, err
	}
	c.mu.Lock()
	if ok && stamp.size == spec.Size {
		if old, exists := c.files[filePath]; exists && old.stamp == stamp && old.sha256 == spec.SHA256 {
			c.mu.Unlock()
			return true, nil
		}
	}
	delete(c.files, filePath)
	c.mu.Unlock()

	if !ok || stamp.size != spec.Size {
		return false, nil
	}
	c.mu.Lock()
	c.hashes++
	c.mu.Unlock()

	sum, err := sha256File(ctx, filePath)
	if err != nil {
		return false, err
	}
	if sum != spec.SHA256 {
		return false, nil
	}
	after, okAfter, err := readFileStamp(filePath)
	if err != nil || !okAfter || after != stamp {
		return false, err
	}
	if stamp.cacheableAt(started) {
		c.mu.Lock()
		c.files[filePath] = cachedDigest{stamp: stamp, sha256: spec.SHA256}
		c.mu.Unlock()
	}
	return true, nil
}

func (c *VerificationCache) deletePrefix(prefix string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	for k := range c.files {
		if strings.HasPrefix(k, prefix) {
			delete(c.files, k)
		}
	}
	c.mu.Unlock()
}

var sha256BufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 1<<20)
		return &b
	},
}

func filePresent(filePath string, spec ModelFile) (bool, error) {
	info, err := os.Lstat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return info.Mode().IsRegular() && info.Size() == spec.Size, nil
}

func fileValid(ctx context.Context, filePath string, spec ModelFile) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	ok, err := filePresent(filePath, spec)
	if err != nil || !ok {
		return false, err
	}
	sum, err := sha256File(ctx, filePath)
	if err != nil {
		return false, err
	}
	return sum == spec.SHA256, nil
}

func sha256File(ctx context.Context, filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	bufPtr := sha256BufPool.Get().(*[]byte)
	defer sha256BufPool.Put(bufPtr)
	buf := *bufPtr
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Manager coordinates runtime setup, model downloads/verification, and
// in-session digest caching.
type Manager struct {
	cache           *VerificationCache
	manifest        []ModelSpec            // nil uses embedded Manifest()
	runtimeManifest map[string]RuntimeSpec // nil uses embedded RuntimeManifest()
}

// NewManager creates a speech runtime and model manager.
func NewManager() *Manager {
	return &Manager{cache: NewVerificationCache()}
}

func (m *Manager) manifestList() []ModelSpec {
	if m != nil && len(m.manifest) > 0 {
		return m.manifest
	}
	return Manifest()
}

func (m *Manager) required(id string) ([]ModelSpec, error) {
	return requiredFrom(m.manifestList(), id)
}

func ensurePlatform() error {
	if ok, label := platformInfo(); !ok {
		return fmt.Errorf("%w: %s", ErrPlatform, label)
	}
	return nil
}

func (m *Manager) runtimeSpecForCurrentPlatform() (RuntimeSpec, error) {
	if err := ensurePlatform(); err != nil {
		return RuntimeSpec{}, err
	}
	plat := CurrentPlatformLabel()
	if m != nil && len(m.runtimeManifest) > 0 {
		spec, ok := m.runtimeManifest[plat]
		if !ok {
			return RuntimeSpec{}, fmt.Errorf("%w: %s", ErrPlatform, plat)
		}
		return spec, nil
	}
	spec, ok := PlatformRuntimeSpec(plat)
	if !ok {
		return RuntimeSpec{}, fmt.Errorf("%w: %s", ErrPlatform, plat)
	}
	return spec, nil
}

func (m *Manager) checkRuntime(ctx context.Context, cfg Config, useCache bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	spec, err := m.runtimeSpecForCurrentPlatform()
	if err != nil {
		return err
	}
	rtDir := RuntimeDir(cfg.DataDir)
	var cache *VerificationCache
	if useCache && m != nil {
		cache = m.cache
	}
	if err := verifyNativeRuntimeFiles(ctx, rtDir, spec, cache); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", ErrRuntime, err)
	}
	cmd, err := workerCommandFactory("--check-runtime", rtDir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRuntime, err)
	}
	stdout, stderr, err := runCommandBoundedSplit(ctx, cmd, runtimeCheckTimeout, 8192)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", ErrRuntime, err)
	}
	if got := strings.TrimSpace(string(stdout)); got != NativeRuntimeVersion {
		if diag := CleanText(RedactURLs(string(stderr))); diag != "" {
			return fmt.Errorf("%w: unexpected native runtime version %q (%s)", ErrRuntime, got, diag)
		}
		return fmt.Errorf("%w: unexpected native runtime version %q", ErrRuntime, got)
	}
	return nil
}

func checkTool(ctx context.Context, bin string, flag string, sentinel error) (string, string, error) {
	resolved := resolveToolPath(bin)
	cmd := exec.Command(resolved, flag)
	out, err := runCommandBounded(ctx, cmd, toolProbeTimeout, 4096)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if hasPathSeparator(resolved, runtime.GOOS) && !strings.Contains(err.Error(), resolved) {
			return "", "", fmt.Errorf("%w: %s: %v", sentinel, resolved, err)
		}
		return "", "", fmt.Errorf("%w: %v", sentinel, err)
	}
	line := strings.TrimSpace(string(out))
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = strings.TrimSpace(line[:nl])
	}
	return resolved, line, nil
}

// Doctor checks platform, ffmpeg, native sherpa-onnx runtime, and selected model integrity.
func (m *Manager) Doctor(ctx context.Context, cfg Config) DoctorReport {
	cfg = cfg.normalized()
	supported, label := platformInfo()
	rep := DoctorReport{
		Platform:          label,
		PlatformSupported: supported,
		RuntimeBytes:      NativeRuntimeDownloadBytes(),
		ModelID:           cfg.Model,
	}

	if resolved, ver, err := checkTool(ctx, cfg.FfmpegPath, "-version", ErrFfmpeg); err == nil {
		rep.FfmpegOK = true
		rep.FfmpegDetail = formatToolDetail(ver, resolved)
	} else {
		rep.FfmpegDetail = CleanText(err.Error())
	}

	if !supported {
		rep.RuntimeDetail = fmt.Sprintf("%s is not supported for local speech runtime", label)
		return rep
	}

	lock, lerr := acquireLock(RootDir(cfg.DataDir), false)
	if lerr != nil {
		rep.RuntimeUnchecked = true
		rep.RuntimeDetail = CleanText(lerr.Error())
		return rep
	}
	defer lock.Unlock()

	if err := m.checkRuntime(ctx, cfg, false); err == nil {
		rep.RuntimeOK = true
		rep.RuntimeDetail = RuntimeDir(cfg.DataDir)
	} else {
		if ctx.Err() != nil {
			rep.RuntimeUnchecked = true
		}
		rep.RuntimeDetail = CleanText(err.Error())
	}

	if err := m.verifyModelFiles(ctx, cfg.DataDir, cfg.Model, false); err == nil {
		rep.ModelOK = true
	} else {
		rep.ModelDetail = CleanText(err.Error())
	}

	rep.Ready = rep.PlatformSupported && rep.RuntimeOK && rep.ModelOK
	return rep
}

// ListModels returns selectable speech models and whether their files are present locally.
// Read-only stat checks do not acquire resources.lock so Settings stays usable while a
// runtime setup or model download holds the exclusive lock.
func (m *Manager) ListModels(cfg Config) ([]ModelInfo, error) {
	cfg = cfg.normalized()

	all := m.manifestList()
	var rows []ModelInfo
	for _, spec := range all {
		if spec.ID == VADModelID {
			continue
		}
		req, err := m.required(spec.ID)
		if err != nil {
			return nil, err
		}
		var totalBytes int64
		allPresent := true
		for _, rm := range req {
			for _, f := range rm.Files {
				totalBytes += f.Size
				ok, perr := filePresent(modelFilePath(cfg.DataDir, rm.ID, f.Path), f)
				if perr != nil {
					return nil, perr
				}
				allPresent = allPresent && ok
			}
		}
		rows = append(rows, ModelInfo{
			ID:         spec.ID,
			Bytes:      totalBytes,
			License:    spec.License,
			LicenseURL: spec.LicenseURL,
			Present:    allPresent,
			Languages:  modelLanguages(spec.ID),
		})
	}
	return rows, nil
}

// SetupRuntime downloads, extracts, and verifies the pinned native sherpa-onnx runtime.
func (m *Manager) SetupRuntime(ctx context.Context, cfg Config, onProgress func(TaskProgress)) error {
	cfg = cfg.normalized()
	if err := ctx.Err(); err != nil {
		return err
	}
	spec, err := m.runtimeSpecForCurrentPlatform()
	if err != nil {
		return err
	}
	if err := ValidateMirrorURL(cfg.ModelMirror); err != nil {
		return err
	}
	lock, err := acquireLock(RootDir(cfg.DataDir), true)
	if err != nil {
		return err
	}
	defer lock.Unlock()

	return m.setupRuntimeLocked(ctx, cfg, spec, "setup", "", 0, spec.Size, onProgress)
}

func (m *Manager) setupRuntimeLocked(
	ctx context.Context,
	cfg Config,
	spec RuntimeSpec,
	kind string,
	modelID string,
	baseDone int64,
	totalBytes int64,
	onProgress func(TaskProgress),
) error {
	if m.checkRuntime(ctx, cfg, false) == nil {
		if onProgress != nil {
			onProgress(TaskProgress{
				Kind:       kind,
				ModelID:    modelID,
				Stage:      "verify",
				DoneBytes:  baseDone + spec.Size,
				TotalBytes: totalBytes,
				Running:    true,
			})
		}
		return nil
	}

	err := installNativeRuntime(ctx, cfg, spec, func(p TaskProgress) {
		if onProgress == nil {
			return
		}
		p.Kind = kind
		p.ModelID = modelID
		p.DoneBytes = baseDone + p.DoneBytes
		p.TotalBytes = totalBytes
		onProgress(p)
	})
	if err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(TaskProgress{
			Kind:       kind,
			ModelID:    modelID,
			Stage:      "verify",
			File:       spec.Archive,
			DoneBytes:  baseDone + spec.Size,
			TotalBytes: totalBytes,
			Running:    true,
		})
	}
	return m.checkRuntime(ctx, cfg, false)
}

// PrepareAll installs any missing native runtime and the selected model (+ silero-vad)
// in one resumable, cancellable step while preserving existing verified files.
func (m *Manager) PrepareAll(ctx context.Context, cfg Config, modelID string, onProgress func(TaskProgress)) error {
	cfg = cfg.normalized()
	if strings.TrimSpace(modelID) == "" {
		modelID = cfg.Model
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	spec, err := m.runtimeSpecForCurrentPlatform()
	if err != nil {
		return err
	}
	if err := ValidateMirrorURL(cfg.ModelMirror); err != nil {
		return err
	}
	req, err := m.required(modelID)
	if err != nil {
		return err
	}
	lock, err := acquireLock(RootDir(cfg.DataDir), true)
	if err != nil {
		return err
	}
	defer lock.Unlock()

	runtimeReady := m.checkRuntime(ctx, cfg, false) == nil
	rtBytes := int64(0)
	if !runtimeReady {
		rtBytes = spec.Size
	}
	pendingModel, totalModel, err := pendingInstallBytes(ctx, cfg.DataDir, req)
	if err != nil {
		return err
	}
	totalBytes := rtBytes + totalModel
	if !runtimeReady {
		if err := m.setupRuntimeLocked(ctx, cfg, spec, "prepare", modelID, 0, totalBytes, onProgress); err != nil {
			return err
		}
	}
	return m.installModelLocked(ctx, cfg, modelID, req, "prepare", rtBytes, pendingModel, totalBytes, onProgress)
}

func buildSubprocessEnv(cfg Config) []string {
	raw := os.Environ()
	out := make([]string, 0, len(raw)+4)
	stripProxy := cfg.ProxyMode == "direct" || cfg.ProxyMode == "manual"
	for _, kv := range raw {
		k, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(k)
		if upper == "UV_EXCLUDE_NEWER" {
			continue
		}
		if stripProxy && (upper == "HTTP_PROXY" || upper == "HTTPS_PROXY" || upper == "ALL_PROXY") {
			continue
		}
		out = append(out, kv)
	}
	if cfg.ProxyMode == "manual" && cfg.ProxyURL != "" {
		out = append(out,
			"HTTP_PROXY="+cfg.ProxyURL,
			"HTTPS_PROXY="+cfg.ProxyURL,
			"ALL_PROXY="+cfg.ProxyURL,
			"http_proxy="+cfg.ProxyURL,
			"https_proxy="+cfg.ProxyURL,
			"all_proxy="+cfg.ProxyURL,
		)
	}
	return out
}

// InstallModel downloads and verifies the selected model plus silero-vad.
func (m *Manager) InstallModel(ctx context.Context, cfg Config, modelID string, onProgress func(TaskProgress)) error {
	cfg = cfg.normalized()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ensurePlatform(); err != nil {
		return err
	}
	if err := ValidateMirrorURL(cfg.ModelMirror); err != nil {
		return err
	}
	req, err := m.required(modelID)
	if err != nil {
		return err
	}
	lock, err := acquireLock(RootDir(cfg.DataDir), true)
	if err != nil {
		return err
	}
	defer lock.Unlock()

	pending, totalBytes, err := pendingInstallBytes(ctx, cfg.DataDir, req)
	if err != nil {
		return err
	}
	return m.installModelLocked(ctx, cfg, modelID, req, "model-install", 0, pending, totalBytes, onProgress)
}

func (m *Manager) installModelLocked(
	ctx context.Context,
	cfg Config,
	modelID string,
	req []ModelSpec,
	kind string,
	baseOffset int64,
	pending int64,
	totalBytes int64,
	onProgress func(TaskProgress),
) error {
	if err := os.MkdirAll(RootDir(cfg.DataDir), 0o755); err != nil {
		return err
	}
	if avail, aerr := availableDiskSpace(RootDir(cfg.DataDir)); aerr == nil {
		if err := checkSpace(pending, avail); err != nil {
			return err
		}
	}

	client := newDownloadHTTPClient(cfg.Transport)
	doneBefore := totalBytes - pending
	if onProgress != nil {
		onProgress(TaskProgress{
			Kind:       kind,
			ModelID:    modelID,
			Stage:      "downloading",
			DoneBytes:  doneBefore,
			TotalBytes: totalBytes,
			Running:    true,
		})
	}

	completedSoFar := baseOffset
	for _, spec := range req {
		for _, f := range spec.Files {
			baseCompleted := completedSoFar
			err := installModelFile(ctx, cfg, client, spec.ID, f, func(fileHave int64) {
				if onProgress != nil {
					onProgress(TaskProgress{
						Kind:       kind,
						ModelID:    modelID,
						Stage:      "downloading",
						File:       f.Path,
						DoneBytes:  baseCompleted + fileHave,
						TotalBytes: totalBytes,
						Running:    true,
					})
				}
			})
			if err != nil {
				return err
			}
			completedSoFar += f.Size
		}
	}
	if onProgress != nil {
		onProgress(TaskProgress{
			Kind:       kind,
			ModelID:    modelID,
			Stage:      "verifying",
			DoneBytes:  totalBytes,
			TotalBytes: totalBytes,
			Running:    true,
		})
	}
	return m.verifyModelFiles(ctx, cfg.DataDir, modelID, false)
}

// VerifyModel performs a full SHA-256 verification of modelID and silero-vad.
func (m *Manager) VerifyModel(ctx context.Context, cfg Config, modelID string) error {
	cfg = cfg.normalized()
	if _, err := m.required(modelID); err != nil {
		return err
	}
	lock, err := acquireLock(RootDir(cfg.DataDir), false)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	return m.verifyModelFiles(ctx, cfg.DataDir, modelID, false)
}

// RemoveModel deletes the local directory for modelID (retaining shared silero-vad).
func (m *Manager) RemoveModel(cfg Config, modelID string) error {
	_, err := m.RemoveModelWithOutcome(cfg, modelID)
	return err
}

// RemoveModelWithOutcome checks for a directory (including partial downloads)
// and removes it under the same exclusive lock. Never accept a raw path or VAD ID.
func (m *Manager) RemoveModelWithOutcome(cfg Config, modelID string) (bool, error) {
	if _, err := m.required(modelID); err != nil {
		return false, err
	}
	lock, err := acquireLock(RootDir(cfg.DataDir), true)
	if err != nil {
		return false, err
	}
	defer lock.Unlock()
	dir := ModelDir(cfg.DataDir, modelID)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := os.RemoveAll(dir); err != nil {
		return false, err
	}
	m.cache.deletePrefix(dir + string(filepath.Separator))
	return true, nil
}

// CheckAvailable performs a fast pre-flight check (shared lock + native runtime + model presence).
// Built-in pure-Go decoding handles common podcast formats without external FFmpeg;
// FFmpeg is only probed on demand if a specific stream requires fallback decoding.
func (m *Manager) CheckAvailable(ctx context.Context, cfg Config) error {
	cfg = cfg.normalized()
	lock, err := acquireLock(RootDir(cfg.DataDir), false)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	if err := m.checkRuntime(ctx, cfg, true); err != nil {
		return err
	}
	req, err := m.required(cfg.Model)
	if err != nil {
		return err
	}
	for _, spec := range req {
		for _, f := range spec.Files {
			ok, err := filePresent(modelFilePath(cfg.DataDir, spec.ID, f.Path), f)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: %s (%s)", ErrIntegrity, cfg.Model, f.Path)
			}
		}
	}
	return nil
}

// PrepareRuntime acquires a shared resource lock, validates the runtime, and
// verifies model SHA-256 digests (using the in-session VerificationCache).
// Caller must call Unlock() on the returned lock when done.
func (m *Manager) PrepareRuntime(ctx context.Context, cfg Config) (*ResourceLock, error) {
	cfg = cfg.normalized()
	lock, err := acquireLock(RootDir(cfg.DataDir), false)
	if err != nil {
		return nil, err
	}
	if err := m.checkRuntime(ctx, cfg, true); err != nil {
		lock.Unlock()
		return nil, err
	}
	if err := m.verifyModelFiles(ctx, cfg.DataDir, cfg.Model, true); err != nil {
		lock.Unlock()
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		lock.Unlock()
		return nil, err
	}
	return lock, nil
}

func (m *Manager) verifyModelFiles(ctx context.Context, dataDir, modelID string, useCache bool) error {
	req, err := m.required(modelID)
	if err != nil {
		return err
	}
	for _, spec := range req {
		for _, f := range spec.Files {
			p := modelFilePath(dataDir, spec.ID, f.Path)
			var ok bool
			if useCache && m.cache != nil {
				ok, err = m.cache.valid(ctx, p, f)
			} else {
				ok, err = fileValid(ctx, p, f)
			}
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w: %s (%s)", ErrIntegrity, modelID, f.Path)
			}
		}
	}
	return nil
}

func newDownloadHTTPClient(rt http.RoundTripper) *http.Client {
	var transport http.RoundTripper
	if rt != nil {
		if t, ok := rt.(*http.Transport); ok {
			cloned := t.Clone()
			cloned.DisableCompression = true
			transport = cloned
		} else {
			transport = rt
		}
	} else {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DisableCompression = true
		transport = t
	}
	return &http.Client{Transport: transport}
}

func partialSize(p string) (int64, error) {
	info, err := os.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, nil
	}
	return info.Size(), nil
}

func pendingInstallBytes(ctx context.Context, dataDir string, models []ModelSpec) (pending int64, total int64, err error) {
	for _, spec := range models {
		for _, f := range spec.Files {
			total += f.Size
			dest := modelFilePath(dataDir, spec.ID, f.Path)
			ok, verr := fileValid(ctx, dest, f)
			if verr != nil {
				return 0, 0, verr
			}
			if ok {
				continue
			}
			part := partialPath(dest)
			have, serr := partialSize(part)
			if serr != nil {
				return 0, 0, serr
			}
			if have >= f.Size {
				if pok, pverr := fileValid(ctx, part, f); pverr != nil {
					return 0, 0, pverr
				} else if pok {
					continue
				}
				have = 0
			}
			pending += f.Size - have
		}
	}
	return pending, total, nil
}

func checkSpace(pending int64, available uint64) error {
	if pending <= 0 {
		return nil
	}
	required := uint64(pending) + diskSafetyReserve
	if available < required {
		return fmt.Errorf("%w: need %d bytes, have %d bytes", ErrSpace, required, available)
	}
	return nil
}

func candidateURLs(mirror, modelID string, f ModelFile) ([]string, error) {
	var urls []string
	if mirror != "" {
		u, err := url.Parse(mirror)
		if err != nil {
			return nil, ErrSettings
		}
		parts := []string{strings.TrimRight(u.Path, "/"), modelID}
		for _, seg := range strings.Split(f.Path, "/") {
			if seg != "" {
				parts = append(parts, seg)
			}
		}
		u.Path = path.Clean(strings.Join(parts, "/"))
		if !strings.HasPrefix(u.Path, "/") {
			u.Path = "/" + u.Path
		}
		urls = append(urls, u.String())
	}
	urls = append(urls, f.URL)
	return urls, nil
}

func installModelFile(ctx context.Context, cfg Config, client *http.Client, modelID string, f ModelFile, onProgress func(have int64)) error {
	dest := modelFilePath(cfg.DataDir, modelID, f.Path)
	urls, err := candidateURLs(cfg.ModelMirror, modelID, f)
	if err != nil {
		return err
	}
	var lastErr error
	var failures []string
	for _, rawURL := range urls {
		source := f
		source.URL = rawURL
		part := partialPath(dest)
		resumed := false
		if sz, serr := partialSize(part); serr == nil && sz > 0 {
			resumed = true
		}
		err := downloadModelFile(ctx, cfg, client, modelID, dest, source, onProgress)
		if resumed && rawURL == f.URL && errors.Is(err, ErrIntegrity) {
			// A failed mirror may have left a corrupt prefix; retry canonical from scratch once.
			err = downloadModelFile(ctx, cfg, client, modelID, dest, source, onProgress)
		}
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		failures = append(failures, RedactURLs(fmt.Sprintf("%s: %v", rawURL, err)))
		if errors.Is(err, ErrSpace) || isLocalFSError(err) {
			return fmt.Errorf("%w (%s)", err, strings.Join(failures, "; "))
		}
		lastErr = err
	}
	return fmt.Errorf("%w (%s)", lastErr, strings.Join(failures, "; "))
}

func isLocalFSError(err error) bool {
	var pe *os.PathError
	var le *os.LinkError
	return errors.As(err, &pe) || errors.As(err, &le)
}

func downloadModelFile(ctx context.Context, cfg Config, client *http.Client, modelID, dest string, spec ModelFile, onProgress func(have int64)) error {
	if ok, err := fileValid(ctx, dest, spec); err != nil {
		return err
	} else if ok {
		if onProgress != nil {
			onProgress(spec.Size)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := partialPath(dest)
	have, err := partialSize(part)
	if err != nil {
		return err
	}
	if have == spec.Size {
		if ok, verr := fileValid(ctx, part, spec); verr != nil {
			return verr
		} else if ok {
			if err := os.Rename(part, dest); err != nil {
				return err
			}
			if onProgress != nil {
				onProgress(spec.Size)
			}
			return nil
		}
		have = 0
	} else if have > spec.Size {
		have = 0
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return downloadModelBody(ctx, cfg, client, modelID, dest, part, have, spec, onProgress)
}

func downloadModelBody(ctx context.Context, cfg Config, client *http.Client, modelID, dest, part string, have int64, spec ModelFile, onProgress func(have int64)) error {
	dlCtx, dlCancel := context.WithCancel(ctx)
	defer dlCancel()

	// Stall watchdog cancels dlCtx whenever no bytes arrive for downloadStallTimeout.
	watchdog := time.AfterFunc(downloadStallTimeout, dlCancel)
	defer watchdog.Stop()

	req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, spec.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", cfg.UserAgent)
	req.Header.Set("Accept-Encoding", "identity")
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if dlCtx.Err() != nil {
			return errors.New("model download stalled")
		}
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent:
		expected := fmt.Sprintf("bytes %d-%d/%d", have, spec.Size-1, spec.Size)
		if resp.Header.Get("Content-Range") != expected {
			return fmt.Errorf("invalid Content-Range: %q", resp.Header.Get("Content-Range"))
		}
	case http.StatusOK:
		have = 0
	default:
		return fmt.Errorf("unexpected model download status: %d", resp.StatusCode)
	}

	flags := os.O_CREATE | os.O_WRONLY
	if have == 0 {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_APPEND
	}
	out, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if out != nil {
			_ = out.Close()
		}
	}()

	if avail, aerr := availableDiskSpace(filepath.Dir(dest)); aerr == nil {
		if err := checkSpace(spec.Size-have, avail); err != nil {
			return err
		}
	}

	buf := make([]byte, 64*1024)
	var hasher = sha256.New()
	hashInline := have == 0
	lastReport := time.Now().Add(-time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		watchdog.Reset(downloadStallTimeout)
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if have+int64(n) > spec.Size {
				_ = out.Close()
				out = nil
				_ = os.Remove(part)
				return errors.New("model download exceeds manifest size")
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			if hashInline {
				_, _ = hasher.Write(buf[:n])
			}
			have += int64(n)
			if onProgress != nil && time.Since(lastReport) >= 250*time.Millisecond {
				onProgress(have)
				lastReport = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if dlCtx.Err() != nil {
				return errors.New("model download stalled")
			}
			return rerr
		}
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		out = nil
		return err
	}
	out = nil

	if have != spec.Size {
		return fmt.Errorf("model download truncated: %d/%d", have, spec.Size)
	}
	var ok bool
	if hashInline {
		ok = hex.EncodeToString(hasher.Sum(nil)) == spec.SHA256
	} else {
		ok, err = fileValid(ctx, part, spec)
		if err != nil {
			return err
		}
	}
	if !ok {
		_ = os.Remove(part)
		return fmt.Errorf("%w: %s (%s)", ErrIntegrity, modelID, spec.Path)
	}
	if err := os.Rename(part, dest); err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(spec.Size)
	}
	return nil
}
