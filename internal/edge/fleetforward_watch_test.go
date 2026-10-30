package edge

// Fleet public routes, whole-branch review round 1, finding 1: every change
// to a row's routing identity or to an input of fleet admission reaches the
// serving map through the edge's own watcher (Watch's 2s Fingerprint poll),
// never only through an explicit Reload. Each test writes with the
// production registry writers (PutForward, DeleteForward, UpsertFleet, Upsert)
// and calls no Reload after its watcher starts: convergence is the watcher's.

import (
	"database/sql"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// watchConvergeBound is how long a test waits for the watcher: the 2s poll
// and a reload, with room for a loaded machine.
const watchConvergeBound = 12 * time.Second

// startWatch runs hub's watcher until the test ends.
func startWatch(t *testing.T, hub *Edge) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); hub.Watch(stop) }()
	t.Cleanup(func() { close(stop); <-done })
}

// servedByBox reports whether host answers through the fleet as box-1.
func servedByBox(t *testing.T, hubURL string, hub *Edge, host string) bool {
	t.Helper()
	if !hub.Allowed(host) {
		return false
	}
	resp, body := fwdDo(t, hubURL, "GET", host, "/", "", nil)
	return resp.StatusCode == 200 && string(body) == "box-1"
}

// waitServed waits for host's service to become want, failing with what when
// the watcher does not get there within watchConvergeBound.
func waitServed(t *testing.T, hubURL string, hub *Edge, host string, want bool, what string) {
	t.Helper()
	deadline := time.Now().Add(watchConvergeBound)
	for {
		if servedByBox(t, hubURL, hub, host) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %s served = %v after %s, want %v (the watcher never reloaded)", what, host, !want, watchConvergeBound, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// baselineWatch starts hub's watcher and returns once it has reloaded at
// least once after starting: a fresh accountless fleet hand row, written
// after the watcher started, is served. A change written after this returns
// is one the watcher must notice by its fingerprint, not by its first tick.
func baselineWatch(t *testing.T, hubURL string, hub *Edge) {
	t.Helper()
	startWatch(t, hub)
	sentinel := registry.Route{Host: "sentinel.example.com", Kind: "instance", Status: "ready", Region: registry.PlacementTarget("home")}
	if err := hub.reg.Upsert(sentinel); err != nil {
		t.Fatal(err)
	}
	waitServed(t, hubURL, hub, sentinel.Host, true, "the watcher's baseline")
}

// rowidOf is host's rowid in the registry file at path.
func rowidOf(t *testing.T, path, host string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var id int64
	if err := db.QueryRow(`SELECT rowid FROM routes WHERE host = ?`, host).Scan(&id); err != nil {
		t.Fatalf("rowid of %s: %v", host, err)
	}
	return id
}

// (c) A fleet owner change converges: the forward row of the old owner's
// account stops being served when the fleet passes to another account, and
// is served again when it passes back.
func TestWatchConvergesAFleetOwnerChange(t *testing.T) {
	const host = "shop.example.com"
	hubURL, hub, _ := forwardHubAndBox(t, []registry.Route{forwardRow(host, "home", fwdOwner)}, nil, namedHandler("box-1"))
	if !servedByBox(t, hubURL, hub, host) {
		t.Fatalf("fixture: %s not served before the owner change", host)
	}
	baselineWatch(t, hubURL, hub)

	if err := hub.reg.UpsertFleet(registry.Fleet{Name: "home", Account: fwdOther, Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	waitServed(t, hubURL, hub, host, false, "fleet home passed to another account")

	if err := hub.reg.UpsertFleet(registry.Fleet{Name: "home", Account: fwdOwner, Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	waitServed(t, hubURL, hub, host, true, "fleet home passed back")
}

// (a) An account-only correction converges (the finding's first scenario):
// the fleet passes to another account, the watcher refuses the old account's
// forward row, and the forward phase's PutForward then corrects only the
// row's Account (an in-place conflict update, rowid and every other
// fingerprinted column unchanged). The new owner's row is served.
func TestWatchConvergesAForwardRowsAccountCorrection(t *testing.T) {
	const host = "shop.example.com"
	hubURL, hub, _ := forwardHubAndBox(t, []registry.Route{forwardRow(host, "home", fwdOwner)}, nil, namedHandler("box-1"))
	baselineWatch(t, hubURL, hub)

	if err := hub.reg.UpsertFleet(registry.Fleet{Name: "home", Account: fwdOther, Bucket: "home-data"}); err != nil {
		t.Fatal(err)
	}
	waitServed(t, hubURL, hub, host, false, "fleet home passed to another account")

	before := rowidOf(t, hub.reg.Path(), host)
	if err := hub.reg.PutForward(forwardRow(host, "home", fwdOther)); err != nil {
		t.Fatal(err)
	}
	if after := rowidOf(t, hub.reg.Path(), host); after != before {
		t.Fatalf("PutForward moved %s from rowid %d to %d; the test needs the in-place update", host, before, after)
	}
	waitServed(t, hubURL, hub, host, true, "the forward row's account corrected to the new owner")
}

// (b) A forward host replaced by another reusing its rowid converges (the
// finding's second scenario): DeleteForward of the highest-rowid row and
// PutForward of another hostname with the same declared fields, before the
// next poll. SQLite gives the new row the old one's rowid. The old name is
// retired and the new one served.
func TestWatchRetiresAForwardHostReplacedOnItsRowid(t *testing.T) {
	const old, next = "old.example.com", "new.example.com"
	hubURL, hub, _ := forwardHubAndBox(t, nil, nil, namedHandler("box-1"))
	startWatch(t, hub)
	// Written after the watcher started, and served once it has reloaded: the
	// old row is in the watcher's baseline and holds the highest rowid.
	if err := hub.reg.PutForward(forwardRow(old, "home", fwdOwner)); err != nil {
		t.Fatal(err)
	}
	waitServed(t, hubURL, hub, old, true, "the old forward row")

	oldID := rowidOf(t, hub.reg.Path(), old)
	if deleted, err := hub.reg.DeleteForward(old); err != nil || !deleted {
		t.Fatalf("DeleteForward(%s) = %v, %v", old, deleted, err)
	}
	if err := hub.reg.PutForward(forwardRow(next, "home", fwdOwner)); err != nil {
		t.Fatal(err)
	}
	if id := rowidOf(t, hub.reg.Path(), next); id != oldID {
		t.Fatalf("the new row took rowid %d, not the old row's %d; the test needs the reuse", id, oldID)
	}
	waitServed(t, hubURL, hub, next, true, "the replacement forward host")
	waitServed(t, hubURL, hub, old, false, "the retired forward host")
}
