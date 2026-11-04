package registry

import (
	"context"
	"github.com/carlosframework/platform/internal/replicas"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplicaForwardRemainsInert(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "sql", true: "remote"}[remote], func(t *testing.T) {
			var r *Registry
			if remote {
				r, _ = remoteTestRegistry(t)
			} else {
				var err error
				r, err = Open(filepath.Join(t.TempDir(), "registry.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { r.Close() })
			}
			rt := validForward("shop.example.com", "pi")
			rt.FleetBoxes = `["a","b"]`
			rt.Copies = 2
			rt.ReplicaRevision = 1
			rt.ReplicaIncarnation = "life"
			rt.Stateless = true
			rt.Socket = "forbidden"
			rt.DBPath = "forbidden"
			if err := r.PutForward(rt); err != nil {
				t.Fatal(err)
			}
			got, err := r.Get(rt.Host)
			if err != nil || got == nil || !got.InertForward() || got.FleetBoxes != rt.FleetBoxes || got.Copies != 2 || got.ReplicaRevision != 1 || got.ReplicaIncarnation != "life" || !got.Stateless {
				t.Fatalf("projection: %+v %v", got, err)
			}
			for _, col := range ForwardForbidden {
				corrupt := *got
				setNonZero(t, &corrupt, col.Field)
				if corrupt.InertForward() {
					t.Fatalf("forward admitted %s", col.Field)
				}
			}
			if err := r.SetReplicaAssignment(rt.Host, "life", replicas.Assignment{Desired: 1, Revision: 2, Boxes: []string{"a"}}, true); err == nil {
				t.Fatal("ordinary writer changed forward")
			}
			if err := r.UpsertFleet(Fleet{Name: "pi", Account: "bah"}); err != nil {
				t.Fatal(err)
			}
			if err := r.AddFleetBox(FleetBox{Fleet: "pi", Label: "a", TokenHash: strings.Repeat("a", 64), Status: "active"}); err != nil {
				t.Fatal(err)
			}
			if changed, err := r.SetFleetBoxIf(rt.Host, "pi", "a"); err != nil || changed {
				t.Fatalf("set collapsed: %v %v", changed, err)
			}
			live := Route{Host: "local.example.com", Kind: "instance", Account: "bah", App: "shop", Region: "fleet/pi", Provisioned: true, ReplicaIncarnation: "life"}
			if err := r.Upsert(live); err != nil {
				t.Fatal(err)
			}
			a := replicas.Assignment{Desired: 2, Revision: 3, Boxes: []string{"a", "b"}}
			if err := r.SetReplicaAssignment(live.Host, "life", a, true); err != nil {
				t.Fatal(err)
			}
			got, err = r.Get(live.Host)
			if err != nil || got.FleetBoxes != rt.FleetBoxes || got.ReplicaRevision != 3 {
				t.Fatalf("set RPC: %+v %v", got, err)
			}
			if err := r.SetReplicaAssignment(live.Host, "old", a, true); err == nil {
				t.Fatal("old lifetime accepted")
			}
			a.Revision = 2
			if err := r.SetReplicaAssignment(live.Host, "life", a, true); err == nil {
				t.Fatal("revision rollback accepted")
			}
		})
	}
	t.Run("classification", TestForwardShapeClassesEveryField)
	t.Run("schema", TestForwardForbiddenMatchesTheTable)
}

func TestReplicaForwardMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := validForward("shop.example.com", "pi")
	if err := r.PutForward(legacy); err != nil {
		t.Fatal(err)
	}
	before, _ := r.Get(legacy.Host)
	r.Close()
	dropRouteColumns(t, path, "fleet_boxes", "copies", "replica_revision", "replica_incarnation")
	r, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	after, err := r.Get(legacy.Host)
	if err != nil || *after != *before {
		t.Fatalf("legacy migration: %+v %v", after, err)
	}
	for _, boxes := range []string{`["b","a"]`, `["a","a"]`, `null`, `["a", "b"]`} {
		bad := legacy
		bad.FleetBoxes = boxes
		bad.Copies = 2
		bad.ReplicaIncarnation = "life"
		bad.ReplicaRevision = 1
		bad.Stateless = true
		if err := r.PutForward(bad); err == nil {
			t.Fatalf("accepted noncanonical set %s", boxes)
		}
	}
}

