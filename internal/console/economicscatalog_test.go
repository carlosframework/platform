package console

// The instance-type catalog write door (private-instances spec, Task 6):
// POST /fleet/economics/catalog. Tested here in the order they'd hurt if
// lost: the operator gate (byte-identical 404 for a non-operator, matching
// TestScenarioSaveGateAndValidation's shape), CSRF enforcement, bad-row
// validation refusing before anything is written, the happy path landing a
// root-signed release.Catalog readable back through ReadCatalog, and the
// no-signing-key deployment refusing with 503 rather than a confusing
// internal error.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func sampleCatalogRowsJSON(t *testing.T) string {
	t.Helper()
	rows := []release.CatalogRow{{
		Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large",
		Arch: "arm64", HourlyUSD: 0.0816, AMI: "ami-0123456789abcdef0", RootGB: 40,
	}}
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestCatalogSaveOperatorOnly pins the gate order (session -> IsOperator ->
// byte-identical 404, matching TestScenarioSaveGateAndValidation) BEFORE
// CSRF is ever checked — a signed-in non-operator gets the same 404 an
// unknown route gets, not a CSRF rejection that would confirm the route
// exists.
func TestCatalogSaveOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)

	out := newBrowser(t)
	ghostStatus, _, ghostBody := get(t, out, fx.ts.URL+"/this-route-does-not-exist")

	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	form := url.Values{"csrf": {csrf}, "rows": {sampleCatalogRowsJSON(t)}}

	// Signed in, owns kass, but not an operator.
	if status, _, body := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", form); status != ghostStatus || body != ghostBody {
		t.Fatalf("non-operator catalog save = %d %q, want the same 404 as a missing route (%d %q)", status, body, ghostStatus, ghostBody)
	}
	if _, _, err := fx.rel.Get(context.Background(), release.CatalogKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a non-operator catalog save wrote the catalog object anyway")
	}

	// Signed out entirely: same byte-identical 404.
	if status, _, body := postForm(t, out, fx.ts.URL+"/fleet/economics/catalog", form); status != ghostStatus || body != ghostBody {
		t.Fatalf("signed-out catalog save = %d %q, want the same 404 as a missing route (%d %q)", status, body, ghostStatus, ghostBody)
	}
}

// TestCatalogSaveCSRFEnforced: an operator with a wrong/missing csrf token
// is refused 403, past the operator gate.
func TestCatalogSaveCSRFEnforced(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"csrf": {"not-the-real-token"}, "rows": {sampleCatalogRowsJSON(t)}}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", form); status != http.StatusForbidden {
		t.Fatalf("catalog save with a bad csrf token = %d, want 403", status)
	}
	if _, _, err := fx.rel.Get(context.Background(), release.CatalogKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a CSRF-rejected catalog save wrote the catalog object anyway")
	}
}

// TestCatalogSaveValidatesAndWrites: bad rows are refused 4xx with nothing
// written; valid rows land a root-signed catalog readable back through
// ReadCatalog, actor recorded from the session address.
func TestCatalogSaveValidatesAndWrites(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	csrf := sessionToken(t, fx, c)

	// Bad JSON: a 4xx, nothing written.
	badJSONForm := url.Values{"csrf": {csrf}, "rows": {"{not valid json"}}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", badJSONForm); status < 400 || status >= 500 {
		t.Fatalf("bad rows JSON = %d, want 4xx", status)
	}

	// Valid JSON, invalid row (zero hourly_usd): a 4xx, nothing written.
	badRow := `[{"provider":"aws","region":"eu-west-1","instance_type":"m7g.large","arch":"arm64","hourly_usd":0,"ami":"ami-1","root_gb":40}]`
	badRowForm := url.Values{"csrf": {csrf}, "rows": {badRow}}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", badRowForm); status < 400 || status >= 500 {
		t.Fatalf("invalid row (hourly_usd=0) = %d, want 4xx", status)
	}
	if _, _, err := fx.rel.Get(context.Background(), release.CatalogKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a rejected catalog save (bad row) wrote the catalog object anyway")
	}

	// Happy path.
	okForm := url.Values{"csrf": {csrf}, "rows": {sampleCatalogRowsJSON(t)}}
	status, loc, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", okForm)
	if status != http.StatusSeeOther || loc != "/fleet/economics" {
		t.Fatalf("valid catalog save = %d -> %q, want 303 -> /fleet/economics", status, loc)
	}

	cat, err := release.ReadCatalog(context.Background(), fx.rel, fx.pub)
	if err != nil {
		t.Fatalf("ReadCatalog after save: %v", err)
	}
	if cat == nil || len(cat.Rows) != 1 || cat.Rows[0].InstanceType != "m7g.large" {
		t.Fatalf("catalog after save = %+v", cat)
	}
	if cat.Actor != "paul@keymail.dev" {
		t.Fatalf("catalog actor = %q, want the signed-in operator's address", cat.Actor)
	}
}

// TestEconomicsPageRendersCatalog: GET /fleet/economics renders the
// currently-set catalog's rows — the "GET renders in the economics page"
// half of the brief, proven end to end through a real SetCatalog write
// rather than a hand-built page struct.
func TestEconomicsPageRendersCatalog(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}

	// Nothing set yet: the empty state, no table.
	status, _, body := get(t, c, fx.ts.URL+"/fleet/economics")
	if status != http.StatusOK {
		t.Fatalf("/fleet/economics = %d, want 200", status)
	}
	if !strings.Contains(body, "No catalog has been set yet.") {
		t.Fatalf("/fleet/economics with no catalog missing the empty-state copy:\n%s", body)
	}

	cat := &release.Catalog{Schema: 1, Rows: []release.CatalogRow{{
		Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large",
		Arch: "arm64", HourlyUSD: 0.0816, AMI: "ami-0123456789abcdef0", RootGB: 40,
	}}}
	if err := release.SetCatalog(context.Background(), fx.rel, fx.priv, cat, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}

	status, _, body = get(t, c, fx.ts.URL+"/fleet/economics")
	if status != http.StatusOK {
		t.Fatalf("/fleet/economics = %d, want 200", status)
	}
	for _, want := range []string{"m7g.large", "eu-west-1", "ami-0123456789abcdef0"} {
		if !strings.Contains(body, want) {
			t.Fatalf("/fleet/economics with a set catalog missing %q in:\n%s", want, body)
		}
	}
}

// TestCatalogSaveNoSigningKeyDisabled: a deployment with no CARLOS_RELEASE_KEY
// (cfg.Key nil) refuses catalog writes 503, the same shape handlePromote
// uses for a promote with no key — the catalog is root-signed, not a plain
// bucket write like the scenario/bill objects.
func TestCatalogSaveNoSigningKeyDisabled(t *testing.T) {
	fx := newConsoleFixtureKeyed(t, false)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	csrf := sessionToken(t, fx, c)
	form := url.Values{"csrf": {csrf}, "rows": {sampleCatalogRowsJSON(t)}}
	status, _, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", form)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("catalog save with no signing key = %d, want 503", status)
	}
	if _, _, err := fx.rel.Get(context.Background(), release.CatalogKey); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a catalog save on a keyless deployment wrote the catalog object anyway")
	}
}
