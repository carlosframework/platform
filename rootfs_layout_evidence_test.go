package main

import (
	"context"
	"testing"
)

// TestAddMintsNestedIgnoresRootfsEvidence (task 5 fix round 1, revised in
// the H2 flat-tier review round 2): the box's rows no longer decide what
// `carlos add` mints. With no intent recorded it is nested by default and
// flat only under the explicit opt-out, whatever rows, rootfs or binary,
// already sit at the nested paths.
func TestAddMintsNestedIgnoresRootfsEvidence(t *testing.T) {
	ctx := context.Background()
	label := func() string { return "kass-1" }
	for _, c := range []struct {
		def  string
		want bool
	}{{"", true}, {"flat", false}} {
		getenv := func(name string) string {
			if name == "CARLOS_LAYOUT_DEFAULT" {
				return c.def
			}
			return ""
		}
		got, err := addMintsNested(ctx, nil, label, true, getenv)
		if err != nil || got != c.want {
			t.Errorf("addMintsNested(default %q) = %v, %v; want %v", c.def, got, err, c.want)
		}
	}
}
