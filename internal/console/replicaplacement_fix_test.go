package console

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func TestReplicaEvidenceFailureDoesNotBlockLegacy(t *testing.T) {
	for _, kind := range []string{"config", "policy", "channel", "manifest", "authorization", "unmovable"} {
		for _, operation := range []string{"loss", "drain"} {
			t.Run(kind+"/"+operation, func(t *testing.T) {
				fx, _, _ := replicaPlacementWorld(t)
				relabelPass(t, fx)
				placeBlog(t, fx)
				putFleetRecord(t, fx, "blog", "legacy.example.com", func(rec *provision.Record) { rec.FleetBox = "pi-2" })
				fail := &replicaFailRead{countStore: newCountStore(fx.rel)}
				switch kind {
				case "config":
					fail.get = appconfig.Key(fx.sqid, "shop")
				case "policy":
					fail.get = "control/app-policy/" + fx.sqid + "/shop.json"
				case "channel":
					placementEdit(t, fx, "a.example.com", func(rec *provision.Record) { rec.Channel = "missing" })
				case "manifest":
					fail.get = release.ManifestKey(fx.sqid, "shop", "v1")
				case "authorization":
					fail.get = release.PromotionRecordKey(fx.sqid, "shop", "v1")
				case "unmovable":
					placementEdit(t, fx, "a.example.com", func(rec *provision.Record) { rec.Unit = "external.service" })
				}
				fx.srv.cfg.Releases = fail
				if operation == "loss" {
					copiesBeat(t, fx, "pi-2", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
					relabelPass(t, fx)
				} else {
					stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-2", nil)
					if err != nil || len(stuck) != 0 {
						t.Fatalf("legacy drain: %v %v", stuck, err)
					}
				}
				legacy, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "blog", "legacy.example.com")
				if err != nil || legacy.FleetBox != "pi-1" {
					t.Fatalf("legacy blocked: %+v %v", legacy, err)
				}
				a := shopRec(t, fx, "a.example.com")
				if !a.ReplicaAssignment.Contains("pi-2") {
					t.Fatal("failed replica evidence allowed a write")
				}
				if kind == "channel" || kind == "manifest" || kind == "authorization" || kind == "unmovable" {
					b := shopRec(t, fx, "b.example.com")
					if b.ReplicaAssignment.Contains("pi-2") {
						t.Fatal("one record's failure blocked its healthy sibling")
					}
				}
				relabelPass(t, fx)
				legacy, _ = provision.GetRecord(context.Background(), fx.rel, fx.sqid, "blog", "legacy.example.com")
				if legacy.FleetBox != "pi-1" {
					t.Fatal("persistent replica failure reverted legacy placement")
				}
			})
		}
	}
}

func TestReplicaLegacyRelabelSurvivesEarlyReturn(t *testing.T) {
	for _, reason := range []string{"busy", "incomplete", "floor"} {
		t.Run(reason, func(t *testing.T) {
			fx, _, _ := replicaPlacementWorld(t)
			placeBlog(t, fx)
			putFleetRecord(t, fx, "blog", "legacy.example.com", func(rec *provision.Record) { rec.FleetBox = "pi-2" })
			// A stale marker on a legacy record must never hide it from relabel.
			if err := fx.st.markReplicaApp(context.Background(), OpsAccountID, "blog", true); err != nil {
				t.Fatal(err)
			}
			copiesBeat(t, fx, "pi-2", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
			v, err := fx.srv.loadFleetView(context.Background(), "pi")
			if err != nil {
				t.Fatal(err)
			}
			// rv is the view replica placement returns early on. The relabel
			// acts on v: an incomplete view writes nothing (its gate is
			// Complete), so "incomplete" withholds it from placement alone.
			rv := v
			switch reason {
			case "busy":
				unlock := fx.srv.lockApp(fx.sqid, "blog")
				defer unlock()
			case "incomplete":
				rv.Complete = false
			case "floor":
				fx.srv.consoleBuild = release.StatelessRuntimeFloor
			}
			unlock := fx.srv.lockFleet("pi")
			defer unlock()
			if err := fx.srv.reconcileReplicaFleet(context.Background(), "pi", rv, time.Now()); err != nil {
				t.Fatal(err)
			}
			if _, err := fx.srv.relabelFleet(context.Background(), "pi", v, time.Now()); err != nil {
				t.Fatal(err)
			}
			rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "blog", "legacy.example.com")
			if err != nil || rec.FleetBox != "pi-1" {
				t.Fatalf("%s hid legacy: %+v %v", reason, rec, err)
			}
		})
	}
}

