package appconfig

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// execKit is the shared setup: store, registry, dataDir, keypair.
func execKit(t *testing.T) (ctx context.Context, s release.Store, reg *registry.Registry, dataDir, priv, pub string) {
	t.Helper()
	s = release.NewDirStore(t.TempDir())
	ctx = context.Background()
	reg = testRegistry(t)
	dataDir = t.TempDir()
	var err error
	priv, pub, err = GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return
}

func TestSyncExecWritesConfigFileAndBouncesOnChange(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/inst.sock",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	var bounced []string
	bounce := func(h string) error { bounced = append(bounced, h); return nil }
	if err := SyncExec(ctx, reg, s, pk, dd, bounce); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dd, "inst.example.com.config.env"))
	if err != nil {
		t.Fatalf("read config env: %v", err)
	}
	if string(got) != "LOG_LEVEL=debug\n" {
		t.Fatalf("config env = %q, want LOG_LEVEL=debug", got)
	}
	if fi, _ := os.Stat(filepath.Join(dd, "inst.example.com.config.env")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("config env mode = %v, want 0600", fi.Mode().Perm())
	}
	if len(bounced) != 1 || bounced[0] != "inst.example.com" {
		t.Fatalf("bounced = %v, want exactly [inst.example.com]", bounced)
	}
	// Second pass, nothing changed: no bounce.
	bounced = nil
	if err := SyncExec(ctx, reg, s, pk, dd, bounce); err != nil {
		t.Fatalf("SyncExec (second): %v", err)
	}
	if len(bounced) != 0 {
		t.Fatalf("unchanged pass bounced %v, want none", bounced)
	}
}

func TestSyncExecRemovesFileWhenManifestDeleted(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	if err := reg.Upsert(registry.Route{
		Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/inst.sock",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	// A config file sync wrote earlier, whose manifest object is now gone:
	// only sync writes this namespace, so it must be removed — and the
	// running instance bounced, or it keeps stale config until next wake.
	path := filepath.Join(dd, "inst.example.com.config.env")
	if err := os.WriteFile(path, []byte("OLD=1\n"), 0o600); err != nil {
		t.Fatalf("stage: %v", err)
	}
	var bounced []string
	if err := SyncExec(ctx, reg, s, pk, dd, func(h string) error {
		bounced = append(bounced, h)
		return nil
	}); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("config file survived manifest deletion, stat err = %v", err)
	}
	if len(bounced) != 1 {
		t.Fatalf("bounced = %v, want the stale-config instance bounced once", bounced)
	}
}

// TestSyncExecMassRemovalGuardRefusesWhenEveryGroupResolvesAbsent covers
// F4's misconfiguration guard: two distinct apps' groups both resolve
// "manifest absent" in the same pass (the shape a mangled registry account
// column produces — release.RouteAccount falls back to "ops" for every
// route at once, so every group's bucket key 404s together). Both
// existing config files must survive, and neither instance is bounced —
// an unguarded pass would otherwise wipe every config file on the box in
// one sweep from what might be a registry fault, not a real deletion.
func TestSyncExecMassRemovalGuardRefusesWhenEveryGroupResolvesAbsent(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	// Neither app ever had SetEnv called: both groups' manifest objects are
	// genuinely absent from the bucket.
	routes := []registry.Route{
		{Host: "a.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/a.sock"},
		{Host: "b.example.com", Kind: "instance", App: "titogo", Account: "bab", Status: "ready", Socket: "/run/carlos/b.sock"},
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert %s: %v", rt.Host, err)
		}
	}
	pathA := filepath.Join(dd, "a.example.com.config.env")
	pathB := filepath.Join(dd, "b.example.com.config.env")
	if err := os.WriteFile(pathA, []byte("OLD=1\n"), 0o600); err != nil {
		t.Fatalf("stage a: %v", err)
	}
	if err := os.WriteFile(pathB, []byte("OLD=2\n"), 0o600); err != nil {
		t.Fatalf("stage b: %v", err)
	}
	var bounced []string
	if err := SyncExec(ctx, reg, s, pk, dd, func(h string) error {
		bounced = append(bounced, h)
		return nil
	}); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if _, err := os.Stat(pathA); err != nil {
		t.Fatalf("a's config file was removed despite the mass-removal guard: %v", err)
	}
	if _, err := os.Stat(pathB); err != nil {
		t.Fatalf("b's config file was removed despite the mass-removal guard: %v", err)
	}
	if len(bounced) != 0 {
		t.Fatalf("bounced = %v, want none — the guard must hold back both the removal and the bounce", bounced)
	}
}

