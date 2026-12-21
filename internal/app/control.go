package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/buildinfo"
	"radio-desktop/internal/control"
	"radio-desktop/internal/model"
	"radio-desktop/internal/podcast"
	"radio-desktop/internal/store"
)

// ControlFrontendRequest is broadcast from Go to the main WebView to execute
// a correlated playback or state-reconciling control action.
type ControlFrontendRequest struct {
	RequestID         string                         `json:"requestId"`
	Method            string                         `json:"method"`
	ExpectedSessionID *uint64                        `json:"expectedSessionId,omitempty"`
	IfIdle            bool                           `json:"ifIdle,omitempty"`
	DeltaMs           *int64                         `json:"deltaMs,omitempty"`
	PositionMs        *int64                         `json:"positionMs,omitempty"`
	Rate              *float64                       `json:"rate,omitempty"`
	Volume            *int                           `json:"volume,omitempty"`
	Muted             *bool                          `json:"muted,omitempty"`
	URL               string                         `json:"url,omitempty"`
	Transient         *model.PodcastTransientEpisode `json:"transient,omitempty"`
	StationUUID       string                         `json:"stationUuid,omitempty"`
	EpisodeID         string                         `json:"episodeId,omitempty"`
	StartAtMs         *int64                         `json:"startAtMs,omitempty"`
	FromStart         bool                           `json:"fromStart,omitempty"`
	ToIndex           *int                           `json:"toIndex,omitempty"`
}

// ControlFrontendResponse is sent back from the main WebView via
// Service.RespondControlRequest to settle a pending ControlFrontendRequest.
type ControlFrontendResponse struct {
	RequestID    string                  `json:"requestId"`
	OK           bool                    `json:"ok"`
	ErrorCode    string                  `json:"errorCode,omitempty"`
	ErrorMessage string                  `json:"errorMessage,omitempty"`
	Accepted     bool                    `json:"accepted,omitempty"`
	Status       *control.PlaybackStatus `json:"status,omitempty"`
}

// EventControlRequest delivers a correlated local-control command to the main page.
var EventControlRequest = mygo.NewEvent[ControlFrontendRequest]("controlRequest")

type pendingControl struct {
	ch        chan ControlFrontendResponse
	broadcast bool
}

type controlBridge struct {
	mu      sync.Mutex
	ready   bool
	seq     atomic.Uint64
	pending map[string]pendingControl

	subMu sync.Mutex
	subs  map[uint64]chan control.PlaybackStatus
	subID uint64

	// Optional hook for tests to intercept frontend requests without a WebView.
	dispatchFn func(ControlFrontendRequest) error
}

func newControlBridge() *controlBridge {
	return &controlBridge{
		pending: make(map[string]pendingControl),
		subs:    make(map[uint64]chan control.PlaybackStatus),
		dispatchFn: func(req ControlFrontendRequest) error {
			return EventControlRequest.Broadcast(req)
		},
	}
}

func (s *Service) ensureControl() *controlBridge {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.control == nil {
		s.control = newControlBridge()
	}
	return s.control
}

// SetControlFrontendReady marks whether the main WebView's control handler is mounted.
func (s *Service) SetControlFrontendReady(ready bool) {
	b := s.ensureControl()
	b.mu.Lock()
	b.ready = ready
	if !ready {
		for id, entry := range b.pending {
			select {
			case entry.ch <- ControlFrontendResponse{
				RequestID:    id,
				OK:           false,
				ErrorCode:    control.CodeNotReady,
				ErrorMessage: "frontend reloaded before command completed",
			}:
			default:
			}
			delete(b.pending, id)
		}
	}
	b.mu.Unlock()
}

// RespondControlRequest settles a pending frontend control request by RequestID.
// Read-only status samples do not broadcast to follow subscribers so polling
// never causes duplicate frames or multi-subscriber amplification.
func (s *Service) RespondControlRequest(resp ControlFrontendResponse) {
	if resp.Status != nil {
		st := *resp.Status
		sanitizePodcastStatus(&st)
		resp.Status = &st
	}
	b := s.ensureControl()
	b.mu.Lock()
	entry, ok := b.pending[resp.RequestID]
	if ok {
		delete(b.pending, resp.RequestID)
	}
	b.mu.Unlock()
	if ok && entry.broadcast && resp.OK && resp.Status != nil {
		s.broadcastControlStatus(*resp.Status)
	}
	if ok {
		select {
		case entry.ch <- resp:
		default:
		}
	}
}

