package liveaudio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/google/uuid"

	"radio-desktop/internal/media"
)

const (
	RecordingFormatM4A        = "m4a"
	RecordingFormatWAV        = "wav"
	StagingSubdirName         = ".radio-desktop-staging"
	stagingManifestApp        = "radio-desktop"
	DefaultMaxRecordingDur    = 4 * time.Hour
	DefaultMinFreeDiskBytes   = 512 << 20 // 512 MiB
	DefaultReconnectGrace     = 30 * time.Second
	DefaultClipSecs           = 30
	wavHeaderBytes            = 44
	wavHeaderFlushInterval    = 2 * time.Second
	recorderDiskCheckInterval = 5 * time.Second
	recorderChunkFrames       = 4800 // 100ms at 48 kHz
	recorderQueueCap          = 120  // 12 seconds of aggregated 100ms chunks
	m4aFragDurationMicros     = "2000000"
	defaultFinalizeTimeout    = 15 * time.Second
	defaultClipTimeout        = 15 * time.Second
)

var (
	ErrNoAudioToRecord       = errors.New("radio:recordingNoAudio")
	ErrRecordingDiskFull     = errors.New("radio:recordingDiskFull")
	ErrRecordingMaxDuration  = errors.New("radio:recordingMaxDuration")
	ErrRecordingOverflow     = errors.New("radio:recordingOverflow")
	ErrRecordingDisconnected = errors.New("radio:recordingDisconnected")
	ErrRecordingWriteFailed  = errors.New("radio:recordingWriteFailed")
	ErrRecordingFinalizeSlow = errors.New("radio:recordingFinalizeTimeout")
)

var (
	stagingTrackerMu   sync.Mutex
	activeStagingFiles = map[string]struct{}{}
	commitFileMu       sync.Mutex
	// Test-only hooks for deterministic fault injection (nil in production).
	testCommitHook        func()
	testManifestWriteHook func(metaPath string) error

	aacProbeCacheMu sync.Mutex
	aacProbeCache   = map[string]aacProbeEntry{}
)

type aacProbeEntry struct {
	encoder   string
	ok        bool
	modTime   time.Time
	size      int64
	checkedAt time.Time
}

const aacProbeCacheTTL = 60 * time.Second

func trackStagingPath(p string) {
	if p == "" {
		return
	}
	stagingTrackerMu.Lock()
	activeStagingFiles[filepath.Clean(p)] = struct{}{}
	stagingTrackerMu.Unlock()
}

func untrackStagingPath(p string) {
	if p == "" {
		return
	}
	stagingTrackerMu.Lock()
	delete(activeStagingFiles, filepath.Clean(p))
	stagingTrackerMu.Unlock()
}

func isStagingPathTracked(p string) bool {
	stagingTrackerMu.Lock()
	_, ok := activeStagingFiles[filepath.Clean(p)]
	stagingTrackerMu.Unlock()
	return ok
}

type stagingManifest struct {
	App           string `json:"app"`
	Version       int    `json:"version"`
	ID            string `json:"id"`
	PartName      string `json:"partName"`
	Format        string `json:"format"`
	StationName   string `json:"stationName"`
	CreatedAt     string `json:"createdAt"`
	CommittedPath string `json:"committedPath,omitempty"`
	CommittedSize int64  `json:"committedSize,omitempty"`
	CommittedSHA  string `json:"committedSha256,omitempty"`
}

func stagingDirFor(outputDir string) string {
	return filepath.Join(outputDir, StagingSubdirName)
}

func manifestPathFor(partPath string) string {
	return partPath + ".meta.json"
}

func fileSizeAndSHA256(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func writeStagingManifest(partPath, id, format, stationName string, now time.Time) error {
	m := stagingManifest{
		App:         stagingManifestApp,
		Version:     1,
		ID:          id,
		PartName:    filepath.Base(partPath),
		Format:      format,
		StationName: stationName,
		CreatedAt:   now.Format(time.RFC3339),
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(manifestPathFor(partPath), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(raw)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(manifestPathFor(partPath))
		if werr != nil {
			return werr
		}
		if serr != nil {
			return serr
		}
		return cerr
	}
	return nil
}

// persistCommitIntentManifest durably writes CommittedPath + file identity (size + SHA-256)
// into the staging manifest via an exclusive temp file (os.CreateTemp) + Sync + Rename BEFORE
// moving or removing the staging audio file. Any failure preserves the original staging file
// and manifest intact so recovery never loses the recording.
func persistCommitIntentManifest(partPath, committedPath string, sizeBytes int64, shaHex string) error {
	metaPath := manifestPathFor(partPath)
	if hook := testManifestWriteHook; hook != nil {
		if err := hook(metaPath); err != nil {
			return err
		}
	}
	m, err := readStagingManifest(partPath)
	if err != nil {
		return err
	}
	m.CommittedPath = committedPath
	m.CommittedSize = sizeBytes
	m.CommittedSHA = shaHex
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(metaPath), ".manifest-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Chmod(0o600)
	_, werr := tmpFile.Write(raw)
	serr := tmpFile.Sync()
	cerr := tmpFile.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmpPath)
		if werr != nil {
			return werr
		}
		if serr != nil {
			return serr
		}
		return cerr
	}
	if err := os.Rename(tmpPath, metaPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// RecordingIdentity captures the immutable content identity of a committed recording
// so DB registration and crash recovery can verify ownership before granting Managed=true.
type RecordingIdentity struct {
	SizeBytes int64
	SHA256    string
}

// VerifyRegularFileIdentity confirms path is a regular file (refusing symlinks), opens it once,
// verifies os.SameFile + size + SHA-256 against expected on that single file handle, and returns
// its observed (sizeBytes, mtimeNs).
func VerifyRegularFileIdentity(path string, expected RecordingIdentity) (int64, int64, error) {
	if expected.SizeBytes <= 0 || expected.SHA256 == "" {
		return 0, 0, errors.New("liveaudio: missing expected recording identity")
	}
	linfo, err := os.Lstat(path)
	if err != nil {
		return 0, 0, err
	}
	if !linfo.Mode().IsRegular() {
		return 0, 0, errors.New("liveaudio: recording path is not a regular file")
	}
	if linfo.Size() != expected.SizeBytes {
		return 0, 0, errors.New("liveaudio: recording file size mismatch")
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return 0, 0, errors.New("liveaudio: recording file changed during open")
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, 0, err
	}
	if n != expected.SizeBytes || hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
		return 0, 0, errors.New("liveaudio: recording file content mismatch")
	}
	finfoAfter, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	if finfoAfter.Size() != expected.SizeBytes || !finfoAfter.ModTime().Equal(finfo.ModTime()) {
		return 0, 0, errors.New("liveaudio: recording file modified during verification")
	}
	return finfoAfter.Size(), finfoAfter.ModTime().UnixNano(), nil
}

// MarkRecordingIndexed removes a pending-index staging manifest once the committed recording
// has been durably registered in the database. Safe to call with empty or already-removed paths.
func MarkRecordingIndexed(manifestPath string) {
	if strings.TrimSpace(manifestPath) == "" {
		return
	}
	_ = os.Remove(manifestPath)
}

func readStagingManifestFile(metaPath string) (stagingManifest, error) {
	linfo, err := os.Lstat(metaPath)
	if err != nil || !linfo.Mode().IsRegular() {
		return stagingManifest{}, errors.New("missing or non-regular staging manifest")
	}
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return stagingManifest{}, err
	}
	var m stagingManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return stagingManifest{}, err
	}
	expectedPart := m.ID + "." + m.Format + ".part"
	if m.App != stagingManifestApp || m.Version != 1 || m.ID == "" ||
		(m.Format != RecordingFormatM4A && m.Format != RecordingFormatWAV) ||
		m.PartName != expectedPart ||
		filepath.Base(metaPath) != m.PartName+".meta.json" {
		return stagingManifest{}, errors.New("unowned or inconsistent staging manifest")
	}
	return m, nil
}

func readStagingManifest(partPath string) (stagingManifest, error) {
	m, err := readStagingManifestFile(manifestPathFor(partPath))
	if err != nil {
		return stagingManifest{}, err
	}
	if m.PartName != filepath.Base(partPath) {
		return stagingManifest{}, errors.New("unowned staging manifest")
	}
	return m, nil
}

