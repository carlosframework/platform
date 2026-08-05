package main

// The ship-time capability declaration surface (cli.go): the one door an
// app's capability block gets into a release manifest through, and the
// refusals a human meets at their own terminal rather than on a box an hour
// later.

import (
	"context"
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// writeCapsFile drops a capability block at a temp path and returns it.
func writeCapsFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "capabilities.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestReadCapabilitiesRefusals: everything the strict decoder and
// ValidCapabilities refuse is refused HERE, before resolveMode, before a byte
// crosses any wire and before release.Ship is called — and every refusal
// names the offending thing, because "invalid capabilities" tells an operator
// nothing about which line of their block to fix.
func TestReadCapabilitiesRefusals(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		names string
	}{
		{"unknown capability name", `{"v":1,"daemon":true,"gpu":true}`, "gpu"},
		{"unsupported block version", `{"v":2,"daemon":true}`, "update the platform binary"},
		{"missing v", `{"daemon":true}`, `"v"`},
		{"not JSON at all", `not json`, "capabilities"},
		// The file holds EXACTLY the capabilities object — handing it a whole
		// manifest is refused (on the missing "v", which is checked before
		// the unknown-name sweep), never half-decoded into something.
		{"a whole manifest instead of the block", `{"schema":1,"app":"keymail"}`, `"v"`},
		{"non-privileged port", `{"v":1,"ports":[{"port":8080}]}`, "8080"},
		{"reserved port", `{"v":1,"ports":[{"port":22}]}`, "22"},
		{"reserved runtime_dir", `{"v":1,"runtime_dir":"carlos"}`, "carlos"},
		{"runtime_dir traversal", `{"v":1,"runtime_dir":"../etc"}`, "runtime_dir"},
		{"dbs with replicate app", `{"v":1,"data":{"replicate":"app","dbs":["x.db"]}}`, "dbs"},
		// An explicit null is refused rather than folded into "no
		// capabilities": a human who passed the flag meant to declare
		// something, and silently shipping nothing is config-that-lies.
		{"explicit null", `null`, "omit the flag"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := readCapabilities(writeCapsFile(t, c.body), "keymail")
			if err == nil {
				t.Fatalf("accepted %s, got %+v", c.body, got)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Fatalf("refusal %q does not contain %q", err, c.names)
			}
		})
	}

	if _, err := readCapabilities(filepath.Join(t.TempDir(), "nope.json"), "keymail"); err == nil {
		t.Fatal("a missing -capabilities file must be an error, not a silent nil")
	}

	// The app name reaches the gate: host_role derives a system user from it,
	// and an app name too long for one is refused at ship, where a human can
	// rename, rather than on a box where nobody can.
	long := strings.Repeat("a", 30)
	if _, err := readCapabilities(writeCapsFile(t, `{"v":1,"host_role":true}`), long); err == nil {
		t.Fatal("host_role on an over-long app name must be refused at ship")
	}
}

// TestReadCapabilitiesHappy: no flag means nil (and therefore a manifest
// byte-identical to yesterday's), and a valid block decodes whole.
func TestReadCapabilitiesHappy(t *testing.T) {
	got, err := readCapabilities("", "keymail")
	if err != nil || got != nil {
		t.Fatalf("no -capabilities = (%+v, %v), want (nil, nil)", got, err)
	}

	got, err = readCapabilities(writeCapsFile(t,
		`{"v":1,"command":"relay","daemon":true,"children":true,"runtime_dir":"keymail",`+
			`"ports":[{"port":25,"name":"mx"}],"data":{"replicate":"app"},"host_role":true}`), "keymail")
	if err != nil {
		t.Fatalf("readCapabilities: %v", err)
	}
	if got.V != 1 || got.Command != "relay" || !got.Daemon || !got.Children ||
		got.RuntimeDir != "keymail" || !got.HostRole {
		t.Fatalf("capabilities = %+v, want the declared block", got)
	}
	if len(got.Ports) != 1 || got.Ports[0].Port != 25 || got.Ports[0].Name != "mx" {
		t.Fatalf("ports = %+v, want [{25 mx}]", got.Ports)
	}
	if got.Data == nil || got.Data.Replicate != caps.DataReplicateApp {
		t.Fatalf("data = %+v, want replicate=app", got.Data)
	}
}

