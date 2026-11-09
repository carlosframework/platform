package host

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
)

// sizeStater is the activator's live-size view (#329, spec §5.4):
// SizeState answers for an awake instance that is not a worker, with the
// size its route and build run at now (activator.EffectiveSize through the
// Service's own backend), and NoteSize says a row's size column may have
// moved. Production's is the agent's *activator.Service.
type sizeStater interface {
	SizeState(host string) (activator.SizeState, bool)
	NoteSize(host string)
}

var _ sizeStater = (*activator.Service)(nil)

// sizeSource is what the agent's status tick and provisioning passes read
// sizes through: the activator Service and the cgroup root to read the
// size in force from. The Service's SizeState already computes the wanted
// size through the Service's own backend (the *SplitBackend the agent
// builds), so no second reference to that backend is kept here.
type sizeSource struct {
	svc        sizeStater
	cgroupRoot string
}

// armedSizeSource is the box's size source: nil until RunAgent builds the
// activator Service, and on a box with none.
var armedSizeSource atomic.Pointer[sizeSource]

// armSizeSource publishes svc as the box's size source, reading the size
// in force under cgroupRoot.
func armSizeSource(svc *activator.Service, cgroupRoot string) {
	armedSizeSource.Store(&sizeSource{svc: svc, cgroupRoot: cgroupRoot})
}

// noteSizeChanged is the provisioning passes' PolicyChanged: a converge
// that moved a row's policy columns tells the activator, whose next sweep
// compares the size column at once rather than at its backstop. An
// egress-only change makes a compare and no write. Before the activator is
// armed, and on a box with none, it does nothing.
func noteSizeChanged(host string) {
	if src := armedSizeSource.Load(); src != nil {
		src.svc.NoteSize(host)
	}
}

// readSizeInForce reads gVisor limits from the retained unit. Native runs use
// the slice unless a generation cgroup exists; that cgroup holds the serving
// limit while the slice may hold a swap budget. Only gVisor adds overhead.
func readSizeInForce(cgroupRoot, host, unit string, sandbox execsandbox.Family) (cgroup.Size, bool) {
	family, valid := instancectl.UnitFamily(unit)
	if !valid || family != sandbox {
		return cgroup.Size{}, false
	}
	dir := filepath.Join(cgroupRoot, instancectl.SliceControlGroup(host), unit)
	if sandbox == execsandbox.FamilySystemd {
		slice := filepath.Dir(dir)
		_, _, gen := instancectl.ParseGenUnitName(unit)
		_, _, rootfsGen := instancectl.ParseRootfsGenUnitName(unit)
		if !gen && !rootfsGen {
			dir = slice
		} else if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
			dir = slice
		} else if err != nil {
			return cgroup.Size{}, false
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "memory.max"))
	if err != nil {
		return cgroup.Size{}, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return cgroup.Size{}, false
	}
	for _, size := range cgroup.Sizes {
		limit := size.Limit
		if sandbox == execsandbox.FamilyGVisor {
			limit = execsandbox.Physical(limit)
		}
		if limit.MemoryMax == n {
			return size, true
		}
	}
	return cgroup.Size{}, false
}

// sizeCell is an awake nested row's size cell (spec §5.6): "swap" while a
// swap holds the parent, "?" when the size in force could not be read, the
// size's name when it is the one wanted, else in force ">" wanted.
func sizeCell(inForce cgroup.Size, ok bool, st activator.SizeState) string {
	switch {
	case st.Raised:
		return "swap"
	case !ok:
		return "?"
	case inForce.Name == st.Want.Name:
		return inForce.Name
	}
	return inForce.Name + ">" + st.Want.Name
}

// rowSizeCell reads size and sandbox from the same retained handle. Sleeping
// instances have no observed sandbox; only nested instances have a size read-back.
func rowSizeCell(src *sizeSource, host string, word activator.Layout) (size, sandbox string) {
	if src == nil {
		return "", ""
	}
	st, awake := src.svc.SizeState(host)
	if !awake {
		return "-", ""
	}
	if st.Unit != "" {
		sandbox = string(st.Sandbox)
	}
	if word != activator.LayoutNested {
		return "-", sandbox
	}
	inForce, ok := readSizeInForce(src.cgroupRoot, host, st.Unit, st.Sandbox)
	return sizeCell(inForce, ok, st), sandbox
}

// sizeCommittedMiB is the box's committed figure (spec §5.5): the sum, in
// MiB, of the memory limit of the size each awake instance runs at, from
// the activator's SizeState (whose Want is the effective size for the
// entry's current build). Asleep rows and workers count nothing. nil with
// no source armed. It reads the activator's memory and the builds'
// manifests on disk, never the store.
func sizeCommittedMiB(src *sizeSource, routes []registry.Route) *int64 {
	if src == nil {
		return nil
	}
	var mib int64
	for _, rt := range routes {
		if rt.Kind != "instance" {
			continue
		}
		if st, awake := src.svc.SizeState(rt.Host); awake {
			mib += st.Want.Limit.MemoryMax >> 20
		}
	}
	return &mib
}
