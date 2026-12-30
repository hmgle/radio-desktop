package speech

import (
	"archive/tar"
	"compress/bzip2"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"radio-desktop/internal/media"
)

//go:embed runtime_manifest.json
var embeddedRuntimeManifest []byte

const (
	NativeRuntimeVersion = "2.0.1"
	NativeRuntimeDirName = "runtime-native-2.0.1-v1"
)

type RuntimeLibFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

func (f RuntimeLibFile) asModelFile() ModelFile {
	return ModelFile{Path: f.Name, Size: f.Size, SHA256: f.SHA256}
}

type RuntimeSpec struct {
	Archive string           `json:"archive"`
	URL     string           `json:"url"`
	Size    int64            `json:"size"`
	SHA256  string           `json:"sha256"`
	Files   []RuntimeLibFile `json:"files"`
}

func (s RuntimeSpec) extractedBytes() (total int64) {
	for _, f := range s.Files {
		total += f.Size
	}
	return total
}

func (s RuntimeSpec) archiveModelFile() ModelFile {
	return ModelFile{Path: s.Archive, URL: s.URL, Size: s.Size, SHA256: s.SHA256}
}

var (
	runtimeManifestOnce sync.Once
	runtimeManifestData map[string]RuntimeSpec
)

func RuntimeManifest() map[string]RuntimeSpec {
	runtimeManifestOnce.Do(func() {
		if err := json.Unmarshal(embeddedRuntimeManifest, &runtimeManifestData); err != nil {
			panic("invalid embedded speech runtime manifest: " + err.Error())
		}
	})
	out := make(map[string]RuntimeSpec, len(runtimeManifestData))
	for k, spec := range runtimeManifestData {
		spec.Files = append([]RuntimeLibFile(nil), spec.Files...)
		out[k] = spec
	}
	return out
}

func PlatformRuntimeSpec(platform string) (RuntimeSpec, bool) {
	spec, ok := RuntimeManifest()[platform]
	return spec, ok
}

func CurrentPlatformLabel() string { return runtime.GOOS + "-" + runtime.GOARCH }

func NativeRuntimeDownloadBytes() int64 {
	if spec, ok := PlatformRuntimeSpec(CurrentPlatformLabel()); ok {
		return spec.Size
	}
	return 0
}

func NativeRuntimeDir(dataDir string) string {
	return filepath.Join(RootDir(dataDir), NativeRuntimeDirName)
}
func nativeRuntimeLibPath(dataDir, name string) string {
	return filepath.Join(NativeRuntimeDir(dataDir), name)
}

func verifyNativeRuntimeFiles(ctx context.Context, runtimeDir string, spec RuntimeSpec, cache *VerificationCache) error {
	if len(spec.Files) == 0 {
		return fmt.Errorf("%w: empty native runtime manifest", ErrRuntime)
	}
	for _, f := range spec.Files {
		if ok, err := checkFileIntegrity(ctx, filepath.Join(runtimeDir, f.Name), f.asModelFile(), cache); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: %s", ErrIntegrity, f.Name)
		}
	}
	return nil
}

func installNativeRuntime(ctx context.Context, cfg Config, spec RuntimeSpec, onProgress func(TaskProgress)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateMirrorURL(cfg.ModelMirror); err != nil {
		return err
	}
	rtDir := NativeRuntimeDir(cfg.DataDir)
	if verifyNativeRuntimeFiles(ctx, rtDir, spec, nil) == nil {
		return nil
	}
	if err := os.MkdirAll(rtDir, 0o755); err != nil {
		return err
	}

	archiveDest := filepath.Join(rtDir, spec.Archive)
	archiveSpec := spec.archiveModelFile()
	needDownload, err := pendingFileBytes(ctx, archiveDest, archiveSpec)
	if err != nil {
		return err
	}
	if err := ensureDiskSpace(rtDir, needDownload+spec.extractedBytes()); err != nil {
		return err
	}
	urls, err := mirrorURLs(cfg.ModelMirror, spec.URL, "runtime", spec.Archive)
	if err != nil {
		return err
	}
	emitProgress(onProgress, TaskProgress{Kind: "setup", Stage: "downloading", File: spec.Archive, DoneBytes: spec.Size - needDownload, TotalBytes: spec.Size, Running: true})
	if err := downloadWithMirrorFallback(ctx, cfg, media.DownloadHTTPClient(cfg.Transport), "runtime", archiveDest, archiveSpec, urls, func(have int64) {
		emitProgress(onProgress, TaskProgress{Kind: "setup", Stage: "downloading", File: spec.Archive, DoneBytes: have, TotalBytes: spec.Size, Running: true})
	}); err != nil {
		return err
	}
	emitProgress(onProgress, TaskProgress{Kind: "setup", Stage: "extracting", File: spec.Archive, DoneBytes: spec.Size, TotalBytes: spec.Size, Running: true})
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
	defer func() {
		for _, tmp := range staged {
			_ = os.Remove(tmp)
		}
	}()

	tr := tar.NewReader(bzip2.NewReader(f))
	for len(staged) < len(want) {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: corrupt runtime archive: %v", ErrIntegrity, err)
		}
		base := path.Base(hdr.Name)
		expected, ok := want[base]
		if hdr.Typeflag != tar.TypeReg || !ok || staged[base] != "" {
			continue
		}
		tmpPath := filepath.Join(destDir, base+".tmp")
		if err := media.CopyVerified(ctx, io.LimitReader(tr, expected.Size+1), tmpPath, 0o755, expected.Size, 0, expected.SHA256); err != nil {
			return ctxErr(ctx, fmt.Errorf("%w: %s: %v", ErrIntegrity, expected.Name, err))
		}
		staged[base] = tmpPath
	}

	if len(staged) != len(want) {
		var missing []string
		for _, lf := range spec.Files {
			if staged[lf.Name] == "" {
				missing = append(missing, lf.Name)
			}
		}
		return fmt.Errorf("%w: runtime archive missing %s", ErrIntegrity, strings.Join(missing, ", "))
	}
	for _, lf := range spec.Files {
		if err := os.Rename(staged[lf.Name], filepath.Join(destDir, lf.Name)); err != nil {
			return err
		}
		delete(staged, lf.Name)
	}
	return nil
}
