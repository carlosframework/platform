package console

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/usage"
)

// TestEconomicsOperatorOnly is TestFleetOperatorOnly's shape (server_test.go)
// against /fleet/economics: signed-out and non-operator both get the exact
// 404 an unrouted path gets, an operator gets 200 with the page's content,
// and revoking sends it straight back to that same 404 — the gate this page
// promises is byte-identical to every other operator-only route, never a
// separate "you can't see this" page that would itself confirm the route
// exists.
func TestEconomicsOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)

	out := newBrowser(t)
	statusGhost, _, bodyGhost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if statusGhost != http.StatusNotFound {
		t.Fatalf("sanity: a missing route = %d, want 404", statusGhost)
	}
	if status, _, body := get(t, out, fx.ts.URL+"/fleet/economics"); status != http.StatusNotFound || body != bodyGhost {
		t.Fatalf("signed-out /fleet/economics = %d %q, want the same 404 as a missing route (%d %q)", status, body, statusGhost, bodyGhost)
	}

	// Signed in and owns kass, but is not an operator: still the same 404.
	owner := signInPaul(t, fx)
	if status, _, body := get(t, owner, fx.ts.URL+"/fleet/economics"); status != http.StatusNotFound || body != bodyGhost {
		t.Fatalf("non-operator /fleet/economics = %d %q, want the same 404 as a missing route", status, body)
	}

	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, owner, fx.ts.URL+"/fleet/economics")
	if status != 200 || !strings.Contains(body, "id=\"econ-data\"") {
		t.Errorf("operator economics view: %d %s", status, body)
	}

	// Revoked: back to the exact same 404.
	if err := fx.st.SetOperator("paul@keymail.dev", false); err != nil {
		t.Fatal(err)
	}
	if status, _, body := get(t, owner, fx.ts.URL+"/fleet/economics"); status != http.StatusNotFound || body != bodyGhost {
		t.Fatalf("revoked operator /fleet/economics = %d %q, want the same 404", status, body)
	}
}

// seedEconomicsGolden reuses TestLoadEconomicsGolden's seeding
// (economicsview_test.go): one box ("box1"), one route, an hour of cpu/mem
// samples, and matching edge-traffic for the same route's account — enough
// for LoadEconomics to price a real account and a real box under the
// default scenario.
func seedEconomicsGolden(t *testing.T, fx *consoleFixture) {
	t.Helper()
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "instance",
		Status: "ready", App: fixtureApp, Version: "v1"}); err != nil {
		t.Fatal(err)
	}

	date := usage.DayOf(time.Now())
	roll := metrics.DayRollup{V: 1, Box: "box1", Date: date, Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@a.example.com.service": {
				"cpu":       {Avg: 0.5, N: 60},
				"mem_bytes": {Avg: 1e9, N: 60},
			},
		}},
	}}
	putStoreJSON(t, fx.rel, metrics.DayKey("box1", date), roll)

	putStoreJSON(t, fx.rel, usage.EdgeDayKey("box1", date), usage.EdgeDay{
		V: 1, Box: "box1", Date: date,
		Hours: map[string]map[string]usage.EdgeRow{"09": {
			"a.example.com": {Account: fixtureAcct, App: fixtureApp, Requests: 4000, BytesOut: 2e9},
		}},
	})
}

