package activator

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

// Region HA §25.4 step 1: a draining box places nothing on itself. §6.3
// rule 1 included: a clean marker naming this box no longer sends the wake
// here; it goes to the roomiest other serving box.
func TestDrainingSelfCleanMarkerWakesElsewhere(t *testing.T) {
	for _, draining := range []bool{false, true} {
		s := haService(t, "shop.example.com")
		s.rt.HA = true
		putLockFor(t, s.b, s.rt, markerBody(t, "a", "i-a", haFixOf(s.b).lifetime, 5, true))
		s.a.SetDrainingSource(func() bool { return draining })
		if s.a.IsDraining() != draining {
			t.Fatalf("IsDraining %v, want %v", s.a.IsDraining(), draining)
		}
		snap := placementSnapshot(time.Now())
		// a is the roomier box here, so only the drain moves the wake.
		snap.Serving[0].MemFreeMiB = 90
		d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return snap })
		if !draining && (d.Ref != "" || d.Unavailable || d.Refuse) {
			t.Fatalf("not draining: %+v, want the wake here (clean releaser)", d)
		}
		if draining && (d.Ref != "b" || d.Kind != edge.Placement) {
			t.Fatalf("draining: %+v, want a placement forward to b", d)
		}
	}
}

// A draining box's duty view is local-denied, so no duty or adoption
// starts here; the same rule as its published file's draining field.
func TestDrainingSelfDeniesDuties(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	s.a.SetDutyView(func(registry.Route) boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) })
	in, _, err := s.a.dutyInput(context.Background(), s.rt)
	if err != nil {
		t.Fatal(err)
	}
	if in.LocalDenied {
		t.Fatalf("not draining yet denied: %+v", in)
	}
	s.a.SetDrainingSource(func() bool { return true })
	if in, _, err = s.a.dutyInput(context.Background(), s.rt); err != nil || !in.LocalDenied {
		t.Fatalf("draining duty input %+v (%v), want local-denied", in, err)
	}
}

// §25.5 Silence: a held hop is silent by design, so silence from a box in
// the drain state costs no lock re-read and no placement suspicion. Every
// other outcome, and silence from any other box, is unchanged.
func TestSilentDrainingHolderIsNotSuspect(t *testing.T) {
	s := haHeldByB(t)
	s.a.SetPeerDrainView(func(ref string) bool { return ref == "b" })
	d := s.decide()
	if d.Ref != "b" {
		t.Fatalf("decision %+v, want b", d)
	}
	var reads atomic.Int32
	old := readHolderLock
	readHolderLock = func(ctx context.Context, bucket, prefix, region string) (hafresh.View, error) {
		reads.Add(1)
		return old(ctx, bucket, prefix, region)
	}
	t.Cleanup(func() { readHolderLock = old })
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Kind: edge.Holder, Outcome: edge.ForwardSilent, Ref: d.Ref, Gen: d.Gen, PeerGen: d.PeerGen})
	if s.a.peers.snapshot(time.Now()).Suspect["b"] {
		t.Fatal("silence from a draining box made it a placement suspect")
	}
	s.a.holders.mu.Lock()
	e := *s.a.holders.holders[s.rt.Host].Value.(*holderEntry)
	s.a.holders.mu.Unlock()
	if e.suspect || e.silent || e.ref != "b" {
		t.Fatalf("silence from a draining box changed the entry: %+v", e)
	}
	for range 5 {
		if got := s.decide(); got.Ref != "b" || got.Refuse {
			t.Fatalf("after silence %+v, want b", got)
		}
	}
	if reads.Load() != 0 {
		t.Fatalf("%d lock re-reads after silence from a draining box, want 0", reads.Load())
	}
	// Unreachable from the same draining box is unchanged: suspect.
	d = s.decide()
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Kind: edge.Holder, Outcome: edge.ForwardUnreachable, Ref: d.Ref, Gen: d.Gen, PeerGen: d.PeerGen})
	if !s.a.peers.snapshot(time.Now()).Suspect["b"] {
		t.Fatal("an unreachable draining box must still be suspect")
	}
}

