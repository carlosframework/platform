package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/carlosframework/platform/internal/certwarm"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

// Check now on a domain's page and its Settings rows (domaincheck.go).

const checkEdge = "192.0.2.10"

// checkFixture is an account with app a holding docs.example.org, no box
// reading yet (so "checking"), on a deployment whose edge is checkEdge,
// with its owner signed in and the fresh lookup answered from answers.
func checkFixture(t *testing.T) (*consoleFixture, *Account, *http.Client, *checkAnswers) {
	t.Helper()
	fx, acct := adFixture(t, consoleFixtureOptions{})
	fx.srv.cfg.EdgeIPs = []string{checkEdge}
	adApp(t, fx, acct, "a")
	adClaim(t, fx, acct, "a", "docs.example.org")
	ans := &checkAnswers{by: map[string]checkAnswer{}}
	fx.srv.cli.checkNow.fresh = ans.lookup
	return fx, acct, adSignIn(t, fx, adOwner(acct)), ans
}

type checkAnswer struct {
	ips []string
	err error
}

type checkAnswers struct {
	mu    sync.Mutex
	by    map[string]checkAnswer
	calls int
	order []string
}

func (a *checkAnswers) set(host string, ips []string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.by[host] = checkAnswer{ips, err}
}

func (a *checkAnswers) lookup(host string) ([]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	a.order = append(a.order, host)
	r, ok := a.by[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return r.ips, r.err
}

func (a *checkAnswers) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func checkAction(acct *Account) string { return "/a/" + acct.Sqid + "/domains/check/example.org" }

func settingsDomainsURL(acct *Account, app string) string {
	return "/a/" + acct.Sqid + "/apps/" + app + "/settings/domains"
}

// resetCheckWindow lets the next press through at once.
func resetCheckWindow(fx *consoleFixture) {
	d := fx.srv.cli.checkNow
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last, d.recent = map[string]time.Time{}, nil
}

// pressWith posts Check now with extra form fields, without following the
// redirect.
func pressWith(t *testing.T, fx *consoleFixture, c *http.Client, acct *Account, form url.Values) (int, string) {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf", sessionToken(t, fx, c))
	status, loc, _ := postForm(t, c, fx.ts.URL+checkAction(acct), form)
	return status, loc
}

// press posts Check now and follows the redirect back to the domain page.
func press(t *testing.T, fx *consoleFixture, c *http.Client, acct *Account) string {
	t.Helper()
	status, loc := pressWith(t, fx, c, acct, nil)
	if status != http.StatusSeeOther || loc != "/a/"+acct.Sqid+"/domains/example.org#check" {
		t.Fatalf("check = %d -> %q, want 303 back to the page", status, loc)
	}
	return domainPage(t, fx, c, acct)
}

func domainPage(t *testing.T, fx *consoleFixture, c *http.Client, acct *Account) string {
	t.Helper()
	_, page := adGet(t, fx, c, acct, "/domains/example.org")
	return mainOf(t, page)
}

func settingsPage(t *testing.T, fx *consoleFixture, c *http.Client, acct *Account, app string) string {
	t.Helper()
	_, body := adGet(t, fx, c, acct, "/apps/"+app+"/settings/domains")
	return mainOf(t, body)
}

// writeReadings is one box's alias readings.
func writeReadings(t *testing.T, fx *consoleFixture, readings map[string]status.AliasReading) {
	t.Helper()
	if err := status.WriteBox(context.Background(), fx.rel, status.Box{
		GeneratedAt: time.Now(), Label: "ada", Region: "eu-west-1",
		Metrics: &status.BoxMetrics{Aliases: readings},
	}); err != nil {
		t.Fatal(err)
	}
}

func liveReading() status.AliasReading {
	now := time.Now()
	return status.AliasReading{Route: "r.a", DNSStatus: "pointing", DNSCheckedAt: now.Unix(), CertExpiresAt: now.Add(60 * 24 * time.Hour).Unix()}
}

func pointingNoCert() status.AliasReading {
	return status.AliasReading{Route: "r.a", DNSStatus: "pointing", DNSCheckedAt: time.Now().Unix()}
}

// putClaim writes c as a claim in the fixture's bucket.
func putCheckClaim(t *testing.T, fx *consoleFixture, c domains.Claim) {
	t.Helper()
	c.Schema = 1
	if c.CreatedAt == "" {
		c.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, etag, _ := fx.rel.Get(ctx, domains.ClaimKey(c.Host))
	if _, err := fx.rel.Put(ctx, domains.ClaimKey(c.Host), b, etag); err != nil {
		t.Fatal(err)
	}
}

func writeWarmRecord(t *testing.T, fx *consoleFixture, rec certwarm.Record) {
	t.Helper()
	ctx := context.Background()
	body, err := rec.Encode(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, etag, _ := fx.rel.Get(ctx, certwarm.Key(rec.Host))
	if _, err := fx.rel.Put(ctx, certwarm.Key(rec.Host), body, etag); err != nil {
		t.Fatal(err)
	}
}

func hesc(s string) string { return html.EscapeString(s) }

func TestDomainCheckButtonOnlyWhileWaiting(t *testing.T) {
	fx, acct, c, _ := checkFixture(t)
	main := domainPage(t, fx, c, acct)
	if !strings.Contains(main, `<form method="post" action="`+checkAction(acct)+`">`) ||
		!strings.Contains(main, domainCheckCopy["button"]) || !strings.Contains(main, `name="csrf"`) {
		t.Fatalf("a waiting domain has no Check now form:\n%s", main)
	}

	// Live: nothing waits, so no button (and, with no answer yet, no section).
	writeReadings(t, fx, map[string]status.AliasReading{"docs.example.org": liveReading()})
	if main := domainPage(t, fx, c, acct); strings.Contains(main, checkAction(acct)) || strings.Contains(main, `id="check"`) {
		t.Fatalf("a live domain offers Check now:\n%s", main)
	}

	// No edge addresses known: nothing to judge against, so no button.
	fx2, acct2, c2, _ := checkFixture(t)
	fx2.srv.cfg.EdgeIPs = nil
	if strings.Contains(domainPage(t, fx2, c2, acct2), checkAction(acct2)) {
		t.Fatal("Check now offered with no edge addresses")
	}
}

func TestDomainCheckShowsFailAndPass(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)

	// No record yet: what is missing, and what to set.
	main := press(t, fx, c, acct)
	for _, want := range []string{`id="check"`, hesc(domainCheckCopy["row.missing"]),
		hesc(strings.Replace(domainCheckCopy["row.missing.detail"], "%s", checkEdge, 1))} {
		if !strings.Contains(main, want) {
			t.Errorf("no record: page lacks %q:\n%s", want, main)
		}
	}
	if strings.Contains(main, `<p class="banner">`) {
		t.Errorf("no record: shown as passing:\n%s", main)
	}

	// The name exists with only a TXT record (the fresh resolver's NODATA):
	// no record yet, as section 4 stamps it.
	resetCheckWindow(fx)
	ans.set("docs.example.org", nil, fmt.Errorf("%s: docs.example.org (from 198.51.100.53:53)", freshNoData))
	if main := press(t, fx, c, acct); !strings.Contains(main, hesc(domainCheckCopy["row.missing"])) {
		t.Errorf("NODATA: not read as no record:\n%s", main)
	}

	// Points elsewhere: the value seen beside the value expected.
	resetCheckWindow(fx)
	ans.set("docs.example.org", []string{"198.51.100.7"}, nil)
	main = press(t, fx, c, acct)
	if want := hesc("Found 198.51.100.7. Expected " + checkEdge + "."); !strings.Contains(main, hesc(domainCheckCopy["row.elsewhere"])) || !strings.Contains(main, want) {
		t.Errorf("elsewhere: page lacks the seen and expected values %q:\n%s", want, main)
	}

	// One edge address beside an old one: both shown, a warning, no pass.
	resetCheckWindow(fx)
	ans.set("docs.example.org", []string{checkEdge, "198.51.100.7"}, nil)
	main = press(t, fx, c, acct)
	if !strings.Contains(main, hesc(domainCheckCopy["row.mixed"])) || !strings.Contains(main, hesc("Found "+checkEdge+", 198.51.100.7.")) ||
		strings.Contains(main, `<p class="banner">`) {
		t.Errorf("mixed answer: no warning, or shown as passing:\n%s", main)
	}

	// Our lookup failed: said as ours, never as the customer's missing record.
	resetCheckWindow(fx)
	ans.set("docs.example.org", nil, errors.New("timeout"))
	main = press(t, fx, c, acct)
	if !strings.Contains(main, hesc(domainCheckCopy["row.unknown.detail"])) || strings.Contains(main, hesc(domainCheckCopy["row.missing"])) {
		t.Errorf("failed lookup: wrong row:\n%s", main)
	}

	// Pointing here: the success line, certificate next.
	resetCheckWindow(fx)
	ans.set("docs.example.org", []string{checkEdge}, nil)
	main = press(t, fx, c, acct)
	if !strings.Contains(main, `<p class="banner">`+hesc(domainCheckCopy["pass.cert_next"])+`</p>`) ||
		!strings.Contains(main, hesc(domainCheckCopy["row.ok"])) {
		t.Errorf("pointing: no success state:\n%s", main)
	}

	// A reload shows the same answer and looks at nothing.
	before := ans.count()
	if main := domainPage(t, fx, c, acct); !strings.Contains(main, hesc(domainCheckCopy["pass.cert_next"])) || ans.count() != before {
		t.Errorf("reload: answer missing or looked again (%d -> %d lookups)", before, ans.count())
	}
}

// A certificate that keeps failing, or is rate-limited, is never a
// success, on either page, and its reason is carried.
func TestDomainCheckFailedCertificateNeverPasses(t *testing.T) {
	for name, rec := range map[string]certwarm.Record{
		"rate limited": {Host: "docs.example.org", Attempts: 1, Class: certwarm.ClassRateLimited, NextAttemptAt: time.Now().Add(12 * time.Hour).Unix()},
		"failing":      {Host: "docs.example.org", Attempts: domainFailedAttempts, Class: certwarm.ClassOther, NextAttemptAt: time.Now().Add(time.Hour).Unix()},
	} {
		t.Run(name, func(t *testing.T) {
			fx, acct, c, ans := checkFixture(t)
			writeReadings(t, fx, map[string]status.AliasReading{"docs.example.org": pointingNoCert()})
			writeWarmRecord(t, fx, rec)
			ans.set("docs.example.org", []string{checkEdge}, nil)
			_, _, detail := domainState(pointingNoCert(), true, &rec, time.Now())
			main := press(t, fx, c, acct)
			resetCheckWindow(fx)
			pressWith(t, fx, c, acct, url.Values{"back": {settingsDomainsURL(acct, "a")}})
			for page, body := range map[string]string{"domain": main, "settings": settingsPage(t, fx, c, acct, "a")} {
				if strings.Contains(body, `<p class="banner">`) || strings.Contains(body, "usually within") || !strings.Contains(body, hesc(detail)) {
					t.Errorf("%s page: success, an ETA, or no reason:\n%s", page, body)
				}
			}
		})
	}
}

// A press looks at the waiting addresses of the page it came from, up to
// the cap, within its budget. What it did not look at is counted as it is,
// "not checked this time", never as changed, and nothing passes.
func TestDomainCheckOverTheCapNeverPasses(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	ans.set("docs.example.org", []string{checkEdge}, nil)
	for i := 1; i <= domainCheckMaxHosts; i++ {
		host := fmt.Sprintf("h%d.example.org", i)
		adClaim(t, fx, acct, "a", host)
		ans.set(host, []string{checkEdge}, nil)
	}
	all := domainCheckMaxHosts + 1
	main := press(t, fx, c, acct)
	if ans.count() != domainCheckMaxHosts || strings.Contains(main, `<p class="banner">`) ||
		!strings.Contains(main, hesc(fmt.Sprintf(domainCheckCopy["partial"], domainCheckMaxHosts, all))) ||
		strings.Contains(main, "added or changed") {
		t.Errorf("over the cap: %d lookups, a pass, a wrong count or a changed line:\n%s", ans.count(), main)
	}

	// The budget: each lookup takes 5 s, so three run before 12 s.
	resetCheckWindow(fx)
	clk := time.Now()
	d := fx.srv.cli.checkNow
	d.now = func() time.Time { return clk }
	d.fresh = func(host string) ([]string, error) {
		clk = clk.Add(5 * time.Second)
		return ans.lookup(host)
	}
	before := ans.count()
	main = press(t, fx, c, acct)
	if ran := ans.count() - before; ran != 3 || !strings.Contains(main, hesc(fmt.Sprintf(domainCheckCopy["partial"], 3, all))) ||
		strings.Contains(main, "added or changed") {
		t.Errorf("out of budget: %d ran, want 3 counted as such:\n%s", ran, main)
	}
}

// A press from one app's Settings looks at that app's waiting addresses
// only, and only that page shows it.
func TestDomainCheckScopedToItsPage(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	adApp(t, fx, acct, "b")
	adClaim(t, fx, acct, "b", "shop.example.org")
	pressWith(t, fx, c, acct, url.Values{"back": {settingsDomainsURL(acct, "b")}})
	if strings.Join(ans.order, ",") != "shop.example.org" {
		t.Fatalf("a press from app b's Settings looked at %v", ans.order)
	}
	if main := domainPage(t, fx, c, acct); strings.Contains(main, "Checked at") {
		t.Errorf("the domain page shows app b's press:\n%s", main)
	}
	if body := settingsPage(t, fx, c, acct, "a"); strings.Contains(body, `id="domains-check"`) {
		t.Errorf("app a's Settings shows app b's press:\n%s", body)
	}
	if body := settingsPage(t, fx, c, acct, "b"); !strings.Contains(body, `id="domains-check"`) || !strings.Contains(body, "Checked at") {
		t.Errorf("app b's Settings lacks its own press:\n%s", body)
	}
}

// An instance catch-all is not looked up; it is listed with why, on both
// pages. A wildcard-enabled name never passes, live or not, and its
// delegation record is in the row itself.
func TestDomainCheckWildcards(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	fx.srv.delegationZone = "acme.oncarlos.test"
	putCheckClaim(t, fx, domains.Claim{Host: "*.example.org", Account: acct.Sqid, App: "a", Instances: true})
	putCheckClaim(t, fx, domains.Claim{Host: "docs.example.org", Account: acct.Sqid, App: "a", Route: "r.a", Wildcard: true})
	ans.set("docs.example.org", []string{checkEdge}, nil)
	record := hesc(fmt.Sprintf(domainCheckCopy["row.delegation.record"], "_acme-challenge.docs.example.org", "_acme-challenge.docs.example.org.acme.oncarlos.test"))
	main := press(t, fx, c, acct)
	resetCheckWindow(fx)
	pressWith(t, fx, c, acct, url.Values{"back": {settingsDomainsURL(acct, "a")}})
	for page, body := range map[string]string{"domain": main, "settings": settingsPage(t, fx, c, acct, "a")} {
		if !strings.Contains(body, hesc(domainCheckCopy["excluded.instances"])) || !strings.Contains(body, record) || strings.Contains(body, `<p class="banner">`) {
			t.Errorf("%s page: catch-all not listed as left out, no delegation record, or a pass:\n%s", page, body)
		}
	}
	for _, h := range ans.order {
		if strings.HasPrefix(h, "*.") {
			t.Errorf("looked up the literal %s", h)
		}
	}
	// Live on an ordinary certificate: still no pass for a wildcard name.
	writeReadings(t, fx, map[string]status.AliasReading{"docs.example.org": liveReading()})
	if main := domainPage(t, fx, c, acct); strings.Contains(main, `<p class="banner">`) || !strings.Contains(main, record) {
		t.Errorf("live wildcard name: a pass, or no delegation record:\n%s", main)
	}
}

// Answers belong to a press, a host and its claim revision, and are worded
// from the current state: a row that went live says so, an address added
// since keeps the pass away, a claim attached again drops its old answer,
// and with no edge addresses nothing is judged.
func TestDomainCheckStaleCopyDisappears(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	ans.set("docs.example.org", []string{checkEdge}, nil)
	if main := press(t, fx, c, acct); !strings.Contains(main, hesc(domainCheckCopy["pass.cert_next"])) || !strings.Contains(main, "<time datetime=") {
		t.Fatalf("no pass, or no time on the row:\n%s", main)
	}

	writeReadings(t, fx, map[string]status.AliasReading{"docs.example.org": liveReading()})
	if main := domainPage(t, fx, c, acct); strings.Contains(main, hesc(domainCheckCopy["pass.cert_next"])) || !strings.Contains(main, hesc(domainCheckCopy["row.live.detail"])) {
		t.Errorf("after going live: stale copy:\n%s", main)
	}

	adClaim(t, fx, acct, "a", "shop.example.org")
	if main := domainPage(t, fx, c, acct); strings.Contains(main, `<p class="banner">`) || !strings.Contains(main, hesc(checkCount("unchecked", 1))) {
		t.Errorf("an address added since the press: a pass, or not said:\n%s", main)
	}

	putCheckClaim(t, fx, domains.Claim{Host: "docs.example.org", Account: acct.Sqid, App: "a", Route: "r.a",
		CreatedAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339)})
	if main := domainPage(t, fx, c, acct); strings.Contains(main, hesc(domainCheckCopy["row.live.detail"])) {
		t.Errorf("a re-attached claim kept its old answer:\n%s", main)
	}

	fx.srv.cfg.EdgeIPs = nil
	main := domainPage(t, fx, c, acct)
	if i := strings.Index(main, `<section id="check"`); i >= 0 {
		main = main[i:]
	}
	if !strings.Contains(main, hesc(domainCheckCopy["unavailable"])) || strings.Contains(main, "chip-health") {
		t.Errorf("no edge addresses: verdicts shown:\n%s", main)
	}
}

// P1.5: an address under the account's platform domain is not a custom
// domain: no button for it, and the door has no card for it.
func TestDomainCheckSkipsPlatformAddresses(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	platform := "shop." + acct.Sqid + ".oncarlos.test"
	adClaim(t, fx, acct, "a", platform)
	settings := settingsPage(t, fx, c, acct, "a")
	if strings.Count(settings, `name="back"`) != 1 || strings.Contains(settings, "/domains/check/oncarlos.test") {
		t.Errorf("Check now offered for a platform address:\n%s", settings)
	}
	status, _, _ := postForm(t, c, fx.ts.URL+"/a/"+acct.Sqid+"/domains/check/oncarlos.test", url.Values{"csrf": {sessionToken(t, fx, c)}})
	if status != http.StatusNotFound || ans.count() != 0 {
		t.Errorf("check of the apps domain = %d with %d lookups, want 404 and none", status, ans.count())
	}
}

func TestDomainCheckRateLimitedPerDomain(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	press(t, fx, c, acct)
	if ans.count() != 1 {
		t.Fatalf("first press made %d lookups, want 1", ans.count())
	}
	if main := domainPage(t, fx, c, acct); !strings.Contains(main, `id="check-again"`) {
		t.Errorf("no retry line beside the button inside the window:\n%s", main)
	}
	status, loc := pressWith(t, fx, c, acct, nil)
	if status != http.StatusSeeOther || !strings.HasSuffix(loc, "#check") || ans.count() != 1 {
		t.Fatalf("second press = %d -> %q with %d lookups, want 303 and no new lookup", status, loc, ans.count())
	}
	_, body := adGet(t, fx, c, acct, "/domains/example.org")
	if !strings.Contains(body, "This domain was checked a moment ago. You can check again in ") {
		t.Errorf("limited press did not say so:\n%s", mainOf(t, body))
	}
}

// The ceiling and the domain's window: the refusal names the longer wait,
// a refused press uses neither, and a press with nothing waiting is
// released without charge.
func TestDomainCheckCeilingAndRetryDelay(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	clk := time.Now()
	d := fx.srv.cli.checkNow
	d.now = func() time.Time { return clk }
	for i := range domainCheckCeiling {
		d.charge(fmt.Sprintf("x/%d.example", i), clk)
	}
	clk = clk.Add(5 * time.Second)
	d.charge(checkDomainKey(acct, "example.org"), clk) // its own window too: 30 s, the ceiling 55 s
	pressWith(t, fx, c, acct, nil)
	_, body := adGet(t, fx, c, acct, "/domains/example.org")
	if want := fmt.Sprintf(domainCheckCopy["busy"], 55); !strings.Contains(body, hesc(want)) || ans.count() != 0 {
		t.Errorf("want the longer wait %q and no lookup (%d):\n%s", want, ans.count(), mainOf(t, body))
	}
	clk = clk.Add(56 * time.Second)
	press(t, fx, c, acct)
	if ans.count() != 1 {
		t.Errorf("after the minute: %d lookups, want 1", ans.count())
	}

	writeReadings(t, fx, map[string]status.AliasReading{"docs.example.org": liveReading()})
	clk = clk.Add(time.Minute)
	pressWith(t, fx, c, acct, nil)
	if w, _ := d.peek(checkDomainKey(acct, "example.org"), clk); ans.count() != 1 || w != 0 {
		t.Errorf("a press with nothing waiting looked (%d) or was charged (wait %s)", ans.count(), w)
	}
}

// A press in flight holds its domain; a slower press never replaces a
// later one's answers; at the bound expired presses go first.
func TestDomainCheckConcurrentPresses(t *testing.T) {
	fx, acct, c, _ := checkFixture(t)
	clk := time.Now()
	d := fx.srv.cli.checkNow
	d.now = func() time.Time { return clk }
	release, started := make(chan struct{}), make(chan struct{})
	d.fresh = func(string) ([]string, error) {
		close(started)
		<-release
		return []string{checkEdge}, nil
	}
	token := sessionToken(t, fx, c)
	done := make(chan struct{})
	go func() {
		defer close(done)
		postForm(t, c, fx.ts.URL+checkAction(acct), url.Values{"csrf": {token}})
	}()
	<-started
	clk = clk.Add(domainCheckEvery + time.Second)
	if w, _ := d.peek(checkDomainKey(acct, "example.org"), clk); w == 0 {
		t.Error("a second press was let through while the first is in flight")
	}
	close(release)
	<-done

	key := checkPageKey(acct, "example.org", "")
	d.save(key, checkPress{started: clk, waiting: 1})
	d.save(key, checkPress{started: clk.Add(-time.Minute), waiting: 2})
	if p, _ := d.press(key, clk); p.waiting != 1 {
		t.Error("an older press replaced a newer one")
	}
	d.presses = map[string]checkPress{}
	for i := range maxRateKeys - 1 {
		d.presses[fmt.Sprint("old", i)] = checkPress{started: clk.Add(-time.Hour)}
	}
	d.presses["current"] = checkPress{started: clk}
	d.save("new", checkPress{started: clk})
	if _, ok := d.press("current", clk); !ok {
		t.Error("the bound evicted a current press before expired ones")
	}
}

// P2.12: the door does not build the domain's card (no catch-all TXT
// lookup), and a press inside the window reads nothing at all.
func TestDomainCheckCostsBeforeTheBudget(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	putCheckClaim(t, fx, domains.Claim{Host: "*.example.org", Account: acct.Sqid, App: "a", Instances: true})
	var mu sync.Mutex
	txt := 0
	fx.srv.lookupTXT = func(context.Context, string) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		txt++
		return nil, &net.DNSError{IsNotFound: true}
	}
	pressWith(t, fx, c, acct, nil)
	pressWith(t, fx, c, acct, nil)
	mu.Lock()
	defer mu.Unlock()
	if txt != 0 || ans.count() != 1 {
		t.Errorf("two presses: %d TXT and %d address lookups, want 0 and 1", txt, ans.count())
	}
}

