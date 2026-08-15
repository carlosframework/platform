package provision

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

var ctx = context.Background()

// acctID is the id behind every test's account manifest. Its sqid is always
// computed with domains.Sqid, never hardcoded — the same discipline
// internal/domains/reconcile_test.go follows for the identical reason: a
// literal sqid string would silently stop agreeing with domains.Sqid the
// moment the alphabet or offset ever changed.
const acctID int64 = 2

func dirStore(t *testing.T) *release.DirStore {
	t.Helper()
	return release.NewDirStore(t.TempDir())
}

func regWith(t *testing.T, routes ...registry.Route) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

func mustGet(t *testing.T, reg *registry.Registry, host string) *registry.Route {
	t.Helper()
	rt, err := reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	if rt == nil {
		t.Fatalf("route %s missing", host)
	}
	return rt
}

func accountManifestBody(id int64, sqid, name string) []byte {
	return []byte(`{"id":` + fmt.Sprint(id) + `,"sqid":"` + sqid + `","name":"` + name +
		`","created_at":"2026-08-02T09:00:00Z"}`)
}

// writeAccountManifest writes a fresh (create-only) account manifest and
// hands back its sqid — the frozen encoding of id, computed by
// domains.Sqid, never a literal.
func writeAccountManifest(t *testing.T, s release.Store, id int64, name string) string {
	t.Helper()
	sqid := domains.Sqid(id)
	if _, err := s.Put(ctx, "accounts/"+sqid+"/account.json", accountManifestBody(id, sqid, name), ""); err != nil {
		t.Fatal(err)
	}
	return sqid
}

// putReplace overwrites an existing object (read-etag-then-put), for tests
// that need to corrupt or repair an object already written by
// writeAccountManifest's create-only Put.
func putReplace(t *testing.T, s release.Store, key string, body []byte) {
	t.Helper()
	_, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, key, body, etag); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// setup writes a valid account manifest (id acctID) and that account's
// "tito" app instances manifest (domain go.tito.io, pool tito, seed
// ["seed"]) — the fixture every test case below builds records on top of.
func setup(t *testing.T) (*release.DirStore, string) {
	t.Helper()
	s := dirStore(t)
	sqid := writeAccountManifest(t, s, acctID, "Tito")
	if err := PutManifest(ctx, s, sqid, "tito", Manifest{
		Schema: 1, App: "tito", Domain: "go.tito.io", Pool: "tito", Seed: []string{"seed"},
	}); err != nil {
		t.Fatal(err)
	}
	return s, sqid
}

func acmeRecord(sqid string) Record {
	return Record{Schema: 1, Host: "acme.go.tito.io", Slug: "acme", App: "tito",
		Account: sqid, Pool: "tito", Region: "ie", Channel: "stable", CreatedAt: time.Now()}
}

// 1. Mint.
func TestReconcileMints(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	got := *mustGet(t, reg, "acme.go.tito.io")
	got.CreatedAt = 0 // stamped by Upsert; not part of the contract under test
	want := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie", Channel: "stable",
		Hibernate: true, Provisioned: true, Seed: `["seed"]`, Status: "ready",
	}
	if got != want {
		t.Errorf("minted route = %+v, want %+v", got, want)
	}
}

// Every shape the record can now describe, minted in one pass. The four
// cases are the production routes the old vocabulary could not express:
// a console (addr-backed, unit-owned, never hibernating), a whole-app TCP
// tenant, a static site, and a sibling service.
func TestReconcileMintsEveryShape(t *testing.T) {
	s, sqid := setup(t)
	off := false
	on := true
	recs := []Record{
		{Schema: 1, Host: "console.go.tito.io", Slug: "console", App: "tito", Account: sqid,
			Pool: "tito", Region: "ie", Channel: "stable", Kind: "instance",
			Addr: "127.0.0.1:8090", Unit: "console.service", CreatedAt: time.Now()},
		{Schema: 1, Host: "whole.go.tito.io", Slug: "whole", App: "tito", Account: sqid,
			Pool: "tito", Region: "ie", Channel: "stable", Addr: "127.0.0.1:9443",
			Hibernate: &off, CreatedAt: time.Now()},
		{Schema: 1, Host: "site.go.tito.io", Slug: "site", App: "tito", Account: sqid,
			Pool: "tito", Region: "ie", Channel: "stable", Kind: "static",
			StatusNamed: &on, CreatedAt: time.Now()},
		{Schema: 1, Host: "svc.go.tito.io", Slug: "svc", App: "tito", Account: sqid,
			Pool: "tito", Region: "ie", Channel: "stable", Kind: "service",
			Addr: "127.0.0.1:7000", Environment: "staging", CreatedAt: time.Now()},
		{Schema: 1, Host: "ha.go.tito.io", Slug: "ha", App: "tito", Account: sqid,
			Pool: "tito", Region: "ie", Channel: "stable", Kind: "service",
			Addrs: []string{"127.0.0.1:7001", "127.0.0.1:7002"}, CreatedAt: time.Now()},
	}
	for _, rec := range recs {
		if err := CreateRecord(ctx, s, rec); err != nil {
			t.Fatal(err)
		}
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}

	console := *mustGet(t, reg, "console.go.tito.io")
	console.CreatedAt = 0
	wantConsole := registry.Route{
		Host: "console.go.tito.io", Slug: "console", Kind: "instance",
		Addr: "127.0.0.1:8090", Unit: "console.service",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie", Channel: "stable",
		Provisioned: true, Seed: `["seed"]`, Status: "ready",
	}
	if console != wantConsole {
		t.Errorf("console route = %+v, want %+v", console, wantConsole)
	}

	whole := *mustGet(t, reg, "whole.go.tito.io")
	if whole.Socket != "" || whole.DBPath != "" {
		t.Errorf("an addr-backed tenant derived filesystem paths: socket %q db %q", whole.Socket, whole.DBPath)
	}
	if whole.Hibernate {
		t.Error("an explicitly non-hibernating record minted a hibernating route")
	}

	site := *mustGet(t, reg, "site.go.tito.io")
	if site.Kind != "static" {
		t.Errorf("static route Kind = %q", site.Kind)
	}
	if site.Socket != "" || site.DBPath != "" {
		t.Errorf("a static route derived filesystem paths: socket %q db %q", site.Socket, site.DBPath)
	}
	if site.Hibernate {
		t.Error("a static route was armed for hibernation — it has no process to wake")
	}
	if !site.StatusNamed {
		t.Error("StatusNamed did not reach the row")
	}

	// A sibling service, and the INSERT path for Environment. On the conflict
	// path Upsert deliberately preserves a non-empty environment (`CASE WHEN
	// excluded.environment = ''`), so the insert is the only place a mint's
	// Environment can land at all — and every other assertion in this file
	// would pass just the same if it never did.
	svc := *mustGet(t, reg, "svc.go.tito.io")
	svc.CreatedAt = 0
	wantSvc := registry.Route{
		Host: "svc.go.tito.io", Slug: "svc", Kind: "service", Addr: "127.0.0.1:7000",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie", Channel: "stable",
		Environment: "staging", Provisioned: true, Seed: `["seed"]`, Status: "ready",
	}
	if svc != wantSvc {
		t.Errorf("service route = %+v, want %+v", svc, wantSvc)
	}

	// The routeFor -> reg.Upsert hand-off, pinned end-to-end through a real
	// mint pass: a multi-addr record's Addrs (and its implied default
	// Health) must reach the row Reconcile actually wrote, not just the
	// value routeFor returns in isolation (TestRouteForCarriesAddrsAndHealth
	// covers that half). This is the fix for the hazard Task 2 flagged —
	// SetUpstreams was safe in isolation, but every mint-path Upsert would
	// have blanked it, had routeFor not been taught to carry the columns.
	ha := *mustGet(t, reg, "ha.go.tito.io")
	if ha.Addrs != "127.0.0.1:7001,127.0.0.1:7002" {
		t.Errorf("multi-addr record's Addrs did not reach the registry row: %q", ha.Addrs)
	}
	if ha.Health == "" {
		t.Error("multi-addr record's default Health did not reach the registry row")
	}
}

// 2. Scope.
func TestReconcileScope(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)

	// Wrong region entirely.
	if err := Reconcile(ctx, s, reg, ReconcileConfig{Region: "us", Pools: []string{"tito"}, DataDir: "/data"}); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("acme.go.tito.io"); err != nil || rt != nil {
		t.Errorf("minted for a foreign region: %+v %v", rt, err)
	}

	// Right region, but this box serves no pools (nil = the shared "" pool
	// only) — "tito" is not among them.
	if err := Reconcile(ctx, s, reg, ReconcileConfig{Region: "ie", DataDir: "/data"}); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("acme.go.tito.io"); err != nil || rt != nil {
		t.Errorf("minted for an unserved pool: %+v %v", rt, err)
	}

	// A record with empty pool+region mints under a zero-value cfg (the
	// unconstrained region, the shared pool).
	unscoped := Record{Schema: 1, Host: "shared.go.tito.io", Slug: "shared", App: "tito",
		Account: sqid, Channel: "stable", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, unscoped); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, ReconcileConfig{}); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "shared.go.tito.io")
}

