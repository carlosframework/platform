package console

// Hunt H3-M6, the place route (round 2, Astra P1-1 and Fable P1): `carlos
// apps place` re-homes every existing record of an app onto the target's
// storage. Onto a fleet, the fleet box's first wake restores the fleet
// bucket's prefix for the host; back home, the home bucket's. Both
// directions ask the shared data-transfer rule before any write.

import (
	"context"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

func placeWhat(app, place string) string { return app + "'s instances can't move to " + place }

// placeFixture is leftoverFixture on a home console (region ""), with
// fleet eleven, and the owner's token (place is owner-only).
func h3m6PlaceFixture(t *testing.T, code string) (*leftoverFx, string) {
	t.Helper()
	fx := leftoverFixture(t, code)
	fx.srv.cfg.Region = ""
	m := titoManifest()
	m.Regions, m.Pool = nil, ""
	enableInstances(t, fx.consoleFixture, "titogo", m)
	if status, body := postJSON(t, fx.ts.URL+"/api/cli/fleets/bab/new",
		map[string]string{"name": "eleven", "bucket": "eleven-fleet-data"}, fx.token); status != http.StatusOK {
		t.Fatalf("create fleet = %d %v", status, body)
	}
	return fx, cliToken(t, fx.consoleFixture, "paul@keymail.dev", code+"-owner")
}

func h3m6Place(t *testing.T, fx *leftoverFx, owner, target string) (int, map[string]any) {
	t.Helper()
	return postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/place", map[string]string{"target": target}, owner)
}

func acmeRegion(t *testing.T, fx *leftoverFx) string {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	return rec.Region
}

func createAcme(t *testing.T, fx *leftoverFx) {
	t.Helper()
	if c, _, out := rawReq(t, http.MethodPost, instancesURL(fx.consoleFixture, "bab", "titogo"), fx.token,
		`{"host":"acme.go.tito.io"}`); c != http.StatusCreated {
		t.Fatalf("create = %d %s", c, out)
	}
}

// Onto a fleet: the fleet's bucket is out of sight, so with the history
// not active the place is refused before any write, the app's placement
// and the record's region left as they were.
func TestH3M6PlaceOntoAFleetIsRefused(t *testing.T) {
	fx, owner := h3m6PlaceFixture(t, "code-h3m6-place-fleet")
	createAcme(t, fx) // home, in sight, checked clean
	status, body := h3m6Place(t, fx, owner, "fleet/eleven")
	want := msgPlaceUnchecked("titogo", "fleet eleven", "acme.go.tito.io")
	if status != http.StatusConflict || body["error"] != want {
		t.Fatalf("place = %d %v, want 409 %q", status, body, want)
	}
	if r := acmeRegion(t, fx); r != "" {
		t.Fatalf("a refused place re-homed the record to %q", r)
	}
	if p, _, err := fx.st.appPlacementRow(context.Background(), OpsAccountID, "titogo"); err != nil || p != "" {
		t.Fatalf("a refused place wrote the placement %q (%v)", p, err)
	}
}

// Back home: the home bucket is in sight, so a deleted record's replica
// under the host refuses the unplace, and a clean one admits it.
func TestH3M6UnplaceBackHomeIsChecked(t *testing.T) {
	fx, owner := h3m6PlaceFixture(t, "code-h3m6-place-home")
	// Put acme on the fleet the way a console with no data bucket would,
	// which checks nothing (the box owner binding's case).
	bucket := fx.srv.cfg.HibernateBucket
	fx.srv.cfg.HibernateBucket = ""
	createAcme(t, fx)
	if status, body := h3m6Place(t, fx, owner, "fleet/eleven"); status != http.StatusOK {
		t.Fatalf("place with no data bucket = %d %v", status, body)
	}
	fx.srv.cfg.HibernateBucket = bucket
	if r := acmeRegion(t, fx); r != "fleet/eleven" {
		t.Fatalf("record region = %q", r)
	}
	fx.leaveReplica(t, "acme.go.tito.io") // another record's, deleted
	status, body := h3m6Place(t, fx, owner, "")
	want := msgTransferHeld(placeWhat("titogo", "the home region"), "acme.go.tito.io", "the home region")
	if status != http.StatusConflict || body["error"] != want {
		t.Fatalf("unplace = %d %v, want 409 %q", status, body, want)
	}
	if r := acmeRegion(t, fx); r != "fleet/eleven" {
		t.Fatalf("a refused unplace re-homed the record to %q", r)
	}
}

func TestH3M6UnplaceOntoACleanHomeIsAdmitted(t *testing.T) {
	fx, owner := h3m6PlaceFixture(t, "code-h3m6-place-clean")
	bucket := fx.srv.cfg.HibernateBucket
	fx.srv.cfg.HibernateBucket = ""
	createAcme(t, fx)
	if status, body := h3m6Place(t, fx, owner, "fleet/eleven"); status != http.StatusOK {
		t.Fatalf("place = %d %v", status, body)
	}
	fx.srv.cfg.HibernateBucket = bucket
	if status, body := h3m6Place(t, fx, owner, ""); status != http.StatusOK {
		t.Fatalf("unplace onto a clean home = %d %v, want 200", status, body)
	}
	if r := acmeRegion(t, fx); r != "" {
		t.Fatalf("record region = %q, want home", r)
	}
}

// An app with no data-kind record places as before.
func TestH3M6PlaceWithNoDataRecordIsAdmitted(t *testing.T) {
	fx, owner := h3m6PlaceFixture(t, "code-h3m6-place-empty")
	if status, body := h3m6Place(t, fx, owner, "fleet/eleven"); status != http.StatusOK {
		t.Fatalf("place = %d %v, want 200", status, body)
	}
}