func TestDomainCheckNeedsCSRF(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	status, _, _ := postForm(t, c, fx.ts.URL+checkAction(acct), url.Values{"csrf": {"nope"}})
	if status != http.StatusForbidden || ans.count() != 0 {
		t.Fatalf("check without csrf = %d with %d lookups, want 403 and none", status, ans.count())
	}
}

// Who may press: any member of the account, nobody else.
func TestDomainCheckMembers(t *testing.T) {
	fx, acct, _, ans := checkFixture(t)
	member := adMember(t, fx, acct)
	if status, loc := pressWith(t, fx, member, acct, nil); status != http.StatusSeeOther || !strings.HasSuffix(loc, "#check") || ans.count() != 1 {
		t.Errorf("member press = %d -> %q with %d lookups, want 303 and a lookup", status, loc, ans.count())
	}
	stranger := adSignIn(t, fx, "stranger@example.com")
	resetCheckWindow(fx)
	if status, _ := pressWith(t, fx, stranger, acct, nil); status == http.StatusSeeOther || ans.count() != 1 {
		t.Errorf("non-member press = %d with %d lookups, want refused and none", status, ans.count())
	}
}

// Two accounts with different hosts under one registrable domain: each
// press looks at its own account's host, under its own window, and
// neither sees the other's answer.
func TestDomainCheckTwoAccountsOneDomain(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	other := planAccount(t, fx, 502)
	adApp(t, fx, other, "z")
	adClaim(t, fx, other, "z", "shop.example.org")
	oc := adSignIn(t, fx, adOwner(other))
	ans.set("docs.example.org", []string{checkEdge}, nil)
	ans.set("shop.example.org", []string{"198.51.100.7"}, nil)

	press(t, fx, c, acct)
	status, _ := pressWith(t, fx, oc, other, nil)
	if status != http.StatusSeeOther || strings.Join(ans.order, ",") != "docs.example.org,shop.example.org" {
		t.Fatalf("presses looked at %v (second = %d), want each account's own host once", ans.order, status)
	}
	mine, theirs := domainPage(t, fx, c, acct), domainPage(t, fx, oc, other)
	if strings.Contains(mine, "shop.example.org") || strings.Contains(theirs, "docs.example.org") {
		t.Errorf("one account's page shows the other's address:\nmine:\n%s\ntheirs:\n%s", mine, theirs)
	}
}

