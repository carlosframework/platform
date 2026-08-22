package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// --- root side: the marker write --------------------------------------------

// requestAgentBounce must claim NO cycle, twice over: true would print arm 3's
// "bounced exec instance" line for a cycle that has not happened (issue #110's
// lie again), and true would skip the try-restart fallthrough that is the only
// thing cycling issue #14's unstamped unit tenant.
func TestRequestAgentBounceWritesMarkerAndClaimsNoCycle(t *testing.T) {
	dd := t.TempDir()
	if requestAgentBounce(dd)("app.example.com") {
		t.Fatal("requestAgentBounce returned true — a request is not a bounce")
	}
	fi, err := os.Stat(bounceRequestPath(dd, "app.example.com"))
	if err != nil {
		t.Fatalf("marker not written: %v", err)
	}
	if runtime.GOOS != "windows" {
		if got := fi.Mode().Perm(); got != 0o644 {
			t.Fatalf("marker mode = %o, want 0644 (root writes it; the carlos-uid agent must read it)", got)
		}
	}
}

// The marker path is a root-privileged write derived from a registry column,
// so its shape is refused here even though hosts are validated at their own
// doors: nothing that is not a plain file name may reach filepath.Join.
func TestRequestAgentBounceRefusesNonPlainHostNames(t *testing.T) {
	dd := t.TempDir()
	req := requestAgentBounce(dd)
	for _, h := range []string{"", ".", "..", "../evil", "a/b", ".hidden"} {
		if req(h) {
			t.Fatalf("requestAgentBounce(%q) = true, want false", h)
		}
	}
	ents, err := os.ReadDir(dd)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(ents) != 0 {
		t.Fatalf("marker written for a non-plain host name: %v", ents[0].Name())
	}
}

// The root callback's exec arm writes the marker AND still falls through to
// try-restart, byte-identically to the nil-bounce dispatch it replaces —
// issue #14's unstamped unit tenant (an exec-backed route with an ACTIVE
// carlos-app@ unit) is cycled by that try-restart and by nothing else. Routes
// the systemctl half owns (unit backing, or a named unit) get NO marker: the
// two halves must never cycle the same process twice.
func TestRootRestartCallbackWritesMarkerAndStillTriesRestart(t *testing.T) {
	dd := t.TempDir()
	reg := restartTestRegistry(t)
	for _, rt := range []registry.Route{
		{Host: "exec.test", Kind: "instance", App: "a", Status: "ready"},
		{Host: "unit.test", Kind: "instance", App: "a", Status: "ready", Backing: registry.BackingUnit},
		{Host: "named.test", Kind: "instance", App: "a", Status: "ready", Unit: "console.service"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("upsert %s: %v", rt.Host, err)
		}
	}

	var tried, triedUnits []string
	restart := makeRestartRoute(reg,
		func(h string) { tried = append(tried, h) },
		func(u string) error { triedUnits = append(triedUnits, u); return nil },
		requestAgentBounce(dd))

	for _, h := range []string{"exec.test", "unit.test", "named.test"} {
		if err := restart(h); err != nil {
			t.Fatalf("restart(%s): %v", h, err)
		}
	}
	if _, err := os.Stat(bounceRequestPath(dd, "exec.test")); err != nil {
		t.Fatalf("no bounce marker for the exec route: %v", err)
	}
	for _, h := range []string{"unit.test", "named.test"} {
		if _, err := os.Stat(bounceRequestPath(dd, h)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("bounce marker written for %s — that half belongs to systemctl", h)
		}
	}
	if want := []string{"exec.test", "unit.test"}; !slices.Equal(tried, want) {
		t.Fatalf("try-restart saw %v, want %v (exec.test missing = the marker write ate the fallthrough)", tried, want)
	}
	if want := []string{"console.service"}; !slices.Equal(triedUnits, want) {
		t.Fatalf("named-unit try-restart saw %v, want %v", triedUnits, want)
	}
}

// --- agent side: consumption -------------------------------------------------

// Every marker is offered to the adjudicator and then removed — acted on or
// refused alike. A refusal means the request's reason is gone (the child is
// asleep, or already on the live build — every stale-marker outcome), and its
// answer cannot change until something writes a NEW marker; retrying it every
// tick would poll forever. Files outside the marker namespace are untouched.
func TestBounceRequestPassConsumesAndRemovesMarkers(t *testing.T) {
	dd := t.TempDir()
	req := requestAgentBounce(dd)
	req("a.test")
	req("b.test")
	// A suffix-only junk name parses to host "" — cleared, never adjudicated.
	if err := os.WriteFile(filepath.Join(dd, bounceRequestSuffix), []byte("junk\n"), 0o644); err != nil {
		t.Fatalf("write junk marker: %v", err)
	}
	// Bystanders in the same directory the relay must not touch.
	for _, f := range []string{"c.test.config.env", "restart-marks.json"} {
		if err := os.WriteFile(filepath.Join(dd, f), []byte("keep\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", f, err)
		}
	}

	var asked []string
	bounceRequestPass(dd, func(h string) bool { asked = append(asked, h); return h == "a.test" })

	sort.Strings(asked)
	if want := []string{"a.test", "b.test"}; !slices.Equal(asked, want) {
		t.Fatalf("adjudicated %v, want %v", asked, want)
	}
	for _, h := range []string{"a.test", "b.test"} {
		if _, err := os.Stat(bounceRequestPath(dd, h)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marker for %s not removed (refused markers must be cleared too)", h)
		}
	}
	if _, err := os.Stat(filepath.Join(dd, bounceRequestSuffix)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("suffix-only junk marker not removed")
	}
	for _, f := range []string{"c.test.config.env", "restart-marks.json"} {
		if _, err := os.Stat(filepath.Join(dd, f)); err != nil {
			t.Fatalf("bystander %s disturbed: %v", f, err)
		}
	}
}

