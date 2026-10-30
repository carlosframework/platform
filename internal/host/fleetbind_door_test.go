package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/fleetapi"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Bindings through the authenticated store door (fleet public routes,
// Task 1; spec §8 test 9). A fleet box writes its bindings through the
// hub's store door, which lets it write anything under fleets/<own>/. The
// key is therefore the one part of a binding the hub can attribute to a
// fleet; the body is whatever the box chose to say. These tests stand up
// the real door (a real edge, the registry-backed credential table, the
// real ACL, a DirStore behind it) as newFSKWorld does, have a box write
// through it, and run the hub's bindings pass over the bucket.

// bindDoor is the hub side: its registry, the bucket behind the door, and
// the door's URL.
type bindDoor struct {
	reg     *registry.Registry
	regPath string
	store   *release.DirStore
	srvURL  string
}

// newBindDoor opens the hub's registry, lets seed register fleets, boxes
// and rows (seedFleetRoute), then builds the edge over it, so the door's
// credential table and fleet-to-account snapshot hold what seed wrote.
func newBindDoor(t *testing.T, seed func(reg *registry.Registry)) *bindDoor {
	t.Helper()
	d := &bindDoor{
		regPath: filepath.Join(t.TempDir(), "registry.db"),
		store:   release.NewDirStore(t.TempDir()),
	}
	reg, err := registry.Open(d.regPath)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	d.reg = reg
	seed(reg)

	_, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatalf("edge.New: %v", err)
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	d.srvURL = srv.URL
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableStatic(d.store, pub, filepath.Join(t.TempDir(), "cache"))
	e.EnableTunnels(edge.NewTunnelHub(u.Hostname(), nil))
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	return d
}

// boxStore is box-1 of fleet's deployment store: the door, dialed with the
// box's own channel name and token, as openDeployStoreEnv builds it.
func (d *bindDoor) boxStore(t *testing.T, fleet string) release.Store {
	t.Helper()
	s, err := fleetapi.New(d.srvURL, fleet+"/box-1", fleetBoxToken(fleet, "box-1"))
	if err != nil {
		t.Fatalf("fleetapi.New(%s/box-1): %v", fleet, err)
	}
	return s
}

// fleetBox reads host's FleetBox on the hub.
func (d *bindDoor) fleetBox(t *testing.T, host string) string {
	t.Helper()
	rt, err := d.reg.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("Get(%s) = %v, %v", host, rt, err)
	}
	return rt.FleetBox
}

// inBucket fails the test unless the bucket holds key with a binding naming
// fleet and box, so a refusal below is a refusal of an object that arrived.
func (d *bindDoor) inBucket(t *testing.T, key, fleet, box string) {
	t.Helper()
	body, _, err := d.store.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("the box's write did not reach the bucket at %s: %v", key, err)
	}
	var b FleetBinding
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	if b.Fleet != fleet || b.Box != box {
		t.Fatalf("%s holds fleet %q box %q, want %q %q", key, b.Fleet, b.Box, fleet, box)
	}
}

