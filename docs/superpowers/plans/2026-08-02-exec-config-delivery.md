# Exec-Backend Config Delivery Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Deliver `carlos env`/`carlos secrets` config to exec-backed (activator-spawned) routes via a sync-owned `/data/<host>.config.env`, composed under the instance's own env file at spawn, with bounce-on-change.

**Architecture:** A new `appconfig.SyncExec` sweep (mirroring the shipped unit-path `Sync`) materializes manifests into `<DataDir>/<host>.config.env` for socket-upstream exec routes; the activator's `ExecBackend.Start` layers that file UNDER the instance's `<host>.env` (instance wins every conflict); a new in-process `configSyncLoop` in `carlos agent` runs the sweep hourly and bounces running instances via a new `Service.Bounce`. Spec: `docs/superpowers/specs/2026-08-02-exec-config-delivery-design.md`.

**Tech Stack:** Go stdlib only. Existing `internal/appconfig` core (manifest/crypto/store) is reused untouched.

## Global Constraints

- The instance's own `<DataDir>/<host>.env` is NEVER read, written, merged into, or reaped by sync — it stays activator/operator property (it carries `CARLOS_ADMIN_TOKEN`).
- Config file namespace is exactly `<host>.config.env` (+ `.tmp` during atomic write), `0600`, tmp+rename.
- Manifest object absent → the `.config.env` file is REMOVED if present (sync owns the namespace outright; this is the opposite of the unit path's leave-alone rule, and deliberate — spec §2).
- An empty route list never reaps and never removes anything (`registry.Open` auto-creates empty DBs — same guard as unit-path `Sync`).
- In-scope routes: `Kind == "instance"`, `App != ""`, `!Platform`, `Status` `""` or `"ready"`, `Backing != registry.BackingUnit`, `Socket != ""`. Addr-upstream and unit routes are untouched.
- Bounce is best-effort: log and continue, never abort the sweep; never START an instance to deliver config.
- Loop is inert without `CARLOS_SECRETS_KEY` (one log line), matching every optional loop.
- Build/test discipline: `gofmt` clean; sandbox needs `GOCACHE=/tmp/claude-1001/go-cache-pr9` (or run tests with sandbox disabled); run the focused test while iterating, full `go build ./... && go vet ./... && go test ./...` once before each commit.
- Commit messages end with `Co-Authored-By: Claude Fable 5 <noreply@anthropic.com>`.

## File Structure

- Create: `internal/appconfig/syncexec.go` — the exec-route sweep (Task 1)
- Create: `internal/appconfig/syncexec_test.go` (Task 1)
- Modify: `internal/activator/backend_exec.go` — spawn merge (Task 2)
- Modify: `internal/activator/activator_test.go` — merge tests (Task 2)
- Modify: `internal/activator/activator.go` — `Service.Bounce` (Task 3)
- Modify: `internal/host/agent.go` — `configSyncLoop` + wiring (Task 4)
- Modify: `internal/host/adopt_advice.go` (create) + `internal/host/agent.go` — #14 advisory (Task 5)
- Modify: `internal/registry/registry_test.go`, `appconfig_cli.go`, `README.md`, `docs/superpowers/specs/2026-08-02-app-config-secrets-design.md` (Task 5)

---

### Task 1: `appconfig.SyncExec` — exec-route materialization sweep

**Files:**
- Create: `internal/appconfig/syncexec.go`
- Create: `internal/appconfig/syncexec_test.go`

**Interfaces:**
- Consumes (all already in package `appconfig` on main): `getIfExists(ctx, s, acct, app) (*Manifest, bool, error)`, `RenderEnv(m, priv) ([]byte, error)`, `release.RouteAccount(rt)`, `registry.BackingUnit`.
- Produces: `func SyncExec(ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, dataDir string, bounce func(host string) error) error` — Task 4 calls exactly this.

- [ ] **Step 1: Write the failing tests**

Create `internal/appconfig/syncexec_test.go`. The package already has `testRegistry(t)` (sync_test.go) and key helpers; reuse them.

```go
package appconfig

import (
	"context"
	"os"
	"path/filepath"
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
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, _ := ParsePrivateKey(priv, "test")
	_ = reg // routes injected directly via the per-route helper below
	m := &Manifest{Schema: 1, App: "eleven", Vars: map[string]Var{"A": {Kind: "env", Value: "1"}}}
	for _, host := range []string{"../escape", "a/b", "", ".", ".."} {
		syncExecHost(registry.Route{Host: host}, m, pk, dd, func(string) error { return nil })
	}
	ents, err := os.ReadDir(dd)
	if err != nil {
		t.Fatalf("read dataDir: %v", err)
	}
	if len(ents) != 0 {
		t.Fatalf("dataDir = %v, want nothing written for non-bare hostnames", ents)
	}
	_ = ctx
	_ = s
}
```

`execKit` is the only helper — do not invent further indirection.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/appconfig/ -run TestSyncExec -v`
Expected: FAIL — `undefined: SyncExec`, `undefined: syncExecHost`.

- [ ] **Step 3: Implement `internal/appconfig/syncexec.go`**

```go
// SyncExec is the exec-backend half of config delivery: for every
// activator-spawned route (socket-upstream, non-unit), materialize the
// app's manifest into <dataDir>/<host>.config.env — the file
// ExecBackend.Start layers UNDER the instance's own <host>.env at spawn.
// Sync owns this namespace outright (nothing else writes *.config.env),
// which is why an absent manifest REMOVES the file here, where the
// unit-path Sync leaves /etc/carlos/apps files alone: there is no
// hand-staged-file migration hazard by construction. See spec
// 2026-08-02-exec-config-delivery-design.md.
package appconfig

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// configEnvSuffix names sync's file namespace under dataDir. Everything
// with this suffix belongs to sync; nothing else in dataDir does.
const configEnvSuffix = ".config.env"

// SyncExec fetches config once per distinct (Account, App) among the
// box's exec-syncable routes and converges every such route's
// <dataDir>/<host>.config.env, calling bounce(host) whenever a file's
// content changed (including removal) so a running instance respawns
// with fresh env on its next wake. Die-free per app, like Sync.
func SyncExec(ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, dataDir string, bounce func(host string) error) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	type groupKey struct{ acct, app string }
	manifests := map[groupKey]*Manifest{}
	found := map[groupKey]bool{}
	for _, rt := range routes {
		if !execSyncable(rt) {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App}
		if _, done := found[k]; done {
			continue
		}
		m, ok, err := getIfExists(ctx, s, k.acct, k.app)
		if err != nil {
			fmt.Printf("  %s/%s: config fetch failed: %v\n", k.acct, k.app, err)
			// A fetch failure is NOT "absent": leave this app's files alone
			// this pass rather than removing config on a bucket blip.
			continue
		}
		found[k] = true
		if ok {
			manifests[k] = m
		}
	}
	for _, rt := range routes {
		if !execSyncable(rt) {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App}
		if !found[k] {
			continue // fetch failed this pass; converge next time
		}
		m := manifests[k] // nil = manifest object absent -> remove
		syncExecHost(rt, m, priv, dataDir, bounce)
	}
	// An empty route list is never authority to delete anything —
	// registry.Open silently creates an empty database on a wrong path or
	// an unmounted /data (same guard, same reason, as the unit-path Sync).
	if len(routes) == 0 {
		return nil
	}
	reapConfigEnv(routes, dataDir)
	return nil
}