// A box with no activator armed has no exec children at all, so its markers
// are cleared rather than hoarded — and nothing panics.
func TestBounceRequestPassWithNoActivatorClearsMarkers(t *testing.T) {
	dd := t.TempDir()
	requestAgentBounce(dd)("a.test")
	bounceRequestPass(dd, nil)
	if _, err := os.Stat(bounceRequestPath(dd, "a.test")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("marker not cleared on a box with no activator")
	}
}

// The relay must ride EVERY fast tick, not the serial: the root pass that
// writes markers is triggered by carlos-stage.path or the hourly timer, so
// its repoint lands AFTER the serial move this loop already consumed — gating
// consumption on the next move would sit on the request for minutes.
func TestFastTickConsumesBounceMarkersWithoutASerialMove(t *testing.T) {
	env := newFastFixture(t)
	requestAgentBounce(env.dataDir)("warm.test")

	var asked []string
	d := env.deps(nil)
	d.bounceLeg = func() {
		bounceRequestPass(env.dataDir, func(h string) bool { asked = append(asked, h); return false })
	}
	fastTick(context.Background(), d, time.Unix(1754640000, 0))

	if want := []string{"warm.test"}; !slices.Equal(asked, want) {
		t.Fatalf("adjudicated %v, want %v — the relay must run on a tick with no serial move", asked, want)
	}
	if _, err := os.Stat(bounceRequestPath(env.dataDir, "warm.test")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("marker not cleared")
	}
}

// --- end to end through the real option builder ------------------------------

// TestRootPassAsksAgentToBounceHibernatingExecRoute pins, through the real
// builder RunAdopt uses (rootPassOpts) and the real closure (makeRestartRoute
// wired the way rootRestartRoute wires it), that the ROOT adoption pass
// reaches the restart callback for a hibernate-FLAGGED exec route — which is
// every activator-minted instance (provision mints them hibernating) — and
// that what lands there is the bounce MARKER. Dropping RestartHibernating
// from rootPassOpts would silently restore the hardened-box bug (root
// repoints, the agent short-circuits on cur == ver, and a warm child serves
// the old binary for ConvergeGrace while X-Carlos-Version claims the new one)
// and no other test would fail.
func TestRootPassAsksAgentToBounceHibernatingExecRoute(t *testing.T) {
	env := newFastFixture(t)
	ctx := context.Background()
	plat := runtime.GOOS + "-" + runtime.GOARCH

	m := release.Manifest{
		App: "fastapp", Version: "v1", Kind: "binary",
		Artifacts: map[string]release.Artifact{plat: {}},
	}
	if err := release.Ship(ctx, env.store, "bab", m, map[string][]byte{plat: []byte("root build")}); err != nil {
		t.Fatalf("Ship: %v", err)
	}
	if err := release.Promote(ctx, env.store, env.priv, "bab", "fastapp", "canary/dev", "v1"); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	if err := env.reg.Upsert(registry.Route{
		Host: "warm.test", Kind: "instance", App: "fastapp", Channel: "canary/dev",
		Status: "ready", Hibernate: true,
	}); err != nil {
		t.Fatalf("upsert warm.test: %v", err)
	}
	env.addRoute(t, "plain.test", "canary/dev")

	restart := makeRestartRoute(env.reg,
		func(string) {},
		func(u string) error {
			t.Fatalf("named-unit arm fired for %q on a route that names no unit", u)
			return nil
		},
		requestAgentBounce(env.dataDir))

	if err := release.Pass(ctx, env.reg, env.store, env.pub, env.optDir, restart,
		rootPassOpts(env.dataDir, restart)...); err != nil {
		t.Fatalf("Pass: %v", err)
	}

	for _, h := range []string{"warm.test", "plain.test"} {
		if _, err := os.Stat(bounceRequestPath(env.dataDir, h)); err != nil {
			t.Fatalf("no bounce marker for %s: %v (warm.test missing = RestartHibernating dropped from rootPassOpts)", h, err)
		}
		if v, err := release.LiveVersion(env.optDir, h); err != nil || v != "v1" {
			t.Fatalf("%s live = %q, %v; want v1", h, v, err)
		}
	}
}
