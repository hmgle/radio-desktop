//go:build !windows

package speech

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func platformInfo() (supported bool, label string) {
	label = runtime.GOOS + "-" + runtime.GOARCH
	if _, ok := PlatformRuntimeSpec(label); !ok {
		return false, label
	}
	if runtime.GOOS == "darwin" {
		return true, label
	}
	if runtime.GOOS == "linux" {
		var loaders []string
		switch runtime.GOARCH {
		case "amd64":
			loaders = []string{
				"/lib64/ld-linux-x86-64.so.2",
				"/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2",
			}
		case "arm64":
			loaders = []string{
				"/lib/ld-linux-aarch64.so.1",
				"/lib/aarch64-linux-gnu/ld-linux-aarch64.so.1",
				"/lib64/ld-linux-aarch64.so.1",
			}
		}
		for _, loader := range loaders {
			if _, err := os.Stat(loader); err == nil {
				return true, label
			}
		}
	}
	return false, label
}

// ResourceLock holds an OS advisory flock on <dataDir>/speech/resources.lock.
type ResourceLock struct {
	f *os.File
}

// Unlock releases the file lock and closes the descriptor.
func (l *ResourceLock) Unlock() {
	if l == nil || l.f == nil {
		return
	}
	_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
	_ = l.f.Close()
	l.f = nil
}

func acquireLock(rootDir string, exclusive bool) (*ResourceLock, error) {
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(rootDir, "resources.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	how := unix.LOCK_SH | unix.LOCK_NB
	if exclusive {
		how = unix.LOCK_EX | unix.LOCK_NB
	}
	if err := unix.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return &ResourceLock{f: f}, nil
}

func availableDiskSpace(dir string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	if pid > 0 {
		_ = unix.Kill(-pid, unix.SIGKILL)
	}
	_ = cmd.Process.Kill()
}

type boundedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	remain := b.max - b.buf.Len()
	if remain > 0 {
		if len(p) > remain {
			b.buf.Write(p[:remain])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func runCommandBounded(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, maxOut int) ([]byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	configureProcessGroup(cmd)
	out := &boundedBuffer{max: maxOut}
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case err := <-done:
		if err != nil {
			if ctx.Err() != nil {
				return out.buf.Bytes(), ctx.Err()
			}
			msg := CleanText(RedactURLs(out.buf.String()))
			if msg != "" {
				return out.buf.Bytes(), fmt.Errorf("%w: %s", err, msg)
			}
			return out.buf.Bytes(), err
		}
		return out.buf.Bytes(), nil
	case <-ctx.Done():
		killProcessGroup(cmd)
		<-done
		return out.buf.Bytes(), ctx.Err()
	}
}

func runCommandBoundedSplit(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, maxOut int) ([]byte, []byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	configureProcessGroup(cmd)
	outBuf := &boundedBuffer{max: maxOut}
	errBuf := &boundedBuffer{max: maxOut}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	select {
	case err := <-done:
		if err != nil {
			if ctx.Err() != nil {
				return outBuf.buf.Bytes(), errBuf.buf.Bytes(), ctx.Err()
			}
			msg := CleanText(RedactURLs(errBuf.buf.String()))
			if msg == "" {
				msg = CleanText(RedactURLs(outBuf.buf.String()))
			}
			if msg != "" {
				return outBuf.buf.Bytes(), errBuf.buf.Bytes(), fmt.Errorf("%w: %s", err, msg)
			}
			return outBuf.buf.Bytes(), errBuf.buf.Bytes(), err
		}
		return outBuf.buf.Bytes(), errBuf.buf.Bytes(), nil
	case <-ctx.Done():
		killProcessGroup(cmd)
		<-done
		return outBuf.buf.Bytes(), errBuf.buf.Bytes(), ctx.Err()
	}
}

func drainBounded(r io.Reader, limit int) <-chan []byte {
	ch := make(chan []byte, 1)
	go func() {
		defer close(ch)
		data, _ := io.ReadAll(io.LimitReader(r, int64(limit)))
		_, _ = io.Copy(io.Discard, r)
		ch <- data
	}()
	return ch
}
