package provision

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// sealedFor is a stand-in bound envelope: the CSB2 prefix and some bytes.
// ValidImageKeys reads the version prefix only; the console runs the full
// envelope check before writing key state.
func sealedFor(tag string) string {
	return base64.StdEncoding.EncodeToString(append([]byte("CSB2"), []byte(tag)...))
}

var (
	testKeyA = ImageKey{Kid: "abcdefgh", Sealed: sealedFor("key-a")}
	testKeyB = ImageKey{Kid: "bcdefghi", Sealed: sealedFor("key-b")}
)

func TestRecordImageKeysAreAdditive(t *testing.T) {
	t.Parallel()
	const legacy = `{"schema":1,"host":"shop.example.com","slug":"shop","app":"shop","account":"abc","region":"ie","channel":"stable","created_at":"2026-11-10T09:00:00Z"}`
	var rec Record
	if err := json.Unmarshal([]byte(legacy), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ImageKeys != nil {
		t.Fatalf("a record from before the field has ImageKeys %v", rec.ImageKeys)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "image_keys") {
		t.Fatalf("a record without keys grew the key: %s", raw)
	}
	rec.ImageKeys = []ImageKey{testKeyA}
	raw, _ = json.Marshal(rec)
	var back Record
	if err := json.Unmarshal(raw, &back); err != nil || !slices.Equal(back.ImageKeys, rec.ImageKeys) {
		t.Fatalf("round trip = %v, %v", back.ImageKeys, err)
	}
}

func TestValidImageKeysTable(t *testing.T) {
	t.Parallel()
	v1 := base64.StdEncoding.EncodeToString(append([]byte{0x04}, []byte("unbound")...))
	csb3 := base64.StdEncoding.EncodeToString([]byte("CSB3pq"))
	good := [][]ImageKey{nil, {}, {testKeyA}, {testKeyB, testKeyA}, {{Kid: "cdefghij", Sealed: csb3}}}
	for _, keys := range good {
		if err := ValidImageKeys(keys); err != nil {
			t.Errorf("ValidImageKeys(%v) = %v", keys, err)
		}
	}
	bad := map[string][]ImageKey{
		"three keys":     {testKeyA, testKeyB, {Kid: "cdefghij", Sealed: sealedFor("c")}},
		"bad kid":        {{Kid: "ABCDEFGH", Sealed: sealedFor("a")}},
		"short kid":      {{Kid: "abc", Sealed: sealedFor("a")}},
		"kid twice":      {testKeyA, {Kid: testKeyA.Kid, Sealed: sealedFor("other")}},
		"not base64":     {{Kid: "abcdefgh", Sealed: "not base64!"}},
		"unbound v1":     {{Kid: "abcdefgh", Sealed: v1}},
		"empty sealed":   {{Kid: "abcdefgh", Sealed: ""}},
		"unknown prefix": {{Kid: "abcdefgh", Sealed: base64.StdEncoding.EncodeToString([]byte("CSB9xx"))}},
	}
	for name, keys := range bad {
		if err := ValidImageKeys(keys); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEncodeImageKeysIsCanonical(t *testing.T) {
	t.Parallel()
	if EncodeImageKeys(nil) != "" || EncodeImageKeys([]ImageKey{}) != "" {
		t.Fatal("no keys must encode as the empty string")
	}
	enc := EncodeImageKeys([]ImageKey{testKeyB, testKeyA})
	want := `[{"kid":"bcdefghi","sealed":"` + testKeyB.Sealed + `"},{"kid":"abcdefgh","sealed":"` + testKeyA.Sealed + `"}]`
	if enc != want {
		t.Fatalf("encoded %s\nwant    %s", enc, want)
	}
	got, err := DecodeImageKeys(enc)
	if err != nil || !slices.Equal(got, []ImageKey{testKeyB, testKeyA}) {
		t.Fatalf("decode = %v, %v", got, err)
	}
	if got, err := DecodeImageKeys(""); err != nil || got != nil {
		t.Fatalf(`decode("") = %v, %v`, got, err)
	}
	for _, junk := range []string{"x", `[{"kid":"abcdefgh"}]`, `[{"kid":"abcdefgh","sealed":"` + testKeyA.Sealed + `","extra":1}]`, enc + "[]", enc + "]", enc + "}", enc + "]" + enc, enc + " x"} {
		if _, err := DecodeImageKeys(junk); err == nil {
			t.Errorf("DecodeImageKeys(%q) accepted", junk)
		}
	}
}

func TestSetRecordImageKeysRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := assetGenTestRecord(t, s, "shop.example.com")
	for _, keys := range [][]ImageKey{{testKeyA}, {testKeyB, testKeyA}, nil} {
		if changed, err := SetRecordImageKeys(ctx, s, rec.Account, rec.App, rec.Host, keys); err != nil || !changed {
			t.Fatalf("SetRecordImageKeys(%v) = %v, %v, want a write", keys, changed, err)
		}
		got, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.ImageKeys, keys) || got.Region != rec.Region || got.Channel != rec.Channel {
			t.Fatalf("after %v the record holds %+v", keys, got)
		}
	}
	if _, err := SetRecordImageKeys(ctx, s, rec.Account, rec.App, "gone.example.com", []ImageKey{testKeyA}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a gone record: %v, want os.ErrNotExist", err)
	}
	if _, err := SetRecordImageKeys(ctx, s, rec.Account, rec.App, rec.Host, []ImageKey{{Kid: "bad", Sealed: "x"}}); err == nil {
		t.Fatal("invalid keys were written")
	}
}

func TestSetRecordImageKeysUnchangedWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := assetGenTestRecord(t, s, "shop.example.com")
	key := RecordKey(rec.Account, rec.App, rec.Host)
	etag := func() string {
		t.Helper()
		_, tag, err := s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return tag
	}
	if _, err := SetRecordImageKeys(ctx, s, rec.Account, rec.App, rec.Host, []ImageKey{testKeyA}); err != nil {
		t.Fatal(err)
	}
	before := etag()
	if changed, err := SetRecordImageKeys(ctx, s, rec.Account, rec.App, rec.Host, []ImageKey{testKeyA}); err != nil || changed {
		t.Fatalf("the same keys again = %v, %v, want no write", changed, err)
	}
	if etag() != before {
		t.Fatal("the same keys again rewrote the record")
	}
}

