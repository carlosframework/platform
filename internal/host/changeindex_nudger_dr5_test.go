package host

import (
	"testing"
	"time"
)

// DR-5: a request inside the 60 s spacing is deferred, not dropped; the
// spacing and the three-round limit still hold.
func TestInventoryNudgerDefersSpacedRequest(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	n := newInventoryNudger(func() time.Time { return now })
	var due time.Time
	var fire func()
	n.after = func(d time.Duration, f func()) { due, fire = now.Add(d), f }
	drain := func() bool {
		select {
		case <-n.wake:
			return true
		default:
			return false
		}
	}
	obs1 := now.Add(-time.Second)
	n.request(obs1)
	if !drain() || !n.begin() {
		t.Fatal("first request did not start a round")
	}
	round1 := now
	now = now.Add(30 * time.Second)
	obs2 := now.Add(-time.Millisecond)
	n.request(obs2)
	if drain() {
		t.Fatal("spacing ignored")
	}
	if fire == nil || !due.Equal(round1.Add(time.Minute)) {
		t.Fatalf("not deferred to the end of the spacing: due=%v", due)
	}
	now = now.Add(10 * time.Second)
	n.signal() // an early wake inside the spacing keeps the request
	if !drain() || n.begin() {
		t.Fatal("round started inside the spacing")
	}
	now = due
	f := fire
	fire = nil
	f()
	if !drain() || !n.begin() {
		t.Fatal("deferred request did not start a round at the end of the spacing")
	}
	if !n.starts[2].Equal(due) {
		t.Fatalf("round start %v, want %v", n.starts[2], due)
	}
	// Three rounds have started after obs2: a later request for it is dropped.
	for range 2 {
		now = now.Add(time.Minute)
		n.request(now.Add(-time.Millisecond))
		if !drain() || !n.begin() {
			t.Fatal("eligible request refused")
		}
	}
	now = now.Add(10 * time.Second)
	fire = nil
	n.request(obs2)
	if drain() || fire != nil {
		t.Fatal("evidence past three rounds requested again")
	}
}
