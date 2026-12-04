//go:build !unix

package templates

// freeSpace is unknown here, so the build does not refuse for lack of it.
func freeSpace(string) (uint64, bool) { return 0, false }
