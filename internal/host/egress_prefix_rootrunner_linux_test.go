//go:build linux && rootrunner

package host

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// The prefix witness's names and addresses (#1357 Task 4). The namespace
// and veth pair are its own: carlos-egr0 (kernel proof), carlos-egr1/1n
// (Task 13) and carlos-egr2/2n (Task 14) belong to other witnesses.
const (
	egressPrefixNetns   = "carlos-egr3"
	egressPrefixHostEnd = "carlos-egr3"
	egressPrefixNsEnd   = "carlos-egr3n"

	egressPrefixAllow   = "10.250.64.0/20"
	egressPrefixInside  = "10.250.64.10" // inside the allow
	egressPrefixOutside = "10.250.80.10" // outside it, in the same /16
	// egressPrefixBoxAddr is the box's end of the veth pair: outside the
	// allow, so the asserter's own-address check passes the prefix.
	egressPrefixBoxAddr = "10.250.96.1"

	egressPrefixHost = "egress-prefix.example.com"
	egressPrefixUnit = "carlos-egress-prefix-a"
)

// TestRootEgressPrefixKernelProof is the kernel witness for egress allow
// prefixes (#1357): a host slice's IPAddressAllow=10.250.64.0/20, written
// by the production asserter (newEgressAsserter: the real systemctl, the
// box's own addresses from procfs, cgroupfs for the slice's running
// units), lets a tenant in a child unit carrying the template's
// IPAddressDeny= reach an address inside the prefix, refuses it one
// outside the prefix in the same /16, and once the policy is revoked and
// the asserter runs again, refuses the inside address too.
//
// The asserter's source is an in-memory policy for one host, so no
// registry or control service is involved; everything from the source on
// is production code. Its DueDir is in the test's scratch directory, not
// the box's control directory.
//
// Network: the test reaches nothing beyond its own target fixture, a
// network namespace carlos-egr3 behind a veth pair (carlos-egr3 on the
// box with 10.250.96.1, carlos-egr3n inside with the two targets). The
// targets are not addresses of the box, so the asserter's check against
// LocalAddresses stays on. The tenant is this binary (plan14-tenant)
// behind a Unix socket in a scratch directory.
//
// It logs one "verdict:" line per question (inside reachable, outside
// refused, revoke closes inside), fails on any wrong answer, fails, never
// skips, without root, systemd as PID 1 or cgroup v2, and removes every
// unit, drop-in, slice state, link, namespace, listener and file it made.
func TestRootEgressPrefixKernelProof(t *testing.T) {
	verdicts := map[string]string{}
	order := []string{"inside reachable", "outside refused", "revoke closes inside"}
	t.Cleanup(func() {
		for _, k := range order {
			v := verdicts[k]
			if v == "" {
				v = "not reached"
			}
			t.Logf("verdict: %s: %s", k, v)
		}
	})
	verdict := func(k string, ok bool) {
		if ok {
			verdicts[k] = "yes"
		} else {
			verdicts[k] = "no"
		}
	}

	egressRootPrereqs(t)
	ctx := context.Background()
	host := egressPrefixHost
	slice := instancectl.SliceName(host)
	unitName := egressPrefixUnit + ".service"

	// Refuse anything this test would otherwise overwrite or remove. The
	// nudge leaves a runtime drop-in for the unit, removed on cleanup.
	unitControl := filepath.Join("/run/systemd/system.control", unitName+".d")
	if _, err := os.Lstat(unitControl); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("unit already has set-property drop-ins", unitControl, err)
	}

	scratch, err := os.MkdirTemp("", "egrp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(scratch); err != nil {
			t.Error(err)
		}
	})

	targets := egressPrefixTargets(t)
	inside, outside := targets[egressPrefixInside], targets[egressPrefixOutside]

	egressSliceProperties(t, slice)

	// The production asserter over an in-memory policy for the host.
	var mu sync.Mutex
	allow := []string{egressPrefixAllow}
	src := func(_ context.Context, h string) (instancectl.EgressPolicy, error) {
		mu.Lock()
		defer mu.Unlock()
		if h != host {
			return instancectl.EgressPolicy{}, nil
		}
		return instancectl.EgressPolicy{Allow: append([]string(nil), allow...), Account: "abc", App: "shop"}, nil
	}
	e := newEgressAsserter(src, func() ([]string, error) { return []string{host}, nil })
	e.Logf = t.Logf
	e.DueDir = filepath.Join(scratch, "egress-due")

	// Grant before the child starts (the start-path order).
	if err := e.Assert(ctx, host); err != nil {
		t.Fatal("grant: Assert:", err)
	}
	raw := egressShow(t, slice, "IPAddressAllow")
	t.Logf("slice IPAddressAllow after the grant: %q", raw)
	held, err := egressProofPrefixes(raw)
	if err != nil {
		t.Fatal("grant:", err)
	}
	if len(held) != 1 || held[0] != netip.MustParsePrefix(egressPrefixAllow) {
		t.Fatalf("grant: slice IPAddressAllow is %v, want exactly [%s]", held, egressPrefixAllow)
	}
	rep := e.Reports()[host]
	t.Logf("report after the grant: %+v", rep)
	if rep.State != "" || len(rep.Refused) != 0 {
		t.Fatalf("grant: report %+v, want no state and nothing refused", rep)
	}

	// The tenant. The cleanup of the nudge's drop-in is registered first,
	// so it runs after the unit's own cleanup has stopped and removed it.
	t.Cleanup(func() {
		if err := os.RemoveAll(unitControl); err != nil {
			t.Error(err)
		}
		if out, err := egressCtl("daemon-reload"); err != nil {
			t.Errorf("daemon-reload: %v: %s", err, out)
		}
	})
	deny := egressTemplateDeny(t)
	socket := filepath.Join(scratch, "a.sock")
	c := egressUnitTenant(t, egressPrefixUnit, slice, deny, socket)
	t.Logf("unit's IPAddressAllow: %q, IPAddressDeny: %q", egressShow(t, unitName, "IPAddressAllow"), egressShow(t, unitName, "IPAddressDeny"))

	// Question 1: an address inside the prefix is reachable.
	in := egressWithin(t, time.Now().Add(egressLiveBound), c, true, inside)
	verdict("inside reachable", in)
	if !in {
		egressFirewallDiag(t, unitName, slice, c, inside)
		t.Errorf("inside: %s (in %s) not reachable under the slice's allow", egressPrefixInside, egressPrefixAllow)
	}

	// Question 2: an address outside it, in the same /16, is refused.
	out := !egressReach(t, c, outside)
	verdict("outside refused", out)
	if !out {
		egressFirewallDiag(t, unitName, slice, c, outside)
		t.Errorf("outside: %s (outside %s) reachable", egressPrefixOutside, egressPrefixAllow)
	}

	// Question 3: revoke the policy; the asserter's next run closes the
	// inside address for the running tenant (live, or by restarting it).
	mu.Lock()
	allow = nil
	mu.Unlock()
	if err := e.Assert(ctx, host); err != nil {
		t.Fatal("revoke: Assert:", err)
	}
	if got := egressShow(t, slice, "IPAddressAllow"); got != "" {
		t.Fatalf("revoke: slice IPAddressAllow is %q, want empty", got)
	}
	rep = e.Reports()[host]
	t.Logf("report after the revoke: %+v", rep)
	restarted := rep.Detail == "revoked (restarted)"
	deadline := time.Now().Add(egressLiveBound)
	if restarted {
		deadline = time.Now().Add(egressRestartBound)
		egressServingBy(t, unitName, c, deadline)
	}
	closed := egressWithin(t, deadline, c, false, inside)
	verdict("revoke closes inside", closed)
	t.Logf("revoke closed by restart: %v", restarted)
	if !closed {
		egressFirewallDiag(t, unitName, slice, c, inside)
		t.Errorf("revoke: %s still reachable after the policy was revoked (restarted %v)", egressPrefixInside, restarted)
	}
}

