package activator

import (
	"testing"

	"github.com/carlosframework/platform/internal/boxchoice"
)

// TestHRWMatchesDutyHRW pins boxchoice.HRW to the duties' choice: the
// golden winners were taken from dutyHRW before its body moved to
// boxchoice, so the nightly drill's assignment and the HA duties pick the
// same box for a host from the same references.
func TestHRWMatchesDutyHRW(t *testing.T) {
	for _, tc := range []struct {
		host string
		refs []string
		want string
		ok   bool
	}{
		{"shop.example.com", []string{"a", "b", "c"}, "c", true},
		{"shop.example.com", []string{"g-0123456789abcdef0123", "g-fedcba9876543210fedc"}, "g-fedcba9876543210fedc", true},
		{"api.example.org", []string{"g-0123456789abcdef0123", "g-fedcba9876543210fedc", "g-00000000000000000000"}, "g-fedcba9876543210fedc", true},
		{"bot.shop.bab.sidecar.internal", []string{"annie", "sophie", "adi"}, "adi", true},
		{"blog.example.net", []string{"", "x", "", "y"}, "y", true},
		{"blog.example.net", []string{"y", "x"}, "y", true},
		{"one.example.com", []string{"solo"}, "solo", true},
		{"none.example.com", []string{""}, "", false},
		{"none.example.com", nil, "", false},
	} {
		got, ok := boxchoice.HRW(tc.host, tc.refs)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("HRW(%q, %q) = %q, %v; want %q, %v", tc.host, tc.refs, got, ok, tc.want, tc.ok)
		}
		if d, dok := dutyHRW(tc.host, tc.refs); d != got || dok != ok {
			t.Fatalf("dutyHRW(%q, %q) = %q, %v; HRW says %q, %v", tc.host, tc.refs, d, dok, got, ok)
		}
	}
}