// execSyncable: lifecycle-managed instances the ACTIVATOR spawns — and
// therefore whose environment this sweep can actually deliver. Mirrors
// the unit path's syncable() exclusions, then narrows to exec routes
// with a socket upstream: addr-upstream routes are proxy-only (the
// process behind them is externally managed) and unit routes belong to
// the root adopt path.
func execSyncable(rt registry.Route) bool {
	return rt.Kind == "instance" && rt.App != "" && !rt.Platform &&
		(rt.Status == "" || rt.Status == "ready") &&
		rt.Backing != registry.BackingUnit && rt.Socket != ""
}

// syncExecHost converges one route's config file. m == nil means the
// manifest object is absent from the bucket: remove the file (sync owns
// the namespace; a file with no manifest is a leftover, and leaving it
// would keep dead config flowing into spawns).
func syncExecHost(rt registry.Route, m *Manifest, priv *ecdh.PrivateKey, dataDir string, bounce func(host string) error) {
	if rt.Host == "" || rt.Host == "." || rt.Host == ".." || rt.Host != filepath.Base(rt.Host) {
		fmt.Printf("  %q: not a bare hostname, refusing to derive a config file path from it\n", rt.Host)
		return
	}
	path := filepath.Join(dataDir, rt.Host+configEnvSuffix)
	if m == nil {
		if err := os.Remove(path); err != nil {
			if !os.IsNotExist(err) {
				fmt.Printf("  %s: remove config for deleted manifest: %v\n", rt.Host, err)
			}
			return
		}
		fmt.Printf("  %s: manifest deleted, removed its config file\n", rt.Host)
		bounceLogged(rt.Host, bounce)
		return
	}
	cur, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		fmt.Printf("  %s: read %s: %v\n", rt.Host, path, err)
		return
	}
	rendered, err := RenderEnv(m, priv)
	if err != nil {
		fmt.Printf("  %s: render config: %v\n", rt.Host, err)
		return
	}
	if existed && bytes.Equal(cur, rendered) {
		return // up to date — stay quiet on the periodic tick
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, rendered, 0o600); err != nil {
		fmt.Printf("  %s: write %s: %v\n", rt.Host, path, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp) // don't leave rendered secrets behind
		fmt.Printf("  %s: rename %s: %v\n", rt.Host, path, err)
		return
	}
	fmt.Printf("  %s: config updated\n", rt.Host)
	bounceLogged(rt.Host, bounce)
}

