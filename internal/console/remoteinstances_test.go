package console

// Instances on other boxes, end to end (remoteinstances.go). Two boxes and
// one bucket: box A is the console's own box (the fixture's registry), box B
// is a second region with its own registry. Instances are created through
// the console's real create door, minted by each box's real reconcile pass,
// and reported by each box's real status snapshot (status.CollectBox over
// the box's own registry, written with status.WriteBox) and a metrics chunk
// in the shape the box's sweep writes. The pages are driven through the real
// HTTP server with a real session.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
	"github.com/carlosframework/platform/internal/status"
)

// expire ages the page views' shared box-report read out, as a minute
// passing would.
func (c *boxReportCache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.valid = false
}

// twoBoxes is the fixture: the console on box A ("ie"), a second box B
// ("uk"), and an account "Shop" (paul owns it) with an app "shop".
type twoBoxes struct {
	fx      *consoleFixture
	sqid    string
	token   string // paul's CLI token
	regB    *registry.Registry
	dataB   string
	dataA   string
	browser *http.Client
}

const (
	remoteHost = "eu.shop.example.com"
	localHost  = "ie.shop.example.com"
)

func shopManifest(app, domain string) provision.Manifest {
	return provision.Manifest{Schema: 1, App: app, Domain: domain,
		Pool: "shop", Channel: "stable", Regions: []string{"ie", "uk"}}
}

func newTwoBoxes(t *testing.T) *twoBoxes {
	t.Helper()
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now()
	const acctID int64 = 5151
	sqid := accountSqid(acctID)
	if err := fx.st.CreateAccount(acctID, sqid, "Shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(acctID, "shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := WriteAccountManifest(ctx, fx.rel, acctID, sqid, "Shop", now); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, fx.rel, sqid, "shop", shopManifest("shop", "shop.example.com")); err != nil {
		t.Fatal(err)
	}
	shipAndPromote(t, fx, sqid, "shop", "v3", "stable")
	regB, err := registry.Open(filepath.Join(t.TempDir(), "registry-b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { regB.Close() })
	tb := &twoBoxes{fx: fx, sqid: sqid, regB: regB, dataA: t.TempDir(), dataB: t.TempDir()}
	tb.token = cliToken(t, fx, "paul@keymail.dev", "code-remote-cli")
	tb.browser = signInPaul(t, fx)
	return tb
}

func shipAndPromote(t *testing.T, fx *consoleFixture, sqid, app, version, channel string) {
	t.Helper()
	ctx := context.Background()
	m := release.Manifest{Schema: 1, App: app, Version: version, Kind: "binary", BuiltAt: "2026-10-01T10:00:00Z",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: app}}}
	if err := release.Ship(ctx, fx.rel, sqid, m, map[string][]byte{"linux-amd64": []byte("binary " + version)}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, fx.rel, fx.priv, sqid, app, channel, version); err != nil {
		t.Fatal(err)
	}
	fx.forgetFrame(app)
}

// create runs the console's create door for host in region.
func (tb *twoBoxes) create(t *testing.T, token, sqid, app, host, region, channel string) {
	t.Helper()
	body := `{"host":"` + host + `","region":"` + region + `"`
	if channel != "" {
		body += `,"channel":"` + channel + `"`
	}
	body += `}`
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(tb.fx, sqid, app), token, body); status != http.StatusCreated {
		t.Fatalf("create %s in %s = %d %s", host, region, status, out)
	}
}

