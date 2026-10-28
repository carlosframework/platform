package console

// Usage of instances on custom domains (#390 follow-up): no hostname names
// their account, so only the box's tenant tag can, and the statements read
// hourly rollups. The box rolls each tenant's tagged samples up on their own
// (metrics.HourAgg.Owned). Two boxes as in usageattrib_test.go; each box's
// samples are tagged by the box's own rule over its real registry
// (boxSample: metrics.Vouched, metrics.TagUnits), rolled up by
// metrics.RollupHour and stored by metrics.UpsertRollup; the passes are the
// real sweepUsage and statementsPass.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/usage"
)

// rollTaggedHour writes one hour of box's rollup from 60 one-minute
// samples of host's unit: the first tagged of them read while live names
// the activator's entry, the rest with no live entry (so untagged), each
// tagged by the box's rule over reg.
func rollTaggedHour(t *testing.T, tb *twoBoxes, box string, hour time.Time, host string, live map[string]metrics.Live, tagged int) {
	t.Helper()
	var samples []metrics.Sample
	for i := 0; i < 60; i++ {
		l := live
		if i >= tagged {
			l = nil
		}
		samples = append(samples, boxSample(t, tb.regB, l, hour.Add(time.Duration(i)*time.Minute),
			map[string]metrics.UnitSample{execUnit(host): busy()}))
	}
	if err := metrics.UpsertRollup(context.Background(), tb.fx.rel, box, hour, metrics.RollupHour(samples)); err != nil {
		t.Fatal(err)
	}
}

// TestUsageTaggedCustomDomainCounted: an instance on a custom domain on
// box B is counted for its owner for exactly the samples B tagged with it:
// a whole tagged hour, two thirds of a part-tagged hour, nothing of an
// untagged hour, and nothing charged to the platform.
func TestUsageTaggedCustomDomainCounted(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.fx.srv.cfg.AppsDomain = nsAppsDomain
	tb.fx.srv.cfg.BoxLabel = status.Label("box-a")
	tb.setUp(t, false) // remoteHost (shop.example.com, a custom domain) on B
	boxB := status.Label("box-b")
	live := map[string]metrics.Live{remoteHost: {Account: tb.sqid, App: "shop", Entry: 1}}
	hours := hoursAfter(time.Now(), 4)
	rollTaggedHour(t, tb, boxB, hours[0], remoteHost, live, 60)
	rollTaggedHour(t, tb, boxB, hours[1], remoteHost, live, 40)
	rollTaggedHour(t, tb, boxB, hours[2], remoteHost, live, 0)

	logs := captureLog(t)
	attrib, err := tb.fx.srv.passAttribution()
	if err != nil {
		t.Fatal(err)
	}
	sweep, err := tb.fx.srv.sweepUsage(context.Background(), tb.fx.srv.cfg.Releases, hours[0], hours[3], attrib)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "owner instance_hours", sweep.PerAccount[tb.sqid][usage.MeterInstanceHours], 1+40.0/60)
	near(t, "owner cpu_core_hours", sweep.PerAccount[tb.sqid][usage.MeterCPUCoreHours], 0.5*(1+40.0/60))
	near(t, "owner mem_gb_hours", sweep.PerAccount[tb.sqid][usage.MeterMemGBHours], 1+40.0/60)
	near(t, "ops instance_hours", sweep.PerAccount[release.OpsAccount][usage.MeterInstanceHours], 0)
	if !strings.Contains(logs.String(), execUnit(remoteHost)) || !strings.Contains(logs.String(), "counted against no account") {
		t.Fatalf("the untagged part was not logged as counted against no account:\n%s", logs.String())
	}
	// The statement (the write pass) counts the same.
	near(t, "statement instance_hours", statement(t, tb.fx, hours[3], tb.sqid)[usage.MeterInstanceHours], 1+40.0/60)
}

