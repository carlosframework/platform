package main

import "testing"

func TestSystemVerbAcceptsTheComponentForm(t *testing.T) {
	cases := []struct {
		in         []string
		verb, comp string
		rest       int
	}{
		{[]string{"update", "--channel", "canary"}, "update", "router", 2},
		{[]string{"router", "update"}, "update", "router", 0},
		{[]string{"router", "status"}, "status", "router", 0},
		{[]string{"apply", "--recover"}, "apply", "router", 1},
		{[]string{}, "", "router", 0},
		{[]string{"router"}, "", "router", 0},
	}
	for _, c := range cases {
		verb, rest, comp := systemVerb(c.in)
		if verb != c.verb || comp != c.comp || len(rest) != c.rest {
			t.Errorf("systemVerb(%v) = %q %v %q", c.in, verb, rest, comp)
		}
	}
	if verb, _, _ := systemVerb([]string{"console", "update"}); verb != "" {
		t.Errorf("an unknown component must not be a verb: got %q", verb)
	}
}
