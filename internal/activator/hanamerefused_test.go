package activator

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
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

// TestHolderNameRefusalMarksOnlyTheHost: a holder that refused one
// request's name in the TLS handshake was reached. Nothing is marked
// against the box: not holders.failed, not the placement peer, and no
// departure check, so another host is still placed on it. The refused host
// alone is suspect, and is not forwarded there again unread.
func TestHolderNameRefusalMarksOnlyTheHost(t *testing.T) {
	s, snap, d, suspects := nameRefusalScene(t)
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardNameRefused, Ref: d.Ref, Kind: d.Kind, Gen: d.Gen, PeerGen: d.PeerGen})
	if s.a.holders.failed.recent("b", time.Now()) {
		t.Fatal("a name refusal marked the box failed")
	}
	if s.a.peers.snapshot(time.Now()).Suspect["b"] {
		t.Fatal("a name refusal marked the placement peer")
	}
	if len(*suspects) != 0 {
		t.Fatalf("departure suspects = %v, want none", *suspects)
	}
	if cold := s.a.ForwardTarget(context.Background(), coldRoute(s), snap); cold.Ref != "b" || cold.Unavailable {
		t.Fatalf("another host after a name refusal: %+v, want placement on b", cold)
	}
	if _, positive, _ := s.a.holders.get(s.rt.Host); positive {
		t.Fatal("the refused host's holder entry is still a plain positive")
	}
}

// TestPlacementNameRefusalPlacesTheHostElsewhere: a placement target that
// refused the host's name is left out of that host's next placement, which
// goes to another eligible box, while another host is still placed on it.
func TestPlacementNameRefusalPlacesTheHostElsewhere(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	snap := func() boxchoice.WakeSnapshot {
		v := placementSnapshot(time.Now())
		v.LocalDenied = true
		c := v.Serving[1]
		c.BoxID, c.MemFreeMiB = "c", 60
		v.Serving = append(v.Serving, c)
		return v
	}
	d := s.a.ForwardTarget(context.Background(), s.rt, snap)
	if d.Ref != "b" || d.Kind != edge.Placement {
		t.Fatalf("first placement %+v, want b", d)
	}
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardNameRefused, Ref: d.Ref, Kind: d.Kind, Gen: d.Gen, PeerGen: d.PeerGen})
	if next := s.a.ForwardTarget(context.Background(), s.rt, snap); next.Ref != "c" || next.Kind != edge.Placement {
		t.Fatalf("the refused host's next placement %+v, want c", next)
	}
	if cold := s.a.ForwardTarget(context.Background(), coldRoute(s), snap); cold.Ref != "b" {
		t.Fatalf("another host's placement %+v, want b", cold)
	}
}

// TestCachedHolderNameRefusalRereadsTheLock: a cached holder that refused
// the host's name is read again; a release found by that read is placed
// on another box, even the clean releaser that refused it.
func TestCachedHolderNameRefusalRereadsTheLock(t *testing.T) {
	s, snap, d, _ := nameRefusalScene(t)
	// b released the host after it was cached as the holder.
	released, err := hafresh.MarkerBody(9, hafresh.Marker{V: 1, Box: "b", Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	putLockFor(t, s.b, s.rt, released)
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardNameRefused, Ref: d.Ref, Kind: d.Kind, Gen: d.Gen, PeerGen: d.PeerGen})
	wide := func() boxchoice.WakeSnapshot {
		v := snap()
		c := v.Serving[1]
		c.BoxID = "c"
		v.Serving = append(v.Serving, c)
		return v
	}
	next := s.a.ForwardTarget(context.Background(), s.rt, wide)
	if next.Ref == "b" || next.Refuse || next.Unavailable {
		t.Fatalf("after the refusal and a release: %+v, want another box", next)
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
