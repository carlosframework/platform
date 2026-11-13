package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/svcrole"
)

// /fleet/backups and GET /api/cli/system/backups (member backups slice
// 2b, Task 7): the operator page over Task 6's view, and its JSON.

// fbPageNow is the views' GeneratedAt: every age and date on the page is
// read against it.
var fbPageNow = time.Date(2026, 11, 12, 15, 0, 0, 0, time.UTC)

// primeFleetBackups makes v the view every caller gets for the next five
// minutes, as a build at this moment would.
func primeFleetBackups(s *Server, v fleetBackupsView) {
	s.backupsFleet.mu.Lock()
	defer s.backupsFleet.mu.Unlock()
	s.backupsFleet.v, s.backupsFleet.at = &v, time.Now()
}

var fbMain = regexp.MustCompile(`(?s)<main[^>]*>(.*)</main>`)

// fbMainOf is the page's <main>: the shell around it has the rail, whose
// aria-current is not the page's word.
func fbMainOf(t *testing.T, body string) string {
	t.Helper()
	m := fbMain.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no <main> in:\n%s", body)
	}
	return m[1]
}

var fbTag = regexp.MustCompile(`<[^>]*>`)

// fbNoForbiddenWords fails when main's text (its tags left out: an icon's
// stroke is currentColor) says a word that would overclaim the copy, a
// tick or an em dash.
func fbNoForbiddenWords(t *testing.T, main string) {
	t.Helper()
	low := strings.ToLower(fbTag.ReplaceAllString(main, " "))
	for _, banned := range []string{"backed up", "up to date", "current", "✓", "✔", "—", "&mdash;"} {
		if strings.Contains(low, banned) {
			t.Errorf("the page says %q:\n%s", banned, main)
		}
	}
}

func fbAt(d time.Duration) *time.Time {
	at := fbPageNow.Add(-d)
	return &at
}

// fbClasses is a region's instances: 44 copied, three that never sleep,
// a demo and twelve pooled.
func fbClasses() fleetBackupsClasses {
	return fleetBackupsClasses{
		Replicated: 44,
		NoCopy:     map[string]int{backupReasonNoSleep: 3, backupReasonDemo: 1},
		NotShown:   map[string]int{backupReasonPooled: 12},
	}
}

// fbHealthy is a region where every copied instance passed this week.
func fbHealthy() fleetBackupsRegion {
	return fleetBackupsRegion{
		Region: "", Label: "Dublin (IE)",
		Classes:         fbClasses(),
		Tests:           fleetBackupsTests{PassedWeek: 44, OldestAt: fbAt(50 * time.Hour)},
		QuietBoxes:      []fleetBackupsBox{},
		UnreadableBoxes: []string{},
		Offsite:         fleetBackupsOffsiteNoRecord,
	}
}

// fbFailing is a region with two failures, a never-tested instance, two
// quiet boxes (one also status stale) and three prefix refusals.
func fbFailing() fleetBackupsRegion {
	return fleetBackupsRegion{
		Region: "uk", Label: "London (UK)",
		Classes: fleetBackupsClasses{
			Replicated: 21,
			NoCopy:     map[string]int{backupReasonOwnAddress: 1, backupReasonNotInstance: 4},
			NotShown:   map[string]int{backupReasonFleet: 2},
		},
		Tests: fleetBackupsTests{PassedWeek: 17, Failed: 2, NeverTested: 1, OldestAt: fbAt(9 * 24 * time.Hour)},
		QuietBoxes: []fleetBackupsBox{
			{Box: "box-4", Name: "lon-4", LastRecord: fbAt(37 * time.Hour)},
			{Box: "box-9", StatusStale: true},
		},
		UnreadableBoxes: []string{},
		PrefixRefused:   3,
		Offsite:         fleetBackupsOffsiteNoRecord,
	}
}