// bounceLogged: bounce is best-effort — a failure is logged, never
// propagated; the file on disk is already correct and the next natural
// wake picks it up.
func bounceLogged(host string, bounce func(host string) error) {
	if bounce == nil {
		return
	}
	if err := bounce(host); err != nil {
		fmt.Printf("  %s: bounce after config change: %v\n", host, err)
	}
}

// reapConfigEnv deletes *.config.env (and stale *.config.env.tmp) for
// hosts with no route row at all. It matches ONLY sync's own suffix:
// <host>.env and <host>-sidecar.env are other owners' files and are
// never candidates, whatever their host's route state.
func reapConfigEnv(routes []registry.Route, dataDir string) {
	ents, err := os.ReadDir(dataDir)
	if err != nil {
		return
	}
	live := make(map[string]bool, len(routes))
	for _, rt := range routes {
		live[rt.Host] = true
	}
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), configEnvSuffix+".tmp") {
			// A crashed pass's leftover holds decrypted secrets and is
			// stale by construction once reap runs.
			if err := os.Remove(filepath.Join(dataDir, e.Name())); err != nil {
				fmt.Printf("  %s: remove stale config temp file: %v\n", e.Name(), err)
			}
			continue
		}
		if !strings.HasSuffix(e.Name(), configEnvSuffix) {
			continue
		}
		host := strings.TrimSuffix(e.Name(), configEnvSuffix)
		if live[host] {
			continue
		}
		if err := os.Remove(filepath.Join(dataDir, e.Name())); err != nil {
			fmt.Printf("  %s: remove orphaned config file: %v\n", host, err)
			continue
		}
		fmt.Printf("  %s: no route on this box, removed its config file\n", host)
	}
}
```

- [ ] **Step 4: Run the tests, then the package**

Run: `go test ./internal/appconfig/ -run TestSyncExec -v` → PASS, then `go test ./internal/appconfig/` → all pass (the unit-path tests must be untouched).

- [ ] **Step 5: Full suite + commit**

```bash
go build ./... && go vet ./... && go test ./...
git add internal/appconfig/syncexec.go internal/appconfig/syncexec_test.go
git commit -m "appconfig: SyncExec — exec-route config materialization into /data/<host>.config.env"
```

---

### Task 2: Spawn-time merge in `ExecBackend.Start`

**Files:**
- Modify: `internal/activator/backend_exec.go` (the `Start` method, ~line 218; `childEnv`/`withVar` at ~311)
- Modify: `internal/activator/activator_test.go` (append tests near the existing `childEnv` tests, ~line 1812)

**Interfaces:**
- Consumes: `appconfig.SyncExec`'s file contract — `<DataDir>/<host>.config.env`, optional, `readEnvFile`-parseable.
- Produces: `func mergeEnv(base, overlay map[string]string) map[string]string` (package-private) — overlay wins conflicts. Task 1's file feeds `base`; today's `<host>.env` feeds `overlay`.

- [ ] **Step 1: Write the failing tests**

Append to `internal/activator/activator_test.go`:

```go
// mergeEnv layers the sync-owned <host>.config.env UNDER the instance's
// own <host>.env: the instance file wins every conflict, which is what
// makes CARLOS_ADMIN_TOKEN structurally unclobberable from the bucket.
func TestMergeEnvInstanceFileWins(t *testing.T) {
	base := map[string]string{"A": "bucket", "B": "bucket-only", "CARLOS_ADMIN_TOKEN": "forged"}
	overlay := map[string]string{"A": "instance", "CARLOS_ADMIN_TOKEN": "real"}
	got := mergeEnv(base, overlay)
	if got["A"] != "instance" || got["B"] != "bucket-only" || got["CARLOS_ADMIN_TOKEN"] != "real" {
		t.Fatalf("mergeEnv = %v, want instance values winning and bucket-only surviving", got)
	}
	// Inputs must not be mutated (withVar's same discipline).
	if base["A"] != "bucket" || len(overlay) != 2 {
		t.Fatal("mergeEnv mutated an input map")
	}
}

