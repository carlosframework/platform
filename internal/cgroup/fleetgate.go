package cgroup

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
)

// ErrFleetSize is FleetGate's refusal: a limit this box does not run.
var ErrFleetSize = errors.New("cgroup: not a size this box runs")

// FleetMemoryBudget is how much of a box's memory its fleet-size copies
// may take (#892 S2): total less max(1 GiB, total/8), never below zero.
func FleetMemoryBudget(totalBytes int64) int64 {
	reserve := totalBytes / 8
	if reserve < 1<<30 {
		reserve = 1 << 30
	}
	if b := totalBytes - reserve; b > 0 {
		return b
	}
	return 0
}

// FleetGate is root's view of whether this box may run fleet sizes.
type FleetGate struct {
	Fleet    bool                  // CARLOS_FLEET set in root's host.env
	MemTotal func() (int64, error) // /proc/meminfo MemTotal in bytes
}

// GenAllowed is whether one generation (or a unit's slice) may carry l: a
// shared size on every box; a fleet size only on a fleet box, in a systemd
// (not gVisor) unit, within the box's FleetMemoryBudget. Anything else,
// and every fleet size under the zero gate, is ErrFleetSize.
func (g FleetGate) GenAllowed(l Limit, gvisor bool) error {
	if _, ok := SharedSizeOf(l); ok {
		return nil
	}
	if _, ok := SizeOf(l); !ok {
		return fmt.Errorf("%w: memory %d is not a platform size", ErrFleetSize, l.MemoryMax)
	}
	return g.fits(l, gvisor)
}

// ParentAllowed is whether a generation parent may carry l: today's set
// (one or two of small..xlarge) on every box; a limit only a fleet size
// makes valid under GenAllowed's fleet, sandbox and budget conditions, the
// overlap's whole sum within the budget (ruling P4).
func (g FleetGate) ParentAllowed(l Limit, gvisor bool) error {
	if ValidSharedParentLimit(l) {
		return nil
	}
	if !ValidParentLimit(l) {
		return fmt.Errorf("%w: memory %d is not one size or two", ErrFleetSize, l.MemoryMax)
	}
	return g.fits(l, gvisor)
}

func (g FleetGate) fits(l Limit, gvisor bool) error {
	if !g.Fleet {
		return fmt.Errorf("%w: memory %d is a fleet size and this box is in no fleet", ErrFleetSize, l.MemoryMax)
	}
	if gvisor {
		return fmt.Errorf("%w: memory %d is a fleet size and a gVisor unit takes none", ErrFleetSize, l.MemoryMax)
	}
	if g.MemTotal == nil {
		return fmt.Errorf("%w: memory %d is a fleet size and the box's memory is unknown", ErrFleetSize, l.MemoryMax)
	}
	total, err := g.MemTotal()
	if err != nil {
		return fmt.Errorf("%w: memory %d is a fleet size and the box's memory is unknown: %v", ErrFleetSize, l.MemoryMax, err)
	}
	if budget := FleetMemoryBudget(total); l.MemoryMax > budget {
		return fmt.Errorf("%w: memory %d is over this box's fleet budget %d", ErrFleetSize, l.MemoryMax, budget)
	}
	return nil
}

// ParseMemTotal is /proc/meminfo's MemTotal in bytes. A missing, malformed
// or non-positive line, or a unit other than kB, is an error.
func ParseMemTotal(meminfo []byte) (int64, error) {
	sc := bufio.NewScanner(bytes.NewReader(meminfo))
	for sc.Scan() {
		f := bytes.Fields(sc.Bytes())
		if len(f) == 0 || string(f[0]) != "MemTotal:" {
			continue
		}
		if len(f) != 3 || string(f[2]) != "kB" {
			return 0, fmt.Errorf("meminfo: MemTotal line %q", sc.Text())
		}
		kb, err := strconv.ParseInt(string(f[1]), 10, 64)
		if err != nil || kb <= 0 || kb > (1<<53)/1024 {
			return 0, fmt.Errorf("meminfo: MemTotal %q", f[1])
		}
		return kb * 1024, nil
	}
	return 0, errors.New("meminfo: no MemTotal")
}

// ReadMemTotal is ParseMemTotal of the file at path (/proc/meminfo).
func ReadMemTotal(path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return ParseMemTotal(b)
}