func (s *Service) callFrontendControl(ctx context.Context, req ControlFrontendRequest) (ControlFrontendResponse, error) {
	b := s.ensureControl()
	b.mu.Lock()
	if !b.ready {
		b.mu.Unlock()
		return ControlFrontendResponse{}, control.NewError(control.CodeNotReady, "Radio Desktop frontend is not ready")
	}
	if req.RequestID == "" {
		req.RequestID = fmt.Sprintf("ctl-%d", b.seq.Add(1))
	}
	ch := make(chan ControlFrontendResponse, 1)
	b.pending[req.RequestID] = pendingControl{
		ch:        ch,
		broadcast: req.Method != "status",
	}
	dispatch := b.dispatchFn
	b.mu.Unlock()

	if err := dispatch(req); err != nil {
		b.mu.Lock()
		delete(b.pending, req.RequestID)
		b.mu.Unlock()
		return ControlFrontendResponse{}, control.NewError(control.CodeNotReady, "failed dispatching control request")
	}

	select {
	case resp := <-ch:
		if !resp.OK {
			code := resp.ErrorCode
			if code == "" {
				code = control.CodeInternalError
			}
			msg := resp.ErrorMessage
			if msg == "" {
				msg = code
			}
			return resp, control.NewError(code, msg)
		}
		return resp, nil
	case <-ctx.Done():
		b.mu.Lock()
		delete(b.pending, req.RequestID)
		b.mu.Unlock()
		return ControlFrontendResponse{}, control.NewError(control.CodeTimeout, "timed out waiting for frontend reply")
	case <-s.ctx.Done():
		b.mu.Lock()
		delete(b.pending, req.RequestID)
		b.mu.Unlock()
		return ControlFrontendResponse{}, control.NewError(control.CodeNotRunning, "Radio Desktop is shutting down")
	}
}

func (s *Service) notifyControlStatus() {
	b := s.ensureControl()
	b.subMu.Lock()
	hasSubs := len(b.subs) > 0
	b.subMu.Unlock()
	if !hasSubs {
		return
	}
	s.broadcastControlStatus(s.backendStatusSnapshot())
}

func (s *Service) broadcastControlStatus(st control.PlaybackStatus) {
	b := s.ensureControl()
	b.subMu.Lock()
	for _, ch := range b.subs {
		select {
		case ch <- st:
		default:
			// Drop stale frame and deliver the freshest snapshot.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- st:
			default:
			}
		}
	}
	b.subMu.Unlock()
}

// backendStatusSnapshot builds a fallback PlaybackStatus directly from Go's
// Service + nowPlaying state (used when the WebView is reloading or unavailable).
// Acquires s.np.mu inside s.mu (respecting mu -> np.mu lock hierarchy) so the
// snapshot is atomic across session transitions.
func (s *Service) backendStatusSnapshot() control.PlaybackStatus {
	s.mu.Lock()
	sessionID := s.sessionID
	uuid := s.currentUUID
	epID := s.currentEpisodeID
	transient := s.transientEpisode
	rawState := s.playbackState
	s.np.mu.Lock()
	isPodcast := s.np.isPodcast
	title := s.np.title
	station := s.np.station
	posMs := s.np.position.Milliseconds()
	durMs := s.np.duration.Milliseconds()
	rate := s.np.rate
	npState := s.np.state
	s.np.mu.Unlock()
	s.mu.Unlock()

	state := rawState
	if state == "" {
		switch npState {
		case mygo.PlaybackPlaying:
			state = "playing"
		case mygo.PlaybackPaused:
			state = "paused"
		default:
			state = "idle"
		}
	}
	if uuid == "" && epID == "" && transient == nil && station == "" {
		state = "idle"
	}

	st := control.PlaybackStatus{
		State:     state,
		SampledAt: time.Now().UTC().Format(time.RFC3339Nano),
		Source:    "backend_snapshot",
	}

	if sessionID > 0 && state != "idle" {
		sid := sessionID
		st.SessionID = &sid
	}

	if isPodcast || epID != "" || transient != nil {
		mk := "podcast"
		st.MediaKind = &mk
		if transient != nil {
			id := transient.ID
			st.EpisodeID = &id
		} else if epID != "" {
			id := epID
			st.EpisodeID = &id
		}
		if title != "" {
			t := title
			st.Title = &t
		}
		if station != "" {
			sh := station
			st.ShowTitle = &sh
		}
		p := max(int64(0), posMs)
		st.PositionMs = &p
		if durMs > 0 {
			d := durMs
			st.DurationMs = &d
		}
		if rate > 0 {
			r := rate
			st.Rate = &r
		}
		st.Capabilities = control.PlaybackCapabilities{
			CanPlay:    state != "playing" && state != "connecting",
			CanPause:   state == "playing" || state == "connecting",
			CanStop:    state != "idle",
			CanSeek:    true,
			CanSetRate: true,
		}
	} else if uuid != "" || station != "" {
		mk := "radio"
		st.MediaKind = &mk
		if uuid != "" {
			u := uuid
			st.StationUUID = &u
		}
		if title != "" {
			t := title
			st.Title = &t
		} else if station != "" {
			t := station
			st.Title = &t
		}
		if station != "" {
			sh := station
			st.ShowTitle = &sh
		}
		st.Capabilities = control.PlaybackCapabilities{
			CanPlay:    state != "playing" && state != "connecting",
			CanPause:   state == "playing" || state == "connecting",
			CanStop:    state != "idle",
			CanSeek:    false,
			CanSetRate: false,
		}
	} else {
		st.Capabilities = control.PlaybackCapabilities{
			CanPlay: true,
		}
	}
	sanitizePodcastStatus(&st)
	return st
}