// The door is not registered on a host-claim console.
func TestDomainCheckAbsentOnHostClaimConsole(t *testing.T) {
	const door = "route POST /a/{sqid}/domains/check/{domain}"
	if _, ok := claimFixtures[door]; ok {
		t.Errorf("%s is in the host-claim census", door)
	}
	cx := newClaimCase(t)
	status, _, _ := postForm(t, cx.browser, cx.ts.URL+"/a/bab/domains/check/example.org", url.Values{})
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Errorf("check on a host-claim console = %d, want no such door", status)
	}
}

// The return path: the two pages a press may come from, and nothing else.
func TestDomainCheckReturnPath(t *testing.T) {
	fx, acct, c, _ := checkFixture(t)
	adApp(t, fx, acct, "b") // an app of this account that holds none of the domain
	page := "/a/" + acct.Sqid + "/domains/example.org#check"
	for _, tc := range []struct{ back, want string }{
		{settingsDomainsURL(acct, "a"), settingsDomainsURL(acct, "a") + "#domains-check"},
		{"/a/" + acct.Sqid + "/domains/example.org", page},
		{"", page},
		{"https://evil.example/", page},
		{"//evil.example/a/" + acct.Sqid + "/apps/a/settings/domains", page},
		{"/\\evil.example", page},
		{settingsDomainsURL(acct, "b"), page},
		{"/a/someoneelse/apps/a/settings/domains", page},
		{settingsDomainsURL(acct, "a") + "?x=1", page},
	} {
		resetCheckWindow(fx)
		status, loc := pressWith(t, fx, c, acct, url.Values{"back": {tc.back}})
		if status != http.StatusSeeOther || loc != tc.want {
			t.Errorf("back %q = %d -> %q, want 303 -> %q", tc.back, status, loc, tc.want)
		}
	}
}