func TestMergeEnvNilInputs(t *testing.T) {
	if got := mergeEnv(nil, map[string]string{"A": "1"}); got["A"] != "1" {
		t.Fatalf("nil base: got %v", got)
	}
	if got := mergeEnv(map[string]string{"A": "1"}, nil); got["A"] != "1" {
		t.Fatalf("nil overlay: got %v", got)
	}
	if got := mergeEnv(nil, nil); len(got) != 0 {
		t.Fatalf("nil/nil: got %v", got)
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/activator/ -run TestMergeEnv -v`
Expected: FAIL — `undefined: mergeEnv`.

- [ ] **Step 3: Implement**

In `backend_exec.go`, add next to `withVar`:

```go
// mergeEnv composes the child's env-file layers: base (the sync-owned
// <host>.config.env, bucket-derived) under overlay (the instance's own
// <host>.env). The overlay wins every conflict — CARLOS_ADMIN_TOKEN
// lives only in the instance file and must never be clobberable from
// the bucket, and a box-local override deliberately beats central
// config. Returns a fresh map; inputs are never mutated.
func mergeEnv(base, overlay map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(overlay))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}
```

In `Start` (the block reading the env file — currently:

```go
	// The env file is optional, like the unit's "-" prefix.
	fileEnv, err := readEnvFile(filepath.Join(b.DataDir, host+".env"))
	if err != nil && !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("read env file: %w", err)
	}
```

) change to:

```go
	// Two env layers, both optional like the unit's "-" prefix: the
	// sync-owned bucket config underneath, the instance's own file on
	// top (it wins conflicts — see mergeEnv).
	cfgEnv, err := readEnvFile(filepath.Join(b.DataDir, host+".config.env"))
	if err != nil && !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("read config env file: %w", err)
	}
	ownEnv, err := readEnvFile(filepath.Join(b.DataDir, host+".env"))
	if err != nil && !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("read env file: %w", err)
	}
	fileEnv := mergeEnv(cfgEnv, ownEnv)
