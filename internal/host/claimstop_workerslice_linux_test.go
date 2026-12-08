package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/instancectl"
)

// eventsDir makes a cgroup directory whose cgroup.events reads body.
func eventsDir(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Root's no-process witness for a claim stop reads every slice of the
// host's copy physically present. A claim host runs no worker, so a
// populated worker slice is a stray of this host, and the witness refuses
// (process sizes spec §6.5, anti-goal 2).
func TestClaimStopWritersSeeAWorkerSlice(t *testing.T) {
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			fx := newWritersKernelFixture(t)
			fx.dropAgentHolds(t)
			host := fx.target.Host
			parent := filepath.Join(fx.cgroupRoot, "carlos.slice", "carlos-instances.slice")
			copySlice := filepath.Join(parent, instancectl.SliceName(host))
			workerSlice := filepath.Join(parent, instancectl.WorkerSliceName(host, worker))

			// An absent parent slice: the two identities there always were.
			ev, err := fx.noProcess(t, false)
			if err != nil || len(ev.CgroupIdentities) != 2 || !strings.HasPrefix(ev.CgroupIdentities[1], "absent:") {
				t.Fatalf("absent parent: %+v, %v", ev, err)
			}
			plain := ev.CgroupIdentities[1]

			// The copy's slice empty and no worker slice: still two, and
			// the copy's identity is named as it always was.
			eventsDir(t, copySlice, "populated 0\nfrozen 0\n")
			ev, err = fx.noProcess(t, false)
			if err != nil || len(ev.CgroupIdentities) != 2 || !strings.HasPrefix(ev.CgroupIdentities[1], "empty:"+strings.TrimPrefix(plain, "absent:")+":") {
				t.Fatalf("no worker slice: %+v, %v (plain %q)", ev, err, plain)
			}

			// Another copy's populated worker slice is not this host's.
			eventsDir(t, filepath.Join(parent, instancectl.WorkerSliceName("other.example", worker)), "populated 1\n")
			if _, err = fx.noProcess(t, false); err != nil {
				t.Fatalf("another copy's worker slice: %v", err)
			}

			// An idle worker slice is one more identity.
			eventsDir(t, workerSlice, "populated 0\nfrozen 0\n")
			ev, err = fx.noProcess(t, false)
			if err != nil || len(ev.CgroupIdentities) != 3 || !strings.HasPrefix(ev.CgroupIdentities[2], "empty:") {
				t.Fatalf("an idle worker slice: %+v, %v", ev, err)
			}

			// Only the worker slice runs: refused.
			eventsDir(t, filepath.Join(workerSlice, instancectl.WorkerUnitName(host, worker)), "populated 1\nfrozen 0\n")
			if _, err = fx.noProcess(t, false); !errors.Is(err, ErrClaimStopInventory) {
				t.Fatalf("a populated worker slice: %v, want ErrClaimStopInventory", err)
			}
			groups, err := noProcessGroups(t.Context(), fx.roots(), host)
			if !errors.Is(err, ErrClaimStopInventory) || groups != nil {
				t.Fatalf("noProcessGroups = %q, %v; want ErrClaimStopInventory", groups, err)
			}

			// Unreadable: an error, never empty.
			unitEvents := filepath.Join(workerSlice, instancectl.WorkerUnitName(host, worker), "cgroup.events")
			if err := os.Remove(unitEvents); err != nil {
				t.Fatal(err)
			}
			if _, err = fx.noProcess(t, false); err == nil {
				t.Fatal("a worker slice with no kernel evidence read as empty")
			}
		})
	}
}

