//go:build !unix

package control

import (
	"context"
	"io"
	"net"
)

type unsupportedTransport struct{}

func ResolveDefaultTransport(_ Identity, _ io.Writer) (Transport, error) {
	return unsupportedTransport{}, nil
}

func (unsupportedTransport) Endpoint() string { return "" }

func (unsupportedTransport) Listen() (net.Listener, func(), error) {
	return nil, nil, NewError(CodeUnsupported, "local control IPC transport is not yet supported on this platform")
}

func (unsupportedTransport) Dial(_ context.Context) (net.Conn, error) {
	return nil, NewError(CodeUnsupported, "local control IPC transport is not yet supported on this platform")
}
