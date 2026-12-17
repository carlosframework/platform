package activator

import (
	"context"
	"fmt"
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

// threeBoxes is the placement snapshot with a third eligible box, c, less
// roomy than b, at an entry that may not wake the host itself.
func threeBoxes() boxchoice.WakeSnapshot {
	v := placementSnapshot(time.Now())
	v.LocalDenied = true
	c := v.Serving[1]
	c.BoxID, c.MemFreeMiB = "c", 60
	v.Serving = append(v.Serving, c)
	return v
}

// TestPlacementNameRefusalOrdering: a refusal that a newer answer for the
// host has superseded excludes nothing, and an answer from the box ends an
// exclusion of it for that host alone.
func TestPlacementNameRefusalOrdering(t *testing.T) {
	refused := func(d edge.ForwardDecision) edge.ForwardResult {
		return edge.ForwardResult{Outcome: edge.ForwardNameRefused, Ref: d.Ref, Kind: d.Kind, Gen: d.Gen, PeerGen: d.PeerGen}
	}
	t.Run("success then stale refusal", func(t *testing.T) {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		d := s.a.ForwardTarget(context.Background(), s.rt, threeBoxes)
		if d.Ref != "b" || d.Kind != edge.Placement {
			t.Fatalf("placement %+v", d)
		}
		s.a.NoteForward(s.rt.Host, placementResult(d, 200, ""))
		s.a.NoteForward(s.rt.Host, refused(d))
		if next := s.a.ForwardTarget(context.Background(), s.rt, threeBoxes); next.Ref != "b" {
			t.Fatalf("after a stale refusal: %+v, want b", next)
		}
	})
	t.Run("refusal then success", func(t *testing.T) {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		d := s.a.ForwardTarget(context.Background(), s.rt, threeBoxes)
		s.a.NoteForward(s.rt.Host, refused(d))
		next := s.a.ForwardTarget(context.Background(), s.rt, threeBoxes)
		if next.Ref != "c" {
			t.Fatalf("after a refusal: %+v, want c", next)
		}
		// b serves the host after all (an answer for an earlier attempt):
		// its exclusion for this host ends; another host's is untouched.
		other := coldRoute(s)
		s.a.peers.noteNameRefused(other.Host, "b", time.Now())
		s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardDone, Ref: "b", Kind: edge.Placement, Status: 200})
		if s.a.peers.snapshotForLocked(time.Now(), s.rt.Host, threeBoxes().Serving).Suspect["b"] {
			t.Fatal("b's answer did not end its exclusion for the host")
		}
		if !s.a.peers.snapshotForLocked(time.Now(), other.Host, threeBoxes().Serving).Suspect["b"] {
			t.Fatal("b's answer for one host ended its exclusion for another")
		}
	})
}

// TestHandoverHolderNameRefusal: a handover's second attempt carries no
// generation. Its holder refusing the name still makes the host suspect,
// so the next request reads the lock before forwarding there.
func TestHandoverHolderNameRefusal(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	s.a.holders.set(s.rt.Host, "c")
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardNameRefused, Ref: "c", Kind: edge.Holder})
	if ref, positive, _ := s.a.holders.get(s.rt.Host); ref != "c" || positive {
		t.Fatalf("after the handover holder refused: %q positive=%v, want c suspect", ref, positive)
	}
	// A refusal from a box the entry does not name changes nothing.
	s.a.holders.set(s.rt.Host, "c")
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Outcome: edge.ForwardNameRefused, Ref: "d", Kind: edge.Holder})
	if _, positive, _ := s.a.holders.get(s.rt.Host); !positive {
		t.Fatal("a refusal from another box made the host suspect")
	}
}

// TestNameRefusalExclusionsAreBounded: at the bound, expired exclusions are
// reclaimed, and a live one is never evicted for a new one.
func TestNameRefusalExclusionsAreBounded(t *testing.T) {
	var p placementPeers
	now := time.Now()
	for i := 0; i < refusedLimit; i++ {
		p.noteNameRefused(fmt.Sprintf("h%d", i), "b", now)
	}
	p.noteNameRefused("late", "b", now.Add(time.Second))
	if len(p.refused) != refusedLimit {
		t.Fatalf("%d exclusions, want %d", len(p.refused), refusedLimit)
	}
	if _, ok := p.refused[refusedKey("h0", "b")]; !ok {
		t.Fatal("a live exclusion was evicted")
	}
	if _, ok := p.refused[refusedKey("late", "b")]; ok {
		t.Fatal("a new exclusion was admitted over the bound")
	}
	p.noteNameRefused("later", "b", now.Add(holderSuspectTTL))
	if _, ok := p.refused[refusedKey("later", "b")]; !ok || len(p.refused) != 1 {
		t.Fatalf("expired exclusions not reclaimed: %d left", len(p.refused))
	}
}
