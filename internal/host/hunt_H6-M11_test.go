package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// huntPromoteRaw signs a stable pointer for version through the real
// PromoteSystem and mirrors its artifact, returning the pointer and the
// exact signed wrapper bytes a bucket reader could save.
func huntPromoteRaw(t *testing.T, f *applyFixture, version string, body []byte) (*release.SystemPointer, []byte) {
	t.Helper()
	ctx := context.Background()
	sum := sha256.Sum256(body)
	rel := release.SystemRelease{Version: version, Artifacts: map[string]release.SystemArtifact{
		"linux-arm64": {Key: release.SystemArtifactKey(version, "linux-arm64"), SHA256: hex.EncodeToString(sum[:])}}}
	if _, err := f.store.Put(ctx, rel.Artifacts["linux-arm64"].Key, body, ""); err != nil {
		t.Fatal(err)
	}
	p, err := release.PromoteSystem(ctx, f.store, release.RootSigner(f.priv), "router", f.a.channel, rel, release.SystemPromoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := f.store.Get(ctx, release.SystemPointerKey("router", f.a.channel))
	if err != nil {
		t.Fatal(err)
	}
	return p, raw
}

// huntScriptCandidate makes the staged candidate answer as version, the way
// applyHappyVersion scripts the external `carlos version`/`bootstrap -root`.
func huntScriptCandidate(f *applyFixture, version string) {
	staged := filepath.Join(f.a.stagingDir(), "carlos")
	f.answer["version:"+staged] = "carlos " + version + "\n"
	f.answer["plan:"+staged] = `{"enabled":["carlos-edge.service","carlos-adopt.timer","carlos-adopt.path","carlos-stage.path","carlos-restart.path","carlos-system-update.path","carlos-system-recover.service"],"inert":["carlos-restore-verify.timer"]}`
	f.answer["units:"+staged] = "carlos-edge.service carlos-adopt.timer carlos-adopt.path carlos-stage.path carlos-restart.path carlos-system-update.path carlos-system-update.service carlos-system-recover.service carlos-instance-control.service"
	prev := systemPrevPath(f.a.optDir)
	f.answer["plan:"+prev] = f.answer["plan:"+staged]
	f.answer["units:"+prev] = f.answer["units:"+staged]
	delete(f.answer, "version:"+systemBinaryPath(f.a.optDir))
	delete(f.answer, "version:"+prev)
}

// H6-M11: two distinct signed promotions A (v2) then B (v3) of the same
// channel within one second used to carry equal PromotedAt. The box accepts
// B; a bucket writer restores A's saved wrapper. SECURE expectation: A is
// refused as a superseded promotion, by the agent and by root.
//
// Since fix round 1 the publisher cannot sign them in one second: B waits
// past A's stamp (waitPastSystemStamp), which this test asserts. The two
// promotes run back to back, so they almost always ask in one second and B
// waits; when they straddle a boundary B is later anyway, and the assertion
// holds either way. The box-side rule at an equal stamp (only the admitted
// pointer itself) is TestSystemSeenAdmitsOnlyANewerStampOrTheAdmittedPointer's.
func TestHunt_H6_M11_SameSecondSupersededPromotionIsRefused(t *testing.T) {
	var (
		f      *applyFixture
		pA, pB *release.SystemPointer
		savedA []byte
		bodyA  = []byte("#!/bin/sh\necho carlos v2\n")
		bodyB  = []byte("#!/bin/sh\necho carlos v3\n")
	)
	f = newApplyFixture(t, "stable", "v1")
	pA, savedA = huntPromoteRaw(t, f, "v2", bodyA)
	pB, _ = huntPromoteRaw(t, f, "v3", bodyB)
	if !pB.PromotedAt.After(pA.PromotedAt) {
		t.Fatalf("publisher: B stamped %s, not after A's %s", pB.PromotedAt, pA.PromotedAt)
	}
	if pA.Current.Version == pB.Current.Version {
		t.Fatal("setup: A and B must be different promotions")
	}

	// The box takes B through the real agent leg and root apply.
	leg := huntLegFor(f, "v1")
	leg.observe(context.Background())
	leg.tick(context.Background(), leg.now()) // downloads; asking root waits a tick
	if r := readHuntRequest(t, f.a.dataDir); r != nil {
		t.Fatalf("setup: asked root on the download's tick: %+v", r)
	}
	leg.tick(context.Background(), leg.now().Add(2*time.Second))
	if r := readHuntRequest(t, f.a.dataDir); r == nil || r.Version != "v3" {
		t.Fatalf("setup: agent request for B = %+v", r)
	}
	huntScriptCandidate(f, "v3")
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || f.onDisk() != "v3" {
		t.Fatalf("setup: B not applied: %+v on disk %q", r, f.onDisk())
	}
	seen, _ := readSystemSeen(f.a.optDir)
	if !seen["stable"].Equal(pB.PromotedAt) {
		t.Fatalf("setup: watermark %v, want B's %v", seen["stable"], pB.PromotedAt)
	}

	// The attacker restores A's authentic wrapper at the channel key.
	_, etag, _ := f.store.Get(context.Background(), release.SystemPointerKey("router", "stable"))
	if _, err := f.store.Put(context.Background(), release.SystemPointerKey("router", "stable"), savedA, etag); err != nil {
		t.Fatal(err)
	}

	// The agent, now running v3, observes and ticks.
	os.Remove(systemRequestPath(f.a.dataDir))
	leg = huntLegFor(f, "v3")
	leg.observe(context.Background())
	// Both ticks: a scheduled A would download on the first and be asked
	// for on the second.
	leg.tick(context.Background(), leg.now())
	leg.tick(context.Background(), leg.now().Add(2*time.Second))
	if r := readHuntRequest(t, f.a.dataDir); r != nil && r.Version == "v2" {
		t.Errorf("H6-M11 agent: scheduled the replayed same-second promotion A (v2@%s) after accepting B (v3@%s); systemleg.go:117 rejects only strictly older",
			pA.PromotedAt.Format(time.RFC3339), pB.PromotedAt.Format(time.RFC3339))
	} else {
		// Make root's check reachable anyway: the request a uid-carlos
		// writer (or this agent) would leave.
		writeJSONDurable(systemRequestPath(f.a.dataDir), systemRequest{Version: "v2", PromotedAt: pA.PromotedAt, SeenAt: leg.now()}, 0o644)
		os.MkdirAll(filepath.Dir(systemCachePath(f.a.dataDir, "v2")), 0o755)
		os.WriteFile(systemCachePath(f.a.dataDir, "v2"), bodyA, 0o644)
	}
	huntScriptCandidate(f, "v2")
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	r := f.result()
	if onDisk := f.onDisk(); onDisk != "v3" || (r != nil && r.Version == "v2" && r.Outcome == systemOutcomeApplied) {
		t.Errorf("H6-M11 root: replayed superseded promotion A installed: result %+v, on disk %q (systemapply.go:423 rejects only strictly older PromotedAt)", r, onDisk)
	}
}
