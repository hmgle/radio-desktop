package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

type PlaybackBackend interface {
	AppVersion() string
	Capabilities() []string
	Status(ctx context.Context) (PlaybackStatus, error)
	SubscribeStatus(ctx context.Context) (<-chan PlaybackStatus, func())
	PlaybackCommand(ctx context.Context, method string, params PlaybackCommandParams) (PlaybackCommandResult, error)
}

type ExtendedHandler func(ctx context.Context, method string, rawParams json.RawMessage) (data any, handled bool, err error)

type Server struct {
	transport Transport
	backend   PlaybackBackend
	extra     ExtendedHandler

	mu      sync.Mutex
	ln      net.Listener
	cleanup func()
	closed  bool
	ctx     context.Context
	cancel  context.CancelFunc
	conns   map[net.Conn]struct{}
	wg      sync.WaitGroup

	followMu     sync.Mutex
	followSubs   map[chan PlaybackStatus]struct{}
	followCancel context.CancelFunc
	followLatest *PlaybackStatus
}

func NewServer(transport Transport, backend PlaybackBackend, extra ExtendedHandler) *Server {
	return &Server{
		transport: transport, backend: backend, extra: extra,
		conns: make(map[net.Conn]struct{}), followSubs: make(map[chan PlaybackStatus]struct{}),
	}
}

func (s *Server) Start() error {
	ln, cleanup, err := s.transport.Listen()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		cleanup()
		return errors.New("control server already closed")
	}
	s.ln, s.cleanup, s.ctx, s.cancel = ln, cleanup, ctx, cancel
	s.wg.Add(1)
	s.mu.Unlock()
	go s.acceptLoop(ctx, ln)
	return nil
}

func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	ln, cancel, cleanup := s.ln, s.cancel, s.cleanup
	conns := make([]net.Conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	if cleanup != nil {
		cleanup()
	}
	s.wg.Wait()
}

func (s *Server) Endpoint() string {
	if s.transport == nil {
		return ""
	}
	return s.transport.Endpoint()
}

func (s *Server) acceptLoop(ctx context.Context, ln net.Listener) {
	defer s.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer func() { s.mu.Lock(); delete(s.conns, c); s.mu.Unlock(); _ = c.Close() }()
			s.serveConn(ctx, c)
		}(conn)
	}
}

type rawRequest struct {
	ID              string          `json:"id"`
	ProtocolVersion int             `json:"protocolVersion"`
	Method          string          `json:"method"`
	Params          json.RawMessage `json:"params,omitempty"`
}

func (s *Server) serveConn(ctx context.Context, conn net.Conn) {
	reader, enc := bufio.NewReaderSize(conn, 8192), json.NewEncoder(conn)
	enc.SetEscapeHTML(false)
	for ctx.Err() == nil {
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		line, err := readBoundedLine(reader, MaxMessageBytes)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				_ = enc.Encode(s.errorResponse("", NewError(CodeInvalidArgument, err.Error())))
			}
			return
		}
		if len(line) == 0 {
			continue
		}
		var req rawRequest
		if json.Unmarshal(line, &req) != nil {
			_ = enc.Encode(s.errorResponse("", NewError(CodeInvalidArgument, "invalid JSON request")))
			continue
		}
		if req.ProtocolVersion != 0 && req.ProtocolVersion != ProtocolVersion {
			_ = enc.Encode(s.errorResponse(req.ID, &APIError{
				Code:    CodeVersionMismatch,
				Message: fmt.Sprintf("protocol version mismatch (client=%d, server=%d); restart Radio Desktop to finish updating", req.ProtocolVersion, ProtocolVersion),
				Params:  map[string]any{"clientProtocol": req.ProtocolVersion, "serverProtocol": ProtocolVersion, "appVersion": s.backend.AppVersion()},
			}))
			continue
		}
		if req.Method == "status.follow" {
			_ = conn.SetReadDeadline(time.Time{})
			s.handleFollow(ctx, conn, enc, req.ID)
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, methodTimeout(req.Method))
		resp := s.dispatch(callCtx, req)
		cancel()
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if enc.Encode(resp) != nil {
			return
		}
	}
}

