package speech

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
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

	"radio-desktop/internal/media"
)

//go:embed models.json
var embeddedManifest []byte

const (
	diskSafetyReserve    = 64 << 20
	downloadStallTimeout = 20 * time.Second
	runtimeCheckTimeout  = 15 * time.Second
	toolProbeTimeout     = 5 * time.Second
)

var (
	manifestOnce sync.Once
	manifestData []ModelSpec
)

func Manifest() []ModelSpec {
	manifestOnce.Do(func() {
		if err := json.Unmarshal(embeddedManifest, &manifestData); err != nil {
			panic("invalid embedded speech manifest: " + err.Error())
		}
	})
	out := make([]ModelSpec, len(manifestData))
	for i, m := range manifestData {
		m.Files = append([]ModelFile(nil), m.Files...)
		out[i] = m
	}
	return out
}

func RequiredModels(id string) ([]ModelSpec, error) { return requiredFrom(Manifest(), id) }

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

func RootDir(dataDir string) string      { return filepath.Join(dataDir, "speech") }
func RuntimeDir(dataDir string) string   { return NativeRuntimeDir(dataDir) }
func ModelDir(dataDir, id string) string { return filepath.Join(RootDir(dataDir), "models", id) }
func TempDir(dataDir string) string      { return filepath.Join(RootDir(dataDir), "tmp") }
func modelFilePath(dataDir, modelID, rel string) string {
	return filepath.Join(ModelDir(dataDir, modelID), filepath.FromSlash(rel))
}
func partialPath(dest string) string { return dest + ".part" }

type StorageUsage struct {
	ModelsBytes     int64
	ModelsInstalled int
	RuntimeBytes    int64
	TempBytes       int64
}

func (m *Manager) StorageUsage(cfg Config) StorageUsage {
	cfg = cfg.normalized()
	root := RootDir(cfg.DataDir)
	u := StorageUsage{
		ModelsBytes: media.DirRegularBytes(filepath.Join(root, "models")),
		TempBytes:   media.DirRegularBytes(TempDir(cfg.DataDir)),
	}
	if entries, err := os.ReadDir(root); err == nil {
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), "runtime") {
				u.RuntimeBytes += media.DirRegularBytes(filepath.Join(root, e.Name()))
			}
		}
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

func modelLanguages(id string) []string {
	if id == "sensevoice-small-int8" {
		return []string{"auto", "zh", "yue", "en", "ja", "ko"}
	}
	return []string{"auto"}
}

type VerificationCache struct {
	mu     sync.Mutex
	files  map[string]cachedDigest
	hashes int
}

type cachedDigest struct {
	stamp  fileStamp
	sha256 string
}

func NewVerificationCache() *VerificationCache {
	return &VerificationCache{files: map[string]cachedDigest{}}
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
	if sum, err := media.SHA256File(ctx, filePath); err != nil || sum != spec.SHA256 {
		return false, err
	}
	if after, okAfter, err := readFileStamp(filePath); err != nil || !okAfter || after != stamp {
		return false, err
	}
	if stamp.cacheableAt(started) {
		c.mu.Lock()
		c.files[filePath] = cachedDigest{stamp, spec.SHA256}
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

func fileValid(ctx context.Context, filePath string, spec ModelFile) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if ok, err := media.FilePresent(filePath, spec.Size); err != nil || !ok {
		return false, err
	}
	sum, err := media.SHA256File(ctx, filePath)
	return err == nil && sum == spec.SHA256, err
}

func checkFileIntegrity(ctx context.Context, filePath string, spec ModelFile, cache *VerificationCache) (bool, error) {
	if cache != nil {
		return cache.valid(ctx, filePath, spec)
	}
	return fileValid(ctx, filePath, spec)
}

func withLock(dataDir string, exclusive bool, fn func() error) error {
	lock, err := acquireLock(RootDir(dataDir), exclusive)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	return fn()
}

type Manager struct {
	cache           *VerificationCache
	manifest        []ModelSpec
	runtimeManifest map[string]RuntimeSpec
}

func NewManager() *Manager { return &Manager{cache: NewVerificationCache()} }

func (m *Manager) manifestList() []ModelSpec {
	if m != nil && len(m.manifest) > 0 {
		return m.manifest
	}
	return Manifest()
}

func (m *Manager) required(id string) ([]ModelSpec, error) { return requiredFrom(m.manifestList(), id) }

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
		if spec, ok := m.runtimeManifest[plat]; ok {
			return spec, nil
		}
		return RuntimeSpec{}, fmt.Errorf("%w: %s", ErrPlatform, plat)
	}
	if spec, ok := PlatformRuntimeSpec(plat); ok {
		return spec, nil
	}
	return RuntimeSpec{}, fmt.Errorf("%w: %s", ErrPlatform, plat)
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
		return ctxErr(ctx, fmt.Errorf("%w: %v", ErrRuntime, err))
	}
	cmd, err := workerCommandFactory("--check-runtime", rtDir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRuntime, err)
	}
	stdout, stderr, err := runCommandBoundedSplit(ctx, cmd, runtimeCheckTimeout, 8192)
	if err != nil {
		return ctxErr(ctx, fmt.Errorf("%w: %v", ErrRuntime, err))
	}
	if got := strings.TrimSpace(string(stdout)); got != NativeRuntimeVersion {
		if diag := CleanText(RedactURLs(string(stderr))); diag != "" {
			return fmt.Errorf("%w: unexpected native runtime version %q (%s)", ErrRuntime, got, diag)
		}
		return fmt.Errorf("%w: unexpected native runtime version %q", ErrRuntime, got)
	}
	return nil
}

