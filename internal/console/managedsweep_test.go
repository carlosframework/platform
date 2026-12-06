package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
)

// Managed fleets 2c-lite Task 8: the report-only orphan sweep.

// sweepCompute is the fake provider whose ListDeployment fails for one
// region, every call still counted.
type sweepCompute struct {
	*compute.Fake
	mu   sync.Mutex
	fail string
}

func (c *sweepCompute) ListDeployment(ctx context.Context, region, deployment string) ([]compute.Instance, error) {
	got, err := c.Fake.ListDeployment(ctx, region, deployment)
	c.mu.Lock()
	defer c.mu.Unlock()
	if region == c.fail {
		return nil, errors.New("injected list failure")
	}
	return got, err
}

// sweepRig is lostRig (managed fleet shop, n ready boxes in eu-west-1,
// machines running) with a job registry, a provider whose listing can fail
// and, with two, us-east-1 configured as well.
type sweepRig struct {
	*lostRig
	c *sweepCompute
}

func newSweepRig(t *testing.T, n int, twoRegions bool) *sweepRig {
	t.Helper()
	g := &sweepRig{lostRig: newLostRig(t, n)}
	g.c = &sweepCompute{Fake: g.p}
	g.s.cfg.ManagedCompute = g.c
	g.s.jobs = newJobRegistry(nil)
	g.s.jobs.declare("ManagedOrphanSweep")
	if twoRegions {
		g.s.managed.snapshot.Config.Regions["us-east-1"] = g.s.managed.snapshot.Config.Regions["eu-west-1"]
	}
	return g
}

// plant launches a machine carrying this deployment's tags (not counted
// against the sweep: callers diff Calls around it).
func (g *sweepRig) plant(region string, id compute.Identity, state compute.State) compute.Instance {
	g.t.Helper()
	id.Deployment = g.s.cfg.ManagedDeployment
	m, err := g.p.Launch(context.Background(), compute.LaunchSpec{Identity: id, Region: region})
	if err != nil {
		g.t.Fatal(err)
	}
	g.p.SetState(m.CloudID, state)
	return m
}

// terminateRow marks label's row terminated in SQL alone, as a box whose
// removal finished would be, leaving its machine as it is.
func (g *sweepRig) terminateRow(label string) {
	g.t.Helper()
	b := g.box(label)
	b.State = "terminated"
	raw, err := json.Marshal(b)
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err = g.s.store.db.Exec(`UPDATE managed_boxes SET state='terminated',launch=? WHERE fleet=? AND label=?`, raw, b.Fleet, b.Label); err != nil {
		g.t.Fatal(err)
	}
}

// sweep runs one sweep as of at, returning it and its log.
func (g *sweepRig) sweep(at time.Time) (managedSweepReport, string) {
	g.t.Helper()
	var logs strings.Builder
	restore := captureLogTo(&logs)
	rep, err := g.s.RunManagedOrphanSweep(context.Background(), at)
	restore()
	if err != nil {
		g.t.Fatal(err)
	}
	return rep, logs.String()
}

func (g *sweepRig) job() JobStatus {
	g.t.Helper()
	st, ok := jobStatusOf(g.s, "ManagedOrphanSweep")
	if !ok {
		g.t.Fatal("no ManagedOrphanSweep job")
	}
	return st
}

// rowsBut is every row with what a suspicion stamp writes (Lost,
// NextCleanupAt, UpdatedAt) cleared, keyed by label.
func (g *sweepRig) rowsBut() map[string]managedBox {
	g.t.Helper()
	out := map[string]managedBox{}
	for _, b := range g.boxes() {
		b.Lost, b.NextCleanupAt, b.UpdatedAt, b.storedLaunch = nil, time.Time{}, time.Time{}, ""
		out[b.Label] = b
	}
	return out
}

func (g *sweepRig) generation() uint64 {
	w := &g.s.managedWorker
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.generation
}

// callsSince is the provider calls made after before.
func callsSince(before, after map[string]int) map[string]int {
	out := map[string]int{}
	for k, n := range after {
		if d := n - before[k]; d != 0 {
			out[k] = d
		}
	}
	return out
}

