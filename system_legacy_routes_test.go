package main

import "testing"

func TestSystemVerbKnowsLegacyRoutes(t *testing.T) {
	verb, rest, _ := systemVerb([]string{"legacy-routes", "assign", "--name", "shop", "--to", "bac/shop"})
	if verb != "legacy-routes" || len(rest) != 5 || rest[0] != "assign" {
		t.Fatalf("systemVerb = %q %q", verb, rest)
	}
}
