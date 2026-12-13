package speech

import (
	"archive/tar"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

//go:embed runtime_manifest.json
var embeddedRuntimeManifest []byte

const (
	// NativeRuntimeVersion is the pinned sherpa-onnx C API version expected by the worker.
	NativeRuntimeVersion = "2.0.1"
	// NativeRuntimeDirName stores the extracted native sherpa-onnx shared libraries.
	NativeRuntimeDirName = "runtime-native-2.0.1-v1"
)

// RuntimeLibFile pins one shared library extracted from a sherpa-onnx release archive.
type RuntimeLibFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func (f RuntimeLibFile) asModelFile() ModelFile {
	return ModelFile{
		Path:   f.Name,
		Size:   f.Size,
		SHA256: f.SHA256,
	}
}

// RuntimeSpec pins the upstream sherpa-onnx archive and its extracted libraries for one platform.
type RuntimeSpec struct {
	Archive string           `json:"archive"`
	URL     string           `json:"url"`
	Size    int64            `json:"size"`
	SHA256  string           `json:"sha256"`
	Files   []RuntimeLibFile `json:"files"`
}

func (s RuntimeSpec) extractedBytes() int64 {
	var total int64
	for _, f := range s.Files {
		total += f.Size
	}
	return total
}

func (s RuntimeSpec) archiveModelFile() ModelFile {
	return ModelFile{
		Path:   s.Archive,
		URL:    s.URL,
		Size:   s.Size,
		SHA256: s.SHA256,
	}
}

var (
	runtimeManifestOnce sync.Once
	runtimeManifestData map[string]RuntimeSpec
)

// RuntimeManifest returns a copy of the embedded native sherpa-onnx runtime manifest.
func RuntimeManifest() map[string]RuntimeSpec {
	runtimeManifestOnce.Do(func() {
		if err := json.Unmarshal(embeddedRuntimeManifest, &runtimeManifestData); err != nil {
			panic("invalid embedded speech runtime manifest: " + err.Error())
		}
	})
	out := make(map[string]RuntimeSpec, len(runtimeManifestData))
	for k, spec := range runtimeManifestData {
		files := make([]RuntimeLibFile, len(spec.Files))
		copy(files, spec.Files)
		spec.Files = files
		out[k] = spec
	}
	return out
}

// PlatformRuntimeSpec returns the pinned native runtime spec for a GOOS-GOARCH platform label.
func PlatformRuntimeSpec(platform string) (RuntimeSpec, bool) {
	spec, ok := RuntimeManifest()[platform]
	return spec, ok
}

// CurrentPlatformLabel returns GOOS-GOARCH for the running binary.
func CurrentPlatformLabel() string {
	return runtime.GOOS + "-" + runtime.GOARCH
}

// NativeRuntimeDownloadBytes returns the compressed archive download size for the current platform.
func NativeRuntimeDownloadBytes() int64 {
	spec, ok := PlatformRuntimeSpec(CurrentPlatformLabel())
	if !ok {
		return 0
	}
	return spec.Size
}

// NativeRuntimeDir returns <dataDir>/speech/runtime-native-2.0.1-v1.
func NativeRuntimeDir(dataDir string) string {
	return filepath.Join(RootDir(dataDir), NativeRuntimeDirName)
}

func nativeRuntimeLibPath(dataDir, name string) string {
	return filepath.Join(NativeRuntimeDir(dataDir), name)
}

func candidateRuntimeURLs(mirror string, spec RuntimeSpec) ([]string, error) {
	var urls []string
	if mirror != "" {
		u, err := url.Parse(mirror)
		if err != nil {
			return nil, ErrSettings
		}
		u.Path = path.Clean(strings.TrimRight(u.Path, "/") + "/runtime/" + spec.Archive)
		if !strings.HasPrefix(u.Path, "/") {
			u.Path = "/" + u.Path
		}
		urls = append(urls, u.String())
	}
	urls = append(urls, spec.URL)
	return urls, nil
}

// verifyNativeRuntimeFiles checks that all pinned shared libraries for spec exist
// in runtimeDir and match their exact sizes and SHA-256 digests.
func verifyNativeRuntimeFiles(ctx context.Context, runtimeDir string, spec RuntimeSpec, cache *VerificationCache) error {
	if len(spec.Files) == 0 {
		return fmt.Errorf("%w: empty native runtime manifest", ErrRuntime)
	}
	for _, f := range spec.Files {
		p := filepath.Join(runtimeDir, f.Name)
		mf := f.asModelFile()
		var (
			ok  bool
			err error
		)
		if cache != nil {
			ok, err = cache.valid(ctx, p, mf)
		} else {
			ok, err = fileValid(ctx, p, mf)
		}
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: %s", ErrIntegrity, f.Name)
		}
	}
	return nil
}

