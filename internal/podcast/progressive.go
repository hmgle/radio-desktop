package podcast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync/atomic"

	"radio-desktop/internal/model"
	"radio-desktop/internal/speech"
	"radio-desktop/internal/store"
)

const (
	progressiveWindowMs      int64 = 15_000
	progressiveContextMs     int64 = 1_000
	maxProgressiveWindows          = 100_000
	maxProgressiveWindowIdx  int64 = 100_000
	partialTranscriptVersion       = 3
	partialSyncEveryWindows        = 8
)

// ProgressiveProgress summarizes window coverage during incremental ASR generation.
type ProgressiveProgress struct {
	PositionMs     int64
	CoveredWindows int
	TotalWindows   int
	CueCount       int
}

// ProgressiveFollower tracks live playback position so the progressive window
// scheduler immediately prioritizes whichever timestamp the listener seeks to.
type ProgressiveFollower struct {
	episodeID string
	media     model.PodcastEpisodeMedia
	posMs     atomic.Int64
}

// NewProgressiveFollower initializes a follower at ep's starting position.
func NewProgressiveFollower(ep model.PodcastEpisode, startPositionMs int64) *ProgressiveFollower {
	f := &ProgressiveFollower{episodeID: ep.ID, media: ep.Media()}
	f.posMs.Store(max(int64(0), startPositionMs))
	return f
}

// Follow updates the prioritized playback position if episodeID and media match.
func (f *ProgressiveFollower) Follow(episodeID string, media model.PodcastEpisodeMedia, positionMs int64) {
	if f != nil && f.episodeID == episodeID && f.media == media {
		f.posMs.Store(max(int64(0), positionMs))
	}
}

// PositionMs returns the latest prioritized playback position in milliseconds.
func (f *ProgressiveFollower) PositionMs() int64 {
	if f == nil {
		return 0
	}
	return f.posMs.Load()
}

// ChunkRecognizerIface abstracts speech.ChunkRecognizer for deterministic testing.
type ChunkRecognizerIface interface {
	Recognize(ctx context.Context, chunk *speech.DecodedChunk, onSegment func(speech.Segment) error) error
	Close() error
}

// ProgressiveParams configures one incremental episode transcription job.
type ProgressiveParams struct {
	DataDir            string
	Store              *store.Store
	SpeechConfig       speech.Config
	SpeechManager      *speech.Manager
	Episode            model.PodcastEpisode
	Follower           *ProgressiveFollower
	ResolveRemoteURL   func(rawURL string) string
	LocalInputPath     string
	VerifyLocalMediaFn func() error
	OnCues             func(reset bool, cues []model.PodcastTranscriptCue)
	OnProgress         func(p ProgressiveProgress)
	DecodeChunkFn      func(ctx context.Context, cfg speech.Config, input string, startMs, durationMs int64) (*speech.DecodedChunk, error)
	StartRecognizerFn  func(ctx context.Context, cfg speech.Config, mgr *speech.Manager) (ChunkRecognizerIface, error)
}

type partialTranscript struct {
	Version   int                          `json:"version"`
	Media     model.PodcastEpisodeMedia    `json:"media"`
	Source    string                       `json:"source"`
	Windows   []int64                      `json:"windows"`
	EndMs     *int64                       `json:"endMs,omitempty"`
	Segments  []model.PodcastTranscriptCue `json:"segments"`
	windowSet map[int64]struct{}           `json:"-"`
}

func (p *partialTranscript) ensureSet() {
	if p.windowSet == nil {
		p.windowSet = make(map[int64]struct{}, len(p.Windows))
		for _, idx := range p.Windows {
			p.windowSet[idx] = struct{}{}
		}
	}
}

func (p *partialTranscript) addWindow(idx int64) bool {
	p.ensureSet()
	if _, exists := p.windowSet[idx]; exists {
		return false
	}
	p.windowSet[idx] = struct{}{}
	p.Windows = append(p.Windows, idx)
	return true
}

func (p *partialTranscript) sortedWindows() []int64 {
	p.ensureSet()
	out := make([]int64, 0, len(p.windowSet))
	for idx := range p.windowSet {
		out = append(out, idx)
	}
	slices.Sort(out)
	return out
}