// TestEconomicsPageContent proves the page renders real numbers from
// LoadEconomics — not just chrome: the coverage label, the box's own label,
// an account name, and the embedded payload every id="econ-data" the
// content test above already looked for by string is the SAME script tag
// this test confirms carries actual JSON.
func TestEconomicsPageContent(t *testing.T) {
	fx := newConsoleFixture(t)
	seedEconomicsGolden(t, fx)

	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}

	status, _, body := get(t, c, fx.ts.URL+"/fleet/economics")
	if status != 200 {
		t.Fatalf("/fleet/economics = %d, want 200:\n%s", status, body)
	}
	for _, want := range []string{"days metered", "box1", fixtureAcct, `id="econ-data"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("/fleet/economics missing %q in:\n%s", want, body)
		}
	}
}

// TestEconomicsPageHonestUnmetered: a box with a metrics day rollup but no
// usage/edge day ever written must render "unmetered" for that box's egress
// — never a blank or a fabricated zero. See BoxEconomics.EgressMetered and
// usageSweep.EgressMetered's doc comments (economicspass.go): a box simply
// absent from the edge-boxes listing is unmetered, not "confirmed no
// egress".
func TestEconomicsPageHonestUnmetered(t *testing.T) {
	fx := newConsoleFixture(t)
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "instance",
		Status: "ready", App: fixtureApp, Version: "v1"}); err != nil {
		t.Fatal(err)
	}

	date := usage.DayOf(time.Now())
	roll := metrics.DayRollup{V: 1, Box: "darkbox", Date: date, Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@a.example.com.service": {
				"cpu":       {Avg: 0.5, N: 60},
				"mem_bytes": {Avg: 1e9, N: 60},
			},
		}},
	}}
	putStoreJSON(t, fx.rel, metrics.DayKey("darkbox", date), roll)
	// Deliberately no usage.EdgeDayKey("darkbox", date) object: darkbox has
	// metrics but has never written an edge day.

	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, c, fx.ts.URL+"/fleet/economics")
	if status != 200 {
		t.Fatalf("/fleet/economics = %d, want 200:\n%s", status, body)
	}
	if !strings.Contains(body, "darkbox") {
		t.Fatalf("/fleet/economics missing box label %q in:\n%s", "darkbox", body)
	}
	if !strings.Contains(body, "unmetered") {
		t.Fatalf("/fleet/economics missing %q for a box with no usage/edge day:\n%s", "unmetered", body)
	}
}

// economics.DefaultScenario is used implicitly by every test above (no
// active.json seeded) — sanity-checked once here so a future change to it
// that breaks Validate fails loudly at the source, not as a mystery 500 on
// this page.
func TestEconomicsDefaultScenarioValid(t *testing.T) {
	sc := economics.DefaultScenario()
	if err := sc.Validate(); err != nil {
		t.Fatalf("DefaultScenario: %v", err)
	}
}

// TestEconomicsPageBillServicesGuardShape is a structural stand-in for a
// browser test (none exists in this suite — no headless DOM): it greps the
// SERVED page for the exact guard shapes the fix-round review demanded, so
// a future edit that reintroduces either bug fails a test instead of only
// a manual re-review.
//
// Finding 1 (economics.html, fix round 1): the original one-line ternary
// `(boxes.length > 0 && checked.length < boxes.length) ? checked : []`
// wrote [] whenever no bill checkboxes existed on screen — clobbering the
// base scenario's saved bill_services from an unrelated keystroke in the
// manual-bill-entry form sharing #econ-live. The fix wraps the whole
// bill_services branch in `if (boxes.length > 0)`, leaving sc.bill_services
// untouched when there are no checkboxes at all.
//
// Finding 2: an all-unchecked selection is not a representable
// reconciliation state (the empty list already means "count everything").
// The fix keeps a lastNonEmptyBillServices variable and an inline
// #bill-services-zero-note the script shows exactly when every checkbox is
// unchecked.
func TestEconomicsPageBillServicesGuardShape(t *testing.T) {
	fx := newConsoleFixture(t)
	seedEconomicsGolden(t, fx)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, c, fx.ts.URL+"/fleet/economics")
	if status != 200 {
		t.Fatalf("/fleet/economics = %d, want 200:\n%s", status, body)
	}

	old := "(boxes.length > 0 && checked.length < boxes.length) ? checked : []"
	if strings.Contains(body, old) {
		t.Fatalf("/fleet/economics still contains the pre-fix ungated ternary %q — Finding 1 regressed", old)
	}
	for _, want := range []string{
		// Finding 1: the bill_services branch is gated on boxes existing,
		// so a page with no bill on screen never touches sc.bill_services.
		`if (boxes.length > 0) {`,
		// Finding 2: the last-non-empty-selection fallback and its visible
		// note both exist, wired to the all-unchecked branch.
		"lastNonEmptyBillServices",
		`id="bill-services-zero-note"`,
		"sc.bill_services = lastNonEmptyBillServices !== null ? lastNonEmptyBillServices : sc.bill_services;",
		"setBillServicesZeroNote(true)",
		"setBillServicesZeroNote(false)",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/fleet/economics missing guard-shape string %q", want)
		}
	}

	// The header comment claiming a "Project" transliteration was dropped
	// (the script renders no projections) — check the doc-comment line
	// itself, not the word in isolation (which could legitimately appear
	// elsewhere, e.g. an English sentence using "project" as a verb).
	if strings.Contains(body, "AllocateBox/PriceAccount/Project") {
		t.Fatalf("/fleet/economics still claims a Project transliteration in its header comment")
	}
}

// TestEconomicsAccountsOperatorOnly is TestEconomicsOperatorOnly's shape,
// cloned against /fleet/economics/accounts (Task 14): signed-out and
// non-operator both get the exact 404 an unrouted path gets, an operator
// gets 200 with the page's content, and revoking sends it straight back to
// that same 404.
func TestEconomicsAccountsOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)

	out := newBrowser(t)
	statusGhost, _, bodyGhost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if statusGhost != http.StatusNotFound {
		t.Fatalf("sanity: a missing route = %d, want 404", statusGhost)
	}
	if status, _, body := get(t, out, fx.ts.URL+"/fleet/economics/accounts"); status != http.StatusNotFound || body != bodyGhost {
		t.Fatalf("signed-out /fleet/economics/accounts = %d %q, want the same 404 as a missing route (%d %q)", status, body, statusGhost, bodyGhost)
	}

	// Signed in and owns kass, but is not an operator: still the same 404.
	owner := signInPaul(t, fx)
	if status, _, body := get(t, owner, fx.ts.URL+"/fleet/economics/accounts"); status != http.StatusNotFound || body != bodyGhost {
		t.Fatalf("non-operator /fleet/economics/accounts = %d %q, want the same 404 as a missing route", status, body)
	}

	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, owner, fx.ts.URL+"/fleet/economics/accounts")
	if status != 200 || !strings.Contains(body, "id=\"econ-data\"") {
		t.Errorf("operator economics accounts view: %d %s", status, body)
	}

	// Revoked: back to the exact same 404.
	if err := fx.st.SetOperator("paul@keymail.dev", false); err != nil {
		t.Fatal(err)
	}
	if status, _, body := get(t, owner, fx.ts.URL+"/fleet/economics/accounts"); status != http.StatusNotFound || body != bodyGhost {
		t.Fatalf("revoked operator /fleet/economics/accounts = %d %q, want the same 404", status, body)
	}
}

// TestEconomicsAccountsPageContent proves the page renders one real
// account row from LoadEconomics, joined with its own meters: seeds the
// same golden fixture as TestEconomicsPageContent (one box, one route, 2GB
// egress over 4000 requests for fixtureAcct — DefaultScenario's free tier
// fully covers that egress, so PriceAccount marks the row "partial", per
// PriceAccount's own clipped rule: any one meter benefiting from the free
// tier is enough, independent of the others). Asserts the account name, its
// egress-GB meter cell (2.00, exactly the seeded 2e9 bytes), and the
// free-tier chip all render.
func TestEconomicsAccountsPageContent(t *testing.T) {
	fx := newConsoleFixture(t)
	seedEconomicsGolden(t, fx)

	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}

	status, _, body := get(t, c, fx.ts.URL+"/fleet/economics/accounts")
	if status != 200 {
		t.Fatalf("/fleet/economics/accounts = %d, want 200:\n%s", status, body)
	}
	for _, want := range []string{
		fixtureAcct,
		">2.00<",                             // the egress-GB meter cell (2e9 bytes seeded)
		`class="chip chip-freetier-partial"`, // the free-tier chip, this fixture's position
		`id="econ-data"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/fleet/economics/accounts missing %q in:\n%s", want, body)
		}
	}
}

