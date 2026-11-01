package console

// CPU and memory for instances on other boxes, with samples tagged by the
// box with the tenant whose process they measured
// (docs/superpowers/notes/remote-instance-metrics.md). The fixture is
// remoteinstances_test.go's: two boxes and one bucket, instances created
// through the console's create and delete doors, minted by each box's real
// reconcile pass, reported by each box's real status snapshot. Each box's
// samples are tagged by the box's own rule (metrics.Vouched over the box's
// real registry rows, then metrics.TagUnits), with the box activator's
// view of its live entries as the one stand-in, and written with
// metrics.WriteRaw as the sampler's flush writes them.

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// boxSample is one sampler tick on a box: units read at at, tagged by the
// box's rule over its own registry rows and its activator's live entries.
func boxSample(t *testing.T, reg *registry.Registry, live map[string]metrics.Live, at time.Time, units map[string]metrics.UnitSample) metrics.Sample {
	t.Helper()
	routes, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	v := metrics.Vouched(routes, live, nil)
	metrics.TagUnits(units, v, v)
	return metrics.Sample{At: at, Units: units}
}

// writeSamples flushes a box's samples, one raw chunk per hour, replacing
// what the hour held.
func writeSamples(t *testing.T, rel release.Store, box string, samples ...metrics.Sample) {
	t.Helper()
	byHour := map[string][]metrics.Sample{}
	var hours []string
	for _, s := range samples {
		h := metrics.HourOf(s.At)
		if _, ok := byHour[h]; !ok {
			hours = append(hours, h)
		}
		byHour[h] = append(byHour[h], s)
	}
	for _, h := range hours {
		if err := metrics.WriteRaw(context.Background(), rel, metrics.RawChunk{V: 1, Box: box, Hour: h, Samples: byHour[h]}); err != nil {
			t.Fatal(err)
		}
	}
}

// fresh drops the console's held reads, as a minute passing would.
func (tb *twoBoxes) fresh() {
	tb.fx.srv.boxReports.expire()
	tb.fx.srv.metricsCache = metricsCache{}
}

func execUnit(host string) string { return "carlos-exec@" + host }

// remoteMetricsRow is the remote row's metrics row from the app pages' own
// reader (appResourceMetrics), or a zero row.
func (tb *twoBoxes) remoteMetricsRow(t *testing.T, host string) InstanceMetrics {
	t.Helper()
	views, err := tb.fx.srv.assembleApps(context.Background(), tb.sqid, []string{"shop"})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range tb.fx.srv.appResourceMetrics(context.Background(), &views[0], tb.account(t)) {
		if m.Host == host {
			return m
		}
	}
	return InstanceMetrics{}
}

// noRemoteReadings fails if any app page, the remote row's metrics or
// `carlos instances list` carries one of bad, or calls the remote row
// Running from a reading.
func (tb *twoBoxes) noRemoteReadings(t *testing.T, bad ...string) {
	t.Helper()
	if m := tb.remoteMetricsRow(t, remoteHost); m.Reporting() || m.CPUFrac != nil || m.MemBytes != nil || m.SparkCPU != "" || m.SparkMem != "" {
		t.Fatalf("the remote row carries a reading: %+v", m)
	}
	for _, path := range []string{"/apps/shop", "/apps/shop/instances", "/apps/shop/instances/" + remoteHost} {
		body := stripSharedStyle(t, tb.page(t, path))
		for _, b := range bad {
			if strings.Contains(body, b) {
				t.Fatalf("%s shows %q:\n%s", path, b, body)
			}
		}
	}
	if row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost); strings.Contains(row, "<polyline") {
		t.Fatalf("the remote row drew a graph: %s", row)
	}
	if code, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); code != http.StatusOK || strings.Contains(out, `"health":"Running"`) {
		t.Fatalf("instances list = %d %s", code, out)
	}
}

