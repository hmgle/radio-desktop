package control

import (
	"context"
	"net"
)

const (
	// DefaultAppIdentifier and DefaultAppName mirror mygo.base.json for CLI/MCP
	// processes that never initialize the MyGo runtime.
	DefaultAppIdentifier = "com.hmgle.radio-desktop"
	DefaultAppName       = "radio-desktop"

	// EnvSocketPath allows tests and custom setups to override the IPC socket path.
	EnvSocketPath = "RADIO_DESKTOP_CONTROL_SOCKET"
	// EnvAppIdentity overrides the single-instance identity hash input (identifier\nname).
	EnvAppIdentity = "RADIO_DESKTOP_IDENTITY"
)

// Transport abstracts local IPC listening and dialing so Unix sockets
// and future Windows named pipes share the same server/client code.
type Transport interface {
	Endpoint() string
	Listen() (net.Listener, func(), error)
	Dial(ctx context.Context) (net.Conn, error)
}

// Identity describes the single-instance app identity used to scope the IPC socket.
type Identity struct {
	Identifier string
	Name       string
}

// DefaultIdentity returns the identity matching mygo's single-instance lock key.
func DefaultIdentity() Identity {
	return Identity{
		Identifier: DefaultAppIdentifier,
		Name:       DefaultAppName,
	}
}
