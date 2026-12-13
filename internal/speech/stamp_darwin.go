//go:build darwin || freebsd || openbsd || netbsd

package speech

import (
	"os"
	"syscall"
	"time"
)

type fileStamp struct {
	dev       uint64
	ino       uint64
	size      int64
	mode      uint32
	modSec    int64
	modNsec   int64
	changeSec int64
	changeNs  int64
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
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		mt := info.ModTime()
		return fileStamp{
			size:      info.Size(),
			modSec:    mt.Unix(),
			modNsec:   int64(mt.Nanosecond()),
			changeSec: mt.Unix(),
		}, true, nil
	}
	return fileStamp{
		dev:       uint64(st.Dev),
		ino:       uint64(st.Ino),
		size:      st.Size,
		mode:      uint32(st.Mode),
		modSec:    int64(st.Mtimespec.Sec),
		modNsec:   int64(st.Mtimespec.Nsec),
		changeSec: int64(st.Ctimespec.Sec),
		changeNs:  int64(st.Ctimespec.Nsec),
	}, true, nil
}

func (s fileStamp) cacheableAt(now time.Time) bool {
	return s.changeSec+1 < now.Unix()
}
