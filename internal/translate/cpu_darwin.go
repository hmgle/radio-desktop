//go:build darwin

package translate

import (
	"runtime"

	"golang.org/x/sys/cpu"
	"golang.org/x/sys/unix"
)

func cpuSupportsWorkerSIMD() bool {
	switch runtime.GOARCH {
	case "amd64":
		return cpu.X86.HasAVX2
	case "arm64":
		v, err := unix.SysctlUint32("hw.optional.arm.FEAT_I8MM")
		return err == nil && v == 1
	default:
		return false
	}
}
