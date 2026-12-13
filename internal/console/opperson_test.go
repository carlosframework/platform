package console

import (
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// One person at /fleet/people/{address} (opperson.go,
// templates/ops_person.html), and Activity filtered to one person (?who=).

// personGet is GET /fleet/people/<escaped> as c, which must answer 200.
func personGet(t *testing.T, fx *consoleFixture, c *http.Client, escaped string) string {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+"/fleet/people/"+escaped)
	if status != http.StatusOK {
		t.Fatalf("/fleet/people/%s = %d:\n%s", escaped, status, body)
	}
	return body
}

// personSection is the card under the h2 named title, up to the next h2.
func personSection(t *testing.T, body, title string) string {
	t.Helper()
	return dashCut(t, body, "<h2>"+title+"</h2>", "<div rst-box-head>")
}

// opTotalChanges is the store's write count: every row any statement has
// inserted, updated or deleted on its one connection since it opened.
func opTotalChanges(t *testing.T, fx *consoleFixture) int64 {
	t.Helper()
	var n int64
	if err := fx.st.db.QueryRow(`SELECT total_changes()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPersonPageIsOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	out := newBrowser(t)
	ghostStatus, _, ghost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if ghostStatus != http.StatusNotFound {
		t.Fatalf("sanity: missing route = %d", ghostStatus)
	}
	notOperator := newBrowser(t)
	fx.setUser("cat@example.com")
	signUp(t, fx, notOperator, "code-"+t.Name())
	for _, path := range []string{"/fleet/people/ann@example.com", "/fleet/people/nobody@example.com",
		"/fleet/activity?who=ann@example.com"} {
		for who, c := range map[string]*http.Client{"signed out": out, "not an operator": notOperator} {
			if st, _, body := get(t, c, fx.ts.URL+path); st != ghostStatus || body != ghost {
				t.Errorf("%s %s = %d %q, want the missing-route 404", path, who, st, body)
			}
		}
	}
	// The operator sees the page, in the shell, under People and accounts.
	body := personGet(t, fx, w.c, "ann@example.com")
	assertOpShell(t, "/fleet/people/ann@example.com", body, false)
}

// TestPersonPageUnknownAddressWritesNothing: an address with no users row
// is the missing-route 404, and the request writes no row anywhere. The
// operator's own last-seen hour is reserved by a first request, so the
// gate has nothing to write either.
func TestPersonPageUnknownAddressWritesNothing(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	ghostStatus, _, ghost := get(t, newBrowser(t), fx.ts.URL+"/this-route-does-not-exist")
	personGet(t, fx, w.c, "ann@example.com")
	for _, path := range []string{"nobody@example.com", "NOBODY@example.com", "%20", "x%2Fy@example.com"} {
		before, seen := opTotalChanges(t, fx), fx.srv.lastSeenWrites.Load()
		st, _, body := get(t, w.c, fx.ts.URL+"/fleet/people/"+path)
		if st != ghostStatus || body != ghost {
			t.Errorf("/fleet/people/%s = %d %q, want the missing-route 404", path, st, body)
		}
		if after := opTotalChanges(t, fx); after != before {
			t.Errorf("/fleet/people/%s changed %d rows, want none", path, after-before)
		}
		if got := fx.srv.lastSeenWrites.Load(); got != seen {
			t.Errorf("/fleet/people/%s wrote last_seen", path)
		}
	}
	var n int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM users WHERE lower(address) = 'nobody@example.com'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("users rows for nobody@example.com = %d (%v), want none", n, err)
	}
}

func TestPersonPageShowsThePerson(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	// After shop's membership, which minting stamped on the wall clock.
	if err := fx.st.AddMember(w.notes.ID, "ann@example.com", RoleMember, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// A row by someone else, which ann's page must not show.
	if err := fx.st.RecordActivity(w.shop.ID, "shop", "cat@example.com", Activity{Action: "rename", Detail: "Renamed by cat"}, w.now); err != nil {
		t.Fatal(err)
	}
	body := personGet(t, fx, w.c, "ann@example.com")

	if !strings.Contains(body, "<h1>ann@example.com</h1>") || !strings.Contains(body, "<title>ann@example.com") {
		t.Errorf("the page is not headed by the address:\n%s", dashCut(t, body, "<header rst-page-header>", "</header>"))
	}
	if !strings.Contains(body, "<p rst-page-header-sub>Their accounts and latest activity.</p>") {
		t.Error("no subhead")
	}
	stats := dashCut(t, body, "<div rst-stats rst-card>", "<div rst-box-head>")
	for _, want := range []string{
		`<span rst-stat-label>Joined</span><span rst-stat-num>`,
		`<span rst-stat-label>Last seen</span><span rst-stat-num>`,
		`<span rst-stat-label>Accounts</span><span rst-stat-num>2</span>`,
		`<span rst-stat-label>Apps created</span><span rst-stat-num>1</span>`,
		`<span rst-stat-note>` + w.now.Format("2006-01-02 15:04 UTC") + `</span>`,
	} {
		if !strings.Contains(stats, want) {
			t.Errorf("the band has no %s:\n%s", want, stats)
		}
	}
	if strings.Contains(stats, "not yet") {
		t.Errorf("ann was seen, the band says not yet:\n%s", stats)
	}

	accounts := personSection(t, body, "Accounts")
	if !strings.Contains(accounts, "<span>Account</span><span>Role</span><span>Plan</span><span>Apps</span>") {
		t.Errorf("accounts head:\n%s", accounts)
	}
	shopRow := fmt.Sprintf(`<a class="rst-nm" href="%s">shop</a><span>owner</span>`, opAccountHref(w.shop.Sqid))
	notesRow := fmt.Sprintf(`<a class="rst-nm" href="%s">notes</a><span>member</span>`, opAccountHref(w.notes.Sqid))
	si, ni := strings.Index(accounts, shopRow), strings.Index(accounts, notesRow)
	if si < 0 || ni < 0 || si > ni {
		t.Errorf("accounts are not shop (owner) then notes (member), in the order ann joined them:\n%s", accounts)
	}
	if !strings.Contains(accounts[si:], "<span>1</span></div>") {
		t.Errorf("shop's row does not count its one app:\n%s", accounts)
	}

	activity := personSection(t, body, "Latest activity")
	if !strings.Contains(activity, `<a rst-btn="ghost" href="/fleet/activity?who=ann%40example.com">All their activity</a>`) {
		t.Errorf("no link to all of ann's activity:\n%s", activity)
	}
	if !strings.Contains(activity, "<span>When</span><span>Account</span><span>What</span><span>App</span>") {
		t.Errorf("activity head:\n%s", activity)
	}
	for _, want := range []string{"<span co-clip>Made v2 live</span>", "<span co-clip>Invited dan@example.com</span>"} {
		if !strings.Contains(activity, want) {
			t.Errorf("ann's activity has no %s:\n%s", want, activity)
		}
	}
	for _, not := range []string{"Renamed by cat", "Made v1 live", "Signed in<"} {
		if strings.Contains(activity, not) {
			t.Errorf("ann's activity shows someone else's %q:\n%s", not, activity)
		}
	}

	// The same person whatever the case of the URL.
	if b := personGet(t, fx, w.c, "Ann@Example.COM"); !strings.Contains(b, "<h1>ann@example.com</h1>") {
		t.Error("Ann@Example.COM is not ann@example.com's page")
	}

	// Someone with no account and nothing done.
	body = personGet(t, fx, w.c, "dan@example.com")
	for _, want := range []string{
		`<span rst-stat-label>Last seen</span><span rst-stat-num>not yet</span>`,
		`<span rst-stat-label>Accounts</span><span rst-stat-num>0</span>`,
		"<p rst-empty-body>Not a member of any account.</p>",
		"<p rst-empty-body>No activity yet.</p>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dan's page has no %s", want)
		}
	}
}

func TestPersonPageShowsTwentyRows(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	for i := 0; i < 30; i++ {
		if err := fx.st.RecordActivity(w.shop.ID, "shop", "ann@example.com",
			Activity{Action: "env-set", Detail: fmt.Sprintf("Set variable %02d", i)}, w.now.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	activity := personSection(t, personGet(t, fx, w.c, "ann@example.com"), "Latest activity")
	if n := strings.Count(activity, "<div rst-lrow>"); n != personFeedSize {
		t.Fatalf("%d activity rows, want %d", n, personFeedSize)
	}
	if !strings.Contains(activity, "Set variable 29") || strings.Contains(activity, "Set variable 09<") {
		t.Errorf("the rows are not the newest twenty:\n%s", activity)
	}
}

var opPersonLink = regexp.MustCompile(`<a class="rst-nm" href="(/fleet/people/[^"]*)">([^<]*)</a>`)

