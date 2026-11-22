//go:build linux

package instancectl

import "github.com/carlosframework/platform/internal/cgroup"

// hostMemTotal is /proc/meminfo's MemTotal in bytes: the box's memory,
// which the fleet budget is taken from.
func hostMemTotal() (int64, error) { return cgroup.ReadMemTotal("/proc/meminfo") }
