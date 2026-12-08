//go:build linux && rootrunner

package host

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The egress witnesses (#328, plan 2 Task 13); their fixtures, and what
// network they reach (only their own target namespace), are in
// egress_fixtures_rootrunner_linux_test.go.

// TestRootEgressStartPathsPreClaim: through the real control service and
// the installed templates, each start path (run, gen, seed, sidecar, cmd)
// leaves the host slice holding the registry column's allow, written by
// that path itself (the slice is reset by hand before each), and the
// instance it started reaches the allowed address: a serving role's
// tenant answers ?dial with 204, a oneshot's dial exits 0.
func TestRootEgressStartPathsPreClaim(t *testing.T) {
	b := newEgressPreClaimBox(t)
	ctx := t.Context()
	tier := cgroup.TierDefault.MemoryMax
	target := b.targets["10.0.5.20"]
	if got := b.allow(t); got != "" {
		t.Fatalf("slice holds %q before any start", got)
	}

	// run: POST /start role=run.
	run := instancectl.UnitName(instancectl.RoleRun, b.host)
	c := b.startRun(t)
	b.wantAllowed(t, "run")
	if !egressReach(t, c, target) {
		t.Fatal("run: the tenant cannot reach 10.0.5.20")
	}
	if err := b.client.Stop(ctx, b.host, instancectl.RoleRun); err != nil {
		t.Fatal("stop run:", err)
	}
	b.resetSlice(t)

	// gen: POST /start with a generation.
	gen := instancectl.GenUnitName(b.host, egressGen)
	if _, err := b.client.StartGen(ctx, b.host, egressGen, tier); err != nil {
		t.Fatalf("POST /start gen: %v\n%s", err, egressJournal(gen))
	}
	b.wantAllowed(t, "gen")
	if !egressReach(t, b.tenant(t, gen, "gen.sock"), target) {
		t.Fatal("gen: the tenant cannot reach 10.0.5.20")
	}
	if err := b.client.StopGen(ctx, b.host, egressGen, false); err != nil {
		t.Fatal("stop gen:", err)
	}
	b.resetSlice(t)

	// seed: POST /seed, a oneshot whose exit status is its dial.
	seed := instancectl.UnitName(instancectl.RoleSeed, b.host)
	res, err := b.client.Seed(ctx, b.host, tier)
	if err != nil {
		t.Fatalf("POST /seed: %v\n%s", err, egressJournal(seed))
	}
	b.wantAllowed(t, "seed")
	if res.Result != "success" || res.Status != "0" {
		t.Fatalf("seed: %+v, want success with status 0 (10.0.5.20 reached)\n%s", res, egressJournal(seed))
	}
	b.resetSlice(t)

	// sidecar: POST /start role=sidecar naming the staged build.
	sidecar := instancectl.UnitName(instancectl.RoleSidecar, b.host)
	if _, err := b.client.StartSidecarExe(ctx, b.host, tier, b.staged); err != nil {
		t.Fatalf("POST /start sidecar: %v\n%s", err, egressJournal(sidecar))
	}
	b.wantAllowed(t, "sidecar")
	if !egressReach(t, b.tenant(t, sidecar, "sidecar.sock"), target) {
		t.Fatal("sidecar: the tenant cannot reach 10.0.5.20")
	}
	if err := b.client.Stop(ctx, b.host, instancectl.RoleSidecar); err != nil {
		t.Fatal("stop sidecar:", err)
	}
	b.resetSlice(t)

	// cmd: POST /cmd, then the long-poll until the command is done.
	cmd := instancectl.UnitName(instancectl.RoleCmd, b.host)
	inv, err := b.client.Cmd(ctx, b.host, tier)
	if err != nil {
		t.Fatalf("POST /cmd: %v\n%s", err, egressJournal(cmd))
	}
	b.wantAllowed(t, "cmd")
	var st instancectl.CmdStatus
	for deadline := time.Now().Add(30 * time.Second); ; {
		if st, err = b.client.CmdStatus(ctx, b.host, inv.InvocationID); err != nil {
			t.Fatal("GET /cmd:", err)
		}
		if st.State != instancectl.CmdRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cmd still running: %+v", st)
		}
	}
	if st.State != instancectl.CmdDone || st.Status != "0" {
		t.Fatalf("cmd: %+v, want done with status 0 (10.0.5.20 reached)\n%s", st, egressJournal(cmd))
	}
	if err := b.client.Stop(ctx, b.host, instancectl.RoleCmd); err != nil {
		t.Fatal("stop cmd:", err)
	}
	if got := egressShow(t, run, "IPAddressAllow"); got != "" {
		t.Errorf("the run unit's own IPAddressAllow is %q: root writes the slice's, never the unit's", got)
	}
}

// TestRootEgressRevokeWhileRunning: with the run unit serving, a cleared
// column and POST /egress close the address; a regrant opens it again;
// then a revoke whose write fails answers 502 and reports failing with the
// address still held, and the next sweep closes it (Astra plan R1-11: the
// failing write has something to write). Each subtest names the branch of
// the asserter's revoke it exercises (rulings on runs
// 20261025T164418-7a14fe and 20261025T173953-8a3366):
//
//   - "to empty, no parent allow": carlos-instances.slice holds nothing, so
//     each revoke to empty restarts the run unit (restartRunning) and
//     reports "revoked (restarted)";
//   - "to empty, parent allow": carlos-instances.slice holds an allow (the
//     resolver allow's stand-in, fd00:5::20), so each change is applied by
//     the nudge (a write on the run unit's own list): the run unit keeps
//     its invocation;
//   - "narrowed, no parent allow": 10.0.5.20 and 10.0.5.21 narrowed to
//     10.0.5.21 is applied by the nudge with no parent allow (a non-empty
//     result never restarts unless its nudge fails);
//   - "to empty, parent allow rewritten while running" and "narrowed,
//     parent allow rewritten while running": as the two above, but the
//     parent's allow is written again while the run unit runs, as the
//     probe's allowResolvers does every five minutes. Run
//     20261025T173953-8a3366 found that after such a write a slice change
//     no longer reaches a running unit without the nudge: each revoke and
//     regrant must still land within 2 s, with no restart.
func TestRootEgressRevokeWhileRunning(t *testing.T) {
	t.Run("to empty, no parent allow", func(t *testing.T) { egressRevokeToEmpty(t, false, false) })
	t.Run("to empty, parent allow", func(t *testing.T) { egressRevokeToEmpty(t, true, false) })
	t.Run("narrowed, no parent allow", func(t *testing.T) { egressRevokeNarrowed(t, false) })
	t.Run("to empty, parent allow rewritten while running", func(t *testing.T) { egressRevokeToEmpty(t, true, true) })
	t.Run("narrowed, parent allow rewritten while running", func(t *testing.T) { egressRevokeNarrowed(t, true) })
}

// egressRewriteParent writes carlos-instances.slice's allow again, the
// reset and then the list, exactly as allowResolvers writes the resolver
// allow before every probe run, and checks it reads back the same.
func egressRewriteParent(t *testing.T, prefix string) {
	t.Helper()
	egressMustCtl(t, "set-property", "--runtime", instancectl.InstancesSlice, "IPAddressAllow=", "IPAddressAllow="+prefix)
	if got := egressShow(t, instancectl.InstancesSlice, "IPAddressAllow"); got != prefix {
		t.Fatalf("parent rewrite: %s holds %q, want %q", instancectl.InstancesSlice, got, prefix)
	}
}