// TestFleetBackupsPageOperatorOnly: signed out, a member of the ops
// account and its owner who is not a deployment operator all get the
// exact 404 an unrouted path gets; an operator gets the page.
func TestFleetBackupsPageOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	out := newBrowser(t)
	if st, _, _ := get(t, out, fx.ts.URL+"/this-route-does-not-exist"); st != http.StatusNotFound {
		t.Fatalf("sanity: missing route = %d", st)
	}
	_, _, ghost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if st, _, body := get(t, out, fx.ts.URL+"/fleet/backups"); st != http.StatusNotFound || body != ghost {
		t.Fatalf("signed out = %d %q, want the same 404 as a missing route", st, body)
	}
	member, _ := signInAs(t, fx, "kim@keymail.dev", "code-fb-member")
	if st, _, body := get(t, member, fx.ts.URL+"/fleet/backups"); st != http.StatusNotFound || body != ghost {
		t.Fatalf("member = %d %q, want the same 404", st, body)
	}
	owner := signInPaul(t, fx)
	if st, _, body := get(t, owner, fx.ts.URL+"/fleet/backups"); st != http.StatusNotFound || body != ghost {
		t.Fatalf("ops owner, not an operator = %d %q, want the same 404", st, body)
	}
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.StoreOperators = []string{"paul@keymail.dev"} // assertOpShell's rail
	st, _, body := get(t, owner, fx.ts.URL+"/fleet/backups")
	if st != http.StatusOK || !strings.Contains(body, "<h1>Backups</h1>") {
		t.Fatalf("operator = %d, want 200 with the page:\n%s", st, body)
	}
	assertOpShell(t, "/fleet/backups", body, false)
}

