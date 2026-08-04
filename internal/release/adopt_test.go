package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func testRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	return reg
}

func addRoute(t *testing.T, reg *registry.Registry, host, app, channel string, hibernate bool) {
	t.Helper()
	if err := reg.Upsert(registry.Route{
		Host: host, Kind: "instance", App: app, Channel: channel, Hibernate: hibernate,
	}); err != nil {
		t.Fatalf("upsert %s: %v", host, err)
	}
}

func TestPassRepointsAwakeAndHibernating(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	// canary/* has no bake window, so the pass applies immediately.
	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	addRoute(t, reg, "awake.example.com", "myapp", "canary/x", false)
	addRoute(t, reg, "sleepy.example.com", "myapp", "canary/x", true)

	var restarted []string
	restart := func(host string) error { restarted = append(restarted, host); return nil }
	if err := Pass(ctx, reg, s, pub, opt, restart); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	for _, host := range []string{"awake.example.com", "sleepy.example.com"} {
		if v, _ := LiveVersion(opt, host); v != "v1" {
			t.Fatalf("%s live = %q, want v1", host, v)
		}
		rt, err := reg.Get(host)
		if err != nil || rt == nil || rt.Version != "v1" {
			t.Fatalf("%s registry version = %+v, %v", host, rt, err)
		}
	}
	// Only the awake host was restarted; the hibernating host is NEVER woken
	// — its next wake execs the new binary via the live symlink.
	if len(restarted) != 1 || restarted[0] != "awake.example.com" {
		t.Fatalf("restarted = %v, want only awake.example.com", restarted)
	}
	// The staged artifact matches the shipped bytes (sha256-gated download).
	body, err := os.ReadFile(VersionPath(opt, "bab", "v1", "myapp"))
	if err != nil || string(body) != "build one" {
		t.Fatalf("staged bytes = %q, %v", body, err)
	}
}

// TestPassBakeDirMovesTheClock proves the BakeDir option's whole point
// (issue #13): the bake clock lands under the given dir, not optDir's
// legacy /opt-dir location.
func TestPassBakeDirMovesTheClock(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	bakeDir := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	addRoute(t, reg, "awake.example.com", "myapp", "canary/x", false)

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }, BakeDir(bakeDir)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bakeDir, "channel-first-seen.json")); err != nil {
		t.Fatalf("BakeDir option did not land the clock in bakeDir: %v", err)
	}
	if _, err := os.Stat(FirstSeenPath(opt)); !os.IsNotExist(err) {
		t.Fatalf("bake clock also written to the legacy opt dir despite BakeDir (stat err %v)", err)
	}
}

// TestPassMigratesBakeClockDurably proves the migration off the legacy path
// completes in ONE pass even when nothing new was observed (2026-08-03
// review, IMPORTANT): Save is changed-gated, so with the head already
// recorded in the legacy clock, Observe reports no change this pass and the
// ordinary "tick and save" path would never write the new location — a box
// could run for days with the new path absent, and deleting the legacy file
// in that window would silently reset the channel's bake window. The legacy
// clock here already has this exact head, so the ONLY way the new path ends
// up populated is the migration forcing its own first Save.
func TestPassMigratesBakeClockDurably(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	bakeDir := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	addRoute(t, reg, "awake.example.com", "myapp", "canary/x", false)

	legacy := LoadFirstSeen(FirstSeenPath(opt))
	legacy.Observe("bab", "myapp", "canary/x", "v1", time.Now())
	if err := legacy.Save(); err != nil {
		t.Fatalf("seed legacy clock: %v", err)
	}

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }, BakeDir(bakeDir)); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	st := LoadFirstSeen(filepath.Join(bakeDir, "channel-first-seen.json"))
	if _, ok := st.EligibleAt("bab", "myapp", "canary/x", "v1", DefaultHolds); !ok {
		t.Fatal("migrated content did not land in the new path after one pass with no new head observed")
	}
}

