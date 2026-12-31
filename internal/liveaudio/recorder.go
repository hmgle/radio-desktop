package liveaudio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"radio-desktop/internal/media"
)

const (
	RecordingFormatM4A        = "m4a"
	RecordingFormatWAV        = "wav"
	DefaultMaxRecordingDur    = 4 * time.Hour
	DefaultMinFreeDiskBytes   = 512 << 20 // 512 MiB
	DefaultReconnectGrace     = 30 * time.Second
	DefaultClipSecs           = 30
	wavHeaderBytes            = 44
	wavHeaderFlushInterval    = 2 * time.Second
	recorderDiskCheckInterval = 5 * time.Second
	recorderChunkFrames       = 4800 // 100ms at 48 kHz
	recorderQueueCap          = 64   // ~6.4s buffered queue so slow disk never backpressures playback
	m4aFragDurationMicros     = "2000000"
)

var (
	ErrNoAudioToRecord       = errors.New("radio:recordingNoAudio")
	ErrRecordingDiskFull     = errors.New("radio:recordingDiskFull")
	ErrRecordingMaxDuration  = errors.New("radio:recordingMaxDuration")
	ErrRecordingOverflow     = errors.New("radio:recordingOverflow")
	ErrRecordingDisconnected = errors.New("radio:recordingDisconnected")
)

// HasFFmpegAACEncoder checks whether ffmpegPath is executable and exposes aac/libfdk_aac.
func HasFFmpegAACEncoder(ctx context.Context, ffmpegPath string) bool {
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "-hide_banner", "-encoders").Output()
	if err != nil {
		return false
	}
	for _, line := range bytes.Split(out, []byte{'\n'}) {
		fields := bytes.Fields(line)
		if len(fields) >= 2 && (bytes.Equal(fields[1], []byte("aac")) || bytes.Equal(fields[1], []byte("libfdk_aac"))) {
			return true
		}
	}
	return false
}

// SanitizeRecordingName cleans a station name for safe cross-platform filenames.
func SanitizeRecordingName(name string) string {
	var b strings.Builder
	lastSpace := false
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte('_')
				lastSpace = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte('_')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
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

// BuildRecordingPath builds a collision-free output path in dir like:
// 2026-12-31_203015_Station-Name.m4a (appending _2, _3 on collision).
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
	for i := 1; i < 1000; i++ {
		name := base + "." + ext
		if i > 1 {
			name = fmt.Sprintf("%s_%d.%s", base, i, ext)
		}
		candidate := filepath.Join(dir, name)
		part := candidate + ".part"
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			if _, perr := os.Stat(part); os.IsNotExist(perr) {
				return candidate, nil
			}
		}
	}
	return "", errors.New("liveaudio: unable to allocate unique recording filename")
}

// AudioMetadata holds optional tags written to M4A containers.
type AudioMetadata struct {
	Title       string
	StationName string
	Comment     string
}

// RecordingWriter streams stereo 48kHz float32 PCM into a .part file and atomically commits on Close.
type RecordingWriter interface {
	Format() string
	PartPath() string
	FinalPath() string
	WriteStereoFloat32(samples []float32) error
	FramesWritten() int64
	BytesWritten() int64
	Finish() (RecordingFileInfo, error)
	Abort()
}

