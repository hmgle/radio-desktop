//go:build windows

package speech

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

func platformInfo() (bool, string) {
	label := runtime.GOOS + "-" + runtime.GOARCH
	_, ok := PlatformRuntimeSpec(label)
	return ok, label
}

type ResourceLock struct{ f *os.File }

func (l *ResourceLock) Unlock() {
	if l == nil || l.f == nil {
		return
	}
	var ol windows.Overlapped
	_ = windows.UnlockFileEx(windows.Handle(l.f.Fd()), 0, 1, 0, &ol)
	_ = l.f.Close()
	l.f = nil
}

func acquireLock(rootDir string, exclusive bool) (*ResourceLock, error) {
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(rootDir, "resources.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	var ol windows.Overlapped
	if err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol); err != nil {
		_ = f.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrBusy
		}
		return nil, err
	}
	return &ResourceLock{f: f}, nil
}

type fileStamp struct {
	size, modSec, modNsec, changeSec int64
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
	mt := info.ModTime()
	return fileStamp{info.Size(), mt.Unix(), int64(mt.Nanosecond()), mt.Unix()}, true, nil
}

func (s fileStamp) cacheableAt(now time.Time) bool { return s.changeSec+1 < now.Unix() }
