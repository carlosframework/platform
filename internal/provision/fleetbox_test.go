package provision

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// fleetBoxFixture creates one fleet-placed record on a fresh store and
// returns the store and the record as written.
func fleetBoxFixture(t *testing.T) (release.Store, Record) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	rec := Record{
		Schema: 1, Host: "web.shop.example.com", Slug: "web", App: "shop", Account: "acme",
		Pool: "shop", Region: "fleet/pi", Channel: "stable",
		CreatedAt: time.Date(2026, 10, 30, 9, 0, 0, 123456789, time.UTC), CreatedBy: "alice",
	}
	if err := CreateRecord(context.Background(), s, rec); err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	return s, rec
}

func fleetBoxGet(t *testing.T, s release.Store) *Record {
	t.Helper()
	got, err := GetRecord(context.Background(), s, "acme", "shop", "web.shop.example.com")
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	return got
}

func TestRecordFleetBoxRoundTrip(t *testing.T) {
	rec := Record{Schema: 1, Host: "h", FleetBox: "pi-1", FleetBoxAt: "2026-10-30T09:00:00.123456789Z", FleetBoxMoved: true}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"fleet_box":"pi-1"`, `"fleet_box_at":"2026-10-30T09:00:00.123456789Z"`, `"fleet_box_moved":true`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("encoded record lacks %s: %s", key, raw)
		}
	}
	back, err := DecodeRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	if back.FleetBox != rec.FleetBox || back.FleetBoxAt != rec.FleetBoxAt || !back.FleetBoxMoved {
		t.Fatalf("round trip = %+v, want the three fields back", back)
	}
	bare, err := json.Marshal(Record{Schema: 1, Host: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(bare), "fleet_box") {
		t.Fatalf("an unlabelled record writes a fleet_box key: %s", bare)
	}
}

func TestSetRecordFleetBoxIsConditional(t *testing.T) {
	ctx := context.Background()
	s, rec := fleetBoxFixture(t)
	at := time.Date(2026, 10, 30, 10, 0, 0, 5, time.FixedZone("x", 3600))

	want := FleetBoxExpect{Region: "fleet/pi", Label: "", CreatedAt: rec.CreatedAt}
	if err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, want, "pi-1", at); err != nil {
		t.Fatalf("first label: %v", err)
	}
	got := fleetBoxGet(t, s)
	if got.FleetBox != "pi-1" || got.FleetBoxAt != at.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("after label: box %q at %q", got.FleetBox, got.FleetBoxAt)
	}
	if got.Region != "fleet/pi" || got.Channel != "stable" || got.CreatedBy != "alice" || !got.CreatedAt.Equal(rec.CreatedAt) {
		t.Fatalf("label touched more than the box fields: %+v", got)
	}

	// The same stale expectation (label "") now loses: the record says pi-1.
	err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, want, "pi-2", at.Add(time.Hour))
	if !errors.Is(err, ErrFleetBoxMoved) {
		t.Fatalf("stale want: err = %v, want ErrFleetBoxMoved", err)
	}
	if got := fleetBoxGet(t, s); got.FleetBox != "pi-1" {
		t.Fatalf("stale want changed the label to %q", got.FleetBox)
	}

	// A current expectation wins.
	want.Label = "pi-1"
	if err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, want, "pi-2", at.Add(time.Hour)); err != nil {
		t.Fatalf("current want: %v", err)
	}
	if got := fleetBoxGet(t, s); got.FleetBox != "pi-2" {
		t.Fatalf("label = %q, want pi-2", got.FleetBox)
	}
}

func TestSetRecordFleetBoxLosesToAPlacementChange(t *testing.T) {
	ctx := context.Background()
	s, rec := fleetBoxFixture(t)
	want := FleetBoxExpect{Region: "fleet/pi", CreatedAt: rec.CreatedAt}
	if err := SetRecordRegion(ctx, s, "acme", "shop", rec.Host, "ie"); err != nil {
		t.Fatal(err)
	}
	err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, want, "pi-1", time.Now())
	if !errors.Is(err, ErrFleetBoxMoved) {
		t.Fatalf("err = %v, want ErrFleetBoxMoved", err)
	}
	if got := fleetBoxGet(t, s); got.FleetBox != "" || got.FleetBoxAt != "" {
		t.Fatalf("record labelled after a lost write: %q at %q", got.FleetBox, got.FleetBoxAt)
	}
}

func TestSetRecordFleetBoxLosesToARecreate(t *testing.T) {
	ctx := context.Background()
	s, rec := fleetBoxFixture(t)
	want := FleetBoxExpect{Region: "fleet/pi", CreatedAt: rec.CreatedAt}

	// The same host is deleted and created again under a new CreatedAt.
	if err := s.Delete(ctx, RecordKey("acme", "shop", rec.Host)); err != nil {
		t.Fatalf("delete: %v", err)
	}
	again := rec
	again.CreatedAt = rec.CreatedAt.Add(time.Minute)
	if err := CreateRecord(ctx, s, again); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, want, "pi-1", time.Now())
	if !errors.Is(err, ErrFleetBoxMoved) {
		t.Fatalf("err = %v, want ErrFleetBoxMoved", err)
	}
	if got := fleetBoxGet(t, s); got.FleetBox != "" {
		t.Fatalf("recreated record labelled %q by a stale write", got.FleetBox)
	}
}

func TestMovedIsSetByABoxToBoxRelabelOnly(t *testing.T) {
	ctx := context.Background()
	s, rec := fleetBoxFixture(t)
	at := time.Date(2026, 10, 30, 10, 0, 0, 0, time.UTC)
	label := func(from, to string) {
		t.Helper()
		want := FleetBoxExpect{Region: "fleet/pi", Label: from, CreatedAt: rec.CreatedAt}
		if err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, want, to, at); err != nil {
			t.Fatalf("%q -> %q: %v", from, to, err)
		}
		at = at.Add(time.Minute)
	}
	label("", "pi-1")
	if got := fleetBoxGet(t, s); got.FleetBoxMoved {
		t.Fatal("the first labelling set FleetBoxMoved")
	}
	label("pi-1", "pi-2")
	if got := fleetBoxGet(t, s); !got.FleetBoxMoved {
		t.Fatal("a pi-1 to pi-2 relabel did not set FleetBoxMoved")
	}
	label("pi-2", "pi-1")
	if got := fleetBoxGet(t, s); !got.FleetBoxMoved || got.FleetBox != "pi-1" {
		t.Fatalf("after pi-2 to pi-1: moved %v box %q, want true and pi-1", got.FleetBoxMoved, got.FleetBox)
	}

	// A region change clears the label and time but leaves the flag as it is.
	if err := SetRecordRegion(ctx, s, "acme", "shop", rec.Host, "ie"); err != nil {
		t.Fatal(err)
	}
	got := fleetBoxGet(t, s)
	if got.FleetBox != "" || got.FleetBoxAt != "" || !got.FleetBoxMoved {
		t.Fatalf("after a region change: box %q at %q moved %v, want empty, empty, true", got.FleetBox, got.FleetBoxAt, got.FleetBoxMoved)
	}
}

func TestSetRecordRegionClearsTheBox(t *testing.T) {
	ctx := context.Background()
	s, rec := fleetBoxFixture(t)
	want := FleetBoxExpect{Region: "fleet/pi", CreatedAt: rec.CreatedAt}
	if err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, want, "pi-1", time.Now()); err != nil {
		t.Fatal(err)
	}

	// The same region is no change: the box stays.
	if err := SetRecordRegion(ctx, s, "acme", "shop", rec.Host, "fleet/pi"); err != nil {
		t.Fatal(err)
	}
	got := fleetBoxGet(t, s)
	if got.FleetBox != "pi-1" || got.FleetBoxAt == "" {
		t.Fatalf("an unchanged region cleared the box: %q at %q", got.FleetBox, got.FleetBoxAt)
	}

	// A different region clears both fields.
	if err := SetRecordRegion(ctx, s, "acme", "shop", rec.Host, "ie"); err != nil {
		t.Fatal(err)
	}
	got = fleetBoxGet(t, s)
	if got.Region != "ie" || got.FleetBox != "" || got.FleetBoxAt != "" {
		t.Fatalf("after a region change: region %q box %q at %q", got.Region, got.FleetBox, got.FleetBoxAt)
	}
}

// An import in flight pins its record's box, as it pins its region
// (SetRecordRegion's seedMoveRefusal): a label change, the first labelling
// included, is refused with ErrFleetBoxImportInFlight and writes nothing, so
// the console's pass can skip the record and retry once the import commits.
// A committed import is relabelled as any record is.
func TestRelabelRefusedWhileAnImportIsInFlight(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 10, 30, 11, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		state, from, to string
		refused         bool
	}{
		{seeds.StateSwapped, "pi-1", "pi-2", true},
		{seeds.StatePlaced, "pi-1", "pi-2", true},
		{seeds.StateReady, "pi-1", "pi-2", true},
		{seeds.StatePlaced, "", "pi-1", true},
		{seeds.StateCommitted, "pi-1", "pi-2", false},
	} {
		t.Run(c.state+" "+c.from+" to "+c.to, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			rec := Record{
				Schema: 1, Host: "web.shop.example.com", Slug: "web", App: "shop", Account: "acme",
				Pool: "shop", Region: "fleet/pi", Channel: "stable", FleetBox: c.from,
				CreatedAt: time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC),
			}
			if c.from != "" {
				rec.FleetBoxAt = "2026-10-30T09:00:00Z"
			}
			id, _ := seeds.NewID()
			rec.Seed = &SeedSource{ID: id, Kind: seeds.KindImport, State: c.state, SHA256: strings.Repeat("a", 64), Bytes: 10,
				Replaces: "127.0.0.1:8401", VerifyHash: strings.Repeat("b", 64), By: "t", At: time.Now()}
			if err := CreateRecord(ctx, s, rec); err != nil {
				t.Fatal(err)
			}
			err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, FleetBoxExpect{Region: "fleet/pi", Label: c.from, CreatedAt: rec.CreatedAt}, c.to, at)
			got := fleetBoxGet(t, s)
			if !c.refused {
				if err != nil || got.FleetBox != c.to {
					t.Fatalf("committed import: err %v, box %q; want relabelled to %q", err, got.FleetBox, c.to)
				}
				return
			}
			if !errors.Is(err, ErrFleetBoxImportInFlight) {
				t.Fatalf("err = %v, want ErrFleetBoxImportInFlight", err)
			}
			if got.FleetBox != c.from || got.FleetBoxAt != rec.FleetBoxAt || got.FleetBoxMoved {
				t.Fatalf("a refused relabel wrote: box %q at %q moved %v", got.FleetBox, got.FleetBoxAt, got.FleetBoxMoved)
			}
		})
	}
}
