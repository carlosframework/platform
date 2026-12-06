package domains

import (
	"bytes"
	"context"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// pathsByPrefix collapses ListPaths into a prefix -> target map for one host.
func pathsByPrefix(t *testing.T, reg *registry.Registry, host string) map[string]string {
	t.Helper()
	rows, err := reg.ListPaths()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range rows {
		if p.Host == host {
			out[p.Prefix] = p.Target
		}
	}
	return out
}

// TestReconcileDerivesPathRows is the feature: a claim's Paths map becomes
// route_paths rows.
func TestReconcileDerivesPathRows(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "go.tito.io", "tito", "classic")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"paulca": "go.tito.io"},
	})

	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := pathsByPrefix(t, reg, "ti.to"); got["paulca"] != "go.tito.io" {
		t.Fatalf("route_paths = %v, want paulca -> go.tito.io", got)
	}
}

// TestReconcileRemovesUndesiredPathRows is the rollback path and the
// pass-ownership property: a prefix dropped from the published map disappears
// from the table on the next pass, with no delete verb anywhere.
func TestReconcileRemovesUndesiredPathRows(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "go.tito.io", "tito", "classic")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"paulca": "go.tito.io", "bigcorp": "go.tito.io"},
	})
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := SetClaimPaths(ctx, s, "ti.to", "tito", "classic",
		map[string]string{"paulca": "go.tito.io"}); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	got := pathsByPrefix(t, reg, "ti.to")
	if _, still := got["bigcorp"]; still {
		t.Fatalf("route_paths = %v, want bigcorp gone after it left the published map", got)
	}
	if got["paulca"] != "go.tito.io" {
		t.Fatalf("route_paths = %v, want paulca still routed", got)
	}
}

// TestReconcileRefusesCrossTenantTarget is the one genuinely new authorization
// rule in this feature: a prefix must never point another tenant's traffic at
// your backend.
func TestReconcileRefusesCrossTenantTarget(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "victim.example", "someone-else", "their-app")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"paulca": "victim.example"},
	})

	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 0 {
		t.Fatalf("route_paths = %v, want no row — the target belongs to another account", got)
	}
}

// TestReconcileDerivesNonLocalTarget: a target that is not a route on this
// box still derives its row (spec §5.1). The target may be homed on another
// box, and the edge checks it at request time (§5.3): a target that turns out
// to exist nowhere, or not to be eligible, falls through to the host's own
// route there, the same failure direction as before.
func TestReconcileDerivesNonLocalTarget(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"paulca": "not-deployed-here.example"},
	})

	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 1 || got["paulca"] != "not-deployed-here.example" {
		t.Fatalf("route_paths = %v, want paulca -> not-deployed-here.example", got)
	}
}

// TestReconcileDerivesRowsForNonLocalHost: every box derives the rows for
// every path-routed host, not only the box serving the host (spec §5.1), so
// a request for the host on any box can select its prefix. The rows carry
// the claim's account and app; the host's route owner is checked at request
// time (§5.3). A local target in the same claim still passes today's checks.
func TestReconcileDerivesRowsForNonLocalHost(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "go.tito.io", "tito", "go")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"paulca": "go.tito.io", "bigcorp": "elsewhere.example"},
	})

	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	rows, err := reg.ListPaths()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"bigcorp": "elsewhere.example", "paulca": "go.tito.io"}
	if len(rows) != len(want) {
		t.Fatalf("route_paths = %+v, want %v on ti.to", rows, want)
	}
	for _, p := range rows {
		if p.Host != "ti.to" || want[p.Prefix] != p.Target || p.Account != "tito" || p.App != "classic" {
			t.Fatalf("route_paths row %+v, want host ti.to, %v, account tito, app classic", p, want)
		}
	}
}

// TestReconcileNonLocalHostKeepsLocalTargetChecks: deriving for a host this
// box does not serve does not relax the checks on a target it does serve. A
// local target of another account is refused and a local target that is not
// ready derives nothing, exactly as for a local host.
func TestReconcileNonLocalHostKeepsLocalTargetChecks(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "victim.example", "someone-else", "their-app")
	if err := reg.Upsert(registry.Route{
		Host: "go.tito.io", App: "go", Account: "tito", Kind: "instance", Status: "provisioning",
	}); err != nil {
		t.Fatal(err)
	}
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"evil": "victim.example", "paulca": "go.tito.io", "acme": "elsewhere.example"},
	})

	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 1 || got["acme"] != "elsewhere.example" {
		t.Fatalf("route_paths = %v, want only acme -> elsewhere.example: a local target keeps its account and readiness checks", got)
	}
}

