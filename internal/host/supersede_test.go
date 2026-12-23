package host

import (
	"slices"
	"testing"
)

// A notice before the start waits for it, one while live is emitted once,
// and one after the end is dropped (#2090).
func TestSupersedeGateOrdersTheNotice(t *testing.T) {
	var got []string
	emit := func(kept, live string) { got = append(got, kept+">"+live) }

	var early supersedeGate
	early.notify("v1", "v2", emit)
	if len(got) != 0 {
		t.Fatalf("emitted before the start: %q", got)
	}
	early.start(emit)
	early.notify("v1", "v3", emit)
	early.end()
	if !slices.Equal(got, []string{"v1>v2"}) {
		t.Fatalf("early: %q, want the held notice once, after the start", got)
	}

	got = nil
	var late supersedeGate
	late.start(emit)
	late.end()
	late.notify("v1", "v2", emit)
	if len(got) != 0 {
		t.Fatalf("emitted after the end: %q", got)
	}

	got = nil
	var never supersedeGate
	never.notify("v1", "v2", emit)
	never.end()
	never.start(emit)
	if len(got) != 0 {
		t.Fatalf("a command that never started emitted %q", got)
	}
}
