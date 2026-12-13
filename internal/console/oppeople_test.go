package console

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// People and accounts at /fleet/people (oppeople.go,
// templates/ops_people.html).

// peopleGet is path as c, which must answer 200.
func peopleGet(t *testing.T, fx *consoleFixture, c *http.Client, path string) string {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+path)
	if status != http.StatusOK {
		t.Fatalf("%s = %d:\n%s", path, status, body)
	}
	return body
}

// peopleRows is the page's list rows after the head row: each row's markup
// from "<div rst-lrow>" to the next row.
func peopleRows(t *testing.T, body string) (head string, rows []string) {
	t.Helper()
	list := dashCut(t, body, "<div rst-card co-cols=", "</main>")
	parts := strings.Split(list, "<div rst-lrow")
	if len(parts) < 2 {
		return "", nil
	}
	return parts[1], parts[2:]
}

// peopleRowFor is the one row naming who, or "".
func peopleRowFor(rows []string, who string) string {
	for _, r := range rows {
		if strings.Contains(r, ">"+who+"</") {
			return r
		}
	}
	return ""
}

func peopleTitle(at time.Time) string {
	return `title="` + at.UTC().Format("2006-01-02 15:04 UTC") + `"`
}

func TestPeoplePageListsPeopleAndAccounts(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	body := peopleGet(t, fx, w.c, "/fleet/people")
	for _, want := range []string{
		"<h1>People and accounts</h1>",
		"<p rst-page-header-sub>Everyone who has signed in and every account.</p>",
		`<nav rst-seg-tabs aria-label="Show"><a href="/fleet/people" aria-current="page">People</a><a href="/fleet/people?show=accounts">Accounts</a></nav>`,
		`placeholder="Search people by address"`,
		"<span rst-stat-label>Active today</span>",
		"<span rst-stat-label>Active in the last 7 days</span>",
		"<span rst-stat-label>Active in the last 30 days</span>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/fleet/people has no %s", want)
		}
	}
	head, rows := peopleRows(t, body)
	if !strings.Contains(head, "<span>Person</span><span>Joined</span><span>Last seen</span><span>Accounts</span>") {
		t.Errorf("people head: %s", head)
	}
	day := 24 * time.Hour
	for _, p := range []struct {
		addr     string
		joined   time.Duration
		seen     bool
		accounts int
	}{
		{"ann@example.com", 10 * time.Second, true, 1},
		{"ben@example.com", 20 * time.Second, true, 1},
		{"cat@example.com", 2 * day, true, 1},
		{"dan@example.com", 5 * day, false, 0},
		{"eve@example.com", 9 * day, false, 0},
		{"fay@example.com", 21 * day, false, 0},
		{"gus@example.com", 25 * day, false, 0},
		{"hal@example.com", 29 * day, false, 0},
	} {
		r := peopleRowFor(rows, p.addr)
		if r == "" {
			t.Errorf("no row for %s", p.addr)
			continue
		}
		wants := []string{`<a class="rst-nm" href="/fleet/people/` + p.addr + `">` + p.addr + `</a>`, peopleTitle(w.now.Add(-p.joined)), fmt.Sprintf("<span>%d</span>", p.accounts)}
		if p.seen {
			wants = append(wants, peopleTitle(w.now))
		} else {
			wants = append(wants, `<span class="rst-cell-mut">not yet</span>`)
		}
		for _, want := range wants {
			if !strings.Contains(r, want) {
				t.Errorf("%s's row has no %s: %s", p.addr, want, r)
			}
		}
	}
	if len(rows) < 9 || peopleRowFor(rows, "paul@keymail.dev") == "" {
		t.Errorf("%d people rows, want the eight seeded and Paul", len(rows))
	}

	body = peopleGet(t, fx, w.c, "/fleet/people?show=accounts")
	for _, want := range []string{
		`<a href="/fleet/people">People</a><a href="/fleet/people?show=accounts" aria-current="page">Accounts</a>`,
		`placeholder="Search accounts by name or ID"`,
		`<input type="hidden" name="show" value="accounts">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the accounts view has no %s", want)
		}
	}
	head, rows = peopleRows(t, body)
	if !strings.Contains(head, "<span>Account</span><span>Created</span><span>Plan</span><span>Apps</span><span>Members</span>") {
		t.Errorf("accounts head: %s", head)
	}
	for _, a := range []struct {
		acct    *Account
		members int
	}{{w.shop, 2}, {w.notes, 1}} {
		r := peopleRowFor(rows, a.acct.Name)
		if r == "" {
			t.Errorf("no row for %s", a.acct.Name)
			continue
		}
		var plan string
		if err := fx.st.db.QueryRow(`SELECT COALESCE((SELECT plan FROM account_plans WHERE account_id = ?), '')`, a.acct.ID).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		planCell := `<span>` + plan + `</span>`
		if plan == "" {
			planCell = `<span class="rst-cell-mut">none</span>`
		}
		for _, want := range []string{
			`<a class="rst-nm" href="` + opAccountHref(a.acct.Sqid) + `">` + a.acct.Name + `</a>`,
			peopleTitle(a.acct.CreatedAt),
			// Plan, Apps (one each) and Members, in order: notes has one
			// member too, so a loose "<span>1</span>" would pass on either.
			planCell + "<span>1</span>" + fmt.Sprintf("<span>%d</span></div>", a.members),
		} {
			if !strings.Contains(r, want) {
				t.Errorf("%s's row has no %s: %s", a.acct.Name, want, r)
			}
		}
	}
}

func TestPeoplePageSearch(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)

	body := peopleGet(t, fx, w.c, "/fleet/people?q=ann")
	if _, rows := peopleRows(t, body); len(rows) != 1 || peopleRowFor(rows, "ann@example.com") == "" {
		t.Errorf("?q=ann lists %d rows, want ann@example.com alone:\n%s", len(rows), strings.Join(rows, "\n"))
	}
	if !strings.Contains(body, `value="ann"`) || !strings.Contains(body, `<a rst-search-clear href="/fleet/people"`) {
		t.Errorf("?q=ann does not keep its query and a clear link to /fleet/people")
	}

	body = peopleGet(t, fx, w.c, "/fleet/people?show=accounts&q=sho")
	if _, rows := peopleRows(t, body); len(rows) != 1 || peopleRowFor(rows, "shop") == "" {
		t.Errorf("?show=accounts&q=sho lists %d rows, want shop alone:\n%s", len(rows), strings.Join(rows, "\n"))
	}
	if !strings.Contains(body, `<a rst-search-clear href="/fleet/people?show=accounts"`) {
		t.Errorf("the accounts search's clear link does not keep show and drop q")
	}

	body = peopleGet(t, fx, w.c, "/fleet/people?q=nobody-here&page=2")
	if !strings.Contains(body, "<p rst-empty-body>No people match that search.</p>") {
		t.Errorf("an empty people search does not say so")
	}
	if _, rows := peopleRows(t, body); len(rows) != 0 {
		t.Errorf("an empty people search lists %d rows", len(rows))
	}
	if !strings.Contains(body, `<a rst-search-clear href="/fleet/people"`) {
		t.Errorf("the clear link does not drop q and page")
	}
	body = peopleGet(t, fx, w.c, "/fleet/people?show=accounts&q=nobody-here")
	if !strings.Contains(body, "<p rst-empty-body>No accounts match that search.</p>") {
		t.Errorf("an empty accounts search does not say so")
	}
}

// peopleSeedTo adds people until there are n in all, joined a minute apart.
func peopleSeedTo(t *testing.T, fx *consoleFixture, n int) {
	t.Helper()
	var have int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&have); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := have; i < n; i++ {
		if _, err := fx.st.EnsureUser(fmt.Sprintf("member-%03d@example.com", i), now.Add(-time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
}

// peopleCurrentPage is the page number the pager marks current, or "".
func peopleCurrentPage(body string) string {
	_, rest, ok := strings.Cut(body, "<nav rst-pagination")
	if !ok {
		return ""
	}
	_, rest, ok = strings.Cut(rest, `<span aria-current="page">`)
	if !ok {
		return ""
	}
	n, _, _ := strings.Cut(rest, "</span>")
	return n
}

func TestPeoplePagePaging(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	peopleSeedTo(t, fx, 120)

	body := peopleGet(t, fx, c, "/fleet/people")
	if _, rows := peopleRows(t, body); len(rows) != 50 {
		t.Errorf("page 1 has %d rows, want 50", len(rows))
	}
	if got := peopleCurrentPage(body); got != "1" {
		t.Errorf("page 1's pager marks %q current, want 1", got)
	}
	for _, want := range []string{`<a href="/fleet/people?page=2">2</a>`, `<a href="/fleet/people?page=3">3</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("page 1's pager has no %s", want)
		}
	}
	body = peopleGet(t, fx, c, "/fleet/people?page=3")
	if _, rows := peopleRows(t, body); len(rows) != 20 {
		t.Errorf("page 3 has %d rows, want 20", len(rows))
	}
	if got := peopleCurrentPage(body); got != "3" {
		t.Errorf("page 3's pager marks %q current", got)
	}

	body = peopleGet(t, fx, c, "/fleet/people?q=member-00")
	if strings.Contains(body, "<nav rst-pagination") {
		t.Error("a one-page search shows a pager")
	}
}