// TestShipDirectModeEmbedsTheCapabilityFile is the end-to-end direct-mode
// path: the flag's file lands in the immutable manifest in the bucket, and —
// the half that matters more — a ship WITHOUT the flag writes a manifest with
// no "capabilities" key at all. That second assertion is what keeps every
// re-ship of a pre-capabilities release idempotent: release.Ship's
// putImmutable compares bytes, so a manifest that grew an empty object would
// turn a harmless repeat into a permanent immutable-object conflict.
func TestShipDirectModeEmbedsTheCapabilityFile(t *testing.T) {
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)

	bin := filepath.Join(t.TempDir(), "carlos")
	if err := os.WriteFile(bin, []byte("binary bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	capsFile := writeCapsFile(t, `{"v":1,"daemon":true,"data":{"replicate":"platform","dbs":["console.db"]}}`)

	captureStdout(t)
	runShip([]string{"-app", "console", "-version", "abc1234", "-target", "linux-arm64",
		"-capabilities", capsFile, bin})
	runShip([]string{"-app", "console", "-version", "def5678", "-target", "linux-arm64", bin})

	ctx := context.Background()
	store := release.NewDirStore(dir)

	m, err := release.GetManifest(ctx, store, release.OpsAccount, "console", "abc1234")
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if m.Capabilities == nil || !m.Capabilities.Daemon {
		t.Fatalf("capabilities = %+v, want the declared block", m.Capabilities)
	}
	if d := m.Capabilities.Data; d == nil || d.Replicate != caps.DataReplicatePlatform ||
		len(d.DBs) != 1 || d.DBs[0] != "console.db" {
		t.Fatalf("data = %+v, want platform replication of console.db", d)
	}

	raw, _, err := store.Get(ctx, release.ManifestKey(release.OpsAccount, "console", "def5678"))
	if err != nil {
		t.Fatalf("read the flagless manifest: %v", err)
	}
	if strings.Contains(string(raw), "capabilities") {
		t.Fatalf("a ship with no -capabilities grew a key:\n%s", raw)
	}
}

// --- the grant door (Task 4) -------------------------------------------
//
// `carlos route -grant/-revoke` is the operator's door to a transfer of box
// authority, so its refusals are pinned as pure predicates: everything below
// is decided before the registry is opened for writing.

// TestGrantRailRefusals: every structural reason a grant or a revoke is
// refused from the row alone. The two row-shape refusals apply to a REVOKE
// as well — a row this verb does not own is not a row it should be rewriting
// in either direction.
func TestGrantRailRefusals(t *testing.T) {
	unit := registry.Route{Host: "keymail.dev", Kind: "instance", Backing: registry.BackingUnit, App: "keymail"}
	cases := []struct {
		name string
		rt   registry.Route
		tok  string
		says string
	}{
		{"reserved port", unit, "port:443", "reserved"},
		{"high port", unit, "port:8080", "1..1023"},
		{"nonsense token", unit, "gpu", "unknown grant token"},
		{"platform+canary row", func() registry.Route {
			rt := unit
			rt.Platform, rt.Canary = true, true
			return rt
		}(), "port:25", "does not own"},
		{"exec-child backing", func() registry.Route {
			rt := unit
			rt.Backing = ""
			return rt
		}(), "port:25", "unit-backed instance routes"},
		{"service route", func() registry.Route {
			rt := unit
			rt.Kind = "service"
			return rt
		}(), "host-role", "unit-backed instance routes"},
		{"static route", func() registry.Route {
			rt := unit
			rt.Kind = "static"
			rt.Backing = ""
			return rt
		}(), "port:25", "unit-backed instance routes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := grantRail(c.rt, c.tok)
			if err == nil {
				t.Fatalf("grantRail(%+v, %q) accepted; want a refusal", c.rt, c.tok)
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Fatalf("refusal %q does not say %q", err, c.says)
			}
		})
	}
	for _, tok := range []string{"port:25", "host-role"} {
		if err := grantRail(unit, tok); err != nil {
			t.Fatalf("grantRail(unit-backed instance, %q) = %v, want accepted", tok, err)
		}
	}
	// A plain Platform apex (not Canary) is grantable: nothing rebuilds that
	// row from derived values the way the canary-minting pass does.
	apex := unit
	apex.Platform = true
	if err := grantRail(apex, "port:25"); err != nil {
		t.Fatalf("grantRail(platform apex) = %v, want accepted", err)
	}
}

