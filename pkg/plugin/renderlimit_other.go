//go:build !linux || race

package plugin

// Only Linux, where the interface runs, limits the memory. The race detector maps more than the limit
// before the render starts.
func limitMemory(uint64) {}