// reconcile runs both boxes' real reconcile passes and stamps every
// provisioned route's version the way the adopt pass does.
func (tb *twoBoxes) reconcile(t *testing.T, version string) {
	t.Helper()
	ctx := context.Background()
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, box := range []struct {
		reg    *registry.Registry
		region string
		data   string
	}{{regA, "ie", tb.dataA}, {tb.regB, "uk", tb.dataB}} {
		cfg := provision.ReconcileConfig{Region: box.region, Pools: []string{"shop"}, DataDir: box.data}
		if err := provision.Reconcile(ctx, tb.fx.rel, box.reg, cfg); err != nil {
			t.Fatalf("reconcile %s: %v", box.region, err)
		}
		routes, err := box.reg.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, rt := range routes {
			if rt.Provisioned && rt.Version == "" {
				if err := box.reg.SetVersions(rt.Host, version, ""); err != nil {
					t.Fatal(err)
				}
				if err := box.reg.SetServingVersion(rt.Host, version); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// report writes box's status snapshot from its own registry, what the
// agent's status tick does (CollectBox over the registry and its aliases).
// The rollout report names the tenant of exactly the routes production's
// rollout manages (rollout.Managed: never a static, a non-hibernating or a
// unit-backed route). Each route gets a database size.
func report(t *testing.T, rel release.Store, reg *registry.Registry, machine, region string, at time.Time, awake map[string]bool, dbBytes int64) string {
	t.Helper()
	routes, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	aliases, err := reg.ListAliases()
	if err != nil {
		t.Fatal(err)
	}
	ro := &status.RolloutReport{Hosts: map[string]status.HostRollout{}}
	for _, rt := range routes {
		if rollout.Managed(rt) {
			ro.Hosts[rt.Host] = status.HostRollout{Account: rt.Account, App: rt.App, Installed: rt.Version, Awake: awake[rt.Host]}
		}
	}
	b := status.CollectBox(routes, status.Probes{MachineID: machine, Region: region, Aliases: aliases, Rollout: ro,
		DBBytes: func(string) *int64 { n := dbBytes; return &n }}, at)
	if err := status.WriteBox(context.Background(), rel, b); err != nil {
		t.Fatal(err)
	}
	return b.Label
}

// sweep writes box's metrics chunk: one exec-child unit per host given,
// sampled now (after the instances it reads were created: earlier samples
// of a hostname are not its current owner's, ownerAppMetricsFrom).
func sweep(t *testing.T, rel release.Store, box string, units map[string]metrics.UnitSample) {
	t.Helper()
	at := time.Now().UTC()
	if err := metrics.WriteRaw(context.Background(), rel, metrics.RawChunk{
		V: 1, Box: box, Hour: metrics.HourOf(at),
		Samples: []metrics.Sample{{At: at, Units: units}},
	}); err != nil {
		t.Fatal(err)
	}
}

func (tb *twoBoxes) page(t *testing.T, path string) string {
	t.Helper()
	status, loc, body := get(t, tb.browser, tb.fx.ts.URL+"/a/"+tb.sqid+path)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d -> %q\n%s", path, status, loc, body)
	}
	// Every page carries the session token in its CSRF fields: 43 random
	// base64url characters. The tests below assert that readings such as
	// "v8" or "66%" are absent from the page, and a two-character string
	// turns up in a random 43-character token about 1 run in 100 (#423).
	// Blank the token, wherever it appears, so only rendered content is
	// matched. The assertion stays page-wide: a leak anywhere still fails.
	return strings.ReplaceAll(body, sessionToken(t, tb.fx, tb.browser), "SESSION-TOKEN")
}

// setUp creates the remote instance (and, with local, one on the console's
// box too), mints, reports and sweeps.
func (tb *twoBoxes) setUp(t *testing.T, local bool) {
	t.Helper()
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "")
	if local {
		tb.create(t, tb.token, tb.sqid, "shop", localHost, "ie", "")
	}
	tb.reconcile(t, "v3")
	// B's domains pass has checked the host and its certificate, and B
	// routes one custom domain to it: the readings its report carries.
	certAt := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC).Unix()
	if err := tb.regB.SetDNSStatus(remoteHost, "pointing", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if err := tb.regB.SetCertExpiresAt(remoteHost, certAt); err != nil {
		t.Fatal(err)
	}
	if err := tb.regB.UpsertAlias(registry.RouteAlias{Alias: "www.shop-store.example", Host: remoteHost,
		Account: tb.sqid, App: "shop", DNSStatus: "pointing", CertExpiresAt: certAt}); err != nil {
		t.Fatal(err)
	}
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	// B samples the host's unit, and its rollout says the process is
	// awake. A remote row takes no readings: the sample is there only so
	// the pages can be shown never to carry it.
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.27), MemBytes: pi64(3 << 20)},
	})
	report(t, tb.fx.rel, regA, "box-a", "ie", time.Now(), nil, 1024)
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), map[string]bool{remoteHost: true}, 4096)
}

// TestRemoteInstanceMintsOnlyOnItsBox pins the fixture itself: the record
// becomes a route on B and not on the console's box, which is the state
// every page test below relies on.
func TestRemoteInstanceMintsOnlyOnItsBox(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	regA, _ := registry.Open(tb.fx.regPath)
	if rt, err := regA.Get(remoteHost); err != nil || rt != nil {
		t.Fatalf("the console's box minted the uk instance: %+v %v", rt, err)
	}
	if rt, err := tb.regB.Get(remoteHost); err != nil || rt == nil || rt.Version != "v3" {
		t.Fatalf("box B did not mint the uk instance: %+v %v", rt, err)
	}
}

