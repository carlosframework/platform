package main

import "testing"

func TestSystemVerbKnowsSeedsFloor(t *testing.T) {
	verb, rest, _ := systemVerb([]string{"seeds-floor", "publish", "--min-release", "v0.27.0"})
	if verb != "seeds-floor" || len(rest) != 3 || rest[0] != "publish" {
		t.Fatalf("systemVerb = %q %q", verb, rest)
	}
}
