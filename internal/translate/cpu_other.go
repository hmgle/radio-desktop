//go:build !darwin

package translate

import (
	"os"
	"runtime"
	"strings"

	"golang.org/x/sys/cpu"
)

// cpuSupportsWorkerSIMD probes actual runtime ISA support required by the
// fxtranslate gemmology SIMD kernel (AVX2 on amd64, i8mm on arm64).
func cpuSupportsWorkerSIMD() bool {
	switch runtime.GOARCH {
	case "amd64":
		return cpu.X86.HasAVX2
	case "arm64":
		if cpu.ARM64.HasI8MM {
			return true
		}
		if runtime.GOOS == "linux" {
			return linuxCPUInfoHasFeature("i8mm")
		}
		return false
	default:
		return false
	}
}

func linuxCPUInfoHasFeature(flag string) bool {
	data, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "Features") {
			continue
		}
		for _, field := range strings.Fields(line) {
			if field == flag {
				return true
			}
		}
	}
	return false
}
