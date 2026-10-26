package host

import "testing"

// TestSumUnitRaw: a field is summed only when every unit has it.
func TestSumUnitRaw(t *testing.T) {
	one, two := int64(1), int64(2)
	s := sumUnitRaw([]unitRaw{{cpuUsec: &one, memBytes: &one}, {cpuUsec: &two}})
	if s.cpuUsec == nil || *s.cpuUsec != 3 || s.memBytes != nil || s.memPeakBytes != nil {
		t.Fatalf("sum = %+v", s)
	}
	if !sumUnitRaw([]unitRaw{{}, {leftover: true}}).leftover {
		t.Fatal("a leftover part did not make the sum a leftover")
	}
}

// TestMergeNestedCutsAnOverlap: a host read in both layouts in one tick
// (a layout change in flight) has no reading that tick, rather than a sum
// whose CPU delta would mix cgroup sets (Astra, nested branch round 2).
func TestMergeNestedCutsAnOverlap(t *testing.T) {
	one := int64(1)
	flat := map[string]unitRaw{"carlos-exec@both.example.com": {cpuUsec: &one}, "carlos-exec@flat.example.com": {cpuUsec: &one}}
	nested := map[string]unitRaw{"carlos-exec@both.example.com": {cpuUsec: &one, members: "a#1"}, "carlos-exec@nested.example.com": {cpuUsec: &one, members: "b#2"}}
	got := mergeNested(flat, nested)
	if _, ok := got["carlos-exec@both.example.com"]; ok {
		t.Fatalf("an overlapping host kept a reading: %+v", got["carlos-exec@both.example.com"])
	}
	if _, ok := got["carlos-exec@flat.example.com"]; !ok {
		t.Fatal("a flat host lost its reading")
	}
	if n, ok := got["carlos-exec@nested.example.com"]; !ok || n.members != "b#2" {
		t.Fatalf("a nested host's reading = %+v", n)
	}
}