func (p *partialTranscript) nextWindow(positionMs int64) (int64, bool) {
	p.ensureSet()
	from := min(max(int64(0), positionMs)/progressiveWindowMs, maxProgressiveWindowIdx)
	hasLimit := p.EndMs != nil
	var limit int64
	if hasLimit && *p.EndMs > 0 {
		limit = min((*p.EndMs+progressiveWindowMs-1)/progressiveWindowMs, maxProgressiveWindowIdx+1)
	}
	if !hasLimit || from < limit {
		for idx := from; idx <= maxProgressiveWindowIdx && (!hasLimit || idx < limit); idx++ {
			if _, covered := p.windowSet[idx]; !covered {
				return idx, true
			}
		}
	}
	upper := from
	if hasLimit {
		upper = limit
	}
	for i := int64(0); i < upper; i++ {
		if _, covered := p.windowSet[i]; !covered {
			return i, true
		}
	}
	return 0, false
}

func expectedProgressiveWindows(endMs int64) int {
	if endMs <= 0 {
		return 0
	}
	if limit := (endMs + progressiveWindowMs - 1) / progressiveWindowMs; limit <= maxProgressiveWindowIdx+1 {
		return int(limit)
	}
	return -1
}

func (p *partialTranscript) isComplete() (totalWindows int, endMs int64, ok bool) {
	if p == nil || p.EndMs == nil {
		return 0, 0, false
	}
	end := *p.EndMs
	if end <= 0 {
		return 0, 0, true
	}
	limit := expectedProgressiveWindows(end)
	if limit <= 0 {
		return 0, 0, false
	}
	p.ensureSet()
	for i := int64(0); i < int64(limit); i++ {
		if _, covered := p.windowSet[i]; !covered {
			return 0, 0, false
		}
	}
	return limit, end, true
}

func (p *partialTranscript) estimatedTotalWindows(ep model.PodcastEpisode) int {
	durMs := ep.EffectiveDurationMs()
	if p.EndMs != nil && *p.EndMs > 0 {
		durMs = *p.EndMs
	}
	if durMs <= 0 {
		return 0
	}
	return max(int((durMs+progressiveWindowMs-1)/progressiveWindowMs), len(p.windowSet))
}

func partialTranscriptPath(dataDir, episodeID string) string {
	base := transcriptCachePath(dataDir, episodeID)
	return base[:len(base)-len(".json")] + ".partial.json"
}

