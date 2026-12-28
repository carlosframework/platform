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

// #2191: pool and provisioned decide, with the HA mark, whether this box may
// serve a host. Adoption sets provisioned alone, and an upsert can change the
// pool alone, so each must move the digest by itself.
func TestFingerprintSeesPoolAndProvisioned(t *testing.T) {
	reg := openTestRegistry(t)
	rt := Route{Host: "shop.example.com", Kind: "instance", Status: "ready", App: "shop", Channel: "stable"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	prev := fingerprintOf(t, reg)
	moved := func(what string) {
		t.Helper()
		fp := fingerprintOf(t, reg)
		if fp == prev {
			t.Errorf("%s left the fingerprint at %s", what, fp)
		}
		prev = fp
	}
	if err := reg.SetProvisioned(rt.Host, true); err != nil {
		t.Fatal(err)
	}
	moved("SetProvisioned(true)")
	if err := reg.SetProvisioned(rt.Host, false); err != nil {
		t.Fatal(err)
	}
	moved("SetProvisioned(false)")
	rt.Pool = "ha"
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if got, err := reg.Get(rt.Host); err != nil || got == nil || got.Pool != "ha" {
		t.Fatalf("the pool did not change: %+v, %v", got, err)
	}
	moved("a new pool")
}
