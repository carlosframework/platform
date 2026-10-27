package layout

import (
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
)

// The box half of the inventory's listing mapping (nearest-region
// never-reuse plan, Task 6).

func TestBoxListingNormalisation(t *testing.T) {
	hosts, unmapped := HostsFromBoxListing([]string{
		".offline-moves/Shop.example.com/x",
		"instances/shop.example.com./x.db",
		"Shop.example.com.db",
		"shop.example.com..db",
		"Shop.Example.com",
	})
	want := []string{".offline-moves/Shop.example.com", "Shop.Example.com", "Shop.example.com.db", "instances/shop.example.com.", "shop.example.com..db"}
	if len(hosts) != 0 || !reflect.DeepEqual(unmapped, want) {
		t.Fatalf("hosts %v unmapped %v, want unmapped %v", hosts, unmapped, want)
	}
}

func TestBoxListingHiddenEntries(t *testing.T) {
	hosts, unmapped := HostsFromBoxListing([]string{
		".parked/cc4f/a.example.com/f32d",
		".journal-b.example.com",
		".hostexec/x",
		".moves/c.example.com",
		".layout",
	})
	got := map[string]bool{}
	for _, h := range hosts {
		got[h] = true
	}
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if !got[h] {
			t.Errorf("%s not marked (hosts %v)", h, hosts)
		}
	}
	if len(unmapped) != 0 {
		t.Fatalf("unmapped %v", unmapped)
	}
}

func TestBoxListingShapes(t *testing.T) {
	hosts, unmapped := HostsFromBoxListing([]string{
		".",
		"registry.db",
		"litestream.env",
		"static",
		"static/site.example.com/index.html",
		"a.example.com.db",
		"a.example.com.db-wal",
		".activator-b.example.com.db-litestream",
		"c.example.com.env",
		"d.example.com",
		"d.example.com/instance.key",
		"e.example.com-blobs",
		"instances",
		"instances/f.example.com",
		"instances/f.example.com/f.example.com.db",
		".instances/g.example.com/g.example.com.db",
		".offline-moves/h.example.com/mv_1/files.tar",
	})
	// Hazard-complete: every host whose data is listed is marked. A flat
	// name may also mark shorter host-like prefixes (d.example for
	// d.example.com): over-marking is the accepted cost (spec §1).
	got := map[string]bool{}
	for _, h := range hosts {
		got[h] = true
	}
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com", "g.example.com", "h.example.com"} {
		if !got[h] {
			t.Errorf("%s is not marked (hosts %v)", h, hosts)
		}
	}
	// The box's own files and static sites are nobody's.
	for _, h := range []string{"registry", "registry.db", "litestream", "litestream.env", "static", "site.example.com"} {
		if got[h] {
			t.Errorf("%s was marked", h)
		}
	}
	if len(unmapped) != 0 {
		t.Fatalf("unmapped %v", unmapped)
	}
}

// A file with a platform suffix also marks every host-like prefix of its
// name (Astra branch r1, P1): shop.example.com.backup.db is
// shop.example.com.backup's database by its shape and shop.example.com's
// file by belongsTo, so a leftover of either marks both.
func TestFixedSuffixNameMarksItsOwner(t *testing.T) {
	hosts, unmapped := HostsFromBoxListing([]string{"shop.example.com.backup.db", ".activator-shop.example.com.old.db-litestream"})
	got := map[string]bool{}
	for _, h := range hosts {
		got[h] = true
	}
	for _, h := range []string{"shop.example.com", "shop.example.com.backup", "shop.example.com.old"} {
		if !got[h] {
			t.Errorf("%s is not marked (hosts %v)", h, hosts)
		}
	}
	if !belongsTo("shop.example.com.backup.db", "shop.example.com") {
		t.Fatal("fixture: belongsTo no longer gives the file to shop.example.com")
	}
	if len(unmapped) != 0 {
		t.Fatalf("unmapped %v", unmapped)
	}
}

func TestHashedInstanceDirMapsByInnerFile(t *testing.T) {
	long := strings.Repeat("a", 40) + ".example.com"
	id := provision.InstanceID(long)
	if !strings.HasPrefix(id, "_") {
		t.Fatalf("fixture: %q is not hashed", id)
	}
	hosts, unmapped := HostsFromBoxListing([]string{
		"instances/" + id,
		"instances/" + id + "/" + long + ".db",
		"instances/" + id + "/" + long + ".db-wal",
	})
	if !reflect.DeepEqual(hosts, []string{long}) || len(unmapped) != 0 {
		t.Fatalf("hosts %v unmapped %v", hosts, unmapped)
	}
}

func TestHashedInstanceDirWithoutHostIsUnmapped(t *testing.T) {
	long := strings.Repeat("b", 40) + ".example.com"
	id := provision.InstanceID(long)
	other := strings.Repeat("c", 40) + ".example.com"
	hosts, unmapped := HostsFromBoxListing([]string{
		"instances/" + id,
		"instances/" + id + "/blobs",
		"instances/" + id + "/" + other + ".db", // a host that does not hash to this id
		".instances/_zzz",
	})
	if len(hosts) != 0 || !reflect.DeepEqual(unmapped, []string{".instances/_zzz", "instances/" + id}) {
		t.Fatalf("hosts %v unmapped %v", hosts, unmapped)
	}
}

// The readiness probe's own instance directory (instancectl.ProbeDirName,
// made at bootstrap under .instances/ and seen as instances/ on a box) is
// the box's, not a host's: skipped with whatever the probe left in it. Only
// that exact name is skipped; any other "_" id is still a hashed id, and
// unmapped without a host-named file inside (discussion 437).
func TestBoxListingSkipsTheProbeDir(t *testing.T) {
	hosts, unmapped := HostsFromBoxListing([]string{
		"instances/_probe", ".instances/_probe", "instances/_probe/link", ".instances/_probe/probe.example.com.db",
		"./instances/_probe/",
	})
	if len(hosts) != 0 || len(unmapped) != 0 {
		t.Fatalf("the probe dir maps to %q, unmapped %q; want nothing", hosts, unmapped)
	}
	_, unmapped = HostsFromBoxListing([]string{"instances/_probex", ".instances/_Probe", "instances/_probe.example.com"})
	if want := []string{".instances/_Probe", "instances/_probe.example.com", "instances/_probex"}; !reflect.DeepEqual(unmapped, want) {
		t.Fatalf("near-probe names: unmapped %q, want %q", unmapped, want)
	}
	if instancectl.ProbeDirName != "_probe" {
		t.Fatalf("ProbeDirName = %q: the dev listings and this test assume _probe", instancectl.ProbeDirName)
	}
}