// TestUsageTaggedReusedHostname: the custom hostname was another
// account's, which deleted it; this account created it again, and B (no
// lifetime judge) kept the predecessor's row and process. B tags those
// hours with the predecessor, and they are the predecessor's, never this
// account's. When B's row names this account while the predecessor's
// entry still stops, B vouches nothing: those hours count for no one.
func TestUsageTaggedReusedHostname(t *testing.T) {
	tb := newTwoBoxes(t)
	fx := tb.fx
	fx.srv.cfg.AppsDomain = nsAppsDomain
	fx.srv.cfg.BoxLabel = status.Label("box-a")
	ctx := context.Background()
	now := time.Now()
	const rivalID int64 = 6464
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
	bob := cliToken(t, fx, "bob@keymail.dev", "code-usage-tag-reuse-bob")
	fx.setUser("paul@keymail.dev")
	tb.create(t, bob, rival, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	if code, _, out := rawReq(t, http.MethodDelete, instancesURL(fx, rival, "shop")+"/"+remoteHost, bob, ""); code/100 != 2 {
		t.Fatalf("rival delete = %d %s", code, out)
	}
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	if rt, _ := tb.regB.Get(remoteHost); rt == nil || rt.Account != rival {
		t.Fatalf("fixture: B's row = %+v, want the rival's still", rt)
	}
	boxB := status.Label("box-b")
	rivalLive := map[string]metrics.Live{remoteHost: {Account: rival, App: "shop", Entry: 1}}
	created := recordOf(t, fx, tb.sqid, "shop", remoteHost).CreatedAt.UTC().Truncate(time.Hour)
	era := []time.Time{created, created.Add(time.Hour)}
	rollTaggedHour(t, tb, boxB, era[0], remoteHost, rivalLive, 60)

	// B withdraws the predecessor's row and mints this account's (a box
	// with a lifetime judge); the rival's entry is still stopping.
	if err := tb.regB.Delete(remoteHost); err != nil {
		t.Fatal(err)
	}
	tb.reconcile(t, "v3")
	if rt, _ := tb.regB.Get(remoteHost); rt == nil || rt.Account != tb.sqid {
		t.Fatalf("fixture: B's row = %+v, want this account's", rt)
	}
	rollTaggedHour(t, tb, boxB, era[1], remoteHost, rivalLive, 60)

	attrib, err := fx.srv.passAttribution()
	if err != nil {
		t.Fatal(err)
	}
	sweep, err := fx.srv.sweepUsage(ctx, fx.srv.cfg.Releases, era[0], era[1].Add(time.Hour), attrib)
	if err != nil {
		t.Fatal(err)
	}
	near(t, "this account's instance_hours", sweep.PerAccount[tb.sqid][usage.MeterInstanceHours], 0)
	near(t, "the predecessor's instance_hours (its own process, tagged)", sweep.PerAccount[rival][usage.MeterInstanceHours], 1)
	near(t, "ops instance_hours", sweep.PerAccount[release.OpsAccount][usage.MeterInstanceHours], 0)
}

// TestUnchargedSamples (Astra, round 1, P2): a tagged sample with only a
// memory reading and an untagged one with CPU and memory leave one
// untagged minute, not zero.
func TestUnchargedSamples(t *testing.T) {
	whole := map[string]metrics.Agg{"cpu": {N: 1}, "mem_bytes": {N: 2}}
	owned := map[string]metrics.Agg{"mem_bytes": {N: 1}}
	if n := unchargedSamples(whole, []map[string]metrics.Agg{owned}); n != 1 {
		t.Fatalf("uncharged = %d, want 1", n)
	}
	if n := unchargedSamples(map[string]metrics.Agg{"cpu": {N: 60}, "mem_bytes": {N: 60}}, []map[string]metrics.Agg{{"cpu": {N: 60}, "mem_bytes": {N: 60}}}); n != 0 {
		t.Fatalf("a fully tagged hour leaves %d", n)
	}
	if n := unchargedSamples(map[string]metrics.Agg{"mem_bytes": {N: 5}}, nil); n != 5 {
		t.Fatalf("an untagged memory-only hour = %d, want 5", n)
	}
}