// Silence from a box that is not draining keeps today's rule (pinned by
// TestSilentHolderRevalidatesOnce): silent, a placement suspect.
func TestSilentHolderNotDrainingUnchanged(t *testing.T) {
	s := haHeldByB(t)
	s.a.SetPeerDrainView(func(ref string) bool { return ref == "c" })
	d := s.decide()
	s.a.NoteForward(s.rt.Host, edge.ForwardResult{Kind: edge.Holder, Outcome: edge.ForwardSilent, Ref: d.Ref, Gen: d.Gen, PeerGen: d.PeerGen})
	if !s.a.peers.snapshot(time.Now()).Suspect["b"] {
		t.Fatal("silence from a serving box must still exclude placement")
	}
	s.a.holders.mu.Lock()
	e := *s.a.holders.holders[s.rt.Host].Value.(*holderEntry)
	s.a.holders.mu.Unlock()
	if !e.silent || !e.suspect {
		t.Fatalf("silence from a serving box: %+v, want silent and suspect", e)
	}
}

// §25.4 step 4: when a box publishes drained, every box that folds it drops
// the holder-cache entries naming it. Others stand.
func TestDropHoldersNaming(t *testing.T) {
	var c holderCache
	c.set("one.example.com", "a")
	c.set("two.example.com", "b")
	c.set("three.example.com", "a")
	c.setNegative("four.example.com")
	c.mu.Lock()
	gen := c.holders["three.example.com"].Value.(*holderEntry).gen
	c.mu.Unlock()
	c.unreachable("three.example.com", gen) // suspect entries naming a go too
	c.dropRef("a")
	for host, want := range map[string]bool{"one.example.com": false, "two.example.com": true, "three.example.com": false, "four.example.com": true} {
		if _, _, found := c.get(host); found != want {
			t.Errorf("%s: found %v, want %v", host, found, want)
		}
	}
	c.dropRef("")
	if _, _, found := c.get("four.example.com"); !found {
		t.Fatal("an empty ref dropped a negative entry")
	}
	s := haService(t, "shop.example.com")
	s.a.holders.set("x.example.com", "a")
	s.a.DropHoldersNaming("a")
	if _, _, found := s.a.holders.get("x.example.com"); found {
		t.Fatal("DropHoldersNaming left the entry")
	}
}

// Branch review r1, Astra B1.2: a discovery on an empty cache has read A's
// old lease and is paused before it commits; A's drained publication is
// folded (DropHoldersNaming) and acknowledged; the read then completes. Its
// answer is neither cached nor used: its callers look again and get the
// current holder. After the drop no path installs A (a set, a forward's
// answer); a draining box is not refused; a later publication that no
// longer says drained (AllowHoldersNaming) ends the refusal.
func TestDrainedDropOutlivesAPausedRead(t *testing.T) {
	s := haService(t, "shop.example.com")
	c := &s.a.holders
	host := "x.example.com"
	paused, resume := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	read := func() holderRead {
		if reads.Add(1) == 1 {
			close(paused)
			<-resume
			return holderRead{Ref: "a", View: &hafresh.View{}}
		}
		return holderRead{Ref: "b", View: &hafresh.View{}}
	}
	got := make(chan holderResolution, 1)
	go func() { got <- c.resolve(context.Background(), host, read) }()
	<-paused
	s.a.DropHoldersNaming("a") // the fold's drained effect, before its ack
	close(resume)
	r := <-got
	if r.Ref != "b" || reads.Load() != 2 {
		t.Fatalf("the paused read's caller got %+v after %d reads, want b after a second read", r, reads.Load())
	}
	if ref, positive, _ := c.get(host); ref != "b" || !positive {
		t.Fatalf("cached %q %v, want b", ref, positive)
	}
	// No path installs a afterwards.
	c.set("y.example.com", "a")
	c.answered(host, "a")
	if ref, _, found := c.get("y.example.com"); found {
		t.Fatalf("set installed the drained box: %q", ref)
	}
	if ref, _, _ := c.get(host); ref != "b" {
		t.Fatalf("an answer from the drained box replaced b: %q", ref)
	}
	c.set(host, "a")
	if _, _, found := c.get(host); found {
		t.Fatal("a set naming the drained box left an entry for the host")
	}
	// A box that is only draining stays a holder.
	s.a.SetPeerDrainView(func(ref string) bool { return ref == "d" })
	c.set("z.example.com", "d")
	if ref, positive, _ := c.get("z.example.com"); ref != "d" || !positive {
		t.Fatal("a draining box was refused as a holder")
	}
	// A later publication that is not drained ends the refusal.
	s.a.AllowHoldersNaming("a")
	c.set("y.example.com", "a")
	if ref, positive, _ := c.get("y.example.com"); ref != "a" || !positive {
		t.Fatalf("a after AllowHoldersNaming: %q %v", ref, positive)
	}
}
