package activator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// withGoMemLimit defaults GOMEMLIMIT to 80 percent of the cgroup's
// memory.max for every size (#991), keeps whatever the app's own layers
// set verbatim (empty and unparsable included), sets nothing for a child
// the agent does not know to be capped, and never writes into the maps it
// is handed.
func TestWithGoMemLimit(t *testing.T) {
	want := map[string]string{"small": "214748360", "standard": "429496728", "large": "858993456", "xlarge": "1717986912",
		// #892 S2's fleet sizes.
		"4g": "3435973832", "6g": "5153960752", "8g": "6871947672", "12g": "10307921504", "16g": "13743895344", "24g": "20615843016", "32g": "27487790688", "48g": "41231686040", "96g": "82463372080", "192g": "164926744160"}
	for _, s := range cgroup.Sizes {
		child := map[string]string{"CARLOS_HOST": "h.example.com"}
		got := withGoMemLimit(child, map[string]string{"APP": "1"}, s.Limit)
		if got[goMemLimitVar] != want[s.Name] {
			t.Errorf("%s: GOMEMLIMIT = %q, want %q", s.Name, got[goMemLimitVar], want[s.Name])
		}
		if got["CARLOS_HOST"] != "h.example.com" {
			t.Errorf("%s: other variables lost: %v", s.Name, got)
		}
		if _, leaked := child[goMemLimitVar]; leaked {
			t.Errorf("%s: the caller's map was written", s.Name)
		}
	}
	small, _ := cgroup.SizeByName("small")
	for _, app := range []string{"512MiB", "", "lots", " 1GiB", "off"} {
		// The app's value is already in childVars (agentOwnedVars layers
		// over fileEnv); the default must leave it exactly as it is.
		fileEnv := map[string]string{goMemLimitVar: app}
		got := withGoMemLimit(map[string]string{goMemLimitVar: app}, fileEnv, small.Limit)
		if v, ok := got[goMemLimitVar]; !ok || v != app {
			t.Errorf("app set %q: child has %q (set=%v), want the app's value", app, v, ok)
		}
	}
	if got := withGoMemLimit(map[string]string{"A": "1"}, nil, cgroup.Limit{}); len(got) != 1 || got["A"] != "1" {
		t.Errorf("uncapped child: %v, want no GOMEMLIMIT", got)
	}
}

// withoutAgentGoMemLimit clears GOMEMLIMIT from this test process for the
// test's duration: childEnv hands an exec child the agent's environment,
// and an inherited value would hide what the spawn set.
func withoutAgentGoMemLimit(t *testing.T) {
	t.Helper()
	t.Setenv(goMemLimitVar, "")
	if err := os.Unsetenv(goMemLimitVar); err != nil {
		t.Fatal(err)
	}
}

// childEnvFile parses the env(1) dump stageRecordingLiveFullEnv's binary
// writes.
func childEnvFile(t *testing.T, path string) map[string]string {
	t.Helper()
	child := map[string]string{}
	for _, line := range strings.Split(waitForFileContent(t, path, 2*time.Second), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			child[k] = v
		}
	}
	return child
}

