package console

// Plan 2a Task 8: the Domains nav item, the account's Domains page and a
// domain's own page.

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
)

// adSignIn is a fresh browser signed in as address.
func adSignIn(t *testing.T, fx *consoleFixture, address string) *http.Client {
	t.Helper()
	c := newBrowser(t)
	fx.setUser(address)
	signUp(t, fx, c, "code-"+address)
	return c
}

func adOwner(acct *Account) string { return "owner" + acct.Sqid + "@example.com" }

// adMember adds a member to acct and signs them in.
func adMember(t *testing.T, fx *consoleFixture, acct *Account) *http.Client {
	t.Helper()
	if err := fx.st.AddMember(acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	return adSignIn(t, fx, "member@example.com")
}

func adGet(t *testing.T, fx *consoleFixture, c *http.Client, acct *Account, path string) (int, string) {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+"/a/"+acct.Sqid+path)
	return status, body
}

// adBought registers domain for acct, expiring on expires.
func adBought(t *testing.T, fx *consoleFixture, acct *Account, domain string, expires time.Time) {
	t.Helper()
	if err := fx.st.AddDomainRegistration(DomainRegistration{Domain: domain, AccountID: acct.ID, RegistrarID: "reg-" + domain,
		ZoneID: "zone-" + domain, Expires: expires, Registrant: purchaseContact()}); err != nil {
		t.Fatal(err)
	}
}

// adPurchaseFixture is a console where buying works, with a renew price for
// .com in the account's currency.
func adPurchaseFixture(t *testing.T) *purchaseFixture {
	t.Helper()
	f := newPurchaseFixture(t)
	tld := f.srv.cfg.DomainCatalog.TLDs["com"]
	tld.Renew = map[string]int64{"usd": 1800}
	f.srv.cfg.DomainCatalog.TLDs["com"] = tld
	if b, err := f.st.BillingAccount(f.acct.ID); err != nil || b == nil || b.Currency != "usd" {
		t.Fatalf("billing account %+v %v, want usd", b, err)
	}
	return f
}

// mainOf is the page's <main>, so the header's nav does not count.
func mainOf(t *testing.T, body string) string {
	t.Helper()
	_, after, ok := strings.Cut(body, "<main")
	if !ok {
		t.Fatalf("no <main> in:\n%s", body)
	}
	m, _, _ := strings.Cut(after, "</main>")
	return m
}

// adSection is the <section> whose aria-label is label.
func adSection(t *testing.T, body, label string) string {
	t.Helper()
	_, after, ok := strings.Cut(body, `aria-label="`+label+`"`)
	if !ok {
		t.Fatalf("no section %q in:\n%s", label, body)
	}
	s, _, _ := strings.Cut(after, "</section>")
	return s
}

func TestDomainsNavBetweenAppsAndFleet(t *testing.T) {
	p := page{Account: &Account{Sqid: "x", Name: "x"}, Nav: "/a/x", ActiveNav: "domains"}
	var keys []string
	for _, l := range p.AccountLinks() {
		keys = append(keys, l.Key)
		if l.Key == "domains" && (l.Label != "Domains" || l.Href != "/a/x/domains" || !l.Current) {
			t.Errorf("domains link = %+v", l)
		}
	}
	if got := strings.Join(keys, ","); got != "apps,domains,fleet,team,settings" {
		t.Fatalf("account links = %s", got)
	}

	fx, acct := adFixture(t, consoleFixtureOptions{})
	c := adSignIn(t, fx, adOwner(acct))
	status, body := adGet(t, fx, c, acct, "/domains")
	if status != http.StatusOK {
		t.Fatalf("GET /domains = %d:\n%s", status, body)
	}
	// The header's links use the account's preferred segment (its name here).
	nav := regexp.MustCompile(`<a href="/a/([^/"]+)/">Apps</a>\s*<a href="/a/([^/"]+)/domains" aria-current="page">Domains</a>\s*<a href="/a/([^/"]+)/fleet">Fleet</a>`)
	if !nav.MatchString(body) {
		t.Errorf("the header nav lacks Domains, current, between Apps and Fleet:\n%s", body)
	}
}

