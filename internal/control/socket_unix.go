//go:build unix

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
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

	// maxUnixSocketPath stays safely under Linux (108) and macOS (104) sun_path limits.
	maxUnixSocketPath = 96
)

// Transport abstracts local IPC listening and dialing so macOS Unix sockets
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

// Hash returns a short stable hex digest of identifier + "\n" + name.
func (id Identity) Hash() string {
	raw := strings.TrimSpace(os.Getenv(EnvAppIdentity))
	if raw == "" {
		ident := id.Identifier
		if ident == "" {
			ident = DefaultAppIdentifier
		}
		name := id.Name
		if name == "" {
			name = DefaultAppName
		}
		raw = ident + "\n" + name
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:6]) // 12 hex chars
}

// UnixTransport implements Transport over a private per-UID Unix domain socket.
type UnixTransport struct {
	path         string
	dir          string
	warnFallback bool
	warned       bool
	stderr       io.Writer
}

// ResolveDefaultTransport resolves the socket location shared by the desktop
// server, CLI, and MCP bridge. Only Listen() creates the parent directory.
func ResolveDefaultTransport(id Identity, stderr io.Writer) (*UnixTransport, error) {
	if stderr == nil {
		stderr = os.Stderr
	}
	if override := strings.TrimSpace(os.Getenv(EnvSocketPath)); override != "" {
		return newUnixTransport(override, false, stderr)
	}
	hash := id.Hash()
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		candidate := filepath.Join(xdg, "radio-desktop", "ctl-"+hash+".sock")
		if len(candidate) <= maxUnixSocketPath {
			return newUnixTransport(candidate, false, stderr)
		}
	}
	// XDG Base Directory fallback: private per-UID directory under temp dir,
	// keeping the total path well under the ~100-byte sun_path limit.
	uid := os.Getuid()
	tmpBase := os.TempDir()
	candidate := filepath.Join(tmpBase, "rd-"+strconv.Itoa(uid), "c-"+hash+".sock")
	if len(candidate) > maxUnixSocketPath {
		candidate = filepath.Join("/tmp", "rd-"+strconv.Itoa(uid), "c-"+hash+".sock")
	}
	return newUnixTransport(candidate, true, stderr)
}

// NewUnixTransport constructs a transport at an explicit path (mainly for tests).
func NewUnixTransport(path string, stderr io.Writer) (*UnixTransport, error) {
	if stderr == nil {
		stderr = os.Stderr
	}
	return newUnixTransport(path, false, stderr)
}

func newUnixTransport(path string, warnFallback bool, stderr io.Writer) (*UnixTransport, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		abs, err := filepath.Abs(clean)
		if err != nil {
			return nil, err
		}
		clean = abs
	}
	if len(clean) > maxUnixSocketPath {
		return nil, fmt.Errorf("control socket path exceeds sun_path limit (%d > %d): %s", len(clean), maxUnixSocketPath, clean)
	}
	return &UnixTransport{
		path:         clean,
		dir:          filepath.Dir(clean),
		warnFallback: warnFallback,
		stderr:       stderr,
	}, nil
}

func (t *UnixTransport) Endpoint() string { return t.path }

func (t *UnixTransport) maybeWarnFallback() {
	if t.warnFallback && !t.warned {
		t.warned = true
		fmt.Fprintf(t.stderr, "radio-desktop: XDG_RUNTIME_DIR is unset; using fallback runtime directory %s\n", t.dir)
	}
}

func verifyOwnedPrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink control directory %s", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("control directory path is not a directory: %s", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("unable to inspect directory ownership")
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("refusing control directory owned by uid %d (expected %d): %s", st.Uid, os.Getuid(), dir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("refusing non-private control directory %s (mode %04o)", dir, fi.Mode().Perm())
	}
	return nil
}

func verifySafeSocketPath(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink at control socket path %s", path)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing non-socket file at control socket path %s", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("unable to inspect socket ownership")
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("refusing control socket owned by uid %d (expected %d): %s", st.Uid, os.Getuid(), path)
	}
	return nil
}

// Listen creates the private runtime directory if needed, removes any stale
// socket owned by the current user (caller MUST already hold the app's
// single-instance lock), and binds the Unix domain socket with mode 0600.
func (t *UnixTransport) Listen() (net.Listener, func(), error) {
	t.maybeWarnFallback()
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return nil, nil, err
	}
	// Tighten permissions if directory was created under a permissive umask.
	if err := os.Chmod(t.dir, 0o700); err != nil {
		return nil, nil, err
	}
	if err := verifyOwnedPrivateDir(t.dir); err != nil {
		return nil, nil, err
	}
	if err := verifySafeSocketPath(t.path); err != nil {
		return nil, nil, err
	}
	if err := os.Remove(t.path); err != nil && !os.IsNotExist(err) {
		return nil, nil, err
	}
	ln, err := net.Listen("unix", t.path)
	if err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(t.path, 0o600); err != nil {
		ln.Close()
		_ = os.Remove(t.path)
		return nil, nil, err
	}
	cleanup := func() {
		_ = ln.Close()
		if verifyOwnedPrivateDir(t.dir) == nil && verifySafeSocketPath(t.path) == nil {
			_ = os.Remove(t.path)
		}
	}
	return ln, cleanup, nil
}

// Dial connects to the running desktop instance without creating directories.
func (t *UnixTransport) Dial(ctx context.Context) (net.Conn, error) {
	if err := verifyOwnedPrivateDir(t.dir); err != nil {
		if os.IsNotExist(err) {
			return nil, notRunningError()
		}
		return nil, NewError(CodeNotRunning, "cannot connect to private control socket")
	}
	if err := verifySafeSocketPath(t.path); err != nil {
		return nil, NewError(CodeNotRunning, "cannot connect to private control socket")
	}
	if _, err := os.Lstat(t.path); err != nil {
		if os.IsNotExist(err) {
			return nil, notRunningError()
		}
		return nil, NewError(CodeNotRunning, "cannot connect to private control socket")
	}
	var d net.Dialer
	d.Timeout = 2 * time.Second
	conn, err := d.DialContext(ctx, "unix", t.path)
	if err != nil {
		return nil, notRunningError()
	}
	return conn, nil
}

func notRunningError() *APIError {
	return &APIError{
		Code:    CodeNotRunning,
		Message: "Radio Desktop is not running (or the running version does not yet support local control IPC)",
	}
}
