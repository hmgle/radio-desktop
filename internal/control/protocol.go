// Package control implements Radio Desktop's local IPC transport, versioned
// control protocol, CLI client (`radio-desktop ctl` / `radioctl`), and stdio
// MCP bridge (`radio-desktop mcp`).
package control

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ProtocolVersion is bumped on breaking wire-format changes.
const ProtocolVersion = 1

// MaxMessageBytes bounds one line-delimited JSON IPC frame.
const MaxMessageBytes = 1 << 20 // 1 MiB

// MaxResponseDataBytes leaves space for MCP's structured and escaped text copies.
const MaxResponseDataBytes = MaxMessageBytes * 3 / 10

// Stable machine-readable error codes shared by IPC, CLI, and MCP.
const (
	CodeNotRunning            = "not_running"
	CodeVersionMismatch       = "version_mismatch"
	CodeNotReady              = "not_ready"
	CodeUnsupported           = "unsupported"
	CodeStaleSession          = "stale_session"
	CodeBusySpeech            = "busy_speech"
	CodeIntegrityFailed       = "integrity_failed"
	CodeInsufficientSpace     = "insufficient_space"
	CodeBusyPlaying           = "busy_playing"
	CodeFeedTranscriptMissing = "feed_transcript_missing"
	CodeFeedTranscriptFailed  = "feed_transcript_failed"
	CodeTranscriptUnreadable  = "transcript_unreadable"
	CodeBusyDownloading       = "busy_downloading"
	CodeBusyTranscribing      = "busy_transcribing"
	CodeInvalidArgument       = "invalid_argument"
	CodeInvalidTimeRange      = "invalid_time_range"
	CodeNotFound              = "not_found"
	CodeTimeout               = "timeout"
	CodeInternalError         = "internal_error"
	CodeFeedConflict          = "feed_conflict"
	CodeResponseTooLarge      = "response_too_large"
)

// APIError is a structured protocol error returned across IPC, CLI, and MCP.
type APIError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Params  map[string]any `json:"params,omitempty"`
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// NewError creates a typed APIError.
func NewError(code, msg string) *APIError {
	return &APIError{Code: code, Message: msg}
}

// ErrorCode extracts the stable error code from err, defaulting to internal_error.
func ErrorCode(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code != "" {
		return apiErr.Code
	}
	return CodeInternalError
}

// Request is one line-delimited JSON RPC frame sent from client to server.
type Request struct {
	ID              string `json:"id"`
	ProtocolVersion int    `json:"protocolVersion"`
	Method          string `json:"method"`
	Params          any    `json:"params,omitempty"`
}

// Response is one line-delimited JSON RPC frame sent from server to client.
type Response struct {
	ID              string    `json:"id,omitempty"`
	ProtocolVersion int       `json:"protocolVersion"`
	AppVersion      string    `json:"appVersion,omitempty"`
	Capabilities    []string  `json:"capabilities,omitempty"`
	OK              bool      `json:"ok"`
	Data            any       `json:"data,omitempty"`
	Error           *APIError `json:"error,omitempty"`
	Stream          bool      `json:"stream,omitempty"`
	Done            bool      `json:"done,omitempty"`
}

// HelloResult describes server identity and supported capabilities.
type HelloResult struct {
	ProtocolVersion int      `json:"protocolVersion"`
	AppVersion      string   `json:"appVersion"`
	Capabilities    []string `json:"capabilities"`
}

// PlaybackCapabilities reports which playback controls are currently valid.
type PlaybackCapabilities struct {
	CanPlay    bool `json:"canPlay"`
	CanPause   bool `json:"canPause"`
	CanStop    bool `json:"canStop"`
	CanSeek    bool `json:"canSeek"`
	CanSetRate bool `json:"canSetRate"`
}

// PlaybackStatus is the normalized live playback snapshot returned by `status`
// and `get_playback`. Unknown values are serialized as JSON null.
type PlaybackStatus struct {
	MediaKind    *string              `json:"mediaKind"`
	StationUUID  *string              `json:"stationUuid"`
	EpisodeID    *string              `json:"episodeId"`
	Title        *string              `json:"title"`
	ShowTitle    *string              `json:"showTitle"`
	State        string               `json:"state"` // idle | ready | connecting | playing | paused | failed
	PositionMs   *int64               `json:"positionMs"`
	DurationMs   *int64               `json:"durationMs"`
	Rate         *float64             `json:"rate"`
	Volume       *int                 `json:"volume"`
	Muted        *bool                `json:"muted"`
	Capabilities PlaybackCapabilities `json:"capabilities"`
	SessionID    *uint64              `json:"sessionId"`
	RequestID    *string              `json:"requestId,omitempty"`
	SampledAt    string               `json:"sampledAt"`
	Source       string               `json:"source,omitempty"` // "frontend" | "backend_snapshot"
}

