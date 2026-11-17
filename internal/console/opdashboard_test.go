package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/status"
)

// The dashboard at /fleet (opdashboard.go, templates/ops_dashboard.html).

// opFleetKey is the fleet summary's key in the deployment bucket.
const opFleetKey = "status/fleet.json"

// operatorWorld is what seedOperatorWorld seeded that the tests name.
type operatorWorld struct {
	c           *http.Client
	shop, notes *Account
	now         time.Time // the console's clock (opNow) from the seeding on
}

// opWorldClock is the latest UTC midday at or before the wall clock: a fixed
// clock for seedOperatorWorld, so that "today" (since UTC midnight) holds
// every row seeded seconds before it, whatever the hour the test runs.
func opWorldClock() time.Time {
	wall := time.Now()
	noon := opMidnight(wall).Add(12 * time.Hour)
	if noon.After(wall) {
		noon = noon.Add(-24 * time.Hour)
	}
	return noon
}

// seedOperatorWorld signs Paul in as an operator and a store operator and
// seeds the world the operator pages show (shared with Tasks 10, 11 and 14),
// on one fixed clock at midday UTC (opWorldClock), set as the console's
// opNow, so the seeding and every request read the same "now":
//
//   - eight people under example.com, joined over 30 days: two today, the
//     rest 2, 5, 9, 21, 25 and 29 days ago, none 10 to 20 days ago; three of
//     them seen today. Paul joined 45 days ago, outside the chart.
//   - accounts shop (ann, with cat a member) and notes (ben), minted the way
//     the console mints them, each with an app of its name;
//   - activity: a promote today on each app, a sign-in, an invite;
//   - the two boxes of seedHostBoxes (ada-stargazing fresh, grace-kayaking
//     dark for an hour);
//   - box-1 publishing disk firing, read by one alert pass, and a stale
//     alert_seen firing row for a cleared box-2/mem (history, not state);
//   - a failed run of StartEconomicsPass, and one pending storage
//     application.
func seedOperatorWorld(t *testing.T, fx *consoleFixture) operatorWorld {
	t.Helper()
	ctx := context.Background()
	c := signInOperator(t, fx)
	now := opWorldClock()
	fx.srv.opNow = func() time.Time { return now }
	if _, err := fx.st.db.Exec(`UPDATE users SET created_at = ? WHERE address = ?`,
		now.Add(-45*24*time.Hour).Unix(), "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	people := []struct {
		addr   string
		joined time.Time
		seen   bool
	}{
		{"ann@example.com", now.Add(-10 * time.Second), true},
		{"ben@example.com", now.Add(-20 * time.Second), true},
		{"cat@example.com", now.Add(-2 * day), true},
		{"dan@example.com", now.Add(-5 * day), false},
		{"eve@example.com", now.Add(-9 * day), false},
		{"fay@example.com", now.Add(-21 * day), false},
		{"gus@example.com", now.Add(-25 * day), false},
		{"hal@example.com", now.Add(-29 * day), false},
	}
	for _, p := range people {
		if _, err := fx.st.EnsureUser(p.addr, p.joined); err != nil {
			t.Fatal(err)
		}
		if p.seen {
			if err := fx.st.TouchLastSeen(context.Background(), p.addr, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	shop, err := fx.srv.mintAccount(ctx, "shop", "ann@example.com")
	if err != nil {
		t.Fatal(err)
	}
	notes, err := fx.srv.mintAccount(ctx, "notes", "ben@example.com")
	if err != nil {
		t.Fatal(err)
	}
	// Minted on the wall clock; created on the world's, like everything
	// else it seeds.
	for _, a := range []*Account{shop, notes} {
		if _, err := fx.st.db.Exec(`UPDATE accounts SET created_at = ? WHERE id = ?`, now.Unix(), a.ID); err != nil {
			t.Fatal(err)
		}
		a.CreatedAt = time.Unix(now.Unix(), 0)
	}
	if err := fx.st.AddMember(shop.ID, "cat@example.com", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	for _, a := range []struct {
		acct      *Account
		app, user string
	}{{shop, "shop", "ann@example.com"}, {notes, "notes", "ben@example.com"}} {
		if _, err := fx.st.CreateAppIn(a.acct.ID, a.app, a.user, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []struct {
		acct          int64
		app, who, act string
		detail        string
	}{
		{shop.ID, "shop", "ann@example.com", "promote", "Made v2 live"},
		{notes.ID, "notes", "ben@example.com", "promote", "Made v1 live"},
		{0, "", "cat@example.com", "signin", "Signed in"},
		{shop.ID, "", "ann@example.com", "invite-sent", "Invited dan@example.com"},
	} {
		if err := fx.st.RecordActivity(r.acct, r.app, r.who, Activity{Action: r.act, Detail: r.detail}, now.Add(-5*time.Second)); err != nil {
			t.Fatal(err)
		}
	}

	seedHostBoxesAt(t, fx, now)

	publishAlert(t, fx.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, Value: 0.95, FiredAt: alertNowFiredAt}))
	if err := fx.srv.alertEnginePass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetAlertSeen("box-2", "mem", "paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}

	_ = fx.srv.jobs.Run(ctx, "StartEconomicsPass", func(context.Context) error {
		return errors.New("could not read usage for 24 Oct")
	})
	// newPerfFixture has already seeded this one pending application.
	if _, _, err := fx.rel.Get(ctx, objstore.EntitlementKey(fx.sqid)); err != nil {
		putEntitlement(t, fx, fx.sqid, &objstore.Entitlement{Applied: &objstore.Applied{By: "paul@keymail.dev", At: now, Note: "for uploads"}})
	}
	return operatorWorld{c: c, shop: shop, notes: notes, now: now}
}

// dashGet is GET /fleet as c, which must answer 200.
func dashGet(t *testing.T, fx *consoleFixture, c *http.Client) string {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+"/fleet")
	if status != http.StatusOK {
		t.Fatalf("/fleet = %d:\n%s", status, body)
	}
	return body
}

// dashCut is body from the first start to the first end after it (or the
// end of body); it fails the test when start is absent.
func dashCut(t *testing.T, body, start, end string) string {
	t.Helper()
	i := strings.Index(body, start)
	if i < 0 {
		t.Fatalf("no %q in:\n%s", start, body)
	}
	rest := body[i:]
	if j := strings.Index(rest[len(start):], end); j >= 0 {
		return rest[:len(start)+j]
	}
	return rest
}

// dashCallout is the needs-attention callout.
func dashCallout(t *testing.T, body string) string {
	t.Helper()
	return dashCut(t, body, "<div rst-callout", "<div rst-stats")
}

var dashItem = regexp.MustCompile(`(?s)<li>(.*?)</li>`)

// dashItems is the callout's list items.
func dashItems(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	for _, m := range dashItem.FindAllStringSubmatch(dashCallout(t, body), -1) {
		out = append(out, m[1])
	}
	return out
}

// dashSection is a section from its <h2> to the next section head.
func dashSection(t *testing.T, body, h2 string) string {
	t.Helper()
	return dashCut(t, body, "<h2>"+h2+"</h2>", "<div rst-box-head")
}

// dashRows is a list section's rows, the head row first.
func dashRows(section string) []string {
	parts := strings.Split(section, "<div rst-lrow")
	if len(parts) < 2 {
		return nil
	}
	return parts[1:]
}

// TestAttentionItemsEachCondition: not acceptance, table-driven over
// attentionItems, the callout's rule.
func TestAttentionItemsEachCondition(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	fresh := &status.Fleet{GeneratedAt: now.Add(-time.Minute)}
	one, three := 1, 3
	silent := dashBox{Label: "box-1", Status: opPill{Label: "Silent", Tone: "negative"}}
	healthy := dashBox{Label: "box-2", Status: opPill{Label: "Healthy", Tone: "positive"}}
	staleFleet := &status.Fleet{GeneratedAt: now.Add(-time.Minute), Boxes: []status.FleetBox{{Label: "box-2", Stale: true}}}
	down := &status.Fleet{GeneratedAt: now.Add(-time.Minute)}
	down.Services = append(down.Services, struct {
		Name string `json:"name"`
		Up   bool   `json:"up"`
	}{Name: "relay", Up: false}, struct {
		Name string `json:"name"`
		Up   bool   `json:"up"`
	}{Name: "edge", Up: true})
	for _, tc := range []struct {
		name  string
		in    attentionInput
		want  []attentionItem
		tone  string
		title string
	}{
		{"nothing wrong", attentionInput{Fleet: fresh, Boxes: []dashBox{healthy}, Now: now, AlertsKnown: true}, nil, "positive", "Everything is running."},
		{"a silent box", attentionInput{Fleet: fresh, Boxes: []dashBox{silent, healthy}, Now: now},
			[]attentionItem{{Lead: "Box ", Code: "box-1", Tail: " has stopped reporting.", Href: "/fleet/boxes#box-box-1", Link: "Boxes"}}, "warning", "1 thing needs attention"},
		{"fleet.json's stale flag alone", attentionInput{Fleet: staleFleet, Boxes: []dashBox{healthy}, Now: now}, nil, "positive", "Everything is running."},
		{"an old summary", attentionInput{Fleet: &status.Fleet{GeneratedAt: now.Add(-20 * time.Minute)}, Now: now},
			[]attentionItem{{Lead: "The fleet summary is 20m old. Box readings may be out of date.", Href: "/fleet/boxes", Link: "Boxes"}}, "warning", "1 thing needs attention"},
		{"a read failure", attentionInput{FleetErr: errors.New("403"), Now: now},
			[]attentionItem{{Lead: "Could not read the fleet summary."}}, "warning", "1 thing needs attention"},
		{"a down service", attentionInput{Fleet: down, Now: now},
			[]attentionItem{{Code: "relay", Tail: " is down.", Href: "/fleet/boxes", Link: "Boxes"}}, "negative", "1 thing needs attention"},
		{"a firing alert", attentionInput{Fleet: fresh, Now: now, AlertsKnown: true, Alerts: []FiringAlert{{Box: "box-1", Rule: "disk"}}},
			[]attentionItem{{Lead: "Alert ", Code: "disk", Tail: " is firing on box-1.", Href: "/fleet/metrics", Link: "Metrics"}}, "warning", "1 thing needs attention"},
		{"alerts not known yet", attentionInput{Fleet: fresh, Now: now, Alerts: []FiringAlert{{Box: "box-1", Rule: "disk"}}}, nil, "positive", "Everything is running."},
		{"one storage request", attentionInput{Fleet: fresh, Now: now, StorePending: &one},
			[]attentionItem{{Lead: "1 storage request is waiting for approval.", Href: "/fleet/store", Link: "Storage requests"}}, "warning", "1 thing needs attention"},
		{"three storage requests", attentionInput{Fleet: fresh, Now: now, StorePending: &three},
			[]attentionItem{{Lead: "3 storage requests are waiting for approval.", Href: "/fleet/store", Link: "Storage requests"}}, "warning", "1 thing needs attention"},
		{"no storage count", attentionInput{Fleet: fresh, Now: now}, nil, "positive", "Everything is running."},
		{"a failed job", attentionInput{Fleet: fresh, Now: now, Jobs: []JobStatus{{Name: "StartEconomicsPass", State: JobFailed, Err: "x"}, {Name: "StartAlertEngine", State: JobOK}}},
			[]attentionItem{{Code: "Economics", Tail: " failed on its last run.", Href: "/fleet/boxes#jobs", Link: "Background jobs"}}, "warning", "1 thing needs attention"},
		{"no fleet.json yet", attentionInput{Now: now}, nil, "positive", "Everything is running."},
		{"two things", attentionInput{Fleet: down, Boxes: []dashBox{silent}, Now: now},
			[]attentionItem{
				{Lead: "Box ", Code: "box-1", Tail: " has stopped reporting.", Href: "/fleet/boxes#box-box-1", Link: "Boxes"},
				{Code: "relay", Tail: " is down.", Href: "/fleet/boxes", Link: "Boxes"},
			}, "negative", "2 things need attention"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, tone := attentionItems(tc.in)
			if fmt.Sprint(items) != fmt.Sprint(tc.want) || tone != tc.tone {
				t.Fatalf("items %+v tone %q, want %+v tone %q", items, tone, tc.want, tc.tone)
			}
			if got := (&dashView{Attention: items}).Title(); got != tc.title {
				t.Errorf("title %q, want %q", got, tc.title)
			}
		})
	}
}

// TestDashboardNeedsAttentionFromRealRows: on the seeded world the callout
// lists the dark box, the alert, the storage request and the failed job,
// each with its link; an operator who is not a store operator sees three.
func TestDashboardNeedsAttentionFromRealRows(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	body := dashGet(t, fx, w.c)
	callout := dashCallout(t, body)
	for _, want := range []string{`rst-tone="warning"`, "<strong>4 things need attention</strong>"} {
		if !strings.Contains(callout, want) {
			t.Errorf("the callout has no %s:\n%s", want, callout)
		}
	}
	want := []string{
		`Box <code>grace-kayaking</code> has stopped reporting. <a href="/fleet/boxes#box-grace-kayaking">Boxes</a>`,
		`Alert <code>disk</code> is firing on box-1. <a href="/fleet/metrics">Metrics</a>`,
		`1 storage request is waiting for approval. <a href="/fleet/store">Storage requests</a>`,
		`<code>Economics</code> failed on its last run. <a href="/fleet/boxes#jobs">Background jobs</a>`,
	}
	if got := dashItems(t, body); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("items:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	fx.srv.cfg.StoreOperators = nil
	body = dashGet(t, fx, w.c)
	if !strings.Contains(dashCallout(t, body), "<strong>3 things need attention</strong>") {
		t.Errorf("a non-store operator's callout:\n%s", dashCallout(t, body))
	}
	for _, it := range dashItems(t, body) {
		if strings.Contains(it, "storage") {
			t.Errorf("a non-store operator sees %q", it)
		}
	}
}

// TestDashboardIgnoresAlertHistory: the callout's alerts come from the
// projection, never alert_seen; before the first pass there are none.
func TestDashboardIgnoresAlertHistory(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	for _, it := range dashItems(t, dashGet(t, fx, w.c)) {
		if strings.Contains(it, "box-2") || strings.Contains(it, "mem") {
			t.Errorf("an item names the cleared alert: %s", it)
		}
	}

	fresh := newConsoleFixture(t)
	c := signInOperator(t, fresh)
	publishAlert(t, fresh.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, FiredAt: alertNowFiredAt}))
	if err := fresh.st.SetAlertSeen("box-1", "disk", "paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	for _, it := range dashItems(t, dashGet(t, fresh, c)) {
		if strings.Contains(it, "Alert ") {
			t.Errorf("an alert item before any pass: %s", it)
		}
	}
}

// TestDashboardAllClear: nothing wrong is a positive callout with no list.
func TestDashboardAllClear(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	callout := dashCallout(t, dashGet(t, fx, c))
	for _, want := range []string{`rst-tone="positive"`, "<strong>Everything is running.</strong>"} {
		if !strings.Contains(callout, want) {
			t.Errorf("the callout has no %s:\n%s", want, callout)
		}
	}
	if strings.Contains(callout, "<ul") {
		t.Errorf("an all-clear callout has a list:\n%s", callout)
	}
}

// dashStatOf is the stat band's cell labelled label.
func dashStatOf(t *testing.T, body, label string) string {
	t.Helper()
	return html.UnescapeString(dashCut(t, dashCut(t, body, "<div rst-stats", "<div rst-box-head"), "<span rst-stat-label>"+label+"</span>", "<div rst-stat"))
}

// TestDashboardCountsFromFixtureRows: the band's numbers are the seeded
// rows' counts.
func TestDashboardCountsFromFixtureRows(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	body := dashGet(t, fx, w.c)
	for label, wants := range map[string][]string{
		"People":                 {"<span rst-stat-num>9</span>", "<span rst-stat-note>4 active in the last 30 days</span>"},
		"New people this week":   {"<span rst-stat-num>4</span>", `<span rst-stat-delta rst-tone="positive">+3 from last week</span>`},
		"New accounts this week": {"<span rst-stat-delta"},
		"Apps":                   {`<span rst-stat-delta rst-tone="positive">+`},
		"Deploys today":          {"<span rst-stat-num>2</span>", "<span rst-stat-note>across 2 apps</span>"},
	} {
		cell := dashStatOf(t, body, label)
		for _, want := range wants {
			if !strings.Contains(cell, want) {
				t.Errorf("%s: no %s in %s", label, want, cell)
			}
		}
	}
	if !strings.Contains(body, `<div rst-stat="lead"><span rst-stat-label>People</span>`) {
		t.Error("People is not the lead stat")
	}
}

var (
	dashBarSpan = regexp.MustCompile(`<span co-bar co-h="(\d+)"></span>`)
	dashDayRow  = regexp.MustCompile(`<tr><td>([^<]+)</td><td>(\d+)</td></tr>`)
	dashCaption = "<caption>New people each day, last 30 days</caption>"
)

// TestDashboardSeriesHasThirtyDaysWithZerosFilled: 30 bars, oldest first;
// the hidden table says the same per day, zeros included.
func TestDashboardSeriesHasThirtyDaysWithZerosFilled(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	body := dashGet(t, fx, w.c)
	bars := dashBarSpan.FindAllStringSubmatch(body, -1)
	if len(bars) != 30 {
		t.Fatalf("%d bars, want 30", len(bars))
	}
	table := dashCut(t, body, dashCaption, "</table>")
	rows := dashDayRow.FindAllStringSubmatch(table, -1)
	if len(rows) != 30 {
		t.Fatalf("the hidden table has %d rows, want 30:\n%s", len(rows), table)
	}
	today := opMidnight(w.now)
	for k := 10; k <= 20; k++ {
		r := rows[29-k]
		if r[2] != "0" {
			t.Errorf("%d days ago (%s) says %s, want 0", k, r[1], r[2])
		}
	}
	if rows[29][1] != today.Format("2 Jan") || rows[29][2] != "2" {
		t.Errorf("the last row is %s %s, want today (%s) and 2", rows[29][1], rows[29][2], today.Format("2 Jan"))
	}
	tallest := 0
	for i, b := range bars {
		h, _ := strconv.Atoi(b[1])
		tallest = max(tallest, h)
		if rows[i][2] != "0" && h == 0 {
			t.Errorf("day %s has %s people and a co-h=0 bar", rows[i][1], rows[i][2])
		}
	}
	if tallest != 20 {
		t.Errorf("the tallest bar is co-h=%d, want 20", tallest)
	}
	axis := dashCut(t, body, "<div co-bars-axis", "</div>")
	if !strings.Contains(axis, "<span>"+rows[0][1]+"</span>") || !strings.Contains(axis, "<span>Today</span>") {
		t.Errorf("the axis is %s, want the first day and Today", axis)
	}
}

// TestAttentionAndBoxesAgreeAcrossTheFifteenMinuteLine: the Boxes rows and
// the callout judge a box by one clock (s.now()) in one pass. Direct seams,
// an injected clock; no claim about reads, since every GET reads again.
func TestAttentionAndBoxesAgreeAcrossTheFifteenMinuteLine(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	ctx := context.Background()
	t0 := time.Now().UTC().Truncate(time.Second)
	fx.srv.opNow = func() time.Time { return t0 }
	if err := status.WriteBox(ctx, fx.rel, status.Box{GeneratedAt: t0.Add(-14 * time.Minute), Label: "ada-stargazing", Region: "eu-west-1"}); err != nil {
		t.Fatal(err)
	}
	f, err := status.BuildFleet(ctx, fx.rel, nil, t0.Add(-2*time.Minute), status.SnapshotPeriod)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Boxes) != 1 || f.Boxes[0].Stale {
		t.Fatalf("fleet.json boxes = %+v, want ada-stargazing not stale", f.Boxes)
	}
	if err := status.PublishFleet(ctx, fx.rel, f); err != nil {
		t.Fatal(err)
	}
	// Present only in HostRows: written after fleet.json was built.
	if err := status.WriteBox(ctx, fx.rel, status.Box{GeneratedAt: t0.Add(-2 * time.Hour), Label: "grace-kayaking", Region: "eu-west-2"}); err != nil {
		t.Fatal(err)
	}
	boxRow := func(body, label string) string {
		t.Helper()
		for _, r := range dashRows(dashSection(t, body, "Boxes")) {
			if strings.Contains(r, ">"+label+"</a>") {
				return r
			}
		}
		t.Fatalf("no Boxes row for %s", label)
		return ""
	}
	item := func(label string) string {
		return `Box <code>` + label + `</code> has stopped reporting. <a href="/fleet/boxes#box-` + label + `">Boxes</a>`
	}

	body := dashGet(t, fx, c)
	if r := boxRow(body, "ada-stargazing"); !strings.Contains(r, ">Healthy</span>") {
		t.Errorf("at t0 the row is not Healthy: %s", r)
	}
	if r := boxRow(body, "grace-kayaking"); !strings.Contains(r, ">Silent</span>") {
		t.Errorf("the HostRows-only dark box is not Silent: %s", r)
	}
	items := strings.Join(dashItems(t, body), "\n")
	if strings.Contains(items, "ada-stargazing") || !strings.Contains(items, item("grace-kayaking")) {
		t.Errorf("at t0 the callout is:\n%s", items)
	}

	fx.srv.opNow = func() time.Time { return t0.Add(2 * time.Minute) }
	body = dashGet(t, fx, c)
	if r := boxRow(body, "ada-stargazing"); !strings.Contains(r, ">Silent</span>") {
		t.Errorf("at t0+2m the row is not Silent: %s", r)
	}
	items = strings.Join(dashItems(t, body), "\n")
	for _, label := range []string{"ada-stargazing", "grace-kayaking"} {
		if !strings.Contains(items, item(label)) {
			t.Errorf("at t0+2m the callout has no item for %s:\n%s", label, items)
		}
	}
	if !strings.Contains(dashCallout(t, body), `rst-tone="warning"`) {
		t.Errorf("at t0+2m the callout is not warning:\n%s", dashCallout(t, body))
	}
	if strings.Contains(items, "The fleet summary is") {
		t.Errorf("a 4-minute-old summary is called old:\n%s", items)
	}
}

// TestDashboardBoxStatuses: not acceptance, over dashBoxes. A box only
// fleet.json lists (box-5 to box-7) takes its status from FleetBox.Stale,
// then its load word, with no meter and no last report.
func TestDashboardBoxStatuses(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	word := func(s string) *string { return &s }
	mem := &status.BoxMetrics{MemTotalBytes: pi64(4 << 30), MemAvailBytes: pi64(1 << 30)}
	f := &status.Fleet{GeneratedAt: now.Add(-time.Minute), Boxes: []status.FleetBox{
		{Label: "box-1", Region: "eu-west-1", Load: word("comfortable")},
		{Label: "box-2", Region: "eu-west-1", Load: word("busy")},
		{Label: "box-3", Region: "eu-west-1", Load: word("critical")},
		{Label: "box-4", Region: "", Load: word("comfortable")},
		{Label: "box-5", Region: "eu-west-1", Load: word("comfortable")},
		{Label: "box-6", Region: "eu-west-1", Load: word("busy")},
		{Label: "box-7", Region: "eu-west-1", Load: word("busy"), Stale: true},
	}}
	hosts := []HostRow{
		{Label: "box-1", Region: "eu-west-1", LastSeen: now, Metrics: mem},
		{Label: "box-2", Region: "eu-west-1", LastSeen: now, Metrics: mem},
		{Label: "box-3", Region: "eu-west-1", LastSeen: now},
		{Label: "box-4", Region: "", LastSeen: now.Add(-time.Hour), Stale: true},
	}
	rows, stale := dashBoxes(f, hosts, now)
	if stale {
		t.Fatal("a one-minute-old summary is stale")
	}
	want := []struct {
		label, word, tone, region string
		meter                     bool
	}{
		{"box-1", "Healthy", "positive", "eu-west-1", true},
		{"box-2", "Busy", "warning", "eu-west-1", true},
		{"box-3", "Busy", "negative", "eu-west-1", false},
		{"box-4", "Silent", "negative", "unknown", false},
		{"box-5", "Healthy", "positive", "eu-west-1", false},
		{"box-6", "Busy", "warning", "eu-west-1", false},
		{"box-7", "Silent", "negative", "eu-west-1", false},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v", rows)
	}
	for i, w := range want {
		r := rows[i]
		if r.Label != w.label || r.Status.Label != w.word || r.Status.Tone != w.tone || r.Region != w.region || (r.Meter != nil) != w.meter {
			t.Errorf("row %d = %+v, want %+v", i, r, w)
		}
	}
	if rows[0].Meter.Percent != 75 || rows[0].Meter.Text != "75%" {
		t.Errorf("box-1's meter = %+v, want 75 and 75%%", rows[0].Meter)
	}
	for _, r := range rows[4:] {
		if !r.LastSeen.IsZero() {
			t.Errorf("%s, which only fleet.json lists, has a last report: %v", r.Label, r.LastSeen)
		}
	}
	// The callout follows the rows: only the silent ones have stopped
	// reporting, box-6 being busy is not an item.
	items, _ := attentionItems(attentionInput{Fleet: f, Boxes: rows, Now: now})
	var stopped []string
	for _, it := range items {
		if it.Lead == "Box " && it.Tail == " has stopped reporting." {
			stopped = append(stopped, it.Code)
		}
	}
	if !slices.Equal(stopped, []string{"box-4", "box-7"}) {
		t.Errorf("stopped-reporting items for %v, want box-4 and box-7: %+v", stopped, items)
	}

	old := *f
	old.GeneratedAt = now.Add(-16 * time.Minute)
	rows, stale = dashBoxes(&old, hosts, now)
	if !stale {
		t.Fatal("a 16-minute-old summary is not stale")
	}
	for _, r := range rows {
		if r.Status.Label != "Stale" {
			t.Errorf("%s is %q under an old summary, want Stale", r.Label, r.Status.Label)
		}
	}
}

// TestDashboardLatestActivityAndNewestPeople: Latest activity is one row
// per person, newest first, with their count, latest action and apps; and
// the newest five people with their first account.
func TestDashboardLatestActivityAndNewestPeople(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	// Six more of ann's: with the world's promote and invite, eight.
	for i := 0; i < 6; i++ {
		if err := fx.st.RecordActivity(w.shop.ID, "shop", "ann@example.com", Activity{Action: "rename", Detail: fmt.Sprintf("Change %d", i)}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	body := dashGet(t, fx, w.c)

	head, rows := dashActorRows(t, body)
	if want := "<span>Last active</span><span>Who</span><span>Actions</span><span>Latest</span><span>Apps</span>"; !strings.Contains(head, want) {
		t.Errorf("activity head: %s", head)
	}
	none := `<span class="rst-cell-mut">none</span>`
	actors := []dashActorCells{
		{Who: "ann@example.com", Actions: groupActions(t, fx, "ann@example.com"), Latest: "Change 5", Apps: "<span>shop</span>"},
		{Who: "cat@example.com", Actions: "1 action", Latest: "Signed in", Apps: none},
		{Who: "ben@example.com", Actions: groupActions(t, fx, "ben@example.com"), Latest: "Made v1 live", Apps: "<span>notes</span>"},
		{Who: "paul@keymail.dev", Actions: "1 action", Latest: "Signed in for the first time", Apps: none},
	}
	if actors[0].Actions != "9 actions" {
		t.Errorf("ann has %s, want these six and the world's three", actors[0].Actions)
	}
	if !slices.Equal(rows, actors) {
		t.Errorf("Latest activity =\n%+v\nwant\n%+v", rows, actors)
	}

	people := dashRows(dashSection(t, body, "Newest people"))
	want := [][2]string{
		{"ann@example.com", "<span>shop</span>"},
		{"ben@example.com", "<span>notes</span>"},
		{"cat@example.com", "<span>shop</span>"},
		{"dan@example.com", `<span class="rst-cell-mut">none</span>`},
		{"eve@example.com", `<span class="rst-cell-mut">none</span>`},
	}
	if len(people) != len(want)+1 {
		t.Fatalf("%d people rows, want 5:\n%s", len(people)-1, dashSection(t, body, "Newest people"))
	}
	if !strings.Contains(people[0], "<span>Person</span><span>Account</span><span>Joined</span><span>Apps</span>") {
		t.Errorf("people head: %s", people[0])
	}
	for i, w := range want {
		r := people[i+1]
		if !strings.Contains(r, `<a class="rst-nm" href="/fleet/people/`+w[0]+`">`+w[0]+`</a>`) || !strings.Contains(r, w[1]) {
			t.Errorf("people row %d = %s, want %s with %s", i+1, r, w[0], w[1])
		}
	}
	if !strings.Contains(dashCut(t, body, "<h2>Newest people</h2>", "</div>"), `<a rst-btn="ghost" href="/fleet/people">All people</a>`) {
		t.Error("Newest people has no All people link")
	}
	if !strings.Contains(dashCut(t, body, "<h2>Latest activity</h2>", "</div>"), `<a rst-btn="ghost" href="/fleet/activity">All activity</a>`) {
		t.Error("Latest activity has no All activity link")
	}
}

// TestDashboardEmptyLists: a deployment nobody has used shows the empty
// lines, not empty cards.
func TestDashboardEmptyLists(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	if _, err := fx.st.db.Exec(`DELETE FROM audit`); err != nil {
		t.Fatal(err)
	}
	body := dashGet(t, fx, c)
	for _, want := range []string{"Nothing has happened yet.", "No box has published a reading yet."} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q in:\n%s", want, body)
		}
	}
}

// TestDashboardReadFailuresDegrade: a refused fleet.json read is a callout
// item; a refused box listing is a callout item linking to Boxes and
// OPS-154 in place of the Boxes rows, never a Healthy pill or an all-clear;
// neither is a 500.
func TestDashboardReadFailuresDegrade(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInOperator(t, fx)
	rec := recordS3(lat, func(q s3Req) bool { return q.Key == opFleetKey })
	body := dashGet(t, fx, c)
	if rec.touching(opFleetKey) == 0 {
		t.Fatal("the view never read status/fleet.json")
	}
	if !strings.Contains(strings.Join(dashItems(t, body), "\n"), "Could not read the fleet summary.") {
		t.Errorf("no read-failure item:\n%s", dashCallout(t, body))
	}

	rec = recordS3(lat, func(q s3Req) bool { return q.Key == "" && strings.HasPrefix(q.Prefix, "status/boxes/") })
	body = dashGet(t, fx, c)
	if rec.listings("status/boxes/") == 0 {
		t.Fatal("the view never listed status/boxes/")
	}
	boxes := dashSection(t, body, "Boxes")
	if !strings.Contains(boxes, `<p rst-empty-body>Could not read the box reports.</p>`) {
		t.Errorf("with the listing refused the Boxes section does not say so:\n%s", boxes)
	}
	if rows := dashRows(boxes); len(rows) != 0 {
		t.Errorf("with the listing refused the Boxes section shows %d rows:\n%s", len(rows), boxes)
	}
	if strings.Contains(body, `rst-tone="positive">Healthy</span>`) {
		t.Errorf("a box shows Healthy though its report could not be read:\n%s", boxes)
	}
	want := `Could not read the box reports. <a href="/fleet/boxes">Boxes</a>`
	if !slices.Contains(dashItems(t, body), want) {
		t.Errorf("no callout item %q:\n%s", want, dashCallout(t, body))
	}
	if strings.Contains(dashCallout(t, body), "Everything is running.") {
		t.Errorf("the callout is all-clear with the box reports unread:\n%s", dashCallout(t, body))
	}
}

// TestIncompleteBoxReportsAreNeverAllClear: a listed box report that cannot
// be read (a refused GET) or parsed (corrupt JSON), for a box fleet.json
// does not list yet, must not vanish into an all-clear. The dashboard and
// Boxes keep the rows they read and say OPS-154 above them, and the
// callout carries its item. Failures injected at the S3 fake. (The
// fixture's one other item is its waiting storage request, so the
// all-clear rule itself is pinned over attentionItems first.)
func TestIncompleteBoxReportsAreNeverAllClear(t *testing.T) {
	const newKey, badKey = "status/boxes/box-new.json", "status/boxes/box-bad.json"
	want := `Could not read the box reports. <a href="/fleet/boxes">Boxes</a>`
	if items, tone := attentionItems(attentionInput{HostsIncomplete: true, Now: time.Now()}); len(items) != 1 || items[0].Lead != opHostsUnread || tone != "warning" {
		t.Fatalf("an incomplete read alone gives %+v (%s), want the OPS-154 item and warning", items, tone)
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, fx *consoleFixture)
		fail  func(q s3Req) bool
	}{
		{"refused GET", func(t *testing.T, fx *consoleFixture) {
			if err := status.WriteBox(context.Background(), fx.rel, status.Box{GeneratedAt: time.Now(), Label: "box-new", Region: "eu-west-1"}); err != nil {
				t.Fatal(err)
			}
		}, func(q s3Req) bool { return q.Method == http.MethodGet && q.Key == newKey }},
		{"corrupt JSON", func(t *testing.T, fx *consoleFixture) {
			if _, err := fx.rel.Put(context.Background(), badKey, []byte("{not json"), ""); err != nil {
				t.Fatal(err)
			}
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, lat := newPerfFixture(t)
			c := signInOperator(t, fx)
			if body := dashGet(t, fx, c); slices.Contains(dashItems(t, body), want) {
				t.Fatalf("the fixture's dashboard has the OPS-154 item to begin with:\n%s", dashCallout(t, body))
			}
			tc.setup(t, fx)
			rec := recordS3(lat, tc.fail)

			body := dashGet(t, fx, c)
			if rec.touching(newKey)+rec.touching(badKey) == 0 {
				t.Fatalf("the view never read the new report: %+v", rec.all())
			}
			callout := dashCallout(t, body)
			if strings.Contains(callout, "Everything is running.") {
				t.Errorf("the callout is all-clear with a box report unread:\n%s", callout)
			}
			if !slices.Contains(dashItems(t, body), want) {
				t.Errorf("no callout item %q:\n%s", want, callout)
			}
			boxes := dashSection(t, body, "Boxes")
			if !strings.Contains(boxes, `<p rst-empty-body>Could not read the box reports.</p>`) {
				t.Errorf("the Boxes section does not say a report is missing:\n%s", boxes)
			}
			if !strings.Contains(boxes, ">box-a</a>") || !strings.Contains(boxes, ">box-b</a>") {
				t.Errorf("the Boxes section dropped the rows it read:\n%s", boxes)
			}
			if strings.Contains(boxes, "No box has published a reading yet.") {
				t.Errorf("the Boxes section says no box has reported:\n%s", boxes)
			}

			code, _, page := get(t, c, fx.ts.URL+"/fleet/boxes")
			if code != http.StatusOK {
				t.Fatalf("/fleet/boxes = %d", code)
			}
			if !strings.Contains(page, "<h2>Hosts</h2></div>\n<div rst-empty>\n  <p rst-empty-body>Could not read the box reports.</p>") {
				t.Errorf("Hosts does not say a report is missing:\n%s", page)
			}
			if !strings.Contains(page, "<th>Host</th>") || !strings.Contains(page, "<td>box-a</td>") {
				t.Errorf("Hosts dropped the rows it read:\n%s", page)
			}
		})
	}
}