// TestPortGrantConflict: a privileged port can be held by exactly one process
// on one machine, so granting one already granted elsewhere on this box is
// refused NAMING the other host — the operator-facing half of the converge
// pass's own claim check, which otherwise would not run until an hour after
// the typing.
func TestPortGrantConflict(t *testing.T) {
	routes := []registry.Route{
		{Host: "keymail.dev", Caps: "host-role,port:25"},
		{Host: "console.example.com", Caps: "host-role"},
		{Host: "plain.example.com"},
	}
	err := portGrantConflict(routes, "other.example.com", "port:25")
	if err == nil {
		t.Fatal("granting a port another route already holds must be refused")
	}
	if !strings.Contains(err.Error(), "keymail.dev") {
		t.Fatalf("refusal %q does not name the route already holding the port", err)
	}
	// Re-granting to the route that already holds it is not a conflict with
	// itself — that path is the idempotent no-op, not a refusal.
	if err := portGrantConflict(routes, "keymail.dev", "port:25"); err != nil {
		t.Fatalf("re-granting to the holder = %v, want no conflict", err)
	}
	// A different port is free.
	if err := portGrantConflict(routes, "other.example.com", "port:465"); err != nil {
		t.Fatalf("port:465 = %v, want no conflict", err)
	}
	// host-role is never conflict-checked: the box role is not consumed by
	// being used, and two apps holding it is two operator decisions.
	if err := portGrantConflict(routes, "other.example.com", "host-role"); err != nil {
		t.Fatalf("host-role = %v, want no conflict even though another route holds it", err)
	}
	// A row whose caps column does not parse fails CLOSED, naming that row:
	// "I could not find out whether this port is claimed" is not a licence.
	bad := []registry.Route{{Host: "handedited.example.com", Caps: "port:25,gpu"}}
	err = portGrantConflict(bad, "other.example.com", "port:25")
	if err == nil {
		t.Fatal("an unreadable caps column on another row must fail the conflict check closed")
	}
	if !strings.Contains(err.Error(), "handedited.example.com") {
		t.Fatalf("refusal %q does not name the unreadable row", err)
	}
}

