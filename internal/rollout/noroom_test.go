package rollout

import (
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
)

// noRoomErr is the activator's refused fleet-size overlap as the scheduler
// meets it: PS-2-C05 as its text, matching ErrFleetOverlapRefused.
type noRoomErr struct{}

func (noRoomErr) Error() string {
	return "not enough free memory on box-1 to start the new build beside the old one. the old build is still serving"
}
func (noRoomErr) Is(target error) bool { return target == activator.ErrFleetOverlapRefused }

// A refused fleet-size overlap says why on the instance's own events, once:
// a box that stays short does not repeat it on every retry. After an
// attempt that ends any other way, a new refusal is shown again (#892 S2).
func TestFleetNoRoomWarnsOncePerRun(t *testing.T) {
	h := newHarness(t, "a")
	h.stage("v2")
	h.act.outcome = func(activator.Attempt) activator.SwapOutcome { return activator.SwapAbandoned }
	setErr := func(err error) {
		h.act.mu.Lock()
		h.act.resultErr = err
		h.act.mu.Unlock()
	}
	// finished counts completed done() calls for "a": each is counted
	// after its events are published (afterDone runs last), so a count
	// read once it has reached n sees every event of attempts 1..n.
	var finished atomic.Int32
	h.m.afterDone = func(host string) {
		if host == "a" {
			finished.Add(1)
		}
	}
	retry := func(n int) {
		t.Helper()
		h.advance(abandonDeferral + time.Second)
		h.pass()
		waitFor(t, fmt.Sprintf("attempt %d done", n), func() bool { return finished.Load() == int32(n) })
	}
	want := noRoomErr{}.Error()
	setErr(noRoomErr{})
	h.install("v2", "a")
	h.pass()
	waitFor(t, "the first refusal", func() bool { return finished.Load() == 1 })
	retry(2)
	retry(3)
	if n := h.events.count(want); n != 1 {
		t.Fatalf("PS-2-C05 shown %d times over three refused attempts, want 1", n)
	}
	h.events.mu.Lock()
	i := slices.Index(h.events.lines, "a: "+want)
	level := ""
	if i >= 0 {
		level = h.events.levels[i]
	}
	h.events.mu.Unlock()
	if i < 0 || level != "warn" {
		t.Fatalf("no warn event carrying PS-2-C05 on a's stream (index %d, level %q): %q", i, level, h.eventLines())
	}
	if !h.logged(string(EvSwapNoRoom) + " a: " + want) {
		t.Fatal("the event was not emitted as swap.no_room")
	}
	// An attempt abandoned for another reason clears it; the next refusal
	// is shown again.
	setErr(nil)
	retry(4)
	setErr(noRoomErr{})
	retry(5)
	if n := h.events.count(want); n != 2 {
		t.Fatalf("PS-2-C05 shown %d times after it cleared and recurred, want 2", n)
	}
}

func (h *harness) eventLines() []string {
	h.events.mu.Lock()
	defer h.events.mu.Unlock()
	return slices.Clone(h.events.lines)
}