// DetectFFmpegAACEncoder checks whether ffmpegPath exposes an AAC encoder and returns its exact name.
// Results are cached briefly per resolved executable path + file metadata to avoid repeated 5s probes.
func DetectFFmpegAACEncoder(ctx context.Context, ffmpegPath string) (string, bool) {
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return "", false
	}
	var modTime time.Time
	var size int64
	if st, serr := os.Stat(resolved); serr == nil {
		modTime = st.ModTime()
		size = st.Size()
		aacProbeCacheMu.Lock()
		if entry, ok := aacProbeCache[resolved]; ok &&
			time.Since(entry.checkedAt) < aacProbeCacheTTL &&
			entry.modTime.Equal(modTime) && entry.size == size {
			aacProbeCacheMu.Unlock()
			return entry.encoder, entry.ok
		}
		aacProbeCacheMu.Unlock()
	}

	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, resolved, "-hide_banner", "-encoders").Output()
	if err != nil {
		return "", false
	}
	enc := ""
	ok := false
	hasLibFDK := false
	for _, line := range bytes.Split(out, []byte{'\n'}) {
		fields := bytes.Fields(line)
		if len(fields) >= 2 {
			if bytes.Equal(fields[1], []byte("aac")) {
				enc, ok = "aac", true
				break
			}
			if bytes.Equal(fields[1], []byte("libfdk_aac")) {
				hasLibFDK = true
			}
		}
	}
	if !ok && hasLibFDK {
		enc, ok = "libfdk_aac", true
	}
	aacProbeCacheMu.Lock()
	aacProbeCache[resolved] = aacProbeEntry{
		encoder:   enc,
		ok:        ok,
		modTime:   modTime,
		size:      size,
		checkedAt: time.Now(),
	}
	aacProbeCacheMu.Unlock()
	return enc, ok
}

// HasFFmpegAACEncoder checks whether ffmpegPath is executable and exposes aac/libfdk_aac.
func HasFFmpegAACEncoder(ctx context.Context, ffmpegPath string) bool {
	_, ok := DetectFFmpegAACEncoder(ctx, ffmpegPath)
	return ok
}

// SanitizeRecordingName cleans a station name for safe cross-platform filenames.
func SanitizeRecordingName(name string) string {
	var b strings.Builder
	lastSep := false
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			if !lastSep && b.Len() > 0 {
				b.WriteByte('_')
				lastSep = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSep && b.Len() > 0 {
				b.WriteByte('_')
				lastSep = true
			}
			continue
		}
		b.WriteRune(r)
		lastSep = false
	}
	cleaned := strings.Trim(b.String(), "._- ")
	if cleaned == "" {
		cleaned = "Radio"
	}
	runes := []rune(cleaned)
	if len(runes) > 64 {
		cleaned = strings.Trim(string(runes[:64]), "._- ")
		if cleaned == "" {
			cleaned = "Radio"
		}
	}
	return cleaned
}

// BuildRecordingPath builds a candidate output path in dir like:
// 2026-12-31_203015_Station_Name.m4a (appending _2, _3 on collision).
func BuildRecordingPath(dir, stationName, ext string, now time.Time) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("liveaudio: empty recording directory")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if ext == "" {
		ext = RecordingFormatM4A
	}
	base := fmt.Sprintf("%s_%s", now.Format("2006-01-02_150405"), SanitizeRecordingName(stationName))
	for i := 1; i < 10000; i++ {
		name := base + "." + ext
		if i > 1 {
			name = fmt.Sprintf("%s_%d.%s", base, i, ext)
		}
		candidate := filepath.Join(dir, name)
		if _, err := os.Lstat(candidate); os.IsNotExist(err) {
			return candidate, nil
		}
	}
	return "", errors.New("liveaudio: unable to allocate unique recording filename")
}

const (
	commitStateIdle       int32 = 0
	commitStateCommitted  int32 = 1
	commitStateTerminated int32 = 2
)

// commitUniqueFileWAL durably persists commit intent + content identity (size + SHA-256)
// into partPath's manifest BEFORE committing srcPath, then uses kernel-enforced atomic
// no-overwrite os.Link so an existing or concurrently created file at dest is NEVER overwritten
// or deleted. Falls back to O_EXCL reservation + Rename only on filesystems lacking hard links.
func commitUniqueFileWAL(srcPath, partPath, outputDir, stationName, ext string, now time.Time, tryCommit func() bool) (string, RecordingIdentity, error) {
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return "", RecordingIdentity{}, err
	}
	sizeBytes, shaHex, err := fileSizeAndSHA256(srcPath)
	if err != nil {
		return "", RecordingIdentity{}, err
	}
	id := RecordingIdentity{SizeBytes: sizeBytes, SHA256: shaHex}
	ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	base := fmt.Sprintf("%s_%s", now.Format("2006-01-02_150405"), SanitizeRecordingName(stationName))

	commitFileMu.Lock()
	defer commitFileMu.Unlock()
	if tryCommit != nil && !tryCommit() {
		return "", RecordingIdentity{}, ErrRecordingFinalizeSlow
	}
	if hook := testCommitHook; hook != nil {
		hook()
	}

	for i := 1; i < 10000; i++ {
		name := base + "." + ext
		if i > 1 {
			name = fmt.Sprintf("%s_%d.%s", base, i, ext)
		}
		dest := filepath.Join(outputDir, name)
		if _, lerr := os.Lstat(dest); lerr == nil {
			continue
		}

		// Persist commit-intent WAL (target path + size + SHA-256) BEFORE linking srcPath.
		if partPath != "" {
			if merr := persistCommitIntentManifest(partPath, dest, sizeBytes, shaHex); merr != nil {
				return "", RecordingIdentity{}, merr
			}
		}

		// Kernel-enforced atomic no-overwrite commit via os.Link (never creates or deletes placeholders).
		if lerr := os.Link(srcPath, dest); lerr == nil {
			_ = os.Remove(srcPath)
			return dest, id, nil
		} else if os.IsExist(lerr) {
			// Concurrent writer created dest between Lstat and os.Link: advance to next unique name.
			continue
		}

		// Fallback for filesystems without hard-link support (e.g. FAT/exFAT):
		// reserve with O_CREATE|O_EXCL, then rename; never delete dest if another process replaced it.
		f, cerr := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if cerr != nil {
			if os.IsExist(cerr) {
				continue
			}
			return "", RecordingIdentity{}, cerr
		}
		_ = f.Close()
		if rerr := os.Rename(srcPath, dest); rerr != nil {
			return "", RecordingIdentity{}, rerr
		}
		return dest, id, nil
	}
	return "", RecordingIdentity{}, errors.New("liveaudio: unable to commit unique recording filename")
}

func commitExplicitFileWAL(srcPath, partPath, explicitDest string, tryCommit func() bool) (string, RecordingIdentity, error) {
	sizeBytes, shaHex, err := fileSizeAndSHA256(srcPath)
	if err != nil {
		return "", RecordingIdentity{}, err
	}
	id := RecordingIdentity{SizeBytes: sizeBytes, SHA256: shaHex}
	commitFileMu.Lock()
	defer commitFileMu.Unlock()
	if tryCommit != nil && !tryCommit() {
		return "", RecordingIdentity{}, ErrRecordingFinalizeSlow
	}
	if hook := testCommitHook; hook != nil {
		hook()
	}
	if partPath != "" {
		if merr := persistCommitIntentManifest(partPath, explicitDest, sizeBytes, shaHex); merr != nil {
			return "", RecordingIdentity{}, merr
		}
	}
	if err := os.Rename(srcPath, explicitDest); err != nil {
		return "", RecordingIdentity{}, err
	}
	return explicitDest, id, nil
}

// AudioMetadata holds optional tags written to M4A containers.
type AudioMetadata struct {
	Title       string
	StationName string
	Comment     string
}

// RecordingWriter streams stereo 48kHz float32 PCM into an isolated UUID staging file
// and atomically commits to a unique final path on Finish.
type RecordingWriter interface {
	Format() string
	PartPath() string
	FinalPath() string
	WriteStereoFloat32(samples []float32) error
	FramesWritten() int64
	BytesWritten() int64
	Finish() (RecordingFileInfo, error)
	FinishWithTimeout(timeout time.Duration) (RecordingFileInfo, error)
	ForceTerminateKeepPart()
	Abort()
}

type RecordingFileInfo struct {
	Path         string
	Format       string
	DurationMs   int64
	SizeBytes    int64
	ManifestPath string
	Identity     RecordingIdentity
}

func float32ToS16LE(dst []byte, samples []float32) []byte {
	need := len(samples) * 2
	if cap(dst) < need {
		dst = make([]byte, need)
	}
	out := dst[:need]
	for i, s := range samples {
		if s != s {
			s = 0
		} else if s > 1 {
			s = 1
		} else if s < -1 {
			s = -1
		}
		v := int16(math.Round(float64(s) * 32767.0))
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(v))
	}
	return out
}

func allocateStagingPart(outputDir, stationName, ext string, now time.Time) (partPath, id string, err error) {
	sdir := stagingDirFor(outputDir)
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		return "", "", err
	}
	id = uuid.NewString()
	partPath = filepath.Join(sdir, id+"."+ext+".part")
	if err := writeStagingManifest(partPath, id, ext, stationName, now); err != nil {
		return "", "", err
	}
	trackStagingPath(partPath)
	return partPath, id, nil
}

// --- Pure Go WAV Writer (crash-safe via periodic header updates, race-free atomics) ---

