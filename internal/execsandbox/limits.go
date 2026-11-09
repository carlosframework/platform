package execsandbox

import (
	"os"

	"github.com/carlosframework/platform/internal/cgroup"
)

const GVisorOverhead int64 = 32 << 20
const GVisorTaskOverhead int64 = 64

// Physical is applied once, only for FamilyGVisor. Shares use the logical tier.
func Physical(tier cgroup.Limit) cgroup.Limit {
	tier.MemoryMax += GVisorOverhead
	return tier
}

func PhysicalTasks(native int64) int64         { return native + GVisorTaskOverhead }
func GuestMemoryLimit(tier cgroup.Limit) int64 { return cgroup.HighOf(tier.MemoryMax) }

// KernelMemoryHigh is the byte value read back from cgroup v2, which stores
// memory.high in pages. Configuration and systemctl show keep the exact value.
func KernelMemoryHigh(expected int64) int64 {
	page := int64(os.Getpagesize())
	return expected / page * page
}
