package console

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/usage"
)

// econOperator is Paul, signed in and made an operator, on fx.
func econOperator(t *testing.T, fx *consoleFixture) *http.Client {
	t.Helper()
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	return c
}

// econGet is GET path as c, which must answer 200.
func econGet(t *testing.T, fx *consoleFixture, c *http.Client, path string) string {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+path)
	if status != http.StatusOK {
		t.Fatalf("%s = %d:\n%s", path, status, body)
	}
	return body
}

// TestEconomicsTabs: both economics pages carry the Overview/Accounts
// seg-tabs under their header, the page being viewed marked current, and
// both links keep the period on screen ("mtd", the default, is left off).
func TestEconomicsTabs(t *testing.T) {
	fx := newConsoleFixture(t)
	c := econOperator(t, fx)
	for _, tc := range []struct {
		path, query, overview, accounts string
		current                         string
	}{
		{"/fleet/economics", "", "/fleet/economics", "/fleet/economics/accounts", "Overview"},
		{"/fleet/economics", "?period=last", "/fleet/economics?period=last", "/fleet/economics/accounts?period=last", "Overview"},
		{"/fleet/economics/accounts", "?period=7d", "/fleet/economics?period=7d", "/fleet/economics/accounts?period=7d", "Accounts"},
		{"/fleet/economics/accounts", "?period=mtd", "/fleet/economics", "/fleet/economics/accounts", "Accounts"},
	} {
		body := econGet(t, fx, c, tc.path+tc.query)
		if n := strings.Count(body, "<nav rst-seg-tabs"); n != 1 {
			t.Errorf("%s%s: %d seg-tabs, want 1", tc.path, tc.query, n)
		}
		cur := map[string]string{"Overview": "", "Accounts": ""}
		cur[tc.current] = ` aria-current="page"`
		want := `<nav rst-seg-tabs aria-label="Economics sections">` +
			`<a href="` + tc.overview + `"` + cur["Overview"] + `>Overview</a>` +
			`<a href="` + tc.accounts + `"` + cur["Accounts"] + `>Accounts</a></nav>`
		if !strings.Contains(body, want) {
			t.Errorf("%s%s: no %s in:\n%s", tc.path, tc.query, want, body)
		}
		// The tabs sit directly under the page header.
		if tabs := strings.Index(body, "<nav rst-seg-tabs"); tabs < 0 || strings.TrimSpace(body[strings.LastIndex(body[:tabs], "</header>")+len("</header>"):tabs]) != "" {
			t.Errorf("%s%s: the tabs are not directly under the page header", tc.path, tc.query)
		}
	}
}