type wavWriter struct {
	outputDir     string
	stationName   string
	startedAt     time.Time
	partPath      string
	finalPath     string
	file          *os.File
	closeFileOnce sync.Once
	syncFn        func(*os.File) error
	framesWritten atomic.Int64
	dataBytes     atomic.Int64
	terminated    atomic.Bool
	finishing     atomic.Bool
	commitState   atomic.Int32
	lastFlush     time.Time
	pcmBuf        []byte
	mu            sync.Mutex
	closed        bool
}

// NewWAVWriter creates a direct WAV writer at finalPath (with an isolated sibling staging file).
func NewWAVWriter(finalPath string) (RecordingWriter, error) {
	dir := filepath.Dir(finalPath)
	base := strings.TrimSuffix(filepath.Base(finalPath), filepath.Ext(finalPath))
	return newStagedWAVWriter(dir, base, finalPath, time.Now())
}

func newStagedWAVWriter(outputDir, stationName, explicitFinal string, now time.Time) (RecordingWriter, error) {
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, err
	}
	partPath, _, err := allocateStagingPart(outputDir, stationName, RecordingFormatWAV, now)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		untrackStagingPath(partPath)
		_ = os.Remove(manifestPathFor(partPath))
		return nil, err
	}
	var hdr [wavHeaderBytes]byte
	fillWAVHeader(hdr[:], 0)
	if _, err := f.Write(hdr[:]); err != nil {
		_ = f.Close()
		_ = os.Remove(partPath)
		_ = os.Remove(manifestPathFor(partPath))
		untrackStagingPath(partPath)
		return nil, err
	}
	return &wavWriter{
		outputDir:   outputDir,
		stationName: stationName,
		startedAt:   now,
		partPath:    partPath,
		finalPath:   explicitFinal,
		file:        f,
		syncFn:      func(fp *os.File) error { return fp.Sync() },
		lastFlush:   now,
	}, nil
}

func fillWAVHeader(dst []byte, dataBytes uint32) {
	copy(dst[0:4], "RIFF")
	binary.LittleEndian.PutUint32(dst[4:8], 36+dataBytes)
	copy(dst[8:12], "WAVE")
	copy(dst[12:16], "fmt ")
	binary.LittleEndian.PutUint32(dst[16:20], 16)                              // PCM fmt chunk size
	binary.LittleEndian.PutUint16(dst[20:22], 1)                               // PCM format
	binary.LittleEndian.PutUint16(dst[22:24], PlaybackChannels)                // stereo
	binary.LittleEndian.PutUint32(dst[24:28], PlaybackRate)                    // 48000 Hz
	binary.LittleEndian.PutUint32(dst[28:32], PlaybackRate*PlaybackChannels*2) // byte rate
	binary.LittleEndian.PutUint16(dst[32:34], PlaybackChannels*2)              // block align
	binary.LittleEndian.PutUint16(dst[34:36], 16)                              // bits per sample
	copy(dst[36:40], "data")
	binary.LittleEndian.PutUint32(dst[40:44], dataBytes)
}

func isValidOurWAVHeader(hdr []byte) bool {
	if len(hdr) < wavHeaderBytes {
		return false
	}
	return string(hdr[0:4]) == "RIFF" &&
		string(hdr[8:12]) == "WAVE" &&
		string(hdr[12:16]) == "fmt " &&
		binary.LittleEndian.Uint32(hdr[16:20]) == 16 &&
		binary.LittleEndian.Uint16(hdr[20:22]) == 1 &&
		binary.LittleEndian.Uint16(hdr[22:24]) == PlaybackChannels &&
		binary.LittleEndian.Uint32(hdr[24:28]) == PlaybackRate &&
		binary.LittleEndian.Uint16(hdr[34:36]) == 16 &&
		string(hdr[36:40]) == "data"
}

func (w *wavWriter) Format() string       { return RecordingFormatWAV }
func (w *wavWriter) PartPath() string     { return w.partPath }
func (w *wavWriter) FinalPath() string    { w.mu.Lock(); defer w.mu.Unlock(); return w.finalPath }
func (w *wavWriter) FramesWritten() int64 { return w.framesWritten.Load() }
func (w *wavWriter) BytesWritten() int64  { return wavHeaderBytes + w.dataBytes.Load() }

func (w *wavWriter) closeFile() error {
	var err error
	w.closeFileOnce.Do(func() {
		if w.file != nil {
			err = w.file.Close()
		}
	})
	return err
}

func (w *wavWriter) syncFile() error {
	if w.syncFn != nil {
		return w.syncFn(w.file)
	}
	return w.file.Sync()
}

