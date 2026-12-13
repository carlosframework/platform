package console

import (
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The grouped activity views (opactivity_group.go): the dashboard's one row
// per person, Activity's folded bursts, and ship and promote merged on
// every operator list. Every test here reads the pages through the real
// handlers and templates.

// dashActorCells is one row of the dashboard's Latest activity: who, the
// Actions cell, the Latest cell's text and the Apps cell's markup.
type dashActorCells struct{ Who, Actions, Latest, Apps string }

var dashActorRow = regexp.MustCompile(`^><span class="rst-cell-mut" title="[^"]*">[^<]*</span>` +
	`(?:<a href="[^"]*">([^<]*)</a>|<span>([^<]*)</span>)<span>([^<]*)</span>` +
	`<span co-clip(?: title="[^"]*")?>([^<]*)</span>(<span>.*?</span>|<span class="rst-cell-mut">none</span>)</div>`)

// dashActorRows is the dashboard's Latest activity: its head row and each
// row parsed to its cells.
func dashActorRows(t *testing.T, body string) (head string, rows []dashActorCells) {
	t.Helper()
	parts := dashRows(dashSection(t, body, "Latest activity"))
	if len(parts) == 0 {
		return "", nil
	}
	for _, r := range parts[1:] {
		m := dashActorRow.FindStringSubmatch(r)
		if m == nil {
			t.Fatalf("a Latest activity row is not Last active, Who, Actions, Latest, Apps: %s", r)
		}
		rows = append(rows, dashActorCells{Who: html.UnescapeString(m[1] + m[2]), Actions: m[3],
			Latest: html.UnescapeString(m[4]), Apps: html.UnescapeString(m[5])})
	}
	return parts[0], rows
}

// feedLine is one line of Activity: a row, or a folded burst whose What is
// its fold text, whose When title is Title and whose rows are Inner.
type feedLine struct {
	feedRow
	Fold  bool
	Title string
	Inner []feedRow
}

var feedFoldSummary = regexp.MustCompile(`^<details co-fold><summary rst-lrow><span class="rst-cell-mut" title="([^"]*)">[^<]*</span>` +
	`(?:<a href="([^"]*)">([^<]*)</a>|<span>([^<]*)</span>)(<a href="[^"]*">[^<]*</a>|<span class="rst-cell-mut">none</span>)` +
	`<span co-clip>([^<]*)<span rst-caret aria-hidden="true"><svg[^>]*>.*?</svg></span></span>` +
	`(<span>[^<]*</span>|<span class="rst-cell-mut">none</span>)</summary>$`)

// feedLines is Activity's lines, newest first. It reads the template's
// layout of one row per source line, so it is for rows with no stored
// JSON (whose <pre> spans lines).
func feedLines(t *testing.T, body string) []feedLine {
	t.Helper()
	list := dashCut(t, body, `<div rst-card co-cols="feed">`, "</main>")
	var out []feedLine
	var open *feedLine
	row := func(line string) feedRow {
		m := feedRowCells.FindStringSubmatch(strings.TrimPrefix(line, "<div rst-lrow"))
		if m == nil {
			t.Fatalf("a feed row is not When, Who, Account, What, App: %s", line)
		}
		return feedRow{Who: html.UnescapeString(m[2] + m[3]), WhoHref: html.UnescapeString(m[1]),
			Account: m[4], What: html.UnescapeString(m[5]), App: m[6]}
	}
	for _, line := range strings.Split(list, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "<details co-fold>"):
			m := feedFoldSummary.FindStringSubmatch(line)
			if m == nil {
				t.Fatalf("a fold's summary is not When, Who, Account, its count, App: %s", line)
			}
			open = &feedLine{Fold: true, Title: m[1], feedRow: feedRow{Who: html.UnescapeString(m[3] + m[4]),
				WhoHref: html.UnescapeString(m[2]), Account: m[5], What: html.UnescapeString(m[6]), App: m[7]}}
		case line == "</details>" && open != nil: // the toolbar's dropdown closes its own
			out = append(out, *open)
			open = nil
		case strings.HasPrefix(line, "<div rst-lrow>"):
			if open != nil {
				open.Inner = append(open.Inner, row(line))
			} else {
				out = append(out, feedLine{feedRow: row(line)})
			}
		}
	}
	if open != nil {
		t.Fatal("a fold is never closed")
	}
	return out
}

