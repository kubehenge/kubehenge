//go:build !unix

package templates

func freeSpace(string) (uint64, bool) { return 0, false }