// Settings > Domains: the button on a waiting row, posting with this page
// as its way back, and this page's press shown as the domain page shows
// its own, with the catch-all parent left out by the same rule.
func TestDomainCheckOnSettingsRows(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	main := settingsPage(t, fx, c, acct, "a")
	back := `<input type="hidden" name="back" value="` + settingsDomainsURL(acct, "a") + `">`
	if !strings.Contains(main, `action="`+checkAction(acct)+`"`) || !strings.Contains(main, back) {
		t.Fatalf("a waiting row has no Check now form returning here:\n%s", main)
	}
	if strings.Contains(main, `id="domains-check"`) {
		t.Fatalf("a result before any press:\n%s", main)
	}
	pressHere := func() string {
		t.Helper()
		resetCheckWindow(fx)
		status, loc := pressWith(t, fx, c, acct, url.Values{"back": {settingsDomainsURL(acct, "a")}})
		if status != http.StatusSeeOther || loc != settingsDomainsURL(acct, "a")+"#domains-check" {
			t.Fatalf("press from settings = %d -> %q", status, loc)
		}
		return settingsPage(t, fx, c, acct, "a")
	}
	if main := pressHere(); !strings.Contains(main, hesc(domainCheckCopy["row.missing"])) || !strings.Contains(main, "<time datetime=") {
		t.Errorf("failing check: settings lacks the row or its time:\n%s", main)
	}
	ans.set("docs.example.org", []string{checkEdge}, nil)
	if main := pressHere(); !strings.Contains(main, `<p class="banner">`+hesc(domainCheckCopy["pass.cert_next"])) {
		t.Errorf("passing check: settings lacks the success line:\n%s", main)
	}
	putCheckClaim(t, fx, domains.Claim{Host: "*.example.org", Account: acct.Sqid, App: "a", Instances: true})
	if main := pressHere(); !strings.Contains(main, hesc(domainCheckCopy["excluded.instances"])) || strings.Contains(main, `<p class="banner">`) {
		t.Errorf("catch-all sibling: not listed as left out, or a pass:\n%s", main)
	}
	writeReadings(t, fx, map[string]status.AliasReading{"docs.example.org": liveReading()})
	if main := settingsPage(t, fx, c, acct, "a"); strings.Contains(main, `action="`+checkAction(acct)+`"`) {
		t.Errorf("a live row offers Check now:\n%s", main)
	}
}

