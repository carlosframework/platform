package execsandbox

import (
	"fmt"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
)

func TestParseExecSandbox(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want Configured
	}{{"", Auto}, {"auto", Auto}, {"systemd", Systemd}, {"gvisor", GVisor}} {
		got, err := Parse(func(key string) string {
			if key != "CARLOS_EXEC_SANDBOX" {
				t.Fatalf("key %q", key)
			}
			return tc.raw
		})
		if err != nil || got != tc.want {
			t.Fatalf("%q: %q %v", tc.raw, got, err)
		}
	}
	for _, raw := range []string{" auto", "auto ", "\tgvisor", "gvisor\n", "GVisor", "SYSTEMD", "unknown"} {
		if _, err := Parse(func(string) string { return raw }); err == nil || !strings.Contains(err.Error(), "EXEC-SANDBOX-CONFIG") {
			t.Errorf("%q: %v", raw, err)
		}
	}
}

func TestResolveExecSandbox(t *testing.T) {
	if AutoDemoGVisor {
		t.Fatal("auto rollout is not authorized")
	}
	for _, demo := range []bool{false, true} {
		for _, on := range []bool{false, true} {
			for _, configured := range []Configured{Auto, Systemd, GVisor} {
				want := EffectiveSystemd
				if configured == GVisor || configured == Auto && demo && on {
					want = EffectiveGVisor
				}
				if got := resolve(configured, demo, on); got != want {
					t.Errorf("%s/%v/%v: %s", configured, demo, on, got)
				}
			}
		}
		if Resolve(Auto, demo) != EffectiveSystemd {
			t.Fatal("shipped auto changed")
		}
	}
}

func TestPhysicalLimits(t *testing.T) {
	small, _ := cgroup.SizeByName("small")
	for _, tc := range []struct {
		tier cgroup.Limit
		want int64
	}{{small.Limit, 301989888}, {cgroup.Limit{MemoryMax: 1073741824}, 1107296256}} {
		before := tc.tier
		if got := Physical(tc.tier); got.MemoryMax != tc.want {
			t.Errorf("physical: %+v", got)
		}
		if before != tc.tier {
			t.Fatal("logical limit changed")
		}
		if GuestMemoryLimit(tc.tier) != tc.tier.MemoryMax/10*9 {
			t.Fatal("guest limit rounding")
		}
	}
	if GVisorOverhead != 32<<20 || GVisorTaskOverhead != 64 || PhysicalTasks(256) != 320 || PhysicalTasks(128) != 192 {
		t.Fatal("overhead")
	}
	if got := cgroup.SharesOf(small.Limit); got != (cgroup.Shares{CPUWeight: 50, CPUQuotaPercent: 50, IOWeight: 50}) {
		t.Fatal(got)
	}
}

func TestBundleDir(t *testing.T) {
	for _, id := range []string{"run-demo.example", "a", "A_1-x.y", strings.Repeat("a", 255)} {
		if !ValidID(id) || BundleDir(id) != "/run/carlos-control/oci/"+id {
			t.Errorf("valid id %q", id)
		}
	}
	for _, id := range []string{"", ".", "..", "../x", "/x", "a/b", `a\b`, "a%2fb", " a", "a ", "a\t", "a\n", "-x", "_x", strings.Repeat("a", 256), "é"} {
		if ValidID(id) || BundleDir(id) != "" {
			t.Errorf("unsafe id %q", id)
		}
	}
}

func TestAgentLaunchAllowed(t *testing.T) {
	for _, nested := range []bool{false, true} {
		for _, demo := range []bool{false, true} {
			for _, root := range []bool{false, true} {
				for _, role := range []string{"run", "gen", "seed", "cmd", "tty", "sidecar", "worker", "build", "probe", ""} {
					for _, runtime := range []string{"", "rootfs-v1", "unknown"} {
						for _, gen := range []uint64{0, 1} {
							l := Launch{Nested: nested, Demo: demo, ThroughRoot: root, Role: role, Runtime: runtime, Generation: gen}
							t.Run(fmt.Sprintf("%v", l), func(t *testing.T) {
								allowed := nested && demo && root && role == "run" && runtime == "" && gen == 0
								if err := AgentLaunchAllowed(EffectiveGVisor, l); (err == nil) != allowed {
									t.Fatalf("allowed=%v: %v", allowed, err)
								}
								if err := AgentLaunchAllowed(EffectiveSystemd, l); err != nil {
									t.Fatal(err)
								}
							})
						}
					}
				}
			}
		}
	}
}