func TestReplicaLegacyDrainAndDiscoveryAfterDecrease(t *testing.T) {
	fx, token, _ := replicaPlacementWorld(t)
	relabelPass(t, fx)
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	relabelPass(t, fx)
	for _, host := range []string{"a.example.com", "b.example.com"} {
		rec := shopRec(t, fx, host)
		inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		if _, err := provision.RecordReplicaRetired(context.Background(), fx.rel, replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}, rec.ReplicaAssignment.Revision, "pi-2"); err != nil {
			t.Fatal(err)
		}
	}
	relabelPass(t, fx)
	var configured, dirty bool
	if err := fx.st.db.QueryRow(`SELECT copies_configured,copies_dirty FROM apps WHERE account_id=? AND app='shop'`, OpsAccountID).Scan(&configured, &dirty); err != nil {
		t.Fatal(err)
	}
	if configured || dirty {
		t.Fatal("explicit one left a discovery/dirty marker")
	}
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if shopRec(t, fx, host).ReplicaAssignment != nil {
			t.Fatal("set not converted")
		}
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	for i := 0; i < 2; i++ {
		relabelPass(t, fx)
	}
	for key := range cs.gets {
		if strings.Contains(key, "config.json") {
			t.Fatal("legacy app kept polling config", cs.gets)
		}
	}
	// Inject the stale SQL state too: classification must depend on the
	// record. Each converted record is a labelled one-copy always-on
	// stateless record with a verified manifest, so the drain moves it
	// (R3, #1008 option B) rather than skipping it as a replica.
	if err := fx.st.markReplicaApp(context.Background(), OpsAccountID, "shop", true); err != nil {
		t.Fatal(err)
	}
	var onPi1 []string
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if shopRec(t, fx, host).FleetBox == "pi-1" {
			onPi1 = append(onPi1, host)
		}
	}
	if len(onPi1) == 0 {
		t.Fatal("no converted record is on pi-1; the drain proves nothing")
	}
	stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil)
	if err != nil || len(stuck) != 0 {
		t.Fatalf("drainBox = %v, %v; want nothing stranded", stuck, err)
	}
	for _, host := range onPi1 {
		if r := shopRec(t, fx, host); r.FleetBox != "pi-2" || !r.FleetBoxMoved || r.ReplicaAssignment != nil {
			t.Fatalf("the drain hid %s: %+v", host, r)
		}
	}
}

func TestReplicaHaltDoesNotProjectUnwrittenLoad(t *testing.T) {
	fx, _, reg := replicaPlacementWorld(t)
	relabelPass(t, fx)
	registerFleetBox(t, reg, "pi", "pi-3")
	copiesBeat(t, fx, "pi-3", release.StatelessReplicasFloor, time.Now())
	placementEdit(t, fx, "a.example.com", func(rec *provision.Record) {
		inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		rec.ReplicaDeploy = &replicas.Deploy{ID: "swap", Phase: "released", Swap: replicas.Swap{Order: []string{"pi-1", "pi-2"}, Completed: []string{"pi-1"}, ActiveBox: "pi-2", Permit: 1}, Incarnation: inc, Revision: 1}
	})
	copiesBeat(t, fx, "pi-2", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	unlock := fx.srv.lockFleet("pi")
	defer unlock()
	if err := fx.srv.reconcileReplicaFleet(context.Background(), "pi", v, time.Now()); err != nil {
		t.Fatal(err)
	}
	actual := map[string]int{"pi-1": 0, "pi-2": 0, "pi-3": 0}
	for _, host := range []string{"a.example.com", "b.example.com"} {
		for _, box := range shopRec(t, fx, host).ReplicaAssignment.Boxes {
			actual[box]++
		}
	}
	if !reflect.DeepEqual(actual, v.Load) {
		t.Fatalf("halt charged an unwritten assignment: %v actual %v", v.Load, actual)
	}
	if d := shopRec(t, fx, "a.example.com").ReplicaDeploy; !d.Swap.Halted || d.Phase != "released" || d.Swap.ActiveBox != "pi-2" {
		t.Fatal("loss did not halt")
	}
}

func TestReplicaLegacyActiveSwapDoesNotCreateSet(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	placementEdit(t, fx, "a.example.com", func(rec *provision.Record) {
		inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		rec.ReplicaDeploy = &replicas.Deploy{ID: "swap", Phase: "released", Swap: replicas.Swap{Order: []string{"pi-1"}, ActiveBox: "pi-1", Permit: 1}, Incarnation: inc, Revision: 1}
	})
	relabelPass(t, fx)
	if rec := shopRec(t, fx, "a.example.com"); rec.ReplicaAssignment != nil || rec.ReplicaDeploy.Swap.ActiveBox != "pi-1" || rec.ReplicaDeploy.Swap.Halted {
		t.Fatalf("legacy swap changed: %+v", rec)
	}
}

// M2 review P1: a unit-backed record is never movable, with or without an
// assignment (it was movable with default hibernation before).
func TestReplicaLegacyUnitMovability(t *testing.T) {
	for _, rec := range []provision.Record{{Unit: "example.service"}, {Unit: "example.service", Runtime: provision.RuntimeRootfsV1}} {
		if movable(rec) {
			t.Fatal("unit accepted")
		}
		rec.ReplicaAssignment = &replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}
		if movable(rec) {
			t.Fatal("replica unit accepted")
		}
	}
}

