package provision

import (
	"reflect"
	"testing"
)

// The inventory's listing-to-hostname mapping (nearest-region never-reuse
// plan, Task 6; spec §3 sources 2 and 3).

func TestBucketListingSuffixHostsStayDistinct(t *testing.T) {
	hosts, unmapped := HostsFromBucketListing("instances", []string{
		"instances/app.example.co/0000/0000000000000001-0000000000000001.ltx",
		"instances/app.example.com/0000/0000000000000001-0000000000000001.ltx",
		"moves/app.example.co/mv_x/0000/a.ltx",
	})
	if !reflect.DeepEqual(hosts, []string{"app.example.co", "app.example.com"}) || len(unmapped) != 0 {
		t.Fatalf("hosts %v unmapped %v", hosts, unmapped)
	}
}

func TestBucketListingRoots(t *testing.T) {
	hosts, unmapped := HostsFromBucketListing("data/replicas", []string{
		"data/replicas/a.example.com/0000/x.ltx",
		"moves/b.example.com/mv_1/0000/x.ltx",
		"moves/@offline/c.example.com/mv_2/files.sealed",
		"moves/@lanes/uk/whatever",
		"seeds/d.example.com/sd_1/snapshot.db",
		"instances/e.example.com/0000/x.ltx", // not under the configured prefix
		"moves/@other/f.example.com/x",
		"seeds/",
	})
	if want := []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com"}; !reflect.DeepEqual(hosts, want) {
		t.Fatalf("hosts = %v, want %v", hosts, want)
	}
	if want := []string{"instances/e.example.com/0000/x.ltx", "moves/@other/f.example.com/x", "seeds/"}; !reflect.DeepEqual(unmapped, want) {
		t.Fatalf("unmapped = %v, want %v", unmapped, want)
	}
}

// TestListingHostNormalisation: nothing is normalised. A name
// controlname.ValidHostShape refuses (uppercase, a trailing dot, an empty
// label) maps to no hostname and is reported unmapped.
func TestListingHostNormalisation(t *testing.T) {
	hosts, unmapped := HostsFromBucketListing("instances", []string{
		"instances/Shop.example.com/0000/x.ltx",
		"instances/shop.example.com./0000/x.ltx",
		"instances/shop..example.com/0000/x.ltx",
		"seeds/SHOP.EXAMPLE.COM/sd/snapshot.db",
	})
	if len(hosts) != 0 || len(unmapped) != 4 {
		t.Fatalf("hosts %v unmapped %v", hosts, unmapped)
	}
}