// TestFleetBackupsPageStates: each state Task 0 drew, in Task 1's words,
// and in none of the words that would overclaim a copy.
func TestFleetBackupsPageStates(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)

	partialRegion := fbHealthy()
	partialRegion.Tests = fleetBackupsTests{PassedWeek: 38, NeverTested: 6, OldestAt: fbAt(26 * time.Hour)}
	partialRegion.QuietBoxes = []fleetBackupsBox{{Box: "box-3", LastRecord: fbAt(40 * time.Hour), Unreadable: true}}
	partialRegion.UnreadableBoxes = []string{"box-7"}

	notLoadedRegion := fbHealthy()
	notLoadedRegion.Tests = fleetBackupsTests{}

	emptyRegion := fbHealthy()
	emptyRegion.Tests = fleetBackupsTests{NeverTested: 44}
	emptyRegion.QuietBoxes = []fleetBackupsBox{{Box: "box-1"}, {Box: "box-2"}}

	const (
		bannerPartial   = "Some test records couldn&#39;t be read, so these counts may be low."
		bannerNotLoaded = "Restore tests haven&#39;t been read yet."
		bannerEmpty     = "No box has published a restore test yet."
	)
	banners := []string{bannerPartial, bannerNotLoaded, bannerEmpty}

	cases := []struct {
		name         string
		view         fleetBackupsView
		banner       string
		want, absent []string
	}{
		{
			name: "healthy",
			view: fleetBackupsView{GeneratedAt: fbPageNow, Loaded: true, Complete: true, Regions: []fleetBackupsRegion{fbHealthy()}},
			want: []string{
				"<h1>Backups</h1>", "What the nightly restore tests found, region by region.",
				`<h2 co-region id="fb-region-0">Dublin (IE)</h2>`,
				`<span rst-stat-label>Passed in 7 days</span><span rst-stat-num>44</span><span rst-stat-note>of 44 copied instances</span>`,
				`<div rst-stat><span rst-stat-label>Failed</span><span rst-stat-num>0</span></div>`,
				`<span rst-stat-label>Never tested</span><span rst-stat-num>0</span>`,
				`<span rst-stat-label>Oldest test</span><span rst-stat-num>2 days ago</span><span rst-stat-note>Tue 10 Nov</span>`,
				"<h3 co-h3>Instances</h3>",
				`<th scope="col">Copy</th><th scope="col">Why</th><th scope="col">Count</th>`,
				`<td><span rst-status rst-tone="neutral">Copied</span></td><td co-wrap></td><td>44</td>`,
				`<td><span rst-status rst-tone="warning">Not copied</span></td><td co-wrap>Never sleeps</td><td>3</td>`,
				`<td><span rst-status rst-tone="warning">Not copied</span></td><td co-wrap>Demo</td><td>1</td>`,
				`<td><span rst-status rst-tone="neutral">Not shown here</span></td><td co-wrap>Pooled</td><td>12</td>`,
				`<td co-wrap>Not reached last run</td><td>Not available yet</td>`,
				`<td co-wrap>Off-account copy</td><td>No record</td>`,
				`<td co-wrap>Tests refused: storage prefix differs</td><td>0</td>`,
			},
			absent: []string{"Boxes to look at", "tile-warn", "/fleet/alerts", "See alerts", "rst-callout"},
		},
		{
			name: "failures and a quiet box",
			view: fleetBackupsView{GeneratedAt: fbPageNow, Loaded: true, Complete: true, Regions: []fleetBackupsRegion{fbHealthy(), fbFailing()}},
			want: []string{
				`<h2 co-region id="fb-region-1">London (UK)</h2>`,
				`<span rst-stat-label>Passed in 7 days</span><span rst-stat-num>17</span><span rst-stat-note>of 21 copied instances</span>`,
				`<a rst-stat class="tile-warn" href="/fleet/alerts"><span rst-stat-label>Failed</span><span rst-stat-num>2</span><span co-statlink>See alerts</span></a>`,
				`<span rst-stat-label>Never tested</span><span rst-stat-num>1</span>`,
				`<span rst-stat-label>Oldest test</span><span rst-stat-num>9 days ago</span><span rst-stat-note>Tue 3 Nov</span>`,
				"<h3 co-h3>Boxes to look at</h3>",
				`<th scope="col">Box</th><th scope="col">Last test</th><th scope="col">Problem</th>`,
				`<td>lon-4 <code>box-4</code></td><td><time datetime="2026-11-11T02:00:00Z">37 hours ago</time></td><td><span rst-status rst-tone="warning">No recent test</span></td>`,
				`<td><code>box-9</code></td><td>never</td><td><span rst-status rst-tone="warning">No recent test</span> <span rst-status rst-tone="warning">Status stale</span></td>`,
				`<td><span rst-status rst-tone="warning">Not copied</span></td><td co-wrap>Runs outside the platform</td><td>1</td>`,
				`<td><span rst-status rst-tone="warning">Not copied</span></td><td co-wrap>Redirect or site</td><td>4</td>`,
				`<td><span rst-status rst-tone="neutral">Not shown here</span></td><td co-wrap>Own servers</td><td>2</td>`,
				`<td co-wrap>Tests refused: storage prefix differs</td><td><span rst-status rst-tone="warning">3</span></td>`,
			},
			absent: []string{"Record unreadable", "rst-callout"},
		},
		{
			name:   "partial",
			view:   fleetBackupsView{GeneratedAt: fbPageNow, Loaded: true, Complete: false, Regions: []fleetBackupsRegion{partialRegion}},
			banner: bannerPartial,
			want: []string{
				`<div rst-callout rst-tone="warning">`,
				`<span rst-stat-label>Oldest test</span><span rst-stat-num>26 hours ago</span><span rst-stat-note>Wed 11 Nov</span>`,
				"<h3 co-h3>Boxes to look at</h3>",
				`<td><code>box-3</code></td><td><time datetime="2026-11-10T23:00:00Z">40 hours ago</time></td><td><span rst-status rst-tone="warning">No recent test</span> <span rst-status rst-tone="warning">Record unreadable</span></td>`,
				`<td><code>box-7</code></td><td></td><td><span rst-status rst-tone="warning">Record unreadable</span></td>`,
				"<h3 co-h3>Instances</h3>",
			},
		},
		{
			name:   "not loaded",
			view:   fleetBackupsView{GeneratedAt: fbPageNow, Regions: []fleetBackupsRegion{notLoadedRegion}},
			banner: bannerNotLoaded,
			want: []string{
				`<h2 co-region id="fb-region-0">Dublin (IE)</h2>`,
				"<h3 co-h3>Instances</h3>",
				`<td><span rst-status rst-tone="neutral">Copied</span></td><td co-wrap></td><td>44</td>`,
				`<td co-wrap>Not reached last run</td><td>Not available yet</td>`,
				`<td co-wrap>Off-account copy</td><td>No record</td>`,
			},
			absent: []string{"rst-stats", "rst-stat-label", "Passed in 7 days", "Boxes to look at", "Tests refused"},
		},
		{
			name:   "no records",
			view:   fleetBackupsView{GeneratedAt: fbPageNow, Loaded: true, Complete: true, NoRecords: true, Regions: []fleetBackupsRegion{emptyRegion}},
			banner: bannerEmpty,
			want: []string{
				`<span rst-stat-label>Passed in 7 days</span><span rst-stat-num>0</span><span rst-stat-note>of 44 copied instances</span>`,
				`<span rst-stat-label>Never tested</span><span rst-stat-num>44</span>`,
				`<div rst-stat><span rst-stat-label>Oldest test</span><span rst-stat-num></span></div>`,
				`<td><code>box-1</code></td><td>never</td><td><span rst-status rst-tone="warning">No recent test</span></td>`,
				`<td><code>box-2</code></td><td>never</td>`,
				`<td co-wrap>Tests refused: storage prefix differs</td><td>0</td>`,
			},
		},
		{
			// Before the first publication, a walk that missed something:
			// the counts may be low, and saying so wins over the empty
			// state.
			name:   "no records and partial",
			view:   fleetBackupsView{GeneratedAt: fbPageNow, Loaded: true, Complete: false, NoRecords: true, Regions: []fleetBackupsRegion{emptyRegion}},
			banner: bannerPartial,
			want: []string{
				`<div rst-callout rst-tone="warning">`,
				`<span rst-stat-label>Never tested</span><span rst-stat-num>44</span>`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			primeFleetBackups(fx.srv, tc.view)
			st, _, body := get(t, c, fx.ts.URL+"/fleet/backups")
			if st != http.StatusOK {
				t.Fatalf("status %d:\n%s", st, body)
			}
			main := fbMainOf(t, body)
			fbNoForbiddenWords(t, main)
			for _, w := range tc.want {
				if !strings.Contains(main, w) {
					t.Errorf("the page lacks %s", w)
				}
			}
			for _, a := range tc.absent {
				if strings.Contains(main, a) {
					t.Errorf("the page has %s", a)
				}
			}
			for _, b := range banners {
				if got, want := strings.Count(main, b), map[bool]int{true: 1}[b == tc.banner]; got != want {
					t.Errorf("banner %q appears %d times, want %d", b, got, want)
				}
			}
			if tc.banner == "" && strings.Contains(main, "rst-callout") {
				t.Errorf("a banner without a state:\n%s", main)
			}
			if t.Failed() {
				t.Logf("main:\n%s", main)
			}
		})
	}
}

