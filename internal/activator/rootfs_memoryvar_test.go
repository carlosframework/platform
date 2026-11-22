package activator

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/instancectl"
)

// #892 S1 (spec 2026-11-11-stateless-replicas-production-scale-design.md
// §4 S1): web and every worker get CARLOS_MEMORY_MIB, the memory.max root
// is asked to start that unit at, in MiB; a tenant's file cannot set it;
// release, runs and sessions never carry it.

// The tenant's file tries to set the figure itself.
const memoryVarEnvFile = "SHOP_MODE=live\nCARLOS_MEMORY_MIB=99999\n"

var startRootfsMemRe = regexp.MustCompile(`^start-rootfs \S+ gen=7 memory_max=(\d+) `)

// webMemoryMaxAsked is the memory_max of root's start of generation 7.
func webMemoryMaxAsked(t *testing.T, ctl *fakeControl) int64 {
	t.Helper()
	for _, c := range ctl.callList() {
		if m := startRootfsMemRe.FindStringSubmatch(c); m != nil {
			n, err := strconv.ParseInt(m[1], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatalf("root was never asked to start generation 7: %q", ctl.callList())
	return 0
}

func TestRootfsWebMemoryVarIsTheLimitRootIsAsked(t *testing.T) {
	for _, size := range []string{"", "large", "xlarge"} {
		t.Run("size="+size, func(t *testing.T) {
			b, ctl := newRootfsBackend(t)
			rt := rootfsRoute(b)
			rt.Size = size
			startRootfsGen7(t, b, ctl, rt, memoryVarEnvFile)
			asked := webMemoryMaxAsked(t, ctl)
			if size != "" {
				s, _ := cgroup.SizeByName(size)
				if asked != s.Limit.MemoryMax {
					t.Fatalf("root was asked memory_max=%d for size %s, want %d", asked, size, s.Limit.MemoryMax)
				}
			}
			env := envMap(t, readLaunchNamed(t, b, rt, instancectl.GenLaunchFileName(7)).Env)
			if want := strconv.FormatInt(asked>>20, 10); env[memoryVar] != want {
				t.Errorf("%s = %q, want %q (memory_max %d)", memoryVar, env[memoryVar], want, asked)
			}
			if env["SHOP_MODE"] != "live" {
				t.Errorf("the tenant's own variable is gone: %v", env)
			}
		})
	}
}

func TestRootfsWorkerMemoryVarIsItsGenerationsTier(t *testing.T) {
	t.Parallel()
	b, ctl, rt, units := newWorkerBackend(t)
	web, g := startWorkerWeb(t, b, ctl, rt, units, memoryVarEnvFile)
	// A generation kept at a larger tier than the row's (a swap keeping the
	// incumbent's while a shrink waits): the worker follows the generation,
	// which is what root is asked for.
	xl, _ := cgroup.SizeByName("xlarge")
	g.Tier = xl.Limit
	units.set(instancectl.WorkerUnitName(rt.Host, "jobs"), "active", "inv1", true)
	before := len(ctl.callList())
	wp, err := b.LaunchRootfsWorker(context.Background(), rt, "jobs", g, web)
	if err != nil {
		t.Fatalf("LaunchRootfsWorker: %v", err)
	}
	t.Cleanup(func() { stopWorker(t, wp) })
	want := fmt.Sprintf("start-rootfs-worker %s jobs memory_max=%d ", rt.Host, xl.Limit.MemoryMax)
	if calls := ctl.callList()[before:]; len(calls) != 1 || len(calls[0]) < len(want) || calls[0][:len(want)] != want {
		t.Fatalf("root was asked %q, want a start beginning %q", calls, want)
	}
	env := envMap(t, readLaunchNamed(t, b, rt, instancectl.WorkerLaunchFileName("jobs")).Env)
	if env[memoryVar] != "2048" {
		t.Errorf("worker %s = %q, want 2048", memoryVar, env[memoryVar])
	}
}

func TestRootfsOneShotsCarryNoMemoryVar(t *testing.T) {
	b, ctl := newRootfsBackend(t)
	rt := rootfsRoute(b)
	up, _ := startRootfsGen7(t, b, ctl, rt, memoryVarEnvFile)
	genEnv := up.LaunchEnv()
	if genEnv[memoryVar] != "99999" {
		t.Fatalf("the generation's file environment lost the tenant's value before the composer ran: %v", genEnv)
	}
	p := b.pathsFor(rt)
	for name, vars := range map[string]map[string]string{
		"run":     b.rootfsCmdVars(rt, genEnv, p.dbPath, "r1", filepath.Join(p.dataDir, CmdRunDirName, "r1")),
		"session": b.rootfsTTYVars(rt, genEnv, p.dbPath, "s1", "xterm"),
		"release": b.rootfsReleaseVars(rt, genEnv, p.dbPath),
	} {
		if v, ok := vars[memoryVar]; ok {
			t.Errorf("a %s carries %s=%q", name, memoryVar, v)
		}
	}
}

func TestWithMemoryVar(t *testing.T) {
	t.Parallel()
	in := map[string]string{memoryVar: "7", "A": "1"}
	for _, c := range []struct {
		max  int64
		want string
		set  bool
	}{
		{512 << 20, "512", true},
		{(1 << 30) + (1 << 19), "1024", true}, // rounded down
		{0, "", false},
		{-1, "", false},
	} {
		got := withMemoryVar(in, c.max)
		v, ok := got[memoryVar]
		if ok != c.set || v != c.want || got["A"] != "1" {
			t.Errorf("withMemoryVar(%d) = %v, want set=%v %q", c.max, got, c.set, c.want)
		}
	}
	if in[memoryVar] != "7" {
		t.Errorf("withMemoryVar wrote its argument: %v", in)
	}
}