// TestDashboardBoxesKeepTheMockupColumns: Box, Status, Region, Load as a
// meter, Last report, per box.
func TestDashboardBoxesKeepTheMockupColumns(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	body := dashGet(t, fx, w.c)
	section := dashSection(t, body, "Boxes")
	if !strings.Contains(dashCut(t, body, "<h2>Boxes</h2>", "</div>"), `<a rst-btn="ghost" href="/fleet/boxes">All boxes</a>`) {
		t.Error("Boxes has no All boxes link")
	}
	rows := dashRows(section)
	if len(rows) != 3 {
		t.Fatalf("%d Boxes rows, want the head and 2:\n%s", len(rows), section)
	}
	if !strings.Contains(rows[0], "<span>Box</span><span>Status</span><span>Region</span><span>Load</span><span>Last report</span>") {
		t.Errorf("Boxes head: %s", rows[0])
	}
	fresh, dark := rows[1], rows[2]
	for _, want := range []string{
		`<a class="rst-nm" href="/fleet/boxes#box-ada-stargazing">ada-stargazing</a>`,
		`<span rst-status rst-tone="positive">Healthy</span>`,
		"<span>eu-west-1</span>",
		`<meter rst-meter-bar value="50"`, "<span rst-meter-num>50%</span>",
		" ago</span>",
	} {
		if !strings.Contains(fresh, want) {
			t.Errorf("the fresh box's row has no %s: %s", want, fresh)
		}
	}
	for _, want := range []string{
		`>grace-kayaking</a>`,
		`<span rst-status rst-tone="negative">Silent</span>`,
		`<span class="rst-cell-mut">unknown</span>`,
		`title="` + w.now.Add(-time.Hour).UTC().Format("2006-01-02 15:04 UTC") + `">`,
	} {
		if !strings.Contains(dark, want) {
			t.Errorf("the dark box's row has no %s: %s", want, dark)
		}
	}
	if strings.Contains(dark, "<meter") {
		t.Errorf("the dark box's row has a meter: %s", dark)
	}
}

