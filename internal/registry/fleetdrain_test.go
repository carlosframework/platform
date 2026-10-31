package registry

import (
	"testing"
	"time"
)

// Managed fleets 1b, Task 6: a draining box is marked by its
// draining_since column and stays active, so it keeps its fleet access
// until it is detached; labelled_at records that the console ever named
// the box on a record.

func drainTestFleet(t *testing.T, reg *Registry) {
	t.Helper()
	if err := reg.UpsertFleet(Fleet{Name: "pi", Account: "bab", Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"pi-1", "pi-2"} {
		if err := reg.AddFleetBox(FleetBox{Fleet: "pi", Label: l, TokenHash: tokenHashA, Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
}

func drainTestBox(t *testing.T, reg *Registry, label string) FleetBox {
	t.Helper()
	boxes, err := reg.ListFleetBoxes("pi")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boxes {
		if b.Label == label {
			return b
		}
	}
	t.Fatalf("no box %s", label)
	return FleetBox{}
}

func TestDrainingBoxKeepsFleetAccess(t *testing.T) {
	reg := openTestRegistry(t)
	drainTestFleet(t, reg)
	if b := drainTestBox(t, reg, "pi-1"); b.DrainingSince != 0 || b.LabelledAt != 0 {
		t.Fatalf("a new box = %+v; want not draining and never labelled", b)
	}
	since := time.Now().UnixNano()
	got, err := reg.SetFleetBoxDraining("pi", "pi-1", since)
	if err != nil || got != since {
		t.Fatalf("SetFleetBoxDraining = %d, %v; want %d", got, err, since)
	}
	// A second drain keeps the first start.
	if got, err := reg.SetFleetBoxDraining("pi", "pi-1", since+int64(time.Hour)); err != nil || got != since {
		t.Fatalf("a second SetFleetBoxDraining = %d, %v; want the first start %d", got, err, since)
	}
	b := drainTestBox(t, reg, "pi-1")
	if b.Status != "active" || b.DrainingSince != since {
		t.Fatalf("drained box = %+v; want active, draining since %d", b, since)
	}
	auth, err := reg.FleetChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := auth["pi/pi-1"]; !ok {
		t.Fatalf("FleetChannelAuth dropped the draining box: %v", auth)
	}
	if _, err := reg.SetFleetBoxDraining("pi", "nope", since); err == nil {
		t.Fatal("draining a missing box: got nil error")
	}
	if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SetFleetBoxDraining("pi", "pi-2", since); err == nil {
		t.Fatal("draining a detached box: got nil error")
	}
}

func TestMarkFleetBoxLabelledKeepsTheFirstTime(t *testing.T) {
	reg := openTestRegistry(t)
	drainTestFleet(t, reg)
	at := time.Now().UnixNano()
	if err := reg.MarkFleetBoxLabelled("pi", "pi-1", at); err != nil {
		t.Fatal(err)
	}
	fp, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.MarkFleetBoxLabelled("pi", "pi-1", at+1); err != nil {
		t.Fatal(err)
	}
	if b := drainTestBox(t, reg, "pi-1"); b.LabelledAt != at {
		t.Fatalf("labelled_at = %d; want the first mark %d", b.LabelledAt, at)
	}
	// A box already marked is not written again, so the edge's auth table
	// does not reload for every label.
	if again, err := reg.Fingerprint(); err != nil || again != fp {
		t.Fatalf("a repeated mark moved the fingerprint (%v)", err)
	}
	if err := reg.MarkFleetBoxLabelled("pi", "nope", at); err == nil {
		t.Fatal("marking a missing box: got nil error")
	}
	if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
		t.Fatal(err)
	}
	if err := reg.MarkFleetBoxLabelled("pi", "pi-2", at); err == nil {
		t.Fatal("marking a detached box: got nil error")
	}
}

// A detached label that is added again is a fresh box: not draining, never
// labelled.
func TestReaddedBoxStartsUndrainedAndUnlabelled(t *testing.T) {
	reg := openTestRegistry(t)
	drainTestFleet(t, reg)
	now := time.Now().UnixNano()
	if err := reg.MarkFleetBoxLabelled("pi", "pi-1", now); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SetFleetBoxDraining("pi", "pi-1", now); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus("pi", "pi-1", "detached"); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(FleetBox{Fleet: "pi", Label: "pi-1", TokenHash: tokenHashB, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if b := drainTestBox(t, reg, "pi-1"); b.DrainingSince != 0 || b.LabelledAt != 0 || b.Status != "active" {
		t.Fatalf("re-added box = %+v; want active, not draining, never labelled", b)
	}
}

func TestRemoteFleetDrainWriters(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	drainTestFleet(t, r)
	now := time.Now().UnixNano()
	if got, err := r.SetFleetBoxDraining("pi", "pi-1", now); err != nil || got != now {
		t.Fatalf("remote SetFleetBoxDraining = %d, %v", got, err)
	}
	if err := r.MarkFleetBoxLabelled("pi", "pi-1", now); err != nil {
		t.Fatal(err)
	}
	if b := drainTestBox(t, r, "pi-1"); b.DrainingSince != now || b.LabelledAt != now {
		t.Fatalf("remote box = %+v", b)
	}
}
