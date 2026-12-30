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
type ControlFrontendResponse struct {
	RequestID    string                  `json:"requestId"`
	OK           bool                    `json:"ok"`
	ErrorCode    string                  `json:"errorCode,omitempty"`
	ErrorMessage string                  `json:"errorMessage,omitempty"`
	Accepted     bool                    `json:"accepted,omitempty"`
	Status       *control.PlaybackStatus `json:"status,omitempty"`
}

var EventControlRequest = mygo.NewEvent[ControlFrontendRequest]("controlRequest")

type pendingControl struct {
	ch        chan ControlFrontendResponse
	broadcast bool
}
type controlBridge struct {
	mu, subMu  sync.Mutex
	ready      bool
	seq        atomic.Uint64
	pending    map[string]pendingControl
	subs       map[uint64]chan control.PlaybackStatus
	subID      uint64
	volTimer   *time.Timer
	lastStatus *control.PlaybackStatus
	dispatchFn func(ControlFrontendRequest) error
}

func newControlBridge() *controlBridge {
	return &controlBridge{
		pending:    make(map[string]pendingControl),
		subs:       make(map[uint64]chan control.PlaybackStatus),
		dispatchFn: func(req ControlFrontendRequest) error { return EventControlRequest.Broadcast(req) },
	}
}
func (s *Service) ensureControl() *controlBridge {
	if s.control != nil {
		return s.control
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.control == nil {
		s.control = newControlBridge()
	}
	return s.control
}
func (s *Service) SetControlFrontendReady(ready bool) {
	b := s.ensureControl()
	b.mu.Lock()
	b.ready = ready
	if !ready {
		for id, entry := range b.pending {
			select {
			case entry.ch <- ControlFrontendResponse{RequestID: id, ErrorCode: control.CodeNotReady, ErrorMessage: "frontend reloaded before command completed"}:
			default:
			}
			delete(b.pending, id)
		}
	}
	b.mu.Unlock()
}
func ptrValEqual[T comparable](a, b *T) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func playbackStatusEqual(a, b control.PlaybackStatus) bool {
	return a.State == b.State && a.Capabilities == b.Capabilities &&
		ptrValEqual(a.MediaKind, b.MediaKind) && ptrValEqual(a.StationUUID, b.StationUUID) &&
		ptrValEqual(a.EpisodeID, b.EpisodeID) && ptrValEqual(a.Title, b.Title) &&
		ptrValEqual(a.ShowTitle, b.ShowTitle) && ptrValEqual(a.PositionMs, b.PositionMs) &&
		ptrValEqual(a.DurationMs, b.DurationMs) && ptrValEqual(a.Rate, b.Rate) &&
		ptrValEqual(a.Volume, b.Volume) && ptrValEqual(a.Muted, b.Muted) &&
		ptrValEqual(a.SessionID, b.SessionID) && ptrValEqual(a.RequestID, b.RequestID)
}

func (s *Service) cacheFrontendStatus(st control.PlaybackStatus) bool {
	if st.Volume == nil && st.Muted == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	if st.Volume != nil {
		v := min(100, max(0, *st.Volume))
		if !s.volumeKnown || s.volume != v {
			s.volume, s.volumeKnown = v, true
			changed = true
		}
	}
	if st.Muted != nil {
		if !s.mutedKnown || s.muted != *st.Muted {
			s.muted, s.mutedKnown = *st.Muted, true
			changed = true
		}
	}
	return changed
}

func (s *Service) RespondControlRequest(resp ControlFrontendResponse) {
	if resp.Status != nil {
		st := *resp.Status
		sanitizePodcastStatus(&st)
		resp.Status = &st
	}
	volMutedChanged := false
	if resp.OK && resp.Status != nil {
		volMutedChanged = s.cacheFrontendStatus(*resp.Status)
	}
	b := s.ensureControl()
	if resp.RequestID == "" {
		if resp.OK && resp.Status != nil {
			b.mu.Lock()
			cp := *resp.Status
			b.lastStatus = &cp
			b.mu.Unlock()
			s.broadcastControlStatus(*resp.Status)
		}
		return
	}
	b.mu.Lock()
	entry, ok := b.pending[resp.RequestID]
	delete(b.pending, resp.RequestID)
	shouldBroadcast := false
	if ok && resp.OK && resp.Status != nil {
		statusChanged := b.lastStatus != nil && !playbackStatusEqual(*b.lastStatus, *resp.Status)
		cp := *resp.Status
		b.lastStatus = &cp
		shouldBroadcast = entry.broadcast || statusChanged || volMutedChanged
	}
	b.mu.Unlock()
	if !ok {
		return
	}
	if shouldBroadcast {
		s.broadcastControlStatus(*resp.Status)
	}
	select {
	case entry.ch <- resp:
	default:
	}
}

func (s *Service) callFrontendControl(ctx context.Context, req ControlFrontendRequest) (ControlFrontendResponse, error) {
	b := s.ensureControl()
	b.mu.Lock()
	if !b.ready {
		b.mu.Unlock()
		return ControlFrontendResponse{}, control.NewError(control.CodeNotReady, "Radio Desktop frontend is not ready")
	}
	req.RequestID = orStr(req.RequestID, fmt.Sprintf("ctl-%d", b.seq.Add(1)))
	ch := make(chan ControlFrontendResponse, 1)
	b.pending[req.RequestID] = pendingControl{ch, req.Method != "status"}
	dispatch := b.dispatchFn
	b.mu.Unlock()

	clearPending := func() { b.mu.Lock(); delete(b.pending, req.RequestID); b.mu.Unlock() }
	if dispatch(req) != nil {
		clearPending()
		return ControlFrontendResponse{}, control.NewError(control.CodeNotReady, "failed dispatching control request")
	}
	select {
	case resp := <-ch:
		if !resp.OK {
			code := orStr(resp.ErrorCode, control.CodeInternalError)
			return resp, control.NewError(code, orStr(resp.ErrorMessage, code))
		}
		return resp, nil
	case <-ctx.Done():
		clearPending()
		return ControlFrontendResponse{}, control.NewError(control.CodeTimeout, "timed out waiting for frontend reply")
	case <-s.ctx.Done():
		clearPending()
		return ControlFrontendResponse{}, control.NewError(control.CodeNotRunning, "Radio Desktop is shutting down")
	}
}

func (s *Service) callFrontendOrFallback(ctx context.Context, req ControlFrontendRequest, fallback func() error) error {
	if _, err := s.callFrontendControl(ctx, req); err != nil {
		if control.ErrorCode(err) != control.CodeNotReady {
			return err
		}
		return fallback()
	}
	return nil
}

const controlVolumeBroadcastDelay = 75 * time.Millisecond

func (s *Service) notifyControlStatus() {
	b := s.ensureControl()
	b.subMu.Lock()
	hasSubs := len(b.subs) > 0
	b.subMu.Unlock()
	if hasSubs {
		s.broadcastControlStatus(s.backendStatusSnapshot())
	}
}

func (s *Service) scheduleVolumeControlStatus() {
	b := s.ensureControl()
	b.subMu.Lock()
	defer b.subMu.Unlock()
	if len(b.subs) == 0 || s.ctx.Err() != nil {
		return
	}
	// Reuse a timer only when its callback hasn't started. An expired
	// callback must not clear a newer timer or replace a frontend push.
	if b.volTimer != nil && b.volTimer.Stop() {
		b.volTimer.Reset(controlVolumeBroadcastDelay)
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(controlVolumeBroadcastDelay, func() {
		st := s.backendStatusSnapshot()
		b.subMu.Lock()
		defer b.subMu.Unlock()
		if b.volTimer != timer || s.ctx.Err() != nil {
			return
		}
		b.volTimer = nil
		b.broadcastLocked(st)
	})
	b.volTimer = timer
}

func (s *Service) broadcastControlStatus(st control.PlaybackStatus) {
	b := s.ensureControl()
	b.subMu.Lock()
	defer b.subMu.Unlock()
	b.broadcastLocked(st)
}

func (b *controlBridge) broadcastLocked(st control.PlaybackStatus) {
	if b.volTimer != nil {
		b.volTimer.Stop()
		b.volTimer = nil
	}
	for _, ch := range b.subs {
		sendLatest(ch, st)
	}
}
func nonEmptyPtr(v string) *string {
	if v == "" {
		return nil
	}
	s := v
	return &s
}

func (s *Service) backendStatusSnapshot() control.PlaybackStatus {
	s.mu.Lock()
	sessionID, uuid, epID, transient, state := s.sessionID, s.currentUUID, s.currentEpisodeID, s.transientEpisode, s.playbackState
	volKnown, vol, mutedKnown, muted := s.volumeKnown, s.volume, s.mutedKnown, s.muted
	s.np.mu.Lock()
	isPodcast, title, station := s.np.isPodcast, s.np.title, s.np.station
	posMs, durMs, rate, npState := s.np.position.Milliseconds(), s.np.duration.Milliseconds(), s.np.rate, s.np.state
	s.np.mu.Unlock()
	s.mu.Unlock()

	state = orStr(state, orStr(map[mygo.PlaybackState]string{mygo.PlaybackPlaying: "playing", mygo.PlaybackPaused: "paused"}[npState], "idle"))
	if uuid == "" && epID == "" && transient == nil && station == "" {
		state = "idle"
	}
	st := control.PlaybackStatus{State: state, SampledAt: time.Now().UTC().Format(time.RFC3339Nano), Source: "backend_snapshot"}
	if sessionID > 0 && state != "idle" {
		st.SessionID = &sessionID
	}
	if volKnown {
		v := vol
		st.Volume = &v
	}
	if mutedKnown {
		m := muted
		st.Muted = &m
	}
	caps := control.PlaybackCapabilities{CanPlay: state != "playing" && state != "connecting", CanPause: state == "playing" || state == "connecting", CanStop: state != "idle"}
	if isPodcast || epID != "" || transient != nil {
		mk, p := "podcast", max(int64(0), posMs)
		st.MediaKind, st.Title, st.ShowTitle, st.PositionMs = &mk, nonEmptyPtr(title), nonEmptyPtr(station), &p
		if transient != nil {
			st.EpisodeID = nonEmptyPtr(transient.ID)
		} else {
			st.EpisodeID = nonEmptyPtr(epID)
		}
		if durMs > 0 {
			st.DurationMs = &durMs
		}
		if rate > 0 {
			st.Rate = &rate
		}
		caps.CanSeek, caps.CanSetRate = true, true
		st.Capabilities = caps
	} else if uuid != "" || station != "" {
		mk := "radio"
		st.MediaKind, st.StationUUID, st.ShowTitle, st.Title, st.Capabilities = &mk, nonEmptyPtr(uuid), nonEmptyPtr(station), nonEmptyPtr(orStr(title, station)), caps
	} else {
		st.Capabilities = control.PlaybackCapabilities{CanPlay: true}
	}
	sanitizePodcastStatus(&st)
	return st
}

func ControlBackend(s *Service) control.PlaybackBackend { return &serviceControlBackend{s} }

type serviceControlBackend struct{ svc *Service }

func (b *serviceControlBackend) AppVersion() string     { return buildinfo.Version() }
func (b *serviceControlBackend) Capabilities() []string { return control.MethodCapabilities() }

func (b *serviceControlBackend) Status(ctx context.Context) (control.PlaybackStatus, error) {
	sampleCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if resp, err := b.svc.callFrontendControl(sampleCtx, ControlFrontendRequest{Method: "status"}); err == nil && resp.Status != nil {
		resp.Status.SampledAt, resp.Status.Source = orStr(resp.Status.SampledAt, time.Now().UTC().Format(time.RFC3339Nano)), orStr(resp.Status.Source, "frontend")
		return *resp.Status, nil
	}
	return b.svc.backendStatusSnapshot(), nil
}
func (b *serviceControlBackend) SubscribeStatus(ctx context.Context) (<-chan control.PlaybackStatus, func()) {
	cb, ch := b.svc.ensureControl(), make(chan control.PlaybackStatus, 8)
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
			if len(cb.subs) == 0 && cb.volTimer != nil {
				cb.volTimer.Stop()
				cb.volTimer = nil
			}
			cb.subMu.Unlock()
		})
	}
	go func() { <-ctx.Done(); unsub() }()
	return ch, unsub
}
func (b *serviceControlBackend) PlaybackCommand(ctx context.Context, method string, params control.PlaybackCommandParams) (control.PlaybackCommandResult, error) {
	switch {
	case method == "playback.rate" && (params.Rate == nil || *params.Rate < 0.5 || *params.Rate > 3.0):
		return control.PlaybackCommandResult{}, invalid("rate must be between 0.5 and 3.0")
	case method == "playback.volume" && (params.Volume == nil || *params.Volume < 0 || *params.Volume > 100):
		return control.PlaybackCommandResult{}, invalid("volume must be between 0 and 100")
	case method == "playback.mute" && params.Muted == nil:
		return control.PlaybackCommandResult{}, invalid("muted is required for playback.mute")
	case method == "playback.seek" && params.DeltaMs == nil:
		return control.PlaybackCommandResult{}, invalid("deltaMs is required for playback.seek")
	case method == "playback.seek_to" && (params.PositionMs == nil || *params.PositionMs < 0):
		return control.PlaybackCommandResult{}, invalid("non-negative positionMs is required for playback.seek_to")
	}
	resp, err := b.svc.callFrontendControl(ctx, ControlFrontendRequest{
		Method: method, ExpectedSessionID: params.ExpectedSessionID, IfIdle: params.IfIdle,
		DeltaMs: params.DeltaMs, PositionMs: params.PositionMs, Rate: params.Rate,
		Volume: params.Volume, Muted: params.Muted, StationUUID: params.StationUUID,
	})
	if err != nil {
		return control.PlaybackCommandResult{}, err
	}
	return control.PlaybackCommandResult{Accepted: resp.Accepted, RequestID: resp.RequestID, Status: resp.Status}, nil
}

