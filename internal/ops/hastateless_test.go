package ops

import (
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// An HA instance's database is replicated whatever its build says, and the
// box asked to check it may hold a row from before that.
func TestHibernatingHostsKeepsAnHAInstanceOnAStatelessBuild(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	for host, ha := range map[string]bool{"shop.example.com": true, "cafe.example.com": false} {
		rt := registry.Route{Host: host, App: "shop", Account: "acme", Kind: "instance", Status: "live", Hibernate: true, Stateless: true, HA: ha,
			Socket: filepath.Join(dir, host+".sock"), DBPath: filepath.Join(dir, host+".db")}
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	hosts, err := HibernatingHosts(reg)
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 || hosts[0].Host != "shop.example.com" {
		t.Fatalf("%+v, want the HA instance alone", hosts)
	}
}