// TestRouteDaemonCheck pins the tri-state the -hibernate rail reads: a proven
// daemon, a proven non-daemon, and — the case that matters most — every way
// the comparison can fail to resolve, each of which reports UNPROVEN so the
// caller refuses rather than guesses. `carlos route` refuses on unproven;
// `carlos add` (provision time, no pubkey, no store, no release) proceeds on
// it, which is why the two are separated here rather than folded into a bool.
func TestRouteDaemonCheck(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := release.NewDirStore(dir)
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ship := func(app, version string, daemon bool) {
		t.Helper()
		m := release.Manifest{App: app, Version: version, Kind: "binary",
			Artifacts: map[string]release.Artifact{"linux-arm64": {}}}
		if daemon {
			m.Capabilities = &caps.Set{V: 1, Daemon: true}
		}
		if err := release.Ship(ctx, store, release.OpsAccount, m,
			map[string][]byte{"linux-arm64": []byte("bytes " + version)}); err != nil {
			t.Fatalf("ship %s %s: %v", app, version, err)
		}
	}
	ship("keymail", "abc1234", true)
	ship("kass", "def5678", false)
	ship("kass", "0badbad", true)
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "keymail", "canary/keymail", "abc1234"); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "kass", "canary/kass", "def5678"); err != nil {
		t.Fatal(err)
	}

	keymail := registry.Route{Host: "keymail.dev", App: "keymail", Channel: "canary/keymail"}
	daemon, note, proven := routeDaemonCheck(ctx, store, pub, release.OpsAccount, keymail)
	if !daemon || !proven {
		t.Fatalf("a declared daemon = (%v, %q, %v), want proven daemon", daemon, note, proven)
	}

	kass := registry.Route{Host: "kass.example.com", App: "kass", Channel: "canary/kass"}
	daemon, note, proven = routeDaemonCheck(ctx, store, pub, release.OpsAccount, kass)
	if daemon || !proven {
		t.Fatalf("a release with no daemon = (%v, %q, %v), want proven non-daemon", daemon, note, proven)
	}

	// BOTH versions count as "what this route runs": the one it serves now,
	// and the one its channel points at (what the next adopt converges onto).
	// A route still serving a daemon build may not hibernate just because the
	// channel has since moved to one that isn't.
	stale := kass
	stale.Version = "0badbad"
	daemon, note, proven = routeDaemonCheck(ctx, store, pub, release.OpsAccount, stale)
	if !daemon || !proven {
		t.Fatalf("a route still serving a daemon build = (%v, %q, %v), want proven daemon", daemon, note, proven)
	}

	// A route naming no app is PROVEN not a daemon: there is no release, so
	// there is nothing that could declare anything.
	daemon, _, proven = routeDaemonCheck(ctx, store, pub, release.OpsAccount, registry.Route{Host: "static.example.com"})
	if daemon || !proven {
		t.Fatalf("a route with no app = (%v, %v), want a proven non-daemon", daemon, proven)
	}

	// The four unproven shapes. Each must report proven=false, so `carlos
	// route -hibernate` refuses: "I could not find out" is never a licence.
	unproven := []struct {
		name  string
		store release.Store
		pub   ed25519.PublicKey
		rt    registry.Route
	}{
		{"no pubkey", store, nil, keymail},
		{"no store", nil, pub, keymail},
		{"unresolvable channel", store, pub, registry.Route{Host: "keymail.dev", App: "keymail", Channel: "canary/nope"}},
		// The channel resolves and its manifest declares no daemon, but the
		// version the route is actually SERVING has no readable manifest —
		// so half the question is unanswered, and half an answer is none.
		{"manifest missing for the served version", store, pub, func() registry.Route {
			rt := kass
			rt.Version = "9999999"
			return rt
		}()},
	}
	for _, c := range unproven {
		t.Run(c.name, func(t *testing.T) {
			_, note, proven := routeDaemonCheck(ctx, c.store, c.pub, release.OpsAccount, c.rt)
			if proven {
				t.Fatalf("%s reported a proven answer (%q); want unproven so the caller refuses", c.name, note)
			}
			if note == "" {
				t.Fatal("an unproven verdict must carry a note saying what could not be found out")
			}
		})
	}

	// A wrong key proves nothing either: the pointer's signature must verify.
	otherPub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, proven := routeDaemonCheck(ctx, store, otherPub, release.OpsAccount, keymail); proven {
		t.Fatal("a pointer signed by another key must not prove anything")
	}
}

// TestBackingRailRefusals: `carlos route -backing` is the migration door
// (app-capabilities design §5b/§5c), and its two row-shape refusals are
// structural — no flag overrides either. It is STRICTER than the channel and
// environment axes on platform rows: those refuse only Platform+Canary
// (rebuilt by the reconciler), this refuses a plain platform apex too,
// because a second carlos-app@ unit under an alias would claim ports and a
// state directory the real route already holds.
func TestBackingRailRefusals(t *testing.T) {
	instance := registry.Route{Host: "console.example.com", Kind: "instance", App: "console"}
	cases := []struct {
		name string
		rt   registry.Route
		says string
	}{
		{"platform apex", func() registry.Route {
			rt := instance
			rt.Platform = true
			return rt
		}(), "does not own"},
		{"platform+canary row", func() registry.Route {
			rt := instance
			rt.Platform, rt.Canary = true, true
			return rt
		}(), "does not own"},
		{"service route", func() registry.Route {
			rt := instance
			rt.Kind = "service"
			return rt
		}(), "only meaningful for an instance route"},
		{"static route", func() registry.Route {
			rt := instance
			rt.Kind = "static"
			return rt
		}(), "only meaningful for an instance route"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := backingRail(c.rt)
			if err == nil {
				t.Fatalf("backingRail(%+v) accepted; want a refusal", c.rt)
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Fatalf("refusal %q does not say %q", err, c.says)
			}
		})
	}
	// Both directions of the migration are the same verb on the same row, so
	// both must clear the rail from either starting value.
	if err := backingRail(instance); err != nil {
		t.Fatalf("backingRail(exec-backed instance) = %v, want accepted", err)
	}
	unit := instance
	unit.Backing = registry.BackingUnit
	if err := backingRail(unit); err != nil {
		t.Fatalf("backingRail(unit-backed instance) = %v, want accepted", err)
	}
}
