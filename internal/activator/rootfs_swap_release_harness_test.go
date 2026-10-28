//go:build linux

package activator

// Group R, R2 [pf R2.8]: the release before an overlap swap through the
// real control handler (rootfsCtlHarness) and the production backend. The
// awake rootfs incumbent is installed directly (a fake process and an
// ownedRep, through installProcLocked), so no root start is needed: root's
// front answers /cmd 503 before anything starts. Off linux-arm64 the staged
// manifest is refused first [pf R0.4], and the test checks that refusal.

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// INV-4: root refusing the release's start is the swap's abandonment,
// never the build's failure. Nothing of the build ran (Executed false), no
// planned-wake outcome is reported (OnGen), and the incumbent keeps
// serving.
func TestSwapReleaseRefusedByRootAbandons(t *testing.T) {
	shrinkCmdBounds(t)
	h := newRootfsCtlHarness(t)
	h.runProbes()
	id := stageRootfsWithProcesses(t, h.eb, "v2", releaseProcs())
	a, hb, _, _ := harnessService(t, h)
	sink := &rootfsSink{}
	a.Logs = sink
	a.GenerationsFile = filepath.Join(t.TempDir(), "generations.json")
	var genEvents atomic.Int32
	a.OnGen = func(GenEvent) { genEvents.Add(1) }

	rt := h.rt
	rt.GoodVersion = "v1"
	proc := &fakeProc{label: "incumbent"}
	rep := newOwnedRep(&fakeRep{}, time.Now().Add(time.Hour))
	t.Cleanup(func() { rep.timer.Stop() })
	incumbent := Gen{N: 1 << 40, Build: "v1", Socket: "/run/carlos/g/incumbent.sock", Control: "/run/carlos/g/incumbent.sock.control"}
	e := &actEntry{host: rt.Host, route: rt, state: actAwake}
	a.mu.Lock()
	a.entries[rt.Host] = e
	a.installProcLocked(e, rep, proc, incumbent)
	a.mu.Unlock()
	t.Cleanup(func() {
		a.mu.Lock()
		if a.entries[rt.Host] == e {
			delete(a.entries, rt.Host)
		}
		a.mu.Unlock()
	})

	h.mu.Lock()
	h.cmdStatus = 503
	h.mu.Unlock()
	at := Attempt{Host: rt.Host, Cause: CauseRelease, Build: "v2", StagedPath: id.StagedPath, Digest: id.Digest, Mode: ModeOverlap, SchedRev: 1}
	res := a.Swap(context.Background(), at, func(string) uint64 { return 1 })
	if res.Outcome != SwapAbandoned || res.Executed || res.Mode != ModeOverlap {
		t.Fatalf("Swap with root refusing the release = %+v; want abandoned, not executed", res)
	}
	if release.BoxPlatform() != "linux-arm64" {
		// Off linux-arm64 the staged manifest's artifact is not one a
		// rootfs release may carry, so the declared processes are refused
		// (an INV-4 refusal of its own) before the release's start; the
		// /cmd half runs on linux-arm64 (and under arm64 emulation).
		if !strings.Contains(res.Reason, "a rootfs release carries one artifact") || h.requested("POST /cmd") != 0 {
			t.Fatalf("on %s: %+v, POST /cmd %d; want the manifest's refusal before any start", release.BoxPlatform(), res, h.requested("POST /cmd"))
		}
	} else if n := h.requested("POST /cmd"); n != 1 || !strings.Contains(res.Reason, "refused by the test") {
		t.Fatalf("POST /cmd sent %d times, want 1 (the release's start, refused by root); %+v", n, res)
	}
	if n := genEvents.Load(); n != 0 {
		t.Errorf("OnGen heard %d outcomes for a refused release", n)
	}
	if n := h.requested("POST /start"); n != 0 {
		t.Errorf("POST /start sent %d times: a successor was started", n)
	}
	if acq, _ := hb.counts(); acq != 0 {
		t.Errorf("%d lease acquires: the release runs under the incumbent's lease", acq)
	}
	a.mu.Lock()
	serving := a.entries[rt.Host] == e && e.state == actAwake && e.gen.N == incumbent.N && len(e.ops.members) == 0 && a.releaseOps[rt.Host] == nil
	a.mu.Unlock()
	if !serving || proc.isStopped() {
		t.Fatalf("after the refusal: incumbent serving %v, stopped %v", serving, proc.isStopped())
	}
	if sock, ok := a.AppSocket(rt.Host); !ok || sock != incumbent.Socket {
		t.Errorf("AppSocket = %q, %v; want the incumbent's", sock, ok)
	}
	if pinned(t, a, rt.Host, "v2") {
		t.Error("the generations file still names v2 after root's refusal")
	}
}