// TestPersonLinksRoundTrip: every people-list link reaches its person's
// page, an address with a slash and a quote included: each is escaped as
// one path segment, and the page names the stored address.
func TestPersonLinksRoundTrip(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	odd := "o'brien/ops+1@example.com"
	if _, err := fx.st.EnsureUser(odd, w.now); err != nil {
		t.Fatal(err)
	}
	links := opPersonLink.FindAllStringSubmatch(peopleGet(t, fx, w.c, "/fleet/people"), -1)
	links = append(links, opPersonLink.FindAllStringSubmatch(dashGet(t, fx, w.c), -1)...)
	found := false
	for _, m := range links {
		href, addr := html.UnescapeString(m[1]), html.UnescapeString(m[2])
		if addr == odd {
			found = true
			if href != "/fleet/people/o%27brien%2Fops+1@example.com" {
				t.Errorf("%s links to %s", odd, href)
			}
		}
		status, _, body := get(t, w.c, fx.ts.URL+href)
		h1 := regexp.MustCompile(`<h1>([^<]*)</h1>`).FindStringSubmatch(body)
		if status != http.StatusOK || h1 == nil || html.UnescapeString(h1[1]) != addr {
			t.Errorf("%s (%s) = %d %q, want %s's page", href, addr, status, h1, addr)
		}
	}
	if !found {
		t.Fatalf("no people-list link names %s", odd)
	}
}