// TestSyncExecMassRemovalGuardDoesNotBlockNormalConvergence covers the
// guard's other edge: with two apps in the pass but only ONE absent, that
// one's file is still removed normally — the guard only fires when EVERY
// group is absent, so a real single-app deletion on a multi-app box must
// keep converging.
func TestSyncExecMassRemovalGuardDoesNotBlockNormalConvergence(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	// titogo's manifest is never set: absent, but eleven's is present, so
	// this pass is NOT unanimous.
	routes := []registry.Route{
		{Host: "a.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/a.sock"},
		{Host: "b.example.com", Kind: "instance", App: "titogo", Account: "bab", Status: "ready", Socket: "/run/carlos/b.sock"},
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert %s: %v", rt.Host, err)
		}
	}
	pathA := filepath.Join(dd, "a.example.com.config.env")
	pathB := filepath.Join(dd, "b.example.com.config.env")
	if err := os.WriteFile(pathB, []byte("OLD=2\n"), 0o600); err != nil {
		t.Fatalf("stage b: %v", err)
	}
	var bounced []string
	if err := SyncExec(ctx, reg, s, pk, dd, func(h string) error {
		bounced = append(bounced, h)
		return nil
	}); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if _, err := os.Stat(pathA); err != nil {
		t.Fatalf("a's config file wasn't written: %v", err)
	}
	if _, err := os.Stat(pathB); !os.IsNotExist(err) {
		t.Fatalf("b's config file survived its manifest's absence, stat err = %v", err)
	}
	// a's file is a fresh write (its manifest has real content, unlike
	// b's), so it bounces too — both changes converge normally.
	if !slices.Contains(bounced, "a.example.com") || !slices.Contains(bounced, "b.example.com") || len(bounced) != 2 {
		t.Fatalf("bounced = %v, want exactly [a.example.com b.example.com] (order not guaranteed)", bounced)
	}
}

// TestSyncExecRendersEachRoutesBoundEnvironment is the exec-path twin of
// sync.go's TestSyncRendersEachRoutesBoundEnvironment: two instances of ONE
// app, one bound to a named environment and one unbound, must land
// DIFFERENT files in the same pass — the bound one gets the default bundle
// overlaid by its environment (environment wins per key), the unbound one
// gets the default bundle alone. Grouping on (acct, app) alone would render
// whichever route came first into both.
func TestSyncExecRendersEachRoutesBoundEnvironment(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{
		"LOG_LEVEL": "info",
		"BASE_ONLY": "1",
	}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := SaveEnvironment(ctx, s, "bab", "eleven", "demo", map[string]Var{
		"LOG_LEVEL": {Kind: "env", Value: "debug"}, // overrides the default
		"DEMO_ONLY": {Kind: "env", Value: "yes"},   // adds
	}, nil); err != nil {
		t.Fatalf("SaveEnvironment: %v", err)
	}
	routes := []registry.Route{
		{Host: "demo.example.com", Kind: "instance", App: "eleven", Account: "bab",
			Status: "ready", Socket: "/run/carlos/demo.sock", Environment: "demo"},
		{Host: "plain.example.com", Kind: "instance", App: "eleven", Account: "bab",
			Status: "ready", Socket: "/run/carlos/plain.sock"},
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert %s: %v", rt.Host, err)
		}
	}
	if err := SyncExec(ctx, reg, s, pk, dd, func(string) error { return nil }); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	want := map[string]string{
		"demo.example.com":  "BASE_ONLY=1\nDEMO_ONLY=yes\nLOG_LEVEL=debug\n",
		"plain.example.com": "BASE_ONLY=1\nLOG_LEVEL=info\n",
	}
	for host, w := range want {
		got, err := os.ReadFile(filepath.Join(dd, host+".config.env"))
		if err != nil {
			t.Fatalf("read %s config env: %v", host, err)
		}
		if string(got) != w {
			t.Fatalf("%s config env = %q, want %q", host, got, w)
		}
	}
}

