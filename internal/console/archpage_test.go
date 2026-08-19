package console

// The /fleet/architecture page (archpage.go): its gate, its honest empty
// state, and its refresh door. What these tests own is the DOOR's shape —
// who may see the page at all, what it says when it has never had an
// inventory, and that the refresh button cannot be driven from another
// site. The graph itself is proven in archgraph_test.go and the drawing in
// archlayout_test.go.

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/infraview"
)

// TestFleetOperatorOnly's shape against /fleet/architecture: signed out,
// signed in but not an operator, and a revoked operator all get the exact
// 404 an unrouted path gets — byte-identical, so the route's existence is
// not probeable.
func TestArchitectureOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)

	out := newBrowser(t)
	ghostStatus, _, ghost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if ghostStatus != http.StatusNotFound {
		t.Fatalf("sanity: missing route = %d", ghostStatus)
	}
	if st, _, body := get(t, out, fx.ts.URL+"/fleet/architecture"); st != http.StatusNotFound || body != ghost {
		t.Fatalf("signed-out = %d %q, want the same 404 as a missing route", st, body)
	}
	owner := signInPaul(t, fx)
	if st, _, body := get(t, owner, fx.ts.URL+"/fleet/architecture"); st != http.StatusNotFound || body != ghost {
		t.Fatalf("non-operator = %d %q, want the same 404", st, body)
	}
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	st, _, body := get(t, owner, fx.ts.URL+"/fleet/architecture")
	if st != 200 || !strings.Contains(body, "archsvg") {
		t.Fatalf("operator view = %d, want 200 with the diagram:\n%s", st, body)
	}
	if err := fx.st.SetOperator("paul@keymail.dev", false); err != nil {
		t.Fatal(err)
	}
	if st, _, body := get(t, owner, fx.ts.URL+"/fleet/architecture"); st != http.StatusNotFound || body != ghost {
		t.Fatalf("revoked = %d %q, want the same 404", st, body)
	}
}

// The refresh door's gate is the page's, and a wrong-method request is
// byte-identical to a missing route: a "POST /path" registration would
// answer a GET with 405 + Allow, which leaks that the route exists.
func TestArchitectureRefreshOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)

	out := newBrowser(t)
	ghostStatus, _, ghost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if ghostStatus != http.StatusNotFound {
		t.Fatalf("sanity: missing route = %d", ghostStatus)
	}
	if st, _, body := postForm(t, out, fx.ts.URL+"/fleet/architecture/refresh", url.Values{}); st != http.StatusNotFound || body != ghost {
		t.Fatalf("signed-out refresh = %d %q, want the same 404 as a missing route", st, body)
	}
	c := signInPaul(t, fx)
	if st, _, body := postForm(t, c, fx.ts.URL+"/fleet/architecture/refresh", url.Values{}); st != http.StatusNotFound || body != ghost {
		t.Fatalf("non-operator refresh = %d %q, want the same 404", st, body)
	}
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	// A GET on the door is a missing route too, for the same reason.
	if st, _, body := get(t, c, fx.ts.URL+"/fleet/architecture/refresh"); st != http.StatusNotFound || body != ghost {
		t.Fatalf("GET on the refresh door = %d %q, want the same 404", st, body)
	}
}

// With no inventory ever taken, the page still renders and says WHICH of
// the three states it is in — never a confident "no resources".
func TestArchitecturePageWithoutInventory(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	st, _, body := get(t, c, fx.ts.URL+"/fleet/architecture")
	if st != 200 {
		t.Fatalf("= %d, want 200", st)
	}
	if !strings.Contains(body, "No inventory has been taken yet") {
		t.Errorf("page must name the never-taken state:\n%s", body)
	}
	if strings.Contains(body, "no resources") {
		t.Errorf("page must not claim an empty estate it never read")
	}
}

// A deployment whose inventory grant was refused says so in those words —
// the second of the three states, and the one that must never be rendered
// as "nothing here".
func TestArchitecturePageUngranted(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fx.srv.infraDisabled.Store(true)

	st, _, body := get(t, c, fx.ts.URL+"/fleet/architecture")
	if st != 200 {
		t.Fatalf("= %d, want 200", st)
	}
	if !strings.Contains(body, "no infrastructure read grant") {
		t.Errorf("page must name the ungranted state:\n%s", body)
	}
	if strings.Contains(body, "No inventory has been taken yet") {
		t.Errorf("ungranted must not be reported as never-taken")
	}
}

