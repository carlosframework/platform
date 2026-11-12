package ops

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The families HibernatingHosts selects, and the drill-side identity rule
// that binds each to its own record (final fix wave, item 1): the bracket
// identifies a host by its family's record, with none of the member-facing
// class refusals dbreads.CaptureIdentity keeps for db reads.

const fxSidecarSqid = "k3x9"

var fxCreated = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

// putSidecar writes the sidecar record name in fxAccount/fxApp, for host,
// in fxRegion unless mutate says otherwise.
func (fx *drillFx) putSidecar(name, host string, created time.Time, mutate func(*provision.SidecarRecord)) {
	fx.t.Helper()
	rec := provision.SidecarRecord{Schema: 1, Name: name, Host: host, App: fxApp, Account: fxAccount,
		Region: fxRegion, CreatedAt: created}
	if mutate != nil {
		mutate(&rec)
	}
	body, err := json.Marshal(rec)
	if err != nil {
		fx.t.Fatal(err)
	}
	key := provision.SidecarRecordKey(fxAccount, fxApp, name)
	if err := fx.store.Delete(context.Background(), key); err != nil {
		fx.t.Fatal(err)
	}
	if _, err := fx.store.Put(context.Background(), key, body, ""); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *drillFx) deleteSidecar(name string) {
	fx.t.Helper()
	if err := fx.store.Delete(context.Background(), provision.SidecarRecordKey(fxAccount, fxApp, name)); err != nil {
		fx.t.Fatal(err)
	}
}

// idFor is the identity a record with these fields binds a verdict to.
func idFor(t *testing.T, host, region string, created time.Time) dbverify.Identity {
	t.Helper()
	inc, err := provision.Incarnation(fxAccount, fxApp, host, created)
	if err != nil {
		t.Fatal(err)
	}
	return dbverify.Identity{Account: fxAccount, App: fxApp, Host: host, Region: region, Incarnation: inc}
}

// addRoute puts rt in the run fixture's registry.
func (fx *runFx) addRoute(rt registry.Route) {
	fx.t.Helper()
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		fx.t.Fatal(err)
	}
	defer reg.Close()
	if rt.DBPath == "" {
		rt.DBPath = filepath.Join(fx.dataDir, rt.Host+".db")
	}
	if rt.Account == "" {
		rt.Account = fxAccount
	}
	if rt.App == "" {
		rt.App = fxApp
	}
	if err := reg.Upsert(rt); err != nil {
		fx.t.Fatal(err)
	}
}