func TestPassPoisonedBuildSkipsRemainingHosts(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	// Both hosts start on v1 (staged locally), channel head moves to v2.
	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("good"))
	shipRelease(t, s, "bab", "myapp", "v2", adoptPlatform, []byte("bad"))
	if err := StageArtifact(opt, "bab", "v1", "myapp", []byte("good")); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"a.example.com", "b.example.com"} {
		addRoute(t, reg, h, "myapp", "canary/x", false)
		if err := PointLive(opt, h, "bab", "v1", "myapp"); err != nil {
			t.Fatal(err)
		}
	}
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v2"); err != nil {
		t.Fatalf("Promote v2: %v", err)
	}

	// v2 fails its restart on the first host — it must be poisoned for the
	// rest of the pass, never cycling every host in turn.
	var calls int
	restart := func(host string) error { calls++; return errors.New("unit failed") }
	if err := Pass(ctx, reg, s, pub, opt, restart); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls != 1 {
		t.Fatalf("restart called %d times, want 1 (poisoned build must not bounce every host)", calls)
	}
	// The failed host was rolled back to what it ran; the second never moved.
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if v, _ := LiveVersion(opt, h); v != "v1" {
			t.Fatalf("%s live = %q, want v1", h, v)
		}
	}
}

func TestPassStableHeldByBakeWindow(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	// The app is DECLARED production (2026-08-04 spec §2): the window is no
	// longer unconditional — it is what the flag buys.
	if err := SetProduction(ctx, s, priv, "bab", "myapp", true, "test"); err != nil {
		t.Fatalf("SetProduction: %v", err)
	}
	addRoute(t, reg, "h.example.com", "myapp", "", false) // "" = stable

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	// A brand-new stable head is inside its 72h supply-chain window: the
	// clock started this pass, nothing installs.
	if v, _ := LiveVersion(opt, "h.example.com"); v != "" {
		t.Fatalf("live = %q, want unmoved (bake hold)", v)
	}
	// The pass persisted the first sighting so the window is measured from
	// the box's own clock.
	st := LoadFirstSeen(FirstSeenPath(opt))
	if _, ok := st.EligibleAt("bab", "myapp", "stable", "v1", DefaultHolds); !ok {
		t.Fatalf("Pass did not tick the first-seen clock")
	}
}

func TestPassSkipsUnadoptableRoutes(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	// A static route, an app-less instance, and a mid-provision instance:
	// none may be moved by an adoption pass.
	if err := reg.Upsert(registry.Route{Host: "site.example.com", Kind: "static", App: "myapp", Channel: "canary/x"}); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "noapp.example.com", "", "canary/x", false)
	if err := reg.Upsert(registry.Route{Host: "prov.example.com", Kind: "instance", App: "myapp", Channel: "canary/x", Status: "creating"}); err != nil {
		t.Fatal(err)
	}
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	for _, h := range []string{"site.example.com", "noapp.example.com", "prov.example.com"} {
		if v, _ := LiveVersion(opt, h); v != "" {
			t.Fatalf("%s was moved (%q) but is not adoptable", h, v)
		}
	}
}