type errRule struct {
	target    error
	code, msg string
}

func mapControlError(err error, rules []errRule, fallbackCode, fallbackMsg string) *control.APIError {
	for _, r := range rules {
		if errors.Is(err, r.target) {
			return control.NewError(r.code, orStr(r.msg, r.target.Error()))
		}
	}
	return control.NewError(fallbackCode, fallbackMsg)
}
func clampControlPage(limit, offset, defLimit, maxLimit int) (int, int) {
	return min(pick(limit > 0, limit, defLimit), maxLimit), max(0, offset)
}
func decodeOptionalJSON(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if json.Unmarshal(raw, dst) != nil {
		return invalid("invalid params")
	}
	return nil
}
func decodeStrict[T any](raw json.RawMessage) (T, error) {
	var p T
	return p, control.DecodeParams(raw, &p)
}
func ctrlStrict[P any](raw json.RawMessage, fn func(P) (any, error)) (any, error) {
	p, err := decodeStrict[P](raw)
	if err != nil {
		return nil, err
	}
	return fn(p)
}
func ctrlOpt[P any](raw json.RawMessage, fn func(P) (any, error)) (any, error) {
	var p P
	if err := decodeOptionalJSON(raw, &p); err != nil {
		return nil, err
	}
	return fn(p)
}
func notFoundErr(err error, msg string) error {
	if errors.Is(err, store.ErrPodcastNotFound) {
		return control.NewError(control.CodeNotFound, msg)
	}
	return err
}