func TestReplicaForwardConditionalLocalWriters(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	rt := Route{Host: "shop.example.com", Kind: "instance", Account: "bah", App: "shop", Region: "fleet/pi", Provisioned: true}
	if err := r.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	observed, _ := r.Get(rt.Host)
	a := replicas.Assignment{Revision: 1, Desired: 2, Boxes: []string{"a", "b"}}
	if err := r.SeedReplicaAssignment(*observed, "life", a); err != nil {
		t.Fatal(err)
	}
	assigned, _ := r.Get(rt.Host)
	if err := r.SeedReplicaAssignment(*observed, "old", a); err == nil {
		t.Fatal("stale seed changed current row")
	}
	if !assigned.ValidReplicaProjection() {
		t.Fatalf("invalid seed: %+v", assigned)
	}
	newer := *assigned
	newer.ReplicaIncarnation = "recreated"
	if err := r.Upsert(newer); err != nil {
		t.Fatal(err)
	}
	if changed, err := r.DeleteReplicaAssignment(*assigned); err != nil || changed {
		t.Fatalf("old retirement deleted successor: %v %v", changed, err)
	}
	current, _ := r.Get(rt.Host)
	if changed, err := r.DeleteReplicaAssignment(*current); err != nil || !changed {
		t.Fatalf("own retirement: %v %v", changed, err)
	}
}

func TestReplicaForwardUpsertKeepsSet(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	rt := Route{Host: "shop.example.com", Kind: "instance", Account: "bah", App: "shop", Region: "fleet/pi", Provisioned: true, Stateless: true, FleetBoxes: `["a","b"]`, Copies: 2, ReplicaRevision: 5, ReplicaIncarnation: "life"}
	if err := r.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	legacy := rt
	legacy.FleetBoxes = ""
	legacy.Copies = 0
	legacy.ReplicaRevision = 0
	legacy.ReplicaIncarnation = ""
	legacy.Stateless = false
	if err := r.Upsert(legacy); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(rt.Host)
	if err != nil || got == nil || got.FleetBoxes != rt.FleetBoxes || got.Copies != rt.Copies || got.ReplicaRevision != rt.ReplicaRevision || got.ReplicaIncarnation != rt.ReplicaIncarnation || !got.Stateless {
		t.Fatalf("legacy upsert cleared set: %+v %v", got, err)
	}
	legacy.Account = "bac"
	if err := r.Upsert(legacy); err != nil {
		t.Fatal(err)
	}
	got, err = r.Get(rt.Host)
	if err != nil || got == nil || got.FleetBoxes != "" || got.Copies != 0 || got.ReplicaIncarnation != "" || got.ReplicaRevision != 0 {
		t.Fatalf("set transferred to another owner: %+v %v", got, err)
	}
}

func TestReplicaForwardReplacementCannotLoseNewerRow(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	rt := Route{Host: "shop.example.com", Kind: "instance", Account: "bah", App: "shop", Region: "fleet/pi", Provisioned: true, Stateless: true, FleetBoxes: `["a"]`, Copies: 1, ReplicaRevision: 1, ReplicaIncarnation: "old", Incarnation: 1}
	if err := r.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	old, _ := r.Get(rt.Host)
	next := rt
	next.ReplicaIncarnation = "current"
	next.Incarnation = 2
	changed := *old
	changed.ReplicaIncarnation = "other"
	if err := r.Upsert(changed); err != nil {
		t.Fatal(err)
	}
	if replaced, err := r.ReplaceReplicaAssignment(*old, next); err != nil || replaced {
		t.Fatalf("replaced changed lifetime: %v %v", replaced, err)
	}
	if err := r.Upsert(*old); err != nil {
		t.Fatal(err)
	}
	if replaced, err := r.ReplaceReplicaAssignment(*old, next); err != nil || !replaced {
		t.Fatalf("replacement failed: %v %v", replaced, err)
	}
	got, _ := r.Get(rt.Host)
	if got.ReplicaIncarnation != "current" || got.Incarnation != 2 {
		t.Fatalf("replacement lost identity: %+v", got)
	}
	if replaced, err := r.ReplaceReplicaAssignment(*got, rt); err == nil || replaced {
		t.Fatal("replaced with older lifetime")
	}
}