// fbWorld is a console with one sleeping instance on the ops account, a
// box with sleeping instances and no restore test record, and a loaded
// reader: the build behind both doors is the real one.
func fbWorld(t *testing.T, fx *consoleFixture) {
	t.Helper()
	ctx := context.Background()
	yes := true
	rec := provision.Record{Account: release.OpsAccount, App: "kass", Host: "shop.go.tito.io", Hibernate: &yes}
	putStoreJSON(t, fx.rel, provision.RecordKey(rec.Account, rec.App, rec.Host), rec)
	putStoreJSON(t, fx.rel, "status/boxes/box-a.json", status.Box{GeneratedAt: time.Now(), Label: "box-a", Routes: status.RouteCounts{Hibernating: 1}})
	r := newVerifyReader(fx.srv.cfg.Releases, nil, time.Now)
	if err := r.start(ctx); err != nil || !r.Loaded() {
		t.Fatalf("reader start: %v (loaded %v)", err, r.Loaded())
	}
	fx.srv.verify.Store(r)
}

// TestAPISystemBackupsGate: through the real router, so cliGateRefused
// runs first: no bearer is 401; a service credential, whatever its role,
// gets the closed door's 403; a person who is neither an ops owner nor a
// system operator gets the unknown door's 404; a system operator and an
// ops owner get the view as JSON.
func TestAPISystemBackupsGate(t *testing.T) {
	fx := newConsoleFixture(t)
	fbWorld(t, fx)
	const path = "/api/cli/system/backups"

	if st, body := getRaw(t, fx.ts.URL+path, ""); st != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s, want 401", st, body)
	}
	svc := serviceToken(t, fx.st, OpsAccountID, "fb-admin", "", svcrole.Admin)
	st, body := getRaw(t, fx.ts.URL+path, svc)
	if st != http.StatusForbidden || !strings.Contains(body, "closed to service credentials") {
		t.Fatalf("service credential = %d %s, want the closed door's 403", st, body)
	}
	stranger := cliToken(t, fx, "bill@keymail.dev", "code-fb-stranger")
	_, ghost := getRaw(t, fx.ts.URL+"/api/cli/system/no-such-door", stranger)
	if st, body := getRaw(t, fx.ts.URL+path, stranger); st != http.StatusNotFound || body != ghost {
		t.Fatalf("neither owner nor operator = %d %q, want 404 %q", st, body, ghost)
	}
	// A deployment operator (the page's gate) is not, by that alone, a
	// system roller.
	if err := fx.st.SetOperator("bill@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	if st, body := getRaw(t, fx.ts.URL+path, stranger); st != http.StatusNotFound || body != ghost {
		t.Fatalf("page operator only = %d %q, want 404 %q", st, body, ghost)
	}
	fx.srv.cfg.SystemOperators = []string{"bill@keymail.dev"}
	owner := cliToken(t, fx, "paul@keymail.dev", "code-fb-owner")
	for who, tok := range map[string]string{"system operator": stranger, "ops owner": owner} {
		res := cliGet(t, fx.ts.URL+path, tok)
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s = %d (Cache-Control %q), want 200 no-store", who, res.StatusCode, res.Header.Get("Cache-Control"))
		}
		var v fleetBackupsView
		err := json.NewDecoder(res.Body).Decode(&v)
		res.Body.Close()
		if err != nil {
			t.Fatalf("%s: %v", who, err)
		}
		if !v.Loaded || !v.NoRecords || len(v.Regions) != 1 || v.Regions[0].Classes.Replicated != 1 || v.Regions[0].Tests.NeverTested != 1 {
			t.Fatalf("%s: view %+v, want one never-tested instance and no records", who, v)
		}
	}
}

