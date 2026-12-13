package console

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Activity at /fleet/activity (opactivity.go, templates/ops_activity.html).

// feedRow is one rendered row's cells: who, where who links ("" for no
// link), the account cell's markup, what and the app cell's markup.
type feedRow struct{ Who, WhoHref, Account, What, App string }

// feedRowCells is one row: When; Who, a link to the person page or plain
// text; the account; What on one line (op_what's plain form); the app.
var feedRowCells = regexp.MustCompile(`^><span class="rst-cell-mut" title="[^"]*">[^<]*</span>` +
	`(?:<a href="([^"]*)">([^<]*)</a>|<span>([^<]*)</span>)(<a href="[^"]*">[^<]*</a>|<span class="rst-cell-mut">none</span>)` +
	`<span co-clip(?: title="[^"]*")?>([^<]*)</span>(<span>[^<]*</span>|<span class="rst-cell-mut">none</span>)</div>`)

// feedRows is the page's rows, newest first, each parsed to its cells.
func feedRows(t *testing.T, body string) []feedRow {
	t.Helper()
	head, rows := peopleRows(t, body)
	if len(rows) > 0 && !strings.Contains(head, "<span>When</span><span>Who</span><span>Account</span><span>What</span><span>App</span>") {
		t.Errorf("feed head: %s", head)
	}
	var out []feedRow
	for _, r := range rows {
		m := feedRowCells.FindStringSubmatch(r)
		if m == nil {
			t.Fatalf("a feed row is not When, Who, Account, What, App: %s", r)
		}
		out = append(out, feedRow{Who: html.UnescapeString(m[2] + m[3]), WhoHref: html.UnescapeString(m[1]),
			Account: m[4], What: html.UnescapeString(m[5]), App: m[6]})
	}
	return out
}

// feedWhats is each row's What.
func feedWhats(rows []feedRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.What)
	}
	return out
}

