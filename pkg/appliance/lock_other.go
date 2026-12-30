//go:build !unix

package appliance

import "sync"

var locked sync.Map

func tryLock(dir string) (func(), error) {
	if _, held := locked.LoadOrStore(dir, true); held {
		return nil, errLocked
	}
	return func() { locked.Delete(dir) }, nil
}
