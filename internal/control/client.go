package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"
)

// Client sends versioned JSON requests over a Transport to the running
// Radio Desktop process. Each Call connects cleanly so long-lived callers
// (like the MCP stdio bridge) automatically survive desktop restarts.
type Client struct {
	transport Transport
	timeout   time.Duration
	seq       atomic.Uint64
}

// NewClient creates a local control client.
func NewClient(transport Transport) *Client {
	return &Client{
		transport: transport,
		timeout:   5 * time.Second,
	}
}

// Call executes one RPC request and unmarshals the server's data payload into out (if non-nil).
func (c *Client) Call(ctx context.Context, method string, params any, out any) (Response, error) {
	if c.timeout > 0 {
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, c.timeout)
			defer cancel()
		}
	}
	conn, err := c.transport.Dial(ctx)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	reqID := fmt.Sprintf("req-%d", c.seq.Add(1))
	req := Request{
		ID:              reqID,
		ProtocolVersion: ProtocolVersion,
		Method:          method,
		Params:          params,
	}
	enc := json.NewEncoder(conn)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return Response{}, NewError(CodeNotRunning, fmt.Sprintf("failed writing to Radio Desktop IPC: %v", err))
	}

	reader := bufio.NewReaderSize(conn, 8192)
	line, err := readBoundedLine(reader, MaxMessageBytes)
	if err != nil {
		if ctx.Err() != nil {
			return Response{}, NewError(CodeTimeout, "timed out waiting for Radio Desktop reply")
		}
		return Response{}, NewError(CodeNotRunning, fmt.Sprintf("Radio Desktop closed the IPC connection: %v", err))
	}
	var envelope struct {
		ID              string          `json:"id"`
		ProtocolVersion int             `json:"protocolVersion"`
		AppVersion      string          `json:"appVersion"`
		Capabilities    []string        `json:"capabilities"`
		OK              bool            `json:"ok"`
		Data            json.RawMessage `json:"data"`
		Error           *APIError       `json:"error"`
	}
	if err := json.Unmarshal(line, &envelope); err != nil {
		return Response{}, NewError(CodeInternalError, fmt.Sprintf("invalid reply from Radio Desktop: %v", err))
	}
	resp := Response{
		ID:              envelope.ID,
		ProtocolVersion: envelope.ProtocolVersion,
		AppVersion:      envelope.AppVersion,
		Capabilities:    envelope.Capabilities,
		OK:              envelope.OK,
		Error:           envelope.Error,
	}
	if envelope.ProtocolVersion != 0 && envelope.ProtocolVersion != ProtocolVersion {
		return resp, &APIError{
			Code:    CodeVersionMismatch,
			Message: fmt.Sprintf("protocol version mismatch (client=%d, server=%d); restart Radio Desktop to finish updating", ProtocolVersion, envelope.ProtocolVersion),
		}
	}
	if !envelope.OK {
		if envelope.Error != nil {
			return resp, envelope.Error
		}
		return resp, NewError(CodeInternalError, "command failed")
	}
	if out != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return resp, NewError(CodeInternalError, fmt.Sprintf("failed decoding reply: %v", err))
		}
	}
	return resp, nil
}

// FollowStatus streams status updates as PlaybackStatus snapshots until ctx is canceled or EOF.
func (c *Client) FollowStatus(ctx context.Context, onStatus func(PlaybackStatus) error) error {
	conn, err := c.transport.Dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	req := Request{
		ID:              fmt.Sprintf("follow-%d", c.seq.Add(1)),
		ProtocolVersion: ProtocolVersion,
		Method:          "status.follow",
	}
	enc := json.NewEncoder(conn)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return NewError(CodeNotRunning, fmt.Sprintf("failed writing follow request: %v", err))
	}

	reader := bufio.NewReaderSize(conn, 8192)
	for {
		line, err := readBoundedLine(reader, MaxMessageBytes)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return nil
			}
			return NewError(CodeNotRunning, fmt.Sprintf("follow stream ended: %v", err))
		}
		if len(line) == 0 {
			continue
		}
		var envelope struct {
			ProtocolVersion int            `json:"protocolVersion"`
			OK              bool           `json:"ok"`
			Data            PlaybackStatus `json:"data"`
			Error           *APIError      `json:"error"`
		}
		if err := json.Unmarshal(line, &envelope); err != nil {
			return NewError(CodeInternalError, fmt.Sprintf("invalid follow frame: %v", err))
		}
		if envelope.ProtocolVersion != 0 && envelope.ProtocolVersion != ProtocolVersion {
			return NewError(CodeVersionMismatch, "protocol version mismatch; restart Radio Desktop to finish updating")
		}
		if !envelope.OK {
			if envelope.Error != nil {
				return envelope.Error
			}
			return NewError(CodeInternalError, "follow failed")
		}
		if err := onStatus(envelope.Data); err != nil {
			return err
		}
	}
}
