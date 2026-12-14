//go:build windows

package speech

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

func platformInfo() (supported bool, label string) {
	label = runtime.GOOS + "-" + runtime.GOARCH
	_, ok := PlatformRuntimeSpec(label)
	return ok, label
}

// ResourceLock holds a Windows file lock on <dataDir>/speech/resources.lock.
type ResourceLock struct {
	f *os.File
}

// Unlock releases the lock and closes the handle.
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
	lockPath := filepath.Join(rootDir, "resources.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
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

func availableDiskSpace(dir string) (uint64, error) {
	ptr, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return 0, err
	}
	return freeBytesAvailable, nil
}

type fileStamp struct {
	size      int64
	modSec    int64
	modNsec   int64
	changeSec int64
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
	return fileStamp{
		size:      info.Size(),
		modSec:    mt.Unix(),
		modNsec:   int64(mt.Nanosecond()),
		changeSec: mt.Unix(),
	}, true, nil
}

func (s fileStamp) cacheableAt(now time.Time) bool {
	return s.changeSec+1 < now.Unix()
}

func configureProcessGroup(cmd *exec.Cmd) {
	// Hide console window for child processes on Windows.
	cmd.SysProcAttr = &windows.SysProcAttr{HideWindow: true}
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
