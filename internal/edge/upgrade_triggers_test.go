package edge

// Whole-branch review R1 P2-3 (Paul, rule 2, 2026-11-21: connect the
// triggers): an open upgrade is re-checked (sweepUpgrades) whenever an
// input its re-check reads changes, not only on a registry Reload. These
// witnesses change only remote state, through the home map's own refresh
// on a production-wired map (ArmHomeMap), and never call Reload or
// sweepUpgrades after the reservation.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

const (
	trigFront  = "hub.tunnel.example"
	trigTarget = "t.example.com"
)

var trigTenancy = tenancy{ArmTunnel, fwdOther, "blog", "", "t1", ""}

// triggerScene is a hub ("annie") serving trigTarget over a tunnel, with
// trigFront's remote map (acme -> trigTarget) and a production-wired home
// map (ArmHomeMap over the deployment store) in which betty publishes
// trigFront as a front route of the target's account. keyed mints a mesh
// key first. catchAll also gives the hub *.tunnel.example -> trigTarget.
func triggerScene(t *testing.T, keyed, catchAll bool) (hub *Edge, tc *tunnelConn) {
	t.Helper()
	_, hub, _ = forwardHubAndBox(t, []registry.Route{
		{Host: trigTarget, Kind: "instance", Status: "ready", Tunnel: "t1", Account: fwdOther, App: "blog"},
	}, nil, namedHandler("box-1"))
	remotePathRow(t, hub.reg, trigFront, acrossPrefix, trigTarget, fwdOther, "hub")
	if catchAll {
		if err := hub.reg.UpsertAlias(registry.RouteAlias{Alias: "*.tunnel.example", Host: trigTarget, Account: fwdOther, App: "blog"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	hub.staticStore, hub.box = meshTestStore(t), "annie"
	if keyed {
		if err := MintMeshKey(t.Context(), hub.staticStore); err != nil {
			t.Fatal(err)
		}
	}
	trigPublish(t, hub, frontRow(fwdOther, "hub"))
	if hub.ArmHomeMap() == nil {
		t.Fatal("no home map armed")
	}
	if tc = hub.tunnels.channel("home/box-1"); tc == nil {
		t.Fatal("home/box-1 has no channel connection")
	}
	return hub, tc
}

// trigPublish writes betty's edges file naming trigFront with entry.
func trigPublish(t *testing.T, hub *Edge, entry string) {
	t.Helper()
	putJSON(t, hub.staticStore, "control/edges/betty.json",
		fmt.Sprintf(`{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{%q:%s}}`, trigFront, entry))
}

// wantReleased waits for r's stream context to end (a sweep's release
// cancels it first), bounded so a missing trigger fails rather than hangs.
func wantReleased(t *testing.T, ctx context.Context, r *upgradeReservation, what string) {
	t.Helper()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: the held upgrade was not released", what)
	}
	if by := r.firstReleaser(); by != relSweep {
		t.Fatalf("%s: released by %v, want the sweep", what, by)
	}
}

// A case 3 upgrade admitted for trigFront's prefix in the target's account
// is cancelled once a home-map refresh shows trigFront owned by another
// account: the target box's registry is unchanged and nothing reloads.
func TestUpgradeSweptByHomeMapRefresh(t *testing.T) {
	hub, tc := triggerScene(t, true, false)
	r, ctx, err := hub.reserveUpgrade(context.Background(), upgradeAdmission{Host: trigFront, Path: "/acme/cable", Tenancy: trigTenancy}, tc, 10)
	if err != nil {
		t.Fatalf("reserve for a case 3 target: %v, want admitted", err)
	}
	defer r.release(relBody) // also waits for the sweep's release to finish
	// A refresh that changes nothing keeps it.
	if err := hub.homes.Load().Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := heldFor(hub, trigFront); n != 1 || ctx.Err() != nil {
		t.Fatalf("after an unchanged refresh: %d held (ctx %v), want 1", n, ctx.Err())
	}
	trigPublish(t, hub, frontRow(fwdOwner, "other"))
	if err := hub.homes.Load().Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantReleased(t, ctx, r, "after the front was re-owned")
	if n := heldFor(hub, trigFront); n != 0 {
		t.Fatalf("after the front was re-owned: %d held, want 0", n)
	}
}

// The legacy no-key fallback serves a name another box owns here, so an
// upgrade on it through a local catch-all is kept while no mesh key is
// mirrored. Once a key is minted, the next refresh (the hosts unchanged)
// mirrors it and the upgrade is cancelled: an ordinary request would now be
// backhauled to the name's owner.
func TestUpgradeSweptByMeshKeyChange(t *testing.T) {
	hub, tc := triggerScene(t, false, true)
	trigPublish(t, hub, frontRow(fwdOwner, "other"))
	m := hub.homes.Load()
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, ctx, err := hub.reserveUpgrade(context.Background(), upgradeAdmission{Host: trigFront, Path: "/acme/cable", Tenancy: trigTenancy}, tc, 10)
	if err != nil {
		t.Fatalf("reserve under the no-key fallback: %v, want admitted", err)
	}
	defer r.release(relBody)
	if err := MintMeshKey(t.Context(), hub.staticStore); err != nil {
		t.Fatal(err)
	}
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(signingKey(m.meshKeys())) == 0 {
		t.Fatal("fixture: the refresh mirrored no key")
	}
	wantReleased(t, ctx, r, "after a mesh key was mirrored")
}
