package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// reuseFixture: h1 follows canary/x and serves v1. Then v2 is shipped as
// "new v2" while a stale copy of v2 ("old v2", from an earlier release under
// the same name that retention has since pruned) is already staged, and the
// channel moves to v2.
type reuseFixture struct {
	s    Store
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
	opt  string
	reg  *registry.Registry
}

func newReuseFixture(t *testing.T) reuseFixture {
	t.Helper()
	return newReuseFixtureAt(t, t.TempDir())
}

// newReuseFixtureAt is newReuseFixture with the opt dir given.
func newReuseFixtureAt(t *testing.T, opt string) reuseFixture {
	t.Helper()
	ctx := context.Background()
	f := reuseFixture{s: NewDirStore(t.TempDir()), opt: opt, reg: testRegistry(t)}
	f.priv, f.pub = testKeys(t)
	shipRelease(t, f.s, "bab", "myapp", "v1", adoptPlatform, []byte("v1"))
	if err := Promote(ctx, f.s, f.priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, f.reg, "h1.example.com", "myapp", "canary/x", false)
	if err := Pass(ctx, f.reg, f.s, f.pub, f.opt, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if v, _ := LiveVersion(f.opt, "h1.example.com"); v != "v1" {
		t.Fatalf("setup: live = %q, want v1", v)
	}
	if err := StageArtifact(f.opt, "bab", "v2", "myapp", []byte("old v2")); err != nil {
		t.Fatal(err)
	}
	shipRelease(t, f.s, "bab", "myapp", "v2", adoptPlatform, []byte("new v2"))
	if err := Promote(ctx, f.s, f.priv, "bab", "myapp", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f reuseFixture) pass(t *testing.T, opts ...PassOption) string {
	t.Helper()
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(context.Background(), f.reg, f.s, f.pub, f.opt, func(string) error { return nil }, opts...); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	return out.String()
}

func (f reuseFixture) stagedV2(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(VersionPath(f.opt, "bab", "v2", "myapp"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// assertRefused: h1 stays on v1, the stale copy is untouched, and the pass
// said why.
func (f reuseFixture) assertRefused(t *testing.T, out, why string) {
	t.Helper()
	if got := f.stagedV2(t); got != "old v2" {
		t.Fatalf("the referenced copy was overwritten: it now holds %q", got)
	}
	if v, _ := LiveVersion(f.opt, "h1.example.com"); v != "v1" {
		t.Fatalf("h1 live = %q, want v1: the reused name must not install", v)
	}
	if rt, _ := f.reg.Get("h1.example.com"); rt == nil || rt.Version != "v1" {
		t.Fatalf("h1 row = %+v, want Version v1", rt)
	}
	if !strings.Contains(out, why) {
		t.Fatalf("pass printed %q, want it to contain %q", out, why)
	}
}

// Spec §12 "Restage refusal": an unreferenced stale copy is restaged.
func TestUnreferencedStaleCopyIsRestaged(t *testing.T) {
	f := newReuseFixture(t)
	out := f.pass(t)
	if got := f.stagedV2(t); got != "new v2" {
		t.Fatalf("staged v2 = %q, want the canonical bytes", got)
	}
	if v, _ := LiveVersion(f.opt, "h1.example.com"); v != "v2" {
		t.Fatalf("h1 live = %q, want v2", v)
	}
	raw, _, err := f.s.Get(context.Background(), ManifestKey("bab", "myapp", "v2"))
	if err != nil {
		t.Fatal(err)
	}
	sib, err := os.ReadFile(StagedManifestPath(f.opt, "bab", "v2", "myapp"))
	if err != nil || !bytes.Equal(sib, raw) {
		t.Fatalf("sibling = %s, %v; want the canonical manifest bytes", sib, err)
	}
	if !strings.Contains(out, "restaging") {
		t.Fatalf("pass printed %q; want a line saying the copy was restaged", out)
	}
}

// A row's PrevVersion is a reference (spec §4.2's pin set).
func TestStaleCopyARegistryRowNamesIsNotOverwritten(t *testing.T) {
	f := newReuseFixture(t)
	// h2 is mid-provision, so no pass adopts it, but its row still names v2.
	if err := f.reg.Upsert(registry.Route{Host: "h2.example.com", Kind: "instance", App: "myapp", Channel: "canary/x", Status: "creating"}); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.SetVersions("h2.example.com", "v1", "v2"); err != nil {
		t.Fatal(err)
	}
	f.assertRefused(t, f.pass(t), ErrVersionReused.Error())
}

func TestStaleCopyALiveLinkNamesIsNotOverwritten(t *testing.T) {
	f := newReuseFixture(t)
	if err := PointLive(f.opt, "h2.example.com", "bab", "v2", "myapp"); err != nil {
		t.Fatal(err)
	}
	f.assertRefused(t, f.pass(t), ErrVersionReused.Error())
}

// A live link that reaches the stale copy through another link still refers
// to it: every hop of the chain is a reference.
func TestStaleCopyAChainedLiveLinkNamesIsNotOverwritten(t *testing.T) {
	f := newReuseFixture(t)
	current := filepath.Join(t.TempDir(), "operator-current")
	if err := os.Symlink(VersionPath(f.opt, "bab", "v2", "myapp"), current); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(current, LiveLink(f.opt, "h2.example.com")); err != nil {
		t.Fatal(err)
	}
	f.assertRefused(t, f.pass(t), ErrVersionReused.Error())
}

// GoodVersion and live generations arrive through a PinSource (plan 5).
func TestStaleCopyAPinSourceNamesIsNotOverwritten(t *testing.T) {
	f := newReuseFixture(t)
	src := PinSourceFunc(func(context.Context, string) (StagedPaths, error) {
		return StagedPaths{VersionPath(f.opt, "bab", "v2", "myapp"): true}, nil
	})
	f.assertRefused(t, f.pass(t, WithPinSource(src)), ErrVersionReused.Error())
}

// A generation running v2 on another host, as plan 5's agent records it.
func TestAGenerationsFileEntryProtectsAStagedCopy(t *testing.T) {
	f := newReuseFixture(t)
	if err := f.reg.Upsert(registry.Route{Host: "h2.example.com", Kind: "instance", App: "myapp", Channel: "canary/x", Status: "creating"}); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	if err := WriteGenerations(GenerationsPath(dataDir), Generations{Hosts: map[string][]string{"h2.example.com": {"v2"}}}); err != nil {
		t.Fatal(err)
	}
	f.assertRefused(t, f.pass(t, BakeDir(dataDir)), ErrVersionReused.Error())
}

// Review Focus 5: a generations file root cannot read is an incomplete pin
// set, and no restage happens that pass.
func TestAnUnreadableGenerationsFileNeverPermitsARestage(t *testing.T) {
	f := newReuseFixture(t)
	dataDir := t.TempDir()
	path := GenerationsPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema":1,"hosts":{"h2.exa`), 0o644); err != nil {
		t.Fatal(err)
	}
	f.assertRefused(t, f.pass(t, BakeDir(dataDir)), "what refers to it is unknown")
}

// Every box before plan 5: no file is no generations, and an unreferenced
// stale copy is restaged as usual.
func TestAnAbsentGenerationsFileIsNoGenerations(t *testing.T) {
	f := newReuseFixture(t)
	f.pass(t, BakeDir(t.TempDir()))
	if got := f.stagedV2(t); got != "new v2" {
		t.Fatalf("staged v2 = %q, want it restaged", got)
	}
}

func TestUnknownReferencesNeverPermitARestage(t *testing.T) {
	f := newReuseFixture(t)
	src := PinSourceFunc(func(context.Context, string) (StagedPaths, error) {
		return nil, errors.New("generation report unreadable")
	})
	f.assertRefused(t, f.pass(t, WithPinSource(src)), "what refers to it is unknown")
}

// Two hosts moving onto one stale build in one pass: restaged once, both move.
func TestOneRestageServesEveryHostInThePass(t *testing.T) {
	f := newReuseFixture(t)
	addRoute(t, f.reg, "h3.example.com", "myapp", "canary/x", false)
	out := f.pass(t)
	if n := strings.Count(out, "restaging"); n != 1 {
		t.Fatalf("restaged %d times, want once:\n%s", n, out)
	}
	for _, h := range []string{"h1.example.com", "h3.example.com"} {
		if v, _ := LiveVersion(f.opt, h); v != "v2" {
			t.Fatalf("%s live = %q, want v2", h, v)
		}
	}
}

// Unchanged behaviour: a reused copy that matches is not downloaded again.
func TestMatchingStagedCopyIsReusedWithoutADownload(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)
	shipRelease(t, s, "bab", "myapp", "v2", adoptPlatform, []byte("v2 bytes"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	if err := StageArtifact(opt, "bab", "v2", "myapp", []byte("v2 bytes")); err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1_600_000_000, 0)
	bin := VersionPath(opt, "bab", "v2", "myapp")
	if err := os.Chtimes(bin, old, old); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "h1.example.com", "myapp", "canary/x", false)
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if v, _ := LiveVersion(opt, "h1.example.com"); v != "v2" {
		t.Fatalf("live = %q, want v2", v)
	}
	if info, err := os.Stat(bin); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("the matching copy was rewritten (mtime %v, %v)", info.ModTime(), err)
	}
}

// Review Focus 3: when the bucket cannot answer for the manifest, a staged
// copy keeps today's answer. It is used, never restaged, and nothing claims a
// mismatch the box could not establish.
func TestUnreadableManifestKeepsTodaysAnswerForAStagedCopy(t *testing.T) {
	dir := t.TempDir()
	s := NewDirStore(dir)
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)
	shipRelease(t, s, "bab", "myapp", "v2", adoptPlatform, []byte("new v2"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	if err := StageArtifact(opt, "bab", "v2", "myapp", []byte("old v2")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(ManifestKey("bab", "myapp", "v2")))); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "h1.example.com", "myapp", "canary/x", false)
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
			t.Fatal(err)
		}
	})
	if v, _ := LiveVersion(opt, "h1.example.com"); v != "v2" {
		t.Fatalf("live = %q, want v2 (today's answer)", v)
	}
	b, _ := os.ReadFile(VersionPath(opt, "bab", "v2", "myapp"))
	if string(b) != "old v2" {
		t.Fatalf("staged v2 = %q: nothing may be restaged from a manifest the box could not read", b)
	}
	if strings.Contains(out.String(), "restaging") || strings.Contains(out.String(), ErrVersionReused.Error()) {
		t.Fatalf("pass claimed a mismatch it could not establish:\n%s", out.String())
	}
}

// The held stage has no registry rows, generations file or pin source in hand,
// so it cannot know what refers to a staged copy. A copy that differs from its
// release is refused and left as it was; only a full pass restages it.
func TestStageHeldNeverRestagesADifferingCopy(t *testing.T) {
	ctx, s, opt := heldFixture(t)
	if err := StageArtifact(opt, "bab", "v1", "console", []byte("old v1")); err != nil {
		t.Fatal(err)
	}
	m, err := StageHeld(ctx, s, heldPub, nr(t), opt, heldRoute(), "v1")
	if err == nil || m != nil {
		t.Fatalf("StageHeld = %+v, %v; want a refusal", m, err)
	}
	if !strings.Contains(err.Error(), "what refers to it is unknown") {
		t.Fatalf("error = %q, want it to say what refers to the copy is unknown", err)
	}
	b, rerr := os.ReadFile(VersionPath(opt, "bab", "v1", "console"))
	if rerr != nil || string(b) != "old v1" {
		t.Fatalf("staged v1 = %q, %v; want it untouched", b, rerr)
	}
}

// Astra r3 N4, ruling R19 item 5: the opt dir is itself a symlink
// (/opt/carlos -> /srv/carlos), and live/h2 reaches the stale v2 through two
// relative hops: live/h2 -> ../current, current -> versions/v2/bab/myapp.
// The hops resolve under the real dir. The pass now refuses the symlinked
// opt directory before writing its bake clock, preserving the staged copy.
func TestStaleCopyTwoRelativeHopsUnderASymlinkedOptDirNameIsNotOverwritten(t *testing.T) {
	real := t.TempDir()
	opt := filepath.Join(t.TempDir(), "opt")
	if err := os.Symlink(real, opt); err != nil {
		t.Fatal(err)
	}
	f := newReuseFixtureAt(t, real)
	f.opt = opt
	rel, err := filepath.Rel(opt, VersionPath(opt, "bab", "v2", "myapp"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, filepath.Join(opt, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "current"), LiveLink(opt, "h2.example.com")); err != nil {
		t.Fatal(err)
	}
	pins, err := BoxPins(opt, nil)
	if err != nil {
		t.Fatalf("BoxPins: %v", err)
	}
	if pins.Has(VersionPath(opt, "bab", "v2", "myapp")) {
		t.Fatalf("setup: BoxPins = %v already names the copy lexically; the test would not exercise the real-path check", pins)
	}
	err = Pass(context.Background(), f.reg, f.s, f.pub, f.opt, func(string) error { return nil })
	if err == nil {
		t.Fatal("pass accepted a symlinked opt directory")
	}
	f.opt = real
	f.assertRefused(t, err.Error(), "record bake clock")
}

// sleeperRow is a held sleeper of app the pass does not adopt (mid
// provision), whose only reference to its builds is its settings and build
// state copy: no Version, PrevVersion, GoodVersion, live link or generation.
func (f reuseFixture) sleeperRow(t *testing.T, host, app string, u UpdateSettings, bs BuildStateCopy) {
	t.Helper()
	if err := f.reg.Upsert(registry.Route{Host: host, Kind: "instance", App: app, Channel: "canary/x", Status: "creating",
		Hibernate: true, Socket: "/run/carlos/" + host + ".sock"}); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.SetUpdateSettings(host, u.Column()); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.SetBuildState(host, bs.Column()); err != nil {
		t.Fatal(err)
	}
}

// Astra round 1 finding 2 (§4.1 retained identity): a sleeper last ran v2,
// then received cold installs of later builds, so only its build state names
// v2. Another instance adopting a promoted reuse of the name v2 must not
// replace that copy (executable and sibling): the restaging pin set holds
// every build a settings pin, a last_executed or a resolved T names.
func TestStaleCopyABuildStateOrPinNamesIsNotOverwritten(t *testing.T) {
	manual := UpdateSettings{Updates: UpdatesManual, Channel: "canary/x"}
	pinned := UpdateSettings{Updates: UpdatesAuto, Channel: "canary/x", Pin: "v2"}
	for name, c := range map[string]struct {
		u  UpdateSettings
		bs BuildStateCopy
	}{
		"last_executed": {manual, BuildStateCopy{Known: true, Replica: true, State: &BuildState{LastExecuted: "v2"}}},
		"resolved T":    {manual, BuildStateCopy{Known: true, Replica: true, State: &BuildState{LastExecuted: "v1", Resolved: &ResolvedRequest{ID: 3, Target: "v2"}}}},
		"pin":           {pinned, BuildStateCopy{Known: true, Replica: true, State: &BuildState{LastExecuted: "v1"}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReuseFixture(t)
			sib, err := os.ReadFile(StagedManifestPath(f.opt, "bab", "v2", "myapp"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			f.sleeperRow(t, "h2.example.com", "myapp", c.u, c.bs)
			f.assertRefused(t, f.pass(t), ErrVersionReused.Error())
			if now, _ := os.ReadFile(StagedManifestPath(f.opt, "bab", "v2", "myapp")); !bytes.Equal(now, sib) {
				t.Fatalf("the referenced copy's sibling was replaced: %q, was %q", now, sib)
			}
		})
	}
}

// Finding 2's completeness half: a held row of the same app whose copy cannot
// be read completely (never read, or its last refresh failed) refuses the
// restage, since its last_executed may be the reused name. A row of another
// app with the same problem does not block this one.
func TestAnIncompleteBuildStateRefusesARestageOnlyForItsApp(t *testing.T) {
	manual := UpdateSettings{Updates: UpdatesManual, Channel: "canary/x"}
	for name, bs := range map[string]BuildStateCopy{
		"never read":     {},
		"refresh failed": {Known: true, Replica: true, ReadErr: "s3: timeout", State: &BuildState{LastExecuted: "v1"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReuseFixture(t)
			f.sleeperRow(t, "h2.example.com", "myapp", manual, bs)
			f.assertRefused(t, f.pass(t), "what refers to it is unknown")
		})
		t.Run(name+", another app", func(t *testing.T) {
			f := newReuseFixture(t)
			f.sleeperRow(t, "h3.example.com", "otherapp", manual, bs)
			f.pass(t)
			if got := f.stagedV2(t); got != "new v2" {
				t.Fatalf("staged v2 = %q: another app's unreadable build state blocked this app's restage", got)
			}
		})
	}
}
