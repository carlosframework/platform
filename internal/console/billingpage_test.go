package console

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/plans"
)

// ---- the decision table -----------------------------------------------------

func TestDecideBillingPage(t *testing.T) {
	now := billingNow
	sponsored := sponsorUnlimited()
	paid := func(mod func(b *billingAccount)) *billingAccount {
		b := &billingAccount{Customer: "cus_1", Subscription: "sub_1", State: billing.StatePaid, Live: true, Currency: "usd", PeriodEnd: periodEnd}
		if mod != nil {
			mod(b)
		}
		return b
	}
	free := &billingAccount{Customer: "cus_1"}
	billingRow := &AccountPlanRow{Plan: "personal", Source: PlanSourceBilling}
	op := func(state string) *billingOp { return &billingOp{ID: "op_1", State: state} }
	intent := func(state string) *checkoutIntent { return &checkoutIntent{ID: "ci_1", State: state} }

	cases := []struct {
		name    string
		in      billingPageInput
		notice  string
		offered []string
	}{
		{"not ready", billingPageInput{Billing: paid(nil), Retiring: true}, "notice.not_ready", nil},
		{"retiring", billingPageInput{Ready: true, Retiring: true, Problems: []string{problemSeatsUnpaid}}, "notice.retiring", nil},
		{"seats unpaid", billingPageInput{Ready: true, Billing: paid(nil), Problems: []string{problemOperationUnresolved, problemSeatsUnpaid}},
			"notice.seats_unpaid", []string{"portal"}},
		{"operation unresolved", billingPageInput{Ready: true, Billing: paid(nil), Problems: []string{problemOperationUnresolved}},
			"notice.unresolved", []string{"portal"}},
		{"restore after renewal", billingPageInput{Ready: true, Billing: paid(nil), Problems: []string{problemRestoreAfterRenewal}},
			"notice.problem", []string{"portal"}},
		{"another problem, bound", billingPageInput{Ready: true, Billing: free, Problems: []string{problemSecondSubscription}},
			"notice.problem", []string{"portal"}},
		{"another problem, unbound", billingPageInput{Ready: true, Problems: []string{problemUnknownCustomer}}, "notice.problem", nil},
		{"operator row", billingPageInput{Ready: true, Row: &AccountPlanRow{Plan: "business", Source: PlanSourceOperator}, Billing: free,
			Op: op(opUnresolved)}, "notice.operator_plan", []string{"portal"}},
		{"sponsored row", billingPageInput{Ready: true, Row: &AccountPlanRow{Plan: "free", Source: PlanSourceSponsored, Sponsored: &sponsored}}, "notice.operator_plan", nil},
		{"sponsored with buying enabled", billingPageInput{Ready: true, CanBuyDomains: true, Row: &AccountPlanRow{Plan: "free", Source: PlanSourceSponsored, Sponsored: &sponsored}}, "notice.operator_plan", []string{"card"}},
		{"op unresolved", billingPageInput{Ready: true, Row: billingRow, Billing: paid(nil), Op: op(opUnresolved)},
			"notice.confirming", []string{"confirm", "portal"}},
		{"op sending", billingPageInput{Ready: true, Row: billingRow, Billing: paid(nil), Op: op(opSending)},
			"notice.confirming", []string{"confirm", "portal"}},
		{"op pending", billingPageInput{Ready: true, Row: billingRow, Billing: paid(nil), Op: op(opPending)},
			"notice.pending_payment", []string{"portal"}},
		{"pending update", billingPageInput{Ready: true, Row: billingRow, Billing: paid(func(b *billingAccount) { b.PendingUpdate = true })},
			"notice.pending_payment", []string{"portal"}},
		{"intent open, bound", billingPageInput{Ready: true, Billing: free, Intent: intent(intentOpen)},
			"notice.checkout_open", []string{"continue", "start_over", "portal"}},
		{"intent open, unbound", billingPageInput{Ready: true, Intent: intent(intentOpen)},
			"notice.checkout_open", []string{"continue", "start_over"}},
		{"intent creating", billingPageInput{Ready: true, Billing: free, Intent: intent(intentCreating)},
			"notice.settling", []string{"confirm"}},
		{"not live", billingPageInput{Ready: true, Billing: free}, "", []string{"buy", "portal"}},
		{"no billing row", billingPageInput{Ready: true}, "", []string{"buy"}},
		{"intent open but live", billingPageInput{Ready: true, Row: billingRow, Billing: paid(nil), Intent: intent(intentOpen)},
			"", []string{"change", "stop", "portal"}},
		{"pending state", billingPageInput{Ready: true, Billing: paid(func(b *billingAccount) { b.State = billing.StatePending })},
			"notice.settling", nil},
		{"collecting", billingPageInput{Ready: true, Row: billingRow, Billing: paid(func(b *billingAccount) { b.Collecting = true; b.CancelAtPeriodEnd = true })},
			"notice.collecting", []string{"portal"}},
		{"ending", billingPageInput{Ready: true, Row: billingRow, Billing: paid(func(b *billingAccount) { b.CancelAtPeriodEnd = true; b.SeatDriftAt = now })},
			"notice.ending", []string{"resume", "portal"}},
		{"seat drift", billingPageInput{Ready: true, Row: billingRow, Billing: paid(func(b *billingAccount) { b.SeatDriftAt = now; b.SeatDriftMembers = 9 })},
			"notice.seat_drift", []string{"match_seats", "change", "stop", "portal"}},
		{"paid", billingPageInput{Ready: true, Row: billingRow, Billing: paid(nil)}, "", []string{"change", "stop", "portal"}},
		// Terminal intents are ignored, whatever their state.
		{"intent completed", billingPageInput{Ready: true, Billing: free, Intent: intent(intentCompleted)}, "", []string{"buy", "portal"}},
		{"intent expired", billingPageInput{Ready: true, Billing: free, Intent: intent(intentExpired)}, "", []string{"buy", "portal"}},
		{"intent abandoned", billingPageInput{Ready: true, Billing: free, Intent: intent(intentAbandoned)}, "", []string{"buy", "portal"}},
		// A settled operation is not outstanding.
		{"op applied", billingPageInput{Ready: true, Row: billingRow, Billing: paid(nil), Op: op(opApplied)}, "", []string{"change", "stop", "portal"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := c.in
			in.Now, in.Owner = now, true
			got := decideBillingPage(in)
			if got.Notice != c.notice || !slices.Equal(got.Offered, c.offered) || got.OwnersOnly {
				t.Fatalf("owner: got %+v, want notice %q offered %v", got, c.notice, c.offered)
			}
			in.Owner = false
			got = decideBillingPage(in)
			if got.Notice != c.notice || len(got.Offered) != 0 || got.OwnersOnly != (len(c.offered) > 0) {
				t.Fatalf("member: got %+v, want notice %q, nothing offered, owners only %v", got, c.notice, len(c.offered) > 0)
			}
		})
	}
	// Every key the plan drafts for the page, and no em dash anywhere.
	// The plan's notice.past_due is notice.collecting here: "past_due" is a
	// provider status word (TestConsoleBillingHasNoProviderWords).
	for _, k := range []string{"page.title", "notice.not_ready", "notice.retiring", "notice.problem", "notice.seats_unpaid",
		"notice.unresolved", "notice.operator_plan", "notice.confirming", "notice.settling", "notice.pending_payment",
		"notice.checkout_open", "notice.collecting", "notice.ending", "notice.seat_drift", "notice.owners_only",
		"currency.refused", "currency.refused_unshown", "currency.fixed", "buy.title", "buy.button", "team.price",
		"team.members_one", "team.members_many", "renews", "button.confirm", "button.continue", "button.start_over", "button.match_seats",
		"button.portal", "upgrade.not_owner_title", "upgrade.not_owner", "pick.title",
		// Task 8's own labels and messages (no wording outside the map).
		"page.eyebrow", "page.read_failed", "upgrade.read_failed", "error.title", "upgrade.new_account"} {
		if billingCopy[k] == "" {
			t.Errorf("billingCopy has no %q", k)
		}
	}
	for k, v := range billingCopy {
		if strings.Contains(v, "\u2014") {
			t.Errorf("billingCopy[%q] has an em dash", k)
		}
	}
}

