package host

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// fakeEgressNudge records every POST /egress the nudger sends and fails
// the hosts listed in fail, once each.
type fakeEgressNudge struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]int
}

func (f *fakeEgressNudge) Egress(_ context.Context, host string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, host)
	if f.fail[host] > 0 {
		f.fail[host]--
		return errors.New("POST /egress: 502 carlos-instances-x.slice: set-property failed")
	}
	return nil
}

// take returns the hosts nudged since the last take, sorted.
func (f *fakeEgressNudge) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	slices.Sort(out)
	return out
}

// newTestNudger is a nudger whose log lines go to logs, not the process
// log, so the tests stay parallel and their output clean.
func newTestNudger(c *fakeEgressNudge, logs *[]string) *egressNudger {
	n := newEgressNudger(c)
	n.logf = func(format string, args ...any) {
		*logs = append(*logs, fmt.Sprintf(format, args...))
	}
	return n
}

func allowRow(host, allow string) registry.Route {
	return registry.Route{Host: host, Kind: "instance", EgressAllow: allow}
}

func wantNudged(t *testing.T, step string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: nudged %q, want %q", step, got, want)
	}
}

func TestEgressNudgeOnlyChangedHosts(t *testing.T) {
	t.Parallel()
	c := &fakeEgressNudge{}
	var logs []string
	n := newTestNudger(c, &logs)
	ctx := context.Background()

	// First sight: a host with an allow counts as changed, a host with
	// none does not (nothing is on by default).
	n.pass(ctx, []registry.Route{
		allowRow("shop-a.example.com", "10.0.5.20"),
		allowRow("shop-b.example.com", ""),
		allowRow("shop-c.example.com", "10.0.5.21 fd00:5::20"),
	})
	wantNudged(t, "first pass", c.take(), "shop-a.example.com", "shop-c.example.com")

	// Nothing moved: nothing is sent.
	n.pass(ctx, []registry.Route{
		allowRow("shop-a.example.com", "10.0.5.20"),
		allowRow("shop-b.example.com", ""),
		allowRow("shop-c.example.com", "10.0.5.21 fd00:5::20"),
	})
	wantNudged(t, "unchanged pass", c.take())

	// A grant on b and a change on c: only those two.
	n.pass(ctx, []registry.Route{
		allowRow("shop-a.example.com", "10.0.5.20"),
		allowRow("shop-b.example.com", "10.0.5.22"),
		allowRow("shop-c.example.com", "10.0.5.21"),
	})
	wantNudged(t, "grant pass", c.take(), "shop-b.example.com", "shop-c.example.com")

	// A host that leaves the registry is forgotten: back with an allow,
	// it is first seen again.
	n.pass(ctx, []registry.Route{
		allowRow("shop-b.example.com", "10.0.5.22"),
		allowRow("shop-c.example.com", "10.0.5.21"),
	})
	wantNudged(t, "removal pass", c.take())
	n.pass(ctx, []registry.Route{
		allowRow("shop-a.example.com", "10.0.5.20"),
		allowRow("shop-b.example.com", "10.0.5.22"),
		allowRow("shop-c.example.com", "10.0.5.21"),
	})
	wantNudged(t, "return pass", c.take(), "shop-a.example.com")

	// Two rows for one host send one nudge.
	n.pass(ctx, []registry.Route{
		allowRow("shop-a.example.com", "10.0.5.23"),
		allowRow("shop-a.example.com", "10.0.5.23"),
		allowRow("shop-b.example.com", "10.0.5.22"),
		allowRow("shop-c.example.com", "10.0.5.21"),
	})
	wantNudged(t, "duplicate-row pass", c.take(), "shop-a.example.com")
	if len(logs) != 0 {
		t.Fatalf("logged %q with every nudge succeeding", logs)
	}
}

func policyRow(host, allow, expires string) registry.Route {
	rt := allowRow(host, allow)
	rt.PolicyExpiresAt = expires
	return rt
}