```

Leave everything downstream (`childVars := fileEnv`, `withVar`, `childEnv`) exactly as is. Do NOT touch `StartSidecar`, `NextDue`, or any other `readEnvFile` call site — the token paths keep reading the instance file only.

- [ ] **Step 4: Run tests**

Run: `go test ./internal/activator/ -run 'TestMergeEnv|TestChildEnv' -v` → PASS, then `go test ./internal/activator/` → all pass.

- [ ] **Step 5: Full suite + commit**

```bash
go build ./... && go vet ./... && go test ./...
git add internal/activator/backend_exec.go internal/activator/activator_test.go
git commit -m "activator: layer sync-owned <host>.config.env under the instance env at spawn"
```

---

### Task 3: `Service.Bounce`

**Files:**
- Modify: `internal/activator/activator.go` (near `beginStopLocked`, ~line 680)
- Modify: `internal/activator/activator_test.go`

**Interfaces:**
- Consumes: existing `a.mu`, `a.entries map[string]*actEntry`, `actAwake`, `beginStopLocked`.
- Produces: `func (a *Service) Bounce(host string) bool` — Task 4 calls it; `true` means a running instance is now stopping.

- [ ] **Step 1: Write the failing test**

The file has an existing harness for waking instances through a fake backend — find the test that drives a wake to `actAwake` (search `actAwake` in activator_test.go) and follow its setup exactly. The test to add:

```go
// Bounce stops a running instance so its next wake respawns with fresh
// env (config delivery). It must be a no-op for unknown hosts and for
// entries not currently awake — never a spurious wake, never a panic.
func TestBounceStopsAwakeInstanceOnly(t *testing.T) {
	// [Use the existing wake-to-awake harness from this file: construct
	// Service with the fake backend, drive one wake for host
	// "b.example.com" to actAwake — copy the arrange block from the
	// nearest existing test that asserts an awake state.]
	a := newTestServiceAwake(t, "b.example.com") // helper extracted in this step if one doesn't exist
	if !a.Bounce("b.example.com") {
		t.Fatal("Bounce(awake host) = false, want true")
	}
	a.mu.Lock()
	st := a.entries["b.example.com"].state
	a.mu.Unlock()
	if st != actStopping {
		t.Fatalf("state after Bounce = %v, want actStopping", st)
	}
	if a.Bounce("b.example.com") {
		t.Fatal("Bounce(already stopping) = true, want false")
	}
	if a.Bounce("never-woken.example.com") {
		t.Fatal("Bounce(unknown host) = true, want false")
	}
}
```

If extracting `newTestServiceAwake` from an existing test requires more than moving the arrange block into a helper, STOP and report DONE_WITH_CONCERNS instead of inventing a new harness — the reviewer will judge.

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/activator/ -run TestBounce -v`
Expected: FAIL — `undefined: (*Service).Bounce` (or the helper).

- [ ] **Step 3: Implement**

In `activator.go`, directly after `beginStopLocked`:

```go
// Bounce initiates a graceful stop of host's RUNNING instance so that
// its next wake — the next request, or its schedule — respawns it with
// a freshly composed environment. This is config delivery's restart
// half: the analogue of the unit path's try-restart, with the same
// caveat that in-flight requests are not waited for. It never starts
// anything: not-awake (waking, stopping, asleep, unknown) is a no-op,
// and the instance picks the new config up at its natural next wake.
func (a *Service) Bounce(host string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.entries[host]
	if e == nil || e.state != actAwake {
		return false
	}
	a.beginStopLocked(e)
	return true
}
```

- [ ] **Step 4: Run tests**

Run: `go test ./internal/activator/ -run TestBounce -v` → PASS, then `go test ./internal/activator/` → all pass.

- [ ] **Step 5: Full suite + commit**

```bash
go build ./... && go vet ./... && go test ./...
git add internal/activator/activator.go internal/activator/activator_test.go
git commit -m "activator: Service.Bounce — stop a running instance so its next wake sees fresh env"
```

---

### Task 4: `configSyncLoop` in `carlos agent`

**Files:**
- Modify: `internal/host/agent.go` (new function near `adoptLoop` ~line 187; wiring in `RunAgent` ~line 145)