func (s *Server) subscribeFollow(parentCtx context.Context) (*PlaybackStatus, <-chan PlaybackStatus, func()) {
	ch := make(chan PlaybackStatus, 1)
	s.followMu.Lock()
	s.followSubs[ch] = struct{}{}
	var initial *PlaybackStatus
	if s.followLatest != nil {
		cp := *s.followLatest
		initial = &cp
	}
	if s.followCancel == nil {
		base := s.ctx
		if base == nil {
			base = parentCtx
		}
		hubCtx, cancel := context.WithCancel(base)
		s.followCancel = cancel
		s.wg.Add(1)
		go s.runFollowHub(hubCtx)
	}
	s.followMu.Unlock()
	return initial, ch, func() {
		s.followMu.Lock()
		delete(s.followSubs, ch)
		if len(s.followSubs) == 0 && s.followCancel != nil {
			s.followCancel()
			s.followCancel, s.followLatest = nil, nil
		}
		s.followMu.Unlock()
	}
}

func (s *Server) runFollowHub(ctx context.Context) {
	defer s.wg.Done()
	ch, unsub := s.backend.SubscribeStatus(ctx)
	defer unsub()
	ticker := time.NewTicker(time.Second)
	ticker.Stop()
	defer ticker.Stop()
	playing := false
	fanout := func(st PlaybackStatus) {
		if nowPlaying := st.State == "playing"; nowPlaying != playing {
			playing = nowPlaying
			if playing {
				ticker.Reset(time.Second)
			} else {
				ticker.Stop()
			}
		}
		s.followMu.Lock()
		cp := st
		s.followLatest = &cp
		for sub := range s.followSubs {
			select {
			case sub <- st:
			default:
				select {
				case <-sub:
				default:
				}
				select {
				case sub <- st:
				default:
				}
			}
		}
		s.followMu.Unlock()
	}
	if snap, err := s.backend.Status(ctx); err == nil {
		fanout(snap)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case snap, ok := <-ch:
			if !ok {
				return
			}
			fanout(snap)
		case <-ticker.C:
			if playing {
				if snap, err := s.backend.Status(ctx); err == nil {
					fanout(snap)
				}
			}
		}
	}
}

func (s *Server) handleFollow(ctx context.Context, conn net.Conn, enc *json.Encoder, reqID string) {
	followCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { var buf [1]byte; _, _ = conn.Read(buf[:]); cancel() }()
	initial, ch, unsub := s.subscribeFollow(followCtx)
	defer unsub()

	var lastSent *PlaybackStatus
	send := func(st PlaybackStatus) bool {
		if lastSent != nil && playbackStatusSemanticallyEqual(*lastSent, st) {
			return true
		}
		cp := st
		lastSent = &cp
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return enc.Encode(Response{ID: reqID, ProtocolVersion: ProtocolVersion, AppVersion: s.backend.AppVersion(), OK: true, Data: st, Stream: true}) == nil
	}
	if initial != nil && !send(*initial) {
		return
	}
	for {
		select {
		case <-followCtx.Done():
			return
		case snap := <-ch:
			if !send(snap) {
				return
			}
		}
	}
}