func TestPeoplePageClampsItsParameters(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	peopleSeedTo(t, fx, 120)

	_, first := peopleRows(t, peopleGet(t, fx, c, "/fleet/people"))
	for _, p := range []string{"0", "-3", "abc", "", "1.5", "99999999999999999999999"} {
		body := peopleGet(t, fx, c, "/fleet/people?page="+url.QueryEscape(p))
		_, rows := peopleRows(t, body)
		if peopleCurrentPage(body) != "1" || strings.Join(rows, "") != strings.Join(first, "") {
			t.Errorf("page=%q is not page 1", p)
		}
	}
	_, last := peopleRows(t, peopleGet(t, fx, c, "/fleet/people?page=3"))
	for _, p := range []string{"4", "99999", "9223372036854775807"} {
		body := peopleGet(t, fx, c, "/fleet/people?page="+p)
		_, rows := peopleRows(t, body)
		if peopleCurrentPage(body) != "3" || len(rows) != 20 || strings.Join(rows, "") != strings.Join(last, "") {
			t.Errorf("page=%s is not the last page (3): current %q, %d rows", p, peopleCurrentPage(body), len(rows))
		}
	}
	body := peopleGet(t, fx, c, "/fleet/people?show=nope")
	if !strings.Contains(body, `<a href="/fleet/people" aria-current="page">People</a>`) {
		t.Error("show=nope is not the people view")
	}
	long := strings.Repeat("é", 2000)
	body = peopleGet(t, fx, c, "/fleet/people?q="+url.QueryEscape(long))
	if !strings.Contains(body, `value="`+strings.Repeat("é", searchMax)+`"`) {
		t.Errorf("a 2,000-character q is not cut to %d characters", searchMax)
	}
}