// TestForgedBindingsChangeNothing: away's box-1 writes, through its own
// door, a binding for home's host naming fleet home (the body lies about
// the fleet its key is under) and a binding for away's host naming a box
// away never registered. The pass applies neither. The positive controls,
// run as a second pass because the box-7 binding and away's correct one
// share a key (preflight #20): away's own correct binding stamps away's
// row, and home's own box stamps home's, so both rows could be bound and
// the first pass refused on the key and the membership alone.
func TestForgedBindingsChangeNothing(t *testing.T) {
	ctx := context.Background()
	const homeHost, awayHost = "shop.home.example.com", "shop.away.example.com"
	d := newBindDoor(t, func(reg *registry.Registry) {
		seedFleetRoute(t, reg, homeHost, "home", domains.Sqid(7), "box-1")
		seedFleetRoute(t, reg, awayHost, "away", domains.Sqid(8), "box-1")
	})
	away := d.boxStore(t, "away")

	forgedKey := fleetBindingKey("away", homeHost)
	forged, err := json.Marshal(FleetBinding{Host: homeHost, Fleet: "home", Box: "box-1", BoundAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := away.Put(ctx, forgedKey, forged, ""); err != nil {
		t.Fatalf("away's box writing under its own prefix: %v", err)
	}
	if err := WriteFleetBinding(ctx, away, FleetBinding{Host: awayHost, Fleet: "away", Box: "box-7", BoundAt: time.Now().UnixMilli()}, true); err != nil {
		t.Fatalf("away's box writing a box-7 binding: %v", err)
	}
	d.inBucket(t, forgedKey, "home", "box-1")
	d.inBucket(t, fleetBindingKey("away", awayHost), "away", "box-7")

	if err := ReconcileFleetBindings(ctx, d.store, d.reg); err != nil {
		t.Fatalf("ReconcileFleetBindings: %v", err)
	}
	if got := d.fleetBox(t, homeHost); got != "" {
		t.Errorf("home's host FleetBox = %q after away's box forged a binding for it, want empty", got)
	}
	if got := d.fleetBox(t, awayHost); got != "" {
		t.Errorf("away's host FleetBox = %q after a binding naming an unregistered box, want empty", got)
	}

	// Positive controls, second pass.
	if err := WriteFleetBinding(ctx, away, FleetBinding{Host: awayHost, Fleet: "away", Box: "box-1", BoundAt: time.Now().UnixMilli() + 1}, true); err != nil {
		t.Fatalf("away's box writing its correct binding: %v", err)
	}
	if err := WriteFleetBinding(ctx, d.boxStore(t, "home"), FleetBinding{Host: homeHost, Fleet: "home", Box: "box-1", BoundAt: time.Now().UnixMilli()}, true); err != nil {
		t.Fatalf("home's box writing its correct binding: %v", err)
	}
	d.inBucket(t, fleetBindingKey("away", awayHost), "away", "box-1")
	if err := ReconcileFleetBindings(ctx, d.store, d.reg); err != nil {
		t.Fatalf("ReconcileFleetBindings (second pass): %v", err)
	}
	if got := d.fleetBox(t, awayHost); got != "box-1" {
		t.Errorf("away's host FleetBox = %q after away's own correct binding, want box-1", got)
	}
	if got := d.fleetBox(t, homeHost); got != "box-1" {
		t.Errorf("home's host FleetBox = %q after home's own correct binding, want box-1", got)
	}
}

// TestStaleBindingCannotStampTheNewPlacement (R2-3): the pass validates a
// binding against the row, then writes. A row that moves to another fleet
// between the two must not be stamped by the old fleet's box. Deterministic
// through bindingsAfterChecks: home's box-1 writes a correct binding; the
// row was stamped box-2 first so the pre-checks pass (FleetBox differs);
// the hook then moves the row to away (SetPlacement) and clears its
// FleetBox, as PutForward does on a Region change; the pass's write must
// then change nothing.
func TestStaleBindingCannotStampTheNewPlacement(t *testing.T) {
	ctx := context.Background()
	const host = "shop.home.example.com"
	acct := domains.Sqid(7)
	d := newBindDoor(t, func(reg *registry.Registry) {
		seedFleetRoute(t, reg, host, "home", acct, "box-1", "box-2")
		seedFleetRoute(t, reg, "", "away", acct, "box-1")
	})
	changed, err := d.reg.SetFleetBoxIf(host, "home", "box-2")
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("seeding: SetFleetBoxIf(home, box-2) changed no row, so the fixture cannot bind")
	}
	if err := WriteFleetBinding(ctx, d.boxStore(t, "home"), FleetBinding{Host: host, Fleet: "home", Box: "box-1", BoundAt: time.Now().UnixMilli()}, true); err != nil {
		t.Fatalf("home's box writing its binding: %v", err)
	}
	d.inBucket(t, fleetBindingKey("home", host), "home", "box-1")

	moved := 0
	bindingsAfterChecks = func(h string) {
		if h != host {
			return
		}
		moved++
		if err := d.reg.SetPlacement(host, registry.PlacementTarget("away")); err != nil {
			t.Errorf("SetPlacement: %v", err)
		}
		db, err := sql.Open("sqlite", d.regPath)
		if err != nil {
			t.Errorf("open registry file: %v", err)
			return
		}
		defer db.Close()
		res, err := db.Exec(`UPDATE routes SET fleet_box = '' WHERE host = ?`, host)
		if err != nil {
			t.Errorf("clear fleet_box: %v", err)
			return
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Errorf("clear fleet_box affected %d rows, want 1", n)
		}
	}
	t.Cleanup(func() { bindingsAfterChecks = nil })

	if err := ReconcileFleetBindings(ctx, d.store, d.reg); err != nil {
		t.Fatalf("ReconcileFleetBindings: %v", err)
	}
	if moved != 1 {
		t.Fatalf("the hook ran %d times, want 1: the binding never reached the write", moved)
	}
	rt, err := d.reg.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("Get: %v, %v", rt, err)
	}
	if rt.Region != registry.PlacementTarget("away") {
		t.Fatalf("Region = %q, want fleet/away (the hook's move)", rt.Region)
	}
	if rt.FleetBox != "" {
		t.Fatalf("FleetBox = %q: home's binding stamped a row placed on away", rt.FleetBox)
	}
}
