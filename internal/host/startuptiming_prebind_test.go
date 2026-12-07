package host

import (
	"strings"
	"testing"
	"time"
)

// #1734, D7: the agent's steps before the edge starts are timed and handed
// to the edge's listeners line, the time between them as one more step, so
// every second before the bind has a name.
func TestPreEdgeStepsNameEachStepAndTheRest(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	now := t0
	c := &preEdgeClock{now: func() time.Time { return now }}
	now = now.Add(300 * time.Millisecond)
	end := c.step("admission query")
	now = now.Add(2 * time.Second)
	end()
	end = c.step("placement check")
	now = now.Add(4 * time.Second)
	end()
	now = now.Add(1500 * time.Millisecond)
	steps := c.steps(t0, now)
	var got []string
	for _, s := range steps {
		got = append(got, s.Name+" "+s.Took.String())
	}
	want := "agent admission query 2s, agent placement check 4s, agent other setup 1.8s"
	if strings.Join(got, ", ") != want {
		t.Fatalf("steps = %q, want %q", strings.Join(got, ", "), want)
	}
}

// A step that never ended (its process left through another door) is not
// reported, and a nil clock times nothing.
func TestPreEdgeClockIsNilSafe(t *testing.T) {
	var c *preEdgeClock
	c.step("x")()
	if s := c.steps(time.Now(), time.Now()); s != nil {
		t.Fatalf("nil clock gave %v", s)
	}
}