// 2b. Fleet placement rides the same Region filter, string-equal — for the
// box that owns the placement; every other non-fleet box mints the
// DISPATCH shape instead.
//
// TestReconcileFleetRegionMatchesByStringEquality pins the customer-fleets
// plan's Task 5 Step 1: reconcile.go's `rec.Region == cfg.Region` scope test
// is plain string equality, so "fleet/pi" needs no new grammar to be
// recognized as a full-fat home region — it's simply another opaque region
// string, exactly like "ie" or "us" already are. It also pins the
// platform-box half of fleet dispatch: a pass configured for a DIFFERENT,
// non-fleet region ("eu") mints the record's DISPATCH shape (blank
// Socket/DBPath) so its own edge can forward through fleetProxy, while the
// fleet's own box ("fleet/pi") mints the full-fat route with a real
// socket/db path. Exercises the real Reconcile entry point (not a
// reimplementation of the filter) so a future refactor of the scope check
// can't silently narrow either arm.
//
// Two registries, not one: in production each box keeps its own registry, so
// a platform box's dispatch mint and the fleet box's full-fat mint never
// share a row. Reusing one registry across both calls would make the second
// call see the first's (deliberately sparse) dispatch row as an existing
// Provisioned route and log a shape mismatch instead of minting fresh — an
// artifact of the test, not something either real box would ever observe.
func TestReconcileFleetRegionMatchesByStringEquality(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "acme.go.tito.io", Slug: "acme", App: "tito",
		Account: sqid, Pool: "tito", Region: "fleet/pi", Channel: "stable", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}

	// A pass configured for a platform region mints the DISPATCH shape: same
	// host/app/account/kind/channel/region as the record, no socket, no db.
	platformReg := regWith(t)
	if err := Reconcile(ctx, s, platformReg, ReconcileConfig{Region: "eu", Pools: []string{"tito"}, DataDir: "/data"}); err != nil {
		t.Fatal(err)
	}
	dispatch := mustGet(t, platformReg, "acme.go.tito.io")
	if dispatch.Region != "fleet/pi" || dispatch.Socket != "" || dispatch.DBPath != "" || !dispatch.Provisioned {
		t.Errorf("platform-box dispatch mint = %+v, want region fleet/pi, blank socket/db, provisioned", dispatch)
	}

	// The fleet's own box — configured with the exact "fleet/pi" region —
	// mints the full-fat route with zero code change: the same Region ==
	// cfg.Region check every platform region already uses.
	fleetReg := regWith(t)
	if err := Reconcile(ctx, s, fleetReg, ReconcileConfig{Region: "fleet/pi", Pools: []string{"tito"}, DataDir: "/data"}); err != nil {
		t.Fatal(err)
	}
	full := mustGet(t, fleetReg, "acme.go.tito.io")
	if full.Region != "fleet/pi" || full.Socket == "" {
		t.Errorf("fleet-box route = %+v, want region fleet/pi with a real socket", full)
	}
}