// TestSyncExecLeavesFileUntouchedWhenBoundEnvironmentIsMissing pins the
// distinction that matters most on this path: a bound environment that is
// not in the bucket is an ERROR, never absence. Absence removes the config
// file here (sync owns the namespace) — so folding the two together would
// strip a live instance's whole config, and bounce it onto the stripped
// file, because someone deleted a bundle. The file must survive untouched
// and the route must not be bounced.
func TestSyncExecLeavesFileUntouchedWhenBoundEnvironmentIsMissing(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"LOG_LEVEL": "info"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "ghost.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/g.sock", Environment: "never-created",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	// The last good render, from before the bundle went missing.
	path := filepath.Join(dd, "ghost.example.com.config.env")
	const lastGood = "LOG_LEVEL=trace\n"
	if err := os.WriteFile(path, []byte(lastGood), 0o600); err != nil {
		t.Fatalf("stage: %v", err)
	}
	var bounced []string
	if err := SyncExec(ctx, reg, s, pk, dd, func(h string) error {
		bounced = append(bounced, h)
		return nil
	}); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("config file removed on an unresolved environment: %v", err)
	}
	if string(got) != lastGood {
		t.Fatalf("config env = %q, want it left exactly as-is (%q)", got, lastGood)
	}
	if len(bounced) != 0 {
		t.Fatalf("bounced = %v, want none — an unresolved route is not a changed route", bounced)
	}
}

