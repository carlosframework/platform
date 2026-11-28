package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The replay floor (hunt H6-M11, fix round 1), on the helper both halves of
// the box call: a strictly later stamp, or the admitted pointer itself read
// again, and nothing else. History plays no part: Astra's case (v1 listing
// v2, then v2 listing v1 and v2, in one second) would have let the saved v1
// back in.
func TestSystemSeenAdmitsOnlyANewerStampOrTheAdmittedPointer(t *testing.T) {
	at := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	ptr := func(version string, promoted time.Time, history ...string) *release.SystemPointer {
		p := &release.SystemPointer{Channel: "stable", Current: release.SystemRelease{Version: version}, PromotedAt: promoted}
		for _, h := range history {
			p.History = append(p.History, release.SystemRelease{Version: h})
		}
		return p
	}
	admitted := ptr("v2", at, "v1", "v2")
	floor := systemFloor{"stable": {PromotedAt: at, Pointer: release.SystemPointerIdentity(admitted)}}
	fenced := *admitted
	fenced.CancellationID = "c-1"
	cases := []struct {
		name  string
		floor systemFloor
		p     *release.SystemPointer
		want  bool
	}{
		{"no entry for the channel admits the first pointer", systemFloor{}, ptr("v2", at, "v1"), true},
		{"strictly later is news", floor, ptr("v4", at.Add(time.Second), "v2"), true},
		{"strictly later is news whatever it lists", floor, ptr("v1", at.Add(time.Second)), true},
		{"older is a replay", floor, ptr("v4", at.Add(-time.Second), "v2"), false},
		{"same second, the admitted pointer again (a retry)", floor, ptr("v2", at, "v1", "v2"), true},
		{"same second, the admitted pointer marked as a fence is another pointer", floor, &fenced, false},
		{"same second, a saved v1 listing the admitted v2 (Astra P1-1)", floor, ptr("v1", at, "v2"), false},
		{"same second, the admitted version in another pointer", floor, ptr("v2", at, "v1"), false},
		{"same second, a stranger", floor, ptr("v9", at), false},
		{"same second with no identity recorded admits nothing (Astra round 2)", systemFloor{"stable": {PromotedAt: at}}, ptr("v1", at), false},
		{"another channel's entry is not this channel's", systemFloor{"canary": {PromotedAt: at.Add(time.Hour), Pointer: "x"}}, ptr("v2", at), true},
	}
	for _, c := range cases {
		if got := systemSeenAdmits(c.floor, "stable", c.p); got != c.want {
			t.Errorf("%s: admits = %v, want %v", c.name, got, c.want)
		}
	}
}

