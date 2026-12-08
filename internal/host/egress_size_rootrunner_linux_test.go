//go:build linux && rootrunner

package host

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// TestEgressSurvivesALiveSizeRootRunner (#329 ruling C13): a live size
// change leaves a slice's egress as it was. Generation 1 serves on the
// pre-claim box with the slice's allow widened to 10.0.5.20 and 10.0.5.21
// and then narrowed back to 10.0.5.20 through plan 2's real path (the
// registry column and POST /egress), so 10.0.5.21 is a revoked address.
// Then two live POST /size calls, to large and to small, each moving the
// slice's CPU and IO only (ruling 12): after each, for egressLiveBound,
// every probe finds 10.0.5.20 reachable and 10.0.5.21 closed; the slice
// still holds 10.0.5.20/32, GET /egress reports it, and the unit kept its
// invocation.
func TestEgressSurvivesALiveSizeRootRunner(t *testing.T) {
	b := newSizeBox(t)
	ctx := t.Context()
	allowed, revoked := b.targets["10.0.5.20"], b.targets["10.0.5.21"]
	unit := instancectl.GenUnitName(b.host, egressGen)
	if _, err := b.client.StartGen(ctx, b.host, egressGen, sizeStandard.memoryMax); err != nil {
		t.Fatalf("POST /start gen: %v\n%s", err, egressJournal(unit))
	}
	c := b.tenant(t, unit, "gen.sock")
	b.wantAllowed(t, "start")
	if !egressReach(t, c, allowed) {
		t.Fatal("start: the tenant cannot reach 10.0.5.20")
	}

	// Widen, then narrow: 10.0.5.21 was allowed and is revoked.
	if err := b.reg.SetPolicy(b.host, "10.0.5.20 10.0.5.21", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress (widen):", err)
	}
	widened := time.Now().Add(egressLiveBound)
	for _, a := range []string{allowed, revoked} {
		if !egressWithin(t, widened, c, true, a) {
			t.Fatalf("widen: %s not reachable 2 s after POST /egress", a)
		}
	}
	if err := b.reg.SetPolicy(b.host, "10.0.5.20", "", "", egressExpiry()); err != nil {
		t.Fatal(err)
	}
	if err := b.client.Egress(ctx, b.host); err != nil {
		t.Fatal("POST /egress (narrow):", err)
	}
	if !egressWithin(t, time.Now().Add(egressLiveBound), c, false, revoked) {
		egressFirewallDiag(t, unit, b.slice, c, revoked)
		t.Fatal("narrow: 10.0.5.21 still reachable 2 s after POST /egress")
	}
	b.wantAllowed(t, "narrow")
	inv := egressShow(t, unit, "InvocationID")

	for _, step := range []struct {
		name string
		row  sizeRow
	}{
		{"live large", sizeLarge},
		{"live small", sizeSmall},
	} {
		rb, err := b.client.Size(ctx, b.host, step.row.name)
		if err != nil {
			t.Fatalf("%s: POST /size: %v", step.name, err)
		}
		sizeReadBackIs(t, step.name, rb, step.row, sizeStandard.memoryMax)
		egressHoldsAfterSize(t, step.name, c, allowed, revoked)
		if got := egressShow(t, unit, "InvocationID"); got != inv {
			t.Fatalf("%s: %s restarted (%s -> %s)", step.name, unit, inv, got)
		}
		b.wantAllowed(t, step.name)
	}
}

// egressHoldsAfterSize probes every 100 ms for egressLiveBound: each probe
// must find allowed reachable and revoked closed.
func egressHoldsAfterSize(t *testing.T, step string, c *http.Client, allowed, revoked string) {
	t.Helper()
	n := 0
	for end := time.Now().Add(egressLiveBound); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		got := []bool{egressReach(t, c, allowed), egressReach(t, c, revoked)}
		if !slices.Equal(got, []bool{true, false}) {
			t.Fatalf("%s: probe %d: 10.0.5.20 reachable %v, 10.0.5.21 reachable %v; want true, false", step, n, got[0], got[1])
		}
		n++
	}
	t.Logf("%s: %d probes, 10.0.5.20 reachable and 10.0.5.21 closed in each", step, n)
}