// TestWhoLinksOnlyPeople: Activity's and the dashboard's Who links a
// person's address to their page; a service's name stays text.
func TestWhoLinksOnlyPeople(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	if err := fx.st.RecordActivity(w.shop.ID, "shop", "service:"+w.shop.Sqid+"/ci",
		Activity{Action: "promote", Detail: "Made v3 live"}, w.now); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{"/fleet/activity": peopleGet(t, fx, w.c, "/fleet/activity"), "/fleet": dashGet(t, fx, w.c)} {
		if !strings.Contains(body, "<span>service:"+w.shop.Sqid+"/ci</span>") {
			t.Errorf("%s: the service's Who is not plain text", path)
		}
		if strings.Contains(body, `href="/fleet/people/service`) {
			t.Errorf("%s: the service's Who links to a person page", path)
		}
		if !strings.Contains(body, `<a href="/fleet/people/ann@example.com">ann@example.com</a>`) {
			t.Errorf("%s: ann's Who is not a link to her page", path)
		}
	}
}

func TestActivityFiltersByPerson(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	feedSeedMore(t, fx, w, 60) // ann's: 60 more rows on shop

	// Any case finds ann; the line names her, links to her page and clears.
	body := peopleGet(t, fx, w.c, "/fleet/activity?who=ANN@example.com")
	rows := feedRows(t, body)
	if len(rows) != feedPageSize {
		t.Fatalf("%d rows, want a full page of ann's", len(rows))
	}
	for _, r := range rows {
		if r.Who != "ann@example.com" || r.WhoHref != "/fleet/people/ann@example.com" {
			t.Fatalf("a row by %q (%q) in ann's feed", r.Who, r.WhoHref)
		}
	}
	line := `Showing only <a href="/fleet/people/ann@example.com">ann@example.com</a>. <a href="/fleet/activity">Show all people</a>`
	if !strings.Contains(body, line) {
		t.Errorf("no person filter line %q in:\n%s", line, feedFilterLine(body))
	}
	older := feedPagerLink(body, "Older")
	if !strings.Contains(older, "who=ann%40example.com") {
		t.Errorf("Older drops the person: %q", older)
	}
	more := feedRows(t, peopleGet(t, fx, w.c, older))
	for _, r := range more {
		if r.Who != "ann@example.com" {
			t.Fatalf("a row by %q on ann's second page", r.Who)
		}
	}
	if ids, _ := feedAudit(t, fx, "address = ?", "ann@example.com"); len(more) != len(ids)-feedPageSize {
		t.Errorf("ann's second page has %d rows, want the %d after her first page", len(more), len(ids)-feedPageSize)
	}

	// With a kind: her deploy only. The kind's links keep the person, and
	// an account link in a row goes to the account's row on Accounts.
	body = peopleGet(t, fx, w.c, "/fleet/activity?who=ann@example.com&kind=deploys")
	if got := feedWhats(feedRows(t, body)); len(got) != 1 || got[0] != "Made v2 live" {
		t.Errorf("ann's deploys = %q, want [Made v2 live]", got)
	}
	if !strings.Contains(body, "kind=signins&amp;who=ann%40example.com") {
		t.Error("the kind dropdown drops the person")
	}
	if !strings.Contains(body, `href="`+opAccountHref(w.shop.Sqid)+`">shop</a>`) {
		t.Error("a row's account link does not go to the account's row")
	}
	// Account and person together: both lines, each clearing only itself.
	body = peopleGet(t, fx, w.c, fmt.Sprintf("/fleet/activity?who=ann@example.com&account=%s", w.notes.Sqid))
	if rows := feedRows(t, body); len(rows) != 0 {
		t.Errorf("ann has %d rows in notes, want none", len(rows))
	}
	if !strings.Contains(body, fmt.Sprintf(`<a href="/fleet/activity?who=ann%%40example.com">Show all accounts</a>`)) ||
		!strings.Contains(body, fmt.Sprintf(`<a href="/fleet/activity?account=%s">Show all people</a>`, w.notes.Sqid)) {
		t.Errorf("the two clear links do not each keep the other filter:\n%s", body)
	}

	// No one has the address: the line names it, unlinked, and nothing shows.
	body = peopleGet(t, fx, w.c, "/fleet/activity?who=Nobody@Example.com")
	if !strings.Contains(body, `Showing only nobody@example.com. <a href="/fleet/activity">Show all people</a>`) {
		t.Errorf("an unknown person's line: %q", feedFilterLine(body))
	}
	if !strings.Contains(body, "No activity matches these filters.") {
		t.Error("an unknown person's feed is not empty")
	}
}

