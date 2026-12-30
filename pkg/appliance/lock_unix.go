//go:build unix

package appliance

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func tryLock(dir string) (func(), error) {
	f, err := os.Open(dir) //nolint:gosec // the appliance's own state directory
	if err != nil {
		return nil, fmt.Errorf("locking jobs: %w", err)
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errLocked
		}
		return nil, fmt.Errorf("locking jobs in %s: %w", dir, err)
	}
	// A child forked meanwhile holds the descriptor until it execs, so a close alone would leave the
	// lock held. A crash still drops the lock with the process.
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