// TestReconcileMintsFleetDispatchRowOnPlatformBox: a record placed on a
// fleet, reconciled by a box whose own region is unconstrained ("", not
// itself a fleet), mints a socketless, dbless dispatch row carrying the
// record's fleet region — the shape internal/edge's
// registry.FleetPlacement(t.Region) branch dispatches through fleetProxy,
// and internal/domains/reconcile.go's mintedRoute already uses for a
// fleet-placed platform apex.
func TestReconcileMintsFleetDispatchRowOnPlatformBox(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "pi-demo." + sqid + ".oncarlos.com", Slug: "pi-demo", App: "pi-demo",
		Account: sqid, Pool: "shared", Region: "fleet/pi", Channel: "canary/pi-demo", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "", Pools: []string{"shared"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	rt := mustGet(t, reg, rec.Host)
	if rt.Socket != "" || rt.DBPath != "" {
		t.Fatalf("dispatch row must be socketless/dbless, got socket=%q db=%q", rt.Socket, rt.DBPath)
	}
	if rt.Region != "fleet/pi" || !rt.Provisioned {
		t.Fatalf("row must carry the fleet region and Provisioned, got region=%q prov=%v", rt.Region, rt.Provisioned)
	}
	if rt.App != rec.App || rt.Account != rec.Account || rt.Channel != rec.Channel {
		t.Fatalf("dispatch row = %+v, want app/account/channel to match the record", rt)
	}
}

// TestReconcileFleetBoxSkipsForeignFleetRecords: a fleet's own box (Region
// "fleet/pi") must not mint a dispatch row for a DIFFERENT fleet's record —
// dispatch minting is a platform-box grant (selfIsFleet false); a fleet box
// seeing a foreign fleet's record has no more standing over it than any
// other out-of-jurisdiction record.
func TestReconcileFleetBoxSkipsForeignFleetRecords(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "x." + sqid + ".oncarlos.com", Slug: "x", App: "x",
		Account: sqid, Pool: "shared", Region: "fleet/other", Channel: "canary/x", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "fleet/pi", Pools: []string{"shared"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get(rec.Host); err != nil || rt != nil {
		t.Errorf("fleet box must not mint another fleet's dispatch row: %+v %v", rt, err)
	}
}

// TestReconcileMintDispatchRowRespectsPoolServed: the dispatch arm carries
// the same pool gate as every other jurisdiction arm — a platform box that
// does not serve the record's pool mints nothing for it, fleet-placed or
// not.
func TestReconcileMintDispatchRowRespectsPoolServed(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "unserved." + sqid + ".oncarlos.com", Slug: "unserved", App: "unserved",
		Account: sqid, Pool: "shared", Region: "fleet/pi", Channel: "canary/unserved", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	// This box serves "tito", not the record's "shared" pool.
	cfg := ReconcileConfig{Region: "", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get(rec.Host); err != nil || rt != nil {
		t.Errorf("minted a dispatch row for an unserved pool: %+v %v", rt, err)
	}
}

// TestReconcileDuplicateHostFleetLoserDoesNotStealWinnersShape pins that
// dispatchOnly is decided per WINNING record, written only after
// duplicate-host arbitration, never before it. Two records name the same
// host — one full-fat (this box's own region), one fleet-placed — with the
// full-fat record's key sorting first (asserted below, since s.List hands
// the loop key order, not registration order, and that order is what
// decides the dup winner). The full-fat record wins the arbitration and
// must mint with its own real Socket/DBPath: a fleet-placed record that
// LOSES the arbitration must never blank the winner's shape on its way out.
func TestReconcileDuplicateHostFleetLoserDoesNotStealWinnersShape(t *testing.T) {
	s, sqid := setup(t)
	host := "dup." + sqid + ".oncarlos.com"
	local := Record{Schema: 1, Host: host, Slug: "dup", App: "aaa-local",
		Account: sqid, Pool: "shared", Region: "ie", Channel: "stable", CreatedAt: time.Now()}
	fleet := Record{Schema: 1, Host: host, Slug: "dup", App: "zzz-fleet",
		Account: sqid, Pool: "shared", Region: "fleet/pi", Channel: "canary/dup", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, local); err != nil {
		t.Fatal(err)
	}
	if err := CreateRecord(ctx, s, fleet); err != nil {
		t.Fatal(err)
	}
	if k1, k2 := RecordKey(sqid, local.App, host), RecordKey(sqid, fleet.App, host); k2 < k1 {
		t.Fatalf("test premise broken: fleet record key %q would sort before local key %q", k2, k1)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"shared"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	rt := mustGet(t, reg, host)
	if rt.App != local.App {
		t.Fatalf("duplicate host resolved to app %q, want first-seen %q", rt.App, local.App)
	}
	if rt.Socket == "" || rt.DBPath == "" {
		t.Fatalf("winner's full-fat shape was stolen by the fleet-placed loser: socket=%q db=%q", rt.Socket, rt.DBPath)
	}
}

// TestReconcileConvergesLiveAppOntoFleetDispatchShape pins that an app
// already resident and Provisioned locally, re-placed onto a fleet (console
// `apps place`, mid-lifecycle — this feature's most likely path), converges
// its existing Socket/DBPath away instead of logging the shape-drift
// warning forever — PROVIDED the row's own Region has already converged to
// the fleet placement too (classDiffers requires want.Region ==
// existing.Region before this arm may run at all; see
// TestReconcileWithholdsDispatchConvergeUntilRegionAgrees for the row that
// has NOT yet converged). dispatchOnly being true for this record is what
// proves the target Socket/DBPath are both "" — the class, unit and now
// region all agree, so this is a converge, not a mismatch.
//
// Both of placeAppTarget's writes (console/fleets.go) are reproduced: the
// registry's own Region column (SetPlacement — synchronous, the door a
// route's Region normally moves through) and the bucket record's Region
// (SetRecordRegion — what THIS pass reads back). A row whose Region already
// says "fleet/pi" and whose record now agrees is exactly the state a
// platform box's next pass finds it in.
func TestReconcileConvergesLiveAppOntoFleetDispatchShape(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := mustGet(t, reg, "acme.go.tito.io")
	if before.Socket == "" || before.DBPath == "" {
		t.Fatalf("test setup: expected a full-fat local mint, got %+v", before)
	}

	if err := reg.SetPlacement("acme.go.tito.io", "fleet/pi"); err != nil {
		t.Fatal(err)
	}
	if err := SetRecordRegion(ctx, s, sqid, "tito", "acme.go.tito.io", "fleet/pi"); err != nil {
		t.Fatal(err)
	}
	// The pass that reads the re-placed record is now a platform box, not
	// the record's own region — exactly what `apps place` does to every
	// reconcile pass that used to serve this host locally.
	platformCfg := ReconcileConfig{Region: "", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, platformCfg); err != nil {
		t.Fatal(err)
	}
	after := mustGet(t, reg, "acme.go.tito.io")
	if after.Socket != "" || after.DBPath != "" {
		t.Fatalf("row did not converge onto the dispatch shape: socket=%q db=%q", after.Socket, after.DBPath)
	}
	if !after.Provisioned {
		t.Error("converging onto the dispatch shape must not drop Provisioned")
	}
	if after.Region != "fleet/pi" {
		t.Errorf("Region = %q, want fleet/pi", after.Region)
	}

	// Idempotent: a second pass over the now-converged row writes nothing
	// further and logs no drift warning (see the switch's first arm).
	if err := Reconcile(ctx, s, reg, platformCfg); err != nil {
		t.Fatal(err)
	}
	stable := mustGet(t, reg, "acme.go.tito.io")
	if *stable != *after {
		t.Errorf("second pass changed the converged row: before %+v after %+v", after, stable)
	}
}

// TestReconcileWithholdsDispatchConvergeUntilRegionAgrees pins the other
// half of the guard TestReconcileConvergesLiveAppOntoFleetDispatchShape
// exercises: a row whose own Region has NOT yet converged to the record's
// fleet placement — identical setup, but no reg.SetPlacement — must take
// the loud default warning arm, not the dispatch-clearing one. Blanking
// Socket/DBPath while existing.Region still says "ie" would leave a row
// neither the local Socket path (Region says the process isn't here) nor
// the edge's fleet-dispatch case (Region doesn't say "fleet/pi" yet)
// can serve — silently turning "warns, keeps serving the old socket" into
// "serves nothing." The row must be left exactly as it was: still carrying
// its real Socket/DBPath, still serving locally, until Region itself
// converges (by whatever process converges it) and the dispatch arm may
// safely run.
func TestReconcileWithholdsDispatchConvergeUntilRegionAgrees(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := mustGet(t, reg, "acme.go.tito.io")
	if before.Socket == "" || before.DBPath == "" {
		t.Fatalf("test setup: expected a full-fat local mint, got %+v", before)
	}

	// The record moves; the row's own Region does NOT (no SetPlacement) —
	// the state a platform box whose registry the console's SetPlacement
	// never reached is in the moment it next reads this record.
	if err := SetRecordRegion(ctx, s, sqid, "tito", "acme.go.tito.io", "fleet/pi"); err != nil {
		t.Fatal(err)
	}
	platformCfg := ReconcileConfig{Region: "", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, platformCfg); err != nil {
		t.Fatal(err)
	}
	after := mustGet(t, reg, "acme.go.tito.io")
	if after.Socket != before.Socket || after.DBPath != before.DBPath {
		t.Fatalf("dispatch shape converged before Region did: socket %q -> %q, db %q -> %q",
			before.Socket, after.Socket, before.DBPath, after.DBPath)
	}
	if after.Region != "ie" {
		t.Errorf("Region = %q, want unchanged \"ie\" (only SetPlacement moves it)", after.Region)
	}
	if *after != *before {
		t.Errorf("row changed even though nothing here may converge it: before %+v after %+v", before, after)
	}
}

// 3. Idempotent.
func TestReconcileIdempotent(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("second pass changed the registry:\nbefore %+v\nafter  %+v", before, after)
	}
}

// 4. Converge seed.
func TestReconcileConvergesSeed(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := *mustGet(t, reg, "acme.go.tito.io")

	if err := PutManifest(ctx, s, sqid, "tito", Manifest{
		Schema: 1, App: "tito", Domain: "go.tito.io", Pool: "tito", Seed: []string{"seed", "-v"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after.Seed != `["seed","-v"]` {
		t.Errorf("seed = %q, want the converged manifest seed", after.Seed)
	}
	after.Seed = before.Seed
	if after != before {
		t.Errorf("converge touched more than Seed: before %+v after %+v", before, after)
	}
}

// Issue #130, as it happened in production on 2026-08-09: a record created
// on stable, deleted and recreated on edge, and the route row left on
// stable — a route pointing at a channel with no pointer, so every wake
// failed "no adoptable head" while carlos channels cheerfully showed edge
// promoted. Reconcile created from a record and never converged to one.
func TestReconcileConvergesChannel(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := *mustGet(t, reg, "acme.go.tito.io")

	rec.Channel = "edge"
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after.Channel != "edge" {
		t.Errorf("channel = %q, want edge — the record moved and the row did not", after.Channel)
	}
	after.Channel = before.Channel
	if after != before {
		t.Errorf("converge touched more than Channel: before %+v after %+v", before, after)
	}

	// The fleet runs on canary/* channels today (pinned in
	// internal/release/laddercheck_test.go); a converge that could not carry
	// one would stop deploys.
	rec.Channel = "canary/rehearsal"
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, "acme.go.tito.io").Channel; got != "canary/rehearsal" {
		t.Errorf("channel = %q, want canary/rehearsal", got)
	}
}

// The converge guard is load-bearing: an empty Channel means a malformed
// record, not "clear the channel" — an empty channel would pin the route to
// nothing, exactly the #130 failure mode. A route already provisioned on a
// real channel must keep it when its record goes channel-less, not have it
// blanked.
func TestReconcileConvergeGuardEmptyChannelLeavesRouteAlone(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := *mustGet(t, reg, "acme.go.tito.io")
	if before.Channel != "stable" {
		t.Fatalf("fixture's route didn't channel as expected: %+v", before)
	}

	rec.Channel = ""
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after != before {
		t.Errorf("channel-less record changed the row: before %+v after %+v", before, after)
	}
}

func TestReconcileConvergesEnvironment(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}

	rec.Environment = "staging"
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, "acme.go.tito.io").Environment; got != "staging" {
		t.Errorf("environment = %q, want staging", got)
	}

	// Clearing must reach the row too. Upsert deliberately PRESERVES a
	// non-empty environment (it cannot tell "untouched" from "cleared"), so
	// the clear has to go through the narrow setter — which is exactly why
	// this converge does not re-Upsert.
	rec.Environment = ""
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, "acme.go.tito.io").Environment; got != "" {
		t.Errorf("environment = %q, want it cleared", got)
	}
}

// An explicit Hibernate converges; an absent one never does. Absent means
// "the record does not speak to this", and a pass that stamped its
// derivation over an operator's deliberate SetHibernate would be the silent
// stomp this design exists to end.
func TestReconcileConvergesHibernateOnlyWhenExplicit(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetHibernate("acme.go.tito.io", false); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if mustGet(t, reg, "acme.go.tito.io").Hibernate {
		t.Error("an absent Hibernate re-asserted its derivation over an operator's setting")
	}

	on := true
	rec.Hibernate = &on
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !mustGet(t, reg, "acme.go.tito.io").Hibernate {
		t.Error("an explicit Hibernate did not converge")
	}
}

// StatusNamed is converged, so it carries Hibernate's tri-state for
// Hibernate's reason: explicit true reaches the row, explicit false CLEARS
// it, and absent is not an answer at all.
func TestReconcileConvergesStatusNamedWhenExplicit(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if mustGet(t, reg, "acme.go.tito.io").StatusNamed {
		t.Fatal("a record with no status_named minted an opted-in route")
	}

	on := true
	rec.StatusNamed = &on
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !mustGet(t, reg, "acme.go.tito.io").StatusNamed {
		t.Error("an explicit status_named:true did not converge onto the row")
	}

	off := false
	rec.StatusNamed = &off
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if mustGet(t, reg, "acme.go.tito.io").StatusNamed {
		t.Error("an explicit status_named:false did not clear the row's opt-in")
	}
}

// The whole reason StatusNamed is a pointer: an operator's `carlos add
// -status-named` opt-in survives every pass of a record that never mentions
// the field. A plain bool would read absent as an explicit false and quietly
// pull the app's name off the public status page.
func TestReconcileAbsentStatusNamedDoesNotStompOptIn(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetStatusNamed("acme.go.tito.io", true); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !mustGet(t, reg, "acme.go.tito.io").StatusNamed {
		t.Error("an absent StatusNamed stamped its default over an operator's opt-in")
	}
}

// haRecord is the multi-upstream fixture: a service route fronting two
// processes, the shape the HA design (issue #152) added Addrs/Health for.
func haRecord(sqid string) Record {
	return Record{Schema: 1, Host: "ha.go.tito.io", Slug: "ha", App: "tito",
		Account: sqid, Pool: "tito", Region: "ie", Channel: "stable", Kind: "service",
		Addrs: []string{"127.0.0.1:7001", "127.0.0.1:7002"}, CreatedAt: time.Now()}
}

// TestReconcileConvergesUpstreams: a record whose upstream set (or probe
// config) changes AFTER the route was minted converges onto the owned row
// within one pass, exactly as Channel and Environment do.
//
// This is the drift Task 7's review found: registry.SetUpstreams existed with
// no non-test caller and the owned-row branch compared Kind/Addr/Unit/Socket/
// DBPath only, so a record that gained, lost or reordered an upstream kept
// serving the set it was minted with forever — silently, since the drift log
// never looked at those columns either. The console's PATCH door writes
// exactly this record field, so without this converge that door would move
// the bucket and nothing else.
func TestReconcileConvergesUpstreams(t *testing.T) {
	s, sqid := setup(t)
	rec := haRecord(sqid)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := *mustGet(t, reg, "ha.go.tito.io")
	if before.Addrs != "127.0.0.1:7001,127.0.0.1:7002" {
		t.Fatalf("minted Addrs = %q, want the pair", before.Addrs)
	}

	// One upstream replaced: the row must follow the record.
	rec.Addrs = []string{"127.0.0.1:7001", "127.0.0.1:7003"}
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "ha.go.tito.io")
	if after.Addrs != "127.0.0.1:7001,127.0.0.1:7003" {
		t.Errorf("Addrs = %q, want the record's new set — the record moved and the row did not", after.Addrs)
	}
	after.Addrs = before.Addrs
	if after != before {
		t.Errorf("the upstream converge touched more than Addrs: before %+v after %+v", before, after)
	}

	// ORDER is shape-significant (shapeMismatch compares the joined column
	// verbatim), so a reordered record is a converge, not a no-op.
	rec.Addrs = []string{"127.0.0.1:7003", "127.0.0.1:7001"}
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, "ha.go.tito.io").Addrs; got != "127.0.0.1:7003,127.0.0.1:7001" {
		t.Errorf("Addrs = %q, want the record's order", got)
	}

	// The probe config converges through the same setter, and lands
	// fully-defaulted — an un-defaulted interval_ms of 0 reaching the edge
	// would be a tight-loop probe against a customer upstream.
	rec.Health = &Health{Path: "/healthz"}
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	var probe Health
	if err := json.Unmarshal([]byte(mustGet(t, reg, "ha.go.tito.io").Health), &probe); err != nil {
		t.Fatalf("row Health is not probe JSON: %v", err)
	}
	if probe.Path != "/healthz" || probe.IntervalMS != 2000 || probe.Status != 200 {
		t.Errorf("converged probe = %+v, want /healthz with the platform defaults filled in", probe)
	}

	// A pass over an unchanged record writes nothing further: converge is
	// idempotent, not a write every tick.
	steady := *mustGet(t, reg, "ha.go.tito.io")
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if again := *mustGet(t, reg, "ha.go.tito.io"); again != steady {
		t.Errorf("a second pass over an unchanged record moved the row: %+v -> %+v", steady, again)
	}
}

