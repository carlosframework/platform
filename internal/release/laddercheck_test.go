package release_test

import (
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The two channel names production is running on RIGHT NOW must never be
// refused by the ladder — go.tito.io follows canary/platform-adoption and
// keymail.dev follows canary/keymail. If these fail, production cannot deploy.
func TestLiveProductionChannelsAreNeverRefused(t *testing.T) {
	for _, ch := range []string{"canary/platform-adoption", "canary/keymail", "canary/console", "canary/rehearsal"} {
		rung, ok := release.Rung(ch)
		if !ok || rung != release.RungCanary {
			t.Fatalf("Rung(%q) = %q,%v — want canary,true", ch, rung, ok)
		}
		// Promotion INTO a canary channel from anywhere must be allowed.
		for _, from := range []string{"", "canary", "edge", "beta", "stable"} {
			if err := release.PromotionAllowed(from, release.RungCanary); err != nil {
				t.Errorf("PromotionAllowed(%q -> canary) refused: %v", from, err)
			}
		}
	}
}

// The skip that matters: nothing reaches stable without beta, and the refusal
// tells the operator the way out.
func TestEdgeToStableIsRefusedAndNamesTheBypass(t *testing.T) {
	err := release.PromotionAllowed(release.RungEdge, release.RungStable)
	if err == nil {
		t.Fatal("edge -> stable was allowed; the ladder means nothing")
	}
	if got := err.Error(); !contains(got, "-hotfix") {
		t.Errorf("refusal %q does not name -hotfix", got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
