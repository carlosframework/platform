package host

import (
	"context"
	"crypto/ed25519"
	"errors"
	"runtime"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/systemd"
)

// settleOutcomeThroughAdoption runs one adoption pass of v2 over two
// named-unit routes of one app that both run v1. The first restart the pass
// asks for returns first (an error settleUnit produced); every later one
// succeeds. It reports which hosts were restarted, which got the not-up
// recovery (WithRollbackRestart), which got the plain start, and the
// version each live link names after the pass.
func settleOutcomeThroughAdoption(t *testing.T, first error) (restarted, recovered, started []string, live map[string]string) {
	t.Helper()
	ctx := context.Background()
	optDir := t.TempDir()
	s := release.NewDirStore(t.TempDir())
	plat := runtime.GOOS + "-" + runtime.GOARCH
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := restartTestRegistry(t)
	hosts := []string{"a.console.test", "b.console.test"}
	for i, h := range hosts {
		// Different upstreams: two processes, so a not-up group rollback
		// does not take the other route with it.
		if err := reg.Upsert(registry.Route{Host: h, Kind: "instance", App: "console", Channel: "canary/console",
			Addr: []string{"127.0.0.1:8091", "127.0.0.1:8092"}[i], Status: "ready", Unit: "console-" + string(rune('a'+i)) + ".service"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"v1", "v2"} {
		m := release.Manifest{App: "console", Version: v, Kind: "binary", Artifacts: map[string]release.Artifact{plat: {}}}
		if err := release.Ship(ctx, s, "bab", m, map[string][]byte{plat: []byte("build " + v)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.StageArtifact(optDir, "bab", "v1", "console", []byte("build v1")); err != nil {
		t.Fatal(err)
	}
	for _, h := range hosts {
		if err := release.PointLive(context.Background(), nil, optDir, h, "bab", "v1", "console"); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.Promote(ctx, s, priv, "bab", "console", "canary/console", "v2"); err != nil {
		t.Fatal(err)
	}
	restart := func(h string) error {
		restarted = append(restarted, h)
		if len(restarted) == 1 {
			return first
		}
		return nil
	}
	_ = release.Pass(ctx, reg, s, pub, optDir, restart,
		release.WithStartUnit(func(h string) error { started = append(started, h); return nil }),
		release.WithRollbackRestart(func(h string) error { recovered = append(recovered, h); return nil }))
	live = map[string]string{}
	for _, h := range hosts {
		live[h], _ = release.LiveVersion(optDir, h)
	}
	return restarted, recovered, started, live
}

// A unit settle saw fail is a verdict through adoption: v2 is poisoned for
// the pass (the second route is not tried) and the route gets the not-up
// recovery, not the plain start.
func TestFailedSettleStillPoisonsAndRecovers(t *testing.T) {
	failed := settleUnit(&fakeUnits{shows: []unitProps{{ActiveState: "failed", SubState: "failed", InvocationID: "new"}}},
		"console-a.service", "old", opts(func() error { return nil }))
	var nu *release.UnitNotUpError
	if !errors.As(failed, &nu) {
		t.Fatalf("settle = %v, want UnitNotUpError for a failed unit", failed)
	}
	restarted, recovered, started, live := settleOutcomeThroughAdoption(t, failed)
	if len(restarted) != 1 {
		t.Fatalf("restarted %v, want one: a failed build poisons v2 for the pass", restarted)
	}
	if !slices.Equal(recovered, restarted) || len(started) != 0 {
		t.Fatalf("recovered %v, started %v; want the not-up recovery for %s and no plain start", recovered, started, restarted[0])
	}
	if live[restarted[0]] != "v1" {
		t.Fatalf("live = %v, want %s back on v1", live, restarted[0])
	}
}

// A settle that timed out observing the unit, through adoption: it is still
// not up, so the route gets the rollback restart (reset-failed and restart,
// which replaces whatever runs) and never the plain start; and it is
// temporary, so v2 is not poisoned and the second route still adopts it.
func TestTimedOutSettleRecoversWithoutPoisoning(t *testing.T) {
	timedOut := settleUnit(&showErrs{fakeUnits: &fakeUnits{}, err: &systemd.TimeoutError{Program: "systemctl", Verb: "show", Units: []string{"console-a.service"}, After: systemd.QueryTimeout}},
		"console-a.service", "old", opts(func() error { return nil }))
	restarted, recovered, started, live := settleOutcomeThroughAdoption(t, timedOut)
	if len(restarted) != 2 {
		t.Fatalf("restarted %v, want both routes: a timed-out observation must not poison v2 for the pass", restarted)
	}
	if !slices.Equal(recovered, restarted[:1]) || len(started) != 0 {
		t.Fatalf("recovered %v, started %v; want the rollback restart for %s and never a plain start", recovered, started, restarted[0])
	}
	if live[restarted[0]] != "v1" || live[restarted[1]] != "v2" {
		t.Fatalf("live = %v, want %s back on v1 and %s on v2", live, restarted[0], restarted[1])
	}
}