// TestReconcileConvergesLegacyAddrToAddrs is the migration this whole feature
// exists to make possible: a tenant that has been serving on ONE addr since
// before Addrs existed (kass, keymail, the consoles) gains a second upstream
// through the console's PATCH door, which rewrites the record from Addr to
// Addrs. The row must end up agreeing with the record on ALL THREE upstream
// columns.
//
// Found in review, 2026-08-12: converging addrs while leaving the row's addr
// standing cost three separate things — the pass logged "record describes a
// different route SHAPE ... carlos remove" every tick forever, the row could
// never be re-adopted (shapeMismatch compares addr), and clearing the set
// later would resurrect the decommissioned upstream through AddrList's fold.
func TestReconcileConvergesLegacyAddrToAddrs(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "whole.go.tito.io", Slug: "whole", App: "tito", Account: sqid,
		Pool: "tito", Region: "ie", Channel: "stable", Kind: "service",
		Addr: "127.0.0.1:9443", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, reg, "whole.go.tito.io"); got.Addr != "127.0.0.1:9443" || got.Addrs != "" {
		t.Fatalf("legacy mint = addr %q addrs %q, want the single addr alone", got.Addr, got.Addrs)
	}

	// What the PATCH door writes: the set stated whole, the legacy spelling
	// retired.
	rec.Addr = ""
	rec.Addrs = []string{"127.0.0.1:9443", "127.0.0.1:9444"}
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "whole.go.tito.io")
	if after.Addr != "" {
		t.Errorf("row Addr = %q after the migration, want it retired — AddrList would fold it back in", after.Addr)
	}
	if after.Addrs != "127.0.0.1:9443,127.0.0.1:9444" {
		t.Errorf("row Addrs = %q, want the record's set", after.Addrs)
	}
	if after.Health == "" {
		t.Error("a multi-upstream row converged without a probe — the edge cannot tell which upstream is dark")
	}
	if list := after.AddrList(); len(list) != 2 {
		t.Errorf("AddrList = %v, want exactly the two upstreams (a stale addr folded back in is live traffic to a dead backend)", list)
	}

	// The row now IS the route the record describes: no drift, and adoptable
	// (shapeMismatch is the adoption gate AND the drift test — the two failures
	// the un-cleared addr caused, asserted at their source).
	seed := seedJSON(&Manifest{Seed: []string{"seed"}}) // setup()'s manifest
	if reason := shapeMismatch(after, routeFor(rec, cfg.DataDir, seed)); reason != "" {
		t.Errorf("converged row still diverges from its record (%s) — the pass would log this every tick and refuse re-adoption", reason)
	}

	// Clearing the set on a route that no longer has a legacy addr to fall
	// back on: the columns empty out together, and nothing resurrects.
	rec.Addrs = nil
	rec.Kind = "instance" // a service with no upstream is refused by ValidateShape
	putReplace(t, s, RecordKey(sqid, "tito", rec.Host), mustJSON(t, rec))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	cleared := *mustGet(t, reg, "whole.go.tito.io")
	if cleared.Addr != "" || cleared.Addrs != "" || cleared.Health != "" {
		t.Errorf("cleared row = addr %q addrs %q health %q, want all three empty", cleared.Addr, cleared.Addrs, cleared.Health)
	}
	if cleared.AddrList() != nil {
		t.Errorf("AddrList = %v after clearing, want nil — a resurrected upstream is traffic to a decommissioned backend", cleared.AddrList())
	}
}

// TestReconcileLeavesLegacySingleAddrUpstreamsAlone is the additivity guard
// on the converge above: every record in a production bucket today is
// single-Addr or socket-backed, carries no addrs and no probe, and must
// converge to the same empty columns it has always had — never to a
// one-element Addrs the fold-back (AddrsOrDefault) would produce.
func TestReconcileLeavesLegacySingleAddrUpstreamsAlone(t *testing.T) {
	s, sqid := setup(t)
	for _, rec := range []Record{
		acmeRecord(sqid), // socket-backed instance, no addr at all
		{Schema: 1, Host: "whole.go.tito.io", Slug: "whole", App: "tito", Account: sqid,
			Pool: "tito", Region: "ie", Channel: "stable", Kind: "service",
			Addr: "127.0.0.1:9443", CreatedAt: time.Now()},
	} {
		if err := CreateRecord(ctx, s, rec); err != nil {
			t.Fatal(err)
		}
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := map[string]registry.Route{}
	for _, h := range []string{"acme.go.tito.io", "whole.go.tito.io"} {
		before[h] = *mustGet(t, reg, h)
		if before[h].Addrs != "" || before[h].Health != "" {
			t.Fatalf("%s minted with upstream columns set: %+v", h, before[h])
		}
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	for h, want := range before {
		if got := *mustGet(t, reg, h); got != want {
			t.Errorf("%s moved on a converge pass: %+v -> %+v", h, want, got)
		}
	}
}

// 5. Conflict.
func TestReconcileLeavesConflictAlone(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{Host: "acme.go.tito.io", Kind: "instance", App: "other",
		Status: "ready", Addr: "127.0.0.1:9000"}
	reg := regWith(t, handAdded)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	before := *mustGet(t, reg, "acme.go.tito.io")
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if before != after {
		t.Errorf("conflicting hand-added route changed: before %+v after %+v", before, after)
	}
	if n, err := reg.List(); err != nil || len(n) != 1 {
		t.Errorf("pass minted something alongside the conflict: %+v %v", n, err)
	}
}

// 6. Remove.
func TestReconcileRemoves(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{Host: "neighbor.go.tito.io", Kind: "instance", App: "other",
		Status: "ready", Addr: "127.0.0.1:9001"}
	foreign := registry.Route{Host: "us.go.tito.io", Kind: "instance", App: "tito",
		Status: "ready", Provisioned: true, Region: "us", Pool: "tito", Account: sqid}
	reg := regWith(t, handAdded, foreign)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "acme.go.tito.io") // minted first

	if err := DeleteRecord(ctx, s, sqid, "tito", "acme.go.tito.io"); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("acme.go.tito.io"); err != nil || rt != nil {
		t.Errorf("retired route survived: %+v %v", rt, err)
	}
	mustGet(t, reg, "neighbor.go.tito.io") // hand-added, never provisioned: survives
	mustGet(t, reg, "us.go.tito.io")       // provisioned but out of this box's region: survives
}

// 7. Fail-safe.
func TestReconcileFailSafeOnBrokenAccountManifest(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "acme.go.tito.io") // minted while the manifest was good

	putReplace(t, s, "accounts/"+sqid+"/account.json", []byte("not json"))
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	// Mints nothing new for the now-unreadable account, but the existing
	// provisioned route must NOT be retired: readFailed disables removal for
	// the whole pass, even though the record has (from this pass's point of
	// view, with the account unknown) effectively vanished from the diff set.
	mustGet(t, reg, "acme.go.tito.io")

	putReplace(t, s, "accounts/"+sqid+"/account.json", accountManifestBody(acctID, sqid, "Tito"))
	if err := DeleteRecord(ctx, s, sqid, "tito", "acme.go.tito.io"); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("acme.go.tito.io"); err != nil || rt != nil {
		t.Errorf("route survived after the manifest was fixed and the record removed: %+v %v", rt, err)
	}
}