// PlaybackCommandParams holds optional safety guards and arguments for playback controls.
type PlaybackCommandParams struct {
	ExpectedSessionID *uint64  `json:"expectedSessionId,omitempty"`
	IfIdle            bool     `json:"ifIdle,omitempty"`
	DeltaMs           *int64   `json:"deltaMs,omitempty"`
	PositionMs        *int64   `json:"positionMs,omitempty"`
	Rate              *float64 `json:"rate,omitempty"`
	Volume            *int     `json:"volume,omitempty"`
	Muted             *bool    `json:"muted,omitempty"`
	StationUUID       string   `json:"stationUuid,omitempty"`
}

// VolumeCommandParams is the strict payload for playback.volume / set_volume.
type VolumeCommandParams struct {
	Volume            *int    `json:"volume"`
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
}

// MuteCommandParams is the strict payload for playback.mute / set_muted.
type MuteCommandParams struct {
	Muted             *bool   `json:"muted"`
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
}

// PlaybackCommandResult reports the observed state or async acceptance of a playback action.
type PlaybackCommandResult struct {
	Accepted  bool            `json:"accepted"`
	RequestID string          `json:"requestId,omitempty"`
	Status    *PlaybackStatus `json:"status,omitempty"`
}

// PageMeta provides uniform pagination across all read-only list/search endpoints.
type PageMeta struct {
	Total   int  `json:"total"`
	Offset  int  `json:"offset"`
	Limit   int  `json:"limit"`
	HasMore bool `json:"has_more"`
}

