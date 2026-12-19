//go:build !unix

package control

import (
	"context"
	"io"
	"net"
)

const (
	DefaultAppIdentifier = "com.hmgle.radio-desktop"
	DefaultAppName       = "radio-desktop"
	EnvSocketPath        = "RADIO_DESKTOP_CONTROL_SOCKET"
	EnvAppIdentity       = "RADIO_DESKTOP_IDENTITY"
)

type Transport interface {
	Endpoint() string
	Listen() (net.Listener, func(), error)
	Dial(ctx context.Context) (net.Conn, error)
}

type Identity struct {
	Identifier string
	Name       string
}

func DefaultIdentity() Identity {
	return Identity{
		Identifier: DefaultAppIdentifier,
		Name:       DefaultAppName,
	}
}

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
