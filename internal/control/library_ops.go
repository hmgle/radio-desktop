package control

import (
	"encoding/json"
	"strings"
)

const (
	maxEpisodeBatch   = 200
	maxEpisodeIDBytes = 256
)

type EpisodeSaveParams struct {
	EpisodeID string `json:"episodeId"`
	Saved     *bool  `json:"saved"`
}

type EpisodeSaveResult struct {
	EpisodeID string `json:"episodeId"`
	Saved     bool   `json:"saved"`
	Changed   bool   `json:"changed"`
}

type EpisodeMarkParams struct {
	EpisodeIDs []string `json:"episodeIds"`
	Played     *bool    `json:"played"`
}

type EpisodeMarkResult struct {
	Played     bool     `json:"played"`
	Requested  int      `json:"requested"`
	Updated    int      `json:"updated"`
	Changed    bool     `json:"changed"`
	MissingIDs []string `json:"missingIds,omitempty"`
}

type EpisodeDismissInboxParams struct {
	EpisodeIDs []string `json:"episodeIds"`
}

type EpisodeDismissInboxResult struct {
	Requested  int      `json:"requested"`
	Dismissed  int      `json:"dismissed"`
	Changed    bool     `json:"changed"`
	MissingIDs []string `json:"missingIds,omitempty"`
}

type QueueClearResult struct {
	Action  string `json:"action"`
	Cleared int    `json:"cleared"`
	Changed bool   `json:"changed"`
	Total   int    `json:"total"`
}

type LibraryOpRequest interface {
	Validate() error
}

func validateEpisodeIDBatch(ids []string) error {
	if len(ids) == 0 || len(ids) > maxEpisodeBatch {
		return invalidArgument("episodeIds must contain between 1 and 200 episode IDs")
	}
	for _, id := range ids {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || len(trimmed) > maxEpisodeIDBytes {
			return invalidArgument("episodeIds must contain non-empty IDs up to 256 bytes")
		}
	}
	return nil
}

func (p EpisodeSaveParams) Validate() error {
	if strings.TrimSpace(p.EpisodeID) == "" || p.Saved == nil {
		return invalidArgument("episodeId and saved are required")
	}
	return nil
}

func (p EpisodeMarkParams) Validate() error {
	if p.Played == nil {
		return invalidArgument("played is required")
	}
	return validateEpisodeIDBatch(p.EpisodeIDs)
}

func (p EpisodeDismissInboxParams) Validate() error {
	return validateEpisodeIDBatch(p.EpisodeIDs)
}

// DecodeLibraryOpRequest decodes and validates strict parameters for library
// mutation RPCs.
func DecodeLibraryOpRequest(method string, raw json.RawMessage) (LibraryOpRequest, error) {
	var p LibraryOpRequest
	switch method {
	case "episodes.save":
		p = &EpisodeSaveParams{}
	case "episodes.mark":
		p = &EpisodeMarkParams{}
	case "episodes.dismiss_inbox":
		p = &EpisodeDismissInboxParams{}
	default:
		return nil, NewError(CodeUnsupported, "unsupported library operation")
	}
	if err := DecodeParams(raw, p); err != nil {
		return nil, err
	}
	return p, p.Validate()
}
