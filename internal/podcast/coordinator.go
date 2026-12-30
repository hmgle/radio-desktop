package podcast

import "sync"

type EpisodeOpKind int

const (
	OpDownload EpisodeOpKind = iota + 1
	OpTranscription
	OpImport
)

type episodeReservation struct {
	downloads                int
	transcription, importing bool
}

type EpisodeCoordinator struct {
	mu  sync.Mutex
	ops map[string]episodeReservation
}

func NewEpisodeCoordinator() *EpisodeCoordinator {
	return &EpisodeCoordinator{ops: make(map[string]episodeReservation)}
}

func (c *EpisodeCoordinator) TryAcquire(episodeID string, kind EpisodeOpKind) error {
	if c == nil || episodeID == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ops == nil {
		c.ops = make(map[string]episodeReservation)
	}
	res := c.ops[episodeID]
	switch kind {
	case OpDownload:
		if res.transcription {
			return ErrSubtitleBusy
		}
		res.downloads++
	case OpTranscription:
		if res.downloads > 0 {
			return ErrSubtitleDownloadBusy
		}
		if res.transcription || res.importing {
			return ErrSubtitleBusy
		}
		res.transcription = true
	case OpImport:
		if res.transcription || res.importing {
			return ErrSubtitleBusy
		}
		res.importing = true
	}
	c.ops[episodeID] = res
	return nil
}

func (c *EpisodeCoordinator) Release(episodeID string, kind EpisodeOpKind) {
	if c == nil || episodeID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	res, ok := c.ops[episodeID]
	if !ok {
		return
	}
	switch kind {
	case OpDownload:
		res.downloads = max(0, res.downloads-1)
	case OpTranscription:
		res.transcription = false
	case OpImport:
		res.importing = false
	}
	if res == (episodeReservation{}) {
		delete(c.ops, episodeID)
	} else {
		c.ops[episodeID] = res
	}
}

func (c *EpisodeCoordinator) IsTranscriptionActive(episodeID string) bool {
	if c == nil || episodeID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ops[episodeID].transcription
}
