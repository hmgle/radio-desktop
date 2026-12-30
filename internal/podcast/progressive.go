package podcast

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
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

type ProgressiveProgress struct {
	PositionMs     int64
	CoveredWindows int
	TotalWindows   int
	CueCount       int
}

type ProgressiveFollower struct {
	episodeID string
	media     model.PodcastEpisodeMedia
	posMs     atomic.Int64
}

func NewProgressiveFollower(ep model.PodcastEpisode, startPositionMs int64) *ProgressiveFollower {
	f := &ProgressiveFollower{episodeID: ep.ID, media: ep.Media()}
	f.posMs.Store(max(int64(0), startPositionMs))
	return f
}
func (f *ProgressiveFollower) Follow(episodeID string, media model.PodcastEpisodeMedia, positionMs int64) {
	if f != nil && f.episodeID == episodeID && f.media == media {
		f.posMs.Store(max(int64(0), positionMs))
	}
}
func (f *ProgressiveFollower) PositionMs() int64 {
	if f == nil {
		return 0
	}
	return f.posMs.Load()
}

type ChunkRecognizerIface interface {
	Recognize(ctx context.Context, chunk *speech.DecodedChunk, onSegment func(speech.Segment) error) error
	Close() error
}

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
	if !markSeen(p.windowSet, idx) {
		return false
	}
	p.Windows = append(p.Windows, idx)
	return true
}

func (p *partialTranscript) sortedWindows() []int64 {
	p.ensureSet()
	return slices.Sorted(maps.Keys(p.windowSet))
}

func (p *partialTranscript) nextWindow(positionMs int64) (int64, bool) {
	p.ensureSet()
	from, limit := min(max(int64(0), positionMs)/progressiveWindowMs, maxProgressiveWindowIdx), maxProgressiveWindowIdx+1
	if p.EndMs != nil {
		limit = pick(*p.EndMs <= 0, int64(0), min((*p.EndMs+progressiveWindowMs-1)/progressiveWindowMs, maxProgressiveWindowIdx+1))
	}
	for idx := from; idx < limit; idx++ {
		if !hasKey(p.windowSet, idx) {
			return idx, true
		}
	}
	for i := range min(from, limit) {
		if !hasKey(p.windowSet, i) {
			return i, true
		}
	}
	return 0, false
}

func expectedProgressiveWindows(endMs int64) int {
	if endMs <= 0 {
		return 0
	}
	limit := (endMs + progressiveWindowMs - 1) / progressiveWindowMs
	return pick(limit <= maxProgressiveWindowIdx+1, int(limit), -1)
}