// TestPassSkipsPlatformMintedRoutes: a platform domain is an ALIAS for an
// app's canonical route, not a lifecycle host of its own. Adopting one would
// stage a second copy of the artifacts, mint a live/<alias> symlink no unit
// ever execs, try-restart a carlos-app@<alias> unit that doesn't exist, and
// stamp Version onto a row the console then renders as if it were a real
// instance. The canonical route it aliases is adopted normally — that IS the
// deploy.
func TestPassSkipsPlatformMintedRoutes(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	// The canonical route and its platform alias, identical but for the flag.
	addRoute(t, reg, "myapp.example.com", "myapp", "canary/x", false)
	if err := reg.Upsert(registry.Route{Host: "myapp.bab.oncarlos.test", Kind: "instance",
		App: "myapp", Channel: "canary/x", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	var restarted []string
	if err := Pass(ctx, reg, s, pub, opt, func(h string) error {
		restarted = append(restarted, h)
		return nil
	}); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if v, _ := LiveVersion(opt, "myapp.bab.oncarlos.test"); v != "" {
		t.Errorf("platform alias was adopted (live = %q) — aliases are not lifecycle hosts", v)
	}
	for _, h := range restarted {
		if h == "myapp.bab.oncarlos.test" {
			t.Error("adopt try-restarted a platform alias's nonexistent unit")
		}
	}
	if rt, _ := reg.Get("myapp.bab.oncarlos.test"); rt != nil && rt.Version != "" {
		t.Errorf("adopt stamped Version %q onto a platform alias row", rt.Version)
	}
	// The canonical route still adopts: the alias must not have stolen its
	// pass (canaries bypass bake, so this lands immediately).
	if v, _ := LiveVersion(opt, "myapp.example.com"); v != "v1" {
		t.Errorf("canonical route live = %q, want v1 — skipping aliases must not skip real hosts", v)
	}
}

// The test that proves per-account app names actually work end to end: two
// routes, the SAME app name, different accounts, different channel pointers.
// Each host must adopt its own account's version. Before accounts, adopt
// grouped by (app, channel) and would have installed one of them on both.
func TestPassResolvesPerAccount(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "blog", "v1", adoptPlatform, []byte("ops build"))
	shipRelease(t, s, "kqmv", "blog", "v2", adoptPlatform, []byte("kass build"))
	if err := Promote(ctx, s, priv, "bab", "blog", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := Promote(ctx, s, priv, "kqmv", "blog", "canary/x", "v2"); err != nil {
		t.Fatal(err)
	}
	for _, rt := range []registry.Route{
		{Host: "ops.example.com", Kind: "instance", App: "blog", Channel: "canary/x", Account: "bab", Status: "ready"},
		{Host: "kass.example.com", Kind: "instance", App: "blog", Channel: "canary/x", Account: "kqmv", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	for host, want := range map[string]string{
		"ops.example.com":  "v1",
		"kass.example.com": "v2",
	} {
		if got, _ := LiveVersion(opt, host); got != want {
			t.Errorf("%s live = %q, want %q — each account follows its OWN pointer", host, got, want)
		}
	}
}

// Same app name, same VERSION STRING, different accounts, different bytes.
// The on-box version store must keep them apart, or one account's binary gets
// executed under another account's host — the same collision in a different
// layer from the channel-pointer one above.
func TestPassStagesPerAccountForIdenticalVersions(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "blog", "v1", adoptPlatform, []byte("ops bytes"))
	shipRelease(t, s, "kqmv", "blog", "v1", adoptPlatform, []byte("kass bytes"))
	for _, acct := range []string{"bab", "kqmv"} {
		if err := Promote(ctx, s, priv, acct, "blog", "canary/x", "v1"); err != nil {
			t.Fatal(err)
		}
	}
	for _, rt := range []registry.Route{
		{Host: "ops.example.com", Kind: "instance", App: "blog", Channel: "canary/x", Account: "bab", Status: "ready"},
		{Host: "kass.example.com", Kind: "instance", App: "blog", Channel: "canary/x", Account: "kqmv", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	for host, want := range map[string]string{
		"ops.example.com":  "ops bytes",
		"kass.example.com": "kass bytes",
	} {
		target, err := os.Readlink(LiveLink(opt, host))
		if err != nil {
			t.Fatalf("%s: read live link: %v", host, err)
		}
		got, err := os.ReadFile(target)
		if err != nil {
			t.Fatalf("%s: read staged binary: %v", host, err)
		}
		if string(got) != want {
			t.Errorf("%s runs %q, want %q — one account's build was staged over another's", host, got, want)
		}
	}
}

// The ops account keeps the pre-accounts on-disk layout byte for byte, so
// rolling this code out does not restage and restart every existing host.
func TestOpsVersionPathIsUnchanged(t *testing.T) {
	opt := "/opt/carlos"
	if got := VersionPath(opt, "bab", "v1", "kass"); got != "/opt/carlos/versions/v1/kass" {
		t.Errorf("ops VersionPath = %q, want the pre-accounts path", got)
	}
	if got := VersionPath(opt, "kqmv", "v1", "kass"); got != "/opt/carlos/versions/v1/kqmv/kass" {
		t.Errorf("non-ops VersionPath = %q", got)
	}
}

func TestPassMissingPlatformArtifactSkips(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	// Shipped for some other platform only: this box must skip, never
	// install the wrong arch.
	shipRelease(t, s, "bab", "myapp", "v1", "plan9-mips", []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	addRoute(t, reg, "h.example.com", "myapp", "canary/x", false)
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "" {
		t.Fatalf("live = %q, want unmoved (no artifact for this platform)", v)
	}
}

func TestPassFilterOnlyTouchesRoutesExtraAccepts(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote canary/x: %v", err)
	}
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v1"); err != nil {
		t.Fatalf("Promote stable: %v", err)
	}
	addRoute(t, reg, "canary.example.com", "myapp", "canary/x", false)
	addRoute(t, reg, "stable.example.com", "myapp", "stable", false)

	canaryOnly := func(rt registry.Route) bool { return rt.Channel == "canary/x" }
	restart := func(string) error { return nil }
	if err := PassFilter(ctx, reg, s, pub, opt, restart, canaryOnly); err != nil {
		t.Fatalf("PassFilter: %v", err)
	}

	if v, _ := LiveVersion(opt, "canary.example.com"); v != "v1" {
		t.Errorf("canary.example.com live = %q, want v1 (extra accepts it)", v)
	}
	if v, _ := LiveVersion(opt, "stable.example.com"); v != "" {
		t.Errorf("stable.example.com live = %q, want unmoved — PassFilter must not touch a route extra rejects", v)
	}
}

// writeBackdatedPointer signs and writes a channel pointer with an arbitrary
// PromotedAt, bypassing Promote/signPointer's own "stamp now" behavior — the
// only way to get an EXPIRED canary pointer into a store under test, since
// every public promotion path stamps the real clock. Kept in this internal
// test package (never exported) precisely because forging a pointer's lease
// is not something production code should ever be able to do.
func writeBackdatedPointer(t *testing.T, s Store, priv ed25519.PrivateKey, acct, app, channel, version string, promotedAt time.Time) {
	t.Helper()
	p := &ChannelPointer{Schema: 1, App: app, Channel: channel, Version: version, PromotedAt: promotedAt}
	payload, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatalf("marshal backdated pointer: %v", err)
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	sig := ed25519.Sign(priv, []byte(b64))
	wrapper, err := json.MarshalIndent(signedWrapper{
		Payload: b64, Sig: base64.StdEncoding.EncodeToString(sig),
	}, "", "  ")
	if err != nil {
		t.Fatalf("marshal backdated wrapper: %v", err)
	}
	if _, err := s.Put(context.Background(), ChannelKey(acct, app, channel), wrapper, ""); err != nil {
		t.Fatalf("write backdated pointer: %v", err)
	}
}

// TestPassAdoptsAnExpiredCanary pins spec §5's core promise: expiry is
// VISIBILITY, not enforcement. A canary/* route whose pointer is well past
// CanaryTTL must still adopt exactly like a fresh one — nothing about
// expiry may block a repoint, a restart, or a rollback/promote (the same
// signed-pointer plumbing every other channel uses; expiry checks nothing
// about the ladder or the CAS path).
func TestPassAdoptsAnExpiredCanary(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	writeBackdatedPointer(t, s, priv, "bab", "myapp", "canary/x", "v1",
		time.Now().Add(-(CanaryTTL + 30*24*time.Hour))) // long expired
	addRoute(t, reg, "old-canary.example.com", "myapp", "canary/x", false)

	var restarted []string
	restart := func(host string) error { restarted = append(restarted, host); return nil }
	if err := Pass(ctx, reg, s, pub, opt, restart); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	if v, _ := LiveVersion(opt, "old-canary.example.com"); v != "v1" {
		t.Fatalf("an expired canary route did not adopt: live = %q, want v1", v)
	}
	if len(restarted) != 1 || restarted[0] != "old-canary.example.com" {
		t.Fatalf("an expired canary route was not restarted: restarted = %v", restarted)
	}
	rt, err := reg.Get("old-canary.example.com")
	if err != nil || rt == nil || rt.Version != "v1" {
		t.Fatalf("registry version after adopting an expired canary = %+v, %v", rt, err)
	}

	// Promotion off (or onto) an expired canary channel is unaffected too —
	// expiry is computed from PromotedAt at read time, never stored, so
	// nothing about a pointer's own expiry state can gate a write to it.
	shipRelease(t, s, "bab", "myapp", "v2", adoptPlatform, []byte("build two"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v2"); err != nil {
		t.Fatalf("promoting a new version onto an expired canary channel: %v", err)
	}
	p, err := Channel(ctx, s, pub, "bab", "myapp", "canary/x")
	if err != nil {
		t.Fatalf("Channel after re-promoting an expired canary: %v", err)
	}
	if p.Version != "v2" {
		t.Fatalf("channel = %q after promote, want v2", p.Version)
	}
	// And the re-promotion refreshed the lease — CanaryExpired.go's whole
	// point: an actively-updated canary never expires.
	if CanaryExpired(p, time.Now()) {
		t.Error("re-promoting an expired canary must refresh its lease, not leave it expired")
	}
}

// TestPassFilterDoesNotNagWithoutTheOption pins the fast-loop half of the
// nag's scoping (2026-08-03 review): internal/host/agent.go's canaryAdoptLoop
// calls PassFilter every 2-3 seconds for canary/* routes only, and NEVER
// passes NagExpiredCanaries — so an expired canary that is sitting still
// must produce ZERO nag lines from that path, not one every few seconds.
// This is PassFilter called exactly the way canaryAdoptLoop calls it (no
// options) against the same expired fixture TestPassAdoptsAnExpiredCanary
// uses.
func TestPassFilterDoesNotNagWithoutTheOption(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	writeBackdatedPointer(t, s, priv, "bab", "myapp", "canary/x", "v1",
		time.Now().Add(-(CanaryTTL + 30*24*time.Hour)))
	addRoute(t, reg, "old-canary.example.com", "myapp", "canary/x", false)

	var buf bytes.Buffer
	withCapturedStdout(t, &buf, func() {
		if err := PassFilter(ctx, reg, s, pub, opt, func(string) error { return nil }, isCanaryTestRoute); err != nil {
			t.Fatalf("PassFilter: %v", err)
		}
	})
	if strings.Contains(buf.String(), "expired") {
		t.Errorf("PassFilter without NagExpiredCanaries printed a nag line:\n%s", buf.String())
	}
}

// TestPassNagsOncePerExpiredCanaryRoute pins the root path's half: RunAdopt
// (carlos-adopt.service, hourly) passes NagExpiredCanaries(os.Stdout) to
// Pass, and that call must print ONE nag line PER EXPIRED CANARY ROUTE it
// sees — not one per hourly pass regardless of how many routes follow the
// expired channel. Three routes (two awake, one hibernating — the awake and
// hibernating lists are walked separately in Pass/PassFilter, so this is
// also the regression test for "hibernating routes get skipped" and
// "a route is visited twice") on ONE expired canary channel must produce
// exactly three lines, each naming its own host.
//
// (2026-08-03 review, MINOR 6: this test used to be named
// TestPassNagsExactlyOnceWithTheOption and only ever exercised one route,
// so "not once per host revisit" was asserted by name only, never proven.)
func TestPassNagsOncePerExpiredCanaryRoute(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	writeBackdatedPointer(t, s, priv, "bab", "myapp", "canary/x", "v1",
		time.Now().Add(-(CanaryTTL + 30*24*time.Hour)))
	addRoute(t, reg, "awake-a.example.com", "myapp", "canary/x", false)
	addRoute(t, reg, "awake-b.example.com", "myapp", "canary/x", false)
	addRoute(t, reg, "sleepy.example.com", "myapp", "canary/x", true)

	var buf bytes.Buffer
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }, NagExpiredCanaries(&buf)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	out := buf.String()
	if got := strings.Count(out, "expired"); got != 3 {
		t.Errorf("nag lines containing \"expired\" = %d, want exactly 3 (one per route, awake and hibernating alike):\n%s", got, out)
	}
	for _, host := range []string{"awake-a.example.com", "awake-b.example.com", "sleepy.example.com"} {
		if !strings.Contains(out, host) {
			t.Errorf("nag output does not name %s:\n%s", host, out)
		}
	}
}

// TestNagReportsTimePastTTLNotTotalAge pins the 2026-08-03 review's
// IMPORTANT 2 fix: the nag must report how long PAST CanaryTTL a canary is,
// not its total age. A pointer promoted CanaryTTL+1h ago has been EXPIRED
// for about an hour, not 169 hours (7 days 1 hour, its total age) — the
// second number is real but answers a different question, and printing it
// under "has been expired" is the bug the review caught. It must also
// disagree with nothing the console shows for the same pointer
// (internal/console/ladder_test.go's TestLadderExpiredCanaryIsBadgedWithAge
// exercises the same release.CanaryAge/FormatCanaryAge pair).
func TestNagReportsTimePastTTLNotTotalAge(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	writeBackdatedPointer(t, s, priv, "bab", "myapp", "canary/x", "v1",
		time.Now().Add(-(CanaryTTL + time.Hour)))
	addRoute(t, reg, "old-canary.example.com", "myapp", "canary/x", false)

	var buf bytes.Buffer
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }, NagExpiredCanaries(&buf)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "1h") {
		t.Errorf("nag does not say 1h (time past TTL) for a canary expired ~1h ago:\n%s", out)
	}
	if strings.Contains(out, "169h") {
		t.Errorf("nag reports total age (169h) instead of time past TTL:\n%s", out)
	}
}

// TestPassDoesNotNagAFreshCanaryEvenWithTheOption: the option opts a CALL
// into nagging; it does not turn every canary into a nag target. A fresh
// canary must stay silent whether or not NagExpiredCanaries is set.
func TestPassDoesNotNagAFreshCanaryEvenWithTheOption(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("build one"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	addRoute(t, reg, "fresh-canary.example.com", "myapp", "canary/x", false)

	var buf bytes.Buffer
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }, NagExpiredCanaries(&buf)); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if strings.Contains(buf.String(), "expired") {
		t.Errorf("a freshly-promoted canary produced a nag line:\n%s", buf.String())
	}
}

// isCanaryTestRoute mirrors host.isCanaryRoute (unexported, different
// package) for the one fast-loop-shaped test above that needs a canary-only
// filter without importing internal/host.
func isCanaryTestRoute(rt registry.Route) bool { return strings.HasPrefix(rt.Channel, "canary/") }

// withCapturedStdout redirects os.Stdout to buf for the duration of fn —
// used ONLY to prove PassFilter's default (no NagExpiredCanaries) path
// prints nothing canary-related even via the package's ordinary fmt.Printf
// progress lines, which is the honest thing to assert against (adoptHost's
// other progress lines still go to os.Stdout; NagExpiredCanaries is what
// redirects the NAG line specifically to an injected writer instead).
func withCapturedStdout(t *testing.T, buf *bytes.Buffer, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()

	done := make(chan struct{})
	go func() {
		buf.ReadFrom(r)
		close(done)
	}()

	fn()
	w.Close()
	<-done
}

// ---- the production flag on the adopt path (2026-08-04 spec §6) -------------

// The default: no flag, no window (2026-08-04 spec §2). The whole fleet
// runs on canary/* today, so nothing live loses protection — and a
// rapid-iteration app's stable is just another channel.
func TestPassNoProductionFlagInstallsImmediately(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "h.example.com", "myapp", "", false)

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "v1" {
		t.Fatalf("live = %q, want v1 — no production flag means no window", v)
	}
}

