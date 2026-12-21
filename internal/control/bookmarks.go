package control

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const (
	maxNoteRunes          = 2048
	maxBookmarkPositionMs = 365 * 24 * 60 * 60 * 1000
	// Leave room for six-byte JSON escapes and the MCP text copy.
	maxBookmarkPage = 40
)

type Bookmark struct {
	ID            string `json:"id"`
	EpisodeID     string `json:"episodeId"`
	PositionMs    int64  `json:"positionMs"`
	Note          string `json:"note"`
	NoteRedacted  bool   `json:"noteRedacted"`
	NoteTruncated bool   `json:"noteTruncated"`
}

type BookmarkPage struct {
	PageMeta
	Items []Bookmark `json:"items"`
}

type BookmarkResult struct {
	Action     string    `json:"action"`
	Changed    bool      `json:"changed"`
	Bookmark   *Bookmark `json:"bookmark,omitempty"`
	BookmarkID string    `json:"bookmarkId,omitempty"`
	EpisodeID  string    `json:"episodeId,omitempty"`
}

type BookmarkListParams struct {
	EpisodeID string `json:"episodeId"`
	Limit     *int   `json:"limit,omitempty"`
	Offset    int    `json:"offset,omitempty"`
}
type BookmarkAddParams struct {
	EpisodeID      string `json:"episodeId"`
	PositionMs     *int64 `json:"positionMs"`
	Note           string `json:"note,omitempty"`
	AllowDuplicate bool   `json:"allowDuplicate,omitempty"`
}
type BookmarkEditParams struct {
	BookmarkID string  `json:"bookmarkId"`
	Note       *string `json:"note"`
}
type BookmarkDeleteParams struct {
	BookmarkID string `json:"bookmarkId"`
}

type BookmarkRequest interface {
	Validate() error
}

func (p BookmarkListParams) Validate() error {
	if strings.TrimSpace(p.EpisodeID) == "" || p.Limit != nil && (*p.Limit < 1 || *p.Limit > maxBookmarkPage) || p.Offset < 0 {
		return invalidArgument("episodeId and valid pagination required")
	}
	return nil
}

func validateNote(note string) error {
	if !utf8.ValidString(note) || utf8.RuneCountInString(note) > maxNoteRunes {
		return invalidArgument("note must be valid UTF-8 and at most 2048 characters")
	}
	return nil
}

func (p BookmarkAddParams) Validate() error {
	if strings.TrimSpace(p.EpisodeID) == "" || p.PositionMs == nil || *p.PositionMs < 0 || *p.PositionMs > maxBookmarkPositionMs {
		return invalidArgument("episodeId and valid positionMs required")
	}
	return validateNote(p.Note)
}

func (p BookmarkEditParams) Validate() error {
	if strings.TrimSpace(p.BookmarkID) == "" || p.Note == nil {
		return invalidArgument("bookmarkId and note required")
	}
	return validateNote(*p.Note)
}

func (p BookmarkDeleteParams) Validate() error {
	if strings.TrimSpace(p.BookmarkID) == "" {
		return invalidArgument("bookmarkId required")
	}
	return nil
}

// DecodeBookmarkRequest enforces the same per-method fields and bounds for
// both direct IPC and MCP, before missing values could become zero values.
func DecodeBookmarkRequest(method string, raw json.RawMessage) (BookmarkRequest, error) {
	var p BookmarkRequest
	switch method {
	case "bookmarks.list":
		p = &BookmarkListParams{}
	case "bookmarks.add":
		p = &BookmarkAddParams{}
	case "bookmarks.edit":
		p = &BookmarkEditParams{}
	case "bookmarks.delete":
		p = &BookmarkDeleteParams{}
	default:
		return nil, NewError(CodeUnsupported, "unsupported bookmark method")
	}
	if err := DecodeParams(raw, p); err != nil {
		return nil, err
	}
	return p, p.Validate()
}
