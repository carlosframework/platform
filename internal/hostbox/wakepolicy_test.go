package hostbox

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/genselect"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/release"
	"testing"
)

func TestWakePhaseK6(t *testing.T) {
	for _, tc := range []struct {
		kind, phase string
		probe, want bool
	}{
		{"serving", "", false, true}, {"serving", "", true, false},
		{"landing", "committed", false, true}, {"landing", "restored", false, false},
		{"landing", "probing", true, true}, {"reverting", "probed", false, true},
		{"restoring", "opened", false, true}, {"moving", "flipped", false, false},
	} {
		c := &hostclaim.Claim{Holder: &hostclaim.Holder{}, Op: hostclaim.Op{Kind: tc.kind, Phase: tc.phase, ID: "op", Exec: "box"}}
		if tc.kind == "serving" {
			c.Op.ID = ""
		}
		if got := WakePhase(c, "box", tc.probe) == nil; got != tc.want {
			t.Fatalf("%+v: %v", tc, got)
		}
		if WakePhase(c, "other", tc.probe) == nil {
			t.Fatal("foreign executor")
		}
	}
}
func TestHeldTimerPolicyOnlyOwningOperation(t *testing.T) {
	c := &hostclaim.Claim{Holder: &hostclaim.Holder{}, Op: hostclaim.Op{Kind: "landing", ID: "landing", Exec: "box"}}
	p := Policy{Held: func(context.Context, string) (string, error) { return "landing", nil }, Moves: func(context.Context, *hostclaim.Claim, Selection, hostwrite.Identity) error { return nil }}
	s := Selection{Host: "x.example", Box: "box", Op: "landing", Action: "held-timers"}
	if err := p.Check(context.Background(), c, s, hostwrite.Identity{}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"timer-delivery", "config", "release"} {
		s.Action = action
		if p.Check(context.Background(), c, s, hostwrite.Identity{}) == nil {
			t.Fatal(action)
		}
	}
	s.Action = "held-timers"
	s.Op = "previous"
	if p.Check(context.Background(), c, s, hostwrite.Identity{}) == nil {
		t.Fatal("stale op")
	}
}
func TestWriterColdOnlyEvenWithCertificate(t *testing.T) {
	evidenceCalls := 0
	w := Writer{Claims: release.NewDirStore(t.TempDir()), Box: "box", Region: "ie", AdmissionEvidence: func(context.Context, hostclaim.Observed, hostclaim.Admission, *genselect.Plan) error {
		evidenceCalls++
		return nil
	}}
	obs := hostclaim.Observed{Host: "x.example", ETag: "one", Claim: &hostclaim.Claim{Holder: &hostclaim.Holder{}}}
	for _, in := range []hostclaim.Admission{{Box: "box", Region: "ie", Mode: "warm", PredecessorCertified: true}, {Box: "box", Region: "ie", Mode: "cold", NewGeneration: "next", PredecessorCertified: true}} {
		if _, err := w.Admit(context.Background(), obs, in, nil); !errors.Is(err, ErrUnsupported) {
			t.Fatal(err)
		}
	}
	if evidenceCalls != 0 {
		t.Fatal("certificate provider consulted", evidenceCalls)
	}
}

func TestPolicyOrdinaryWakeAfterReleaseHold(t *testing.T) {
	for _, phase := range []struct{ kind, phase string }{{"landing", "committed"}, {"reverting", "probed"}, {"reverting", "opened"}, {"restoring", "probed"}, {"restoring", "opened"}} {
		c := &hostclaim.Claim{Holder: &hostclaim.Holder{}, Op: hostclaim.Op{Kind: phase.kind, Phase: phase.phase, ID: "op", Exec: "box"}}
		p := Policy{Held: func(context.Context, string) (string, error) { return "", nil }, Moves: func(context.Context, *hostclaim.Claim, Selection, hostwrite.Identity) error { return nil }}
		s := Selection{Host: "x.example", Box: "box", Op: "op"}
		for _, action := range []string{"restore", "spawn", "seed", "writer", "install"} {
			s.Action = action
			if err := p.Check(t.Context(), c, s, hostwrite.Identity{}); err != nil {
				t.Fatalf("%+v %s: %v", phase, action, err)
			}
		}
		for _, action := range []string{"held-config", "held-release", "held-timers", "config", "timers"} {
			s.Action = action
			if p.Check(t.Context(), c, s, hostwrite.Identity{}) == nil {
				t.Fatalf("unheld %s accepted", action)
			}
		}
		s.Action = "spawn"
		c.Op.Phase = "probing"
		if p.Check(t.Context(), c, s, hostwrite.Identity{}) == nil {
			t.Fatal("ordinary wake in probing")
		}
		c.Op.Phase = phase.phase
		s.Op = "other"
		if p.Check(t.Context(), c, s, hostwrite.Identity{}) == nil {
			t.Fatal("stale op")
		}
	}
}