func TestManagedOrphanSweep(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		g := newSweepRig(t, 3, false)
		rows, before, gen := g.rowsBut(), g.p.Calls(), g.generation()
		rep, logs := g.sweep(g.now)
		if len(rep.Findings) != 0 || rep.Regions != 1 || rep.Machines != 3 {
			t.Fatalf("clean deployment: %+v\n%s", rep, logs)
		}
		if st := g.job(); st.State != JobOK || st.Note != "managed orphan sweep: 1 regions, 3 machines, 0 findings" {
			t.Fatalf("job %+v", st)
		}
		if got := callsSince(before, g.p.Calls()); !reflect.DeepEqual(got, map[string]int{"ListDeployment": 1}) {
			t.Fatalf("provider calls %v", got)
		}
		if !reflect.DeepEqual(rows, g.rowsBut()) || g.generation() != gen {
			t.Fatal("a clean sweep changed a row or woke the worker")
		}
		for _, b := range g.boxes() {
			if b.Lost != nil {
				t.Fatalf("%s stamped on a clean sweep", b.Label)
			}
		}
	})

	t.Run("every kind", func(t *testing.T) {
		g := newSweepRig(t, 4, false)
		bs := g.boxes()
		b1, b2, b3, b4 := bs[0], bs[1], bs[2], bs[3]
		stray := g.plant("eu-west-1", compute.Identity{Fleet: "shop", Label: "box-9", Operation: "op-stray"}, compute.StateRunning)
		twin := g.plant("eu-west-1", b1.Launch.Identity, compute.StateRunning)
		g.kill(b2.Label)
		// b3's machine loses its tags: a complete listing no longer has it.
		g.p.SetIdentity(b3.CloudID, compute.Identity{Deployment: "elsewhere"})
		g.terminateRow(b4.Label)
		// b4's row is terminated while its machine still runs (it does).
		rows, before := g.rowsBut(), g.p.Calls()
		at := g.now.Add(time.Hour)
		rep, logs := g.sweep(at)

		want := []managedSweepFinding{
			{Kind: managedSweepUntracked, Region: "eu-west-1", CloudID: stray.CloudID, State: "running", Fleet: "shop", Label: "box-9", Op: "op-stray"},
			{Kind: managedSweepCloudIDDiffers, Region: "eu-west-1", CloudID: twin.CloudID, State: "running", Fleet: "shop", Label: b1.Label, Op: b1.OpID},
			{Kind: managedSweepTerminatedButLive, Region: "eu-west-1", CloudID: b4.CloudID, State: "running", Fleet: "shop", Label: b4.Label, Op: b4.OpID},
			{Kind: managedSweepLiveButTerminated, Region: "eu-west-1", CloudID: b2.CloudID, State: "terminated", Fleet: "shop", Label: b2.Label, Op: b2.OpID},
			{Kind: managedSweepLiveButMissing, Region: "eu-west-1", CloudID: b3.CloudID, State: "missing", Fleet: "shop", Label: b3.Label, Op: b3.OpID},
		}
		got := map[string]managedSweepFinding{}
		for _, f := range rep.Findings {
			if _, dup := got[f.Kind]; dup {
				t.Errorf("two %s findings: %+v", f.Kind, rep.Findings)
			}
			got[f.Kind] = f
		}
		if len(rep.Findings) != len(want) {
			t.Errorf("findings %+v", rep.Findings)
		}
		for _, w := range want {
			if got[w.Kind] != w {
				t.Errorf("%s: %+v, want %+v", w.Kind, got[w.Kind], w)
			}
		}
		for _, line := range []string{
			fmt.Sprintf("console: ERROR managed orphan sweep: %s in eu-west-1 carries this deployment's tags and no box record (fleet shop, label box-9, op op-stray)", stray.CloudID),
			fmt.Sprintf("console: ERROR managed orphan sweep: shop/%s records machine %s but %s in eu-west-1 carries its tags", b1.Label, b1.CloudID, twin.CloudID),
			fmt.Sprintf("console: ERROR managed orphan sweep: shop/%s is terminated here but machine %s is running in eu-west-1", b4.Label, b4.CloudID),
			fmt.Sprintf("console: managed orphan sweep: shop/%s is ready here but machine %s is terminated in eu-west-1", b2.Label, b2.CloudID),
			fmt.Sprintf("console: managed orphan sweep: shop/%s is ready here but machine %s is missing in eu-west-1", b3.Label, b3.CloudID),
		} {
			if !strings.Contains(logs, line+"\n") {
				t.Errorf("log lacks %q:\n%s", line, logs)
			}
		}
		if st := g.job(); st.State != JobOK || st.Note != "managed orphan sweep: 1 regions, 5 machines, 5 findings" {
			t.Errorf("job %+v", st)
		}
		if c := callsSince(before, g.p.Calls()); !reflect.DeepEqual(c, map[string]int{"ListDeployment": 1}) {
			t.Errorf("provider calls %v", c)
		}
		// The only SQL effect: Task 7's suspicion stamp on the two ready
		// boxes whose machines are terminated or missing.
		if !reflect.DeepEqual(rows, g.rowsBut()) {
			t.Error("the sweep changed a row beyond a suspicion stamp")
		}
		for _, b := range g.boxes() {
			stamped := b.Label == b2.Label || b.Label == b3.Label
			switch {
			case stamped && (b.Lost == nil || !b.Lost.Since.Equal(at) || b.Lost.Evidence != "" || !b.Lost.ConfirmedAt.IsZero()):
				t.Errorf("%s: Lost %+v, want a suspicion at %s", b.Label, b.Lost, at)
			case !stamped && b.Lost != nil:
				t.Errorf("%s stamped: %+v", b.Label, b.Lost)
			}
		}
		// A second sweep reports the same and stamps nothing new.
		if rep2, _ := g.sweep(at.Add(time.Hour)); len(rep2.Findings) != len(want) {
			t.Errorf("second sweep %+v", rep2.Findings)
		}
		for _, b := range g.boxes() {
			if b.Lost != nil && !b.Lost.Since.Equal(at) {
				t.Errorf("%s restamped: %+v", b.Label, b.Lost)
			}
		}
	})

	t.Run("stamps only suspectable ready boxes", func(t *testing.T) {
		g := newSweepRig(t, 2, false)
		b1, b2 := g.boxes()[0], g.boxes()[1]
		// b1 is already suspected; b2 is being removed.
		workerAdvance(t, g.s, b1, func(b *managedBox) { b.Lost = &managedLost{Since: g.t0} })
		workerAdvance(t, g.s, b2, func(b *managedBox) { b.Removal = testRemoval(managedRemovalMember) })
		g.kill(b1.Label)
		g.kill(b2.Label)
		rows := g.boxes()
		rep, _ := g.sweep(g.now.Add(time.Hour))
		if len(rep.Findings) != 2 {
			t.Fatalf("findings %+v", rep.Findings)
		}
		after := g.boxes()
		for i := range rows {
			rows[i].storedLaunch, after[i].storedLaunch = "", ""
		}
		if !reflect.DeepEqual(rows, after) {
			t.Fatal("the sweep stamped a box already suspected or being removed")
		}
	})

	t.Run("a terminated box's machine gone from the listing", func(t *testing.T) {
		g := newSweepRig(t, 2, false)
		b := g.boxes()[1]
		g.terminateRow(b.Label)
		g.p.SetIdentity(b.CloudID, compute.Identity{Deployment: "elsewhere"})
		if rep, logs := g.sweep(g.now); len(rep.Findings) != 0 || rep.Machines != 1 {
			t.Fatalf("report %+v\n%s", rep, logs)
		}
	})

	t.Run("a failed region", func(t *testing.T) {
		g := newSweepRig(t, 2, true)
		g.c.fail = "eu-west-1"
		// eu-west-1 has a killed ready box and a stray; neither is reported
		// from a listing that failed. us-east-1 lists one stray.
		g.kill(g.boxes()[0].Label)
		g.plant("eu-west-1", compute.Identity{Fleet: "shop", Label: "box-8", Operation: "op-a"}, compute.StateRunning)
		east := g.plant("us-east-1", compute.Identity{Fleet: "shop", Label: "box-9", Operation: "op-b"}, compute.StateRunning)
		rows, before := g.boxes(), g.p.Calls()
		rep, logs := g.sweep(g.now.Add(time.Hour))
		want := []managedSweepFinding{{Kind: managedSweepUntracked, Region: "us-east-1", CloudID: east.CloudID, State: "running", Fleet: "shop", Label: "box-9", Op: "op-b"}}
		if !reflect.DeepEqual(rep.Findings, want) || rep.Regions != 1 || rep.Machines != 1 {
			t.Fatalf("report %+v\n%s", rep, logs)
		}
		if !strings.Contains(logs, "console: managed orphan sweep: could not list eu-west-1: injected list failure\n") {
			t.Errorf("no O11 line:\n%s", logs)
		}
		if strings.Contains(logs, "box-8") || strings.Contains(logs, "the orphan sweep found") {
			t.Errorf("the failed region reported:\n%s", logs)
		}
		st := g.job()
		if st.State != JobFailed || !strings.Contains(st.Err, "eu-west-1") || st.Note != "managed orphan sweep: 1 regions, 1 machines, 1 findings" {
			t.Errorf("job %+v", st)
		}
		if c := callsSince(before, g.p.Calls()); !reflect.DeepEqual(c, map[string]int{"ListDeployment": 2}) {
			t.Errorf("provider calls %v", c)
		}
		after := g.boxes()
		for i := range rows {
			rows[i].storedLaunch, after[i].storedLaunch = "", ""
		}
		if !reflect.DeepEqual(rows, after) {
			t.Error("a failed region stamped a box")
		}
	})

	t.Run("a box's region is listed though not configured", func(t *testing.T) {
		g := newSweepRig(t, 1, false)
		delete(g.s.managed.snapshot.Config.Regions, "eu-west-1")
		g.s.managed.snapshot.Config.Regions["us-east-1"] = validManagedConfig().Regions["eu-west-1"]
		rep, _ := g.sweep(g.now)
		if rep.Regions != 2 || rep.Machines != 1 || len(rep.Findings) != 0 {
			t.Fatalf("report %+v", rep)
		}
	})
}