// TestSyncExecOverlayOnlyAppDropsStaleKeys pins the deliberate divergence
// from the unit path: SyncExec has NO lostKeys/defaultMissing guard, and
// must not grow one.
//
// This is the exact shape sync.go REFUSES (2026-08-02 review, CRITICAL 1):
// a route bound to an environment whose app has no default config.json at
// all, so the merged view is the overlay bundle ALONE, dropping a key the
// file on disk already holds. On the unit path that refusal is right —
// /etc/carlos/apps/<host>.env may have been hand-staged by an operator
// before the app's config was ever imported into the bucket, so those keys
// are not sync's to delete, and the documented migration step (create a
// small override, bind the routes) would otherwise wipe them as root.
//
// Here it is wrong. Every byte of a .config.env was rendered by a previous
// pass of SyncExec from a manifest — the namespace is sync-owned by
// construction, nothing hand-staged can be in it — so a key the merged
// view no longer contains is stale config that was removed from the
// bucket, and dropping it IS the convergence. The instance's own
// <host>.env, the one hand-staged file in this directory, is a separate
// file layered on top at spawn and never read or written by this sweep.
//
// Import the guard and this test fails, which is the point.
func TestSyncExecOverlayOnlyAppDropsStaleKeys(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	// No SetEnv for eleven: the app has NO default bundle, only an
	// environment overlay. STALE is in neither.
	if err := SaveEnvironment(ctx, s, "bab", "eleven", "demo", map[string]Var{
		"KEPT": {Kind: "env", Value: "1"},
	}, nil); err != nil {
		t.Fatalf("SaveEnvironment: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/inst.sock", Environment: "demo",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	// A file an earlier pass rendered, back when STALE was still in the
	// bundle. Sync wrote it, so sync gets to drop it.
	path := filepath.Join(dd, "inst.example.com.config.env")
	if err := os.WriteFile(path, []byte("KEPT=1\nSTALE=old\n"), 0o600); err != nil {
		t.Fatalf("stage: %v", err)
	}
	var bounced []string
	if err := SyncExec(ctx, reg, s, pk, dd, func(h string) error {
		bounced = append(bounced, h)
		return nil
	}); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config env: %v", err)
	}
	if string(got) != "KEPT=1\n" {
		t.Fatalf("config env = %q, want the overlay ALONE (KEPT=1) — a key-loss guard must not be imported onto this path", got)
	}
	if len(bounced) != 1 || bounced[0] != "inst.example.com" {
		t.Fatalf("bounced = %v, want exactly one bounce for the dropped key", bounced)
	}
}

// TestSyncExecMassRemovalGuardIgnoresErroredGroups: an app whose bound
// environment is missing is in neither the absent nor the present column,
// so it must not sit in the guard's denominator and disarm it. Two
// genuinely-absent groups plus one errored group is still "every resolvable
// group is absent" — the guard fires, and the errored route's file is left
// alone by the error path regardless.
func TestSyncExecMassRemovalGuardIgnoresErroredGroups(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	// keymail has a default bundle but its bound environment is missing:
	// that group resolves to an error, not to absence.
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"K": "1"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	routes := []registry.Route{
		{Host: "a.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/a.sock"},
		{Host: "b.example.com", Kind: "instance", App: "titogo", Account: "bab", Status: "ready", Socket: "/run/carlos/b.sock"},
		{Host: "c.example.com", Kind: "instance", App: "keymail", Account: "bab", Status: "ready", Socket: "/run/carlos/c.sock", Environment: "gone"},
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert %s: %v", rt.Host, err)
		}
	}
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if err := os.WriteFile(filepath.Join(dd, h+".config.env"), []byte("OLD=1\n"), 0o600); err != nil {
			t.Fatalf("stage %s: %v", h, err)
		}
	}
	var bounced []string
	if err := SyncExec(ctx, reg, s, pk, dd, func(h string) error {
		bounced = append(bounced, h)
		return nil
	}); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if _, err := os.Stat(filepath.Join(dd, h+".config.env")); err != nil {
			t.Fatalf("%s: config file removed despite the mass-removal guard: %v", h, err)
		}
	}
	if len(bounced) != 0 {
		t.Fatalf("bounced = %v, want none", bounced)
	}
}

