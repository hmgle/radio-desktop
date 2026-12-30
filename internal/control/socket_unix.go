//go:build unix

package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

const maxUnixSocketPath = 96

func (id Identity) Hash() string {
	raw := strings.TrimSpace(os.Getenv(EnvAppIdentity))
	if raw == "" {
		ident, name := id.Identifier, id.Name
		if ident == "" {
			ident = DefaultAppIdentifier
		}
		if name == "" {
			name = DefaultAppName
		}
		raw = ident + "\n" + name
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:6])
}

type UnixTransport struct {
	path, dir            string
	warnFallback, warned bool
	stderr               io.Writer
}

func ResolveDefaultTransport(id Identity, stderr io.Writer) (*UnixTransport, error) {
	if stderr == nil {
		stderr = os.Stderr
	}
	if override := strings.TrimSpace(os.Getenv(EnvSocketPath)); override != "" {
		return newUnixTransport(override, false, stderr)
	}
	hash := id.Hash()
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		if c := filepath.Join(xdg, "radio-desktop", "ctl-"+hash+".sock"); len(c) <= maxUnixSocketPath {
			return newUnixTransport(c, false, stderr)
		}
	}
	uid := strconv.Itoa(os.Getuid())
	c := filepath.Join(os.TempDir(), "rd-"+uid, "c-"+hash+".sock")
	if len(c) > maxUnixSocketPath {
		c = filepath.Join("/tmp", "rd-"+uid, "c-"+hash+".sock")
	}
	return newUnixTransport(c, true, stderr)
}

func NewUnixTransport(path string, stderr io.Writer) (*UnixTransport, error) {
	if stderr == nil {
		stderr = os.Stderr
	}
	return newUnixTransport(path, false, stderr)
}

func newUnixTransport(path string, warnFallback bool, stderr io.Writer) (*UnixTransport, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		var err error
		if clean, err = filepath.Abs(clean); err != nil {
			return nil, err
		}
	}
	if len(clean) > maxUnixSocketPath {
		return nil, fmt.Errorf("control socket path exceeds sun_path limit (%d > %d): %s", len(clean), maxUnixSocketPath, clean)
	}
	return &UnixTransport{path: clean, dir: filepath.Dir(clean), warnFallback: warnFallback, stderr: stderr}, nil
}

func (t *UnixTransport) Endpoint() string { return t.path }

func verifyOwnedPrivateDir(dir string, requirePerm bool) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("refusing unsafe control directory %s", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("refusing control directory with invalid ownership: %s", dir)
	}
	if requirePerm && fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("refusing non-private control directory %s (mode %04o)", dir, fi.Mode().Perm())
	}
	return nil
}

func verifySafeSocketPath(path string, mustExist bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if !mustExist && os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing unsafe control socket path %s", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("refusing control socket with invalid ownership: %s", path)
	}
	return nil
}

func (t *UnixTransport) Listen() (net.Listener, func(), error) {
	if t.warnFallback && !t.warned {
		t.warned = true
		fmt.Fprintf(t.stderr, "radio-desktop: XDG_RUNTIME_DIR is unset; using fallback runtime directory %s\n", t.dir)
	}
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return nil, nil, err
	}
	if err := verifyOwnedPrivateDir(t.dir, false); err != nil {
		return nil, nil, err
	}
	if err := os.Chmod(t.dir, 0o700); err != nil {
		return nil, nil, err
	}
	if err := verifyOwnedPrivateDir(t.dir, true); err != nil {
		return nil, nil, err
	}
	if err := verifySafeSocketPath(t.path, false); err != nil {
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
	return ln, func() {
		_ = ln.Close()
		if verifyOwnedPrivateDir(t.dir, true) == nil && verifySafeSocketPath(t.path, false) == nil {
			_ = os.Remove(t.path)
		}
	}, nil
}

func (t *UnixTransport) Dial(ctx context.Context) (net.Conn, error) {
	for _, err := range []error{verifyOwnedPrivateDir(t.dir, true), verifySafeSocketPath(t.path, true)} {
		if err != nil {
			if os.IsNotExist(err) {
				return nil, notRunningError()
			}
			return nil, NewError(CodeNotRunning, "cannot connect to private control socket")
		}
	}
	conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", t.path)
	if err != nil {
		if ctx.Err() != nil {
			return nil, NewError(CodeTimeout, "timed out connecting to Radio Desktop")
		}
		return nil, notRunningError()
	}
	return conn, nil
}

func notRunningError() *APIError {
	return NewError(CodeNotRunning, "Radio Desktop is not running (or the running version does not yet support local control IPC)")
}
