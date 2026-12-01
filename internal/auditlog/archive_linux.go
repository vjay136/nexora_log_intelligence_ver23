//go:build linux

package auditlog

import (
	"os"
	"syscall"
)

func filesystemCapacity(path string) (uint64, uint64) {
	var info syscall.Statfs_t
	if syscall.Statfs(path, &info) != nil {
		return 0, 0
	}
	return uint64(info.Bavail) * uint64(info.Bsize), uint64(info.Blocks) * uint64(info.Bsize)
}
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
