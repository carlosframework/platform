package edge

import (
	"net/http"
	"testing"
	"time"
)

func TestFrontPlacementNeverFallsBack(t *testing.T) {
	for _, keyLost := range []bool{false, true} {
		t.Run(map[bool]string{false: "disappeared", true: "key lost"}[keyLost], func(t *testing.T) {
			x := newFwScene(t, fwOpts{aTarget: "carol"})
			x.aAct.kind = Placement
			if keyLost {
				x.a.homes.keyMu.Lock()
				x.a.homes.keyCurrent = nil
				x.a.homes.keyNext = nil
				x.a.homes.keyMu.Unlock()
			} else {
				if err := x.seed.Delete(t.Context(), "control/edges/carol.json"); err != nil {
					t.Fatal(err)
				}
				x.converge(t)
			}
			resp, _ := x.fetch(t, fwHost, "/")
			if resp.StatusCode != 503 || resp.Header.Get("Retry-After") != "10" {
				t.Fatal(resp.StatusCode, resp.Header)
			}
			notes := x.aAct.noted()
			if len(notes) != 1 || notes[0].res.Outcome != ForwardNotInView || notes[0].res.Kind != Placement {
				t.Fatal(notes)
			}
			a, b := x.take(t, fwHost)
			if a.use.Requests != 0 || b.use.Requests != 0 {
				t.Fatalf("accounted %v %v", a.use, b.use)
			}
		})
	}
}
func TestFrontPlacementUnavailable(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	x.aAct.unavailable = true
	resp, body := x.fetch(t, fwHost, "/")
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "10" || body != "This instance cannot wake right now. Please try again shortly.\n" {
		t.Fatal(resp.StatusCode, body)
	}
	a, b := x.take(t, fwHost)
	if a.use.Requests != 0 || b.use.Requests != 0 {
		t.Fatal("refusal metered")
	}
}
func TestPlacementHopNeverRechooses(t *testing.T) {
	x := newFwScene(t, fwOpts{})
	x.aAct.kind = Placement
	x.bAct.target = "annie"
	x.bAct.kind = Placement
	resp, _ := x.fetch(t, fwHost, "/")
	if resp.StatusCode != 200 || x.aAct.asked.Load() != 1 || x.bAct.asked.Load() != 0 {
		t.Fatalf("status %d asked %d/%d at %v", resp.StatusCode, x.aAct.asked.Load(), x.bAct.asked.Load(), time.Now())
	}
}

func TestFrontPlacementRecoveryNotInViewKeepsBase(t *testing.T) {
	x := newFwScene(t, fwOpts{aTarget: "carol"})
	x.aAct.kind = Recovery
	if err := x.seed.Delete(t.Context(), "control/edges/carol.json"); err != nil {
		t.Fatal(err)
	}
	x.converge(t)
	resp, _ := x.fetch(t, fwHost, "/")
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	notes := x.aAct.noted()
	if len(notes) != 1 || notes[0].res.Kind != Recovery || notes[0].res.Outcome != ForwardNotInView {
		t.Fatal(notes)
	}
}
