// Package memlimit sets GOMEMLIMIT from the container's cgroup memory limit,
// so the Go GC works harder before the kernel OOM-kills the process.
package memlimit

import (
	"log/slog"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// Apply sets the soft memory limit to 90% of the cgroup v2 (or v1) limit,
// unless GOMEMLIMIT is set explicitly.
func Apply(log *slog.Logger) {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	for _, path := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		b, err := os.ReadFile(path) //nolint:gosec // fixed cgroup file path
		if err != nil {
			continue
		}
		v := strings.TrimSpace(string(b))
		if v == "max" {
			return
		}
		limit, err := strconv.ParseInt(v, 10, 64)
		if err != nil || limit <= 0 || limit > 1<<50 {
			return
		}
		soft := limit / 10 * 9
		debug.SetMemoryLimit(soft)
		log.Info("memory limit from cgroup", "cgroup_bytes", limit, "gomemlimit_bytes", soft)
		return
	}
}