func TestRemoteInstancePages(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)

	// Account home: deployed, with the instance's address.
	home := tb.page(t, "/")
	if !strings.Contains(home, remoteHost) || !strings.Contains(home, "Deployed") || strings.Contains(home, "Not deployed yet") {
		t.Fatalf("account home does not show the remote instance as deployed:\n%s", home)
	}

	// Overview: one instance, B's version and database size, not the empty
	// state, and none of B's CPU or memory readings.
	ov := tb.page(t, "/apps/shop")
	for _, bad := range []string{"No instances yet", "Not deployed yet", "nothing running yet"} {
		if strings.Contains(ov, bad) {
			t.Fatalf("overview still says %q:\n%s", bad, ov)
		}
	}
	for _, want := range []string{"4.0 KB", "1 <small>ready</small>"} {
		if !strings.Contains(ov, want) {
			t.Fatalf("overview is missing %q:\n%s", want, ov)
		}
	}
	for _, bad := range []string{"27%", "3.0 MB"} {
		if strings.Contains(ov, bad) {
			t.Fatalf("overview shows a remote reading %q:\n%s", bad, ov)
		}
	}

	// Running: the row, Running from B's rollout report, no restart button.
	run := tb.page(t, "/apps/shop/instances")
	row := instanceRow(t, run, remoteHost)
	if !strings.Contains(row, "Running") || !strings.Contains(row, "v3") {
		t.Fatalf("Running row for the remote instance = %s", row)
	}
	if strings.Contains(run, "Nothing running yet") {
		t.Fatalf("Running tab shows the empty state:\n%s", run)
	}

	// The instance page renders instead of a 404.
	inst := tb.page(t, "/apps/shop/instances/"+remoteHost)
	if !strings.Contains(inst, remoteHost) || !strings.Contains(inst, "www.shop-store.example") {
		t.Fatalf("instance page does not name its host and B's alias for it:\n%s", inst)
	}

	// Settings, Domains: the host's row with B's certificate date.
	set := tb.page(t, "/apps/shop/settings/domains")
	if !strings.Contains(set, remoteHost) || !strings.Contains(set, "renews 2027-01-15") {
		t.Fatalf("settings domains does not list the remote host with B's cert date:\n%s", set)
	}

	// Releases' Running now counts it on stable at v3.
	dep := tb.page(t, "/apps/shop/releases")
	if !strings.Contains(dep, "<a class=\"ver\" href=\"/a/"+tb.sqid+"/apps/shop/releases#version-v3\"") ||
		!strings.Contains(dep, "<a href=\"/a/"+tb.sqid+"/apps/shop/instances?channel=stable\">1 of 1 copy</a>") {
		t.Fatalf("releases' Running now does not count the remote instance:\n%s", dep)
	}

	// Fleet tab: one app on the shared fleet.
	card, _, _, _, warn := tb.fx.srv.assembleAccountFleet(context.Background(), tb.account(t))
	if card.PlatformApps != 1 || !card.PlacementKnown || warn != "" {
		t.Fatalf("fleet card = %+v warn %q, want 1 app on the shared fleet", card, warn)
	}

	// `carlos instances list`: the record's health comes from B, not
	// "Setting up".
	status, _, out := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, "")
	if status != http.StatusOK || !strings.Contains(out, `"health":"Running"`) {
		t.Fatalf("instances list = %d %s", status, out)
	}
}

func (tb *twoBoxes) account(t *testing.T) *Account {
	t.Helper()
	acct, err := tb.fx.st.AccountBySqid(tb.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %v", tb.sqid, err)
	}
	return acct
}