// TestReconcileKeepsLocalServiceTarget: the local target checks are today's,
// kind-blind ones, not registry.PathTarget's. A ready same-account route of
// any kind, a service included, keeps its row (global constraints: two
// eligibility rules, never mixed).
func TestReconcileKeepsLocalServiceTarget(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	if err := reg.Upsert(registry.Route{
		Host: "api.tito.io", App: "api", Account: "tito", Kind: "service", Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"api": "api.tito.io"},
	})

	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := pathsByPrefix(t, reg, "ti.to"); got["api"] != "api.tito.io" {
		t.Fatalf("route_paths = %v, want api -> api.tito.io: a ready local service target keeps working", got)
	}
}

// TestReconcileCapsPathRows: a hand-written claim above the cap is truncated
// deterministically (sorted key order), never silently and never at random.
func TestReconcileCapsPathRows(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "go.tito.io", "tito", "classic")
	big := make(map[string]string, MaxPathsPerClaim+10)
	for i := 0; i < MaxPathsPerClaim+10; i++ {
		big["acct"+strconv.Itoa(i)] = "go.tito.io"
	}
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     big,
	})

	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	got := pathsByPrefix(t, reg, "ti.to")
	if len(got) != MaxPathsPerClaim {
		t.Fatalf("derived %d rows, want the cap of %d", len(got), MaxPathsPerClaim)
	}
	// WHICH prefixes survive, not just how many. The count alone passes with
	// the sort deleted, and the sort is the safety-critical half: every box
	// folds the same claim independently, so a truncation that varied with
	// Go's map iteration order would let the same URL resolve to different
	// backends depending on which edge answered.
	want := make([]string, 0, len(big))
	for p := range big {
		want = append(want, p)
	}
	sort.Strings(want)
	want = want[:MaxPathsPerClaim]
	for _, p := range want {
		if _, ok := got[p]; !ok {
			t.Fatalf("prefix %q was dropped; the surviving set must be the first %d in SORTED order, identically on every box", p, MaxPathsPerClaim)
		}
	}
}

// TestReconcileCapIdenticalForNonLocalHost: every box now derives every
// host's rows, so every box must truncate an over-cap map to the SAME
// subset whether or not it serves the host or the targets. A box serving
// both and a box serving neither derive identical rows.
func TestReconcileCapIdenticalForNonLocalHost(t *testing.T) {
	ctx := context.Background()
	big := make(map[string]string, MaxPathsPerClaim+10)
	for i := 0; i < MaxPathsPerClaim+10; i++ {
		big["acct"+strconv.Itoa(i)] = "go.tito.io"
	}
	derive := func(local bool) []registry.RoutePath {
		s := release.NewDirStore(t.TempDir())
		reg := aliasRegWith(t)
		if local {
			addRoute(t, reg, "ti.to", "tito", "classic")
			addRoute(t, reg, "go.tito.io", "tito", "go")
		}
		putClaim(t, s, Claim{
			Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
			CreatedAt: "2026-09-03T00:00:00Z",
			Paths:     big,
		})
		if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
			t.Fatal(err)
		}
		rows, err := reg.ListPaths()
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	local, remote := derive(true), derive(false)
	if len(remote) != MaxPathsPerClaim {
		t.Fatalf("box serving neither end derived %d rows, want the cap of %d", len(remote), MaxPathsPerClaim)
	}
	if len(local) != len(remote) {
		t.Fatalf("box serving both ends derived %d rows, box serving neither %d: every box must truncate identically", len(local), len(remote))
	}
	for i := range local {
		if local[i] != remote[i] {
			t.Fatalf("row %d differs: serving box %+v, other box %+v; every box must truncate identically", i, local[i], remote[i])
		}
	}
}