func TestDomainsOverviewCards(t *testing.T) {
	f := adPurchaseFixture(t)
	fx, acct := f.consoleFixture, f.acct
	adApp(t, fx, acct, "docs")
	adBought(t, fx, acct, "bought.com", time.Date(2027, 11, 4, 0, 0, 0, 0, time.UTC))
	adClaim(t, fx, acct, "kass", "www.example.org")
	adClaim(t, fx, acct, "docs", "docs.example.org")
	if err := fx.st.TrashAppRowContext(context.Background(), acct.ID, "docs", time.Now()); err != nil {
		t.Fatal(err)
	}
	buying := f.start(t) // shop.com for kass, awaiting payment
	c := adSignIn(t, fx, adOwner(acct))
	status, body := adGet(t, fx, c, acct, "/domains")
	if status != http.StatusOK {
		t.Fatalf("GET /domains = %d:\n%s", status, body)
	}
	main := mainOf(t, body)
	base := "/a/" + acct.Sqid

	// A purchase in flight is its own card, linking to the purchase card.
	inflight := adSection(t, main, "shop.com")
	for _, want := range []string{
		`<span class="chip chip-canary">` + domainsPageCopy.Buying + `</span>`,
		`href="` + domainPurchaseURL(acct.Sqid, buying.ID) + `"`,
	} {
		if !strings.Contains(inflight, want) {
			t.Errorf("in-flight card lacks %q:\n%s", want, inflight)
		}
	}

	bought := adSection(t, main, "bought.com")
	for _, want := range []string{
		`href="` + base + `/domains/bought.com"`,
		`<span class="chip chip-canary">Bought here</span>`,
		`Expires <time datetime="2027-11-04">4 Nov 2027</time>`,
		domainsPageCopy.NextYearLine + " $18",
		domainsPageCopy.NotPointed,
	} {
		if !strings.Contains(bought, want) {
			t.Errorf("bought card lacks %q:\n%s", want, bought)
		}
	}
	// An unpointed bought domain offers the owner its page's picker.
	if !strings.Contains(bought, `href="`+base+`/domains/bought.com#point"`) {
		t.Errorf("bought card has no Point at an app:\n%s", bought)
	}

	elsewhere := adSection(t, main, "example.org")
	for _, want := range []string{
		`<span class="chip chip-env">Registered elsewhere</span>`,
		`<code class="envvar-name">docs.example.org</code>`,
		`<a href="` + base + `/trash">docs</a> <span class="chip chip-env">In Trash</span>`,
		`<code class="envvar-name">www.example.org</code>`,
		`<a href="` + base + `/apps/kass">kass</a> <span class="chip chip-env">Checking</span>`,
	} {
		if !strings.Contains(elsewhere, want) {
			t.Errorf("elsewhere card lacks %q:\n%s", want, elsewhere)
		}
	}
	if strings.Contains(elsewhere, "Expires") || strings.Contains(elsewhere, domainsPageCopy.NextYearLine) {
		t.Errorf("an elsewhere card shows an expiry or price:\n%s", elsewhere)
	}
	if strings.Index(elsewhere, "www.example.org") > strings.Index(elsewhere, "docs.example.org") {
		t.Errorf("rows out of order, want www before docs:\n%s", elsewhere)
	}
	// The page opens with its state: live addresses (Trash not counted) and
	// the next expiry.
	for _, want := range []string{
		`<p class="tile-value">0 of 1</p>`,
		`<time datetime="2027-11-04">4 Nov 2027</time></p>`,
		`href="` + base + `/domains/buy"`,
		domainsPageCopy.AddOwn,
		`formaction="` + base + `/apps/kass/domains/attach"`,
		"<h2>3 domains</h2>",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
	// A trashed app is not offered as an attach target.
	if strings.Contains(main, `formaction="`+base+`/apps/docs/domains/attach"`) {
		t.Error("the add form offers an app in Trash")
	}
	for _, banned := range []string{"renew", "Renew", "auto-renew", "Transfer", "Change owner", "Add address", "—", "–"} {
		if strings.Contains(main, banned) {
			t.Errorf("overview says %q", banned)
		}
	}
}

func TestDomainsOverviewWithoutBuyConfigured(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	adApp(t, fx, acct, "a")
	adClaim(t, fx, acct, "a", "shop.example")
	if fx.srv.domainBuyReady() {
		t.Fatal("buying is configured")
	}
	c := adSignIn(t, fx, adOwner(acct))
	status, body := adGet(t, fx, c, acct, "/domains")
	if status != http.StatusOK {
		t.Fatalf("GET /domains = %d:\n%s", status, body)
	}
	main := mainOf(t, body)
	if !strings.Contains(adSection(t, main, "shop.example"), domainsPageCopy.Elsewhere) {
		t.Errorf("no elsewhere card:\n%s", main)
	}
	if strings.Contains(main, "/domains/buy") || strings.Contains(main, domainsPageCopy.Buy) {
		t.Errorf("Buy offered with buying unconfigured:\n%s", main)
	}
	// Adding a domain you own needs nothing configured.
	if !strings.Contains(main, domainsPageCopy.AddOwn) {
		t.Errorf("no Add a domain you own:\n%s", main)
	}

	// The empty state still has a way in.
	empty := planAccount(t, fx, 503)
	adApp(t, fx, empty, "a")
	c = adSignIn(t, fx, adOwner(empty))
	status, body = adGet(t, fx, c, empty, "/domains")
	if status != http.StatusOK || !strings.Contains(body, domainsPageCopy.EmptyTitle) || !strings.Contains(body, domainsPageCopy.AddOwn) {
		t.Fatalf("empty state %d:\n%s", status, mainOf(t, body))
	}
}

func TestDomainsOverviewMemberSeesNoBuyOrContacts(t *testing.T) {
	f := adPurchaseFixture(t)
	fx, acct := f.consoleFixture, f.acct
	if err := f.addContact(purchaseContact()); err != nil {
		t.Fatal(err)
	}
	other := purchaseContact()
	other.FirstName, other.Email = "Sam", "sam@example.test"
	if err := f.addContact(other); err != nil {
		t.Fatal(err)
	}
	adBought(t, fx, acct, "bought.com", time.Now().AddDate(1, 0, 0))

	owner := adSignIn(t, fx, adOwner(acct))
	_, body := adGet(t, fx, owner, acct, "/domains")
	main := mainOf(t, body)
	for _, want := range []string{domainsPageCopy.Contacts, "Jane Buyer", "Sam Buyer", "buyer@example.test · IE", domainsPageCopy.Buy} {
		if !strings.Contains(main, want) {
			t.Errorf("owner's overview lacks %q", want)
		}
	}
	if n := strings.Count(main, domainsPageCopy.ContactsNote); n != 1 {
		t.Errorf("the R12 note appears %d times, want once", n)
	}
	if strings.Contains(main, "Only owners") {
		t.Error("the page narrates who sees contacts")
	}

	member := adMember(t, fx, acct)
	status, body := adGet(t, fx, member, acct, "/domains")
	if status != http.StatusOK {
		t.Fatalf("member GET /domains = %d", status)
	}
	main = mainOf(t, body)
	if !strings.Contains(main, `aria-label="bought.com"`) {
		t.Errorf("member does not see the domain:\n%s", main)
	}
	for _, banned := range []string{domainsPageCopy.Contacts, "Jane Buyer", "buyer@example.test", "/domains/buy", domainsPageCopy.Buy,
		domainsPageCopy.AddOwn, "/domains/attach", "#point"} {
		if strings.Contains(main, banned) {
			t.Errorf("member's overview shows %q", banned)
		}
	}
}

func TestDomainPageBoughtCardsInOrder(t *testing.T) {
	f := adPurchaseFixture(t)
	fx, acct := f.consoleFixture, f.acct
	base := "/a/" + acct.Sqid
	adBought(t, fx, acct, "bought.com", time.Now().AddDate(0, 0, 70))
	adClaim(t, fx, acct, "kass", "bought.com")
	adClaim(t, fx, acct, "kass", "www.bought.com")
	adBought(t, fx, acct, "spare.com", time.Now().AddDate(1, 0, 0))

	owner := adSignIn(t, fx, adOwner(acct))
	status, body := adGet(t, fx, owner, acct, "/domains/bought.com")
	if status != http.StatusOK {
		t.Fatalf("GET bought.com = %d:\n%s", status, body)
	}
	main := mainOf(t, body)
	order := []string{
		"<h1>bought.com</h1>",
		domainsPageCopy.BoughtHere,
		"<h2>" + domainsPageCopy.TileExpires + "</h2>",
		"in 10 weeks",
		"<h2>" + domainsPageCopy.TilePrice + "</h2>",
		"$18",
		"<h2>" + domainsPageCopy.Addresses + "</h2>",
		`<code class="envvar-name">bought.com</code>`,
		`<code class="envvar-name">www.bought.com</code>`,
		domainsPageCopy.MoveHint,
		"<h2>" + domainsPageCopy.RegisteredTo + "</h2>",
		"<dd>Jane Buyer</dd>",
		"<dd>buyer@example.test</dd>",
		"<dd>Ireland</dd>",
		"<h2>" + domainsPageCopy.DNS + "</h2>",
		domainsPageCopy.DNSManaged,
	}
	at := 0
	for _, want := range order {
		i := strings.Index(main[at:], want)
		if i < 0 {
			t.Fatalf("after offset %d the page lacks %q:\n%s", at, want, main)
		}
		at += i + len(want)
	}
	for _, want := range []string{
		`action="` + base + `/apps/kass/domains/detach"`,
		`<input type="hidden" name="host" value="www.bought.com">`,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("owner's page lacks %q", want)
		}
	}
	// Addresses already there: no picker. Nothing Plan 3 or 4.
	// No card change beside next year's price until renewals exist.
	for _, banned := range []string{"/domains/point", "/billing", "Change card", "renew", "Renew", "Transfer", "Change owner", "Add address", "—", "–", "Street", "871234567"} {
		if strings.Contains(main, banned) {
			t.Errorf("bought page says %q", banned)
		}
	}

	// The unpointed one: the owner's picker posts to each app's point door.
	_, body = adGet(t, fx, owner, acct, "/domains/spare.com")
	main = mainOf(t, body)
	for _, want := range []string{
		`id="point"`,
		`<input type="hidden" name="domain" value="spare.com">`,
		`formaction="` + base + `/apps/kass/domains/point"`,
		domainsPageCopy.NotPointed,
	} {
		if !strings.Contains(main, want) {
			t.Errorf("unpointed page lacks %q:\n%s", want, main)
		}
	}

	// A member sees the page, without the owner's forms.
	member := adMember(t, fx, acct)
	for _, d := range []string{"bought.com", "spare.com"} {
		status, body := adGet(t, fx, member, acct, "/domains/"+d)
		if status != http.StatusOK {
			t.Fatalf("member GET %s = %d", d, status)
		}
		main := mainOf(t, body)
		for _, banned := range []string{"/domains/detach", "/domains/point", "/billing", domainsPageCopy.MoveHint} {
			if strings.Contains(main, banned) {
				t.Errorf("member's %s page shows %q", d, banned)
			}
		}
		if !strings.Contains(main, domainsPageCopy.RegisteredTo) {
			t.Errorf("member's %s page lacks Registered to", d)
		}
	}
}

