//go:build linux && rootrunner

package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// Final review F1 (#328): a control service that exits between a slice
// write and the per-unit step must not lose the revoke. Fixtures are in
// egress_fixtures_rootrunner_linux_test.go.

// egressInterruptedArg runs this test binary as an interrupted control
// service: the production pre-claim asserter (newEgressAsserter over the
// registry at /data, EgressDueDir included) asserts one host, and the
// process exits, with egressInterruptedExit, at the first systemctl call
// that names the host's run unit, before that call runs: after the slice's
// allow is written and read back, before any running unit is nudged or
// restarted. It exits egressInterruptedEarly if the slice was not written
// first, and egressInterruptedNever if Assert returned without reaching
// the unit.
const (
	egressInterruptedArg   = "egress-interrupted-assert"
	egressInterruptedExit  = 7
	egressInterruptedEarly = 4
	egressInterruptedNever = 5
)

func init() {
	if len(os.Args) == 3 && os.Args[1] == egressInterruptedArg {
		os.Exit(egressInterruptedAssert(os.Args[2]))
	}
}

func egressInterruptedAssert(host string) int {
	e := newEgressAsserter(registryEgressSource("/data", time.Now), registryEgressHosts("/data"))
	e.Logf = func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	slice := instancectl.SliceName(host)
	run := instancectl.UnitName(instancectl.RoleRun, host)
	next := e.Systemctl
	wrote := false
	e.Systemctl = func(ctx context.Context, args ...string) (string, error) {
		if slices.Contains(args, run) {
			if !wrote {
				fmt.Fprintln(os.Stderr, "interrupted before the slice was written:", strings.Join(args, " "))
				os.Exit(egressInterruptedEarly)
			}
			fmt.Fprintln(os.Stderr, "exiting before:", strings.Join(args, " "))
			os.Exit(egressInterruptedExit)
		}
		out, err := next(ctx, args...)
		if err == nil && len(args) > 2 && args[0] == "set-property" && args[2] == slice {
			wrote = true
		}
		return out, err
	}
	err := e.Assert(context.Background(), host)
	fmt.Fprintln(os.Stderr, "Assert returned without reaching the run unit:", err)
	return egressInterruptedNever
}

