package provision

import (
	"reflect"
	"testing"
)

// CARLOS_POOLS (#433 follow-up): SharedPoolToken names the shared "" pool,
// so a box can serve it beside a named pool. Every other token is taken
// literally, as before, and an empty element is dropped, never read as the
// shared pool (",tito" serves tito alone, codex R3-3).
func TestParseBoxPools(t *testing.T) {
	for _, c := range []struct {
		raw   string
		pools []string
		serve []string // pools served
		not   []string // pools not served
	}{
		{"", nil, []string{""}, []string{"hapair"}},
		{"@shared", []string{""}, []string{""}, []string{"hapair", "@shared"}},
		{"@shared,hapair", []string{"", "hapair"}, []string{"", "hapair"}, []string{"cohort1", "@shared"}},
		{" hapair , @shared ,, ", []string{"hapair", ""}, []string{"", "hapair"}, []string{"cohort1"}},
		{"cohort1,hapair", []string{"cohort1", "hapair"}, []string{"cohort1", "hapair"}, []string{""}},
		{",tito", []string{"tito"}, []string{"tito"}, []string{""}},
		{"hapair,@shared,hapair,@shared", []string{"hapair", ""}, []string{"", "hapair"}, nil},
		// Not the token and not a pool name: literal, so it serves no
		// record a door mints, and never the shared pool.
		{"@Shared", []string{"@Shared"}, nil, []string{"", "shared"}},
		{"@other,hapair", []string{"@other", "hapair"}, []string{"hapair"}, []string{"", "other"}},
	} {
		got := ParseBoxPools(c.raw)
		if !reflect.DeepEqual(got, c.pools) {
			t.Errorf("ParseBoxPools(%q) = %#v, want %#v", c.raw, got, c.pools)
		}
		for _, p := range c.serve {
			if !poolServed(got, p) {
				t.Errorf("CARLOS_POOLS=%q does not serve pool %q", c.raw, p)
			}
		}
		for _, p := range c.not {
			if poolServed(got, p) {
				t.Errorf("CARLOS_POOLS=%q serves pool %q", c.raw, p)
			}
		}
	}
}

// The token can never be a pool's name: the record grammar refuses it.
func TestSharedPoolTokenIsNoPoolName(t *testing.T) {
	if ValidPool(SharedPoolToken) {
		t.Fatalf("%q is a valid pool name", SharedPoolToken)
	}
}