// checkZone is an authoritative server for example.org, reached through
// FreshResolver's Dial seam, answering from its tables.
type checkZone struct {
	a, aaaa map[string][]string
	exists  map[string]bool // names with records of other types only
	fail    map[string]bool // names the server answers SERVFAIL for
}

const checkNS = "198.51.100.53"

func (z *checkZone) resolver() *domains.FreshResolver {
	return &domains.FreshResolver{
		LookupNS: func(_ context.Context, name string) ([]*net.NS, error) {
			if name == "example.org" {
				return []*net.NS{{Host: "ns1.example.net."}}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		},
		LookupHost: func(_ context.Context, host string) ([]string, error) {
			if strings.TrimSuffix(host, ".") == "ns1.example.net" {
				return []string{checkNS}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go z.serve(server)
			return client, nil
		},
	}
}

func (z *checkZone) serve(conn net.Conn) {
	defer conn.Close()
	buf := make([]byte, 1500)
	n, err := conn.Read(buf)
	if err != nil {
		return
	}
	var q dnsmessage.Message
	if q.Unpack(buf[:n]) != nil || len(q.Questions) != 1 {
		return
	}
	question := q.Questions[0]
	name := strings.ToLower(strings.TrimSuffix(question.Name.String(), "."))
	m := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, Authoritative: true}, Questions: q.Questions}
	zone := dnsmessage.MustNewName("example.org.")
	soa := dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: zone, Class: dnsmessage.ClassINET, TTL: 300},
		Body: &dnsmessage.SOAResource{NS: dnsmessage.MustNewName("ns1.example.net."), MBox: dnsmessage.MustNewName("hostmaster.example.org."),
			Serial: 1, Refresh: 300, Retry: 300, Expire: 3600, MinTTL: 60}}
	rr := func(body dnsmessage.ResourceBody) dnsmessage.Resource {
		return dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: 300}, Body: body}
	}
	known := name == "example.org" || z.exists[name] || z.a[name] != nil || z.aaaa[name] != nil
	switch {
	case z.fail[name]:
		m.RCode = dnsmessage.RCodeServerFailure
	case question.Type == dnsmessage.TypeSOA && name == "example.org":
		m.Answers = append(m.Answers, soa)
	case !known:
		m.RCode = dnsmessage.RCodeNameError
		m.Authorities = append(m.Authorities, soa)
	case question.Type == dnsmessage.TypeA && z.a[name] != nil:
		for _, ip := range z.a[name] {
			m.Answers = append(m.Answers, rr(&dnsmessage.AResource{A: netip.MustParseAddr(ip).As4()}))
		}
	case question.Type == dnsmessage.TypeAAAA && z.aaaa[name] != nil:
		for _, ip := range z.aaaa[name] {
			m.Answers = append(m.Answers, rr(&dnsmessage.AAAAResource{AAAA: netip.MustParseAddr(ip).As16()}))
		}
	default:
		m.Authorities = append(m.Authorities, soa) // NODATA
	}
	if b, err := m.Pack(); err == nil {
		_, _ = conn.Write(b)
	}
}

