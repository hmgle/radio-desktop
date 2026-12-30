package control

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"radio-desktop/internal/model"
	"radio-desktop/internal/speech"
)

const (
	maxNoteRunes          = 2048
	maxBookmarkPositionMs = 365 * 24 * 60 * 60 * 1000
	MaxBookmarkPage       = 20
	maxEpisodeBatch       = 200
	maxEpisodeIDBytes     = 256
	maxSleepTimerMinutes  = 1440
)

type EpisodeSearchParams struct {
	SearchParams
	FeedID         string `json:"feedId,omitempty"`
	View           string `json:"view,omitempty"`
	Status         string `json:"status,omitempty"`
	DownloadedOnly bool   `json:"downloadedOnly,omitempty"`
}

func (p EpisodeSearchParams) Method() string {
	if p.FeedID != "" || p.View != "" || p.Status != "" || p.DownloadedOnly {
		return "episodes.query"
	}
	return "episodes.search"
}

func (p EpisodeSearchParams) Validate() error {
	switch p.View {
	case "", "all", "inbox", "continue", "history", "saved":
	default:
		return invalidArgument("invalid view")
	}
	switch p.Status {
	case "", "all", "played", "unplayed", "progress":
	default:
		return invalidArgument("invalid status")
	}
	if p.FeedID != "" && strings.TrimSpace(p.FeedID) == "" {
		return invalidArgument("invalid feedId")
	}
	return nil
}

type LinkParams struct{ Link string `json:"link"` }
type FeedParams struct{ FeedID string `json:"feedId"` }
type EpisodeParams struct{ EpisodeID string `json:"episodeId"` }
type CandidateParams struct{ CandidateID string `json:"candidateId"` }
type PreviewParams struct{ PreviewID string `json:"previewId"` }
type DiscoverParams struct{ URL string `json:"url"` }
type SpeechModelParams struct{ ModelID *string `json:"modelId,omitempty"` }
type SettingsParams struct{ Patch model.SettingsPatch `json:"patch"` }
type SleepCancelParams struct{ ExpectedGeneration *uint64 `json:"expectedGeneration,omitempty"` }
type BookmarkDeleteParams struct{ BookmarkID string `json:"bookmarkId"` }
type EpisodeDismissInboxParams struct{ EpisodeIDs []string `json:"episodeIds"` }
type SpeechModels struct{ Items []SpeechModel `json:"items"` }
type BookmarkRequest interface{ Validate() error }
type LibraryOpRequest interface{ Validate() error }

type LinkMatch struct {
	Kind        string `json:"kind"`
	Matched     bool   `json:"matched"`
	FeedID      string `json:"feedId,omitempty"`
	EpisodeID   string `json:"episodeId,omitempty"`
	StationUUID string `json:"stationUuid,omitempty"`
	StartAtMs   *int64 `json:"startAtMs,omitempty"`
}

type FeedSummary struct {
	ID                 string `json:"id"`
	Title              string `json:"title"`
	Author             string `json:"author"`
	EpisodeCount       int    `json:"episodeCount"`
	UnplayedCount      int    `json:"unplayedCount"`
	RefreshedAt        string `json:"refreshedAt"`
	InitialSyncPending bool   `json:"initialSyncPending"`
	Subscribed         bool   `json:"subscribed"`
	Error              string `json:"error,omitempty"`
}

type FeedPage struct {
	PageMeta
	Items []FeedSummary `json:"items"`
}

type Chapter struct {
	Title      string `json:"title"`
	PositionMs int64  `json:"positionMs"`
}

type EpisodeDetail struct {
	TranscriptAvailability
	EpisodeSummary
	Description       string    `json:"description"`
	Chapters          []Chapter `json:"chapters"`
	ChaptersTruncated bool      `json:"chaptersTruncated"`
	HasRemoteChapters bool      `json:"hasRemoteChapters"`
}

type DirectoryParams struct {
	Query   string `json:"query"`
	Country string `json:"country,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

type DirectoryShow struct {
	ArtistID    string `json:"artistId,omitempty"`
	ChartRank   int    `json:"chartRank,omitempty"`
	Genre       string `json:"genre,omitempty"`
	CandidateID string `json:"candidateId,omitempty"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	LocalFeedID string `json:"localFeedId,omitempty"`
	Subscribed  bool   `json:"subscribed"`
}

