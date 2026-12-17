//go:build unix

package backupstore

import (
	"fmt"
	"syscall"
)

func DiskUse(path string) (uint64, uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, fmt.Errorf("the free space at %s: %w", path, err)
	}
	//nolint:gosec,unconvert // the field types differ between systems, and none is negative
	// Their sum leaves out the blocks kept for root, as df does.
	size, blocks, unused, avail := uint64(st.Bsize), uint64(st.Blocks), uint64(st.Bfree), uint64(st.Bavail)
	return (blocks - unused) * size, avail * size, nil
}