func TestDomainPageElsewhereShowsRecordsToSet(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	fx.srv.cfg.EdgeIPs = []string{"192.0.2.10"}
	adApp(t, fx, acct, "a")
	adClaim(t, fx, acct, "a", "docs.example.org")
	c := adSignIn(t, fx, adOwner(acct))

	status, body := adGet(t, fx, c, acct, "/domains/example.org")
	if status != http.StatusOK {
		t.Fatalf("GET example.org = %d:\n%s", status, body)
	}
	main := mainOf(t, body)
	records := func(main string) string {
		_, after, ok := strings.Cut(main, "<h2>"+domainsPageCopy.RecordsToSet+"</h2>")
		if !ok {
			t.Fatalf("no records to set:\n%s", main)
		}
		return after
	}
	table := records(main)
	if !regexp.MustCompile(`<td><code>docs.example.org</code></td>\s*<td>A</td>\s*<td><code>192.0.2.10</code></td>`).MatchString(table) {
		t.Errorf("records table lacks docs.example.org A 192.0.2.10:\n%s", table)
	}
	for _, banned := range []string{domainsPageCopy.RegisteredTo, domainsPageCopy.TileExpires, domainsPageCopy.DNSManaged, "CNAME"} {
		if strings.Contains(main, banned) {
			t.Errorf("elsewhere page shows %q", banned)
		}
	}
	if !strings.Contains(main, domainsPageCopy.Elsewhere) || !strings.Contains(main, `action="/a/`+acct.Sqid+`/apps/a/domains/detach"`) {
		t.Errorf("elsewhere page lacks its chip or Detach:\n%s", main)
	}

	// The records are domainGuidance's, as data: a steering deployment
	// offers a subdomain the CNAME, with the A records as the alternative.
	fx.srv.steeringHost = "edge.oncarlos.test"
	_, body = adGet(t, fx, c, acct, "/domains/example.org")
	table = records(mainOf(t, body))
	if !regexp.MustCompile(`<td><code>docs.example.org</code></td>\s*<td>CNAME</td>\s*<td><code>edge.oncarlos.test</code></td>`).MatchString(table) {
		t.Errorf("steering table lacks the CNAME:\n%s", table)
	}
	if !regexp.MustCompile(domainsPageCopy.Or + `</span> <code>docs.example.org</code></td>\s*<td>A</td>`).MatchString(table) {
		t.Errorf("steering table lacks the A alternative marked or:\n%s", table)
	}
}