func checkFFmpeg(ctx context.Context, cfg Config) (string, string, error) {
	resolved := cfg.ResolvedFFmpegPath()
	out, err := runCommandBounded(ctx, exec.Command(resolved, "-version"), toolProbeTimeout, 4096)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if hasPathSeparator(resolved, runtime.GOOS) && !strings.Contains(err.Error(), resolved) {
			return "", "", fmt.Errorf("%w: %s: %v", ErrFfmpeg, resolved, err)
		}
		return "", "", fmt.Errorf("%w: %v", ErrFfmpeg, err)
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return resolved, strings.TrimSpace(line), nil
}

func (m *Manager) Doctor(ctx context.Context, cfg Config) DoctorReport {
	cfg = cfg.normalized()
	supported, label := platformInfo()
	rep := DoctorReport{Platform: label, PlatformSupported: supported, RuntimeBytes: NativeRuntimeDownloadBytes(), ModelID: cfg.Model}
	if resolved, ver, err := checkFFmpeg(ctx, cfg); err == nil {
		rep.FfmpegOK, rep.FfmpegDetail = true, formatToolDetail(ver, resolved)
	} else {
		rep.FfmpegDetail = CleanText(err.Error())
	}
	if !supported {
		rep.RuntimeDetail = fmt.Sprintf("%s is not supported for local speech runtime", label)
		return rep
	}
	if err := withLock(cfg.DataDir, false, func() error {
		if err := m.checkRuntime(ctx, cfg, false); err == nil {
			rep.RuntimeOK, rep.RuntimeDetail = true, RuntimeDir(cfg.DataDir)
		} else {
			rep.RuntimeUnchecked, rep.RuntimeDetail = ctx.Err() != nil, CleanText(err.Error())
		}
		if err := m.checkModelFiles(ctx, cfg.DataDir, cfg.Model, true, false); err == nil {
			rep.ModelOK = true
		} else {
			rep.ModelDetail = CleanText(err.Error())
		}
		rep.Ready = rep.PlatformSupported && rep.RuntimeOK && rep.ModelOK
		return nil
	}); err != nil {
		rep.RuntimeUnchecked, rep.RuntimeDetail = true, CleanText(err.Error())
	}
	return rep
}

func (m *Manager) ListModels(cfg Config) ([]ModelInfo, error) {
	cfg = cfg.normalized()
	var rows []ModelInfo
	for _, spec := range m.manifestList() {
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
				ok, perr := media.FilePresent(modelFilePath(cfg.DataDir, rm.ID, f.Path), f.Size)
				if perr != nil {
					return nil, perr
				}
				allPresent = allPresent && ok
			}
		}
		rows = append(rows, ModelInfo{spec.ID, totalBytes, spec.License, spec.LicenseURL, allPresent, modelLanguages(spec.ID)})
	}
	return rows, nil
}