// TestReconcileSkipsUnreadyTarget: a target route that exists on this box but
// is not ready yet contributes no row (design spec §4, "a target that is not
// a local READY route contributes no row"). The edge filters unready routes
// out of its map anyway, so traffic already fell through safely — what this
// gate buys is that `carlos routes` and the edge agree about which prefixes
// are actually serving, and that surface is the one built for diagnosing a
// flip.
func TestReconcileSkipsUnreadyTarget(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	if err := reg.Upsert(registry.Route{
		Host: "go.tito.io", App: "classic", Account: "tito", Kind: "instance", Status: "provisioning",
	}); err != nil {
		t.Fatal(err)
	}
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{"paulca": "go.tito.io"},
	})

	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 0 {
		t.Fatalf("route_paths = %v, want no row for a target that is not ready", got)
	}
}

// TestReconcileLogsUnresolvedTargetsOncePerHost: a prefix whose target is a
// local route that is not ready yet serves the host's own route, silently,
// so it must log; and because this pass runs every ~2s against a map that
// may hold 10k entries, it must log ONE line per host per pass. A target
// that is not local is no longer unresolved here (spec §5.1): it derives its
// row and the edge checks it, so it is neither counted nor named, and the
// old "must be homed on the SAME box" advice is gone.
func TestReconcileLogsUnresolvedTargetsOncePerHost(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	for _, h := range []string{"go.tito.io", "beta.tito.io"} {
		if err := reg.Upsert(registry.Route{
			Host: h, App: "go", Account: "tito", Kind: "instance", Status: "provisioning",
		}); err != nil {
			t.Fatal(err)
		}
	}
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths: map[string]string{
			"paulca":  "go.tito.io",
			"bigcorp": "go.tito.io",
			"acme":    "beta.tito.io",
			"remote":  "elsewhere.example",
		},
	})

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	log.SetOutput(old)

	out := buf.String()
	if n := strings.Count(out, "name a local route that is not ready"); n != 1 {
		t.Fatalf("logged the unresolved-target line %d times, want exactly one per host per pass:\n%s", n, out)
	}
	want := "domains: paths on ti.to: 3 prefix(es) name a local route that is not ready (e.g. beta.tito.io, go.tito.io). Those prefixes serve ti.to's own route."
	if !strings.Contains(out, want) {
		t.Fatalf("unresolved-target log, want the line %q:\n%s", want, out)
	}
	for _, gone := range []string{"elsewhere.example", "SAME box", "homed on another box"} {
		if strings.Contains(out, gone) {
			t.Fatalf("unresolved-target log still carries %q:\n%s", gone, out)
		}
	}
	if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 1 || got["remote"] != "elsewhere.example" {
		t.Fatalf("route_paths = %v, want only remote -> elsewhere.example", got)
	}
}

// --- the reserved sidecar suffix, at path routing's own door ----------------
//
// The alias half of this pass has refused reserved-suffix hosts since the
// sidecar-members branch was written. Path-based routing landed on main
// afterwards, minting rows into a THIRD table from the same claims, through a
// branch the alias guard never sees. These two tests are that omission
// closed, and they are deliberately the pair — the two ends differ in what
// stops them, and one of them nothing else stops at all.

// The host end: a claim whose own hostname is under the reserved suffix must
// mint no route_paths row, for the alias guard's reason exactly. A path row
// keyed on a sidecar's name puts that name in the edge's routing map, and
// edge.go's Kind check never sees it — the row it reads is a path row, not a
// Kind=="sidecar" route.
func TestReconcilePathsRefusesAReservedSuffixHost(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "bot.eleven.bdm.sidecar.internal", "bdm", "eleven")
	addRoute(t, reg, "go.example.com", "bdm", "eleven")
	putClaim(t, s, Claim{
		Host: "bot.eleven.bdm.sidecar.internal", Account: "bdm", App: "eleven",
		Route:     "bot.eleven.bdm.sidecar.internal",
		CreatedAt: "2026-09-05T00:00:00Z",
		Paths:     map[string]string{"api": "go.example.com"},
	})
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := pathsByPrefix(t, reg, "bot.eleven.bdm.sidecar.internal"); len(got) != 0 {
		t.Fatalf("route_paths = %v, want none — a reserved-suffix host must mint no path row", got)
	}
}