type SampleEpisode struct {
	PlaybackID        string `json:"playbackId,omitempty"`
	Title             string `json:"title"`
	DurationMs        int64  `json:"durationMs"`
	Published         string `json:"published"`
	PossibleDuplicate bool   `json:"possibleDuplicate,omitempty"`
	LocalEpisodeID    string `json:"localEpisodeId,omitempty"`
}

type DirectoryEpisode struct {
	SampleEpisode
	Show        DirectoryShow `json:"show"`
	Description string        `json:"description"`
}

type DirectoryResult struct {
	Country        string             `json:"country"`
	Warnings       []string           `json:"warnings"`
	PartialFailure bool               `json:"partialFailure"`
	Shows          []DirectoryShow    `json:"shows"`
	Episodes       []DirectoryEpisode `json:"episodes"`
}

type PreviewResult struct {
	PreviewID          string          `json:"previewId,omitempty"`
	Title              string          `json:"title"`
	Author             string          `json:"author"`
	Description        string          `json:"description"`
	Source             string          `json:"source"`
	RSSStatus          string          `json:"rssStatus"`
	Subscribable       bool            `json:"subscribable"`
	LocalFeedID        string          `json:"localFeedId,omitempty"`
	AlreadySubscribed  bool            `json:"alreadySubscribed"`
	Episodes           []SampleEpisode `json:"episodes"`
	SampleEpisodeCount int             `json:"sampleEpisodeCount"`
	EpisodesTruncated  bool            `json:"episodesTruncated"`
	EpisodesCap        int             `json:"episodesCap"`
	LatestPublished    string          `json:"latestPublished"`
}

type SubscriptionResult struct {
	Action             string      `json:"action"`
	Changed            bool        `json:"changed"`
	FeedID             string      `json:"feedId"`
	Subscribed         bool        `json:"subscribed"`
	InitialSyncPending bool        `json:"initialSyncPending"`
	Feed               FeedSummary `json:"feed"`
}

type PlayEpisodeParams struct {
	EpisodeID         string  `json:"episodeId"`
	StartAtMs         *int64  `json:"startAtMs,omitempty"`
	FromStart         bool    `json:"fromStart,omitempty"`
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
	IfIdle            bool    `json:"ifIdle,omitempty"`
}

func (p PlayEpisodeParams) Validate() error {
	if strings.TrimSpace(p.EpisodeID) == "" || (p.FromStart && p.StartAtMs != nil) {
		return invalidArgument("invalid episodeId or conflicting fromStart/startAtMs")
	}
	return validatePlayPosition(p.ExpectedSessionID, p.StartAtMs)
}

func validatePlayPosition(session *uint64, start *int64) error {
	if start != nil && (*start < 0 || *start > 1<<53-1) {
		return invalidArgument("invalid start position")
	}
	if session != nil && (*session == 0 || *session > 1<<53-1) {
		return invalidArgument("invalid session id")
	}
	return nil
}

type TranscriptSearchParams struct {
	SearchParams
	FeedID      string   `json:"feedId,omitempty"`
	EpisodeIDs  []string `json:"episodeIds,omitempty"`
	Scope       string   `json:"scope,omitempty"`
	MaxEpisodes int      `json:"maxEpisodes,omitempty"`
}

type TranscriptHit struct {
	EpisodeID    string `json:"episodeId"`
	FeedID       string `json:"feedId"`
	FeedTitle    string `json:"feedTitle"`
	EpisodeTitle string `json:"episodeTitle"`
	StartMs      int64  `json:"startMs"`
	EndMs        int64  `json:"endMs"`
	Text         string `json:"text"`
	Source       string `json:"source"`
}

type TranscriptMatches struct {
	PageMeta
	Items              []TranscriptHit `json:"items"`
	ScannedEpisodes    int             `json:"scannedEpisodes"`
	MatchedEpisodes    int             `json:"matchedEpisodes"`
	UncachedEpisodes   int             `json:"uncachedEpisodes"`
	PartialEpisodes    int             `json:"partialEpisodes"`
	UnreadableEpisodes int             `json:"unreadableEpisodes"`
	Truncated          bool            `json:"truncated"`
}

