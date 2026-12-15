package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func replicaPlacementWorld(t *testing.T) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token := copiesWorld(t)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("copies: %d %s", code, out)
	}
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	return fx, token, reg
}

func wantReplicaBoxes(t *testing.T, fx *consoleFixture, host string, boxes, retiring []string) *provision.Record {
	t.Helper()
	rec := shopRec(t, fx, host)
	a := rec.ReplicaAssignment
	if a == nil || a.Desired != 2 || !slices.Equal(a.Boxes, boxes) || !slices.Equal(a.Retiring, retiring) {
		t.Fatalf("%s: assignment %+v; want %v retiring %v", host, a, boxes, retiring)
	}
	return rec
}

func TestReplicaPlacementStableAndDistinct(t *testing.T) {
	fx, _, reg := replicaPlacementWorld(t)
	registerFleetBox(t, reg, "pi", "pi-3")
	copiesBeat(t, fx, "pi-3", release.StatelessReplicasFloor, time.Now())
	relabelPass(t, fx)
	a := wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1", "pi-3"}, nil)
	b := wantReplicaBoxes(t, fx, "b.example.com", []string{"pi-1", "pi-2"}, nil)
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(v.Load, map[string]int{"pi-1": 2, "pi-2": 1, "pi-3": 1}) {
		t.Fatalf("load counts labels instead of copies: %v", v.Load)
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	slices.Reverse(v.Boxes)
	slices.Reverse(v.Records)
	unlock := fx.srv.lockFleet("pi")
	err = fx.srv.reconcileReplicaFleet(context.Background(), "pi", v, time.Now())
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if cs.recordPuts() != 0 {
		t.Fatal("stable assignment rewritten")
	}
	if got := shopRec(t, fx, "a.example.com"); !reflect.DeepEqual(got.ReplicaAssignment, a.ReplicaAssignment) {
		t.Fatal("a rebalanced")
	}
	if got := shopRec(t, fx, "b.example.com"); !reflect.DeepEqual(got.ReplicaAssignment, b.ReplicaAssignment) {
		t.Fatal("b rebalanced")
	}
}

func TestReplicaPlacementLostAndReturning(t *testing.T) {
	for _, spare := range []bool{false, true} {
		t.Run(map[bool]string{false: "shortfall", true: "spare"}[spare], func(t *testing.T) {
			fx, _, reg := replicaPlacementWorld(t)
			relabelPass(t, fx)
			if spare {
				registerFleetBox(t, reg, "pi", "pi-3")
				copiesBeat(t, fx, "pi-3", release.StatelessReplicasFloor, time.Now())
			}
			copiesBeat(t, fx, "pi-2", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
			relabelPass(t, fx)
			boxes := []string{"pi-1"}
			if spare {
				boxes = append(boxes, "pi-3")
			}
			for _, h := range []string{"a.example.com", "b.example.com"} {
				wantReplicaBoxes(t, fx, h, boxes, []string{"pi-2"})
			}
			copiesBeat(t, fx, "pi-2", release.StatelessReplicasFloor, time.Now())
			relabelPass(t, fx)
			// A heartbeat is not termination proof; the coordinator's ACK is slice 3b.
			for _, h := range []string{"a.example.com", "b.example.com"} {
				rec := wantReplicaBoxes(t, fx, h, boxes, []string{"pi-2"})
				m, err := release.AuthorizedManifest(context.Background(), fx.rel, fx.pub, fx.sqid, "shop", map[string]string{"edge": "v1", "stable": "v2"}[rec.Channel])
				if err != nil {
					t.Fatal(err)
				}
				ctx, err := provision.WithReplicaAssignmentManifest(context.Background(), *rec, m)
				if err != nil {
					t.Fatal(err)
				}
				inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
				_, err = provision.RecordReplicaRetired(ctx, fx.rel, replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}, rec.ReplicaAssignment.Revision, "pi-2")
				if err != nil {
					t.Fatal(err)
				}
			}
			relabelPass(t, fx)
			if !spare {
				boxes = []string{"pi-1", "pi-2"}
			}
			for _, h := range []string{"a.example.com", "b.example.com"} {
				wantReplicaBoxes(t, fx, h, boxes, nil)
			}
		})
	}
}

func TestReplicaDetachPreservesDesiredShortfall(t *testing.T) {
	fx, token, _ := replicaPlacementWorld(t)
	relabelPass(t, fx)
	code, _, out := rawAccept(t, http.MethodPost, fleetsURL(fx, fx.sqid)+"/pi/boxes/pi-2/detach", token, `{"terminated":true}`)
	if code != 200 || !strings.Contains(out, "detaching pi-2 leaves 1 of 2 copies available. the requested count stays 2") {
		t.Fatalf("detach: %d %s", code, out)
	}
	relabelPass(t, fx)
	rec := wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1"}, []string{"pi-2"})
	desired, available, duplicateBoxes := rec.ReplicaAssignment.Desired, len(rec.ReplicaAssignment.Boxes), 0
	seen := map[string]bool{}
	for _, box := range rec.ReplicaAssignment.Boxes {
		if seen[box] {
			duplicateBoxes++
		}
		seen[box] = true
	}
	// TestReplicaDetachPreservesDesiredShortfall
	if desired != 2 || available != 1 || duplicateBoxes != 0 {
		t.Fatal("detach clamped or duplicated copies")
	}
	cfg, err := fx.srv.copiesDefault(context.Background(), fx.sqid, "shop")
	if err != nil || appconfig.CopiesOf(&cfg.manifest) != 2 {
		t.Fatal("config clamped", err)
	}
	if code, _ := copiesPut(t, fx, token, `{"copies":2}`); code < 400 {
		t.Fatal("new count accepted with one eligible box")
	}
}

type replicaFailRead struct {
	*countStore
	get, list string
}

func (s *replicaFailRead) Get(ctx context.Context, k string) ([]byte, string, error) {
	if k == s.get {
		return nil, "", errors.New("injected read failure")
	}
	return s.countStore.Get(ctx, k)
}
func (s *replicaFailRead) ListETags(ctx context.Context, k string) ([]release.KeyETag, error) {
	if k == s.list {
		return nil, errors.New("injected page failure")
	}
	return s.countStore.ListETags(ctx, k)
}

func TestReplicaIncompleteViewWritesNothing(t *testing.T) {
	for _, kind := range []string{"page", "record", "floor", "sidecar"} {
		t.Run(kind, func(t *testing.T) {
			fx, _, _ := replicaPlacementWorld(t)
			fx.srv.fleetInventories.Delete("pi")
			cs := newCountStore(fx.rel)
			fail := &replicaFailRead{countStore: cs}
			fx.srv.cfg.Releases = fail
			switch kind {
			case "page":
				fail.list = provision.RecordsPrefix(fx.sqid, "shop")
			case "record":
				fail.get = provision.RecordKey(fx.sqid, "shop", "a.example.com")
			case "floor":
				copiesBeat(t, fx, "pi-2", "unknown", time.Now())
			case "sidecar":
				raw, _ := json.Marshal(provision.SidecarRecord{Schema: 1, Account: fx.sqid, App: "shop", Name: "worker", Region: "fleet/pi", Channel: "edge"})
				if _, err := fx.rel.Put(context.Background(), provision.SidecarsPrefix(fx.sqid, "shop")+"worker.json", raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			relabelPass(t, fx)
			if cs.recordPuts() != 0 {
				t.Fatalf("%s: wrote %d records", kind, cs.recordPuts())
			}
		})
	}
}

func TestReplicaPlacementRuntimeFloorAndEligibility(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	rec := *shopRec(t, fx, "a.example.com")
	m, err := release.AuthorizedManifest(context.Background(), fx.rel, fx.pub, fx.sqid, "shop", "v1")
	if err != nil {
		t.Fatal(err)
	}
	v := fleetView{Complete: true, DeploymentCurrent: true, Load: map[string]int{}, ReplicaManifests: map[string]*release.Manifest{replicaRecordKey(rec): m}, Boxes: []fleetBoxView{{Label: "pi-1", Fresh: true, AtLabelFloor: true, AtReplicaFloor: true, Release: release.StatelessReplicasFloor}, {Label: "pi-2", Fresh: true, AtLabelFloor: true, AtReplicaFloor: true, Release: release.StatelessReplicasFloor}}}
	for _, test := range []string{"stale", "draining", "label", "replicas", "capacity"} {
		t.Run(test, func(t *testing.T) {
			testView := v
			testView.Boxes = slices.Clone(v.Boxes)
			switch test {
			case "stale":
				testView.Boxes[1].Fresh = false
			case "draining":
				testView.Boxes[1].Draining = true
			case "label":
				testView.Boxes[1].AtLabelFloor = false
			case "replicas":
				testView.Boxes[1].AtReplicaFloor = false
			case "capacity":
				testView.Boxes[1].TotalMiB = 128
			}
			next, err := fx.srv.replicaNext(rec, testView, 2)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(next.Boxes, []string{"pi-1"}) {
				t.Fatalf("ineligible box selected: %+v", next)
			}
		})
	}
	root := rec
	root.Runtime = provision.RuntimeRootfsV1
	rm := *m
	rm.Kind = release.KindRootfs
	rv := v
	rv.ReplicaManifests = map[string]*release.Manifest{replicaRecordKey(root): &rm}
	rv.Boxes = slices.Clone(v.Boxes)
	for i := range rv.Boxes {
		rv.Boxes[i].AtRootfsFloor = true
		rv.Boxes[i].RootfsReady = true
	}
	rv.Boxes[1].RootfsReady = false
	if next, err := fx.srv.replicaNext(root, rv, 2); err != nil || !slices.Equal(next.Boxes, []string{"pi-1"}) {
		t.Fatalf("rootfs readiness ignored: %+v %v", next, err)
	}
	rv.Boxes[1].RootfsReady = true
	rv.Boxes[1].AtRootfsFloor = false
	if next, err := fx.srv.replicaNext(root, rv, 2); err != nil || !slices.Equal(next.Boxes, []string{"pi-1"}) {
		t.Fatalf("rootfs floor ignored: %+v %v", next, err)
	}
	v.Boxes = v.Boxes[:1]
	v.Boxes[0].Release = release.StatelessRuntimeFloor
	v.Boxes[0].AtReplicaFloor = false
	fx.srv.consoleBuild = release.StatelessRuntimeFloor
	next, err := fx.srv.replicaNext(rec, v, 1)
	if err != nil || !slices.Equal(next.Boxes, []string{"pi-1"}) {
		t.Fatalf("runtime-floor one-copy app stopped: %+v %v", next, err)
	}
	if _, err := fx.srv.replicaNext(rec, v, 2); err == nil {
		t.Fatal("two copies accepted below replica floor")
	}
	if !movable(rec, m) || movable(rec) || movable(rec, &release.Manifest{Schema: 1, App: rec.App, Version: "v1", Kind: "binary"}) {
		t.Fatal("unverified/stateful binary admitted or verified binary refused")
	}
	for _, mut := range []func(*provision.Record){func(r *provision.Record) { r.HA = true }, func(r *provision.Record) { r.Addr = "127.0.0.1:9000" }, func(r *provision.Record) { r.Unit = "external.service" }} {
		r := rec
		mut(&r)
		if movable(r, m) {
			t.Fatal("unmanaged binary admitted")
		}
	}
}

func TestReplicaPlacementLegacyReadBudget(t *testing.T) {
	for _, single := range []bool{false, true} {
		t.Run(map[bool]string{false: "two-box", true: "single-box"}[single], func(t *testing.T) {
			boxes := []string{"pi-1", "pi-2"}
			if single {
				boxes = boxes[:1]
			}
			fx, _, _ := fleetBoxWorld(t, "replica-inert", boxes...)
			putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
			cs := newCountStore(fx.rel)
			fx.srv.cfg.Releases = cs
			for pass := 0; pass < 2; pass++ {
				cs.reset()
				relabelPass(t, fx)
				wantGets := map[string]int{}
				wantLists := map[string]int{}
				if !single {
					wantLists = map[string]int{"fleets/pi/status/boxes/": 1, "status/boxes/": 1, provision.RecordsPrefix(fx.sqid, "shop"): 1, provision.SidecarsPrefix(fx.sqid, "shop"): 1}
					wantGets = map[string]int{"fleets/pi/status/boxes/pi-1.json": 1, "fleets/pi/status/boxes/pi-2.json": 1}
					if pass == 0 {
						wantGets[provision.RecordKey(fx.sqid, "shop", "a.example.com")] = 1
					}
				}
				if !reflect.DeepEqual(cs.gets, wantGets) || !reflect.DeepEqual(cs.lists, wantLists) || len(cs.puts) != 0 {
					t.Fatalf("pass %d: gets %v lists %v puts %v; expected gets %v lists %v", pass, cs.gets, cs.lists, cs.puts, wantGets, wantLists)
				}
			}
		})
	}
}

type replicaWriteFailure struct {
	*countStore
	fail string
}

func (s *replicaWriteFailure) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if key == s.fail {
		return "", errors.New("injected write failure")
	}
	return s.countStore.Put(ctx, key, body, etag)
}

func TestReplicaPlacementRetriesAndSerializes(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	cs := newCountStore(fx.rel)
	failed := &replicaWriteFailure{countStore: cs, fail: provision.RecordKey(fx.sqid, "shop", "b.example.com")}
	fx.srv.cfg.Releases = failed
	relabelPass(t, fx)
	wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1", "pi-2"}, nil)
	if shopRec(t, fx, "b.example.com").ReplicaAssignment != nil {
		t.Fatal("injected failure did not fail")
	}
	failed.fail = ""
	cs.reset()
	relabelPass(t, fx)
	wantReplicaBoxes(t, fx, "b.example.com", []string{"pi-1", "pi-2"}, nil)
	if cs.recordPuts() != 1 {
		t.Fatalf("retry rewrote converged records: %v", cs.puts)
	}
	unlock := fx.srv.lockApp(fx.sqid, "shop")
	done := make(chan error, 1)
	go func() { done <- fx.srv.fleetRelabelPass(context.Background(), time.Now()) }()
	select {
	case err := <-done:
		unlock()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		unlock()
		t.Fatal("fleet pass blocked behind app publication")
	}
}

func TestReplicaPlacementReadAccounting(t *testing.T) {
	fx, token, _ := replicaPlacementWorld(t)
	fx.srv.fleetInventories.Delete("pi")
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	for pass := 0; pass < 4; pass++ {
		if pass == 3 {
			if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
				t.Fatalf("%d %s", code, out)
			}
		}
		cs.reset()
		relabelPass(t, fx)
		wantGets := map[string]int{
			appconfig.Key(fx.sqid, "shop"):                    1,
			"control/app-policy/" + fx.sqid + "/shop.json":    1,
			release.ChannelKey(fx.sqid, "shop", "edge"):       1,
			release.ChannelKey(fx.sqid, "shop", "stable"):     1,
			release.ManifestKey(fx.sqid, "shop", "v1"):        1,
			release.ManifestKey(fx.sqid, "shop", "v2"):        1,
			release.PromotionRecordKey(fx.sqid, "shop", "v1"): 1,
			release.PromotionRecordKey(fx.sqid, "shop", "v2"): 1,
			"fleets/pi/status/boxes/pi-1.json":                1,
			"fleets/pi/status/boxes/pi-2.json":                1,
		}
		if pass == 2 {
			wantGets = map[string]int{"fleets/pi/status/boxes/pi-1.json": 1, "fleets/pi/status/boxes/pi-2.json": 1}
		}
		wantLists := map[string]int{"status/boxes/": 1, "fleets/pi/status/boxes/": 1, provision.RecordsPrefix(fx.sqid, "shop"): 1, provision.SidecarsPrefix(fx.sqid, "shop"): 1}
		wantPuts := map[string]int{}
		for _, host := range []string{"a.example.com", "b.example.com"} {
			key := provision.RecordKey(fx.sqid, "shop", host)
			if pass == 0 {
				wantGets[key] = 2
			} else if pass == 1 || pass == 3 {
				wantGets[key] = 1
			}
			if pass == 0 || pass == 3 {
				wantPuts[key] = 1
			}
		}
		if pass == 0 || pass == 3 {
			wantGets["control/serial"] = 1
			wantPuts["control/serial"] = 1
		}
		if !reflect.DeepEqual(cs.gets, wantGets) || !reflect.DeepEqual(cs.lists, wantLists) || !reflect.DeepEqual(cs.puts, wantPuts) {
			t.Fatalf("pass %d gets=%v lists=%v puts=%v; want gets=%v lists=%v puts=%v", pass, cs.gets, cs.lists, cs.puts, wantGets, wantLists, wantPuts)
		}
	}
}

func TestReplicaPlacementDrain(t *testing.T) {
	for _, spare := range []bool{false, true} {
		t.Run(map[bool]string{false: "shortfall", true: "spare"}[spare], func(t *testing.T) {
			fx, _, reg := replicaPlacementWorld(t)
			relabelPass(t, fx)
			if spare {
				registerFleetBox(t, reg, "pi", "pi-3")
				copiesBeat(t, fx, "pi-3", release.StatelessReplicasFloor, time.Now())
			}
			stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-2", nil)
			if err != nil || len(stuck) != 0 {
				t.Fatalf("drain: %v %v", stuck, err)
			}
			boxes := []string{"pi-1"}
			if spare {
				boxes = append(boxes, "pi-3")
			}
			for _, h := range []string{"a.example.com", "b.example.com"} {
				wantReplicaBoxes(t, fx, h, boxes, []string{"pi-2"})
			}
		})
	}
}

func TestReplicaPlacementReversedInventory(t *testing.T) {
	fx, _, reg := replicaPlacementWorld(t)
	registerFleetBox(t, reg, "pi", "pi-3")
	copiesBeat(t, fx, "pi-3", release.StatelessReplicasFloor, time.Now())
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(v.Records)
	slices.Reverse(v.Boxes)
	unlock := fx.srv.lockFleet("pi")
	err = fx.srv.reconcileReplicaFleet(context.Background(), "pi", v, time.Now())
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1", "pi-3"}, nil)
	wantReplicaBoxes(t, fx, "b.example.com", []string{"pi-1", "pi-2"}, nil)
}

func TestReplicaPlacementDecreaseNeverAddsMember(t *testing.T) {
	fx, token, reg := replicaPlacementWorld(t)
	relabelPass(t, fx)
	before := wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1", "pi-2"}, nil)
	registerFleetBox(t, reg, "pi", "pi-3")
	copiesBeat(t, fx, "pi-3", release.StatelessReplicasFloor, time.Now())
	if code, body := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("decrease: %d %s", code, body)
	}
	// P15: the committed count can precede assignment convergence.
	if got := shopRec(t, fx, before.Host); !reflect.DeepEqual(got.ReplicaAssignment, before.ReplicaAssignment) {
		t.Fatal("count door changed assignment")
	}
	relabelPass(t, fx)
	for _, host := range []string{"a.example.com", "b.example.com"} {
		rec := shopRec(t, fx, host)
		a := rec.ReplicaAssignment
		if a == nil || a.Desired != 1 || !slices.Equal(a.Boxes, []string{"pi-1"}) || !slices.Equal(a.Retiring, []string{"pi-2"}) {
			t.Fatalf("decrease: %+v", a)
		}
		for _, box := range a.Boxes {
			if !before.ReplicaAssignment.Contains(box) {
				t.Fatalf("decrease added %s", box)
			}
		}
	}
}

