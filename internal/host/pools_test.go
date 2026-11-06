package host

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
)

func TestConfiguredAndPublishedPoolsAgree(t *testing.T) {
	for raw, wantPools := range map[string][]string{
		"": {""}, "@shared": {""}, "ha": {"ha"}, "ha,@shared": {"", "ha"},
		"ha,ha,@shared": {"", "ha"}, "INVALID": {}, "INVALID,ha": {"ha"},
	} {
		t.Run(raw, func(t *testing.T) {
			cfg := provisionTickConfig(func(key string) string {
				if key == "CARLOS_POOLS" {
					return raw
				}
				return ""
			})
			st, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
			ident := edgesFile{Box: "self", ServedPools: edgesFileServedPools(cfg)}
			var last []byte
			if err := edgesFilePass(t.Context(), st, reg, ident, "", &last); err != nil {
				t.Fatal(err)
			}
			body, _, err := st.Get(t.Context(), edgesFileKey("self"))
			if err != nil {
				t.Fatal(err)
			}
			var published edgesfile.PlacementView
			if err = json.Unmarshal(body, &published); err != nil {
				t.Fatal(err)
			}
			for _, pool := range []string{"", "ha", "other"} {
				want := slices.Contains(wantPools, pool)
				shared, _ := cfg.SharedInstanceEligibility()
				if cfg.ServedPools().Serves(pool) != want || published.ServedPools.Serves(pool) != want || (pool == "" && shared != want) {
					t.Fatalf("pool %q: published %s config %s", pool, published.ServedPools, cfg.ServedPools())
				}
			}
			pools, known := published.ServedPools.Pools()
			if !known || !slices.Equal(pools, wantPools) {
				t.Fatalf("publication %s", body)
			}
		})
	}
}

func testSharedPoolEvidence() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`[""]`) }
