package console

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/economics"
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
// opNow and the alert engine's clock, so the seeding and every request read the same "now":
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
	fx.srv.alertClock = fx.srv.opNow // the engine judges the boxes at the pages' now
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
		// A minute old, so the deploys below (5s ago) are the apps' own: a
		// deploy older than its app is an earlier app's of the same name.
		if _, err := fx.st.CreateAppIn(a.acct.ID, a.app, a.user, now.Add(-time.Minute)); err != nil {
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
	uncheckedAlerts := attentionItem{Lead: dashUncheckedAlerts, Unchecked: true, Href: "/fleet/alerts", Link: "Alerts"}
	uncheckedStore := attentionItem{Lead: dashUncheckedStore, Unchecked: true, Href: "/fleet/store", Link: "Storage requests"}
	for _, tc := range []struct {
		name  string
		in    attentionInput
		want  []attentionItem
		tone  string
		title string
	}{
		{"nothing wrong", attentionInput{Fleet: fresh, Boxes: []dashBox{healthy}, Now: now, AlertsKnown: true}, nil, "positive", "Everything is running."},
		{"a silent box", attentionInput{AlertsKnown: true, Fleet: fresh, Boxes: []dashBox{silent, healthy}, Now: now},
			[]attentionItem{{Lead: "Box ", Code: "box-1", Tail: " has stopped reporting.", Href: "/fleet/boxes#box-box-1", Link: "Boxes"}}, "warning", "1 thing needs attention"},
		{"fleet.json's stale flag alone", attentionInput{AlertsKnown: true, Fleet: staleFleet, Boxes: []dashBox{healthy}, Now: now}, nil, "positive", "Everything is running."},
		{"an old summary", attentionInput{AlertsKnown: true, Fleet: &status.Fleet{GeneratedAt: now.Add(-20 * time.Minute)}, Now: now},
			[]attentionItem{{Lead: "The fleet summary is 20m old. Box readings may be out of date.", Href: "/fleet/boxes", Link: "Boxes"}}, "warning", "1 thing needs attention"},
		{"a read failure", attentionInput{AlertsKnown: true, FleetErr: errors.New("403"), Now: now},
			[]attentionItem{{Lead: "Could not read the fleet summary.", Unchecked: true}}, "warning", dashUncheckedOne},
		{"a down service", attentionInput{AlertsKnown: true, Fleet: down, Now: now},
			[]attentionItem{{Code: "relay", Tail: " is down.", Href: "/fleet/boxes", Link: "Boxes"}}, "negative", "1 thing needs attention"},
		{"a firing alert", attentionInput{Fleet: fresh, Now: now, AlertsKnown: true, AlertItems: []attentionItem{{Alert: &attentionAlert{Title: "x"}}}},
			[]attentionItem{{Alert: &attentionAlert{Title: "x"}}}, "warning", "1 thing needs attention"},
		{"alerts not known yet", attentionInput{Fleet: fresh, Now: now, AlertItems: []attentionItem{{Alert: &attentionAlert{Title: "x"}}}},
			[]attentionItem{uncheckedAlerts}, "warning", dashUncheckedOne},
		{"alerts not known, host claim", attentionInput{Fleet: fresh, Now: now, AlertsOff: true}, nil, "positive", dashAllClear},
		{"storage queue unread", attentionInput{AlertsKnown: true, Fleet: fresh, Now: now, StoreErr: errors.New("x")},
			[]attentionItem{uncheckedStore}, "warning", dashUncheckedOne},
		{"summary unread plus alerts unknown", attentionInput{FleetErr: errors.New("x"), Now: now},
			[]attentionItem{{Lead: "Could not read the fleet summary.", Unchecked: true}, uncheckedAlerts}, "warning", fmt.Sprintf(dashUncheckedMany, 2)},
		{"unchecked plus a real problem", attentionInput{Fleet: fresh, Now: now, Jobs: []JobStatus{{Name: "StartEconomicsPass", State: JobFailed, Err: "x"}}},
			[]attentionItem{uncheckedAlerts, {Code: "Economics", Tail: " failed on its last run.", Href: "/fleet/boxes#jobs", Link: "Background jobs"}}, "warning", fmt.Sprintf(dashThings, 2)},
		{"one storage request", attentionInput{AlertsKnown: true, Fleet: fresh, Now: now, StorePending: &one},
			[]attentionItem{{Lead: "1 storage request is waiting for approval.", Href: "/fleet/store", Link: "Storage requests"}}, "warning", "1 thing needs attention"},
		{"three storage requests", attentionInput{AlertsKnown: true, Fleet: fresh, Now: now, StorePending: &three},
			[]attentionItem{{Lead: "3 storage requests are waiting for approval.", Href: "/fleet/store", Link: "Storage requests"}}, "warning", "1 thing needs attention"},
		{"no storage count", attentionInput{AlertsKnown: true, Fleet: fresh, Now: now}, nil, "positive", "Everything is running."},
		{"a failed job", attentionInput{AlertsKnown: true, Fleet: fresh, Now: now, Jobs: []JobStatus{{Name: "StartEconomicsPass", State: JobFailed, Err: "x"}, {Name: "StartAlertEngine", State: JobOK}}},
			[]attentionItem{{Code: "Economics", Tail: " failed on its last run.", Href: "/fleet/boxes#jobs", Link: "Background jobs"}}, "warning", "1 thing needs attention"},
		{"no fleet.json yet", attentionInput{AlertsKnown: true, Now: now}, nil, "positive", "Everything is running."},
		{"two things", attentionInput{AlertsKnown: true, Fleet: down, Boxes: []dashBox{silent}, Now: now},
			[]attentionItem{
				{Lead: "Box ", Code: "box-1", Tail: " has stopped reporting.", Href: "/fleet/boxes#box-box-1", Link: "Boxes"},
				{Code: "relay", Tail: " is down.", Href: "/fleet/boxes", Link: "Boxes"},
			}, "negative", "2 things need attention"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, tone := attentionItems(tc.in)
			if !reflect.DeepEqual(items, tc.want) || tone != tc.tone {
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
		"", // the disk incident, checked below
		`1 storage request is waiting for approval. <a href="/fleet/store">Storage requests</a>`,
		`<code>Economics</code> failed on its last run. <a href="/fleet/boxes#jobs">Background jobs</a>`,
	}
	got := dashItems(t, body)
	if len(got) != len(want) || !strings.Contains(got[1], alertRuleTitle("disk")) || !strings.Contains(got[1], "box-1") {
		t.Fatalf("items:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	got[1] = ""
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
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
	w := seedOperatorWorld(t, fx) // runs one alert pass
	for _, it := range dashItems(t, dashGet(t, fx, w.c)) {
		if strings.Contains(it, "box-2") || strings.Contains(it, "mem") {
			t.Errorf("an item names the cleared alert: %s", it)
		}
	}

	fresh := newConsoleFixture(t)
	c := signInOperator(t, fresh)
	publishAlert(t, fresh.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, FiredAt: alertNowFiredAt}))
	// Before any pass the callout names the unchecked alerts, not an alert.
	if got := dashCallout(t, dashGet(t, fresh, c)); !strings.Contains(got, html.EscapeString(dashUncheckedAlerts)) {
		t.Errorf("no unchecked alerts item before any pass:\n%s", got)
	}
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
	if err := fx.srv.alertEnginePass(context.Background()); err != nil {
		t.Fatal(err)
	}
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

// TestDashboardNeverAllClearBeforeTheFirstAlertPass: with the alert view not
// known yet the callout names the unchecked alerts; one pass clears it.
func TestDashboardNeverAllClearBeforeTheFirstAlertPass(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	callout := dashCallout(t, dashGet(t, fx, c))
	if strings.Contains(callout, dashAllClear) || !strings.Contains(callout, html.EscapeString(dashUncheckedAlerts)) || !strings.Contains(callout, "<strong>"+html.EscapeString(dashUncheckedOne)+"</strong>") {
		t.Errorf("before the first pass:\n%s", callout)
	}
	if err := fx.srv.alertEnginePass(context.Background()); err != nil {
		t.Fatal(err)
	}
	callout = dashCallout(t, dashGet(t, fx, c))
	if !strings.Contains(callout, dashAllClear) || strings.Contains(callout, html.EscapeString(dashUncheckedAlerts)) {
		t.Errorf("after one pass:\n%s", callout)
	}
}

// TestDashboardHostClaimHasNoAlertItem: a host-claim console has no alert
// view, so it never waits for one.
func TestDashboardHostClaimHasNoAlertItem(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	fx.srv.cfg.HostClaim = true
	callout := dashCallout(t, dashGet(t, fx, c))
	if !strings.Contains(callout, dashAllClear) || strings.Contains(callout, html.EscapeString(dashUncheckedAlerts)) {
		t.Errorf("on a host-claim console:\n%s", callout)
	}
}

// TestDashboardStorageQueueUnreadIsNamed: a storage queue that cannot be read
// is a callout item, not an all clear.
func TestDashboardStorageQueueUnreadIsNamed(t *testing.T) {
	fx, lat := newPerfFixture(t)
	w := seedOperatorWorld(t, fx)
	if err := fx.srv.alertEnginePass(context.Background()); err != nil {
		t.Fatal(err)
	}
	recordS3(lat, func(q s3Req) bool {
		return q.Prefix == "store/entitlements/" || strings.HasPrefix(q.Key, "store/entitlements/")
	})
	callout := dashCallout(t, dashGet(t, fx, w.c))
	if !strings.Contains(callout, dashUncheckedStore) || strings.Contains(callout, dashAllClear) {
		t.Errorf("with the storage queue unreadable:\n%s", callout)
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
			if strings.Contains(r, ">"+label+"<small") {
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
		{"box-3", "Critical", "negative", "eu-west-1", false},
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
		{Who: "ann@example.com", Actions: groupActions(t, fx, "ann@example.com"), Latest: "Change 5", Apps: `<span><a href="` + opAppHref(w.shop.Sqid, "shop") + `">shop</a></span>`},
		{Who: "cat@example.com", Actions: "1 action", Latest: "Signed in", Apps: none},
		{Who: "ben@example.com", Actions: groupActions(t, fx, "ben@example.com"), Latest: "Made v1 live", Apps: `<span><a href="` + opAppHref(w.notes.Sqid, "notes") + `">notes</a></span>`},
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
	if items, tone := attentionItems(attentionInput{HostsIncomplete: true, AlertsKnown: true, Now: time.Now()}); len(items) != 1 || items[0].Lead != opHostsUnread || tone != "warning" {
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
			if !strings.Contains(boxes, ">box-a<small") || !strings.Contains(boxes, ">box-b<small") {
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

// TestDashboardBoxesKeepTheMockupColumns: Box, Status, Region, Memory used
// as a meter, Last report, per box.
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
	if strings.Contains(rows[0], ">Load<") || !strings.Contains(rows[0], `role="columnheader">Memory used</span>`) {
		t.Errorf("Boxes head: %s", rows[0])
	}
	fresh, dark := rows[1], rows[2]
	for _, want := range []string{
		`<a class="rst-nm" href="/fleet/boxes#box-ada-stargazing">ada-stargazing<small co-phone>`,
		`<span rst-status rst-tone="positive">Healthy</span>`,
		`<span class="rst-m-hide" role="cell">eu-west-1</span>`,
		`<small co-phone>eu-west-1</small>`,
		`<meter rst-meter-bar value="50"`, "<span rst-meter-num>50%</span>",
		" ago</span>",
	} {
		if !strings.Contains(fresh, want) {
			t.Errorf("the fresh box's row has no %s: %s", want, fresh)
		}
	}
	for _, want := range []string{
		`>grace-kayaking<small co-phone>`,
		`<span rst-status rst-tone="negative">Silent</span>`,
		`<span class="rst-m-hide rst-cell-mut" role="cell">unknown</span>`,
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
		q.At = time.Time{} // or no two would be the same request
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

// dashBusinessSection is the Business section: from its head to the
// margins head.
func dashBusinessSection(t *testing.T, body string) string {
	t.Helper()
	return dashSection(t, body, dashBusinessHeading)
}

// dashStatNum is the figure of the cell labelled label in section.
func dashStatNum(t *testing.T, section, label string) string {
	t.Helper()
	m := regexp.MustCompile(`<span rst-stat-label>` + regexp.QuoteMeta(label) + `</span><span rst-stat-num>([^<]*)</span>`).FindStringSubmatch(section)
	if m == nil {
		t.Fatalf("no %q stat in:\n%s", label, section)
	}
	return html.UnescapeString(m[1])
}

// TestDashboardTileOnlyWithBilling: with billing off the band is the five
// stats it always was and there is no Business section; with billing on the
// band is still those five, and the Business section holds MRR, Paying
// accounts (one link to /fleet/billing carrying the count, the ARR a year,
// the link word and, in test mode only, the test-mode word), Payment
// failing and Cancels at renewal.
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
		for _, word := range []string{billCopyDashTile, dashBusinessHeading, billCopyTileMRR} {
			if strings.Contains(body, ">"+word+"<") {
				t.Errorf("billing off: the dashboard says %q", word)
			}
		}
	})
	fx, _ := overviewFixture(t)
	c := signInOperator(t, fx)
	for _, live := range []bool{false, true} {
		fx.srv.billing.cfg.LiveMode = live
		body := dashGet(t, fx, c)
		hrefs, band := dashBand(t, body)
		if want := []string{"", "", "", "", ""}; !slices.Equal(hrefs, want) {
			t.Errorf("live %v: band cells = %q, want the five plain stats", live, hrefs)
		}
		if strings.Contains(band, billCopyDashTile) {
			t.Errorf("live %v: the headline band still holds %q", live, billCopyDashTile)
		}
		section := dashBusinessSection(t, body)
		for label, want := range map[string]string{
			billCopyTileMRR: "€2.00", billCopyDashTile: "1", billCopyStatusFailing: "0", billCopyStatusCancels: "0",
		} {
			if got := dashStatNum(t, section, label); got != want {
				t.Errorf("live %v: %s = %q, want %q", live, label, got, want)
			}
		}
		if !strings.Contains(section, `<span rst-stat-note>`+billCopyMRRNote+`</span>`) {
			t.Errorf("live %v: MRR has no %q note:\n%s", live, billCopyMRRNote, section)
		}
		tile := html.UnescapeString(section[strings.Index(section, `<a rst-stat href="/fleet/billing">`):])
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

// dashMarginWorld is overviewFixture with three more paying accounts (the
// four earn 2400, 1200, 3600 and 2400 a year) and every day of October
// stored complete for all of them. The billing sync's costs are gathered at
// costsAt: $5.00 on the second, $1.00 on the first and third, none on the
// fourth, so October's margins are about -3.46, 1.11, 2.00 and 2.11 euros,
// in the order second, first, fourth, third.
func dashMarginWorld(t *testing.T, costsAt time.Time) (fx *consoleFixture, accts [4]*Account) {
	t.Helper()
	fx = newConsoleFixture(t)
	return fx, seedDashMargins(t, fx, costsAt)
}

// seedDashMargins makes fx dashMarginWorld's world and returns its paying
// accounts.
func seedDashMargins(t *testing.T, fx *consoleFixture, costsAt time.Time) (accts [4]*Account) {
	t.Helper()
	accts[0] = seedOverview(t, fx)
	accts[1] = acctPaying(t, fx, 602, 1200)
	accts[2] = acctPaying(t, fx, 603, 3600)
	accts[3] = acctPaying(t, fx, 604, 2400)
	annual := [4]int64{2400, 1200, 3600, 2400}
	for d := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC); !d.After(overviewNow); d = d.AddDate(0, 0, 1) {
		day := d.Format(snapshotDayFormat)
		snap := arrSnapshot{Day: day, ARR: map[string]int64{"eur": 9600}, EUR: 9600, RateDay: "2026-11-06", Paying: 4, Complete: true}
		var rows []accountDay
		for i, a := range accts {
			rows = append(rows, accountDay{Day: day, AccountID: a.ID, Annual: annual[i], Currency: "eur", AnnualEUR: annual[i], Paying: true, InARR: true})
		}
		if err := fx.st.PutDailySnapshot(snap, rows, day, d); err != nil {
			t.Fatal(err)
		}
	}
	costs := completeCosts(costsAt)
	costs.Econ.Accounts = []economics.AccountEconomics{
		{Account: accts[1].Sqid, CostUSD: 5}, {Account: accts[0].Sqid, CostUSD: 1}, {Account: accts[2].Sqid, CostUSD: 1}}
	fx.srv.billingSync.mu.Lock()
	fx.srv.billingSync.costs = costs
	fx.srv.billingSync.mu.Unlock()
	return accts
}

// TestMoneyPagesMakeNoBucketRequests: with billing on and margins to show,
// the Business section costs the dashboard no bucket request and Accounts
// makes none at all. The costs behind a margin come from the billing sync's
// last pass, never from the bucket on a page load.
func TestMoneyPagesMakeNoBucketRequests(t *testing.T) {
	fx, lat := newPerfFixture(t)
	c := signInOperator(t, fx)
	rec := recordS3(lat, nil)
	view := func(path string) (string, []s3Req) {
		t.Helper()
		rec.reset()
		status, _, body := get(t, c, fx.ts.URL+path)
		if status != http.StatusOK {
			t.Fatalf("%s = %d:\n%s", path, status, body)
		}
		return body, rec.all()
	}
	off, before := view("/fleet")
	if strings.Contains(off, `<h2 id="dash-margins-h">`) || len(before) == 0 {
		t.Fatalf("billing off: margins shown, or no request recorded at all (%d)", len(before))
	}

	a := seedDashMargins(t, fx, overviewNow.Add(-time.Hour))
	on, after := view("/fleet")
	if hrefs, _ := dashMargins(t, on); len(hrefs) == 0 {
		t.Fatal("billing on: the dashboard ranks no margin, so this proves nothing")
	}
	count := func(reqs []s3Req) map[s3Req]int {
		n := map[s3Req]int{}
		for _, q := range reqs {
			q.At = time.Time{}
			n[q]++
		}
		return n
	}
	if b, a := count(before), count(after); !maps.Equal(a, b) {
		t.Errorf("/fleet with billing on requested %v, with billing off %v", a, b)
	}

	for _, path := range []string{"/fleet/accounts", "/fleet/accounts?sort=margin", "/fleet/accounts?show=paying&sort=margin"} {
		body, reqs := view(path)
		order, rows := acctRows(body)
		if len(order) == 0 {
			t.Errorf("%s lists nothing", path)
		}
		// The plain list's first page need not hold the paying accounts.
		if strings.Contains(path, "sort=margin") && !strings.Contains(rows[a[1].Sqid], "€") {
			t.Errorf("%s shows no margin, so this proves nothing: %q", path, rows[a[1].Sqid])
		}
		if len(reqs) != 0 {
			t.Errorf("%s made %d bucket requests: %+v", path, len(reqs), reqs)
		}
	}
}

// dashMargins is the margins list of body: each row's href and margin text,
// in order.
func dashMargins(t *testing.T, body string) (hrefs, margins []string) {
	t.Helper()
	list := dashCut(t, body, `<h2 id="dash-margins-h">`, "</div>\n</div>")
	for _, m := range regexp.MustCompile(`(?s)<a class="rst-nm" href="([^"]*)">[^<]*</a></span><span role="cell" co-num>([^<]*)</span>`).FindAllStringSubmatch(list, -1) {
		hrefs = append(hrefs, html.UnescapeString(m[1]))
		margins = append(margins, html.UnescapeString(m[2]))
	}
	return hrefs, margins
}

// TestDashboardBusinessRowLowestMargins: four paying accounts with costs:
// the list is the three lowest margins, lowest first, each name linking to
// its row on Accounts, with Billing's own arithmetic, and All by margin
// opens Accounts' paying accounts, lowest margin first.
func TestDashboardBusinessRowLowestMargins(t *testing.T) {
	fx, a := dashMarginWorld(t, overviewNow.Add(-time.Hour))
	c := signInOperator(t, fx)
	body := dashGet(t, fx, c)
	hrefs, margins := dashMargins(t, body)
	wantHrefs := []string{opAccountHref(a[1].Sqid), opAccountHref(a[0].Sqid), opAccountHref(a[3].Sqid)}
	if !slices.Equal(hrefs, wantHrefs) {
		t.Errorf("rows link %q, want %q (second, first, fourth)", hrefs, wantHrefs)
	}
	if want := []string{"−€3.46", "€1.11", "€2.00"}; !slices.Equal(margins, want) {
		t.Errorf("margins = %q, want %q", margins, want)
	}
	for _, want := range []string{
		fmt.Sprintf(dashBusinessMarginsHeading, "October"),
		`<a rst-btn="ghost" href="/fleet/accounts?show=paying&amp;sort=margin">` + dashBusinessMarginsLink + `</a>`,
		`<p co-note>` + html.EscapeString(costsNoteS3) + `</p>`,
		">" + billCopyColEarns + "</span>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the dashboard lacks %s", want)
		}
	}
	// The same figures Accounts shows for those rows.
	page := acctGet(t, fx, c, "/fleet/accounts?show=paying&sort=margin")
	order, rows := acctRows(page)
	if len(order) < 3 || order[0] != a[1].Sqid || order[1] != a[0].Sqid || order[2] != a[3].Sqid {
		t.Fatalf("Accounts' lowest margin order = %q", order)
	}
	for i, sqid := range order[:3] {
		if !strings.Contains(rows[sqid], margins[i]) {
			t.Errorf("Accounts row %s lacks the dashboard's margin %s:\n%s", sqid, margins[i], rows[sqid])
		}
	}
}

// TestDashboardBusinessRowRefusesStaleMargins: costs gathered before the
// month closed refuse every margin, and the figure's own reason stands in
// for the list: no margin number, no link to all by margin.
func TestDashboardBusinessRowRefusesStaleMargins(t *testing.T) {
	fx, _ := dashMarginWorld(t, overviewNow.AddDate(0, -1, 0))
	b, err := fx.srv.dashBusinessRow(context.Background(), overviewNow)
	if err != nil {
		t.Fatal(err)
	}
	if b.MarginsWhy != billCopyWhyEconomics || len(b.Margins) != 0 || b.Note != "" {
		t.Errorf("MarginsWhy %q, Margins %+v, Note %q; want the economics reason alone", b.MarginsWhy, b.Margins, b.Note)
	}
	body := dashGet(t, fx, signInOperator(t, fx))
	if !strings.Contains(body, html.EscapeString(billCopyWhyEconomics)) {
		t.Error("the dashboard does not say why there is no list")
	}
	if strings.Contains(body, dashBusinessMarginsLink) || strings.Contains(body, "−€3.46") {
		t.Error("the dashboard shows a margin or the margin link beside a refusal")
	}
}

// TestDashboardMarginsNeedTheGate: while Billing cannot say who is paying,
// its reason stands in for the margins list, whether the stored facts name
// paying accounts or none: never a ranking, never that no account has a
// margin.
func TestDashboardMarginsNeedTheGate(t *testing.T) {
	fx, _ := dashMarginWorld(t, overviewNow.Add(-time.Hour))
	c := signInOperator(t, fx)
	// Only the facts are old: each margin on its own could still be shown.
	if _, err := fx.st.db.Exec(`UPDATE billing_accounts SET facts_read_at = ?`, overviewNow.Add(-billingFactsMaxAge).Unix()); err != nil {
		t.Fatal(err)
	}
	check := func(what, why string) {
		t.Helper()
		body := acctGet(t, fx, c, "/fleet")
		list := dashCut(t, body, `<h2 id="dash-margins-h">`, "<div rst-box-head")
		if hrefs, _ := dashMargins(t, body); len(hrefs) != 0 {
			t.Errorf("%s: the list ranks %q", what, hrefs)
		}
		if strings.Contains(list, fmt.Sprintf(dashBusinessMarginsEmpty, "October")) {
			t.Errorf("%s: the list says no account has a margin", what)
		}
		if !strings.Contains(list, why) {
			t.Errorf("%s: no %q in place of the list:\n%s", what, why, list)
		}
	}
	check("old facts", moneyReasonText(moneyWhyFacts, "", nil))
	if _, err := fx.st.db.Exec(`DELETE FROM billing_accounts`); err != nil {
		t.Fatal(err)
	}
	check("no facts, payments not reconciled", billingUnreconciled(t, fx))
}

// TestDashboardBusinessCounts: a paying account whose renewal is failing
// counts under Payment failing only, one that cancels at the period's end
// under Cancels at renewal only.
func TestDashboardBusinessCounts(t *testing.T) {
	fx, a := dashMarginWorld(t, overviewNow.Add(-time.Hour))
	for id, set := range map[int64]func(*billingAccount){
		a[1].ID: func(b *billingAccount) { b.RenewalFailing = true },
		a[2].ID: func(b *billingAccount) { b.CancelAtPeriodEnd = true },
	} {
		b, err := fx.st.BillingAccount(id)
		if err != nil || b == nil {
			t.Fatalf("billing row: %+v, %v", b, err)
		}
		set(b)
		if err := fx.st.PutBillingState(*b); err != nil {
			t.Fatal(err)
		}
	}
	section := dashBusinessSection(t, dashGet(t, fx, signInOperator(t, fx)))
	for label, want := range map[string]string{
		billCopyStatusFailing: "1", billCopyStatusCancels: "1", billCopyDashTile: "4",
	} {
		if got := dashStatNum(t, section, label); got != want {
			t.Errorf("%s = %q, want %q", label, got, want)
		}
	}
}

// TestDashboardBusinessUnreadable: when Billing's inputs cannot be read
// (the daily snapshot table is gone) the page still answers 200, the
// Business section has its four cells reading Not available yet, and there
// is no margins head or list.
func TestDashboardBusinessUnreadable(t *testing.T) {
	fx, _ := overviewFixture(t)
	if _, err := fx.st.db.Exec(`DROP TABLE billing_arr_daily`); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, signInOperator(t, fx), fx.ts.URL+"/fleet")
	if status != http.StatusOK {
		t.Fatalf("/fleet = %d", status)
	}
	section := dashBusinessSection(t, body)
	for _, label := range []string{billCopyTileMRR, billCopyDashTile, billCopyStatusFailing, billCopyStatusCancels} {
		if got := dashStatNum(t, section, label); got != billCopyNotAvailable {
			t.Errorf("%s = %q, want %q", label, got, billCopyNotAvailable)
		}
	}
	if n := strings.Count(section, "<span rst-stat-num>"+billCopyNotAvailable+"</span>"); n != 4 {
		t.Errorf("%d cells read %q, want 4", n, billCopyNotAvailable)
	}
	if strings.Contains(body, "dash-margins-h") || strings.Contains(body, "<h2></h2>") {
		t.Error("the unreadable section has a margins head or an empty heading")
	}
}

// TestDashboardBusinessNoPayingAccounts: with nobody paying the list says
// so, in the approved words, and the counts are zero.
func TestDashboardBusinessNoPayingAccounts(t *testing.T) {
	fx, _ := overviewFixture(t)
	if _, err := fx.st.db.Exec(`DELETE FROM billing_accounts`); err != nil {
		t.Fatal(err)
	}
	body := dashGet(t, fx, signInOperator(t, fx))
	if want := fmt.Sprintf(dashBusinessMarginsEmpty, "October"); !strings.Contains(body, want) {
		t.Errorf("the dashboard lacks %q", want)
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

// TestAlertAttentionItems: one item per open incident, in the rule's words.
func TestAlertAttentionItems(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	now := w.now
	since := now.Add(-5 * time.Minute)
	fa := func(id int64, rule string, members ...string) []FiringAlert {
		var out []FiringAlert
		for _, m := range members {
			out = append(out, FiringAlert{Box: m, Rule: rule, Since: since, IncidentID: id})
		}
		return out
	}
	boxes := func(n int) []string {
		var out []string
		for i := 1; i <= n; i++ {
			out = append(out, fmt.Sprintf("box-%d", i))
		}
		return out
	}
	incident := func(id int64) string {
		return fmt.Sprintf("/fleet/alerts/history?incident=%d#incident-%d", id, id)
	}
	var rows []dashBox // the Boxes rows: box-1 to box-5
	for _, label := range boxes(5) {
		rows = append(rows, dashBox{Label: label})
	}
	moving := alerting.VerifyReasonValue("moving")
	label, _ := alerting.VerifyReasonLabel(moving)
	verifyRule := "verify_unverified@shop." + w.shop.Sqid + ".oncarlos.test"
	copyKey := passMember("shop")
	diskItem := attentionAlert{IncidentID: 7, Title: alertRuleTitle("disk"), Since: fmt.Sprintf(dashAlertSince, "5m ago"),
		Affected: []attentionRef{{"box-1", "/fleet/boxes#box-box-1"}}, WhatToDo: alertRuleCopy("disk", "what_to_do"), IncidentHref: incident(7)}
	more := diskItem
	more.Affected = []attentionRef{{"box-1", "/fleet/boxes#box-box-1"}, {"box-2", "/fleet/boxes#box-box-2"}, {"box-3", "/fleet/boxes#box-box-3"}}
	more.More = fmt.Sprintf(dashAlertMore, 2)
	for _, tc := range []struct {
		name   string
		alerts []FiringAlert
		want   []attentionAlert
	}{
		{"box rule", fa(7, "disk", "box-1"), []attentionAlert{diskItem}},
		{"one incident, 5 boxes", fa(7, "disk", boxes(5)...), []attentionAlert{more}},
		{"two incidents", append(fa(8, "mem", "box-1"), fa(7, "disk", "box-1")...), []attentionAlert{diskItem, {
			IncidentID: 8, Title: alertRuleTitle("mem"), Since: diskItem.Since, Affected: diskItem.Affected,
			WhatToDo: alertRuleCopy("mem", "what_to_do"), IncidentHref: incident(8)}}},
		{"unknown rule", fa(7, "quantum_flux", "box-1"), []attentionAlert{{IncidentID: 7, Title: "quantum_flux", Since: diskItem.Since,
			Affected: diskItem.Affected, IncidentHref: incident(7)}}},
		{"restore test", []FiringAlert{{Box: "box-1", Rule: verifyRule, Since: since, IncidentID: 7, Value: moving, HasValue: true}},
			[]attentionAlert{{IncidentID: 7, Title: alertRuleTitle(verifyRule), Since: diskItem.Since,
				Affected: []attentionRef{{fmt.Sprintf(dashAlertAccount, "shop"), opAccountHref(w.shop.Sqid)}, {fmt.Sprintf(dashAlertApp, "shop"), opAppHref(w.shop.Sqid, "shop")}},
				Reason:   fmt.Sprintf(dashAlertReason, label), WhatToDo: alertRuleCopy(verifyRule, "what_to_do"),
				IncidentHref: incident(7), BackupsHref: "/fleet/backups"}}},
		{"restore test, no such account", []FiringAlert{{Box: "box-1", Rule: "verify_failed@shop.nobody.oncarlos.test", Since: since, IncidentID: 7}},
			[]attentionAlert{{IncidentID: 7, Title: alertRuleTitle("verify_failed@shop.nobody.oncarlos.test"), Since: diskItem.Since,
				Affected: []attentionRef{{fmt.Sprintf(dashAlertApp, "shop"), opAppHref("nobody", "shop")}}, WhatToDo: alertRuleCopy("verify_failed", "what_to_do"),
				IncidentHref: incident(7), BackupsHref: "/fleet/backups"}}},
		{"copy rule", fa(7, passCopyRule, copyKey), []attentionAlert{{IncidentID: 7, Title: alertRuleTitle(passCopyRule), Since: diskItem.Since,
			Affected: []attentionRef{{copyMemberLabels(passCopyRule, []string{copyKey})[0], ""}},
			WhatToDo: alertRuleCopy(passCopyRule, "what_to_do"), IncidentHref: incident(7)}}},
		{"cert rule", fa(7, "cert_expiring", "www.example.com"), []attentionAlert{{IncidentID: 7, Title: alertRuleTitle("cert_expiring"),
			Since: diskItem.Since, Affected: []attentionRef{{"www.example.com", ""}},
			WhatToDo: alertRuleCopy("cert_expiring", "what_to_do"), IncidentHref: incident(7)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := fx.srv.alertAttentionItems(tc.alerts, rows, now)
			if len(items) != len(tc.want) {
				t.Fatalf("%d items, want %d: %+v", len(items), len(tc.want), items)
			}
			for i, it := range items {
				if it.Alert == nil || fmt.Sprintf("%+v", *it.Alert) != fmt.Sprintf("%+v", tc.want[i]) {
					t.Errorf("item %d = %+v\nwant     %+v", i, it.Alert, tc.want[i])
				}
			}
		})
	}
	t.Run("many members", func(t *testing.T) {
		var members []string
		for i := 0; i < 40; i++ {
			members = append(members, fmt.Sprintf("box-%02d", i))
		}
		items := fx.srv.alertAttentionItems(fa(7, "disk", members...), rows, now)
		if len(items) != 1 || len(items[0].Alert.Affected) != 3 || items[0].Alert.More != fmt.Sprintf(dashAlertMore, 37) {
			t.Fatalf("items = %+v", items)
		}
	})
}

// TestDashJobsLine: one count per status word, Failed first, none at zero.
func TestDashJobsLine(t *testing.T) {
	row := func(word string) opJobRow { return opJobRow{Status: opPill{Label: word}} }
	rows := []opJobRow{row(jobWordFailed), row(jobWordWaiting), row(jobWordWaiting)}
	for i := 0; i < 24; i++ {
		rows = append(rows, row(jobWordOK))
	}
	line, tone := dashJobsLine(rows)
	want := fmt.Sprintf(dashJobsPart, 1, jobWordFailed) + " \u00b7 " + fmt.Sprintf(dashJobsPart, 2, jobWordWaiting) + " \u00b7 " + fmt.Sprintf(dashJobsPart, 24, jobWordOK)
	if line != want || tone != "negative" || line != "1 Failed \u00b7 2 Waiting \u00b7 24 OK" {
		t.Errorf("line, tone = %q, %q", line, tone)
	}
	line, tone = dashJobsLine(rows[3:])
	if line != "24 OK" || tone != "neutral" {
		t.Errorf("all OK: %q, %q", line, tone)
	}
	mixed := []opJobRow{row(jobWordNotRun), row(jobWordIdle), row(jobWordOK)}
	if line, _ := dashJobsLine(mixed); line != "1 Idle \u00b7 1 OK \u00b7 1 Not run yet" {
		t.Errorf("order: %q", line)
	}
	if line, tone := dashJobsLine(nil); line != "" || tone != "neutral" {
		t.Errorf("no rows: %q, %q", line, tone)
	}
}

// TestDashLoadPillCritical: the fleet.json load word maps to the pill.
func TestDashLoadPillCritical(t *testing.T) {
	word := func(s string) *string { return &s }
	if got := dashLoadPill(word("critical")); got != (opPill{Label: dashWordCritical, Tone: "negative"}) {
		t.Errorf("critical = %+v", got)
	}
	if got := dashLoadPill(word("busy")); got != (opPill{Label: dashWordBusy, Tone: "warning"}) {
		t.Errorf("busy = %+v", got)
	}
}

// TestDashboardActivityLinksAppAndAddress: Latest activity links the newest
// app to its row on Apps and a deployed app's address as Open, in a new tab.
func TestDashboardActivityLinksAppAndAddress(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = appsTestDomain
	w := seedOperatorWorld(t, fx)
	body := dashGet(t, fx, w.c)
	_, rows := dashActorRows(t, body)
	addr := "https://shop." + w.shop.Sqid + "." + appsTestDomain
	want := `<span><a href="` + opAppHref(w.shop.Sqid, "shop") + `">shop</a> <a href="` + addr + `" target="_blank" rel="noopener" co-ext aria-label="` +
		fmt.Sprintf(dashActivityOpenLabel, "shop") + `">` + dashActivityOpen + `</a></span>`
	if len(rows) == 0 || rows[0].Who != "ann@example.com" || rows[0].Apps != want {
		t.Errorf("ann's Apps cell = %+v, want %s", rows, want)
	}
	if strings.Contains(body, `href="/a/`) {
		t.Error("the dashboard links into /a/")
	}
	a := dashActor{RecentSqid: "s1", RecentApp: "x", More: 2}
	if got := a.MoreText(); got != " and 2 more" || fmt.Sprintf(activityAppsMore, "x", 2) != "x"+got {
		t.Errorf("MoreText = %q", got)
	}
}

// TestDashboardActivityAddressesReadOnlyTheirApps: Latest activity looks up
// the few apps it names, not the whole directory. An account row the
// directory cannot read (its created_at is not a number) fails every
// directory read and costs the dashboard none of its links. An app that is
// not deployed, or whose only deploy was an earlier app's of its name, has
// no link.
func TestDashboardActivityAddressesReadOnlyTheirApps(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = appsTestDomain
	w := seedOperatorWorld(t, fx)
	ctx := context.Background()
	// cat's newest app was made after the only deploy of its name; dan's has
	// no deploy at all.
	for who, app := range map[string]string{"cat@example.com": "again", "dan@example.com": "draft"} {
		if _, err := fx.st.CreateAppIn(w.shop.ID, app, who, w.now.Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.RecordActivity(w.shop.ID, app, who, Activity{Action: "rename", Detail: "Renamed"}, w.now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fx.st.db.Exec(`INSERT INTO audit (account_id, app, address, action, detail, created_at) VALUES (?, 'again', 'eve@example.com', 'promote', 'Made v1 live', ?)`,
		w.shop.ID, w.now.Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	other, err := fx.srv.mintAccount(ctx, "drafts", "fay@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.Exec(`UPDATE accounts SET created_at = 'not a time' WHERE id = ?`, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.OperatorAppDirectory(ctx); err == nil {
		t.Fatal("the directory read works; the test needs it to fail")
	}
	_, rows := dashActorRows(t, dashGet(t, fx, w.c))
	apps := map[string]string{}
	for _, r := range rows {
		apps[r.Who] = r.Apps
	}
	for who, host := range map[string]string{
		"ann@example.com": "https://shop." + w.shop.Sqid + "." + appsTestDomain,
		"ben@example.com": "https://notes." + w.notes.Sqid + "." + appsTestDomain,
	} {
		if !strings.Contains(apps[who], `href="`+host+`"`) {
			t.Errorf("%s's app has no link to %s: %s", who, host, apps[who])
		}
	}
	for _, who := range []string{"cat@example.com", "dan@example.com"} {
		if got, ok := apps[who]; !ok || strings.Contains(got, "https://") {
			t.Errorf("%s's undeployed app: %q (listed %v), want it with no address", who, got, ok)
		}
	}
}
