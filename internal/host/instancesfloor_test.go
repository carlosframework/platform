package host

import (
	"testing"
	"time"
)

// floorClock advances only when told to.
type floorClock struct{ t time.Time }

func (c *floorClock) now() time.Time       { return c.t }
func (c *floorClock) step(d time.Duration) { c.t = c.t.Add(d) }
func newFakeClock() *floorClock            { return &floorClock{t: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)} }

// A slow floor pass gets one journal line naming every stage's time, like
// the fast loop's serial pass line, so the 5-minute floor's cost is no
// longer invisible (#1682: on Tito's fleet it ran ~55 s every 5 minutes
// and logged nothing).
func TestStageTimesNamesEveryStageWhenSlow(t *testing.T) {
	c := newFakeClock()
	st := newStageTimes(c.now)
	c.step(100 * time.Millisecond)
	st.mark("backfill")
	c.step(25 * time.Second)
	st.mark("reconcile")
	c.step(26 * time.Second)
	st.mark("moves")
	line, slow := st.line("instances floor stages")
	if !slow {
		t.Fatal("a 51 s pass was not slow")
	}
	want := "agent: instances floor stages took 51.1s (backfill 100ms, reconcile 25s, moves 26s)"
	if line != want {
		t.Fatalf("line = %q\nwant  %q", line, want)
	}
}

// A pass inside slowLegAfter says nothing: the floor runs every 5 minutes on
// every box, and a quiet one is the normal case.
func TestStageTimesQuietWhenFast(t *testing.T) {
	c := newFakeClock()
	st := newStageTimes(c.now)
	c.step(slowLegAfter)
	st.mark("reconcile")
	if line, slow := st.line("instances floor stages"); slow {
		t.Fatalf("a pass of exactly slowLegAfter logged %q", line)
	}
}