// lineWhats is each inner row's What.
func lineWhats(rows []feedRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.What)
	}
	return out
}

// lineSummary is a line as "who: what [inner whats]", for comparing pages.
func lineSummary(lines []feedLine) []string {
	var out []string
	for _, l := range lines {
		s := l.Who + ": " + l.What
		if l.Fold {
			s += " [" + strings.Join(lineWhats(l.Inner), ", ") + "]"
		}
		out = append(out, s)
	}
	return out
}

// groupTitle is a row's When title for at.
func groupTitle(at time.Time) string { return at.UTC().Format("2006-01-02 15:04 UTC") }

// groupActions is the Actions cell for who's audit rows, every one of
// them (the tests' worlds are smaller than the dashboard's window).
func groupActions(t *testing.T, fx *consoleFixture, who string) string {
	t.Helper()
	ids, _ := feedAudit(t, fx, "address = ?", who)
	if len(ids) == 1 {
		return "1 action"
	}
	return fmt.Sprintf("%d actions", len(ids))
}

// groupRecord records one audit row at at, failing the test on an error.
func groupRecord(t *testing.T, fx *consoleFixture, acct int64, app, who, action, detail string, at time.Time) {
	t.Helper()
	if err := fx.st.RecordActivity(acct, app, who, Activity{Action: action, Detail: detail}, at); err != nil {
		t.Fatal(err)
	}
}

// groupCart gives shop's account a second app, cart.
func groupCart(t *testing.T, fx *consoleFixture, w operatorWorld) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(w.shop.ID, "cart", "ann@example.com", w.now); err != nil {
		t.Fatal(err)
	}
}

// TestDashboardLatestActivityIsOnePersonPerRow: ann's ten-minute burst of
// ten actions (create, config, ship and promote) no longer hides ben and
// cat; her row counts the burst, shows her latest action with the
// ship and promote merged, and names her most recent app and the other.
// At most ten people show, newest first.
func TestDashboardLatestActivityIsOnePersonPerRow(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	groupCart(t, fx, w)
	t0 := w.now.Add(time.Minute)
	groupRecord(t, fx, w.notes.ID, "notes", "ben@example.com", "rename", "Renamed notes", t0)
	burst := []struct{ app, action, detail string }{
		{"cart", "instance-create", "Created instance eu"},
		{"shop", "instance-create", "Created instance uk"},
	}
	for i := 0; i < 6; i++ {
		burst = append(burst, struct{ app, action, detail string }{"shop", "env-set", fmt.Sprintf("Set FOO_%d", i)})
	}
	burst = append(burst, struct{ app, action, detail string }{"shop", "ship", "shipped v7 (cli)"},
		struct{ app, action, detail string }{"shop", "promote", "promoted v7 to canary/eu (cli)"})
	for i, b := range burst {
		groupRecord(t, fx, w.shop.ID, b.app, "ann@example.com", b.action, b.detail, t0.Add(time.Duration(i+1)*time.Minute))
	}

	head, rows := dashActorRows(t, dashGet(t, fx, w.c))
	if want := "<span>Last active</span><span>Who</span><span>Actions</span><span>Latest</span><span>Apps</span>"; !strings.Contains(head, want) {
		t.Errorf("Latest activity head: %s", head)
	}
	none := `<span class="rst-cell-mut">none</span>`
	want := []dashActorCells{
		{Who: "ann@example.com", Actions: groupActions(t, fx, "ann@example.com"), Latest: "shipped and promoted v7 to canary/eu (cli)", Apps: `<span><a href="` + opAppHref(w.shop.Sqid, "shop") + `">shop</a> and 1 more</span>`},
		{Who: "ben@example.com", Actions: groupActions(t, fx, "ben@example.com"), Latest: "Renamed notes", Apps: `<span><a href="` + opAppHref(w.notes.Sqid, "notes") + `">notes</a></span>`},
		{Who: "cat@example.com", Actions: "1 action", Latest: "Signed in", Apps: none},
		{Who: "paul@keymail.dev", Actions: "1 action", Latest: "Signed in for the first time", Apps: none},
	}
	if want[0].Actions != "13 actions" {
		t.Errorf("ann has %s, want the burst's ten and the world's three", want[0].Actions)
	}
	if !slices.Equal(rows, want) {
		t.Errorf("Latest activity =\n%+v\nwant\n%+v", rows, want)
	}
	for _, r := range rows {
		if strings.Contains(r.Apps, `href="/a/"`) {
			t.Errorf("%s: the Apps cell links to /a/: %s", r.Who, r.Apps)
		}
	}

	// Eleven more people, each newer than ann: the ten newest show.
	for i := 0; i < 11; i++ {
		groupRecord(t, fx, 0, "", fmt.Sprintf("p%02d@example.com", i), "signin", "Signed in", t0.Add(time.Hour))
	}
	_, rows = dashActorRows(t, dashGet(t, fx, w.c))
	if len(rows) != dashActivityPeople {
		t.Fatalf("%d people in Latest activity, want %d", len(rows), dashActivityPeople)
	}
	for i, r := range rows {
		if want := fmt.Sprintf("p%02d@example.com", 10-i); r.Who != want {
			t.Errorf("row %d is %s, want %s", i, r.Who, want)
		}
	}
}

