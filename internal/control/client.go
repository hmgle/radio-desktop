package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const maxIdleClientConns = 4

type pooledConn struct {
	conn   net.Conn
	reader *bufio.Reader
	enc    *json.Encoder
}

type Client struct {
	transport Transport
	seq       atomic.Uint64
	mu        sync.Mutex
	idle      []*pooledConn
	closed    bool
}

func NewClient(transport Transport) *Client { return &Client{transport: transport} }

func (c *Client) Close() error {
	c.mu.Lock()
	conns := c.idle
	c.closed, c.idle = true, nil
	c.mu.Unlock()
	for _, pc := range conns {
		_ = pc.conn.Close()
	}
	return nil
}

func isIdempotentReadMethod(method string) bool {
	switch method {
	case "hello", "status",
		"stations.get", "stations.search", "stations.countries", "stations.languages", "stations.tags",
		"favorites.list",
		"feeds.list", "feeds.get", "feeds.settings.get",
		"episodes.search", "episodes.query", "episodes.get",
		"queue.list",
		"downloads.list", "downloads.status", "downloads.stats",
		"transcript.get", "transcript.search",
		"bookmarks.list",
		"sleep.get", "sleep.status",
		"settings.get",
		"catalog.status",
		"speech.doctor", "speech.models", "speech.task.status",
		"transcription.status",
		"podcasts.categories", "podcasts.charts", "podcasts.channel_shows", "podcasts.search", "podcasts.discover", "podcasts.preview",
		"links.resolve":
		return true
	default:
		return false
	}
}

func (c *Client) acquireConn(ctx context.Context, allowReuse bool) (*pooledConn, bool, error) {
	if allowReuse {
		c.mu.Lock()
		if n := len(c.idle); n > 0 {
			pc := c.idle[n-1]
			c.idle[n-1] = nil
			c.idle = c.idle[:n-1]
			c.mu.Unlock()
			return pc, true, nil
		}
		c.mu.Unlock()
	}
	conn, err := c.transport.Dial(ctx)
	if err != nil {
		return nil, false, err
	}
	enc := json.NewEncoder(conn)
	enc.SetEscapeHTML(false)
	return &pooledConn{conn, bufio.NewReaderSize(conn, 8192), enc}, false, nil
}

func (c *Client) releaseConn(pc *pooledConn) {
	if pc.conn.SetDeadline(time.Time{}) != nil {
		_ = pc.conn.Close()
		return
	}
	c.mu.Lock()
	if c.closed || len(c.idle) >= maxIdleClientConns {
		c.mu.Unlock()
		_ = pc.conn.Close()
		return
	}
	c.idle = append(c.idle, pc)
	c.mu.Unlock()
}

func clientTimeout(method string) time.Duration { return methodTimeout(method) + 2*time.Second }

func (c *Client) Call(ctx context.Context, method string, params any, out any) (Response, error) {
	ctx, cancel := context.WithTimeout(ctx, clientTimeout(method))
	defer cancel()
	req := Request{ID: fmt.Sprintf("req-%d", c.seq.Add(1)), ProtocolVersion: ProtocolVersion, Method: method, Params: params}

	idempotent := isIdempotentReadMethod(method)
	var line []byte
	for attempt := range 2 {
		pc, reused, err := c.acquireConn(ctx, idempotent)
		if err != nil {
			return Response{}, err
		}
		stop := context.AfterFunc(ctx, func() { _ = pc.conn.Close() })
		if deadline, ok := ctx.Deadline(); ok {
			_ = pc.conn.SetDeadline(deadline)
		}
		werr := pc.enc.Encode(req)
		var rerr error
		if werr == nil {
			line, rerr = readBoundedLine(pc.reader, MaxMessageBytes)
		}
		if active := stop(); werr == nil && rerr == nil {
			if active {
				c.releaseConn(pc)
			} else {
				_ = pc.conn.Close()
			}
			break
		}
		_ = pc.conn.Close()
		if idempotent && reused && attempt == 0 && ctx.Err() == nil && !errors.Is(werr, os.ErrDeadlineExceeded) && !errors.Is(rerr, os.ErrDeadlineExceeded) {
			continue
		}
		if ctx.Err() != nil || errors.Is(werr, os.ErrDeadlineExceeded) || errors.Is(rerr, os.ErrDeadlineExceeded) {
			return Response{}, NewError(CodeTimeout, "timed out waiting for Radio Desktop reply")
		}
		if werr != nil {
			return Response{}, NewError(CodeNotRunning, "failed writing to Radio Desktop IPC")
		}
		if !idempotent {
			return Response{}, NewError(CodeNotRunning, "Radio Desktop closed the IPC connection before replying; command outcome is unknown")
		}
		return Response{}, NewError(CodeNotRunning, "Radio Desktop closed the IPC connection")
	}

	var env struct {
		ID              string          `json:"id"`
		ProtocolVersion int             `json:"protocolVersion"`
		AppVersion      string          `json:"appVersion"`
		Capabilities    []string        `json:"capabilities"`
		OK              bool            `json:"ok"`
		Data            json.RawMessage `json:"data"`
		Error           *APIError       `json:"error"`
	}
	if json.Unmarshal(line, &env) != nil {
		return Response{}, NewError(CodeInternalError, "invalid reply from Radio Desktop")
	}
	resp := Response{ID: env.ID, ProtocolVersion: env.ProtocolVersion, AppVersion: env.AppVersion, Capabilities: env.Capabilities, OK: env.OK, Error: env.Error}
	if env.ProtocolVersion != 0 && env.ProtocolVersion != ProtocolVersion {
		return resp, NewError(CodeVersionMismatch, fmt.Sprintf("protocol version mismatch (client=%d, server=%d); restart Radio Desktop to finish updating", ProtocolVersion, env.ProtocolVersion))
	}
	if !env.OK {
		if env.Error != nil {
			return resp, env.Error
		}
		return resp, NewError(CodeInternalError, "command failed")
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" && json.Unmarshal(env.Data, out) != nil {
		return resp, NewError(CodeInternalError, "failed decoding reply")
	}
	return resp, nil
}

func (c *Client) FollowStatus(ctx context.Context, onStatus func(PlaybackStatus) error) error {
	conn, err := c.transport.Dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	enc := json.NewEncoder(conn)
	enc.SetEscapeHTML(false)
	if enc.Encode(Request{ID: fmt.Sprintf("follow-%d", c.seq.Add(1)), ProtocolVersion: ProtocolVersion, Method: "status.follow"}) != nil {
		return NewError(CodeNotRunning, "failed writing follow request")
	}
	reader := bufio.NewReaderSize(conn, 8192)
	for {
		line, err := readBoundedLine(reader, MaxMessageBytes)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return nil
			}
			return NewError(CodeNotRunning, "follow stream ended")
		}
		if len(line) == 0 {
			continue
		}
		var env struct {
			ProtocolVersion int            `json:"protocolVersion"`
			OK              bool           `json:"ok"`
			Data            PlaybackStatus `json:"data"`
			Error           *APIError      `json:"error"`
		}
		if json.Unmarshal(line, &env) != nil {
			return NewError(CodeInternalError, "invalid follow frame")
		}
		if env.ProtocolVersion != 0 && env.ProtocolVersion != ProtocolVersion {
			return NewError(CodeVersionMismatch, "protocol version mismatch; restart Radio Desktop to finish updating")
		}
		if !env.OK {
			if env.Error != nil {
				return env.Error
			}
			return NewError(CodeInternalError, "follow failed")
		}
		if err := onStatus(env.Data); err != nil {
			return err
		}
	}
}