func readPartialTranscript(dataDir string, ep model.PodcastEpisode) (*partialTranscript, bool, error) {
	data, err := readFileBounded(partialTranscriptPath(dataDir, ep.ID), maxTranscriptBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	var partial partialTranscript
	if err := dec.Decode(&partial); err != nil {
		return nil, false, ErrSubtitleInvalid
	}
	if (partial.Version != 1 && partial.Version != 2 && partial.Version != partialTranscriptVersion) || partial.Media != ep.Media() {
		return nil, false, nil
	}
	partial.ensureSet()
	tail := data[min(max(0, int(dec.InputOffset())), len(data)):]
	if partial.Version == 1 {
		if len(bytes.TrimSpace(tail)) > 0 {
			return nil, false, ErrSubtitleInvalid
		}
	} else {
		for len(tail) > 0 {
			nl := bytes.IndexByte(tail, '\n')
			if nl < 0 {
				break
			}
			line := bytes.TrimSpace(tail[:nl])
			tail = tail[nl+1:]
			if len(line) == 0 {
				continue
			}
			var rec [3]json.RawMessage
			var idx int64
			var endMs *int64
			var cues []model.PodcastTranscriptCue
			if json.Unmarshal(line, &rec) != nil ||
				json.Unmarshal(rec[0], &idx) != nil || idx < 0 || idx > maxProgressiveWindowIdx ||
				json.Unmarshal(rec[1], &endMs) != nil ||
				json.Unmarshal(rec[2], &cues) != nil ||
				!partial.addWindow(idx) {
				return nil, false, ErrSubtitleInvalid
			}
			partial.EndMs = endMs
			partial.Segments = append(partial.Segments, cues...)
		}
	}
	if len(partial.windowSet) > maxProgressiveWindows {
		return nil, false, ErrSubtitleInvalid
	}
	for idx := range partial.windowSet {
		if idx < 0 || idx > maxProgressiveWindowIdx {
			return nil, false, ErrSubtitleInvalid
		}
	}
	if err := validateCues(partial.Segments); err != nil {
		return nil, false, err
	}
	if partial.Version < partialTranscriptVersion {
		partial.EndMs = nil
	}
	partial.Windows = partial.sortedWindows()
	return &partial, true, nil
}

// LoadPartialTranscript returns any valid non-empty in-progress local ASR cues for ep.
func LoadPartialTranscript(dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, bool) {
	p, _, ok, err := readPartialTranscriptCached(dataDir, ep)
	if err != nil || !ok || len(p.Segments) == 0 {
		return nil, false
	}
	return p.Segments, true
}

func savePartialTranscriptBytes(dataDir string, ep model.PodcastEpisode, p *partialTranscript) (int64, error) {
	p.Windows = p.sortedWindows()
	data, err := json.Marshal(p)
	if err != nil {
		return 0, err
	}
	data = append(data, '\n')
	if int64(len(data)) > maxTranscriptBytes && model.HasAnyCueWords(p.Segments) {
		p.Segments = model.StripCueWords(p.Segments)
		if data, err = json.Marshal(p); err != nil {
			return 0, err
		}
		data = append(data, '\n')
	}
	if int64(len(data)) > maxTranscriptBytes {
		return 0, ErrSubtitleInvalid
	}
	fp := partialTranscriptPath(dataDir, ep.ID)
	if err := writeFileAtomic(fp, data, 0o644); err != nil {
		return 0, err
	}
	invalidateTranscriptMem(fp)
	return int64(len(data)), nil
}

func savePartialTranscript(dataDir string, ep model.PodcastEpisode, p *partialTranscript) error {
	_, err := savePartialTranscriptBytes(dataDir, ep, p)
	return err
}

// partialAppender keeps the .partial.json NDJSON handle open across windows.
type partialAppender struct {
	dataDir, path string
	ep            model.PodcastEpisode
	file          *os.File
	size          int64
	unsynced      int
	syncEvery     int
}

func newPartialAppender(dataDir string, ep model.PodcastEpisode, p *partialTranscript) (*partialAppender, error) {
	fp := partialTranscriptPath(dataDir, ep.ID)
	if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
		return nil, err
	}
	sz, err := savePartialTranscriptBytes(dataDir, ep, p)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(fp, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &partialAppender{dataDir: dataDir, ep: ep, path: fp, file: f, size: sz, syncEvery: partialSyncEveryWindows}, nil
}

func (a *partialAppender) append(p *partialTranscript, idx int64, cues []model.PodcastTranscriptCue) error {
	if cues == nil {
		cues = []model.PodcastTranscriptCue{}
	}
	record, err := json.Marshal([3]any{idx, p.EndMs, cues})
	if err != nil {
		return err
	}
	record = append(record, '\n')
	if int64(len(record)) > maxTranscriptBytes && model.HasAnyCueWords(cues) {
		cues = model.StripCueWords(cues)
		if record, err = json.Marshal([3]any{idx, p.EndMs, cues}); err != nil {
			return err
		}
		record = append(record, '\n')
	}
	mergeSortedCues(&p.Segments, cues)
	p.addWindow(idx)

	if a.file == nil || a.size+int64(len(record)) > maxTranscriptBytes {
		a.close()
		sz, err := savePartialTranscriptBytes(a.dataDir, a.ep, p)
		if err != nil {
			return err
		}
		a.size, a.unsynced = sz, 0
		if a.syncEvery > 1 {
			a.file, _ = os.OpenFile(a.path, os.O_WRONLY|os.O_APPEND, 0o644)
		}
		return nil
	}
	if _, err := a.file.Write(record); err != nil {
		return err
	}
	a.size += int64(len(record))
	a.unsynced++
	invalidateTranscriptMem(a.path)
	if a.unsynced >= a.syncEvery {
		if err := a.file.Sync(); err != nil {
			return err
		}
		a.unsynced = 0
	}
	return nil
}

func (a *partialAppender) close() {
	if a == nil || a.file == nil {
		return
	}
	if a.unsynced > 0 {
		_ = a.file.Sync()
		a.unsynced = 0
	}
	_ = a.file.Close()
	a.file = nil
}

func appendPartialWindow(dataDir string, ep model.PodcastEpisode, p *partialTranscript, idx int64, cues []model.PodcastTranscriptCue) error {
	fp := partialTranscriptPath(dataDir, ep.ID)
	a := &partialAppender{dataDir: dataDir, ep: ep, path: fp, syncEvery: 1}
	if f, err := os.OpenFile(fp, os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		if info, serr := f.Stat(); serr == nil {
			a.file, a.size = f, info.Size()
		} else {
			_ = f.Close()
			return serr
		}
	}
	defer a.close()
	return a.append(p, idx, cues)
}

func mergeSortedCues(dst *[]model.PodcastTranscriptCue, incoming []model.PodcastTranscriptCue) {
	*dst = MergeSortedCues(*dst, incoming)
}

// MergeSortedCues stably merges incoming cues into sorted dst by (StartMs, EndMs).
func MergeSortedCues(dst, incoming []model.PodcastTranscriptCue) []model.PodcastTranscriptCue {
	n := len(incoming)
	if n == 0 {
		return dst
	}
	cp := incoming
	for i := 1; i < n; i++ {
		if !lessCueOrEqual(cp[i-1], cp[i]) {
			cp = append([]model.PodcastTranscriptCue(nil), incoming...)
			sort.SliceStable(cp, func(i, j int) bool { return strictlyLessCue(cp[i], cp[j]) })
			break
		}
	}
	oldLen := len(dst)
	if oldLen == 0 || lessCueOrEqual(dst[oldLen-1], cp[0]) {
		return append(dst, cp...)
	}
	at := 0
	if !strictlyLessCue(cp[n-1], dst[0]) {
		lo, hi := 0, oldLen
		for lo < hi {
			if mid := int(uint(lo+hi) >> 1); lessCueOrEqual(dst[mid], cp[0]) {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		at = lo
	}
	if at == oldLen || strictlyLessCue(cp[n-1], dst[at]) {
		newLen := oldLen + n
		if newLen <= cap(dst) {
			dst = dst[:newLen]
			copy(dst[at+n:], dst[at:oldLen])
			copy(dst[at:], cp)
			return dst
		}
		out := make([]model.PodcastTranscriptCue, newLen, max(newLen, cap(dst)*2))
		copy(out, dst[:at])
		copy(out[at:], cp)
		copy(out[at+n:], dst[at:])
		return out
	}
	out := make([]model.PodcastTranscriptCue, 0, oldLen+n)
	i, j := 0, 0
	for i < oldLen && j < n {
		if lessCueOrEqual(dst[i], cp[j]) {
			out = append(out, dst[i])
			i++
		} else {
			out = append(out, cp[j])
			j++
		}
	}
	return append(append(out, dst[i:]...), cp[j:]...)
}

func strictlyLessCue(a, b model.PodcastTranscriptCue) bool {
	return a.StartMs < b.StartMs || (a.StartMs == b.StartMs && a.EndMs < b.EndMs)
}

func lessCueOrEqual(a, b model.PodcastTranscriptCue) bool {
	return a.StartMs < b.StartMs || (a.StartMs == b.StartMs && a.EndMs <= b.EndMs)
}

// GenerateProgressiveTranscript incrementally transcribes ep in 15-second seekable windows.
func GenerateProgressiveTranscript(ctx context.Context, params ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
	ep, sourceKey := params.Episode, params.SpeechConfig.SourceKey()
	var partial *partialTranscript
	if loaded, ok, err := readPartialTranscript(params.DataDir, ep); err == nil && ok && loaded.Source == sourceKey {
		partial = loaded
	} else {
		partial = &partialTranscript{Version: partialTranscriptVersion, Media: ep.Media(), Source: sourceKey, windowSet: make(map[int64]struct{})}
	}
	if params.OnCues != nil {
		params.OnCues(true, append([]model.PodcastTranscriptCue(nil), partial.Segments...))
	}

	input := params.LocalInputPath
	if input == "" && params.Store != nil {
		if dl, found, err := params.Store.GetPodcastDownload(ep.ID); err == nil && found {
			input = dl.OfflinePath(ep)
		}
	}
	if input == "" {
		u, err := ValidateURL(ep.URL, nil)
		if err != nil {
			return nil, err
		}
		input = u.String()
		if params.ResolveRemoteURL != nil {
			if rewritten := params.ResolveRemoteURL(input); rewritten != "" {
				input = rewritten
			}
		}
	}

	checkMediaUnchanged := func() error {
		if params.VerifyLocalMediaFn != nil {
			return params.VerifyLocalMediaFn()
		}
		if params.Store == nil {
			return nil
		}
		latest, err := params.Store.GetPodcastEpisode(ep.ID)
		if err != nil {
			return err
		}
		if latest.Media() != ep.Media() {
			return ErrSubtitleChanged
		}
		return nil
	}
	if err := checkMediaUnchanged(); err != nil {
		return nil, err
	}

	decodeFn := params.DecodeChunkFn
	if decodeFn == nil {
		sessionDec, derr := speech.OpenWindowDecoder(ctx, params.SpeechConfig, input)
		if derr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(derr, speech.ErrFfmpeg) {
				return nil, derr
			}
			return nil, fmt.Errorf("%w: %v", ErrSubtitleWindowFailed, derr)
		}
		defer sessionDec.Close()
		decodeFn = func(dctx context.Context, _ speech.Config, _ string, startMs, durationMs int64) (*speech.DecodedChunk, error) {
			return sessionDec.DecodeWindow(dctx, startMs, durationMs)
		}
	}
	startRecFn := params.StartRecognizerFn
	if startRecFn == nil {
		startRecFn = func(ctx context.Context, cfg speech.Config, mgr *speech.Manager) (ChunkRecognizerIface, error) {
			return speech.StartChunkRecognizer(ctx, cfg, mgr)
		}
	}
	recognizer, err := startRecFn(ctx, params.SpeechConfig, params.SpeechManager)
	if err != nil {
		return nil, err
	}
	defer recognizer.Close()

	partial.Version = partialTranscriptVersion
	appender, err := newPartialAppender(params.DataDir, ep, partial)
	if err != nil {
		return nil, err
	}
	defer appender.close()

	emitProgress := func(posMs int64) {
		if params.OnProgress != nil {
			params.OnProgress(ProgressiveProgress{
				PositionMs: posMs, CoveredWindows: len(partial.windowSet),
				TotalWindows: partial.estimatedTotalWindows(ep), CueCount: len(partial.Segments),
			})
		}
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		idx, ok := partial.nextWindow(params.Follower.PositionMs())
		if !ok {
			break
		}
		if len(partial.windowSet) >= maxProgressiveWindows {
			return nil, ErrSubtitleInvalid
		}
		origin := idx * progressiveWindowMs
		start := max(int64(0), origin-progressiveContextMs)
		emitProgress(origin)

		chunk, err := decodeFn(ctx, params.SpeechConfig, input, start, (origin-start)+progressiveWindowMs+progressiveContextMs)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, speech.ErrFfmpeg) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %v", ErrSubtitleWindowFailed, err)
		}
		chunk.ClipStartMs, chunk.ClipEndMs = origin-start, (origin-start)+progressiveWindowMs
		if chunk.ReachedEOF {
			end := start + chunk.DurationMs
			if partial.EndMs == nil || end < *partial.EndMs {
				e := end
				partial.EndMs = &e
			}
			if end <= origin {
				chunk.Close()
				continue
			}
		} else if chunk.DurationMs <= 0 || chunk.DurationMs < chunk.ClipEndMs {
			chunk.Close()
			return nil, ErrSubtitleWindowFailed
		}

		var received []model.PodcastTranscriptCue
		if chunk.DurationMs > 0 {
			recErr := recognizer.Recognize(ctx, chunk, func(seg speech.Segment) error {
				mid := seg.StartMs + (seg.EndMs-seg.StartMs)/2
				if mid < origin || mid >= origin+progressiveWindowMs {
					return nil
				}
				sMs, eMs := max(seg.StartMs, origin), min(seg.EndMs, origin+progressiveWindowMs)
				if eMs <= sMs {
					return nil
				}
				cleanText := collapseWhitespace(seg.Text)
				if cleanText == "" {
					return nil
				}
				var words model.CueWords
				if cleanText == seg.Text && len(seg.Words) > 0 {
					words = model.RebaseCueWords(cleanText, seg.StartMs, sMs, eMs, seg.Words)
				}
				if len(partial.Segments)+len(received) >= maxTranscriptCues {
					return ErrSubtitleInvalid
				}
				cue := model.PodcastTranscriptCue{StartMs: sMs, EndMs: eMs, Text: cleanText, Words: words}
				received = append(received, cue)
				if params.OnCues != nil {
					params.OnCues(false, []model.PodcastTranscriptCue{cue})
				}
				return nil
			})
			chunk.Close()
			if recErr != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, recErr
			}
		} else {
			chunk.Close()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := checkMediaUnchanged(); err != nil {
			return nil, err
		}
		if err := appender.append(partial, idx, received); err != nil {
			return nil, err
		}
		emitProgress(origin + progressiveWindowMs)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	appender.close()

	totalWindows, endMs, complete := partial.isComplete()
	if !complete {
		_ = savePartialTranscript(params.DataDir, ep, partial)
		return nil, ErrSubtitleWindowFailed
	}
	fp := partialTranscriptPath(params.DataDir, ep.ID)
	var saved []model.PodcastTranscriptCue
	if len(partial.Segments) > 0 {
		if saved, err = saveCompleteASRTranscript(params.DataDir, ep, partial.Segments, endMs, totalWindows); err != nil {
			return nil, err
		}
	} else {
		saved = []model.PodcastTranscriptCue{}
	}
	_ = os.Remove(fp)
	invalidateTranscriptMem(fp)
	return saved, nil
}