// ---- the page --------------------------------------------------------------

// billingPageFixture is a billing fixture whose owner is signed in, with
// billing ready.
type billingPageFixture struct {
	*billingFixture
	owner *http.Client
	csrf  string
}

func newBillingPageFixture(t *testing.T) *billingPageFixture {
	t.Helper()
	return newBillingPageFixtureWith(t, consoleFixtureOptions{WithKey: true})
}

// newBillingPageFixtureWith is newBillingPageFixture over the console
// fixture o describes.
func newBillingPageFixtureWith(t *testing.T, o consoleFixtureOptions) *billingPageFixture {
	t.Helper()
	bf := newBillingFixtureWith(t, o)
	bf.srv.billing.ready.Store(true)
	bf.setUser("owner" + bf.acct.Sqid + "@example.com")
	c := newBrowser(t)
	signUp(t, bf.consoleFixture, c, "code-billing-page-"+bf.acct.Sqid)
	return &billingPageFixture{billingFixture: bf, owner: c, csrf: sessionToken(t, bf.consoleFixture, c)}
}

func (pf *billingPageFixture) billingPath(query string) string {
	p := "/a/" + pf.acct.Sqid + "/billing"
	if query != "" {
		p += "?" + query
	}
	return p
}

// page GETs the billing page as the owner.
func (pf *billingPageFixture) page(t *testing.T, query string) (int, string) {
	t.Helper()
	status, _, body := get(t, pf.owner, pf.ts.URL+pf.billingPath(query))
	return status, body
}

// serveAs sends a GET straight to the server from remote, with c's cookies,
// so the client address is the test's to choose.
func serveAs(t *testing.T, fx *consoleFixture, c *http.Client, path, remote string) (int, string, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, fx.ts.URL+path, nil)
	req.RemoteAddr = remote
	u, _ := url.Parse(fx.ts.URL)
	if c != nil {
		for _, ck := range c.Jar.Cookies(u) {
			req.AddCookie(ck)
		}
	}
	rr := httptest.NewRecorder()
	fx.srv.ServeHTTP(rr, req)
	return rr.Code, rr.Header().Get("Location"), rr.Body.String()
}

// unroutedBody is what an unrouted URL answers.
func unroutedBody(t *testing.T, fx *consoleFixture, c *http.Client) string {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+"/no/such/route")
	if status != http.StatusNotFound {
		t.Fatalf("unrouted = %d", status)
	}
	return body
}