// egressParentAllow gives carlos-instances.slice an allow for the test, as
// the probe's resolver allow does in production, and takes it off after.
func egressParentAllow(t *testing.T, prefix string) {
	t.Helper()
	egressParentSliceProperties(t)
	egressMustCtl(t, "set-property", "--runtime", instancectl.InstancesSlice, "IPAddressAllow=", "IPAddressAllow="+prefix)
}

// runInvocation is the run unit's InvocationID.
func (b *egressBox) runInvocation(t *testing.T) string {
	t.Helper()
	return egressShow(t, instancectl.UnitName(instancectl.RoleRun, b.host), "InvocationID")
}

// closed checks a revoke to empty that has just returned, against the one
// deadline taken when it returned (egressRevokeDeadline): the slice holds
// nothing; with restarted, the run unit has a new invocation, serves again
// and is closed to target, all by the deadline (egressRestartBound), and
// the report says "revoked (restarted)"; otherwise it kept its invocation,
// is closed by the deadline (egressLiveBound), and the report has no
// detail.
func (b *egressBox) closed(t *testing.T, step string, c *http.Client, target, before string, restarted bool, deadline time.Time) {
	t.Helper()
	unit := instancectl.UnitName(instancectl.RoleRun, b.host)
	if got := b.allow(t); got != "" {
		t.Fatalf("%s: slice holds %q", step, got)
	}
	after := b.runInvocation(t)
	if restarted {
		if after == before {
			t.Fatalf("%s: the run unit kept invocation %s: no restart with no parent allow", step, before)
		}
		egressServingBy(t, unit, c, deadline)
	} else if after != before {
		t.Fatalf("%s: the run unit was restarted (%s -> %s) though the revoke is live", step, before, after)
	}
	if !egressWithin(t, deadline, c, false, target) {
		egressFirewallDiag(t, unit, b.slice, c, target)
		t.Fatalf("%s: 10.0.5.20 still reachable at the revoke's deadline", step)
	}
	wantDetail := ""
	if restarted {
		wantDetail = "revoked (restarted)"
	}
	if rep := b.report(t); len(rep.Allowed) != 0 || rep.State != "" || rep.Detail != wantDetail {
		t.Fatalf("%s: GET /egress = %+v, want nothing allowed, no state, detail %q", step, rep, wantDetail)
	}
}

// egressRevokeDeadline is the deadline for a revoke whose operation has
// just returned: egressRestartBound when it restarts the slice's units,
// egressLiveBound when it is live.
func egressRevokeDeadline(restarted bool) time.Time {
	if restarted {
		return time.Now().Add(egressRestartBound)
	}
	return time.Now().Add(egressLiveBound)
}

func egressRevokeToEmpty(t *testing.T, parentAllow, rewrite bool) {
	b := newEgressPreClaimBox(t)
	ctx := t.Context()
	target := b.targets["10.0.5.20"]
	restarted := !parentAllow
	c := b.startRun(t)
	if parentAllow {
		egressParentAllow(t, "fd00:5::20/128")
		if !egressWithin(t, time.Now().Add(egressLiveBound), c, true, b.targets["fd00:5::20"]) {
			t.Fatal("the parent's allow (fd00:5::20) is not in force for the run unit")
		}
	}
	if rewrite {
		egressRewriteParent(t, "fd00:5::20/128")
	}
	b.wantAllowed(t, "start")
	if !egressReach(t, c, target) {
		t.Fatal("start: the tenant cannot reach 10.0.5.20")
	}

	// Revoke: the agent clears the column (SetPolicy, ruling C2) and
	// nudges root.
	if err := b.reg.SetPolicy(b.host, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	before := b.runInvocation(t)
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress (revoke):", err)
	}
	b.closed(t, "revoke", c, target, before, restarted, egressRevokeDeadline(restarted))

	// Regrant, so the failing revoke below has an allow to remove.
	if err := b.reg.SetPolicy(b.host, "10.0.5.20", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	before = b.runInvocation(t)
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress (regrant):", err)
	}
	if !egressWithin(t, time.Now().Add(egressLiveBound), c, true, target) {
		t.Fatal("regrant: 10.0.5.20 not reachable 2 s after POST /egress")
	}
	if after := b.runInvocation(t); after != before {
		t.Fatalf("regrant: the run unit was restarted (%s -> %s); a grant is live", before, after)
	}
	b.wantAllowed(t, "regrant")

	// A revoke whose write fails: nothing is written, nothing restarts.
	if err := b.reg.SetPolicy(b.host, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	b.ctl.armed.Store(true)
	err := b.client.Egress(ctx, b.host)
	if err == nil || !strings.Contains(err.Error(), ": 502: ") {
		t.Fatalf("failing revoke: POST /egress = %v, want a 502", err)
	}
	if n := b.ctl.failed.Load(); n != 1 || b.ctl.armed.Load() {
		t.Fatalf("failing revoke: %d failed set-property (armed %v), want exactly 1", n, b.ctl.armed.Load())
	}
	if rep := b.report(t); rep.State != instancectl.EgressFailing || !slices.Equal(rep.Allowed, []string{"10.0.5.20"}) {
		t.Fatalf("failing revoke: GET /egress = %+v, want failing with allowed [10.0.5.20]", rep)
	}
	if got := b.allow(t); got != "10.0.5.20/32" {
		t.Fatalf("failing revoke: slice holds %q, want the allow still there", got)
	}
	if after := b.runInvocation(t); after != before {
		t.Fatalf("failing revoke: the run unit was restarted (%s -> %s)", before, after)
	}
	if !egressReach(t, c, target) {
		t.Fatal("failing revoke: 10.0.5.20 closed though the write failed")
	}

	// The next sweep (the 30 s loop's pass) closes it.
	b.egress.Sweep(ctx)
	b.closed(t, "sweep", c, target, before, restarted, egressRevokeDeadline(restarted))
	if n := b.ctl.failed.Load(); n != 1 {
		t.Fatalf("%d failed set-property, want 1", n)
	}
}

func egressRevokeNarrowed(t *testing.T, rewrite bool) {
	b := newEgressPreClaimBox(t)
	ctx := t.Context()
	c := b.startRun(t)
	b.wantAllowed(t, "start")
	if rewrite {
		egressParentAllow(t, "fd00:5::20/128")
		egressRewriteParent(t, "fd00:5::20/128")
	}
	if err := b.reg.SetPolicy(b.host, "10.0.5.20 10.0.5.21", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress (widen):", err)
	}
	widened := time.Now().Add(egressLiveBound) // one deadline for both addresses
	for _, a := range []string{"10.0.5.20", "10.0.5.21"} {
		if !egressWithin(t, widened, c, true, b.targets[a]) {
			t.Fatalf("widen: %s not reachable 2 s after POST /egress", a)
		}
	}
	if err := b.reg.SetPolicy(b.host, "10.0.5.21", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	before := b.runInvocation(t)
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress (narrow):", err)
	}
	if !egressWithin(t, time.Now().Add(egressLiveBound), c, false, b.targets["10.0.5.20"]) {
		egressFirewallDiag(t, instancectl.UnitName(instancectl.RoleRun, b.host), b.slice, c, b.targets["10.0.5.20"])
		t.Fatal("narrow: 10.0.5.20 still reachable 2 s after POST /egress")
	}
	if !egressReach(t, c, b.targets["10.0.5.21"]) {
		t.Fatal("narrow: 10.0.5.21 closed with 10.0.5.20")
	}
	if after := b.runInvocation(t); after != before {
		t.Fatalf("narrow: the run unit was restarted (%s -> %s); a non-empty revoke is live", before, after)
	}
	if got := b.allow(t); got != "10.0.5.21/32" {
		t.Fatalf("narrow: slice holds %q, want 10.0.5.21/32", got)
	}
	if rep := b.report(t); !slices.Equal(rep.Allowed, []string{"10.0.5.21"}) || rep.State != "" || rep.Detail != "" {
		t.Fatalf("narrow: GET /egress = %+v, want allowed [10.0.5.21], no state, no detail", rep)
	}
}

// TestRootEgressMixedBoxWritesNothing: a flat row makes the box not
// wholly nested; POST /egress then leaves the slice holding nothing (the
// allow written before is reset, the running tenant loses the address)
// and GET /egress says not_nested.
func TestRootEgressMixedBoxWritesNothing(t *testing.T) {
	b := newEgressPreClaimBox(t)
	ctx := t.Context()
	target := b.targets["10.0.5.20"]
	c := b.startRun(t)
	b.wantAllowed(t, "start")
	if !egressReach(t, c, target) {
		t.Fatal("start: the tenant cannot reach 10.0.5.20")
	}

	flat := "flat.example.com"
	if err := b.reg.Upsert(registry.Route{Host: flat, Kind: "instance", Account: "abc", App: "shop-b", Channel: "stable", Hibernate: true, Status: "ready",
		DBPath: provision.DefaultDBPath("/data", flat), Socket: provision.DefaultSocket(flat)}); err != nil {
		t.Fatal(err)
	}
	before := b.runInvocation(t)
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress:", err)
	}
	// No parent allow on this box: the reset to empty restarts the run
	// unit (closeByRestart). One deadline from the POST's return covers the
	// restart, the tenant serving again and the address closed.
	deadline := egressRevokeDeadline(true)
	if got := b.allow(t); got != "" {
		t.Fatalf("mixed box: slice holds %q, want nothing", got)
	}
	if after := b.runInvocation(t); after == before {
		t.Fatalf("mixed box: the run unit kept invocation %s", before)
	}
	egressServingBy(t, instancectl.UnitName(instancectl.RoleRun, b.host), c, deadline)
	if !egressWithin(t, deadline, c, false, target) {
		egressFirewallDiag(t, instancectl.UnitName(instancectl.RoleRun, b.host), b.slice, c, target)
		t.Fatal("mixed box: 10.0.5.20 still reachable at the revoke's deadline")
	}
	rep := b.report(t)
	if rep.State != instancectl.EgressNotNested || len(rep.Allowed) != 0 || !strings.Contains(rep.Detail, flat) || !strings.HasSuffix(rep.Detail, "; revoked (restarted)") {
		t.Fatalf("mixed box: GET /egress = %+v, want not_nested naming %s, revoked (restarted), and nothing allowed", rep, flat)
	}
}