// TestDashboardRemoteReadsAreTheDeclaredOnes: /fleet reads fleet.json, the
// box reports and (for a store operator) the storage queue, each once, and
// no more than /fleet/boxes does.
func TestDashboardRemoteReadsAreTheDeclaredOnes(t *testing.T) {
	fx, lat := newPerfFixture(t)
	w := seedOperatorWorld(t, fx)
	rec := recordS3(lat, nil)
	declared := func(q s3Req, store bool) bool {
		switch {
		case q.Key == opFleetKey:
			return true
		case q.Key == "" && q.Prefix == "status/boxes/", strings.HasPrefix(q.Key, "status/boxes/"):
			return true
		case store && (q.Key == "" && q.Prefix == "store/entitlements/" || strings.HasPrefix(q.Key, "store/entitlements/")):
			return true
		}
		return false
	}
	view := func(path string, store bool) []s3Req {
		t.Helper()
		rec.reset()
		status, _, body := get(t, w.c, fx.ts.URL+path)
		if status != http.StatusOK {
			t.Fatalf("%s = %d:\n%s", path, status, body)
		}
		return rec.all()
	}
	dash := view("/fleet", true)
	seen := map[s3Req]bool{}
	storage := 0
	for _, q := range dash {
		if !declared(q, true) {
			t.Errorf("/fleet made an undeclared request %+v", q)
		}
		if seen[q] {
			t.Errorf("/fleet requested %+v twice", q)
		}
		seen[q] = true
		if strings.HasPrefix(q.Key, "store/") || strings.HasPrefix(q.Prefix, "store/") {
			storage++
		}
	}
	if storage == 0 {
		t.Error("a store operator's dashboard never read the storage queue")
	}
	if boxes := view("/fleet/boxes", true); len(dash) > len(boxes) {
		t.Errorf("/fleet made %d requests, /fleet/boxes %d", len(dash), len(boxes))
	}

	fx.srv.cfg.StoreOperators = nil
	for _, q := range view("/fleet", false) {
		if !declared(q, false) {
			t.Errorf("a non-store operator's /fleet made %+v", q)
		}
	}
}

