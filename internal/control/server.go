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

// PlaybackBackend serves playback status, status streaming, and playback
// control commands on the running desktop app.
type PlaybackBackend interface {
	AppVersion() string
	Capabilities() []string
	Status(ctx context.Context) (PlaybackStatus, error)
	SubscribeStatus(ctx context.Context) (<-chan PlaybackStatus, func())
	PlaybackCommand(ctx context.Context, method string, params PlaybackCommandParams) (PlaybackCommandResult, error)
}

// ExtendedHandler handles optional Stage 2 methods (stations, favorites,
// episodes, queue, transcripts). Returning handled=false falls through to unsupported.
type ExtendedHandler func(ctx context.Context, method string, rawParams json.RawMessage) (data any, handled bool, err error)

// Server accepts local IPC connections over a Transport and dispatches JSON
// line-delimited requests to the running app's Backend.
type Server struct {
	transport Transport
	backend   PlaybackBackend
	extra     ExtendedHandler

	mu      sync.Mutex
	ln      net.Listener
	cleanup func()
	closed  bool
	cancel  context.CancelFunc
	conns   map[net.Conn]struct{}
	wg      sync.WaitGroup
}

// NewServer constructs a control IPC server.
func NewServer(transport Transport, backend PlaybackBackend, extra ExtendedHandler) *Server {
	return &Server{
		transport: transport,
		backend:   backend,
		extra:     extra,
		conns:     make(map[net.Conn]struct{}),
	}
}

// Start binds the transport and begins serving requests in the background.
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
	s.ln = ln
	s.cleanup = cleanup
	s.cancel = cancel
	s.wg.Add(1)
	s.mu.Unlock()

	go s.acceptLoop(ctx, ln)
	return nil
}

// Close stops accepting connections, cancels active follow streams, and unlinks the socket.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	ln := s.ln
	cancel := s.cancel
	cleanup := s.cleanup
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

