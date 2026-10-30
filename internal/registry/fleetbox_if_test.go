package registry

import (
	"errors"
	"testing"
)

// fleetBoundRow is the one fixture builder for binding tests in this package
// (fleet public routes, Task 1; Astra plan R3 P1-1). SetFleetBoxIf acts only
// on a row placed on the binding's own fleet whose label is an active box of
// that fleet, so a test that skips any of the three seeds asserts nothing:
// every refusal would pass against a write that can never change a row. The
// builder seeds all three (the fleet, each label as an active box, the row
// placed fleet/<fleet>), stamps the row with the FIRST label, and fails the
// test unless that write changed the row and the row reads it back, before
// the caller makes any preservation or refusal assertion.
//
// A label already active on the fleet is kept, so a test can seed a second
// row on a fleet it seeded before.
func fleetBoundRow(t *testing.T, reg *Registry, host, fleet string, labels ...string) Route {
	t.Helper()
	if len(labels) == 0 {
		t.Fatal("fleetBoundRow: no label to bind")
	}
	if err := reg.UpsertFleet(Fleet{Name: fleet, Account: "bah", Bucket: fleet + "-data"}); err != nil {
		t.Fatalf("UpsertFleet(%s): %v", fleet, err)
	}
	for _, label := range labels {
		err := reg.AddFleetBox(FleetBox{Fleet: fleet, Label: label, TokenHash: tokenHashA, Status: "active"})
		if err != nil && !errors.Is(err, ErrFleetBoxActive) {
			t.Fatalf("AddFleetBox(%s/%s): %v", fleet, label, err)
		}
	}
	if err := reg.Upsert(Route{Host: host, Kind: "instance", Status: "ready", Region: PlacementTarget(fleet)}); err != nil {
		t.Fatalf("Upsert(%s): %v", host, err)
	}
	changed, err := reg.SetFleetBoxIf(host, fleet, labels[0])
	if err != nil {
		t.Fatalf("SetFleetBoxIf(%s, %s, %s): %v", host, fleet, labels[0], err)
	}
	if !changed {
		t.Fatalf("SetFleetBoxIf(%s, %s, %s) changed no row: the fixture cannot bind, so nothing after it would prove anything", host, fleet, labels[0])
	}
	got, err := reg.Get(host)
	if err != nil || got == nil {
		t.Fatalf("Get(%s) = %v, %v", host, got, err)
	}
	if got.FleetBox != labels[0] {
		t.Fatalf("FleetBox = %q after a changed SetFleetBoxIf, want %q", got.FleetBox, labels[0])
	}
	return *got
}

// TestSetFleetBoxIfBindsPlacementKindAndMembership: the one statement judges
// placement, kind and membership together (spec §4.5 step 2). A label of
// another fleet, a detached label, an unregistered label and a sidecar row
// change nothing, and an unknown host is no change rather than an error.
func TestSetFleetBoxIfBindsPlacementKindAndMembership(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	fleetBoundRow(t, reg, host, "home", "box-1")
	if err := reg.AddFleetBox(FleetBox{Fleet: "home", Label: "box-2", TokenHash: tokenHashB, Status: "detached"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertFleet(Fleet{Name: "away", Account: "baj", Bucket: "away-data"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(FleetBox{Fleet: "away", Label: "box-1", TokenHash: tokenHashC, Status: "active"}); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ fleet, label, why string }{
		{"away", "box-1", "an active box of another fleet"},
		{"home", "box-2", "a detached box of the row's own fleet"},
		{"home", "box-9", "a label no fleet registered"},
	} {
		changed, err := reg.SetFleetBoxIf(host, c.fleet, c.label)
		if err != nil {
			t.Fatalf("SetFleetBoxIf(%s, %s): %v", c.fleet, c.label, err)
		}
		if changed {
			t.Errorf("SetFleetBoxIf(%s, %s) changed the row: %s must not bind it", c.fleet, c.label, c.why)
		}
		got, err := reg.Get(host)
		if err != nil {
			t.Fatal(err)
		}
		if got.FleetBox != "box-1" {
			t.Errorf("after SetFleetBoxIf(%s, %s): FleetBox = %q, want box-1 kept", c.fleet, c.label, got.FleetBox)
		}
	}

	const sidecar = "bot.example.com"
	if err := reg.Upsert(Route{Host: sidecar, Kind: "sidecar", Region: PlacementTarget("home")}); err != nil {
		t.Fatal(err)
	}
	changed, err := reg.SetFleetBoxIf(sidecar, "home", "box-1")
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("SetFleetBoxIf bound a sidecar row: stamping one hands it to the edge's fleet arm")
	}
	if got, err := reg.Get(sidecar); err != nil || got.FleetBox != "" {
		t.Errorf("sidecar FleetBox = %q (err %v), want empty", got.FleetBox, err)
	}

	changed, err = reg.SetFleetBoxIf("nope.example.com", "home", "box-1")
	if err != nil || changed {
		t.Errorf("SetFleetBoxIf on an unknown host = %v, %v; want false, nil", changed, err)
	}
}

// TestSetFleetBoxIfMembershipIsTheRowsOwnFleet isolates the membership
// subquery's fleet condition (deferred minor, Task 1). The label box-2 is
// detached on the row's own fleet and active on another fleet, and the call
// names the row's own fleet, so placement and kind both match: only the
// subquery's `fleet = ?` stands between the call and a binding. Without it,
// another fleet's active box would vouch for a label this fleet detached.
func TestSetFleetBoxIfMembershipIsTheRowsOwnFleet(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	fleetBoundRow(t, reg, host, "home", "box-1")
	if err := reg.AddFleetBox(FleetBox{Fleet: "home", Label: "box-2", TokenHash: tokenHashB, Status: "detached"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertFleet(Fleet{Name: "away", Account: "baj", Bucket: "away-data"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(FleetBox{Fleet: "away", Label: "box-2", TokenHash: tokenHashC, Status: "active"}); err != nil {
		t.Fatal(err)
	}

	changed, err := reg.SetFleetBoxIf(host, "home", "box-2")
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("SetFleetBoxIf(home, box-2) bound the row: box-2 is detached on home and active only on away")
	}
	if got, err := reg.Get(host); err != nil || got.FleetBox != "box-1" {
		t.Errorf("FleetBox = %q (err %v), want box-1 kept", got.FleetBox, err)
	}
}

// TestSetFleetBoxIfOverRemote: the remote case answers the same as the local
// statement, the bool included, so an agent on the remote registry sees the
// same refusal.
func TestSetFleetBoxIfOverRemote(t *testing.T) {
	reg, _ := remoteTestRegistry(t)
	const host = "shop.example.com"
	fleetBoundRow(t, reg, host, "home", "box-1")
	if err := reg.UpsertFleet(Fleet{Name: "away", Account: "baj", Bucket: "away-data"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(FleetBox{Fleet: "away", Label: "box-1", TokenHash: tokenHashC, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	changed, err := reg.SetFleetBoxIf(host, "away", "box-1")
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("remote SetFleetBoxIf bound a row to another fleet's box")
	}
}