func TestReplicaDetachPageKeepsConfirmation(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	relabelPass(t, fx)
	page := detachPage(t, fx, "pi-2", true)
	for _, text := range []string{"Detached pi/pi-2.", "detaching pi-2 leaves 1 of 2 copies available. the requested count stays 2"} {
		if !strings.Contains(page, text) {
			t.Fatalf("missing %q: %s", text, page)
		}
	}
}

func TestReplicaEvidenceFailureIsScopedToApp(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	placeBlog(t, fx)
	putFleetRecord(t, fx, "blog", "other.example.com", func(rec *provision.Record) { rec.Hibernate = new(bool); rec.FleetBox = "pi-1" })
	shipStatelessFloorRelease(t, fx, "blog", "v1")
	if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "blog", "edge", "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.SetCopies(context.Background(), fx.rel, fx.sqid, "blog", 2); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.markReplicaApp(context.Background(), OpsAccountID, "blog", true); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Releases = &replicaFailRead{countStore: newCountStore(fx.rel), get: appconfig.Key(fx.sqid, "shop")}
	relabelPass(t, fx)
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "blog", "other.example.com")
	if err != nil || rec.ReplicaAssignment == nil || len(rec.ReplicaAssignment.Boxes) != 2 {
		t.Fatalf("healthy app blocked: %+v %v", rec, err)
	}
	if shopRec(t, fx, "a.example.com").ReplicaAssignment != nil {
		t.Fatal("failed app wrote")
	}
}

func TestReplicaEvidenceRefreshesChangedInventory(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	relabelPass(t, fx)
	relabelPass(t, fx)
	old := shopRec(t, fx, "a.example.com")
	placementEdit(t, fx, old.Host, func(rec *provision.Record) { rec.Channel = "stable" })
	if shopRec(t, fx, old.Host).RecordSeq != old.RecordSeq {
		t.Fatal("fixture should change ETag without sequence")
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	relabelPass(t, fx)
	for _, key := range []string{appconfig.Key(fx.sqid, "shop"), "control/app-policy/" + fx.sqid + "/shop.json", release.ChannelKey(fx.sqid, "shop", "stable"), release.ManifestKey(fx.sqid, "shop", "v2"), release.PromotionRecordKey(fx.sqid, "shop", "v2")} {
		if cs.gets[key] != 1 {
			t.Fatalf("changed record did not re-read evidence %s: %v", key, cs.gets)
		}
	}
	if cs.gets[release.ChannelKey(fx.sqid, "shop", "edge")] != 0 || cs.recordPuts() != 0 {
		t.Fatalf("unchanged sibling re-read or record rewritten: %v %v", cs.gets, cs.puts)
	}
	cs.reset()
	relabelPass(t, fx)
	if cs.gets[appconfig.Key(fx.sqid, "shop")] != 0 {
		t.Fatalf("steady pass re-read evidence: %v", cs.gets)
	}
}

func TestReplicaDirtyCountSurvivesRestart(t *testing.T) {
	fx, token, _ := replicaPlacementWorld(t)
	relabelPass(t, fx)
	relabelPass(t, fx)
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	var dirty bool
	if err := fx.st.db.QueryRow(`SELECT copies_dirty FROM apps WHERE account_id=? AND app='shop'`, OpsAccountID).Scan(&dirty); err != nil || !dirty {
		t.Fatalf("count edit was not durably marked: %v %v", dirty, err)
	}
	fx.srv.replicaPlacements.Delete("pi")
	relabelPass(t, fx)
	for _, host := range []string{"a.example.com", "b.example.com"} {
		rec := shopRec(t, fx, host)
		if rec.ReplicaAssignment.Desired != 1 || len(rec.ReplicaAssignment.Retiring) != 1 {
			t.Fatalf("dirty count did not converge: %+v", rec.ReplicaAssignment)
		}
	}
	if err := fx.st.db.QueryRow(`SELECT copies_dirty FROM apps WHERE account_id=? AND app='shop'`, OpsAccountID).Scan(&dirty); err != nil || dirty {
		t.Fatalf("successful pass did not clear dirty: %v %v", dirty, err)
	}
}