// egressPrefixTargets is the prefix witness's target fixture: the shared
// egressTargetNetnsAt with its own names (carlos-egr3, carlos-egr3/3n)
// and addresses (10.250.96.1 on the box end; 10.250.64.10 and
// 10.250.80.10 inside). Before and after it, no address of the box may lie
// in 10.250.64.0/20: the asserter would refuse a prefix holding one, and
// the witness must not lean on one.
func egressPrefixTargets(t *testing.T) map[string]string {
	t.Helper()
	prefix := netip.MustParsePrefix(egressPrefixAllow)
	noLocalInPrefix := func(when string) {
		t.Helper()
		local, err := instancectl.LocalAddresses()
		if err != nil {
			t.Fatal("LocalAddresses:", err)
		}
		for _, p := range local {
			if p.Overlaps(prefix) {
				t.Fatalf("%s: this box holds %s, inside %s", when, p, prefix)
			}
		}
	}
	noLocalInPrefix("before the fixture")
	addrs, _ := egressTargetNetnsAt(t,
		egressNetnsNames{ns: egressPrefixNetns, hostLink: egressPrefixHostEnd, nsLink: egressPrefixNsEnd},
		egressNetnsAddrs{box4: egressPrefixBoxAddr, targets: []string{egressPrefixInside, egressPrefixOutside}})
	noLocalInPrefix("with the fixture up")
	return addrs
}