// TestRemoteMetricsShowTheOwnersTaggedSamples is the feature: B's samples
// of this account's instance, tagged with this account and app, are its
// readings, graphs and Running state on every page.
func TestRemoteMetricsShowTheOwnersTaggedSamples(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	// Asleep by B's rollout report: Running comes from the reading alone.
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	live := map[string]metrics.Live{remoteHost: {Account: tb.sqid, App: "shop", Entry: 1}}
	now := time.Now().UTC()
	var samples []metrics.Sample
	for i, cpu := range []float64{0.10, 0.18, 0.27} {
		samples = append(samples, boxSample(t, tb.regB, live, now.Add(time.Duration(i)*time.Second), map[string]metrics.UnitSample{
			execUnit(remoteHost): {CPUFrac: p(cpu), MemBytes: pi64(int64(i+1) << 20)},
		}))
	}
	if o := samples[2].Units[execUnit(remoteHost)].Owner; o == nil || o.Account != tb.sqid {
		t.Fatalf("fixture: box B did not tag its own tenant's sample: %+v", o)
	}
	writeSamples(t, tb.fx.rel, status.Label("box-b"), samples...)
	tb.fresh()

	m := tb.remoteMetricsRow(t, remoteHost)
	if !m.Reporting() || m.CPUFrac == nil || *m.CPUFrac != 0.27 || m.MemBytes == nil || *m.MemBytes != 3<<20 {
		t.Fatalf("remote metrics row = %+v", m)
	}
	if n := len(strings.Fields(m.SparkCPU)); n != 3 {
		t.Fatalf("CPU graph has %d points, want the 3 tagged samples: %q", n, m.SparkCPU)
	}
	ov := tb.page(t, "/apps/shop")
	for _, want := range []string{"27%", "3.0 MB"} {
		if !strings.Contains(ov, want) {
			t.Fatalf("overview is missing %q:\n%s", want, ov)
		}
	}
	if strings.Contains(ov, "no data right now") {
		t.Fatalf("overview still says no data:\n%s", ov)
	}
	row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost)
	if !strings.Contains(row, "Running") || !strings.Contains(row, "27%") || !strings.Contains(row, "<polyline") {
		t.Fatalf("Running row = %s", row)
	}
	if inst := tb.page(t, "/apps/shop/instances/"+remoteHost); !strings.Contains(inst, "27%") || !strings.Contains(inst, "3.0 MB") {
		t.Fatalf("instance page lacks the readings:\n%s", inst)
	}
	if code, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); code != http.StatusOK || !strings.Contains(out, `"health":"Running"`) {
		t.Fatalf("instances list = %d %s", code, out)
	}
}

