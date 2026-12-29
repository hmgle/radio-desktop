package podcast

import "sync"

// EpisodeOpKind classifies per-episode resource reservations so downloads,
// progressive transcription, and local transcript imports cannot race.
type EpisodeOpKind int

const (
	OpDownload EpisodeOpKind = iota + 1
	OpTranscription
	OpImport
)

type episodeReservation struct {
	downloads     int
	transcription bool
	importing     bool
}

// EpisodeCoordinator is a leaf lock coordinating per-episode download,
// transcription, and transcript import reservations.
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
	ensure := func() *episodeReservation {
		if res == nil {
			res = &episodeReservation{}
			c.ops[episodeID] = res
		}
		return res
	}
	switch kind {
	case OpDownload:
		if res != nil && res.transcription {
			return ErrSubtitleBusy
		}
		ensure().downloads++
	case OpTranscription:
		if res != nil {
			if res.downloads > 0 {
				return ErrSubtitleDownloadBusy
			}
			if res.transcription || res.importing {
				return ErrSubtitleBusy
			}
		}
		ensure().transcription = true
	case OpImport:
		if res != nil && (res.transcription || res.importing) {
			return ErrSubtitleBusy
		}
		ensure().importing = true
	}
	return nil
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
