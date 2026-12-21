package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"
)

// Client sends versioned JSON requests over a Transport to the running
// Radio Desktop process. Each Call connects cleanly so long-lived callers
// (like the MCP stdio bridge) automatically survive desktop restarts.
type Client struct {
	transport Transport
	seq       atomic.Uint64
}

// NewClient creates a local control client.
func NewClient(transport Transport) *Client {
	return &Client{
		transport: transport,
	}
}

// Leave time for the server to encode and send a structured timeout response.
func clientTimeout(method string) time.Duration {
	return methodTimeout(method) + 2*time.Second
}

// Call executes one RPC request and unmarshals the server's data payload into out (if non-nil).
func (c *Client) Call(ctx context.Context, method string, params any, out any) (Response, error) {
	ctx, cancel := context.WithTimeout(ctx, clientTimeout(method))
	defer cancel()
	conn, err := c.transport.Dial(ctx)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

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
		return Response{}, NewError(CodeNotRunning, "failed writing to Radio Desktop IPC")
	}

	reader := bufio.NewReaderSize(conn, 8192)
	line, err := readBoundedLine(reader, MaxMessageBytes)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded) {
			return Response{}, NewError(CodeTimeout, "timed out waiting for Radio Desktop reply")
		}
		return Response{}, NewError(CodeNotRunning, "Radio Desktop closed the IPC connection")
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
		return Response{}, NewError(CodeInternalError, "invalid reply from Radio Desktop")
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
			return resp, NewError(CodeInternalError, "failed decoding reply")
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

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	req := Request{
		ID:              fmt.Sprintf("follow-%d", c.seq.Add(1)),
		ProtocolVersion: ProtocolVersion,
		Method:          "status.follow",
	}
	enc := json.NewEncoder(conn)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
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
		var envelope struct {
			ProtocolVersion int            `json:"protocolVersion"`
			OK              bool           `json:"ok"`
			Data            PlaybackStatus `json:"data"`
			Error           *APIError      `json:"error"`
		}
		if err := json.Unmarshal(line, &envelope); err != nil {
			return NewError(CodeInternalError, "invalid follow frame")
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