// opScaleAuditBase is the id of seedOperatorScale's first audit row; the
// rest follow it, one apart, so a walk target can name an id deep in the
// feed without a fixture to ask.
const opScaleAuditBase = 1_000_000

// opScaleAccount is the sqid of seedOperatorScale's account i.
func opScaleAccount(i int) string { return fmt.Sprintf("opscale%02d", i) }

// seedOperatorScale fills the operator tables for the walk (perfSeed), so
// every operator screen is measured over populated tables: 300 people
// joined across 60 days (half seen, a third with a session), 60 accounts
// with 2 to 6 members, 1 to 8 apps and a plan row each, and 3,000 audit
// rows over the accounts' actions and deploys (ids from opScaleAuditBase).
// One transaction, straight
// into SQLite, so the walk's setup stays quick; nothing here is remote.
func seedOperatorScale(t *testing.T, fx *consoleFixture) {
	t.Helper()
	db, ok := fx.st.db.(*sql.DB)
	if !ok {
		t.Fatalf("store handle is %T", fx.st.db)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	prep := func(q string) *sql.Stmt {
		st, err := tx.Prepare(q)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	exec := func(st *sql.Stmt, args ...any) {
		if _, err := st.Exec(args...); err != nil {
			t.Fatal(err)
		}
	}
	const people, accounts, audits = 300, 60, 3000
	n := time.Now().Unix()
	day := int64(24 * 60 * 60)
	person := func(i int) string { return fmt.Sprintf("person-%d@example.com", i%people) }
	users := prep(`INSERT INTO users (address, created_at, last_seen) VALUES (?, ?, ?)`)
	sessions := prep(`INSERT INTO sessions (token_hash, address, created_at, expires_at) VALUES (?, ?, ?, ?)`)
	for i := 0; i < people; i++ {
		joined := n - int64(i)*60*day/people
		seen := int64(0)
		if i%2 == 0 {
			seen = n - int64(i%30)*day
		}
		exec(users, person(i), joined, seen)
		if i%3 == 0 {
			at := n - int64(i%20)*day
			exec(sessions, fmt.Sprintf("opscale-%04d", i), person(i), at, at+30*day)
		}
	}
	accts := prep(`INSERT INTO accounts (id, sqid, name, created_at) VALUES (?, ?, ?, ?)`)
	members := prep(`INSERT INTO memberships (account_id, address, role, added_at) VALUES (?, ?, ?, ?)`)
	plans := prep(`INSERT INTO account_plans (account_id, plan, source, revision, updated_by, updated_at) VALUES (?, ?, ?, ?, ?, ?)`)
	id := func(i int) int64 { return int64(9000 + i) }
	for i := 0; i < accounts; i++ {
		created := n - int64(i)*day
		exec(accts, id(i), opScaleAccount(i), fmt.Sprintf("shop-%d", i), created)
		for j := 0; j < 2+i%5; j++ {
			role := RoleMember
			if j == 0 {
				role = RoleOwner
			}
			exec(members, id(i), person(i*5+j), role, created)
		}
		for j := 0; j < 1+i%8; j++ {
			if _, err := insertAppRow(tx, newAppRow{AccountID: id(i), App: fmt.Sprintf("shop-%d-app-%d", i, j),
				CreatedBy: person(i * 5), CreatedAt: created + int64(j)*3600}); err != nil {
				t.Fatal(err)
			}
		}
		exec(plans, id(i), "free", "operator", 1, "paul@keymail.dev", created)
	}
	audit := prep(`INSERT INTO audit (id, account_id, app, address, action, detail, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	kinds := []string{"first-signin", "signin", "invite-sent", "invite-accepted", "account-created", "account-deleted", "promote", "rollback"}
	for i := 0; i < audits; i++ {
		action, acct, app := kinds[i%len(kinds)], id(i%accounts), ""
		switch action {
		case "promote", "rollback":
			app = fmt.Sprintf("shop-%d-app-0", i%accounts)
		case "signin", "first-signin":
			acct = 0
		}
		exec(audit, opScaleAuditBase+int64(i), acct, app, person(i), action, "detail", n-int64(audits-i)*60)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// dashStatCell is one cell of the headline band: a <div rst-stat>, or an
// <a rst-stat href> when the whole cell is a link (its Href captured).
var dashStatCell = regexp.MustCompile(`<(?:div|a) rst-stat(?:="lead")?(?: href="([^"]*)")?>`)

// dashBand is the headline band's cells' hrefs, in order ("" for a cell
// that is not a link), and the band itself.
func dashBand(t *testing.T, body string) ([]string, string) {
	t.Helper()
	band := dashCut(t, body, "<div rst-stats", "<div rst-box-head")
	var hrefs []string
	for _, m := range dashStatCell.FindAllStringSubmatch(band, -1) {
		hrefs = append(hrefs, m[1])
	}
	return hrefs, band
}

// TestDashboardTileOnlyWithBilling: with billing off the band is the five
// stats it always was and nothing links to Billing; with billing on a
// sixth, Paying accounts, is one link to /fleet/billing carrying the count,
// the ARR a year, the link word and, in test mode only, the test-mode word.
func TestDashboardTileOnlyWithBilling(t *testing.T) {
	t.Run("off", func(t *testing.T) {
		fx := newConsoleFixture(t)
		body := dashGet(t, fx, signInOperator(t, fx))
		hrefs, _ := dashBand(t, body)
		if want := []string{"", "", "", "", ""}; !slices.Equal(hrefs, want) {
			t.Errorf("band cells = %q, want five plain stats", hrefs)
		}
		if strings.Contains(body, `"/fleet/billing`) {
			t.Error("billing off: the dashboard links to /fleet/billing")
		}
		if strings.Contains(body, billCopyDashTile) {
			t.Errorf("billing off: the dashboard says %q", billCopyDashTile)
		}
	})
	fx, _ := overviewFixture(t)
	c := signInOperator(t, fx)
	for _, live := range []bool{false, true} {
		fx.srv.billing.cfg.LiveMode = live
		hrefs, band := dashBand(t, dashGet(t, fx, c))
		if want := []string{"", "", "", "", "", "/fleet/billing"}; !slices.Equal(hrefs, want) {
			t.Errorf("live %v: band cells = %q, want the sixth linking to Billing", live, hrefs)
			continue
		}
		tile := html.UnescapeString(band[strings.Index(band, `<a rst-stat href="/fleet/billing">`):])
		tile = tile[:strings.Index(tile, "</a>")]
		for _, want := range []string{
			"<span rst-stat-label>" + billCopyDashTile + "</span>",
			"<span rst-stat-num>1</span>",
			"<span rst-stat-note>" + fmt.Sprintf(billCopyDashTileNote, "€24.00") + "</span>",
			">" + billCopyDashTileLink + "</span>",
		} {
			if !strings.Contains(tile, want) {
				t.Errorf("live %v: tile lacks %s:\n%s", live, want, tile)
			}
		}
		if got := strings.Contains(tile, billCopyDashTileTestMode); got == live {
			t.Errorf("live %v: tile shows the test-mode word = %v:\n%s", live, got, tile)
		}
		if strings.Contains(tile, "ECB") {
			t.Errorf("live %v: an all-eur ARR carries a rate note:\n%s", live, tile)
		}
	}
}

// dashStatFacts is the ops account and two paying accounts, one in eur
// (2400 a year) and one in usd (2800 a year, 2500 at 1.12).
func dashStatFacts() []billingFact {
	return []billingFact{{AccountID: 1, Sqid: "ops", Name: "ops"}, payingFact(2, "eur", 2400), payingFact(3, "usd", 2800)}
}

// dashStatRev is billingRevenueNow's totals over facts at in's rates.
func dashStatRev(facts []billingFact, in moneyInputs, test bool) billingRevenue {
	return billingRevenue{arrTotals: arrOf(facts, 1, in.Rates), Accounts: len(facts), TestMode: test, Inputs: in}
}

func TestDashStatGateInvariant(t *testing.T) {
	good := goodMoneyInputs(overviewNow)
	_, figs := billingDashStat(dashStatRev(dashStatFacts(), good, false), good)
	var names []string
	for _, f := range figs {
		names = append(names, f.Name)
	}
	if want := []string{"dash.paying", "dash.arr"}; !slices.Equal(names, want) {
		t.Errorf("figures = %q, want %q", names, want)
	}
	checkGateInvariant(t, good, func(in moneyInputs) []moneyFigure {
		_, figs := billingDashStat(dashStatRev(dashStatFacts(), in, false), in)
		var out []moneyFigure
		for _, f := range figs {
			out = append(out, f.moneyFigure)
		}
		return out
	})
}

// TestDashStatNotes: the tile's words in each case, in the view and as the
// Dashboard renders them: an all-eur ARR with no breakdown or rate note, a
// converted one with its amounts in their own currencies and the rate
// day, test mode, a refused count (Not available yet with the reason,
// never a partial number), and ARR alone refused by the rates or by an
// unknown yearly amount (the count stays, the note says Not available yet
// and why).
func TestDashStatNotes(t *testing.T) {
	fx := newConsoleFixture(t)
	good := goodMoneyInputs(overviewNow)
	base := opStat{Label: billCopyDashTile, Href: "/fleet/billing", Link: billCopyDashTileLink}
	eurOnly := []billingFact{{AccountID: 1}, payingFact(2, "eur", 2400)}
	stale := good
	stale.Reconciled = time.Time{}
	noRates := good
	noRates.Rates.FetchedAt = time.Time{}
	unknown := good
	unknown.Unknown = 1
	arrNA := billCopyNotAvailable + ". "
	for _, tc := range []struct {
		name  string
		facts []billingFact
		in    moneyInputs
		test  bool
		want  opStat
	}{
		{"eur", eurOnly, good, false, opStat{Value: "1", Note: fmt.Sprintf(billCopyDashTileNote, "€24.00")}},
		{"converted", dashStatFacts(), good, false, opStat{Value: "2",
			Note: fmt.Sprintf(billCopyDashTileNote, "€49.00") + " (€24.00, $28.00), " + fmt.Sprintf(billCopyRateNote, "6 Nov 2026")}},
		{"test mode", eurOnly, good, true, opStat{Value: "1", Note: fmt.Sprintf(billCopyDashTileNote, "€24.00"), Flag: billCopyDashTileTestMode}},
		{"refused", dashStatFacts(), stale, false, opStat{Value: billCopyNotAvailable, Note: billCopyWhyPayments}},
		{"rates only", dashStatFacts(), noRates, false, opStat{Value: "2", Note: arrNA + billCopyWhyRates}},
		{"amounts only", dashStatFacts(), unknown, false, opStat{Value: "2", Note: arrNA + billCopyWhyAmounts}},
	} {
		want := base
		want.Value, want.Note, want.Flag = tc.want.Value, tc.want.Note, tc.want.Flag
		got, _ := billingDashStat(dashStatRev(tc.facts, tc.in, tc.test), tc.in)
		if got != want {
			t.Errorf("%s: stat = %+v\nwant %+v", tc.name, got, want)
			continue
		}
		p := fx.srv.opPage("paul@keymail.dev", "", "dashboard")
		p.Dash = &dashView{Tone: "positive", Stats: []opStat{got}}
		rec := httptest.NewRecorder()
		fx.srv.render(rec, http.StatusOK, "ops_dashboard", p)
		body := html.UnescapeString(rec.Body.String())
		for _, part := range []string{
			`<a rst-stat href="/fleet/billing">`,
			"<span rst-stat-num>" + want.Value + "</span>",
			"<span rst-stat-note>" + want.Note + "</span>",
		} {
			if !strings.Contains(body, part) {
				t.Errorf("%s: rendered tile lacks %s", tc.name, part)
			}
		}
	}
}

// TestOpStatLinks: an opStat with Href renders as one link holding the
// whole cell, its flag and link word after the note; without, the markup
// is what it always was.
func TestOpStatLinks(t *testing.T) {
	render := func(s opStat) string {
		var out strings.Builder
		if err := templates.ExecuteTemplate(&out, "op_stat", s); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	plain := opStat{Label: "People", Value: "9", Note: "4 active in the last 30 days", Lead: true}
	if got, want := render(plain), `<div rst-stat="lead"><span rst-stat-label>People</span><span rst-stat-num>9</span><span rst-stat-note>4 active in the last 30 days</span></div>`; got != want {
		t.Errorf("plain stat:\n got %s\nwant %s", got, want)
	}
	linked := opStat{Label: "Paying accounts", Value: "1", Note: "€24.00 a year", Href: "/fleet/billing", Link: "Billing", Flag: "Stripe test mode"}
	got := render(linked)
	if want := `<a rst-stat href="/fleet/billing"><span rst-stat-label>Paying accounts</span><span rst-stat-num>1</span><span rst-stat-note>€24.00 a year</span><span rst-status rst-tone="neutral" co-statflag>Stripe test mode</span><span co-statlink>Billing</span></a>`; got != want {
		t.Errorf("linked stat:\n got %s\nwant %s", got, want)
	}
	if strings.Count(got, "<a ") != 1 || strings.Count(got, "href=") != 1 {
		t.Errorf("linked stat is not exactly one link: %s", got)
	}
}