func (s *Server) dispatch(ctx context.Context, req rawRequest) Response {
	if _, ok := methods[req.Method]; !ok {
		return s.errorResponse(req.ID, NewError(CodeUnsupported, "unsupported method"))
	}
	switch req.Method {
	case "hello":
		caps := s.backend.Capabilities()
		resp := s.okResponse(req.ID, HelloResult{ProtocolVersion: ProtocolVersion, AppVersion: s.backend.AppVersion(), Capabilities: caps})
		resp.Capabilities = caps
		return resp
	case "status":
		st, err := s.backend.Status(ctx)
		if err != nil {
			return s.errorResponse(req.ID, toAPIError(err))
		}
		return s.okResponse(req.ID, st)
	case "playback.play", "playback.pause", "playback.stop", "playback.toggle", "playback.seek", "playback.seek_to", "playback.rate", "playback.volume", "playback.mute":
		var params PlaybackCommandParams
		if req.Method == "playback.volume" || req.Method == "playback.mute" {
			decoded, err := decodeMethodParams(req.Method, req.Params)
			if err != nil {
				return s.errorResponse(req.ID, toAPIError(err))
			}
			if p, ok := decoded.(VolumeCommandParams); ok {
				params = PlaybackCommandParams{Volume: p.Volume, ExpectedSessionID: p.ExpectedSessionID}
			} else if p, ok := decoded.(MuteCommandParams); ok {
				params = PlaybackCommandParams{Muted: p.Muted, ExpectedSessionID: p.ExpectedSessionID}
			}
		} else if len(req.Params) > 0 && string(req.Params) != "null" && json.Unmarshal(req.Params, &params) != nil {
			return s.errorResponse(req.ID, NewError(CodeInvalidArgument, "invalid playback params"))
		}
		res, err := s.backend.PlaybackCommand(ctx, req.Method, params)
		if err != nil {
			return s.errorResponse(req.ID, toAPIError(err))
		}
		return s.okResponse(req.ID, res)
	default:
		if s.extra != nil {
			if data, handled, err := s.extra(ctx, req.Method, req.Params); handled {
				if err != nil {
					return s.errorResponse(req.ID, toAPIError(err))
				}
				return s.okResponse(req.ID, data)
			}
		}
		return s.errorResponse(req.ID, NewError(CodeUnsupported, fmt.Sprintf("unsupported method %q", req.Method)))
	}
}

func (s *Server) okResponse(id string, data any) Response {
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > MaxResponseDataBytes {
		return s.errorResponse(id, NewError(CodeResponseTooLarge, "response exceeds budget, reduce the requested page size"))
	}
	return Response{ID: id, ProtocolVersion: ProtocolVersion, AppVersion: s.backend.AppVersion(), OK: true, Data: json.RawMessage(raw)}
}

func (s *Server) errorResponse(id string, apiErr *APIError) Response {
	return Response{ID: id, ProtocolVersion: ProtocolVersion, AppVersion: s.backend.AppVersion(), OK: false, Error: apiErr}
}

func toAPIError(err error) *APIError {
	if err == nil {
		return nil
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NewError(CodeTimeout, "request timed out waiting for Radio Desktop")
	}
	if errors.Is(err, context.Canceled) {
		return NewError(CodeTimeout, "request canceled")
	}
	return NewError(CodeInternalError, "Radio Desktop operation failed")
}

func ptrEqual[T comparable](a, b *T) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func playbackStatusSemanticallyEqual(a, b PlaybackStatus) bool {
	return a.State == b.State && a.Capabilities == b.Capabilities &&
		ptrEqual(a.MediaKind, b.MediaKind) && ptrEqual(a.StationUUID, b.StationUUID) &&
		ptrEqual(a.EpisodeID, b.EpisodeID) && ptrEqual(a.Title, b.Title) &&
		ptrEqual(a.ShowTitle, b.ShowTitle) && ptrEqual(a.PositionMs, b.PositionMs) &&
		ptrEqual(a.DurationMs, b.DurationMs) && ptrEqual(a.Rate, b.Rate) &&
		ptrEqual(a.Volume, b.Volume) && ptrEqual(a.Muted, b.Muted) &&
		ptrEqual(a.SessionID, b.SessionID) && ptrEqual(a.RequestID, b.RequestID)
}

func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) && len(buf) > 0 {
				return buf, nil
			}
			return nil, err
		}
		if len(buf)+len(chunk) > limit {
			return nil, fmt.Errorf("message exceeds %d-byte limit", limit)
		}
		buf = append(buf, chunk...)
		if !isPrefix {
			return buf, nil
		}
	}
}