// Endpoint returns the bound transport endpoint.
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
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				_ = c.Close()
			}()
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
	reader := bufio.NewReaderSize(io.LimitReader(conn, MaxMessageBytes*4), 8192)
	enc := json.NewEncoder(conn)
	enc.SetEscapeHTML(false)

	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		line, err := readBoundedLine(reader, MaxMessageBytes)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				return
			}
			_ = enc.Encode(s.errorResponse("", NewError(CodeInvalidArgument, err.Error())))
			return
		}
		if len(line) == 0 {
			continue
		}
		var req rawRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(s.errorResponse("", NewError(CodeInvalidArgument, "invalid JSON request")))
			continue
		}
		if req.ProtocolVersion != 0 && req.ProtocolVersion != ProtocolVersion {
			_ = enc.Encode(s.errorResponse(req.ID, &APIError{
				Code:    CodeVersionMismatch,
				Message: fmt.Sprintf("protocol version mismatch (client=%d, server=%d); restart Radio Desktop to finish updating", req.ProtocolVersion, ProtocolVersion),
				Params: map[string]any{
					"clientProtocol": req.ProtocolVersion,
					"serverProtocol": ProtocolVersion,
					"appVersion":     s.backend.AppVersion(),
				},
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
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

func (s *Server) handleFollow(ctx context.Context, conn net.Conn, enc *json.Encoder, reqID string) {
	followCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Detect client close while streaming.
	go func() {
		buf := make([]byte, 1)
		_, _ = conn.Read(buf)
		cancel()
	}()

	ch, unsub := s.backend.SubscribeStatus(followCtx)
	defer unsub()

	var lastSent *PlaybackStatus
	send := func(st PlaybackStatus) bool {
		if lastSent != nil && playbackStatusSemanticallyEqual(*lastSent, st) {
			return true
		}
		cp := st
		lastSent = &cp
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		err := enc.Encode(Response{
			ID:              reqID,
			ProtocolVersion: ProtocolVersion,
			AppVersion:      s.backend.AppVersion(),
			OK:              true,
			Data:            st,
			Stream:          true,
		})
		return err == nil
	}

	if snap, err := s.backend.Status(followCtx); err == nil {
		if !send(snap) {
			return
		}
	}

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-followCtx.Done():
			return
		case snap, ok := <-ch:
			if !ok {
				return
			}
			if !send(snap) {
				return
			}
		case <-ticker.C:
			snap, err := s.backend.Status(followCtx)
			if err != nil {
				continue
			}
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
		return s.okResponse(req.ID, HelloResult{
			ProtocolVersion: ProtocolVersion,
			AppVersion:      s.backend.AppVersion(),
			Capabilities:    s.backend.Capabilities(),
		})
	case "status":
		st, err := s.backend.Status(ctx)
		if err != nil {
			return s.errorResponse(req.ID, toAPIError(err))
		}
		return s.okResponse(req.ID, st)
	case "playback.play", "playback.pause", "playback.stop", "playback.toggle",
		"playback.seek", "playback.seek_to", "playback.rate":
		var params PlaybackCommandParams
		if len(req.Params) > 0 && string(req.Params) != "null" {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return s.errorResponse(req.ID, NewError(CodeInvalidArgument, "invalid playback params"))
			}
		}
		res, err := s.backend.PlaybackCommand(ctx, req.Method, params)
		if err != nil {
			return s.errorResponse(req.ID, toAPIError(err))
		}
		return s.okResponse(req.ID, res)
	case "playback.volume":
		var p VolumeCommandParams
		if err := DecodeParams(req.Params, &p); err != nil {
			return s.errorResponse(req.ID, toAPIError(err))
		}
		if p.Volume == nil || *p.Volume < 0 || *p.Volume > 100 {
			return s.errorResponse(req.ID, NewError(CodeInvalidArgument, "volume must be between 0 and 100"))
		}
		res, err := s.backend.PlaybackCommand(ctx, req.Method, PlaybackCommandParams{
			Volume:            p.Volume,
			ExpectedSessionID: p.ExpectedSessionID,
		})
		if err != nil {
			return s.errorResponse(req.ID, toAPIError(err))
		}
		return s.okResponse(req.ID, res)
	case "playback.mute":
		var p MuteCommandParams
		if err := DecodeParams(req.Params, &p); err != nil {
			return s.errorResponse(req.ID, toAPIError(err))
		}
		if p.Muted == nil {
			return s.errorResponse(req.ID, NewError(CodeInvalidArgument, "muted boolean is required"))
		}
		res, err := s.backend.PlaybackCommand(ctx, req.Method, PlaybackCommandParams{
			Muted:             p.Muted,
			ExpectedSessionID: p.ExpectedSessionID,
		})
		if err != nil {
			return s.errorResponse(req.ID, toAPIError(err))
		}
		return s.okResponse(req.ID, res)
	default:
		if s.extra != nil {
			data, handled, err := s.extra(ctx, req.Method, req.Params)
			if handled {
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
	// MCP returns both structured data and an escaped text copy. Budget the
	// actual encoded size once and reuse the marshaled bytes in Response.Data.
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > MaxResponseDataBytes {
		return s.errorResponse(id, NewError(CodeResponseTooLarge, "response exceeds budget, reduce the requested page size"))
	}
	return Response{
		ID:              id,
		ProtocolVersion: ProtocolVersion,
		AppVersion:      s.backend.AppVersion(),
		Capabilities:    s.backend.Capabilities(),
		OK:              true,
		Data:            json.RawMessage(raw),
	}
}

func (s *Server) errorResponse(id string, apiErr *APIError) Response {
	return Response{
		ID:              id,
		ProtocolVersion: ProtocolVersion,
		AppVersion:      s.backend.AppVersion(),
		Capabilities:    s.backend.Capabilities(),
		OK:              false,
		Error:           apiErr,
	}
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

func ptrEqual[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func playbackStatusSemanticallyEqual(a, b PlaybackStatus) bool {
	return a.State == b.State &&
		a.Capabilities == b.Capabilities &&
		ptrEqual(a.MediaKind, b.MediaKind) &&
		ptrEqual(a.StationUUID, b.StationUUID) &&
		ptrEqual(a.EpisodeID, b.EpisodeID) &&
		ptrEqual(a.Title, b.Title) &&
		ptrEqual(a.ShowTitle, b.ShowTitle) &&
		ptrEqual(a.PositionMs, b.PositionMs) &&
		ptrEqual(a.DurationMs, b.DurationMs) &&
		ptrEqual(a.Rate, b.Rate) &&
		ptrEqual(a.Volume, b.Volume) &&
		ptrEqual(a.Muted, b.Muted) &&
		ptrEqual(a.SessionID, b.SessionID) &&
		ptrEqual(a.RequestID, b.RequestID)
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