// TestEgressNudgeExpiryOnlyChange: a re-sign moves only policy_expires_at.
// Root may have closed the host as expired, so the new expiry is sent,
// once. With no allow before or after, an expiry change cannot move root's
// desired list (empty either way), so nothing is sent.
func TestEgressNudgeExpiryOnlyChange(t *testing.T) {
	t.Parallel()
	c := &fakeEgressNudge{}
	var logs []string
	n := newTestNudger(c, &logs)
	ctx := context.Background()

	n.pass(ctx, []registry.Route{
		policyRow("shop-a.example.com", "10.0.5.20", "1900000000"),
		policyRow("shop-b.example.com", "", "1900000000"),
	})
	wantNudged(t, "first pass", c.take(), "shop-a.example.com")

	n.pass(ctx, []registry.Route{
		policyRow("shop-a.example.com", "10.0.5.20", "1900043200"),
		policyRow("shop-b.example.com", "", "1900043200"),
	})
	wantNudged(t, "re-sign pass", c.take(), "shop-a.example.com")

	n.pass(ctx, []registry.Route{
		policyRow("shop-a.example.com", "10.0.5.20", "1900043200"),
		policyRow("shop-b.example.com", "", "1900043200"),
	})
	wantNudged(t, "after the re-sign", c.take())
	if len(logs) != 0 {
		t.Fatalf("logged %q with every nudge succeeding", logs)
	}
}

func TestEgressNudgeRevokeToEmpty(t *testing.T) {
	t.Parallel()
	c := &fakeEgressNudge{}
	var logs []string
	n := newTestNudger(c, &logs)
	ctx := context.Background()

	n.pass(ctx, []registry.Route{allowRow("shop-a.example.com", "10.0.5.20")})
	wantNudged(t, "grant", c.take(), "shop-a.example.com")

	// The revoke down to "" is a change like any other: root must hear of
	// it, since an allow left on the slice is the case that matters.
	n.pass(ctx, []registry.Route{allowRow("shop-a.example.com", "")})
	wantNudged(t, "revoke", c.take(), "shop-a.example.com")

	n.pass(ctx, []registry.Route{allowRow("shop-a.example.com", "")})
	wantNudged(t, "after the revoke", c.take())
}

func TestEgressNudgeRetriesAfterAFailure(t *testing.T) {
	t.Parallel()
	c := &fakeEgressNudge{fail: map[string]int{"shop-a.example.com": 2}}
	var logs []string
	n := newTestNudger(c, &logs)
	ctx := context.Background()
	rows := []registry.Route{
		allowRow("shop-a.example.com", "10.0.5.20"),
		allowRow("shop-b.example.com", "10.0.5.21"),
	}

	// a fails; b, after it in the list, is still nudged.
	n.pass(ctx, rows)
	wantNudged(t, "first pass", c.take(), "shop-a.example.com", "shop-b.example.com")
	if len(logs) != 1 || !strings.Contains(logs[0], "shop-a.example.com") || !strings.Contains(logs[0], "502") {
		t.Fatalf("logs after the first failure = %q, want one line naming the host and the error", logs)
	}

	// The next pass retries a, and only a; its second failure is counted
	// but not logged (throttled as edgesFileLoop is).
	n.pass(ctx, rows)
	wantNudged(t, "second pass", c.take(), "shop-a.example.com")
	if len(logs) != 1 {
		t.Fatalf("logs after the second failure = %q, want the first line only", logs)
	}

	// The third succeeds; after it a is settled.
	n.pass(ctx, rows)
	wantNudged(t, "third pass", c.take(), "shop-a.example.com")
	n.pass(ctx, rows)
	wantNudged(t, "fourth pass", c.take())

	// The throttle restarted after a clean pass: the next failure logs.
	c.fail["shop-b.example.com"] = 1
	n.pass(ctx, []registry.Route{
		allowRow("shop-a.example.com", "10.0.5.20"),
		allowRow("shop-b.example.com", ""),
	})
	wantNudged(t, "revoke pass", c.take(), "shop-b.example.com")
	if len(logs) != 2 || !strings.Contains(logs[1], "shop-b.example.com") || !strings.Contains(logs[1], "(#1)") {
		t.Fatalf("logs after a later failure = %q, want a fresh first line for shop-b", logs)
	}

	// A host whose first nudge failed, then revoked before any succeeded:
	// root may hold the allow (its loop or a start asserted it), so the
	// revoke is sent although the host was never heard of with a value.
	c2 := &fakeEgressNudge{fail: map[string]int{"shop-d.example.com": 1}}
	var logs2 []string
	n2 := newTestNudger(c2, &logs2)
	n2.pass(ctx, []registry.Route{allowRow("shop-d.example.com", "10.0.5.24")})
	wantNudged(t, "first sight, failing", c2.take(), "shop-d.example.com")
	n2.pass(ctx, []registry.Route{allowRow("shop-d.example.com", "")})
	wantNudged(t, "revoke after a failed first nudge", c2.take(), "shop-d.example.com")
	n2.pass(ctx, []registry.Route{allowRow("shop-d.example.com", "")})
	wantNudged(t, "settled", c2.take())
}