// Fast-track: a production app's held head installs the moment its pointer
// carries the root-signed waiver (spec §5).
func TestPassFastTrackSkipsTheWindow(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := SetProduction(ctx, s, priv, "bab", "myapp", true, "test"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "h.example.com", "myapp", "", false)

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "" {
		t.Fatalf("live = %q, want held (production, no waiver yet)", v)
	}
	if _, err := FastTrack(ctx, s, priv, "bab", "myapp", "stable", "test"); err != nil {
		t.Fatal(err)
	}
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "v1" {
		t.Fatalf("live = %q, want v1 — the waiver did not skip the window", v)
	}
}

// A production app whose flag OBJECT rots (exists, won't verify) keeps
// baking — an attacker who can corrupt but not sign shortens nothing.
func TestPassCorruptProductionFlagFailsTowardBaking(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, ProductionKey("bab", "myapp"), []byte("not a wrapper"), ""); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "h.example.com", "myapp", "", false)

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "" {
		t.Fatalf("live = %q, want held — a corrupt flag must read as production", v)
	}
}

// ORDERING, pinned: ObserveProduction runs BEFORE this pass's bake verdicts
// are taken, so the bucket flag re-latches a wiped memory within ONE pass —
// the whole basis of prodMemory's "a mixed-version rollout costs at most one
// pass of this memory" comment. Simulates the old binary that re-marshals a
// struct with no Production field and thereby deletes the latch.
func TestPassReLatchesProductionMemoryInTheSamePass(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := SetProduction(ctx, s, priv, "bab", "myapp", true, "test"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "h.example.com", "myapp", "", false)

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	st := LoadFirstSeen(FirstSeenPath(opt))
	if len(st.Production) == 0 {
		t.Fatalf("first pass did not latch the production memory")
	}

	// The old binary's write: every channel observation survives, the
	// production memory (and with it the replay floor) is gone.
	st.Production = map[string]*prodMemory{}
	if err := st.Save(); err != nil {
		t.Fatalf("Save wiped clock: %v", err)
	}

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "" {
		t.Fatalf("live = %q, want still held — the bucket flag must re-latch BEFORE this pass's bake verdict, not after it", v)
	}
	if st := LoadFirstSeen(FirstSeenPath(opt)); len(st.Production) == 0 {
		t.Fatalf("the re-latch was not persisted")
	}
}