// P2.11: Check now and the boxes' section 4 (domains.StampHealthHosts),
// over the same answers from the same resolver: the same verdict for every
// case, including a TXT-only name (NODATA, "no record yet" on both) and
// IPv6-only answers. A lookup that fails is the one pinned difference: the
// boxes hold their last stamp (two-strike rule), Check now says "not
// checked"; neither ever calls it the customer's missing record.
func TestCheckNowMatchesStampHealth(t *testing.T) {
	const edge6 = "2001:db8::10"
	edges := []string{checkEdge, edge6}
	edgeSet := map[string]bool{checkEdge: true, edge6: true}
	for name, tc := range map[string]struct {
		zone checkZone
		want string // section 4's stamp; "held" for no stamp
	}{
		"points here":  {checkZone{a: map[string][]string{"docs.example.org": {checkEdge}}}, "pointing"},
		"elsewhere":    {checkZone{a: map[string][]string{"docs.example.org": {"198.51.100.7"}}}, "elsewhere"},
		"mixed":        {checkZone{a: map[string][]string{"docs.example.org": {checkEdge, "198.51.100.7"}}}, "pointing"},
		"no such name": {checkZone{}, ""},
		"TXT only":     {checkZone{exists: map[string]bool{"docs.example.org": true}}, ""},
		"IPv6 here":    {checkZone{aaaa: map[string][]string{"docs.example.org": {edge6}}}, "pointing"},
		"IPv6 other":   {checkZone{aaaa: map[string][]string{"docs.example.org": {"2001:db8::99"}}}, "elsewhere"},
		"servfail":     {checkZone{fail: map[string]bool{"docs.example.org": true}}, "held"},
	} {
		t.Run(name, func(t *testing.T) {
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reg.Close() })
			if err := reg.UpsertAlias(registry.RouteAlias{Alias: "docs.example.org", Host: "r.a.oncarlos.test", Account: "acct", App: "a"}); err != nil {
				t.Fatal(err)
			}
			boxes := tc.zone.resolver()
			cfg := domains.Config{
				AppsDomain: "oncarlos.test", EdgeIPs: func() []string { return edges },
				Resolve: func(h string) ([]string, error) {
					t.Errorf("section 4 asked the cache about %s", h)
					return nil, errors.New("no cache here")
				},
				ResolveFresh: boxes.Resolve, FreshStrike: boxes.Strike,
			}
			if _, _, err := domains.StampHealthHosts(context.Background(), reg, cfg, []string{"docs.example.org"}); err != nil {
				t.Fatal(err)
			}
			rows, err := reg.ListAliases()
			if err != nil || len(rows) != 1 {
				t.Fatalf("aliases %v: %v", rows, err)
			}
			stamp := rows[0].DNSStatus
			if rows[0].DNSCheckedAt == 0 {
				stamp = "held"
			}
			if stamp != tc.want {
				t.Fatalf("section 4 stamped %q, want %q", stamp, tc.want)
			}
			ips, err := tc.zone.resolver().Resolve("docs.example.org")
			got := checkVerdict(ips, err, edgeSet)
			want := tc.want
			if want == "held" {
				want = "unresolved"
			}
			if got != want {
				t.Errorf("Check now = %q (from %v, %v), section 4 = %q", got, ips, err, tc.want)
			}
		})
	}
}

