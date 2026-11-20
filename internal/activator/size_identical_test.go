package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// The byte-identical proof for the agent (#329, plan 3 Task 12): with no
// size column the activator makes no live size call, spawns every child at
// the tier main's Tier and TierOf seams give, and swaps exactly as main
// does (spec §5.4 rev 8: no exception). Every literal below was produced by
// main's own code at 953b9fda (the plan's merge base, ruling C9) through
// the same fixtures, and was confirmed unchanged at origin/main 6bead9d5.

// A wake, a swap and ten sweeps (with the backstop due and egress-only
// policy notes among them) make no size or readsize call, and every spawn
// runs at the seam's tier.
func TestNoSizeColumnSendsNoLiveCall(t *testing.T) {
	t.Parallel()
	t.Run("the seams", func(t *testing.T) {
		t.Parallel()
		// With an empty column the live tier is Tier's answer and a
		// generation's is TierOf's, verbatim, whatever they are: main's
		// ExecBackend.tier and GenTier (953b9fda). 3 GiB is no row of the
		// size table and still passes through.
		for _, c := range []struct{ live, build cgroup.Limit }{
			{cgroup.TierDefault, cgroup.TierChildren},
			{cgroup.TierChildren, cgroup.TierDefault},
			{cgroup.Limit{MemoryMax: 3 << 30}, cgroup.Limit{MemoryMax: 3 << 30}},
		} {
			eb := &ExecBackend{ServedPools: eligibleSharedPools,
				Tier:   func(registry.Route) cgroup.Limit { return c.live },
				TierOf: func(registry.Route, string) cgroup.Limit { return c.build },
			}
			rt := registry.Route{Host: "shop-a.example.com"}
			if got := eb.tier(rt); got != c.live {
				t.Errorf("tier = %+v, want Tier's %+v", got, c.live)
			}
			for name, gb := range map[string]interface {
				GenTier(registry.Route, string) cgroup.Limit
			}{"exec": eb, "split": &SplitBackend{Exec: eb}} {
				if got := gb.GenTier(rt, "v2"); got != c.build {
					t.Errorf("%s: GenTier(v2) = %+v, want TierOf's %+v", name, got, c.build)
				}
				if got := gb.GenTier(rt, ""); got != c.live {
					t.Errorf("%s: GenTier with no build = %+v, want Tier's %+v", name, got, c.live)
				}
			}
		}
		// No seam at all: main's default tier (953b9fda: 536870912).
		var bare ExecBackend
		if got := bare.tier(registry.Route{Host: "shop-a.example.com"}); got.MemoryMax != 536870912 {
			t.Errorf("nil Tier: %+v, want main's 536870912", got)
		}
	})
	t.Run("a spawn's cgroup", func(t *testing.T) {
		t.Parallel()
		// The files spawnInCgroup writes for the Tier seam's tier, as main
		// writes them (953b9fda; cgroup.procs holds pids and is left out).
		for _, c := range []struct {
			tier cgroup.Limit
			want []string
		}{
			{cgroup.TierDefault, []string{
				"carlos-exec@shop-a.example.com/memory.high=483183819",
				"carlos-exec@shop-a.example.com/memory.max=536870912",
				"carlos-exec@shop-a.example.com/memory.oom.group=1",
				"carlos-exec@shop-a.example.com/memory.swap.max=536870912",
				"cgroup.subtree_control=+cpu +memory +io +pids",
			}},
			{cgroup.TierChildren, []string{
				"carlos-exec@shop-a.example.com/memory.high=966367638",
				"carlos-exec@shop-a.example.com/memory.max=1073741824",
				"carlos-exec@shop-a.example.com/memory.oom.group=1",
				"carlos-exec@shop-a.example.com/memory.swap.max=1073741824",
				"cgroup.subtree_control=+cpu +memory +io +pids",
			}},
		} {
			if got := spawnCgroupFiles(t, c.tier); !slices.Equal(got, c.want) {
				t.Errorf("spawn at %d wrote\n%s\nmain (953b9fda) writes\n%s", c.tier.MemoryMax, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		}
	})
	for _, c := range []struct {
		name               string
		live, succ         cgroup.Limit
		liveMain, succMain int64 // main's figures (953b9fda)
	}{
		{"live TierDefault", cgroup.TierDefault, cgroup.TierChildren, 536870912, 1073741824},
		{"live TierChildren", cgroup.TierChildren, cgroup.TierDefault, 1073741824, 536870912},
	} {
		t.Run("a wake, a swap and ten sweeps, "+c.name, func(t *testing.T) {
			t.Parallel()
			// The tier seams are set before the fixture's first wake: the
			// running build v1 is the live tier, the release v2 the
			// successor's. Each wake's spawn tier is what ExecBackend
			// computes from the route the Service hands it (wakeTierBackend).
			var wb *wakeTierBackend
			sf := newSwapFixtureOn(t, func(b *fakeSwapBackend) Backend {
				b.tiers = map[string]cgroup.Limit{"v1": c.live, "v2": c.succ}
				wb = &wakeTierBackend{fakeSwapBackend: b, eb: &ExecBackend{ServedPools: eligibleSharedPools,
					Tier:   func(registry.Route) cgroup.Limit { return c.live },
					TierOf: func(_ registry.Route, build string) cgroup.Limit { return b.tiers[build] },
				}}
				return wb
			})
			f := sizeFixtureOf(sf)
			sweeps := 0
			sweep := func() { t.Helper(); f.sweep(t); sweeps++ }
			sweep()
			sweep()
			f.a.NoteSize(f.host) // an egress-only policy converge
			sweep()
			res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
			if res.Outcome != SwapDone {
				t.Fatalf("Swap = %+v", res)
			}
			f.routes.mu.Lock()
			rt := f.routes.rows[f.host]
			f.routes.mu.Unlock()
			if g, _ := f.b.lastGen(); res.Gen.Tier != c.succ || g.Tier != c.succ || g.Tier.MemoryMax != c.succMain {
				t.Fatalf("successor: result tier %+v, spawned at %+v; want TierOf's %+v (main: %d)", res.Gen.Tier, g.Tier, c.succ, c.succMain)
			}
			sweep()
			f.clk.advance(sizeBackstop)
			sweep()
			f.a.NoteSize(f.host)
			sweep()
			// The host sleeps on its idle timeout and wakes again.
			f.clk.advance(2 * time.Hour)
			f.a.sweepOnce()
			sweeps++
			waitFor(t, "the host asleep", func() bool { return f.a.entryCount() == 0 })
			arrangeAwake(t, f.a, rt)
			sweep()
			f.clk.advance(sizeBackstop)
			sweep()
			f.a.NoteSize(f.host)
			sweep()
			if sweeps != 10 {
				t.Fatalf("ran %d sweeps, want 10", sweeps)
			}
			if ev := f.sizeEvents(); len(ev) != 0 {
				t.Fatalf("size calls %v with no size column", ev)
			}
			// Both wakes spawned at the Tier seam's tier, main's figure.
			wakes := wb.wakeTiers()
			if len(wakes) != 2 {
				t.Fatalf("%d wakes spawned, want 2 (the fixture's and the re-wake)", len(wakes))
			}
			for i, got := range wakes {
				if got != c.live || got.MemoryMax != c.liveMain {
					t.Errorf("wake %d spawned at %+v; want the Tier seam's %+v (main: %d)", i+1, got, c.live, c.liveMain)
				}
			}
		})
	}
}

// wakeTierBackend is the swap fake whose wake (Start) records the tier
// ExecBackend would spawn the route at: eb.tier(rt), ExecBackend's own
// computation (the size column over the Tier seam), on the very route the
// Service passes to Start.
type wakeTierBackend struct {
	*fakeSwapBackend
	eb    *ExecBackend
	mu    sync.Mutex
	wakes []cgroup.Limit
}

func (b *wakeTierBackend) Start(ctx context.Context, rt registry.Route) (Proc, string, error) {
	b.mu.Lock()
	b.wakes = append(b.wakes, b.eb.tier(rt))
	b.mu.Unlock()
	return b.fakeSwapBackend.Start(ctx, rt)
}

func (b *wakeTierBackend) wakeTiers() []cgroup.Limit {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.wakes)
}

// sizeFixtureOf is newSizeFixture(t, "", 0) on an existing swap fixture:
// the local registry holds the entry's route, with no size.
func sizeFixtureOf(f *swapFixture) *sizeFixture {
	f.a.mu.Lock()
	rt := f.a.entries[f.host].route
	f.a.mu.Unlock()
	routes := &liveRoutes{rows: map[string]registry.Route{f.host: rt}}
	f.a.Routes = routes
	return &sizeFixture{swapFixture: f, routes: routes}
}

// spawnCgroupFiles spawns /bin/true through spawnInCgroup at tier, on a
// fake cgroup root, and lists every file written with its content, but
// cgroup.procs, which holds pids.
func spawnCgroupFiles(t *testing.T, tier cgroup.Limit) []string {
	t.Helper()
	root := t.TempDir()
	for _, f := range []string{"cgroup.procs", "cgroup.subtree_control"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := cgroup.SetupAt(root, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	b := ExecBackend{ServedPools: eligibleSharedPools, Cgroups: m, Tier: func(registry.Route) cgroup.Limit { return tier }}
	cmd, _, err := b.spawnInCgroup(registry.Route{Host: "shop-a.example.com"}, func() *exec.Cmd { return exec.Command("/bin/true") })
	if err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	var files []string
	err = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || info.Name() == "cgroup.procs" {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		files = append(files, rel+"="+string(raw))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	return files
}

// A swap from a build that declares children (v1, 1 GiB) to one that does
// not (v2, 512 MiB), with no size: the raise is 1 GiB + 512 MiB, the
// successor starts at 512 MiB and the parent is restored to 512 MiB, or,
// when the successor fails, to the incumbent's 1 GiB. Exactly main's order
// log (953b9fda), every event.
func TestNoSizeColumnSwapIsMains(t *testing.T) {
	t.Parallel()
	t.Run("switched", func(t *testing.T) {
		t.Parallel()
		f := newSwapFixture(t)
		f.b.tiers = map[string]cgroup.Limit{"v1": cgroup.TierChildren, "v2": cgroup.TierDefault}
		res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest)
		if res.Outcome != SwapDone || res.Gen.Tier.MemoryMax != 536870912 {
			t.Fatalf("Swap = %+v; main (953b9fda): done at 536870912", res)
		}
		// 953b9fda: the fixture's wake, then the swap's events.
		want := []string{
			"restore",
			"protect", // replicate before start (#1290)
			"start:instance",
			"raise:1073741824+536870912",
			"startGen:" + f.staged,
			fmt.Sprintf("switch:%d", res.Gen.N),
			"stop:instance",
			"restore:536870912",
		}
		if got := f.b.events(); !slices.Equal(got, want) {
			t.Fatalf("events\n%s\nmain (953b9fda)\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if g, _ := f.b.lastGen(); g.Tier.MemoryMax != 536870912 {
			t.Fatalf("the successor spawned at %+v; main (953b9fda): 536870912", g.Tier)
		}
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		f := newSwapFixture(t)
		f.b.tiers = map[string]cgroup.Limit{"v1": cgroup.TierChildren, "v2": cgroup.TierDefault}
		f.a.genHealth = func(context.Context, Gen) error { return errors.New("unhealthy: HTTP 503") }
		if res := f.a.Swap(context.Background(), f.attempt(ModeOverlap), f.newest); res.Outcome != SwapFailed {
			t.Fatalf("Swap = %+v; main (953b9fda): failed", res)
		}
		g, _ := f.b.lastGen()
		// 953b9fda: the fixture's wake, then the failed swap's events.
		want := []string{
			"restore",
			"protect", // replicate before start (#1290)
			"start:instance",
			"raise:1073741824+536870912",
			"startGen:" + f.staged,
			fmt.Sprintf("stop:gen:%d", g.N),
			"restore:1073741824",
		}
		if got := f.b.events(); !slices.Equal(got, want) {
			t.Fatalf("events\n%s\nmain (953b9fda)\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if g.Tier.MemoryMax != 536870912 {
			t.Fatalf("the successor spawned at %+v; main (953b9fda): 536870912", g.Tier)
		}
	})
}
