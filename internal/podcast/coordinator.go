package podcast

import "sync"

// EpisodeOpKind classifies per-episode resource reservations so downloads,
// progressive transcription, and local transcript imports cannot race on the
// same episode's audio or transcript files.
type EpisodeOpKind int

const (
	// OpDownload covers download workers, enqueue, pause, cancel, remove, and
	// auto-cleanup. Multiple download-side operations may overlap (e.g. a user
	// pausing or removing an active download), so OpDownload is ref-counted.
	OpDownload EpisodeOpKind = iota + 1
	// OpTranscription covers preflight checks through progressive ASR completion.
	// Mutually exclusive with OpDownload, OpImport, and another OpTranscription.
	OpTranscription
	// OpImport covers writing an imported VTT/SRT file to the transcript cache.
	// Mutually exclusive with OpTranscription and another OpImport.
	OpImport
)

type episodeReservation struct {
	downloads     int
	transcription bool
	importing     bool
}

// EpisodeCoordinator is a leaf lock (it never acquires any other lock or runs
// callbacks while held) coordinating per-episode download, transcription, and
// transcript import reservations.
type EpisodeCoordinator struct {
	mu  sync.Mutex
	ops map[string]*episodeReservation
}

// NewEpisodeCoordinator creates an empty per-episode reservation coordinator.
func NewEpisodeCoordinator() *EpisodeCoordinator {
	return &EpisodeCoordinator{ops: make(map[string]*episodeReservation)}
}

// TryAcquire reserves kind on episodeID or returns ErrSubtitleBusy / ErrSubtitleDownloadBusy.
func (c *EpisodeCoordinator) TryAcquire(episodeID string, kind EpisodeOpKind) error {
	if c == nil || episodeID == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ops == nil {
		c.ops = make(map[string]*episodeReservation)
	}
	res := c.ops[episodeID]
	switch kind {
	case OpDownload:
		if res != nil && res.transcription {
			return ErrSubtitleBusy
		}
		if res == nil {
			res = &episodeReservation{}
			c.ops[episodeID] = res
		}
		res.downloads++
		return nil
	case OpTranscription:
		if res != nil {
			if res.downloads > 0 {
				return ErrSubtitleDownloadBusy
			}
			if res.transcription || res.importing {
				return ErrSubtitleBusy
			}
		}
		if res == nil {
			res = &episodeReservation{}
			c.ops[episodeID] = res
		}
		res.transcription = true
		return nil
	case OpImport:
		if res != nil && (res.transcription || res.importing) {
			return ErrSubtitleBusy
		}
		if res == nil {
			res = &episodeReservation{}
			c.ops[episodeID] = res
		}
		res.importing = true
		return nil
	default:
		return nil
	}
}

// Release frees a previously acquired reservation of kind on episodeID.
func (c *EpisodeCoordinator) Release(episodeID string, kind EpisodeOpKind) {
	if c == nil || episodeID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	res := c.ops[episodeID]
	if res == nil {
		return
	}
	switch kind {
	case OpDownload:
		if res.downloads > 0 {
			res.downloads--
		}
	case OpTranscription:
		res.transcription = false
	case OpImport:
		res.importing = false
	}
	if res.downloads == 0 && !res.transcription && !res.importing {
		delete(c.ops, episodeID)
	}
}

// IsTranscriptionActive reports whether episodeID currently holds OpTranscription.
func (c *EpisodeCoordinator) IsTranscriptionActive(episodeID string) bool {
	if c == nil || episodeID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	res := c.ops[episodeID]
	return res != nil && res.transcription
}
