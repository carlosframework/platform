package host

import (
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
)

// headroomFor is the reading the edges loop publishes: nil unless the box
// has the region-HA capability. A box that publishes headroom is rewritten
// on every timed pass, so a one-box region (flag off) must not carry one.
func headroomFor(caps []string, dataDir string, reg *registry.Registry) *edgeHeadroom {
	if len(caps) == 0 {
		return nil
	}
	return readHeadroom(dataDir, awakeCount(reg))
}

// parseMemAvailableMiB returns the MemAvailable line in MiB, or 0.
func parseMemAvailableMiB(meminfo string) int64 {
	for _, line := range strings.Split(meminfo, "\n") {
		rest, ok := strings.CutPrefix(line, "MemAvailable:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0
		}
		kb, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0
		}
		return kb / 1024
	}
	return 0
}