func emitProgress(fn func(TaskProgress), p TaskProgress) {
	if fn != nil {
		fn(p)
	}
}

func (m *Manager) SetupRuntime(ctx context.Context, cfg Config, onProgress func(TaskProgress)) error {
	return m.installPipeline(ctx, cfg, true, "", "setup", onProgress)
}

func (m *Manager) InstallModel(ctx context.Context, cfg Config, modelID string, onProgress func(TaskProgress)) error {
	return m.installPipeline(ctx, cfg, false, modelID, "model-install", onProgress)
}

func (m *Manager) PrepareAll(ctx context.Context, cfg Config, modelID string, onProgress func(TaskProgress)) error {
	if strings.TrimSpace(modelID) == "" {
		modelID = cfg.normalized().Model
	}
	return m.installPipeline(ctx, cfg, true, modelID, "prepare", onProgress)
}

func (m *Manager) installPipeline(ctx context.Context, cfg Config, withRuntime bool, modelID, kind string, onProgress func(TaskProgress)) error {
	cfg = cfg.normalized()
	if err := ctx.Err(); err != nil {
		return err
	}
	var spec RuntimeSpec
	var err error
	if withRuntime {
		if spec, err = m.runtimeSpecForCurrentPlatform(); err != nil {
			return err
		}
	} else if err = ensurePlatform(); err != nil {
		return err
	}
	if err := ValidateMirrorURL(cfg.ModelMirror); err != nil {
		return err
	}
	var req []ModelSpec
	if modelID != "" {
		if req, err = m.required(modelID); err != nil {
			return err
		}
	}
	return withLock(cfg.DataDir, true, func() error {
		rtReady := !withRuntime || m.checkRuntime(ctx, cfg, false) == nil
		var rtBytes, pendingModel, totalModel int64
		if withRuntime && (!rtReady || modelID == "") {
			rtBytes = spec.Size
		}
		for _, ms := range req {
			for _, f := range ms.Files {
				totalModel += f.Size
				need, nerr := pendingFileBytes(ctx, modelFilePath(cfg.DataDir, ms.ID, f.Path), f)
				if nerr != nil {
					return nerr
				}
				pendingModel += need
			}
		}
		totalBytes := rtBytes + totalModel
		if withRuntime {
			if rtReady {
				if modelID == "" {
					emitProgress(onProgress, TaskProgress{Kind: kind, Stage: "verify", DoneBytes: spec.Size, TotalBytes: totalBytes, Running: true})
				}
			} else {
				if err := installNativeRuntime(ctx, cfg, spec, func(p TaskProgress) {
					p.Kind, p.ModelID, p.TotalBytes = kind, modelID, totalBytes
					emitProgress(onProgress, p)
				}); err != nil {
					return err
				}
				emitProgress(onProgress, TaskProgress{Kind: kind, ModelID: modelID, Stage: "verify", File: spec.Archive, DoneBytes: spec.Size, TotalBytes: totalBytes, Running: true})
				if err := m.checkRuntime(ctx, cfg, false); err != nil {
					return err
				}
			}
		}
		if len(req) == 0 {
			return nil
		}
		if err := os.MkdirAll(RootDir(cfg.DataDir), 0o755); err != nil {
			return err
		}
		if err := ensureDiskSpace(RootDir(cfg.DataDir), pendingModel); err != nil {
			return err
		}
		client := media.DownloadHTTPClient(cfg.Transport)
		emitProgress(onProgress, TaskProgress{Kind: kind, ModelID: modelID, Stage: "downloading", DoneBytes: totalBytes - pendingModel, TotalBytes: totalBytes, Running: true})
		completed := rtBytes
		for _, ms := range req {
			for _, f := range ms.Files {
				base := completed
				if err := installModelFile(ctx, cfg, client, ms.ID, f, func(have int64) {
					emitProgress(onProgress, TaskProgress{Kind: kind, ModelID: modelID, Stage: "downloading", File: f.Path, DoneBytes: base + have, TotalBytes: totalBytes, Running: true})
				}); err != nil {
					return err
				}
				completed += f.Size
			}
		}
		emitProgress(onProgress, TaskProgress{Kind: kind, ModelID: modelID, Stage: "verifying", DoneBytes: totalBytes, TotalBytes: totalBytes, Running: true})
		return m.checkModelFiles(ctx, cfg.DataDir, modelID, true, false)
	})
}