func TestRouteForCarriesImageKeys(t *testing.T) {
	t.Parallel()
	rec := Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: "abc", Region: "ie", Channel: "stable"}
	if rt := RouteFor(rec, "/data", "", false, nil); rt.ImageKeys != "" {
		t.Fatalf("a record without keys gave the row %q", rt.ImageKeys)
	}
	rec.ImageKeys = []ImageKey{testKeyB, testKeyA}
	if rt := RouteFor(rec, "/data", "", false, nil); rt.ImageKeys != EncodeImageKeys(rec.ImageKeys) {
		t.Fatalf("row image keys %q", rt.ImageKeys)
	}
	rec.ImageKeys = []ImageKey{{Kid: "abcdefgh", Sealed: base64.StdEncoding.EncodeToString([]byte{0x04, 1, 2})}}
	if rt := RouteFor(rec, "/data", "", false, nil); rt.ImageKeys != "" {
		t.Fatalf("a record with an unbound key gave the row %q, want none", rt.ImageKeys)
	}
}

// TestReconcileConvergesImageKeys: convergeOwned moves the row's keys to the
// record's, rotated and then cleared, and a dry run changes nothing.
func TestReconcileConvergesImageKeys(t *testing.T) {
	t.Parallel()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rec := Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: "abc", Region: "ie", Channel: "stable"}
	if err := reg.Upsert(RouteFor(rec, "/data", "", false, nil)); err != nil {
		t.Fatal(err)
	}
	row := func() registry.Route {
		t.Helper()
		rt, err := reg.Get(rec.Host)
		if err != nil || rt == nil {
			t.Fatalf("Get: %v %v", rt, err)
		}
		return *rt
	}
	rec.ImageKeys = []ImageKey{testKeyA}
	if _, err := convergeOwned(reg, row(), rec, nil, true, appPolicyCols{}, true); err != nil {
		t.Fatal(err)
	}
	if row().ImageKeys != "" {
		t.Fatal("a dry run wrote the keys")
	}
	for _, keys := range [][]ImageKey{{testKeyA}, {testKeyB, testKeyA}, nil} {
		rec.ImageKeys = keys
		if _, err := convergeOwned(reg, row(), rec, nil, true, appPolicyCols{}, false); err != nil {
			t.Fatal(err)
		}
		if got := row().ImageKeys; got != EncodeImageKeys(keys) {
			t.Fatalf("after converging %v the row holds %q", keys, got)
		}
	}
}

// TestShapeMismatchIgnoresImageKeys: a row whose keys differ from the
// record's is converged, not treated as another shape (adoption refuses a
// mismatched shape).
func TestShapeMismatchIgnoresImageKeys(t *testing.T) {
	t.Parallel()
	rec := Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: "abc", Region: "ie", Channel: "stable"}
	want := RouteFor(rec, "/data", "", false, nil)
	existing := want
	existing.ImageKeys = EncodeImageKeys([]ImageKey{testKeyA})
	if m := shapeMismatch(existing, want); m != "" {
		t.Fatalf("shapeMismatch over image keys alone = %q", m)
	}
}