func TestDomainPageOtherAccount404(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	other := planAccount(t, fx, 502)
	adApp(t, fx, acct, "a")
	adApp(t, fx, other, "a")
	adClaim(t, fx, acct, "a", "www.mine.example")
	adClaim(t, fx, other, "a", "www.theirs.example")
	adBought(t, fx, other, "bought-theirs.com", time.Now().AddDate(1, 0, 0))
	c := adSignIn(t, fx, adOwner(acct))

	if status, _ := adGet(t, fx, c, acct, "/domains/mine.example"); status != http.StatusOK {
		t.Fatalf("own domain = %d", status)
	}
	_, unknown := adGet(t, fx, c, acct, "/domains/nobody.example")
	for _, seg := range []string{"theirs.example", "bought-theirs.com", "nobody.example", "www.mine.example", "example", "co.uk", "%20"} {
		status, body := adGet(t, fx, c, acct, "/domains/"+seg)
		if status != http.StatusNotFound {
			t.Errorf("GET /domains/%s = %d, want 404", seg, status)
		}
		if body != unknown {
			t.Errorf("GET /domains/%s differs from an unknown domain's 404", seg)
		}
	}
	// The segment is normalised before the registrable-domain check.
	if status, _ := adGet(t, fx, c, acct, "/domains/MINE.example."); status != http.StatusOK {
		t.Errorf("GET /domains/MINE.example. = %d, want the page", status)
	}
	// A non-member's request is the account gate's 404.
	assertNonMember404(t, fx, "/domains/mine.example")
}

