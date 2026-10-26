package console

// Round 1 review fixes (Astra, f2b993c3) for remoteinstances.go: each test
// here failed against that tip.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// sweepAt is sweep at a chosen sample time.
func sweepAt(t *testing.T, rel release.Store, box string, at time.Time, units map[string]metrics.UnitSample) {
	t.Helper()
	at = at.UTC()
	if err := metrics.WriteRaw(context.Background(), rel, metrics.RawChunk{
		V: 1, Box: box, Hour: metrics.HourOf(at),
		Samples: []metrics.Sample{{At: at, Units: units}},
	}); err != nil {
		t.Fatal(err)
	}
}

// P1: this account's record names a host, but the only box serving it says
// it is another account's. That report is refused, and so must be every
// reading of the host: its CPU and memory are the other tenant's.
func TestRemoteMetricsRefuseRejectedReport(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	// Box B serves the host for another account (no reconcile on B: the
	// row is someone else's).
	if err := tb.regB.Upsert(registry.Route{Host: remoteHost, Kind: "instance", App: "shop", Account: "rvl",
		Channel: "stable", Version: "v8", Provisioned: true, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), map[string]bool{remoteHost: true}, 4096)
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	for _, path := range []string{"/apps/shop", "/apps/shop/instances", "/apps/shop/instances/" + remoteHost} {
		body := tb.page(t, path)
		for _, bad := range []string{"66%", "7.0 MB", "v8", "4.0 KB"} {
			if strings.Contains(body, bad) {
				t.Fatalf("%s shows %q from a report naming another account:\n%s", path, bad, body)
			}
		}
	}
	row := instanceRow(t, tb.page(t, "/apps/shop/instances"), remoteHost)
	if strings.Contains(row, "Running") {
		t.Fatalf("the refused tenant's readings made the row Running: %s", row)
	}
	if status, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); status != http.StatusOK || strings.Contains(out, `"health":"Running"`) {
		t.Fatalf("instances list = %d %s", status, out)
	}
}

// P2: with an incomplete read of the box reports, a remote instance's state
// is unknown, and every page says so rather than guessing Asleep.
func TestRemoteUnknownStateRendersUnknown(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	// One box report that will not parse: the read is incomplete, and no
	// readable report names the host.
	if _, err := tb.fx.rel.Put(context.Background(), "status/boxes/broken.json", []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	run := tb.page(t, "/apps/shop/instances")
	row := instanceRow(t, run, remoteHost)
	if !strings.Contains(row, "Can&#39;t tell right now") || strings.Contains(row, "Asleep") || strings.Contains(row, "Not responding") {
		t.Fatalf("Running row for an unknown remote instance = %s", row)
	}
	inst := tb.page(t, "/apps/shop/instances/"+remoteHost)
	if !strings.Contains(inst, "<dt>Health</dt><dd>Can&#39;t tell right now</dd>") || strings.Contains(inst, "wakes on the next request") {
		t.Fatalf("instance page for an unknown remote instance:\n%s", inst)
	}
	ov := tb.page(t, "/apps/shop")
	if !strings.Contains(ov, "Can&#39;t tell right now") || !strings.Contains(ov, "no data right now") || strings.Contains(ov, "no readings for 0 copies") || strings.Contains(ov, "asleep") {
		t.Fatalf("overview for an unknown remote instance:\n%s", ov)
	}
	if status, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); status != http.StatusOK || !strings.Contains(out, `"health":"Can't tell right now"`) {
		t.Fatalf("instances list = %d %s", status, out)
	}
}

// P2: a report that names no tenant (an older box) gives a version, but not
// the process state: a resident or static row must not read Not responding
// or Serving on that evidence.
func TestRemoteUnknownTenantReportHealth(t *testing.T) {
	now := time.Now()
	boxes := []status.Box{{GeneratedAt: now, Label: "b", Metrics: &status.BoxMetrics{
		RouteVersions: map[string]string{"r.example.com": "v2", "s.example.com": "v2"}}}}
	f := foldFleetReports(boxes, true, now)
	no := false
	var routes []RouteView
	var domains []DomainView
	for _, rec := range []provision.Record{
		{Host: "r.example.com", App: "shop", Account: "a", Hibernate: &no, Addr: "127.0.0.1:1"},
		{Host: "s.example.com", App: "shop", Account: "a", Kind: "static"},
	} {
		rv, dv := remoteRoute(rec, factsOf(f, "a", "shop").host(rec), factsOf(f, "a", "shop"), "a", DNSTargets{})
		routes, domains = append(routes, rv), append(domains, dv)
	}
	view := &AppView{Routes: routes, Domains: domains}
	for _, row := range assembleInstanceRows(view, &Account{Sqid: "a"}, []InstanceMetrics{}) {
		if row.HealthWord != "Can't tell right now" {
			t.Fatalf("%s health = %q on a report naming no tenant", row.Host, row.HealthWord)
		}
	}
	if st := assembleOverview(view, "a", []InstanceMetrics{}, nil, boxJoin{}); st.VerdictLabel != "Can't tell right now" {
		t.Fatalf("verdict = %q", st.VerdictLabel)
	}
}

// reportStore serves status/boxes/ with a controllable listing.
type reportStore struct {
	release.Store
	mu      sync.Mutex
	lists   int
	onList  func() error
	failGet bool
}

func (s *reportStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, "status/boxes/") {
		s.mu.Lock()
		s.lists++
		fn := s.onList
		s.mu.Unlock()
		if fn != nil {
			if err := fn(); err != nil {
				return nil, err
			}
		}
	}
	return s.Store.List(ctx, prefix)
}

