package cgroup

// Size is a named instance size (#329): a memory limit and the CPU and IO
// shares that go with it. Like the tiers, sizes are PLATFORM-chosen; an
// operator picks a name, never a number.
type Size struct {
	Name   string
	Limit  Limit
	Shares Shares
}

// Sizes is the table of named sizes, smallest first: the source of every
// cgroup number (spec §5.1). TierDefault, TierChildren and SharesOf are
// derived from it, and ValidParentLimit and the strict validators accept
// its rows, which is why every row is a literal: a row built from any of
// them would be an initialization cycle.
//
// The first sharedSizes rows (small to xlarge) run on every box. Every row
// after them is a fleet size (#892 S2): 200% CPU per GiB, and only for a
// box of an owned fleet with the memory for it (FleetGate).
var Sizes = []Size{
	{Name: "small", Limit: Limit{MemoryMax: 256 << 20}, Shares: Shares{CPUWeight: 50, CPUQuotaPercent: 50, IOWeight: 50}},
	{Name: "standard", Limit: Limit{MemoryMax: 512 << 20}, Shares: Shares{CPUWeight: 100, CPUQuotaPercent: 100, IOWeight: 100}},
	{Name: "large", Limit: Limit{MemoryMax: 1 << 30}, Shares: Shares{CPUWeight: 100, CPUQuotaPercent: 200, IOWeight: 100}},
	{Name: "xlarge", Limit: Limit{MemoryMax: 2 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 400, IOWeight: 200}},
	{Name: "4g", Limit: Limit{MemoryMax: 4 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 800, IOWeight: 200}},
	{Name: "6g", Limit: Limit{MemoryMax: 6 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 1200, IOWeight: 200}},
	{Name: "8g", Limit: Limit{MemoryMax: 8 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 1600, IOWeight: 200}},
	{Name: "12g", Limit: Limit{MemoryMax: 12 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 2400, IOWeight: 200}},
	{Name: "16g", Limit: Limit{MemoryMax: 16 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 3200, IOWeight: 200}},
	{Name: "24g", Limit: Limit{MemoryMax: 24 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 4800, IOWeight: 200}},
	{Name: "32g", Limit: Limit{MemoryMax: 32 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 6400, IOWeight: 200}},
	{Name: "48g", Limit: Limit{MemoryMax: 48 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 9600, IOWeight: 200}},
	{Name: "96g", Limit: Limit{MemoryMax: 96 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 19200, IOWeight: 200}},
	{Name: "192g", Limit: Limit{MemoryMax: 192 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 38400, IOWeight: 200}},
}

// sharedSizes is how many of Sizes' first rows are shared sizes: small,
// standard, large and xlarge, the sizes every box runs.
const sharedSizes = 4

// SizeByName is the size called name, matched exactly (no case folding).
func SizeByName(name string) (Size, bool) {
	for _, s := range Sizes {
		if s.Name == name {
			return s, true
		}
	}
	return Size{}, false
}

// SizeOf is the size whose memory limit is l, if any.
func SizeOf(l Limit) (Size, bool) {
	for _, s := range Sizes {
		if s.Limit == l {
			return s, true
		}
	}
	return Size{}, false
}

// SizeNames is the size names in table order, for messages. The slice is
// the caller's own.
func SizeNames() []string {
	names := make([]string, len(Sizes))
	for i, s := range Sizes {
		names[i] = s.Name
	}
	return names
}

// FleetSize is whether name is a fleet size: a row after xlarge (#892 S2).
// small..xlarge and names that are no size are not.
func FleetSize(name string) bool {
	for i, s := range Sizes {
		if s.Name == name {
			return i >= sharedSizes
		}
	}
	return false
}

// SharedSizeOf is SizeOf restricted to the shared sizes, small..xlarge:
// the rows every box runs, whatever its fleet.
func SharedSizeOf(l Limit) (Size, bool) {
	for _, s := range Sizes[:sharedSizes] {
		if s.Limit == l {
			return s, true
		}
	}
	return Size{}, false
}