// TestActivityFoldsBursts: on Activity, ann's run of rows on shop, each
// within ten minutes of the one above it, is one line timed at its newest,
// opening onto the rows; her row eleven minutes before the run stays its
// own line. Ben and cat, interleaved, never fold together. Two sign-ins in
// a row with no app fold with no app named. Filters apply first: ben's
// rows fold once cat's are filtered away, and cat's on shop once the
// account filter drops ben's.
func TestActivityFoldsBursts(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	t0 := w.now.Add(time.Minute)
	ann := func(what string, at time.Duration) {
		groupRecord(t, fx, w.shop.ID, "shop", "ann@example.com", "env-set", what, t0.Add(at))
	}
	ann("Early", 0)
	ann("Burst 1", 11*time.Minute)
	ann("Burst 2", 16*time.Minute)
	ann("Burst 3", 21*time.Minute)
	ann("Burst 4", 26*time.Minute)
	groupRecord(t, fx, w.notes.ID, "notes", "ben@example.com", "rename", "Ben 1", t0.Add(27*time.Minute))
	groupRecord(t, fx, w.shop.ID, "shop", "cat@example.com", "rename", "Cat 1", t0.Add(27*time.Minute))
	groupRecord(t, fx, w.notes.ID, "notes", "ben@example.com", "rename", "Ben 2", t0.Add(28*time.Minute))
	groupRecord(t, fx, w.shop.ID, "shop", "cat@example.com", "rename", "Cat 2", t0.Add(28*time.Minute))
	groupRecord(t, fx, 0, "", "cat@example.com", "signin", "Signed in", t0.Add(30*time.Minute))
	groupRecord(t, fx, 0, "", "cat@example.com", "signin", "Signed in", t0.Add(31*time.Minute))

	lines := feedLines(t, peopleGet(t, fx, w.c, "/fleet/activity"))
	want := []string{
		"cat@example.com: 2 actions [Signed in, Signed in]",
		"cat@example.com: Cat 2",
		"ben@example.com: Ben 2",
		"cat@example.com: Cat 1",
		"ben@example.com: Ben 1",
		"ann@example.com: 4 actions on shop [Burst 4, Burst 3, Burst 2, Burst 1]",
		"ann@example.com: Early",
		"ann@example.com: Invited dan@example.com",
	}
	if got := lineSummary(lines); len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("Activity =\n%s\nwant it to start\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	none := `<span class="rst-cell-mut">none</span>`
	if l := lines[0]; l.App != none || l.Account != none || l.Title != groupTitle(t0.Add(31*time.Minute)) {
		t.Errorf("the sign-ins' fold = %+v, want no app or account, timed at the newest", l)
	}
	shopLink := `<a href="` + opAccountHref(w.shop.Sqid) + `">shop</a>`
	if l := lines[5]; l.App != "<span>shop</span>" || l.Account != shopLink || l.WhoHref != "/fleet/people/ann@example.com" ||
		l.Title != groupTitle(t0.Add(26*time.Minute)) {
		t.Errorf("ann's fold = %+v, want shop's, linking ann, timed at Burst 4", l)
	}

	// A person filter: ben's two rows are now a run.
	got := lineSummary(feedLines(t, peopleGet(t, fx, w.c, "/fleet/activity?who=ben@example.com")))
	if want := []string{"ben@example.com: 2 actions on notes [Ben 2, Ben 1]", "ben@example.com: Made v1 live"}; len(got) < 2 || !slices.Equal(got[:2], want) {
		t.Errorf("ben's Activity = %q, want %q", got, want)
	}
	// An account filter: cat's two on shop are now a run, and ann's burst
	// still folds.
	got = lineSummary(feedLines(t, peopleGet(t, fx, w.c, "/fleet/activity?account="+w.shop.Sqid)))
	want = []string{
		"cat@example.com: 2 actions on shop [Cat 2, Cat 1]",
		"ann@example.com: 4 actions on shop [Burst 4, Burst 3, Burst 2, Burst 1]",
		"ann@example.com: Early",
	}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Errorf("shop's Activity =\n%s\nwant it to start\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A kind filter: the sign-ins alone, cat's two folded.
	got = lineSummary(feedLines(t, peopleGet(t, fx, w.c, "/fleet/activity?kind=signins")))
	if len(got) == 0 || got[0] != "cat@example.com: 2 actions [Signed in, Signed in]" {
		t.Errorf("the sign-ins = %q, want cat's two folded first", got)
	}
	for _, l := range got {
		if strings.Contains(l, "Burst") || strings.Contains(l, "Ben") {
			t.Errorf("the sign-ins kind shows %q", l)
		}
	}
}

// TestActivityFoldsWithinThePage: a burst longer than a page folds within
// each page, and paging stays on the stored rows' ids: page one is one
// line of fifty, Older starts after its fiftieth row, and page two folds
// the burst's other five.
func TestActivityFoldsWithinThePage(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	t0 := w.now.Add(time.Minute)
	for i := 0; i < 55; i++ {
		groupRecord(t, fx, w.shop.ID, "shop", "ann@example.com", "env-set", fmt.Sprintf("Set variable %02d", i), t0.Add(time.Duration(i)*time.Minute))
	}
	ids, details := feedAudit(t, fx, "")

	body := peopleGet(t, fx, w.c, "/fleet/activity")
	lines := feedLines(t, body)
	if len(lines) != 1 || !lines[0].Fold || lines[0].What != "50 actions on shop" {
		t.Fatalf("page one = %q, want one fold of fifty", lineSummary(lines))
	}
	if got := strings.Join(lineWhats(lines[0].Inner), "|"); got != strings.Join(details[:feedPageSize], "|") {
		t.Errorf("page one's fold is not the newest fifty rows:\n got %s", got)
	}
	older := feedPagerLink(body, "Older")
	if want := "/fleet/activity?before=" + strconv.FormatInt(ids[feedPageSize-1], 10); older != want {
		t.Fatalf("Older = %q, want %q", older, want)
	}
	body = peopleGet(t, fx, w.c, older)
	lines = feedLines(t, body)
	if len(lines) == 0 || !lines[0].Fold || lines[0].What != "5 actions on shop" ||
		strings.Join(lineWhats(lines[0].Inner), "|") != strings.Join(details[feedPageSize:feedPageSize+5], "|") {
		t.Fatalf("page two = %q, want the burst's other five folded first", lineSummary(lines))
	}
	if got := feedPagerLink(body, "Newest"); got != "/fleet/activity" {
		t.Errorf("page two's Newest = %q", got)
	}
}

// TestShipAndPromoteMergeThroughTheDoors: a ship and a promote made
// through the real CLI doors show as one row on Activity, the dashboard
// and the person page, and neither stored row shows on its own. The
// stored rows are unchanged.
func TestShipAndPromoteMergeThroughTheDoors(t *testing.T) {
	fx := newConsoleFixture(t)
	liftShipBudget(fx)
	c := signInOperator(t, fx)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-group-merge")
	if status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/titogo/releases", token,
		[]shipPart{metaPart(t, "abc1234", "binary"), {name: "linux-arm64", body: randomBytes(t, 256)}}); status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, out)
	}
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "abc1234", "channel": "canary/x"}, token); status != http.StatusOK {
		t.Fatalf("promote = %d %v", status, out)
	}
	_, stored := feedAudit(t, fx, "action IN ('ship', 'promote')")
	if want := []string{"promoted abc1234 to canary/x (cli)", "shipped abc1234 (cli)"}; !slices.Equal(stored, want) {
		t.Fatalf("stored rows = %q, want %q", stored, want)
	}

	merged := "<span co-clip>shipped and promoted abc1234 to canary/x (cli)</span>"
	for path, body := range map[string]string{
		"/fleet/activity":                peopleGet(t, fx, c, "/fleet/activity"),
		"/fleet":                         dashGet(t, fx, c),
		"/fleet/people/paul@keymail.dev": personGet(t, fx, c, "paul@keymail.dev"),
	} {
		if strings.Count(body, merged) != 1 {
			t.Errorf("%s does not show the ship and promote as one row", path)
		}
		for _, s := range stored {
			if strings.Contains(body, ">"+s+"<") {
				t.Errorf("%s shows %q on its own", path, s)
			}
		}
	}
	_, rows := dashActorRows(t, dashGet(t, fx, c))
	if len(rows) == 0 || rows[0].Who != "paul@keymail.dev" || rows[0].Latest != "shipped and promoted abc1234 to canary/x (cli)" {
		t.Errorf("the dashboard's first row = %+v, want paul's merged deploy", rows)
	}
}