type RecordingFileInfo struct {
	Path       string
	Format     string
	DurationMs int64
	SizeBytes  int64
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

// --- Pure Go WAV Writer (crash-safe via periodic header updates) ---

type wavWriter struct {
	finalPath     string
	partPath      string
	file          *os.File
	framesWritten int64
	dataBytes     int64
	lastFlush     time.Time
	pcmBuf        []byte
	closed        bool
}

func NewWAVWriter(finalPath string) (RecordingWriter, error) {
	partPath := finalPath + ".part"
	f, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	var hdr [wavHeaderBytes]byte
	fillWAVHeader(hdr[:], 0)
	if _, err := f.Write(hdr[:]); err != nil {
		_ = f.Close()
		_ = os.Remove(partPath)
		return nil, err
	}
	return &wavWriter{finalPath: finalPath, partPath: partPath, file: f, lastFlush: time.Now()}, nil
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

func (w *wavWriter) Format() string       { return RecordingFormatWAV }
func (w *wavWriter) PartPath() string     { return w.partPath }
func (w *wavWriter) FinalPath() string    { return w.finalPath }
func (w *wavWriter) FramesWritten() int64 { return w.framesWritten }
func (w *wavWriter) BytesWritten() int64  { return wavHeaderBytes + w.dataBytes }

func (w *wavWriter) WriteStereoFloat32(samples []float32) error {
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
		w.dataBytes += int64(n)
		w.framesWritten += int64(n / (PlaybackChannels * 2))
	}
	if err != nil {
		return err
	}
	if time.Since(w.lastFlush) >= wavHeaderFlushInterval {
		_ = w.updateHeader()
		w.lastFlush = time.Now()
	}
	return nil
}

func (w *wavWriter) updateHeader() error {
	var hdr [wavHeaderBytes]byte
	clamped := uint32(min(int64(math.MaxUint32-36), w.dataBytes))
	fillWAVHeader(hdr[:], clamped)
	if _, err := w.file.WriteAt(hdr[:], 0); err != nil {
		return err
	}
	return nil
}

func (w *wavWriter) Finish() (RecordingFileInfo, error) {
	if w.closed {
		return RecordingFileInfo{}, errors.New("liveaudio: wav writer already closed")
	}
	w.closed = true
	if w.framesWritten == 0 {
		_ = w.file.Close()
		_ = os.Remove(w.partPath)
		return RecordingFileInfo{}, ErrNoAudioToRecord
	}
	if err := w.updateHeader(); err != nil {
		_ = w.file.Close()
		return RecordingFileInfo{}, err
	}
	if err := w.file.Sync(); err != nil {
		_ = w.file.Close()
		return RecordingFileInfo{}, err
	}
	if err := w.file.Close(); err != nil {
		return RecordingFileInfo{}, err
	}
	if err := os.Rename(w.partPath, w.finalPath); err != nil {
		return RecordingFileInfo{}, err
	}
	info, err := os.Stat(w.finalPath)
	if err != nil {
		return RecordingFileInfo{}, err
	}
	return RecordingFileInfo{
		Path:       w.finalPath,
		Format:     RecordingFormatWAV,
		DurationMs: FramesToMs(w.framesWritten),
		SizeBytes:  info.Size(),
	}, nil
}

func (w *wavWriter) Abort() {
	if w.closed {
		return
	}
	w.closed = true
	_ = w.file.Close()
	_ = os.Remove(w.partPath)
}

// --- FFmpeg M4A (AAC-LC 128 kbps) Writer with 2s fragmented MP4 crash safety ---

type ffmpegM4AWriter struct {
	ffmpegPath    string
	finalPath     string
	partPath      string
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	stderrBuf     bytes.Buffer
	stderrMu      sync.Mutex
	stderrDone    chan struct{}
	framesWritten int64
	pcmBuf        []byte
	closed        bool
}

func NewFFmpegM4AWriter(ffmpegPath, finalPath string, meta AudioMetadata, configureCmd func(*exec.Cmd)) (RecordingWriter, error) {
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	partPath := finalPath + ".part"
	args := []string{
		"-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-f", "s16le", "-ar", fmt.Sprintf("%d", PlaybackRate), "-ac", fmt.Sprintf("%d", PlaybackChannels),
		"-i", "pipe:0",
		"-c:a", "aac", "-b:a", "128k",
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
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("liveaudio: start ffmpeg encoder: %w", err)
	}
	w := &ffmpegM4AWriter{
		ffmpegPath: bin,
		finalPath:  finalPath,
		partPath:   partPath,
		cmd:        cmd,
		stdin:      stdin,
		stderrDone: make(chan struct{}),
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
	return w, nil
}

func (w *ffmpegM4AWriter) Format() string       { return RecordingFormatM4A }
func (w *ffmpegM4AWriter) PartPath() string     { return w.partPath }
func (w *ffmpegM4AWriter) FinalPath() string    { return w.finalPath }
func (w *ffmpegM4AWriter) FramesWritten() int64 { return w.framesWritten }
func (w *ffmpegM4AWriter) BytesWritten() int64 {
	if info, err := os.Stat(w.partPath); err == nil {
		return info.Size()
	}
	return 0
}

func (w *ffmpegM4AWriter) WriteStereoFloat32(samples []float32) error {
	if w.closed || len(samples) == 0 {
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
	w.framesWritten += frames
	return nil
}

func (w *ffmpegM4AWriter) Finish() (RecordingFileInfo, error) {
	if w.closed {
		return RecordingFileInfo{}, errors.New("liveaudio: ffmpeg writer already closed")
	}
	w.closed = true
	_ = w.stdin.Close()
	waitErr := w.cmd.Wait()
	<-w.stderrDone
	if w.framesWritten == 0 {
		_ = os.Remove(w.partPath)
		return RecordingFileInfo{}, ErrNoAudioToRecord
	}
	if waitErr != nil {
		w.stderrMu.Lock()
		diag := strings.TrimSpace(w.stderrBuf.String())
		w.stderrMu.Unlock()
		// Keep .part on disk if it already contains recoverable fragments.
		if info, serr := os.Stat(w.partPath); serr != nil || info.Size() == 0 {
			_ = os.Remove(w.partPath)
		}
		if diag != "" {
			return RecordingFileInfo{}, fmt.Errorf("liveaudio: ffmpeg encode failed: %s", diag)
		}
		return RecordingFileInfo{}, fmt.Errorf("liveaudio: ffmpeg encode failed: %w", waitErr)
	}

	// Fast lossless remux from fragmented .part into standard faststart .m4a for best WebView/player seek support.
	remuxPath := w.finalPath + ".remux.tmp"
	remuxCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	remuxCmd := exec.CommandContext(remuxCtx, w.ffmpegPath,
		"-hide_banner", "-nostdin", "-loglevel", "error", "-y",
		"-i", w.partPath, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", remuxPath,
	)
	remuxErr := remuxCmd.Run()
	cancel()
	if remuxErr == nil {
		if info, serr := os.Stat(remuxPath); serr == nil && info.Size() > 0 {
			if err := os.Rename(remuxPath, w.finalPath); err == nil {
				_ = os.Remove(w.partPath)
				return RecordingFileInfo{
					Path:       w.finalPath,
					Format:     RecordingFormatM4A,
					DurationMs: FramesToMs(w.framesWritten),
					SizeBytes:  info.Size(),
				}, nil
			}
		}
	}
	_ = os.Remove(remuxPath)
	// Fallback: fragmented MP4 itself is valid and playable.
	if err := os.Rename(w.partPath, w.finalPath); err != nil {
		return RecordingFileInfo{}, err
	}
	info, err := os.Stat(w.finalPath)
	if err != nil {
		return RecordingFileInfo{}, err
	}
	return RecordingFileInfo{
		Path:       w.finalPath,
		Format:     RecordingFormatM4A,
		DurationMs: FramesToMs(w.framesWritten),
		SizeBytes:  info.Size(),
	}, nil
}

func (w *ffmpegM4AWriter) Abort() {
	if w.closed {
		return
	}
	w.closed = true
	_ = w.stdin.Close()
	if w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
	}
	_ = w.cmd.Wait()
	<-w.stderrDone
	_ = os.Remove(w.partPath)
}

// OpenRecordingWriter chooses M4A when FFmpeg AAC encoding is available, otherwise falls back to pure-Go WAV.
func OpenRecordingWriter(ctx context.Context, dir, stationName, ffmpegPath string, meta AudioMetadata, now time.Time) (RecordingWriter, error) {
	if HasFFmpegAACEncoder(ctx, ffmpegPath) {
		finalPath, err := BuildRecordingPath(dir, stationName, RecordingFormatM4A, now)
		if err != nil {
			return nil, err
		}
		if w, err := NewFFmpegM4AWriter(ffmpegPath, finalPath, meta, nil); err == nil {
			return w, nil
		}
	}
	finalPath, err := BuildRecordingPath(dir, stationName, RecordingFormatWAV, now)
	if err != nil {
		return nil, err
	}
	return NewWAVWriter(finalPath)
}

// WriteClipPCM writes a snapshot of stereo float32 PCM directly to a finalized recording file.
func WriteClipPCM(ctx context.Context, dir, stationName, ffmpegPath string, meta AudioMetadata, samples []float32, now time.Time) (RecordingFileInfo, error) {
	if len(samples) < PlaybackChannels {
		return RecordingFileInfo{}, ErrNoAudioToRecord
	}
	if avail, err := media.AvailableDiskSpace(dir); err == nil && avail < DefaultMinFreeDiskBytes {
		return RecordingFileInfo{}, ErrRecordingDiskFull
	}
	w, err := OpenRecordingWriter(ctx, dir, stationName, ffmpegPath, meta, now)
	if err != nil {
		return RecordingFileInfo{}, err
	}
	const chunkSamples = recorderChunkFrames * PlaybackChannels
	for off := 0; off < len(samples); off += chunkSamples {
		end := min(len(samples), off+chunkSamples)
		if err := w.WriteStereoFloat32(samples[off:end]); err != nil {
			w.Abort()
			return RecordingFileInfo{}, err
		}
	}
	return w.Finish()
}

// RecoverInterruptedRecordings scans dir for leftover *.m4a.part and *.wav.part files
// (skipping activePartPath if non-empty), repairs playable audio into final files, and returns recovered paths.
func RecoverInterruptedRecordings(ctx context.Context, dir, ffmpegPath, activePartPath string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var recovered []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".part") {
			continue
		}
		partPath := filepath.Join(dir, entry.Name())
		if activePartPath != "" && filepath.Clean(partPath) == filepath.Clean(activePartPath) {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Size() <= 0 {
			_ = os.Remove(partPath)
			continue
		}
		baseFinal := strings.TrimSuffix(partPath, ".part")
		lower := strings.ToLower(baseFinal)
		switch {
		case strings.HasSuffix(lower, ".wav"):
			if info.Size() <= wavHeaderBytes {
				_ = os.Remove(partPath)
				continue
			}
			if okPath := recoverWAVPart(partPath, baseFinal); okPath != "" {
				recovered = append(recovered, okPath)
			}
		case strings.HasSuffix(lower, ".m4a"):
			if okPath := recoverM4APart(ctx, ffmpegPath, partPath, baseFinal); okPath != "" {
				recovered = append(recovered, okPath)
			}
		}
	}
	return recovered, nil
}

func uniqueRecoveryTarget(desired string) string {
	if _, err := os.Stat(desired); os.IsNotExist(err) {
		return desired
	}
	ext := filepath.Ext(desired)
	stem := strings.TrimSuffix(desired, ext)
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s_recovered_%d%s", stem, i, ext)
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return fmt.Sprintf("%s_recovered_%d%s", stem, time.Now().UnixNano(), ext)
}

func recoverWAVPart(partPath, desiredFinal string) string {
	f, err := os.OpenFile(partPath, os.O_RDWR, 0o644)
	if err != nil {
		return ""
	}
	info, err := f.Stat()
	if err != nil || info.Size() <= wavHeaderBytes {
		_ = f.Close()
		_ = os.Remove(partPath)
		return ""
	}
	rawData := info.Size() - wavHeaderBytes
	aligned := rawData - (rawData % (PlaybackChannels * 2))
	if aligned <= 0 {
		_ = f.Close()
		_ = os.Remove(partPath)
		return ""
	}
	if aligned != rawData {
		_ = f.Truncate(wavHeaderBytes + aligned)
	}
	var hdr [wavHeaderBytes]byte
	fillWAVHeader(hdr[:], uint32(min(int64(math.MaxUint32-36), aligned)))
	if _, err := f.WriteAt(hdr[:], 0); err != nil {
		_ = f.Close()
		return ""
	}
	_ = f.Sync()
	_ = f.Close()
	target := uniqueRecoveryTarget(desiredFinal)
	if err := os.Rename(partPath, target); err != nil {
		return ""
	}
	return target
}

func recoverM4APart(ctx context.Context, ffmpegPath, partPath, desiredFinal string) string {
	bin := strings.TrimSpace(ffmpegPath)
	if bin == "" {
		bin = "ffmpeg"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return ""
	}
	target := uniqueRecoveryTarget(desiredFinal)
	tmpOut := target + ".recover.tmp"
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(rctx, bin,
		"-hide_banner", "-nostdin", "-loglevel", "error", "-err_detect", "ignore_err", "-y",
		"-i", partPath, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", tmpOut,
	)
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmpOut)
		// If completely unplayable (no complete moof fragment), remove empty/corrupt stub.
		_ = os.Remove(partPath)
		return ""
	}
	info, err := os.Stat(tmpOut)
	if err != nil || info.Size() <= 0 {
		_ = os.Remove(tmpOut)
		_ = os.Remove(partPath)
		return ""
	}
	if err := os.Rename(tmpOut, target); err != nil {
		_ = os.Remove(tmpOut)
		return ""
	}
	_ = os.Remove(partPath)
	return target
}