// Real publications (Astra P1-2): promotes, an immediate RollbackSystem and
// another promote of one channel, as fast as they can be written. Each is
// stamped strictly after the head it replaced, so a box that follows every
// one of them in turn admits each, and none of the earlier pointers, put
// back afterwards, is admitted again.
func TestSystemRollbackInTheSameSecondIsFollowedAndNothingReplays(t *testing.T) {
	ctx := context.Background()
	f := newLegFixture(t, "stable", "v1")
	read := func() (*release.SystemPointer, []byte) {
		t.Helper()
		p, _, err := release.GetSystemPointer(ctx, f.store, f.leg.pub, release.SystemComponentRouter, "stable")
		if err != nil {
			t.Fatal(err)
		}
		raw, _, err := f.store.Get(ctx, release.SystemPointerKey(release.SystemComponentRouter, "stable"))
		if err != nil {
			t.Fatal(err)
		}
		return p, raw
	}
	floor := systemFloor{}
	var followed []*release.SystemPointer
	follow := func(what string) {
		t.Helper()
		p, _ := read()
		if !systemSeenAdmits(floor, "stable", p) {
			t.Fatalf("%s (%s promoted %s) refused by the floor", what, p.Current.Version, p.PromotedAt)
		}
		floor["stable"] = systemFloorEntry{PromotedAt: p.PromotedAt, Pointer: release.SystemPointerIdentity(p)}
		followed = append(followed, p)
	}
	f.promote("v1", []byte("one"), 0)
	follow("first promote")
	f.promote("v2", []byte("two"), 0)
	follow("promote")
	if _, err := release.RollbackSystem(ctx, f.store, release.RootSigner(f.priv), release.SystemComponentRouter, "stable", release.SystemPromoteOptions{}); err != nil {
		t.Fatalf("RollbackSystem right after the promote: %v", err)
	}
	follow("rollback")
	if p := followed[len(followed)-1]; p.Current.Version != "v1" {
		t.Fatalf("rollback names %s, want v1", p.Current.Version)
	}
	f.promote("v3", []byte("three"), 0)
	follow("promote after the rollback")
	// A cancelled activation (P2-3): its fence restores v3 under a stamp
	// of its own, strictly later, and is followed like any other head.
	prepared, err := release.PrepareSystemPromotion(ctx, f.store, release.RootSigner(f.priv), release.SystemComponentRouter, "stable",
		release.SystemRelease{Version: "v4", Artifacts: map[string]release.SystemArtifact{
			"linux-arm64": {Key: release.SystemArtifactKey("v4", "linux-arm64"), SHA256: strings.Repeat("ab", 32)}}}, release.SystemPromoteOptions{}, "act-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := release.CancelSystemPublication(ctx, f.store, release.RootSigner(f.priv), prepared); err != nil {
		t.Fatal(err)
	}
	follow("cancellation fence")
	if p := followed[len(followed)-1]; p.CancellationID != "act-1" || p.Current.Version != "v3" {
		t.Fatalf("fence names %s (cancellation %q)", p.Current.Version, p.CancellationID)
	}
	f.promote("v5", []byte("five"), 0)
	follow("promote after the cancellation")
	for i := 1; i < len(followed); i++ {
		if !followed[i].PromotedAt.After(followed[i-1].PromotedAt) {
			t.Fatalf("write %d stamped %s, not after %s", i, followed[i].PromotedAt, followed[i-1].PromotedAt)
		}
	}
	for i, p := range followed[:len(followed)-1] {
		if systemSeenAdmits(floor, "stable", p) {
			t.Fatalf("write %d (%s promoted %s) replays past the floor", i, p.Current.Version, p.PromotedAt)
		}
	}
}

func writeFloorFixture(t *testing.T, optDir string, floor systemFloor) {
	t.Helper()
	os.MkdirAll(systemRootDir(optDir), 0o755)
	if err := writeJSONDurable(filepath.Join(systemRootDir(optDir), "floor.json"), floor, 0o644); err != nil {
		t.Fatal(err)
	}
}