**Interfaces:**
- Consumes: `appconfig.SyncExec` (Task 1), `(*activator.Service).Bounce` (Task 3), existing `openDeployStore`, `appconfig.ParsePrivateKey`, `dataDir()`.
- Produces: the running loop; nothing downstream consumes it.

- [ ] **Step 1: Implement the loop** (no isolated unit test — the sweep and bounce are tested in Tasks 1 and 3; this is thin wiring following `adoptLoop`'s exact shape, which also has no loop test. The compile + full suite is the gate; say so in your report.)

Add after `adoptLoop`:

```go
// configSyncLoop delivers app config to exec-backed routes: hourly (plus
// a first pass ~1min after boot, like adoptLoop), materialize every
// exec-syncable route's <dataDir>/<host>.config.env from the bucket and
// bounce running instances whose config changed. Runs IN-PROCESS on
// purpose — /data is inside this unit's sandbox and the exec children
// are this process's own, so it can both write the files and restart
// the readers; the root adopt path keeps the unit-backed half
// (/etc/carlos/apps needs root). Inert until CARLOS_SECRETS_KEY is set,
// the same convention as every other optional loop.
func configSyncLoop(reg *registry.Registry, svc *activator.Service, dd string) {
	raw := os.Getenv("CARLOS_SECRETS_KEY")
	if raw == "" {
		log.Printf("agent: config sync loop disabled: CARLOS_SECRETS_KEY not set")
		return
	}
	priv, err := appconfig.ParsePrivateKey(raw, "CARLOS_SECRETS_KEY")
	if err != nil {
		log.Printf("agent: config sync loop disabled: %v", err)
		return
	}
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: config sync loop disabled: %v", err)
		return
	}
	bounce := func(host string) error {
		if svc == nil {
			return nil // no activator: files still converge for future spawns
		}
		if svc.Bounce(host) {
			log.Printf("agent: config changed, bounced %s", host)
		}
		return nil
	}
	log.Printf("agent: config sync loop armed (hourly + jitter)")
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = time.Hour + rand.N(10*time.Minute)
		if err := appconfig.SyncExec(ctx, reg, store, priv, dd, bounce); err != nil {
			log.Printf("agent: config sync: %v", err)
		}
	}
}
```

In `RunAgent`, after `go domainsLoop(...)`:

```go
	go configSyncLoop(reg, svc, dd)
```

(`svc` is in scope and may be nil when the activator isn't armed — the bounce closure handles it.)

- [ ] **Step 2: Build, vet, full test**

Run: `go build ./... && go vet ./... && go test ./...` — all green. `go vet` will catch a forgotten import (this function needs nothing new: `context`, `log`, `os`, `time`, `rand`, `appconfig`, `activator`, `registry` are already imported by agent.go).

- [ ] **Step 3: Commit**

```bash
git add internal/host/agent.go
git commit -m "host: configSyncLoop — in-process exec-route config delivery in carlos agent"
```

---

### Task 5: #14 advisory, registry Backing pin, docs

**Files:**
- Create: `internal/host/adopt_advice.go`
- Create: `internal/host/adopt_advice_test.go`
- Modify: `internal/host/agent.go` (`RunAdopt`, after the unit-path config sync block)
- Modify: `internal/registry/registry_test.go`
- Modify: `appconfig_cli.go` (genkey hint, ~line 240)
- Modify: `README.md` ("App config & secrets" section)
- Modify: `docs/superpowers/specs/2026-08-02-app-config-secrets-design.md` (§8 first bullet)

**Interfaces:**
- Produces: `func warnBackingMismatch(routes []registry.Route, unitActive func(host string) bool) []string` — returns the warned hosts (for the test); `RunAdopt` logs each.

- [ ] **Step 1: Write the failing tests**

Create `internal/host/adopt_advice_test.go`:

```go
package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// A route claiming exec backing while a carlos-app@<host> unit is ACTIVE
// is exactly the #14 shape (kass): adopt keeps working, but config sync
// silently skips the route. The adopt pass warns so the mismatch is
// visible in the hourly log instead of discovered by absence.
func TestWarnBackingMismatch(t *testing.T) {
	routes := []registry.Route{
		{Host: "mismatch.example.com", Kind: "instance", App: "kass"},                                  // exec-claimed, unit active -> warn
		{Host: "honest-unit.example.com", Kind: "instance", App: "kass", Backing: registry.BackingUnit}, // consistent
		{Host: "honest-exec.example.com", Kind: "instance", App: "kass"},                               // exec, no unit
		{Host: "alias.example.com", Kind: "instance", App: "kass", Platform: true},                     // aliases never warn
	}
	active := map[string]bool{"mismatch.example.com": true, "honest-unit.example.com": true}
	got := warnBackingMismatch(routes, func(h string) bool { return active[h] })
	if len(got) != 1 || got[0] != "mismatch.example.com" {
		t.Fatalf("warned = %v, want exactly [mismatch.example.com]", got)
	}
}
```

Append to `internal/registry/registry_test.go`:

```go
// Backing must survive an Upsert/List round trip — the #14 incident was
// a route whose backing stamp went missing, and everything that branches
// on rt.Backing (activator dispatch, config sync scope) reasons from it.
func TestUpsertListRoundTripsBacking(t *testing.T) {
	r := openTestRegistry(t) // use this file's existing open helper; match its actual name
	if err := r.Upsert(Route{Host: "u.example.com", Kind: "instance", App: "a", Backing: BackingUnit}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	routes, err := r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(routes) != 1 || routes[0].Backing != BackingUnit {
		t.Fatalf("routes = %+v, want one route with Backing=unit", routes)
	}
}
```

(Adapt the helper name to whatever registry_test.go actually uses to open a test registry; if a Backing round-trip assertion already exists, extend it rather than duplicating and say so in the report.)

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/host/ -run TestWarnBackingMismatch -v` → FAIL `undefined: warnBackingMismatch`. `go test ./internal/registry/ -run TestUpsertListRoundTripsBacking -v` → PASS or FAIL depending on prior coverage; if it passes immediately, note that in the report (the pin is still worth keeping).

- [ ] **Step 3: Implement `internal/host/adopt_advice.go`**

```go
// Adopt-pass advisories: warnings about registry rows whose claims
// disagree with what systemd is actually running. Advisory only — the
// pass never mutates a route to "fix" it; the operator decides (see
// platform issue #14 for the kass incident that motivated this).
package host

import (
	"log"
	"os/exec"

	"github.com/carlosframework/platform/internal/registry"
)

// warnBackingMismatch reports hosts whose route claims exec backing
// ("" ) while a carlos-app@<host> unit is actively running — the state
// where release adoption still works but config sync silently skips the
// route. Returns the warned hosts; the caller logs them.
func warnBackingMismatch(routes []registry.Route, unitActive func(host string) bool) []string {
	var warned []string
	for _, rt := range routes {
		if rt.Kind != "instance" || rt.Platform || rt.Backing == registry.BackingUnit {
			continue
		}
		if unitActive(rt.Host) {
			warned = append(warned, rt.Host)
		}
	}
	return warned
}

// unitIsActive: the real systemd probe for warnBackingMismatch.
func unitIsActive(host string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", "carlos-app@"+host+".service").Run() == nil
}

// adviseBackingMismatches runs the advisory against live systemd and
// logs each finding — called from RunAdopt, root-side, where systemctl
// is reachable and the hourly log is read.
func adviseBackingMismatches(routes []registry.Route) {
	for _, h := range warnBackingMismatch(routes, unitIsActive) {
		log.Printf("adopt: route %s claims exec backing but carlos-app@%s is ACTIVE — stamp backing='unit' (see platform issue #14); config sync is skipping this route until then", h, h)
	}
}
```

In `RunAdopt` (agent.go), after the existing config-sync block (before the closing brace of the function), add:

```go
	if routes, err := reg.List(); err == nil {
		adviseBackingMismatches(routes)
	}
```

- [ ] **Step 4: Docs**

1. `appconfig_cli.go` genkey hint — replace the second stderr line:

```go
	fmt.Fprintln(os.Stderr, "note: config sync reaches unit-backed routes (carlos-app@) via the root adopt pass, "+
		"and exec-backed instance routes via the agent's in-process loop (materialized to /data/<host>.config.env; "+
		"the instance's own /data/<host>.env always wins conflicts)")
```

2. `README.md` — in "App config & secrets", replace the first operational note (unit-backed-only) with:

```markdown
- Delivery is split by backing: unit-backed routes (`Backing: "unit"`)
  materialize to `/etc/carlos/apps/<host>.env` via the hourly root
  `carlos adopt`; exec-backed instance routes (socket-upstream)
  materialize to `/data/<host>.config.env` via the agent's in-process
  hourly loop, which also bounces a running instance when its config
  changes. At spawn the instance's own `/data/<host>.env` is layered on
  top — it wins every conflict, so `CARLOS_ADMIN_TOKEN` and box-local
  overrides are never clobbered from the bucket. Addr-upstream
  (proxy-only) routes get no delivery — the process behind them is
  externally managed.
```

3. Parent spec §8 first bullet — append to the end of the "Exec-backed routes are out of scope" bullet:

```markdown
  *Addressed 2026-08-02 by `2026-08-02-exec-config-delivery-design.md`:
  exec delivery ships via a sync-owned `/data/<host>.config.env` layered
  under the instance's own env file at spawn.*
```

- [ ] **Step 5: Run tests, full suite, commit**

```bash
go test ./internal/host/ ./internal/registry/ -v -run 'TestWarnBackingMismatch|TestUpsertListRoundTripsBacking'
go build ./... && go vet ./... && go test ./...
git add internal/host/adopt_advice.go internal/host/adopt_advice_test.go internal/host/agent.go internal/registry/registry_test.go appconfig_cli.go README.md docs/superpowers/specs/2026-08-02-app-config-secrets-design.md
git commit -m "host: adopt-pass backing-mismatch advisory (#14), Backing round-trip pin, exec-delivery docs"
```

---

## Post-merge integration (controller, not a subagent task)

After the whole-branch review, fixes, and merge (merge-and-deploy-to-dev is pre-authorized; production is NOT):

1. Build linux-arm64 at the merge commit, stage to `s3://carlos-dev-640012953448/ops/`, install on `carlos-dev-ie` (i-05498eada6f0afd23, profile `kass`) via SSM: binary swap + `systemctl restart carlos-edge` — the same allowed pattern as tonight.
2. Live proof on dev's exec-backed `helloworld` route: `carlos env set -app helloworld CONFIG_PROOF=exec-shape` + `carlos secrets set -app helloworld PROOF_SECRET=...` (pubkey `BLsM2F4v+qdjgzFsJ8s6R87xHiVrDUdsv/zZ1i8guv6n/zBCSzcWJRNHcQdW6YqPSpgr8rY/RW3W2CWDRHmPGTU=`, bucket `carlos-dev-640012953448`); wait for/trigger the loop's first pass (restart of carlos-edge re-arms it with a ~1min first pass); verify `/data/helloworld.dev.oncarlos.com.config.env` exists 0600 with both values; hit `https://helloworld.dev.oncarlos.com` to wake the instance, then verify the child env via `sudo cat /proc/$(pgrep -f 'live/helloworld')/environ | tr '\0' '\n' | grep -E 'CONFIG_PROOF|PROOF_SECRET'` (SSM, root). Unset both vars after; verify the file converges to empty; delete the manifest test object is NOT needed (unset suffices — deletion path is unit-tested).
3. Stage `fix-kass-backing.sh` to `s3://carlos-flagship-271376211898/ops/` for the operator (surgical `UPDATE routes SET backing='unit' WHERE host='home.kass.training' AND backing=''` + verify SELECT) — do NOT run it; classifier + morning approval.
4. Update shared memory (session-exec-state) and comment on issue #14 that the advisory + pin shipped and the ops script is staged; production rollout of the new binary queued for the operator's morning.