func (w *wavWriter) WriteStereoFloat32(samples []float32) error {
	if w.terminated.Load() {
		return ErrRecordingFinalizeSlow
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.terminated.Load() {
		return ErrRecordingFinalizeSlow
	}
	if w.closed || len(samples) == 0 {
		return nil
	}
	frames := int64(len(samples) / PlaybackChannels)
	if frames <= 0 {
		return nil
	}
	samples = samples[:int(frames)*PlaybackChannels]
	w.pcmBuf = float32ToS16LE(w.pcmBuf, samples)
	n, err := w.file.Write(w.pcmBuf)
	if n > 0 {
		w.dataBytes.Add(int64(n))
		w.framesWritten.Add(int64(n / (PlaybackChannels * 2)))
	}
	if err != nil {
		return err
	}
	if time.Since(w.lastFlush) >= wavHeaderFlushInterval {
		if herr := w.updateHeaderLocked(); herr != nil {
			return herr
		}
		w.lastFlush = time.Now()
	}
	return nil
}

func (w *wavWriter) updateHeaderLocked() error {
	var hdr [wavHeaderBytes]byte
	clamped := uint32(min(int64(math.MaxUint32-36), w.dataBytes.Load()))
	fillWAVHeader(hdr[:], clamped)
	_, err := w.file.WriteAt(hdr[:], 0)
	return err
}

func (w *wavWriter) Finish() (RecordingFileInfo, error) {
	return w.FinishWithTimeout(defaultFinalizeTimeout)
}

func (w *wavWriter) FinishWithTimeout(timeout time.Duration) (RecordingFileInfo, error) {
	if timeout <= 0 {
		timeout = defaultFinalizeTimeout
	}
	if w.terminated.Load() || w.commitState.Load() == commitStateTerminated {
		if !w.finishing.Load() {
			untrackStagingPath(w.partPath)
		}
		return RecordingFileInfo{}, ErrRecordingFinalizeSlow
	}
	if !w.finishing.CompareAndSwap(false, true) {
		return RecordingFileInfo{}, errors.New("liveaudio: wav writer already finishing")
	}

	type finResult struct {
		info RecordingFileInfo
		err  error
	}
	done := make(chan finResult, 1)
	go func() {
		defer func() {
			w.finishing.Store(false)
			untrackStagingPath(w.partPath)
		}()
		w.mu.Lock()
		if w.closed {
			w.mu.Unlock()
			done <- finResult{err: errors.New("liveaudio: wav writer already closed")}
			return
		}
		if w.terminated.Load() || w.commitState.Load() == commitStateTerminated {
			w.mu.Unlock()
			done <- finResult{err: ErrRecordingFinalizeSlow}
			return
		}
		w.closed = true
		frames := w.framesWritten.Load()
		if frames == 0 {
			_ = w.closeFile()
			_ = os.Remove(w.partPath)
			_ = os.Remove(manifestPathFor(w.partPath))
			w.mu.Unlock()
			done <- finResult{err: ErrNoAudioToRecord}
			return
		}
		if err := w.updateHeaderLocked(); err != nil {
			_ = w.closeFile()
			w.mu.Unlock()
			done <- finResult{err: err}
			return
		}
		if err := w.syncFile(); err != nil {
			_ = w.closeFile()
			w.mu.Unlock()
			done <- finResult{err: err}
			return
		}
		if err := w.closeFile(); err != nil {
			w.mu.Unlock()
			done <- finResult{err: err}
			return
		}
		explicit := w.finalPath
		w.mu.Unlock()

		tryCommit := func() bool {
			return !w.terminated.Load() && w.commitState.CompareAndSwap(commitStateIdle, commitStateCommitted)
		}
		var dest string
		var id RecordingIdentity
		var err error
		if explicit != "" {
			dest, id, err = commitExplicitFileWAL(w.partPath, w.partPath, explicit, tryCommit)
		} else {
			dest, id, err = commitUniqueFileWAL(w.partPath, w.partPath, w.outputDir, w.stationName, RecordingFormatWAV, w.startedAt, tryCommit)
		}
		if err != nil {
			done <- finResult{err: err}
			return
		}
		metaPath := manifestPathFor(w.partPath)
		if explicit != "" && !w.terminated.Load() {
			_ = os.Remove(metaPath)
			metaPath = ""
		}
		w.mu.Lock()
		w.finalPath = dest
		w.mu.Unlock()
		done <- finResult{info: RecordingFileInfo{
			Path:         dest,
			Format:       RecordingFormatWAV,
			DurationMs:   FramesToMs(frames),
			SizeBytes:    id.SizeBytes,
			ManifestPath: metaPath,
			Identity:     id,
		}}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-done:
		return res.info, res.err
	case <-timer.C:
		if w.commitState.CompareAndSwap(commitStateIdle, commitStateTerminated) {
			// Won the atomic race BEFORE commit: late goroutine is guaranteed not to commit or remove .part.
			w.ForceTerminateKeepPart()
			return RecordingFileInfo{}, ErrRecordingFinalizeSlow
		}
		// Commit already entered irreversible Link/Rename: wait briefly to return the real committed file info;
		// even if this grace expires, the background goroutine writes CommittedPath into .meta.json for recovery.
		w.terminated.Store(true)
		select {
		case res := <-done:
			return res.info, res.err
		case <-time.After(250 * time.Millisecond):
			return RecordingFileInfo{}, ErrRecordingFinalizeSlow
		}
	}
}

// ForceTerminateKeepPart returns immediately without performing synchronous disk flushes
// or waiting on a potentially blocked Write/Sync, preserving .part + manifest for recovery.
func (w *wavWriter) ForceTerminateKeepPart() {
	w.terminated.Store(true)
	w.commitState.CompareAndSwap(commitStateIdle, commitStateTerminated)
	if !w.finishing.Load() {
		untrackStagingPath(w.partPath)
	}
	go func() {
		_ = w.closeFile()
	}()
}

func (w *wavWriter) Abort() {
	w.terminated.Store(true)
	abortedBeforeCommit := w.commitState.CompareAndSwap(commitStateIdle, commitStateTerminated)
	go func() {
		_ = w.closeFile()
		if abortedBeforeCommit {
			_ = os.Remove(w.partPath)
			_ = os.Remove(manifestPathFor(w.partPath))
		}
		if !w.finishing.Load() {
			untrackStagingPath(w.partPath)
		}
	}()
}

// --- FFmpeg M4A (AAC-LC 128 kbps) Writer with 2s fragmented MP4 crash safety ---

const (
	ffmpegWriterOpen      int32 = 0
	ffmpegWriterFinishing int32 = 1
	ffmpegWriterClosed    int32 = 2
)

type ffmpegM4AWriter struct {
	ffmpegPath     string
	encoderName    string
	outputDir      string
	stationName    string
	startedAt      time.Time
	partPath       string
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	stdinCloseOnce sync.Once
	stderrBuf      bytes.Buffer
	stderrMu       sync.Mutex
	stderrDone     chan struct{}
	waitCh         chan error
	framesWritten  atomic.Int64
	state          atomic.Int32
	terminated     atomic.Bool
	commitState    atomic.Int32

	// writeMu ONLY serializes pcmBuf + stdin.Write. ForceTerminateKeepPart NEVER acquires writeMu.
	writeMu sync.Mutex
	pcmBuf  []byte

	// killMu guards process handle, remux cancellation, and finalPath metadata.
	killMu      sync.Mutex
	proc        *os.Process
	remuxCancel context.CancelFunc
	finalPath   string
}

func NewFFmpegM4AWriter(ffmpegPath, finalPath string, meta AudioMetadata, configureCmd func(*exec.Cmd)) (RecordingWriter, error) {
	dir := filepath.Dir(finalPath)
	station := orStr(strings.TrimSpace(meta.StationName), strings.TrimSuffix(filepath.Base(finalPath), filepath.Ext(finalPath)))
	encName, ok := DetectFFmpegAACEncoder(context.Background(), ffmpegPath)
	if !ok {
		encName = "aac"
	}
	return newStagedFFmpegM4AWriter(ffmpegPath, encName, dir, station, finalPath, meta, time.Now(), configureCmd)
}

func newStagedFFmpegM4AWriter(ffmpegPath, encoderName, outputDir, stationName, explicitFinal string, meta AudioMetadata, now time.Time, configureCmd func(*exec.Cmd)) (RecordingWriter, error) {
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	if strings.TrimSpace(encoderName) == "" {
		encoderName = "aac"
	}
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, err
	}
	partPath, _, err := allocateStagingPart(outputDir, stationName, RecordingFormatM4A, now)
	if err != nil {
		return nil, err
	}
	// Atomically reserve staging part file with O_CREATE|O_EXCL before FFmpeg writes to it.
	if f, oerr := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); oerr != nil {
		untrackStagingPath(partPath)
		_ = os.Remove(manifestPathFor(partPath))
		return nil, oerr
	} else {
		_ = f.Close()
	}

	args := []string{
		"-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-f", "s16le", "-ar", fmt.Sprintf("%d", PlaybackRate), "-ac", fmt.Sprintf("%d", PlaybackChannels),
		"-i", "pipe:0",
		"-c:a", encoderName, "-b:a", "128k",
		"-movflags", "+frag_keyframe+empty_moov+default_base_moof",
		"-frag_duration", m4aFragDurationMicros,
		"-flush_packets", "1",
	}
	if title := strings.TrimSpace(meta.Title); title != "" {
		args = append(args, "-metadata", "title="+title)
	}
	if artist := strings.TrimSpace(meta.StationName); artist != "" {
		args = append(args, "-metadata", "artist="+artist)
	}
	if comment := strings.TrimSpace(meta.Comment); comment != "" {
		args = append(args, "-metadata", "comment="+comment)
	}
	args = append(args, "-f", "mp4", partPath)

	cmd := exec.Command(bin, args...)
	if configureCmd != nil {
		configureCmd(cmd)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = os.Remove(partPath)
		_ = os.Remove(manifestPathFor(partPath))
		untrackStagingPath(partPath)
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = os.Remove(partPath)
		_ = os.Remove(manifestPathFor(partPath))
		untrackStagingPath(partPath)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = os.Remove(partPath)
		_ = os.Remove(manifestPathFor(partPath))
		untrackStagingPath(partPath)
		return nil, fmt.Errorf("liveaudio: start ffmpeg encoder: %w", err)
	}
	w := &ffmpegM4AWriter{
		ffmpegPath:  bin,
		encoderName: encoderName,
		outputDir:   outputDir,
		stationName: stationName,
		startedAt:   now,
		partPath:    partPath,
		finalPath:   explicitFinal,
		cmd:         cmd,
		proc:        cmd.Process,
		stdin:       stdin,
		stderrDone:  make(chan struct{}),
		waitCh:      make(chan error, 1),
	}
	go func() {
		defer close(w.stderrDone)
		var tmp [4096]byte
		for {
			n, rerr := stderr.Read(tmp[:])
			if n > 0 {
				w.stderrMu.Lock()
				if w.stderrBuf.Len() < 8192 {
					_, _ = w.stderrBuf.Write(tmp[:n])
				}
				w.stderrMu.Unlock()
			}
			if rerr != nil {
				return
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		<-w.stderrDone
		w.waitCh <- err
		close(w.waitCh)
	}()
	return w, nil
}

func (w *ffmpegM4AWriter) closeStdin() {
	w.stdinCloseOnce.Do(func() {
		if w.stdin != nil {
			_ = w.stdin.Close()
		}
	})
}

func (w *ffmpegM4AWriter) killProcess() {
	w.killMu.Lock()
	proc := w.proc
	cancel := w.remuxCancel
	w.killMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if proc != nil {
		_ = proc.Kill()
	}
}

func (w *ffmpegM4AWriter) Format() string   { return RecordingFormatM4A }
func (w *ffmpegM4AWriter) PartPath() string { return w.partPath }
func (w *ffmpegM4AWriter) FinalPath() string {
	w.killMu.Lock()
	defer w.killMu.Unlock()
	return w.finalPath
}
func (w *ffmpegM4AWriter) FramesWritten() int64 { return w.framesWritten.Load() }
func (w *ffmpegM4AWriter) BytesWritten() int64 {
	if info, err := os.Stat(w.partPath); err == nil {
		return info.Size()
	}
	return 0
}

func (w *ffmpegM4AWriter) WriteStereoFloat32(samples []float32) error {
	if w.terminated.Load() {
		return ErrRecordingFinalizeSlow
	}
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if w.terminated.Load() {
		return ErrRecordingFinalizeSlow
	}
	if w.state.Load() != ffmpegWriterOpen || len(samples) == 0 {
		return nil
	}
	frames := int64(len(samples) / PlaybackChannels)
	if frames <= 0 {
		return nil
	}
	samples = samples[:int(frames)*PlaybackChannels]
	w.pcmBuf = float32ToS16LE(w.pcmBuf, samples)
	if _, err := w.stdin.Write(w.pcmBuf); err != nil {
		return err
	}
	w.framesWritten.Add(frames)
	return nil
}

func (w *ffmpegM4AWriter) Finish() (RecordingFileInfo, error) {
	return w.FinishWithTimeout(defaultFinalizeTimeout)
}

func (w *ffmpegM4AWriter) FinishWithTimeout(timeout time.Duration) (RecordingFileInfo, error) {
	if timeout <= 0 {
		timeout = defaultFinalizeTimeout
	}
	if !w.state.CompareAndSwap(ffmpegWriterOpen, ffmpegWriterFinishing) {
		return RecordingFileInfo{}, errors.New("liveaudio: ffmpeg writer already closed")
	}
	defer w.state.Store(ffmpegWriterClosed)

	if w.terminated.Load() {
		w.killProcess()
		w.closeStdin()
		untrackStagingPath(w.partPath)
		return RecordingFileInfo{}, ErrRecordingFinalizeSlow
	}
	w.killMu.Lock()
	explicit := w.finalPath
	w.killMu.Unlock()
	w.closeStdin()

	deadline := time.Now().Add(timeout)
	var waitErr error
	timer := time.NewTimer(timeout)
	select {
	case waitErr = <-w.waitCh:
		timer.Stop()
	case <-timer.C:
		// Bounded force-stop: kill encoder process but PRESERVE .part + manifest for later recovery.
		w.terminated.Store(true)
		w.killProcess()
		select {
		case <-w.waitCh:
		case <-time.After(250 * time.Millisecond):
		}
		untrackStagingPath(w.partPath)
		return RecordingFileInfo{}, ErrRecordingFinalizeSlow
	}

	if w.terminated.Load() {
		untrackStagingPath(w.partPath)
		return RecordingFileInfo{}, ErrRecordingFinalizeSlow
	}

	frames := w.framesWritten.Load()
	if frames == 0 {
		_ = os.Remove(w.partPath)
		_ = os.Remove(manifestPathFor(w.partPath))
		untrackStagingPath(w.partPath)
		return RecordingFileInfo{}, ErrNoAudioToRecord
	}
	if waitErr != nil {
		// Preserve .part + manifest on disk unless confirmed 0-byte empty (never delete on os.Stat errors).
		if info, serr := os.Stat(w.partPath); serr == nil && info.Size() == 0 {
			_ = os.Remove(w.partPath)
			_ = os.Remove(manifestPathFor(w.partPath))
		}
		untrackStagingPath(w.partPath)
		w.stderrMu.Lock()
		diag := strings.TrimSpace(w.stderrBuf.String())
		w.stderrMu.Unlock()
		if diag != "" {
			return RecordingFileInfo{}, fmt.Errorf("liveaudio: ffmpeg encode failed: %s", diag)
		}
		return RecordingFileInfo{}, fmt.Errorf("liveaudio: ffmpeg encode failed: %w", waitErr)
	}

	defer untrackStagingPath(w.partPath)

	// Fast lossless remux into standard faststart .m4a inside staging dir sharing the same deadline.
	srcToCommit := w.partPath
	remuxPath := w.partPath + ".faststart.tmp"
	if rem := time.Until(deadline); rem > 1500*time.Millisecond && !w.terminated.Load() {
		remuxCtx, cancel := context.WithDeadline(context.Background(), deadline)
		w.killMu.Lock()
		w.remuxCancel = cancel
		w.killMu.Unlock()
		remuxCmd := exec.CommandContext(remuxCtx, w.ffmpegPath,
			"-hide_banner", "-nostdin", "-loglevel", "error", "-y",
			"-i", w.partPath, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", remuxPath,
		)
		remuxErr := remuxCmd.Run()
		remuxOK := remuxErr == nil && !w.terminated.Load() && verifyDecodableAudio(remuxCtx, w.ffmpegPath, remuxPath)
		w.killMu.Lock()
		w.remuxCancel = nil
		w.killMu.Unlock()
		cancel()
		if remuxOK {
			srcToCommit = remuxPath
		} else {
			_ = os.Remove(remuxPath)
		}
	}

	tryCommit := func() bool {
		return !w.terminated.Load() && w.commitState.CompareAndSwap(commitStateIdle, commitStateCommitted)
	}
	var dest string
	var id RecordingIdentity
	var err error
	if explicit != "" {
		dest, id, err = commitExplicitFileWAL(srcToCommit, w.partPath, explicit, tryCommit)
	} else {
		dest, id, err = commitUniqueFileWAL(srcToCommit, w.partPath, w.outputDir, w.stationName, RecordingFormatM4A, w.startedAt, tryCommit)
	}
	if err != nil {
		_ = os.Remove(remuxPath)
		return RecordingFileInfo{}, err
	}
	if srcToCommit != w.partPath {
		_ = os.Remove(w.partPath)
	}
	metaPath := manifestPathFor(w.partPath)
	if explicit != "" && !w.terminated.Load() {
		_ = os.Remove(metaPath)
		metaPath = ""
	}
	w.killMu.Lock()
	w.finalPath = dest
	w.killMu.Unlock()
	return RecordingFileInfo{
		Path:         dest,
		Format:       RecordingFormatM4A,
		DurationMs:   FramesToMs(frames),
		SizeBytes:    id.SizeBytes,
		ManifestPath: metaPath,
		Identity:     id,
	}, nil
}

// ForceTerminateKeepPart immediately kills the FFmpeg encoder and cancels any active remux
// without acquiring writeMu, preserving .part + manifest for recovery even if stdin.Write is blocked.
func (w *ffmpegM4AWriter) ForceTerminateKeepPart() {
	w.terminated.Store(true)
	w.commitState.CompareAndSwap(commitStateIdle, commitStateTerminated)
	w.killProcess()
	w.closeStdin()
	select {
	case <-w.waitCh:
	case <-time.After(250 * time.Millisecond):
	}
	if w.state.Load() != ffmpegWriterFinishing {
		untrackStagingPath(w.partPath)
	}
}

func (w *ffmpegM4AWriter) Abort() {
	w.terminated.Store(true)
	abortedBeforeCommit := w.commitState.CompareAndSwap(commitStateIdle, commitStateTerminated)
	w.state.Store(ffmpegWriterClosed)
	w.killProcess()
	w.closeStdin()
	go func() {
		select {
		case <-w.waitCh:
		case <-time.After(250 * time.Millisecond):
		}
		_ = os.Remove(w.partPath + ".faststart.tmp")
		if abortedBeforeCommit {
			_ = os.Remove(w.partPath)
			_ = os.Remove(manifestPathFor(w.partPath))
		}
		untrackStagingPath(w.partPath)
	}()
}

// OpenRecordingWriter chooses M4A when FFmpeg AAC encoding is available, otherwise falls back to pure-Go WAV.
func OpenRecordingWriter(ctx context.Context, dir, stationName, ffmpegPath string, meta AudioMetadata, now time.Time) (RecordingWriter, error) {
	if encName, ok := DetectFFmpegAACEncoder(ctx, ffmpegPath); ok {
		if w, err := newStagedFFmpegM4AWriter(ffmpegPath, encName, dir, stationName, "", meta, now, nil); err == nil {
			return w, nil
		}
	}
	return newStagedWAVWriter(dir, stationName, "", now)
}

// WriteClipWithWriter streams stereo float32 PCM into an existing writer under a bounded context deadline.
// If ctx expires or is cancelled (e.g. hung encoder or app shutdown), it aborts the writer promptly.
func WriteClipWithWriter(ctx context.Context, w RecordingWriter, samples []float32) (RecordingFileInfo, error) {
	if w == nil || len(samples) < PlaybackChannels {
		if w != nil {
			w.Abort()
		}
		return RecordingFileInfo{}, ErrNoAudioToRecord
	}
	cctx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		cctx, cancel = context.WithTimeout(ctx, defaultClipTimeout)
		defer cancel()
	}

	type clipResult struct {
		info RecordingFileInfo
		err  error
	}
	done := make(chan clipResult, 1)
	go func() {
		const chunkSamples = recorderChunkFrames * PlaybackChannels
		for off := 0; off < len(samples); off += chunkSamples {
			if cctx.Err() != nil {
				done <- clipResult{err: cctx.Err()}
				return
			}
			end := min(len(samples), off+chunkSamples)
			if err := w.WriteStereoFloat32(samples[off:end]); err != nil {
				done <- clipResult{err: err}
				return
			}
		}
		rem := defaultClipTimeout
		if dl, ok := cctx.Deadline(); ok {
			rem = time.Until(dl)
		}
		if rem <= 0 {
			done <- clipResult{err: ErrRecordingFinalizeSlow}
			return
		}
		info, err := w.FinishWithTimeout(rem)
		done <- clipResult{info: info, err: err}
	}()

	select {
	case res := <-done:
		if res.err != nil {
			w.Abort()
		}
		return res.info, res.err
	case <-cctx.Done():
		w.Abort()
		select {
		case <-done:
		case <-time.After(150 * time.Millisecond):
		}
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			return RecordingFileInfo{}, ErrRecordingFinalizeSlow
		}
		return RecordingFileInfo{}, cctx.Err()
	}
}

