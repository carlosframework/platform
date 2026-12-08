package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

const (
	hostSlicesTestHost = "shop-a.example.com"
	cgroupParentSlices = "carlos.slice/carlos-instances.slice"
)

// sliceState is one slice of a test cgroup tree.
type sliceState uint8

const (
	sliceAbsent     sliceState = iota // no directory
	sliceIdle                         // cgroup.events reads "populated 0"
	slicePopulated                    // cgroup.events reads "populated 1"
	sliceUnreadable                   // a directory where cgroup.events should be
)

// hostSlicesTree is a temp cgroup root with the parent slice and the
// given slices under it, each as its state says.
func hostSlicesTree(t *testing.T, slices map[string]sliceState) string {
	t.Helper()
	root := t.TempDir()
	parent := filepath.Join(root, filepath.FromSlash(cgroupParentSlices))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, state := range slices {
		writeSliceState(t, filepath.Join(parent, name), state)
	}
	return root
}

func writeSliceState(t *testing.T, dir string, state sliceState) {
	t.Helper()
	events := filepath.Join(dir, "cgroup.events")
	var err error
	switch state {
	case sliceAbsent:
		return
	case sliceUnreadable:
		err = os.MkdirAll(events, 0o755)
	default:
		if err = os.MkdirAll(dir, 0o755); err != nil {
			break
		}
		v := "populated 0\nfrozen 0\n"
		if state == slicePopulated {
			v = "populated 1\nfrozen 0\n"
		}
		err = os.WriteFile(events, []byte(v), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// hostSlicesCase is one row of the proofs' table. The proofs take no
// setting: "setting cleared" is the same tree, and is its own row so the
// reading "the column says no worker, so there is none" has a test that
// refuses it (spec §6.5: what is physically present, whatever the setting).
type hostSlicesCase struct {
	name           string
	copy, worker   sliceState
	noParent       bool // the parent slice does not exist
	parentIsAFile  bool // the parent slice cannot be listed
	settingCleared bool
	empty, wantErr bool
}

var hostSlicesCases = []hostSlicesCase{
	{name: "only web", copy: slicePopulated, worker: sliceAbsent},
	{name: "only a worker", copy: sliceIdle, worker: slicePopulated},
	{name: "only a worker, setting cleared", copy: sliceIdle, worker: slicePopulated, settingCleared: true},
	{name: "only a worker, the copy's slice gone", copy: sliceAbsent, worker: slicePopulated, settingCleared: true},
	{name: "nothing", copy: sliceIdle, worker: sliceIdle, empty: true},
	{name: "absent parent", noParent: true, settingCleared: true, empty: true},
	{name: "unreadable worker slice", copy: sliceIdle, worker: sliceUnreadable, wantErr: true},
	{name: "unreadable parent", parentIsAFile: true, wantErr: true},
}

// tree builds the case's cgroup root, with the worker named worker.
func (tc hostSlicesCase) tree(t *testing.T, worker string) string {
	t.Helper()
	switch {
	case tc.noParent:
		return t.TempDir()
	case tc.parentIsAFile:
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "carlos.slice"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(cgroupParentSlices)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return root
	}
	return hostSlicesTree(t, map[string]sliceState{
		instancectl.SliceName(hostSlicesTestHost):               tc.copy,
		instancectl.WorkerSliceName(hostSlicesTestHost, worker): tc.worker,
		// Another copy's slices are never this copy's.
		instancectl.SliceName("shop-b.example.com"):               slicePopulated,
		instancectl.WorkerSliceName("shop-b.example.com", worker): slicePopulated,
	})
}

// hostSlicesBackend is a backend whose nested rows read root, with an
// empty flat layout: only the nested slices decide a proof.
func hostSlicesBackend(t *testing.T, root string) (*ExecBackend, registry.Route) {
	t.Helper()
	b := &ExecBackend{DataDir: t.TempDir(), RunDirOverride: t.TempDir(), CgroupRoot: root, ServedPools: eligibleSharedPools}
	b.openHostCleanup = func(string) (hostCleanup, error) { return &goldenHostCgroup{}, nil }
	b.sameBox.flatEvents = func(string) (bool, bool, error) { return false, false, nil }
	rt := nestedRoute(b, hostSlicesTestHost)
	if p := b.pathsFor(rt); p.layout != LayoutNested {
		t.Fatalf("the test row's layout is %s, not nested", p.layout)
	}
	return b, rt
}

// runHostSlicesCases runs every row against one proof, for both worker
// names: "mail-jobs" escapes differently from "sidekiq".
func runHostSlicesCases(t *testing.T, proof func(b *ExecBackend, rt registry.Route) (empty bool, err error)) {
	t.Helper()
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		for _, tc := range hostSlicesCases {
			t.Run(worker+"/"+tc.name, func(t *testing.T) {
				b, rt := hostSlicesBackend(t, tc.tree(t, worker))
				empty, err := proof(b, rt)
				if empty != tc.empty {
					t.Errorf("empty = %v, want %v (err %v)", empty, tc.empty, err)
				}
				if (err != nil) != tc.wantErr {
					t.Errorf("err = %v, want an error: %v", err, tc.wantErr)
				}
				if err != nil && empty {
					t.Errorf("empty with an error: %v", err)
				}
			})
		}
	}
}

func TestHAReleaseWaitsForAWorkerSlice(t *testing.T) {
	runHostSlicesCases(t, func(b *ExecBackend, rt registry.Route) (bool, error) {
		return b.hostSliceEmpty(rt)
	})
}

// ReplicaRetirementEmpty answers nil (empty), ErrFenced (not empty) or a
// read error (not empty).
func TestReplicaRetirementWaitsForAWorkerSlice(t *testing.T) {
	runHostSlicesCases(t, func(b *ExecBackend, rt registry.Route) (bool, error) {
		rt = registry.Route{Host: rt.Host, Kind: "instance", Runtime: registry.RuntimeRootfsV1}
		err := b.ReplicaRetirementEmpty(rt)
		if errors.Is(err, replicas.ErrFenced) {
			return false, nil
		}
		return err == nil, err
	})
}

// poolWithdrawalEmpty answers nil (empty) or ErrStopUnproven, which is
// both "populated" and "unreadable": either way the withdrawal waits.
func TestPoolWithdrawalWaitsForAWorkerSlice(t *testing.T) {
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		for _, tc := range hostSlicesCases {
			t.Run(worker+"/"+tc.name, func(t *testing.T) {
				b, rt := hostSlicesBackend(t, tc.tree(t, worker))
				err := b.poolWithdrawalEmpty(rt)
				if (err == nil) != tc.empty {
					t.Fatalf("poolWithdrawalEmpty = %v, want empty %v", err, tc.empty)
				}
				if err != nil && !errors.Is(err, ErrStopUnproven) {
					t.Fatalf("poolWithdrawalEmpty = %v, want ErrStopUnproven", err)
				}
			})
		}
	}
}

// hostSlicesEvents is the three proofs' one read: exists if any slice
// does, populated if any is, and the first error wins and reads as
// populated.
func TestHostSlicesEvents(t *testing.T) {
	for _, tc := range hostSlicesCases {
		t.Run(tc.name, func(t *testing.T) {
			b, rt := hostSlicesBackend(t, tc.tree(t, "mail-jobs"))
			exists, populated, err := b.hostSlicesEvents(rt)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want an error: %v", err, tc.wantErr)
			}
			if empty := !exists || !populated; empty != tc.empty {
				t.Fatalf("exists %v, populated %v; want empty %v", exists, populated, tc.empty)
			}
			if wantExists := !tc.noParent; exists != wantExists {
				t.Fatalf("exists = %v, want %v", exists, wantExists)
			}
		})
	}
}