// TestManagedOrphanSweepNeverActs: the sweep's source names no provider
// call but its one listing (rule 4/5: it never launches, terminates, looks
// up or finds a machine).
func TestManagedOrphanSweepNeverActs(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "managedsweep.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case "Launch", "Terminate", "Lookup", "Find", "ConsoleOutput":
				t.Errorf("managedsweep.go calls %s", sel.Sel.Name)
			}
		}
		return true
	})
}

func TestManagedOrphanSweepOff(t *testing.T) {
	for _, c := range []struct {
		name, line string
		set        func(*sweepRig)
		err        error
	}{
		{"host claim", "console: managed orphan sweep: off on a host-claim console", func(g *sweepRig) { g.s.cfg.HostClaim = true }, errManagedHostClaim},
		{"no provider", "console: managed orphan sweep: off, no managed compute provider", func(g *sweepRig) { g.s.cfg.ManagedCompute = nil }, errManagedSweepNoCompute},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newSweepRig(t, 1, false)
			g.kill(g.boxes()[0].Label)
			c.set(g)
			rows, before := g.boxes(), g.p.Calls()
			var logs strings.Builder
			restore := captureLogTo(&logs)
			done := make(chan struct{})
			go func() { g.s.StartManagedOrphanSweep(context.Background()); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the worker did not return")
			}
			restore()
			if !strings.Contains(logs.String(), c.line+"\n") {
				t.Errorf("log %q, want %q", logs.String(), c.line)
			}
			if _, err := g.s.RunManagedOrphanSweep(context.Background(), g.now); !errors.Is(err, c.err) {
				t.Errorf("run: %v, want %v", err, c.err)
			}
			if c := callsSince(before, g.p.Calls()); len(c) != 0 {
				t.Errorf("provider calls %v", c)
			}
			after := g.boxes()
			for i := range rows {
				rows[i].storedLaunch, after[i].storedLaunch = "", ""
			}
			if !reflect.DeepEqual(rows, after) {
				t.Error("an off sweep stamped a box")
			}
			if st, _ := jobStatusOf(g.s, "ManagedOrphanSweep"); st.Runs != 0 {
				t.Errorf("an off sweep ran: %+v", st)
			}
		})
	}
}

