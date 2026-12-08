package host

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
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
// Service's own backend), NoteSize says a row's size column may have
// moved, and WorkerShared says a running worker is in its copy's slice
// though its row names a process size for it (#1743). Production's is the
// agent's *activator.Service.
type sizeStater interface {
	SizeState(host string) (activator.SizeState, bool)
	NoteSize(host string)
	WorkerShared(host, worker string) bool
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
// instances have no observed sandbox; only nested instances have a size
// read-back. An awake nested row's cell is web's, then one
// " <worker>:<cell>" per worker with a process size or a capped slice of
// its own (workerSizeCells); a row with neither has web's cell alone.
func rowSizeCell(src *sizeSource, rt registry.Route, word activator.Layout) (size, sandbox string) {
	if src == nil {
		return "", ""
	}
	st, awake := src.svc.SizeState(rt.Host)
	if !awake {
		return "-", ""
	}
	if st.Unit != "" {
		sandbox = string(st.Sandbox)
	}
	if word != activator.LayoutNested {
		return "-", sandbox
	}
	inForce, ok := readSizeInForce(src.cgroupRoot, rt.Host, st.Unit, st.Sandbox)
	shared := func(worker string) bool { return src.svc.WorkerShared(rt.Host, worker) }
	return sizeCell(inForce, ok, st) + workerSizeCells(src.cgroupRoot, rt, shared), sandbox
}

// workerShared is a worker's cell while it runs in its copy's slice, or
// will from its next start, though its row names a size for it (spec
// §6.7: an older root, a pending start, a size this box does not know).
const workerShared = "shared" // PZ-25

// workerSize is one worker of a copy as status sees it: the size its row
// asks for, and what its own slice holds.
type workerSize struct {
	// named: the row's process_sizes column names a size for it. want is
	// that size when it is a fleet size, "" when it is not one (the agent
	// then starts it shared, PZ-R35).
	named bool
	want  string
	// inForce is the fleet size its own slice's memory.max holds; "" with
	// no slice, or an uncapped one ("max": a reverted residue). unread: the
	// slice is there and its memory.max could not be read as a fleet size.
	inForce string
	unread  bool
	// running: its own slice is not known to be empty.
	running bool
}

// workerSizes is every worker of rt's copy with a process size in rt's
// column or a slice of its own physically present (hostSliceCgroups,
// whatever the column says), by name. The column is the registry's, which
// checks its shape only, so each size is checked with cgroup.FleetSize. A
// listing that fails leaves each named worker unread, never "no slice".
func workerSizes(cgroupRoot string, rt registry.Route) map[string]*workerSize {
	out := map[string]*workerSize{}
	for name, size := range registry.ParseProcessSizes(rt.ProcessSizes) {
		w := &workerSize{named: true}
		if _, known := cgroup.SizeByName(size); known && cgroup.FleetSize(size) {
			w.want = size
		}
		out[name] = w
	}
	dirs, err := hostSliceCgroups(cgroupRoot, rt.Host)
	if err != nil {
		for _, w := range out {
			w.unread = true
		}
		return out
	}
	for _, dir := range dirs[1:] {
		_, name, ok := instancectl.ParseWorkerSliceName(filepath.Base(dir))
		if !ok {
			continue
		}
		w := out[name]
		if w == nil {
			w = &workerSize{}
		}
		if !readWorkerSlice(dir, w) {
			continue
		}
		out[name] = w
	}
	return out
}

// readWorkerSlice fills w from a worker slice's memory.max and
// cgroup.events. false: the slice went between the listing and the read.
func readWorkerSlice(dir string, w *workerSize) bool {
	b, err := os.ReadFile(filepath.Join(dir, "memory.max"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false
	case err != nil:
		w.unread = true
	case strings.TrimSpace(string(b)) == "max":
	default:
		w.inForce, w.unread = fleetSizeOf(strings.TrimSpace(string(b)))
	}
	events, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		w.running = true
	default:
		w.running = !slices.Contains(strings.Split(string(events), "\n"), "populated 0")
	}
	return true
}

// fleetSizeOf is the fleet size whose memory limit is the memory.max value
// v; unread when v is no fleet size's.
func fleetSizeOf(v string) (name string, unread bool) {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return "", true
	}
	for _, size := range cgroup.Sizes {
		if cgroup.FleetSize(size.Name) && size.Limit.MemoryMax == n {
			return size.Name, false
		}
	}
	return "", true
}

// cell is w's status cell (spec §6.7), and false when it has none:
//
//   - "shared" while the running worker is in its copy's slice
//     (WorkerShared), or its row names a size and it has no capped slice;
//   - "?" when its slice could not be read;
//   - the size in force when it is the one wanted, else in force ">"
//     wanted, where a worker with no fleet size in its row wants
//     "shared": a cleared setting takes effect at its next start;
//   - nothing for a worker its row does not name whose slice is uncapped
//     or empty: a residue that runs nothing.
func (w *workerSize) cell(shared bool) (string, bool) {
	want := w.want
	if want == "" {
		want = workerShared
	}
	switch {
	case shared:
		return workerShared, true
	case w.unread:
		return "?", true
	case w.inForce == "":
		return workerShared, w.named
	case !w.named && !w.running:
		return "", false
	case w.inForce == want:
		return w.inForce, true
	}
	return w.inForce + ">" + want, true
}

// workerSizeCells is the worker half of an awake nested row's size cell:
// one " <worker>:<cell>" per worker of rt's copy that has one, sorted by
// name; "" for a copy with no process size and no capped worker slice, so
// the plain row's cell is web's alone. shared is the activator's
// WorkerShared for this copy, asked only of a worker its row names.
func workerSizeCells(cgroupRoot string, rt registry.Route, shared func(worker string) bool) string {
	all := workerSizes(cgroupRoot, rt)
	names := make([]string, 0, len(all))
	for name := range all {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		w := all[name]
		if c, ok := w.cell(w.named && shared(name)); ok {
			b.WriteString(" " + name + ":" + c)
		}
	}
	return b.String()
}

// sizeCommittedMiB is the box's committed figure (spec §5.5): the sum, in
// MiB, of the memory limit of the size each awake instance runs at, from
// the activator's SizeState (whose Want is the effective size for the
// entry's current build), and of each of its workers' process sizes
// (#1743 spec §6.5): the fleet size its row names, or, for a worker its
// row no longer sizes that still runs in a capped slice of its own, that
// slice's size until its next start. An asleep row counts nothing, nor do
// its workers. nil with no source armed. It reads the activator's memory, the
// builds' manifests and the worker slices on disk, never the store.
func sizeCommittedMiB(src *sizeSource, routes []registry.Route) *int64 {
	if src == nil {
		return nil
	}
	var mib int64
	for _, rt := range routes {
		if rt.Kind != "instance" {
			continue
		}
		st, awake := src.svc.SizeState(rt.Host)
		if !awake {
			continue
		}
		mib += st.Want.Limit.MemoryMax >> 20
		for _, w := range workerSizes(src.cgroupRoot, rt) {
			size := w.want
			if size == "" && w.running {
				size = w.inForce
			}
			if s, ok := cgroup.SizeByName(size); ok {
				mib += s.Limit.MemoryMax >> 20
			}
		}
	}
	return &mib
}
