//go:build linux

package speech

import "syscall"

func statTimes(st *syscall.Stat_t) (modSec, modNsec, changeSec, changeNs int64) {
	return int64(st.Mtim.Sec), int64(st.Mtim.Nsec), int64(st.Ctim.Sec), int64(st.Ctim.Nsec)
}
