package podcast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	f := &ProgressiveFollower{
		episodeID: ep.ID,
		media:     ep.Media(),
	}
	if startPositionMs < 0 {
		startPositionMs = 0
	}
	f.posMs.Store(startPositionMs)
	return f
}

// Follow updates the prioritized playback position if episodeID and media match.
func (f *ProgressiveFollower) Follow(episodeID string, media model.PodcastEpisodeMedia, positionMs int64) {
	if f == nil || f.episodeID != episodeID || f.media != media {
		return
	}
	if positionMs < 0 {
		positionMs = 0
	}
	f.posMs.Store(positionMs)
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
	DataDir          string
	Store            *store.Store
	SpeechConfig     speech.Config
	SpeechManager    *speech.Manager
	Episode          model.PodcastEpisode
	Follower         *ProgressiveFollower
	ResolveRemoteURL func(rawURL string) string
	// Optional direct local audio file path + per-window verifier for
	// user-imported local audio items (bypasses podcast_downloads & HTTP URLs).
	LocalInputPath     string
	VerifyLocalMediaFn func() error
	OnCues             func(reset bool, cues []model.PodcastTranscriptCue)
	OnProgress         func(p ProgressiveProgress)

	// Optional test hooks overriding audio window decode and worker startup.
	// DecodeChunkFn must follow the same speech.WindowDecoder contract:
	// DecodedChunk.ReachedEOF is the sole signal for genuine end-of-media.
	DecodeChunkFn     func(ctx context.Context, cfg speech.Config, input string, startMs, durationMs int64) (*speech.DecodedChunk, error)
	StartRecognizerFn func(ctx context.Context, cfg speech.Config, mgr *speech.Manager) (ChunkRecognizerIface, error)
}