func buildSubprocessEnv(cfg Config) []string {
	raw := os.Environ()
	out := make([]string, 0, len(raw)+6)
	strip := cfg.ProxyMode == "direct" || cfg.ProxyMode == "manual"
	for _, kv := range raw {
		k, _, _ := strings.Cut(kv, "=")
		if strip && (strings.EqualFold(k, "HTTP_PROXY") || strings.EqualFold(k, "HTTPS_PROXY") || strings.EqualFold(k, "ALL_PROXY")) {
			continue
		}
		out = append(out, kv)
	}
	if cfg.ProxyMode == "manual" && cfg.ProxyURL != "" {
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
			out = append(out, k+"="+cfg.ProxyURL)
		}
	}
	return out
}

func (m *Manager) VerifyModel(ctx context.Context, cfg Config, modelID string) error {
	cfg = cfg.normalized()
	if _, err := m.required(modelID); err != nil {
		return err
	}
	return withLock(cfg.DataDir, false, func() error { return m.checkModelFiles(ctx, cfg.DataDir, modelID, true, false) })
}

func (m *Manager) RemoveModel(cfg Config, modelID string) error {
	_, err := m.RemoveModelWithOutcome(cfg, modelID)
	return err
}

func (m *Manager) RemoveModelWithOutcome(cfg Config, modelID string) (changed bool, err error) {
	if _, err = m.required(modelID); err != nil {
		return false, err
	}
	err = withLock(cfg.DataDir, true, func() error {
		dir := ModelDir(cfg.DataDir, modelID)
		if _, serr := os.Lstat(dir); errors.Is(serr, os.ErrNotExist) {
			return nil
		} else if serr != nil {
			return serr
		}
		if rerr := os.RemoveAll(dir); rerr != nil {
			return rerr
		}
		m.cache.deletePrefix(dir + string(filepath.Separator))
		changed = true
		return nil
	})
	return changed, err
}

func (m *Manager) CheckAvailable(ctx context.Context, cfg Config) error {
	cfg = cfg.normalized()
	return withLock(cfg.DataDir, false, func() error {
		if err := m.checkRuntime(ctx, cfg, true); err != nil {
			return err
		}
		return m.checkModelFiles(ctx, cfg.DataDir, cfg.Model, false, false)
	})
}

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
	if err := m.checkModelFiles(ctx, cfg.DataDir, cfg.Model, true, true); err != nil {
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
	return m.checkModelFiles(ctx, dataDir, modelID, true, useCache)
}