func TestReplicaSnapshotColumnsOnlyWhenSet(t *testing.T) {
	r := openTestRegistry(t)
	defer r.Close()
	rt := Route{Host: "shop.example.com", Kind: "instance", Account: "bah", App: "shop"}
	if err := r.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	before, err := r.SnapshotFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	for _, col := range []struct {
		name      string
		set, zero any
	}{{"fleet_boxes", `["a"]`, ""}, {"replica_incarnation", "life", ""}, {"copies", 1, 0}, {"replica_revision", 1, 0}} {
		if _, err := r.sql.Exec("UPDATE routes SET "+col.name+"=? WHERE host=?", col.set, rt.Host); err != nil {
			t.Fatal(err)
		}
		changed, err := r.SnapshotFingerprint()
		if err != nil || changed == before {
			t.Fatalf("%s not hashed: %s %v", col.name, changed, err)
		}
		if _, err := r.sql.Exec("UPDATE routes SET "+col.name+"=? WHERE host=?", col.zero, rt.Host); err != nil {
			t.Fatal(err)
		}
		cleared, err := r.SnapshotFingerprint()
		if err != nil || cleared != before {
			t.Fatalf("%s zero changed legacy digest: %s %v", col.name, cleared, err)
		}
	}
}

func TestReplicaFieldsSurviveHAWakeWriters(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "sql", true: "remote"}[remote], func(t *testing.T) {
			var r *Registry
			if remote {
				r, _ = remoteTestRegistry(t)
			} else {
				var err error
				r, err = Open(filepath.Join(t.TempDir(), "registry.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { r.Close() })
			}
			rt := Route{Host: "shop.example.com", Kind: "instance", Account: "bah", App: "shop", Region: "fleet/pi", Provisioned: true, Stateless: true, FleetBoxes: `["a","b"]`, Copies: 2, ReplicaRevision: 5, ReplicaIncarnation: "life"}
			if err := r.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			before := mustRoute(t, r, rt.Host)
			state := adoptState(t, r)
			result, err := r.ImportHAWake(context.Background(), rt.Host, Pair{}, state)
			if err != nil || result != Imported {
				t.Fatalf("import=%v err=%v", result, err)
			}
			check := func() {
				t.Helper()
				got := mustRoute(t, r, rt.Host)
				want := before
				want.NextDue, want.Replication = state.NextDue, state.Replication
				if got != want {
					t.Fatalf("wake writer changed other route fields: got=%+v want=%+v", got, want)
				}
			}
			check()
			state.NextDue = 456
			if err := r.ReplaceHAWake(context.Background(), rt.Host, state); err != nil {
				t.Fatal(err)
			}
			check()
		})
	}
}

func TestReplicaAssignmentRefusesDemoRoute(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "sql", true: "remote"}[remote], func(t *testing.T) {
			var r *Registry
			if remote {
				r, _ = remoteTestRegistry(t)
			} else {
				var err error
				r, err = Open(filepath.Join(t.TempDir(), "registry.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { r.Close() })
			}
			rt := Route{Host: "shop.example.com", Kind: "instance", Account: "bah", App: "shop", Region: "fleet/pi", Provisioned: true, DemoID: "marked"}
			if err := r.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			before := mustRoute(t, r, rt.Host)
			a := replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}
			if err := r.SeedReplicaAssignment(before, "life", a); err == nil {
				t.Fatal("demo seeded as replica")
			}
			if got := mustRoute(t, r, rt.Host); got != before {
				t.Fatal("refusal changed demo route")
			}
			mixed := before
			mixed.FleetBoxes, mixed.Copies, mixed.ReplicaRevision, mixed.ReplicaIncarnation, mixed.Stateless = `["a","b"]`, 2, 1, "life", true
			if mixed.ValidReplicaProjection() {
				t.Fatal("mixed demo/replica projection admitted")
			}
		})
	}
}