// The TARGET end, which is the sharper one: a prefix pointing AT a sidecar.
// Nothing else in this block refuses it. The cross-tenant check passes,
// because a sidecar belongs to the claim's own account — that is the normal
// case, not an edge one — and the readiness check passes, because a live
// sidecar row is "ready". So the target field is the one place in this pass
// where an account could route real traffic into its own undialable member,
// and only a check on the name itself closes it.
func TestReconcilePathsRefusesASidecarAsATarget(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "eleven.example.com", "bdm", "eleven")
	// The sidecar's own row, exactly as the reconcile pass mints it: same
	// account, same app, ready. Every other gate in this block waves it past.
	if err := reg.Upsert(registry.Route{
		Host: "bot.eleven.bdm.sidecar.internal", App: "eleven", Account: "bdm",
		Kind: "sidecar", Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	// os.Stderr, not nil: the log package is process-global, and this file's
	// other tests read it. Restoring nil leaves every later test in the
	// package writing into a discarded logger — which is how this landed as
	// a failure in a test that has nothing to do with sidecars.
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	putClaim(t, s, Claim{
		Host: "eleven.example.com", Account: "bdm", App: "eleven",
		Route: "eleven.example.com", CreatedAt: "2026-09-05T00:00:00Z",
		Paths: map[string]string{"bot": "bot.eleven.bdm.sidecar.internal"},
	})
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := pathsByPrefix(t, reg, "eleven.example.com"); len(got) != 0 {
		t.Fatalf("route_paths = %v, want none — nothing routes to a sidecar", got)
	}
	if !strings.Contains(logged.String(), "sidecar") {
		t.Fatalf("the refusal must name its reason, got: %s", logged.String())
	}
}

// TestReconcileRefusesPathsOnAnotherTenantsLocalHost: where this box serves
// the claim's host, the host route's tenancy must match the claim, account
// and app both, or the claim derives no row at all. Deriving on every box
// does not relax this check where the host is local.
func TestReconcileRefusesPathsOnAnotherTenantsLocalHost(t *testing.T) {
	for name, owner := range map[string][2]string{
		"account mismatch": {"someone-else", "classic"},
		"app mismatch":     {"tito", "other-app"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := release.NewDirStore(t.TempDir())
			reg := aliasRegWith(t)
			addRoute(t, reg, "ti.to", owner[0], owner[1])
			addRoute(t, reg, "go.tito.io", "tito", "go")
			putClaim(t, s, Claim{
				Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
				CreatedAt: "2026-09-03T00:00:00Z",
				Paths:     map[string]string{"paulca": "go.tito.io", "acme": "elsewhere.example"},
			})
			if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
				t.Fatal(err)
			}
			rows, err := reg.ListPaths()
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 0 {
				t.Fatalf("route_paths = %+v, want none: ti.to here is %s/%s's route, the claim says tito/classic", rows, owner[0], owner[1])
			}
		})
	}
}

// TestReconcileAggregatesPathRefusalLogs: every box runs the prefix loop for
// every path claim, and a tenant chooses what its map holds, so a refusal
// logged per prefix would let one tenant write 10,000 lines every ~2 s on
// every box. Each refusal reason logs one line per host per pass, with a
// count and a few examples.
func TestReconcileAggregatesPathRefusalLogs(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "victim-0.example", "someone-else", "their-app")
	addRoute(t, reg, "victim-1.example", "someone-else", "their-app")
	paths := map[string]string{}
	for i := 0; i < 50; i++ {
		n := strconv.Itoa(i)
		paths["side"+n] = "bot" + n + ".eleven.tito.sidecar.internal"
		paths["evil"+n] = "victim-" + strconv.Itoa(i%2) + ".example"
		paths["bad/"+n] = "go.tito.io"
	}
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     paths,
	})

	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	log.SetOutput(os.Stderr)

	out := buf.String()
	for _, reason := range []string{
		"domains: paths on ti.to: 50 prefix(es) refused: target is under the reserved sidecar suffix",
		"domains: paths on ti.to: 50 prefix(es) refused: target is another account's route here",
		"domains: paths on ti.to: 50 prefix(es) refused: not a bare path segment",
	} {
		if n := strings.Count(out, reason); n != 1 {
			t.Fatalf("logged %q %d times, want exactly once per host per pass:\n%s", reason, n, out)
		}
	}
	// No per-prefix line ("domains: path ti.to/<prefix> ..."), and no
	// other path line: three in all.
	if n := strings.Count(out, "domains: path"); n != 3 {
		t.Fatalf("the pass logged %d path lines, want 3, one per refusal reason:\n%s", n, out)
	}
	if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 0 {
		t.Fatalf("route_paths = %v, want none", got)
	}
}