// The seams: HostSlices lists, CgroupEvents reads each slice listed, and
// a failed listing reads nothing at all.
func TestHostSlicesEventsSeams(t *testing.T) {
	copySlice := instancectl.SliceName(hostSlicesTestHost)
	workerSlice := instancectl.WorkerSliceName(hostSlicesTestHost, "sidekiq")
	var read []string
	b := &ExecBackend{
		HostSlices: func(host string) ([]string, error) {
			if host != hostSlicesTestHost {
				t.Errorf("listed %q", host)
			}
			return []string{copySlice, workerSlice}, nil
		},
		CgroupEvents: func(slice, unit string) (bool, bool, error) {
			if unit != "" {
				t.Errorf("read unit %q of %s; a host proof reads the slice", unit, slice)
			}
			read = append(read, slice)
			return slice == workerSlice, slice == workerSlice, nil
		},
	}
	rt := registry.Route{Host: hostSlicesTestHost}
	exists, populated, err := b.hostSlicesEvents(rt)
	if err != nil || !exists || !populated {
		t.Fatalf("hostSlicesEvents = %v, %v, %v; want true, true, nil", exists, populated, err)
	}
	if len(read) != 2 || read[0] != copySlice || read[1] != workerSlice {
		t.Fatalf("read %q, want both slices", read)
	}

	read = nil
	listErr := errors.New("listing refused")
	b.HostSlices = func(string) ([]string, error) { return nil, listErr }
	exists, populated, err = b.hostSlicesEvents(rt)
	if !errors.Is(err, listErr) || !exists || !populated {
		t.Fatalf("hostSlicesEvents = %v, %v, %v; want populated and the listing's error", exists, populated, err)
	}
	if len(read) != 0 {
		t.Fatalf("read %q after a failed listing", read)
	}

	// A read error on the copy's slice wins over a later clean read.
	readErr := errors.New("unreadable")
	b.HostSlices = func(string) ([]string, error) { return []string{copySlice, workerSlice}, nil }
	b.CgroupEvents = func(slice, _ string) (bool, bool, error) {
		if slice == copySlice {
			return true, true, readErr
		}
		return true, false, nil
	}
	if exists, populated, err = b.hostSlicesEvents(rt); !errors.Is(err, readErr) || !exists || !populated {
		t.Fatalf("hostSlicesEvents = %v, %v, %v; want populated and the read's error", exists, populated, err)
	}
}

