package console

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
)

// The custom-domain gate (plangate.go): an account whose plan does not
// include custom domains sees the attach controls switched off, with why
// and, where billing is on, a link to its billing page. The doors still
// refuse, and say where to upgrade.

const gateOrigin = "https://console.example.com"

// gatedDomainsFixture is the default fixture's ops account under the
// example catalog's free plan (no custom domains), signed in as its owner,
// with billing on when bill is set.
func gatedDomainsFixture(t *testing.T, bill bool) (*consoleFixture, *http.Client) {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	if bill {
		enableBilling(t, fx.srv)
	}
	fx.srv.cfg.Origin = gateOrigin
	governOps(fx) // the fixture account is ops
	return fx, signInPaul(t, fx)
}

var attachFormRe = regexp.MustCompile(`(?s)<form method="post" action="[^"]*/domains/attach" class="settings-row">.*?</form>`)

// attachForm is the app Settings attach form's markup in body.
func attachForm(t *testing.T, body string) string {
	t.Helper()
	f := attachFormRe.FindString(body)
	if f == "" {
		t.Fatalf("no attach form on the page:\n%s", body)
	}
	return f
}

// enabledSubmit reports whether form has a submit button not marked
// disabled.
func enabledSubmit(form string) bool {
	for _, b := range regexp.MustCompile(`<button[^>]*type="submit"[^>]*>`).FindAllString(form, -1) {
		if !strings.Contains(b, " disabled") {
			return true
		}
	}
	return false
}

func TestDomainAttachFormGatedOnAPlanWithoutCustomDomains(t *testing.T) {
	fx, c := gatedDomainsFixture(t, true)
	hint := html.EscapeString(capMessage("browser.gate.custom_domain"))
	upgrade := `<a href="/a/` + fx.sqid + `/billing">` + capMessage("browser.gate.upgrade") + `</a>`

	status, _, body := get(t, c, fx.u("/apps/kass/settings/domains"))
	if status != http.StatusOK {
		t.Fatalf("settings = %d:\n%s", status, body)
	}
	if !strings.Contains(body, hint) || !strings.Contains(body, upgrade) {
		t.Fatalf("settings: no gate hint with its upgrade link:\n%s", body)
	}
	form := attachForm(t, body)
	if enabledSubmit(form) {
		t.Errorf("settings: the attach form has an enabled submit:\n%s", form)
	}
	if !regexp.MustCompile(`<input type="text" id="attach-host"[^>]* disabled`).MatchString(form) {
		t.Errorf("settings: the host field is not disabled:\n%s", form)
	}

	status, _, body = get(t, c, fx.u("/domains"))
	if status != http.StatusOK {
		t.Fatalf("domains = %d:\n%s", status, body)
	}
	if !strings.Contains(body, hint) || !strings.Contains(body, upgrade) {
		t.Fatalf("domains: no gate hint with its upgrade link:\n%s", body)
	}
	add := htmlForm(body, `class="envvar-panel" method="post"`)
	if add == "" || enabledSubmit(add) || !strings.Contains(add, `name="host" placeholder=`) ||
		!regexp.MustCompile(`id="add-host"[^>]* disabled`).MatchString(add) {
		t.Errorf("domains: the add form is not switched off:\n%s", add)
	}
	if strings.Contains(body, "/domains/buy") {
		t.Errorf("domains: buying is offered on a plan without custom domains:\n%s", body)
	}
}

// A plan with custom domains, or no catalog at all, shows the forms as
// they always were.
func TestDomainAttachFormOpenWhenThePlanAllowsIt(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, *consoleFixture){
		"paid plan": func(t *testing.T, fx *consoleFixture) {
			fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
			governOps(fx)
			acct, _ := fx.st.AccountBySqid(fx.sqid)
			if _, err := fx.st.SetAccountPlan(acct.ID, "personal", nil, PlanSourceOperator, nil, "test", "ops@example.com", planNow); err != nil {
				t.Fatal(err)
			}
		},
		"no catalog": func(*testing.T, *consoleFixture) {},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			setup(t, fx)
			c := signInPaul(t, fx)
			_, _, body := get(t, c, fx.u("/apps/kass/settings/domains"))
			if form := attachForm(t, body); !enabledSubmit(form) || strings.Contains(form, " disabled") {
				t.Errorf("attach form switched off:\n%s", form)
			}
			if strings.Contains(body, html.EscapeString(capMessage("browser.gate.custom_domain"))) {
				t.Errorf("gate hint shown:\n%s", body)
			}
		})
	}
}