type partialTranscript struct {
	Version  int                          `json:"version"`
	Media    model.PodcastEpisodeMedia    `json:"media"`
	Source   string                       `json:"source"`
	Windows  []int64                      `json:"windows"`
	EndMs    *int64                       `json:"endMs,omitempty"`
	Segments []model.PodcastTranscriptCue `json:"segments"`

	windowSet map[int64]struct{} `json:"-"`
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
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// nextWindow chooses the next uncovered 15s window prioritizing positionMs forward,
// then backfilling earlier uncovered windows once the end of the audio is known.
func (p *partialTranscript) nextWindow(positionMs int64) (int64, bool) {
	p.ensureSet()
	if positionMs < 0 {
		positionMs = 0
	}
	from := positionMs / progressiveWindowMs
	if from > maxProgressiveWindowIdx {
		from = maxProgressiveWindowIdx
	}
	hasLimit := p.EndMs != nil
	var limit int64
	if hasLimit {
		end := *p.EndMs
		if end <= 0 {
			limit = 0
		} else {
			limit = (end + progressiveWindowMs - 1) / progressiveWindowMs
		}
		if limit > maxProgressiveWindowIdx+1 {
			limit = maxProgressiveWindowIdx + 1
		}
	}
	if !hasLimit || from < limit {
		idx := from
		for idx <= maxProgressiveWindowIdx {
			if _, covered := p.windowSet[idx]; !covered {
				break
			}
			idx++
		}
		if idx <= maxProgressiveWindowIdx && (!hasLimit || idx < limit) {
			return idx, true
		}
	}
	// Backfill earlier gaps from window 0 up to end (or from).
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
	limit := (endMs + progressiveWindowMs - 1) / progressiveWindowMs
	if limit > maxProgressiveWindowIdx+1 {
		return -1
	}
	return int(limit)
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
	var durMs int64
	if p.EndMs != nil && *p.EndMs > 0 {
		durMs = *p.EndMs
	} else {
		durMs = ep.EffectiveDurationMs()
	}
	if durMs <= 0 {
		return 0
	}
	n := int((durMs + progressiveWindowMs - 1) / progressiveWindowMs)
	if n < len(p.windowSet) {
		n = len(p.windowSet)
	}
	return n
}

func partialTranscriptPath(dataDir, episodeID string) string {
	base := transcriptCachePath(dataDir, episodeID)
	return base[:len(base)-len(".json")] + ".partial.json"
}

func readPartialTranscript(dataDir string, ep model.PodcastEpisode) (*partialTranscript, bool, error) {
	p := partialTranscriptPath(dataDir, ep.ID)
	f, err := os.Open(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTranscriptBytes+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(data)) > maxTranscriptBytes {
		return nil, false, ErrSubtitleInvalid
	}

	// Header object is the first JSON value (followed by '\n' and v2 append records).
	dec := json.NewDecoder(bytes.NewReader(data))
	var partial partialTranscript
	if err := dec.Decode(&partial); err != nil {
		return nil, false, ErrSubtitleInvalid
	}
	if (partial.Version != 1 && partial.Version != 2 && partial.Version != partialTranscriptVersion) || partial.Media != ep.Media() {
		return nil, false, nil
	}
	legacyEndUntrusted := partial.Version < partialTranscriptVersion
	partial.ensureSet()

	offset := int(dec.InputOffset())
	if offset < 0 || offset > len(data) {
		offset = len(data)
	}
	tail := data[offset:]
	if partial.Version == 1 {
		if len(bytes.TrimSpace(tail)) > 0 {
			return nil, false, ErrSubtitleInvalid
		}
	} else {
		// Only newline-terminated append records have committed; a torn trailing
		// line from a crash is ignored and compacted on the next write.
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
			if err := json.Unmarshal(line, &rec); err != nil {
				return nil, false, ErrSubtitleInvalid
			}
			var idx int64
			if err := json.Unmarshal(rec[0], &idx); err != nil || idx < 0 || idx > maxProgressiveWindowIdx {
				return nil, false, ErrSubtitleInvalid
			}
			var endMs *int64
			if err := json.Unmarshal(rec[1], &endMs); err != nil {
				return nil, false, ErrSubtitleInvalid
			}
			var cues []model.PodcastTranscriptCue
			if err := json.Unmarshal(rec[2], &cues); err != nil {
				return nil, false, ErrSubtitleInvalid
			}
			if !partial.addWindow(idx) {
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
	// Legacy v1/v2 partial checkpoints could record a premature EndMs from
	// short FFmpeg windows; keep already-decoded windows/cues but clear EndMs
	// so resumed transcription re-verifies genuine EOF.
	if legacyEndUntrusted {
		partial.EndMs = nil
	}
	partial.Windows = partial.sortedWindows()
	return &partial, true, nil
}

// LoadPartialTranscript returns any valid non-empty in-progress local ASR cues for ep.
// Empty checkpoints (e.g. failed or silent initial windows) return ok=false so
// RSS transcripts are not masked.
func LoadPartialTranscript(dataDir string, ep model.PodcastEpisode) ([]model.PodcastTranscriptCue, bool) {
	p, ok, err := readPartialTranscript(dataDir, ep)
	if err != nil || !ok || len(p.Segments) == 0 {
		return nil, false
	}
	return p.Segments, true
}

func savePartialTranscript(dataDir string, ep model.PodcastEpisode, p *partialTranscript) error {
	p.Windows = p.sortedWindows()
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if int64(len(data)) > maxTranscriptBytes && model.HasAnyCueWords(p.Segments) {
		p.Segments = model.StripCueWords(p.Segments)
		data, err = json.Marshal(p)
		if err != nil {
			return err
		}
		data = append(data, '\n')
	}
	if int64(len(data)) > maxTranscriptBytes {
		return ErrSubtitleInvalid
	}
	return writeFileAtomic(partialTranscriptPath(dataDir, ep.ID), data, 0o644)
}

func appendPartialWindow(dataDir string, ep model.PodcastEpisode, p *partialTranscript, idx int64, cues []model.PodcastTranscriptCue) error {
	if cues == nil {
		cues = []model.PodcastTranscriptCue{}
	}
	record, err := json.Marshal([]any{idx, p.EndMs, cues})
	if err != nil {
		return err
	}
	record = append(record, '\n')
	if int64(len(record)) > maxTranscriptBytes && model.HasAnyCueWords(cues) {
		cues = model.StripCueWords(cues)
		record, err = json.Marshal([]any{idx, p.EndMs, cues})
		if err != nil {
			return err
		}
		record = append(record, '\n')
	}

	mergeSortedCues(&p.Segments, cues)
	p.addWindow(idx)

	fp := partialTranscriptPath(dataDir, ep.ID)
	f, err := os.OpenFile(fp, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return savePartialTranscript(dataDir, ep, p)
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size()+int64(len(record)) > maxTranscriptBytes {
		_ = f.Close()
		f = nil
		return savePartialTranscript(dataDir, ep, p)
	}
	if _, err := f.Write(record); err != nil {
		return err
	}
	return f.Sync()
}

func mergeSortedCues(dst *[]model.PodcastTranscriptCue, incoming []model.PodcastTranscriptCue) {
	*dst = MergeSortedCues(*dst, incoming)
}

// MergeSortedCues stably merges incoming cues into an already-sorted slice dst,
// keeping (StartMs, EndMs) ascending order and placing existing cues before
// incoming cues on equal timestamps.
func MergeSortedCues(dst []model.PodcastTranscriptCue, incoming []model.PodcastTranscriptCue) []model.PodcastTranscriptCue {
	if len(incoming) == 0 {
		return dst
	}
	cp := incoming
	inOrder := true
	for i := 1; i < len(cp); i++ {
		if !lessCueOrEqual(cp[i-1], cp[i]) {
			inOrder = false
			break
		}
	}
	if !inOrder {
		cp = make([]model.PodcastTranscriptCue, len(incoming))
		copy(cp, incoming)
		sort.SliceStable(cp, func(i, j int) bool {
			return strictlyLessCue(cp[i], cp[j])
		})
	}
	if len(dst) == 0 || lessCueOrEqual(dst[len(dst)-1], cp[0]) {
		return append(dst, cp...)
	}
	// Fast path: entire incoming batch inserts strictly before dst[at],
	// preserving existing-before-incoming order on equal timestamps.
	at := sort.Search(len(dst), func(i int) bool {
		return !lessCueOrEqual(dst[i], cp[0])
	})
	if at == len(dst) || strictlyLessCue(cp[len(cp)-1], dst[at]) {
		n := len(cp)
		dst = append(dst, cp...)
		copy(dst[at+n:], dst[at:len(dst)-n])
		copy(dst[at:], cp)
		return dst
	}
	// General O(N+M) stable two-pointer merge for interleaved/tied batches.
	out := make([]model.PodcastTranscriptCue, 0, len(dst)+len(cp))
	i, j := 0, 0
	for i < len(dst) && j < len(cp) {
		if lessCueOrEqual(dst[i], cp[j]) {
			out = append(out, dst[i])
			i++
		} else {
			out = append(out, cp[j])
			j++
		}
	}
	out = append(out, dst[i:]...)
	out = append(out, cp[j:]...)
	return out
}

func strictlyLessCue(a, b model.PodcastTranscriptCue) bool {
	if a.StartMs != b.StartMs {
		return a.StartMs < b.StartMs
	}
	return a.EndMs < b.EndMs
}

func lessCueOrEqual(a, b model.PodcastTranscriptCue) bool {
	if a.StartMs != b.StartMs {
		return a.StartMs < b.StartMs
	}
	return a.EndMs <= b.EndMs
}

// GenerateProgressiveTranscript incrementally transcribes ep in 15-second
// seekable windows starting from the listener's current playback position,
// publishing each cue as soon as it decodes and persisting crash-safe progress.
func GenerateProgressiveTranscript(ctx context.Context, params ProgressiveParams) ([]model.PodcastTranscriptCue, error) {
	ep := params.Episode
	sourceKey := params.SpeechConfig.SourceKey()

	var partial *partialTranscript
	if loaded, ok, err := readPartialTranscript(params.DataDir, ep); err == nil && ok && loaded.Source == sourceKey {
		partial = loaded
	}
	if partial == nil {
		partial = &partialTranscript{
			Version:   partialTranscriptVersion,
			Media:     ep.Media(),
			Source:    sourceKey,
			windowSet: make(map[int64]struct{}),
		}
	}
	baseline := make([]model.PodcastTranscriptCue, len(partial.Segments))
	copy(baseline, partial.Segments)
	if params.OnCues != nil {
		params.OnCues(true, baseline)
	}

	input := params.LocalInputPath
	if input == "" && params.Store != nil {
		if dl, found, err := params.Store.GetPodcastDownload(ep.ID); err == nil && found {
			if localPath := dl.OfflinePath(ep); localPath != "" {
				input = localPath
			}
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
	if params.VerifyLocalMediaFn != nil {
		if err := params.VerifyLocalMediaFn(); err != nil {
			return nil, err
		}
	}

	decodeFn := params.DecodeChunkFn
	var sessionDec speech.WindowDecoder
	if decodeFn == nil {
		var derr error
		sessionDec, derr = speech.OpenWindowDecoder(ctx, params.SpeechConfig, input)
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

	// Compact/initialize the v3 checkpoint file before entering the loop.
	partial.Version = partialTranscriptVersion
	if err := os.MkdirAll(filepath.Dir(partialTranscriptPath(params.DataDir, ep.ID)), 0o755); err != nil {
		return nil, err
	}
	if err := savePartialTranscript(params.DataDir, ep, partial); err != nil {
		return nil, err
	}

	emitProgress := func(posMs int64) {
		if params.OnProgress != nil {
			params.OnProgress(ProgressiveProgress{
				PositionMs:     posMs,
				CoveredWindows: len(partial.windowSet),
				TotalWindows:   partial.estimatedTotalWindows(ep),
				CueCount:       len(partial.Segments),
			})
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

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		curPos := int64(0)
		if params.Follower != nil {
			curPos = params.Follower.PositionMs()
		}
		idx, ok := partial.nextWindow(curPos)
		if !ok {
			break
		}
		if len(partial.windowSet) >= maxProgressiveWindows {
			return nil, ErrSubtitleInvalid
		}
		if err := checkMediaUnchanged(); err != nil {
			return nil, err
		}

		origin := idx * progressiveWindowMs
		start := origin - progressiveContextMs
		if start < 0 {
			start = 0
		}
		length := (origin - start) + progressiveWindowMs + progressiveContextMs
		emitProgress(origin)

		chunk, err := decodeFn(ctx, params.SpeechConfig, input, start, length)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, speech.ErrFfmpeg) {
				return nil, err
			}
			return nil, fmt.Errorf("%w: %v", ErrSubtitleWindowFailed, err)
		}
		chunk.ClipStartMs = origin - start
		chunk.ClipEndMs = (origin - start) + progressiveWindowMs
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
			// A non-EOF chunk that is empty or failed to cover the window's core
			// [origin, origin+progressiveWindowMs) interval must never be marked
			// covered; fail cleanly while preserving the retryable partial checkpoint.
			chunk.Close()
			return nil, ErrSubtitleWindowFailed
		}

		var received []model.PodcastTranscriptCue
		if chunk.DurationMs > 0 {
			recErr := recognizer.Recognize(ctx, chunk, func(seg speech.Segment) error {
				mid := seg.StartMs + (seg.EndMs-seg.StartMs)/2
				if mid >= origin && mid < origin+progressiveWindowMs {
					sMs := max(seg.StartMs, origin)
					eMs := min(seg.EndMs, origin+progressiveWindowMs)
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
					cue := model.PodcastTranscriptCue{
						StartMs: sMs,
						EndMs:   eMs,
						Text:    cleanText,
						Words:   words,
					}
					if len(partial.Segments)+len(received) >= maxTranscriptCues {
						return ErrSubtitleInvalid
					}
					received = append(received, cue)
					if params.OnCues != nil {
						params.OnCues(false, []model.PodcastTranscriptCue{cue})
					}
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
		if err := appendPartialWindow(params.DataDir, ep, partial, idx, received); err != nil {
			return nil, err
		}
		emitProgress(origin + progressiveWindowMs)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkMediaUnchanged(); err != nil {
		return nil, err
	}

	// Only promote to full v2 local-asr cache when genuine EOF was observed and
	// every window in [0, totalWindows) is covered. Otherwise keep the partial
	// checkpoint intact and fail so callers never treat incomplete captions as done.
	totalWindows, endMs, complete := partial.isComplete()
	if !complete {
		_ = savePartialTranscript(params.DataDir, ep, partial)
		return nil, ErrSubtitleWindowFailed
	}
	// If the episode was completely silent (0 segments), remove partial and return empty.
	if len(partial.Segments) > 0 {
		saved, err := saveCompleteASRTranscript(params.DataDir, ep, partial.Segments, endMs, totalWindows)
		if err != nil {
			return nil, err
		}
		_ = os.Remove(partialTranscriptPath(params.DataDir, ep.ID))
		return saved, nil
	}
	_ = os.Remove(partialTranscriptPath(params.DataDir, ep.ID))
	return []model.PodcastTranscriptCue{}, nil
}

// Helper to ensure errors package is referenced cleanly when needed.
var _ = errors.Is
