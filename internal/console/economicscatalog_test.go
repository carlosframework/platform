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
	// "0.0816" (review finding, Task 6 follow-up): the $/hour column must
	// render at full precision, not usd's %.2f — that rounds this exact
	// rate to $0.08 and would round anything under half a cent an hour to
	// $0.00, on the one page that is the operator's visual confirmation of
	// the price they just root-signed.
	for _, want := range []string{"m7g.large", "eu-west-1", "ami-0123456789abcdef0", "0.0816"} {
		if !strings.Contains(body, want) {
			t.Fatalf("/fleet/economics with a set catalog missing %q in:\n%s", want, body)
		}
	}
}

// TestEconomicsPageCatalogUnverifiable is the review finding this task's
// follow-up round exists for: an UNVERIFIABLE catalog object (wrong key,
// tampered bytes — anything ReadCatalog returns a non-nil error for, as
// opposed to a genuinely absent object) must never render the same
// empty-state copy as "no catalog configured" — that is an affirmative
// false claim to the one human who could otherwise notice a tampered price
// list. handleEconomics must keep degrading (a 200, not a 500) while
// saying so.
func TestEconomicsPageCatalogUnverifiable(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}

	// Not valid signedWrapper JSON at all — ReadCatalog must return a real
	// error here, not (nil, nil).
	if _, err := fx.rel.Put(context.Background(), release.CatalogKey, []byte("not a signed wrapper"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := release.ReadCatalog(context.Background(), fx.rel, fx.pub); err == nil {
		t.Fatal("ReadCatalog on a corrupt object returned no error — this test's premise is broken")
	}

	status, _, body := get(t, c, fx.ts.URL+"/fleet/economics")
	if status != http.StatusOK {
		t.Fatalf("/fleet/economics with an unverifiable catalog = %d, want 200 (degraded, not failed)", status)
	}
	if strings.Contains(body, "No catalog has been set yet.") {
		t.Fatal("/fleet/economics with an unverifiable catalog rendered the EMPTY-state copy — an affirmative false claim that nothing is configured")
	}
	if !strings.Contains(body, "could not be verified") {
		t.Fatalf("/fleet/economics with an unverifiable catalog missing the could-not-verify copy:\n%s", body)
	}
}

// catalogSetAtOf reads and formats fx's stored catalog's SetAt exactly the
// way the page's hidden form field would — server.go's catalogSetAtHidden
// and catalogSetAtLayout (economicspass.go), not reimplemented, so this
// test exercises the same read-back path the real form does.
func catalogSetAtOf(t *testing.T, fx *consoleFixture) string {
	t.Helper()
	cat, err := release.ReadCatalog(context.Background(), fx.rel, fx.pub)
	if err != nil {
		t.Fatal(err)
	}
	if cat == nil {
		return ""
	}
	return cat.SetAt.UTC().Format(catalogSetAtLayout)
}

// TestCatalogSaveLostUpdateGuard is the review finding's operator
// lost-update scenario, both directions: operator A loads the page
// (catalogSetAtOf captures what A's form would carry), operator B saves a
// change, and A's stale submission must be refused rather than silently
// replacing B's write wholesale — then, separately, a submission carrying
// the CURRENT set_at must succeed.
func TestCatalogSaveLostUpdateGuard(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	csrf := sessionToken(t, fx, c)
	ctx := context.Background()

	seed := &release.Catalog{Schema: 1, Rows: []release.CatalogRow{{
		Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large",
		Arch: "arm64", HourlyUSD: 0.08, AMI: "ami-seed", RootGB: 40,
	}}}
	if err := release.SetCatalog(ctx, fx.rel, fx.priv, seed, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	staleSetAt := catalogSetAtOf(t, fx) // what operator A's page would have carried

	// Operator B saves a change — SetAt moves on.
	bChange := &release.Catalog{Schema: 1, Rows: []release.CatalogRow{{
		Provider: "aws", Region: "us-east-1", InstanceType: "m7g.xlarge",
		Arch: "arm64", HourlyUSD: 0.16, AMI: "ami-b", RootGB: 80,
	}}}
	if err := release.SetCatalog(ctx, fx.rel, fx.priv, bChange, "operator-b@keymail.dev"); err != nil {
		t.Fatal(err)
	}

	// Direction 1: operator A submits with the STALE set_at — refused,
	// B's write survives untouched.
	aRows := `[{"provider":"aws","region":"eu-west-2","instance_type":"m7g.large","arch":"arm64","hourly_usd":0.09,"ami":"ami-a","root_gb":40}]`
	staleForm := url.Values{"csrf": {csrf}, "rows": {aRows}, "set_at": {staleSetAt}}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", staleForm); status != http.StatusConflict {
		t.Fatalf("stale catalog save = %d, want 409", status)
	}
	after, err := release.ReadCatalog(ctx, fx.rel, fx.pub)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Rows) != 1 || after.Rows[0].AMI != "ami-b" {
		t.Fatalf("catalog after a refused stale save = %+v, want B's write untouched", after)
	}

	// Direction 2: operator A reloads (picking up B's current set_at) and
	// resubmits — succeeds.
	freshSetAt := catalogSetAtOf(t, fx)
	freshForm := url.Values{"csrf": {csrf}, "rows": {aRows}, "set_at": {freshSetAt}}
	status, loc, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", freshForm)
	if status != http.StatusSeeOther || loc != "/fleet/economics" {
		t.Fatalf("fresh catalog save = %d -> %q, want 303 -> /fleet/economics", status, loc)
	}
	after, err = release.ReadCatalog(ctx, fx.rel, fx.pub)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Rows) != 1 || after.Rows[0].AMI != "ami-a" {
		t.Fatalf("catalog after a fresh save = %+v, want A's write to have landed", after)
	}
}