// A clock file that exists but does not parse is rewritten within ONE pass,
// even when the pass observes nothing new — the taint-forced Save. Without
// it a corrupt file would sit there forever, and every held head on the box
// would fail toward baking pass after pass (ProductionBake's st.tainted).
func TestPassRewritesATaintedClockInOnePass(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	_, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t) // no routes: nothing new is observed this pass

	if err := os.WriteFile(FirstSeenPath(opt), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := LoadFirstSeen(FirstSeenPath(opt)); !st.tainted {
		t.Fatalf("setup: the corrupt clock did not read as tainted")
	}

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if st := LoadFirstSeen(FirstSeenPath(opt)); st.tainted {
		t.Fatalf("the pass left the clock file corrupt — a tainted clock must force its own Save")
	}
}

// prodReadStore counts Get calls for one exact key.
type prodReadStore struct {
	Store
	key string
	n   int
}

func (p *prodReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == p.key {
		p.n++
	}
	return p.Store.Get(ctx, key)
}

// The 2-3 SECOND canary fast loop must never pay a production-flag bucket
// read: canary/* has no window (DefaultHolds), so no canary-only pass ever
// has a HELD head to ask about. The hourly pass pays exactly one read per
// (account, app) with a held head — not one per channel, not one per route.
func TestCanaryFastLoopPaysNoProductionRead(t *testing.T) {
	dir := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, dir, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	for _, ch := range []string{"canary/x", "canary/y", "stable"} {
		if err := Promote(ctx, dir, priv, "bab", "myapp", ch, "v1"); err != nil {
			t.Fatalf("Promote %s: %v", ch, err)
		}
	}
	if err := SetProduction(ctx, dir, priv, "bab", "myapp", true, "test"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "cx.example.com", "myapp", "canary/x", false)
	addRoute(t, reg, "cy.example.com", "myapp", "canary/y", false)
	addRoute(t, reg, "s.example.com", "myapp", "stable", false)

	s := &prodReadStore{Store: dir, key: ProductionKey("bab", "myapp")}
	if err := PassFilter(ctx, reg, s, pub, opt, func(string) error { return nil }, isCanaryTestRoute); err != nil {
		t.Fatalf("PassFilter: %v", err)
	}
	if s.n != 0 {
		t.Fatalf("canary-only pass read the production flag %d times, want 0 — the fast loop must not pay bucket reads for a window canary/* does not have", s.n)
	}

	// Not vacuous: the full pass, which DOES resolve a held head, reads it —
	// once, for two canary channels, a stable one and three routes.
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if s.n != 1 {
		t.Fatalf("full pass read the production flag %d times, want exactly 1 per (account, app)", s.n)
	}
}

