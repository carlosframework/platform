package provision

import (
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/edgesfile"
)

func TestConfiguredAndPublishedPoolsAgree(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{"", []string{""}}, {"@shared", []string{""}}, {"ha", []string{"ha"}},
		{"ha,@shared", []string{"", "ha"}}, {"ha,ha,@shared,@shared", []string{"", "ha"}},
		{"INVALID,@wrong", []string{}}, {"INVALID,ha", []string{"ha"}},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			cfg := ReconcileConfig{Pools: ParseBoxPools(tc.raw)}
			evidence := cfg.ServedPools()
			got, known := evidence.Pools()
			if !known || !slices.Equal(got, tc.want) {
				t.Fatalf("evidence %s, want %v", evidence, tc.want)
			}
			for _, pool := range []string{"", "ha", "other", "INVALID"} {
				want := slices.Contains(tc.want, pool)
				if poolServed(cfg.Pools, pool) != want || evidence.Serves(pool) != want {
					t.Errorf("pool %q disagrees", pool)
				}
			}
		})
	}
	for _, raw := range []string{"", "null", "[]", "{}", `["ha",null]`, `["ha","ha"]`, `["ha",7]`} {
		if edgesfile.PoolEvidence(raw).Serves("ha") {
			t.Errorf("remote evidence %q serves ha", raw)
		}
	}
}