func (s *reportStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.failGet && strings.HasPrefix(key, "status/boxes/") {
		return nil, "", errors.New("boom")
	}
	return s.Store.Get(ctx, key)
}

func (s *reportStore) listCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lists
}

func cacheServer(t *testing.T, rs *reportStore) (*Server, *time.Time) {
	t.Helper()
	clock := time.Now()
	s := &Server{cfg: Config{Releases: rs}}
	s.boxReports.now = func() time.Time { return clock }
	return s, &clock
}

// P3: a load that fails after a long wait is held for the failure TTL from
// when it FINISHED, not from when it started.
func TestBoxReportCacheSlowFailureIsHeld(t *testing.T) {
	rs := &reportStore{Store: release.NewDirStore(t.TempDir())}
	s, clock := cacheServer(t, rs)
	rs.onList = func() error {
		*clock = clock.Add(15 * time.Second) // the load ran to its timeout
		return errors.New("slow and failed")
	}
	s.pageBoxReports(context.Background())
	s.pageBoxReports(context.Background())
	if n := rs.listCount(); n != 1 {
		t.Fatalf("box report listings = %d, want 1: a just-finished failed load was treated as already expired", n)
	}
}

// P3: a read that skipped a box (complete false) is a failed read and is
// held for the failure TTL only.
func TestBoxReportCacheIncompleteIsShortLived(t *testing.T) {
	inner := release.NewDirStore(t.TempDir())
	b := status.CollectBox(nil, status.Probes{MachineID: "m"}, time.Now())
	if err := status.WriteBox(context.Background(), inner, b); err != nil {
		t.Fatal(err)
	}
	rs := &reportStore{Store: inner, failGet: true}
	s, clock := cacheServer(t, rs)
	if _, complete := s.pageBoxReports(context.Background()); complete {
		t.Fatal("fixture: the read was complete")
	}
	*clock = clock.Add(boxReportFailTTL + time.Second)
	s.pageBoxReports(context.Background())
	if n := rs.listCount(); n != 2 {
		t.Fatalf("box report listings = %d, want 2: an incomplete read was held as long as a good one", n)
	}
}

// P3: a viewer waiting behind a slow load can give up when its own request
// is cancelled.
func TestBoxReportCacheWaitIsCancellable(t *testing.T) {
	release1 := make(chan struct{})
	started := make(chan struct{})
	rs := &reportStore{Store: release.NewDirStore(t.TempDir())}
	rs.onList = func() error { close(started); <-release1; return nil }
	s, _ := cacheServer(t, rs)
	defer close(release1)
	go s.pageBoxReports(context.Background())
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { s.pageBoxReports(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a cancelled viewer stayed queued behind the slow load")
	}
}

// P4: more records than the old 500 cap. None may be dropped: the last
// host (sorted) shows on the Running tab and its instance page renders.
func TestRemoteRecordsNotCapped(t *testing.T) {
	tb := newTwoBoxes(t)
	ctx := context.Background()
	now := time.Now()
	const last = "zz-last.shop.example.com"
	for i := 0; i <= instanceListMax; i++ {
		host := last
		if i < instanceListMax {
			host = fmt.Sprintf("h%04d.shop.example.com", i)
		}
		if err := provision.CreateRecord(ctx, tb.fx.rel, provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0],
			App: "shop", Account: tb.sqid, Pool: "shop", Region: "uk", Channel: "stable", CreatedAt: now}); err != nil {
			t.Fatalf("record %s: %v", host, err)
		}
	}
	views, err := tb.fx.srv.assembleApps(ctx, tb.sqid, []string{"shop"})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(views[0].Routes); n != instanceListMax+1 {
		t.Fatalf("rows = %d, want %d", n, instanceListMax+1)
	}
	if status, _, body := get(t, tb.browser, tb.fx.ts.URL+"/a/"+tb.sqid+"/apps/shop/instances/"+last); status != http.StatusOK {
		t.Fatalf("instance page for the record past the old cap = %d\n%s", status, body)
	}
}

// P1, `carlos instances list`: the accepted box reports the instance asleep
// and has no sample; another box's sample of the same unit must not make
// it Running.
func TestRemoteInstancesListPinnedToAcceptedBox(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	sweep(t, tb.fx.rel, status.Label("box-c"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	if status, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); status != http.StatusOK || !strings.Contains(out, `"health":"Asleep"`) {
		t.Fatalf("instances list = %d %s, want Asleep from the accepted box", status, out)
	}
	if ov := tb.page(t, "/apps/shop"); strings.Contains(ov, "66%") {
		t.Fatalf("overview shows another box's reading:\n%s", ov)
	}
}

// P1/P2, `carlos instances list`: an older box's report names no tenant.
// Its version may show, but its readings do not join and the health is
// unknown.
func TestRemoteInstancesListUnknownTenant(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	tb.reconcile(t, "v3")
	routes, err := tb.regB.List()
	if err != nil {
		t.Fatal(err)
	}
	b := status.CollectBox(routes, status.Probes{MachineID: "box-b", Region: "uk"}, time.Now()) // no rollout report
	if err := status.WriteBox(context.Background(), tb.fx.rel, b); err != nil {
		t.Fatal(err)
	}
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	if status, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, ""); status != http.StatusOK || !strings.Contains(out, `"health":"Can't tell right now"`) {
		t.Fatalf("instances list = %d %s", status, out)
	}
	if ov := tb.page(t, "/apps/shop"); strings.Contains(ov, "66%") {
		t.Fatalf("overview joined readings on a report naming no tenant:\n%s", ov)
	}
}