// feedAudit is the audit rows matching where (a SQL condition on audit, ""
// for all), newest first: each id and detail.
func feedAudit(t *testing.T, fx *consoleFixture, where string, args ...any) (ids []int64, details []string) {
	t.Helper()
	q := `SELECT id, detail FROM audit`
	if where != "" {
		q += ` WHERE ` + where
	}
	rows, err := fx.st.db.Query(q+` ORDER BY id DESC`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var d string
		if err := rows.Scan(&id, &d); err != nil {
			t.Fatal(err)
		}
		ids, details = append(ids, id), append(details, d)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids, details
}

// feedPagerLink is the pager's link labelled label, or "" when there is none.
func feedPagerLink(body, label string) string {
	_, nav, ok := strings.Cut(body, "<nav rst-pagination")
	if !ok {
		return ""
	}
	nav, _, _ = strings.Cut(nav, "</nav>")
	m := regexp.MustCompile(`<a href="([^"]*)">` + label + `</a>`).FindStringSubmatch(nav)
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

// feedFilterLine is the toolbar's filter line, or "".
func feedFilterLine(body string) string {
	_, rest, ok := strings.Cut(body, "<p co-filter>")
	if !ok {
		return ""
	}
	line, _, _ := strings.Cut(rest, "</p>")
	return line
}

// feedSeedMore records n more rows on shop's app, each with its own detail,
// written after the world's but timed eleven minutes apart from a day
// before it, so that no two of them fold into one burst (foldBursts).
func feedSeedMore(t *testing.T, fx *consoleFixture, w operatorWorld, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		at := w.now.Add(-24*time.Hour + time.Duration(i)*(activityBurstGap+time.Minute))
		if err := fx.st.RecordActivity(w.shop.ID, "shop", "ann@example.com",
			Activity{Action: "env-set", Detail: fmt.Sprintf("Set variable %03d", i)}, at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestActivityPageNewestFirstAndPaged(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	feedSeedMore(t, fx, w, 120)
	ids, details := feedAudit(t, fx, "")
	if len(ids) < 2*feedPageSize+2 {
		t.Fatalf("%d audit rows, want more than two pages", len(ids))
	}

	body := peopleGet(t, fx, w.c, "/fleet/activity")
	for _, want := range []string{
		"<h1>Activity</h1>",
		"<p rst-page-header-sub>All activity across every account, newest first.</p>",
		`<summary rst-btn aria-label="Filter by kind: Everything">Everything `,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/fleet/activity has no %s", want)
		}
	}
	rows := feedRows(t, body)
	if got, want := strings.Join(feedWhats(rows), "|"), strings.Join(details[:feedPageSize], "|"); got != want {
		t.Errorf("page 1 is not the newest 50 rows, newest first:\n got %s\nwant %s", got, want)
	}
	if got := feedPagerLink(body, "Newest"); got != "" {
		t.Errorf("the first page links Newest (%s)", got)
	}
	older := feedPagerLink(body, "Older")
	if want := "/fleet/activity?before=" + strconv.FormatInt(ids[feedPageSize-1], 10); older != want {
		t.Fatalf("page 1's Older = %q, want %q", older, want)
	}

	body = peopleGet(t, fx, w.c, older)
	rows = feedRows(t, body)
	if got, want := strings.Join(feedWhats(rows), "|"), strings.Join(details[feedPageSize:2*feedPageSize], "|"); got != want {
		t.Errorf("page 2 does not continue page 1:\n got %s\nwant %s", got, want)
	}
	if got := feedPagerLink(body, "Newest"); got != "/fleet/activity" {
		t.Errorf("page 2's Newest = %q, want /fleet/activity", got)
	}

	last := feedPagerLink(body, "Older")
	body = peopleGet(t, fx, w.c, last)
	rows = feedRows(t, body)
	if got, want := strings.Join(feedWhats(rows), "|"), strings.Join(details[2*feedPageSize:], "|"); got != want {
		t.Errorf("page 3 is not the rest:\n got %s\nwant %s", got, want)
	}
	if got := feedPagerLink(body, "Older"); got != "" {
		t.Errorf("the last page links Older (%s)", got)
	}
	body = peopleGet(t, fx, w.c, feedPagerLink(body, "Newest"))
	if got, want := strings.Join(feedWhats(feedRows(t, body)), "|"), strings.Join(details[:feedPageSize], "|"); got != want {
		t.Errorf("Newest does not return to the first page")
	}
}

func TestActivityPageFiltersByKindAndAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	feedSeedMore(t, fx, w, 2)
	named := strings.Join(feedNamedActions(), "','")

	for _, tc := range []struct {
		kind, label, where string
		must               []string
	}{
		{"deploys", "Deploys", `action IN ('promote', 'rollback')`, []string{"Made v2 live", "Made v1 live"}},
		{"signins", "Sign-ins", `action IN ('signin', 'first-signin')`, []string{"Signed in"}},
		{"accounts", "Accounts and invites", `action IN ('invite-sent', 'invite-accepted', 'account-created', 'account-deleted')`,
			[]string{"Invited dan@example.com"}},
		{"other", "Other changes", `action NOT IN ('` + named + `')`, []string{"Set variable 000", "Set variable 001"}},
	} {
		body := peopleGet(t, fx, w.c, "/fleet/activity?kind="+tc.kind)
		_, want := feedAudit(t, fx, tc.where)
		got := feedWhats(feedRows(t, body))
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("kind=%s shows %q, want %q", tc.kind, got, want)
		}
		for _, m := range tc.must {
			if !strings.Contains("|"+strings.Join(got, "|")+"|", "|"+m+"|") {
				t.Errorf("kind=%s has no %q row", tc.kind, m)
			}
		}
		if !strings.Contains(body, `<summary rst-btn aria-label="Filter by kind: `+tc.label+`">`+tc.label+" ") {
			t.Errorf("kind=%s's dropdown is not labelled %s", tc.kind, tc.label)
		}
		if !strings.Contains(body, `<a href="/fleet/activity?kind=`+tc.kind+`" aria-current="true">`+tc.label) {
			t.Errorf("kind=%s's dropdown does not mark it current", tc.kind)
		}
	}
	if _, rows := feedAudit(t, fx, `action IN ('`+named+`')`); len(rows) == 0 {
		t.Fatal("the world has no row of a named kind")
	}

	sqid := w.shop.Sqid
	body := peopleGet(t, fx, w.c, "/fleet/activity?account="+sqid)
	_, want := feedAudit(t, fx, `account_id = ?`, w.shop.ID)
	rows := feedRows(t, body)
	if got := feedWhats(rows); strings.Join(got, "|") != strings.Join(want, "|") || len(got) == 0 {
		t.Errorf("account=shop shows %q, want %q", got, want)
	}
	for _, r := range rows {
		if r.Account != `<a href="`+opAccountHref(sqid)+`">shop</a>` {
			t.Errorf("account=shop shows a row of %s", r.Account)
		}
	}
	if line := feedFilterLine(body); line != `Showing only shop. <a href="/fleet/activity">Show all accounts</a>` {
		t.Errorf("account=shop's filter line = %q", line)
	}
	// The kind and the account combine; each link keeps the other.
	body = peopleGet(t, fx, w.c, "/fleet/activity?kind=deploys&account="+sqid)
	if got := feedWhats(feedRows(t, body)); strings.Join(got, "|") != "Made v2 live" {
		t.Errorf("deploys of shop = %q, want shop's promote alone", got)
	}
	for _, want := range []string{
		`<a href="/fleet/activity?kind=deploys">Show all accounts</a>`,
		`<a href="/fleet/activity?account=` + sqid + `">Everything</a>`,
		`<a href="/fleet/activity?account=` + sqid + `&amp;kind=signins">Sign-ins</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("deploys of shop has no %s", want)
		}
	}
	if line := feedFilterLine(peopleGet(t, fx, w.c, "/fleet/activity")); line != "" {
		t.Errorf("the unfiltered feed has a filter line: %q", line)
	}
}

func TestActivityPageClampsItsParameters(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	feedSeedMore(t, fx, w, 60)

	first := peopleGet(t, fx, w.c, "/fleet/activity")
	firstRows := strings.Join(feedWhats(feedRows(t, first)), "|")
	for _, p := range []string{"before=-1", "before=abc", "before=0", "before=", "kind=nope", "kind=", "kind=ALL", "before=1.5"} {
		body := peopleGet(t, fx, w.c, "/fleet/activity?"+p)
		if got := strings.Join(feedWhats(feedRows(t, body)), "|"); got != firstRows {
			t.Errorf("%s is not the first page of everything", p)
		}
		if feedPagerLink(body, "Newest") != "" {
			t.Errorf("%s links Newest", p)
		}
		if !strings.Contains(body, `aria-label="Filter by kind: Everything"`) {
			t.Errorf("%s is not the Everything kind", p)
		}
	}
	for _, p := range []string{"account=zzzz", "account=zzzz&kind=deploys", "before=99999999999999999999"} {
		status, _, body := get(t, w.c, fx.ts.URL+"/fleet/activity?"+p)
		if p == "before=99999999999999999999" {
			// Past int64: not a positive integer, so the first page.
			if got := strings.Join(feedWhats(feedRows(t, body)), "|"); status != http.StatusOK || got != firstRows {
				t.Errorf("%s = %d, not the first page", p, status)
			}
			continue
		}
		if status != http.StatusOK || !strings.Contains(body, "<p rst-empty-body>No activity matches these filters.</p>") {
			t.Errorf("%s = %d without the empty state", p, status)
		}
		if rows := feedRows(t, body); len(rows) != 0 {
			t.Errorf("%s lists %d rows", p, len(rows))
		}
		if line := feedFilterLine(body); !strings.HasPrefix(line, "Showing only zzzz. ") {
			t.Errorf("%s's filter line = %q", p, line)
		}
	}
}

func TestActivityFollowsADeletedAccountsLink(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	notes := w.notes
	// Paul owns notes, which holds no app, so its settings door deletes it.
	if err := fx.st.AddMember(notes.ID, "paul@keymail.dev", RoleOwner, w.now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.TrashAppRow(notes.ID, "notes", w.now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(notes.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	if n, err := fx.st.AppCount(notes.ID); err != nil || n != 0 {
		t.Fatalf("notes holds %d apps (%v), want none", n, err)
	}
	if status, _, body := postGated(t, fx, w.c, fx.ts.URL+"/a/"+notes.Sqid+"/delete",
		url.Values{"csrf": {sessionToken(t, fx, w.c)}, "confirm": {"notes"}}); status != http.StatusSeeOther {
		t.Fatalf("delete notes = %d:\n%s", status, body)
	}
	if a, err := fx.st.AccountBySqid(notes.Sqid); err != nil || a != nil {
		t.Fatalf("a member-facing lookup of the deleted notes = %+v, %v; want nil", a, err)
	}

	link := `<a href="` + opAccountHref(notes.Sqid) + `">notes</a>`
	var deleted *feedRow
	rows := feedRows(t, peopleGet(t, fx, w.c, "/fleet/activity"))
	for i, r := range rows {
		if r.What == "Deleted the account notes" {
			deleted = &rows[i]
		}
	}
	if deleted == nil || deleted.Account != link {
		t.Fatalf("the account-deleted row = %+v, want it linking %s", deleted, link)
	}

	body := peopleGet(t, fx, w.c, "/fleet/activity?account="+notes.Sqid)
	_, want := feedAudit(t, fx, `account_id = ?`, notes.ID)
	got := feedWhats(feedRows(t, body))
	if strings.Join(got, "|") != strings.Join(want, "|") || len(got) < 2 || got[0] != "Deleted the account notes" {
		t.Errorf("notes's feed = %q, want %q, the deletion first", got, want)
	}
	if line := feedFilterLine(body); line != `Showing only notes (deleted). <a href="/fleet/activity">Show all accounts</a>` {
		t.Errorf("notes's filter line = %q", line)
	}
}

func TestActivityShowsAccountLevelRows(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	none := `<span class="rst-cell-mut">none</span>`
	for _, r := range feedRows(t, peopleGet(t, fx, w.c, "/fleet/activity")) {
		if r.Who == "cat@example.com" && r.What == "Signed in" {
			if r.Account != none || r.App != none {
				t.Errorf("the sign-in row's account and app = %s, %s; want none", r.Account, r.App)
			}
			return
		}
	}
	t.Error("no row for cat's sign-in")
}

// TestParseFeedQuery: not acceptance, a unit test of the parameter rules.
func TestParseFeedQuery(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want feedQuery
	}{
		{"", feedQuery{Kind: "all"}},
		{"kind=other&account=abc&before=42", feedQuery{Kind: "other", Account: "abc", Before: 42}},
		{"kind=Deploys&before=-1", feedQuery{Kind: "all"}},
		{"before=0x10&kind=signins", feedQuery{Kind: "signins"}},
		{"before=9223372036854775808", feedQuery{Kind: "all"}},
	} {
		v, err := url.ParseQuery(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := parseFeedQuery(v); got != tc.want {
			t.Errorf("parseFeedQuery(%q) = %+v, want %+v", tc.raw, got, tc.want)
		}
	}
}

// TestActivityAccountLinksGoToAccountRow: an Activity row's account name
// links to its row on Accounts; the filter chip still narrows with ?account=.
func TestActivityAccountLinksGoToAccountRow(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	body := peopleGet(t, fx, w.c, "/fleet/activity")
	if want := `<a href="` + opAccountHref(w.shop.Sqid) + `">shop</a>`; !strings.Contains(body, want) {
		t.Errorf("/fleet/activity has no %s", want)
	}
	if strings.Contains(body, `<a href="/fleet/activity?account=`+w.shop.Sqid+`">shop</a>`) || strings.Contains(body, `href="/a/`) {
		t.Error("an account name still links to the filter, or into /a/")
	}
	filtered := peopleGet(t, fx, w.c, "/fleet/activity?account="+w.shop.Sqid)
	if line := feedFilterLine(filtered); !strings.Contains(line, `<a href="/fleet/activity">Show all accounts</a>`) {
		t.Errorf("the filter chip = %q", line)
	}
	if strings.Contains(filtered, `href="/a/`) {
		t.Error("the filtered page links into /a/")
	}
}