// TestEgressNudgeWatchesTheSnapshotFingerprint drives the loop's step
// against a real registry: a change to egress_allow alone, or to
// policy_expires_at alone, moves SnapshotFingerprint and leaves
// Fingerprint where it was, which is why the loop watches the former.
func TestEgressNudgeWatchesTheSnapshotFingerprint(t *testing.T) {
	t.Parallel()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	for _, rt := range []registry.Route{
		{Host: "shop-a.example.com", Kind: "instance", Account: "bab", App: "shop", Status: "ready"},
		{Host: "shop-b.example.com", Kind: "instance", Account: "bab", App: "shop", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	fingerprints := func() (string, string) {
		t.Helper()
		fp, err := reg.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		snap, err := reg.SnapshotFingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return fp, snap
	}
	c := &fakeEgressNudge{}
	var logs []string
	n := newTestNudger(c, &logs)
	ctx := context.Background()

	n.tick(ctx, reg)
	wantNudged(t, "first tick, no policy", c.take())

	fp0, snap0 := fingerprints()
	if err := reg.SetPolicy("shop-a.example.com", "10.0.5.20", "", "", "1900000000"); err != nil {
		t.Fatal(err)
	}
	fp1, snap1 := fingerprints()
	if fp1 != fp0 {
		t.Fatalf("Fingerprint moved on a policy write: the loop could watch it, and this test's premise is wrong")
	}
	if snap1 == snap0 {
		t.Fatal("SnapshotFingerprint did not move when egress_allow and policy_expires_at changed")
	}
	n.tick(ctx, reg)
	wantNudged(t, "grant tick", c.take(), "shop-a.example.com")
	n.tick(ctx, reg)
	wantNudged(t, "quiet tick", c.take())

	// egress_allow alone.
	if err := reg.SetPolicy("shop-a.example.com", "10.0.5.21", "", "", "1900000000"); err != nil {
		t.Fatal(err)
	}
	fp2, snap2 := fingerprints()
	if fp2 != fp1 || snap2 == snap1 {
		t.Fatalf("egress_allow alone: Fingerprint moved %v, SnapshotFingerprint moved %v; want false, true", fp2 != fp1, snap2 != snap1)
	}
	n.tick(ctx, reg)
	wantNudged(t, "egress_allow tick", c.take(), "shop-a.example.com")

	// policy_expires_at alone (a re-sign): the snapshot moves, and the
	// new expiry reaches root, which may have closed the host as expired.
	if err := reg.SetPolicy("shop-a.example.com", "10.0.5.21", "", "", "1900043200"); err != nil {
		t.Fatal(err)
	}
	fp3, snap3 := fingerprints()
	if fp3 != fp2 || snap3 == snap2 {
		t.Fatalf("policy_expires_at alone: Fingerprint moved %v, SnapshotFingerprint moved %v; want false, true", fp3 != fp2, snap3 != snap2)
	}
	n.tick(ctx, reg)
	wantNudged(t, "re-sign tick", c.take(), "shop-a.example.com")
	n.tick(ctx, reg)
	wantNudged(t, "quiet tick after the re-sign", c.take())

	// The revoke reaches root on the next tick.
	if err := reg.SetPolicy("shop-a.example.com", "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	n.tick(ctx, reg)
	wantNudged(t, "revoke tick", c.take(), "shop-a.example.com")
	if len(logs) != 0 {
		t.Fatalf("logged %q with every nudge succeeding", logs)
	}
}