// TestCatalogSaveCreateAllowsEmptySetAt: the create case (no catalog exists
// yet) must not require a set_at at all — an empty hidden field, exactly
// what catalogSetAtHidden renders when .Catalog is nil, is legal.
func TestCatalogSaveCreateAllowsEmptySetAt(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	csrf := sessionToken(t, fx, c)
	form := url.Values{"csrf": {csrf}, "rows": {sampleCatalogRowsJSON(t)}, "set_at": {""}}
	status, loc, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", form)
	if status != http.StatusSeeOther || loc != "/fleet/economics" {
		t.Fatalf("create with empty set_at = %d -> %q, want 303 -> /fleet/economics", status, loc)
	}
}

// TestCatalogSaveRefusesEmptySetAtOverExisting: the mirror image — a form
// submitted with NO set_at (the create-case shape) against a store that
// now HAS a catalog must refuse as stale, not silently wholesale-replace
// it. This is the shape a stale page load produces when operator A's page
// was rendered before ANY catalog existed and operator B has since created
// one.
func TestCatalogSaveRefusesEmptySetAtOverExisting(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	csrf := sessionToken(t, fx, c)
	ctx := context.Background()

	seed := &release.Catalog{Schema: 1, Rows: []release.CatalogRow{{
		Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large",
		Arch: "arm64", HourlyUSD: 0.08, AMI: "ami-seed", RootGB: 40,
	}}}
	if err := release.SetCatalog(ctx, fx.rel, fx.priv, seed, "operator-b@keymail.dev"); err != nil {
		t.Fatal(err)
	}

	form := url.Values{"csrf": {csrf}, "rows": {sampleCatalogRowsJSON(t)}, "set_at": {""}}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/catalog", form); status != http.StatusConflict {
		t.Fatalf("empty-set_at save over an existing catalog = %d, want 409", status)
	}
	after, err := release.ReadCatalog(ctx, fx.rel, fx.pub)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Rows) != 1 || after.Rows[0].AMI != "ami-seed" {
		t.Fatalf("catalog after a refused empty-set_at save = %+v, want the seeded write untouched", after)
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
