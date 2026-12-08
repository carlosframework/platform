package instancectl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
)

// HostSlices is every slice of host's copy (spec §6.5): its SliceName
// first, then each of its worker slices physically present under
// <cgroupRoot>/carlos.slice/carlos-instances.slice, sorted. It lists what
// exists, not what the setting says: a cleared setting does not stop a
// running worker until its next start. An absent parent is no slices yet,
// so the copy's slice alone; any other listing error is returned, never
// read as "no workers".
func HostSlices(cgroupRoot, host string) ([]string, error) {
	iid := provision.InstanceID(host)
	out := []string{SliceName(host)}
	entries, err := os.ReadDir(filepath.Join(cgroupRoot, parentSlices))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var workers []string
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		if id, _, ok := ParseWorkerSliceName(ent.Name()); ok && id == iid {
			workers = append(workers, ent.Name())
		}
	}
	sort.Strings(workers)
	return append(out, workers...), nil
}

// HostSlicesEmpty reports whether nothing of host's copy runs: true only
// when every slice of HostSlices is absent or its cgroup.events reads
// "populated 0". A listing or read error is false and the error, so a
// proof never mistakes an unreadable tree for an empty one.
func HostSlicesEmpty(cgroupRoot, host string) (bool, error) {
	all, err := HostSlices(cgroupRoot, host)
	if err != nil {
		return false, err
	}
	for _, slice := range all {
		b, err := os.ReadFile(filepath.Join(cgroupRoot, parentSlices, slice, "cgroup.events"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("%s: %w", slice, err)
		}
		if !slices.Contains(strings.Split(string(b), "\n"), "populated 0") {
			return false, nil
		}
	}
	return true, nil
}

// workerUnitGroups is a worker unit's group in its canonical worker
// slice, as an absolute cgroup path ("/" + parentSlices + "/<slice>/<unit>"),
// built from the DECODED instance ID; nil for any other unit or an ID
// that does not decode. A proof of a worker unit reads it beside the
// copy-slice path, whatever the setting says (spec §6.5).
func workerUnitGroups(unit string) []string {
	esc, name, ok := ParseWorkerUnitName(unit)
	if !ok {
		return nil
	}
	iid, ok := Unescape(esc)
	if !ok {
		return nil
	}
	return []string{"/" + parentSlices + "/" + WorkerSliceNameOf(iid, name) + "/" + unit}
}

// slicesIdle is nil when none of the given slices of a copy holds a
// process: each is absent or its cgroup.events reads "populated 0". A
// populated one is ErrClaimUnitBusy, naming it; a read error is returned
// as it is, never read as idle. The caller lists the slices (HostSlices).
func slicesIdle(cgroupRoot string, names []string) error {
	for _, slice := range names {
		b, err := os.ReadFile(filepath.Join(cgroupRoot, parentSlices, slice, "cgroup.events"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: %w", slice, err)
		}
		if !slices.Contains(strings.Split(string(b), "\n"), "populated 0") {
			return fmt.Errorf("%s holds a process: %w", slice, ErrClaimUnitBusy) // PZ-R20
		}
	}
	return nil
}
