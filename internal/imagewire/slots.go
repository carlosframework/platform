package imagewire

import (
	"strconv"
	"strings"
)

// SlotsFrom is how many helper jobs a box runs at once (spec §9):
// CARLOS_IMAGE_SLOTS when it is a positive integer, else half the box's
// vCPUs, at least 1. The edge's admission and the helper socket's
// MaxConnections both take it, so it is worked out here only.
func SlotsFrom(getenv func(string) string, ncpu int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(getenv("CARLOS_IMAGE_SLOTS"))); err == nil && n > 0 {
		return n
	}
	return max(1, ncpu/2)
}