// TestShipAndPromoteMergeOnlyTheSameBuild: the merge needs the same
// build, actor, account and app, the ship no more than ten minutes before
// the promote, and both rows in the shape the CLI doors store. Each case
// is thirty minutes from the next, so none merges or folds with another.
func TestShipAndPromoteMergeOnlyTheSameBuild(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	groupCart(t, fx, w)
	type row struct{ app, who, action, detail string }
	ann := "ann@example.com"
	// The cases that merge come last, so that they are among the twenty
	// rows of ann's the person page shows.
	cases := []struct {
		name       string
		ship, prom row
		gap        time.Duration
		merged     string // "" when the two stay apart
	}{
		{"another build", row{"shop", ann, "ship", "shipped v4 (cli)"}, row{"shop", ann, "promote", "promoted v5 to canary/x (cli)"},
			time.Minute, ""},
		{"another actor", row{"shop", "cat@example.com", "ship", "shipped v6 (cli)"}, row{"shop", ann, "promote", "promoted v6 to canary/x (cli)"},
			time.Minute, ""},
		{"another app", row{"cart", ann, "ship", "shipped v7 (cli)"}, row{"shop", ann, "promote", "promoted v7 to canary/x (cli)"},
			time.Minute, ""},
		{"eleven minutes", row{"shop", ann, "ship", "shipped v8 (cli)"}, row{"shop", ann, "promote", "promoted v8 to canary/x (cli)"},
			11 * time.Minute, ""},
		{"no source on the ship", row{"shop", ann, "ship", "shipped v9"}, row{"shop", ann, "promote", "promoted v9 to canary/x (cli)"},
			time.Minute, ""},
		{"a console promote", row{"shop", ann, "ship", "shipped v10 (cli)"}, row{"shop", ann, "promote", "promoted v10 to canary/x"},
			time.Minute, ""},
		{"a confirmed proposal", row{"shop", ann, "ship", "shipped v11 (cli)"}, row{"shop", ann, "promote", "promoted v11 to production (proposed by cat@example.com, 2 confirmations)"},
			time.Minute, ""},
		{"no channel", row{"shop", ann, "ship", "shipped v12 (cli)"}, row{"shop", ann, "promote", "promoted v12 to  (cli)"},
			time.Minute, ""},
		{"an unclosed source", row{"shop", ann, "ship", "shipped v13 (cli"}, row{"shop", ann, "promote", "promoted v13 to canary/x (cli)"},
			time.Minute, ""},
		{"same build", row{"shop", ann, "ship", "shipped v1 (cli)"}, row{"shop", ann, "promote", "promoted v1 to canary/x (cli)"},
			9 * time.Minute, "shipped and promoted v1 to canary/x (cli)"},
		{"ten minutes exactly", row{"shop", ann, "ship", "shipped v2 (cli)"}, row{"shop", ann, "promote", "promoted v2 to canary/x (cli)"},
			10 * time.Minute, "shipped and promoted v2 to canary/x (cli)"},
		{"rootfs", row{"shop", ann, "ship", "shipped v3 (cli, rootfs)"}, row{"shop", ann, "promote", "promoted v3 to stable (cli)"},
			time.Minute, "shipped and promoted v3 to stable (cli, rootfs)"},
	}
	base := w.now.Add(time.Hour)
	for i, c := range cases {
		at := base.Add(time.Duration(i) * 30 * time.Minute)
		groupRecord(t, fx, w.shop.ID, c.ship.app, c.ship.who, c.ship.action, c.ship.detail, at)
		groupRecord(t, fx, w.shop.ID, c.prom.app, c.prom.who, c.prom.action, c.prom.detail, at.Add(c.gap))
	}
	pages := map[string]string{
		"/fleet/activity":               peopleGet(t, fx, w.c, "/fleet/activity"),
		"/fleet/people/ann@example.com": personGet(t, fx, w.c, "ann@example.com"),
	}
	for _, c := range cases {
		for path, body := range pages {
			if path != "/fleet/activity" && c.merged == "" {
				continue // the person page holds only ann's newest twenty
			}
			shows := func(what string) bool {
				return strings.Contains(body, ">"+html.EscapeString(what)+"<") || strings.Contains(body, `title="`+html.EscapeString(what)+`"`)
			}
			if c.merged != "" {
				if !shows(c.merged) || shows(c.ship.detail) || shows(c.prom.detail) {
					t.Errorf("%s, %s: want one row %q in place of both", c.name, path, c.merged)
				}
				continue
			}
			if !shows(c.prom.detail) {
				t.Errorf("%s, %s: the promote %q does not show on its own", c.name, path, c.prom.detail)
			}
			if !shows(c.ship.detail) {
				t.Errorf("%s, %s: the ship %q does not show on its own", c.name, path, c.ship.detail)
			}
			if strings.Contains(body, "shipped and promoted "+strings.Fields(strings.TrimPrefix(c.prom.detail, "promoted "))[0]+" ") {
				t.Errorf("%s, %s: the two merged", c.name, path)
			}
		}
	}
	// The dashboard's Latest reads the same rule: ann's latest is the
	// last case's merged row.
	_, rows := dashActorRows(t, dashGet(t, fx, w.c))
	if len(rows) == 0 || rows[0].Who != ann || rows[0].Latest != "shipped and promoted v3 to stable (cli, rootfs)" {
		t.Errorf("the dashboard's first row = %+v, want ann's merged rootfs deploy", rows)
	}

	// A merged row counts as two actions in a burst: a config change, then
	// the ship and promote, a minute apart each.
	at := base.Add(time.Duration(len(cases)) * 30 * time.Minute)
	groupRecord(t, fx, w.shop.ID, "shop", ann, "env-set", "Set FOO", at)
	groupRecord(t, fx, w.shop.ID, "shop", ann, "ship", "shipped v20 (cli)", at.Add(time.Minute))
	groupRecord(t, fx, w.shop.ID, "shop", ann, "promote", "promoted v20 to canary/x (cli)", at.Add(2*time.Minute))
	lines := feedLines(t, peopleGet(t, fx, w.c, "/fleet/activity"))
	want := "ann@example.com: 3 actions on shop [shipped and promoted v20 to canary/x (cli), Set FOO]"
	if got := lineSummary(lines); len(got) == 0 || got[0] != want {
		t.Errorf("Activity starts %q, want %q", got, want)
	}

	// The burst is judged on the stored rows' gaps, not the merged line's
	// time (Astra, whole-branch round 1, P2): a config change, a ship nine
	// minutes later and its promote nine minutes after that are one burst,
	// although the promote is 18 minutes after the config change.
	at = at.Add(30 * time.Minute)
	groupRecord(t, fx, w.shop.ID, "shop", ann, "env-set", "Set BAR", at)
	groupRecord(t, fx, w.shop.ID, "shop", ann, "ship", "shipped v21 (cli)", at.Add(9*time.Minute))
	groupRecord(t, fx, w.shop.ID, "shop", ann, "promote", "promoted v21 to canary/x (cli)", at.Add(18*time.Minute))
	lines = feedLines(t, peopleGet(t, fx, w.c, "/fleet/activity"))
	want = "ann@example.com: 3 actions on shop [shipped and promoted v21 to canary/x (cli), Set BAR]"
	if got := lineSummary(lines); len(got) == 0 || got[0] != want {
		t.Errorf("nine-minute gaps around a merge: Activity starts %q, want %q", got, want)
	}
}