// StationSummary is the allowlisted public station metadata returned by CLI/MCP.
// Private stream URLs and local proxy addresses are intentionally omitted.
type StationSummary struct {
	StationUUID string   `json:"stationUuid"`
	Name        string   `json:"name"`
	Country     string   `json:"country,omitempty"`
	CountryCode string   `json:"countryCode,omitempty"`
	Language    string   `json:"language,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Codec       string   `json:"codec,omitempty"`
	Bitrate     int      `json:"bitrate,omitempty"`
	Favorite    bool     `json:"favorite"`
	Custom      bool     `json:"custom,omitempty"`
}

// StationPage is a uniformly paginated list of stations.
type StationPage struct {
	Items   []StationSummary `json:"items"`
	Total   int              `json:"total"`
	Offset  int              `json:"offset"`
	Limit   int              `json:"limit"`
	HasMore bool             `json:"has_more"`
}

// EpisodeSummary is the allowlisted public episode metadata returned by CLI/MCP.
// Enclosure URLs and local file paths are intentionally omitted.
type EpisodeSummary struct {
	EffectiveRate    float64 `json:"effectiveRate"`
	EffectiveStartMs int64   `json:"effectiveStartMs"`
	SkipIntroSec     int     `json:"skipIntroSec"`
	ID               string  `json:"id"`
	FeedID           string  `json:"feedId"`
	Title            string  `json:"title"`
	FeedTitle        string  `json:"feedTitle,omitempty"`
	FeedAuthor       string  `json:"feedAuthor,omitempty"`
	Published        string  `json:"published,omitempty"`
	DurationMs       int64   `json:"durationMs,omitempty"`
	PositionMs       int64   `json:"positionMs"`
	Completed        bool    `json:"completed"`
	Saved            bool    `json:"saved"`
	Queued           bool    `json:"queued"`
	DownloadState    string  `json:"downloadState,omitempty"`
	OfflineAvailable bool    `json:"offlineAvailable,omitempty"`
}

// EpisodePage is a uniformly paginated list of local episodes.
type EpisodePage struct {
	Items   []EpisodeSummary `json:"items"`
	Total   int              `json:"total"`
	Offset  int              `json:"offset"`
	Limit   int              `json:"limit"`
	HasMore bool             `json:"has_more"`
}

// SearchParams configures paginated search or listing queries.
type SearchParams struct {
	Query  string `json:"query,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// FavoriteMutationParams identifies a station to favorite or unfavorite.
type FavoriteMutationParams struct {
	StationUUID string `json:"stationUuid"`
}

// FavoriteMutationResult reports the updated favorite state.
type FavoriteMutationResult struct {
	StationUUID string `json:"stationUuid"`
	Favorite    bool   `json:"favorite"`
}

// QueueMutationParams describes a podcast queue edit.
type QueueMutationParams struct {
	EpisodeID string `json:"episodeId"`
	ToIndex   *int   `json:"toIndex,omitempty"`
}

// QueueMutationResult confirms a queue edit.
type QueueMutationResult struct {
	EpisodeID string `json:"episodeId"`
	Action    string `json:"action"`
	Total     int    `json:"total"`
}

// DownloadSummary is the allowlisted public offline download state returned by
// CLI/MCP. Enclosure URLs and local filesystem paths are intentionally omitted,
// and Error is sanitized so it never discloses URLs or local paths.
type DownloadSummary struct {
	EpisodeID        string `json:"episodeId"`
	FeedID           string `json:"feedId,omitempty"`
	Title            string `json:"title,omitempty"`
	FeedTitle        string `json:"feedTitle,omitempty"`
	State            string `json:"state"` // none | queued | downloading | paused | cancelled | failed | complete | stale
	Bytes            int64  `json:"bytes"`
	TotalBytes       int64  `json:"totalBytes,omitempty"`
	BytesPerSecond   int64  `json:"bytesPerSecond,omitempty"`
	OfflineAvailable bool   `json:"offlineAvailable"`
	Error            string `json:"error,omitempty"`
}

// DownloadPage is a uniformly paginated list of podcast downloads.
type DownloadPage struct {
	Items   []DownloadSummary `json:"items"`
	Total   int               `json:"total"`
	Offset  int               `json:"offset"`
	Limit   int               `json:"limit"`
	HasMore bool              `json:"has_more"`
}

// DownloadListParams configures paginated download listing queries.
type DownloadListParams struct {
	State  string `json:"state,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

// DownloadEpisodeParams identifies a subscribed podcast episode for download
// status lookup or mutation.
type DownloadEpisodeParams struct {
	EpisodeID string `json:"episodeId"`
}

// DownloadMutationResult reports the outcome of an idempotent download action.
type DownloadMutationResult struct {
	EpisodeID string          `json:"episodeId"`
	Action    string          `json:"action"` // enqueued | already_queued | already_downloading | already_complete | paused | already_paused | cancelled | already_cancelled | noop
	Changed   bool            `json:"changed"`
	Download  DownloadSummary `json:"download"`
}

// IsValidDownloadStateFilter reports whether state is a valid downloads.list
// state filter (empty string means all non-removed downloads).
func IsValidDownloadStateFilter(state string) bool {
	switch strings.TrimSpace(state) {
	case "", "queued", "downloading", "paused", "cancelled", "failed", "complete", "stale":
		return true
	default:
		return false
	}
}

var httpStatusCodeRe = regexp.MustCompile(`(?i)(?:radio:podcastHTTP\s*:\s*|\bHTTP\s*[: ]+)(\d{3})\b`)

// SanitizeDownloadError maps an internal download or storage error string into
// a safe public summary that never leaks remote URLs, query parameters,
// hostnames, or local filesystem paths.
func SanitizeDownloadError(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(s)
	if m := httpStatusCodeRe.FindStringSubmatch(s); len(m) == 2 {
		return "HTTP " + m[1]
	}
	switch {
	case strings.Contains(lower, "podcastinsufficientspace") || strings.Contains(lower, "no space left on device") || strings.Contains(lower, "disk full"):
		return "insufficient disk space"
	case strings.Contains(lower, "podcaststoragelimitexceeded"):
		return "podcast storage limit exceeded"
	case strings.Contains(lower, "podcastinvalidaudio"):
		return "downloaded file is not valid audio"
	case strings.Contains(lower, "podcastinvalidurl"):
		return "invalid episode media URL"
	case strings.Contains(lower, "podcastsubtitlebusy"):
		return "episode transcription is in progress"
	case strings.Contains(lower, "permission denied") || strings.Contains(lower, "access is denied"):
		return "local storage permission denied"
	case strings.Contains(lower, "read-only file system"):
		return "local storage is read-only"
	case strings.Contains(lower, "no such file or directory") || strings.Contains(lower, "cannot find the file") || strings.Contains(lower, "cannot find the path"):
		return "local storage file missing"
	case strings.Contains(lower, "directory not empty") || strings.Contains(lower, "is a directory") || strings.Contains(lower, "not empty"):
		return "local storage cleanup failed"
	case strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "i/o timeout") || strings.Contains(lower, "timed out") || strings.Contains(lower, "timeout"):
		return "download timed out"
	case strings.Contains(lower, "context canceled"):
		return "request canceled"
	case strings.Contains(lower, "tls:") || strings.Contains(lower, "x509:") || strings.Contains(lower, "certificate"):
		return "TLS connection failed"
	case strings.Contains(lower, "redirect"):
		return "invalid redirect"
	case strings.Contains(lower, "no such host") || strings.Contains(lower, "lookup ") || strings.Contains(lower, "dial tcp") || strings.Contains(lower, "connection refused") || strings.Contains(lower, "connection reset") || strings.Contains(lower, "broken pipe") || strings.Contains(lower, "unexpected eof") || strings.Contains(lower, "eof"):
		return "network transfer failed"
	default:
		return "download failed"
	}
}

// TranscriptQueryParams requests a bounded, strictly read-only slice over
// already-cached captions for an episode (defaults to the active episode).
type TranscriptQueryParams struct {
	EpisodeID string `json:"episodeId,omitempty"`
	FromMs    *int64 `json:"fromMs,omitempty"`
	ToMs      *int64 `json:"toMs,omitempty"`
	AroundMs  *int64 `json:"aroundMs,omitempty"`
	WindowMs  *int64 `json:"windowMs,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

// ParseSignedOffsetMs parses a required signed relative seek offset such as
// "+15s", "-15s", "+1m30s", "-500ms", or "+30". Unsigned offsets are rejected
// to keep relative `seek` distinct from absolute `seek-to`.
func ParseSignedOffsetMs(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if len(s) < 2 || (s[0] != '+' && s[0] != '-') {
		return 0, NewError(CodeInvalidArgument, fmt.Sprintf("relative seek offset %q must start with '+' or '-' (use seek-to for absolute positions)", raw))
	}
	sign := int64(1)
	if s[0] == '-' {
		sign = -1
	}
	ms, err := parseUnsignedDurationMs(s[1:])
	if err != nil {
		return 0, NewError(CodeInvalidArgument, fmt.Sprintf("invalid relative seek offset %q: %v", raw, err))
	}
	return sign * ms, nil
}

// ParsePositionMs parses an absolute playback position in milliseconds.
// Accepts plain seconds ("90", "90.5"), duration strings ("90s", "1m30s", "500ms"),
// or colon timestamps ("01:30", "01:02:03.5").
func ParsePositionMs(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return 0, NewError(CodeInvalidArgument, fmt.Sprintf("invalid absolute position %q", raw))
	}
	if strings.Contains(s, ":") {
		ms, err := parseColonTimestampMs(s)
		if err != nil {
			return 0, NewError(CodeInvalidArgument, fmt.Sprintf("invalid timestamp %q: %v", raw, err))
		}
		return ms, nil
	}
	ms, err := parseUnsignedDurationMs(s)
	if err != nil {
		return 0, NewError(CodeInvalidArgument, fmt.Sprintf("invalid position %q: %v", raw, err))
	}
	return ms, nil
}

func parseUnsignedDurationMs(s string) (int64, error) {
	if s == "" {
		return 0, errors.New("empty duration")
	}
	// Plain numeric seconds (e.g. "15" or "12.5").
	if isPlainNumber(s) {
		sec, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 || sec > 365*24*3600 {
			return 0, errors.New("out of range")
		}
		return int64(math.Round(sec * 1000)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 || d > 365*24*time.Hour {
		return 0, errors.New("expected seconds or Go duration (e.g. 15s, 1m30s)")
	}
	return d.Milliseconds(), nil
}

func parseColonTimestampMs(s string) (int64, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return 0, errors.New("expected MM:SS or HH:MM:SS")
	}
	var hours, mins int64
	var secStr string
	if len(parts) == 2 {
		m, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || m < 0 || m > 365*24*60 {
			return 0, errors.New("invalid minutes")
		}
		mins = m
		secStr = parts[1]
	} else {
		h, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || h < 0 || h > 9999 {
			return 0, errors.New("invalid hours")
		}
		m, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || m < 0 || m >= 60 {
			return 0, errors.New("invalid minutes")
		}
		hours = h
		mins = m
		secStr = parts[2]
	}
	sec, err := strconv.ParseFloat(secStr, 64)
	if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 || sec >= 60 {
		return 0, errors.New("invalid seconds")
	}
	totalSec := float64(hours*3600+mins*60) + sec
	if totalSec > 365*24*3600 {
		return 0, errors.New("out of range")
	}
	return int64(math.Round(totalSec * 1000)), nil
}

func isPlainNumber(s string) bool {
	dots := 0
	digits := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			digits++
			continue
		}
		if c == '.' && dots == 0 {
			dots++
			continue
		}
		return false
	}
	return digits > 0
}

const (
	CodeRateLimited  = "rate_limited"
	CodeInvalidFeed  = "invalid_feed"
	CodeNoPublicFeed = "no_public_feed"
	CodeExpiredToken = "expired_token"
)