// TestPersonLookupPrefersTheExactAddress: a row made before addresses were
// lower-cased (Ann@example.com) beside its lower-cased twin: each one's own
// link, on the person page and in Activity's ?who=, reaches that row, and
// a case no row has falls back to the lower-cased one.
func TestPersonLookupPrefersTheExactAddress(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	const legacy = "Ann@example.com"
	if _, err := fx.st.EnsureUser(legacy, w.now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(w.notes.ID, legacy, RoleMember, w.now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RecordActivity(w.notes.ID, "notes", legacy, Activity{Action: "rename", Detail: "Renamed by the legacy row"}, w.now); err != nil {
		t.Fatal(err)
	}
	shopLink := fmt.Sprintf(`href="%s">shop</a>`, opAccountHref(w.shop.Sqid))
	notesLink := fmt.Sprintf(`href="%s">notes</a>`, opAccountHref(w.notes.Sqid))
	for _, c := range []struct {
		path, h1, has, hasNot, did, didNot string
	}{
		{legacy, legacy, notesLink, shopLink, "Renamed by the legacy row", "Made v2 live"},
		{"ann@example.com", "ann@example.com", shopLink, notesLink, "Made v2 live", "Renamed by the legacy row"},
		{"ANN@example.com", "ann@example.com", shopLink, notesLink, "Made v2 live", "Renamed by the legacy row"},
	} {
		body := personGet(t, fx, w.c, c.path)
		accounts := personSection(t, body, "Accounts")
		activity := personSection(t, body, "Latest activity")
		if !strings.Contains(body, "<h1>"+c.h1+"</h1>") || !strings.Contains(accounts, c.has) || strings.Contains(accounts, c.hasNot) ||
			!strings.Contains(activity, c.did) || strings.Contains(activity, c.didNot) {
			t.Errorf("/fleet/people/%s is not %s's page:\n%s", c.path, c.h1, body)
		}
		whos := feedWhats(feedRows(t, peopleGet(t, fx, w.c, "/fleet/activity?who="+c.path)))
		if !slices.Contains(whos, c.did) || slices.Contains(whos, c.didNot) {
			t.Errorf("?who=%s shows %q, want %s's rows", c.path, whos, c.h1)
		}
	}
	// The People list's link for the legacy row carries its own case.
	if !strings.Contains(peopleGet(t, fx, w.c, "/fleet/people"), `<a class="rst-nm" href="/fleet/people/Ann@example.com">Ann@example.com</a>`) {
		t.Error("People does not link the legacy row by its stored address")
	}
}

// TestPersonPageLinksAccountRows: a person's accounts list and feed rows
// link each account to its row on Accounts, never into /a/.
func TestPersonPageLinksAccountRows(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	body := personGet(t, fx, w.c, "ann@example.com")
	want := `href="` + opAccountHref(w.shop.Sqid) + `">shop</a>`
	if !strings.Contains(personSection(t, body, "Accounts"), want) {
		t.Errorf("the accounts list has no %s", want)
	}
	if !strings.Contains(personSection(t, body, "Latest activity"), want) {
		t.Errorf("the feed rows have no %s", want)
	}
	if strings.Contains(body, `href="/a/`) {
		t.Error("the page links into /a/")
	}
}