// Billing off: plans an operator assigns, nothing to buy. The control is
// still off with its hint, but nothing links to a billing page, and the
// refusals say no without pointing anywhere.
func TestDomainGateWithBillingOff(t *testing.T) {
	fx, c := gatedDomainsFixture(t, false)
	_, _, body := get(t, c, fx.u("/apps/kass/settings/domains"))
	if !strings.Contains(body, html.EscapeString(capMessage("browser.gate.custom_domain"))) {
		t.Fatalf("no gate hint:\n%s", body)
	}
	if enabledSubmit(attachForm(t, body)) {
		t.Error("the attach form has an enabled submit")
	}
	if strings.Contains(body, "/billing") || strings.Contains(body, capMessage("browser.gate.upgrade")) {
		t.Errorf("an upgrade link with billing off:\n%s", body)
	}
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	ref := fx.srv.customDomainRefusal(acct, "docs.example.com")
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != capMessage("cli.cap.custom_domain") {
		t.Fatalf("refusal with billing off = %+v, want the plain cap", ref)
	}
	csrf := sessionToken(t, fx, c)
	status, _, page := postForm(t, c, fx.u("/apps/kass/domains/attach"), url.Values{"csrf": {csrf}, "host": {"docs.example.com"}})
	if status != http.StatusConflict || !strings.Contains(page, html.EscapeString(capMessage("browser.cap.custom_domain"))) ||
		strings.Contains(page, capMessage("browser.gate.upgrade")) {
		t.Fatalf("browser refusal with billing off = %d:\n%s", status, page)
	}
	claimAbsent(t, fx, "docs.example.com")
}

// The doors keep refusing a posted attach, and now name the way to a plan
// that allows it: the CLI's words carry the billing page's full URL, and
// the browser's refusal page links to it.
func TestCustomDomainRefusalPointsAtUpgrade(t *testing.T) {
	fx, member := domainOwnerFixture(t, "code-gate-domain")
	shipVersion(t, fx, "titogo", "v1")
	seedChannel(t, fx, "titogo", "canary/live", "v1")
	enableBilling(t, fx.srv)
	fx.srv.cfg.Origin = gateOrigin
	governOps(fx)
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member, `{"host":"tickets.example.com","route":"go.tito.io"}`)
	want := capMessage("cli.cap.custom_domain") + ". " + capMessage("cli.cap.upgrade", gateOrigin+"/a/bab/billing")
	if code != http.StatusConflict || !strings.Contains(out, want) || !strings.Contains(out, `"code":"cap"`) {
		t.Fatalf("JSON attach on free = %d %s, want 409 with %q", code, out, want)
	}
	claimAbsent(t, fx, "tickets.example.com")

	// The browser door: the same refusal, in the browser's words, on the
	// console's own layout, with the upgrade link.
	fx2, c := gatedDomainsFixture(t, true)
	csrf := sessionToken(t, fx2, c)
	status, _, page := postForm(t, c, fx2.u("/apps/kass/domains/attach"), url.Values{"csrf": {csrf}, "host": {"docs.example.com"}})
	if status != http.StatusConflict {
		t.Fatalf("browser attach on free = %d:\n%s", status, page)
	}
	for _, s := range []string{
		"<p>" + html.EscapeString(capMessage("browser.cap.custom_domain")) + "</p>",
		`<a href="/a/` + fx2.sqid + `/billing">` + capMessage("browser.gate.upgrade") + `</a>`,
		"<style>", "<main>", // the shared layout ("top"), not a bare page
	} {
		if !strings.Contains(page, s) {
			t.Errorf("browser refusal lacks %q:\n%s", s, page)
		}
	}
	if strings.Contains(page, capMessage("cli.cap.custom_domain")) {
		t.Errorf("browser refusal shows the CLI's words:\n%s", page)
	}
	claimAbsent(t, fx2, "docs.example.com")
}

