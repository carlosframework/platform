package console

import (
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func movePipe(chans ...release.PipelineChannel) *release.Pipeline {
	return &release.Pipeline{Schema: 1, Channels: chans}
}

// The bypass the union exists to close, and the reason guarding only the
// DESTINATION is not enough: the guarded channel is the one being LEFT, and
// the destination carries no rules at all.
func TestMoveGateTakesRulesFromTheChannelBeingLeft(t *testing.T) {
	p := movePipe(
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Rules: release.ChannelRules{PromoteApprovals: 2}},
	)
	passkey, approvals := moveGate(p, "production", "edge")
	if approvals != 2 {
		t.Fatalf("approvals = %d, want 2 — moving OFF a guarded channel serves its URL unreviewed code", approvals)
	}
	if passkey {
		t.Fatalf("passkey = true, want false — neither channel asks for one")
	}
}

// And the other half: guarding only the source would let a route be walked
// ONTO a channel whose policy the mover never met.
func TestMoveGateTakesRulesFromTheChannelBeingJoined(t *testing.T) {
	p := movePipe(
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Rules: release.ChannelRules{Passkey: true}},
	)
	passkey, approvals := moveGate(p, "edge", "production")
	if !passkey || approvals != 0 {
		t.Fatalf("passkey=%v approvals=%d, want true/0", passkey, approvals)
	}
}

// Each rule at its strictest, across both ends and both approval fields.
func TestMoveGateTakesTheMaximumAcrossBothEndsAndBothRules(t *testing.T) {
	p := movePipe(
		release.PipelineChannel{Name: "a", Rules: release.ChannelRules{ChangeApprovals: 3}},
		release.PipelineChannel{Name: "b", Rules: release.ChannelRules{PromoteApprovals: 1}},
	)
	if _, approvals := moveGate(p, "a", "b"); approvals != 3 {
		t.Fatalf("approvals = %d, want 3", approvals)
	}
	if _, approvals := moveGate(p, "b", "a"); approvals != 3 {
		t.Fatalf("approvals = %d (reversed), want 3 — the gate is symmetric", approvals)
	}
}

// A legacy app has no pipeline: the stable RUNG keeps the console's standing
// unconditional passkey, in BOTH directions, and nothing else is gated.
func TestMoveGateLegacyStableNeedsPasskeyBothDirections(t *testing.T) {
	if passkey, _ := moveGate(nil, "edge", "stable"); !passkey {
		t.Fatal("moving ONTO stable must need a passkey")
	}
	if passkey, _ := moveGate(nil, "stable", "edge"); !passkey {
		t.Fatal("moving OFF stable must need a passkey")
	}
	if passkey, approvals := moveGate(nil, "edge", "beta"); passkey || approvals != 0 {
		t.Fatalf("edge→beta on a legacy app must be free, got %v/%d", passkey, approvals)
	}
}

// canary/* is reserved platform namespace, outside every pipeline: always
// allowed, never gated, even when the app's real channels are strict.
func TestMoveGateCanaryIsUngated(t *testing.T) {
	p := movePipe(release.PipelineChannel{Name: "edge", Rules: release.ChannelRules{Passkey: true, PromoteApprovals: 2}})
	if passkey, approvals := moveGate(p, "canary/x", "canary/y"); passkey || approvals != 0 {
		t.Fatalf("canary→canary must be ungated, got %v/%d", passkey, approvals)
	}
	// But a canary END does not launder the OTHER end's rules.
	if passkey, approvals := moveGate(p, "canary/x", "edge"); !passkey || approvals != 2 {
		t.Fatalf("canary→edge must still meet edge's rules, got %v/%d", passkey, approvals)
	}
}

// A pipelined app whose channel names sit outside the legacy vocabulary must
// not pick up legacy rungs by accident: "production" is not "stable".
func TestMoveGatePipelinedNameIsNotALegacyRung(t *testing.T) {
	p := movePipe(
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "stable"}, // named like the rung, no rules declared
	)
	if passkey, approvals := moveGate(p, "edge", "stable"); passkey || approvals != 0 {
		t.Fatalf("a pipelined app governs its OWN channels: got %v/%d, want free", passkey, approvals)
	}
}