// TestReconcileKeepsPathRowsOfAnUnreadClaim: a claim the listing shows but
// whose body this pass could not read keeps its route_paths rows as they
// are, and the pass is incomplete, as regional_domains rows and wildcard
// parents are kept. Every box holds every host's rows, so dropping them on
// one failed read and adding them back on the next would churn up to 10,000
// rows on every box. Once the claim reads again, the rows converge on it.
func TestReconcileKeepsPathRowsOfAnUnreadClaim(t *testing.T) {
	for name, unreadable := range map[string]func(*release.DirStore) release.Store{
		"read error": func(d *release.DirStore) release.Store { return unreadableKeyStore{d, ClaimKey("ti.to")} },
		"not found":  func(d *release.DirStore) release.Store { return notFoundKeyStore{d, ClaimKey("ti.to")} },
	} {
		for leg, cache := range map[string]*ClaimCache{"uncached": nil, "cached": {}} {
			t.Run(name+" "+leg, func(t *testing.T) {
				dir := release.NewDirStore(t.TempDir())
				unread := unreadable(dir)
				putClaim(t, dir, Claim{
					Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
					CreatedAt: "2026-09-03T00:00:00Z",
					Paths:     map[string]string{"paulca": "go.tito.io", "bigcorp": "go.tito.io"},
				})
				reg := aliasRegWith(t)
				if rep := regionalPass(t, dir, reg, "", cache); !rep.Complete {
					t.Fatal("setup pass incomplete")
				}
				want := map[string]string{"paulca": "go.tito.io", "bigcorp": "go.tito.io"}
				if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 2 || got["paulca"] != want["paulca"] || got["bigcorp"] != want["bigcorp"] {
					t.Fatalf("route_paths = %v, want %v", got, want)
				}
				// The republished map drops bigcorp; a pass that read it
				// would delete that row.
				if _, err := SetClaimPaths(context.Background(), dir, "ti.to", "tito", "classic",
					map[string]string{"paulca": "go.tito.io"}); err != nil {
					t.Fatal(err)
				}
				if rep := regionalPass(t, unread, reg, "", cache); rep.Complete {
					t.Fatal("a pass that kept an unread claim's path rows reported complete")
				}
				if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 2 || got["paulca"] != want["paulca"] || got["bigcorp"] != want["bigcorp"] {
					t.Fatalf("route_paths after the unread pass = %v, want %v kept as they were", got, want)
				}
				if rep := regionalPass(t, dir, reg, "", cache); !rep.Complete {
					t.Fatal("the pass that read the claim again reported incomplete")
				}
				if got := pathsByPrefix(t, reg, "ti.to"); len(got) != 1 || got["paulca"] != "go.tito.io" {
					t.Fatalf("route_paths after the claim read again = %v, want only paulca -> go.tito.io", got)
				}
			})
		}
	}
}

// TestReconcileDropsReservedPrefix (#1722): a map stored before the door
// refused .carlos derives no row for it, on any box, so the edge's own
// /.carlos/ pages are never sent to an app; the rest of the map derives.
func TestReconcileDropsReservedPrefix(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	reg := aliasRegWith(t)
	addRoute(t, reg, "ti.to", "tito", "classic")
	addRoute(t, reg, "go.tito.io", "tito", "classic")
	putClaim(t, s, Claim{
		Host: "ti.to", Account: "tito", App: "classic", Route: "ti.to",
		CreatedAt: "2026-09-03T00:00:00Z",
		Paths:     map[string]string{ReservedPathPrefix: "go.tito.io", "paulca": "go.tito.io"},
	})
	if err := ReconcileAliases(ctx, s, reg, aliasNow(), nil, nil); err != nil {
		t.Fatal(err)
	}
	got := pathsByPrefix(t, reg, "ti.to")
	if _, ok := got[ReservedPathPrefix]; ok || got["paulca"] != "go.tito.io" || len(got) != 1 {
		t.Fatalf("route_paths = %v, want only paulca", got)
	}
}