// downgradeToFree puts f's account on the example catalog's free plan, as
// billing would after a lapse.
func downgradeToFree(t *testing.T, f *purchaseFixture) {
	t.Helper()
	if _, err := f.st.SetAccountPlan(f.acct.ID, "free", nil, PlanSourceBilling, nil, "lapsed", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
}

// P1.5: the names the doors' own rules still allow keep the Settings form
// on, restricted by pattern, and such a name attaches from the browser: a
// redirect back and a stored claim. On a reserved deployment the account's
// own label is closed and the form is off, unless the account is a
// delegated alias account, whose one-label names stay open.
func TestDomainGateKeepsPlatformAddresses(t *testing.T) {
	fx, c := gatedDomainsFixture(t, true)
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	suffix := fx.sqid + ".oncarlos.test"
	attach := func(host string) {
		t.Helper()
		status, loc, page := postForm(t, c, fx.u("/apps/kass/domains/attach"), url.Values{"csrf": {sessionToken(t, fx, c)}, "host": {host}})
		if status != http.StatusSeeOther || loc != appSettingsURL(fx.sqid, "kass", "domains") {
			t.Fatalf("attach %s = %d -> %q, want a redirect back:\n%s", host, status, loc, page)
		}
		if cl, err := domains.GetClaim(context.Background(), fx.rel, host); err != nil || cl.App != "kass" {
			t.Fatalf("attach %s: no claim for kass (%+v, %v)", host, cl, err)
		}
	}
	patternOf := func(form string) *regexp.Regexp {
		m := regexp.MustCompile(`pattern="([^"]*)"`).FindStringSubmatch(form)
		if m == nil {
			t.Fatalf("no pattern:\n%s", form)
		}
		return regexp.MustCompile("^(?:" + strings.ReplaceAll(html.UnescapeString(m[1]), `\-`, `-`) + ")$")
	}

	_, _, body := get(t, c, fx.u("/apps/kass/settings/domains"))
	form := attachForm(t, body)
	if !enabledSubmit(form) || strings.Contains(form, " disabled") || !strings.Contains(body, "<code>"+suffix+"</code>") {
		t.Fatalf("unreserved: the form is not on for platform names:\n%s", form)
	}
	if re := patternOf(form); !re.MatchString("shop."+suffix) || !re.MatchString("a.b-c."+suffix) || re.MatchString("shop.example.com") {
		t.Errorf("pattern %s accepts the wrong names", re)
	}
	attach("shop." + suffix)

	fx.srv.cfg.ReservePlatformDomains = true
	_, _, body = get(t, c, fx.u("/apps/kass/settings/domains"))
	if form := attachForm(t, body); enabledSubmit(form) || strings.Contains(form, `pattern="`) {
		t.Errorf("reserved apps domain: the form is on:\n%s", form)
	}

	fx.srv.cfg.AppsDomainAliasAccounts = []string{fx.sqid}
	_, _, body = get(t, c, fx.u("/apps/kass/settings/domains"))
	form = attachForm(t, body)
	if re := patternOf(form); !enabledSubmit(form) || !re.MatchString("tickets.oncarlos.test") || re.MatchString("shop.example.com") {
		t.Fatalf("alias account: the form is not on for one-label names:\n%s", form)
	}
	attach("tickets.oncarlos.test")
}

// P2.9: a plan an operator assigned or sponsored has no upgrade to buy:
// the gate, the browser refusal and the CLI say to ask the operator.
func TestDomainGateOperatorPlanAsksTheOperator(t *testing.T) {
	for _, source := range []string{PlanSourceOperator, PlanSourceSponsored} {
		t.Run(source, func(t *testing.T) {
			fx, c := gatedDomainsFixture(t, true)
			acct, _ := fx.st.AccountBySqid(fx.sqid)
			if _, err := fx.st.SetAccountPlan(acct.ID, "free", nil, source, nil, "test", "ops@example.com", planNow); err != nil {
				t.Fatal(err)
			}
			ask := html.EscapeString(capMessage("browser.gate.operator"))
			for _, path := range []string{"/apps/kass/settings/domains", "/domains"} {
				_, _, body := get(t, c, fx.u(path))
				if !strings.Contains(body, ask) || strings.Contains(body, "/billing\">"+capMessage("browser.gate.upgrade")) {
					t.Errorf("%s: no ask-your-operator line, or an upgrade link:\n%s", path, body)
				}
			}
			ref := fx.srv.customDomainRefusal(acct, "docs.example.com")
			if want := capMessage("cli.cap.custom_domain") + ". " + capMessage("cli.cap.operator"); ref == nil || ref.Msg != want {
				t.Errorf("CLI refusal = %+v, want %q", ref, want)
			}
			status, _, page := postForm(t, c, fx.u("/apps/kass/domains/attach"), url.Values{"csrf": {sessionToken(t, fx, c)}, "host": {"docs.example.com"}})
			if status != http.StatusConflict || !strings.Contains(page, ask) || strings.Contains(page, capMessage("browser.gate.upgrade")) {
				t.Errorf("browser refusal = %d:\n%s", status, page)
			}
		})
	}
}

// P2.10, R3.1: after a downgrade, or with a plan that cannot be read,
// pointing a bought domain and moving one in are not offered, and the
// point door refuses before writing the zone.
func TestDowngradedPlanCannotPointOrMove(t *testing.T) {
	for name, lapse := range planLapses {
		t.Run(name, func(t *testing.T) {
			f := newPurchaseFixture(t)
			p := f.boughtUnpointed(t)
			adClaim(t, f.consoleFixture, f.acct, "kass", "elsewhere.org")
			c, csrf := f.ownerBrowser(t)
			page := func(path string) string {
				_, _, body := get(t, c, f.ts.URL+"/a/"+f.acct.Sqid+path)
				return body
			}
			point, move := "#point", domainTransferURL(f.acct, "elsewhere.org")
			if a, b := page("/domains/"+p.Domain), page("/domains"); !strings.Contains(a, "/domains/point") || !strings.Contains(b, move) {
				t.Fatalf("on a paid plan: Point (%v) or Move (%v) is not offered (the fixture does not reach the gate):\n%s\n%s",
					strings.Contains(a, "/domains/point"), strings.Contains(b, move), mainOf(t, a), mainOf(t, b))
			}
			lapse.apply(t, f)
			if body := page("/domains/" + p.Domain); strings.Contains(body, point) || strings.Contains(body, "/domains/point") {
				t.Errorf("Point offered:\n%s", body)
			}
			if body := page("/domains"); strings.Contains(body, move) || strings.Contains(body, "/domains/point") {
				t.Errorf("Move or Point offered:\n%s", body)
			}
			before := len(f.zone.Calls)
			status, _, body := postForm(t, c, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {p.Domain}})
			if status != lapse.point || len(f.zone.Calls) != before {
				t.Fatalf("point = %d with %d zone calls, want %d and none:\n%s", status, len(f.zone.Calls)-before, lapse.point, body)
			}
			f.assertNoClaims(t, p.Domain)
		})
	}
}

