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

// labelFleet seeds fleet pi with active boxes pi-1 and pi-2 and puts host's
// forward row on it with label ("" for an unlabelled row).
func labelFleet(t *testing.T, reg *Registry, host, label string) {
	t.Helper()
	if err := reg.UpsertFleet(Fleet{Name: "pi", Account: "bah", Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []FleetBox{
		{Fleet: "pi", Label: "pi-1", TokenHash: tokenHashA, Status: "active"},
		{Fleet: "pi", Label: "pi-2", TokenHash: tokenHashB, Status: "active"},
	} {
		if err := reg.AddFleetBox(b); err != nil && !errors.Is(err, ErrFleetBoxActive) {
			t.Fatal(err)
		}
	}
	rt := Route{Host: host, Kind: KindForward, Slug: "shop", App: "shop", Account: "bah",
		Region: PlacementTarget("pi"), Channel: "stable", FleetLabel: label}
	if err := reg.PutForward(rt); err != nil {
		t.Fatal(err)
	}
}

// TestBindingDoesNotOverrideALabel (managed fleets 1b, rule 3): on a forward
// row the record labelled, the label is the box. A binding from another
// active box of the same fleet, or from the labelled box itself, changes
// nothing.
func TestBindingDoesNotOverrideALabel(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	labelFleet(t, reg, host, "pi-2")
	for _, label := range []string{"pi-1", "pi-2"} {
		changed, err := reg.SetFleetBoxIf(host, "pi", label)
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			t.Errorf("SetFleetBoxIf(%s) changed a labelled row", label)
		}
		got, err := reg.Get(host)
		if err != nil || got == nil {
			t.Fatal(got, err)
		}
		if got.FleetBox != "pi-2" || got.FleetLabel != "pi-2" {
			t.Errorf("after SetFleetBoxIf(%s): box %q label %q, want pi-2 pi-2", label, got.FleetBox, got.FleetLabel)
		}
	}
}

// TestBindingStillBindsUnlabelledRows: an unlabelled forward row, and an
// instance row (which never carries a label), are bound as today, and a row
// whose label was dropped is bound again.
func TestBindingStillBindsUnlabelledRows(t *testing.T) {
	reg := openTestRegistry(t)
	const host, inst, dropped = "shop.example.com", "inst.example.com", "dropped.example.com"
	labelFleet(t, reg, host, "")
	for _, label := range []string{"pi-1", "pi-2"} {
		changed, err := reg.SetFleetBoxIf(host, "pi", label)
		if err != nil || !changed {
			t.Fatalf("SetFleetBoxIf(%s) on an unlabelled row = %v, %v; want true, nil", label, changed, err)
		}
		if got, err := reg.Get(host); err != nil || got.FleetBox != label {
			t.Fatalf("after SetFleetBoxIf(%s): %+v, %v", label, got, err)
		}
	}
	fleetBoundRow(t, reg, inst, "pi", "pi-1")

	labelFleet(t, reg, dropped, "pi-2")
	labelFleet(t, reg, dropped, "")
	changed, err := reg.SetFleetBoxIf(dropped, "pi", "pi-1")
	if err != nil || !changed {
		t.Fatalf("SetFleetBoxIf on a row whose label was dropped = %v, %v; want true, nil", changed, err)
	}
	if got, err := reg.Get(dropped); err != nil || got.FleetBox != "pi-1" {
		t.Fatalf("dropped-label row after binding: %+v, %v", got, err)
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

// TestFingerprintSeesALabel: a label set over a binding that already named
// the same box changes no other hashed column, yet it makes that box
// authoritative at the edge (no fallback), so it must move the digest the
// edge reloads on.
func TestFingerprintSeesALabel(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	labelFleet(t, reg, host, "")
	if changed, err := reg.SetFleetBoxIf(host, "pi", "pi-2"); err != nil || !changed {
		t.Fatalf("SetFleetBoxIf = %v, %v", changed, err)
	}
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	// PutForward alone: labelFleet would rewrite the fleet too, which moves
	// the digest by itself.
	rt := Route{Host: host, Kind: KindForward, Slug: "shop", App: "shop", Account: "bah",
		Region: PlacementTarget("pi"), Channel: "stable", FleetLabel: "pi-2"}
	if err := reg.PutForward(rt); err != nil {
		t.Fatal(err)
	}
	if got, err := reg.Get(host); err != nil || got.FleetBox != "pi-2" || got.FleetLabel != "pi-2" {
		t.Fatalf("labelled row: %+v, %v", got, err)
	}
	after, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("labelling a row bound to the same box did not move Fingerprint: the edge would keep falling back")
	}
}