// ControlBackend adapts Service to control.PlaybackBackend (kept outside the
// frontend mygo.Bind IPC surface via package-level helper).
func ControlBackend(s *Service) control.PlaybackBackend {
	return &serviceControlBackend{svc: s}
}

type serviceControlBackend struct {
	svc *Service
}

func (b *serviceControlBackend) AppVersion() string {
	return buildinfo.Version()
}

func (b *serviceControlBackend) Capabilities() []string {
	return control.MethodCapabilities()
}

func (b *serviceControlBackend) Status(ctx context.Context) (control.PlaybackStatus, error) {
	// Prefer a live frontend sample (exact audio clock + connecting state),
	// falling back cleanly to Go's snapshot when the WebView is reloading.
	sampleCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	resp, err := b.svc.callFrontendControl(sampleCtx, ControlFrontendRequest{Method: "status"})
	if err == nil && resp.Status != nil {
		if resp.Status.SampledAt == "" {
			resp.Status.SampledAt = time.Now().UTC().Format(time.RFC3339Nano)
		}
		if resp.Status.Source == "" {
			resp.Status.Source = "frontend"
		}
		return *resp.Status, nil
	}
	return b.svc.backendStatusSnapshot(), nil
}

func (b *serviceControlBackend) SubscribeStatus(ctx context.Context) (<-chan control.PlaybackStatus, func()) {
	cb := b.svc.ensureControl()
	ch := make(chan control.PlaybackStatus, 8)
	cb.subMu.Lock()
	cb.subID++
	id := cb.subID
	cb.subs[id] = ch
	cb.subMu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			cb.subMu.Lock()
			delete(cb.subs, id)
			cb.subMu.Unlock()
		})
	}
	go func() {
		<-ctx.Done()
		unsub()
	}()
	return ch, unsub
}

func (b *serviceControlBackend) PlaybackCommand(ctx context.Context, method string, params control.PlaybackCommandParams) (control.PlaybackCommandResult, error) {
	if method == "playback.rate" {
		if params.Rate == nil || *params.Rate < 0.5 || *params.Rate > 3.0 {
			return control.PlaybackCommandResult{}, control.NewError(control.CodeInvalidArgument, "rate must be between 0.5 and 3.0")
		}
	}
	if method == "playback.volume" {
		if params.Volume == nil || *params.Volume < 0 || *params.Volume > 100 {
			return control.PlaybackCommandResult{}, control.NewError(control.CodeInvalidArgument, "volume must be between 0 and 100")
		}
	}
	if method == "playback.mute" && params.Muted == nil {
		return control.PlaybackCommandResult{}, control.NewError(control.CodeInvalidArgument, "muted is required for playback.mute")
	}
	if method == "playback.seek" && params.DeltaMs == nil {
		return control.PlaybackCommandResult{}, control.NewError(control.CodeInvalidArgument, "deltaMs is required for playback.seek")
	}
	if method == "playback.seek_to" && (params.PositionMs == nil || *params.PositionMs < 0) {
		return control.PlaybackCommandResult{}, control.NewError(control.CodeInvalidArgument, "non-negative positionMs is required for playback.seek_to")
	}

	req := ControlFrontendRequest{
		Method:            method,
		ExpectedSessionID: params.ExpectedSessionID,
		IfIdle:            params.IfIdle,
		DeltaMs:           params.DeltaMs,
		PositionMs:        params.PositionMs,
		Rate:              params.Rate,
		Volume:            params.Volume,
		Muted:             params.Muted,
		StationUUID:       params.StationUUID,
	}
	resp, err := b.svc.callFrontendControl(ctx, req)
	if err != nil {
		return control.PlaybackCommandResult{}, err
	}
	return control.PlaybackCommandResult{
		Accepted:  resp.Accepted,
		RequestID: resp.RequestID,
		Status:    resp.Status,
	}, nil
}