// TestEconomicsAccountsListBar: the accounts page has one list bar holding
// today's search (its placeholder and submit text) and a dropdown of All
// and each position link, labelled with the active one. A position filter
// survives a search: pos rides in the form as a hidden field. The old
// "Back to the dashboard" link and the search form of its own are gone.
func TestEconomicsAccountsListBar(t *testing.T) {
	fx := newConsoleFixture(t)
	seedEconomicsGolden(t, fx)
	// Tiered "hosted", so the fixture prices to "inside" (its only revenue was once request pricing; O1.10) (see
	// TestEconomicsAccountsPageContent).
	if err := fx.st.SetAccountTier(OpsAccountID, "hosted"); err != nil {
		t.Fatal(err)
	}
	c := econOperator(t, fx)

	body := econGet(t, fx, c, "/fleet/economics/accounts?period=7d&pos=inside&q=op")
	if n := strings.Count(body, "<div rst-lbar>"); n != 1 {
		t.Fatalf("%d list bars, want 1:\n%s", n, body)
	}
	bar := dashCut(t, body, "<div rst-lbar>", "</details>")
	for _, want := range []string{
		`<form rst-search method="get" action="/fleet/economics/accounts">`,
		`<input type="search" name="q" value="op" placeholder="Filter accounts" aria-label="Filter accounts">`,
		`<input type="hidden" name="pos" value="inside">`,
		`<input type="hidden" name="period" value="7d">`,
		`<button class="rst-sr-only" type="submit">Filter</button>`,
		`<summary rst-btn aria-label="Filter by free-tier position: inside">inside 1 `,
		`<a href="?period=7d&amp;q=op">All</a>`,
		`<a href="?period=7d&amp;pos=inside&amp;q=op" aria-current="true">inside 1 `,
	} {
		if !strings.Contains(bar, want) {
			t.Errorf("the list bar lacks %s in:\n%s", want, bar)
		}
	}
	// The clear link drops q and keeps the filter and the period.
	if !strings.Contains(bar, `<a rst-search-clear href="/fleet/economics/accounts?period=7d&amp;pos=inside"`) {
		t.Errorf("the clear link does not keep pos and period:\n%s", bar)
	}
	for _, gone := range []string{"Back to the dashboard", `class="listctl"`, "<button>Filter</button>"} {
		if strings.Contains(body, gone) {
			t.Errorf("the accounts page still carries %q", gone)
		}
	}

	// No filter: the dropdown reads All, and All is the current item.
	body = econGet(t, fx, c, "/fleet/economics/accounts")
	bar = dashCut(t, body, "<div rst-lbar>", "</details>")
	for _, want := range []string{
		`<summary rst-btn aria-label="Filter by free-tier position: All">All `,
		`<a href="?" aria-current="true">All `,
		`<a href="?pos=inside">inside 1</a>`,
	} {
		if !strings.Contains(bar, want) {
			t.Errorf("unfiltered: the list bar lacks %s in:\n%s", want, bar)
		}
	}
	if strings.Contains(bar, `name="pos"`) || strings.Contains(bar, `name="period"`) {
		t.Errorf("unfiltered on mtd: the bar carries a hidden pos or period:\n%s", bar)
	}
}

var (
	econScriptBlock = regexp.MustCompile(`(?s)<script>(.*?)</script>`)
	econIDLookups   = regexp.MustCompile(`(?:getElementById|setText|numVal)\("([^"]+)"`)
	econSelLookups  = regexp.MustCompile(`(?:querySelector(?:All)?\(|setCellText\(row, )"([^"]+)"[),]`)
	econRadioLookup = regexp.MustCompile(`radioVal\("([^"]+)"\)`)
	econSelClass    = regexp.MustCompile(`\.([A-Za-z0-9_-]+)`)
	econSelAttr     = regexp.MustCompile(`\[([A-Za-z0-9_-]+)\]`)
)

// econScriptLookups is every element the inline script in body looks up by
// a literal: ids (getElementById, and the setText and numVal helpers over
// it), selectors (querySelector, querySelectorAll, and setCellText over
// it), and radio groups by name (radioVal). It fails when body has no
// inline script.
func econScriptLookups(t *testing.T, body string) (ids, sels, radios []string, html string) {
	t.Helper()
	m := econScriptBlock.FindAllStringSubmatch(body, -1)
	if len(m) == 0 {
		t.Fatal("no inline script")
	}
	html = econScriptBlock.ReplaceAllString(body, "")
	for _, s := range m {
		for _, l := range econIDLookups.FindAllStringSubmatch(s[1], -1) {
			ids = append(ids, l[1])
		}
		for _, l := range econSelLookups.FindAllStringSubmatch(s[1], -1) {
			sels = append(sels, l[1])
		}
		for _, l := range econRadioLookup.FindAllStringSubmatch(s[1], -1) {
			radios = append(radios, l[1])
		}
	}
	return ids, sels, radios, html
}

