package host

import (
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestProvisioningLoopsShareThePolicyCache pins the app policy cache's
// wiring (#328, #329; spec §3a): RunAgent builds one cache after arming the
// change index, and both provisioning loops hand that same cache to every
// pass. A second cache, or a throwaway one per pass, would multiply the
// policy reads the budget allows. Not parallel: it swaps the armed watch
// and the armed cache.
func TestProvisioningLoopsShareThePolicyCache(t *testing.T) {
	prevWatch, prevCache := armedChangeWatch.Load(), armedPolicyCache.Load()
	t.Cleanup(func() {
		armedChangeWatch.Store(prevWatch)
		armedPolicyCache.Store(prevCache)
	})
	armedChangeWatch.Store(release.NewChangeWatch(release.NewDirStore(t.TempDir())))
	armedPolicyCache.Store(nil)

	armPolicyCache()
	built := armedPolicyCache.Load()
	if built == nil {
		t.Fatal("armPolicyCache built no cache")
	}
	reg := testRegistry(t)
	noEnv := func(string) string { return "" }
	a, b := BoxProvisionConfig(reg, noEnv, nil, nil), BoxProvisionConfig(reg, noEnv, nil, nil)
	if a.Policies != built || b.Policies != built {
		t.Fatalf("pass configs carry caches %p and %p, want the armed %p in both", a.Policies, b.Policies, built)
	}

	// Both loops build their pass config through BoxProvisionConfig, and
	// RunAgent arms the cache after the change index (syntactic: a loop
	// that builds its config another way fails here).
	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	if n := strings.Count(text, "configuredClaimProvision(provisionTickConfig("); n != 1 {
		t.Fatalf("agent.go builds a pass config outside BoxProvisionConfig (%d sites, want 1)", n)
	}
	if n := strings.Count(text, "BoxProvisionConfig(reg, os.Getenv, judge, configure)"); n != 2 {
		t.Fatalf("agent.go has %d BoxProvisionConfig(reg, os.Getenv, judge, configure) calls, want 2 (fastConvergeLoop and instancesLoop)", n)
	}
	for _, loop := range []string{"func fastConvergeLoop(", "func instancesLoop("} {
		i := strings.Index(text, loop)
		if i < 0 {
			t.Fatalf("agent.go has no %s", loop)
		}
		body := text[i:]
		if j := strings.Index(body[1:], "\nfunc "); j >= 0 {
			body = body[:j+1]
		}
		if !strings.Contains(body, "BoxProvisionConfig(reg, os.Getenv, judge, configure)") {
			t.Fatalf("%s...) does not build its pass config with BoxProvisionConfig", loop)
		}
	}
	arm, cache := strings.Index(text, "armChangeIndex(agentCtx"), strings.Index(text, "\t\tarmPolicyCache()")
	if arm < 0 || cache < 0 || cache < arm {
		t.Fatal("RunAgent must call armPolicyCache() after armChangeIndex")
	}
}
