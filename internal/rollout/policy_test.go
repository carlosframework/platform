package rollout

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
)

func TestPolicyFromManifest(t *testing.T) {
	cases := []struct {
		m    *appconfig.Manifest
		want AppPolicy
	}{
		{nil, AppPolicy{Swap: activator.ModeOverlap, Concurrency: 1}},
		{&appconfig.Manifest{}, AppPolicy{Swap: activator.ModeOverlap, Concurrency: 1}},
		{&appconfig.Manifest{Swap: "overlap", SwapConcurrency: 4}, AppPolicy{Swap: activator.ModeOverlap, Concurrency: 4}},
		{&appconfig.Manifest{Swap: "hold"}, AppPolicy{Swap: activator.ModeHold, Concurrency: 1}},
		// A value this binary does not know never permits an overlap.
		{&appconfig.Manifest{Swap: "blue-green"}, AppPolicy{Swap: activator.ModeHold, Concurrency: 1}},
		{&appconfig.Manifest{SwapConcurrency: -3}, AppPolicy{Swap: activator.ModeOverlap, Concurrency: 1}},
	}
	for _, c := range cases {
		if got := PolicyFromManifest(c.m); got != c.want {
			t.Errorf("PolicyFromManifest(%+v) = %+v, want %+v", c.m, got, c.want)
		}
	}
}

func TestModesHoldIfEitherSaysHold(t *testing.T) {
	overlap, hold := AppPolicy{Swap: activator.ModeOverlap, Concurrency: 1}, AppPolicy{Swap: activator.ModeHold, Concurrency: 1}
	cases := []struct {
		p      AppPolicy
		demand string
		want   activator.SwapMode
	}{
		{overlap, "", activator.ModeOverlap},
		{overlap, "hold", activator.ModeHold},
		{hold, "", activator.ModeHold},
		{hold, "hold", activator.ModeHold},
		{overlap, "something-new", activator.ModeHold},
	}
	for _, c := range cases {
		if got := AttemptMode(c.p, c.demand); got != c.want {
			t.Errorf("AttemptMode(%v, %q) = %v, want %v", c.p.Swap, c.demand, got, c.want)
		}
		// Recovery reads the RETAINED demand with the CURRENT policy (spec
		// §4.2, round 12): an app switched to hold later still gets hold.
		if got := RecoveryMode(c.p, c.demand); got != c.want {
			t.Errorf("RecoveryMode(%v, %q) = %v, want %v", c.p.Swap, c.demand, got, c.want)
		}
	}
}

// Review focus 2: a bucket blip while the policy is read.
func TestPolicyCacheNeverGuessesOverlap(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var calls int
	var answer *appconfig.Manifest
	var fail error
	c := &policyCache{
		load: func(context.Context, string, string) (*appconfig.Manifest, error) {
			calls++
			return answer, fail
		},
		ttl: 30 * time.Second,
		now: func() time.Time { return now },
		m:   map[appKey]policyEntry{},
	}
	ctx := context.Background()
	fail = errors.New("SlowDown")
	if got := c.get(ctx, "bab", "blog"); got.Swap != activator.ModeHold {
		t.Fatalf("never-read policy = %v, want hold", got.Swap)
	}
	fail, answer = nil, &appconfig.Manifest{SwapConcurrency: 2}
	if got := c.get(ctx, "bab", "blog"); got != (AppPolicy{Swap: activator.ModeOverlap, Concurrency: 2}) {
		t.Fatalf("first read = %+v", got)
	}
	n := calls
	if c.get(ctx, "bab", "blog"); calls != n {
		t.Fatal("a fresh entry was read again inside the TTL")
	}
	now = now.Add(31 * time.Second)
	fail = errors.New("SlowDown")
	if got := c.get(ctx, "bab", "blog"); got != (AppPolicy{Swap: activator.ModeOverlap, Concurrency: 2}) {
		t.Fatalf("after a failed refresh = %+v, want the last known policy", got)
	}
}

func TestManagedIsTheActivatorsExecRoutes(t *testing.T) {
	cases := []struct {
		rt   registry.Route
		want bool
	}{
		{registry.Route{Kind: "instance", App: "blog", Status: "ready", Hibernate: true}, true},
		{registry.Route{Kind: "instance", App: "blog", Status: "ready"}, false},                                                 // a systemd unit, not an activator child
		{registry.Route{Kind: "instance", App: "blog", Status: "ready", Hibernate: true, Unit: "console.service"}, false},       // named-unit route (spec §13)
		{registry.Route{Kind: "instance", App: "blog", Status: "ready", Hibernate: true, Backing: registry.BackingUnit}, false}, // carlos-app@
		{registry.Route{Kind: "instance", App: "blog", Status: "ready", Hibernate: true, Platform: true}, false},
		{registry.Route{Kind: "sidecar", App: "eleven", Status: "ready"}, true},
		{registry.Route{Kind: "static", App: "site", Status: "ready", Hibernate: true}, false},
	}
	for _, c := range cases {
		if got := Managed(c.rt); got != c.want {
			t.Errorf("Managed(%+v) = %v, want %v", c.rt, got, c.want)
		}
	}
}
