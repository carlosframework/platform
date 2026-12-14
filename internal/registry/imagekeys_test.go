package registry

import (
	"path/filepath"
	"testing"
)

const (
	testImageKeysA = `[{"kid":"abcdefgh","sealed":"Q1NCMmtleWE="}]`
	testImageKeysB = `[{"kid":"bcdefghi","sealed":"Q1NCMmtleWI="},{"kid":"abcdefgh","sealed":"Q1NCMmtleWE="}]`
)

func imageKeysRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// TestUpsertRoundTripsImageKeys is TestUpsertRoundTripsAllColumns' check for
// the image_keys column, kept apart because that file is at its size cap.
func TestUpsertRoundTripsImageKeys(t *testing.T) {
	t.Parallel()
	r := imageKeysRegistry(t)
	want := Route{Host: "shop.example.com", Slug: "shop", Kind: "instance", Addr: "127.0.0.1:8080",
		Status: "ready", App: "shop", Account: "abc", Region: "ie", Channel: "stable",
		AssetGen: "0123456789abcdef", ProcessSizes: "web=small", ImageKeys: testImageKeysA, CreatedAt: 1700000000}
	if err := r.Upsert(want); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(want.Host)
	if err != nil || got == nil {
		t.Fatalf("Get = %v, %v", got, err)
	}
	if *got != want {
		t.Fatalf("round trip mismatch:\n got  %+v\n want %+v", *got, want)
	}
}

// TestSetImageKeysConvergesBothWays: the narrow setter moves the column to a
// new list and back down to "", and refuses an unknown host.
func TestSetImageKeysConvergesBothWays(t *testing.T) {
	t.Parallel()
	r := imageKeysRegistry(t)
	if err := r.Upsert(Route{Host: "shop.example.com", Kind: "instance", Addr: "127.0.0.1:8080", App: "shop", Account: "abc"}); err != nil {
		t.Fatal(err)
	}
	for _, keys := range []string{testImageKeysA, testImageKeysB, ""} {
		if err := r.SetImageKeys("shop.example.com", keys); err != nil {
			t.Fatal(err)
		}
		got, _ := r.Get("shop.example.com")
		if got.ImageKeys != keys {
			t.Fatalf("after SetImageKeys(%q) the row holds %q", keys, got.ImageKeys)
		}
	}
	if err := r.SetImageKeys("nobody.example.com", testImageKeysA); err == nil {
		t.Fatal("SetImageKeys on an unknown host succeeded")
	}
}

// TestUpsertConflictKeepsImageKeysForTheSameTenant: a bare re-add keeps the
// row's keys while the tenant stays the same, and a replacement tenant takes
// the incoming keys, empty included, never the previous app's.
func TestUpsertConflictKeepsImageKeysForTheSameTenant(t *testing.T) {
	t.Parallel()
	r := imageKeysRegistry(t)
	base := Route{Host: "shop.example.com", Kind: "instance", Addr: "127.0.0.1:8080", App: "shop", Account: "abc"}
	withKeys := base
	withKeys.ImageKeys = testImageKeysA
	if err := r.Upsert(withKeys); err != nil {
		t.Fatal(err)
	}
	if err := r.Upsert(base); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Get(base.Host); got.ImageKeys != testImageKeysA {
		t.Fatalf("a bare re-add for the same tenant left %q", got.ImageKeys)
	}
	other := base
	other.App = "blog"
	if err := r.Upsert(other); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Get(base.Host); got.ImageKeys != "" {
		t.Fatalf("a replacement tenant inherited keys %q", got.ImageKeys)
	}
}

// TestFingerprintSeesImageKeys: both fingerprints move when the keys do, and
// a row that never had keys digests as it did before the column existed (the
// value is folded in only when set, so the empty value adds nothing).
func TestFingerprintSeesImageKeys(t *testing.T) {
	t.Parallel()
	r := imageKeysRegistry(t)
	if err := r.Upsert(Route{Host: "shop.example.com", Kind: "instance", Addr: "127.0.0.1:8080", App: "shop", Account: "abc"}); err != nil {
		t.Fatal(err)
	}
	fp := func() (string, string) {
		t.Helper()
		a, err := r.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		b, err := r.SnapshotFingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return a, b
	}
	f0, s0 := fp()
	if err := r.SetImageKeys("shop.example.com", testImageKeysA); err != nil {
		t.Fatal(err)
	}
	f1, s1 := fp()
	if f1 == f0 || s1 == s0 {
		t.Fatalf("keys set: fingerprints unchanged (%v %v)", f1 == f0, s1 == s0)
	}
	if err := r.SetImageKeys("shop.example.com", testImageKeysB); err != nil {
		t.Fatal(err)
	}
	f2, s2 := fp()
	if f2 == f1 || s2 == s1 {
		t.Fatal("keys rotated: fingerprints unchanged")
	}
	if err := r.SetImageKeys("shop.example.com", ""); err != nil {
		t.Fatal(err)
	}
	if f3, s3 := fp(); f3 != f0 || s3 != s0 {
		t.Fatal("keys cleared: fingerprints differ from a row that never had keys")
	}
}

// TestOldRegistryWithoutTheColumnMigrates: a registry from before the column
// opens, gains it, and reads its rows with no keys, on every open.
func TestOldRegistryWithoutTheColumnMigrates(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "registry.db")
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Upsert(Route{Host: "shop.example.com", Kind: "instance", Socket: "/s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.sql.Exec(`DROP TRIGGER IF EXISTS ha_route_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.sql.Exec(`ALTER TABLE routes DROP COLUMN image_keys`); err != nil {
		t.Fatal(err)
	}
	r.Close()
	for i := 0; i < 2; i++ {
		r, err = Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		rt, err := r.Get("shop.example.com")
		want := ""
		if i > 0 {
			want = testImageKeysA // written by the first open, kept by the second
		}
		if err != nil || rt == nil || rt.ImageKeys != want {
			t.Fatalf("open %d: %+v %v", i, rt, err)
		}
		if err := r.SetImageKeys("shop.example.com", testImageKeysA); err != nil {
			t.Fatalf("open %d: SetImageKeys: %v", i, err)
		}
		r.Close()
	}
}