// TestParsePeopleQuery: not acceptance, a unit test of the parameter rules.
func TestParsePeopleQuery(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want peopleQuery
	}{
		{"", peopleQuery{Show: "people", Page: 1}},
		{"show=accounts&q=+shop+&page=2", peopleQuery{Show: "accounts", Q: "shop", Page: 2}},
		{"show=ACCOUNTS&page=0", peopleQuery{Show: "people", Page: 1}},
		{"page=-1&q=%20%20", peopleQuery{Show: "people", Page: 1}},
		{"q=" + strings.Repeat("a", 150), peopleQuery{Show: "people", Q: strings.Repeat("a", searchMax), Page: 1}},
	} {
		v, err := url.ParseQuery(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := parsePeopleQuery(v); got != tc.want {
			t.Errorf("parsePeopleQuery(%q) = %+v, want %+v", tc.raw, got, tc.want)
		}
	}
}

// TestPerfTargetsCoverOperatorViews: not acceptance. Route enumeration sees
// patterns, never the views a query selects, so every view value the
// operator pages define must have an explicit walk target: each of
// peopleShows on GET /fleet/people, and each of feedKinds, an account
// filter and a deep page on GET /fleet/activity.
func TestPerfTargetsCoverOperatorViews(t *testing.T) {
	targets := perfOperatorTargets()
	shows := map[string]bool{}
	for _, tg := range targets["GET /fleet/people"] {
		u, err := url.Parse(tg.Path)
		if err != nil {
			t.Fatal(err)
		}
		if u.Path != "/fleet/people" || tg.Expect != http.StatusOK {
			t.Errorf("target %+v is not a 200 on /fleet/people", tg)
		}
		shows[parsePeopleQuery(u.Query()).Show] = true
	}
	for _, s := range peopleShows {
		if !shows[s] {
			t.Errorf("no walk target shows %q", s)
		}
	}

	kinds := map[string]bool{}
	var account, before bool
	for _, tg := range targets["GET /fleet/activity"] {
		u, err := url.Parse(tg.Path)
		if err != nil {
			t.Fatal(err)
		}
		if u.Path != "/fleet/activity" || tg.Expect != http.StatusOK {
			t.Errorf("target %+v is not a 200 on /fleet/activity", tg)
		}
		if u.Query().Has("kind") || len(u.Query()) == 0 {
			kinds[parseFeedQuery(u.Query()).Kind] = true
		}
		q := parseFeedQuery(u.Query())
		account = account || q.Account != ""
		before = before || q.Before > 0
	}
	for _, k := range feedKinds {
		if !kinds[k.Key] {
			t.Errorf("no walk target shows the %q kind", k.Key)
		}
	}
	if !account || !before {
		t.Errorf("the activity targets lack an account filter (%v) or a deep page (%v)", account, before)
	}
}

// TestPeopleAccountsLinkToAccountRow: the People page's accounts view links
// each account's name to its row on Accounts, never into /a/.
func TestPeopleAccountsLinkToAccountRow(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	body := peopleGet(t, fx, w.c, "/fleet/people?show=accounts")
	if want := `<a class="rst-nm" href="` + opAccountHref(w.shop.Sqid) + `">shop</a>`; !strings.Contains(body, want) {
		t.Errorf("the accounts view has no %s", want)
	}
	if strings.Contains(body, `href="/a/`) || strings.Contains(body, "/fleet/activity?account=") {
		t.Error("the accounts view links into /a/ or the activity filter")
	}
}