func clampControlPage(limit, offset, defLimit, maxLimit int) (int, int) {
	if limit <= 0 {
		limit = defLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func toStationSummary(st model.Station) control.StationSummary {
	return control.StationSummary{
		StationUUID: st.StationUUID,
		Name:        st.Name,
		Country:     st.Country,
		CountryCode: st.CountryCode,
		Language:    st.Language,
		Tags:        st.TagList(),
		Codec:       st.Codec,
		Bitrate:     int(st.Bitrate),
		Favorite:    st.Favorite,
		Custom:      st.Custom,
	}
}

func publicEpisodeTitle(ep model.PodcastEpisode, dlURL string) string {
	title := strings.TrimSpace(ep.Title)
	if title == "" {
		return ""
	}
	if matchesFallbackEnclosureURL(title, ep.URL) || matchesFallbackEnclosureURL(title, dlURL) {
		return ""
	}
	return safeText(title, 384)
}

func matchesFallbackEnclosureURL(title, rawURL string) bool {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return false
	}
	if title == u {
		return true
	}
	if strings.ContainsAny(title, " \t\r\n") {
		return false
	}
	tu, err1 := url.Parse(title)
	eu, err2 := url.Parse(u)
	if err1 != nil || err2 != nil {
		return false
	}
	if (tu.Scheme != "http" && tu.Scheme != "https") || tu.Host == "" {
		return false
	}
	return strings.EqualFold(tu.Scheme, eu.Scheme) &&
		strings.EqualFold(tu.Host, eu.Host) &&
		tu.Path == eu.Path
}

// Use a consistent global rate and one settings read per show on a page.
func (s *Service) episodeSummaries(episodes []model.PodcastEpisodeDetail) ([]control.EpisodeSummary, error) {
	global := s.GetSettings()
	shows := make(map[string]model.PodcastShowSettings)
	items := make([]control.EpisodeSummary, len(episodes))
	for i, ep := range episodes {
		cfg, ok := shows[ep.FeedID]
		if !ok {
			var err error
			cfg, err = s.store.PodcastShowSettings(ep.FeedID)
			if err != nil {
				return nil, err
			}
			shows[ep.FeedID] = cfg
		}
		items[i] = toEpisodeSummary(ep, cfg, global)
	}
	return items, nil
}

func toEpisodeSummary(ep model.PodcastEpisodeDetail, cfg model.PodcastShowSettings, global Settings) control.EpisodeSummary {
	rate, start, _ := playbackDefaults(ep, cfg, global, false, nil)
	return control.EpisodeSummary{
		EffectiveRate:    rate,
		EffectiveStartMs: start,
		SkipIntroSec:     cfg.SkipIntro,
		ID:               ep.ID,
		FeedID:           ep.FeedID,
		Title:            publicEpisodeTitle(ep.PodcastEpisode, ""),
		FeedTitle:        safeText(ep.FeedTitle, 256),
		FeedAuthor:       safeText(ep.FeedAuthor, 192),
		Published:        safeText(ep.Published, 64),
		DurationMs:       ep.EffectiveDurationMs(),
		PositionMs:       ep.PositionMs,
		Completed:        ep.Completed,
		Saved:            ep.Saved,
		Queued:           ep.Queued,
		DownloadState:    ep.DownloadState,
		OfflineAvailable: ep.OfflineAvailable,
	}
}

func toDownloadSummaryFromDetail(ep model.PodcastEpisodeDetail) control.DownloadSummary {
	state := ep.DownloadState
	if state == "" || state == model.DownloadRemoved {
		state = "none"
	}
	return control.DownloadSummary{
		EpisodeID:        ep.ID,
		FeedID:           ep.FeedID,
		Title:            publicEpisodeTitle(ep.PodcastEpisode, ""),
		FeedTitle:        safeText(ep.FeedTitle, 256),
		State:            state,
		Bytes:            ep.DownloadBytes,
		TotalBytes:       ep.DownloadTotalBytes,
		BytesPerSecond:   ep.DownloadSpeed,
		OfflineAvailable: ep.OfflineAvailable,
		Error:            control.SanitizeDownloadError(ep.DownloadError),
	}
}

func toDownloadSummaryFromRecord(ep model.PodcastEpisodeDetail, dl model.PodcastDownload) control.DownloadSummary {
	state := dl.State
	offlineAvailable := false
	switch state {
	case "", model.DownloadRemoved:
		state = "none"
	case model.DownloadComplete:
		if dl.OfflinePath(ep.PodcastEpisode) != "" {
			offlineAvailable = true
		} else {
			state = model.DownloadStale
		}
	}
	return control.DownloadSummary{
		EpisodeID:        ep.ID,
		FeedID:           ep.FeedID,
		Title:            publicEpisodeTitle(ep.PodcastEpisode, dl.URL),
		FeedTitle:        safeText(ep.FeedTitle, 256),
		State:            state,
		Bytes:            dl.Bytes,
		TotalBytes:       dl.TotalBytes,
		BytesPerSecond:   dl.BytesPerSecond,
		OfflineAvailable: offlineAvailable,
		Error:            control.SanitizeDownloadError(dl.Error),
	}
}

func mapDownloadControlError(s *Service, epID string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, podcast.ErrPlaying) {
		return control.NewError(control.CodeBusyPlaying, "episode is currently playing")
	}
	if errors.Is(err, podcast.ErrDownloading) {
		return control.NewError(control.CodeBusyDownloading, "episode is queued or downloading")
	}
	if errors.Is(err, podcast.ErrSubtitleBusy) {
		return control.NewError(control.CodeBusyTranscribing, "episode is currently being transcribed; wait for transcription to finish before modifying downloads")
	}
	if errors.Is(err, store.ErrPodcastNotFound) {
		if _, gerr := s.store.GetPodcastEpisode(epID); gerr != nil {
			return control.NewError(control.CodeNotFound, "episode not found")
		}
		return control.NewError(control.CodeNotFound, "no active download found")
	}
	if errors.Is(err, podcast.ErrInvalidURL) {
		return control.NewError(control.CodeInvalidArgument, "episode media URL is invalid")
	}
	return control.NewError(control.CodeInternalError, control.SanitizeDownloadError(err.Error()))
}

