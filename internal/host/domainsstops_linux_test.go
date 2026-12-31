package host

import "testing"

// A claim refuses a shared path that has its hostname in it, so the count's file
// must not get in the way of a hostname like its own.
func TestDomainsStopsFileNamesNoHost(t *testing.T) {
	b := newStopsBox(t)
	b.pass(stopAt("a.example.com"))
	for _, host := range []string{"domains-pass", "domains", "shop.example"} {
		if err := heldLockCensus(t, b.dir, host); err != nil {
			t.Errorf("a claim for %s: %v", host, err)
		}
	}
}