// R3.2: Settings never says "DNS is correct, no action is needed" beside
// a press that found the host partly pointing here; the status stays.
func TestDomainCheckSettingsMixedNoConflict(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	writeReadings(t, fx, map[string]status.AliasReading{"docs.example.org": pointingNoCert()})
	ans.set("docs.example.org", []string{checkEdge, "198.51.100.7"}, nil)
	_, _, correct := domainState(pointingNoCert(), true, nil, time.Now())
	if body := settingsPage(t, fx, c, acct, "a"); !strings.Contains(body, hesc(correct)) {
		t.Fatalf("before a press the row lacks its state sentence (the fixture is wrong):\n%s", body)
	}
	pressWith(t, fx, c, acct, url.Values{"back": {settingsDomainsURL(acct, "a")}})
	body := settingsPage(t, fx, c, acct, "a")
	if !strings.Contains(body, hesc(domainCheckCopy["row.mixed"])) || strings.Contains(body, hesc(correct)) ||
		!strings.Contains(body, ">"+StateIssuingCert+"<") {
		t.Errorf("mixed answer beside \"DNS is correct\", or the status gone:\n%s", body)
	}
}

// R3.3: an issuer rate limit with no box reading yet (the DNS state is
// "checking") still keeps the press from a pass or an ETA, on both pages.
func TestDomainCheckIssuerBackoffWithoutReading(t *testing.T) {
	fx, acct, c, ans := checkFixture(t)
	writeWarmRecord(t, fx, certwarm.Record{Host: "docs.example.org", Attempts: 1, Class: certwarm.ClassRateLimited, NextAttemptAt: time.Now().Add(12 * time.Hour).Unix()})
	ans.set("docs.example.org", []string{checkEdge}, nil)
	main := press(t, fx, c, acct)
	resetCheckWindow(fx)
	pressWith(t, fx, c, acct, url.Values{"back": {settingsDomainsURL(acct, "a")}})
	for page, body := range map[string]string{"domain": main, "settings": settingsPage(t, fx, c, acct, "a")} {
		if strings.Contains(body, `<p class="banner">`) || strings.Contains(body, "usually within") ||
			strings.Contains(body, hesc(domainCheckCopy["row.ok.detail"])) || !strings.Contains(body, hesc(domainCheckCopy["row.backoff.detail"])) {
			t.Errorf("%s page: a pass, an ETA, or no word of the rate limit:\n%s", page, body)
		}
	}
}

