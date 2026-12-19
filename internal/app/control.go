package app

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"radio-desktop/internal/control"
)

// ControlFrontendRequest is broadcast from Go to the main WebView to execute
// a correlated playback or state-reconciling control action.
type ControlFrontendRequest struct {
	RequestID         string   `json:"requestId"`
	Method            string   `json:"method"`
	ExpectedSessionID *uint64  `json:"expectedSessionId,omitempty"`
	IfIdle            bool     `json:"ifIdle,omitempty"`
	DeltaMs           *int64   `json:"deltaMs,omitempty"`
	PositionMs        *int64   `json:"positionMs,omitempty"`
	Rate              *float64 `json:"rate,omitempty"`
	StationUUID       string   `json:"stationUuid,omitempty"`
	EpisodeID         string   `json:"episodeId,omitempty"`
	ToIndex           *int     `json:"toIndex,omitempty"`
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

type controlBridge struct {
	mu      sync.Mutex
	ready   bool
	seq     atomic.Uint64
	pending map[string]chan ControlFrontendResponse

	subMu sync.Mutex
	subs  map[uint64]chan control.PlaybackStatus
	subID uint64

	// Optional hook for tests to intercept frontend requests without a WebView.
	dispatchFn func(ControlFrontendRequest) error
}

func newControlBridge() *controlBridge {
	return &controlBridge{
		pending: make(map[string]chan ControlFrontendResponse),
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
		for id, ch := range b.pending {
			select {
			case ch <- ControlFrontendResponse{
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
func (s *Service) RespondControlRequest(resp ControlFrontendResponse) {
	b := s.ensureControl()
	b.mu.Lock()
	ch, ok := b.pending[resp.RequestID]
	if ok {
		delete(b.pending, resp.RequestID)
	}
	b.mu.Unlock()
	if ok {
		select {
		case ch <- resp:
		default:
		}
	}
	if resp.Status != nil {
		s.broadcastControlStatus(*resp.Status)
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
	b.pending[req.RequestID] = ch
	dispatch := b.dispatchFn
	b.mu.Unlock()

	if err := dispatch(req); err != nil {
		b.mu.Lock()
		delete(b.pending, req.RequestID)
		b.mu.Unlock()
		return ControlFrontendResponse{}, control.NewError(control.CodeNotReady, fmt.Sprintf("failed dispatching control request: %v", err))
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
func (s *Service) backendStatusSnapshot() control.PlaybackStatus {
	s.mu.Lock()
	sessionID := s.sessionID
	uuid := s.currentUUID
	epID := s.currentEpisodeID
	transient := s.transientEpisode
	rawState := s.playbackState
	s.mu.Unlock()

	s.np.mu.Lock()
	isPodcast := s.np.isPodcast
	title := s.np.title
	station := s.np.station
	posMs := s.np.position.Milliseconds()
	durMs := s.np.duration.Milliseconds()
	rate := s.np.rate
	npState := s.np.state
	s.np.mu.Unlock()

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
	return appVersion
}

func (b *serviceControlBackend) Capabilities() []string {
	return []string{
		"playback",
		"status.follow",
		"guards.session",
		"guards.ifIdle",
	}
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