func toStationSummary(st model.Station) control.StationSummary {
	return control.StationSummary{
		StationUUID: st.StationUUID, Name: st.Name, Country: st.Country, CountryCode: st.CountryCode, Language: st.Language, Tags: st.TagList(), Codec: st.Codec, Bitrate: int(st.Bitrate), Favorite: st.Favorite, Custom: st.Custom,
	}
}
func publicEpisodeTitle(ep model.PodcastEpisode, dlURL string) string {
	title := strings.TrimSpace(ep.Title)
	if title == "" || matchesFallbackEnclosureURL(title, ep.URL) || matchesFallbackEnclosureURL(title, dlURL) {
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
	return err1 == nil && err2 == nil && (tu.Scheme == "http" || tu.Scheme == "https") && tu.Host != "" &&
		strings.EqualFold(tu.Scheme, eu.Scheme) && strings.EqualFold(tu.Host, eu.Host) && tu.Path == eu.Path
}

func (s *Service) episodeSummaries(ctx context.Context, episodes []model.PodcastEpisodeDetail) ([]control.EpisodeSummary, error) {
	global, items := s.GetSettings(), make([]control.EpisodeSummary, len(episodes))
	if len(episodes) == 0 {
		return items, nil
	}
	feedIDs := make([]string, len(episodes))
	for i, ep := range episodes {
		feedIDs[i] = ep.FeedID
	}
	shows, err := s.store.PodcastShowSettingsBatch(ctx, feedIDs)
	if err != nil {
		return nil, err
	}
	for i, ep := range episodes {
		items[i] = toEpisodeSummary(ep, shows[ep.FeedID], global)
	}
	return items, nil
}
func toEpisodeSummary(ep model.PodcastEpisodeDetail, cfg model.PodcastShowSettings, global Settings) control.EpisodeSummary {
	rate, start, _ := playbackDefaults(ep, cfg, global, false, nil)
	return control.EpisodeSummary{
		EffectiveRate: rate, EffectiveStartMs: start, SkipIntroSec: cfg.SkipIntro, ID: ep.ID, FeedID: ep.FeedID, Title: publicEpisodeTitle(ep.PodcastEpisode, ""),
		FeedTitle: safeText(ep.FeedTitle, 256), FeedAuthor: safeText(ep.FeedAuthor, 192), Published: safeText(ep.Published, 64),
		DurationMs: ep.EffectiveDurationMs(), PositionMs: ep.PositionMs, Completed: ep.Completed, Saved: ep.Saved, Queued: ep.Queued, DownloadState: ep.DownloadState, OfflineAvailable: ep.OfflineAvailable,
	}
}
func buildDownloadSummary(ep model.PodcastEpisodeDetail, state string, bytes, total, bps int64, offline bool, dlURL, errStr string) control.DownloadSummary {
	if state == "" || state == model.DownloadRemoved {
		state = "none"
	}
	return control.DownloadSummary{
		EpisodeID: ep.ID, FeedID: ep.FeedID, Title: publicEpisodeTitle(ep.PodcastEpisode, dlURL), FeedTitle: safeText(ep.FeedTitle, 256),
		State: state, Bytes: bytes, TotalBytes: total, BytesPerSecond: bps, OfflineAvailable: offline, Error: control.SanitizeDownloadError(errStr),
	}
}
func toDownloadSummaryFromDetail(ep model.PodcastEpisodeDetail) control.DownloadSummary {
	return buildDownloadSummary(ep, ep.DownloadState, ep.DownloadBytes, ep.DownloadTotalBytes, ep.DownloadSpeed, ep.OfflineAvailable, "", ep.DownloadError)
}
func toDownloadSummaryFromRecord(ep model.PodcastEpisodeDetail, dl model.PodcastDownload) control.DownloadSummary {
	state, offline := dl.State, false
	if state == model.DownloadComplete {
		if dl.OfflinePath(ep.PodcastEpisode) != "" {
			offline = true
		} else {
			state = model.DownloadStale
		}
	}
	return buildDownloadSummary(ep, state, dl.Bytes, dl.TotalBytes, dl.BytesPerSecond, offline, dl.URL, dl.Error)
}

var (
	downloadErrRules = []errRule{
		{podcast.ErrPlaying, control.CodeBusyPlaying, "episode is currently playing"},
		{podcast.ErrDownloading, control.CodeBusyDownloading, "episode is queued or downloading"},
		{podcast.ErrSubtitleBusy, control.CodeBusyTranscribing, "episode is currently being transcribed; wait for transcription to finish before modifying downloads"},
		{podcast.ErrInvalidURL, control.CodeInvalidArgument, "episode media URL is invalid"},
	}
	playbackErrMessages = map[string]string{
		control.CodeBusyPlaying: "playback is already active", control.CodeStaleSession: "playback session changed, check status before retrying",
		control.CodeNotReady: "Radio Desktop frontend is not ready", control.CodeNotRunning: "Radio Desktop is shutting down",
		control.CodeTimeout: "timed out waiting for frontend reply", control.CodeInvalidArgument: "invalid playback request or start position",
	}
)

func mapDownloadControlError(s *Service, epID string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrPodcastNotFound) {
		_, gerr := s.store.GetPodcastEpisode(epID)
		return control.NewError(control.CodeNotFound, pick(gerr != nil, "episode not found", "no active download found"))
	}
	return mapControlError(err, downloadErrRules, control.CodeInternalError, control.SanitizeDownloadError(err.Error()))
}
func episodePlaybackError(err error) error {
	if code := control.ErrorCode(err); playbackErrMessages[code] != "" {
		return control.NewError(code, playbackErrMessages[code])
	}
	return control.NewError(control.CodeInternalError, "playback request failed")
}