// TestPlan14EgressClaimLaunchRootRunner is ruling 9's witness through the
// real claim launch (plan14InstalledClaimLaunch's egress: mode): an allow
// granted by hand before claims were on, a registry row and a signed
// policy both granting 10.0.5.20, and the claims asserter in the runtime
// resources. The launch closes the slice before the start; the tenant
// cannot reach the address; root reports under_claims.
func TestPlan14EgressClaimLaunchRootRunner(t *testing.T) {
	plan14InstalledClaimLaunch(t, "egress:")
}

// plan14EgressClaimSetup is the egress: mode's setup, before the launch:
// the target fixture, the slice's drop-in cleanup, an allow on the slice
// granted by hand, and a registry (in its own carlos-owned data dir under
// dir) whose row carries 10.0.5.20 with an unexpired expiry. The registry
// is the one the claims asserter is built over (instanceControlClaimResources);
// under claims it only names slices.
func plan14EgressClaimSetup(t *testing.T, host, dir string, uid, gid int) (targets map[string]string, reg *registry.Registry, data string, closeTargets func()) {
	t.Helper()
	targets, closeTargets = egressTargetNetnsClosable(t)
	slice := instancectl.SliceName(host)
	egressSliceProperties(t, slice)
	data = filepath.Join(dir, "egress-data")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(data, uid, gid); err != nil {
		t.Fatal(err)
	}
	reg, err := openServiceRegistry(filepath.Join(data, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(egressNestedRow(data, host)); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetPolicy(host, "10.0.5.20", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	egressMustCtl(t, "set-property", "--runtime", slice, "IPAddressAllow=", "IPAddressAllow=10.0.5.20/32")
	if got := egressShow(t, slice, "IPAddressAllow"); got != "10.0.5.20/32" {
		t.Fatalf("hand grant: slice holds %q", got)
	}
	return targets, reg, data, closeTargets
}

// plan14EgressClaimPolicy puts, in the harness's store, a policy for the
// launched app signed with the harness's release key and granting
// 10.0.5.20: what root would trust if it read the store, which under
// claims it must not (ruling 9).
func plan14EgressClaimPolicy(t *testing.T, store release.Store, priv ed25519.PrivateKey, account, app string) {
	t.Helper()
	if err := apppolicy.PutIfMatch(t.Context(), store, priv, apppolicy.Policy{V: 1, Account: account, App: app, Revision: 1,
		SignedAt: time.Now(), EgressAllow: []string{"10.0.5.20"}}, ""); err != nil {
		t.Fatal(err)
	}
	if keys, err := store.List(t.Context(), apppolicy.Prefix); err != nil || len(keys) != 1 {
		t.Fatalf("the signed policy is not in the store: %v %v", keys, err)
	}
}

// plan14EgressClaimChecks runs after the claim launch served: the slice
// holds nothing, the tenant cannot reach 10.0.5.20, GET /egress (the
// control service's handler over the same asserter) reports under_claims
// with claimsEgressDetail, the agent's status probe publishes it for the
// row that carries the allow (REASON "egress: not yet supported under
// claims"), and root wrote no policy of its own. Then it removes the
// target fixture: the harness goes on to the generation census, which
// refuses the namespace's nsfs mount (generationMounts), on purpose.
func plan14EgressClaimChecks(t *testing.T, host string, tenant *http.Client, targets map[string]string, closeTargets func(), egress *instancectl.EgressAsserter, reg *registry.Registry, optDir string) {
	t.Helper()
	defer func() {
		closeTargets()
		if _, err := os.Lstat(filepath.Join("/run/netns", egressNetns)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the target namespace is still mounted before the generation census: %v", err)
		}
	}()
	slice := instancectl.SliceName(host)
	if got := egressShow(t, slice, "IPAddressAllow"); got != "" {
		t.Fatalf("under claims: slice holds %q after the claim launch, want nothing", got)
	}
	if egressReach(t, tenant, targets["10.0.5.20"]) {
		egressFirewallDiag(t, instancectl.UnitName(instancectl.RoleRun, host), slice, tenant, targets["10.0.5.20"])
		t.Fatal("under claims: the claim-launched tenant reached 10.0.5.20")
	}
	client := egressServe(t, &instancectl.Server{ClaimStop: http.NotFoundHandler(), Egress: egress, Logf: t.Logf}, filepath.Join(t.TempDir(), "control.sock"))
	st, err := client.EgressStatus(t.Context())
	if err != nil {
		t.Fatal("GET /egress:", err)
	}
	if rep := st.Hosts[host]; rep.State != instancectl.EgressUnderClaims || rep.Detail != claimsEgressDetail || len(rep.Allowed) != 0 || len(rep.Refused) != 0 {
		t.Fatalf("under claims: GET /egress[%s] = %+v, want under_claims %q and nothing allowed", host, rep, claimsEgressDetail)
	}
	rows, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	published := egressStatusProbe(client, rows, nil)
	h, ok := published[host]
	if !ok || h.State != instancectl.EgressUnderClaims || h.Detail != claimsEgressDetail {
		t.Fatalf("under claims: the status probe published %+v (%v), want under_claims %q", h, ok, claimsEgressDetail)
	}
	// instances_cli.go's egressReason renders REASON as the label and the detail.
	if reason := "egress: " + h.Detail; reason != "egress: host claims are on, so this box did not apply the allow" {
		t.Fatalf("REASON would read %q", reason)
	}
	policyDir := filepath.Join(systemGuardDir(optDir), "app-policy")
	if _, err := os.Lstat(policyDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("root wrote %s under claims: %v", policyDir, err)
	}
}

// TestRootEgressInstanceControlUnderClaims is RunInstanceControl's claims
// branch end to end (carried from Task 6): the seed-construction harness
// runs the real RunInstanceControl with host claims on (its owners and
// census are that harness's fixtures; NewProductionRootClaimStop,
// WithProductionClaimLaunch and runClaimControl are production), and the
// edge peer reaches it through the production peer check. Before it
// constructs, a running tenant's host slice holds an allow granted
// pre-claim and the registry row carries one. The service's first sweep
// resets it; a hand regrant is closed again by POST /egress; GET /egress
// reports under_claims. No ancestor slice holds an allow here, so each
// revoke to empty also restarts the tenant (closeByRestart, the ruling on
// run 20261025T164418-7a14fe) and the report says "revoked (restarted)".
func TestRootEgressInstanceControlUnderClaims(t *testing.T) {
	runServingParkPeerNamespace(t, false, false, "seed-construction-egress")
}

// egressUnderClaimsWitness is the seed-construction-egress namespace's
// part: prepare runs once /data exists and before the control service
// constructs; check runs once the edge peer is connected.
type egressUnderClaimsWitness struct {
	host, slice string
	targets     map[string]string
	tenant      *http.Client
	invocation  string // the tenant's, before the control service starts
}

func (w *egressUnderClaimsWitness) prepare(t *testing.T) {
	t.Helper()
	egressRootPrereqs(t)
	w.host = egressTestHost
	w.slice = instancectl.SliceName(w.host)
	w.targets = egressTargetNetns(t)
	reg, err := openServiceRegistry("/data/registry.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(egressNestedRow("/data", w.host)); err != nil {
		reg.Close()
		t.Fatal(err)
	}
	if err := reg.SetPolicy(w.host, "10.0.5.20", "", "", egressExpiry()); err != nil {
		reg.Close()
		t.Fatal(err)
	}
	if err := reg.Close(); err != nil {
		t.Fatal(err)
	}
	egressSliceProperties(t, w.slice)
	scratch, err := os.MkdirTemp("/run", "egr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	// A tenant under the template's deny, closed to 10.0.5.20 while
	// nothing grants it (the baseline: the deny is in force), then the
	// allow a pre-claim root wrote, live.
	w.tenant = egressUnitTenant(t, egressClaimsUnit, w.slice, egressTemplateDeny(t), filepath.Join(scratch, "tenant.sock"))
	target := w.targets["10.0.5.20"]
	if egressReach(t, w.tenant, target) {
		egressFirewallDiag(t, egressClaimsUnit+".service", w.slice, w.tenant, target)
		t.Fatal("baseline: the tenant reaches 10.0.5.20 with no allow: the template's deny is not in force")
	}
	egressMustCtl(t, "set-property", "--runtime", w.slice, "IPAddressAllow=", "IPAddressAllow=10.0.5.20/32")
	if !egressWithin(t, time.Now().Add(egressLiveBound), w.tenant, true, target) {
		egressFirewallDiag(t, egressClaimsUnit+".service", w.slice, w.tenant, target)
		t.Fatal("pre-claim: the tenant cannot reach 10.0.5.20 under the hand grant")
	}
	w.invocation = egressShow(t, egressClaimsUnit+".service", "InvocationID")
}

// egressClaimsUnit is the claims witness's tenant unit.
const egressClaimsUnit = "carlos-egress-claims"

func (w *egressUnderClaimsWitness) check(t *testing.T, egress func(host string) servingPeerReply) {
	t.Helper()
	target := w.targets["10.0.5.20"]
	unit := egressClaimsUnit + ".service"
	// closedBy checks, against one deadline, that the tenant's unit left
	// invocation before (no allow on carlos-instances.slice here, so a
	// revoke to empty restarts the slice's running units: closeByRestart),
	// serves again, and is closed to target.
	closedBy := func(step, before string, deadline time.Time) {
		t.Helper()
		for egressShow(t, unit, "InvocationID") == before {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %s kept invocation %s: the revoke to empty did not restart it", step, unit, before)
			}
			time.Sleep(100 * time.Millisecond)
		}
		egressServingBy(t, unit, w.tenant, deadline)
		if !egressWithin(t, deadline, w.tenant, false, target) {
			egressFirewallDiag(t, unit, w.slice, w.tenant, target)
			t.Fatalf("%s: 10.0.5.20 reachable at the revoke's deadline", step)
		}
	}

	// The control service's first sweep (RunWithClaim's Loop) resets the
	// allow granted before claims were switched on, and restarts the tenant.
	// The sweep runs in the control service, so its return cannot be seen
	// here: the deadline is taken when the slice is first seen empty (the
	// reset is written before the restart), with egressRestartBound.
	for deadline := time.Now().Add(10 * time.Second); egressShow(t, w.slice, "IPAddressAllow") != ""; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("under claims: slice still holds %q 10 s after the control service started", egressShow(t, w.slice, "IPAddressAllow"))
		}
	}
	closedBy("sweep", w.invocation, time.Now().Add(egressRestartBound))

	// A hand regrant, closed by POST /egress through the production peer
	// check; GET /egress reports under_claims and the restart.
	egressMustCtl(t, "set-property", "--runtime", w.slice, "IPAddressAllow=", "IPAddressAllow=10.0.5.20/32")
	if !egressWithin(t, time.Now().Add(egressLiveBound), w.tenant, true, target) {
		t.Fatal("hand regrant: 10.0.5.20 not reachable")
	}
	before := egressShow(t, unit, "InvocationID")
	reply := egress(w.host)
	deadline := time.Now().Add(egressRestartBound) // from the POST's return
	wantDetail := claimsEgressDetail + "; revoked (restarted)"
	if rep := reply.Egress.Hosts[w.host]; rep.State != instancectl.EgressUnderClaims || rep.Detail != wantDetail || len(rep.Allowed) != 0 {
		t.Fatalf("under claims: GET /egress[%s] = %+v, want under_claims %q and nothing allowed", w.host, rep, wantDetail)
	}
	if got := egressShow(t, w.slice, "IPAddressAllow"); got != "" {
		t.Fatalf("under claims: slice holds %q after POST /egress", got)
	}
	closedBy("POST /egress", before, deadline)
}

// TestRootEgressIsolation is the isolation witness (#328, plan 2 Task 14;
// spec: "Another app's instance on the same box cannot reach the allowed
// address; the probe cannot either"). On one pre-claim box, through the
// real control service and the installed templates, two nested rows:
// shop-a.example.com (app shop) granted 10.0.5.20 an hour ahead, and
// shop-b.example.com (app shop-b) with no policy, both started through
// POST /start. With A's allow in force and A reaching 10.0.5.20 in the
// same run, before and after:
//
//   - B's tenant cannot reach it, and B's slice holds nothing;
//   - the real probe unit, run by Server.RunProbe before the grant and
//     again with A granted and both running, gives the same report
//     (Ready and every line's verdict), and its own deny lines hold;
//   - a unit in carlos-instances.slice carrying the probe template's
//     IPAddressDeny= verbatim (the probe's place in the tree and its
//     deny, checked against the loaded probe unit) cannot reach it;
//   - carlos-instances.slice holds the resolver allow RunProbe writes, and
//     nothing else.
//
// Then each refusal is shown to be the fence and not a broken dialer: B
// granted through the production path (column, POST /egress) reaches the
// address within 2 s, and so does the stand-in given the address on its
// own unit by hand. B ran through the probe's parent write, so its grant
// lands only through the asserter's nudge (run 20261025T173953-8a3366).
//
// The target fixture uses its own names (namespace and veth carlos-egr2,
// carlos-egr2n), apart from Task 1's carlos-egr0 and Task 13's
// carlos-egr1.
func TestRootEgressIsolation(t *testing.T) {
	other := egressOtherHost{host: "shop-b.example.com", app: "shop-b"}
	// A third app, started only by egressGrantNotLiveDiag.
	third := egressOtherHost{host: "shop-c.example.com", app: "shop-c"}
	b := newEgressPreClaimBoxWith(t, egressBoxOptions{
		netns:  egressNetnsNames{ns: "carlos-egr2", hostLink: "carlos-egr2", nsLink: "carlos-egr2n"},
		others: []egressOtherHost{other, third},
		probe:  true,
	})
	ctx := t.Context()
	target := b.targets["10.0.5.20"]
	parent := instancectl.InstancesSlice
	otherSlice := instancectl.SliceName(other.host)
	otherUnit := instancectl.UnitName(instancectl.RoleRun, other.host)
	wantParent := egressResolverAllow(t)
	t.Logf("resolver allow expected on %s: %q", parent, wantParent)
	if got := b.allow(t); got != "" {
		t.Fatalf("app A's slice holds %q before any start", got)
	}

	// The probe, before anything is granted.
	before := egressRunProbe(t, b.srv, "before the grant")
	egressWantPrefixes(t, "before the grant: "+parent, egressShow(t, parent, "IPAddressAllow"), wantParent)

	// App A, granted, through POST /start: the slice holds the allow and
	// the tenant reaches the address (startRun also checks the template's
	// deny is in force: 10.0.5.21, which nothing grants, is closed).
	a := b.startRun(t)
	b.wantAllowed(t, "app A")
	if !egressReach(t, a, target) {
		egressFirewallDiag(t, instancectl.UnitName(instancectl.RoleRun, b.host), b.slice, a, target)
		t.Fatal("app A cannot reach 10.0.5.20 under its own grant: the fixture proves nothing")
	}

	// App B, no policy, through the same POST /start.
	if _, err := b.client.Start(ctx, other.host, instancectl.RoleRun, cgroup.TierDefault.MemoryMax); err != nil {
		t.Fatalf("POST /start run (app B): %v\n%s", err, egressJournal(otherUnit))
	}
	bc := egressTenantClient(filepath.Join(provision.InstanceRunDir(other.host), "run.sock"))
	egressServing(t, otherUnit, bc)
	if got := egressShow(t, otherSlice, "IPAddressAllow"); got != "" {
		t.Fatalf("app B's slice holds %q with no policy", got)
	}
	if rep := egressHostReport(t, b, other.host); len(rep.Allowed) != 0 || rep.State != "" {
		t.Fatalf("app B: GET /egress = %+v, want nothing allowed and no state", rep)
	}
	if egressReach(t, bc, target) {
		egressFirewallDiag(t, otherUnit, otherSlice, bc, target)
		t.Fatal("app B reaches 10.0.5.20, which only app A is granted")
	}

	// The probe again, with A granted and both instances running: the same
	// report, and A's grant has not reached the probe's unit or slice.
	after := egressRunProbe(t, b.srv, "with app A granted")
	egressSameProbe(t, before, after)
	if got := egressShow(t, egressProbeUnit, "Slice"); got != parent {
		t.Fatalf("the probe runs in %q, want %q", got, parent)
	}
	if got := egressShow(t, egressProbeUnit, "IPAddressAllow"); got != "" {
		t.Fatalf("the probe unit holds an allow: %q", got)
	}
	egressWantPrefixes(t, "with app A granted: "+parent, egressShow(t, parent, "IPAddressAllow"), wantParent)

	// The probe's stand-in: its slice and its deny, a dialer.
	scratch, err := os.MkdirTemp("/run", "egr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	const standin = "carlos-egress-probe-standin"
	standinUnit := standin + ".service"
	probeDeny := egressUnitDeny(t, egressProbeUnit)
	sc := egressUnitTenant(t, standin, parent, probeDeny, filepath.Join(scratch, "tenant.sock"))
	// The stand-in's unit file carries the probe template's line verbatim.
	if raw, err := os.ReadFile(filepath.Join("/run/systemd/system", standinUnit)); err != nil || !strings.Contains(string(raw), "\nIPAddressDeny="+probeDeny+"\n") {
		t.Fatalf("the stand-in's unit file does not carry the probe template's IPAddressDeny= line verbatim: %v\n%s", err, raw)
	}
	// And systemd denies the same addresses for both. Its read-back lists
	// a set in no fixed order, and may or may not have dropped prefixes
	// another entry covers (run 20261025T172932-9b27b2: the stand-in's
	// lost 169.254.169.254/32 and fd00:ec2::254/128, the probe's kept
	// them), so each side is compared reduced to the prefixes no other
	// entry covers.
	got, want := egressShow(t, standinUnit, "IPAddressDeny"), egressShow(t, egressProbeUnit, "IPAddressDeny")
	if g, w := egressCoveringPrefixes(t, got), egressCoveringPrefixes(t, want); len(w) == 0 || !slices.Equal(g, w) {
		t.Fatalf("the stand-in's deny %q is not the loaded probe unit's %q (reduced: %q, %q)", got, want, g, w)
	}
	if got := egressShow(t, standinUnit, "IPAddressAllow"); got != "" {
		t.Fatalf("the stand-in holds an allow: %q", got)
	}
	if egressReach(t, sc, target) {
		egressFirewallDiag(t, standinUnit, parent, sc, target)
		t.Fatal("a unit in the probe's place, under the probe's deny, reaches 10.0.5.20")
	}

	// A still reaches it: the target answered throughout.
	if !egressReach(t, a, target) {
		t.Fatal("app A lost 10.0.5.20 during the run: the refusals above prove nothing")
	}
	b.wantAllowed(t, "app A, at the end")

	// Each refusal was the fence. B, granted through the production path,
	// reaches the address within 2 s of POST /egress returning.
	if err := b.reg.SetPolicy(other.host, "10.0.5.20", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	if err := b.client.Egress(ctx, other.host); err != nil {
		t.Fatal("POST /egress (app B):", err)
	}
	if !egressWithin(t, time.Now().Add(egressLiveBound), bc, true, target) {
		egressGrantNotLiveDiag(t, b, other, third, a, bc, target)
		t.Fatal("app B, granted, cannot reach 10.0.5.20: its refusal above may not have been the fence")
	}
	if got := egressShow(t, otherSlice, "IPAddressAllow"); got != "10.0.5.20/32" {
		t.Fatalf("app B granted: slice holds %q", got)
	}
	// The stand-in, given the address on its own unit by hand.
	dropIns := filepath.Join("/run/systemd/system.control", standinUnit+".d")
	for _, root := range []string{"/run/systemd/system.control", "/etc/systemd/system.control"} {
		if _, err := os.Lstat(filepath.Join(root, standinUnit+".d")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("the stand-in already has set-property drop-ins", root, err)
		}
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dropIns); err != nil {
			t.Error(err)
		}
		if out, err := egressCtl("daemon-reload"); err != nil {
			t.Errorf("daemon-reload: %v: %s", err, out)
		}
	})
	egressMustCtl(t, "set-property", "--runtime", standinUnit, "IPAddressAllow=10.0.5.20/32")
	if !egressWithin(t, time.Now().Add(egressLiveBound), sc, true, target) {
		egressFirewallDiag(t, standinUnit, parent, sc, target)
		t.Fatal("the stand-in, given the address, cannot reach 10.0.5.20: its refusal above may not have been the fence")
	}
	egressWantPrefixes(t, "at the end: "+parent, egressShow(t, parent, "IPAddressAllow"), wantParent)
}

// egressHostReport is GET /egress's report for host.
func egressHostReport(t *testing.T, b *egressBox, host string) instancectl.EgressReport {
	t.Helper()
	st, err := b.client.EgressStatus(t.Context())
	if err != nil {
		t.Fatal("GET /egress:", err)
	}
	return st.Hosts[host]
}

// egressResolverAllow is the allow RunProbe should leave on
// carlos-instances.slice, worked out here from what an instance sees
// (resolved's upstream list when there is one, else /etc/resolv.conf):
// each nameserver ResolverAllowed admits and that is not one of the box's
// own addresses, as a single-address prefix, sorted.
func egressResolverAllow(t *testing.T) []string {
	t.Helper()
	file := "/etc/resolv.conf"
	if _, err := os.Stat(instancectl.ResolvedConf); err == nil {
		file = instancectl.ResolvedConf
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	local, err := instancectl.LocalAddresses()
	if err != nil {
		t.Fatal("LocalAddresses:", err)
	}
	seen := map[string]bool{}
	var allow []string
	for _, a := range instancectl.ParseResolvers(raw) {
		if ok, _ := instancectl.ResolverAllowed(a); !ok {
			continue
		}
		if slices.ContainsFunc(local, func(p netip.Prefix) bool { return p.Contains(a) }) {
			continue
		}
		if p := netip.PrefixFrom(a, a.BitLen()).String(); !seen[p] {
			seen[p] = true
			allow = append(allow, p)
		}
	}
	slices.Sort(allow)
	return allow
}

// egressWantPrefixes fails unless systemd's IPAddressAllow value lists
// exactly want, in any order.
func egressWantPrefixes(t *testing.T, step, got string, want []string) {
	t.Helper()
	fields := strings.Fields(got)
	slices.Sort(fields)
	if !slices.Equal(fields, want) {
		t.Fatalf("%s: IPAddressAllow = %q, want exactly %q", step, got, want)
	}
}

// egressRunProbe runs the probe through Server.RunProbe and returns the
// report it stored. probe.out is removed first, so the report is this
// run's own. A report that is a refusal before the probe ran (fixtures,
// exe layout, resolver allow, unit start, output) fails the test, and so
// does one whose own deny lines are not ok: either would make "unchanged"
// mean nothing.
func egressRunProbe(t *testing.T, srv *instancectl.Server, step string) instancectl.ProbeReport {
	t.Helper()
	if err := os.Remove(egressProbeOut); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	srv.RunProbe(t.Context())
	rep, _ := srv.Ready()
	verdicts := map[string]string{}
	for _, l := range rep.Lines {
		t.Logf("probe %s: %s %s %s", step, l.Check, l.Verdict, l.Detail)
		verdicts[l.Check] = l.Verdict
	}
	t.Logf("probe %s: ready %v", step, rep.Ready)
	for _, check := range []string{"fixture", "probe-exe", "resolver-allow", "probe-unit", "probe-output", "probe"} {
		if _, ok := verdicts[check]; ok {
			t.Fatalf("probe %s: the probe did not run (%s line)\n%s", step, check, egressJournal(egressProbeUnit))
		}
	}
	for _, check := range []string{"imds-v4", "imds-tcp", "loopback-v4", "private-v4"} {
		if verdicts[check] != "ok" {
			t.Fatalf("probe %s: %s is %q, want ok: the probe's own deny is not in force", step, check, verdicts[check])
		}
	}
	return rep
}

// egressSameProbe fails unless two probe reports agree on Ready and on
// every line's verdict.
func egressSameProbe(t *testing.T, before, after instancectl.ProbeReport) {
	t.Helper()
	verdicts := func(r instancectl.ProbeReport) map[string]string {
		m := map[string]string{}
		for _, l := range r.Lines {
			m[l.Check] = l.Verdict
		}
		return m
	}
	if before.Ready != after.Ready {
		t.Fatalf("the probe's Ready went from %v to %v with app A granted", before.Ready, after.Ready)
	}
	if b, a := verdicts(before), verdicts(after); !maps.Equal(b, a) {
		t.Fatalf("the probe's verdicts changed with app A granted:\nbefore %v\nafter  %v", b, a)
	}
}

// egressCoveringPrefixes parses a systemd IPAddressAllow=/IPAddressDeny=
// read-back and returns its prefixes, masked, with every prefix another
// entry of the same family covers removed, sorted: the addresses the list
// matches, in one canonical form.
func egressCoveringPrefixes(t *testing.T, list string) []string {
	t.Helper()
	var ps []netip.Prefix
	for _, f := range strings.Fields(list) {
		p, err := netip.ParsePrefix(f)
		if err != nil {
			t.Fatalf("read-back %q: %v", list, err)
		}
		ps = append(ps, p.Masked())
	}
	var out []string
	for i, p := range ps {
		covered := slices.ContainsFunc(ps, func(q netip.Prefix) bool {
			return q != p && q.Addr().Is4() == p.Addr().Is4() && q.Bits() < p.Bits() && q.Contains(p.Addr())
		})
		if !covered && !slices.Contains(ps[:i], p) {
			out = append(out, p.String())
		}
	}
	slices.Sort(out)
	return out
}

// egressGrantNotLiveDiag runs when app B's grant, written by the
// production asserter while B runs, did not reach B (run
// 20261025T173335-926c1c: the slice read back 10.0.5.20/32, B reached it
// only after a restart; run 20261025T173953-8a3366 ran it and led to the
// asserter's nudge, so with the nudge it should no longer run). It
// changes no assertion: each step logs one
// "discriminator:" verdict, so one run tells which condition keeps a
// slice write from a running unit, and whether the live revoke branch
// (a parent allow, no restart) is affected too. In order:
//
//  1. B's GET /egress report;
//  2. app C, started now (after both probe runs, so no parent write
//     while it ran; its slice empty at start under the parent's resolver
//     allow), then granted through POST /egress: is that grant live?
//  3. app A, which ran through the probe's second parent write, revoked
//     through POST /egress (parent allow present: the live branch, no
//     restart): does it close within 2 s?
//  4. the probe's parent write again (Server.RunProbe): does that open B?
//  5. a write on B's own unit (set-property IPAddressAllow=, its own list
//     stays empty): does that open B?
//  6. egressFirewallDiag: B's properties, then a restart and a probe.
func egressGrantNotLiveDiag(t *testing.T, b *egressBox, other, third egressOtherHost, a, bc *http.Client, target string) {
	t.Helper()
	ctx := t.Context()
	otherUnit := instancectl.UnitName(instancectl.RoleRun, other.host)
	otherSlice := instancectl.SliceName(other.host)
	verdict := func(question string, live bool) { t.Logf("discriminator: %s: %v", question, live) }

	t.Logf("discriminator: B's GET /egress after its grant: %+v", egressHostReport(t, b, other.host))

	thirdUnit := instancectl.UnitName(instancectl.RoleRun, third.host)
	if _, err := b.client.Start(ctx, third.host, instancectl.RoleRun, cgroup.TierDefault.MemoryMax); err != nil {
		t.Logf("discriminator: POST /start (app C): %v\n%s", err, egressJournal(thirdUnit))
	} else {
		cc := egressTenantClient(filepath.Join(provision.InstanceRunDir(third.host), "run.sock"))
		egressServing(t, thirdUnit, cc)
		t.Logf("discriminator: app C before its grant reaches 10.0.5.20: %v", egressReach(t, cc, target))
		if err := b.reg.SetPolicy(third.host, "10.0.5.20", "", "", egressExpiry()); err != nil {
			t.Fatal(err)
		}
		if err := b.client.Egress(ctx, third.host); err != nil {
			t.Logf("discriminator: POST /egress (app C): %v", err)
		}
		verdict("app C, started after the probe's parent writes, granted while running, reaches 10.0.5.20 within 2 s",
			egressWithin(t, time.Now().Add(egressLiveBound), cc, true, target))
		t.Logf("discriminator: app C's slice: %q, report %+v", egressShow(t, instancectl.SliceName(third.host), "IPAddressAllow"), egressHostReport(t, b, third.host))
	}

	before := b.runInvocation(t)
	if err := b.reg.SetPolicy(b.host, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Logf("discriminator: POST /egress (app A revoke): %v", err)
	}
	verdict("app A, running through the probe's parent write, revoked with a parent allow (live branch), closed within 2 s",
		egressWithin(t, time.Now().Add(egressLiveBound), a, false, target))
	t.Logf("discriminator: app A's invocation %s -> %s, slice %q, report %+v", before, b.runInvocation(t), b.allow(t), b.report(t))

	b.srv.RunProbe(ctx)
	verdict("app B opened by a further parent write (RunProbe) within 2 s", egressWithin(t, time.Now().Add(egressLiveBound), bc, true, target))

	dropIns := filepath.Join("/run/systemd/system.control", otherUnit+".d")
	if _, err := os.Lstat(dropIns); errors.Is(err, fs.ErrNotExist) {
		t.Cleanup(func() {
			if err := os.RemoveAll(dropIns); err != nil {
				t.Error(err)
			}
			if out, err := egressCtl("daemon-reload"); err != nil {
				t.Errorf("daemon-reload: %v: %s", err, out)
			}
		})
		if out, err := egressCtl("set-property", "--runtime", otherUnit, "IPAddressAllow="); err != nil {
			t.Logf("discriminator: set-property %s: %v: %s", otherUnit, err, out)
		}
		verdict("app B opened by a write on its own unit within 2 s", egressWithin(t, time.Now().Add(egressLiveBound), bc, true, target))
	} else {
		t.Logf("discriminator: %s already has drop-ins (%v); step 5 skipped", otherUnit, err)
	}

	egressFirewallDiag(t, otherUnit, otherSlice, bc, target)
}

// plan14EgressNudgeBeforeClaims leaves on the claim launch's run unit the
// drop-in a pre-claim root's egress nudge leaves (Task 14 review finding
// 1): nudgeRunning's own write, `systemctl set-property --runtime <unit>
// IPAddressAllow=`, so the file is systemd's, as on a box that ran
// pre-claim egress and then switched claims on without a reboot. It checks
// the drop-in sits at claimNudgeDropinPath and that the claim checks'
// shared helper, through the production reader, accepts it and nothing
// else; the harness's production claim launch (claimEffectiveUnit) must
// then succeed with it in place. The drop-in is removed on cleanup.
func plan14EgressNudgeBeforeClaims(t *testing.T, unit string, ctl func(context.Context, ...string) (string, error)) {
	t.Helper()
	dir := filepath.Dir(claimNudgeDropinPath(unit))
	for _, root := range []string{"/run/systemd/system.control", "/etc/systemd/system.control"} {
		if _, err := os.Lstat(filepath.Join(root, unit+".d")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("unit already has set-property drop-ins", root, unit, err)
		}
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
		if out, err := ctl(context.Background(), "daemon-reload"); err != nil {
			t.Errorf("daemon-reload: %v: %s", err, out)
		}
	})
	// The harness wrote the template just before: load it.
	if out, err := ctl(t.Context(), "daemon-reload"); err != nil {
		t.Fatalf("daemon-reload: %v: %s", err, out)
	}
	if out, err := ctl(t.Context(), "set-property", "--runtime", unit, "IPAddressAllow="); err != nil {
		t.Fatalf("the nudge's write on %s: %v: %s", unit, err, out)
	}
	dropins, err := ctl(t.Context(), "show", "-p", "DropInPaths", "--value", unit)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := systemdShowList(dropins)
	if err != nil || !slices.Contains(paths, claimNudgeDropinPath(unit)) {
		t.Fatalf("the nudge's drop-in is not at %s: DropInPaths %q", claimNudgeDropinPath(unit), dropins)
	}
	body, _ := os.ReadFile(claimNudgeDropinPath(unit))
	t.Logf("the nudge's drop-in, as systemd wrote it:\n%s", body)
	rest, err := claimDropinsBesidesNudge(unit, dropins)
	if err != nil || len(rest) != 0 {
		t.Fatalf("the claim checks refuse the nudge's drop-in: rest %q, %v\n%s", rest, err, body)
	}
}

// TestRootEgressNoPolicyByteIdentical is the live byte-identical proof
// (plan 2 Task 15, spec §7: with no policy object, every unit and slice
// property is byte-identical to main). On real systemd, through the real
// control service and the installed templates, each start path (run, gen,
// seed, sidecar, cmd) is started on a box whose registry row carries no
// egress_allow, twice: once with Server.Egress nil, main's control
// service, and once with the production pre-claim asserter wired. After
// each start, what systemd shows must be the same both times: each of the
// host's units' and its slice's IPAddressAllow, IPAddressDeny and
// DropInPaths, carlos-instances.slice's, and every runtime drop-in under
// /run/systemd/system.control for those units and slices, by name and
// bytes; and the oneshots' results. With egress wired, no
// 50-IPAddressAllow.conf ever exists in the slice's runtime directory, and
// GET /egress reports the host with nothing to say.
func TestRootEgressNoPolicyByteIdentical(t *testing.T) {
	var runs [2]map[string]map[string]string
	for i, wired := range []bool{false, true} {
		name := "egress nil"
		if wired {
			name = "egress wired, no policy"
		}
		t.Run(name, func(t *testing.T) { runs[i] = egressNoPolicyStarts(t, wired) })
	}
	if t.Failed() {
		return
	}
	for _, step := range []string{"run", "gen", "seed", "sidecar", "cmd"} {
		main, wired := runs[0][step], runs[1][step]
		for _, k := range slices.Sorted(maps.Keys(main)) {
			if w, ok := wired[k]; !ok || w != main[k] {
				t.Errorf("%s: %s: egress nil %q, egress wired %q (present %v)", step, k, main[k], w, ok)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(wired)) {
			if _, ok := main[k]; !ok {
				t.Errorf("%s: %s: only with egress wired: %q", step, k, wired[k])
			}
		}
	}
}

// egressNoPolicyStarts starts each start path on a fresh pre-claim box
// with no policy, egress wired or not, and returns what systemd shows
// after each (egressObserve), keyed by the path.
func egressNoPolicyStarts(t *testing.T, wired bool) map[string]map[string]string {
	t.Helper()
	b := newEgressPreClaimBoxWith(t, egressBoxOptions{noPolicy: true, egressOff: !wired})
	ctx := t.Context()
	tier := cgroup.TierDefault.MemoryMax
	obs := map[string]map[string]string{}
	noAllowDropin := func(step string) {
		t.Helper()
		if !wired {
			return
		}
		path := filepath.Join("/run/systemd/system.control", b.slice+".d", "50-IPAddressAllow.conf")
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s: %s exists (%v): egress wrote the slice's allow with no policy", step, path, err)
		}
		if rep := b.report(t); !reflect.DeepEqual(rep, instancectl.EgressReport{}) {
			t.Fatalf("%s: GET /egress = %+v, want nothing to say", step, rep)
		}
	}

	// run
	b.startRun(t)
	obs["run"] = egressObserve(t, b)
	noAllowDropin("run")
	if err := b.client.Stop(ctx, b.host, instancectl.RoleRun); err != nil {
		t.Fatal("stop run:", err)
	}

	// gen
	gen := instancectl.GenUnitName(b.host, egressGen)
	if _, err := b.client.StartGen(ctx, b.host, egressGen, tier); err != nil {
		t.Fatalf("POST /start gen: %v\n%s", err, egressJournal(gen))
	}
	b.tenant(t, gen, "gen.sock")
	obs["gen"] = egressObserve(t, b)
	noAllowDropin("gen")
	if err := b.client.StopGen(ctx, b.host, egressGen, false); err != nil {
		t.Fatal("stop gen:", err)
	}

	// seed: its dial of 10.0.5.20 is closed both times (no allow).
	seed := instancectl.UnitName(instancectl.RoleSeed, b.host)
	res, err := b.client.Seed(ctx, b.host, tier)
	if err != nil {
		t.Fatalf("POST /seed: %v\n%s", err, egressJournal(seed))
	}
	obs["seed"] = egressObserve(t, b)
	obs["seed"]["result"] = res.Result + " " + res.Status + " " + res.Code
	noAllowDropin("seed")

	// sidecar
	sidecar := instancectl.UnitName(instancectl.RoleSidecar, b.host)
	if _, err := b.client.StartSidecarExe(ctx, b.host, tier, b.staged); err != nil {
		t.Fatalf("POST /start sidecar: %v\n%s", err, egressJournal(sidecar))
	}
	b.tenant(t, sidecar, "sidecar.sock")
	obs["sidecar"] = egressObserve(t, b)
	noAllowDropin("sidecar")
	if err := b.client.Stop(ctx, b.host, instancectl.RoleSidecar); err != nil {
		t.Fatal("stop sidecar:", err)
	}

	// cmd: run to its end; its dial is closed both times.
	cmd := instancectl.UnitName(instancectl.RoleCmd, b.host)
	inv, err := b.client.Cmd(ctx, b.host, tier)
	if err != nil {
		t.Fatalf("POST /cmd: %v\n%s", err, egressJournal(cmd))
	}
	var st instancectl.CmdStatus
	for deadline := time.Now().Add(30 * time.Second); ; {
		if st, err = b.client.CmdStatus(ctx, b.host, inv.InvocationID); err != nil {
			t.Fatal("GET /cmd:", err)
		}
		if st.State != instancectl.CmdRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("cmd still running: %+v", st)
		}
	}
	obs["cmd"] = egressObserve(t, b)
	obs["cmd"]["result"] = st.State + " " + st.Result + " " + st.Status + " " + st.Code
	noAllowDropin("cmd")
	if err := b.client.Stop(ctx, b.host, instancectl.RoleCmd); err != nil {
		t.Fatal("stop cmd:", err)
	}
	return obs
}