// planLapses are the ways an owner's plan stops covering custom domains:
// a downgrade, and an assignment the catalog can no longer price (the
// entitlement unknown), with the status a Point then answers.
var planLapses = map[string]struct {
	apply func(*testing.T, *purchaseFixture)
	point int
}{
	"downgraded": {downgradeToFree, http.StatusConflict},
	"orphaned":   {orphanPlan, http.StatusBadGateway},
}

// orphanPlan gives the account a pack the catalog does not have, so its
// limits cannot be read (plans.ErrUnknownPack).
func orphanPlan(t *testing.T, f *purchaseFixture) {
	t.Helper()
	plan := f.srv.cfg.PlanCatalog.DefaultPlan
	if row, err := f.st.AccountPlan(f.acct.ID); err == nil && row != nil {
		plan = row.Plan
	}
	if _, err := f.st.SetAccountPlan(f.acct.ID, plan, map[string]int{"retired-pack": 1}, PlanSourceBilling, nil, "orphaned", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.EffectiveLimits(f.acct); err == nil {
		t.Fatal("the orphaned assignment still reads")
	}
}

// P2.10, R3.1: a downgraded owner, or one whose plan cannot be read, with
// a bought domain attached is not told to detach it before a move the
// plan may forbid, and is offered no live add, attach or buy control;
// Detach stays.
func TestDowngradedPlanNoMoveHint(t *testing.T) {
	for name, lapse := range planLapses {
		t.Run(name, func(t *testing.T) {
			f := newPurchaseFixture(t)
			p := f.boughtUnpointed(t)
			c, csrf := f.ownerBrowser(t)
			if status, _, body := postForm(t, c, f.appURL("kass", "/domains/point"), url.Values{"csrf": {csrf}, "domain": {p.Domain}}); status != http.StatusSeeOther {
				t.Fatalf("point on a paid plan = %d:\n%s", status, body)
			}
			hint := html.EscapeString(domainsPageCopy.MoveHint)
			page := func(path string) string {
				_, _, body := get(t, c, f.ts.URL+"/a/"+f.acct.Sqid+path)
				return body
			}
			if !strings.Contains(page("/domains/"+p.Domain), hint) {
				t.Fatal("paid plan: no move hint beside Detach (the fixture does not reach the gate)")
			}
			lapse.apply(t, f)
			body := page("/domains/" + p.Domain)
			if strings.Contains(body, hint) {
				t.Errorf("told to detach before a move the plan may forbid:\n%s", body)
			}
			if !strings.Contains(body, "/domains/detach") {
				t.Errorf("Detach is gone:\n%s", body)
			}
			for path, off := range map[string]string{
				"/domains":                    `required disabled aria-describedby="add-gate"`,
				"/apps/kass/settings/domains": `required disabled aria-describedby="attach-gate"`,
			} {
				if body := page(path); !strings.Contains(body, off) || strings.Contains(body, "/domains/buy") {
					t.Errorf("%s: an add or buy control offered:\n%s", path, mainOf(t, body))
				}
			}
			if body := page("/domains"); name == "orphaned" && !strings.Contains(body, html.EscapeString(capMessage("browser.gate.unread"))) {
				t.Errorf("an unreadable plan is not named as the reason:\n%s", mainOf(t, body))
			}
		})
	}
}

// P3.13: the gate's line and its link sit above the add row, not inside it.
func TestDomainGateLineOutsideTheAddRow(t *testing.T) {
	fx, c := gatedDomainsFixture(t, true)
	_, _, body := get(t, c, fx.u("/domains"))
	line := `<p class="small" id="add-gate">` + html.EscapeString(capMessage("browser.gate.custom_domain")) + ` <a href="/a/` + fx.sqid + `/billing">`
	i, j := strings.Index(body, line), strings.Index(body, `<details class="envvar" id="add">`)
	if i < 0 || j < 0 || i > j {
		t.Errorf("gate line missing or inside the add row (%d, %d):\n%s", i, j, body)
	}
}

// P3.14: on a deployment ready to sell domains, the buy links come and go
// with the plan.
func TestDomainBuyLinksFollowThePlan(t *testing.T) {
	f := newPurchaseFixture(t)
	c, _ := f.ownerBrowser(t)
	buy := func() (settings, domainsPage bool) {
		_, _, s := get(t, c, f.appURL("kass", "/settings/domains"))
		_, _, d := get(t, c, f.ts.URL+"/a/"+f.acct.Sqid+"/domains")
		return strings.Contains(s, "/domains/buy?app=kass"), strings.Contains(d, `href="/a/`+f.acct.Sqid+`/domains/buy"`)
	}
	if s, d := buy(); !s || !d {
		t.Fatalf("paid plan, buying ready: buy links settings=%v domains=%v, want both", s, d)
	}
	downgradeToFree(t, f)
	if s, d := buy(); s || d {
		t.Errorf("free plan: buy links settings=%v domains=%v, want neither", s, d)
	}
}

// P3.15: every JSON attach path answers a plan refusal alike: 409, code
// "cap", the upgrade URL, and no claim.
func TestCustomDomainRefusalJSONOnEveryPath(t *testing.T) {
	fx, member := domainOwnerFixture(t, "code-gate-paths")
	shipVersion(t, fx, "titogo", "v1")
	seedChannel(t, fx, "titogo", "canary/live", "v1")
	enableBilling(t, fx.srv)
	fx.srv.cfg.Origin = gateOrigin
	governOps(fx)
	url := gateOrigin + "/a/bab/billing"
	if err := provision.PutManifest(context.Background(), fx.rel, "bab", "titogo", provision.Manifest{Schema: 1, App: "titogo", Domain: "example.com"}); err != nil {
		t.Fatal(err) // instances on, so the catch-all reaches the plan
	}
	for name, tc := range map[string]struct{ body, host string }{
		"alias":     {`{"host":"tickets.example.com","route":"go.tito.io"}`, "tickets.example.com"},
		"attach":    {`{"host":"static.example.com","kind":"static"}`, "static.example.com"},
		"catch-all": {`{"host":"*.parent.example.com"}`, "*.parent.example.com"},
	} {
		code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member, tc.body)
		if code != http.StatusConflict || !strings.Contains(out, `"code":"cap"`) || !strings.Contains(out, url) {
			t.Errorf("%s: %d %s, want 409 with code cap and %s", name, code, out, url)
		}
		claimAbsent(t, fx, tc.host)
	}
}