// TestRemoteInstanceLocalRowWins: a host with a row on the console's box is
// shown once, from that row, even when another box reports it too (a move
// in flight).
func TestRemoteInstanceLocalRowWins(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	// B also reports the local host, at another version: the move-in-flight
	// shape. The local row's version must win, once.
	if err := tb.regB.Upsert(registry.Route{Host: localHost, Kind: "instance", App: "shop", Account: tb.sqid,
		Channel: "stable", Version: "v9", Provisioned: true, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	views, err := tb.fx.srv.assembleApps(context.Background(), tb.sqid, []string{"shop"})
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, rt := range views[0].Routes {
		hosts = append(hosts, rt.Host+"@"+rt.Version)
		if rt.Host == localHost && rt.remote {
			t.Fatalf("the local host was shown from another box's report: %+v", rt)
		}
	}
	if got := strings.Join(hosts, ","); got != remoteHost+"@v3,"+localHost+"@v3" {
		t.Fatalf("rows = %s", got)
	}
	if len(views[0].Domains) != len(views[0].Routes) {
		t.Fatalf("Routes and Domains are no longer parallel: %d vs %d", len(views[0].Routes), len(views[0].Domains))
	}
}

// TestRemoteInstanceCrossAccount is the tenant boundary: another account
// has an app with the same name, with an instance on the same remote box,
// in the same box report and the same metrics chunk. Nothing of it may
// reach this account's pages: not the host, not its CPU, memory or database
// size, not a count.
func TestRemoteInstanceCrossAccount(t *testing.T) {
	tb := newTwoBoxes(t)
	ctx := context.Background()
	now := time.Now()
	const rivalID int64 = 6262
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
	if err := provision.PutManifest(ctx, tb.fx.rel, rival, "shop", shopManifest("shop", "rival.example.net")); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, tb.fx, "bob@keymail.dev", "code-remote-bob")
	tb.fx.setUser("paul@keymail.dev")
	const rivalHost = "uk.rival.example.net"
	tb.create(t, bob, rival, "shop", rivalHost, "uk", "")
	tb.setUp(t, false)
	// The sweep carries both units; B's report, after it, both tenants.
	sweep(t, tb.fx.rel, status.Label("box-b"), map[string]metrics.UnitSample{
		"carlos-exec@" + remoteHost: {CPUFrac: p(0.27), MemBytes: pi64(3 << 20)},
		"carlos-exec@" + rivalHost:  {CPUFrac: p(0.66), MemBytes: pi64(7 << 20)},
	})
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 9216)
	if rt, _ := tb.regB.Get(rivalHost); rt == nil {
		t.Fatal("fixture: box B did not mint the rival's instance")
	}
	for _, path := range []string{"/", "/apps/shop", "/apps/shop/instances",
		"/apps/shop/settings", "/apps/shop/releases", "/apps/shop/logs"} {
		body := tb.page(t, path)
		for _, bad := range []string{rivalHost, "66%", "7.0 MB", "rival.example.net"} {
			if strings.Contains(body, bad) {
				t.Fatalf("%s leaked another account's %q:\n%s", path, bad, body)
			}
		}
	}
	// The overview counts one instance and B's size for this account's
	// host only (9216 bytes each: one host is 9.0 KB, two would be 18 KB).
	ov := tb.page(t, "/apps/shop")
	if !strings.Contains(ov, "9.0 KB") || strings.Contains(ov, "18 KB") {
		t.Fatalf("overview database size is not this account's alone:\n%s", ov)
	}
	if status, _, _ := get(t, tb.browser, tb.fx.ts.URL+"/a/"+tb.sqid+"/apps/shop/instances/"+rivalHost); status != http.StatusNotFound {
		t.Fatalf("instance page for another account's host = %d, want 404", status)
	}
	// And the other way round: bob's pages show his host, not paul's.
	c, _ := signInAs(t, tb.fx, "bob@keymail.dev", "code-remote-bob-web")
	_, _, body := get(t, c, tb.fx.ts.URL+"/a/"+rival+"/apps/shop/instances")
	if !strings.Contains(body, rivalHost) || strings.Contains(body, remoteHost) || strings.Contains(body, "27%") {
		t.Fatalf("rival's Running tab:\n%s", body)
	}
}

// TestRemoteReportNamingAnotherTenant is R18: a fresh box report whose
// rollout names another tenant for this account's host is not joined, even
// though the record is this account's.
func TestRemoteReportNamingAnotherTenant(t *testing.T) {
	now := time.Now()
	boxes := []status.Box{{GeneratedAt: now, Label: "b", Metrics: &status.BoxMetrics{
		RouteVersions: map[string]string{"h.example.com": "v7"},
		RouteDBBytes:  map[string]int64{"h.example.com": 77},
		Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
			"h.example.com": {Account: "other", App: "shop", Awake: true},
		}},
	}}}
	f := foldFleetReports(boxes, true, now)
	if rep := pickFor(f, "h.example.com", "mine", "shop"); rep != nil {
		t.Fatalf("joined a report naming another account: %+v", rep)
	}
	if rep := pickFor(f, "h.example.com", "other", "web"); rep != nil {
		t.Fatalf("joined a report naming another app: %+v", rep)
	}
	if rep := pickFor(f, "h.example.com", "other", "shop"); rep == nil || rep.version != "v7" || !rep.awake {
		t.Fatalf("the named tenant's own report = %+v", rep)
	}
	rv, dv := remoteRoute(provision.Record{Host: "h.example.com", App: "shop", Account: "mine"}, pickFor(f, "h.example.com", "mine", "shop"), factsOf(f, "mine", "shop"), "mine", DNSTargets{})
	// The host is served (by someone else), so it is not "not minted
	// anywhere" either: unknown, with nothing joined.
	if rv.Version != "" || rv.dbBytes != nil || rv.boxAwake || rv.Status != "" || !rv.unknown || dv.TLS != "" || dv.Guidance != "" {
		t.Fatalf("row from a refused report = %+v %+v", rv, dv)
	}
}

