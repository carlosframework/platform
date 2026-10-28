package console

// Usage attribution across boxes (#390). The fixture is
// remoteinstances_test.go's: two boxes and one bucket, instances created and
// deleted through the console's doors, minted by each box's real reconcile
// pass, reported by each box's real status snapshot. The app's domain is the
// account's own platform namespace (<sqid>.<apps domain>), as the console's
// enable door pins it. Each box's hourly rollups are written by the box's
// own code (metrics.RollupHour over raw samples, then metrics.UpsertRollup),
// and the passes under test are the console's real statementsPass,
// censusPass and status door.

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/usage"
)

// rollHour writes one hour of a box's day rollup the way the box's metrics
// loop does: n one-minute samples of unit, rolled up by metrics.RollupHour
// and stored by metrics.UpsertRollup. Units already in the hour are kept.
func rollHour(t *testing.T, rel release.Store, box string, hour time.Time, units map[string]metrics.UnitSample, n int) {
	t.Helper()
	ctx := context.Background()
	var samples []metrics.Sample
	for i := 0; i < n; i++ {
		us := map[string]metrics.UnitSample{}
		for name, u := range units {
			us[name] = u
		}
		samples = append(samples, metrics.Sample{At: hour.Add(time.Duration(i) * time.Minute), Units: us})
	}
	agg := metrics.RollupHour(samples)
	raw, _, err := rel.Get(ctx, metrics.DayKey(box, hour.UTC().Format("2006-01-02")))
	if err == nil {
		var day metrics.DayRollup
		if err := json.Unmarshal(raw, &day); err != nil {
			t.Fatal(err)
		}
		if prev, ok := day.Hours[hour.UTC().Format("15")]; ok {
			for name, u := range prev.Units {
				if _, mine := agg.Units[name]; !mine {
					agg.Units[name] = u
				}
			}
		}
	}
	if err := metrics.UpsertRollup(ctx, rel, box, hour, agg); err != nil {
		t.Fatal(err)
	}
}

// busy is one full minute of an instance: half a core and 1 GB, so an hour of
// 60 samples is 1 instance-hour, 0.5 core-hours and 1 GB-hour.
func busy() metrics.UnitSample {
	return metrics.UnitSample{CPUFrac: p(0.5), MemBytes: pi64(1e9)}
}

// hoursAfter is n whole UTC hours, the first starting after t, all in one
// calendar month: a statement covers one month, so a window that would
// cross into the next starts at that month's first hour instead.
func hoursAfter(t time.Time, n int) []time.Time {
	first := t.UTC().Truncate(time.Hour).Add(time.Hour)
	if last := first.Add(time.Duration(n) * time.Hour); last.Month() != first.Month() {
		y, m, _ := last.Date()
		first = time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)
	}
	out := make([]time.Time, n)
	for i := range out {
		out[i] = first.Add(time.Duration(i) * time.Hour)
	}
	return out
}

