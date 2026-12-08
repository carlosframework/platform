package host

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
)

// cgroupInstancesSliceDir is the nested layout's parent slice
// (instancectl's parentSlices under the cgroup root): every nested host has
// its slice, carlos-instances-<id>.slice, below it, and its units (run,
// generations, sidecar, seed, cmd, rootfs) below that. The sampler's unit
// scans read only system.slice and carlos.slice's own children, so before
// this no nested instance had a reading at all, on any box.
const cgroupInstancesSliceDir = "/sys/fs/cgroup/carlos.slice/carlos-instances.slice"

// nestedStart is what the nested layout held when this agent started,
// taken before the activator can start anything: the cgroup ids of every
// unit then under a host's slice. Nested units are bound to carlos-edge
// (BindsTo=), so a previous agent's units stop with it, but a stop can
// still be in flight when this agent starts. A reading that includes one
// of them is never vouched (unitRaw.leftover). unswept says the layout
// could not be listed, so nothing in it is known to be this agent's.
type nestedStart struct {
	ids     map[uint64]bool
	unswept bool
}

// snapshotNestedUnits records root's unit cgroups for nestedStart. A box
// with no nested layout (root absent) holds none.
func snapshotNestedUnits(root string) nestedStart {
	slices, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nestedStart{}
		}
		return nestedStart{unswept: true}
	}
	st := nestedStart{ids: map[uint64]bool{}}
	for _, s := range slices {
		if !s.IsDir() || !strings.HasSuffix(s.Name(), ".slice") {
			continue
		}
		units, err := os.ReadDir(filepath.Join(root, s.Name()))
		if err != nil {
			st.unswept = true
			continue
		}
		for _, u := range units {
			if !u.IsDir() || !strings.HasSuffix(u.Name(), ".service") {
				continue
			}
			id, ok := cgroupID(filepath.Join(root, s.Name(), u.Name()))
			if !ok {
				st.unswept = true
				continue
			}
			st.ids[id] = true
		}
	}
	return st
}

// nestedUnitReadings reads each host's nested units and sums them into one
// reading per host, keyed carlos-exec@<host>: the name a flat host's
// processes report under, so the console's per-host match and its tenant
// filter need no change. It reads the unit cgroups, never the host's
// slice: a unit's cgroup is new at each start, while the slice keeps the
// charges of units that stopped, an earlier tenant's included. A host with
// no slice (not nested here) is skipped. The reading is a leftover when
// any unit in it was there when the agent started, its id cannot be read,
// or the start could not be swept.
//
// A host's units are those of its copy's slice and of each of its worker
// slices (process sizes, #1743 spec §6.5): a capped worker runs in a
// sibling of the copy's slice, and its use is the host's. The worker
// slices are the ones physically present, found in one listing of root
// per call (nestedWorkerSlices), whatever the setting says. A root that
// cannot be listed leaves every reading a leftover: it may lack a worker.
func nestedUnitReadings(root string, hosts []string, start nestedStart) map[string]unitRaw {
	workers, listed := nestedWorkerSlices(root)
	out := map[string]unitRaw{}
	for _, host := range hosts {
		own := append([]string{instancectl.SliceName(host)}, workers[provision.InstanceID(host)]...)
		var parts []unitRaw
		var members []string
		leftover := start.unswept || !listed
		for _, slice := range own {
			dir := filepath.Join(root, slice)
			units, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, u := range units {
				if !u.IsDir() || !strings.HasSuffix(u.Name(), ".service") {
					continue
				}
				ud := filepath.Join(dir, u.Name())
				id, ok := cgroupID(ud)
				if !ok || start.ids[id] {
					leftover = true
				}
				members = append(members, u.Name()+"#"+strconv.FormatUint(id, 10))
				parts = append(parts, readUnitRaw(ud))
			}
		}
		if len(parts) == 0 {
			continue
		}
		sum := sumUnitRaw(parts)
		sum.leftover = leftover
		sort.Strings(members)
		sum.members = strings.Join(members, ",")
		out[cgroup.ExecName(host)] = sum
	}
	return out
}

// nestedWorkerSlices lists root once: the worker slices in it, by the
// decoded instance ID of their copy (instancectl.ParseWorkerSliceName,
// which accepts only the name WorkerSliceNameOf builds). An absent root
// holds none; listed is false when root could not be listed otherwise.
func nestedWorkerSlices(root string) (workers map[string][]string, listed bool) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, errors.Is(err, fs.ErrNotExist)
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		if iid, _, ok := instancectl.ParseWorkerSliceName(ent.Name()); ok {
			if workers == nil {
				workers = map[string][]string{}
			}
			workers[iid] = append(workers[iid], ent.Name())
		}
	}
	return workers, true
}

// sumUnitRaw adds readings of one host's cgroups. A field is summed only
// when every part has it: a partial CPU sum would make a wrong delta. The
// peak is left unset, since peaks of different cgroups do not add.
func sumUnitRaw(parts []unitRaw) unitRaw {
	add := func(get func(unitRaw) *int64) *int64 {
		var total int64
		for _, p := range parts {
			v := get(p)
			if v == nil {
				return nil
			}
			total += *v
		}
		return &total
	}
	out := unitRaw{
		cpuUsec:    add(func(u unitRaw) *int64 { return u.cpuUsec }),
		memBytes:   add(func(u unitRaw) *int64 { return u.memBytes }),
		readBytes:  add(func(u unitRaw) *int64 { return u.readBytes }),
		writeBytes: add(func(u unitRaw) *int64 { return u.writeBytes }),
	}
	for _, p := range parts {
		out.leftover = out.leftover || p.leftover
	}
	return out
}