// TestRemoteReportStaleAndMoving: a stale box is not joined (the version is
// unknown, so the page says it can't tell); with two fresh boxes reporting
// one host, the report naming the tenant wins, then the freshest.
func TestRemoteReportStaleAndMoving(t *testing.T) {
	now := time.Now()
	stale := status.Box{GeneratedAt: now.Add(-time.Hour), Label: "old", Metrics: &status.BoxMetrics{
		RouteVersions: map[string]string{"h.example.com": "v1"}}}
	f := foldFleetReports([]status.Box{stale}, true, now)
	rv, _ := remoteRoute(provision.Record{Host: "h.example.com", App: "shop", Account: "a"}, pickFor(f, "h.example.com", "a", "shop"), factsOf(f, "a", "shop"), "a", DNSTargets{})
	if rv.Version != "" || rv.Status != "pending" {
		t.Fatalf("a stale report was joined: %+v", rv)
	}
	// Incomplete read: not "Setting up", and the overview can't tell.
	f = foldFleetReports([]status.Box{stale}, false, now)
	rv, dv := remoteRoute(provision.Record{Host: "h.example.com", App: "shop", Account: "a"}, pickFor(f, "h.example.com", "a", "shop"), factsOf(f, "a", "shop"), "a", DNSTargets{})
	if rv.Status != "" {
		t.Fatalf("an incomplete read vouched for absence: %+v", rv)
	}
	view := &AppView{Routes: []RouteView{rv}, Domains: []DomainView{dv}}
	if st := assembleOverview(view, "a", []InstanceMetrics{}, nil, boxJoin{}); st.VerdictLabel != "Can't tell right now" {
		t.Fatalf("verdict with no fresh report = %q", st.VerdictLabel)
	}

	older := status.Box{GeneratedAt: now.Add(-2 * time.Minute), Label: "a", Metrics: &status.BoxMetrics{
		RouteVersions: map[string]string{"h.example.com": "v1"},
		Rollout:       &status.RolloutReport{Hosts: map[string]status.HostRollout{"h.example.com": {Account: "a", App: "shop"}}}}}
	newerNoTenant := status.Box{GeneratedAt: now, Label: "b", Metrics: &status.BoxMetrics{
		RouteVersions: map[string]string{"h.example.com": "v2"}}}
	newer := status.Box{GeneratedAt: now.Add(-time.Minute), Label: "c", Metrics: &status.BoxMetrics{
		RouteVersions: map[string]string{"h.example.com": "v3"},
		Rollout:       &status.RolloutReport{Hosts: map[string]status.HostRollout{"h.example.com": {Account: "a", App: "shop"}}}}}
	f = foldFleetReports([]status.Box{older, newerNoTenant, newer}, true, now)
	if rep := pickFor(f, "h.example.com", "a", "shop"); rep == nil || rep.version != "v3" {
		t.Fatalf("move in flight picked %+v, want the freshest report naming the tenant (v3)", rep)
	}
}

// TestRemoteRecordsAccountFilter: the records reader's own scoping is not
// trusted alone. A record that disagrees with the viewed account or app is
// never a row (the mutation target for the account filter in addRemoteRows).
func TestRemoteRecordsAccountFilter(t *testing.T) {
	remote := &remoteRows{records: func(string) ([]provision.Record, error) {
		return []provision.Record{
			{Host: "mine.example.com", App: "shop", Account: "a"},
			{Host: "theirs.example.com", App: "shop", Account: "b"},
			{Host: "sibling.example.com", App: "web", Account: "a"},
		}, nil
	}, facts: func(app string) appFacts { return factsOf(fleetReports{complete: true}, "a", app) }}
	routes, domains, _ := addRemoteRows(remote, "a", "shop", map[string]bool{}, nil, nil, DNSTargets{})
	if len(routes) != 1 || routes[0].Host != "mine.example.com" || len(domains) != 1 {
		t.Fatalf("rows = %+v", routes)
	}
}