func ControlExtendedHandler(s *Service) control.ExtendedHandler {
	return func(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
		var out any
		var err error
		switch method {
		case "bookmarks.list", "bookmarks.add", "bookmarks.edit", "bookmarks.delete":
			out, err = s.controlBookmarks(ctx, method, raw)
		case "episodes.save", "episodes.mark", "episodes.dismiss_inbox":
			out, err = s.controlLibraryOp(ctx, method, raw)
		case "queue.clear":
			out, err = s.controlQueueClear(ctx, raw)
		case "sleep.get", "sleep.set", "sleep.cancel":
			out, err = s.controlSleep(ctx, method, raw)
		case "links.resolve":
			out, err = ctrlStrict(raw, func(p control.LinkParams) (any, error) { return s.resolveLocalLink(p.Link) })
		case "stations.get", "stations.countries", "stations.languages", "stations.tags",
			"stations.custom.add", "stations.custom.remove", "catalog.status", "catalog.sync", "history.remove", "history.clear":
			out, err = s.controlRadio(ctx, method, raw)
		case "stations.search", "favorites.list":
			out, err = s.controlStationList(ctx, method, raw)
		case "podcasts.categories", "podcasts.charts", "podcasts.channel_shows", "podcasts.discover",
			"podcasts.search", "podcasts.preview", "podcasts.subscribe":
			out, err = s.controlDiscovery(ctx, method, raw)
		case "settings.get":
			if err = control.DecodeParams(raw, &struct{}{}); err == nil {
				out = s.GetSettings()
			}
		case "settings.update":
			out, err = s.controlUpdateSettings(ctx, raw)
		case "feeds.refresh", "feeds.unsubscribe", "feeds.settings.get", "feeds.settings.update":
			out, err = s.controlFeedMaintenance(ctx, method, raw)
		case "feeds.list", "feeds.get", "episodes.get", "episodes.search", "episodes.query", "queue.list":
			out, err = s.controlLibrary(ctx, method, raw)
		case "speech.task.status", "speech.task.cancel", "speech.runtime.setup",
			"speech.model.prepare", "speech.model.install", "speech.model.verify", "speech.model.remove":
			out, err = s.controlSpeech(ctx, method, raw)
		case "speech.doctor", "speech.models", "transcription.status", "transcription.start", "transcription.cancel", "transcription.fetch":
			out, err = s.controlTranscription(ctx, method, raw)
		case "transcript.search", "transcript.get":
			out, err = s.controlTranscripts(ctx, method, raw)
		case "stations.play_url", "episodes.play_transient", "episodes.play", "stations.play":
			out, err = s.controlPlay(ctx, method, raw)
		case "favorites.add", "favorites.remove":
			out, err = s.controlFavoriteMutation(ctx, method, raw)
		case "queue.add", "queue.play_next", "queue.move", "queue.remove":
			out, err = s.controlQueueMutation(ctx, method, raw)
		case "downloads.stats", "downloads.list", "downloads.status", "downloads.enqueue", "downloads.pause", "downloads.cancel", "downloads.remove":
			out, err = s.controlDownloads(ctx, method, raw)
		default:
			return nil, false, nil
		}
		return out, true, err
	}
}