// WriteClipPCM writes a snapshot of stereo float32 PCM directly to a finalized recording file
// with bounded timeout and cancellation protection covering directory/disk checks, writer open,
// streaming writes, and finalization.
func WriteClipPCM(ctx context.Context, dir, stationName, ffmpegPath string, meta AudioMetadata, samples []float32, now time.Time) (RecordingFileInfo, error) {
	if len(samples) < PlaybackChannels {
		return RecordingFileInfo{}, ErrNoAudioToRecord
	}
	cctx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		cctx, cancel = context.WithTimeout(ctx, defaultClipTimeout)
		defer cancel()
	}

	type openRes struct {
		w   RecordingWriter
		err error
	}
	// Unbuffered handoff ensures a newly opened writer is ALWAYS either received by the caller
	// or immediately aborted if cctx cancelled concurrently (zero leaked writers).
	openCh := make(chan openRes)
	go func() {
		send := func(res openRes) {
			select {
			case openCh <- res:
			case <-cctx.Done():
				if res.w != nil {
					res.w.Abort()
				}
			}
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			send(openRes{err: err})
			return
		}
		if avail, err := media.AvailableDiskSpace(dir); err == nil && avail < DefaultMinFreeDiskBytes {
			send(openRes{err: ErrRecordingDiskFull})
			return
		}
		w, err := OpenRecordingWriter(cctx, dir, stationName, ffmpegPath, meta, now)
		if err == nil && cctx.Err() != nil {
			w.Abort()
			send(openRes{err: cctx.Err()})
			return
		}
		send(openRes{w: w, err: err})
	}()

	var w RecordingWriter
	select {
	case res := <-openCh:
		if res.err != nil {
			return RecordingFileInfo{}, res.err
		}
		w = res.w
	case <-cctx.Done():
		if errors.Is(cctx.Err(), context.DeadlineExceeded) {
			return RecordingFileInfo{}, ErrRecordingFinalizeSlow
		}
		return RecordingFileInfo{}, cctx.Err()
	}
	return WriteClipWithWriter(cctx, w, samples)
}

