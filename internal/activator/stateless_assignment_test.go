package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStatelessAssignmentCurrentMembership(t *testing.T) {
	rec := provision.Record{Schema: 1, Host: "shop.example.com", Account: "bab", App: "shop", Channel: "edge", Region: "fleet/pi", CreatedAt: time.Unix(1, 0), Hibernate: new(bool), ReplicaAssignment: &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}}
	rt := provision.RouteFor(rec, t.TempDir(), "", false, nil)
	for _, tc := range []string{"member", "removed", "recreated", "revision", "unknown", "no-fleet", "sidecar", "stateful", "demo-record", "demo-route"} {
		t.Run(tc, func(t *testing.T) {
			current := rec
			current.ReplicaAssignment = &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}
			route := rt
			a := &Service{Routes: startupRoutes{rt.Host: rt}, Fleet: FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) { return &current, nil }}}
			switch tc {
			case "demo-record":
				current.Demo = &demo.Descriptor{ID: "marked"}
			case "demo-route":
				route.DemoID = "marked"
				a.Routes = startupRoutes{route.Host: route}
			case "removed":
				current.ReplicaAssignment.Boxes = []string{"b"}
			case "recreated":
				current.CreatedAt = current.CreatedAt.Add(time.Second)
			case "revision":
				current.ReplicaAssignment.Revision++
			case "unknown":
				a.Fleet.Mode = FleetWakeUnknown
			case "no-fleet":
				a.Fleet.Mode = FleetWakeNone
			case "sidecar":
				current.Kind = "sidecar"
			case "stateful":
				route.Stateless = false
				a.Routes = startupRoutes{route.Host: route}
			}
			if err := a.routeCurrentUnderLease(context.Background(), route, false); (err == nil) != (tc == "member") {
				t.Fatalf("check=%v", err)
			}
		})
	}
}

func TestStatelessAssignmentFinalSpawnGate(t *testing.T) {
	rec := provision.Record{Schema: 1, Host: "shop.example.com", Account: "bab", App: "shop", Channel: "edge", Region: "fleet/pi", CreatedAt: time.Unix(1, 0), Hibernate: new(bool), ReplicaAssignment: &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}}
	rt := provision.RouteFor(rec, t.TempDir(), "", false, nil)
	facts, err := RecordFactsOf(rec)
	if err != nil {
		t.Fatal(err)
	}
	// Task 2: the deploy is done, so the copy may start its target; only
	// the membership is under test here.
	target := replicas.Build{Version: "v1", Digest: "canonical"}
	rec.ReplicaDeploy = &replicas.Deploy{ID: "deploy-v1", Incarnation: facts.Identity.Incarnation, Target: target, LastGood: target, Phase: "done", Revision: 4}
	for _, removed := range []bool{false, true} {
		t.Run(fmt.Sprint(removed), func(t *testing.T) {
			current := rec
			reads := 0
			a := &Service{Routes: startupRoutes{rt.Host: rt}, Fleet: FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) { reads++; return &current, nil }}}
			ctx := WithReplicaReleaseObservation(context.Background(), facts, target, true)
			ctx = context.WithValue(ctx, statelessRecordKey{}, rt)
			ctx = context.WithValue(ctx, statelessPreparedKey{}, &statelessPreparation{route: rt, id: release.StagedIdentity{Version: "v1"}, digest: "canonical", deployID: "deploy-v1"})
			ctx = a.withStatelessFinalCheck(ctx, rt)
			if removed {
				current.ReplicaAssignment = &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"b"}}
			}
			starts := 0
			if runExecGate(ctx) == nil {
				starts++
			}
			if (starts == 0) != removed || reads != 1 {
				t.Fatalf("starts=%d record reads=%d", starts, reads)
			}
		})
	}
}

