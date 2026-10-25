package provision_test

import (
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/provision"
)

// incarnationVectors are the identities db forward and carlos run carry
// (console and box compute them apart and must agree). The hex values were
// derived independently of the Go code: the legacy form is
// sha256("carlos-legacy-incarnation-v1\x00" + account + "\x00" + app + "\x00" + host),
// the created form maintenanceguard.RecordIdentity's length-prefixed digest
// over account, app, host and the RFC 3339 nano stamp. Claims cleanup R1
// moved the function; these bytes must never move.
var incarnationVectors = []struct {
	name            string
	acct, app, host string
	at              time.Time
	want            string
}{
	{"legacy", "bab", "shop", "alpha.shop.example.com", time.Time{}, "b3d6855bf26845a17dcfa39fd8f94a00815ecc257aaf0540a6d5522efb1d976e"},
	{"created", "bab", "shop", "alpha.shop.example.com", time.Date(2026, 10, 1, 12, 34, 56, 789000000, time.UTC), "e5250d740fc808db6befc8174112bbc3bb33033672030c9ce40472800fd0ebf6"},
	{"created nanosecond", "bab", "shop", "alpha.shop.example.com", time.Date(2026, 10, 1, 12, 34, 56, 789000001, time.UTC), "a37493f256a913a376898eee3f332449ea2d96103a64c58b5e11a4c59b930c02"},
	{"created non-UTC zone", "bab", "shop", "alpha.shop.example.com", time.Date(2026, 10, 1, 13, 34, 56, 789000000, time.FixedZone("x", 3600)), "e5250d740fc808db6befc8174112bbc3bb33033672030c9ce40472800fd0ebf6"},
	{"legacy malformed account", "BAD", "shop", "alpha.shop.example.com", time.Time{}, ""},
	{"created malformed account", "BAD", "shop", "alpha.shop.example.com", time.Date(2026, 10, 1, 12, 34, 56, 789000000, time.UTC), ""},
	{"legacy malformed host", "bab", "shop", "", time.Time{}, ""},
}

var incarnationImpls = map[string]func(string, string, string, time.Time) (string, error){
	"provision.Incarnation": provision.Incarnation,
	// The claim code's delegate, until claims cleanup deletes hostclaim.
	"hostclaim.Incarnation": hostclaim.Incarnation,
}

func TestIncarnationGoldenVectors(t *testing.T) {
	for name, f := range incarnationImpls {
		for _, v := range incarnationVectors {
			got, err := f(v.acct, v.app, v.host, v.at)
			if v.want == "" {
				if err == nil || got != "" {
					t.Errorf("%s %s = %q, %v; want an error and no identity", name, v.name, got, err)
				}
				continue
			}
			if err != nil || got != v.want {
				t.Errorf("%s %s = %q, %v; want %q", name, v.name, got, err, v.want)
			}
		}
	}
}

// hostclaim's claim callers still see hostclaim.ErrMalformed for a malformed
// legacy identity; claims-off callers see provision.ErrMalformedIncarnation.
func TestIncarnationMalformedErrors(t *testing.T) {
	if _, err := provision.Incarnation("BAD", "shop", "alpha.shop.example.com", time.Time{}); !errors.Is(err, provision.ErrMalformedIncarnation) {
		t.Fatalf("provision.Incarnation error = %v", err)
	}
	if _, err := hostclaim.Incarnation("BAD", "shop", "alpha.shop.example.com", time.Time{}); !errors.Is(err, hostclaim.ErrMalformed) {
		t.Fatalf("hostclaim.Incarnation error = %v", err)
	}
}
