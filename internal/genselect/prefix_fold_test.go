package genselect

import (
	"strings"
	"testing"
)

// TestPrefixMatchesReplicagen pins prefix's outputs, captured before it was
// folded onto replicagen.Prefix, so the fold cannot change them. The same
// literal table is in replicagen's TestPrefixMatchesTheThreeTwins.
func TestPrefixMatchesReplicagen(t *testing.T) {
	for _, tc := range []struct{ location, gen, want string }{
		{"instances/shop.example.com", "@root", "instances/shop.example.com/"},
		{"instances/shop.example.com/", "@root", "instances/shop.example.com/"},
		{"instances/shop.example.com", "42", "instances/shop.example.com/g-42/"},
		{"instances/shop.example.com", "00000000000000000042", "instances/shop.example.com/g-00000000000000000042/"},
		{"instances/shop.example.com/inc1", "cur", "instances/shop.example.com/inc1/g-cur/"},
		{"instances/shop.example.com/inc1/", "cur", "instances/shop.example.com/inc1/g-cur/"},
	} {
		location := strings.TrimSuffix(tc.location, "/") + "/" // requestLocation's form
		if got := prefix(location, tc.gen); got != tc.want {
			t.Errorf("prefix(%q, %q) = %q, want %q", location, tc.gen, got, tc.want)
		}
	}
}