func (s *Service) controlStationList(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	return ctrlOpt(raw, func(p control.SearchParams) (any, error) {
		fav := method == "favorites.list"
		limit, offset := clampControlPage(p.Limit, p.Offset, pick(fav, 50, 20), 200)
		res, err := s.store.SearchContext(ctx, store.SearchRequest{
			Query: strings.TrimSpace(p.Query), Source: pick(fav, "favorites", "all"), Sort: pick(fav, "name", "popularity"), Limit: limit, Offset: offset,
		})
		if err != nil {
			return nil, err
		}
		items := make([]control.StationSummary, len(res.Items))
		for i, st := range res.Items {
			items[i] = toStationSummary(st)
		}
		return control.StationPage{PageMeta: control.PageMeta{Total: res.Total, Offset: offset, Limit: limit, HasMore: offset+len(items) < res.Total}, Items: items}, nil
	})
}

func (s *Service) controlPlay(ctx context.Context, method string, raw json.RawMessage) (control.PlaybackCommandResult, error) {
	req := ControlFrontendRequest{Method: method}
	switch method {
	case "stations.play_url", "episodes.play_transient":
		p, err := control.DecodeTemporaryPlay(method, raw)
		if err != nil {
			return control.PlaybackCommandResult{}, err
		}
		switch v := p.(type) {
		case control.StreamParams:
			req.URL, req.ExpectedSessionID, req.IfIdle = v.URL, v.ExpectedSessionID, v.IfIdle
		case control.TransientParams:
			req.Transient, req.ExpectedSessionID, req.IfIdle = &v.PodcastTransientEpisode, v.ExpectedSessionID, v.IfIdle
		case control.PlaybackIDParams:
			entry, err := s.discovery.get(v.PlaybackID, playbackToken)
			if err != nil {
				return control.PlaybackCommandResult{}, err
			}
			ep := *entry.episode
			ep.StartAtMs = v.StartAtMs
			req.Transient, req.ExpectedSessionID, req.IfIdle = &ep, v.ExpectedSessionID, v.IfIdle
		}
	case "episodes.play":
		p, err := decodeStrict[control.PlayEpisodeParams](raw)
		if err != nil {
			return control.PlaybackCommandResult{}, err
		}
		if err := p.Validate(); err != nil {
			return control.PlaybackCommandResult{}, err
		}
		if _, err := s.subscribedEpisode(ctx, p.EpisodeID); err != nil {
			return control.PlaybackCommandResult{}, err
		}
		req.EpisodeID, req.StartAtMs, req.FromStart, req.ExpectedSessionID, req.IfIdle = p.EpisodeID, p.StartAtMs, p.FromStart, p.ExpectedSessionID, p.IfIdle
	case "stations.play":
		var p control.PlaybackCommandParams
		if err := decodeOptionalJSON(raw, &p); err != nil {
			return control.PlaybackCommandResult{}, err
		}
		uuid, err := s.requireStationExists(p.StationUUID)
		if err != nil {
			return control.PlaybackCommandResult{}, err
		}
		req.StationUUID, req.ExpectedSessionID, req.IfIdle = uuid, p.ExpectedSessionID, p.IfIdle
	}
	resp, err := s.callFrontendControl(ctx, req)
	if err != nil {
		if method == "stations.play" {
			return control.PlaybackCommandResult{}, err
		}
		return control.PlaybackCommandResult{}, episodePlaybackError(err)
	}
	return control.PlaybackCommandResult{Accepted: resp.Accepted, RequestID: resp.RequestID, Status: resp.Status}, nil
}