func (m *Manager) checkModelFiles(ctx context.Context, dataDir, modelID string, verifyHash, useCache bool) error {
	req, err := m.required(modelID)
	if err != nil {
		return err
	}
	var cache *VerificationCache
	if useCache {
		cache = m.cache
	}
	for _, spec := range req {
		for _, f := range spec.Files {
			p := modelFilePath(dataDir, spec.ID, f.Path)
			var ok bool
			if verifyHash {
				ok, err = checkFileIntegrity(ctx, p, f, cache)
			} else {
				ok, err = media.FilePresent(p, f.Size)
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

func pendingFileBytes(ctx context.Context, dest string, f ModelFile) (int64, error) {
	if ok, err := fileValid(ctx, dest, f); err != nil || ok {
		return 0, err
	}
	part := partialPath(dest)
	have, err := partialSize(part)
	if err != nil {
		return 0, err
	}
	if have >= f.Size {
		if ok, err := fileValid(ctx, part, f); err != nil || ok {
			return 0, err
		}
		have = 0
	}
	return f.Size - have, nil
}

func ensureDiskSpace(dir string, pending int64) error {
	if avail, err := media.AvailableDiskSpace(dir); err == nil {
		return checkSpace(pending, avail)
	}
	return nil
}

func checkSpace(pending int64, available uint64) error {
	if pending <= 0 {
		return nil
	}
	if req := uint64(pending) + diskSafetyReserve; available < req {
		return fmt.Errorf("%w: need %d bytes, have %d bytes", ErrSpace, req, available)
	}
	return nil
}

func mirrorURLs(mirror, canonical string, segs ...string) ([]string, error) {
	var urls []string
	if mirror != "" {
		u, err := url.Parse(mirror)
		if err != nil {
			return nil, ErrSettings
		}
		parts := []string{strings.TrimRight(u.Path, "/")}
		for _, s := range segs {
			for _, seg := range strings.Split(s, "/") {
				if seg != "" {
					parts = append(parts, seg)
				}
			}
		}
		if u.Path = path.Clean(strings.Join(parts, "/")); !strings.HasPrefix(u.Path, "/") {
			u.Path = "/" + u.Path
		}
		urls = append(urls, u.String())
	}
	return append(urls, canonical), nil
}

func downloadWithMirrorFallback(ctx context.Context, cfg Config, client *http.Client, label, dest string, spec ModelFile, urls []string, onProgress func(int64)) error {
	var lastErr error
	var failures []string
	for _, rawURL := range urls {
		source := spec
		source.URL = rawURL
		sz, serr := partialSize(partialPath(dest))
		err := downloadModelFile(ctx, cfg, client, label, dest, source, onProgress)
		if serr == nil && sz > 0 && rawURL == spec.URL && errors.Is(err, ErrIntegrity) {
			err = downloadModelFile(ctx, cfg, client, label, dest, source, onProgress)
		}
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		failures = append(failures, RedactURLs(fmt.Sprintf("%s: %v", rawURL, err)))
		var pe *os.PathError
		var le *os.LinkError
		if errors.Is(err, ErrSpace) || errors.As(err, &pe) || errors.As(err, &le) {
			return fmt.Errorf("%w (%s)", err, strings.Join(failures, "; "))
		}
		lastErr = err
	}
	return fmt.Errorf("%w (%s)", lastErr, strings.Join(failures, "; "))
}

func installModelFile(ctx context.Context, cfg Config, client *http.Client, modelID string, f ModelFile, onProgress func(int64)) error {
	urls, err := mirrorURLs(cfg.ModelMirror, f.URL, modelID, f.Path)
	if err != nil {
		return err
	}
	return downloadWithMirrorFallback(ctx, cfg, client, modelID, modelFilePath(cfg.DataDir, modelID, f.Path), f, urls, onProgress)
}

func downloadModelFile(ctx context.Context, cfg Config, client *http.Client, modelID, dest string, spec ModelFile, onProgress func(int64)) error {
	notifyDone := func() {
		if onProgress != nil {
			onProgress(spec.Size)
		}
	}
	if ok, err := fileValid(ctx, dest, spec); err != nil {
		return err
	} else if ok {
		notifyDone()
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := partialPath(dest)
	if have, err := partialSize(part); err != nil {
		return err
	} else if have == spec.Size {
		if ok, verr := fileValid(ctx, part, spec); verr != nil {
			return verr
		} else if ok {
			if err := os.Rename(part, dest); err != nil {
				return err
			}
			notifyDone()
			return nil
		}
		_ = os.Remove(part)
	}
	inlineSHA, err := media.DownloadResumable(ctx, media.DownloadConfig{
		Client: client, UserAgent: cfg.UserAgent, URL: spec.URL, PartPath: part,
		ExpectedSize: spec.Size, StallTimeout: downloadStallTimeout, MaxAttempts: 1,
		ProgressMinStep: 250 * time.Millisecond,
		CheckSpace:      func(need int64) error { return ensureDiskSpace(filepath.Dir(dest), need) },
		ErrTimeout:      errors.New("model download stalled"), ErrIntegrity: ErrIntegrity, OnProgress: onProgress,
	})
	if err != nil {
		return err
	}
	var ok bool
	if inlineSHA != "" {
		ok = inlineSHA == spec.SHA256
	} else if ok, err = fileValid(ctx, part, spec); err != nil {
		return err
	}
	if !ok {
		_ = os.Remove(part)
		return fmt.Errorf("%w: %s (%s)", ErrIntegrity, modelID, spec.Path)
	}
	if err := os.Rename(part, dest); err != nil {
		return err
	}
	notifyDone()
	return nil
}