// verifyDecodableAudio decodes up to 0.5s of audio from path and confirms actual PCM samples exist.
// This rejects empty init-only MP4 files (e.g. 728-byte header stubs) where stream copy exits 0.
func verifyDecodableAudio(ctx context.Context, ffmpegPath, filePath string) bool {
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	vctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(vctx, bin,
		"-hide_banner", "-nostdin", "-loglevel", "error",
		"-i", filePath, "-map", "0:a:0", "-t", "0.5",
		"-ac", "1", "-ar", "8000", "-f", "s16le", "pipe:1",
	).Output()
	return err == nil && len(out) >= 160 // >= 10ms of decodable audio samples
}

type RecoveryReport struct {
	Recovered     []string
	Failed        []string
	ManifestPaths map[string]string
	Identities    map[string]RecordingIdentity
}

// RecoverInterruptedRecordings scans ONLY dir/.radio-desktop-staging/ for:
//  1. Pending-index manifests (*.meta.json with CommittedPath set) whose committed file exists
//     in dir with matching cryptographic identity (size + SHA-256),
//  2. Owned, regular-file *.m4a.part / *.wav.part artifacts with valid app manifests.
//
// Never overwrites or deletes third-party files, symlinks, or active recordings.
func RecoverInterruptedRecordings(ctx context.Context, dir, ffmpegPath, activePartPath string) (RecoveryReport, error) {
	sdir := stagingDirFor(dir)
	entries, err := os.ReadDir(sdir)
	if err != nil {
		if os.IsNotExist(err) {
			return RecoveryReport{}, nil
		}
		return RecoveryReport{}, err
	}
	cleanDir := filepath.Clean(dir)
	report := RecoveryReport{
		ManifestPaths: map[string]string{},
		Identities:    map[string]RecordingIdentity{},
	}
	seenManifests := map[string]bool{}

	// Pass 1: recover committed files whose pending-index WAL manifest was not yet cleared,
	// verifying exact cryptographic identity (size + SHA-256) before claiming ownership.
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".meta.json") {
			continue
		}
		metaPath := filepath.Join(sdir, entry.Name())
		manifest, merr := readStagingManifestFile(metaPath)
		if merr != nil || strings.TrimSpace(manifest.CommittedPath) == "" {
			continue
		}
		partPath := filepath.Join(sdir, manifest.PartName)
		if activePartPath != "" && filepath.Clean(partPath) == filepath.Clean(activePartPath) {
			continue
		}
		if isStagingPathTracked(partPath) {
			continue
		}
		committed := filepath.Clean(manifest.CommittedPath)
		// Require committed target to be a regular file directly inside dir (no symlink or traversal).
		if filepath.Dir(committed) != cleanDir {
			seenManifests[metaPath] = true
			report.Failed = append(report.Failed, metaPath)
			continue
		}
		_, partExistsErr := os.Lstat(partPath)
		partExists := partExistsErr == nil

		expected := RecordingIdentity{SizeBytes: manifest.CommittedSize, SHA256: manifest.CommittedSHA}
		if _, _, verr := VerifyRegularFileIdentity(committed, expected); verr != nil {
			if os.IsNotExist(verr) {
				if partExists {
					// Crash happened between WAL persist and os.Link -> let Pass 2 recover .part cleanly.
					continue
				}
				seenManifests[metaPath] = true
				_ = os.Remove(metaPath)
				continue
			}
			if partExists {
				// Target file does not match our SHA-256 (e.g. third-party file at that path or
				// uncommitted placeholder on FAT fallback): NEVER delete committed; let Pass 2 recover
				// our intact .part under a new unique filename!
				continue
			}
			seenManifests[metaPath] = true
			report.Failed = append(report.Failed, metaPath)
			continue
		}
		seenManifests[metaPath] = true
		// Committed file verified by SHA-256; remove any leftover duplicate staging .part.
		_ = os.Remove(partPath)
		report.Recovered = append(report.Recovered, committed)
		report.ManifestPaths[committed] = metaPath
		report.Identities[committed] = expected
	}

	// Pass 2: recover interrupted .part files.
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".part") {
			continue
		}
		partPath := filepath.Join(sdir, entry.Name())
		if seenManifests[manifestPathFor(partPath)] {
			continue
		}
		if activePartPath != "" && filepath.Clean(partPath) == filepath.Clean(activePartPath) {
			continue
		}
		if isStagingPathTracked(partPath) {
			continue
		}
		// Refuse symlinks and non-regular files.
		linfo, lerr := os.Lstat(partPath)
		if lerr != nil || !linfo.Mode().IsRegular() {
			continue
		}
		// Require a verified Radio Desktop manifest before touching any file.
		manifest, merr := readStagingManifest(partPath)
		if merr != nil {
			continue
		}
		createdAt, terr := time.Parse(time.RFC3339, manifest.CreatedAt)
		if terr != nil {
			createdAt = linfo.ModTime()
		}
		station := orStr(strings.TrimSpace(manifest.StationName), "Radio")

		switch manifest.Format {
		case RecordingFormatWAV:
			if linfo.Size() <= wavHeaderBytes {
				report.Failed = append(report.Failed, partPath)
				continue
			}
			dest, id, rerr := recoverWAVPart(partPath, dir, station, createdAt)
			if rerr != nil {
				report.Failed = append(report.Failed, partPath)
				continue
			}
			report.Recovered = append(report.Recovered, dest)
			report.ManifestPaths[dest] = manifestPathFor(partPath)
			report.Identities[dest] = id
		case RecordingFormatM4A:
			dest, id, rerr := recoverM4APart(ctx, ffmpegPath, partPath, dir, station, createdAt)
			if rerr != nil {
				// Preserve original .part + manifest on ANY failure so user audio is never destroyed.
				report.Failed = append(report.Failed, partPath)
				continue
			}
			report.Recovered = append(report.Recovered, dest)
			report.ManifestPaths[dest] = manifestPathFor(partPath)
			report.Identities[dest] = id
		}
	}
	return report, nil
}

