package config

import (
	"os"
	"path"
	"strconv"
	"strings"
)

// machineMemory is the memory this process can really use, in bytes: physical
// memory, or the limit of its container or systemd unit when that is lower. It
// is 0 where it can't be read, which includes macOS. Tests replace it.
var machineMemory = func() int64 {
	return availableMemory(func(path string) string {
		b, _ := os.ReadFile(path)
		return string(b)
	})
}

func availableMemory(read func(path string) string) int64 {
	var total int64
	for line := range strings.Lines(read("/proc/meminfo")) {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "MemTotal:" {
			kib, _ := strconv.ParseInt(fields[1], 10, 64)
			total = kib << 10
		}
	}

	limits := []string{"/sys/fs/cgroup/memory/memory.limit_in_bytes"} // cgroup v1
	for line := range strings.Lines(read("/proc/self/cgroup")) {
		// cgroup v2: the limit may be on our own group or any one above it.
		if group, ok := strings.CutPrefix(strings.TrimSpace(line), "0::/"); ok {
			for {
				limits = append(limits, path.Join("/sys/fs/cgroup", group, "memory.max"))
				if group == "" || group == "." {
					break
				}
				group = path.Dir(group)
			}
		}
	}
	for _, name := range limits {
		// A missing file, "max", or a v1 limit near 2^63 means no limit.
		limit, err := strconv.ParseInt(strings.TrimSpace(read(name)), 10, 64)
		if err == nil && limit > 0 && (total == 0 || limit < total) {
			total = limit
		}
	}
	return total
}