type Bookmark struct {
	ID         string `json:"id"`
	EpisodeID  string `json:"episodeId"`
	PositionMs int64  `json:"positionMs"`
	Note       string `json:"note"`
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

func validateNote(note string) error {
	if !utf8.ValidString(note) || utf8.RuneCountInString(note) > maxNoteRunes {
		return invalidArgument("note must be valid UTF-8 and at most 2048 characters")
	}
	return nil
}

func (p BookmarkListParams) Validate() error {
	if strings.TrimSpace(p.EpisodeID) == "" || (p.Limit != nil && (*p.Limit < 1 || *p.Limit > MaxBookmarkPage)) || p.Offset < 0 {
		return invalidArgument("episodeId and valid pagination required")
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

func validateEpisodeIDBatch(ids []string) error {
	if len(ids) == 0 || len(ids) > maxEpisodeBatch {
		return invalidArgument("episodeIds must contain between 1 and 200 episode IDs")
	}
	for _, id := range ids {
		if t := strings.TrimSpace(id); t == "" || len(t) > maxEpisodeIDBytes {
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
func (p EpisodeDismissInboxParams) Validate() error { return validateEpisodeIDBatch(p.EpisodeIDs) }

type SleepTimerStatus struct {
	Mode        string `json:"mode"`
	DeadlineMs  *int64 `json:"deadlineMs,omitempty"`
	RemainingMs *int64 `json:"remainingMs,omitempty"`
	Generation  uint64 `json:"generation"`
	Expired     bool   `json:"expired"`
}
type SleepSetParams struct {
	Minutes           *int    `json:"minutes,omitempty"`
	EndOfEpisode      bool    `json:"endOfEpisode,omitempty"`
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
}
type SleepMutationResult struct {
	Action  string           `json:"action"`
	Changed bool             `json:"changed"`
	Timer   SleepTimerStatus `json:"timer"`
}

func (p SleepSetParams) Validate() error {
	hasMin := p.Minutes != nil
	if hasMin == p.EndOfEpisode {
		return invalidArgument("set either minutes (1..1440) or endOfEpisode=true")
	}
	if hasMin && (*p.Minutes < 1 || *p.Minutes > maxSleepTimerMinutes || p.ExpectedSessionID != nil) {
		return invalidArgument("invalid minutes or expectedSessionId")
	}
	if p.ExpectedSessionID != nil && *p.ExpectedSessionID == 0 {
		return invalidArgument("expectedSessionId must be positive")
	}
	return nil
}

func (p SpeechModelParams) validate(method string) error {
	if p.ModelID == nil && method == "speech.model.prepare" {
		return nil
	}
	if p.ModelID == nil || speech.ValidateModel(*p.ModelID) != nil {
		return invalidArgument("modelId must identify a selectable speech model")
	}
	return nil
}

type SpeechTask struct {
	TaskID     uint64 `json:"taskId"`
	Revision   uint64 `json:"revision"`
	Kind       string `json:"kind"`
	ModelID    string `json:"modelId,omitempty"`
	Running    bool   `json:"running"`
	Stage      string `json:"stage"`
	DoneBytes  int64  `json:"doneBytes"`
	TotalBytes int64  `json:"totalBytes"`
	ErrorCode  string `json:"errorCode,omitempty"`
}
type SpeechStatus struct {
	Platform          string `json:"platform"`
	PlatformSupported bool   `json:"platformSupported"`
	FfmpegOK          bool   `json:"ffmpegOk"`
	RuntimeOK         bool   `json:"runtimeOk"`
	RuntimeUnchecked  bool   `json:"runtimeUnchecked"`
	ModelID           string `json:"modelId"`
	ModelOK           bool   `json:"modelOk"`
	Ready             bool   `json:"ready"`
}
type SpeechModel struct {
	ID        string   `json:"id"`
	Present   bool     `json:"present"`
	Bytes     int64    `json:"bytes"`
	Languages []string `json:"languages"`
}
type TranscriptAvailability struct {
	TranscriptCoverage string `json:"transcriptCoverage"`
	TranscriptSource   string `json:"transcriptSource,omitempty"`
	HasFeedTranscript  bool   `json:"hasFeedTranscript"`
}
type TranscriptionStatus struct {
	TranscriptAvailability
	EpisodeID      string `json:"episodeId"`
	Status         string `json:"status"`
	BusyElsewhere  bool   `json:"busyElsewhere"`
	PositionMs     int64  `json:"positionMs"`
	CoveredWindows int    `json:"coveredWindows"`
	TotalWindows   int    `json:"totalWindows"`
	CueCount       int    `json:"cueCount"`
	ErrorCode      string `json:"errorCode,omitempty"`
}
type TranscriptionResult struct {
	EpisodeID string `json:"episodeId"`
	Action    string `json:"action"`
	Changed   bool   `json:"changed"`
}
type ChartParams struct {
	Country  string `json:"country,omitempty"`
	Category string `json:"category,omitempty"`
	Limit    int    `json:"limit"`
	Random   bool   `json:"random,omitempty"`
}
type ChannelParams struct {
	ArtistID string `json:"artistId"`
	Country  string `json:"country,omitempty"`
	Limit    int    `json:"limit"`
}
type FacetParams struct {
	Prefix string `json:"prefix,omitempty"`
	Source string `json:"source,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Offset int    `json:"offset,omitempty"`
}
type CustomStationParams struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Homepage string `json:"homepage,omitempty"`
}
type PlayGuards struct {
	ExpectedSessionID *uint64 `json:"expectedSessionId,omitempty"`
	IfIdle            bool    `json:"ifIdle,omitempty"`
}
type StreamParams struct {
	PlayGuards
	URL string `json:"url"`
}
type TransientParams struct {
	PlayGuards
	model.PodcastTransientEpisode
}
type PlaybackIDParams struct {
	PlayGuards
	PlaybackID string `json:"playbackId"`
	StartAtMs  *int64 `json:"startAtMs,omitempty"`
}
type FeedMaintenanceParams struct {
	FeedID string                          `json:"feedId,omitempty"`
	Patch  *model.PodcastShowSettingsPatch `json:"patch,omitempty"`
}

func validStreamURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	}
	return true
}

func validateBrowse(params any) error {
	var limit int
	switch p := params.(type) {
	case *DiscoverParams:
		if p.URL = strings.TrimSpace(p.URL); !validStreamURL(p.URL) {
			return invalidArgument("expected HTTP(S) page or feed URL")
		}
		return nil
	case *ChartParams:
		limit = p.Limit
	case *ChannelParams:
		if p.ArtistID = strings.TrimSpace(p.ArtistID); p.ArtistID == "" || strings.Trim(p.ArtistID, "0123456789") != "" {
			return invalidArgument("expected numeric artistId")
		}
		limit = p.Limit
	default:
		return nil
	}
	if limit < 1 || limit > 100 {
		return invalidArgument("expected limit 1..100")
	}
	return nil
}

func (p *FeedMaintenanceParams) validate(method string, rawPatch json.RawMessage) error {
	if strings.TrimSpace(p.FeedID) == "" && !(method == "feeds.refresh" && p.FeedID == "") {
		return invalidArgument("feedId is required")
	}
	if method == "feeds.settings.update" {
		p.Patch = &model.PodcastShowSettingsPatch{}
		if err := decodePatch(rawPatch, p.Patch); err != nil {
			return err
		}
		var cfg model.PodcastShowSettings
		p.Patch.Apply(&cfg)
		if cfg.Validate() != nil {
			return invalidArgument("invalid show setting")
		}
	}
	return nil
}

func patchSchema[T any]() map[string]any {
	t := reflect.TypeFor[T]()
	props := make(map[string]any, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		typ := f.Type
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		kind := map[reflect.Kind]string{reflect.Bool: "boolean", reflect.Int: "integer", reflect.String: "string", reflect.Float64: "number"}[typ.Kind()]
		if kind == "" || key == "" {
			panic("unsupported setting " + f.Name)
		}
		props[key] = map[string]any{"type": kind}
	}
	return map[string]any{"type": "object", "properties": props, "additionalProperties": false, "minProperties": 1}
}

var (
	showPatchSchema     = patchSchema[model.PodcastShowSettingsPatch]()
	settingsPatchSchema = patchSchema[model.SettingsPatch]()
)
