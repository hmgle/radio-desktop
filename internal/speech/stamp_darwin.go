//go:build darwin || freebsd || openbsd || netbsd

package speech

import "syscall"

func statTimes(st *syscall.Stat_t) (modSec, modNsec, changeSec, changeNs int64) {
	return int64(st.Mtimespec.Sec), int64(st.Mtimespec.Nsec), int64(st.Ctimespec.Sec), int64(st.Ctimespec.Nsec)
}