// TestRemoteMetricsReusedHostname: another account held the hostname on B
// and deleted it; this account created it again. Until B reconciles, B
// still runs the predecessor's process under the predecessor's row, and
// its samples, taken after this account's record was created, are tagged
// with the predecessor. After B reconciles, the predecessor's entry may
// still be stopping: B's row names this account and its activator the
// predecessor, so B vouches nothing. Neither ever shows here.
func TestRemoteMetricsReusedHostname(t *testing.T) {
	tb := newTwoBoxes(t)
	ctx := context.Background()
	now := time.Now()
	const rivalID int64 = 6363
	rival := accountSqid(rivalID)
	if err := tb.fx.st.CreateAccount(rivalID, rival, "Rival", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := tb.fx.st.CreateAppIn(rivalID, "shop", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := WriteAccountManifest(ctx, tb.fx.rel, rivalID, rival, "Rival", now); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, tb.fx.rel, rival, "shop", shopManifest("shop", "shop.example.com")); err != nil {
		t.Fatal(err)
	}
	shipAndPromote(t, tb.fx, rival, "shop", "v3", "stable")
	bob := cliToken(t, tb.fx, "bob@keymail.dev", "code-reuse-bob")
	tb.fx.setUser("paul@keymail.dev")

	// The predecessor: the rival's instance, minted on B.
	tb.create(t, bob, rival, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	if rt, _ := tb.regB.Get(remoteHost); rt == nil || rt.Account != rival {
		t.Fatalf("fixture: B's row = %+v, want the rival's", rt)
	}
	rivalLive := map[string]metrics.Live{remoteHost: {Account: rival, App: "shop", Entry: 1}}
	before := boxSample(t, tb.regB, rivalLive, time.Now().UTC(), map[string]metrics.UnitSample{
		execUnit(remoteHost): {CPUFrac: p(0.61), MemBytes: pi64(11 << 20)},
	})

	// The rival deletes it; this account creates the same hostname. B has
	// not reconciled.
	if code, _, out := rawReq(t, http.MethodDelete, instancesURL(tb.fx, rival, "shop")+"/"+remoteHost, bob, ""); code/100 != 2 {
		t.Fatalf("rival delete = %d %s", code, out)
	}
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	recs, _, err := provision.ListRecords(ctx, tb.fx.rel, tb.sqid, "shop", 10)
	if err != nil || len(recs) != 1 {
		t.Fatalf("records = %+v %v", recs, err)
	}
	afterCreate := recs[0].CreatedAt.Add(2 * time.Second)
	pending := boxSample(t, tb.regB, rivalLive, afterCreate, map[string]metrics.UnitSample{
		execUnit(remoteHost): {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	if o := pending.Units[execUnit(remoteHost)].Owner; o == nil || o.Account != rival {
		t.Fatalf("fixture: B tagged its predecessor's sample %+v, want the rival", o)
	}

	// B reconciles. With no lifetime judge it leaves another tenant's row
	// alone while this account's record exists, so it still runs the
	// predecessor as the predecessor's.
	tb.reconcile(t, "v3")
	if rt, _ := tb.regB.Get(remoteHost); rt == nil || rt.Account != rival {
		t.Fatalf("fixture: B's row = %+v, want the rival's still", rt)
	}
	stuck := boxSample(t, tb.regB, rivalLive, afterCreate.Add(30*time.Second), map[string]metrics.UnitSample{
		execUnit(remoteHost): {CPUFrac: p(0.63), MemBytes: pi64(13 << 20)},
	})
	// A box with a lifetime judge withdraws the predecessor's row first
	// (TestCrossOwnerRecreationWithdrawsThePredecessorRow), then mints this
	// account's; the rival's entry is still stopping.
	if err := tb.regB.Delete(remoteHost); err != nil {
		t.Fatal(err)
	}
	tb.reconcile(t, "v3")
	if rt, _ := tb.regB.Get(remoteHost); rt == nil || rt.Account != tb.sqid {
		t.Fatalf("fixture: B's row after reconcile = %+v", rt)
	}
	stopping := boxSample(t, tb.regB, rivalLive, afterCreate.Add(time.Minute), map[string]metrics.UnitSample{
		execUnit(remoteHost): {CPUFrac: p(0.55), MemBytes: pi64(9 << 20)},
	})
	if o := stopping.Units[execUnit(remoteHost)].Owner; o != nil {
		t.Fatalf("fixture: B vouched %+v while its row and activator disagree", o)
	}
	writeSamples(t, tb.fx.rel, status.Label("box-b"), before, pending, stuck, stopping)
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	tb.fresh()

	tb.noRemoteReadings(t, "61%", "11 MB", "66%", "7.0 MB", "63%", "13 MB", "55%", "9.0 MB")
}

// TestRemoteMetricsSuccessorNotShownToOldOwner: this account's page still
// shows its record while B already runs the hostname for another account
// (B reconciled the successor; the console's read of the records is up to
// a minute old). B's samples are tagged with the successor, and none show.
func TestRemoteMetricsSuccessorNotShownToOldOwner(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	const successor = "rvl"
	rt, err := tb.regB.Get(remoteHost)
	if err != nil || rt == nil {
		t.Fatalf("fixture: %+v %v", rt, err)
	}
	// B's row as B minted it for the successor's record.
	if err := tb.regB.Delete(remoteHost); err != nil {
		t.Fatal(err)
	}
	next := *rt
	next.Account, next.CreatedAt = successor, 0
	if err := tb.regB.Upsert(next); err != nil {
		t.Fatal(err)
	}
	live := map[string]metrics.Live{remoteHost: {Account: successor, App: "shop", Entry: 2}}
	s := boxSample(t, tb.regB, live, time.Now().UTC(), map[string]metrics.UnitSample{
		execUnit(remoteHost): {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	if o := s.Units[execUnit(remoteHost)].Owner; o == nil || o.Account != successor {
		t.Fatalf("fixture: B tagged %+v, want the successor", o)
	}
	writeSamples(t, tb.fx.rel, status.Label("box-b"), s)
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096) // asleep
	tb.fresh()
	tb.noRemoteReadings(t, "66%", "7.0 MB")
}

// TestRemoteMetricsAnotherAccountsBox: another box, C, serves the same
// hostname for another account (a stale copy, or that account's own
// instance) and tags its samples with that account. B, this instance's box,
// has no sample. Nothing of C's shows.
func TestRemoteMetricsAnotherAccountsBox(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	regC, err := registry.Open(filepath.Join(t.TempDir(), "registry-c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { regC.Close() })
	if err := regC.Upsert(registry.Route{Host: remoteHost, Kind: "instance", Account: "rvl", App: "shop", Provisioned: true, Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	live := map[string]metrics.Live{remoteHost: {Account: "rvl", App: "shop", Entry: 1}}
	s := boxSample(t, regC, live, time.Now().UTC(), map[string]metrics.UnitSample{
		execUnit(remoteHost): {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	writeSamples(t, tb.fx.rel, status.Label("box-b"), metrics.Sample{At: time.Now().UTC()})
	writeSamples(t, tb.fx.rel, status.Label("box-c"), s)
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096) // asleep
	tb.fresh()
	tb.noRemoteReadings(t, "66%", "7.0 MB")
}

// TestRemoteMetricsGraphOnlyTheOwnersSamples: B's window for the unit
// holds samples of three kinds: this account's before its record was
// created (an earlier instance of the same hostname), another account's,
// and this account's since. The graph is drawn from the last kind alone;
// and once the newest sample is not this account's, there is no current
// reading at all.
func TestRemoteMetricsGraphOnlyTheOwnersSamples(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	recs, _, err := provision.ListRecords(context.Background(), tb.fx.rel, tb.sqid, "shop", 10)
	if err != nil || len(recs) != 1 {
		t.Fatalf("records = %+v %v", recs, err)
	}
	created := recs[0].CreatedAt
	own := &metrics.Owner{Account: tb.sqid, App: "shop"}
	other := &metrics.Owner{Account: "rvl", App: "shop"}
	sample := func(at time.Time, cpu float64, o *metrics.Owner) metrics.Sample {
		return metrics.Sample{At: at.UTC(), Units: map[string]metrics.UnitSample{
			execUnit(remoteHost): {CPUFrac: p(cpu), MemBytes: pi64(1 << 20), Owner: o},
		}}
	}
	window := []metrics.Sample{
		sample(created.Add(-2*time.Minute), 0.91, own),  // before the record
		sample(created.Add(-time.Minute), 0.92, other),  // another tenant
		sample(created.Add(time.Second), 0.20, own),     // this tenant
		sample(created.Add(2*time.Second), 0.93, other), // another tenant
		sample(created.Add(3*time.Second), 0.30, own),   // this tenant, newest
	}
	writeSamples(t, tb.fx.rel, status.Label("box-b"), window...)
	tb.fresh()
	m := tb.remoteMetricsRow(t, remoteHost)
	if !m.Reporting() || m.CPUFrac == nil || *m.CPUFrac != 0.30 {
		t.Fatalf("current reading = %+v", m)
	}
	if n := len(strings.Fields(m.SparkCPU)); n != 2 {
		t.Fatalf("graph drawn from %d samples, want this tenant's 2 since its record: %q", n, m.SparkCPU)
	}
	if n := len(strings.Fields(m.SparkMem)); n != 2 {
		t.Fatalf("memory graph drawn from %d samples, want 2: %q", n, m.SparkMem)
	}

	// The newest sample is another tenant's: no current reading.
	writeSamples(t, tb.fx.rel, status.Label("box-b"), append(window, sample(created.Add(4*time.Second), 0.94, other))...)
	tb.fresh()
	if m := tb.remoteMetricsRow(t, remoteHost); m.Reporting() || m.SparkCPU != "" {
		t.Fatalf("a remote row read through another tenant's newest sample: %+v", m)
	}
	// The newest is untagged (an old box, or a reading the box would not
	// vouch for): no current reading either.
	writeSamples(t, tb.fx.rel, status.Label("box-b"), append(window, sample(created.Add(4*time.Second), 0.94, nil))...)
	tb.fresh()
	if m := tb.remoteMetricsRow(t, remoteHost); m.Reporting() {
		t.Fatalf("a remote row read through an untagged newest sample: %+v", m)
	}
	// The newest is this account's but another app's.
	otherApp := &metrics.Owner{Account: tb.sqid, App: "web"}
	writeSamples(t, tb.fx.rel, status.Label("box-b"), append(window, sample(created.Add(4*time.Second), 0.94, otherApp))...)
	tb.fresh()
	if m := tb.remoteMetricsRow(t, remoteHost); m.Reporting() {
		t.Fatalf("a remote row read another app's sample: %+v", m)
	}
	// Only another app of this account was ever sampled: nothing.
	writeSamples(t, tb.fx.rel, status.Label("box-b"), sample(created.Add(time.Second), 0.95, otherApp), sample(created.Add(2*time.Second), 0.96, otherApp))
	tb.fresh()
	if m := tb.remoteMetricsRow(t, remoteHost); m.Reporting() || m.SparkCPU != "" {
		t.Fatalf("a remote row read only another app's samples: %+v", m)
	}
	// Only this account's samples from before its record (an earlier
	// instance of the hostname): nothing, not even as the current reading.
	writeSamples(t, tb.fx.rel, status.Label("box-b"), sample(created.Add(-2*time.Minute), 0.97, own), sample(created.Add(-time.Minute), 0.98, own))
	tb.fresh()
	if m := tb.remoteMetricsRow(t, remoteHost); m.Reporting() || m.SparkCPU != "" {
		t.Fatalf("a remote row read samples from before its record: %+v", m)
	}
}

// metricsBudgetStore counts the metrics sweep's reads: LISTs and GETs under
// metrics/ and alerts/.
type metricsBudgetStore struct {
	release.Store
	mu          sync.Mutex
	lists, gets int
}

func (c *metricsBudgetStore) metricsKey(key string) bool {
	return strings.HasPrefix(key, "metrics/") || strings.HasPrefix(key, "alerts/")
}

func (c *metricsBudgetStore) List(ctx context.Context, prefix string) ([]string, error) {
	if c.metricsKey(prefix) {
		c.mu.Lock()
		c.lists++
		c.mu.Unlock()
	}
	return c.Store.List(ctx, prefix)
}

func (c *metricsBudgetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if c.metricsKey(key) {
		c.mu.Lock()
		c.gets++
		c.mu.Unlock()
	}
	return c.Store.Get(ctx, key)
}

func (c *metricsBudgetStore) take() (lists, gets int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	lists, gets = c.lists, c.gets
	c.lists, c.gets = 0, 0
	return lists, gets
}

// TestRemoteMetricsRequestBudget (Astra round 2 on the note, P2): an app
// whose instances all live on other boxes used to make no metrics reads.
// Now its pages read the console's existing shared sweep: on a cold cache,
// one view pays the sweep's usual cost (a LIST of metrics/boxes/, 48
// hourly GETs per box, a LIST of alerts/boxes/), and every view, tab and
// `carlos instances list` within the cache's minute pays nothing. Boxes
// write nothing new: tags ride the chunks they already flush.
func TestRemoteMetricsRequestBudget(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	cs := &metricsBudgetStore{Store: tb.fx.rel}
	tb.fx.srv.cfg.Releases = cs
	tb.fresh()
	cs.take()

	tb.page(t, "/apps/shop")
	boxes, err := tb.fx.srv.discoverBoxes(context.Background())
	if err != nil || len(boxes) != 1 {
		t.Fatalf("fixture: metrics boxes = %v %v", boxes, err)
	}
	cs.take() // discoverBoxes' own LIST above
	tb.fresh()
	tb.page(t, "/apps/shop")
	if lists, gets := cs.take(); lists != 2 || gets != metricsSweepHours*len(boxes) {
		t.Fatalf("cold overview: metrics LISTs %d GETs %d, want 2 and %d", lists, gets, metricsSweepHours*len(boxes))
	}
	for _, path := range []string{"/apps/shop", "/apps/shop/instances", "/apps/shop/instances/" + remoteHost} {
		tb.page(t, path)
	}
	if code, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); code != http.StatusOK {
		t.Fatalf("instances list = %d %s", code, out)
	}
	if lists, gets := cs.take(); lists != 0 || gets != 0 {
		t.Fatalf("views within the cache's minute: metrics LISTs %d GETs %d, want none", lists, gets)
	}
}
