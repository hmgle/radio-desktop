//go:build !unix

package control

import (
	"context"
	"net"
	"sync"
	"testing"
)

type loopbackTestTransport struct {
	mu   sync.Mutex
	addr string
}

func newTestTransport(_ *testing.T, _ string) Transport {
	return &loopbackTestTransport{}
}

func (l *loopbackTestTransport) Endpoint() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.addr
}

func (l *loopbackTestTransport) Listen() (net.Listener, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	l.mu.Lock()
	l.addr = ln.Addr().String()
	l.mu.Unlock()
	cleanup := func() {
		_ = ln.Close()
		l.mu.Lock()
		l.addr = ""
		l.mu.Unlock()
	}
	return ln, cleanup, nil
}

func (l *loopbackTestTransport) Dial(ctx context.Context) (net.Conn, error) {
	l.mu.Lock()
	addr := l.addr
	l.mu.Unlock()
	if addr == "" {
		return nil, NewError(CodeNotRunning, "radio-desktop is not running")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, NewError(CodeNotRunning, "radio-desktop is not running")
	}
	return conn, nil
}
