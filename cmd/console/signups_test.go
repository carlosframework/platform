package main

import "testing"

func TestParseSignups(t *testing.T) {
	for v, closed := range map[string]bool{"": false, "open": false, " closed ": true, "closed": true} {
		got, err := parseSignups(v)
		if err != nil || got != closed {
			t.Errorf("parseSignups(%q) = %v, %v, want %v", v, got, err, closed)
		}
	}
	// A typo must stop the boot rather than leave the console open.
	for _, v := range []string{"close", "Closed", "false", "invited"} {
		if _, err := parseSignups(v); err == nil {
			t.Errorf("parseSignups(%q) accepted", v)
		}
	}
}