// A manifest READ FAILURE (as opposed to "no manifest") must not wipe an
// already-provisioned route's seed: seedFor's "" fallback is only safe to
// hand a brand-new mint (nothing existing to protect), never the converge
// branch. This pins the self-review fix in reconcile.go's seedFor/seedIsKnown
// split — the first passing implementation called SetSeed(host, "") here,
// which would erase a working seed on a transient blip.
//
// It also confirms readFailed from a manifest read failure disables removal
// for the WHOLE pass, not only the account-listing step the brief's step 1
// names explicitly: a second, in-scope provisioned route with no matching
// record this pass (the removal phase's only candidate) must survive too.
func TestReconcileWithholdsSeedOnManifestReadFailure(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := *mustGet(t, reg, "acme.go.tito.io")
	if before.Seed != `["seed"]` {
		t.Fatalf("fixture's route didn't seed as expected: %+v", before)
	}

	// A second provisioned, in-scope route with no matching record at all —
	// the removal phase's only candidate this pass.
	if err := reg.Upsert(registry.Route{Host: "ghost.go.tito.io", Kind: "instance", App: "tito",
		Status: "ready", Provisioned: true, Region: "ie", Pool: "tito", Account: sqid}); err != nil {
		t.Fatal(err)
	}

	// Break the app's instances.json: GetManifest now fails non-ENOENT.
	putReplace(t, s, ManifestKey(sqid, "tito"), []byte("not json"))

	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}

	after := *mustGet(t, reg, "acme.go.tito.io")
	if after.Seed != before.Seed {
		t.Errorf("manifest read failure wiped an existing route's seed: before %q after %q", before.Seed, after.Seed)
	}
	after.Seed = before.Seed
	if after != before {
		t.Errorf("manifest read failure touched more than Seed: before %+v after %+v", before, after)
	}

	mustGet(t, reg, "ghost.go.tito.io") // removal skipped for the whole pass
}

// 8. Malformed record.
func TestReconcileSkipsMalformedRecord(t *testing.T) {
	s, sqid := setup(t)
	body, err := json.Marshal(Record{Schema: 1, Host: "wrong-host.go.tito.io", Slug: "wrong",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie", Channel: "stable", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	// Written at the key for "acme.go.tito.io" but the body claims a
	// different host: the record disagrees with its own path.
	if _, err := s.Put(ctx, RecordKey(sqid, "tito", "acme.go.tito.io"), body, ""); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("acme.go.tito.io"); err != nil || rt != nil {
		t.Errorf("minted from a malformed record's key host: %+v %v", rt, err)
	}
	if rt, err := reg.Get("wrong-host.go.tito.io"); err != nil || rt != nil {
		t.Errorf("minted from a malformed record's body host: %+v %v", rt, err)
	}
}

// The record is the authorization, and this pass builds a socket path and a
// database path out of it — so the host-shape invariant the console's create
// door enforces has to hold at THIS door too, not by trusting the other one.
// A record written straight into the bucket (or by a future/older writer)
// whose host is not a hostname must not become a route: nothing downstream
// re-checks it. Skipped loudly, and protected from removal for the same
// reason a corrupted body is — an unusable record is not a retired one.
func TestReconcileSkipsRecordWithInvalidHostShape(t *testing.T) {
	s, sqid := setup(t)
	const bad = "acme$evil.go.tito.io"
	body, err := json.Marshal(Record{Schema: 1, Host: bad, Slug: "acme$evil", App: "tito",
		Account: sqid, Pool: "tito", Region: "ie", Channel: "stable", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	// Key and body agree — the only thing wrong here is the host itself.
	if _, err := s.Put(ctx, RecordKey(sqid, "tito", bad), body, ""); err != nil {
		t.Fatal(err)
	}
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get(bad); err != nil || rt != nil {
		t.Errorf("minted a route from a record whose host is not a hostname: %+v %v", rt, err)
	}
	// The good neighbour in the same pass is untouched by the skip.
	mustGet(t, reg, "acme.go.tito.io")

	// And a route that somehow already carries that host is not treated as
	// retired: the record is there, it just cannot be used.
	if err := reg.Upsert(registry.Route{Host: bad, Kind: "instance", App: "tito",
		Status: "ready", Provisioned: true, Region: "ie", Pool: "tito", Account: sqid}); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, bad)
}

// ValidateShape is a safety net, not just the console door's policy check:
// a record can reach the bucket by paths other than the console (an older
// or future writer, or direct bucket access), and this pass must not
// materialize one whose Kind/Addr/Unit/Environment combination is
// malformed. Skipped loudly, and protected from removal for the same
// reason a corrupted body or an invalid host shape is — an unusable record
// is not a retired one.
func TestReconcileSkipsRecordWithInvalidShape(t *testing.T) {
	s, sqid := setup(t)
	// kind "service" with no addr: ValidateShape refuses this combination
	// (the platform only proxies to a service, so it must name its
	// upstream), but it agrees with its own key path and its host shape is
	// fine — the only thing wrong is the Kind/Addr combination itself.
	bad := Record{Schema: 1, Host: "bad-service.go.tito.io", Slug: "bad-service", App: "tito",
		Account: sqid, Pool: "tito", Region: "ie", Channel: "stable", Kind: "service",
		CreatedAt: time.Now()}
	body, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, RecordKey(sqid, "tito", bad.Host), body, ""); err != nil {
		t.Fatal(err)
	}
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get(bad.Host); err != nil || rt != nil {
		t.Errorf("minted a route from a shape-invalid record: %+v %v", rt, err)
	}
	// The good neighbour in the same pass is untouched by the skip.
	mustGet(t, reg, "acme.go.tito.io")

	// And a route that somehow already carries that host is not treated as
	// retired: the record is there, it just cannot be used.
	if err := reg.Upsert(registry.Route{Host: bad.Host, Kind: "instance", App: "tito",
		Status: "ready", Provisioned: true, Region: "ie", Pool: "tito", Account: sqid}); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, bad.Host)
}

// ValidateShape deliberately does not inspect Channel (it validates shape
// fields, Channel is not one), but a channel-less record must not become a
// route pinned to no channel — that is issue #130's failure mode (a route
// whose channel resolves to nothing, waking with "no adoptable head")
// arriving through the MINT door instead of the converge door Task 3
// closed. Skipped loudly at the read-path gate, and protected from removal
// for the same reason a corrupted body is — an unusable record is not a
// retired one.
func TestReconcileSkipsRecordWithEmptyChannel(t *testing.T) {
	s, sqid := setup(t)
	bad := acmeRecord(sqid)
	bad.Host, bad.Slug, bad.Channel = "no-channel.go.tito.io", "no-channel", ""
	body, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, RecordKey(sqid, "tito", bad.Host), body, ""); err != nil {
		t.Fatal(err)
	}
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get(bad.Host); err != nil || rt != nil {
		t.Errorf("minted a route from a channel-less record: %+v %v", rt, err)
	}
	// The good neighbour in the same pass is untouched by the skip.
	mustGet(t, reg, "acme.go.tito.io")

	// And a route that somehow already carries that host is not treated as
	// retired: the record is there, it just cannot be used.
	if err := reg.Upsert(registry.Route{Host: bad.Host, Kind: "instance", App: "tito",
		Status: "ready", Provisioned: true, Region: "ie", Pool: "tito", Account: sqid}); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, bad.Host)
}

// CRITICAL regression (code review finding): an existing route's record
// going unparseable — not gone, just unreadable this pass — must never read
// as "the bucket retired it". Before the fix, json.Unmarshal failure and
// path-disagreement both log-and-continue without setting readFailed and
// without the host entering recs, so the removal phase deleted the route.
// A single non-additive change to Record's wire shape reaching an older
// binary would make EVERY existing record fail exactly this way, turning
// one tick into a mass fleet retirement. The fix (protect map, keyed on the
// record's KEY-derived host) is deliberately narrower than readFailed: it
// holds back only the specific corrupted host, so a genuinely retired
// neighbor is still removed in the very same pass — proven below.
func TestReconcileProtectsRouteWithCorruptedRecordBody(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "acme.go.tito.io") // minted while the record was good

	// Corrupt the record body IN PLACE (a replace, not a delete) — the
	// shape a non-additive encoding change would produce on an old binary.
	putReplace(t, s, RecordKey(sqid, "tito", "acme.go.tito.io"), []byte("not json"))

	// A second, genuinely retired route: its record is deleted outright
	// (not corrupted), so it must still be removed in the SAME pass — this
	// is what proves protect is narrow, not a readFailed-style pass-wide
	// veto.
	ghost := registry.Route{Host: "ghost.go.tito.io", Kind: "instance", App: "tito",
		Status: "ready", Provisioned: true, Region: "ie", Pool: "tito", Account: sqid}
	if err := reg.Upsert(ghost); err != nil {
		t.Fatal(err)
	}

	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "acme.go.tito.io") // protected: an unparseable record is not "gone"
	if rt, err := reg.Get("ghost.go.tito.io"); err != nil || rt != nil {
		t.Errorf("a genuinely record-less route was not removed alongside a protected one: %+v %v", rt, err)
	}
}

