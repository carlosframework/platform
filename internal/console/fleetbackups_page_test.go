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

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/consolebackup"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/plaincopy"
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
				`<th scope="col">Copy</th><th scope="col" co-m-sub>Why</th><th scope="col" co-m-val>Count</th>`,
				`<td><span rst-status rst-tone="neutral">Copied</span></td><td co-wrap co-m-sub></td><td co-m-val>44</td>`,
				`<td><span rst-status rst-tone="warning">Not copied</span></td><td co-wrap co-m-sub>Never sleeps</td><td co-m-val>3</td>`,
				`<td><span rst-status rst-tone="warning">Not copied</span></td><td co-wrap co-m-sub>Demo</td><td co-m-val>1</td>`,
				`<td><span rst-status rst-tone="neutral">Not shown here</span></td><td co-wrap co-m-sub>Pooled</td><td co-m-val>12</td>`,
				`<td co-wrap>Not reached last run</td><td co-m-val>Not available yet</td>`,
				`<td co-wrap>Off-account copy</td><td co-m-val>No record</td>`,
				`<td co-wrap>Tests refused: storage prefix differs</td><td co-m-val>0</td>`,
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
				`<th scope="col">Box</th><th scope="col" co-m-sub>Last test</th><th scope="col" co-m-val>Problem</th>`,
				`<td>lon-4 <code>box-4</code></td><td co-m-sub><time datetime="2026-11-11T02:00:00Z">37 hours ago</time></td><td co-m-val><span rst-status rst-tone="warning">No recent test</span></td>`,
				`<td><code>box-9</code></td><td co-m-sub>never</td><td co-m-val><span rst-status rst-tone="warning">No recent test</span> <span rst-status rst-tone="warning">Status stale</span></td>`,
				`<td><span rst-status rst-tone="warning">Not copied</span></td><td co-wrap co-m-sub>Runs outside the platform</td><td co-m-val>1</td>`,
				`<td><span rst-status rst-tone="warning">Not copied</span></td><td co-wrap co-m-sub>Redirect or site</td><td co-m-val>4</td>`,
				`<td><span rst-status rst-tone="neutral">Not shown here</span></td><td co-wrap co-m-sub>Own servers</td><td co-m-val>2</td>`,
				`<td co-wrap>Tests refused: storage prefix differs</td><td co-m-val><span rst-status rst-tone="warning">3</span></td>`,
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
				`<td><code>box-3</code></td><td co-m-sub><time datetime="2026-11-10T23:00:00Z">40 hours ago</time></td><td co-m-val><span rst-status rst-tone="warning">No recent test</span> <span rst-status rst-tone="warning">Record unreadable</span></td>`,
				`<td><code>box-7</code></td><td co-m-sub></td><td co-m-val><span rst-status rst-tone="warning">Record unreadable</span></td>`,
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
				`<td><span rst-status rst-tone="neutral">Copied</span></td><td co-wrap co-m-sub></td><td co-m-val>44</td>`,
				`<td co-wrap>Not reached last run</td><td co-m-val>Not available yet</td>`,
				`<td co-wrap>Off-account copy</td><td co-m-val>No record</td>`,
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
				`<td><code>box-1</code></td><td co-m-sub>never</td><td co-m-val><span rst-status rst-tone="warning">No recent test</span></td>`,
				`<td><code>box-2</code></td><td co-m-sub>never</td>`,
				`<td co-wrap>Tests refused: storage prefix differs</td><td co-m-val>0</td>`,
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
	if strings.Contains(body, "console_database") {
		t.Errorf("a console with no copy answered %s", body)
	}
	// The console's own copy is known without the bucket.
	fx.srv.cfg.DatabaseBackup = func() consolebackup.Status {
		return consolebackup.Status{State: consolebackup.Failing, Started: time.Now(), Problem: "no route"}
	}
	if st, body = getRaw(t, fx.ts.URL+"/api/cli/system/backups", owner); st != http.StatusBadGateway ||
		!strings.Contains(body, `"console_database":{"state":"failing","overdue":false,"problem":"no route"}`) {
		t.Errorf("status %d %s, want the console's copy in it", st, body)
	}
}