// egressObserve is what systemd shows for the box's host: for each of its
// units, its slice and carlos-instances.slice, IPAddressAllow and
// IPAddressDeny as sets of prefixes (systemd prints a set in no fixed
// order: run 20261025T184830-a90f6c), DropInPaths as the set of paths
// systemdShowList parses, and each runtime drop-in under
// /run/systemd/system.control/<name>.d by file name and bytes.
func egressObserve(t *testing.T, b *egressBox) map[string]string {
	t.Helper()
	out := map[string]string{}
	names := []string{
		instancectl.UnitName(instancectl.RoleRun, b.host),
		instancectl.UnitName(instancectl.RoleSeed, b.host),
		instancectl.UnitName(instancectl.RoleSidecar, b.host),
		instancectl.UnitName(instancectl.RoleCmd, b.host),
		instancectl.GenUnitName(b.host, egressGen),
		b.slice,
		instancectl.InstancesSlice,
	}
	for _, name := range names {
		for _, prop := range []string{"IPAddressAllow", "IPAddressDeny"} {
			out["show "+name+" "+prop] = egressPrefixSet(t, name+" "+prop, egressShow(t, name, prop))
		}
		raw := egressShow(t, name, "DropInPaths")
		paths, err := systemdShowList(raw)
		if err != nil {
			t.Fatalf("%s DropInPaths %q: %v", name, raw, err)
		}
		slices.Sort(paths)
		out["show "+name+" DropInPaths"] = strings.Join(paths, "\n")
		dir := filepath.Join("/run/systemd/system.control", name+".d")
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, ent := range entries {
			body, err := os.ReadFile(filepath.Join(dir, ent.Name()))
			if err != nil {
				t.Fatal(err)
			}
			out["dropin "+filepath.Join(dir, ent.Name())] = string(body)
		}
	}
	return out
}

// egressPrefixSet is an IP address list as systemd shows it, as a sorted
// set of masked prefixes (a bare address is its full-length prefix),
// one per line.
func egressPrefixSet(t *testing.T, what, list string) string {
	t.Helper()
	var set []string
	for _, tok := range strings.Fields(list) {
		var p netip.Prefix
		if strings.Contains(tok, "/") {
			var err error
			if p, err = netip.ParsePrefix(tok); err != nil {
				t.Fatalf("%s: %q: %v", what, tok, err)
			}
		} else {
			a, err := netip.ParseAddr(tok)
			if err != nil {
				t.Fatalf("%s: %q: %v", what, tok, err)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		set = append(set, p.Masked().String())
	}
	slices.Sort(set)
	return strings.Join(slices.Compact(set), "\n")
}