// TestDrillsEveryFamilyEndToEnd: a hibernating sidecar (its record under
// sidecars/), a resident rootfs instance (Hibernate=false), a pooled
// instance and, on a fleet box, a fleet-placed instance are each drilled
// through the whole run and pass, bound to their own record's identity.
// Before this rule the bracket refused all four (Astra P1, Fable P1).
func TestDrillsEveryFamilyEndToEnd(t *testing.T) {
	sidecarHost := provision.SidecarHost("worker", fxApp, fxSidecarSqid)
	const (
		resident = "resident.example.com"
		pooled   = "pooled.example.com"
		plain    = "plain.example.com"
	)
	t.Run("regional box", func(t *testing.T) {
		fx := newRunFx(t, plain)
		fx.writeSelf(fxSelf, false)
		no := false
		fx.putRecord(fxAccount, resident, fxCreated, func(r *provision.Record) { r.Hibernate = &no })
		fx.putRecord(fxAccount, pooled, fxCreated, func(r *provision.Record) { r.Pool = "shared" })
		fx.putSidecar("worker", sidecarHost, fxCreated, nil)
		fx.addRoute(registry.Route{Host: resident, Kind: "instance", Runtime: registry.RuntimeRootfsV1})
		fx.addRoute(registry.Route{Host: pooled, Kind: "instance", Hibernate: true, Pool: "shared"})
		fx.addRoute(registry.Route{Host: sidecarHost, Kind: provision.SidecarKind, Slug: "worker", Hibernate: true})

		var drilled []string
		fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
			drilled = append(drilled, filepath.Base(prefix))
			return 1, nil
		})
		if code := fx.runner().run(context.Background()); code != 0 {
			t.Fatalf("exited %d: %s", code, fx.logs)
		}
		rec := fx.published(fxSelf)
		want := []string{plain, pooled, resident, sidecarHost}
		slices.Sort(want)
		slices.Sort(drilled)
		if !slices.Equal(drilled, want) || !slices.Equal(sortedHosts(rec), want) {
			t.Fatalf("drilled %v, published %v; want %v", drilled, sortedHosts(rec), want)
		}
		for _, h := range want {
			v := rec.Hosts[h]
			if !v.OK() || v.Identity != idFor(t, h, fxRegion, fxCreated) {
				t.Errorf("%s: %+v, want passed, bound to %+v", h, v, idFor(t, h, fxRegion, fxCreated))
			}
		}
	})
	t.Run("fleet box", func(t *testing.T) {
		const placement = "fleet/acme"
		fx := newRunFx(t)
		fx.writeSelf(fxSelf, false)
		fx.putRecord(fxAccount, plain, fxCreated, func(r *provision.Record) { r.Region = placement })
		fx.putSidecar("worker", sidecarHost, fxCreated, func(r *provision.SidecarRecord) { r.Region = placement })
		fx.addRoute(registry.Route{Host: plain, Kind: "instance", Hibernate: true, Region: placement})
		fx.addRoute(registry.Route{Host: sidecarHost, Kind: provision.SidecarKind, Slug: "worker", Hibernate: true, Region: placement})
		r := fx.runner()
		r.Region = placement // a fleet box's CARLOS_REGION is its placement
		if code := r.run(context.Background()); code != 0 {
			t.Fatalf("exited %d: %s", code, fx.logs)
		}
		rec := fx.published(fxSelf)
		for _, h := range []string{plain, sidecarHost} {
			if v := rec.Hosts[h]; !v.OK() || v.Identity != idFor(t, h, placement, fxCreated) {
				t.Errorf("%s: %+v, want passed, bound to the fleet placement", h, v)
			}
		}
	})
}

// A route whose record exists in no family, or whose record places the
// instance outside this box's region, is no_record when the bracket opens:
// nothing is planned, the streak holds, and coverage leaves it out. None
// of the member-facing class refusals turns a host away any more.
func TestDrillNoRecordIsTheOnlyStandingRefusal(t *testing.T) {
	sidecarHost := provision.SidecarHost("worker", fxApp, fxSidecarSqid)
	orphanSidecar := provision.SidecarHost("gone", fxApp, fxSidecarSqid)
	otherHost := provision.SidecarHost("named", fxApp, fxSidecarSqid)
	fx := newDrillFx(t, "elsewhere.example.com", "static.example.com", "addr.example.com")
	fx.putRecord(fxAccount, "elsewhere.example.com", fxCreated, func(r *provision.Record) { r.Region = "ie" })
	// Classes the db door refuses, which the drill does not.
	fx.putRecord(fxAccount, "static.example.com", fxCreated, func(r *provision.Record) { r.Kind = "static" })
	fx.putRecord(fxAccount, "addr.example.com", fxCreated, func(r *provision.Record) { r.Addr = "10.0.0.1:8080" })
	fx.putSidecar("worker", sidecarHost, fxCreated, func(r *provision.SidecarRecord) { r.Region = "ie" })
	fx.putSidecar("named", "someone-else.sidecar.internal", fxCreated, nil)
	planned := map[string]bool{}
	fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
		planned[filepath.Base(prefix)] = true
		return 1, nil
	})
	routes := fx.routes("elsewhere.example.com", "static.example.com", "addr.example.com", "nothing.example.com")
	for _, h := range []string{sidecarHost, orphanSidecar, otherHost} {
		routes = append(routes, HibernatingRoute{Host: h, Account: fxAccount, App: fxApp, Sidecar: true})
	}
	got := fx.run(context.Background(), fx.drill(), routes, nil)
	for _, h := range []string{"elsewhere.example.com", "nothing.example.com", sidecarHost, orphanSidecar, otherHost} {
		if v := got[h]; !v.Unverified() || v.Reason != dbverify.ReasonNoRecord || planned[h] {
			t.Errorf("%s: %+v (restored %v), want no_record and no restore", h, v, planned[h])
		}
	}
	for _, h := range []string{"static.example.com", "addr.example.com"} {
		if v := got[h]; !v.OK() {
			t.Errorf("%s: %+v, want passed: the drill keeps no class refusal", h, v)
		}
	}
}