// Review Focus 1 (C3): a worker's unitProc may record the copy's slice
// (re-adopted after an agent restart), and systemd may answer no control
// group. The proof still reads the canonical worker-slice path, built
// from the unit's decoded ID and name, so a worker running in its own
// slice is never read as gone.
func TestUnitEventsReadsBothSlicePathsForAWorker(t *testing.T) {
	for _, worker := range []string{"mail-jobs", "sidekiq"} {
		t.Run(worker, func(t *testing.T) {
			unit := instancectl.WorkerUnitName(hostSlicesTestHost, worker)
			copySlice := instancectl.SliceName(hostSlicesTestHost)
			workerSlice := instancectl.WorkerSliceName(hostSlicesTestHost, worker)
			root := hostSlicesTree(t, map[string]sliceState{copySlice: sliceIdle})
			parent := filepath.Join(root, filepath.FromSlash(cgroupParentSlices))
			writeSliceState(t, filepath.Join(parent, workerSlice, unit), slicePopulated)

			b, rt := hostSlicesBackend(t, root)
			rt.Runtime = registry.RuntimeRootfsV1
			b.ControlGroup = func(context.Context, string) (string, error) { return "", nil }
			exists, populated, err := b.unitEvents(context.Background(), rt, unit)
			if err != nil || !exists || !populated {
				t.Fatalf("unitEvents = %v, %v, %v; want true, true, nil: the worker runs in %s", exists, populated, err, workerSlice)
			}

			// The same worker in the copy's slice (no size in force) is
			// seen there, as before.
			root = hostSlicesTree(t, map[string]sliceState{copySlice: sliceIdle})
			writeSliceState(t, filepath.Join(root, filepath.FromSlash(cgroupParentSlices), copySlice, unit), slicePopulated)
			b, rt = hostSlicesBackend(t, root)
			rt.Runtime = registry.RuntimeRootfsV1
			b.ControlGroup = func(context.Context, string) (string, error) { return "", nil }
			if exists, populated, err = b.unitEvents(context.Background(), rt, unit); err != nil || !exists || !populated {
				t.Fatalf("unitEvents in the copy's slice = %v, %v, %v; want true, true, nil", exists, populated, err)
			}

			// Gone from both: empty, and systemd is still asked.
			root = hostSlicesTree(t, map[string]sliceState{copySlice: sliceIdle, workerSlice: sliceIdle})
			b, rt = hostSlicesBackend(t, root)
			rt.Runtime = registry.RuntimeRootfsV1
			asked := 0
			b.ControlGroup = func(context.Context, string) (string, error) { asked++; return "", nil }
			if exists, populated, err = b.unitEvents(context.Background(), rt, unit); err != nil || exists && populated {
				t.Fatalf("unitEvents with both paths gone = %v, %v, %v; want empty", exists, populated, err)
			}
			if asked != 1 {
				t.Fatalf("systemd's control group was asked %d times, want 1", asked)
			}

			// An unreadable worker-slice path is an error, never empty.
			root = hostSlicesTree(t, map[string]sliceState{copySlice: sliceIdle})
			writeSliceState(t, filepath.Join(root, filepath.FromSlash(cgroupParentSlices), workerSlice, unit), sliceUnreadable)
			b, rt = hostSlicesBackend(t, root)
			rt.Runtime = registry.RuntimeRootfsV1
			b.ControlGroup = func(context.Context, string) (string, error) { return "", nil }
			if exists, populated, err = b.unitEvents(context.Background(), rt, unit); err == nil || !exists || !populated {
				t.Fatalf("unitEvents with an unreadable worker path = %v, %v, %v; want populated and an error", exists, populated, err)
			}
		})
	}
}