// pointerID is the identity of the pointer the fixture's channel names now.
func pointerID(t *testing.T, a *systemApplier) string {
	t.Helper()
	p, err := a.verifyPointer(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return release.SystemPointerIdentity(p)
}

// A genuine next promotion, stamped strictly after the watermark, still
// passes the floor and is installed; both halves of the watermark advance.
func TestApplyStrictlyLaterPromotionPassesTheFloor(t *testing.T) {
	f, req := applyHappy(t)
	writeFloorFixture(t, f.a.optDir, systemFloor{"stable": {PromotedAt: req.PromotedAt.Add(-time.Second), Pointer: "an-older-pointer"}})
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || f.onDisk() != "v2" {
		t.Fatalf("result %+v, on disk %q", r, f.onDisk())
	}
	floor, _ := readSystemFloor(f.a.optDir)
	seen, _ := readSystemSeen(f.a.optDir)
	if want := pointerID(t, f.a); !floor["stable"].PromotedAt.Equal(req.PromotedAt) || floor["stable"].Pointer != want || !seen["stable"].Equal(req.PromotedAt) {
		t.Fatalf("floor = %+v, seen.json %v, want %v / %v", floor["stable"], seen["stable"], req.PromotedAt, want)
	}
}

// Root's half of H6-M11 without racing a second boundary: the watermark
// says a different pointer was admitted at this exact stamp, so this one is
// a replay, and is refused with the box as it was. The admitted pointer
// itself at the same stamp is the retry the spec allows.
func TestApplySameSecondSupersededPromotionIsRefusedButARetryProceeds(t *testing.T) {
	f, req := applyHappy(t)
	writeFloorFixture(t, f.a.optDir, systemFloor{"stable": {PromotedAt: req.PromotedAt, Pointer: "another-pointer"}})
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	r := f.result()
	if r == nil || r.Outcome != systemOutcomeRefused || !strings.Contains(r.Reason, "replay") || f.onDisk() != "v1" {
		t.Fatalf("result %+v, on disk %q", r, f.onDisk())
	}
	if floor, _ := readSystemFloor(f.a.optDir); floor["stable"].Pointer != "another-pointer" {
		t.Fatalf("a refused replay moved the watermark: %v", floor)
	}
	writeFloorFixture(t, f.a.optDir, systemFloor{"stable": {PromotedAt: req.PromotedAt, Pointer: pointerID(t, f.a)}})
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || f.onDisk() != "v2" {
		t.Fatalf("retry of the admitted promote: result %+v, on disk %q", r, f.onDisk())
	}
}

// Root's half of H6-M12 as an outcome: a request that says no-op for a build
// this box is not on is deferred, not noted and not installed; the agent's
// own install request for the same tuple then goes through.
func TestApplyNoOpRequestForAnotherBuildIsDeferredNotNoted(t *testing.T) {
	f, req := applyHappy(t)
	forged := req
	forged.NoOp = true
	if err := writeJSONDurable(systemRequestPath(f.a.dataDir), forged, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeDeferred || !r.matches("stable", "v2", req.PromotedAt) || f.onDisk() != "v1" {
		t.Fatalf("result %+v, on disk %q", r, f.onDisk())
	}
	if _, err := os.Stat(f.a.stagingDir()); err == nil {
		t.Fatal("a no-op request staged a candidate")
	}
	if err := writeJSONDurable(systemRequestPath(f.a.dataDir), req, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if r := f.result(); r == nil || r.Outcome != systemOutcomeApplied || f.onDisk() != "v2" {
		t.Fatalf("install request: result %+v, on disk %q", r, f.onDisk())
	}
}

// The agent's half of H6-M11 without racing a second boundary: root's
// watermark names another pointer at this pointer's exact stamp, so the
// agent schedules nothing for it; with this pointer recorded it is a retry
// and is requested.
func TestSystemLegSkipsASameSecondSupersededPromotion(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	f.promote("v2", []byte("x"), 0)
	p, _, err := release.GetSystemPointer(context.Background(), f.store, f.leg.pub, release.SystemComponentRouter, "stable")
	if err != nil {
		t.Fatal(err)
	}
	writeFloorFixture(t, f.opt, systemFloor{"stable": {PromotedAt: p.PromotedAt, Pointer: "another-pointer"}})
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now)
	if f.leg.pending != nil {
		t.Fatalf("scheduled a same-second superseded promotion: %+v", f.leg.pending)
	}
	if _, err := f.marker(); err == nil {
		t.Fatal("requested a pointer root would refuse as a replay")
	}
	writeFloorFixture(t, f.opt, systemFloor{"stable": {PromotedAt: p.PromotedAt, Pointer: release.SystemPointerIdentity(p)}})
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now) // downloads; asking root waits a tick
	if r := f.request(); r != nil {
		t.Fatalf("asked root on the download's tick: %+v", r)
	}
	f.leg.tick(context.Background(), f.now.Add(2*time.Second))
	if r := f.request(); r == nil || r.Version != "v2" || r.NoOp {
		t.Fatalf("retry of the admitted promote not requested: %+v", r)
	}
}
