package release

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// DR-1 (2026-11-07 dev rehearsal): a box that served a host once keeps the
// host's live link after the row goes (an HA host moving to another box).
// When the host comes back the row is minted again with no Version, the
// link already names the channel head, and the pass's up-to-date return
// left the row unstamped for good. The rollout planner refuses a wake for a
// row with no installed build, so the host could never wake on that box
// again. Such a row takes the whole install, gates included, and is stamped.
func remintedRow(t *testing.T) *matFixture {
	t.Helper()
	env := newMatFixture(t)
	ctx := context.Background()
	shipRelease(t, env.store, "bab", "matapp", "abc1234", adoptPlatform, []byte("ha build"))
	if err := Promote(ctx, env.store, env.priv, "bab", "matapp", "canary/dev", "abc1234"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	addRoute(t, env.reg, "mat.test", "matapp", "canary/dev", true)
	if err := MaterializeHost(ctx, env.reg, env.store, env.pub, env.optDir, env.dataDir, "mat.test"); err != nil {
		t.Fatalf("first MaterializeHost: %v", err)
	}
	if rt := mustRow(t, env, "mat.test"); rt.Version != "abc1234" {
		t.Fatalf("first install: row = %+v; want Version abc1234", rt)
	}
	// The host leaves this box (its row goes, its link stays) and comes back.
	if err := env.reg.Delete("mat.test"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	addRoute(t, env.reg, "mat.test", "matapp", "canary/dev", true)
	if v, _ := LiveVersion(env.optDir, "mat.test"); v != "abc1234" {
		t.Fatalf("live = %q, want the link left at abc1234", v)
	}
	return env
}

func TestMaterializeHostStampsARemintedRowWhoseLinkWasLeft(t *testing.T) {
	env := remintedRow(t)
	if err := MaterializeHost(context.Background(), env.reg, env.store, env.pub, env.optDir, env.dataDir, "mat.test"); err != nil {
		t.Fatalf("MaterializeHost: %v", err)
	}
	if rt := mustRow(t, env, "mat.test"); rt.Version != "abc1234" {
		t.Fatalf("row = %+v; want Version abc1234", rt)
	}
}

func TestPassStampsARemintedRowWhoseLinkWasLeft(t *testing.T) {
	env := remintedRow(t)
	if err := Pass(context.Background(), env.reg, env.store, env.pub, env.optDir, nil, BakeDir(env.dataDir)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if rt := mustRow(t, env, "mat.test"); rt.Version != "abc1234" {
		t.Fatalf("row = %+v; want Version abc1234", rt)
	}
}

// Astra R1 #1: a left link is no evidence its build was admitted. A build
// this box refused (its rollback could not move the link off it) stays
// refused when the row comes back: the install's gates still run.
func TestARemintedRowOnARefusedLeftLinkStaysUnstamped(t *testing.T) {
	env := remintedRow(t)
	ptr, err := Channel(context.Background(), env.store, env.pub, "bab", "matapp", "canary/dev")
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRefusal(env.dataDir, Refusal{Host: "mat.test", App: "matapp", Version: ptr.Version,
		PointerPromotedAt: ptr.PromotedAt, RefusedAt: time.Now().UTC(), Reason: "exited: status=2",
		RecoveryError: "could not roll the symlink back"}); err != nil {
		t.Fatal(err)
	}
	if err := Pass(context.Background(), env.reg, env.store, env.pub, env.optDir, nil, BakeDir(env.dataDir)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if rt := mustRow(t, env, "mat.test"); rt.Version != "" {
		t.Fatalf("row = %+v; a refused build was stamped from its left link", rt)
	}
}

func mustRow(t *testing.T, env *matFixture, host string) registry.Route {
	t.Helper()
	rt, err := env.reg.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("Get %s: %+v, %v", host, rt, err)
	}
	return *rt
}

// Astra R2 #1: the repair judges the candidate's program on the history
// alone. A link left by another app's row under the same version name must
// not seed the history with the candidate itself: history [A], candidate B
// with no --program-change, so B is refused and the row stays unstamped.
func TestARemintedRowCannotSeedItsOwnProgramHistory(t *testing.T) {
	env := newMatFixture(t)
	ctx := context.Background()
	host := "mat.test"
	progA, progB := tinyProgram(t, "example.com/a"), tinyProgram(t, "example.com/b")
	shipRelease(t, env.store, "bab", "matapp", "v1", adoptPlatform, progB)
	if err := Promote(ctx, env.store, env.priv, "bab", "matapp", "canary/dev", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := StageArtifact(env.optDir, "bab", "v1", "otherapp", progA); err != nil {
		t.Fatal(err)
	}
	if err := PointLive(env.optDir, host, "bab", "v1", "otherapp"); err != nil {
		t.Fatal(err)
	}
	if err := RecordProgram(env.dataDir, host, "example.com/a"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, env.reg, host, "matapp", "canary/dev", true)
	if err := Pass(ctx, env.reg, env.store, env.pub, env.optDir, nil, BakeDir(env.dataDir)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if rt := mustRow(t, env, host); rt.Version != "" {
		t.Fatalf("row = %+v; a wrong program was stamped on its own say-so", rt)
	}
	if target, _ := os.Readlink(LiveLink(env.optDir, host)); target != VersionPath(env.optDir, "bab", "v1", "otherapp") {
		t.Fatalf("link = %q; the refused candidate was pointed live", target)
	}
}

// Astra R2 #2: the repair keeps the row's install history.
func TestARemintedRowsRepairKeepsItsPrevVersion(t *testing.T) {
	env := remintedRow(t)
	if err := env.reg.SetVersions("mat.test", "", "v0"); err != nil {
		t.Fatal(err)
	}
	if err := Pass(context.Background(), env.reg, env.store, env.pub, env.optDir, nil, BakeDir(env.dataDir)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if rt := mustRow(t, env, "mat.test"); rt.Version != "abc1234" || rt.PrevVersion != "v0" {
		t.Fatalf("row = %s/%s; want abc1234 over v0", rt.Version, rt.PrevVersion)
	}
}

// Astra R2 #2: rows the planner does not wake keep the up-to-date return,
// so nothing restarts them: a named unit, and an awake (non-hibernating)
// exec instance.
func TestUnstampedRowsThePlannerDoesNotWakeAreLeftAlone(t *testing.T) {
	for name, edit := range map[string]func(*registry.Route){
		"named unit":  func(r *registry.Route) { r.Unit = "matapp.service" },
		"awake exec":  func(r *registry.Route) { r.Hibernate = false },
		"unit backed": func(r *registry.Route) { r.Backing = registry.BackingUnit },
	} {
		t.Run(name, func(t *testing.T) {
			env := remintedRow(t)
			rt := mustRow(t, env, "mat.test")
			edit(&rt)
			if err := env.reg.Upsert(rt); err != nil {
				t.Fatal(err)
			}
			restart := func(h string) error { t.Fatalf("restart consulted for %s", h); return nil }
			if err := Pass(context.Background(), env.reg, env.store, env.pub, env.optDir, restart, BakeDir(env.dataDir)); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if rt := mustRow(t, env, "mat.test"); rt.Version != "" {
				t.Fatalf("row = %+v; want it left unstamped", rt)
			}
		})
	}
}

// Astra R3 P2: a retained link is no exemption from the proof gate. The
// app requires a proof, the row is unstamped and hibernating, its left link
// names the selected build, and there is neither a proof nor a healthy run
// of it here: the row stays unstamped and nothing restarts.
func TestARemintedRowNeedsItsProof(t *testing.T) {
	e := newProofEnv(t)
	e.requireDev(t)
	if err := StageArtifact(e.opt, "bab", "new", "console", []byte("bad build")); err != nil {
		t.Fatal(err)
	}
	if err := PointLive(e.opt, proofHost, "bab", "new", "console"); err != nil {
		t.Fatal(err)
	}
	if err := e.reg.Delete(proofHost); err != nil {
		t.Fatal(err)
	}
	addRoute(t, e.reg, proofHost, "console", "canary/x", true)
	out := e.passWith(t, e.store, func(h string) error { t.Fatalf("restart consulted for %s", h); return nil })
	if rt, _ := e.reg.Get(proofHost); rt == nil || rt.Version != "" {
		t.Fatalf("row = %+v; an unproven left build was stamped", rt)
	}
	if !strings.Contains(out, "is not proven on dev") {
		t.Fatalf("printed %q, want the not-proven line", out)
	}
}