func placementEdit(t *testing.T, fx *consoleFixture, host string, edit func(*provision.Record)) {
	t.Helper()
	key := provision.RecordKey(fx.sqid, "shop", host)
	raw, tag, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := provision.DecodeRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	edit(&rec)
	raw, err = json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fx.rel.Put(context.Background(), key, raw, tag); err != nil {
		t.Fatal(err)
	}
}

func TestReplicaSwapFreezeAndLossHalt(t *testing.T) {
	fx, token, reg := replicaPlacementWorld(t)
	relabelPass(t, fx)
	placementEdit(t, fx, "a.example.com", func(rec *provision.Record) {
		inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
		rec.ReplicaDeploy = &replicas.Deploy{ID: "swap", Incarnation: inc, Phase: "released", Swap: replicas.Swap{Order: []string{"pi-1", "pi-2"}, ActiveBox: "pi-1", Permit: 1}, Revision: 1}
	})
	before := shopRec(t, fx, "a.example.com")
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	relabelPass(t, fx)
	got := shopRec(t, fx, before.Host)
	if got.ReplicaDeploy.Swap.Halted || got.ReplicaDeploy.Swap.ActiveBox != "pi-1" || !reflect.DeepEqual(got.ReplicaAssignment, before.ReplicaAssignment) {
		t.Fatal("active swap changed membership or halted without loss")
	}
	if _, err := reg.SetFleetBoxDraining("pi", "pi-1", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	relabelPass(t, fx)
	got = shopRec(t, fx, before.Host)
	if got.ReplicaDeploy.Swap.Halted || got.ReplicaDeploy.Swap.ActiveBox != "pi-1" || !reflect.DeepEqual(got.ReplicaAssignment, before.ReplicaAssignment) {
		t.Fatal("drain interrupted active swap")
	}
	copiesBeat(t, fx, "pi-1", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
	relabelPass(t, fx)
	got = shopRec(t, fx, before.Host)
	if !got.ReplicaDeploy.Swap.Halted || got.ReplicaDeploy.Phase != "released" || got.ReplicaDeploy.Swap.ActiveBox != "pi-1" || !reflect.DeepEqual(got.ReplicaAssignment, before.ReplicaAssignment) {
		t.Fatalf("loss did not halt first: %+v", got)
	}
	relabelPass(t, fx)
	got = shopRec(t, fx, before.Host)
	if !slices.Equal(got.ReplicaAssignment.Boxes, []string{"pi-2"}) || !slices.Contains(got.ReplicaAssignment.Retiring, "pi-1") {
		t.Fatal("halted placement did not repair")
	}
}

func TestReplicaCoordinatorPlacementRetainsEligible(t *testing.T) {
	fx, token, _ := replicaPlacementWorld(t)
	relabelPass(t, fx)
	placementEdit(t, fx, "a.example.com", func(rec *provision.Record) {
		rec.Coordinator = &replicas.Coordinator{Box: "pi-2", Term: "term", ExpiresAt: time.Now().Add(time.Hour)}
	})
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	relabelPass(t, fx)
	got := shopRec(t, fx, "a.example.com")
	if !slices.Equal(got.ReplicaAssignment.Boxes, []string{"pi-2"}) {
		t.Fatal("eligible coordinator removed")
	}
}

func TestReplicaP16LegacyConversion(t *testing.T) {
	fx, token, _ := replicaPlacementWorld(t)
	relabelPass(t, fx)
	copiesUnsafeRelease(t, fx)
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
	if code, out := copiesCall(t, fx, token, copiesUnsafeDoors[0]); code != 409 || !strings.Contains(out, copiesStopping) {
		t.Fatalf("set publication: %d %s", code, out)
	}
	relabelPass(t, fx)
	for _, host := range []string{"a.example.com", "b.example.com"} {
		rec := shopRec(t, fx, host)
		if rec.ReplicaAssignment != nil || rec.FleetBox != "pi-1" {
			t.Fatalf("not legacy: %+v", rec)
		}
	}
	if code, out := copiesCall(t, fx, token, copiesUnsafeDoors[0]); code != 200 {
		t.Fatalf("legacy publication: %d %s", code, out)
	}
}

func TestReplicaCountOneNeverCreatesSet(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	rec := *shopRec(t, fx, "a.example.com")
	before, _, err := fx.rel.Get(context.Background(), replicaRecordKey(rec))
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.placeReplicaRecord(context.Background(), rec, fleetView{}, 1); err != nil {
		t.Fatal(err)
	}
	after, _, err := fx.rel.Get(context.Background(), replicaRecordKey(rec))
	if err != nil || string(before) != string(after) {
		t.Fatal("count one changed legacy record")
	}
}

func TestReplicaPlacementSkipsDemoFleet(t *testing.T) {
	fx, _, _ := replicaPlacementWorld(t)
	fx.srv.cfg.Demo.Fleet = "pi"
	relabelPass(t, fx)
	for _, host := range []string{"a.example.com", "b.example.com"} {
		if got := shopRec(t, fx, host); got.ReplicaAssignment != nil {
			t.Fatalf("demo fleet record gained assignment: %+v", got.ReplicaAssignment)
		}
	}
}