// IMPORTANT regression (code review finding): two accounts holding a record
// for the same host must not resolve by silent last-writer-wins map
// overwrite (the losing tenant's record would vanish from the pass with no
// diagnostic). First-seen (bucket listing order) wins; the loser is skipped
// loudly and produces no second route, no crash.
func TestReconcileDuplicateHostAcrossAccountsFirstSeenWins(t *testing.T) {
	s := dirStore(t)
	sqid1 := writeAccountManifest(t, s, 2, "Tito")
	sqid2 := writeAccountManifest(t, s, 3, "Other")
	rec1 := Record{Schema: 1, Host: "dup.go.tito.io", Slug: "dup", App: "tito",
		Account: sqid1, Pool: "tito", Region: "ie", Channel: "stable", CreatedAt: time.Now()}
	rec2 := Record{Schema: 1, Host: "dup.go.tito.io", Slug: "dup", App: "tito",
		Account: sqid2, Pool: "tito", Region: "ie", Channel: "stable", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec1); err != nil {
		t.Fatal(err)
	}
	if err := CreateRecord(ctx, s, rec2); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}

	// The winner is whichever record's KEY sorts first — that is the order
	// s.List("apps/") actually hands the reconcile loop, so this must be
	// derived, never assumed.
	key1, key2 := RecordKey(sqid1, "tito", rec1.Host), RecordKey(sqid2, "tito", rec2.Host)
	winner := sqid1
	if key2 < key1 {
		winner = sqid2
	}
	got := mustGet(t, reg, "dup.go.tito.io")
	if got.Account != winner {
		t.Errorf("duplicate host resolved to account %q, want first-seen %q", got.Account, winner)
	}
	if routes, err := reg.List(); err != nil || len(routes) != 1 {
		t.Errorf("duplicate host produced %d routes, want exactly 1: %+v %v", len(routes), routes, err)
	}
}

// Trash: an app in the trash provisions nothing. Its record may still be in
// the bucket (purge is what deletes it), but minting a route for it would
// fight domains.Reconcile's trash pass — which drops a trashed app's routes
// every tick — forever. Restore lifts the refusal the very next pass.
func TestReconcileDeclinesTrashedApp(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	if err := release.TrashApp(ctx, s, sqid, "tito", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("acme.go.tito.io"); err != nil || rt != nil {
		t.Fatalf("minted a trashed app's instance route: %+v %v", rt, err)
	}

	if err := release.RestoreApp(ctx, s, sqid, "tito"); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "acme.go.tito.io")
}

// Trash: declining to MINT is the whole refusal — a route that already
// exists when the app is trashed is not retired by this pass. Its record is
// still in the bucket (present in recs), so the removal phase's "record
// gone" trigger never fires; dropping a trashed app's routes is
// domains.Reconcile's call alone, behind its production-flag guard.
func TestReconcileLeavesTrashedAppsExistingRoute(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t, registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie", Channel: "stable",
		Hibernate: true, Provisioned: true, Seed: `["seed"]`, Status: "ready",
	})
	if err := release.TrashApp(ctx, s, sqid, "tito", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "acme.go.tito.io")
}

// Trash: an unreadable or malformed marker also declines minting — not
// minting is the reversible direction, and a writer who could plant garbage
// here to stall minting can already retire the instance outright by
// deleting its record.
func TestReconcileDeclinesUnreadableTrashMarker(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	if err := release.TrashApp(ctx, s, sqid, "tito", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	putReplace(t, s, release.AppTombstoneKey(sqid, "tito"), []byte("{not json"))
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get("acme.go.tito.io"); err != nil || rt != nil {
		t.Fatalf("an unreadable trash marker still minted a route: %+v %v", rt, err)
	}
}

// Design §4.2 — the payoff. Backfilling the fleet is a pure bucket-side
// write per route: describe what is already there, and the next serial bump
// adopts it. No carlos add, no SSM session, no on-box verb.
func TestReconcileAdoptsMatchingHandAddedRoute(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	rec.Channel = "edge"
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	// The route as an operator hand-added it before records existed: the
	// same shape, a different channel, and no Provisioned flag.
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Hibernate: true, Status: "ready",
	}
	reg := regWith(t, handAdded)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	got := *mustGet(t, reg, "acme.go.tito.io")
	if !got.Provisioned {
		t.Fatal("a matching hand-added route was not adopted")
	}
	if got.Channel != "edge" {
		t.Errorf("channel = %q, want edge — adoption should converge in the same pass", got.Channel)
	}
}

// The match test EXCLUDES the three columns the record is taking ownership
// of. Requiring them to agree first would make adoption impossible in
// exactly the case it exists for — a hand-added route on the wrong channel
// is the whole reason to adopt it.
func TestReconcileAdoptionIgnoresOwnedColumns(t *testing.T) {
	s, sqid := setup(t)
	rec := acmeRecord(sqid)
	rec.Channel = "edge"
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "canary/rehearsal", Environment: "staging", Hibernate: false, Status: "ready",
	}
	reg := regWith(t, handAdded)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !mustGet(t, reg, "acme.go.tito.io").Provisioned {
		t.Error("adoption refused over a Channel/Environment/Hibernate difference")
	}
}

// A shape that differs is left exactly as alone as it is today. This is the
// guard that stands between "adopt on match" and reconcile's removal phase
// acquiring authority over a route it does not describe.
func TestReconcileRefusesToAdoptMismatchedRoute(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	mismatched := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "other", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Hibernate: true, Status: "ready",
	}
	reg := regWith(t, mismatched)
	before := *mustGet(t, reg, "acme.go.tito.io")
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after != before {
		t.Errorf("a mismatched route was touched: before %+v after %+v", before, after)
	}
	if after.Provisioned {
		t.Error("a mismatched route was adopted — removal authority granted over a route the record does not describe")
	}
}

// A record has no field for Backing — registry.Route.Backing's own doc
// comment calls it a box-scoped operator column, alongside capability
// grants and tunnels — so a record can never describe a carlos-app@<host>
// unit tenant at all. Even a row that otherwise matches in every column
// must not be adopted: adoption would hand this pass's removal phase
// authority over a row it cannot even state the shape of.
func TestReconcileRefusesToAdoptBackedRoute(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Hibernate: true, Status: "ready",
		Backing: registry.BackingUnit,
	}
	reg := regWith(t, handAdded)
	before := *mustGet(t, reg, "acme.go.tito.io")
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after != before {
		t.Errorf("a Backing-owned route was touched: before %+v after %+v", before, after)
	}
	if after.Provisioned {
		t.Error("a carlos-app@ unit tenant was adopted — a record cannot state its Backing")
	}
}

// Tunnel is routing-decisive and OUTRANKS the Socket/Addr a record can
// state: internal/edge picks the tunnel proxy before it ever looks at
// Socket (edge.go's route-selection switch), so a tunnel-backed route can
// otherwise agree with a record on every other compared column while every
// byte it actually serves goes down a channel the record cannot see or
// reclaim (2026-08-10 review, Critical).
func TestReconcileRefusesToAdoptTunnelBoundRoute(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Hibernate: true, Status: "ready",
		Tunnel: "pi-fleet",
	}
	reg := regWith(t, handAdded)
	before := *mustGet(t, reg, "acme.go.tito.io")
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after != before {
		t.Errorf("a tunnel-bound route was touched: before %+v after %+v", before, after)
	}
	if after.Provisioned {
		t.Error("a tunnel-bound route was adopted — a record cannot state or reclaim its Tunnel binding")
	}
}

// Caps is the operator-granted, box-local capability-grant column, and
// registry.Delete's purge of a route's grants is already a human-gated,
// last-resort action elsewhere in this file (the shape-drift log). Adoption
// must not hand that purge to an unattended bucket-record deletion
// (2026-08-10 review, Critical).
func TestReconcileRefusesToAdoptCapsBearingRoute(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Hibernate: true, Status: "ready",
		Caps: "port:25",
	}
	reg := regWith(t, handAdded)
	before := *mustGet(t, reg, "acme.go.tito.io")
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after != before {
		t.Errorf("a caps-bearing route was touched: before %+v after %+v", before, after)
	}
	if after.Provisioned {
		t.Error("a caps-bearing route was adopted — its grants would now be one record deletion from purged")
	}
}

// domains.mintedRoute builds platform routes with empty Slug/Pool/Region/
// DBPath, copying Kind/Socket/Addr from the source route — so a record
// whose Slug/Pool/Region are also empty (an unconstrained-region/pool box)
// can otherwise agree with a platform-minted row on every other compared
// column. Adoption must not hand this pass's removal authority to a row
// domains.Reconcile already owns and periodically re-Upserts/removes on its
// own authority (2026-08-10 review, Important 1).
func TestReconcileRefusesToAdoptPlatformRoute(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "acme.go.tito.io", App: "tito", Account: sqid,
		Channel: "stable", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Status: "ready", Platform: true,
	}
	reg := regWith(t, handAdded)
	before := *mustGet(t, reg, "acme.go.tito.io")
	cfg := ReconcileConfig{DataDir: "/data"} // unconstrained region, default pool only
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after != before {
		t.Errorf("a platform-owned route was touched: before %+v after %+v", before, after)
	}
	if after.Provisioned {
		t.Error("a platform-owned route was adopted — removal authority granted to a second pass")
	}
}

