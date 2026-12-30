package control

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	ProtocolVersion      = 1
	MaxMessageBytes      = 1 << 20
	MaxResponseDataBytes = MaxMessageBytes * 3 / 10
	DefaultAppIdentifier = "com.hmgle.radio-desktop"
	DefaultAppName       = "radio-desktop"
	EnvSocketPath        = "RADIO_DESKTOP_CONTROL_SOCKET"
	EnvAppIdentity       = "RADIO_DESKTOP_IDENTITY"
)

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
	CodeRateLimited           = "rate_limited"
	CodeInvalidFeed           = "invalid_feed"
	CodeNoPublicFeed          = "no_public_feed"
	CodeExpiredToken          = "expired_token"
)

type Transport interface {
	Endpoint() string
	Listen() (net.Listener, func(), error)
	Dial(ctx context.Context) (net.Conn, error)
}

type Identity struct {
	Identifier, Name string
}

func DefaultIdentity() Identity { return Identity{Identifier: DefaultAppIdentifier, Name: DefaultAppName} }

type DispatchMode string

const (
	DispatchNone DispatchMode = ""
	DispatchCTL  DispatchMode = "ctl"
	DispatchMCP  DispatchMode = "mcp"
)

func ShouldDispatch(args []string) (DispatchMode, []string) {
	if len(args) == 0 {
		return DispatchNone, nil
	}
	if strings.TrimSuffix(strings.ToLower(filepath.Base(args[0])), ".exe") == "radioctl" {
		if len(args) >= 2 && args[1] == "mcp" {
			return DispatchMCP, args[2:]
		}
		return DispatchCTL, args[1:]
	}
	if len(args) >= 2 {
		if args[1] == "ctl" {
			return DispatchCTL, args[2:]
		}
		if args[1] == "mcp" {
			return DispatchMCP, args[2:]
		}
	}
	return DispatchNone, nil
}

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

func NewError(code, msg string) *APIError { return &APIError{Code: code, Message: msg} }
func invalidArgument(msg string) error    { return NewError(CodeInvalidArgument, msg) }
func ErrorCode(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code != "" {
		return apiErr.Code
	}
	return CodeInternalError
}

type Request struct {
	ID              string `json:"id"`
	ProtocolVersion int    `json:"protocolVersion"`
	Method          string `json:"method"`
	Params          any    `json:"params,omitempty"`
}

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

type HelloResult struct {
	ProtocolVersion int      `json:"protocolVersion"`
	AppVersion      string   `json:"appVersion"`
	Capabilities    []string `json:"capabilities"`
}

type PlaybackCapabilities struct {
	CanPlay    bool `json:"canPlay"`
	CanPause   bool `json:"canPause"`
	CanStop    bool `json:"canStop"`
	CanSeek    bool `json:"canSeek"`
	CanSetRate bool `json:"canSetRate"`
}

type PlaybackStatus struct {
	MediaKind    *string              `json:"mediaKind"`
	StationUUID  *string              `json:"stationUuid"`
	EpisodeID    *string              `json:"episodeId"`
	Title        *string              `json:"title"`
	ShowTitle    *string              `json:"showTitle"`
	State        string               `json:"state"`
	PositionMs   *int64               `json:"positionMs"`
	DurationMs   *int64               `json:"durationMs"`
	Rate         *float64             `json:"rate"`
	Volume       *int                 `json:"volume"`
	Muted        *bool                `json:"muted"`
	Capabilities PlaybackCapabilities `json:"capabilities"`
	SessionID    *uint64              `json:"sessionId"`
	RequestID    *string              `json:"requestId,omitempty"`
	SampledAt    string               `json:"sampledAt"`
	Source       string               `json:"source,omitempty"`
}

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

type VolumeCommandParams struct {
	Volume            *int    `json:"volume"`
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
}

type MuteCommandParams struct {
	Muted             *bool   `json:"muted"`
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
}

type PlaybackCommandResult struct {
	Accepted  bool            `json:"accepted"`
	RequestID string          `json:"requestId,omitempty"`
	Status    *PlaybackStatus `json:"status,omitempty"`
}

type PageMeta struct {
	Total   int  `json:"total"`
	Offset  int  `json:"offset"`
	Limit   int  `json:"limit"`
	HasMore bool `json:"has_more"`
}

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

type StationPage struct {
	PageMeta
	Items []StationSummary `json:"items"`
}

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

type EpisodePage struct {
	PageMeta
	Items []EpisodeSummary `json:"items"`
}