func (s *Service) requireStationExists(rawUUID string) (string, error) {
	uuid := strings.TrimSpace(rawUUID)
	if uuid == "" {
		return "", invalid("stationUuid is required")
	}
	if _, ok, err := s.store.GetStation(uuid); err != nil {
		return "", err
	} else if !ok {
		return "", control.NewError(control.CodeNotFound, "station not found")
	}
	return uuid, nil
}

func (s *Service) controlFavoriteMutation(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	return ctrlOpt(raw, func(p control.FavoriteMutationParams) (any, error) {
		uuid, err := s.requireStationExists(p.StationUUID)
		if err != nil {
			return nil, err
		}
		wantFav := method == "favorites.add"
		err = s.callFrontendOrFallback(ctx, ControlFrontendRequest{Method: method, StationUUID: uuid}, func() error { return s.setFavorite(uuid, wantFav) })
		return control.FavoriteMutationResult{StationUUID: uuid, Favorite: wantFav}, err
	})
}

func (s *Service) controlQueueMutation(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	return ctrlOpt(raw, func(p control.QueueMutationParams) (any, error) {
		epID := strings.TrimSpace(p.EpisodeID)
		if epID == "" {
			return nil, invalid("episodeId is required")
		}
		if _, err := s.store.GetPodcastEpisode(epID); err != nil {
			return nil, control.NewError(control.CodeNotFound, "episode not found")
		}
		if method == "queue.move" && (p.ToIndex == nil || *p.ToIndex < 0) {
			return nil, invalid("non-negative toIndex is required for queue.move")
		}
		if err := s.callFrontendOrFallback(ctx, ControlFrontendRequest{Method: method, EpisodeID: epID, ToIndex: p.ToIndex}, func() error {
			switch method {
			case "queue.add":
				return s.PodcastQueueAdd(epID)
			case "queue.play_next":
				s.mu.Lock()
				afterID := s.currentEpisodeID
				s.mu.Unlock()
				return s.PodcastQueueNext(epID, afterID)
			case "queue.move":
				return s.PodcastQueueMove(epID, *p.ToIndex)
			default:
				return s.PodcastQueueRemove(epID)
			}
		}); err != nil {
			return nil, err
		}
		total, err := s.store.PodcastQueueCount()
		return control.QueueMutationResult{EpisodeID: epID, Action: strings.TrimPrefix(method, "queue."), Total: total}, err
	})
}