// A sidecar whose record changes between the bracket's open and close is
// record_changed, as an instance's is: deleted, or recreated (a new
// incarnation). record_changed is only ever that difference.
func TestDrillSidecarBracket(t *testing.T) {
	host := provision.SidecarHost("worker", fxApp, fxSidecarSqid)
	for name, change := range map[string]func(fx *drillFx){
		"deleted":   func(fx *drillFx) { fx.deleteSidecar("worker") },
		"recreated": func(fx *drillFx) { fx.putSidecar("worker", host, fxCreated.Add(time.Hour), nil) },
		"placed elsewhere": func(fx *drillFx) {
			fx.putSidecar("worker", host, fxCreated, func(r *provision.SidecarRecord) { r.Region = "ie" })
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newDrillFx(t)
			fx.putSidecar("worker", host, fxCreated, nil)
			fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
				change(fx)
				return 1, nil
			})
			rt := []HibernatingRoute{{Host: host, Account: fxAccount, App: fxApp, Sidecar: true}}
			v := fx.run(context.Background(), fx.drill(), rt, nil)[host]
			if !v.Unverified() || v.Reason != ReasonRecordChanged || v.Identity != idFor(t, host, fxRegion, fxCreated) {
				t.Fatalf("verdict %+v, want record_changed bound to the opened identity", v)
			}
		})
	}
}

// The drill's capture never consults dbreads' class rail, which still
// refuses the same records for db reads: the two rules stay apart.
func TestDrillIdentityLeavesTheDbReadRuleAlone(t *testing.T) {
	fx := newDrillFx(t)
	no := false
	fx.putRecord(fxAccount, "resident.example.com", fxCreated, func(r *provision.Record) { r.Hibernate = &no })
	_, _, code, err := dbreads.CaptureIdentity(context.Background(), fx.store, fxRegion, fxAccount, fxApp, "resident.example.com")
	if err != nil || code != dbreads.CodeRecordChanged {
		t.Fatalf("dbreads.CaptureIdentity = %q, %v; the db read rule must still refuse a resident", code, err)
	}
	id, code, _, err := captureDrillIdentity(context.Background(), fx.store, fxRegion,
		HibernatingRoute{Host: "resident.example.com", Account: fxAccount, App: fxApp})
	if err != nil || code != "" || dbverify.Identity(id.Identity) != idFor(t, "resident.example.com", fxRegion, fxCreated) {
		t.Fatalf("captureDrillIdentity = %+v, %q, %v", id, code, err)
	}
}

// On a group box the assignment covers HA rows only. A non-HA row on the
// box is this box's alone, so it is drilled here as on a fixed box, never
// no_assignment, with or without a usable assignment (Fable P2-2).
func TestVerifyHibernatingGroupDrillsLocalNonHA(t *testing.T) {
	for name, write := range map[string]func(fx *runFx){
		"usable assignment": func(fx *runFx) {
			fx.writeAssignment(fx.clock.Now(), map[string]string{"ha.example.com": "box-b"})
		},
		"missing assignment": func(*runFx) {},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newRunFx(t, "ha.example.com")
			fx.putRecord(fxAccount, "local.example.com", fxCreated, nil)
			fx.addRoute(registry.Route{Host: "local.example.com", Kind: "instance", Hibernate: true})
			fx.writeSelf(fxSelf, true)
			write(fx)
			var drilled []string
			fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
				drilled = append(drilled, filepath.Base(prefix))
				return 1, nil
			})
			if code := fx.runner().run(context.Background()); code != 0 {
				t.Fatalf("exited %d: %s", code, fx.logs)
			}
			if !slices.Equal(drilled, []string{"local.example.com"}) {
				t.Fatalf("drilled %v, want the local non-HA host alone", drilled)
			}
			rec := fx.published(fxSelf)
			if v := rec.Hosts["local.example.com"]; !v.OK() {
				t.Fatalf("local non-HA host: %+v", v)
			}
		})
	}
}