// Same guard, the other flag domains.Reconcile also uses for its own
// removal authority (2026-08-10 review, Important 1).
func TestReconcileRefusesToAdoptCanaryRoute(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "acme.go.tito.io", App: "tito", Account: sqid,
		Channel: "stable", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Status: "ready", Canary: true,
	}
	reg := regWith(t, handAdded)
	before := *mustGet(t, reg, "acme.go.tito.io")
	cfg := ReconcileConfig{DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after != before {
		t.Errorf("a canary-owned route was touched: before %+v after %+v", before, after)
	}
	if after.Provisioned {
		t.Error("a canary-owned route was adopted — removal authority granted to a second pass")
	}
}

// Nothing currently locked the derived Socket/DBPath comparison specifically
// — the only prior mismatch test differed on App, so a regression that
// dropped the DBPath comparison from shapeMismatch would leave the suite
// green (2026-08-10 review, test gap called out alongside the Important
// findings).
func TestReconcileRefusesToAdoptOnDBPathMismatch(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/other.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Hibernate: true, Status: "ready",
	}
	reg := regWith(t, handAdded)
	before := *mustGet(t, reg, "acme.go.tito.io")
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after := *mustGet(t, reg, "acme.go.tito.io")
	if after != before {
		t.Errorf("a DBPath-mismatched route was touched: before %+v after %+v", before, after)
	}
	if after.Provisioned {
		t.Error("a route was adopted despite a DBPath mismatch")
	}
}

// An adopted route is removable by the pass that adopted it, on the same
// terms as one it minted: the record disappearing is the bucket's own
// decision to retire the instance.
func TestReconcileRemovesAdoptedRouteWhenRecordGoes(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "instance",
		Socket: "/run/carlos/acme.go.tito.io.sock", DBPath: "/data/acme.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Hibernate: true, Status: "ready",
	}
	reg := regWith(t, handAdded)
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if err := DeleteRecord(ctx, s, sqid, "tito", "acme.go.tito.io"); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	rt, err := reg.Get("acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if rt != nil {
		t.Errorf("adopted route survived its record's deletion: %+v", rt)
	}
}

// A fleet-dispatch row is removable by the platform box that minted it, on
// the same Provisioned-grants-authority terms as any other row this pass
// owns: the mirrored scope check in the removal loop (rtIsFleet &&
// !selfIsFleet) must recognize a dispatch row's Region as this box's
// business even though it never equals cfg.Region.
func TestReconcileRemovesFleetDispatchRowWhenRecordGoes(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "pi-demo." + sqid + ".oncarlos.com", Slug: "pi-demo", App: "pi-demo",
		Account: sqid, Pool: "shared", Region: "fleet/pi", Channel: "canary/pi-demo", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reg := regWith(t)
	cfg := ReconcileConfig{Region: "", Pools: []string{"shared"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, rec.Host) // dispatch row minted first

	if err := DeleteRecord(ctx, s, sqid, "pi-demo", rec.Host); err != nil {
		t.Fatal(err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if rt, err := reg.Get(rec.Host); err != nil || rt != nil {
		t.Errorf("retired dispatch row survived: %+v %v", rt, err)
	}
}

// TestReconcileNonProvisionedFleetShapedRouteSurvivesRemoval: a hand-added
// route with a fleet-shaped Region but no Provisioned flag has never been
// granted removal authority by anything — the dispatch scope match
// (rtIsFleet && !selfIsFleet) widens WHICH rows are in this box's removal
// jurisdiction, never WHETHER a row in that jurisdiction may be removed.
func TestReconcileNonProvisionedFleetShapedRouteSurvivesRemoval(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil { // keeps the removal phase live
		t.Fatal(err)
	}
	handAdded := registry.Route{Host: "hand.fleet.oncarlos.com", Kind: "instance", App: "other",
		Status: "ready", Region: "fleet/pi", Pool: "shared"}
	reg := regWith(t, handAdded)
	cfg := ReconcileConfig{Region: "", Pools: []string{"shared", "tito"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "hand.fleet.oncarlos.com")
}

// TestReconcileProvisionedFleetRouteInUnservedPoolSurvivesRemoval: a
// Provisioned dispatch-shaped row in a pool this box does NOT serve is
// outside removal jurisdiction on the pool axis alone — the fleet-scope
// widening does not bypass poolServed, same as it does not bypass
// Provisioned.
func TestReconcileProvisionedFleetRouteInUnservedPoolSurvivesRemoval(t *testing.T) {
	s, sqid := setup(t)
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	unservedPool := registry.Route{Host: "pi-demo.other.oncarlos.com", Kind: "instance", App: "pi-demo",
		Status: "ready", Provisioned: true, Region: "fleet/pi", Pool: "other-pool"}
	reg := regWith(t, unservedPool)
	cfg := ReconcileConfig{Region: "", Pools: []string{"tito"}, DataDir: "/data"} // does not serve "other-pool"
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "pi-demo.other.oncarlos.com")
}

// TestReconcileFleetBoxDoesNotRemoveForeignFleetsProvisionedRow: a fleet
// box's own Region ("fleet/pi") satisfies selfIsFleet, which switches the
// dispatch-scope widening off entirely — a Provisioned row placed on a
// DIFFERENT fleet is not this box's business to remove even once its own
// record is gone, the same as it was never this box's business to mint.
func TestReconcileFleetBoxDoesNotRemoveForeignFleetsProvisionedRow(t *testing.T) {
	s, sqid := setup(t)
	rec := Record{Schema: 1, Host: "keep." + sqid + ".oncarlos.com", Slug: "keep", App: "keep",
		Account: sqid, Pool: "shared", Region: "fleet/pi", Channel: "canary/keep", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, rec); err != nil { // keeps the removal phase live on THIS fleet
		t.Fatal(err)
	}
	foreign := registry.Route{Host: "x.other.oncarlos.com", Kind: "instance", App: "x",
		Status: "ready", Provisioned: true, Region: "fleet/other", Pool: "shared"}
	reg := regWith(t, foreign)
	cfg := ReconcileConfig{Region: "fleet/pi", Pools: []string{"shared"}, DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, reg, "x.other.oncarlos.com")
}

// A dry-run pass reports what it would do and writes nothing — the backfill
// mitigation (design §4.3): a production route is adopted only after someone
// has read what adopting it would mean, because adoption is what grants the
// removal phase authority over that row. This exercises all four write
// shapes in the same pass — mint (acme.go.tito.io has no existing route),
// adopt (a hand-added route matching a record's shape but on the wrong
// channel), converge (an already-provisioned route whose channel,
// environment, hibernate and seed all disagree with its record), and remove
// (a provisioned route whose record is gone) — because a test that only
// covers minting would pass while a removal wrote through.
func TestReconcileDryRunWritesNothing(t *testing.T) {
	s, sqid := setup(t)

	// Mint: no existing route for this host.
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}

	// Adopt: a hand-added route matching the record's shape, on a
	// different channel AND environment — adoption would converge both in
	// the same pass. Two differing columns, deliberately: a dry-run report
	// that only ever mentioned channel here would leave environment's
	// change invisible to the operator reading it (design §4.3 review).
	adoptRec := Record{Schema: 1, Host: "adopt.go.tito.io", Slug: "adopt", App: "tito",
		Account: sqid, Pool: "tito", Region: "ie", Channel: "edge", Environment: "staging", CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, adoptRec); err != nil {
		t.Fatal(err)
	}
	adoptable := registry.Route{
		Host: "adopt.go.tito.io", Slug: "adopt", Kind: "instance",
		Socket: "/run/carlos/adopt.go.tito.io.sock", DBPath: "/data/adopt.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Hibernate: true, Status: "ready",
	}

	// Converge: already provisioned (this pass or an earlier one owns it),
	// but channel, environment, hibernate and seed all disagree.
	onHibernate := true
	ownedRec := Record{Schema: 1, Host: "owned.go.tito.io", Slug: "owned", App: "tito",
		Account: sqid, Pool: "tito", Region: "ie", Channel: "edge", Environment: "staging",
		Hibernate: &onHibernate, CreatedAt: time.Now()}
	if err := CreateRecord(ctx, s, ownedRec); err != nil {
		t.Fatal(err)
	}
	owned := registry.Route{
		Host: "owned.go.tito.io", Slug: "owned", Kind: "instance",
		Socket: "/run/carlos/owned.go.tito.io.sock", DBPath: "/data/owned.go.tito.io.db",
		App: "tito", Account: sqid, Pool: "tito", Region: "ie",
		Channel: "stable", Provisioned: true, Status: "ready",
	}

	// Remove: provisioned, in scope, and its record is gone.
	retired := registry.Route{Host: "gone.go.tito.io", Kind: "instance", App: "tito", Account: sqid,
		Pool: "tito", Region: "ie", Status: "ready", Provisioned: true}

	reg := regWith(t, adoptable, owned, retired)
	before, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data", DryRun: true}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	after, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("dry-run wrote to the registry:\nbefore %+v\nafter  %+v", before, after)
	}
	if rt, err := reg.Get("acme.go.tito.io"); err != nil || rt != nil {
		t.Errorf("dry-run minted a route: %+v %v", rt, err)
	}

	// Positive control (reviewer-flagged): the assertion above — total
	// state unchanged — would also pass if this fixture simply never
	// exercised the mint/adopt/converge/remove branches at all, e.g. if a
	// future validation change caused ownedRec to be skipped and
	// protect-ed, silently dropping the converge branch from coverage while
	// the test still reported green. Re-running the identical fixture for
	// real proves the fixture DOES drive every branch: if state came out
	// unchanged here too, the dry-run assertion above would have been
	// vacuous, not a proof of anything.
	cfg.DryRun = false
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	live, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(before, live) {
		t.Fatal("a real pass over the identical fixture left the registry unchanged — " +
			"the dry-run assertion above proves nothing if nothing was ever going to write")
	}
}

// The other side of that coin, and the one that matters more: a route no
// record ever described is never removed, no matter how many passes run.
// Adoption is the ONLY way this pass acquires removal authority, and this
// test is what stands between a backfill and a retired production route.
func TestReconcileNeverRemovesUnadoptedRoute(t *testing.T) {
	s, sqid := setup(t)
	// A record for some OTHER host, so the pass runs a full removal phase
	// with a non-empty record set rather than bailing early.
	if err := CreateRecord(ctx, s, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	handAdded := registry.Route{
		Host: "console.go.tito.io", Kind: "instance", App: "tito", Account: sqid,
		Pool: "tito", Region: "ie", Channel: "stable", Addr: "127.0.0.1:8090",
		Unit: "console.service", Status: "ready",
	}
	reg := regWith(t, handAdded)
	// Upsert stamps CreatedAt; read the row back so the final comparison
	// isn't comparing against a zero value the row never actually had.
	handAdded = *mustGet(t, reg, "console.go.tito.io")
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	for i := 0; i < 3; i++ {
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
	}
	got, err := reg.Get("console.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("a hand-added route with no record was removed")
	}
	if got.Provisioned {
		t.Error("a hand-added route with no record was adopted")
	}
	if *got != handAdded {
		t.Errorf("a hand-added route with no record was modified: %+v", got)
	}
}

// TestReconcileAdoptsStaticStoryRoute tests the backfill golden path:
// a declared static record adopts the story-shaped route that was
// hand-added before records existed. This is issue #82 backfill path.
func TestReconcileAdoptsStaticStoryRoute(t *testing.T) {
	s := dirStore(t)
	// Create a different account for story (id=3, to avoid collision with the tito account)
	storyAcctSqid := writeAccountManifest(t, s, 3, "Story")
	// Create an app manifest for story
	if err := PutManifest(ctx, s, storyAcctSqid, "story", Manifest{
		Schema: 1, App: "story", Domain: "carlosframework.com", Seed: []string{},
	}); err != nil {
		t.Fatal(err)
	}

	// Pre-Upsert the operator-added shape: a static route as it existed
	// before records were written to the bucket
	handAdded := registry.Route{
		Host: "story.carlosframework.com", Kind: "static",
		App: "story", Account: storyAcctSqid, Channel: "canary/live",
		Status: "ready",
	}
	reg := regWith(t, handAdded)

	// Write the matching declared record
	rec := Record{
		Schema: 1, Host: "story.carlosframework.com", App: "story",
		Account: storyAcctSqid, Channel: "canary/live", Kind: "static",
		CreatedAt: time.Now(),
	}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}

	// Run Reconcile with an unconstrained region/pool (matches the static route)
	cfg := ReconcileConfig{DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}

	// Assert the route is now Provisioned
	got := *mustGet(t, reg, "story.carlosframework.com")
	if !got.Provisioned {
		t.Fatal("the matching static route was not adopted")
	}

	// Static routes should have no Socket or DBPath
	if got.Socket != "" || got.DBPath != "" {
		t.Errorf("a static route derived filesystem paths: socket %q db %q", got.Socket, got.DBPath)
	}

	// Static routes should not be hibernating
	if got.Hibernate {
		t.Error("a static route was armed for hibernation — it has no process to wake")
	}
}

// Companion negative: a static record does NOT adopt an instance route.
// The kind must match for adoption to happen.
func TestReconcileRefusesAdoptInstanceRouteForStaticRecord(t *testing.T) {
	s := dirStore(t)
	// Create a different account for story (id=3)
	storyAcctSqid := writeAccountManifest(t, s, 3, "Story")
	// Create an app manifest for story
	if err := PutManifest(ctx, s, storyAcctSqid, "story", Manifest{
		Schema: 1, App: "story", Domain: "carlosframework.com", Seed: []string{},
	}); err != nil {
		t.Fatal(err)
	}

	// Pre-Upsert a route with Kind: "instance" (not "static")
	handAdded := registry.Route{
		Host: "story.carlosframework.com", Kind: "instance",
		Socket: "/run/carlos/story.carlosframework.com.sock",
		DBPath: "/data/story.carlosframework.com.db",
		App:    "story", Account: storyAcctSqid, Channel: "canary/live",
		Status: "ready",
	}
	reg := regWith(t, handAdded)
	before := *mustGet(t, reg, "story.carlosframework.com")

	// Write the matching declared record WITH Kind: "static"
	rec := Record{
		Schema: 1, Host: "story.carlosframework.com", App: "story",
		Account: storyAcctSqid, Channel: "canary/live", Kind: "static",
		CreatedAt: time.Now(),
	}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}

	// Run Reconcile
	cfg := ReconcileConfig{DataDir: "/data"}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}

	// Assert the route was NOT adopted (Provisioned still false)
	after := *mustGet(t, reg, "story.carlosframework.com")
	if after.Provisioned {
		t.Error("a kind-mismatched route was adopted — removal authority granted over a route the record does not describe")
	}

	// Verify the route was not modified at all
	if after != before {
		t.Errorf("a mismatched route was modified: before %+v after %+v", before, after)
	}
}

