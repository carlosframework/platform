package cgroup

import (
	"errors"
	"testing"
)

func memTotal(n int64) func() (int64, error) {
	return func() (int64, error) { return n, nil }
}

// TestFleetGate pins root's view of fleet sizes (#892 S2, ruling P2/P4):
// small..xlarge and today's parent set pass on every box; a fleet row, or
// a parent only a fleet row makes valid, needs a fleet box, a systemd
// unit, a readable MemTotal and the box's budget.
func TestFleetGate(t *testing.T) {
	const gib = int64(1) << 30
	size := func(name string) Limit {
		s, ok := SizeByName(name)
		if !ok {
			t.Fatalf("no size %q", name)
		}
		return s.Limit
	}
	xlarge := size("xlarge")
	fleet := func(total int64) FleetGate { return FleetGate{Fleet: true, MemTotal: memTotal(total)} }
	broken := FleetGate{Fleet: true, MemTotal: func() (int64, error) { return 0, errors.New("no meminfo") }}
	type check struct {
		name   string
		gate   FleetGate
		parent bool
		l      Limit
		gvisor bool
		ok     bool
	}
	for _, c := range []check{
		// The zero gate: every shared box today.
		{"zero gen 4g", FleetGate{}, false, size("4g"), false, false},
		{"zero gen xlarge", FleetGate{}, false, xlarge, false, true},
		{"zero gen small gvisor", FleetGate{}, false, size("small"), true, true},
		{"zero parent xlarge+xlarge", FleetGate{}, true, Limit{MemoryMax: 4 * gib}, false, true},
		{"zero parent 4g+xlarge", FleetGate{}, true, Limit{MemoryMax: 6 * gib}, false, false},
		{"zero parent 4g alone", FleetGate{}, true, Limit{MemoryMax: 4 * gib}, true, true}, // = xlarge+xlarge
		{"zero gen 3 GiB", FleetGate{}, false, Limit{MemoryMax: 3 * gib}, false, false},
		// A fleet box with exactly enough.
		{"5 GiB gen 4g", fleet(5 * gib), false, size("4g"), false, true},
		{"5 GiB-1 gen 4g", fleet(5*gib - 1), false, size("4g"), false, false},
		// An 8 GiB fleet box: budget 7 GiB.
		{"8 GiB gen 6g", fleet(8 * gib), false, size("6g"), false, true},
		{"8 GiB gen 8g", fleet(8 * gib), false, size("8g"), false, false},
		{"8 GiB parent 4g+4g", fleet(8 * gib), true, Limit{MemoryMax: 8 * gib}, false, false},
		{"8 GiB parent 4g+xlarge", fleet(8 * gib), true, Limit{MemoryMax: 6 * gib}, false, true},
		{"8 GiB parent 4g+xlarge gvisor", fleet(8 * gib), true, Limit{MemoryMax: 6 * gib}, true, false},
		{"8 GiB gen 4g gvisor", fleet(8 * gib), false, size("4g"), true, false},
		{"8 GiB gen xlarge gvisor", fleet(8 * gib), false, xlarge, true, true},
		{"8 GiB gen arbitrary", fleet(8 * gib), false, Limit{MemoryMax: 3*gib + 12345}, false, false},
		{"8 GiB parent arbitrary", fleet(8 * gib), true, Limit{MemoryMax: 5*gib + 1}, false, false},
		{"8 GiB gen 0", fleet(8 * gib), false, Limit{}, false, false},
		// A fleet box whose MemTotal cannot be read.
		{"broken gen 4g", broken, false, size("4g"), false, false},
		{"broken parent 6 GiB", broken, true, Limit{MemoryMax: 6 * gib}, false, false},
		{"broken gen xlarge", broken, false, xlarge, false, true},
		{"broken parent 4 GiB", broken, true, Limit{MemoryMax: 4 * gib}, false, true},
		{"nil MemTotal gen 4g", FleetGate{Fleet: true}, false, size("4g"), false, false},
		// MemTotal set but no fleet: refused whatever the memory.
		{"not fleet 256 GiB gen 4g", FleetGate{MemTotal: memTotal(256 * gib)}, false, size("4g"), false, false},
		{"256 GiB gen 192g", fleet(256 * gib), false, size("192g"), false, true},
	} {
		var err error
		if c.parent {
			err = c.gate.ParentAllowed(c.l, c.gvisor)
		} else {
			err = c.gate.GenAllowed(c.l, c.gvisor)
		}
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
		if err != nil && !errors.Is(err, ErrFleetSize) {
			t.Errorf("%s: err %v is not ErrFleetSize", c.name, err)
		}
	}
}

func TestParseMemTotal(t *testing.T) {
	got, err := ParseMemTotal([]byte("MemTotal:       32600364 kB\nMemFree:         1000 kB\n"))
	if err != nil || got != 32600364*1024 {
		t.Errorf("ParseMemTotal = %d, %v; want %d", got, err, int64(32600364)*1024)
	}
	for _, bad := range []string{"", "MemFree: 1 kB\n", "MemTotal: x kB\n", "MemTotal: 12 MB\n", "MemTotal: -1 kB\n", "MemTotal: 0 kB\n"} {
		if n, err := ParseMemTotal([]byte(bad)); err == nil {
			t.Errorf("ParseMemTotal(%q) = %d, nil; want an error", bad, n)
		}
	}
}
