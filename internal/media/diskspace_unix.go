//go:build !windows

package media

import "golang.org/x/sys/unix"

// AvailableDiskSpace returns available bytes for non-root users on the filesystem containing dir.
func AvailableDiskSpace(dir string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}
