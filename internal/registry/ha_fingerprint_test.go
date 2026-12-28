package registry

import "testing"

// #2188: the HA mark decides which box serves a host, so marking an existing
// route must move the digest the edge's watcher polls. SetHA is the only
// write a conversion makes to the row.
func TestFingerprintSeesTheHAMark(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "shop.example.com"
	if err := reg.Upsert(Route{Host: host, Kind: "instance", Status: "ready", App: "shop", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	unmarked := fingerprintOf(t, reg)
	if err := reg.SetHA(host); err != nil {
		t.Fatal(err)
	}
	marked := fingerprintOf(t, reg)
	if marked == unmarked {
		t.Fatalf("SetHA left the fingerprint at %s", marked)
	}
	if err := reg.SetHA(host); err != nil {
		t.Fatal(err)
	}
	if again := fingerprintOf(t, reg); again != marked {
		t.Fatalf("a second SetHA moved the fingerprint from %s to %s", marked, again)
	}
}
