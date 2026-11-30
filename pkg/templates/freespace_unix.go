//go:build unix

package templates

import "syscall"

// freeSpace is the space an unprivileged writer has on the disk dir is on.
func freeSpace(dir string) (uint64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true //nolint:gosec,unconvert // the field types differ by platform
}
