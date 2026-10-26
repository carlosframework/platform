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
var Sizes = []Size{
	{Name: "small", Limit: Limit{MemoryMax: 256 << 20}, Shares: Shares{CPUWeight: 50, CPUQuotaPercent: 50, IOWeight: 50}},
	{Name: "standard", Limit: Limit{MemoryMax: 512 << 20}, Shares: Shares{CPUWeight: 100, CPUQuotaPercent: 100, IOWeight: 100}},
	{Name: "large", Limit: Limit{MemoryMax: 1 << 30}, Shares: Shares{CPUWeight: 100, CPUQuotaPercent: 200, IOWeight: 100}},
	{Name: "xlarge", Limit: Limit{MemoryMax: 2 << 30}, Shares: Shares{CPUWeight: 200, CPUQuotaPercent: 400, IOWeight: 200}},
}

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
