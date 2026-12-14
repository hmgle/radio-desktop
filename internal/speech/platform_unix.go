//go:build !windows

package speech

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"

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