// TestPlainOffPublishedAndCounted (console half; plain-backup slice 1,
// Task 1): a box's record as the drill's publisher builds it
// (dbverify.MergeLeftOut over a run's verdicts), with one slice-1 host
// passing while daily copies are switched off, is published, read back
// by the restore-test reader and counted on /fleet/backups: the region's
// Daily copies table has the approved "Switched off on the box" row with
// one host, and the JSON carries the count under its reason code. A
// passing host with no plain outcome (outside slice 1) is not counted.
// The ops half, in internal/ops, runs the drill to such a record.
func TestPlainOffPublishedAndCounted(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	now := time.Now().UTC().Truncate(time.Second)
	slice1 := provision.Record{Host: "solo.go.tito.io"}
	resident := provision.Record{Host: "resident.go.tito.io"}
	putDBRecord(t, fx, slice1)
	putDBRecord(t, fx, resident)
	off := ltVerdict(t, fx, slice1, dbverify.ResultPassed, now.Add(-time.Hour))
	off.Plain = fbPlainOf(off, plaincopy.Off)
	rec := dbverify.MergeLeftOut(nil, "box-plain", now, []string{slice1.Host, resident.Host}, map[string]dbverify.Verdict{
		slice1.Host:   off,
		resident.Host: ltVerdict(t, fx, resident, dbverify.ResultPassed, now.Add(-time.Hour)),
	}, nil)
	if err := dbverify.Publish(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	ltReader(t, fx)

	v, err := fx.srv.fleetBackups(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Regions) != 1 || v.Regions[0].Daily == nil {
		t.Fatalf("regions %+v, want one with a daily count", v.Regions)
	}
	want := fleetBackupsDaily{Reasons: map[string]int{"off": 1}}
	if got := *v.Regions[0].Daily; got.Copied != want.Copied || !reflect.DeepEqual(got.Reasons, want.Reasons) {
		t.Fatalf("daily %+v, want %+v", got, want)
	}
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"daily":{"copied":0,"reasons":{"off":1}}`) {
		t.Fatalf("JSON lacks the daily count: %s", body)
	}

	st, _, page := get(t, c, fx.ts.URL+"/fleet/backups")
	if st != http.StatusOK {
		t.Fatalf("status %d:\n%s", st, page)
	}
	main := fbMainOf(t, page)
	fbNoForbiddenWords(t, main)
	for _, w := range []string{
		"<h3 co-h3>Daily copies</h3>",
		`<th scope="col">Last attempt</th><th scope="col">Hosts</th>`,
		`<tr><td>Switched off on the box</td><td>1</td></tr>`,
	} {
		if !strings.Contains(main, w) {
			t.Errorf("the page lacks %s", w)
		}
	}
	if strings.Contains(main, "Copied in the last 2 days") {
		t.Errorf("a copied row with no copy")
	}
	if t.Failed() {
		t.Logf("main:\n%s", main)
	}
}

// TestFleetBackupsDailyRows: the Daily copies table, row by row, in the
// approved words and the mockup's order: copied first in the success
// tone, an upload failure in the warning tone, every other reason as
// plain text, only rows with hosts, and a reason the copy has no words
// for last, as its code. A region with no plain outcome has no table,
// and neither does a view whose tests have not been read.
func TestFleetBackupsDailyRows(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)

	withDaily := fbHealthy()
	withDaily.Daily = &fleetBackupsDaily{Copied: 41, Reasons: map[string]int{
		"put_failed": 1, "plan": 9, "off": 3, "scope": 6, "ha": 2, "trashed": 1, "too_large": 1,
		"record_changed": 1, "not_safe": 1, "claims": 1, "bucket_unverified": 1, "from_the_future": 2,
	}}
	none := fbFailing()
	notLoaded := fbHealthy()
	notLoaded.Daily = withDaily.Daily

	primeFleetBackups(fx.srv, fleetBackupsView{GeneratedAt: fbPageNow, Loaded: true, Complete: true,
		Regions: []fleetBackupsRegion{withDaily, none}})
	_, _, page := get(t, c, fx.ts.URL+"/fleet/backups")
	main := fbMainOf(t, page)
	fbNoForbiddenWords(t, main)
	rows := `<tr><th scope="col">Last attempt</th><th scope="col">Hosts</th></tr>
  <tr><td><span rst-status rst-tone="success">Copied in the last 2 days</span></td><td>41</td></tr>
  <tr><td>Switched off on the box</td><td>3</td></tr>
  <tr><td>Not in the account&#39;s plan</td><td>9</td></tr>
  <tr><td>Not covered yet</td><td>6</td></tr>
  <tr><td>High availability, not covered yet</td><td>2</td></tr>
  <tr><td>App in trash</td><td>1</td></tr>
  <tr><td>Over 4 GiB</td><td>1</td></tr>
  <tr><td>Record changed during the test</td><td>1</td></tr>
  <tr><td><span rst-status rst-tone="warning">Upload failed</span></td><td>1</td></tr>
  <tr><td>Restored file not safe to upload</td><td>1</td></tr>
  <tr><td>Box has claims on</td><td>1</td></tr>
  <tr><td>Data bucket not verified</td><td>1</td></tr>
  <tr><td><code>from_the_future</code></td><td>2</td></tr>
</table>`
	if !strings.Contains(main, rows) {
		t.Fatalf("the daily table is not\n%s\nin:\n%s", rows, main)
	}
	if n := strings.Count(main, "<h3 co-h3>Daily copies</h3>"); n != 1 {
		t.Fatalf("%d daily tables, want the one region with outcomes", n)
	}
	// The table sits after the instances table and before the rows the
	// platform cannot fill yet, as the mockup draws it.
	inst, daily, reach := strings.Index(main, "<h3 co-h3>Instances</h3>"), strings.Index(main, "<h3 co-h3>Daily copies</h3>"), strings.Index(main, "Not reached last run")
	if !(inst < daily && daily < reach) {
		t.Fatalf("daily table out of place: instances %d, daily %d, not reached %d", inst, daily, reach)
	}

	primeFleetBackups(fx.srv, fleetBackupsView{GeneratedAt: fbPageNow, Regions: []fleetBackupsRegion{notLoaded}})
	_, _, page = get(t, c, fx.ts.URL+"/fleet/backups")
	if main := fbMainOf(t, page); strings.Contains(main, "Daily copies") {
		t.Fatalf("a daily table before the tests are read:\n%s", main)
	}
}

// TestFleetBackupsDailyCounts: what the build counts. A host counts once,
// by the accepted test's plain outcome: ok or exists with a copy from
// the last 2 days is copied; a refusal counts under its reason; an
// outcome from before the instance's current copy began (a move since)
// and a test with no outcome are not counted.
func TestFleetBackupsDailyCounts(t *testing.T) {
	f := newFBFx(t)
	now := f.clk.now()
	moved := now.Add(-12 * time.Hour)
	recs := map[string]provision.Record{}
	for _, h := range []string{"ok", "exists", "old", "plan", "plan2", "failed", "moved", "none"} {
		r := provision.Record{Host: fbHost(h)}
		if h == "moved" {
			r.LastMove = &provision.MoveOutcome{At: moved}
		}
		recs[h] = f.record(r)
	}
	plain := func(v dbverify.Verdict, p dbverify.PlainOutcome) dbverify.Verdict {
		if p.Prefix == "" {
			p.Prefix = v.Prefix
		}
		if p.BracketOpenedAt.IsZero() {
			p.BracketOpenedAt = v.BracketOpenedAt
		}
		v.Plain = &p
		return v
	}
	hour := now.Add(-time.Hour)
	f.publish("box-home", now,
		plain(f.verdict(recs["ok"], dbverify.ResultPassed, hour), dbverify.PlainOutcome{LastAttempt: "ok", LastAttemptAt: hour, LastOKAt: hour, LastOKTimeKnown: true}),
		plain(f.verdict(recs["exists"], dbverify.ResultPassed, hour), dbverify.PlainOutcome{LastAttempt: "exists", LastAttemptAt: hour, LastOKAt: now.Add(-30 * time.Hour)}),
		// The last attempt copied, but more than 2 days ago: no row says
		// that (plain_behind's alert does, Task 10).
		plain(f.verdict(recs["old"], dbverify.ResultPassed, now.Add(-50*time.Hour)), dbverify.PlainOutcome{LastAttempt: "ok", LastAttemptAt: now.Add(-50 * time.Hour), LastOKAt: now.Add(-50 * time.Hour), LastOKTimeKnown: true}),
		plain(f.verdict(recs["plan"], dbverify.ResultPassed, hour), dbverify.PlainOutcome{LastAttempt: "plan", LastAttemptAt: hour}),
		plain(f.verdict(recs["plan2"], dbverify.ResultPassed, hour), dbverify.PlainOutcome{LastAttempt: "plan", LastAttemptAt: hour}),
		// A failed test keeps the outcome of the last pass.
		plain(f.verdict(recs["failed"], dbverify.ResultFailed, hour), dbverify.PlainOutcome{LastAttempt: "put_failed", LastAttemptAt: now.Add(-25 * time.Hour), FailedDays: 1}),
		plain(f.verdict(recs["moved"], dbverify.ResultFailed, hour), dbverify.PlainOutcome{LastAttempt: "off", LastAttemptAt: moved.Add(-time.Hour), BracketOpenedAt: moved.Add(-2 * time.Hour)}),
		f.verdict(recs["none"], dbverify.ResultPassed, hour))
	f.load()

	home := fbRegion(t, f.view(), "")
	want := fleetBackupsDaily{Copied: 2, Reasons: map[string]int{"plan": 2, "put_failed": 1}}
	if home.Daily == nil || home.Daily.Copied != want.Copied || !reflect.DeepEqual(home.Daily.Reasons, want.Reasons) {
		t.Fatalf("daily %+v, want %+v", home.Daily, want)
	}
}

// TestFleetBackupsDailyCountsAfterUnverifiedCold: the plain outcome is
// counted apart from the restore test's acceptance. A host passes with
// daily copies off, then its next restore is unverified
// (storage_unavailable); the drill's merge keeps the outcome, and a
// console started fresh, which never saw the pass, still counts it under
// off. The checks that bind an outcome to the instance still hold: an
// outcome about an earlier incarnation, and one from a box gone for over
// 7 days, are not counted.
func TestFleetBackupsDailyCountsAfterUnverifiedCold(t *testing.T) {
	f := newFBFx(t)
	now := f.clk.now()
	cold := f.record(provision.Record{Host: fbHost("cold")})
	recreated := f.record(provision.Record{Host: fbHost("recreated"), CreatedAt: now.Add(-time.Hour)})
	old := recreated // the earlier incarnation: the same name, created before
	old.CreatedAt = now.Add(-30 * 24 * time.Hour)
	gone := f.record(provision.Record{Host: fbHost("gone")})

	t1, t2 := now.Add(-26*time.Hour), now.Add(-2*time.Hour)
	pass := f.verdict(cold, dbverify.ResultPassed, t1)
	pass.Plain = fbPlainOf(pass, plaincopy.Off)
	fleet := []string{cold.Host, recreated.Host}
	run1 := dbverify.MergeLeftOut(nil, "box-home", t1, fleet, map[string]dbverify.Verdict{cold.Host: pass}, nil)
	unver := f.verdict(cold, dbverify.ResultUnverified, t2)
	unver.Reason = "storage_unavailable"
	stale := f.verdict(old, dbverify.ResultUnverified, t2)
	stale.Reason = "storage_unavailable"
	stale.Plain = fbPlainOf(stale, plaincopy.Off)
	run2 := dbverify.MergeLeftOut(run1, "box-home", t2, fleet,
		map[string]dbverify.Verdict{cold.Host: unver, recreated.Host: stale}, nil)
	if p := run2.Hosts[cold.Host].Plain; p == nil || p.LastAttempt != "off" {
		t.Fatalf("sanity: the merge dropped the outcome: %+v", p)
	}
	if err := dbverify.Publish(f.ctx, f.raw, run2); err != nil {
		t.Fatal(err)
	}
	gonePass := f.verdict(gone, dbverify.ResultPassed, now.Add(-8*24*time.Hour))
	gonePass.Plain = fbPlainOf(gonePass, plaincopy.Off)
	f.publish("box-gone", now.Add(-8*24*time.Hour), gonePass)
	f.load()

	home := fbRegion(t, f.view(), "")
	want := fleetBackupsDaily{Reasons: map[string]int{"off": 1}}
	if home.Daily == nil || home.Daily.Copied != 0 || !reflect.DeepEqual(home.Daily.Reasons, want.Reasons) {
		t.Fatalf("daily %+v, want %+v", home.Daily, want)
	}
}

// fbPlainOf is the plain outcome the drill records with v: reason, at v's
// verdict time, bound to v's prefix and bracket.
func fbPlainOf(v dbverify.Verdict, reason plaincopy.Reason) *dbverify.PlainOutcome {
	return &dbverify.PlainOutcome{LastAttempt: string(reason), LastAttemptAt: v.VerifiedAt, Prefix: v.Prefix, BracketOpenedAt: v.BracketOpenedAt}
}

// TestFleetBackupsDailyBindsPrefixAndBracket (astra R2 P2.1), with the
// prefix check on (this console's data bucket configured), through the
// drill's merge and a cold reader:
//   - a host passes on replica prefix A and records off; its next drill
//     uses prefix B, this console's, and is unverified. The merge carries
//     A's outcome onto B's verdict, which the prefix check accepts, but
//     the outcome is bound to A: not counted;
//   - an attempt whose bracket opened before the instance's move closed,
//     though it finished after: not counted;
//   - a host whose outcome was made on this console's prefix after its
//     move: counted.
func TestFleetBackupsDailyBindsPrefixAndBracket(t *testing.T) {
	f := newFBFx(t)
	f.srv.cfg.HibernateBucket, f.srv.cfg.HibernatePrefix = "instances", "hib"
	now := f.clk.now()
	own := func(h string) string { return activator.HibernatePrefix("hib", h) }
	swapped := f.record(provision.Record{Host: fbHost("swapped")})
	moveAt := now.Add(-3 * time.Hour)
	straddle := f.record(provision.Record{Host: fbHost("straddle"), LastMove: &provision.MoveOutcome{At: moveAt}})
	good := f.record(provision.Record{Host: fbHost("good"), LastMove: &provision.MoveOutcome{At: moveAt}})

	t1, t2 := now.Add(-26*time.Hour), now.Add(-2*time.Hour)
	passA := f.verdict(swapped, dbverify.ResultPassed, t1)
	passA.Prefix = "old-hib/" + swapped.Host
	passA.Plain = fbPlainOf(passA, plaincopy.Off)
	// The bracket opened before the move closed; the pass and its
	// attempt finished after.
	cross := f.verdict(straddle, dbverify.ResultPassed, now.Add(-time.Hour))
	cross.Prefix, cross.BracketOpenedAt = own(straddle.Host), moveAt.Add(-time.Minute)
	cross.Plain = fbPlainOf(cross, plaincopy.Off)
	fine := f.verdict(good, dbverify.ResultPassed, now.Add(-time.Hour))
	fine.Prefix = own(good.Host)
	fine.Plain = fbPlainOf(fine, plaincopy.Off)
	fleet := []string{swapped.Host, straddle.Host, good.Host}
	run1 := dbverify.MergeLeftOut(nil, "box-home", t1, fleet, map[string]dbverify.Verdict{swapped.Host: passA}, nil)
	unverB := f.verdict(swapped, dbverify.ResultUnverified, t2)
	unverB.Reason, unverB.Prefix = "storage_unavailable", own(swapped.Host)
	run2 := dbverify.MergeLeftOut(run1, "box-home", now, fleet,
		map[string]dbverify.Verdict{swapped.Host: unverB, straddle.Host: cross, good.Host: fine}, nil)
	if p := run2.Hosts[swapped.Host].Plain; p == nil || run2.Hosts[swapped.Host].Prefix != own(swapped.Host) {
		t.Fatalf("sanity: the merge did not carry A's outcome onto B's verdict: %+v", run2.Hosts[swapped.Host])
	}
	if err := dbverify.Publish(f.ctx, f.raw, run2); err != nil {
		t.Fatal(err)
	}
	f.load()

	home := fbRegion(t, f.view(), "")
	want := map[string]int{"off": 1}
	if home.Daily == nil || home.Daily.Copied != 0 || !reflect.DeepEqual(home.Daily.Reasons, want) {
		t.Fatalf("daily %+v, want %v", home.Daily, want)
	}
}