// TestRetireCanaryRefusedForRemoteFollower is the canary-retire safety
// check: the only follower of canary/rc is an instance on box B, which the
// console's own registry does not have. Retiring must be refused and the
// pointer must survive. Then a record that will not read fails it closed.
func TestRetireCanaryRefusedForRemoteFollower(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "canary/rc")
	tb.reconcile(t, "v4")
	if rt, _ := tb.regB.Get(remoteHost); rt == nil || rt.Channel != "canary/rc" {
		t.Fatalf("fixture: box B's follower = %+v", rt)
	}
	regA, _ := registry.Open(tb.fx.regPath)
	if rt, _ := regA.Get(remoteHost); rt != nil {
		t.Fatalf("fixture: the console's box has the follower: %+v", rt)
	}
	csrf := sessionToken(t, tb.fx, tb.browser)
	retire := func() (int, string, string) {
		return postForm(t, tb.browser, tb.fx.ts.URL+"/a/"+tb.sqid+"/apps/shop/canary/retire",
			url.Values{"csrf": {csrf}, "name": {"rc"}, "confirmed": {"1"}})
	}
	status, loc, body := retire()
	if status != http.StatusSeeOther {
		t.Fatalf("retire = %d -> %q %s", status, loc, body)
	}
	_, _, page := get(t, tb.browser, tb.fx.ts.URL+loc)
	if !strings.Contains(page, "still has a host ("+remoteHost+") following it") {
		t.Fatalf("retire was not refused for the remote follower:\n%s", page)
	}
	if _, _, err := tb.fx.rel.Get(context.Background(), release.ChannelKey(tb.sqid, "shop", "canary/rc")); err != nil {
		t.Fatalf("the canary pointer is gone: %v", err)
	}

	// A record that will not parse could be a follower: fail closed.
	if _, err := tb.fx.rel.Put(context.Background(), provision.RecordKey(tb.sqid, "shop", "broken.shop.example.com"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if err := tb.fx.rel.Delete(context.Background(), provision.RecordKey(tb.sqid, "shop", remoteHost)); err != nil {
		t.Fatal(err)
	}
	status, _, body = retire()
	if status != http.StatusInternalServerError || !strings.Contains(body, "Could not verify") {
		t.Fatalf("retire with an unreadable record = %d %s", status, body)
	}
	if _, _, err := tb.fx.rel.Get(context.Background(), release.ChannelKey(tb.sqid, "shop", "canary/rc")); err != nil {
		t.Fatalf("the canary pointer is gone after an unreadable record: %v", err)
	}
}

// TestChannelHostsCountsRemoteFollowers pins channelHosts directly: local
// routes, instance records and sidecar records all count, once each.
func TestChannelHostsCountsRemoteFollowers(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "canary/rc")
	tb.create(t, tb.token, tb.sqid, "shop", localHost, "ie", "stable")
	tb.reconcile(t, "v3")
	hosts, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc")
	if err != nil || len(hosts) != 1 || hosts[0] != remoteHost {
		t.Fatalf("canary/rc followers = %v %v, want [%s]", hosts, err, remoteHost)
	}
	hosts, err = tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "stable")
	if err != nil || len(hosts) != 1 || hosts[0] != localHost {
		t.Fatalf("stable followers = %v %v, want [%s] once", hosts, err, localHost)
	}
	// A sidecar following a canary from another region counts too.
	if err := provision.PutSidecarManifest(context.Background(), tb.fx.rel, tb.sqid, "shop", provision.SidecarManifest{
		Schema: 1, App: "shop", Pool: "shop", Channel: "stable", Regions: []string{"ie", "uk"}, Args: []string{"worker"}}); err != nil {
		t.Fatal(err)
	}
	if status, _, out := rawReq(t, http.MethodPost, tb.fx.ts.URL+"/api/cli/apps/"+tb.sqid+"/shop/sidecars", tb.token,
		`{"name":"bot","region":"uk","channel":"canary/side"}`); status != http.StatusCreated {
		t.Fatalf("sidecar create = %d %s", status, out)
	}
	hosts, err = tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/side")
	if err != nil || len(hosts) != 1 || hosts[0] != provision.SidecarHost("bot", "shop", tb.sqid) {
		t.Fatalf("canary/side followers = %v %v, want the sidecar", hosts, err)
	}
	// A failing listing, of either family, is an error, never "nobody".
	live := tb.fx.srv.cfg.Releases
	for _, family := range []string{"/instances/", "/sidecars/"} {
		tb.fx.srv.cfg.Releases = remoteFailingRecordStore{live, family}
		if hosts, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); err == nil {
			t.Fatalf("channelHosts with %s failing = %v, nil error", family, hosts)
		}
	}
	// A store that cannot list modification times cannot rule out a
	// recent move off the channel: refuse rather than guess.
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v9", "canary/zz")
	tb.fx.srv.cfg.Releases = struct{ release.Store }{live}
	if hosts, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/zz"); err == nil {
		t.Fatalf("channelHosts without modification times = %v, nil error", hosts)
	}
	// A listed sidecar record that will not read, even one deleted between
	// the listing and the read, could still be running: refuse.
	tb.fx.srv.cfg.Releases = vanishingStore{live, provision.SidecarRecordKey(tb.sqid, "shop", "bot")}
	if hosts, err := tb.fx.srv.channelHosts(context.Background(), tb.sqid, "shop", "canary/rc"); err == nil {
		t.Fatalf("channelHosts with a sidecar record vanishing mid-read = %v, nil error", hosts)
	}
	tb.fx.srv.cfg.Releases = live
}