func recoverWAVPart(partPath, outputDir, stationName string, createdAt time.Time) (string, RecordingIdentity, error) {
	f, err := os.OpenFile(partPath, os.O_RDWR, 0o644)
	if err != nil {
		return "", RecordingIdentity{}, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= wavHeaderBytes {
		_ = f.Close()
		return "", RecordingIdentity{}, errors.New("invalid wav staging file")
	}
	var existingHdr [wavHeaderBytes]byte
	if _, err := io.ReadFull(f, existingHdr[:]); err != nil || !isValidOurWAVHeader(existingHdr[:]) {
		_ = f.Close()
		return "", RecordingIdentity{}, errors.New("unrecognized wav header; preserving file untouched")
	}
	rawData := info.Size() - wavHeaderBytes
	aligned := rawData - (rawData % (PlaybackChannels * 2))
	if aligned <= 0 {
		_ = f.Close()
		return "", RecordingIdentity{}, errors.New("wav contains no audio frames")
	}
	if aligned != rawData {
		if err := f.Truncate(wavHeaderBytes + aligned); err != nil {
			_ = f.Close()
			return "", RecordingIdentity{}, err
		}
	}
	var hdr [wavHeaderBytes]byte
	fillWAVHeader(hdr[:], uint32(min(int64(math.MaxUint32-36), aligned)))
	if _, err := f.WriteAt(hdr[:], 0); err != nil {
		_ = f.Close()
		return "", RecordingIdentity{}, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", RecordingIdentity{}, err
	}
	if err := f.Close(); err != nil {
		return "", RecordingIdentity{}, err
	}
	return commitUniqueFileWAL(partPath, partPath, outputDir, stationName, RecordingFormatWAV, createdAt, nil)
}

func recoverM4APart(ctx context.Context, ffmpegPath, partPath, outputDir, stationName string, createdAt time.Time) (string, RecordingIdentity, error) {
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return "", RecordingIdentity{}, err
	}
	if avail, err := media.AvailableDiskSpace(outputDir); err == nil && avail < DefaultMinFreeDiskBytes {
		return "", RecordingIdentity{}, ErrRecordingDiskFull
	}
	tmpOut := partPath + ".recover.tmp"
	_ = os.Remove(tmpOut)
	rctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(rctx, bin,
		"-hide_banner", "-nostdin", "-loglevel", "error", "-err_detect", "ignore_err", "-y",
		"-i", partPath, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", tmpOut,
	)
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmpOut)
		return "", RecordingIdentity{}, err
	}
	if !verifyDecodableAudio(ctx, bin, tmpOut) {
		_ = os.Remove(tmpOut)
		return "", RecordingIdentity{}, errors.New("recovered m4a contains no decodable audio frames")
	}
	dest, id, err := commitUniqueFileWAL(tmpOut, partPath, outputDir, stationName, RecordingFormatM4A, createdAt, nil)
	if err != nil {
		_ = os.Remove(tmpOut)
		return "", RecordingIdentity{}, err
	}
	// Remove original .part only AFTER WAL manifest and committed file are both durably on disk.
	_ = os.Remove(partPath)
	return dest, id, nil
}

// --- Continuous LiveRecorder with independent consumer goroutine & aggregated frame-bounded queue ---

type RecorderProgress struct {
	DurationMs int64
	Bytes      int64
	Format     string
	HadGap     bool
	Warning    string
}

type RecorderResult struct {
	File    RecordingFileInfo
	HadGap  bool
	Warning string
	Err     error
}

type LiveRecorderConfig struct {
	Writer          RecordingWriter
	OutputDir       string
	MaxDuration     time.Duration
	MinFreeBytes    uint64
	ReconnectGrace  time.Duration
	FinalizeTimeout time.Duration
	DiskSpaceFunc   func(dir string) (uint64, error)
	OnProgress      func(RecorderProgress)
	OnFinish        func(RecorderResult)
	InitialRing     *SharedRing
	StartFrame      int64
	SnapshotEnd     int64
	PreRollSnapshot []float32
	InitialHadGap   bool
}

type LiveRecorder struct {
	cfg     LiveRecorderConfig
	mu      sync.Mutex
	curRing *SharedRing
	ringCh  chan *SharedRing

	stopOnce     sync.Once
	stopCh       chan struct{}
	doneCh       chan struct{}
	stopDeadline atomic.Int64 // UnixNano; 0 uses FinalizeTimeout

	hadGap  bool
	warning string
	result  RecorderResult
}

func StartLiveRecorder(cfg LiveRecorderConfig) (*LiveRecorder, error) {
	if cfg.Writer == nil || cfg.InitialRing == nil {
		return nil, errors.New("liveaudio: recorder requires writer and initial ring")
	}
	if cfg.MaxDuration <= 0 {
		cfg.MaxDuration = DefaultMaxRecordingDur
	}
	if cfg.MinFreeBytes == 0 {
		cfg.MinFreeBytes = DefaultMinFreeDiskBytes
	}
	if cfg.ReconnectGrace <= 0 {
		cfg.ReconnectGrace = DefaultReconnectGrace
	}
	if cfg.FinalizeTimeout <= 0 {
		cfg.FinalizeTimeout = defaultFinalizeTimeout
	}
	if cfg.DiskSpaceFunc == nil {
		cfg.DiskSpaceFunc = media.AvailableDiskSpace
	}
	if cfg.OutputDir != "" {
		if avail, err := cfg.DiskSpaceFunc(cfg.OutputDir); err == nil && avail < cfg.MinFreeBytes {
			cfg.Writer.Abort()
			return nil, ErrRecordingDiskFull
		}
	}
	preRoll := cfg.PreRollSnapshot
	cfg.PreRollSnapshot = nil // do not retain large snapshot slice on struct after handoff
	initRing := cfg.InitialRing
	cfg.InitialRing = nil

	rec := &LiveRecorder{
		cfg:     cfg,
		curRing: initRing,
		ringCh:  make(chan *SharedRing, 4),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
		hadGap:  cfg.InitialHadGap,
	}
	go rec.run(initRing, preRoll)
	return rec, nil
}

// AttachRing swaps in a newly reconnected SharedRing while recording continues (idempotent for same ring).
func (r *LiveRecorder) AttachRing(next *SharedRing) {
	if next == nil {
		return
	}
	r.mu.Lock()
	if r.curRing == next {
		r.mu.Unlock()
		return
	}
	r.curRing = next
	r.mu.Unlock()
	select {
	case r.ringCh <- next:
	default:
		select {
		case <-r.ringCh:
		default:
		}
		select {
		case r.ringCh <- next:
		default:
		}
	}
}

// RequestStop triggers graceful stop without blocking (idempotent).
func (r *LiveRecorder) RequestStop() {
	r.stopOnce.Do(func() { close(r.stopCh) })
}

// RequestStopWithDeadline triggers stop and bounds both writer draining and finalization
// to a single shared deadline, force-terminating and preserving .part on expiry.
func (r *LiveRecorder) RequestStopWithDeadline(deadline time.Time) {
	if !deadline.IsZero() {
		ns := deadline.UnixNano()
		for {
			cur := r.stopDeadline.Load()
			if cur != 0 && cur <= ns {
				break
			}
			if r.stopDeadline.CompareAndSwap(cur, ns) {
				break
			}
		}
	}
	r.RequestStop()
}

// ForceTerminateKeepPart requests stop and immediately kills any stuck encoder preserving .part.
func (r *LiveRecorder) ForceTerminateKeepPart() {
	r.RequestStop()
	r.cfg.Writer.ForceTerminateKeepPart()
}

// Stop requests a graceful finish, waits until finalized, and returns the result.
func (r *LiveRecorder) Stop() RecorderResult {
	r.RequestStop()
	<-r.doneCh
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result
}

func (r *LiveRecorder) Done() <-chan struct{} { return r.doneCh }

func (r *LiveRecorder) Result() RecorderResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result
}

