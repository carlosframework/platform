package registry

import "testing"

// A registry with no rate-limited rows digests exactly as it did before the
// column existed, so rolling this out reloads no edge and forces no snapshot.
// The digests are hard-coded from the encoding before the column was added,
// for a fixed fixture; they must never be re-pinned to follow a change to the
// rate_limit term.
// Fingerprint's golden was re-pinned once, when every row's identity (host,
// kind, account, app) joined its encoding (fleet public routes review R1,
// finding 1); rate_limit still adds nothing while unset. SnapshotFingerprint's is
// as produced.
func TestFingerprintsUnchangedWithoutRateLimit(t *testing.T) {
	reg := openTestRegistry(t)
	for _, rt := range []Route{
		{Host: "a.example.com", Kind: "static", Status: "ready", CreatedAt: 1000},
		{Host: "b.example.com", Kind: "instance", Status: "ready", Socket: "/run/b.sock", DBPath: "/data/b.db",
			Version: "v1", Channel: "stable", Region: "ie", Hibernate: true, CreatedAt: 1000},
		{Host: "c.example.com", Kind: "service", Addr: "127.0.0.1:9", Status: "ready", Gate: "$2a$10$hash", CreatedAt: 1000},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	fp, err := reg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	snap, err := reg.SnapshotFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	const wantFP, wantSnap = "3:eb320047f70557ed38dca3e3d8737eedd9dde9eaeab6d06b3087c35a254a7d5b", "3:b0eafec28c73c277183b73cd69ec5fe9d443781ebde4ce3c795ce51ec5ddc79d"
	if fp != wantFP {
		t.Errorf("Fingerprint = %s, want %s", fp, wantFP)
	}
	if snap != wantSnap {
		t.Errorf("SnapshotFingerprint = %s, want %s", snap, wantSnap)
	}
}
