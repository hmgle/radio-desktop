//go:build !darwin

package translate

import (
	"os"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/sys/cpu"
)

func cpuSupportsWorkerSIMD() bool {
	switch runtime.GOARCH {
	case "amd64":
		return cpu.X86.HasAVX2
	case "arm64":
		if cpu.ARM64.HasI8MM {
			return true
		}
		if runtime.GOOS == "linux" {
			data, err := os.ReadFile("/proc/cpuinfo")
			if err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if strings.HasPrefix(line, "Features") && slices.Contains(strings.Fields(line), "i8mm") {
						return true
					}
				}
			}
		}
	}
	return false
}