// vanishingStore lists key but answers not-found when it is read: a record
// deleted between a listing and its read.
type vanishingStore struct {
	release.Store
	key string
}

func (s vanishingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", fmt.Errorf("vanished: %w", os.ErrNotExist)
	}
	return s.Store.Get(ctx, key)
}

// remoteFailingRecordStore fails every listing under one record family.
type remoteFailingRecordStore struct {
	release.Store
	family string
}

func (s remoteFailingRecordStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.Contains(prefix, s.family) {
		return nil, fmt.Errorf("boom")
	}
	return s.Store.List(ctx, prefix)
}

// budgetStore counts the reads the request budget is about: box reports,
// instance records and host incarnation slots.
type budgetStore struct {
	release.Store
	mu                                             sync.Mutex
	boxLists, boxGets, recLists, recGets, slotGets int
}

func (c *budgetStore) note(key string, list bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case strings.HasPrefix(key, "status/boxes/") && list:
		c.boxLists++
	case strings.HasPrefix(key, "status/boxes/"):
		c.boxGets++
	case strings.HasPrefix(key, "apps/") && strings.Contains(key, "/instances/") && list:
		c.recLists++
	case strings.HasPrefix(key, "apps/") && strings.Contains(key, "/instances/"):
		c.recGets++
	case strings.HasPrefix(key, "control/host-incarnations/") && !list:
		c.slotGets++
	}
}

func (c *budgetStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.note(prefix, true)
	return c.Store.List(ctx, prefix)
}

func (c *budgetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.note(key, false)
	return c.Store.Get(ctx, key)
}

func (c *budgetStore) counts() [5]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return [5]int{c.boxLists, c.boxGets, c.recLists, c.recGets, c.slotGets}
}

func (c *budgetStore) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.boxLists, c.boxGets, c.recLists, c.recGets, c.slotGets = 0, 0, 0, 0, 0
}