// TestEconomicsScriptsStillFindTheirElements: every element the two
// economics pages' inline scripts look up by a literal (an id, a class, an
// attribute, a radio group) is still in the rendered page, script aside.
// The world renders every conditional part a script reaches: a bill on
// file for this month, a box, an account row, and month to date with a
// metered day.
func TestEconomicsScriptsStillFindTheirElements(t *testing.T) {
	fx := newConsoleFixture(t)
	seedEconomicsGolden(t, fx)
	month := usage.MonthOf(time.Now().UTC())
	putStoreJSON(t, fx.rel, economics.BillKey(month), economics.Bill{Schema: 1, Month: month, TotalUSD: 12.5,
		Services: map[string]float64{"EC2": 10, "S3": 2.5}, Source: economics.SourceManual})
	c := econOperator(t, fx)

	// The bill table is only on the overview: on the accounts page the
	// shared maths finds no checkbox, and its own guard says so.
	for _, tc := range []struct {
		path    string
		minIDs  int
		minSels int
		absent  map[string]bool
	}{
		{"/fleet/economics", 30, 10, nil},
		{"/fleet/economics/accounts", 20, 5, map[string]bool{".bill-service-checkbox": true}},
	} {
		body := econGet(t, fx, c, tc.path)
		ids, sels, radios, html := econScriptLookups(t, body)
		if len(ids) < tc.minIDs || len(sels) < tc.minSels || len(radios) == 0 {
			t.Fatalf("%s: found %d ids, %d selectors and %d radio groups; the lookup patterns no longer match the script", tc.path, len(ids), len(sels), len(radios))
		}
		for _, id := range ids {
			if !strings.Contains(html, ` id="`+id+`"`) {
				t.Errorf("%s: the script looks up #%s, which the page does not carry", tc.path, id)
			}
		}
		for _, sel := range sels {
			if tc.absent[sel] {
				continue
			}
			parts := 0
			for _, cl := range econSelClass.FindAllStringSubmatch(sel, -1) {
				parts++
				if !regexp.MustCompile(`class="(?:[^"]* )?` + regexp.QuoteMeta(cl[1]) + `(?: [^"]*)?"`).MatchString(html) {
					t.Errorf("%s: the script's %q needs class %s, which the page does not carry", tc.path, sel, cl[1])
				}
			}
			for _, at := range econSelAttr.FindAllStringSubmatch(sel, -1) {
				parts++
				if !regexp.MustCompile(`<[a-z]+\s[^>]*\b` + regexp.QuoteMeta(at[1]) + `[\s=>]`).MatchString(html) {
					t.Errorf("%s: the script's %q needs attribute %s, which the page does not carry", tc.path, sel, at[1])
				}
			}
			if parts == 0 {
				t.Errorf("%s: the script's selector %q has no class or attribute this test reads", tc.path, sel)
			}
		}
		for _, name := range radios {
			if !strings.Contains(html, `<input type="radio" name="`+name+`"`) {
				t.Errorf("%s: the script reads radio group %q, which the page does not carry", tc.path, name)
			}
		}
	}
}

var econCellTag = regexp.MustCompile(`<t[dh][\s>][^>]*>?`)

// TestEconomicsTierFormShowsOnAPhone: the accounts page's Tier cell, pill
// and form, is never in a column the phone layout hides (co-m-hide): an
// operator on a narrow screen can still read and change a tier. Its
// heading is not hidden either.
func TestEconomicsTierFormShowsOnAPhone(t *testing.T) {
	fx := newConsoleFixture(t)
	seedEconomicsGolden(t, fx)
	c := econOperator(t, fx)
	body := econGet(t, fx, c, "/fleet/economics/accounts")

	forms := 0
	for i := 0; ; {
		j := strings.Index(body[i:], `<form co-tier method="post" action="/fleet/economics/tier">`)
		if j < 0 {
			break
		}
		at := i + j
		forms++
		cell := strings.LastIndex(body[:at], "<td")
		if cell < 0 || strings.Contains(body[cell:at], "</td>") {
			t.Fatalf("the tier form at %d is not inside a table cell", at)
		}
		if tag := econCellTag.FindString(body[cell:]); strings.Contains(tag, "co-m-hide") {
			t.Errorf("the tier form's cell %s is hidden on a phone", tag)
		}
		i = at + 1
	}
	if forms == 0 {
		t.Fatalf("no tier form on the accounts page:\n%s", body)
	}
	if !strings.Contains(body, `<th scope="col">Tier</th>`) {
		t.Errorf("the Tier heading is missing or hidden on a phone")
	}
}
