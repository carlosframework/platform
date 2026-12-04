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

// TestHoldRewriteAfterRootAdmittedADeferredUpdateStillApplies is the
// RC-merge P1, through the agent's leg and root's apply as production wires
// them: the agent asks, root admits the pointer (its replay floor now names
// it) and defers (root participation is busy), then a hold write lands on
// the channel. The next attempt must apply: a holds-only rewrite is a new
// head, strictly after the one root admitted, carrying the same promote, so
// the agent keeps its deadline and root installs the release it deferred.
// Before the fix the rewrite was other bytes at the admitted stamp, and
// root refused it as a replay, terminally.
func TestHoldRewriteAfterRootAdmittedADeferredUpdateStillApplies(t *testing.T) {
	for _, held := range []string{"box-2", "box-1"} {
		name := "another box held"
		if held == "box-1" {
			name = "this box held, then the hold ends"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f, req := applyHappy(t)
			f.a.holdFleet, f.a.holdLabel = "fleet-a", "box-1"
			// The agent asks for itself: applyHappy's request and cache go.
			os.Remove(systemRequestPath(f.a.dataDir))
			os.RemoveAll(filepath.Dir(systemCachePath(f.a.dataDir, "v2")))
			getenv := func(k string) string {
				switch k {
				case systemChannelEnv:
					return "stable"
				case "CARLOS_FLEET":
					return "fleet-a"
				case "CARLOS_FLEET_BOX":
					return "box-1"
				}
				return ""
			}
			leg := systemLegForPreparation(f.store, f.pub, getenv, f.a.dataDir, f.a.optDir)
			leg.build, leg.platform, leg.logf = "v1", "linux-arm64", t.Logf
			clock := f.now
			leg.now = func() time.Time { return clock }
			ask := func() {
				leg.observe(ctx)
				leg.tick(ctx, clock) // downloads
				clock = clock.Add(2 * time.Second)
				leg.tick(ctx, clock) // asks root
			}

			// Root participation is busy: root admits the pointer, then defers.
			if err := f.a.participation.State.Write("shop.example.json", []byte(`{"Schema":1,"Status":"pending"}`)); err != nil {
				t.Fatal(err)
			}
			ask()
			if r := (systemRequest{}); readJSONFile(systemRequestPath(f.a.dataDir), &r) != nil || r.Version != "v2" {
				t.Fatal("the agent did not ask root: this test no longer reaches the case it is for")
			}
			if err := f.a.Run(ctx, false); err != nil {
				t.Fatal(err)
			}
			if r := f.result(); r == nil || r.Outcome != systemOutcomeDeferred {
				t.Fatalf("root's first answer = %+v, want deferred", r)
			}
			if floor, _ := readSystemFloor(f.a.optDir); floor["stable"].Pointer == "" || !floor["stable"].PromotedAt.Equal(req.PromotedAt) {
				t.Fatalf("root did not record the pointer before deferring (floor %+v): this test proves nothing", floor)
			}
			deadline := leg.pending.deadline

			// The hold write, and the operation ends.
			if _, err := release.SetSystemHolds(ctx, f.store, release.RootSigner(f.priv), release.SystemComponentRouter, "stable", f.now,
				func(h []release.SystemHold) ([]release.SystemHold, error) {
					return append(h, release.SystemHold{Fleet: "fleet-a", Label: held, SetBy: "ops@example.com", SetAt: f.now, Until: f.now.Add(time.Hour)}), nil
				}); err != nil {
				t.Fatal(err)
			}
			if err := f.a.participation.State.Remove("shop.example.json"); err != nil {
				t.Fatal(err)
			}
			if held == "box-1" {
				clock = clock.Add(time.Minute)
				ask()
				if err := f.a.Run(ctx, false); err != nil {
					t.Fatal(err)
				}
				if r := f.result(); r == nil || r.Outcome != systemOutcomeHeld {
					t.Fatalf("root's answer while held = %+v, want held", r)
				}
				f.now = f.now.Add(time.Hour + time.Second) // the hold ends, by both clocks
				clock = f.now
			}

			// The next attempt.
			clock = clock.Add(10 * time.Minute)
			ask()
			if leg.pending == nil || !leg.pending.deadline.Equal(deadline) || !leg.pending.promotedAt.Equal(req.PromotedAt) {
				t.Fatalf("the hold write moved the agent's pending %+v (deadline was %v): a hold write is not a promote", leg.pending, deadline)
			}
			if err := f.a.Run(ctx, false); err != nil {
				t.Fatal(err)
			}
			r := f.result()
			if r == nil || r.Outcome != systemOutcomeApplied || !r.matches("stable", "v2", req.PromotedAt) {
				t.Fatalf("the attempt after the hold write: result %+v, want applied under the original promote", r)
			}
			if bin, _ := os.ReadFile(systemBinaryPath(f.a.optDir)); !strings.Contains(string(bin), "carlos v2") {
				t.Fatal("the deferred release was never installed")
			}
		})
	}
}