// A flat instance's exec child carries GOMEMLIMIT at 80 percent of the
// memory.max its own cgroup was given, for the row's size; an app-set
// value (here an empty one) runs instead, verbatim; and a child that runs
// uncapped sets none: no cgroup delegation, a host cgroup that could not
// be made (the manager's plain start), or a memory.max write that failed
// (Astra #991 R1 P2-1).
func TestFlatStartSetsGoMemLimitFromTheChildsCgroup(t *testing.T) {
	withoutAgentGoMemLimit(t)
	host := "gomem.example.com"
	for _, tc := range []struct {
		name, size, appEnv string
		delegated          bool
		// breakCgroup, when set, makes the start's cgroup fail under the
		// fake cgroupfs root before Start.
		breakCgroup func(t *testing.T, root string)
		want        string // "-": unset; "cgroup": GoMemLimitOf(memory.max)
	}{
		{name: "small", size: "small", delegated: true, want: "cgroup"},
		{name: "large", size: "large", delegated: true, want: "cgroup"},
		{name: "app sets it empty", size: "large", appEnv: "GOMEMLIMIT=\n", delegated: true, want: ""},
		{name: "app sets its own", size: "small", appEnv: "GOMEMLIMIT=100MiB\n", delegated: true, want: "100MiB"},
		{name: "uncapped", size: "large", want: "-"},
		{name: "cgroup cannot be made", size: "large", delegated: true, want: "-", breakCgroup: func(t *testing.T, root string) {
			// A file where the host's cgroup goes: MkdirAll fails, and the
			// flat start falls back to a plain, uncapped start.
			if err := os.WriteFile(filepath.Join(root, cgroup.ExecName(host)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "memory.max write fails", size: "large", delegated: true, want: "-", breakCgroup: func(t *testing.T, root string) {
			// A directory where memory.max goes: the write fails, and the
			// flat start runs the child uncapped.
			if err := os.MkdirAll(filepath.Join(root, cgroup.ExecName(host), "memory.max"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := testExecBackend(t)
			root := t.TempDir()
			if tc.delegated {
				for _, f := range []string{"cgroup.procs", "cgroup.subtree_control"} {
					if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				m, err := cgroup.SetupAt(root, t.Logf)
				if err != nil {
					t.Fatal(err)
				}
				b.Cgroups = m
			}
			if tc.breakCgroup != nil {
				tc.breakCgroup(t, root)
			}
			_, envPath := stageRecordingLiveFullEnv(t, b, host, "v1")
			if tc.appEnv != "" {
				if err := os.WriteFile(filepath.Join(b.DataDir, host+".config.env"), []byte(tc.appEnv), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rt := registry.Route{Host: host, Kind: "instance", Size: tc.size, Socket: filepath.Join(t.TempDir(), "instance.sock")}
			ctx, cancel := recordedCtx(2*time.Second, envPath)
			defer cancel()
			proc, _, _ := b.Start(ctx, rt) // the fake binary never binds; a health-wait error is expected
			if proc != nil {
				defer proc.Stop(context.Background())
			}
			got, set := childEnvFile(t, envPath)[goMemLimitVar]
			want := tc.want
			if want == "cgroup" {
				raw, err := os.ReadFile(filepath.Join(root, cgroup.ExecName(host), "memory.max"))
				if err != nil {
					t.Fatalf("memory.max not written: %v", err)
				}
				max, err := strconv.ParseInt(string(raw), 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				size, _ := cgroup.SizeByName(tc.size)
				if max != size.Limit.MemoryMax {
					t.Fatalf("memory.max = %d, want the %s size's %d", max, tc.size, size.Limit.MemoryMax)
				}
				want = strconv.FormatInt(cgroup.GoMemLimitOf(max), 10)
			}
			switch {
			case want == "-" && set:
				t.Fatalf("uncapped child has GOMEMLIMIT=%q, want none", got)
			case want != "-" && (!set || got != want):
				t.Fatalf("child GOMEMLIMIT = %q (set=%v), want %q", got, set, want)
			}
		})
	}
}

// nestedLaunchEnv is the environment spawnUnitFrom wrote to the run unit's
// launch file (generation 0).
func nestedLaunchEnv(t *testing.T, b *ExecBackend, rt registry.Route) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(provision.InstanceDir(b.DataDir, rt.Host), "launch.run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var l instancectl.Launch
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, kv := range l.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

// A nested instance's launch file carries GOMEMLIMIT at 80 percent of the
// memory_max root is asked to start the unit at (the slice's memory.max),
// for the row's size; an app-set value runs instead, verbatim.
func TestNestedStartSetsGoMemLimitFromTheTierRootApplies(t *testing.T) {
	withoutAgentGoMemLimit(t)
	for _, tc := range []struct {
		name, size, appEnv, want string // want "": GoMemLimitOf(memory_max)
	}{
		{name: "small", size: "small"},
		{name: "xlarge", size: "xlarge"},
		{name: "app sets its own", size: "large", appEnv: "GOMEMLIMIT=odd value\n", want: "odd value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctl := &fakeControl{inv: "inv1"}
			unit := &fakeUnit{}
			b, rt := nestedBackend(t, ctl, unit)
			rt.Size = tc.size
			if tc.appEnv != "" {
				dir := provision.InstanceDir(b.DataDir, rt.Host)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, rt.Host+".config.env"), []byte(tc.appEnv), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stopServing func()
			ctl.onStart = func() { stopServing = serveOK(t, rt.Socket) }
			defer func() {
				if stopServing != nil {
					stopServing()
				}
			}()
			unit.set("active", "inv1", true, true)
			p, _, err := b.Start(context.Background(), rt)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer func() {
				unit.set("inactive", "inv1", false, false)
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				_ = p.Stop(ctx)
			}()
			ctl.mu.Lock()
			maxes := append([]int64(nil), ctl.startMaxes...)
			ctl.mu.Unlock()
			size, _ := cgroup.SizeByName(tc.size)
			if len(maxes) != 1 || maxes[0] != size.Limit.MemoryMax {
				t.Fatalf("root was asked for memory_max %v, want [%d]", maxes, size.Limit.MemoryMax)
			}
			want := tc.want
			if want == "" {
				want = strconv.FormatInt(cgroup.GoMemLimitOf(maxes[0]), 10)
			}
			if got, set := nestedLaunchEnv(t, b, rt)[goMemLimitVar]; !set || got != want {
				t.Fatalf("launch GOMEMLIMIT = %q (set=%v), want %q", got, set, want)
			}
		})
	}
}

// Under gVisor the launch file carries no GOMEMLIMIT: root supplies its
// own fixed value to the sandbox and drops any the launch names
// (instance-exec's gvisorLauncher), so the agent writes none.
func TestNestedGVisorStartLeavesGoMemLimitToRoot(t *testing.T) {
	withoutAgentGoMemLimit(t)
	b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
	rt.Host = "bright-otter-42.ex.co"
	rt.Account, rt.App = "bab", "tmp-demo-bright-otter-42"
	rt.Provisioned, rt.Region, rt.Assigned = true, "fleet/demo", "demo-1"
	rt.DemoID, rt.DemoHost, rt.DemoLifetime = "AAAAAAAAAAAAAAAAAAAAAA", rt.Host, "life-1"
	rt.DemoExpiresAt = time.Now().Add(time.Hour).Unix()
	rt.DBPath = provision.NestedDBPath(b.DataDir, rt.Host)
	rt.Socket = filepath.Join(b.RunDirOverride, "instances", rt.Host, "app.sock")
	stageLive(t, b, rt.Host, "v1")
	b.SandboxEffective = execsandbox.EffectiveGVisor
	// Root's answer names the wrong family, so the start fails after the
	// launch file is written, before any handle exists to clean up.
	b.Control = sandboxAnswerControl{fakeControl: &fakeControl{}, answer: instancectl.StartResponse{
		Unit: instancectl.GVisorUnitName(rt.Host), Sandbox: execsandbox.EffectiveSystemd, InvocationID: "started"}}
	if p, _, err := b.spawnUnitFrom(context.Background(), rt, rt.Socket, 0, nil, cgroup.Limit{}); p != nil || err == nil {
		t.Fatalf("start: %v, %v; want the mismatch refusal", p, err)
	}
	env := nestedLaunchEnv(t, b, rt)
	if _, ok := env["CARLOS_HOST"]; !ok {
		t.Fatalf("launch env is not the instance's: %v", env)
	}
	if got, set := env[goMemLimitVar]; set {
		t.Fatalf("gVisor launch carries GOMEMLIMIT=%q, want none (root's own)", got)
	}
}

// tierSequence is a Tier provider answering each size in turn, smallest
// first: a launch that read the live tier twice would hand its env one
// size and its cgroup another (Astra #991 R1 P2-3). calls counts reads.
type tierSequence struct {
	mu    sync.Mutex
	calls int
}

func (s *tierSequence) tier(registry.Route) cgroup.Limit {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := cgroup.Sizes[s.calls%len(cgroup.Sizes)].Limit
	s.calls++
	return l
}

func (s *tierSequence) reads() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// A flat start reads the live tier once: the cgroup's memory.max and the
// child's GOMEMLIMIT come from that one read.
func TestFlatStartReadsTheLiveTierOnce(t *testing.T) {
	withoutAgentGoMemLimit(t)
	b := testExecBackend(t)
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
	b.Cgroups = m
	seq := &tierSequence{}
	b.Tier = seq.tier
	host := "gomem-once.example.com"
	_, envPath := stageRecordingLiveFullEnv(t, b, host, "v1")
	rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "instance.sock")}
	ctx, cancel := recordedCtx(2*time.Second, envPath)
	defer cancel()
	proc, _, _ := b.Start(ctx, rt) // the fake binary never binds; a health-wait error is expected
	if proc != nil {
		defer proc.Stop(context.Background())
	}
	got := childEnvFile(t, envPath)[goMemLimitVar]
	raw, err := os.ReadFile(filepath.Join(root, cgroup.ExecName(host), "memory.max"))
	if err != nil {
		t.Fatalf("memory.max not written: %v", err)
	}
	small, _ := cgroup.SizeByName("small")
	if string(raw) != strconv.FormatInt(small.Limit.MemoryMax, 10) {
		t.Fatalf("memory.max = %s, want the first read's %d", raw, small.Limit.MemoryMax)
	}
	if want := strconv.FormatInt(cgroup.GoMemLimitOf(small.Limit.MemoryMax), 10); got != want {
		t.Fatalf("child GOMEMLIMIT = %q, want %q (from memory.max)", got, want)
	}
	if n := seq.reads(); n != 1 {
		t.Fatalf("the live tier was read %d times, want 1", n)
	}
}

// startNested starts rt's generation-0 run unit through spawnUnitFrom with
// tier, and stops it at the test's end.
func startNested(t *testing.T, b *ExecBackend, ctl *fakeControl, unit *fakeUnit, rt registry.Route, tier cgroup.Limit) {
	t.Helper()
	unit.set("active", "inv1", true, true)
	p, _, err := b.spawnUnitFrom(context.Background(), rt, rt.Socket, 0, nil, tier)
	if err != nil {
		t.Fatalf("spawnUnitFrom: %v", err)
	}
	t.Cleanup(func() {
		unit.set("inactive", "inv1", false, false)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = p.Stop(ctx)
	})
}

// A nested start reads the live tier once (zero tier), and a tier its
// caller supplies at generation 0 is the one root is asked for, with no
// live read at all: either way the launch file's GOMEMLIMIT matches the
// memory_max root was asked to apply.
func TestNestedStartUsesOneTier(t *testing.T) {
	withoutAgentGoMemLimit(t)
	large, _ := cgroup.SizeByName("large")
	small, _ := cgroup.SizeByName("small")
	for _, tc := range []struct {
		name      string
		supplied  cgroup.Limit
		wantMax   int64
		wantReads int
	}{
		{name: "live tier, read once", wantMax: small.Limit.MemoryMax, wantReads: 1},
		{name: "supplied tier at generation 0", supplied: large.Limit, wantMax: large.Limit.MemoryMax, wantReads: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctl := &fakeControl{inv: "inv1"}
			unit := &fakeUnit{}
			b, rt := nestedBackend(t, ctl, unit)
			seq := &tierSequence{}
			b.Tier = seq.tier
			startNested(t, b, ctl, unit, rt, tc.supplied)
			ctl.mu.Lock()
			maxes := append([]int64(nil), ctl.startMaxes...)
			ctl.mu.Unlock()
			if len(maxes) != 1 || maxes[0] != tc.wantMax {
				t.Fatalf("root was asked for memory_max %v, want [%d]", maxes, tc.wantMax)
			}
			want := strconv.FormatInt(cgroup.GoMemLimitOf(maxes[0]), 10)
			if got := nestedLaunchEnv(t, b, rt)[goMemLimitVar]; got != want {
				t.Fatalf("launch GOMEMLIMIT = %q, want %q (from root's memory_max)", got, want)
			}
			if n := seq.reads(); n != tc.wantReads {
				t.Fatalf("the live tier was read %d times, want %d", n, tc.wantReads)
			}
		})
	}
}