// --- Continuous LiveRecorder with independent consumer goroutine & bounded queue ---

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
	DiskSpaceFunc   func(dir string) (uint64, error)
	OnProgress      func(RecorderProgress)
	OnFinish        func(RecorderResult)
	InitialRing     *SharedRing
	StartFrame      int64
	SnapshotEnd     int64
	PreRollSnapshot []float32
}

type LiveRecorder struct {
	cfg    LiveRecorderConfig
	mu     sync.Mutex
	ring   *SharedRing
	ringCh chan *SharedRing

	stopOnce sync.Once
	stopCh   chan struct{}
	doneCh   chan struct{}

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
	if cfg.DiskSpaceFunc == nil {
		cfg.DiskSpaceFunc = media.AvailableDiskSpace
	}
	if cfg.OutputDir != "" {
		if avail, err := cfg.DiskSpaceFunc(cfg.OutputDir); err == nil && avail < cfg.MinFreeBytes {
			cfg.Writer.Abort()
			return nil, ErrRecordingDiskFull
		}
	}
	rec := &LiveRecorder{
		cfg:    cfg,
		ring:   cfg.InitialRing,
		ringCh: make(chan *SharedRing, 4),
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	go rec.run()
	return rec, nil
}

// AttachRing swaps in a newly reconnected SharedRing while recording continues.
func (r *LiveRecorder) AttachRing(next *SharedRing) {
	if next == nil {
		return
	}
	r.mu.Lock()
	r.ring = next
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

// Stop requests a graceful finish, drains up to the stop boundary, finalizes the file, and returns the result.
func (r *LiveRecorder) Stop() RecorderResult {
	r.stopOnce.Do(func() { close(r.stopCh) })
	<-r.doneCh
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result
}

func (r *LiveRecorder) Done() <-chan struct{} { return r.doneCh }

func (r *LiveRecorder) run() {
	defer close(r.doneCh)
	maxFrames := int64(r.cfg.MaxDuration.Seconds() * float64(PlaybackRate))

	// Decoupled writer goroutine with bounded queue so slow disk/encoder never blocks reader/playback.
	// PreRollSnapshot is already safely snapshotted off the ring, so the writer drains it directly
	// first without consuming bounded live queue slots (which could otherwise false-trigger overflow
	// on 30-120s pre-rolls).
	queue := make(chan []float32, recorderQueueCap)
	writerErrCh := make(chan error, 1)
	var preRollToWrite []float32
	var totalFrames int64
	var stopWarning string
	var fatalErr error

	if len(r.cfg.PreRollSnapshot) > 0 {
		preFrames := int64(len(r.cfg.PreRollSnapshot) / PlaybackChannels)
		if maxFrames > 0 && preFrames > maxFrames {
			preFrames = maxFrames
			stopWarning = ErrRecordingMaxDuration.Error()
		}
		preRollToWrite = r.cfg.PreRollSnapshot[:int(preFrames)*PlaybackChannels]
		totalFrames += preFrames
	}

	go func() {
		var werr error
		const step = recorderChunkFrames * PlaybackChannels
		for off := 0; off < len(preRollToWrite) && werr == nil; off += step {
			end := min(len(preRollToWrite), off+step)
			if err := r.cfg.Writer.WriteStereoFloat32(preRollToWrite[off:end]); err != nil {
				werr = err
			}
		}
		for chunk := range queue {
			if werr == nil {
				if err := r.cfg.Writer.WriteStereoFloat32(chunk); err != nil {
					werr = err
				}
			}
		}
		writerErrCh <- werr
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
		r.cfg.OnProgress(RecorderProgress{
			DurationMs: FramesToMs(totalFrames),
			Bytes:      r.cfg.Writer.BytesWritten(),
			Format:     r.cfg.Writer.Format(),
			HadGap:     gap,
			Warning:    warn,
		})
	}

	enqueue := func(samples []float32) bool {
		if len(samples) == 0 {
			return true
		}
		frames := int64(len(samples) / PlaybackChannels)
		if maxFrames > 0 && totalFrames+frames > maxFrames {
			allowed := max(int64(0), maxFrames-totalFrames)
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
		case queue <- cp:
			totalFrames += frames
			if maxFrames > 0 && totalFrames >= maxFrames {
				stopWarning = ErrRecordingMaxDuration.Error()
				return false
			}
			return true
		default:
			// Bounded queue full (encoder/disk too slow): save cleanly and warn instead of silently dropping frames.
			stopWarning = ErrRecordingOverflow.Error()
			return false
		}
	}

	if len(preRollToWrite) > 0 {
		emitProgress(true)
		if maxFrames > 0 && totalFrames >= maxFrames {
			goto finalize
		}
	}

	// 2. Follow live ring(s) continuously until Stop() or terminal guard.
	{
		curRing := r.cfg.InitialRing
		cursor := r.cfg.SnapshotEnd
		if cursor == 0 && len(r.cfg.PreRollSnapshot) == 0 {
			cursor = r.cfg.StartFrame
		}
		buf := make([]float32, recorderChunkFrames*PlaybackChannels)
		stopping := false
		var stopEndFrame int64

		for {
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
				if !enqueue(buf[:res.Frames*PlaybackChannels]) {
					goto finalize
				}
				cursor += int64(res.Frames)
				emitProgress(false)
			case ReadOverflow:
				// Policy D8: never silently skip audio frames; finalize what was recorded and warn.
				stopWarning = ErrRecordingOverflow.Error()
				goto finalize
			case ReadTimeout:
				if stopping {
					goto finalize
				}
			case ReadEOF, ReadCancelled:
				if stopping {
					goto finalize
				}
				// Wait up to ReconnectGrace for a replacement ring on transient stream drops.
				timer := time.NewTimer(r.cfg.ReconnectGrace)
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
	close(queue)
	if werr := <-writerErrCh; werr != nil {
		fatalErr = werr
	}
	var fileInfo RecordingFileInfo
	var finErr error
	if fatalErr != nil && totalFrames == 0 {
		r.cfg.Writer.Abort()
		finErr = fatalErr
	} else {
		fileInfo, finErr = r.cfg.Writer.Finish()
		if finErr == nil && fatalErr != nil && stopWarning == "" {
			stopWarning = fatalErr.Error()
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