// TestRemoteInstanceRequestBudget counts store calls per page view, with
// lifetimes on, so every record read is judged against its host's slot.
// Armed record view: the first Overview view reads the box reports once
// (one LIST and one GET per box), no record, and the remote record's slot
// once; a second view within a minute reads nothing; after the minute it
// reads the reports and the slot once more. Every app tab shares the one
// read. Unarmed: the records cost one LIST plus one GET per record, once a
// minute like the reports.
func TestRemoteInstanceRequestBudget(t *testing.T) {
	ltClock := useLifetimesClock(t)
	tb := newTwoBoxes(t)
	turnLifetimesOn(t, tb.fx.srv, ltClock)
	tb.setUp(t, false)
	if slot, _, err := provision.ReadHostIncarnation(context.Background(), tb.fx.rel, remoteHost); err != nil || slot == nil {
		t.Fatalf("fixture: the remote instance has no lifetime slot: %+v %v", slot, err)
	}
	cs := &budgetStore{Store: tb.fx.rel}
	tb.fx.srv.cfg.Releases = cs
	v := provision.NewRecordView(cs, release.NewChangeWatch(cs))
	if err := v.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	if sn := v.Snapshot(); sn == nil || !sn.Complete {
		t.Fatal("fixture: the record view is not Complete")
	}
	tb.fx.srv.SetRecordView(v)
	clock := time.Now()
	tb.fx.srv.boxReports.now = func() time.Time { return clock }
	// The DNS guidance's edge-address fold reads status/boxes/ too, on its
	// own edgeFoldTTL cache, and predates this change; it is not part of
	// this budget, so it is stubbed out of the count.
	tb.fx.srv.foldEdgeIPs = func(context.Context) []string { return nil }
	cs.reset()

	tb.page(t, "/apps/shop")
	if got := cs.counts(); got != [5]int{1, 2, 0, 0, 1} {
		t.Fatalf("first armed overview: box LIST/GET, record LIST/GET, slot GET = %v, want [1 2 0 0 1]", got)
	}
	cs.reset()
	// The pages whose only box-report read is this change's. Releases is
	// here because it now renders the retired Deployments tab's table (Live
	// now), which is what this change made count remote instances. (The
	// Running tab, the instance page and Settings each make reads of their
	// own that predate it: the region note, the domain readings. They are
	// unchanged, and the Running tab is pinned below.)
	for _, path := range []string{"/apps/shop", "/apps/shop/releases", "/"} {
		tb.page(t, path)
	}
	if got := cs.counts(); got != [5]int{0, 0, 0, 0, 0} {
		t.Fatalf("views within the minute = %v, want no box, record or slot reads", got)
	}
	// The Running tab's region note reads the reports itself, through
	// liveEdges (appDefault), and did before this change. One read is that
	// note's; a second would be this change failing to share the cache.
	cs.reset()
	tb.page(t, "/apps/shop/instances")
	if got := cs.counts(); got != [5]int{1, 2, 0, 0, 0} {
		t.Fatalf("Running tab within the minute = %v, want only the region note's own [1 2 0 0 0]", got)
	}
	clock = clock.Add(boxReportTTL + time.Second)
	cs.reset()
	tb.page(t, "/apps/shop")
	if got := cs.counts(); got != [5]int{1, 2, 0, 0, 1} {
		t.Fatalf("overview after the minute = %v, want [1 2 0 0 1]", got)
	}

	// Unarmed, once the minute is up: one LIST and one GET for the app's
	// one record, and its slot; within the next minute, nothing.
	tb.fx.srv.SetRecordView(nil)
	clock = clock.Add(boxReportTTL + time.Second)
	cs.reset()
	tb.page(t, "/apps/shop")
	if got := cs.counts(); got != [5]int{1, 2, 1, 1, 1} {
		t.Fatalf("unarmed overview after the minute = %v, want [1 2 1 1 1]", got)
	}
	cs.reset()
	tb.page(t, "/apps/shop")
	if got := cs.counts(); got != [5]int{0, 0, 0, 0, 0} {
		t.Fatalf("unarmed overview within the minute = %v, want none", got)
	}
}

// factsOf and pickFor wrap folded reports in the one accessor's type, for
// unit tests of the join rules.
func factsOf(f fleetReports, acct, app string) appFacts {
	return appFacts{acct: acct, app: app, reports: f}
}

func pickFor(f fleetReports, host, acct, app string) *hostReport {
	return factsOf(f, acct, app).host(provision.Record{Host: host, Account: acct, App: app})
}

// Console secrets slice 2, Task 1: the fold carries the box's word that the
// rollout manager manages a host; a box report from before the field reads
// as not managed.
func TestFoldFleetReportsCarriesManaged(t *testing.T) {
	now := time.Now()
	boxes := []status.Box{{GeneratedAt: now, Label: "b", Metrics: &status.BoxMetrics{
		RouteVersions: map[string]string{"h.example.com": "v7"},
		Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
			"h.example.com": {Account: "a", App: "shop", Managed: true},
		}},
	}}}
	if rep := pickFor(foldFleetReports(boxes, true, now), "h.example.com", "a", "shop"); rep == nil || !rep.managed {
		t.Fatalf("managed host folded as %+v", rep)
	}
	var old status.RolloutReport
	if err := json.Unmarshal([]byte(`{"hosts":{"h.example.com":{"account":"a","app":"shop","installed":"v7","awake":true}}}`), &old); err != nil {
		t.Fatal(err)
	}
	boxes[0].Metrics.Rollout = &old
	if rep := pickFor(foldFleetReports(boxes, true, now), "h.example.com", "a", "shop"); rep == nil || rep.managed {
		t.Fatalf("old-shape host folded as %+v, want not managed", rep)
	}
}