func TestBillingPageOffAndGate(t *testing.T) {
	t.Run("billing off", func(t *testing.T) {
		fx := newConsoleFixture(t)
		fx.setUser("paul@keymail.dev")
		c := newBrowser(t)
		signUp(t, fx, c, "code-billing-off")
		status, _, body := get(t, c, fx.ts.URL+"/a/"+fx.sqid+"/billing")
		if status != http.StatusNotFound || body != unroutedBody(t, fx, c) {
			t.Fatalf("billing off = %d %q, want the unrouted 404", status, body)
		}
		// No nav link either.
		_, _, home := get(t, c, fx.ts.URL+"/a/"+fx.sqid+"/settings")
		if strings.Contains(home, `/billing"`) {
			t.Fatal("billing off: the account nav links billing")
		}
	})

	pf := newBillingPageFixture(t)
	billingURL := pf.ts.URL + pf.billingPath("")

	// Signed out: the front page, as every account page does.
	if status, loc, _ := get(t, newBrowser(t), billingURL); status != http.StatusFound || loc != "/" {
		t.Fatalf("signed out = %d -> %q, want 302 -> /", status, loc)
	}

	// A non-member gets the unrouted 404, byte for byte.
	stranger, _ := signInAs(t, pf.consoleFixture, "stranger@example.com", "code-billing-stranger")
	status, _, body := get(t, stranger, billingURL)
	if status != http.StatusNotFound || body != unroutedBody(t, pf.consoleFixture, stranger) {
		t.Fatalf("non-member = %d %q, want the unrouted 404", status, body)
	}

	// A member sees the page and the owners-only note, and no form.
	if err := pf.st.AddMember(pf.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member, _ := signInAs(t, pf.consoleFixture, "member@example.com", "code-billing-member")
	status, _, body = get(t, member, billingURL)
	if status != http.StatusOK || !strings.Contains(body, esc(billingCopy["notice.owners_only"])) {
		t.Fatalf("member = %d, want 200 with the owners-only note:\n%s", status, body)
	}
	if strings.Contains(body, `action="/a/`+pf.acct.Sqid+`/billing`) || strings.Contains(body, "/billing/continue") {
		t.Fatalf("a member was offered a billing form:\n%s", body)
	}
	if !strings.Contains(body, `href="/a/`+pf.acct.Sqid+`/billing"`) && !strings.Contains(body, `/billing" aria-current="page"`) {
		t.Fatalf("no billing nav link:\n%s", body)
	}

	// The owner of a free account is offered the three paid plans.
	status, body = pf.page(t, "")
	if status != http.StatusOK {
		t.Fatalf("owner = %d", status)
	}
	if want := esc(fmt.Sprintf(billingCopy["page.eyebrow"], pf.acct.Name)); !strings.Contains(body, want) {
		t.Errorf("the eyebrow %q is not the map's", want)
	}
	for _, want := range []string{
		`action="/a/` + pf.acct.Sqid + `/billing/checkout"`, `name="csrf" value="` + pf.csrf + `"`,
		`name="plan" value="personal"`, `name="plan" value="community"`, `name="plan" value="business"`,
		esc(billingCopy["buy.title"]), esc(billingCopy["buy.button"]),
		`name="pack_apps"`, `max="20"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("owner page is missing %q", want)
		}
	}
	if strings.Contains(body, `name="plan" value="free"`) {
		t.Error("the free plan was offered for sale")
	}
	if strings.Contains(body, esc(billingCopy["notice.owners_only"])) {
		t.Error("the owner was told only owners can act")
	}
	// Plans in order of their lowest yearly total.
	if i, j, k := strings.Index(body, `value="personal"`), strings.Index(body, `value="community"`), strings.Index(body, `value="business"`); !(i < j && j < k) {
		t.Errorf("plans out of order: personal %d, community %d, business %d", i, j, k)
	}
	// A preselected plan from the query.
	_, body = pf.page(t, "plan=community")
	if !strings.Contains(body, `name="plan" value="community" checked`) {
		t.Error("?plan=community did not preselect it")
	}

	// Not ready: the notice, and nothing to buy.
	pf.srv.billing.ready.Store(false)
	_, body = pf.page(t, "")
	if !strings.Contains(body, esc(billingCopy["notice.not_ready"])) || strings.Contains(body, "/billing/checkout") {
		t.Fatalf("not ready page:\n%s", body)
	}
}

func TestBillingPageCurrencyRefusals(t *testing.T) {
	pf := newBillingPageFixture(t)
	radio := func(code string) string { return `name="currency" value="` + code + `" checked` }

	// GeoIP: a German address preselects eur.
	sw := geo.NewSwappable()
	db, err := geo.OpenMMDB("../geo/testdata/GeoIP2-City-Test.mmdb")
	if err != nil {
		t.Fatal(err)
	}
	sw.Swap(db)
	pf.srv.cfg.GeoIPReader = sw
	if got := pf.srv.requestCountry(httptest.NewRequest(http.MethodGet, "/", nil)); got != "" {
		t.Fatalf("a loopback client's country = %q, want none", got)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "[2a02:d180::1]:443"
	if got := pf.srv.requestCountry(req); got != "DE" {
		t.Fatalf("requestCountry = %q, want DE", got)
	}
	status, _, body := serveAs(t, pf.consoleFixture, pf.owner, pf.billingPath(""), "[2a02:d180::1]:443")
	if status != http.StatusOK || !strings.Contains(body, radio("eur")) {
		t.Fatalf("German visitor: %d, want eur preselected:\n%s", status, body)
	}
	// No country: the book's default.
	if _, body := pf.page(t, ""); !strings.Contains(body, radio("usd")) {
		t.Error("no country: usd not preselected")
	}
	// An explicit sold code wins over the country.
	if _, _, body := serveAs(t, pf.consoleFixture, pf.owner, pf.billingPath("currency=gbp"), "[2a02:d180::1]:443"); !strings.Contains(body, radio("gbp")) {
		t.Error("?currency=gbp not preselected")
	}

	_, baseline := pf.page(t, "")
	for _, c := range []struct{ raw, shown string }{
		{"jpy", "jpy"}, {"USD", "usd"}, {"usd1", "usd1"}, {"<script>", ""}, {"usdollars", ""}, {"us d", ""},
	} {
		_, body := pf.page(t, "currency="+url.QueryEscape(c.raw))
		want := billingCopy["currency.refused_unshown"]
		if c.shown != "" {
			want = fmt.Sprintf(billingCopy["currency.refused"], c.shown)
		}
		if !strings.Contains(body, esc(want)) {
			t.Errorf("currency=%q: missing %q", c.raw, want)
		}
		for _, code := range plans.SoldCurrencies {
			if strings.Contains(body, radio(code)) {
				t.Errorf("currency=%q: %s was preselected", c.raw, code)
			}
		}
		if strings.Contains(body, "&lt;script") || strings.Count(body, "<script") != strings.Count(baseline, "<script") {
			t.Errorf("currency=%q: the value reached the page", c.raw)
		}
	}

	// currencyQuery itself.
	book := pf.srv.billing.cfg.Book
	for _, c := range []struct {
		raw, code string
		refused   bool
		shown     string
	}{
		{"", "", false, ""}, {"eur", "eur", false, ""}, {"EUR", "", true, "eur"}, {"jpy", "", true, "jpy"},
		{"usd1", "", true, "usd1"}, {"<script>", "", true, ""}, {"abcdefghi", "", true, ""},
	} {
		code, refused, shown := currencyQuery(c.raw, book)
		if code != c.code || refused != c.refused || shown != c.shown {
			t.Errorf("currencyQuery(%q) = %q %v %q, want %q %v %q", c.raw, code, refused, shown, c.code, c.refused, c.shown)
		}
	}
}

func TestBillingPageFixedCurrency(t *testing.T) {
	pf := newBillingPageFixture(t)
	// An earlier subscription, now ended, fixed the account's currency.
	if err := pf.st.PutBillingState(billingAccount{AccountID: pf.acct.ID, Subscription: "sub_old", State: billing.StateEnded,
		Currency: "eur", PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	_, body := pf.page(t, "")
	if !strings.Contains(body, `type="hidden" name="currency" value="eur"`) || strings.Contains(body, `type="radio" name="currency"`) {
		t.Fatalf("fixed currency: want a hidden eur and no radios:\n%s", body)
	}
	if strings.Contains(body, esc(fmt.Sprintf(billingCopy["currency.fixed"], "EUR"))) {
		t.Error("no explicit currency, yet the fixed notice shows")
	}
	if _, body := pf.page(t, "currency=eur"); strings.Contains(body, esc(fmt.Sprintf(billingCopy["currency.fixed"], "EUR"))) {
		t.Error("the fixed currency itself showed the fixed notice")
	}
	for _, q := range []string{"usd", "jpy", "<script>"} {
		_, body := pf.page(t, "currency="+url.QueryEscape(q))
		if !strings.Contains(body, esc(fmt.Sprintf(billingCopy["currency.fixed"], "EUR"))) {
			t.Errorf("currency=%q on a eur account: no fixed notice", q)
		}
		if !strings.Contains(body, `type="hidden" name="currency" value="eur"`) {
			t.Errorf("currency=%q: the fixed currency is not the one posted", q)
		}
	}
	// Prices show in the fixed currency.
	if !strings.Contains(body, esc(fmt.Sprintf(billingCopy["plan.price"], plans.FormatMinor("eur", 2400)))) {
		t.Errorf("personal's eur price is missing:\n%s", body)
	}
}

func TestBillingPageTeamTotals(t *testing.T) {
	pf := newBillingPageFixture(t)
	add := func(n int) {
		for i := 0; i < n; i++ {
			addr := fmt.Sprintf("m%d-%d@example.com", i, time.Now().UnixNano())
			if err := pf.st.AddMember(pf.acct.ID, addr, RoleMember, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	total := func(minor int64) string {
		return esc(fmt.Sprintf(billingCopy["team.total"], plans.FormatMinor("usd", minor)))
	}

	add(3) // 4 members: billed at 10
	_, body := pf.page(t, "")
	for _, want := range []string{
		total(6000), total(60000),
		esc(fmt.Sprintf(billingCopy["team.price"], plans.FormatMinor("usd", 600), 10)),
		esc(fmt.Sprintf(billingCopy["team.price"], plans.FormatMinor("usd", 6000), 10)),
		esc(fmt.Sprintf(billingCopy["plan.price"], plans.FormatMinor("usd", 2800))),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("4 members: missing %q", want)
		}
	}
	add(8) // 12 members
	_, body = pf.page(t, "")
	for _, want := range []string{total(7200), total(72000)} {
		if !strings.Contains(body, want) {
			t.Errorf("12 members: missing %q", want)
		}
	}
}

// TestBillingPagePaidFacts: a paid team account shows its plan, packs,
// members against paid seats, currency and renewal date, and the change,
// stop and portal forms, each with CSRF.
func TestBillingPagePaidFacts(t *testing.T) {
	pf := newBillingPageFixture(t)
	if _, err := pf.st.SetAccountPlan(pf.acct.ID, "community", map[string]int{"apps": 2}, 12, PlanSourceBilling, nil, "billing", "billing", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := pf.st.PutBillingState(billingAccount{AccountID: pf.acct.ID, Subscription: "sub_1", State: billing.StatePaid, Live: true,
		Currency: "gbp", PeriodEnd: periodEnd, Plan: "community", Seats: 12, PaidSeats: 12, PaidPacks: map[string]int{"apps": 2}}); err != nil {
		t.Fatal(err)
	}
	// A view makes no provider request (the request budget's 0).
	pf.fake.Lock()
	pf.fake.CallsBy = map[string]int{}
	pf.fake.Unlock()
	defer func() {
		pf.fake.Lock()
		defer pf.fake.Unlock()
		for k, n := range pf.fake.CallsBy {
			if n != 0 {
				t.Errorf("the billing page made %d %s requests, want none", n, k)
			}
		}
	}()
	_, body := pf.page(t, "")
	base := `action="/a/` + pf.acct.Sqid + `/billing/`
	for _, want := range []string{
		esc(fmt.Sprintf(billingCopy["team.members_one"], 1, 12)),
		esc(fmt.Sprintf(billingCopy["renews"], periodEnd.UTC().Format("2 January 2006"))),
		esc(fmt.Sprintf(billingCopy["fact.currency"], "GBP")),
		base + `change"`, base + `renewal"`, base + `portal"`,
		`name="pack" value="apps"`, `name="quantity" value="2"`,
		`name="plan" value="business"`, esc(fmt.Sprintf(billingCopy["button.upgrade"], "Business")),
		esc(billingCopy["button.stop"]), esc(billingCopy["button.portal"]),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("paid page is missing %q", want)
		}
	}
	if strings.Contains(body, base+`checkout"`) {
		t.Error("a paid account was offered checkout")
	}
	if n, m := strings.Count(body, `method="post" action="/a/`+pf.acct.Sqid+`/billing/`), strings.Count(body, `name="csrf" value="`+pf.csrf+`"`); m < n || n == 0 {
		t.Errorf("%d billing forms, %d CSRF fields", n, m)
	}

	// Renewal stopped: the end date, Resume, and no Stop.
	b, _ := pf.st.BillingAccount(pf.acct.ID)
	b.CancelAtPeriodEnd = true
	if err := pf.st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	_, body = pf.page(t, "")
	if !strings.Contains(body, esc(fmt.Sprintf(billingCopy["notice.ending"], periodEnd.UTC().Format("2 January 2006")))) ||
		!strings.Contains(body, `name="renewal" value="resume"`) || strings.Contains(body, `name="renewal" value="stop"`) {
		t.Errorf("ending page:\n%s", body)
	}
	b.CancelAtPeriodEnd = false

	// Seat drift adds Match seats and its notice.
	b.SeatDriftAt, b.SeatDriftMembers = time.Now(), 10
	if err := pf.st.PutBillingState(*b); err != nil {
		t.Fatal(err)
	}
	_, body = pf.page(t, "")
	if !strings.Contains(body, esc(fmt.Sprintf(billingCopy["notice.seat_drift"], 12, 10))) || !strings.Contains(body, base+`seats"`) {
		t.Errorf("seat drift page:\n%s", body)
	}

	// An unresolved operation offers Confirm now.
	if err := pf.st.BeginBillingOp(billingOp{ID: "op_page", AccountID: pf.acct.ID, Subscription: "sub_1", Kind: opPack, PeriodEnd: periodEnd,
		Target: opTarget{Quantities: map[string]int64{"p": 1}}, StartQuantity: knownStart(2), Prepared: billing.Prepared{Kind: billing.PreparedChange, Method: "POST", Path: "/x", Key: "op:op_page"},
		State: opUnresolved, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	_, body = pf.page(t, "")
	if !strings.Contains(body, esc(billingCopy["notice.confirming"])) || !strings.Contains(body, base+`confirm"`) {
		t.Errorf("unresolved op page:\n%s", body)
	}

	// An open problem wins.
	if _, err := pf.st.OpenBillingProblem(pf.acct.ID, "sub_1", problemSeatsUnpaid, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, body = pf.page(t, "")
	if !strings.Contains(body, esc(billingCopy["notice.seats_unpaid"])) || strings.Contains(body, base+`confirm"`) {
		t.Errorf("seats unpaid page:\n%s", body)
	}
}

// TestBillingPageOpenIntent: an open Checkout offers continue (a GET, so
// the session token never rides in a URL) and start over (the intent's
// own request, posted with CSRF).
// TestBillingPageSummaryCountsPaidSeats: the summary shows a team plan's
// limits at its paid seats, as enforcement counts them (teamMembers), not
// at the current member count. 20 seats with 10 members is 20 seats'
// limits: 25 x 0.2 x 20 = 100 apps and instances, not 50.
func TestBillingPageSummaryCountsPaidSeats(t *testing.T) {
	pf := newBillingPageFixture(t)
	for i := 0; i < 9; i++ { // the owner and 9: 10 members
		if err := pf.st.AddMember(pf.acct.ID, fmt.Sprintf("s%d@example.com", i), RoleMember, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pf.st.SetAccountPlan(pf.acct.ID, "community", map[string]int{}, 20, PlanSourceBilling, nil, "billing", "billing", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := pf.st.PutBillingState(billingAccount{AccountID: pf.acct.ID, Subscription: "sub_1", State: billing.StatePaid, Live: true,
		Currency: "usd", PeriodEnd: periodEnd, Plan: "community", Seats: 20, PaidSeats: 20, PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	_, body := pf.page(t, "")
	i := strings.Index(body, `class="tile billing-now"`)
	if i < 0 {
		t.Fatalf("no summary:\n%s", body)
	}
	summary := body[i:]
	summary = summary[:strings.Index(summary, "</section>")]
	running := func(n string) string { return esc(fmt.Sprintf(billingCopy["limit.running"], n)) }
	if !strings.Contains(summary, running("100")) || strings.Contains(summary, running("50")) {
		t.Errorf("the summary is not at 20 paid seats (want %q):\n%s", running("100"), summary)
	}
}

func TestBillingPageOpenIntent(t *testing.T) {
	pf := newBillingPageFixture(t)
	ci := testIntent(pf.acct.ID, "ci_page")
	ci.State = intentOpen
	if err := pf.st.PutCheckoutIntent(ci); err != nil {
		t.Fatal(err)
	}
	_, body := pf.page(t, "")
	for _, want := range []string{
		esc(billingCopy["notice.checkout_open"]),
		`method="get" action="/a/` + pf.acct.Sqid + `/billing/continue"`,
		`action="/a/` + pf.acct.Sqid + `/billing/checkout"`, `name="start_over" value="1"`,
		`name="plan" value="community"`, `name="pack_apps" value="2"`, `name="pack_email" value="1"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("open intent page is missing %q", want)
		}
	}
	if strings.Contains(body, "continue?csrf") || strings.Contains(body, esc(billingCopy["buy.title"])) {
		t.Errorf("open intent page:\n%s", body)
	}
}

// ---- /upgrade ---------------------------------------------------------------

func TestUpgradeEntry(t *testing.T) {
	t.Run("billing off", func(t *testing.T) {
		fx := newConsoleFixture(t)
		c := newBrowser(t)
		if status, _, body := get(t, c, fx.ts.URL+"/upgrade?plan=personal"); status != http.StatusNotFound || body != unroutedBody(t, fx, c) {
			t.Fatalf("signed out, billing off = %d", status)
		}
		fx.setUser("paul@keymail.dev")
		signUp(t, fx, c, "code-upgrade-off")
		if status, _, _ := get(t, c, fx.ts.URL+"/upgrade"); status != http.StatusNotFound {
			t.Fatalf("signed in, billing off = %d", status)
		}
	})

	pf := newBillingPageFixture(t)
	signedOut := func(query string) string {
		t.Helper()
		status, loc, _ := get(t, newBrowser(t), pf.ts.URL+"/upgrade"+query)
		if status != http.StatusSeeOther {
			t.Fatalf("signed out %q = %d, want 303", query, status)
		}
		return loc
	}
	for _, c := range []struct{ query, next string }{
		{"", "/upgrade"},
		{"?plan=community&currency=eur", "/upgrade?currency=eur&plan=community"},
		{"?plan=../x", "/upgrade"},
		{"?plan=free", "/upgrade"},
		{"?plan=business&currency=" + url.QueryEscape("<script>"), "/upgrade?currency=invalid&plan=business"},
		{"?currency=USD", "/upgrade?currency=USD"},
		{"?currency=abcdefghi", "/upgrade?currency=invalid"},
		// Hostile next variants never reach the redirect.
		{"?next=" + url.QueryEscape("//evil.example") + "&plan=personal", "/upgrade?plan=personal"},
		{"?next=" + url.QueryEscape("https://evil.example/"), "/upgrade"},
		{"?plan=personal%0d%0aLocation:%20https://evil.example", "/upgrade"},
		{"?plan=" + url.QueryEscape("/\\evil.example"), "/upgrade"},
	} {
		loc := signedOut(c.query)
		if want := "/?next=" + url.QueryEscape(c.next); loc != want {
			t.Errorf("signed out %q -> %q, want %q", c.query, loc, want)
		}
		if safeNext(c.next) != c.next {
			t.Errorf("next %q is not local", c.next)
		}
	}
	// The front door carries it into its form.
	_, _, home := get(t, newBrowser(t), pf.ts.URL+signedOut("?plan=community"))
	if !strings.Contains(home, `name="next" value="`+esc("/upgrade?plan=community")+`"`) {
		t.Fatalf("the front door dropped next:\n%s", home)
	}

	// Owner of one: straight to its billing page, the query kept.
	status, loc, _ := get(t, pf.owner, pf.ts.URL+"/upgrade?plan=community&currency=eur&next=//evil.example")
	if want := pf.billingPath("currency=eur&plan=community"); status != http.StatusSeeOther || loc != want {
		t.Fatalf("owner of one = %d -> %q, want 303 -> %q", status, loc, want)
	}
	if _, loc, _ := get(t, pf.owner, pf.ts.URL+"/upgrade"); loc != pf.billingPath("") {
		t.Fatalf("owner of one, no query -> %q", loc)
	}

	// Owner of two: the picker, the most recent first.
	second := domains.Sqid(502)
	if err := pf.st.CreateAccount(502, second, "later", "owner"+pf.acct.Sqid+"@example.com", time.Unix(1_800_000_000, 0)); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, pf.owner, pf.ts.URL+"/upgrade?plan=business")
	if status != http.StatusOK || !strings.Contains(body, esc(billingCopy["pick.title"])) {
		t.Fatalf("owner of two = %d:\n%s", status, body)
	}
	first, later := `href="/a/`+pf.acct.Sqid+`/billing?plan=business"`, `href="/a/`+second+`/billing?plan=business"`
	if i, j := strings.Index(body, later), strings.Index(body, first); i < 0 || j < 0 || i > j {
		t.Fatalf("picker order: later at %d, first at %d:\n%s", i, j, body)
	}

	// A member who owns nothing: the not-owner page.
	if err := pf.st.AddMember(pf.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member, _ := signInAs(t, pf.consoleFixture, "member@example.com", "code-upgrade-member")
	status, loc, body = get(t, member, pf.ts.URL+"/upgrade?plan=personal")
	if status != http.StatusOK || loc != "" || !strings.Contains(body, esc(billingCopy["upgrade.not_owner"])) ||
		!strings.Contains(body, esc(billingCopy["upgrade.not_owner_title"])) {
		t.Fatalf("owner of none = %d -> %q:\n%s", status, loc, body)
	}
	// Call 1: with a link to create an account of their own.
	if !strings.Contains(body, `<a href="/accounts/new">`+esc(billingCopy["upgrade.new_account"])+`</a>`) {
		t.Fatalf("owner of none: no link to /accounts/new:\n%s", body)
	}
}

func TestUpgradeAfterSignupLandsOnBilling(t *testing.T) {
	bf := newBillingFixture(t)
	bf.srv.billing.ready.Store(true)
	c := newBrowser(t)
	status, loc, _ := get(t, c, bf.ts.URL+"/upgrade?plan=personal&currency=gbp")
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/?next=") {
		t.Fatalf("signed out = %d -> %q", status, loc)
	}
	u, _ := url.Parse(loc)
	next := u.Query().Get("next")

	// A brand-new person signs up with that next.
	bf.setUser("newcomer@keymail.dev")
	status, loc = keymailWalk(t, bf.consoleFixture, c, "?next="+url.QueryEscape(next), "code-upgrade-new")
	if status != http.StatusSeeOther || loc != next {
		t.Fatalf("callback = %d -> %q, want 303 -> %q", status, loc, next)
	}
	accts, err := bf.st.AccountsFor("newcomer@keymail.dev")
	if err != nil || len(accts) != 1 || accts[0].Role != RoleOwner {
		t.Fatalf("accounts = %+v, %v; want the one minted on landing", accts, err)
	}
	status, loc, _ = get(t, c, bf.ts.URL+loc)
	if want := "/a/" + accts[0].Sqid + "/billing?currency=gbp&plan=personal"; status != http.StatusSeeOther || loc != want {
		t.Fatalf("upgrade after signup = %d -> %q, want %q", status, loc, want)
	}
	status, _, body := get(t, c, bf.ts.URL+loc)
	if status != http.StatusOK || !strings.Contains(body, `name="plan" value="personal" checked`) ||
		!strings.Contains(body, `name="currency" value="gbp" checked`) {
		t.Fatalf("billing page = %d:\n%s", status, body)
	}
}

// ---- review fix round 1 -----------------------------------------------------

// htmlForm is the first form in body whose opening tag contains open, up
// to its </form>; "" when there is none.
func htmlForm(body, open string) string {
	i := strings.Index(body, open)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], "</form>")
	if j < 0 {
		return body[i:]
	}
	return body[i : i+j]
}

var (
	radioField  = regexp.MustCompile(`<input type="radio" name="currency" value="([^"]*)"([^>]*)>`)
	hiddenCcy   = regexp.MustCompile(`<input type="hidden" name="currency" value="([^"]*)">`)
	planBlock   = regexp.MustCompile(`(?s)<p data-plan="([^"]+)">(.*?)</p>`)
	packBlock   = regexp.MustCompile(`(?s)<tr data-pack="([^"]+)">(.*?)</tr>`)
	priceSpan   = regexp.MustCompile(`<span class="small price price-([a-z0-9]+)( total)?" data-currency="([a-z0-9]+)">([^<]*)</span>`)
	anyPriceTag = regexp.MustCompile(`class="[^"]*\bprice\b`)
)

// buyFormPrices is the purchase form the billing page renders, parsed: the
// currencies it can submit (each radio, or the fixed hidden field), which
// radios are checked and required, and every price element by plan or
// pack, currency and kind ("price" or "total").
type buyFormPrices struct {
	submits, checked []string
	allRequired      bool
	prices           map[string]map[string]map[string]string // plan or "pack:<name>" -> currency -> kind -> text
}

func parseBuyForm(t *testing.T, form string) buyFormPrices {
	t.Helper()
	got := buyFormPrices{allRequired: true, prices: map[string]map[string]map[string]string{}}
	for _, m := range radioField.FindAllStringSubmatch(form, -1) {
		got.submits = append(got.submits, m[1])
		if strings.Contains(m[2], " checked") {
			got.checked = append(got.checked, m[1])
		}
		if !strings.Contains(m[2], " required") {
			got.allRequired = false
		}
	}
	for _, m := range hiddenCcy.FindAllStringSubmatch(form, -1) {
		got.submits = append(got.submits, m[1])
	}
	spans := 0
	add := func(owner, body string) {
		for _, m := range priceSpan.FindAllStringSubmatch(body, -1) {
			spans++
			if m[1] != m[3] {
				t.Errorf("%s: a price tagged price-%s carries data-currency %s", owner, m[1], m[3])
			}
			kind := "price"
			if m[2] != "" {
				kind = "total"
			}
			if got.prices[owner] == nil {
				got.prices[owner] = map[string]map[string]string{}
			}
			if got.prices[owner][m[1]] == nil {
				got.prices[owner][m[1]] = map[string]string{}
			}
			if _, dup := got.prices[owner][m[1]][kind]; dup {
				t.Errorf("%s: two %s %s elements", owner, m[1], kind)
			}
			got.prices[owner][m[1]][kind] = html.UnescapeString(m[4])
		}
	}
	for _, m := range planBlock.FindAllStringSubmatch(form, -1) {
		add(m[1], m[2])
	}
	for _, m := range packBlock.FindAllStringSubmatch(form, -1) {
		add("pack:"+m[1], m[2])
	}
	// No price outside a plan or pack, and none untagged.
	if n := len(anyPriceTag.FindAllString(form, -1)); n != spans {
		t.Errorf("the purchase form has %d price elements, %d of them tagged by plan or pack and currency", n, spans)
	}
	return got
}

// assertBuyFormPriced is the guard: every currency the purchase form can
// submit has a price for every offered plan (and a total on a team plan)
// and every offered pack, each the book's; no price is in a currency the
// form can't submit; and with radios, a CSS rule per sold currency hides
// every price but the checked currency's.
func assertBuyFormPriced(t *testing.T, pf *billingPageFixture, body string, members int) buyFormPrices {
	t.Helper()
	cat, book := pf.srv.cfg.PlanCatalog, pf.srv.billing.cfg.Book
	form := htmlForm(body, `<form class="buy" method="post" action="/a/`+pf.acct.Sqid+`/billing/checkout">`)
	if form == "" {
		t.Fatalf("no purchase form:\n%s", body)
	}
	got := parseBuyForm(t, form)
	if len(got.submits) == 0 {
		t.Fatalf("the purchase form submits no currency:\n%s", form)
	}
	var paid, packs []string
	for name, p := range cat.Plans {
		if !p.Paid {
			continue
		}
		paid = append(paid, name)
		for _, pk := range p.Packs {
			if !slices.Contains(packs, pk) {
				packs = append(packs, pk)
			}
		}
	}
	for _, c := range got.submits {
		for _, name := range paid {
			p := cat.Plans[name]
			price, _ := book.PlanPrice(name, c)
			want := map[string]string{"price": fmt.Sprintf(billingCopy["plan.price"], plans.FormatMinor(c, price))}
			if p.Team != nil {
				want = map[string]string{
					"price": fmt.Sprintf(billingCopy["team.price"], plans.FormatMinor(c, price), p.Team.MinMembers),
					"total": fmt.Sprintf(billingCopy["team.total"], plans.FormatMinor(c, price*int64(p.Team.Billed(members)))),
				}
			}
			for kind, w := range want {
				if g := got.prices[name][c][kind]; g != w {
					t.Errorf("plan %s, %s %s = %q, want %q", name, c, kind, g, w)
				}
			}
		}
		for _, pk := range packs {
			price, _ := book.PackPrice(pk, c)
			if g, w := got.prices["pack:"+pk][c]["price"], fmt.Sprintf(billingCopy["pack.price"], plans.FormatMinor(c, price)); g != w {
				t.Errorf("pack %s, %s price = %q, want %q", pk, c, g, w)
			}
		}
	}
	for owner, byCcy := range got.prices {
		for c := range byCcy {
			if !slices.Contains(got.submits, c) {
				t.Errorf("%s shows a %s price, which the form can't submit (%v)", owner, c, got.submits)
			}
		}
	}
	rule := func(c string) string {
		return `.buy:has(input[name=currency][value=` + c + `]:checked) .price:not(.price-` + c + `){display:none}`
	}
	// With radios, one rule per sold currency and no other price rule, so
	// nothing is hidden while no radio is checked; a fixed currency has
	// none.
	fixed := len(hiddenCcy.FindAllString(form, -1)) > 0
	for _, c := range book.Currencies {
		if has := strings.Contains(body, rule(c)); has == fixed {
			t.Errorf("fixed %v: the CSS rule for %s present = %v", fixed, c, has)
		}
	}
	if n, want := strings.Count(body, " .price"), len(book.Currencies); !fixed && n != want || fixed && n != 0 {
		t.Errorf("%d CSS rules name .price, want one per sold currency (fixed %v)", n, fixed)
	}
	return got
}

// TestBillingPagePricesFollowShownCurrency: the purchase form can only
// submit a currency whose prices are on the page, and shows the checked
// one's. Absent query: the default preselected; sold code: it; refused:
// nothing checked and the radios required, so the owner must choose a
// sold one; fixed: text, a hidden field and its prices alone.
func TestBillingPagePricesFollowShownCurrency(t *testing.T) {
	pf := newBillingPageFixture(t)
	book := pf.srv.billing.cfg.Book
	for _, c := range []struct {
		query   string
		checked []string
	}{
		{"", []string{book.DefaultCurrency}}, // no country: the book's default
		{"currency=gbp", []string{"gbp"}},
		{"currency=eur", []string{"eur"}},
		{"currency=jpy", nil},
		{"currency=" + url.QueryEscape("<script>"), nil},
		{"currency=USD", nil},
		{"plan=community&currency=gbp", []string{"gbp"}},
	} {
		t.Run(c.query, func(t *testing.T) {
			_, body := pf.page(t, c.query)
			got := assertBuyFormPriced(t, pf, body, 1)
			if !slices.Equal(got.submits, book.Currencies) {
				t.Errorf("radios = %v, want the book's %v", got.submits, book.Currencies)
			}
			if !slices.Equal(got.checked, c.checked) {
				t.Errorf("checked = %v, want %v", got.checked, c.checked)
			}
			if !got.allRequired {
				t.Error("the currency radios are not required")
			}
			if strings.Contains(body, `<form method="get" action="/a/`+pf.acct.Sqid+`/billing">`) {
				t.Error("a separate currency form is back")
			}
		})
	}

	// Team totals follow the member count in every currency.
	for i := 0; i < 11; i++ {
		if err := pf.st.AddMember(pf.acct.ID, fmt.Sprintf("t%d@example.com", i), RoleMember, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	_, body := pf.page(t, "")
	assertBuyFormPriced(t, pf, body, 12)

	// A fixed currency: text and the hidden field, its prices alone, no
	// radios and no rules.
	if err := pf.st.PutBillingState(billingAccount{AccountID: pf.acct.ID, Subscription: "sub_old", State: billing.StateEnded,
		Currency: "eur", PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	_, body = pf.page(t, "currency=gbp")
	got := assertBuyFormPriced(t, pf, body, 12)
	if !slices.Equal(got.submits, []string{"eur"}) || len(got.checked) != 0 {
		t.Errorf("fixed eur: submits %v, checked %v", got.submits, got.checked)
	}
}

// TestBillingPageActionsInOrder: the page renders the offered actions in
// the decision's order (Change, Stop, Portal; Match seats first on drift).
func TestBillingPageActionsInOrder(t *testing.T) {
	pf := newBillingPageFixture(t)
	if _, err := pf.st.SetAccountPlan(pf.acct.ID, "community", map[string]int{"apps": 2}, 12, PlanSourceBilling, nil, "billing", "billing", time.Now()); err != nil {
		t.Fatal(err)
	}
	paid := billingAccount{AccountID: pf.acct.ID, Customer: "cus_1", Subscription: "sub_1", State: billing.StatePaid, Live: true,
		Currency: "usd", PeriodEnd: periodEnd, Plan: "community", Seats: 12, PaidSeats: 12, PaidPacks: map[string]int{"apps": 2}}
	base := `/a/` + pf.acct.Sqid + `/billing/`
	marker := map[string]string{
		offerConfirm: base + `confirm"`, offerContinue: base + `continue"`, offerStartOver: `name="start_over"`,
		offerMatchSeats: base + `seats"`, offerResume: `name="renewal" value="resume"`, offerChange: base + `change"`,
		offerStop: `name="renewal" value="stop"`, offerPortal: base + `portal"`, offerBuy: base + `checkout"`,
	}
	for _, c := range []struct {
		name string
		mod  func(b *billingAccount)
		want []string
	}{
		{"paid", nil, []string{offerChange, offerStop, offerPortal}},
		{"seat drift", func(b *billingAccount) { b.SeatDriftAt, b.SeatDriftMembers = time.Now(), 10 },
			[]string{offerMatchSeats, offerChange, offerStop, offerPortal}},
		{"ending", func(b *billingAccount) { b.CancelAtPeriodEnd = true }, []string{offerResume, offerPortal}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := paid
			if c.mod != nil {
				c.mod(&b)
			}
			if err := pf.st.PutBillingState(b); err != nil {
				t.Fatal(err)
			}
			_, body := pf.page(t, "")
			last := -1
			for _, k := range c.want {
				i := strings.Index(body, marker[k])
				if i < 0 {
					t.Fatalf("%s is not offered:\n%s", k, body)
				}
				if i < last {
					t.Errorf("%s renders before the action the decision puts ahead of it (order %v)", k, c.want)
				}
				last = i
			}
		})
	}
}

// ---- the success screen ---------------------------------------------------

// payFor makes the fixture's account a live, paid subscriber to plan with
// packs, in usd; mod adjusts the billing state first.
func (pf *billingPageFixture) payFor(t *testing.T, plan string, packs map[string]int, mod func(b *billingAccount)) {
	t.Helper()
	seats := 0
	if p := pf.srv.cfg.PlanCatalog.Plans[plan]; p.Team != nil {
		seats = p.Team.MinMembers
	}
	if _, err := pf.st.SetAccountPlan(pf.acct.ID, plan, packs, seats, PlanSourceBilling, nil, "billing", "billing", time.Now()); err != nil {
		t.Fatal(err)
	}
	b := billingAccount{AccountID: pf.acct.ID, Customer: "cus_1", Subscription: "sub_1", State: billing.StatePaid, Live: true,
		Currency: "usd", PeriodEnd: periodEnd, Plan: plan, Seats: seats, PaidSeats: seats, PaidPacks: packs}
	if mod != nil {
		mod(&b)
	}
	if err := pf.st.PutBillingState(b); err != nil {
		t.Fatal(err)
	}
}

// successScreen is the success screen's markup in body, "" when the page is
// not the success screen.
func successScreen(body string) string {
	i := strings.Index(body, `<section class="done"`)
	if i < 0 {
		return ""
	}
	s := body[i:]
	return s[:strings.Index(s, "</section>")+len("</section>")]
}

// billingPageParts are markers of the billing page's own sections and the
// account chrome around it, none of which the success screen carries.
var billingPageParts = []string{
	`class="tile billing-now"`, `id="packs-title"`, `id="upgrade"`, `class="banner`, `class="pagehead"`,
	`<form`, `<nav`, `class="switcher"`, `/billing/change"`, `/billing/portal"`,
}

// TestBillingPageSuccessScreen: ?done=checkout, ?done=upgrade and
// ?done=packs (the markers a completed purchase redirects with) replace
// the billing page with a screen of its own: the message for that
// purchase, the room the plan gives, and Add packs, Upgrade and Go to your
// apps, with nothing else of the billing page or the account's chrome.
// Add packs and Upgrade go back to the billing page's own sections.
func TestBillingPageSuccessScreen(t *testing.T) {
	pf := newBillingPageFixture(t)
	sqid := pf.acct.Sqid
	pf.payFor(t, "personal", map[string]int{"apps": 2}, nil)
	l, err := pf.srv.cfg.PlanCatalog.Effective("personal", map[string]int{"apps": 2}, nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	room := fmt.Sprintf(billingCopy["welcome.room_domains"],
		fmt.Sprintf(billingCopy["limit.running"], billingCount(int64(l.RunningThings))), billingBytes(l.DiskBytes))

	_, plain := pf.page(t, "")
	for _, c := range []struct {
		marker      string
		title, lede string
	}{
		{"checkout", billingCopy["welcome.title"], fmt.Sprintf(billingCopy["welcome.lede"], pf.acct.Name, "Personal")},
		{"upgrade", fmt.Sprintf(billingCopy["done.upgrade.title"], "Personal"), fmt.Sprintf(billingCopy["done.upgrade.lede"], pf.acct.Name)},
		{"packs", billingCopy["done.packs.title"], fmt.Sprintf(billingCopy["done.packs.lede"], pf.acct.Name)},
	} {
		t.Run(c.marker, func(t *testing.T) {
			status, body := pf.page(t, "done="+c.marker)
			screen := successScreen(body)
			if status != http.StatusOK || screen == "" {
				t.Fatalf("paid account with ?done=%s: %d, no success screen:\n%s", c.marker, status, body)
			}
			for _, want := range []string{
				`<h1 id="done-title">` + esc(c.title) + `</h1>`,
				esc(c.lede), esc(room),
				`href="/a/` + sqid + `/billing#packs-title"`, esc(billingCopy["welcome.packs"]),
				`href="/a/` + sqid + `/billing#upgrade"`, esc(billingCopy["welcome.upgrade"]),
				`href="/a/` + sqid + `/"`, esc(billingCopy["welcome.apps"]),
			} {
				if !strings.Contains(screen, want) {
					t.Errorf("the screen is missing %q:\n%s", want, screen)
				}
			}
			if !strings.Contains(body, "<title>"+esc(c.title)+" · ") {
				t.Errorf("the document title is not the screen's:\n%s", body[:strings.Index(body, "</title>")+8])
			}
			// Nothing of the billing page, and none of the account's
			// chrome: no nav, no switcher, no forms at all.
			for _, part := range billingPageParts {
				if strings.Contains(body, part) {
					t.Errorf("the success screen carries %q", part)
				}
			}
			// Each link lands on an id the billing page itself has, without
			// the marker (which would show this screen again).
			for _, m := range regexp.MustCompile(`href="/a/[^"/]+/billing([^"]*)"`).FindAllStringSubmatch(screen, -1) {
				frag, ok := strings.CutPrefix(m[1], "#")
				if !ok || frag == "" {
					t.Errorf("a link to the billing page carries %q, want only a fragment", m[1])
					continue
				}
				if !strings.Contains(plain, `id="`+frag+`"`) {
					t.Errorf("the screen links #%s, which the billing page has no id for", frag)
				}
			}
		})
	}

	// An unknown marker, or the old one, is the billing page.
	for _, q := range []string{"done=1", "done=refund", "welcome=1", "done="} {
		if _, body := pf.page(t, q); successScreen(body) != "" || !strings.Contains(body, `class="tile billing-now"`) {
			t.Errorf("?%s: want the billing page, no success screen", q)
		}
	}

	// Without a marker, a paid account's page is the billing page.
	if successScreen(plain) != "" || !strings.Contains(plain, `class="tile billing-now"`) {
		t.Fatalf("no marker, yet the success screen shows:\n%s", plain)
	}

	// The top plan: nothing higher, so no Upgrade.
	pf.payFor(t, "business", map[string]int{}, nil)
	_, body := pf.page(t, "done=upgrade")
	if screen := successScreen(body); screen == "" || strings.Contains(screen, `#upgrade"`) || strings.Contains(screen, esc(billingCopy["welcome.upgrade"])) {
		t.Errorf("top plan: want the screen without Upgrade:\n%s", screen)
	}

	// A plan with no packs: no Add packs.
	cat := pf.srv.cfg.PlanCatalog
	business := cat.Plans["business"]
	business.Packs = nil
	cat.Plans["business"] = business
	_, body = pf.page(t, "done=checkout")
	if screen := successScreen(body); screen == "" || strings.Contains(screen, `#packs-title"`) || strings.Contains(screen, esc(billingCopy["welcome.packs"])) {
		t.Errorf("no packs: want the screen without Add packs:\n%s", screen)
	}

	// The marker's flash steps aside: the screen says more.
	pf.payFor(t, "personal", map[string]int{}, nil)
	u, _ := url.Parse(pf.ts.URL)
	done := fmt.Sprintf(billingCopy["checkout.done"], "Personal")
	pf.owner.Jar.SetCookies(u, []*http.Cookie{{Name: flashCookie, Value: url.QueryEscape("ok|" + done), Path: "/"}})
	_, body = pf.page(t, "done=checkout")
	if successScreen(body) == "" || strings.Contains(body, esc(done)) {
		t.Errorf("with the return's flash: want the screen and no flash:\n%s", body)
	}
	// ... and is taken, so it doesn't turn up on the next page either.
	if _, body = pf.page(t, ""); strings.Contains(body, esc(done)) {
		t.Error("the flash the screen replaced showed on the next page")
	}
}

// TestBillingPageSuccessScreenRefused: the marker proves nothing on its own.
// A free, settling, collecting or ending account, and a member, get the
// billing page with no success screen, whatever the marker says.
func TestBillingPageSuccessScreenRefused(t *testing.T) {
	pf := newBillingPageFixture(t)
	markers := []string{"checkout", "upgrade", "packs"}

	// A free account: a hand-typed marker shows nothing extra.
	for _, m := range markers {
		if _, body := pf.page(t, "done="+m); successScreen(body) != "" || !strings.Contains(body, `class="tile billing-now"`) {
			t.Errorf("free account, ?done=%s: want the billing page:\n%s", m, body)
		}
	}

	// Settling, collecting, ending, or a plan an operator set: the page
	// keeps its notice.
	for _, c := range []struct {
		name, notice string
		mod          func(b *billingAccount)
	}{
		{"settling", "notice.settling", func(b *billingAccount) { b.State = billing.StatePending }},
		{"collecting", "notice.collecting", func(b *billingAccount) { b.Collecting = true }},
		{"unpaid", "notice.pending_payment", func(b *billingAccount) { b.PendingUpdate = true }},
	} {
		pf.payFor(t, "personal", map[string]int{}, c.mod)
		for _, m := range markers {
			_, body := pf.page(t, "done="+m)
			if successScreen(body) != "" || !strings.Contains(body, esc(billingCopy[c.notice])) {
				t.Errorf("%s, ?done=%s: want its notice and no screen:\n%s", c.name, m, body)
			}
		}
	}
	pf.payFor(t, "personal", map[string]int{}, func(b *billingAccount) { b.CancelAtPeriodEnd = true })
	if _, body := pf.page(t, "done=upgrade"); successScreen(body) != "" || !strings.Contains(body, `class="tile billing-now"`) {
		t.Errorf("renewal stopped, ?done=upgrade: want the billing page:\n%s", body)
	}

	// A member never sees a purchase's success screen.
	pf.payFor(t, "personal", map[string]int{}, nil)
	if err := pf.st.AddMember(pf.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member, _ := signInAs(t, pf.consoleFixture, "member@example.com", "code-billing-done-member")
	for _, m := range markers {
		if _, _, body := get(t, member, pf.ts.URL+pf.billingPath("done="+m)); successScreen(body) != "" || !strings.Contains(body, `class="tile billing-now"`) {
			t.Errorf("a member, ?done=%s: want the billing page:\n%s", m, body)
		}
	}
}

// TestBillingPageMembersPlural: the summary counts a team's members as
// "1 member" and "2 members".
func TestBillingPageMembersPlural(t *testing.T) {
	pf := newBillingPageFixture(t)
	pf.payFor(t, "community", map[string]int{}, nil)
	summary := func() string {
		_, body := pf.page(t, "")
		i := strings.Index(body, `class="tile billing-now"`)
		if i < 0 {
			t.Fatalf("no summary:\n%s", body)
		}
		s := body[i:]
		return s[:strings.Index(s, "</section>")]
	}
	seats := pf.srv.cfg.PlanCatalog.Plans["community"].Team.MinMembers
	one := fmt.Sprintf(billingCopy["team.members_one"], 1, seats)
	if s := summary(); !strings.Contains(s, esc(one)) || !strings.HasPrefix(one, "1 member,") {
		t.Errorf("one member: want %q:\n%s", one, s)
	}
	if err := pf.st.AddMember(pf.acct.ID, "second@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	two := fmt.Sprintf(billingCopy["team.members_many"], 2, seats)
	if s := summary(); !strings.Contains(s, esc(two)) || !strings.HasPrefix(two, "2 members,") {
		t.Errorf("two members: want %q:\n%s", two, s)
	}
}

// TestBillingPageReadablePacksAndCurrency: the summary lists each pack held
// as "4 Apps packs" (one line a pack) and names the currency in capitals,
// as do the currency controls; the values they post stay the codes.
func TestBillingPageReadablePacksAndCurrency(t *testing.T) {
	pf := newBillingPageFixture(t)
	pf.payFor(t, "personal", map[string]int{"apps": 4, "disk": 1}, func(b *billingAccount) { b.Currency = "gbp" })
	_, body := pf.page(t, "")
	i := strings.Index(body, `class="tile billing-now"`)
	summary := body[i:]
	summary = summary[:strings.Index(summary, "</section>")]
	for _, want := range []string{
		"<li>" + esc(fmt.Sprintf(billingCopy["fact.pack_many"], 4, "Apps")) + "</li>",
		"<li>" + esc(fmt.Sprintf(billingCopy["fact.pack_one"], 1, "Disk")) + "</li>",
		esc(fmt.Sprintf(billingCopy["fact.currency"], "GBP")),
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary is missing %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "apps 4") || strings.Contains(summary, "gbp") {
		t.Errorf("the summary still shows raw pack or currency codes:\n%s", summary)
	}

	// The radios' labels read in capitals; their values stay the codes.
	free := newBillingPageFixture(t)
	_, body = free.page(t, "")
	for _, c := range free.srv.billing.cfg.Book.Currencies {
		if !strings.Contains(body, `value="`+c+`"`) || !strings.Contains(body, "<span>"+strings.ToUpper(c)+"</span>") {
			t.Errorf("currency %s: want value %q and label %q", c, c, strings.ToUpper(c))
		}
	}

	// A fixed currency shows in capitals and still posts its code.
	if err := free.st.PutBillingState(billingAccount{AccountID: free.acct.ID, Subscription: "sub_old", State: billing.StateEnded,
		Currency: "eur", PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	_, body = free.page(t, "currency=usd")
	for _, want := range []string{`<span class="seg-fixed">EUR</span>`, `name="currency" value="eur"`,
		esc(fmt.Sprintf(billingCopy["currency.fixed"], "EUR"))} {
		if !strings.Contains(body, want) {
			t.Errorf("fixed currency page is missing %q", want)
		}
	}
}