// The refresh door: CSRF-checked, single-flighted, and it writes an
// inventory the page then reads back.
func TestArchitectureRefreshDoor(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	called := 0
	fx.srv.inventory = func(ctx context.Context) (infraview.Inventory, error) {
		called++
		return infraview.Inventory{Provider: "aws", Account: "123456789012", TakenAt: time.Now().UTC()}, nil
	}

	// No CSRF token: refused, and the pass must not have run.
	st, _, _ := postForm(t, c, fx.ts.URL+"/fleet/architecture/refresh", url.Values{})
	if st != http.StatusForbidden {
		t.Fatalf("no-CSRF refresh = %d, want 403", st)
	}
	if called != 0 {
		t.Fatalf("a refused refresh must not run the pass")
	}

	// With the token: runs once and redirects back to the page.
	csrf := sessionToken(t, fx, c)
	st, loc, body := postForm(t, c, fx.ts.URL+"/fleet/architecture/refresh", url.Values{"csrf": {csrf}})
	if st != http.StatusSeeOther || loc != "/fleet/architecture" {
		t.Fatalf("refresh = %d -> %q, want 303 back to the page:\n%s", st, loc, body)
	}
	if called != 1 {
		t.Fatalf("pass ran %d times, want 1", called)
	}

	// And the page now reports the estate rather than one of the three
	// missing states.
	st, _, body = get(t, c, fx.ts.URL+"/fleet/architecture")
	if st != 200 || !strings.Contains(body, "123456789012") {
		t.Fatalf("page after refresh = %d, want the inventoried account:\n%s", st, body)
	}
	if strings.Contains(body, "No inventory has been taken yet") {
		t.Errorf("page still claims no inventory after a successful refresh")
	}
}

// The refresh door does NOT clear the auth latch: a deployment with no IAM
// grant gets the same honest answer however many times the button is
// pressed, rather than a fresh AWS attempt per click.
func TestArchitectureRefreshKeepsLatch(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	called := 0
	fx.srv.inventory = func(ctx context.Context) (infraview.Inventory, error) {
		called++
		return infraview.Inventory{}, nil
	}
	fx.srv.infraDisabled.Store(true)

	csrf := sessionToken(t, fx, c)
	st, loc, body := postForm(t, c, fx.ts.URL+"/fleet/architecture/refresh", url.Values{"csrf": {csrf}})
	if st != http.StatusSeeOther || loc != "/fleet/architecture" {
		t.Fatalf("refresh = %d -> %q, want 303 back to the page:\n%s", st, loc, body)
	}
	if called != 0 {
		t.Fatalf("a latched-off deployment must not call the provider (called %d)", called)
	}
	if !fx.srv.infraDisabled.Load() {
		t.Errorf("the refresh door cleared the auth latch")
	}
	if fx.srv.infraRefreshing.Load() {
		t.Errorf("the single-flight latch was left set after the door returned")
	}
}

// The deployment bucket reaches the graph through Config, not the
// environment: a console configured with one draws the box -> bucket edge
// the spec mandates.
func TestArchitectureDrawsConfiguredBucket(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Bucket = "carlos-deploy-fixture"

	st, _, body := get(t, c, fx.ts.URL+"/fleet/architecture")
	if st != 200 {
		t.Fatalf("= %d, want 200", st)
	}
	if !strings.Contains(body, "carlos-deploy-fixture") {
		t.Errorf("the configured deployment bucket is not drawn:\n%s", body)
	}
}

// A read that failed is SAID on the page. An empty Boxes section with
// nothing beside it would read as "this deployment has no boxes" — the one
// claim a page whose registry read just failed must not make.
func TestArchitectureNamesAFailedRead(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Registry = filepath.Join(t.TempDir(), "no-such-dir", "registry.db")

	st, _, body := get(t, c, fx.ts.URL+"/fleet/architecture")
	if st != 200 {
		t.Fatalf("= %d, want 200 — a failed registry read costs its section, not the page", st)
	}
	if !strings.Contains(body, "Reads that failed") || !strings.Contains(body, "route registry could not be opened") {
		t.Errorf("the failed registry read is not named on the page:\n%s", body)
	}
}