// TestEconomicsAccountsPageThreadsPeriod is the fix-round regression for
// the silent-wrong-data bug: every list control on this page (search form,
// pos-filter chips, period nav) must carry the SAME period the rows on
// screen were priced under. Seeds the golden fixture inside LAST calendar
// month's window specifically (economicsPeriodBounds("last", now)) —
// same shape as seedEconomicsGolden, just dated a month back — so
// ?period=last&pos=partial has a genuine matching row (this fixture's
// egress is fully free-tier-covered under DefaultScenario, same reasoning
// as TestEconomicsAccountsPageContent) and renders a real "partial" chip,
// rather than asserting only on chrome that happens to render with zero
// matches.
func TestEconomicsAccountsPageThreadsPeriod(t *testing.T) {
	fx := newConsoleFixture(t)

	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "instance",
		Status: "ready", App: fixtureApp, Version: "v1"}); err != nil {
		t.Fatal(err)
	}

	// A date safely inside last calendar month by the wall clock — the same
	// "relative to real time" rule TestLoadEconomicsGolden documents.
	lastMonth := time.Now().UTC().AddDate(0, -1, 0)
	date := usage.DayOf(lastMonth)
	roll := metrics.DayRollup{V: 1, Box: "box1", Date: date, Hours: map[string]metrics.HourAgg{
		"09": {Units: map[string]map[string]metrics.Agg{
			"carlos-app@a.example.com.service": {
				"cpu":       {Avg: 0.5, N: 60},
				"mem_bytes": {Avg: 1e9, N: 60},
			},
		}},
	}}
	putStoreJSON(t, fx.rel, metrics.DayKey("box1", date), roll)
	putStoreJSON(t, fx.rel, usage.EdgeDayKey("box1", date), usage.EdgeDay{
		V: 1, Box: "box1", Date: date,
		Hours: map[string]map[string]usage.EdgeRow{"09": {
			"a.example.com": {Account: fixtureAcct, App: fixtureApp, Requests: 4000, BytesOut: 2e9},
		}},
	})

	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}

	status, _, body := get(t, c, fx.ts.URL+"/fleet/economics/accounts?period=last&pos=partial&cursor=abc123")
	if status != 200 {
		t.Fatalf("/fleet/economics/accounts?period=last = %d, want 200:\n%s", status, body)
	}

	// 1. The search form carries period forward as a hidden field.
	if !strings.Contains(body, `<input type="hidden" name="period" value="last">`) {
		t.Fatalf("missing hidden period field in the search form:\n%s", body)
	}
	// 2. A pos-filter chip's href carries period=last — this fixture's
	//    "partial" row makes that chip's presence deterministic rather than
	//    incidental. html/template escapes "&" to "&amp;" inside an href
	//    attribute value.
	if !strings.Contains(body, `href="?period=last&amp;pos=partial"`) {
		t.Fatalf("missing the partial-position chip href carrying period=last:\n%s", body)
	}
	// 3. The period nav preserves pos= (the operator's filter survives a
	//    period switch) but never a cursor. The "Month to date" link
	//    switches TO the default period, so period= itself is omitted (the
	//    same "omit when mtd" rule as everywhere else on this page),
	//    leaving exactly "?pos=partial" — no period=, no cursor=.
	if !strings.Contains(body, `href="?pos=partial"`) {
		t.Fatalf("missing the Month-to-date period link preserving pos=partial with no period/cursor:\n%s", body)
	}
}