// R3.5: a charged press still running counts once against the ceiling, a
// press of the domain not finished is "in progress", and its wait is the
// true one.
func TestDomainCheckRetryCountsOnce(t *testing.T) {
	d := newDomainCheckNow()
	clk := time.Now()
	for i := range domainCheckCeiling - 2 {
		d.charge(fmt.Sprintf("x/%d", i), clk)
	}
	if _, _, ok := d.reserve("run", clk); !ok {
		t.Fatal("reserve under the ceiling refused")
	}
	d.charge("run", clk) // 59 charges, one of them still running
	if w, why, ok := d.reserve("other", clk); !ok {
		t.Errorf("59 charges and a running press counted as 60: wait %s (%s)", w, why)
	}
	d.release("other")
	clk = clk.Add(10 * time.Second)
	if w, why := d.peek("run", clk); why != "progress" || w != domainCheckEvery-10*time.Second {
		t.Errorf("running press: wait %s (%s), want %s in progress", w, why, domainCheckEvery-10*time.Second)
	}
	solo := newDomainCheckNow()
	solo.reserve("solo", clk)
	if w, why := solo.peek("solo", clk); why != "progress" || w != domainCheckEvery {
		t.Errorf("reserved, not charged: wait %s (%s), want %s in progress", w, why, domainCheckEvery)
	}
	if msg := checkCount("progress", 20); !strings.Contains(msg, "in progress") {
		t.Errorf("progress copy: %q", msg)
	}
}