// TestRouteForCarriesAddrsAndHealth is Task 3's mint-side proof: a record
// with an explicit multi-upstream Addrs set mints a route whose Addrs is the
// comma-joined string and whose Health carries a fully-materialized default
// probe (design §Part II). A legacy single-Addr record mints a
// byte-identical route to before this field existed — routeFor only ever
// reads the record's EXPLICIT Addrs, never AddrsOrDefault's Addr-folding.
func TestRouteForCarriesAddrsAndHealth(t *testing.T) {
	rec := Record{Host: "m.example.com", App: "web", Account: "bab", Channel: "stable",
		Kind: "service", Addrs: []string{"10.0.0.1:3000", "10.0.0.2:3000"}}
	rt := routeFor(rec, "/data", "seed")
	if rt.Addrs != "10.0.0.1:3000,10.0.0.2:3000" {
		t.Fatalf("Addrs = %q", rt.Addrs)
	}
	if rt.Health == "" {
		t.Fatal("multi-addr record must mint default health JSON")
	}
	var h Health
	if err := json.Unmarshal([]byte(rt.Health), &h); err != nil || h.Path != "/" || h.FailAfter != 3 {
		t.Fatalf("health JSON = %q (%v)", rt.Health, err)
	}
	// Legacy single-addr record: byte-identical route to before this change.
	old := Record{Host: "s.example.com", App: "web", Account: "bab", Channel: "stable", Kind: "service", Addr: "10.0.0.9:3000"}
	ort := routeFor(old, "/data", "seed")
	if ort.Addrs != "" || ort.Health != "" || ort.Addr != "10.0.0.9:3000" {
		t.Fatalf("legacy record's route changed shape: %+v", ort)
	}
}

// TestRouteForMaterializesPartialHealthDefaults is the controller amendment
// from Task 1's review: a record with EXPLICIT-but-partial probe config
// (only Path set here) must still mint a route whose Health JSON carries the
// platform's fully-materialized defaults for every field the record left at
// zero. An un-defaulted interval_ms of 0 reaching the edge would mean a
// tight-loop probe against a customer upstream.
func TestRouteForMaterializesPartialHealthDefaults(t *testing.T) {
	rec := Record{Host: "m.example.com", App: "web", Account: "bab", Channel: "stable",
		Kind: "service", Addrs: []string{"10.0.0.1:3000", "10.0.0.2:3000"},
		Health: &Health{Path: "/healthz"}}
	rt := routeFor(rec, "/data", "seed")
	var h Health
	if err := json.Unmarshal([]byte(rt.Health), &h); err != nil {
		t.Fatalf("health JSON = %q (%v)", rt.Health, err)
	}
	if h.Path != "/healthz" {
		t.Fatalf("explicit Path lost: %+v", h)
	}
	if h.IntervalMS != 2000 {
		t.Fatalf("partial probe config minted an un-defaulted interval: %+v", h)
	}
	if h.FailAfter != 3 {
		t.Fatalf("partial probe config minted an un-defaulted fail_after: %+v", h)
	}
}

// TestShapeMismatchComparesAddrsAndHealth is Task 3's adopt-side proof:
// shapeMismatch must refuse to adopt a hand-added route whose Addrs or
// Health disagree with what the record describes, the same guard it already
// applies to the legacy Addr column.
func TestShapeMismatchComparesAddrsAndHealth(t *testing.T) {
	a := registry.Route{Kind: "service", Addrs: "x:1,y:2"}
	b := registry.Route{Kind: "service", Addrs: "x:1,z:3"}
	if shapeMismatch(a, b) == "" {
		t.Fatal("differing addrs adopted silently")
	}
	c := registry.Route{Kind: "service", Addrs: "x:1,y:2", Health: `{"path":"/up"}`}
	if shapeMismatch(a, c) == "" {
		t.Fatal("differing health adopted silently")
	}
	if shapeMismatch(a, registry.Route{Kind: "service", Addrs: "x:1,y:2"}) != "" {
		t.Fatal("equal shapes must match")
	}
}