func TestSyncExecNeverTouchesInstanceEnvOrOutOfScopeRoutes(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"A": "1"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	// The instance's own env file must never be read, changed, or reaped.
	own := filepath.Join(dd, "inst.example.com.env")
	if err := os.WriteFile(own, []byte("CARLOS_ADMIN_TOKEN=tok\n"), 0o600); err != nil {
		t.Fatalf("stage own env: %v", err)
	}
	routes := []registry.Route{
		{Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/inst.sock"},
		{Host: "unit.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/u.sock", Backing: registry.BackingUnit},
		{Host: "proxy.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Addr: "127.0.0.1:8444"},
		{Host: "alias.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "ready", Socket: "/run/carlos/a.sock", Platform: true},
		{Host: "pending.example.com", Kind: "instance", App: "eleven", Account: "bab", Status: "provisioning", Socket: "/run/carlos/p.sock"},
	}
	for _, rt := range routes {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert %s: %v", rt.Host, err)
		}
	}
	if err := SyncExec(ctx, reg, s, pk, dd, func(string) error { return nil }); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if got, _ := os.ReadFile(own); string(got) != "CARLOS_ADMIN_TOKEN=tok\n" {
		t.Fatalf("instance env file was touched: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dd, "inst.example.com.config.env")); err != nil {
		t.Fatalf("in-scope route got no config file: %v", err)
	}
	for _, h := range []string{"unit.example.com", "proxy.example.com", "alias.example.com", "pending.example.com"} {
		if _, err := os.Stat(filepath.Join(dd, h+".config.env")); !os.IsNotExist(err) {
			t.Fatalf("out-of-scope route %s got a config file, stat err = %v", h, err)
		}
	}
}

func TestSyncExecReapsOnlyItsOwnNamespace(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"X": "1"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "live.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/l.sock",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	files := map[string]bool{ // name -> should survive
		"live.example.com.config.env":     true,  // has a route
		"gone.example.com.config.env":     false, // no route: reaped
		"gone.example.com.config.env.tmp": false, // stale tmp: reaped
		"gone.example.com.env":            true,  // NOT ours: instance file, never reaped
		"gone.example.com-sidecar.env":    true,  // NOT ours: sidecar file, never reaped
	}
	for name := range files {
		if err := os.WriteFile(filepath.Join(dd, name), []byte("X=1\n"), 0o600); err != nil {
			t.Fatalf("stage %s: %v", name, err)
		}
	}
	if err := SyncExec(ctx, reg, s, pk, dd, func(string) error { return nil }); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	for name, keep := range files {
		_, err := os.Stat(filepath.Join(dd, name))
		if keep && err != nil {
			t.Fatalf("%s: want kept, got %v", name, err)
		}
		if !keep && !os.IsNotExist(err) {
			t.Fatalf("%s: want reaped, stat err = %v", name, err)
		}
	}
}

func TestSyncExecEmptyRegistryRemovesNothing(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	path := filepath.Join(dd, "orphan.example.com.config.env")
	if err := os.WriteFile(path, []byte("X=1\n"), 0o600); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if err := SyncExec(ctx, reg, s, pk, dd, func(string) error { return nil }); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("empty registry removed a config file: %v", err)
	}
}

func TestSyncExecRefusesNonBareHostname(t *testing.T) {
	_, _, _, dd, priv, _ := execKit(t) // routes injected directly via the per-route helper below
	pk, _ := ParsePrivateKey(priv, "test")
	m := &Manifest{Schema: 1, App: "eleven", Vars: map[string]Var{"A": {Kind: "env", Value: "1"}}}
	for _, host := range []string{"../escape", "a/b", "", ".", ".."} {
		syncExecHost(registry.Route{Host: host}, m, "apps/bab/eleven/config.json", pk, dd, func(string) error { return nil })
	}
	ents, err := os.ReadDir(dd)
	if err != nil {
		t.Fatalf("read dataDir: %v", err)
	}
	if len(ents) != 0 {
		t.Fatalf("dataDir = %v, want nothing written for non-bare hostnames", ents)
	}
}

// TestSyncExecConvergesToEmptyFileWhenAllVarsUnset covers the lifecycle
// F8 flagged as missing: a manifest object that still EXISTS but has had
// every var unset must converge its route to an EMPTY file, not have the
// file removed — removal is reserved for a manifest object that is
// entirely ABSENT from the bucket (see syncExecHost's m == nil branch).
// Blurring those two states would make "unset every var" behave like
// deleting the manifest, which it structurally is not.
func TestSyncExecConvergesToEmptyFileWhenAllVarsUnset(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "eleven", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/inst.sock",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	path := filepath.Join(dd, "inst.example.com.config.env")

	var bounced []string
	bounce := func(h string) error { bounced = append(bounced, h); return nil }
	if err := SyncExec(ctx, reg, s, pk, dd, bounce); err != nil {
		t.Fatalf("SyncExec (set): %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config env: %v", err)
	}
	if string(got) != "LOG_LEVEL=debug\n" {
		t.Fatalf("config env = %q, want LOG_LEVEL=debug", got)
	}

	// Unset every var — the manifest object itself still exists (Unset
	// rewrites it with an empty Vars map; it does not delete the object).
	if _, err := Unset(ctx, s, "bab", "eleven", []string{"LOG_LEVEL"}); err != nil {
		t.Fatalf("Unset (all vars): %v", err)
	}
	bounced = nil
	if err := SyncExec(ctx, reg, s, pk, dd, bounce); err != nil {
		t.Fatalf("SyncExec (unset): %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("config file removed instead of converged to empty: %v", err)
	}
	if string(got) != "" {
		t.Fatalf("config env = %q, want empty", got)
	}
	if len(bounced) != 1 || bounced[0] != "inst.example.com" {
		t.Fatalf("bounced = %v, want exactly one bounce for the change to empty", bounced)
	}
}
