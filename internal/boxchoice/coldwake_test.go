package boxchoice

import (
	"crypto/sha256"
	"reflect"
	"slices"
	"testing"
	"time"
)

var coldNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func coldCandidate(ref string, free int64) Candidate {
	return Candidate{BoxID: ref, MemTotalMiB: 1000, MemFreeMiB: free,
		DiskTotalMiB: 1000, DiskFreeMiB: 100, Generation: coldNow.Format(time.RFC3339)}
}

func TestColdWakeCleanEligibleReleaser(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	c := func(ref string, free int64) Candidate {
		return Candidate{BoxID: ref, MemTotalMiB: 1000, MemFreeMiB: free,
			DiskTotalMiB: 1000, DiskFreeMiB: 100,
			Generation: now.Format(time.RFC3339)}
	}
	s := WakeSnapshot{Self: "a", Region: "eu-west-1",
		Serving: []Candidate{c("a", 150), c("b", 800)}}
	got, ok := ChooseColdWake("h.example", "acct/shop", "a", s, now)
	if !ok || got.Ref != "a" || got.OverCapacity {
		t.Fatalf("%+v %v", got, ok)
	}
	s.Serving[0].MemFreeMiB = 149
	got, ok = ChooseColdWake("h.example", "acct/shop", "a", s, now)
	if !ok || got.Ref != "b" {
		t.Fatalf("%+v %v", got, ok)
	}
	for _, tc := range []struct {
		name   string
		change func(*Candidate)
	}{
		{"disk below ten percent", func(c *Candidate) { c.DiskFreeMiB = 99 }},
		{"stale", func(c *Candidate) { c.Generation = now.Add(-15*time.Minute - time.Second).Format(time.RFC3339) }},
		{"future", func(c *Candidate) { c.Generation = now.Add(time.Minute + time.Second).Format(time.RFC3339) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.Serving[0] = c("a", 150)
			tc.change(&s.Serving[0])
			got, ok := ChooseColdWake("h.example", "acct/shop", "a", s, now)
			if !ok || got.Ref != "b" || got.OverCapacity {
				t.Fatalf("%+v %v", got, ok)
			}
		})
	}
}

func TestColdWakeRoomiestAndSpread(t *testing.T) {
	s := WakeSnapshot{Self: "a", Serving: []Candidate{coldCandidate("a", 900), coldCandidate("b", 200), coldCandidate("c", 300)},
		Running: map[string]Load{"a": {Apps: map[string]int{"acct/shop": 1}}}}
	for _, reverse := range []bool{false, true} {
		if reverse {
			slices.Reverse(s.Serving)
		}
		got, ok := ChooseColdWake("h.example", "acct/shop", "missing", s, coldNow)
		if !ok || got.Ref != "c" || got.OverCapacity {
			t.Fatalf("spread then memory: %+v %v", got, ok)
		}
	}
	s.Running = nil
	got, ok := ChooseColdWake("h.example", "acct/shop", "", s, coldNow)
	if !ok || got.Ref != "a" {
		t.Fatalf("memory before hash: %+v %v", got, ok)
	}
	aHash := sha256.Sum256([]byte("h.example\x00a"))
	bHash := sha256.Sum256([]byte("h.example\x00b"))
	want := "a"
	if slices.Compare(aHash[:], bHash[:]) < 0 {
		want = "b"
	}
	s.Serving = []Candidate{coldCandidate("a", 500), coldCandidate("b", 500)}
	for _, reverse := range []bool{false, true} {
		if reverse {
			slices.Reverse(s.Serving)
		}
		got, ok := ChooseColdWake("h.example", "acct/shop", "", s, coldNow)
		if !ok || got.Ref != want {
			t.Fatalf("exact HRW: %+v %v, want %s", got, ok, want)
		}
	}
}

func TestColdWakeMissingInputs(t *testing.T) {
	for _, s := range []WakeSnapshot{{}, {Self: "a"}, {Serving: []Candidate{coldCandidate("a", 800)}}} {
		if got, ok := ChooseColdWake("h.example", "acct/shop", "", s, coldNow); ok || got != (ColdChoice{}) {
			t.Fatalf("missing input: %+v %v", got, ok)
		}
	}
	s := WakeSnapshot{Self: "a", Serving: []Candidate{coldCandidate("a", 149), coldCandidate("b", 100)},
		Running: map[string]Load{"a": {Apps: map[string]int{"acct/shop": 1}}}}
	got, ok := ChooseColdWake("h.example", "acct/shop", "b", s, coldNow)
	if !ok || got.Ref != "a" || !got.OverCapacity {
		t.Fatalf("over capacity ignores spread/affinity: %+v %v", got, ok)
	}
	s.Serving = []Candidate{{BoxID: "a"}, {BoxID: "b"}}
	got, ok = ChooseColdWake("h.example", "acct/shop", "", s, coldNow)
	if !ok || got.Ref == "" || !got.OverCapacity {
		t.Fatalf("unknown headroom refused: %+v %v", got, ok)
	}
	s.Serving = []Candidate{coldCandidate("a", 800), coldCandidate("b", 200)}
	s.Running = map[string]Load{"a": {Apps: map[string]int{"acct/shop": -1}}}
	got, ok = ChooseColdWake("h.example", "acct/shop", "", s, coldNow)
	if !ok || got.Ref != "a" || got.OverCapacity {
		t.Fatalf("negative count is zero: %+v %v", got, ok)
	}
}

func TestColdWakeCopiesApps(t *testing.T) {
	apps := map[string]int{"acct/shop": 1}
	s := WakeSnapshot{Self: "a", Serving: []Candidate{coldCandidate("a", 800), coldCandidate("b", 200)},
		Running: map[string]Load{"a": {Apps: apps}}}
	before := slices.Clone(s.Serving)
	got, ok := ChooseColdWake("h.example", "acct/shop", "", s, coldNow)
	if !ok || got.Ref != "b" {
		t.Fatalf("%+v %v", got, ok)
	}
	if !reflect.DeepEqual(s.Serving, before) || !reflect.DeepEqual(apps, map[string]int{"acct/shop": 1}) {
		t.Fatalf("chooser mutated snapshot: %+v", s)
	}
}
