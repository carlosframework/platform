package edge

import (
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func retiredCopyRow(host string, copies int) registry.Route {
	rt := registry.Route{Host: host, Kind: "instance", Status: "ready", Account: "bab", App: "shop", Stateless: true}
	if copies > 0 {
		boxes := `["box-00"]`
		if copies > 1 {
			boxes = `["box-00","box-01"]`
		}
		rt.Region, rt.FleetBoxes, rt.Copies, rt.ReplicaRevision, rt.ReplicaIncarnation = "fleet/pi", boxes, copies, 1, "life"
	}
	return rt
}

// TestRetiredCopiesNote: only a name this box served for a replica copy
// of a set with more than one copy, gone from the new table along with
// the copy's own row, is recorded (#511 R28); the grace ends.
func TestRetiredCopiesNote(t *testing.T) {
	set := retiredCopyRow("shop.example.com", 2)
	if !ManyCopies(set) {
		t.Fatal("fixture: not a two-copy set")
	}
	stays := retiredCopyRow("stays.example.com", 2)
	single := retiredCopyRow("single.example.com", 1)
	plain := retiredCopyRow("plain.example.com", 0)
	fwd := set
	fwd.Host, fwd.Kind = "forward.example.com", registry.KindForward
	prev := map[string]upstream{
		"shop.example.com":     {route: set},
		"www.shop.example.com": {route: set, alias: true},
		"*.shop.example.com":   {route: set, alias: true},
		"stays.example.com":    {route: stays},
		"www.stays.example":    {route: stays, alias: true},
		"single.example.com":   {route: single},
		"plain.example.com":    {route: plain},
		"forward.example.com":  {route: fwd},
	}
	next := map[string]upstream{"stays.example.com": {route: stays}}
	now := time.Now()
	c := &retiredCopies{now: func() time.Time { return now }}
	added := c.note(prev, next)
	slices.Sort(added)
	if want := []string{"shop.example.com", "www.shop.example.com"}; !slices.Equal(added, want) {
		t.Fatalf("recorded %v, want %v", added, want)
	}
	for _, host := range []string{"stays.example.com", "www.stays.example", "single.example.com", "plain.example.com", "forward.example.com", "never.example.com"} {
		if c.retiring(host) {
			t.Errorf("%s recorded as a retiring copy", host)
		}
	}

	// The copy raised again: served, so no longer retiring.
	back := map[string]upstream{"stays.example.com": {route: stays}, "shop.example.com": {route: set}}
	c.note(next, back)
	if c.retiring("shop.example.com") || !c.retiring("www.shop.example.com") {
		t.Fatal("a copy served again is still retiring, or its alias stopped")
	}

	// The grace ends.
	now = now.Add(retiredCopyGrace - time.Millisecond)
	if !c.retiring("www.shop.example.com") {
		t.Fatal("the grace ended early")
	}
	now = now.Add(time.Millisecond)
	if c.retiring("www.shop.example.com") {
		t.Fatal("the grace did not end")
	}
	c.note(back, back)
	if len(c.until) != 0 {
		t.Fatalf("a lapsed grace was kept: %v", c.until)
	}
	// The probe eject is the protection; the grace outlasts it, and two
	// flagship provision passes (25 to 50 s each) as the backstop.
	if retiredCopyGrace <= replicaProbeInterval*replicaProbeFail || retiredCopyGrace < 2*50*time.Second {
		t.Fatal("the grace is too short")
	}
}
