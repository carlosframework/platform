package registry

import "testing"

const rlCol = `{"busy_at":20,"rate":50}`

func TestRateLimitColumnRoundTrip(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "rl.example.com"
	if err := reg.Upsert(Route{Host: host, Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetRateLimit(host, rlCol); err != nil {
		t.Fatal(err)
	}
	if got := mustRoute(t, reg, host).RateLimit; got != rlCol {
		t.Fatalf("RateLimit = %q, want %q", got, rlCol)
	}
	if err := reg.SetRateLimit("nope.example.com", rlCol); err == nil {
		t.Fatal("SetRateLimit on an unmatched host: want error, got nil")
	}
}

// A full-row writer that predates the column must not reset an owner's
// limits to the defaults; SetRateLimit is the one door that clears them.
func TestUpsertPreservesRateLimit(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "rl.example.com"
	if err := reg.Upsert(Route{Host: host, Kind: "instance", Status: "ready", RateLimit: rlCol}); err != nil {
		t.Fatal(err)
	}
	if got := mustRoute(t, reg, host).RateLimit; got != rlCol {
		t.Fatalf("RateLimit after upsert = %q", got)
	}
	if err := reg.Upsert(Route{Host: host, Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if got := mustRoute(t, reg, host).RateLimit; got != rlCol {
		t.Fatalf("RateLimit after a column-less upsert = %q, want it preserved", got)
	}
	if err := reg.SetRateLimit(host, ""); err != nil {
		t.Fatal(err)
	}
	if got := mustRoute(t, reg, host).RateLimit; got != "" {
		t.Fatalf("RateLimit after SetRateLimit(\"\") = %q, want cleared", got)
	}
}

func TestFingerprintMovesOnRateLimit(t *testing.T) {
	reg := openTestRegistry(t)
	const host = "rl.example.com"
	if err := reg.Upsert(Route{Host: host, Kind: "static", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	fp := func() string {
		t.Helper()
		v, err := reg.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	snap := func() string {
		t.Helper()
		v, err := reg.SnapshotFingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	f0, s0 := fp(), snap()
	if err := reg.SetRateLimit(host, rlCol); err != nil {
		t.Fatal(err)
	}
	f1, s1 := fp(), snap()
	if f1 == f0 {
		t.Fatal("rate_limit set is invisible to Fingerprint: the edge would keep the old limits")
	}
	if s1 == s0 {
		t.Fatal("rate_limit set is invisible to SnapshotFingerprint")
	}
	if err := reg.SetRateLimit(host, `{"busy_at":20,"rate":51}`); err != nil {
		t.Fatal(err)
	}
	if fp() == f1 {
		t.Fatal("a changed rate_limit value is invisible to Fingerprint")
	}
	if err := reg.SetRateLimit(host, ""); err != nil {
		t.Fatal(err)
	}
	// Cleared is the digest it was before it was ever set.
	if got := fp(); got != f0 {
		t.Fatalf("Fingerprint after clearing = %q, want the original %q", got, f0)
	}
	if got := snap(); got != s0 {
		t.Fatalf("SnapshotFingerprint after clearing = %q, want the original %q", got, s0)
	}
}

func TestRemoteSetRateLimit(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	const host = "remote.example.com"
	if err := r.Upsert(Route{Host: host, Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetRateLimit(host, rlCol); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(host)
	if err != nil || got == nil || got.RateLimit != rlCol {
		t.Fatalf("route = %+v, %v", got, err)
	}
	if err := r.SetRateLimit(host, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Get(host); err != nil || got == nil || got.RateLimit != "" {
		t.Fatalf("route after clearing = %+v, %v", got, err)
	}
	if err := r.SetRateLimit("nobody.example.com", rlCol); err == nil {
		t.Fatal("an unknown host was not an error")
	}
}
