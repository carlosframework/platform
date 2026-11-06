package activator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/registry"
)

// The claim snapshot's Limit is the effective size (#329): the size column
// when it names a row, the Tier seam's (the build's) tier when it is empty.
func TestClaimSnapshotCarriesTheEffectiveSize(t *testing.T) {
	t.Parallel()
	const host = "snapshot-size.example.com"
	data, opt := t.TempDir(), t.TempDir()
	b := &ExecBackend{ServedPools: eligibleSharedPools, DataDir: data, OptDir: opt, Tier: func(registry.Route) cgroup.Limit { return cgroup.TierChildren }}
	stageLiveUnderAccount(t, opt, host, "bab", "v1", "jam")
	if err := os.WriteFile(filepath.Join(data, host+".env"), []byte("CARLOS_ADMIN_TOKEN="+strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := registry.Route{Host: host, Socket: filepath.Join(t.TempDir(), "app.sock"), DBPath: filepath.Join(data, host+".db")}
	small, _ := cgroup.SizeByName("small")
	for _, c := range []struct {
		size string
		want cgroup.Limit
	}{
		{"small", small.Limit},
		{"", cgroup.TierChildren},
	} {
		rt.Size = c.size
		snap, err := b.SnapshotClaimLaunch(t.Context(), rt)
		if err != nil {
			t.Fatalf("size %q: %v", c.size, err)
		}
		if snap.Limit != c.want || (c.size == "small" && snap.Limit.MemoryMax != 256<<20) {
			t.Fatalf("size %q: snapshot Limit %+v, want %+v", c.size, snap.Limit, c.want)
		}
	}
}