// TestActivityMergeReadsOnlyTheStoredShapes: not acceptance, the parsers'
// edges.
func TestActivityMergeReadsOnlyTheStoredShapes(t *testing.T) {
	for _, c := range []struct {
		detail string
		ok     bool
	}{
		{"shipped v1 (cli)", true},
		{"shipped v1 (cli, rootfs)", true},
		{"shipped v1", false},
		{"shipped  (cli)", false},
		{"shipped v1 (web)", false},
		{"shipped v1 v2 (cli)", false},
		{"Shipped v1 (cli)", false},
	} {
		if _, _, ok := activityParseShip(FeedRow{Action: "ship", Detail: c.detail}); ok != c.ok {
			t.Errorf("ship %q: ok = %v, want %v", c.detail, ok, c.ok)
		}
	}
	if _, _, ok := activityParseShip(FeedRow{Action: "promote", Detail: "shipped v1 (cli)"}); ok {
		t.Error("a ship sentence on another action reads as a ship")
	}
	for _, c := range []struct {
		detail string
		ok     bool
	}{
		{"promoted v1 to canary/x (cli)", true},
		{"promoted v1 to canary/x", false},
		{"promoted v1 to canary/x (cli) again", false},
		{"promoted v1 v2 to canary/x (cli)", false},
		{"promoted to canary/x (cli)", false},
		{"promoted v1 to production (proposed by a@example.com, 2 confirmations)", false},
		{"Made v1 live", false},
	} {
		if _, _, ok := activityParsePromote(FeedRow{Action: "promote", Detail: c.detail}); ok != c.ok {
			t.Errorf("promote %q: ok = %v, want %v", c.detail, ok, c.ok)
		}
	}
}