type SearchParams struct {
	Query  string `json:"query,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type FavoriteMutationParams struct{ StationUUID string `json:"stationUuid"` }
type FavoriteMutationResult struct {
	StationUUID string `json:"stationUuid"`
	Favorite    bool   `json:"favorite"`
}
type QueueMutationParams struct {
	EpisodeID string `json:"episodeId"`
	ToIndex   *int   `json:"toIndex,omitempty"`
}
type QueueMutationResult struct {
	EpisodeID string `json:"episodeId"`
	Action    string `json:"action"`
	Total     int    `json:"total"`
}

type DownloadSummary struct {
	EpisodeID        string `json:"episodeId"`
	FeedID           string `json:"feedId,omitempty"`
	Title            string `json:"title,omitempty"`
	FeedTitle        string `json:"feedTitle,omitempty"`
	State            string `json:"state"`
	Bytes            int64  `json:"bytes"`
	TotalBytes       int64  `json:"totalBytes,omitempty"`
	BytesPerSecond   int64  `json:"bytesPerSecond,omitempty"`
	OfflineAvailable bool   `json:"offlineAvailable"`
	Error            string `json:"error,omitempty"`
}

type DownloadPage struct {
	PageMeta
	Items []DownloadSummary `json:"items"`
}

type DownloadListParams struct {
	State  string `json:"state,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}

type DownloadEpisodeParams struct{ EpisodeID string `json:"episodeId"` }

type DownloadMutationResult struct {
	EpisodeID string          `json:"episodeId"`
	Action    string          `json:"action"`
	Changed   bool            `json:"changed"`
	Download  DownloadSummary `json:"download"`
}

type TranscriptQueryParams struct {
	EpisodeID string `json:"episodeId,omitempty"`
	FromMs    *int64 `json:"fromMs,omitempty"`
	ToMs      *int64 `json:"toMs,omitempty"`
	AroundMs  *int64 `json:"aroundMs,omitempty"`
	WindowMs  *int64 `json:"windowMs,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

func IsValidDownloadStateFilter(state string) bool {
	switch strings.TrimSpace(state) {
	case "", "queued", "downloading", "paused", "cancelled", "failed", "complete", "stale":
		return true
	}
	return false
}

var (
	httpStatusCodeRe      = regexp.MustCompile(`(?i)(?:radio:podcastHTTP\s*:\s*|\bHTTP\s*[: ]+)(\d{3})\b`)
	downloadErrorPatterns = []struct {
		needles []string
		summary string
	}{
		{[]string{"podcastinsufficientspace", "no space left on device", "disk full"}, "insufficient disk space"},
		{[]string{"podcaststoragelimitexceeded"}, "podcast storage limit exceeded"},
		{[]string{"podcastinvalidaudio"}, "downloaded file is not valid audio"},
		{[]string{"podcastinvalidurl"}, "invalid episode media URL"},
		{[]string{"podcastsubtitlebusy"}, "episode transcription is in progress"},
		{[]string{"permission denied", "access is denied"}, "local storage permission denied"},
		{[]string{"read-only file system"}, "local storage is read-only"},
		{[]string{"no such file or directory", "cannot find the file", "cannot find the path"}, "local storage file missing"},
		{[]string{"directory not empty", "is a directory", "not empty"}, "local storage cleanup failed"},
		{[]string{"deadline exceeded", "i/o timeout", "timed out", "timeout"}, "download timed out"},
		{[]string{"context canceled"}, "request canceled"},
		{[]string{"tls:", "x509:", "certificate"}, "TLS connection failed"},
		{[]string{"redirect"}, "invalid redirect"},
		{[]string{"no such host", "lookup ", "dial tcp", "connection refused", "connection reset", "broken pipe", "unexpected eof", "eof"}, "network transfer failed"},
	}
)

func SanitizeDownloadError(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if m := httpStatusCodeRe.FindStringSubmatch(s); len(m) == 2 {
		return "HTTP " + m[1]
	}
	lower := strings.ToLower(s)
	for _, r := range downloadErrorPatterns {
		for _, n := range r.needles {
			if strings.Contains(lower, n) {
				return r.summary
			}
		}
	}
	return "download failed"
}

func ParseSignedOffsetMs(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if len(s) < 2 || (s[0] != '+' && s[0] != '-') {
		return 0, invalidArgument(fmt.Sprintf("relative seek offset %q must start with '+' or '-'", raw))
	}
	ms, err := parseUnsignedDurationMs(s[1:])
	if err != nil {
		return 0, invalidArgument(fmt.Sprintf("invalid relative seek offset %q: %v", raw, err))
	}
	if s[0] == '-' {
		return -ms, nil
	}
	return ms, nil
}

func ParsePositionMs(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" || s[0] == '-' || s[0] == '+' {
		return 0, invalidArgument(fmt.Sprintf("invalid absolute position %q", raw))
	}
	var ms int64
	var err error
	if strings.Contains(s, ":") {
		ms, err = parseColonTimestampMs(s)
	} else {
		ms, err = parseUnsignedDurationMs(s)
	}
	if err != nil {
		return 0, invalidArgument(fmt.Sprintf("invalid position %q: %v", raw, err))
	}
	return ms, nil
}

func parseUnsignedDurationMs(s string) (int64, error) {
	if s == "" {
		return 0, errors.New("empty duration")
	}
	if isPlainNumber(s) {
		sec, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 || sec > 365*24*3600 {
			return 0, errors.New("out of range")
		}
		return int64(math.Round(sec * 1000)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 || d > 365*24*time.Hour {
		return 0, errors.New("expected seconds or Go duration")
	}
	return d.Milliseconds(), nil
}

func parseColonTimestampMs(s string) (int64, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 && len(parts) != 3 {
		return 0, errors.New("expected MM:SS or HH:MM:SS")
	}
	var hours, mins int64
	secIdx := len(parts) - 1
	if len(parts) == 2 {
		m, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || m < 0 || m > 365*24*60 {
			return 0, errors.New("invalid minutes")
		}
		mins = m
	} else {
		h, err := strconv.ParseInt(parts[0], 10, 64)
		m, merr := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || h < 0 || h > 9999 || merr != nil || m < 0 || m >= 60 {
			return 0, errors.New("invalid hours or minutes")
		}
		hours, mins = h, m
	}
	sec, err := strconv.ParseFloat(parts[secIdx], 64)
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
	dots, digits := 0, 0
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= '0' && c <= '9' {
			digits++
		} else if c == '.' && dots == 0 {
			dots++
		} else {
			return false
		}
	}
	return digits > 0
}