func (r *LiveRecorder) run(initRing *SharedRing, preRoll []float32) {
	defer close(r.doneCh)
	maxFrames := int64(r.cfg.MaxDuration.Seconds() * float64(PlaybackRate))

	queue := make(chan []float32, recorderQueueCap)
	writerErrCh := make(chan error, 1)
	writerFailed := make(chan struct{})
	var writerFailOnce sync.Once

	var queuedFrames int64
	var preRollToWrite []float32
	var stopWarning string

	if len(preRoll) > 0 {
		preFrames := int64(len(preRoll) / PlaybackChannels)
		if maxFrames > 0 && preFrames > maxFrames {
			preFrames = maxFrames
			stopWarning = ErrRecordingMaxDuration.Error()
		}
		preRollToWrite = preRoll[:int(preFrames)*PlaybackChannels]
		queuedFrames += preFrames
	}
	preRoll = nil

	// Writer goroutine drains preRoll directly first, then aggregated live chunks.
	// On FIRST write error, immediately closes writerFailed so reader loop stops collecting.
	go func() {
		var firstErr error
		reportErr := func(err error) {
			if err != nil && firstErr == nil {
				firstErr = err
				writerErrCh <- err
				writerFailOnce.Do(func() { close(writerFailed) })
			}
		}
		const step = recorderChunkFrames * PlaybackChannels
		for off := 0; off < len(preRollToWrite) && firstErr == nil; off += step {
			end := min(len(preRollToWrite), off+step)
			reportErr(r.cfg.Writer.WriteStereoFloat32(preRollToWrite[off:end]))
		}
		preRollToWrite = nil // release pre-roll snapshot memory immediately after draining

		for chunk := range queue {
			if firstErr == nil {
				reportErr(r.cfg.Writer.WriteStereoFloat32(chunk))
			}
		}
		if firstErr == nil {
			writerErrCh <- nil
		}
	}()

	lastDiskCheck := time.Now()
	lastProgress := time.Time{}

	emitProgress := func(force bool) {
		if r.cfg.OnProgress == nil {
			return
		}
		if !force && time.Since(lastProgress) < 500*time.Millisecond {
			return
		}
		lastProgress = time.Now()
		r.mu.Lock()
		gap, warn := r.hadGap, r.warning
		r.mu.Unlock()
		// Report actual frames confirmed written by the writer (never fake-advancing on write failure).
		writtenFrames := r.cfg.Writer.FramesWritten()
		r.cfg.OnProgress(RecorderProgress{
			DurationMs: FramesToMs(writtenFrames),
			Bytes:      r.cfg.Writer.BytesWritten(),
			Format:     r.cfg.Writer.Format(),
			HadGap:     gap,
			Warning:    warn,
		})
	}

	// Accumulate small ReadFrames chunks (~21ms from FFmpeg) into full 100ms chunks so the
	// bounded 120-slot queue reliably holds ~12 seconds of live audio regardless of ingest packet size.
	const targetChunkSamples = recorderChunkFrames * PlaybackChannels
	pending := make([]float32, 0, targetChunkSamples)

	flushChunk := func(samples []float32) bool {
		if len(samples) == 0 {
			return true
		}
		select {
		case <-writerFailed:
			stopWarning = ErrRecordingWriteFailed.Error()
			return false
		default:
		}
		frames := int64(len(samples) / PlaybackChannels)
		if maxFrames > 0 && queuedFrames+frames > maxFrames {
			allowed := max(int64(0), maxFrames-queuedFrames)
			if allowed > 0 {
				samples = samples[:int(allowed)*PlaybackChannels]
				frames = allowed
			} else {
				stopWarning = ErrRecordingMaxDuration.Error()
				return false
			}
		}
		cp := make([]float32, len(samples))
		copy(cp, samples)
		select {
		case <-writerFailed:
			stopWarning = ErrRecordingWriteFailed.Error()
			return false
		case queue <- cp:
			queuedFrames += frames
			if maxFrames > 0 && queuedFrames >= maxFrames {
				stopWarning = ErrRecordingMaxDuration.Error()
				return false
			}
			return true
		default:
			// Bounded 12s queue full: finalize cleanly and warn instead of silently dropping frames.
			stopWarning = ErrRecordingOverflow.Error()
			return false
		}
	}

	enqueueSamples := func(samples []float32) bool {
		for len(samples) > 0 {
			need := targetChunkSamples - len(pending)
			take := min(need, len(samples))
			pending = append(pending, samples[:take]...)
			samples = samples[take:]
			if len(pending) >= targetChunkSamples {
				if !flushChunk(pending) {
					pending = pending[:0]
					return false
				}
				pending = pending[:0]
			}
		}
		return true
	}

	if queuedFrames > 0 {
		emitProgress(true)
		if maxFrames > 0 && queuedFrames >= maxFrames {
			goto finalize
		}
	}

	{
		curRing := initRing
		initRing = nil
		cursor := r.cfg.SnapshotEnd
		if cursor == 0 && queuedFrames == 0 {
			cursor = r.cfg.StartFrame
		}
		buf := make([]float32, targetChunkSamples)
		stopping := false
		var stopEndFrame int64
		lastAudioAt := time.Now()

		for {
			select {
			case <-writerFailed:
				stopWarning = ErrRecordingWriteFailed.Error()
				goto finalize
			default:
			}
			if !stopping {
				select {
				case <-r.stopCh:
					stopping = true
					stopEndFrame = curRing.WrittenFrames()
				default:
				}
			}
			if stopping && cursor >= stopEndFrame {
				break
			}
			if !stopping && time.Since(lastAudioAt) >= r.cfg.ReconnectGrace {
				// Independent silence/stall guard (covers stalled connections even while playback is paused).
				stopWarning = ErrRecordingDisconnected.Error()
				break
			}
			if r.cfg.OutputDir != "" && time.Since(lastDiskCheck) >= recorderDiskCheckInterval {
				lastDiskCheck = time.Now()
				if avail, err := r.cfg.DiskSpaceFunc(r.cfg.OutputDir); err == nil && avail < r.cfg.MinFreeBytes {
					stopWarning = ErrRecordingDiskFull.Error()
					break
				}
			}

			readMax := recorderChunkFrames
			if stopping {
				rem := stopEndFrame - cursor
				if rem <= 0 {
					break
				}
				readMax = int(min(int64(readMax), rem))
			}
			wait := 50 * time.Millisecond
			if stopping {
				wait = 0
			}
			res := curRing.ReadFrames(cursor, buf, readMax, wait)
			switch res.Status {
			case ReadData:
				lastAudioAt = time.Now()
				if !enqueueSamples(buf[:res.Frames*PlaybackChannels]) {
					goto finalize
				}
				cursor += int64(res.Frames)
				emitProgress(false)
			case ReadOverflow:
				stopWarning = ErrRecordingOverflow.Error()
				goto finalize
			case ReadTimeout:
				if stopping {
					goto finalize
				}
				// Check if a newer ring was already attached while waiting.
				select {
				case nextRing := <-r.ringCh:
					if nextRing != nil && nextRing != curRing {
						curRing = nextRing
						cursor = nextRing.OldestFrame()
						r.mu.Lock()
						r.hadGap = true
						r.mu.Unlock()
						emitProgress(true)
					}
				default:
				}
				emitProgress(false)
			case ReadEOF, ReadCancelled:
				if stopping {
					goto finalize
				}
				remGrace := r.cfg.ReconnectGrace - time.Since(lastAudioAt)
				if remGrace <= 0 {
					stopWarning = ErrRecordingDisconnected.Error()
					goto finalize
				}
				timer := time.NewTimer(remGrace)
				reconnected := false
				select {
				case nextRing := <-r.ringCh:
					timer.Stop()
					if nextRing != nil && nextRing != curRing {
						curRing = nextRing
						cursor = nextRing.OldestFrame()
						r.mu.Lock()
						r.hadGap = true
						r.mu.Unlock()
						reconnected = true
						emitProgress(true)
					}
				case <-writerFailed:
					timer.Stop()
					stopWarning = ErrRecordingWriteFailed.Error()
					goto finalize
				case <-r.stopCh:
					timer.Stop()
					goto finalize
				case <-timer.C:
					stopWarning = ErrRecordingDisconnected.Error()
					goto finalize
				}
				if !reconnected {
					stopWarning = ErrRecordingDisconnected.Error()
					goto finalize
				}
			}
		}
	}

finalize:
	if len(pending) > 0 {
		_ = flushChunk(pending)
		pending = nil
	}
	close(queue)

	deadline := time.Now().Add(r.cfg.FinalizeTimeout)
	if dl := r.stopDeadline.Load(); dl > 0 {
		if d := time.Unix(0, dl); d.Before(deadline) {
			deadline = d
		}
	}

	var writeErr error
	timedOutWaitingWriter := false
	waitDur := time.Until(deadline)
	if waitDur <= 0 {
		timedOutWaitingWriter = true
	} else {
		wt := time.NewTimer(waitDur)
		select {
		case writeErr = <-writerErrCh:
			wt.Stop()
		case <-wt.C:
			timedOutWaitingWriter = true
		}
	}

	var fileInfo RecordingFileInfo
	var finErr error
	if timedOutWaitingWriter {
		r.cfg.Writer.ForceTerminateKeepPart()
		select {
		case <-writerErrCh:
		case <-time.After(300 * time.Millisecond):
		}
		finErr = ErrRecordingFinalizeSlow
	} else {
		written := r.cfg.Writer.FramesWritten()
		if writeErr != nil && written == 0 {
			r.cfg.Writer.Abort()
			finErr = writeErr
		} else {
			rem := time.Until(deadline)
			if rem <= 0 {
				r.cfg.Writer.ForceTerminateKeepPart()
				finErr = ErrRecordingFinalizeSlow
			} else {
				fileInfo, finErr = r.cfg.Writer.FinishWithTimeout(rem)
				if finErr == nil && writeErr != nil {
					if stopWarning == "" {
						stopWarning = ErrRecordingWriteFailed.Error()
					}
				} else if finErr != nil && writeErr != nil && !errors.Is(finErr, ErrRecordingFinalizeSlow) {
					finErr = writeErr
				}
			}
		}
	}
	r.mu.Lock()
	if stopWarning != "" {
		r.warning = stopWarning
	}
	res := RecorderResult{
		File:    fileInfo,
		HadGap:  r.hadGap,
		Warning: r.warning,
		Err:     finErr,
	}
	r.result = res
	r.mu.Unlock()
	if r.cfg.OnFinish != nil {
		r.cfg.OnFinish(res)
	}
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