// Keep guard failures actionable without forwarding arbitrary frontend data.
func episodePlaybackError(err error) error {
	code := control.ErrorCode(err)
	switch code {
	case control.CodeBusyPlaying:
		return control.NewError(code, "playback is already active")
	case control.CodeStaleSession:
		return control.NewError(code, "playback session changed, check status before retrying")
	case control.CodeNotReady:
		return control.NewError(code, "Radio Desktop frontend is not ready")
	case control.CodeNotRunning:
		return control.NewError(code, "Radio Desktop is shutting down")
	case control.CodeTimeout:
		return control.NewError(code, "timed out waiting for frontend reply")
	case control.CodeInvalidArgument:
		return control.NewError(code, "invalid playback request or start position")
	default:
		return control.NewError(control.CodeInternalError, "playback request failed")
	}
}

// ControlExtendedHandler serves read-only library/search/transcript queries
// directly in Go (zero WebView round-trip, uniformly bounded) and routes
// mutating playback/favorite/queue commands through the frontend store.
func ControlExtendedHandler(s *Service) control.ExtendedHandler {
	return func(ctx context.Context, method string, rawParams json.RawMessage) (any, bool, error) {
		switch method {
		case "bookmarks.list", "bookmarks.add", "bookmarks.edit", "bookmarks.delete":
			out, err := s.controlBookmarks(ctx, method, rawParams)
			return out, true, err
		case "episodes.save", "episodes.mark", "episodes.dismiss_inbox":
			out, err := s.controlLibraryOp(ctx, method, rawParams)
			return out, true, err
		case "queue.clear":
			out, err := s.controlQueueClear(ctx, rawParams)
			return out, true, err
		case "sleep.get", "sleep.set", "sleep.cancel":
			out, err := s.controlSleep(ctx, method, rawParams)
			return out, true, err
		case "links.resolve":
			var p control.LinkParams
			if err := control.DecodeParams(rawParams, &p); err != nil {
				return nil, true, err
			}
			out, err := s.resolveLocalLink(p.Link)
			return out, true, err
		case "stations.get", "stations.countries", "stations.languages", "stations.tags", "stations.custom.add", "stations.custom.remove", "catalog.status", "catalog.sync", "history.remove", "history.clear":
			out, err := s.controlRadio(ctx, method, rawParams)
			return out, true, err
		case "stations.search":
			var p control.SearchParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			limit, offset := clampControlPage(p.Limit, p.Offset, 20, 200)
			res, err := s.store.SearchContext(ctx, store.SearchRequest{
				Query:  strings.TrimSpace(p.Query),
				Source: "all",
				Sort:   "popularity",
				Limit:  limit,
				Offset: offset,
			})
			if err != nil {
				return nil, true, err
			}
			items := make([]control.StationSummary, len(res.Items))
			for i, st := range res.Items {
				items[i] = toStationSummary(st)
			}
			return control.StationPage{
				Items:   items,
				Total:   res.Total,
				Offset:  offset,
				Limit:   limit,
				HasMore: offset+len(items) < res.Total,
			}, true, nil

		case "favorites.list":
			var p control.SearchParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			limit, offset := clampControlPage(p.Limit, p.Offset, 50, 200)
			res, err := s.store.SearchContext(ctx, store.SearchRequest{
				Query:  strings.TrimSpace(p.Query),
				Source: "favorites",
				Sort:   "name",
				Limit:  limit,
				Offset: offset,
			})
			if err != nil {
				return nil, true, err
			}
			items := make([]control.StationSummary, len(res.Items))
			for i, st := range res.Items {
				items[i] = toStationSummary(st)
			}
			return control.StationPage{
				Items:   items,
				Total:   res.Total,
				Offset:  offset,
				Limit:   limit,
				HasMore: offset+len(items) < res.Total,
			}, true, nil

		case "podcasts.categories", "podcasts.charts", "podcasts.channel_shows", "podcasts.discover", "podcasts.search", "podcasts.preview", "podcasts.subscribe":
			data, err := s.controlDiscovery(ctx, method, rawParams)
			return data, true, err
		case "settings.get":
			if err := control.DecodeParams(rawParams, &struct{}{}); err != nil {
				return nil, true, err
			}
			return s.GetSettings(), true, nil
		case "settings.update":
			out, err := s.controlUpdateSettings(ctx, rawParams)
			return out, true, err
		case "feeds.refresh", "feeds.unsubscribe", "feeds.settings.get", "feeds.settings.update":
			out, err := s.controlFeedMaintenance(ctx, method, rawParams)
			return out, true, err
		case "feeds.list", "feeds.get", "episodes.get":
			data, err := s.controlLibrary(ctx, method, rawParams)
			return data, true, err
		case "episodes.search", "episodes.query":
			var p control.EpisodeSearchParams
			if err := control.DecodeParams(rawParams, &p); err != nil {
				return nil, true, err
			}
			limit, offset := clampControlPage(p.Limit, p.Offset, 20, 200)
			if err := p.Validate(); err != nil {
				return nil, true, err
			}
			res, err := s.store.QuerySubscribedEpisodes(ctx, model.PodcastLibraryQuery{
				FeedID: p.FeedID, View: p.View, Status: p.Status, DownloadedOnly: p.DownloadedOnly,
				Query:  strings.TrimSpace(p.Query),
				Sort:   "newest",
				Limit:  limit,
				Offset: offset,
			}, nil)
			if err != nil {
				return nil, true, err
			}
			items, err := s.episodeSummaries(res.Items)
			if err != nil {
				return nil, true, err
			}
			return control.EpisodePage{
				Items:   items,
				Total:   res.Total,
				Offset:  offset,
				Limit:   limit,
				HasMore: offset+len(items) < res.Total,
			}, true, nil

		case "queue.list":
			var p control.SearchParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			limit, offset := clampControlPage(p.Limit, p.Offset, 50, 200)
			all, err := s.store.ListPodcastQueue()
			if err != nil {
				return nil, true, err
			}
			total := len(all)
			items := []control.EpisodeSummary{}
			if offset < total {
				end := min(offset+limit, total)
				items, err = s.episodeSummaries(all[offset:end])
				if err != nil {
					return nil, true, err
				}
			}
			return control.EpisodePage{
				Items:   items,
				Total:   total,
				Offset:  offset,
				Limit:   limit,
				HasMore: offset+len(items) < total,
			}, true, nil

		case "speech.task.status", "speech.task.cancel", "speech.runtime.setup", "speech.model.prepare", "speech.model.install", "speech.model.verify", "speech.model.remove":
			out, err := s.controlSpeech(ctx, method, rawParams)
			return out, true, err
		case "speech.doctor", "speech.models", "transcription.status", "transcription.start", "transcription.cancel", "transcription.fetch":
			out, err := s.controlTranscription(ctx, method, rawParams)
			return out, true, err
		case "transcript.search":
			var p control.TranscriptSearchParams
			if err := control.DecodeParams(rawParams, &p); err != nil {
				return nil, true, err
			}
			out, err := s.searchTranscripts(ctx, p)
			return out, true, err
		case "transcript.get":
			var p control.TranscriptQueryParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			epID := strings.TrimSpace(p.EpisodeID)
			var curPosMs int64
			if epID == "" {
				s.mu.Lock()
				epID = s.currentEpisodeID
				s.np.mu.Lock()
				curPosMs = s.np.position.Milliseconds()
				s.np.mu.Unlock()
				s.mu.Unlock()
				if epID == "" {
					return nil, true, control.NewError(control.CodeNotFound, "no active subscribed podcast episode")
				}
			}
			ep, err := s.subscribedEpisode(ctx, epID)
			if err != nil {
				return nil, true, err
			}
			fromMs, toMs := p.FromMs, p.ToMs
			if fromMs == nil && toMs == nil && (p.AroundMs != nil || p.WindowMs != nil) {
				center := curPosMs
				if p.AroundMs != nil {
					center = *p.AroundMs
				}
				win := int64(30_000)
				if p.WindowMs != nil && *p.WindowMs > 0 {
					win = min(*p.WindowMs, int64(600_000))
				}
				half := win / 2
				f := max(int64(0), center-half)
				t := center + (win - half)
				if t <= f {
					t = f + 1000
				}
				fromMs, toMs = &f, &t
			}
			page, err := podcast.QueryCachedTranscript(s.podcastDataDir(), ep.PodcastEpisode, podcast.TranscriptQuery{
				FromMs: fromMs,
				ToMs:   toMs,
				Offset: p.Offset,
				Limit:  p.Limit,
			})
			if err != nil {
				if errors.Is(err, podcast.ErrInvalidTimeRange) {
					return nil, true, control.NewError(control.CodeInvalidTimeRange, "invalid transcript time range (from must be < to and >= 0)")
				}
				return nil, true, control.NewError(control.CodeInternalError, "cannot read cached transcript")
			}
			for i := range page.Items {
				page.Items[i].Text = redactText(page.Items[i].Text)
			}
			if page.Source != nil {
				switch *page.Source {
				case "feed", "import", "local-asr":
				default:
					if page.Coverage == "partial" {
						*page.Source = "local-asr"
					} else {
						page.Source = nil
					}
				}
			}
			return page, true, nil

		case "stations.play_url", "episodes.play_transient":
			p, err := control.DecodeTemporaryPlay(method, rawParams)
			if err != nil {
				return nil, true, err
			}
			req := ControlFrontendRequest{Method: method}
			switch v := p.(type) {
			case control.StreamParams:
				req.URL, req.ExpectedSessionID, req.IfIdle = v.URL, v.ExpectedSessionID, v.IfIdle
			case control.TransientParams:
				req.Transient, req.ExpectedSessionID, req.IfIdle = &v.PodcastTransientEpisode, v.ExpectedSessionID, v.IfIdle
			case control.PlaybackIDParams:
				entry, err := s.discovery.get(v.PlaybackID, playbackToken)
				if err != nil {
					return nil, true, err
				}
				ep := *entry.episode
				ep.StartAtMs = v.StartAtMs
				req.Transient, req.ExpectedSessionID, req.IfIdle = &ep, v.ExpectedSessionID, v.IfIdle
			}
			resp, err := s.callFrontendControl(ctx, req)
			if err != nil {
				return nil, true, episodePlaybackError(err)
			}
			return control.PlaybackCommandResult{Accepted: resp.Accepted, RequestID: resp.RequestID, Status: resp.Status}, true, nil
		case "episodes.play":
			var p control.PlayEpisodeParams
			if err := control.DecodeParams(rawParams, &p); err != nil {
				return nil, true, err
			}
			if err := p.Validate(); err != nil {
				return nil, true, err
			}
			if _, err := s.subscribedEpisode(ctx, p.EpisodeID); err != nil {
				return nil, true, err
			}
			resp, err := s.callFrontendControl(ctx, ControlFrontendRequest{Method: method, EpisodeID: p.EpisodeID, StartAtMs: p.StartAtMs, FromStart: p.FromStart, ExpectedSessionID: p.ExpectedSessionID, IfIdle: p.IfIdle})
			if err != nil {
				return nil, true, episodePlaybackError(err)
			}
			return control.PlaybackCommandResult{Accepted: resp.Accepted, RequestID: resp.RequestID, Status: resp.Status}, true, nil
		case "stations.play":
			var p control.PlaybackCommandParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			uuid := strings.TrimSpace(p.StationUUID)
			if uuid == "" {
				return nil, true, control.NewError(control.CodeInvalidArgument, "stationUuid is required")
			}
			if _, ok, err := s.store.GetStation(uuid); err != nil {
				return nil, true, err
			} else if !ok {
				return nil, true, control.NewError(control.CodeNotFound, "station not found")
			}
			resp, err := s.callFrontendControl(ctx, ControlFrontendRequest{
				Method:            "stations.play",
				StationUUID:       uuid,
				ExpectedSessionID: p.ExpectedSessionID,
				IfIdle:            p.IfIdle,
			})
			if err != nil {
				return nil, true, err
			}
			return control.PlaybackCommandResult{
				Accepted:  resp.Accepted,
				RequestID: resp.RequestID,
				Status:    resp.Status,
			}, true, nil

		case "favorites.add", "favorites.remove":
			var p control.FavoriteMutationParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			uuid := strings.TrimSpace(p.StationUUID)
			if uuid == "" {
				return nil, true, control.NewError(control.CodeInvalidArgument, "stationUuid is required")
			}
			if _, ok, err := s.store.GetStation(uuid); err != nil {
				return nil, true, err
			} else if !ok {
				return nil, true, control.NewError(control.CodeNotFound, "station not found")
			}
			wantFav := method == "favorites.add"
			if _, err := s.callFrontendControl(ctx, ControlFrontendRequest{
				Method:      method,
				StationUUID: uuid,
			}); err != nil {
				if control.ErrorCode(err) != control.CodeNotReady {
					return nil, true, err
				}
				// Frontend not mounted yet; mutate store directly.
				if wantFav {
					if err := s.AddFavorite(uuid); err != nil {
						return nil, true, err
					}
				} else {
					if err := s.RemoveFavorite(uuid); err != nil {
						return nil, true, err
					}
				}
			}
			return control.FavoriteMutationResult{StationUUID: uuid, Favorite: wantFav}, true, nil

		case "queue.add", "queue.play_next", "queue.move", "queue.remove":
			var p control.QueueMutationParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			epID := strings.TrimSpace(p.EpisodeID)
			if epID == "" {
				return nil, true, control.NewError(control.CodeInvalidArgument, "episodeId is required")
			}
			if _, err := s.store.GetPodcastEpisode(epID); err != nil {
				return nil, true, control.NewError(control.CodeNotFound, "episode not found")
			}
			if method == "queue.move" && (p.ToIndex == nil || *p.ToIndex < 0) {
				return nil, true, control.NewError(control.CodeInvalidArgument, "non-negative toIndex is required for queue.move")
			}
			if _, err := s.callFrontendControl(ctx, ControlFrontendRequest{
				Method:    method,
				EpisodeID: epID,
				ToIndex:   p.ToIndex,
			}); err != nil {
				if control.ErrorCode(err) != control.CodeNotReady {
					return nil, true, err
				}
				switch method {
				case "queue.add":
					if err := s.PodcastQueueAdd(epID); err != nil {
						return nil, true, err
					}
				case "queue.play_next":
					s.mu.Lock()
					afterID := s.currentEpisodeID
					s.mu.Unlock()
					if err := s.PodcastQueueNext(epID, afterID); err != nil {
						return nil, true, err
					}
				case "queue.move":
					if err := s.PodcastQueueMove(epID, *p.ToIndex); err != nil {
						return nil, true, err
					}
				case "queue.remove":
					if err := s.PodcastQueueRemove(epID); err != nil {
						return nil, true, err
					}
				}
			}
			total, err := s.store.PodcastQueueCount()
			if err != nil {
				return nil, true, err
			}
			return control.QueueMutationResult{
				EpisodeID: epID,
				Action:    strings.TrimPrefix(method, "queue."),
				Total:     total,
			}, true, nil

		case "downloads.stats":
			if err := control.DecodeParams(rawParams, &struct{}{}); err != nil {
				return nil, true, err
			}
			if s.podcastMgr == nil {
				return nil, true, control.NewError(control.CodeNotReady, "podcast download manager is not ready")
			}
			if err := ctx.Err(); err != nil {
				return nil, true, err
			}
			st, err := s.PodcastDownloadStats()
			if err != nil {
				return nil, true, control.NewError(control.CodeInternalError, "cannot read download statistics")
			}
			return map[string]any{
				"downloads": st.Downloads, "bytes": st.Bytes, "availableBytes": st.AvailableBytes,
				"completed": st.Completed, "completedBytes": st.CompletedBytes,
				"active": st.Active, "activeBytes": st.ActiveBytes,
				"playedReclaimable": st.PlayedReclaimable, "playedReclaimableBytes": st.PlayedReclaimableBytes,
			}, true, nil
		case "downloads.list":
			var p control.DownloadListParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			stateFilter := strings.TrimSpace(p.State)
			if !control.IsValidDownloadStateFilter(stateFilter) {
				return nil, true, control.NewError(control.CodeInvalidArgument, "invalid download state")
			}
			limit, offset := clampControlPage(p.Limit, p.Offset, 50, 200)
			page, err := s.store.QueryPodcastDownloads(ctx, stateFilter, limit, offset)
			if err != nil {
				code := control.CodeInternalError
				if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
					code = control.CodeTimeout
				}
				return nil, true, control.NewError(code, control.SanitizeDownloadError(err.Error()))
			}
			items := make([]control.DownloadSummary, len(page.Items))
			for i, ep := range page.Items {
				items[i] = toDownloadSummaryFromDetail(ep)
			}
			return control.DownloadPage{
				Items:   items,
				Total:   page.Total,
				Offset:  page.Offset,
				Limit:   limit,
				HasMore: page.HasMore,
			}, true, nil

		case "downloads.status":
			var p control.DownloadEpisodeParams
			if err := decodeOptionalJSON(rawParams, &p); err != nil {
				return nil, true, err
			}
			epID := strings.TrimSpace(p.EpisodeID)
			if epID == "" {
				return nil, true, control.NewError(control.CodeInvalidArgument, "episodeId is required")
			}
			ep, err := s.store.GetPodcastEpisode(epID)
			if err != nil {
				return nil, true, mapDownloadControlError(s, epID, err)
			}
			return toDownloadSummaryFromDetail(ep), true, nil

		case "downloads.enqueue", "downloads.pause", "downloads.cancel", "downloads.remove":
			var p control.DownloadEpisodeParams
			if err := control.DecodeParams(rawParams, &p); err != nil {
				return nil, true, err
			}
			epID := strings.TrimSpace(p.EpisodeID)
			if epID == "" {
				return nil, true, control.NewError(control.CodeInvalidArgument, "episodeId is required")
			}
			if s.podcastMgr == nil {
				return nil, true, control.NewError(control.CodeNotReady, "podcast download manager is not ready")
			}
			var (
				outcome podcast.DownloadMutationOutcome
				err     error
			)
			switch method {
			case "downloads.remove":
				if err := ctx.Err(); err != nil {
					return nil, true, err
				}
				if _, err := s.store.GetPodcastEpisode(epID); err != nil {
					return nil, true, mapDownloadControlError(s, epID, err)
				}
				outcome, err = s.podcastMgr.RemoveCompletedDownload(epID)
			case "downloads.enqueue":
				outcome, err = s.podcastMgr.EnqueueDownloadWithOutcome(epID)
			case "downloads.pause":
				outcome, err = s.podcastMgr.PauseDownloadWithOutcome(epID)
			case "downloads.cancel":
				outcome, err = s.podcastMgr.CancelDownloadWithOutcome(epID)
			}
			if err != nil {
				return nil, true, mapDownloadControlError(s, epID, err)
			}
			ep, err := s.store.GetPodcastEpisode(epID)
			if err != nil {
				return nil, true, mapDownloadControlError(s, epID, err)
			}
			return control.DownloadMutationResult{
				EpisodeID: epID,
				Action:    outcome.Action,
				Changed:   outcome.Changed,
				Download:  toDownloadSummaryFromRecord(ep, outcome.Download),
			}, true, nil

		default:
			return nil, false, nil
		}
	}
}

func decodeOptionalJSON(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return control.NewError(control.CodeInvalidArgument, "invalid params")
	}
	return nil
}
