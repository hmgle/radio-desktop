//go:build !windows

package speech

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func platformInfo() (bool, string) {
	label := runtime.GOOS + "-" + runtime.GOARCH
	if _, ok := PlatformRuntimeSpec(label); !ok {
		return false, label
	}
	if runtime.GOOS == "darwin" {
		return true, label
	}
	if runtime.GOOS == "linux" {
		for _, loader := range map[string][]string{
			"amd64": {"/lib64/ld-linux-x86-64.so.2", "/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2"},
			"arm64": {"/lib/ld-linux-aarch64.so.1", "/lib/aarch64-linux-gnu/ld-linux-aarch64.so.1", "/lib64/ld-linux-aarch64.so.1"},
		}[runtime.GOARCH] {
			if _, err := os.Stat(loader); err == nil {
				return true, label
			}
		}
	}
	return false, label
}

type ResourceLock struct{ f *os.File }

func (l *ResourceLock) Unlock() {
	if l != nil && l.f != nil {
		_ = unix.Flock(int(l.f.Fd()), unix.LOCK_UN)
		_ = l.f.Close()
		l.f = nil
	}
}

func acquireLock(rootDir string, exclusive bool) (*ResourceLock, error) {
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(rootDir, "resources.lock"), os.O_CREATE|os.O_RDWR, 0o644)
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
	return &ResourceLock{f}, nil
}

type fileStamp struct {
	dev, ino                         uint64
	size                             int64
	mode                             uint32
	modSec, modNsec, changeSec, chNs int64
}

func readFileStamp(path string) (fileStamp, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return fileStamp{}, false, nil
		}
		return fileStamp{}, false, err
	}
	if !info.Mode().IsRegular() {
		return fileStamp{}, false, nil
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		ms, mn, cs, cn := statTimes(st)
		return fileStamp{uint64(st.Dev), st.Ino, st.Size, uint32(st.Mode), ms, mn, cs, cn}, true, nil
	}
	mt := info.ModTime()
	return fileStamp{size: info.Size(), modSec: mt.Unix(), modNsec: int64(mt.Nanosecond()), changeSec: mt.Unix()}, true, nil
}

func (s fileStamp) cacheableAt(now time.Time) bool { return s.changeSec+1 < now.Unix() }
