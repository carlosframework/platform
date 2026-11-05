package host

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func sidecarHARecords(t *testing.T, st release.Store, reg *registry.Registry, data string, cfg provision.ReconcileConfig) provision.InventorySnapshot {
	t.Helper()
	ctx := t.Context()
	raw := []byte(`{"id":2,"sqid":"bac","name":"Shop","created_at":"2026-10-26T09:00:00Z"}`)
	if _, err := st.Put(ctx, "accounts/bac/account.json", raw, ""); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"shop", "legacy"} {
		if err := provision.PutSidecarManifest(ctx, st, "bac", app, provision.SidecarManifest{Schema: 1, App: app, Args: []string{"work"}}); err != nil {
			t.Fatal(err)
		}
		rec := provision.SidecarRecord{HA: app == "shop", Schema: 1, Name: "bot", Host: provision.SidecarHost("bot", app, "bac"), Account: "bac", App: app, Channel: "stable", CreatedAt: time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)}
		if err := provision.CreateSidecarRecord(ctx, st, rec); err != nil {
			t.Fatal(err)
		}
	}
	inv := &provision.DepartureInventory{}
	now := time.Now().Add(time.Second)
	cfg.Departures = inv.Begin("fresh", now, now, true)
	cfg.DataDir = data
	if err := provision.Reconcile(ctx, st, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if err := provision.ReconcileSidecars(ctx, st, reg, cfg); err != nil {
		t.Fatal(err)
	}
	return inv.Snapshot()
}

