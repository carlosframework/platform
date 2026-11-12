package boxchoice

import (
	"fmt"
	"testing"
)

// TestHRWAssignsEachHostOnce: over one set of references every host has
// exactly one winner, and removing a reference moves only the hosts it
// won; every other host keeps its winner.
func TestHRWAssignsEachHostOnce(t *testing.T) {
	refs := []string{"g-0123456789abcdef0123", "g-fedcba9876543210fedc", "g-00000000000000000000"}
	won := map[string]int{}
	before := map[string]string{}
	for n := range 1000 {
		host := fmt.Sprintf("host-%d.example.com", n)
		w, ok := HRW(host, refs)
		if !ok {
			t.Fatalf("%s: no winner", host)
		}
		// The order the references arrive in does not matter.
		if r, _ := HRW(host, []string{refs[2], refs[0], refs[1]}); r != w {
			t.Fatalf("%s: winner %s depends on order (%s)", host, w, r)
		}
		before[host] = w
		won[w]++
	}
	for _, ref := range refs {
		if won[ref] < 250 {
			t.Fatalf("%s won %d of 1000 hosts: %v", ref, won[ref], won)
		}
	}
	gone := refs[1]
	moved := 0
	for host, w := range before {
		after, ok := HRW(host, []string{refs[0], refs[2]})
		if !ok {
			t.Fatalf("%s: no winner without %s", host, gone)
		}
		if w != gone && after != w {
			t.Fatalf("%s moved from %s to %s though %s left", host, w, after, gone)
		}
		if w == gone {
			moved++
		}
	}
	if moved != won[gone] {
		t.Fatalf("moved %d, want %d", moved, won[gone])
	}
	if _, ok := HRW("shop.example.com", []string{"", ""}); ok {
		t.Fatal("empty references have a winner")
	}
	if _, ok := HRW("shop.example.com", nil); ok {
		t.Fatal("no references have a winner")
	}
}
