package release

import (
	"strings"
	"testing"
)

func TestRungOfChannel(t *testing.T) {
	cases := []struct {
		channel string
		rung    string
		ok      bool
	}{
		{"stable", RungStable, true},
		{"beta", RungBeta, true},
		{"edge", RungEdge, true},
		{"canary", RungCanary, true},
		{"canary/keymail", RungCanary, true},
		{"canary/platform-adoption", RungCanary, true},
		{"canary/rehearsal", RungCanary, true},
		{"canary/x", RungCanary, true},
		// Only canary nests, and only names in the frozen vocabulary are rungs.
		{"beta/x", "", false},
		{"stable/x", "", false},
		{"dev", "", false},
		{"wip", "", false},
		{"", "", false},
		{"canary/", "", false},
		{"canary/a/b", "", false},
	}
	for _, c := range cases {
		got, ok := Rung(c.channel)
		if got != c.rung || ok != c.ok {
			t.Errorf("Rung(%q) = (%q, %v), want (%q, %v)", c.channel, got, ok, c.rung, c.ok)
		}
	}
}

func TestRungIndexOrdersTheLadder(t *testing.T) {
	if RungIndex(RungCanary) != 0 || RungIndex(RungEdge) != 1 ||
		RungIndex(RungBeta) != 2 || RungIndex(RungStable) != 3 {
		t.Fatalf("ladder order wrong: canary=%d edge=%d beta=%d stable=%d",
			RungIndex(RungCanary), RungIndex(RungEdge), RungIndex(RungBeta), RungIndex(RungStable))
	}
	for _, unknown := range []string{"", "dev", "prod", "canary/x"} {
		if got := RungIndex(unknown); got != -1 {
			t.Errorf("RungIndex(%q) = %d, want -1", unknown, got)
		}
	}
}

func TestPromotionAllowedLegalTransitions(t *testing.T) {
	legal := []struct{ from, to string }{
		// The two ordered steps, which is the whole ladder above edge.
		{RungEdge, RungBeta},
		{RungBeta, RungStable},
		// A fresh build enters the ladder at edge (merging put it there).
		{"", RungEdge},
		// Canary has no gate in: production runs on canary/* channels today
		// and shipping to one is never refused, whatever the build is on.
		{"", RungCanary},
		{RungCanary, RungCanary},
		{RungEdge, RungCanary},
		{RungBeta, RungCanary},
		{RungStable, RungCanary},
	}
	for _, c := range legal {
		if err := PromotionAllowed(c.from, c.to); err != nil {
			t.Errorf("PromotionAllowed(%q, %q) = %v, want nil", c.from, c.to, err)
		}
	}
}

func TestPromotionAllowedRefusesSkipsAndNamesHotfix(t *testing.T) {
	refused := []struct{ from, to string }{
		{RungEdge, RungStable},   // the skip the ladder exists to stop
		{"", RungBeta},           // straight onto beta, having been nowhere
		{"", RungStable},         // straight onto stable, having been nowhere
		{RungCanary, RungEdge},   // nothing is promoted from canary to edge
		{RungCanary, RungBeta},   // ... nor past it
		{RungCanary, RungStable}, //
		{RungStable, RungBeta},   // no going back down the ladder
		{RungBeta, RungEdge},     //
		{RungEdge, RungEdge},     // same-rung re-promotion of another build
		{RungBeta, RungBeta},     //
		{RungStable, RungStable}, //
		{RungEdge, "dev"},        // not a rung at all
		{RungEdge, ""},           //
	}
	for _, c := range refused {
		err := PromotionAllowed(c.from, c.to)
		if err == nil {
			t.Errorf("PromotionAllowed(%q, %q) = nil, want a refusal", c.from, c.to)
			continue
		}
		if !strings.Contains(err.Error(), "-hotfix") {
			t.Errorf("PromotionAllowed(%q, %q) = %q, want the refusal to name -hotfix", c.from, c.to, err)
		}
	}
}