func (s *Service) controlDownloads(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "downloads.stats":
		if err := control.DecodeParams(raw, &struct{}{}); err != nil {
			return nil, err
		}
		if s.podcastMgr == nil {
			return nil, control.NewError(control.CodeNotReady, "podcast download manager is not ready")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		st, err := s.PodcastDownloadStats()
		if err != nil {
			return nil, control.NewError(control.CodeInternalError, "cannot read download statistics")
		}
		return map[string]any{
			"downloads": st.Downloads, "bytes": st.Bytes, "availableBytes": st.AvailableBytes,
			"completed": st.Completed, "completedBytes": st.CompletedBytes, "active": st.Active,
			"activeBytes": st.ActiveBytes, "playedReclaimable": st.PlayedReclaimable, "playedReclaimableBytes": st.PlayedReclaimableBytes,
		}, nil
	case "downloads.list":
		return ctrlOpt(raw, func(p control.DownloadListParams) (any, error) {
			stateFilter := strings.TrimSpace(p.State)
			if !control.IsValidDownloadStateFilter(stateFilter) {
				return nil, invalid("invalid download state")
			}
			limit, offset := clampControlPage(p.Limit, p.Offset, 50, 200)
			page, err := s.store.QueryPodcastDownloads(ctx, stateFilter, limit, offset)
			if err != nil {
				code := pick(errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled), control.CodeTimeout, control.CodeInternalError)
				return nil, control.NewError(code, control.SanitizeDownloadError(err.Error()))
			}
			items := make([]control.DownloadSummary, len(page.Items))
			for i, ep := range page.Items {
				items[i] = toDownloadSummaryFromDetail(ep)
			}
			return control.DownloadPage{PageMeta: control.PageMeta{Total: page.Total, Offset: page.Offset, Limit: limit, HasMore: page.HasMore}, Items: items}, nil
		})
	case "downloads.status":
		return ctrlOpt(raw, func(p control.DownloadEpisodeParams) (any, error) {
			epID := strings.TrimSpace(p.EpisodeID)
			if epID == "" {
				return nil, invalid("episodeId is required")
			}
			ep, err := s.store.GetPodcastEpisode(epID)
			if err != nil {
				return nil, mapDownloadControlError(s, epID, err)
			}
			return toDownloadSummaryFromDetail(ep), nil
		})
	default:
		return ctrlStrict(raw, func(p control.DownloadEpisodeParams) (any, error) {
			epID := strings.TrimSpace(p.EpisodeID)
			if epID == "" {
				return nil, invalid("episodeId is required")
			}
			if s.podcastMgr == nil {
				return nil, control.NewError(control.CodeNotReady, "podcast download manager is not ready")
			}
			var outcome podcast.DownloadMutationOutcome
			var err error
			switch method {
			case "downloads.remove":
				if err = ctx.Err(); err == nil {
					if _, err = s.store.GetPodcastEpisode(epID); err == nil {
						outcome, err = s.podcastMgr.RemoveCompletedDownload(epID)
					}
				}
			case "downloads.enqueue":
				outcome, err = s.podcastMgr.EnqueueDownloadWithOutcome(epID)
			case "downloads.pause":
				outcome, err = s.podcastMgr.PauseDownloadWithOutcome(epID)
			case "downloads.cancel":
				outcome, err = s.podcastMgr.CancelDownloadWithOutcome(epID)
			}
			if err != nil {
				return nil, mapDownloadControlError(s, epID, err)
			}
			ep, err := s.store.GetPodcastEpisode(epID)
			if err != nil {
				return nil, mapDownloadControlError(s, epID, err)
			}
			return control.DownloadMutationResult{EpisodeID: epID, Action: outcome.Action, Changed: outcome.Changed, Download: toDownloadSummaryFromRecord(ep, outcome.Download)}, nil
		})
	}
}
