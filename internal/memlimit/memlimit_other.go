//go:build !linux

// Package memlimit sets GOMEMLIMIT from the container's cgroup memory limit (Linux only).
package memlimit

import "log/slog"

// Apply is a no-op outside Linux.
func Apply(*slog.Logger) {}
