package activator

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// coldRoute is a second HA route no box has woken: its first request needs
// placement.
func coldRoute(s *haSvc) registry.Route {
	other := s.rt
	other.Host = "cold.example.net"
	other.App = "cold"
	return other
}

// nameRefusalScene is s with its route held by b, as seen from an entry that
// may not wake HA routes itself, and the holder decision for it.
func nameRefusalScene(t *testing.T) (*haSvc, func() boxchoice.WakeSnapshot, edge.ForwardDecision, *[]string) {
	t.Helper()
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	var suspects []string
	s.a.OnDepartureSuspect = func(ref string) { suspects = append(suspects, ref) }
	putLockFor(t, s.b, s.rt, leaseBody(t, heldByB, time.Now().Add(time.Minute)))
	snap := func() boxchoice.WakeSnapshot {
		v := placementSnapshot(time.Now())
		v.LocalDenied = true
		return v
	}
	d := s.a.ForwardTarget(context.Background(), s.rt, snap)
	if d.Ref != "b" || d.Kind != edge.Holder {
		t.Fatalf("holder decision %+v", d)
	}
	return s, snap, d, &suspects
}

// TestHolderUnreachableMarksPeer: an unreachable holder is suspect for its
// host and as a placement peer, and is reported to the departure check.
func TestHolderUnreachableMarksPeer(t *testing.T) {
	s, snap, d, suspects := nameRefusalScene(t)
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardUnreachable, Ref: d.Ref, Kind: d.Kind, Gen: d.Gen, PeerGen: d.PeerGen})
	if again := s.a.ForwardTarget(context.Background(), s.rt, snap); !again.Refuse {
		t.Fatalf("host after an unreachable holder: %+v, want the suspect refusal", again)
	}
	if !s.a.peers.snapshot(time.Now()).Suspect["b"] {
		t.Fatal("an unreachable holder is not placement-suspect")
	}
	if cold := s.a.ForwardTarget(context.Background(), coldRoute(s), snap); cold.Ref == "b" {
		t.Fatalf("a cold route was placed on a suspect peer: %+v", cold)
	}
	if len(*suspects) != 1 || (*suspects)[0] != "b" {
		t.Fatalf("departure suspects = %v, want [b]", *suspects)
	}
}

// TestHolderNameRefusalMarksNothing: a holder that refused one request's
// name in the TLS handshake was reached. Nothing is marked: not the host,
// not the box, not the placement peer, and no departure check.
func TestHolderNameRefusalMarksNothing(t *testing.T) {
	s, snap, d, suspects := nameRefusalScene(t)
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardNameRefused, Ref: d.Ref, Kind: d.Kind, Gen: d.Gen, PeerGen: d.PeerGen})
	if again := s.a.ForwardTarget(context.Background(), s.rt, snap); again.Refuse || again.Unavailable || again.Ref != "b" || again.Kind != edge.Holder {
		t.Fatalf("host after a name refusal: %+v, want the holder b", again)
	}
	if s.a.holders.failed.recent("b", time.Now()) {
		t.Fatal("a name refusal marked the box failed")
	}
	if s.a.peers.snapshot(time.Now()).Suspect["b"] {
		t.Fatal("a name refusal marked the placement peer")
	}
	if cold := s.a.ForwardTarget(context.Background(), coldRoute(s), snap); cold.Ref != "b" || cold.Unavailable {
		t.Fatalf("a cold route after a name refusal: %+v, want placement on b", cold)
	}
	if len(*suspects) != 0 {
		t.Fatalf("departure suspects = %v, want none", *suspects)
	}
}

// TestPlacementNameRefusalIsNotEvidence: the placement peers classifier
// ignores a name refusal, of any kind.
func TestPlacementNameRefusalIsNotEvidence(t *testing.T) {
	for _, kind := range []edge.ForwardKind{edge.Placement, edge.Recovery, edge.Holder} {
		now := time.Now()
		var p placementPeers
		token, _ := p.begin("b", now)
		p.note(edge.ForwardResult{Ref: "b", Kind: kind, PeerGen: token, Outcome: edge.ForwardNameRefused}, now)
		if p.snapshot(now).Suspect["b"] {
			t.Fatalf("kind %d: a name refusal marked the peer", kind)
		}
	}
}