// TestRootEgressInterruptedRevoke is final review F1's witness, through
// real systemd and the production asserter. It first makes the state in
// which a change of the host slice's allow does not reach a running unit
// on its own (run 20261025T173953-8a3366): the run unit starts with no
// policy under a carlos-instances.slice allow, 10.0.5.20 is granted
// through POST /egress, whose nudge (a write on the unit's own list) makes
// it reachable, and only AFTER that last unit-level write is
// carlos-instances.slice's allow rewritten while the unit runs (as
// RunProbe's allowResolvers does every five minutes); a unit-level write
// after the rewrite would recompile the unit and clear the freeze. This is
// TestRootEgressRevokeWhileRunning's "parent allow rewritten while
// running" state. The column is then cleared, and a control service
// process asserts the host and exits after the slice's allow is written
// and before the run unit is nudged.
//
// What it proves is the recovery path on real systemd (controller ruling
// after run 20261025T202313-2c86b7: whether the slice write alone closes
// the address depends on kernel conditions this witness does not pin; the
// freeze and the nudge are proven by TestRootEgressRevokeWhileRunning's
// parent-rewritten cases, and the record outliving the asserter by
// TestEgressOwedChangeOutlivesTheControlService). After the interrupted
// process exits: the slice reads back empty, EgressDueDir holds the
// revoke, the nudge was not applied (the run unit's nudge drop-in under
// /run/systemd/system.control is absent or no newer than the
// interruption), and the unit kept its invocation. Whether 10.0.5.20 is
// still reachable at that point is logged, not required. A fresh control
// service's asserter starts as runWithClaim starts it (Loop: name the
// slices, sweep once); that first sweep discharges the record (file gone)
// and applies the nudge (the drop-in written after the interruption, the
// invocation unchanged); GET /egress on the fresh service reports nothing
// allowed and no state, and 10.0.5.20 is closed within egressLiveBound.
func TestRootEgressInterruptedRevoke(t *testing.T) {
	b := newEgressPreClaimBoxWith(t, egressBoxOptions{noPolicy: true})
	ctx := t.Context()
	target := b.targets["10.0.5.20"]
	run := instancectl.UnitName(instancectl.RoleRun, b.host)
	c := b.startRun(t)
	if egressReach(t, c, target) {
		t.Fatal("start: the tenant reaches 10.0.5.20 with no policy")
	}
	// The parent's allow (the resolver allow's stand-in).
	egressParentAllow(t, "fd00:5::20/128")

	// The grant: applied by POST /egress's nudge, the last unit-level write.
	if err := b.reg.SetPolicy(b.host, "10.0.5.20", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress (grant):", err)
	}
	if !egressWithin(t, time.Now().Add(egressLiveBound), c, true, target) {
		egressFirewallDiag(t, run, b.slice, c, target)
		t.Fatal("grant: 10.0.5.20 not reachable 2 s after POST /egress")
	}
	b.wantAllowed(t, "grant")

	// Then the parent's allow, rewritten while the run unit runs.
	egressRewriteParent(t, "fd00:5::20/128")
	if !egressReach(t, c, target) {
		t.Fatal("after the parent rewrite: the tenant cannot reach 10.0.5.20")
	}

	// The revoke, and the control service that dies doing it.
	if err := b.reg.SetPolicy(b.host, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	before := b.runInvocation(t)
	nudge := filepath.Join("/run/systemd/system.control", run+".d", "50-IPAddressAllow.conf")
	nudgedAt := func() (time.Time, bool) {
		fi, err := os.Stat(nudge)
		if errors.Is(err, os.ErrNotExist) {
			return time.Time{}, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return fi.ModTime(), true
	}
	interrupted := time.Now()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(ctx, exe, egressInterruptedArg, b.host).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != egressInterruptedExit {
		t.Fatalf("interrupted control service: %v, want exit status %d\n%s", err, egressInterruptedExit, out)
	}
	t.Logf("interrupted control service:\n%s", out)

	if got := b.allow(t); got != "" {
		t.Fatalf("after the interruption the slice holds %q, want the revoke written", got)
	}
	record := filepath.Join(instancectl.EgressDueDir, b.slice)
	if raw, err := os.ReadFile(record); err != nil || strings.TrimSpace(string(raw)) != "revoke" {
		t.Fatalf("after the interruption %s = %q, %v; want revoke", record, raw, err)
	}
	if at, ok := nudgedAt(); ok && at.After(interrupted) {
		t.Fatalf("the interrupted control service nudged the run unit (%s written %s, after the interruption at %s)", nudge, at, interrupted)
	}
	if egressReach(t, c, target) {
		t.Logf("before recovery the run unit still reaches 10.0.5.20: the slice write alone did not close it")
	} else {
		t.Logf("before recovery the run unit no longer reaches 10.0.5.20: the slice write alone closed it")
	}
	if after := b.runInvocation(t); after != before {
		t.Fatalf("the interrupted control service restarted the run unit (%s -> %s)", before, after)
	}

	// The next control service: the production asserter, as it starts.
	fresh := newEgressAsserter(registryEgressSource("/data", time.Now), registryEgressHosts("/data"))
	fresh.Logf = t.Logf
	srv := &instancectl.Server{
		Systemctl: func(ctx context.Context, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
			return string(out), err
		},
		CgroupRoot: "/sys/fs/cgroup",
		Logf:       t.Logf,
		Egress:     fresh,
	}
	client := egressServe(t, srv, filepath.Join(t.TempDir(), "control2.sock"))
	fresh.Loop(ctx, 0)
	deadline := time.Now().Add(egressLiveBound)
	if _, err := os.Lstat(record); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the fresh control service's first sweep left %s: %v", record, err)
	}
	if at, ok := nudgedAt(); !ok || !at.After(interrupted) {
		t.Fatalf("the fresh control service's first sweep did not nudge the run unit: %s present %v, written %s, interruption at %s", nudge, ok, at, interrupted)
	}
	if !egressWithin(t, deadline, c, false, target) {
		egressFirewallDiag(t, run, b.slice, c, target)
		t.Fatal("the fresh control service's first sweep did not close 10.0.5.20 on the running unit")
	}
	if after := b.runInvocation(t); after != before {
		t.Fatalf("the run unit was restarted (%s -> %s); with a parent allow the revoke is applied by the nudge", before, after)
	}
	st, err := client.EgressStatus(ctx)
	if err != nil {
		t.Fatal("GET /egress:", err)
	}
	if rep := st.Hosts[b.host]; len(rep.Allowed) != 0 || rep.State != "" || rep.Detail != "" {
		t.Fatalf("GET /egress on the fresh service = %+v, want nothing allowed, no state, no detail", rep)
	}
}