func nativeRuntimeFilesPresent(runtimeDir string, spec RuntimeSpec) (bool, error) {
	if len(spec.Files) == 0 {
		return false, nil
	}
	for _, f := range spec.Files {
		ok, err := filePresent(filepath.Join(runtimeDir, f.Name), f.asModelFile())
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func installNativeRuntime(
	ctx context.Context,
	cfg Config,
	spec RuntimeSpec,
	onProgress func(TaskProgress),
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateMirrorURL(cfg.ModelMirror); err != nil {
		return err
	}
	rtDir := NativeRuntimeDir(cfg.DataDir)
	if err := verifyNativeRuntimeFiles(ctx, rtDir, spec, nil); err == nil {
		return nil
	}
	if err := os.MkdirAll(rtDir, 0o755); err != nil {
		return err
	}

	archiveDest := filepath.Join(rtDir, spec.Archive)
	archiveSpec := spec.archiveModelFile()

	needDownloadBytes := spec.Size
	if ok, err := fileValid(ctx, archiveDest, archiveSpec); err != nil {
		return err
	} else if ok {
		needDownloadBytes = 0
	} else if have, serr := partialSize(partialPath(archiveDest)); serr == nil && have > 0 && have < spec.Size {
		needDownloadBytes = spec.Size - have
	}
	if avail, aerr := availableDiskSpace(rtDir); aerr == nil {
		if err := checkSpace(needDownloadBytes+spec.extractedBytes(), avail); err != nil {
			return err
		}
	}

	client := newDownloadHTTPClient(cfg.Transport)
	urls, err := candidateRuntimeURLs(cfg.ModelMirror, spec)
	if err != nil {
		return err
	}
	if onProgress != nil {
		onProgress(TaskProgress{
			Kind:       "setup",
			Stage:      "downloading",
			File:       spec.Archive,
			DoneBytes:  spec.Size - needDownloadBytes,
			TotalBytes: spec.Size,
			Running:    true,
		})
	}

	var (
		lastErr  error
		failures []string
	)
	downloaded := false
	for _, rawURL := range urls {
		src := archiveSpec
		src.URL = rawURL
		part := partialPath(archiveDest)
		resumed := false
		if sz, serr := partialSize(part); serr == nil && sz > 0 {
			resumed = true
		}
		dlErr := downloadModelFile(ctx, cfg, client, "runtime", archiveDest, src, func(have int64) {
			if onProgress != nil {
				onProgress(TaskProgress{
					Kind:       "setup",
					Stage:      "downloading",
					File:       spec.Archive,
					DoneBytes:  have,
					TotalBytes: spec.Size,
					Running:    true,
				})
			}
		})
		if resumed && rawURL == spec.URL && errors.Is(dlErr, ErrIntegrity) {
			dlErr = downloadModelFile(ctx, cfg, client, "runtime", archiveDest, src, func(have int64) {
				if onProgress != nil {
					onProgress(TaskProgress{
						Kind:       "setup",
						Stage:      "downloading",
						File:       spec.Archive,
						DoneBytes:  have,
						TotalBytes: spec.Size,
						Running:    true,
					})
				}
			})
		}
		if dlErr == nil {
			downloaded = true
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		failures = append(failures, RedactURLs(fmt.Sprintf("%s: %v", rawURL, dlErr)))
		if errors.Is(dlErr, ErrSpace) || isLocalFSError(dlErr) {
			return fmt.Errorf("%w (%s)", dlErr, strings.Join(failures, "; "))
		}
		lastErr = dlErr
	}
	if !downloaded {
		return fmt.Errorf("%w (%s)", lastErr, strings.Join(failures, "; "))
	}

	if onProgress != nil {
		onProgress(TaskProgress{
			Kind:       "setup",
			Stage:      "extracting",
			File:       spec.Archive,
			DoneBytes:  spec.Size,
			TotalBytes: spec.Size,
			Running:    true,
		})
	}
	if err := extractVerifiedRuntimeArchive(ctx, archiveDest, rtDir, spec); err != nil {
		if errors.Is(err, ErrIntegrity) {
			_ = os.Remove(archiveDest)
		}
		return err
	}
	_ = os.Remove(archiveDest)
	return nil
}

func extractVerifiedRuntimeArchive(ctx context.Context, archivePath, destDir string, spec RuntimeSpec) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	want := make(map[string]RuntimeLibFile, len(spec.Files))
	for _, lf := range spec.Files {
		want[lf.Name] = lf
	}
	staged := make(map[string]string, len(spec.Files))
	cleanupStaged := func() {
		for _, tmp := range staged {
			_ = os.Remove(tmp)
		}
	}

	tr := tar.NewReader(bzip2.NewReader(f))
	for {
		if err := ctx.Err(); err != nil {
			cleanupStaged()
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			cleanupStaged()
			return fmt.Errorf("%w: corrupt runtime archive: %v", ErrIntegrity, err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := path.Base(hdr.Name)
		expected, ok := want[base]
		if !ok {
			continue
		}
		if _, dup := staged[base]; dup {
			continue
		}
		tmpPath := filepath.Join(destDir, base+".tmp")
		if err := extractOneRuntimeLib(ctx, tr, tmpPath, expected); err != nil {
			cleanupStaged()
			return err
		}
		staged[base] = tmpPath
		if len(staged) == len(want) {
			break
		}
	}

	if len(staged) != len(want) {
		var missing []string
		for _, lf := range spec.Files {
			if _, ok := staged[lf.Name]; !ok {
				missing = append(missing, lf.Name)
			}
		}
		cleanupStaged()
		return fmt.Errorf("%w: runtime archive missing %s", ErrIntegrity, strings.Join(missing, ", "))
	}

	for _, lf := range spec.Files {
		tmp := staged[lf.Name]
		final := filepath.Join(destDir, lf.Name)
		if err := os.Rename(tmp, final); err != nil {
			cleanupStaged()
			return err
		}
		delete(staged, lf.Name)
	}
	return nil
}

func extractOneRuntimeLib(ctx context.Context, r io.Reader, tmpPath string, expected RuntimeLibFile) error {
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		if out != nil {
			_ = out.Close()
		}
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	buf := make([]byte, 64*1024)
	var written int64
	limited := io.LimitReader(r, expected.Size+1)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := limited.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > expected.Size {
				return fmt.Errorf("%w: %s exceeds manifest size", ErrIntegrity, expected.Name)
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			_, _ = h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("%w: reading %s: %v", ErrIntegrity, expected.Name, rerr)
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

	if written != expected.Size || hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
		return fmt.Errorf("%w: %s digest mismatch", ErrIntegrity, expected.Name)
	}
	keep = true
	return nil
}