func (p *partialTranscript) isComplete() (int, int64, bool) {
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
	for i := range int64(limit) {
		if !hasKey(p.windowSet, i) {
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
	return pick(durMs <= 0, 0, max(int((durMs+progressiveWindowMs-1)/progressiveWindowMs), len(p.windowSet)))
}

func partialTranscriptPath(dataDir, episodeID string) string {
	base := transcriptCachePath(dataDir, episodeID)
	return base[:len(base)-len(".json")] + ".partial.json"
}

func readPartialTranscript(dataDir string, ep model.PodcastEpisode) (*partialTranscript, bool, error) {
	data, err := readFileBounded(partialTranscriptPath(dataDir, ep.ID), maxTranscriptBytes)
	if err != nil {
		return nil, false, pick[error](os.IsNotExist(err), nil, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var partial partialTranscript
	if dec.Decode(&partial) != nil {
		return nil, false, ErrSubtitleInvalid
	}
	if partial.Version < 1 || partial.Version > partialTranscriptVersion || partial.Media != ep.Media() {
		return nil, false, nil
	}
	partial.ensureSet()
	tail := data[min(max(0, int(dec.InputOffset())), len(data)):]
	if partial.Version == 1 {
		if len(bytes.TrimSpace(tail)) > 0 {
			return nil, false, ErrSubtitleInvalid
		}
	} else {
		for rawLine, rest, found := bytes.Cut(tail, []byte{'\n'}); found; rawLine, rest, found = bytes.Cut(rest, []byte{'\n'}) {
			line := bytes.TrimSpace(rawLine)
			if len(line) == 0 {
				continue
			}
			var rec [3]json.RawMessage
			var idx int64
			var endMs *int64
			var cues []model.PodcastTranscriptCue
			if json.Unmarshal(line, &rec) != nil || json.Unmarshal(rec[0], &idx) != nil || idx < 0 || idx > maxProgressiveWindowIdx ||
				json.Unmarshal(rec[1], &endMs) != nil || json.Unmarshal(rec[2], &cues) != nil || !partial.addWindow(idx) {
				return nil, false, ErrSubtitleInvalid
			}
			partial.EndMs, partial.Segments = endMs, append(partial.Segments, cues...)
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

func LoadPartialTranscript(dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, bool) {
	if p, _, ok, err := readPartialTranscriptCached(dataDir, ep); err == nil && ok && len(p.Segments) > 0 {
		return p.Segments, true
	}
	return nil, false
}

func savePartialTranscriptBytes(dataDir string, ep model.PodcastEpisode, p *partialTranscript) (int64, error) {
	p.Windows = p.sortedWindows()
	data, err := marshalBoundedJSON(p, func() bool {
		if !model.HasAnyCueWords(p.Segments) {
			return false
		}
		p.Segments = model.StripCueWords(p.Segments)
		return true
	}, true, true)
	if err != nil {
		return 0, err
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

type partialAppender struct {
	dataDir, path       string
	ep                  model.PodcastEpisode
	file                *os.File
	size                int64
	unsynced, syncEvery int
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
	return &partialAppender{dataDir, fp, ep, f, sz, 0, partialSyncEveryWindows}, nil
}

func (a *partialAppender) append(p *partialTranscript, idx int64, cues []model.PodcastTranscriptCue) error {
	if cues == nil {
		cues = []model.PodcastTranscriptCue{}
	}
	rec := [3]any{idx, p.EndMs, cues}
	record, err := marshalBoundedJSON(&rec, func() bool {
		if !model.HasAnyCueWords(cues) {
			return false
		}
		cues = model.StripCueWords(cues)
		rec[2] = cues
		return true
	}, true, false)
	if err != nil {
		return err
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
	a.size, a.unsynced = a.size+int64(len(record)), a.unsynced+1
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

func MergeSortedCues(dst, incoming []model.PodcastTranscriptCue) []model.PodcastTranscriptCue {
	n := len(incoming)
	if n == 0 {
		return dst
	}
	cp := incoming
	for i := 1; i < n; i++ {
		if cmpCue(cp[i-1], cp[i]) > 0 {
			cp = slices.Clone(incoming)
			slices.SortStableFunc(cp, cmpCue)
			break
		}
	}
	oldLen := len(dst)
	if oldLen == 0 || cmpCue(dst[oldLen-1], cp[0]) <= 0 {
		return append(dst, cp...)
	}
	at := 0
	if cmpCue(cp[n-1], dst[0]) >= 0 {
		lo, hi := 0, oldLen
		for lo < hi {
			if mid := int(uint(lo+hi) >> 1); cmpCue(dst[mid], cp[0]) <= 0 {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		at = lo
	}
	if at == oldLen || cmpCue(cp[n-1], dst[at]) < 0 {
		if newLen := oldLen + n; newLen <= cap(dst) {
			dst = dst[:newLen]
			copy(dst[at+n:], dst[at:oldLen])
			copy(dst[at:], cp)
			return dst
		}
		out := make([]model.PodcastTranscriptCue, oldLen+n, max(oldLen+n, cap(dst)*2))
		copy(out, dst[:at])
		copy(out[at:], cp)
		copy(out[at+n:], dst[at:])
		return out
	}
	out := make([]model.PodcastTranscriptCue, 0, oldLen+n)
	i, j := 0, 0
	for i < oldLen && j < n {
		if cmpCue(dst[i], cp[j]) <= 0 {
			out = append(out, dst[i])
			i++
		} else {
			out = append(out, cp[j])
			j++
		}
	}
	return append(append(out, dst[i:]...), cp[j:]...)
}

func GenerateProgressiveTranscript(ctx context.Context, params ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
	ep, sourceKey := params.Episode, params.SpeechConfig.SourceKey()
	partial := &partialTranscript{Version: partialTranscriptVersion, Media: ep.Media(), Source: sourceKey, windowSet: make(map[int64]struct{})}
	if loaded, ok, err := readPartialTranscript(params.DataDir, ep); err == nil && ok && loaded.Source == sourceKey {
		partial = loaded
	}
	if params.OnCues != nil {
		params.OnCues(true, slices.Clone(partial.Segments))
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
			input = cmp.Or(params.ResolveRemoteURL(input), input)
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
		return pick[error](latest.Media() != ep.Media(), ErrSubtitleChanged, nil)
	}
	if err := checkMediaUnchanged(); err != nil {
		return nil, err
	}

	wrapDecodeErr := func(err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if errors.Is(err, speech.ErrFfmpeg) {
			return err
		}
		return fmt.Errorf("%w: %v", ErrSubtitleWindowFailed, err)
	}
	decodeFn := params.DecodeChunkFn
	if decodeFn == nil {
		sessionDec, derr := speech.OpenWindowDecoder(ctx, params.SpeechConfig, input)
		if derr != nil {
			return nil, wrapDecodeErr(derr)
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
			params.OnProgress(ProgressiveProgress{posMs, len(partial.windowSet), partial.estimatedTotalWindows(ep), len(partial.Segments)})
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
		origin, start := idx*progressiveWindowMs, max(int64(0), idx*progressiveWindowMs-progressiveContextMs)
		emitProgress(origin)

		chunk, err := decodeFn(ctx, params.SpeechConfig, input, start, (origin-start)+progressiveWindowMs+progressiveContextMs)
		if err != nil {
			return nil, wrapDecodeErr(err)
		}
		chunk.ClipStartMs, chunk.ClipEndMs = origin-start, (origin-start)+progressiveWindowMs
		if chunk.ReachedEOF {
			end := start + chunk.DurationMs
			if partial.EndMs == nil || end < *partial.EndMs {
				partial.EndMs = &end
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
				mid, sMs, eMs := seg.StartMs+(seg.EndMs-seg.StartMs)/2, max(seg.StartMs, origin), min(seg.EndMs, origin+progressiveWindowMs)
				if mid < origin || mid >= origin+progressiveWindowMs || eMs <= sMs {
					return nil
				}
				cleanText := collapseWhitespace(seg.Text)
				if cleanText == "" {
					return nil
				}
				if len(partial.Segments)+len(received) >= maxTranscriptCues {
					return ErrSubtitleInvalid
				}
				var words model.CueWords
				if cleanText == seg.Text && len(seg.Words) > 0 {
					words = model.RebaseCueWords(cleanText, seg.StartMs, sMs, eMs, seg.Words)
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
				return nil, cmp.Or(ctx.Err(), recErr)
			}
		} else {
			chunk.Close()
		}
		if err := cmp.Or(ctx.Err(), checkMediaUnchanged()); err != nil {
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
	saved := []model.PodcastTranscriptCue{}
	if len(partial.Segments) > 0 {
		if saved, err = saveCompleteASRTranscript(params.DataDir, ep, partial.Segments, endMs, totalWindows); err != nil {
			return nil, err
		}
	}
	fp := partialTranscriptPath(params.DataDir, ep.ID)
	_ = os.Remove(fp)
	invalidateTranscriptMem(fp)
	return saved, nil
}
