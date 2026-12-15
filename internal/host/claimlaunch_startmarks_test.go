package host

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/instancectl"
)

// An ordinary claim launch starts carlos-instance@ with a systemctl of its
// own, not instance-control's; the unit starts only when marked (#1981), so
// the production wiring marks it before systemd is asked.
func TestClaimLaunchMarksItsStarts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "started")
	if err := instancectl.EnsureStartMarks(dir); err != nil {
		t.Fatal(err)
	}
	marked := map[string]bool{}
	prevDir, prevCtl := claimUnitsStartMarks, claimUnitsSystemctl
	t.Cleanup(func() { claimUnitsStartMarks, claimUnitsSystemctl = prevDir, prevCtl })
	claimUnitsStartMarks = dir
	claimUnitsSystemctl = func(_ context.Context, args ...string) (string, error) {
		_, err := os.Stat(filepath.Join(dir, args[len(args)-1]))
		marked[args[0]] = err == nil
		return "", nil
	}
	journal, err := hostbox.OpenLaunchJournal(filepath.Join(t.TempDir(), "launch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	inner := stopKernelFunc(func(context.Context, hostguard.FenceTarget, StopInventory, DrainAcknowledgement) (StopKernelEvidence, error) {
		return StopKernelEvidence{}, nil
	})
	authenticate := func(context.Context, net.Conn) (StopPeer, error) { return StopPeer{}, nil }
	root := ClaimRootHTTP{Launches: journal, Stop: ClaimStopHTTP{Authenticate: authenticate, Coordinator: ClaimStopCoordinator{Kernel: inner, Guard: hostguard.Guard{DataDir: "/data", Claims: &launchClaims{}}}}}
	actor := func(context.Context) (hostbox.Actor, error) { return hostbox.Actor{}, nil }
	wrapped, err := claimLaunchFor(root, actor, map[string]string{"opt": "/opt/carlos", "data": "/data"})
	if err != nil {
		t.Fatal(err)
	}
	units := wrapped.Launch.Units.(instancectl.ClaimUnits)
	ctx := context.Background()
	if _, err := units.Systemctl(ctx, "stop", "carlos-instance@b.service"); err != nil {
		t.Fatal(err)
	}
	if _, err := units.Systemctl(ctx, "start", "carlos-instance@a.service"); err != nil {
		t.Fatal(err)
	}
	if !marked["start"] {
		t.Fatal("the claim launch's start was not marked before systemd was asked")
	}
	if marked["stop"] {
		t.Fatal("a stop left a mark")
	}
}