func TestSidecarNeverAdvertisedOrDialled(t *testing.T) {
	st, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	sidecarHARecords(t, st, reg, t.TempDir(), provision.ReconcileConfig{})
	rt, err := reg.Get("bot.shop.bac.sidecar.internal")
	if err != nil || rt == nil || !rt.HA || !rt.IsSidecar() || rt.Socket != "" || rt.Addr != "" {
		t.Fatalf("route %+v %v", rt, err)
	}
	ident := edgesFile{Box: "self", ServedPools: edgesFileServedPools(provision.ReconcileConfig{})}
	var last []byte
	if err = edgesFilePass(t.Context(), st, reg, ident, "203.0.113.1", &last); err != nil {
		t.Fatal(err)
	}
	raw, _, err := st.Get(t.Context(), edgesFileKey("self"))
	if err != nil {
		t.Fatal(err)
	}
	var file edgesFile
	if err = json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Hosts) != 0 {
		t.Fatalf("public hosts %+v", file.Hosts)
	}
	if _, ok, err := edge.FoldedHome(map[string][]byte{edgesFileKey("self"): raw}, "peer", rt.Host); err != nil || ok {
		t.Fatalf("dial target %v %v", ok, err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Reload(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://"+rt.Host+"/", nil)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound || e.Allowed(rt.Host) {
		t.Fatalf("sidecar ingress %d", w.Code)
	}
}

func TestSidecarDutyPoolProjection(t *testing.T) {
	for _, inbound := range []string{"", provision.InboundNone} {
		for _, pools := range [][]string{nil, {""}, {"hapair"}, {"", "hapair"}} {
			cfg := provision.ReconcileConfig{Pools: pools, Inbound: inbound}
			ident := edgesFile{Box: "self", ServedPools: edgesFileServedPools(cfg)}
			_, ident.AcceptsInbound = cfg.SharedInstanceEligibility()
			st, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
			var last []byte
			if err := edgesFilePass(t.Context(), st, reg, ident, "", &last); err != nil {
				t.Fatal(err)
			}
			raw, _, _ := st.Get(t.Context(), edgesFileKey("self"))
			var view edgesfile.PlacementView
			if err := json.Unmarshal(raw, &view); err != nil {
				t.Fatal(err)
			}
			got, known := view.ServedPools.Pools()
			if !known {
				t.Fatalf("pool evidence unknown: %s", raw)
			}
			want := pools
			if len(want) == 0 {
				want = []string{""}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("pools %v want %v", got, want)
			}
			for _, pool := range []string{"", "hapair", "other"} {
				for _, placement := range []string{provision.PlacementAny, provision.PlacementNoInbound, ""} {
					h := provision.DepartureHost{Kind: provision.SidecarKind, HA: true, Lifetime: "life", Pool: pool, SidecarPlacement: placement}
					want := slices.Contains(got, pool) && (placement == provision.PlacementAny || placement == provision.PlacementNoInbound && inbound == provision.InboundNone)
					if CanAdopt(h, LocalPolicy{Pools: pools, Inbound: inbound}) != want {
						t.Fatalf("adopt policy %+v %v", h, cfg)
					}
				}
			}
		}
	}
}

func TestSidecarHADutyLifecycle(t *testing.T) {
	t.Cleanup(lease.ProcessStateForTest())
	fx := locktest.NewLockFixture(t)
	a, _, _ := departureArmFixture(t)
	st, openErr := a.OpenStore(t.Context())
	if openErr != nil {
		t.Fatal(openErr)
	}
	a.Self.Scope.DataBucket = fx.Bucket
	a.ProofStore = nil
	b := a.Backend
	b.Cfg.Bucket = fx.Bucket
	b.Registry = a.Registry
	b.DataDir = filepath.Join(t.TempDir(), "data")
	b.RunDirOverride = filepath.Join(t.TempDir(), "run")
	b.Control = instancectl.NewClient("/unused/control.sock")
	b.Lifetimes = &provision.LifetimeIndex{}
	b.Cfg.Record = haRecordFacts(func(context.Context) (release.Store, error) { return st, nil }, nil)
	inv := sidecarHARecords(t, st, a.Registry, b.DataDir, provision.ReconcileConfig{Lifetimes: b.Lifetimes})
	if !inv.Complete || len(inv.Records) != 2 {
		t.Fatalf("inventory %+v", inv)
	}
	rt, err := a.Registry.Get("bot.shop.bac.sidecar.internal")
	if err != nil || rt == nil {
		t.Fatal(rt, err)
	}
	lifeEntry, found := b.Lifetimes.Lookup(rt.Host)
	if !found || !lifeEntry.HA {
		t.Fatal(lifeEntry, found)
	}
	// An index miss takes the production sidecar record reader, including manifest policy.
	facts, err := b.Cfg.Record(t.Context(), *rt)
	if err != nil || facts.ID != lifeEntry.ID || !facts.HA || facts.SidecarPlacement != provision.PlacementAny {
		t.Fatal(facts, err)
	}
	files, err := lease.NewFilesStore(t.Context(), fx.Bucket, "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	b.FilesStore = files
	a.Service = activator.New(b.Cfg, b, a.Registry)
	a.Service.DutyStore = a.Registry
	lease.SetSelf(hafresh.Self{Ref: a.Self.Ref, IID: a.Self.InstanceID, Account: a.Self.Account, Region: a.Self.Scope.CloudRegion})
	if err = lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	prefix := activator.HibernatePrefix(b.Cfg.Prefix, rt.Host)
	pub, err := hostfiles.Open(t.Context(), files, prefix+"/files/0/")
	if err != nil {
		t.Fatal(err)
	}
	if err = hostfiles.StageWake(t.Context(), pub, hostfiles.WakeState{V: 1, Host: rt.Host, NextDue: 9999999999}); err != nil {
		t.Fatal(err)
	}
	if _, err = pub.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	marker, _ := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: "dead", IID: "i-1123456789abcdef0", Lifetime: lifeEntry.ID})
	fx.PutLock(prefix, marker)
	c, consumer, err := armHADepartures(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if err = consumer.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	obs, err := c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Enqueue(t.Context(), obs); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	inv.WalkStartedAt = now.Add(time.Second)
	inv.SourceReadStartedAt = inv.WalkStartedAt
	c.cfg.Now = func() time.Time { return now }
	c.cfg.Inventory = func() provision.InventorySnapshot { return inv }
	c.cfg.ValidateSuccessor = func(_ context.Context, ref, iid string) (bool, error) {
		return ref == a.Self.Ref && iid == a.Self.InstanceID, nil
	}
	for i := 0; i < 3; i++ {
		if _, err = c.ScanPass(t.Context()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(31 * time.Second)
	}
	duty, ok, err := a.Registry.HADuty(rt.Host, lifeEntry.ID)
	if err != nil || !ok || duty.Basis != "adopted" {
		t.Fatal(duty, ok, err)
	}
	got, _ := a.Registry.Get(rt.Host)
	if got.NextDue != 9999999999 {
		t.Fatal("due state not imported", got)
	}
	v, err := lease.ReadLock(t.Context(), fx.Bucket, prefix, "eu-west-1")
	if err != nil || v.Lock.Release == nil || v.Lock.Release.Box != a.Self.Ref || v.Lock.Release.Clean {
		t.Fatal(v, err)
	}
	d, err := a.Registry.Departure(t.Context(), departureID(c.cfg.DeploymentBucket, obs.Box))
	if err != nil || d.Phase == "complete" {
		t.Fatal("legacy sidecar must keep its own departure unresolved", d, err)
	}
}