// TestManagedOrphanSweepClaimCoverage: the sweep is a claim worker whose
// host-claim refusal is explained and probed (rule 7).
func TestManagedOrphanSweepClaimCoverage(t *testing.T) {
	cx := newClaimCase(t)
	found := false
	for _, e := range cx.srv.claimEntries.snapshot() {
		if e.Kind == "worker" && e.Pattern == "ManagedOrphanSweep" {
			found = true
		}
	}
	if !found || claimFixtures["worker ManagedOrphanSweep"].read == "" {
		t.Fatal("the orphan sweep is not a registered, explained claim worker")
	}
	for _, problem := range runClaimProbe(t, cx, "worker ManagedOrphanSweep", claimProbes["worker ManagedOrphanSweep"]) {
		t.Error(problem)
	}
}

// TestManagedOrphanSweepBudget: driven by a fake clock over three hours
// (a sweep at start, with no sweep recorded, then one each hour), with two
// regions, the sweep lists each region once an hour and makes no other
// provider call. A last run that cannot be recorded lists nothing.
func TestManagedOrphanSweepBudget(t *testing.T) {
	t.Run("three hours", func(t *testing.T) {
		g := newSweepRig(t, 2, true)
		before := g.p.Calls()
		if got := g.sweepLives(life{0, 3 * time.Hour}); !reflect.DeepEqual(got, []int{6}) {
			t.Fatalf("listings %v, want 6 in one life", got)
		}
		if c := callsSince(before, g.p.Calls()); !reflect.DeepEqual(c, map[string]int{"ListDeployment": 6}) {
			t.Fatalf("provider calls over three hours: %v, want 6 listings", c)
		}
		if st := g.job(); st.Runs != 3 || st.State != JobOK {
			t.Fatalf("job %+v", st)
		}
		if last := g.lastRun(); !last.Equal(g.now.Add(2 * time.Hour)) {
			t.Fatalf("last run %s, want the third sweep's start", last)
		}
	})
	t.Run("record fails", func(t *testing.T) {
		g := newSweepRig(t, 2, true)
		if _, err := g.s.store.db.Exec(`CREATE TRIGGER test_fail_sweep_state BEFORE UPDATE ON managed_sweep_state BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
			t.Fatal(err)
		}
		if got := g.sweepLives(life{0, 3 * time.Hour}); !reflect.DeepEqual(got, []int{0}) {
			t.Fatalf("listings %v with the record failing, want none", got)
		}
		if st := g.job(); st.Runs != 0 {
			t.Fatalf("job %+v", st)
		}
	})
}

// TestManagedOrphanSweepRestartBudget: restarts add no listing and do not
// postpone the sweep. A console that swept at start, then three more
// starts within that hour, list each of the two regions once in all; a
// start after the hour sweeps at once. Restarts every 30 minutes for three
// hours sweep once each hour, one listing per region per hour.
func TestManagedOrphanSweepRestartBudget(t *testing.T) {
	t.Run("within the hour", func(t *testing.T) {
		g := newSweepRig(t, 2, true)
		before := g.p.Calls()
		got := g.sweepLives(life{0, 10 * time.Minute}, life{20 * time.Minute, 30 * time.Minute}, life{40 * time.Minute, 50 * time.Minute},
			life{55 * time.Minute, 59 * time.Minute}, life{65 * time.Minute, 70 * time.Minute})
		if !reflect.DeepEqual(got, []int{2, 0, 0, 0, 2}) {
			t.Fatalf("listings per start %v, want [2 0 0 0 2]", got)
		}
		if c := callsSince(before, g.p.Calls()); !reflect.DeepEqual(c, map[string]int{"ListDeployment": 4}) {
			t.Fatalf("provider calls %v, want 4 listings", c)
		}
		if last := g.lastRun(); !last.Equal(g.now.Add(65 * time.Minute)) {
			t.Fatalf("last run %s", last)
		}
	})
	t.Run("every 30 minutes for three hours", func(t *testing.T) {
		g := newSweepRig(t, 2, true)
		var lives []life
		for i := 0; i < 6; i++ {
			lives = append(lives, life{time.Duration(i) * 30 * time.Minute, time.Duration(i+1) * 30 * time.Minute})
		}
		before := g.p.Calls()
		if got := g.sweepLives(lives...); !reflect.DeepEqual(got, []int{2, 0, 2, 0, 2, 0}) {
			t.Fatalf("listings per start %v, want a sweep each hour", got)
		}
		if c := callsSince(before, g.p.Calls()); !reflect.DeepEqual(c, map[string]int{"ListDeployment": 6}) {
			t.Fatalf("provider calls %v, want 6 listings", c)
		}
		if st := g.job(); st.Runs != 3 {
			t.Fatalf("job %+v", st)
		}
	})
	// Refuse up front (Paul 2026-11-30): bookkeeping that cannot be
	// written or read lists nothing, across restarts too; once it works
	// again, one sweep per region per hour.
	t.Run("write fails, then restarts", func(t *testing.T) {
		g := newSweepRig(t, 2, true)
		if _, err := g.s.store.db.Exec(`CREATE TRIGGER test_fail_sweep_state BEFORE UPDATE ON managed_sweep_state BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
			t.Fatal(err)
		}
		if got := g.sweepLives(life{0, 10 * time.Minute}, life{20 * time.Minute, 30 * time.Minute}, life{40 * time.Minute, 50 * time.Minute}); !reflect.DeepEqual(got, []int{0, 0, 0}) {
			t.Fatalf("listings per start %v with the write failing, want none", got)
		}
		if _, err := g.s.store.db.Exec(`DROP TRIGGER test_fail_sweep_state`); err != nil {
			t.Fatal(err)
		}
		if got := g.sweepLives(life{50 * time.Minute, 3*time.Hour + 50*time.Minute}); !reflect.DeepEqual(got, []int{6}) {
			t.Fatalf("listings %v once the write works, want 6 in three hours", got)
		}
	})
	t.Run("read fails, then restarts", func(t *testing.T) {
		g := newSweepRig(t, 2, true)
		// A value the read cannot scan fails the read alone; the write
		// still works, so a loop that took the failure as "never swept"
		// would list and repair it.
		if _, err := g.s.store.db.Exec(`UPDATE managed_sweep_state SET last_run='unreadable'`); err != nil {
			t.Fatal(err)
		}
		if _, err := g.s.store.ManagedOrphanSweepLastRun(context.Background()); err == nil {
			t.Fatal("the injected value reads")
		}
		if got := g.sweepLives(life{0, 10 * time.Minute}, life{20 * time.Minute, 30 * time.Minute}); !reflect.DeepEqual(got, []int{0, 0}) {
			t.Fatalf("listings per start %v with the read failing, want none", got)
		}
		if _, err := g.s.store.db.Exec(`UPDATE managed_sweep_state SET last_run=0`); err != nil {
			t.Fatal(err)
		}
		if got := g.sweepLives(life{30 * time.Minute, 90 * time.Minute}); !reflect.DeepEqual(got, []int{2}) {
			t.Fatalf("listings %v once the read works, want 2", got)
		}
	})
	// The worker as wired: a recent sweep makes a started worker wait; no
	// sweep makes it sweep at once.
	t.Run("worker", func(t *testing.T) {
		g := newSweepRig(t, 2, true)
		run := func(within time.Duration, want int) {
			t.Helper()
			before := g.p.Calls()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { g.s.StartManagedOrphanSweep(ctx); close(done) }()
			// Watch the listings until want arrive or within passes; with
			// want 0, the whole of within.
			deadline := time.After(within)
			tick := time.NewTicker(10 * time.Millisecond)
		watch:
			for {
				select {
				case <-deadline:
					break watch
				case <-tick.C:
					if want > 0 && callsSince(before, g.p.Calls())["ListDeployment"] >= want {
						break watch
					}
				}
			}
			tick.Stop()
			cancel()
			<-done
			if got := callsSince(before, g.p.Calls())["ListDeployment"]; got != want {
				t.Fatalf("listings %d, want %d", got, want)
			}
		}
		if err := g.s.store.SetManagedOrphanSweepLastRun(context.Background(), time.Now().Add(-10*time.Minute)); err != nil {
			t.Fatal(err)
		}
		run(300*time.Millisecond, 0)
		if err := g.s.store.SetManagedOrphanSweepLastRun(context.Background(), time.Now().Add(-2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		run(10*time.Second, 2)
	})
}

// life is one console run on the fake clock: started at its first offset
// from the rig's now, stopped at its second.
type life [2]time.Duration

// sweepLives runs the sweep loop once per life on a fake clock, with the
// SQL record carried from one life to the next as across a restart, and
// returns each life's listings.
func (g *sweepRig) sweepLives(lives ...life) []int {
	g.t.Helper()
	var out []int
	for _, l := range lives {
		clock, end := g.now.Add(l[0]), g.now.Add(l[1])
		before := g.p.Calls()["ListDeployment"]
		zeros := 0
		g.s.managedOrphanSweepLoop(context.Background(), func() time.Time { return clock }, func(_ context.Context, d time.Duration) bool {
			if d < 0 {
				g.t.Fatalf("negative wait %s", d)
			}
			// A loop that sweeps without waiting spins: two zero waits in
			// a row mean it swept and did not wait the hour.
			if zeros++; d > 0 {
				zeros = 0
			}
			if zeros > 1 {
				g.t.Fatalf("the loop swept again at %s without waiting", clock)
			}
			if !clock.Add(d).Before(end) {
				clock = end
				return false
			}
			clock = clock.Add(d)
			return true
		})
		out = append(out, g.p.Calls()["ListDeployment"]-before)
	}
	return out
}

func (g *sweepRig) lastRun() time.Time {
	g.t.Helper()
	last, err := g.s.store.ManagedOrphanSweepLastRun(context.Background())
	if err != nil {
		g.t.Fatal(err)
	}
	return last
}
