package host

// #1192 (dev IE, 2026-11-17): app bab/g6x was trashed on 11-14, but its
// instance record and its released lock, naming group member A, stayed.
// When A was terminated its departure matched the host, and adoption
// deferred it on every pass (a trashed app's route is never minted), so
// A's edges record was never retired and every later drain waited on it.
//
// The witness is the DR-5 rig (production wiring of armHADepartures) with
// one more host: an app in the Trash, in a pool this box serves, whose
// clean release marker names A.

import (
	"context"
	"crypto/ed25519"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const trashedHost = "g6x.bab.example.com"

// withTrashedHost adds the 11-17 host to the rig: record, release marker by
// A, then the app trashed, then an inventory round (which still lists it).
func withTrashedHost(t *testing.T, x *dr5Rig) {
	t.Helper()
	ctx := t.Context()
	rec := provision.Record{Schema: 1, Account: "bab", App: "g6x", Host: trashedHost, Channel: "edge", HA: true, CreatedAt: x.start.Add(-time.Hour)}
	if err := provision.CreateRecord(ctx, x.store, rec); err != nil {
		t.Fatal(err)
	}
	x.records = append(x.records, rec)
	x.putMarker(t, trashedHost, x.dead, 9)
	if err := release.TrashApp(ctx, x.store, "bab", "g6x", "paul@keymail.dev", x.start.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	x.reconcile(t)
	inv := x.a.Inventory.Snapshot()
	if !slices.ContainsFunc(inv.Records, func(h provision.DepartureHost) bool { return h.Host == trashedHost }) {
		t.Fatal("the trashed app's record is not in the departure inventory: the rig does not reproduce 11-17")
	}
	if rt, err := x.a.Registry.Get(trashedHost); err != nil || rt != nil {
		t.Fatalf("the trashed app has a route here (%+v, %v): the rig does not reproduce 11-17", rt, err)
	}
	x.locks[trashedHost] = x.lockBody(t, trashedHost)
}

func (x *dr5Rig) trashedUntouched(t *testing.T) {
	t.Helper()
	if got := x.lockBody(t, trashedHost); string(got) != string(x.locks[trashedHost]) {
		t.Fatalf("the trashed host's lock changed:\n%s\n%s", x.locks[trashedHost], got)
	}
	entry, _ := provision.LifetimeEntryOf(x.record(t, trashedHost))
	if _, adopted, err := x.a.Registry.HAAdoption(t.Context(), trashedHost, entry.ID, x.id); err != nil || adopted {
		t.Fatalf("the trashed host was imported: %v", err)
	}
}

func TestDepartureTrashedAppDoesNotHoldIt(t *testing.T) {
	x := newDR5Rig(t, dr5Options{})
	withTrashedHost(t, x)
	doneA, doneB := x.run(t, 5*time.Minute, nil)
	if doneA == 0 || doneA > dr5Bound || doneB == 0 {
		t.Fatalf("departures not finished within %s: A=%s B=%s logs=%q", dr5Bound, doneA, doneB, x.logs)
	}
	for _, key := range []string{x.edgesKey, "status/boxes/" + x.dead.Ref + ".json"} {
		if !x.gone(t, key) {
			t.Fatalf("%s left behind", key)
		}
	}
	if !slices.ContainsFunc(x.logs, func(l string) bool {
		return strings.HasPrefix(l, "ha_departure_trashed ") && strings.Contains(l, "host="+trashedHost)
	}) {
		t.Fatalf("no ha_departure_trashed line: %q", x.logs)
	}
	if x.pages != 0 {
		t.Fatalf("paged %d times", x.pages)
	}
	x.trashedUntouched(t)
	x.assertUntouched(t)
}

// Without the rule (the pre-#1192 scan), the same world never finishes:
// this is the 11-17 stall, kept so the witness above proves the fix.
func TestDepartureTrashedAppHeldItBefore1192(t *testing.T) {
	x := newDR5Rig(t, dr5Options{})
	withTrashedHost(t, x)
	x.c.cfg.TrashRetired = nil
	doneA, doneB := x.run(t, 5*time.Minute, nil)
	if doneA != 0 {
		t.Fatalf("A finished at T+%s with no trash rule", doneA)
	}
	if doneB == 0 {
		t.Fatal("B did not finish")
	}
	if x.gone(t, x.edgesKey) {
		t.Fatal("A's edges file retired")
	}
}

// A trashed production app keeps its routes on every box, so it keeps the
// departure too: the shared rule (release.TrashRetired) says not retired.
func TestDepartureTrashedProductionAppStillHoldsIt(t *testing.T) {
	x := newDR5Rig(t, dr5Options{})
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err = release.SetProduction(ctx, x.store, priv, "bab", "g6x", true, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	withTrashedHost(t, x)
	x.c.cfg.TrashRetired = func(ctx context.Context, account, app string) (bool, error) {
		return release.TrashRetired(ctx, x.store, pub, account, app)
	}
	if doneA, _ := x.run(t, 5*time.Minute, nil); doneA != 0 {
		t.Fatalf("A finished at T+%s on a production app's host", doneA)
	}
	if x.gone(t, x.edgesKey) {
		t.Fatal("A's edges file retired")
	}
}

// A restore after the host was discharged, before the delete, keeps the
// departure: the rescan and the finalization gate read the marker again,
// and the host then waits like any other. The restore lands inside the
// discharge's own log call, so nothing of the scan runs before it.
func TestDepartureTrashedAppRestoredBeforeDelete(t *testing.T) {
	x := newDR5Rig(t, dr5Options{})
	withTrashedHost(t, x)
	restored := false
	logf := x.c.cfg.Logf
	x.c.cfg.Logf = func(f string, args ...any) {
		logf(f, args...)
		if !restored && strings.HasPrefix(f, "ha_departure_trashed ") {
			restored = true
			if err := release.RestoreApp(t.Context(), x.store, "bab", "g6x"); err != nil {
				t.Error(err)
			}
		}
	}
	doneA, _ := x.run(t, 5*time.Minute, nil)
	if !restored {
		t.Fatal("the host was never discharged, so the restore proves nothing")
	}
	if doneA != 0 {
		t.Fatalf("A finished at T+%s after its trashed host was restored", doneA)
	}
	if x.gone(t, x.edgesKey) {
		t.Fatal("A's edges file retired after the restore")
	}
}

// A restore that lands during the finalize, after the rescan discharged the
// host and while the edges read is in flight, is caught by the finalization
// gate (Astra R1 P2): the departure goes back to a walk and A's edges record
// stays. Removing the gate's trashed recheck fails this test.
func TestDepartureTrashedAppRestoredAtTheGate(t *testing.T) {
	x := newDR5Rig(t, dr5Options{})
	withTrashedHost(t, x)
	fired := false
	hooked := &dr5HookedStore{Store: x.store, key: x.edgesKey, hook: func() {
		if err := release.RestoreApp(t.Context(), x.store, "bab", "g6x"); err != nil {
			t.Error(err)
		}
		fired = true
	}}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return hooked, nil }
	doneA, _ := x.run(t, 5*time.Minute, nil)
	if !fired {
		t.Fatal("the finalize never read A's edges file")
	}
	if doneA != 0 || x.gone(t, x.edgesKey) {
		t.Fatalf("A finished at T+%s although its trashed host was restored before the delete", doneA)
	}
	if !slices.ContainsFunc(x.logs, func(l string) bool {
		return strings.HasPrefix(l, "ha_departure_unserved_revoked ") && strings.Contains(l, "host="+trashedHost)
	}) {
		t.Fatalf("the gate did not revoke the trashed host: %q", x.logs)
	}
	x.trashedUntouched(t)
}
