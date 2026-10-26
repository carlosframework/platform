package host

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cgroup"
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

// readSizeInForce is the size host's cgroup holds (spec §5.4 "Read-back"):
// memory.max of generation gen's unit when gen > 0 and the unit's cgroup
// exists, else of the host's slice, matched to a size row on memory alone.
// It reads cgroupfs, what systemd wrote and the kernel holds, and asks
// root nothing. No slice, an unreadable file, "max" or a value that is no
// row: false.
func readSizeInForce(cgroupRoot, host string, gen uint64) (cgroup.Size, bool) {
	dir := filepath.Join(cgroupRoot, instancectl.SliceControlGroup(host))
	if gen > 0 {
		unit := filepath.Join(dir, instancectl.GenUnitName(host, gen))
		switch _, err := os.Stat(unit); {
		case err == nil:
			dir = unit
		case !errors.Is(err, fs.ErrNotExist):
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
	return cgroup.SizeOf(cgroup.Limit{MemoryMax: n})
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

// rowSizeCell is the size cell of an activator-managed row the layout pass
// calls word: "" with no source armed (the report is as it was before
// sizes), "-" for a row that is not nested (no live size there) or not an
// awake instance (asleep, or a worker), else sizeCell over the cgroup's
// read-back.
func rowSizeCell(src *sizeSource, host string, word activator.Layout) string {
	if src == nil {
		return ""
	}
	if word != activator.LayoutNested {
		return "-"
	}
	st, awake := src.svc.SizeState(host)
	if !awake {
		return "-"
	}
	inForce, ok := readSizeInForce(src.cgroupRoot, host, st.Gen)
	return sizeCell(inForce, ok, st)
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