// systemd reporting the worker's group in its own slice is the path
// already read, not a foreign placement: nothing is read twice, and a
// group systemd reports anywhere else is still read.
func TestUnitEventsTreatsTheWorkerSlicePathAsRead(t *testing.T) {
	unit := instancectl.WorkerUnitName(hostSlicesTestHost, "mail-jobs")
	workerSlice := instancectl.WorkerSliceName(hostSlicesTestHost, "mail-jobs")
	canonical := "/" + cgroupParentSlices + "/" + workerSlice + "/" + unit
	root := hostSlicesTree(t, map[string]sliceState{instancectl.SliceName(hostSlicesTestHost): sliceIdle, workerSlice: sliceIdle})
	b, rt := hostSlicesBackend(t, root)
	rt.Runtime = registry.RuntimeRootfsV1
	b.ControlGroup = func(context.Context, string) (string, error) { return canonical, nil }
	if exists, populated, err := b.unitEvents(context.Background(), rt, unit); err != nil || exists && populated {
		t.Fatalf("unitEvents = %v, %v, %v; want empty", exists, populated, err)
	}
	writeSliceState(t, filepath.Join(root, "system.slice", unit), slicePopulated)
	b.ControlGroup = func(context.Context, string) (string, error) { return "/system.slice/" + unit, nil }
	if exists, populated, err := b.unitEvents(context.Background(), rt, unit); err != nil || !exists || !populated {
		t.Fatalf("unitEvents with a foreign group = %v, %v, %v; want true, true, nil", exists, populated, err)
	}
}

// A worker's handle records the slice root reported (spec §6.5), only
// when it is the copy's slice or that worker's own.
func TestRootfsWorkerProcRecordsTheReportedSlice(t *testing.T) {
	copySlice := instancectl.SliceName(rootfsTestHost)
	workerSlice := instancectl.WorkerSliceName(rootfsTestHost, "mail-jobs")
	for _, tc := range []struct {
		name, reported, want string
		refused              bool
	}{
		{name: "none reported", reported: "", want: copySlice},
		{name: "the copy's slice", reported: copySlice, want: copySlice},
		{name: "the worker's slice", reported: workerSlice, want: workerSlice},
		{name: "another worker's slice", reported: instancectl.WorkerSliceName(rootfsTestHost, "sidekiq"), refused: true},
		{name: "another copy's slice", reported: instancectl.SliceName("shop-b.example.com"), refused: true},
		{name: "not a slice", reported: "system.slice", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slice, err := workerProcSlice(rootfsTestHost, "mail-jobs", tc.reported)
			if (err != nil) != tc.refused {
				t.Fatalf("workerProcSlice(%q) = %q, %v; want refused %v", tc.reported, slice, err, tc.refused)
			}
			if err == nil && slice != tc.want {
				t.Fatalf("workerProcSlice(%q) = %q, want %q", tc.reported, slice, tc.want)
			}
		})
	}
}

// newRootfsWorkerProc records it on the handle, and makes no handle for
// a slice it cannot vouch for.
func TestNewRootfsWorkerProcRecordsTheReportedSlice(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	p := b.pathsFor(rt)
	started := instancectl.StartResponse{Unit: instancectl.WorkerUnitName(rt.Host, "mail-jobs"), Sandbox: "systemd", InvocationID: "inv1"}

	started.Slice = instancectl.WorkerSliceName(rt.Host, "sidekiq")
	if up, err := b.newRootfsWorkerProc(rt, "mail-jobs", p, started, nil); err == nil || up != nil {
		t.Fatalf("a handle for another worker's slice: %v, %v", up, err)
	}

	// Each handle has an observer: all three are kept, and each one's
	// done is waited on once the unit has ended.
	var handles []*unitProc
	for _, tc := range []struct{ reported, want string }{
		{instancectl.WorkerSliceName(rt.Host, "mail-jobs"), instancectl.WorkerSliceName(rt.Host, "mail-jobs")},
		{instancectl.SliceName(rt.Host), instancectl.SliceName(rt.Host)},
		{"", instancectl.SliceName(rt.Host)},
	} {
		started.Slice = tc.reported
		up, err := b.newRootfsWorkerProc(rt, "mail-jobs", p, started, nil)
		if err != nil {
			t.Fatal(err)
		}
		handles = append(handles, up)
		if up.slice != tc.want {
			t.Errorf("reported %q: the handle records %q, want %q", tc.reported, up.slice, tc.want)
		}
	}
	// The unit ends, once: every observer returns.
	ctl.stopHook(rt.Host, instancectl.RoleWorker)
	for _, up := range handles {
		<-up.done
	}
}
