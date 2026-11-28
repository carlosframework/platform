package host

import (
	"context"
	"os"
	"testing"
	"time"
)

// huntLegFor builds the production systemLeg over an applyFixture's store,
// key and directories: the agent half of the same box root's applier serves.
func huntLegFor(f *applyFixture, build string) *systemLeg {
	getenv := func(k string) string {
		if k == systemChannelEnv {
			return f.a.channel
		}
		return ""
	}
	leg := newSystemLeg(f.store, f.pub, getenv, f.a.dataDir, f.a.optDir)
	leg.build = build
	leg.platform = "linux-arm64"
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	leg.now = func() time.Time { return now }
	leg.jitter = func(time.Duration) time.Duration { return 0 }
	leg.logf = f.t.Logf
	return leg
}

// H6-M12: a uid-carlos writer flips noop=true in the agent's request for a
// pending signed update. Root verifies the pointer and the tuple, then trusts
// req.NoOp and writes "noted" without checking the installed build. SECURE
// expectation: a box still running v1 never records v2 as noted, and the
// agent eventually requests the real install.
func TestHunt_H6_M12_ForgedNoOpCannotSuppressASignedUpdate(t *testing.T) {
	f, req := applyHappy(t) // box on v1; signed stable pointer names v2; agent request written
	// The attacker's one edit: same Version and PromotedAt, noop=true.
	forged := req
	forged.NoOp = true
	if err := writeJSONDurable(systemRequestPath(f.a.dataDir), forged, 0o644); err != nil {
		t.Fatal(err)
	}
	// Then touches the path-unit trigger; root's update service runs.
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	r := f.result()
	onDisk := f.onDisk()
	if r != nil && r.Outcome == systemOutcomeNoted && onDisk != "v2" {
		t.Errorf("H6-M12 root: forged noop request recorded %s@%s as %q while the installed build is %q (systemapply.go:434 trusts req.NoOp)",
			r.Version, r.PromotedAt.Format(time.RFC3339), r.Outcome, onDisk)
	}

	// The attacker stops. The agent (still v1) keeps observing and ticking.
	leg := huntLegFor(f, "v1")
	requested := false
	for i := 0; i < 5; i++ {
		os.Remove(systemRequestPath(f.a.dataDir)) // only a request the agent writes counts
		leg.lastObserve = time.Time{}
		leg.observe(context.Background())
		leg.tick(context.Background(), leg.now().Add(time.Duration(i)*time.Minute))
		if got := readHuntRequest(t, f.a.dataDir); got != nil && got.Version == "v2" && !got.NoOp {
			requested = true
			break
		}
	}
	if !requested {
		t.Errorf("H6-M12 agent: after the forged noop the agent never re-requests the v2 install (systemleg.go:173-180 drops pending on the matching noted result); on disk %q", f.onDisk())
	}
}

func readHuntRequest(t *testing.T, dataDir string) *systemRequest {
	t.Helper()
	var r systemRequest
	if err := readJSONFile(systemRequestPath(dataDir), &r); err != nil {
		return nil
	}
	return &r
}

// Control for H6-M12: with no forged noop, the same agent loop requests the
// v2 install, and root installs it. Proves the loop above can succeed.
func TestHunt_H6_M12_ControlAgentRequestsAndRootInstallsWithoutForgery(t *testing.T) {
	f, _ := applyHappy(t)
	os.Remove(systemRequestPath(f.a.dataDir))
	leg := huntLegFor(f, "v1")
	leg.observe(context.Background())
	leg.tick(context.Background(), leg.now()) // downloads; asking root waits a tick
	if r := readHuntRequest(t, f.a.dataDir); r != nil {
		t.Fatalf("control: asked root on the download's tick: %+v", r)
	}
	leg.tick(context.Background(), leg.now().Add(2*time.Second))
	got := readHuntRequest(t, f.a.dataDir)
	if got == nil || got.Version != "v2" || got.NoOp {
		t.Fatalf("control: agent request = %+v, want v2 noop=false", got)
	}
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || f.onDisk() != "v2" {
		t.Fatalf("control: result %+v, on disk %q", r, f.onDisk())
	}
}