// A NARROWED pass (the canary fast loop) must never repair a tainted clock:
// it fetched no production flags, so its Production map is empty, and writing
// it would replace the corrupt file with that emptiness AND clear the taint
// that is currently failing closed — before anything re-observed the flags.
// The full pass, which holds the flags, does the repair.
func TestNarrowedPassNeverRepairsATaintedClock(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	for _, ch := range []string{"canary/x", "stable"} {
		if err := Promote(ctx, s, priv, "bab", "myapp", ch, "v1"); err != nil {
			t.Fatalf("Promote %s: %v", ch, err)
		}
	}
	if err := SetProduction(ctx, s, priv, "bab", "myapp", true, "test"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "cx.example.com", "myapp", "canary/x", false)
	addRoute(t, reg, "s.example.com", "myapp", "stable", false)

	if err := os.WriteFile(FirstSeenPath(opt), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := PassFilter(ctx, reg, s, pub, opt, func(string) error { return nil }, isCanaryTestRoute); err != nil {
		t.Fatalf("PassFilter: %v", err)
	}
	if raw, err := os.ReadFile(FirstSeenPath(opt)); err != nil {
		t.Fatal(err)
	} else if json.Valid(raw) {
		t.Fatalf("the canary fast loop overwrote a tainted clock — a pass that fetched no flags cannot repair what it would overwrite; file is now %q", raw)
	}

	// The hourly pass has the flags in hand, so it repairs — and the app's
	// production state survives, re-latched from the bucket in that same pass.
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	st := LoadFirstSeen(FirstSeenPath(opt))
	if st.tainted {
		t.Fatalf("the full pass did not repair the tainted clock")
	}
	if mem := st.Production[prodKey("bab", "myapp")]; mem == nil || !mem.WasProduction {
		t.Fatalf("production memory = %+v, want the latch re-established by the repairing pass", mem)
	}
}

// The off-ratchet, end to end on the adopt path: flipping production OFF does
// not release a held head immediately — the off is honored only after the
// stable window has elapsed on this box's own sighting of it (spec §4). This
// is the dangerous direction, so it is pinned here and not only in bake_test:
// it is also what fails if ProductionBake's hasBakeableHead carve-out is ever
// passed a constant false from this call site.
func TestPassProductionOffStillRatchets(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)

	shipRelease(t, s, "bab", "myapp", "v1", adoptPlatform, []byte("bin"))
	if err := Promote(ctx, s, priv, "bab", "myapp", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := SetProduction(ctx, s, priv, "bab", "myapp", true, "test"); err != nil {
		t.Fatal(err)
	}
	addRoute(t, reg, "h.example.com", "myapp", "", false)

	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "" {
		t.Fatalf("live = %q, want held (declared production)", v)
	}

	// Flip it off. An operator who can flip the flag must not thereby have a
	// same-minute bypass of the window their held head is sitting in.
	if err := SetProduction(ctx, s, priv, "bab", "myapp", false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := Pass(ctx, reg, s, pub, opt, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "" {
		t.Fatalf("live = %q, want STILL held — production: false must ratchet through the stable window, never release a held head on sight", v)
	}
	// And the box recorded the off-sighting, which is what the ratchet is
	// measured from — its own clock, never the flag's timestamp.
	mem := LoadFirstSeen(FirstSeenPath(opt)).Production[prodKey("bab", "myapp")]
	if mem == nil || mem.OffFirstSeen.IsZero() || !mem.WasProduction {
		t.Fatalf("production memory = %+v, want a latched app with an off-sighting recorded", mem)
	}
}