// TestFleetBackupsSkippedRecordDoors: an instance record that reads but
// will not decode, or whose body names another host, makes both doors say
// the view is incomplete: the JSON's complete is false and the page shows
// the partial banner, in the warning tone, not the empty one, though no
// box has published a restore test yet.
func TestFleetBackupsSkippedRecordDoors(t *testing.T) {
	const (
		bannerPartial = "Some test records couldn&#39;t be read, so these counts may be low."
		bannerEmpty   = "No box has published a restore test yet."
	)
	mismatched, err := json.Marshal(provision.Record{Account: release.OpsAccount, App: "kass", Host: "elsewhere.go.tito.io"})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"malformed": []byte("{"), "path-mismatched": mismatched} {
		t.Run(name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			fbWorld(t, fx)
			if _, err := fx.rel.Put(context.Background(), provision.RecordKey(release.OpsAccount, "kass", "bad.go.tito.io"), body, ""); err != nil {
				t.Fatal(err)
			}
			c := signInOperator(t, fx)
			tok := cliToken(t, fx, "paul@keymail.dev", "code-fb-skipped")

			res := cliGet(t, fx.ts.URL+"/api/cli/system/backups", tok)
			var raw map[string]any
			err := json.NewDecoder(res.Body).Decode(&raw)
			res.Body.Close()
			if res.StatusCode != http.StatusOK || err != nil {
				t.Fatalf("JSON = %d %v", res.StatusCode, err)
			}
			if raw["complete"] != false {
				t.Fatalf("JSON complete = %v, want false", raw["complete"])
			}

			st, _, page := get(t, c, fx.ts.URL+"/fleet/backups")
			if st != http.StatusOK {
				t.Fatalf("page = %d", st)
			}
			main := fbMainOf(t, page)
			if strings.Count(main, bannerPartial) != 1 || strings.Contains(main, bannerEmpty) ||
				!strings.Contains(main, `<div rst-callout rst-tone="warning">`) {
				t.Fatalf("want the partial banner alone, in the warning tone:\n%s", main)
			}
		})
	}
}

