package registry

import "testing"

// TestFleetRoundTrips pins UpsertFleet/GetFleet/ListFleets against the exact
// shape later tasks depend on (task-1-brief.md's Fleet struct).
func TestFleetRoundTrips(t *testing.T) {
	reg := openTestRegistry(t)
	want := Fleet{Name: "acme", Account: "amadan", Bucket: "acme-data", CreatedAt: 1700000000}
	if err := reg.UpsertFleet(want); err != nil {
		t.Fatal(err)
	}
	got, err := reg.GetFleet("acme")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("GetFleet returned nil for an upserted fleet")
	}
	if *got != want {
		t.Fatalf("round trip mismatch:\n got  %+v\n want %+v", *got, want)
	}
	list, err := reg.ListFleets()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0] != want {
		t.Fatalf("ListFleets = %+v, want [%+v]", list, want)
	}
}

func TestGetFleetMissingIsNilNil(t *testing.T) {
	reg := openTestRegistry(t)
	got, err := reg.GetFleet("nope")
	if err != nil || got != nil {
		t.Fatalf("GetFleet(missing) = %v, %v; want nil, nil", got, err)
	}
}

// TestFleetBoxRoundTrips pins AddFleetBox/ListFleetBoxes against the exact
// FleetBox shape later tasks depend on.
func TestFleetBoxRoundTrips(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.UpsertFleet(Fleet{Name: "acme", Account: "amadan", Bucket: "acme-data"}); err != nil {
		t.Fatal(err)
	}
	want := FleetBox{Fleet: "acme", Label: "pi-1", TokenHash: "deadbeef", Status: "active", AddedAt: 1700000001}
	if err := reg.AddFleetBox(want); err != nil {
		t.Fatal(err)
	}
	boxes, err := reg.ListFleetBoxes("acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 1 || boxes[0] != want {
		t.Fatalf("ListFleetBoxes = %+v, want [%+v]", boxes, want)
	}
}

// TestAddFleetBoxRejectsDuplicateActive is the brief's core invariant: two
// boxes cannot hold the same (fleet, label) channel identity while both are
// active.
func TestAddFleetBoxRejectsDuplicateActive(t *testing.T) {
	reg := openTestRegistry(t)
	box := FleetBox{Fleet: "acme", Label: "pi-1", TokenHash: "hash1", Status: "active"}
	if err := reg.AddFleetBox(box); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(box); err == nil {
		t.Fatal("AddFleetBox on a duplicate active (fleet,label): got nil error, want one")
	}
}

// TestAddFleetBoxReactivatesADetachedLabel: the brief only forbids a
// duplicate ACTIVE box, implying a detached label can be re-added — the path
// a re-provisioned box takes.
func TestAddFleetBoxReactivatesADetachedLabel(t *testing.T) {
	reg := openTestRegistry(t)
	box := FleetBox{Fleet: "acme", Label: "pi-1", TokenHash: "hash1", Status: "active"}
	if err := reg.AddFleetBox(box); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus("acme", "pi-1", "detached"); err != nil {
		t.Fatal(err)
	}
	reAdd := FleetBox{Fleet: "acme", Label: "pi-1", TokenHash: "hash2", Status: "active"}
	if err := reg.AddFleetBox(reAdd); err != nil {
		t.Fatalf("AddFleetBox over a detached label: %v", err)
	}
	boxes, err := reg.ListFleetBoxes("acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 1 || boxes[0].TokenHash != "hash2" || boxes[0].Status != "active" {
		t.Fatalf("re-add over a detached label = %+v, want reactivated with the new token", boxes)
	}
}

// TestFleetChannelAuthOmitsDetachedBoxes pins the exact contract later tasks
// rely on: channel name "<fleet>/<label>" -> TokenHash, ACTIVE boxes only.
func TestFleetChannelAuthOmitsDetachedBoxes(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.AddFleetBox(FleetBox{Fleet: "acme", Label: "pi-1", TokenHash: "hash1", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(FleetBox{Fleet: "acme", Label: "pi-2", TokenHash: "hash2", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus("acme", "pi-2", "detached"); err != nil {
		t.Fatal(err)
	}
	auth, err := reg.FleetChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := auth["acme/pi-2"]; ok {
		t.Fatalf("FleetChannelAuth included a detached box: %+v", auth)
	}
	if got, ok := auth["acme/pi-1"]; !ok || got != "hash1" {
		t.Fatalf("FleetChannelAuth missing/wrong entry for the active box: %+v", auth)
	}
}

func TestSetFleetBoxTokenMissingRowErrors(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.SetFleetBoxToken("acme", "nope", "hash"); err == nil {
		t.Fatal("SetFleetBoxToken on a missing row: got nil error, want one")
	}
}

func TestSetFleetBoxStatusMissingRowErrors(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.SetFleetBoxStatus("acme", "nope", "detached"); err == nil {
		t.Fatal("SetFleetBoxStatus on a missing row: got nil error, want one")
	}
}

// TestFleetWritersRejectInvalidNames: every writer validates fleet/label
// names with ValidTunnelName before touching the DB.
func TestFleetWritersRejectInvalidNames(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.UpsertFleet(Fleet{Name: "UPPER"}); err == nil {
		t.Fatal("UpsertFleet({Name:UPPER}): got nil error, want one")
	}
	if err := reg.AddFleetBox(FleetBox{Fleet: "UPPER", Label: "pi-1"}); err == nil {
		t.Fatal("AddFleetBox with an invalid fleet name: got nil error, want one")
	}
	if err := reg.AddFleetBox(FleetBox{Fleet: "acme", Label: "UPPER"}); err == nil {
		t.Fatal("AddFleetBox with an invalid label: got nil error, want one")
	}
	if err := reg.SetFleetBoxToken("UPPER", "pi-1", "hash"); err == nil {
		t.Fatal("SetFleetBoxToken with an invalid fleet name: got nil error, want one")
	}
	if err := reg.SetFleetBoxStatus("acme", "UPPER", "detached"); err == nil {
		t.Fatal("SetFleetBoxStatus with an invalid label: got nil error, want one")
	}
}

// TestFingerprintChangesOnFleetMutation: Fingerprint must fold the fleets
// table into its aggregate — mutating a FLEET row (not a route) must still
// change it, which is what lets the edge notice a fleet change later.
func TestFingerprintChangesOnFleetMutation(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.UpsertFleet(Fleet{Name: "acme", Account: "amadan", Bucket: "acme-data"}); err != nil {
		t.Fatal(err)
	}
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertFleet(Fleet{Name: "acme", Account: "amadan-longer-name", Bucket: "acme-data"}); err != nil {
		t.Fatal(err)
	}
	after, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatalf("fingerprint unchanged across a fleet mutation: %q", after)
	}
}

// TestFingerprintChangesOnFleetBoxMutation: same guarantee for fleet_boxes —
// a box status flip must change the fingerprint too (SetFleetBoxStatus is
// exactly how a detach reaches the edge in later tasks).
func TestFingerprintChangesOnFleetBoxMutation(t *testing.T) {
	reg := openTestRegistry(t)
	if err := reg.AddFleetBox(FleetBox{Fleet: "acme", Label: "pi-1", TokenHash: "hash1", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	before, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus("acme", "pi-1", "detached"); err != nil {
		t.Fatal(err)
	}
	after, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatalf("fingerprint unchanged across a fleet_boxes status flip: %q", after)
	}
}