func TestStatelessAssignmentNeverSetsAsideLocalDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	body := []byte("old database")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	rt := registry.Route{Host: "shop.example.com", DBPath: path, Assigned: "new", FleetBoxes: `["a"]`, Stateless: true}
	b := &ExecBackend{ServedPools: eligibleSharedPools, DataDir: dir}
	for _, f := range []func() error{func() error { return b.reconcileAssignment(rt, path) }, func() error { return b.startAllowed(rt, true, false) }, func() error { return b.establishAssignment(rt, path) }} {
		if f() == nil {
			t.Fatal("set entered the SQLite assignment path")
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(body) {
		t.Fatalf("database changed: %q %v", after, err)
	}
	if _, err := os.Stat(path + AssignedMarkerSuffix); !os.IsNotExist(err) {
		t.Fatal("assignment marker written")
	}
}

func TestStatelessAssignmentRemovedImmediatelyBeforeSpawn(t *testing.T) {
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	r.rt.Region = "fleet/pi"
	r.rt.FleetBoxes = `["a","b"]`
	r.rt.Copies = 2
	r.rt.ReplicaRevision = 1
	r.rt.Stateless = true
	rec := provision.Record{Schema: 1, Host: r.rt.Host, Account: r.rt.Account, App: r.rt.App, Channel: r.rt.Channel, Environment: r.rt.Environment, Runtime: r.rt.Runtime, Region: r.rt.Region, CreatedAt: time.Unix(1, 0), Hibernate: new(bool), ReplicaAssignment: &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}}
	r.rt.ReplicaIncarnation, _ = provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	r.routes.set(r.rt)
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) {
		current := rec
		current.ReplicaDeploy = permittedDeploy(store.snapshot())
		return &current, nil
	}}
	r.a.BeforeExec = func(context.Context, string, string) error {
		rec.ReplicaAssignment = &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"b"}}
		return nil
	}
	if err := waitErr(t, r.wake(r.a)); err == nil {
		t.Fatal("removed member served")
	}
	if starts := r.b.started(); len(starts) != 0 {
		t.Fatalf("stale member started: %+v", starts)
	}
}

func TestStatelessAssignmentBinaryCommandGate(t *testing.T) {
	ctl := &fakeControl{cmdInv: "inv1"}
	unit := &fakeUnit{}
	b, rt := nestedBackend(t, ctl, unit)
	b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	rt.FleetBoxes = `["a"]`
	rt.Stateless = true
	ctx := withExecGate(context.Background(), func() error { return ErrFenced })
	dir := filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), CmdRunDirName, "run_a")
	u, err := b.StartCmd(ctx, rt, CmdSpec{RunID: "run_a", Args: []string{"import"}, RunDir: dir, genEnv: map[string]string{"CARLOS_ADMIN_TOKEN": "tok"}})
	if u != nil {
		u.StopAndSettle(context.Background())
	}
	if !errors.Is(err, ErrFenced) || strings.Contains(ctl.joined(), "cmd "+rt.Host) {
		t.Fatalf("fenced command launched: %v %s", err, ctl.joined())
	}
}

func TestReplicaCommandRechecksAdmissionAfterAssignment(t *testing.T) {
	ctl := &fakeControl{cmdInv: "inv1"}
	b, rt := nestedBackend(t, ctl, &fakeUnit{})
	b.layoutFn = func(registry.Route) (Layout, string) { return LayoutNested, "" }
	rt.FleetBoxes = `["a"]`
	rt.Stateless = true
	allowed, checked := true, false
	b.TenantStartAllowed = func(registry.Route) bool { return allowed }
	ctx := withExecGate(context.Background(), func() error {
		checked = true
		allowed = false
		return nil
	})
	dir := filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), CmdRunDirName, "run_a")
	u, err := b.StartCmd(ctx, rt, CmdSpec{RunID: "run_a", Args: []string{"import"}, RunDir: dir, genEnv: map[string]string{"CARLOS_ADMIN_TOKEN": "tok"}})
	if u != nil {
		u.StopAndSettle(context.Background())
	}
	if !checked || !errors.Is(err, ErrTenantAdmission) || strings.Contains(ctl.joined(), "cmd "+rt.Host) {
		t.Fatalf("late admission closure: assignment checked=%t, err=%v, calls=%s", checked, err, ctl.joined())
	}
}