func cliGet(t *testing.T, u, bearer string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestAPISystemBackupsMatchesPage: the JSON is the view the page rendered.
// The page rendered from the JSON's view alone is the page served, byte
// for byte inside <main>, and the JSON is the view the build made.
func TestAPISystemBackupsMatchesPage(t *testing.T) {
	fx := newConsoleFixture(t)
	fbWorld(t, fx)
	c := signInOperator(t, fx)
	tok := cliToken(t, fx, "paul@keymail.dev", "code-fb-match")

	res := cliGet(t, fx.ts.URL+"/api/cli/system/backups", tok)
	var got fleetBackupsView
	err := json.NewDecoder(res.Body).Decode(&got)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || err != nil {
		t.Fatalf("JSON = %d %v", res.StatusCode, err)
	}
	st, _, body := get(t, c, fx.ts.URL+"/fleet/backups")
	if st != http.StatusOK {
		t.Fatalf("page = %d", st)
	}
	built, err := fx.srv.fleetBackups(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(built)
	if err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(again) {
		t.Fatalf("JSON view:\n%s\nwant the built view:\n%s", again, want)
	}

	p := fx.srv.opPage("paul@keymail.dev", "", "backups")
	p.FleetBackups = fleetBackupsPageOf(got)
	rec := httptest.NewRecorder()
	fx.srv.render(rec, http.StatusOK, "fleet_backups", p)
	if served, fromJSON := fbMainOf(t, body), fbMainOf(t, rec.Body.String()); served != fromJSON {
		t.Fatalf("the page served:\n%s\nthe page from the JSON:\n%s", served, fromJSON)
	}
	if !strings.Contains(body, "No box has published a restore test yet.") || !strings.Contains(body, "<code>box-a</code>") {
		t.Fatalf("the page lacks the world's state:\n%s", fbMainOf(t, body))
	}
	if reflect.DeepEqual(got, fleetBackupsView{}) {
		t.Fatal("an empty view")
	}
}

// fbBannerFailed is fleetbackups.banner.failed as the page escapes it.
const fbBannerFailed = "The restore tests couldn&#39;t be read just now. Try again in a minute."

// TestFleetBackupsPageBuildFailed: a view that fails to build (here, no
// deployment store) is a 502 whose page says so in the one banner, in the
// negative callout, with no region under it; not the heading alone.
func TestFleetBackupsPageBuildFailed(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	fx.srv.cfg.Releases = nil

	st, _, body := get(t, c, fx.ts.URL+"/fleet/backups")
	if st != http.StatusBadGateway {
		t.Fatalf("status %d, want 502:\n%s", st, body)
	}
	main := fbMainOf(t, body)
	fbNoForbiddenWords(t, main)
	for _, w := range []string{
		"<h1>Backups</h1>", "What the nightly restore tests found, region by region.",
		`<div rst-callout rst-tone="negative">`,
		"<p>" + fbBannerFailed + "</p>",
	} {
		if !strings.Contains(main, w) {
			t.Errorf("the page lacks %s", w)
		}
	}
	if n := strings.Count(main, "rst-callout "); n != 1 {
		t.Errorf("%d banners, want 1", n)
	}
	for _, a := range []string{"co-region", "rst-stats", "co-table", "Some test records", "Restore tests haven&#39;t", "No box has published"} {
		if strings.Contains(main, a) {
			t.Errorf("the page has %s", a)
		}
	}
	if t.Failed() {
		t.Logf("main:\n%s", main)
	}
}

// TestAPISystemBackupsBuildFailed: the JSON door's failure says the
// page's approved line, with the same 502.
func TestAPISystemBackupsBuildFailed(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-fb-failed")
	fx.srv.cfg.Releases = nil

	st, body := getRaw(t, fx.ts.URL+"/api/cli/system/backups", owner)
	if st != http.StatusBadGateway {
		t.Fatalf("status %d %s, want 502", st, body)
	}
	if got, want := jsonErrorText(t, body), "The restore tests couldn't be read just now. Try again in a minute."; got != want {
		t.Fatalf("error %q, want %q", got, want)
	}
}
