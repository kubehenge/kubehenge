package main

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	limitPercent = 90
	kibibyte     = 1024
)

// Go otherwise lets the heap grow to twice what is live before collecting, past a limit it does not know of, into the kernel's out-of-memory kill.
func limitMemory() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	if limit, ok := memoryLimit("/sys/fs/cgroup", "/proc/self/cgroup", "/proc/meminfo"); ok {
		debug.SetMemoryLimit(limit / 100 * limitPercent)
	}
}

// A Proxmox VE container's limit sits on a parent the container cannot see, but lxcfs reports it as the total memory.
func memoryLimit(root, self, meminfo string) (int64, bool) {
	limit, ok := cgroupLimit(root, self)
	if total, known := memTotal(meminfo); known && (!ok || total < limit) {
		return total, true
	}
	return limit, ok
}

func cgroupLimit(root, self string) (int64, bool) {
	raw, err := os.ReadFile(self) //nolint:gosec // a fixed system file, or a test's
	if err != nil {
		return 0, false
	}
	root = filepath.Clean(root)
	var limit int64
	for line := range strings.Lines(string(raw)) {
		path, ok := strings.CutPrefix(strings.TrimSpace(line), "0::")
		if !ok {
			continue
		}
		dir := filepath.Join(root, path)
		if rel, err := filepath.Rel(root, dir); err != nil || !filepath.IsLocal(rel) {
			dir = root
		}
		for {
			if n, set := cgroupMax(filepath.Join(dir, "memory.max")); set && (limit == 0 || n < limit) {
				limit = n
			}
			if dir == root {
				break
			}
			dir = filepath.Dir(dir)
		}
	}
	return limit, limit > 0
}

func cgroupMax(file string) (int64, bool) {
	raw, err := os.ReadFile(file) //nolint:gosec // a fixed system file, or a test's
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	return n, err == nil && n > 0
}

func memTotal(file string) (int64, bool) {
	raw, err := os.ReadFile(file) //nolint:gosec // a fixed system file, or a test's
	if err != nil {
		return 0, false
	}
	for line := range strings.Lines(string(raw)) {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "MemTotal:"); ok {
			kib, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return kib * kibibyte, err == nil && kib > 0
		}
	}
	return 0, false
}