func TestStatelessAssignmentDeclaredWorkers(t *testing.T) {
	for _, member := range []bool{true, false} {
		t.Run(fmt.Sprint(member), func(t *testing.T) {
			r := newWakeRelRig(t)
			store := wireStatelessRig(r)
			r.rt.Region = "fleet/pi"
			r.rt.FleetBoxes = `["a","b"]`
			r.rt.Copies = 2
			r.rt.ReplicaRevision = 1
			r.rt.Stateless = true
			rec := provision.Record{Schema: 1, Host: r.rt.Host, Account: r.rt.Account, App: r.rt.App, Channel: r.rt.Channel, Environment: r.rt.Environment, Runtime: r.rt.Runtime, Region: r.rt.Region, CreatedAt: time.Unix(1, 0), Hibernate: new(bool), ReplicaAssignment: &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}}
			r.rt.ReplicaIncarnation, _ = provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			r.rt.Version = r.next.Version // the pointer installed the build the wake boots
			r.routes.set(r.rt)
			workers := &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}
			r.a.backend = &statelessWakeBackend{r.b, workers}
			r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}, "jobs": {Command: []string{"jobs"}}}
			var removed atomic.Bool
			var workerReads atomic.Int32
			r.a.Fleet = FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) {
				current := rec
				current.ReplicaDeploy = permittedDeploy(store.snapshot())
				if removed.Load() {
					current.ReplicaAssignment = &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"b"}}
				}
				workerReads.Add(1)
				return &current, nil
			}}
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			workerReads.Store(0)
			removed.Store(!member)
			r.a.rootfsTick()
			if member {
				waitFor(t, "member worker", func() bool { return workers.alive() == 1 })
			} else {
				waitFor(t, "nonmember worker refused", func() bool {
					r.a.mu.Lock()
					defer r.a.mu.Unlock()
					wk := r.a.entries[r.rt.Host].rootfsWorkers["jobs"]
					return workerReads.Load() > 0 && !wk.starting
				})
				if workers.alive() != 0 || len(workers.stampsOf("start jobs gen1")) != 0 {
					t.Fatal("nonmember started declared worker")
				}
			}
			if workerReads.Load() == 0 {
				t.Fatal("declared worker did not recheck membership")
			}
		})
	}
}

func TestStatelessAssignmentInvalidRecordShape(t *testing.T) {
	rec := provision.Record{Schema: 1, Host: "shop.example.com", Account: "bab", App: "shop", Channel: "edge", Region: "fleet/pi", CreatedAt: time.Unix(1, 0), Hibernate: new(bool), ReplicaAssignment: &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}}
	rt := provision.RouteFor(rec, t.TempDir(), "", false, nil)
	raw, _ := json.Marshal(rec)
	var fields map[string]json.RawMessage
	json.Unmarshal(raw, &fields)
	for _, assignment := range []string{`{"desired":2,"revision":1,"boxes":["a","a"]}`, `{"desired":0,"revision":1,"boxes":["a"]}`, `{"desired":1,"revision":1,"boxes":["a"],"retiring":["a"]}`} {
		fields["replica_assignment"] = json.RawMessage(assignment)
		raw, _ = json.Marshal(fields)
		current, err := provision.DecodeRecord(raw)
		if err != nil {
			t.Fatal("invalid shape broke record decode", err)
		}
		a := &Service{Routes: startupRoutes{rt.Host: rt}, Fleet: FleetWake{Mode: FleetWakeCheck, Fleet: "pi", Label: "a", Record: func(context.Context, registry.Route) (*provision.Record, error) { return &current, nil }}}
		if err := a.routeCurrentUnderLease(context.Background(), rt, false); err == nil {
			t.Fatal("invalid assignment authorized wake")
		}
	}
}