// A parent slice that cannot be listed is an error, never "no workers".
func TestClaimStopWritersUnreadableParent(t *testing.T) {
	fx := newWritersKernelFixture(t)
	fx.dropAgentHolds(t)
	if err := os.MkdirAll(filepath.Join(fx.cgroupRoot, "carlos.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.cgroupRoot, "carlos.slice", "carlos-instances.slice"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if ev, err := fx.noProcess(t, false); err == nil {
		t.Fatalf("an unlistable parent passed: %+v", ev)
	}
}

// settledStopFixture is a journaled claim stop that has already settled:
// the journal names the session's containment and one role group, both
// present and empty under root, and the reservation is not asked again.
func settledStopFixture(t *testing.T) (LinuxStopKernel, *rebootJournalFixture, hostguard.FenceTarget, StopInventory, DrainAcknowledgement, string) {
	t.Helper()
	root, proc := t.TempDir(), t.TempDir()
	const agent = "/sys/fs/cgroup/system.slice/carlos-edge.service"
	target := hostguard.FenceTarget{Host: "shop.example", Incarnation: "inc", Stamp: 11, Session: 13, Box: "box", Enrollment: "enroll", BootID: "boot", ControllerID: "controller", FenceID: "fence"}
	parent, err := claimContainmentParent(agent, target)
	if err != nil {
		t.Fatal(err)
	}
	var groups []hostbox.StopCgroupIdentity
	for _, rel := range []string{parent, parent + "/role-main"} {
		eventsDir(t, filepath.Join(root, rel), "populated 0\nfrozen 0\n")
		id, err := stopIdentity(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		g := hostbox.StopCgroupIdentity{RelativePath: rel, Device: id.Device, Inode: id.Inode}
		if rel != parent {
			g.InvocationID = "main"
		}
		groups = append(groups, g)
	}
	journal := &rebootJournalFixture{j: hostbox.StopKernelJournal{V: 1, Target: target, ControllerPID: 42, ProcessStart: "start", Settled: true, Cgroups: groups}}
	kernel := LinuxStopKernel{AgentCgroup: func(context.Context) (string, error) { return agent, nil }, Journal: journal, CgroupRoot: root, ProcRoot: proc, ManagedRoots: map[string]string{"data": t.TempDir()}}
	inventory := StopInventory{Complete: true, Host: target.Host, Incarnation: target.Incarnation, InstallationStamp: target.Stamp}
	ack := DrainClaimAcknowledgement(target.FenceID, target.ControllerID, "start", nil)
	return kernel, journal, target, inventory, ack, root
}

// Review B P1-1. A journaled claim whose reservation is already settled
// is not asked about its unit again, and its journal names no worker
// slice. A stray worker still running in a sibling of the copy's slice
// holds none of the installation's files, so only a fresh read of the
// tree can see it: the stop is not verified and no receipt can be built.
func TestSettledClaimStopSeesAnUnjournaledWorkerSlice(t *testing.T) {
	for _, worker := range []string{"sidekiq", "mail-jobs"} {
		t.Run(worker, func(t *testing.T) {
			kernel, journal, target, inventory, ack, root := settledStopFixture(t)
			parent := filepath.Join(root, "carlos.slice", "carlos-instances.slice")
			workerSlice := filepath.Join(parent, instancectl.WorkerSliceName(target.Host, worker))
			unit := filepath.Join(workerSlice, instancectl.WorkerUnitName(target.Host, worker))

			// No parent slice at all: verified, with the journal's groups.
			ev, err := kernel.verifyStoppedAt(t.Context(), target, inventory, ack)
			if err != nil || len(ev.CgroupIdentities) != 2 {
				t.Fatalf("plain settled stop: %+v, %v", ev, err)
			}
			plain := ev.CgroupIdentities

			// Another copy's populated worker slice is not this host's.
			eventsDir(t, filepath.Join(parent, instancectl.WorkerSliceName("other.example", worker)), "populated 1\n")
			ev, err = kernel.verifyStoppedAt(t.Context(), target, inventory, ack)
			if err != nil || !slices.Equal(ev.CgroupIdentities, plain) {
				t.Fatalf("another copy's worker slice: %+v, %v", ev, err)
			}

			// An idle worker slice of this host is one more identity.
			eventsDir(t, workerSlice, "populated 0\nfrozen 0\n")
			eventsDir(t, unit, "populated 0\nfrozen 0\n")
			ev, err = kernel.verifyStoppedAt(t.Context(), target, inventory, ack)
			if err != nil || len(ev.CgroupIdentities) != 3 || !slices.Equal(ev.CgroupIdentities[:2], plain) {
				t.Fatalf("an idle worker slice: %+v, %v", ev, err)
			}

			// The stray runs: the journal is settled and unchanged, every
			// journaled group is empty, and the stop is still refused.
			eventsDir(t, unit, "populated 1\nfrozen 0\n")
			if !journal.j.Settled {
				t.Fatal("the fixture's journal is not settled")
			}
			ev, err = kernel.verifyStoppedAt(t.Context(), target, inventory, ack)
			if !errors.Is(err, ErrClaimStopInventory) || len(ev.CgroupIdentities) != 0 {
				t.Fatalf("a populated, unjournaled worker slice: %+v, %v; want ErrClaimStopInventory and no evidence", ev, err)
			}
			if _, err := scanStopCgroups(t.Context(), root, journal.j.Cgroups); err != nil {
				t.Fatalf("the journaled groups are not what refused: %v", err)
			}

			// Unreadable is refused too.
			if err := os.Remove(filepath.Join(unit, "cgroup.events")); err != nil {
				t.Fatal(err)
			}
			if _, err = kernel.verifyStoppedAt(t.Context(), target, inventory, ack); err == nil {
				t.Fatal("a worker slice with no kernel evidence was verified stopped")
			}
		})
	}
}

// A parent slice that cannot be listed refuses a settled stop.
func TestSettledClaimStopUnreadableParent(t *testing.T) {
	kernel, _, target, inventory, ack, root := settledStopFixture(t)
	if err := os.MkdirAll(filepath.Join(root, "carlos.slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "carlos.slice", "carlos-instances.slice"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if ev, err := kernel.verifyStoppedAt(t.Context(), target, inventory, ack); err == nil {
		t.Fatalf("an unlistable parent was verified stopped: %+v", ev)
	}
}

// The coordinator builds a receipt only from the kernel's evidence, so a
// refused verification is no receipt. The wrapper that skips Gone for a
// settled reservation passes the refusal through.
func TestSettledClaimUnitStopKernelPassesTheRefusalThrough(t *testing.T) {
	kernel, _, target, inventory, ack, root := settledStopFixture(t)
	unit := filepath.Join(root, "carlos.slice", "carlos-instances.slice", instancectl.WorkerSliceName(target.Host, "sidekiq"), instancectl.WorkerUnitName(target.Host, "sidekiq"))
	eventsDir(t, filepath.Dir(unit), "populated 1\n")
	eventsDir(t, unit, "populated 1\n")
	f := newLaunchFixture(t, servingOp())
	if _, err := f.root.Serve(t.Context(), f.peer, f.req); err != nil {
		t.Fatal(err)
	}
	asked := 0
	k := claimUnitStopKernel{Journal: f.journal, Units: f.units, Inner: stopKernelFunc(func(ctx context.Context, _ hostguard.FenceTarget, _ StopInventory, _ DrainAcknowledgement) (StopKernelEvidence, error) {
		asked++
		return kernel.verifyStoppedAt(ctx, target, inventory, ack)
	})}
	// Settle the reservation, then stop asking the unit: a later Gone
	// would fail, and is never called.
	if _, err := k.settleUnits(t.Context(), f.target); err != nil {
		t.Fatal(err)
	}
	f.units.goneErr = errors.New("the unit must not be asked again")
	ev, err := k.VerifyStopped(t.Context(), f.target, StopInventory{}, DrainAcknowledgement{})
	if asked != 1 || !errors.Is(err, ErrClaimStopInventory) || len(ev.CgroupIdentities) != 0 {
		t.Fatalf("settled reservation beside a stray worker: %+v, %v (inner asked %d)", ev, err, asked)
	}
}

// After a reboot the journaled groups are gone with the old boot. A
// worker slice of the host populated in this boot is not stopped.
func TestRebootRecoverySeesAWorkerSlice(t *testing.T) {
	root, proc := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(proc, "sys/kernel/random"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "sys/kernel/random/boot_id"), []byte("new-boot\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const agent = "/sys/fs/cgroup/system.slice/carlos-edge.service"
	target := hostguard.FenceTarget{Host: "shop.example", Incarnation: "inc", Stamp: 11, Session: 13, Box: "box", Enrollment: "enroll", BootID: "old-boot", ControllerID: "old-controller", FenceID: "fence"}
	parent, err := claimContainmentParent(agent, target)
	if err != nil {
		t.Fatal(err)
	}
	journal := &rebootJournalFixture{j: hostbox.StopKernelJournal{V: 1, Target: target, ControllerPID: 42, ProcessStart: "old-start", Cgroups: []hostbox.StopCgroupIdentity{{RelativePath: parent, Device: 1, Inode: 2}, {RelativePath: parent + "/role-main", Device: 1, Inode: 3, InvocationID: "main"}}}}
	kernel := LinuxStopKernel{AgentCgroup: func(context.Context) (string, error) { return agent, nil }, Journal: journal, CgroupRoot: root, ProcRoot: proc, ManagedRoots: map[string]string{"data": t.TempDir()}}
	inventory := StopInventory{Complete: true, Host: target.Host, Incarnation: target.Incarnation, InstallationStamp: target.Stamp}
	unit := filepath.Join(root, "carlos.slice", "carlos-instances.slice", instancectl.WorkerSliceName(target.Host, "mail-jobs"), instancectl.WorkerUnitName(target.Host, "mail-jobs"))
	eventsDir(t, filepath.Dir(unit), "populated 1\n")
	eventsDir(t, unit, "populated 1\n")
	before := journal.j
	if ev, _, err := kernel.recoverAfterReboot(t.Context(), target, inventory, before, "new-boot", journal); !errors.Is(err, ErrClaimStopInventory) {
		t.Fatalf("a worker slice populated in this boot: %+v, %v; want ErrClaimStopInventory", ev, err)
	}
	// Idle: recovered, with the worker slice's identity beside the two.
	eventsDir(t, filepath.Dir(unit), "populated 0\n")
	eventsDir(t, unit, "populated 0\n")
	journal.j = before
	ev, _, err := kernel.recoverAfterReboot(t.Context(), target, inventory, before, "new-boot", journal)
	if err != nil || len(ev.CgroupIdentities) != 3 {
		t.Fatalf("an idle worker slice: %+v, %v", ev, err)
	}
}

// launchesJournal is the settled fixture's journal with root's launch
// records by host, as the real launch journal has them.
type launchesJournal struct {
	*rebootJournalFixture
	records []hostbox.LaunchInventory
	err     error
	reads   int
}

func (j *launchesJournal) HostLaunches(context.Context, string) ([]hostbox.LaunchInventory, error) {
	j.reads++
	return j.records, j.err
}

// Review B round 2 P2. The journaled receipt reads the copy's own slice
// too. A populated child there that root's launch journal does not name
// as a successor generation's unit is an unknown process of the host,
// and the stop is refused. The successor's bound unit, journaled for
// another installation generation and not yet settled, is accepted and
// named in the evidence: that is a handover.
func TestSettledClaimStopAccountsForTheCopySlice(t *testing.T) {
	const successorUnit = "carlos-claim-next.service"
	type fixture struct {
		kernel  LinuxStopKernel
		journal *launchesJournal
		target  hostguard.FenceTarget
		inv     StopInventory
		ack     DrainAcknowledgement
		slice   string // the copy's slice directory
		rel     string // the successor unit's group, relative to the cgroup root
		id      hostbox.StopFileIdentity
	}
	// build makes the settled fixture with the successor's unit populated
	// in the copy's slice.
	build := func(t *testing.T) *fixture {
		t.Helper()
		kernel, base, target, inv, ack, root := settledStopFixture(t)
		f := &fixture{target: target, inv: inv, ack: ack}
		f.journal = &launchesJournal{rebootJournalFixture: base}
		kernel.Journal = f.journal
		f.kernel = kernel
		f.rel = instancectl.BoundClaimUnitControlGroup(target.Host, successorUnit)
		f.slice = filepath.Dir(filepath.Join(root, f.rel))
		eventsDir(t, f.slice, "populated 1\nfrozen 0\n")
		eventsDir(t, filepath.Join(root, f.rel), "populated 1\nfrozen 0\n")
		id, err := stopIdentity(filepath.Join(root, f.rel))
		if err != nil {
			t.Fatal(err)
		}
		f.id = id
		return f
	}
	// successor is the new generation's launch record, as root journals a
	// bound unit's start.
	successor := func(f *fixture, mut func(in *hostbox.LaunchInventory, r *hostbox.LaunchReservation)) []hostbox.LaunchInventory {
		next := f.target
		next.Incarnation, next.Stamp, next.Session = "inc-next", f.target.Stamp+1, f.target.Session+1
		r := hostbox.LaunchReservation{ID: "next:main", Role: "main", InvocationID: "next-inv", Inputs: "inputs", State: hostbox.UnitStarted, Target: next,
			Group: hostbox.LaunchGroup{RelativePath: f.rel, Device: f.id.Device, Inode: f.id.Inode, InvocationID: "next-inv"}}
		in := hostbox.LaunchInventory{Target: next}
		if mut != nil {
			mut(&in, &r)
		}
		in.Reservations = []hostbox.LaunchReservation{r}
		return []hostbox.LaunchInventory{in}
	}

	t.Run("the successor's bound unit is accepted and named", func(t *testing.T) {
		f := build(t)
		f.journal.records = successor(f, nil)
		ev, err := f.kernel.verifyStoppedAt(t.Context(), f.target, f.inv, f.ack)
		if err != nil {
			t.Fatalf("a journaled successor refused the stop: %v", err)
		}
		if len(ev.CgroupIdentities) != 3 || !strings.HasPrefix(ev.CgroupIdentities[2], "successor:"+f.rel+":") {
			t.Fatalf("evidence %q, want the journal's two groups and the successor", ev.CgroupIdentities)
		}
	})
	t.Run("a successor journaled but not yet started is accepted", func(t *testing.T) {
		f := build(t)
		f.journal.records = successor(f, func(_ *hostbox.LaunchInventory, r *hostbox.LaunchReservation) {
			r.State, r.Group.Device, r.Group.Inode = hostbox.UnitIntended, 0, 0
		})
		if _, err := f.kernel.verifyStoppedAt(t.Context(), f.target, f.inv, f.ack); err != nil {
			t.Fatalf("an intended successor refused the stop: %v", err)
		}
	})
	for name, records := range map[string]func(f *fixture) []hostbox.LaunchInventory{
		"an unknown populated child, nothing journaled": func(*fixture) []hostbox.LaunchInventory { return nil },
		"a unit journaled for the stopped generation itself": func(f *fixture) []hostbox.LaunchInventory {
			return successor(f, func(in *hostbox.LaunchInventory, r *hostbox.LaunchReservation) {
				in.Target.Incarnation, in.Target.Stamp = f.target.Incarnation, f.target.Stamp
			})
		},
		"a successor's reservation already settled": func(f *fixture) []hostbox.LaunchInventory {
			return successor(f, func(_ *hostbox.LaunchInventory, r *hostbox.LaunchReservation) { r.State = hostbox.UnitSettled })
		},
		"a successor journaled at another group": func(f *fixture) []hostbox.LaunchInventory {
			return successor(f, func(_ *hostbox.LaunchInventory, r *hostbox.LaunchReservation) {
				r.Group.RelativePath = instancectl.BoundClaimUnitControlGroup(f.target.Host, "carlos-claim-other.service")
			})
		},
		"a successor journaled with another cgroup identity": func(f *fixture) []hostbox.LaunchInventory {
			return successor(f, func(_ *hostbox.LaunchInventory, r *hostbox.LaunchReservation) { r.Group.Inode++ })
		},
		"another host's successor": func(f *fixture) []hostbox.LaunchInventory {
			return successor(f, func(in *hostbox.LaunchInventory, _ *hostbox.LaunchReservation) { in.Target.Host = "other.example" })
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := build(t)
			f.journal.records = records(f)
			ev, err := f.kernel.verifyStoppedAt(t.Context(), f.target, f.inv, f.ack)
			if !errors.Is(err, ErrClaimStopInventory) || len(ev.CgroupIdentities) != 0 {
				t.Fatalf("%+v, %v; want ErrClaimStopInventory and no evidence", ev, err)
			}
		})
	}
	t.Run("an ordinary worker in the copy's slice is unknown", func(t *testing.T) {
		// The reviewer's example: an unjournaled worker of the copy,
		// running beside a valid successor. The successor does not
		// excuse it.
		f := build(t)
		f.journal.records = successor(f, nil)
		eventsDir(t, filepath.Join(f.slice, instancectl.WorkerUnitName(f.target.Host, "sidekiq")), "populated 1\n")
		if ev, err := f.kernel.verifyStoppedAt(t.Context(), f.target, f.inv, f.ack); !errors.Is(err, ErrClaimStopInventory) {
			t.Fatalf("%+v, %v; want ErrClaimStopInventory", ev, err)
		}
	})
	t.Run("a journal that cannot list launches identifies nothing", func(t *testing.T) {
		f := build(t)
		f.kernel.Journal = f.journal.rebootJournalFixture
		if _, err := f.kernel.verifyStoppedAt(t.Context(), f.target, f.inv, f.ack); !errors.Is(err, ErrClaimStopInventory) {
			t.Fatalf("%v; want ErrClaimStopInventory", err)
		}
		f.kernel.Journal = f.journal
		f.journal.err = errors.New("journal unreadable")
		if _, err := f.kernel.verifyStoppedAt(t.Context(), f.target, f.inv, f.ack); !errors.Is(err, ErrClaimStopInventory) {
			t.Fatalf("an unreadable launch journal: %v; want ErrClaimStopInventory", err)
		}
	})
	t.Run("an empty child changes nothing and reads no journal", func(t *testing.T) {
		f := build(t)
		eventsDir(t, f.slice, "populated 0\nfrozen 0\n")
		eventsDir(t, filepath.Join(f.slice, successorUnit), "populated 0\nfrozen 0\n")
		ev, err := f.kernel.verifyStoppedAt(t.Context(), f.target, f.inv, f.ack)
		if err != nil || len(ev.CgroupIdentities) != 2 || f.journal.reads != 0 {
			t.Fatalf("%+v, %v (journal read %d times); want the plain two identities", ev, err, f.journal.reads)
		}
	})
	t.Run("a child with no kernel evidence is refused", func(t *testing.T) {
		f := build(t)
		f.journal.records = successor(f, nil)
		if err := os.Remove(filepath.Join(f.slice, successorUnit, "cgroup.events")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.kernel.verifyStoppedAt(t.Context(), f.target, f.inv, f.ack); err == nil {
			t.Fatal("a child that cannot be read was accepted")
		}
	})
}