func TestAppSettingsLinksToAccountDomains(t *testing.T) {
	f := adPurchaseFixture(t)
	c := adSignIn(t, f.consoleFixture, adOwner(f.acct))
	base := "/a/" + f.acct.Sqid
	status, body := adGet(t, f.consoleFixture, c, f.acct, "/apps/kass/settings/domains")
	if status != http.StatusOK {
		t.Fatalf("settings = %d", status)
	}
	for _, want := range []string{
		`<a href="` + base + `/domains">` + domainsPageCopy.AllDomains + `</a>`,
		`href="` + base + `/domains/buy?app=kass"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("app settings lacks %q", want)
		}
	}
	if strings.Contains(body, base+"/apps/kass/domains/buy") {
		t.Error("app settings still links the app's own buy form")
	}
}

// The chip for every state the attach can be in, and for a failed read.
func TestDomainStateChipNeverBlank(t *testing.T) {
	for _, st := range append(domainStatesForChips(), "", "something-new") {
		label, class := domainStateChip(domainAddress{State: st})
		if label == "" || class == "" {
			t.Errorf("state %q: chip %q %q", st, label, class)
		}
	}
	if l, c := domainStateChip(domainAddress{}); l != "Checking" || c != "chip-env" {
		t.Errorf("empty state chip = %q %q, want the neutral checking chip", l, c)
	}
	if l, c := domainStateChip(domainAddress{State: StateLive, AppInTrash: true}); l != domainsPageCopy.InTrash || c != "chip-env" {
		t.Errorf("trash chip = %q %q", l, c)
	}
}

// domainStatesForChips is every state the attach reports.
func domainStatesForChips() []string {
	return []string{StatePendingDNS, StateMisdirected, StateIssuingCert, StateLive, StateChecking, StateFailed, StateUnknown, StateUnverified, StateRegional}
}

// Registrant details are personal data, owners only like saved contacts
// (spec §11.5): a member's Registered to card has the name alone.
func TestDomainPageMemberSeesRegistrantNameOnly(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	adBought(t, fx, acct, "bought.com", time.Now().AddDate(1, 0, 0))
	rc := purchaseContact()
	personal := []string{rc.Email, "Ireland", rc.Street, rc.City, rc.PostalCode, rc.Phone,
		"<dt>" + domainsPageCopy.Email + "</dt>", "<dt>" + domainsPageCopy.Country + "</dt>"}

	member := adMember(t, fx, acct)
	status, body := adGet(t, fx, member, acct, "/domains/bought.com")
	if status != http.StatusOK {
		t.Fatalf("member GET = %d", status)
	}
	main := mainOf(t, body)
	for _, want := range []string{"<h2>" + domainsPageCopy.RegisteredTo + "</h2>", "<dt>" + domainsPageCopy.Name + "</dt><dd>Jane Buyer</dd>"} {
		if !strings.Contains(main, want) {
			t.Errorf("member's page lacks %q:\n%s", want, main)
		}
	}
	for _, banned := range personal {
		if strings.Contains(main, banned) {
			t.Errorf("member's page shows %q", banned)
		}
	}

	owner := adSignIn(t, fx, adOwner(acct))
	_, body = adGet(t, fx, owner, acct, "/domains/bought.com")
	main = mainOf(t, body)
	for _, want := range []string{"<dd>Jane Buyer</dd>", "<dd>" + rc.Email + "</dd>", "<dd>Ireland</dd>"} {
		if !strings.Contains(main, want) {
			t.Errorf("owner's page lacks %q", want)
		}
	}
}

// adPutClaim stores c (Account and App already set) as written.
func adPutClaim(t *testing.T, fx *consoleFixture, c domains.Claim) {
	t.Helper()
	c.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), domains.ClaimKey(c.Host), b, ""); err != nil {
		t.Fatal(err)
	}
}

// adRecordsTable is the domain page's records-to-set table, one
// "name type value" line per row.
func adRecordsTable(t *testing.T, fx *consoleFixture, c *http.Client, acct *Account, domain string) []string {
	t.Helper()
	status, body := adGet(t, fx, c, acct, "/domains/"+domain)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d", domain, status)
	}
	_, after, ok := strings.Cut(mainOf(t, body), "<h2>"+domainsPageCopy.RecordsToSet+"</h2>")
	if !ok {
		t.Fatalf("no records to set:\n%s", mainOf(t, body))
	}
	table, _, _ := strings.Cut(after, "</table>")
	row := regexp.MustCompile(`<td>(?:<span class="small">` + domainsPageCopy.Or + `</span> )?<code>([^<]*)</code></td>\s*<td>([^<]*)</td>\s*<td><code>([^<]*)</code></td>`)
	var out []string
	for _, m := range row.FindAllStringSubmatch(table, -1) {
		out = append(out, m[1]+" "+m[2]+" "+m[3])
	}
	return out
}

// adCLIRecords is what the CLI's domains list tells the member to create
// for c, unread (no box has reported on it).
func adCLIRecords(t *testing.T, fx *consoleFixture, c domains.Claim) []string {
	t.Helper()
	ctx := context.Background()
	item := fx.srv.domainItem(ctx, c, nil, nil, fx.srv.dnsTargets(ctx), time.Now(), false)
	var out []string
	for _, r := range item.Records {
		out = append(out, r.Name+" "+r.Type+" "+r.Value)
	}
	return out
}

// A wildcard claim's certificate needs the _acme-challenge delegation, so
// the page lists it with the pointing records, as the CLI list does.
func TestDomainPageWildcardListsAcmeDelegation(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	fx.srv.cfg.EdgeIPs = []string{"192.0.2.10"}
	fx.srv.delegationZone = "acme.oncarlos.test"
	adApp(t, fx, acct, "a")
	claim := domains.Claim{Schema: 1, Host: "docs.example.org", Account: acct.Sqid, App: "a", Route: "r.a", Wildcard: true}
	adPutClaim(t, fx, claim)
	c := adSignIn(t, fx, adOwner(acct))

	got := adRecordsTable(t, fx, c, acct, "example.org")
	want := []string{
		"docs.example.org A 192.0.2.10",
		"_acme-challenge.docs.example.org CNAME _acme-challenge.docs.example.org.acme.oncarlos.test",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("records = %q, want %q", got, want)
	}
	if cli := adCLIRecords(t, fx, claim); !slices.Equal(got, cli) {
		t.Errorf("page records %q differ from the CLI list's %q", got, cli)
	}
}

// A regional claim points per region (the placements read), so the page
// lists only its delegation, and a pending one its proof, never the
// single-edge records, as the CLI list does. A stored regional claim is
// never pending (ValidPlacements refuses one, and SetClaimPlacements clears
// the flag), so the page is driven with a stored wildcard regional claim
// and the pending case through the page's own record builder.
func TestDomainPageRegionalPendingListsDelegationOnly(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	fx.srv.cfg.EdgeIPs = []string{"192.0.2.10"}
	fx.srv.delegationZone = "acme.oncarlos.test"
	adApp(t, fx, acct, "a")
	ctx := context.Background()
	if _, err := domains.SetClaimPlacements(ctx, fx.rel, domains.Claim{Host: "shop.example.org", Account: acct.Sqid, App: "a",
		Route: "a-ie.oncarlos.test", Wildcard: true, CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Placements: []domains.Placement{{Region: "", Host: "a-ie.oncarlos.test"}}}, nil, ""); err != nil {
		t.Fatal(err)
	}
	stored, err := domains.GetClaim(ctx, fx.rel, "shop.example.org")
	if err != nil || !stored.Regional() || !stored.Wildcard {
		t.Fatalf("stored claim %+v %v", stored, err)
	}
	c := adSignIn(t, fx, adOwner(acct))
	delegation := "_acme-challenge.shop.example.org CNAME _acme-challenge.shop.example.org.acme.oncarlos.test"

	got := adRecordsTable(t, fx, c, acct, "example.org")
	if want := []string{delegation}; !slices.Equal(got, want) {
		t.Fatalf("records = %q, want %q", got, want)
	}
	if cli := adCLIRecords(t, fx, *stored); !slices.Equal(got, cli) {
		t.Errorf("page records %q differ from the CLI list's %q", got, cli)
	}

	// Pending: the delegation and the proof, still no pointing record.
	pending := *stored
	pending.Pending = true
	rows, _ := fx.srv.domainRecordsToSet(ctx, []domainAddress{{Host: pending.Host, App: "a", State: StateUnverified,
		Wildcard: true, Regional: true, claim: pending}})
	proof := fx.srv.domainChallenge(pending.Host, acct.Sqid)
	var built []string
	for _, r := range rows {
		built = append(built, r.Name+" "+r.Type+" "+r.Value)
	}
	if want := []string{delegation, proof.Name + " TXT " + proof.Value}; !slices.Equal(built, want) {
		t.Fatalf("pending regional records = %q, want %q", built, want)
	}
	if cli := adCLIRecords(t, fx, pending); !slices.Equal(built, cli) {
		t.Errorf("pending records %q differ from the CLI list's %q", built, cli)
	}
}

// A pending claim on a deployment with no edge addresses known has only its
// proof record to list; the pointing advice is then the sentence, which the
// page keeps. With pointing records listed, the sentence is left out.
func TestDomainPagePendingWithoutEdgeIPsKeepsGuidance(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	fx.srv.cfg.EdgeIPs = nil
	adApp(t, fx, acct, "a")
	claim := domains.Claim{Schema: 1, Host: "docs.example.org", Account: acct.Sqid, App: "a", Route: "r.a", Pending: true}
	adPutClaim(t, fx, claim)
	c := adSignIn(t, fx, adOwner(acct))
	ctx := context.Background()
	targets := fx.srv.dnsTargets(ctx)
	if len(targets.EdgeIPs) != 0 {
		t.Fatalf("edge IPs %v, want none", targets.EdgeIPs)
	}
	proof := fx.srv.domainChallenge(claim.Host, acct.Sqid)

	if got, want := adRecordsTable(t, fx, c, acct, "example.org"), []string{proof.Name + " TXT " + proof.Value}; !slices.Equal(got, want) {
		t.Fatalf("records = %q, want %q", got, want)
	}
	sentence := `<p class="small">` + html.EscapeString(domainGuidance(claim.Host, targets)) + `</p>`
	_, body := adGet(t, fx, c, acct, "/domains/example.org")
	if main := mainOf(t, body); !strings.Contains(main, sentence) {
		t.Errorf("the pointing sentence is missing beside the proof:\n%s", main)
	}

	// Edge addresses known: the A record is listed and the sentence is not.
	fx.srv.cfg.EdgeIPs = []string{"192.0.2.10"}
	targets = fx.srv.dnsTargets(ctx)
	_, body = adGet(t, fx, c, acct, "/domains/example.org")
	main := mainOf(t, body)
	if !strings.Contains(main, "<td><code>192.0.2.10</code></td>") {
		t.Errorf("no A record with edge IPs known:\n%s", main)
	}
	if strings.Contains(main, html.EscapeString(domainGuidance(claim.Host, targets))) {
		t.Errorf("the sentence is shown beside its own records:\n%s", main)
	}
}

// TestDomainExpiresTileDays: the expiry tile counts down in plain words,
// one day and the day itself included (never "in 1 days" or "in 0 days").
func TestDomainExpiresTileDays(t *testing.T) {
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		days   int
		detail string
		warn   bool
	}{
		{-3, domainsPageCopy.TileExpired, true},
		{0, domainsPageCopy.InDaysToday, false},
		{1, domainsPageCopy.InDayOne, false},
		{5, "in 5 days", false},
		{13, "in 13 days", false},
		{14, "in 2 weeks", false},
		{70, "in 10 weeks", false},
	} {
		c := domainCardView{expires: now.AddDate(0, 0, tc.days)}
		got := domainExpiresTile(c, now)
		if got.Detail != tc.detail || got.Warn != tc.warn {
			t.Errorf("%d days: detail %q warn %v, want %q %v", tc.days, got.Detail, got.Warn, tc.detail, tc.warn)
		}
	}
	if domainsPageCopy.InDayOne != "in 1 day" || domainsPageCopy.InDaysToday != "today" {
		t.Fatalf("one-day words %q / %q", domainsPageCopy.InDayOne, domainsPageCopy.InDaysToday)
	}
}

// TestDomainPageOffersPointRetryWhenPartialOrPending: a bought domain whose
// apex or www is still pending, or with only one of them attached, offers
// its owner a retry of Point at the app holding the existing address (the
// point door finishes a partial or pending attach). Not where pointing is
// complete, not for an app in Trash, never for a member.
func TestDomainPageOffersPointRetryWhenPartialOrPending(t *testing.T) {
	f := adPurchaseFixture(t)
	fx, acct := f.consoleFixture, f.acct
	base := "/a/" + acct.Sqid
	if _, err := fx.st.CreateAppIn(acct.ID, "web", "buyer@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(acct.ID, "old", "buyer@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.TrashAppRow(acct.ID, "old", time.Now()); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().AddDate(1, 0, 0)
	// partial.com: only the apex attached to kass.
	adBought(t, fx, acct, "partial.com", expires)
	adClaim(t, fx, acct, "kass", "partial.com")
	// pending.com: both on kass, www waiting for its proof.
	adBought(t, fx, acct, "pending.com", expires)
	adClaim(t, fx, acct, "kass", "pending.com")
	adPutClaim(t, fx, domains.Claim{Schema: 1, Host: "www.pending.com", Account: acct.Sqid, App: "kass", Route: "r.kass", Pending: true})
	// done.com: both on kass, nothing pending.
	adBought(t, fx, acct, "done.com", expires)
	adClaim(t, fx, acct, "kass", "done.com")
	adClaim(t, fx, acct, "kass", "www.done.com")
	// trashed.com: the apex only, on an app in Trash.
	adBought(t, fx, acct, "trashed.com", expires)
	adClaim(t, fx, acct, "old", "trashed.com")

	owner := adSignIn(t, fx, adOwner(acct))
	for _, d := range []string{"partial.com", "pending.com"} {
		status, body := adGet(t, fx, owner, acct, "/domains/"+d)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d:\n%s", d, status, body)
		}
		main := mainOf(t, body)
		for _, want := range []string{
			`<h2 id="point">` + domainPointRetryCopy.Title + `</h2>`,
			`<input type="hidden" name="domain" value="` + d + `">`,
			`formaction="` + base + `/apps/kass/domains/point"`,
			html.EscapeString(domainsFill(domainPointRetryCopy.Note, "{domain}", d, "{app}", "kass")),
		} {
			if !strings.Contains(main, want) {
				t.Errorf("%s: owner's page lacks %q:\n%s", d, want, main)
			}
		}
		if strings.Contains(main, "/apps/web/domains/point") {
			t.Errorf("%s: the retry offers another app", d)
		}
	}
	for _, d := range []string{"done.com", "trashed.com"} {
		_, body := adGet(t, fx, owner, acct, "/domains/"+d)
		if main := mainOf(t, body); strings.Contains(main, "/domains/point") {
			t.Errorf("%s: owner's page offers Point:\n%s", d, main)
		}
	}
	member := adMember(t, fx, acct)
	for _, d := range []string{"partial.com", "pending.com"} {
		_, body := adGet(t, fx, member, acct, "/domains/"+d)
		if main := mainOf(t, body); strings.Contains(main, "/domains/point") {
			t.Errorf("%s: member's page offers Point", d)
		}
	}
}

// adTransferred records domain as moved here by a transfer: registered to
// acct, with no Carloku zone (its DNS is hosted elsewhere).
func adTransferred(t *testing.T, fx *consoleFixture, acct *Account, domain string, expires time.Time) {
	t.Helper()
	if err := fx.st.AddDomainRegistration(DomainRegistration{Domain: domain, AccountID: acct.ID, RegistrarID: "reg-" + domain,
		ZoneID: "", Expires: expires, Registrant: purchaseContact()}); err != nil {
		t.Fatal(err)
	}
}

// inOrder fails unless every want appears in main, in order.
func inOrder(t *testing.T, label, main string, want ...string) {
	t.Helper()
	at := 0
	for _, w := range want {
		i := strings.Index(main[at:], w)
		if i < 0 {
			t.Fatalf("%s: after offset %d the page lacks %q:\n%s", label, at, w, main)
		}
		at += i + len(w)
	}
}

func TestTransferredDomainPageShowsDNSElsewhere(t *testing.T) {
	f := adPurchaseFixture(t)
	fx, acct := f.consoleFixture, f.acct
	fx.srv.cfg.EdgeIPs = []string{"192.0.2.10"}
	base := "/a/" + acct.Sqid
	adTransferred(t, fx, acct, "moved.com", time.Now().AddDate(1, 0, 0))
	adClaim(t, fx, acct, "kass", "docs.moved.com")
	adTransferred(t, fx, acct, "bare.com", time.Now().AddDate(1, 0, 0))
	esc := func(s string, kv ...string) string { return html.EscapeString(domainsFill(s, kv...)) }
	addLink := `href="` + base + `/domains#add">` + domainDNSElsewhereCopy.AddAddress + `</a>`

	owner := adSignIn(t, fx, adOwner(acct))
	status, body := adGet(t, fx, owner, acct, "/domains/moved.com")
	if status != http.StatusOK {
		t.Fatalf("GET moved.com = %d:\n%s", status, body)
	}
	main := mainOf(t, body)
	inOrder(t, "moved.com", main,
		"<h1>moved.com</h1>",
		domainsPageCopy.BoughtHere,
		domainDNSElsewhereCopy.Chip,
		"<h2>"+domainsPageCopy.TileExpires+"</h2>",
		"<h2>"+domainsPageCopy.TilePrice+"</h2>",
		"$18",
		"<h2>"+domainsPageCopy.Addresses+"</h2>",
		`<code class="envvar-name">docs.moved.com</code>`,
		`action="`+base+`/apps/kass/domains/detach"`,
		addLink,
		"<h2>"+domainsPageCopy.RegisteredTo+"</h2>",
		"<dd>Jane Buyer</dd>",
		"<h2>"+domainsPageCopy.RecordsToSet+"</h2>",
		esc(domainDNSElsewhereCopy.RecordsNote, "{domain}", "moved.com"),
	)
	if !regexp.MustCompile(`<td><code>docs.moved.com</code></td>\s*<td>A</td>\s*<td><code>192.0.2.10</code></td>`).MatchString(main) {
		t.Errorf("records table lacks docs.moved.com A 192.0.2.10:\n%s", main)
	}
	if !strings.Contains(main, esc(domainDNSElsewhereCopy.Line, "{domain}", "moved.com")) {
		t.Errorf("no DNS hosted elsewhere line:\n%s", main)
	}
	banned := []string{`id="point"`, "/domains/point", domainsPageCopy.DNSManaged, domainsPageCopy.MoveHint, domainsPageCopy.NotPointed,
		esc(domainsPageCopy.RecordsNote, "{domain}", "moved.com"), "/transfer", domainMoveCopy.Move}
	for _, b := range banned {
		if strings.Contains(main, b) {
			t.Errorf("moved.com page shows %q", b)
		}
	}

	// No addresses yet: still no Point, and the way in is Add an address.
	_, body = adGet(t, fx, owner, acct, "/domains/bare.com")
	main = mainOf(t, body)
	for _, want := range []string{domainDNSElsewhereCopy.Chip, "<h2>" + domainsPageCopy.Addresses + "</h2>", addLink,
		esc(domainDNSElsewhereCopy.Line, "{domain}", "bare.com")} {
		if !strings.Contains(main, want) {
			t.Errorf("bare.com page lacks %q:\n%s", want, main)
		}
	}
	for _, b := range append(banned, "<h2>"+domainsPageCopy.RecordsToSet+"</h2>") {
		if strings.Contains(main, b) {
			t.Errorf("bare.com page shows %q", b)
		}
	}

	// Its card on the Domains page: bought, DNS elsewhere, no Point.
	_, body = adGet(t, fx, owner, acct, "/domains")
	card := adSection(t, mainOf(t, body), "bare.com")
	if !strings.Contains(card, domainsPageCopy.BoughtHere) || !strings.Contains(card, domainDNSElsewhereCopy.Chip) {
		t.Errorf("bare.com card lacks its chips:\n%s", card)
	}
	for _, b := range []string{"#point", domainsPageCopy.NotPointed, domainsPageCopy.PointAtApp} {
		if strings.Contains(card, b) {
			t.Errorf("bare.com card shows %q:\n%s", b, card)
		}
	}

	// A member sees the page and its records, without the owner's forms.
	member := adMember(t, fx, acct)
	_, body = adGet(t, fx, member, acct, "/domains/moved.com")
	main = mainOf(t, body)
	if !strings.Contains(main, esc(domainDNSElsewhereCopy.Line, "{domain}", "moved.com")) || !strings.Contains(main, "<td><code>docs.moved.com</code></td>") {
		t.Errorf("member's page lacks the DNS line or records:\n%s", main)
	}
	for _, b := range []string{"/domains/detach", domainDNSElsewhereCopy.AddAddress, "/domains/point"} {
		if strings.Contains(main, b) {
			t.Errorf("member's moved.com page shows %q", b)
		}
	}
}

func TestElsewhereDomainOffersMoveToCarloku(t *testing.T) {
	f := adPurchaseFixture(t)
	fx, acct := f.consoleFixture, f.acct
	base := "/a/" + acct.Sqid
	adClaim(t, fx, acct, "kass", "www.example.org")
	adBought(t, fx, acct, "bought.com", time.Now().AddDate(1, 0, 0))
	move := `href="` + base + `/domains/transfer/example.org"`

	owner := adSignIn(t, fx, adOwner(acct))
	_, body := adGet(t, fx, owner, acct, "/domains")
	main := mainOf(t, body)
	if card := adSection(t, main, "example.org"); !strings.Contains(card, move) || !strings.Contains(card, domainMoveCopy.Move) {
		t.Errorf("owner's elsewhere card lacks Move to Carloku:\n%s", card)
	}
	if card := adSection(t, main, "bought.com"); strings.Contains(card, "/transfer") {
		t.Errorf("a bought domain offers a move:\n%s", card)
	}
	status, body := adGet(t, fx, owner, acct, "/domains/example.org")
	if status != http.StatusOK {
		t.Fatalf("GET example.org = %d:\n%s", status, body)
	}
	main = mainOf(t, body)
	for _, want := range []string{"<h2>" + domainMoveCopy.Title + "</h2>", move, domainMoveCopy.Move, html.EscapeString(domainMoveCopy.Note)} {
		if !strings.Contains(main, want) {
			t.Errorf("owner's elsewhere page lacks %q:\n%s", want, main)
		}
	}
	if _, body = adGet(t, fx, owner, acct, "/domains/bought.com"); strings.Contains(mainOf(t, body), "/transfer") {
		t.Error("a bought domain's page offers a move")
	}

	member := adMember(t, fx, acct)
	for _, path := range []string{"/domains", "/domains/example.org"} {
		_, body := adGet(t, fx, member, acct, path)
		if main := mainOf(t, body); strings.Contains(main, "/transfer") || strings.Contains(main, domainMoveCopy.Move) {
			t.Errorf("member's %s offers a move:\n%s", path, main)
		}
	}

	// The buy door off: no move either.
	fx2, acct2 := adFixture(t, consoleFixtureOptions{})
	adApp(t, fx2, acct2, "a")
	adClaim(t, fx2, acct2, "a", "www.example.org")
	if fx2.srv.domainBuyReady() {
		t.Fatal("buying is configured")
	}
	owner2 := adSignIn(t, fx2, adOwner(acct2))
	for _, path := range []string{"/domains", "/domains/example.org"} {
		_, body := adGet(t, fx2, owner2, acct2, path)
		if main := mainOf(t, body); strings.Contains(main, "/transfer") || strings.Contains(main, domainMoveCopy.Move) {
			t.Errorf("buy door off: %s offers a move:\n%s", path, main)
		}
	}
}

func TestDomainWithLiveTransferLinksItsCard(t *testing.T) {
	f := adPurchaseFixture(t)
	fx, acct := f.consoleFixture, f.acct
	adClaim(t, fx, acct, "kass", "www.example.org")
	now := time.Now()
	p := DomainPurchase{ID: newDomainPurchaseID(), Kind: PurchaseKindTransfer, AccountID: acct.ID, Domain: "example.org", Currency: "usd",
		Amount: 1800, State: PurchaseTransferPending, CheckoutExpires: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now}
	if err := fx.st.CreateDomainPurchase(p); err != nil {
		t.Fatal(err)
	}
	cardLink := `href="` + domainPurchaseURL(acct.Sqid, p.ID) + `"`
	moving := `<span class="chip chip-canary">` + domainMoveCopy.Moving + `</span>`
	status := html.EscapeString(transferCardCopy.StepWaiting)

	owner := adSignIn(t, fx, adOwner(acct))
	_, body := adGet(t, fx, owner, acct, "/domains")
	card := adSection(t, mainOf(t, body), "example.org")
	_, body = adGet(t, fx, owner, acct, "/domains/example.org")
	page := mainOf(t, body)
	for label, got := range map[string]string{"card": card, "page": page} {
		for _, want := range []string{moving, cardLink, domainMoveCopy.SeeMove, status} {
			if !strings.Contains(got, want) {
				t.Errorf("owner's %s lacks %q:\n%s", label, want, got)
			}
		}
		for _, b := range []string{"/domains/transfer/", domainMoveCopy.Move, domainsPageCopy.Buying, domainsPageCopy.Elsewhere, domainsPageCopy.FollowPurchase} {
			if strings.Contains(got, b) {
				t.Errorf("owner's %s shows %q:\n%s", label, b, got)
			}
		}
	}

	member := adMember(t, fx, acct)
	for _, path := range []string{"/domains", "/domains/example.org"} {
		_, body := adGet(t, fx, member, acct, path)
		main := mainOf(t, body)
		if !strings.Contains(main, moving) || strings.Contains(main, "/purchases/") || strings.Contains(main, domainMoveCopy.Move) {
			t.Errorf("member's %s: want Moving here, no card link, no move:\n%s", path, main)
		}
	}
}

// A domain page lists each address's published path map (#1722), sorted by
// address then prefix, to every member, with the note naming the command
// that changes it; a domain whose addresses have none shows no section.
func TestDomainPageShowsPathRoutes(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	adApp(t, fx, acct, "a")
	adPutClaim(t, fx, domains.Claim{Schema: 1, Host: "example.org", Account: acct.Sqid, App: "a", Route: "r.a",
		Paths: map[string]string{"home": "marketing.example.net", "docs": "docs.example.net", domains.ReservedPathPrefix: "marketing.example.net"}})
	adPutClaim(t, fx, domains.Claim{Schema: 1, Host: "www.example.org", Account: acct.Sqid, App: "a", Route: "r.a"})
	adClaim(t, fx, acct, "a", "plain.example.com")
	c := adMember(t, fx, acct)

	status, body := adGet(t, fx, c, acct, "/domains/example.org")
	if status != http.StatusOK {
		t.Fatalf("GET example.org = %d:\n%s", status, body)
	}
	main := mainOf(t, body)
	_, section, ok := strings.Cut(main, "<h2>"+domainPathsCopy.Title+"</h2>")
	if !ok {
		t.Fatalf("no path routes section:\n%s", main)
	}
	section, _, _ = strings.Cut(section, "<h2>")
	row := `<td><code>example.org</code></td>\s*<td><code>%s</code></td>\s*<td><code>%s</code></td>`
	docs := regexp.MustCompile(fmt.Sprintf(row, "/docs", "docs.example.net")).FindStringIndex(section)
	home := regexp.MustCompile(fmt.Sprintf(row, "/home", "marketing.example.net")).FindStringIndex(section)
	if docs == nil || home == nil || docs[0] > home[0] {
		t.Errorf("path routes lack /docs then /home for example.org:\n%s", section)
	}
	if strings.Contains(section, "/"+domains.ReservedPathPrefix) {
		t.Errorf("the reserved segment, which routes nothing, is listed:\n%s", section)
	}
	if strings.Contains(section, "www.example.org") {
		t.Errorf("an address with no map is listed:\n%s", section)
	}
	if !strings.Contains(section, "carlos domains paths") {
		t.Errorf("no note naming the command:\n%s", section)
	}

	_, body = adGet(t, fx, c, acct, "/domains/example.com")
	if strings.Contains(mainOf(t, body), domainPathsCopy.Title) {
		t.Error("a domain with no path maps shows the section")
	}
}