// statement runs the real statements pass at now and reads acct's month.
func statement(t *testing.T, fx *consoleFixture, now time.Time, acct string) map[string]float64 {
	t.Helper()
	if err := fx.srv.statementsPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	raw, _, err := fx.rel.Get(context.Background(), usage.StatementKey(acct, usage.MonthOf(now)))
	if err != nil {
		t.Fatalf("statement %s %s: %v", acct, usage.MonthOf(now), err)
	}
	var st usage.Statement
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st.Meters
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func recordOf(t *testing.T, fx *consoleFixture, acct, app, host string) provision.Record {
	t.Helper()
	recs, _, err := provision.ListRecords(context.Background(), fx.rel, acct, app, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.Host == host {
			return r
		}
	}
	t.Fatalf("no record of %s in %s/%s", host, acct, app)
	return provision.Record{}
}

// nsAppsDomain is the fixture console's platform apps domain.
const nsAppsDomain = "oncarlos.test"

// nsHost is a host in account sqid's platform namespace.
func nsHost(label, sqid string) string { return label + "." + sqid + "." + nsAppsDomain }

// inNamespace points the fixture's shop app at the account's own platform
// namespace, the domain the console's enable door pins a self-serve app to.
func (tb *twoBoxes) inNamespace(t *testing.T) {
	t.Helper()
	tb.fx.srv.cfg.AppsDomain = nsAppsDomain
	tb.fx.srv.cfg.BoxLabel = status.Label("box-a")
	if err := provision.PutManifest(context.Background(), tb.fx.rel, tb.sqid, "shop", shopManifest("shop", tb.sqid+"."+nsAppsDomain)); err != nil {
		t.Fatal(err)
	}
}

// reportBoth writes both boxes' status snapshots from their registries.
func (tb *twoBoxes) reportBoth(t *testing.T) {
	t.Helper()
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	report(t, tb.fx.rel, regA, "box-a", "ie", time.Now(), nil, 1024)
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	tb.fresh()
}

// TestUsageTwoBoxTenant: one account with an instance on the console's box,
// one on box B and a sidecar on B. All their hours are the account's, in the
// statement, the census and `carlos status --instances`; the platform's own
// unit stays with the ops account. On main the remote hours went to ops.
func TestUsageTwoBoxTenant(t *testing.T) {
	tb := newTwoBoxes(t)
	fx := tb.fx
	tb.inNamespace(t)
	remote, local := nsHost("eu", tb.sqid), nsHost("ie", tb.sqid)
	tb.create(t, tb.token, tb.sqid, "shop", remote, "uk", "")
	tb.create(t, tb.token, tb.sqid, "shop", local, "ie", "")
	tb.reconcile(t, "v3")
	if rt, _ := tb.regB.Get(remote); rt == nil {
		t.Fatal("fixture: box B did not mint the uk instance")
	}
	tb.reportBoth(t)
	// A sidecar of a second app, which has no instance anywhere.
	if _, err := fx.st.CreateAppIn(5151, "worker", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	side := provision.SidecarHost("bot", "worker", tb.sqid)
	if err := provision.CreateSidecarRecord(context.Background(), fx.rel, provision.SidecarRecord{Schema: 1, Name: "bot",
		Host: side, App: "worker", Account: tb.sqid, Region: "uk", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	boxA, boxB := status.Label("box-a"), status.Label("box-b")

	hours := hoursAfter(time.Now(), 3)
	rollHour(t, fx.rel, boxA, hours[0], map[string]metrics.UnitSample{execUnit(local): busy()}, 60)
	rollHour(t, fx.rel, boxB, hours[0], map[string]metrics.UnitSample{execUnit(remote): busy(), "carlos-edge.service": busy()}, 60)
	// A unit-backed instance is never tagged by its box; its host still
	// names its account. And the sidecar.
	rollHour(t, fx.rel, boxB, hours[1], map[string]metrics.UnitSample{activator.UnitName(remote): busy(), execUnit(side): busy()}, 60)

	ours := statement(t, fx, hours[2], tb.sqid)
	near(t, "instance_hours", ours[usage.MeterInstanceHours], 4)
	near(t, "cpu_core_hours", ours[usage.MeterCPUCoreHours], 2)
	near(t, "mem_gb_hours", ours[usage.MeterMemGBHours], 4)
	ops := statement(t, fx, hours[2], release.OpsAccount)
	near(t, "ops instance_hours (the edge on B)", ops[usage.MeterInstanceHours], 1)

	date := usage.DayOf(hours[2])
	if err := fx.srv.censusPass(context.Background(), date); err != nil {
		t.Fatal(err)
	}
	raw, _, err := fx.rel.Get(context.Background(), usage.CensusDayKey(date))
	if err != nil {
		t.Fatal(err)
	}
	var day usage.CensusDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	if got, want := day.Accounts[tb.sqid], (usage.CensusAccount{Apps: 2, Routes: 3}); got != want {
		t.Fatalf("census %s = %+v, want %+v (an instance on each box and the sidecar-only app)", tb.sqid, got, want)
	}

	// The live view: B's unit is the account's shop, not the platform's.
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	writeSamples(t, fx.rel, boxB, metrics.Sample{At: time.Now().UTC(), Units: map[string]metrics.UnitSample{execUnit(remote): {CPUFrac: p(0.2)}}})
	tb.fresh()
	var found bool
	for _, r := range statusInstanceRows(t, fx, tb.token, "?account="+tb.sqid) {
		if r.Unit == execUnit(remote) {
			found = true
			if r.Box != boxB || r.Host != remote || r.App != "shop" || r.Platform || r.Unattributed {
				t.Fatalf("status --instances row = %+v, want B's unit as the account's shop instance", r)
			}
		}
	}
	if !found {
		t.Fatal("status --instances --account left out B's instance")
	}
}

// TestUsageReusedHostname: a hostname reused across accounts. Outside every
// account's namespace (a custom domain, here shop.example.com) nothing says
// whose process a box ran in which hour: the record, B's row and B's report
// all name the successor now, and B kept the predecessor's row after the
// successor's record existed. So neither account is charged for any of it,
// and the hours are logged. Inside a namespace the reuse cannot happen: the
// rival cannot create a host in this account's namespace.
func TestUsageReusedHostname(t *testing.T) {
	tb := newTwoBoxes(t)
	fx := tb.fx
	fx.srv.cfg.AppsDomain = nsAppsDomain
	fx.srv.cfg.BoxLabel = status.Label("box-a")
	ctx := context.Background()
	now := time.Now()
	const rivalID int64 = 6363
	rival := accountSqid(rivalID)
	if err := fx.st.CreateAccount(rivalID, rival, "Rival", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(rivalID, "shop", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := WriteAccountManifest(ctx, fx.rel, rivalID, rival, "Rival", now); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, fx.rel, rival, "shop", shopManifest("shop", "shop.example.com")); err != nil {
		t.Fatal(err)
	}
	shipAndPromote(t, fx, rival, "shop", "v3", "stable")
	bob := cliToken(t, fx, "bob@keymail.dev", "code-usage-reuse-bob")
	fx.setUser("paul@keymail.dev")

	tb.create(t, bob, rival, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	if code, _, out := rawReq(t, http.MethodDelete, instancesURL(fx, rival, "shop")+"/"+remoteHost, bob, ""); code/100 != 2 {
		t.Fatalf("rival delete = %d %s", code, out)
	}
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	// B keeps the rival's row (and process) after this account's record
	// exists: reconcile with no lifetime judge leaves another tenant's row.
	tb.reconcile(t, "v3")
	if rt, _ := tb.regB.Get(remoteHost); rt == nil || rt.Account != tb.sqid && rt.Account != rival {
		t.Fatalf("fixture: B's row = %+v", rt)
	}
	tb.reportBoth(t)

	boxB := status.Label("box-b")
	created := recordOf(t, fx, tb.sqid, "shop", remoteHost).CreatedAt.UTC().Truncate(time.Hour)
	era := []time.Time{created.Add(-time.Hour), created, created.Add(time.Hour), created.Add(2 * time.Hour)}
	for _, h := range era {
		rollHour(t, fx.rel, boxB, h, map[string]metrics.UnitSample{execUnit(remoteHost): busy()}, 60)
	}

	logs := captureLog(t)
	attrib, err := fx.srv.passAttribution()
	if err != nil {
		t.Fatal(err)
	}
	sweep, err := fx.srv.sweepUsage(ctx, fx.srv.cfg.Releases, era[0], era[3], attrib)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "this account's instance_hours", sweep.PerAccount[tb.sqid][usage.MeterInstanceHours], 0)
	near(t, "the rival's instance_hours", sweep.PerAccount[rival][usage.MeterInstanceHours], 0)
	near(t, "ops instance_hours", sweep.PerAccount[release.OpsAccount][usage.MeterInstanceHours], 0)
	if !strings.Contains(logs.String(), execUnit(remoteHost)) || !strings.Contains(logs.String(), "counted against no account") {
		t.Fatalf("the unattributed hours were not logged:\n%s", logs.String())
	}

	// The rival cannot take a host in this account's namespace.
	if code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, rival, "shop"), bob, `{"host":"`+nsHost("eu", tb.sqid)+`","region":"uk"}`); code == http.StatusCreated {
		t.Fatalf("the rival created a host in this account's namespace: %s", out)
	}
}

// TestUsageSameAccountRecreate: inside its namespace an account's hostname
// deleted and created again, on another box, is its own throughout, so the
// re-run statement keeps every hour.
func TestUsageSameAccountRecreate(t *testing.T) {
	tb := newTwoBoxes(t)
	fx := tb.fx
	tb.inNamespace(t)
	host := nsHost("eu", tb.sqid)
	tb.create(t, tb.token, tb.sqid, "shop", host, "ie", "")
	tb.reconcile(t, "v3")
	hours := hoursAfter(time.Now(), 3)
	rollHour(t, fx.rel, status.Label("box-a"), hours[0], map[string]metrics.UnitSample{execUnit(host): busy()}, 60)
	if code, _, out := rawReq(t, http.MethodDelete, instancesURL(fx, tb.sqid, "shop")+"/"+host, tb.token, ""); code/100 != 2 {
		t.Fatalf("delete = %d %s", code, out)
	}
	tb.reconcile(t, "v3")
	tb.create(t, tb.token, tb.sqid, "shop", host, "uk", "")
	tb.reconcile(t, "v3")
	rollHour(t, fx.rel, status.Label("box-b"), hours[1], map[string]metrics.UnitSample{execUnit(host): busy()}, 60)
	near(t, "instance_hours", statement(t, fx, hours[2], tb.sqid)[usage.MeterInstanceHours], 2)
}

// TestStatementRerunAcrossAMove: an instance runs on the console's box, its
// record is re-homed to another region and box B mints it (the console's box
// drops its route). The statement is re-run over the whole month after the
// move, and keeps the hours from before it. On main the re-run moved them to
// ops.
func TestStatementRerunAcrossAMove(t *testing.T) {
	tb := newTwoBoxes(t)
	fx := tb.fx
	tb.inNamespace(t)
	ctx := context.Background()
	host := nsHost("ie", tb.sqid)
	tb.create(t, tb.token, tb.sqid, "shop", host, "ie", "")
	tb.reconcile(t, "v3")
	regA, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if rt, _ := regA.Get(host); rt == nil {
		t.Fatal("fixture: the console's box did not mint the ie instance")
	}
	boxA, boxB := status.Label("box-a"), status.Label("box-b")
	hours := hoursAfter(time.Now(), 6)
	for _, h := range hours[:3] {
		rollHour(t, fx.rel, boxA, h, map[string]metrics.UnitSample{execUnit(host): busy()}, 60)
	}
	near(t, "before the move", statement(t, fx, hours[3], tb.sqid)[usage.MeterInstanceHours], 3)

	if err := provision.SetRecordRegion(ctx, fx.rel, tb.sqid, "shop", host, "uk"); err != nil {
		t.Fatal(err)
	}
	tb.reconcile(t, "v3")
	if rt, _ := regA.Get(host); rt != nil {
		t.Fatalf("fixture: the console's box still routes the moved instance: %+v", rt)
	}
	if rt, _ := tb.regB.Get(host); rt == nil {
		t.Fatal("fixture: box B did not mint the moved instance")
	}
	for _, h := range hours[3:5] {
		rollHour(t, fx.rel, boxB, h, map[string]metrics.UnitSample{execUnit(host): busy()}, 60)
	}
	ours := statement(t, fx, hours[5], tb.sqid)
	near(t, "after the move, re-run", ours[usage.MeterInstanceHours], 5)
	near(t, "cpu after the move", ours[usage.MeterCPUCoreHours], 2.5)
	near(t, "ops after the move", statement(t, fx, hours[5], release.OpsAccount)[usage.MeterInstanceHours], 0)
}

// TestUsageUnknownInstanceCountsNowhere: a tenant's unit whose account
// nothing establishes for the whole hour is nobody's: an untagged instance on
// a custom domain (even one B's report and B's registry name now), a host
// under the namespace of no live account, and a unit stamped on a tenant's
// console-box route, on either box. It is not platform overhead, so ops is
// not charged either; it is logged. A unit stamped on the platform's own
// route stays the platform's.
func TestUsageUnknownInstanceCountsNowhere(t *testing.T) {
	tb := newTwoBoxes(t)
	fx := tb.fx
	tb.inNamespace(t)
	boxA, boxB := status.Label("box-a"), status.Label("box-b")
	if err := tb.regB.Upsert(registry.Route{Host: "hand.example.com", Kind: "instance", Status: "ready",
		Account: "cdef", App: "widgets", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	fx.addRoute(t, registry.Route{Host: "bespoke.example.com", Kind: "instance", Status: "ready", App: "bespoke", Account: "cdef", Unit: "carlos-bespoke.service"})
	fx.addRoute(t, registry.Route{Host: "console.example.com", Kind: "instance", Status: "ready", App: "console", Unit: "console.service"})
	tb.reportBoth(t)

	hours := hoursAfter(time.Now(), 2)
	rollHour(t, fx.rel, boxB, hours[0], map[string]metrics.UnitSample{
		execUnit("stray.example.com"): busy(),
		execUnit("hand.example.com"):  busy(),
		execUnit(nsHost("x", "zzzq")): busy(),
		// The bare <sqid>.<apps domain>: a pre-accounts <app>.<apps domain>
		// host could share its name with a sqid, so it names no account.
		execUnit(tb.sqid + "." + nsAppsDomain): busy(),
		"carlos-bespoke.service":               busy(),
		activator.UnitName("a.b.c.de"):         busy(),
	}, 60)
	rollHour(t, fx.rel, boxA, hours[0], map[string]metrics.UnitSample{"carlos-bespoke.service": busy(), "console.service": busy()}, 60)
	logs := captureLog(t)
	near(t, "ops instance_hours (console.service only)", statement(t, fx, hours[1], release.OpsAccount)[usage.MeterInstanceHours], 1)
	near(t, "the account whose bare domain was sampled", statement(t, fx, hours[1], tb.sqid)[usage.MeterInstanceHours], 0)
	if raw, _, err := fx.rel.Get(context.Background(), usage.StatementKey("cdef", usage.MonthOf(hours[1]))); err == nil {
		var st usage.Statement
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		near(t, "cdef instance_hours", st.Meters[usage.MeterInstanceHours], 0)
	}
	for _, u := range []string{execUnit("stray.example.com"), execUnit("hand.example.com"), execUnit(nsHost("x", "zzzq")), "carlos-bespoke.service on box " + boxA, "carlos-bespoke.service on box " + boxB} {
		if !strings.Contains(logs.String(), u) {
			t.Fatalf("%s was not logged as unattributed:\n%s", u, logs.String())
		}
	}
}

// TestStatusInstancesAcrossBoxes: the live view joins each sample to its
// owner by the box's tag or the host's namespace. A sample its box tagged
// names its tenant; an instance unit nothing establishes is marked
// unattributed rather than charged to the platform.
func TestStatusInstancesAcrossBoxes(t *testing.T) {
	tb := newTwoBoxes(t)
	fx := tb.fx
	tb.inNamespace(t)
	remote := nsHost("eu", tb.sqid)
	tb.create(t, tb.token, tb.sqid, "shop", remote, "uk", "")
	tb.reconcile(t, "v3")
	tb.reportBoth(t)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	boxB := status.Label("box-b")
	writeSamples(t, fx.rel, boxB, metrics.Sample{At: time.Now().UTC(), Units: map[string]metrics.UnitSample{
		execUnit(remote):                {CPUFrac: p(0.2)},
		execUnit("tagged.example.com"):  {CPUFrac: p(0.3), Owner: &metrics.Owner{Account: "cdef", App: "widgets"}},
		execUnit("nobodys.example.com"): {CPUFrac: p(0.4)},
		"carlos-edge.service":           {CPUFrac: p(0.1)},
	}})
	tb.fresh()
	got := map[string]apiStatusInstance{}
	for _, r := range statusInstanceRows(t, fx, tb.token, "") {
		got[r.Unit] = r
	}
	if r := got[execUnit(remote)]; r.Account != tb.sqid || r.App != "shop" || r.Host != remote || r.Platform || r.Unattributed {
		t.Errorf("remote instance = %+v, want this account's shop", r)
	}
	if r := got[execUnit("tagged.example.com")]; r.Account != "cdef" || r.App != "widgets" || r.Host != "tagged.example.com" || r.Unattributed {
		t.Errorf("tagged sample = %+v, want the tenant its box vouched for", r)
	}
	if r := got[execUnit("nobodys.example.com")]; !r.Unattributed || r.Account != "" || r.Platform || r.Host != "nobodys.example.com" {
		t.Errorf("unknown instance = %+v, want it unattributed, not the platform's", r)
	}
	if r := got["carlos-edge.service"]; !r.Platform || r.Account != release.OpsAccount {
		t.Errorf("edge = %+v, want platform overhead", r)
	}
}

// TestCensusRecordsAcrossBoxes: the census counts records wherever they run,
// does not count an app in the Trash even while its console-box route is
// still there, and refuses the day when a record will not decode (the day is
// create-only).
func TestCensusRecordsAcrossBoxes(t *testing.T) {
	tb := newTwoBoxes(t)
	fx := tb.fx
	tb.inNamespace(t)
	ctx := context.Background()
	tb.create(t, tb.token, tb.sqid, "shop", nsHost("eu", tb.sqid), "uk", "")
	tb.create(t, tb.token, tb.sqid, "shop", nsHost("ie", tb.sqid), "ie", "")
	tb.reconcile(t, "v3")
	// Trash the app; the console box's route is still there until its
	// domains pass withdraws it.
	if err := fx.st.TrashAppRow(5151, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	regA, _ := registry.Open(fx.regPath)
	if rt, _ := regA.Get(nsHost("ie", tb.sqid)); rt == nil {
		t.Fatal("fixture: the console box's route is gone")
	}
	date := usage.DayOf(time.Now())
	if err := fx.srv.censusPass(ctx, date); err != nil {
		t.Fatal(err)
	}
	raw, _, err := fx.rel.Get(ctx, usage.CensusDayKey(date))
	if err != nil {
		t.Fatal(err)
	}
	var day usage.CensusDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	if got, ok := day.Accounts[tb.sqid]; ok {
		t.Fatalf("census counts the trashed app: %+v", got)
	}

	// A record that does not decode: no day is written.
	next := usage.DayOf(time.Now().Add(24 * time.Hour))
	if _, err := fx.rel.Put(ctx, provision.RecordKey(tb.sqid, "shop", "bad."+tb.sqid+"."+nsAppsDomain), []byte(`{"schema":1,`), ""); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.censusPass(ctx, next); err == nil {
		t.Fatal("census with an undecodable record succeeded")
	}
	if _, _, err := fx.rel.Get(ctx, usage.CensusDayKey(next)); err == nil {
		t.Fatal("census with an undecodable record wrote its day")
	}
}
