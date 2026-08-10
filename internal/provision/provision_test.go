package provision

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestValidHost(t *testing.T) {
	cases := []struct {
		host, domain string
		want         bool
	}{
		{"acme.go.tito.io", "go.tito.io", true},
		{"a.go.tito.io", "go.tito.io", true},
		{"acme.go.tito.io", "other.io", false},   // wrong suffix
		{"go.tito.io", "go.tito.io", false},      // no label
		{"a.b.go.tito.io", "go.tito.io", false},  // two labels
		{"Acme.go.tito.io", "go.tito.io", false}, // uppercase refused, not folded
		{"-a.go.tito.io", "go.tito.io", false},   // leading hyphen
		{"a-.go.tito.io", "go.tito.io", false},   // trailing hyphen
		{"../x.go.tito.io", "go.tito.io", false}, // traversal shapes
		{"a/b.go.tito.io", "go.tito.io", false},
		{"acme.go.tito.io", "", false},                                  // empty domain never validates
		{strings.Repeat("a", 64) + ".go.tito.io", "go.tito.io", false},  // label > 63
		{strings.Repeat("a", 250) + ".go.tito.io", "go.tito.io", false}, // total > 253
	}
	for _, c := range cases {
		if got := ValidHost(c.host, c.domain); got != c.want {
			t.Errorf("ValidHost(%q, %q) = %v, want %v", c.host, c.domain, got, c.want)
		}
	}
}

func TestValidHostShape(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"acme.go.tito.io", true},
		{"a", true},
		{"a..b", false},
		{"a/b", false},
		{".a", false},
		{strings.Repeat("a", 254), false},
		{"Acme", false},
	}
	for _, c := range cases {
		if got := ValidHostShape(c.host); got != c.want {
			t.Errorf("ValidHostShape(%q) = %v, want %v", c.host, got, c.want)
		}
	}
}

func TestValidRegion(t *testing.T) {
	cases := []struct {
		region string
		want   bool
	}{
		{"ie", true},
		{"", true},
		{"IE", false},
		{"x/y", false},
		{strings.Repeat("a", 17), false},
	}
	for _, c := range cases {
		if got := ValidRegion(c.region); got != c.want {
			t.Errorf("ValidRegion(%q) = %v, want %v", c.region, got, c.want)
		}
	}
}

func TestValidPool(t *testing.T) {
	cases := []struct {
		pool string
		want bool
	}{
		{"ie", true},
		{"", true},
		{"IE", false},
		{"x/y", false},
		{strings.Repeat("a", 17), false},
	}
	for _, c := range cases {
		if got := ValidPool(c.pool); got != c.want {
			t.Errorf("ValidPool(%q) = %v, want %v", c.pool, got, c.want)
		}
	}
}

func TestRecordKeyRoundTrip(t *testing.T) {
	key := RecordKey("bad", "tito", "acme.go.tito.io")
	want := "apps/bad/tito/instances/acme.go.tito.io.json"
	if key != want {
		t.Fatalf("RecordKey = %q, want %q", key, want)
	}

	known := map[string]bool{"bad": true}
	acct, app, host, ok := ParseRecordKey(key, known)
	if !ok || acct != "bad" || app != "tito" || host != "acme.go.tito.io" {
		t.Fatalf("ParseRecordKey(%q) = (%q, %q, %q, %v), want (bad, tito, acme.go.tito.io, true)", key, acct, app, host, ok)
	}

	if _, _, _, ok := ParseRecordKey(key, map[string]bool{}); ok {
		t.Errorf("ParseRecordKey with unknown account should refuse, got ok=true")
	}

	if _, _, _, ok := ParseRecordKey(ManifestKey("bad", "tito"), known); ok {
		t.Errorf("ParseRecordKey on the manifest key should refuse, got ok=true")
	}

	if _, _, _, ok := ParseRecordKey("apps/bad/tito/channels/stable.json", known); ok {
		t.Errorf("ParseRecordKey on a channel pointer should refuse, got ok=true")
	}

	if _, _, _, ok := ParseRecordKey("apps/bad/tito/instances/sub/host.json", known); ok {
		t.Errorf("ParseRecordKey with a nested slash after instances/ should refuse, got ok=true")
	}
}

func TestCreateRecordCreateOnly(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := Record{
		Schema: 1, Host: "acme.go.tito.io", Slug: "acme", App: "tito", Account: "bad",
		Channel: "stable", CreatedAt: time.Now().UTC(),
	}

	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatalf("first CreateRecord: %v", err)
	}

	err := CreateRecord(ctx, s, rec)
	if err == nil {
		t.Fatal("second CreateRecord: want error, got nil")
	}
	if !errors.Is(err, release.ErrCASConflict) {
		t.Errorf("second CreateRecord error = %v, want wrapping release.ErrCASConflict", err)
	}
}

// TestSetRecordRegion: an existing record's Region repoints in place — the
// rest of the record (identity, CreatedAt/CreatedBy, Pool, Channel) is
// untouched — and it can be called again to repoint a second time, unlike
// CreateRecord's create-only contract. A host with no record answers
// os.ErrNotExist verbatim.
func TestSetRecordRegion(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := Record{
		Schema: 1, Host: "acme.go.tito.io", Slug: "acme", App: "tito", Account: "bad",
		Pool: "tito", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "alice",
	}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}

	if err := SetRecordRegion(ctx, s, "bad", "tito", "acme.go.tito.io", "fleet/pi"); err != nil {
		t.Fatalf("SetRecordRegion: %v", err)
	}
	got, err := GetRecord(ctx, s, "bad", "tito", "acme.go.tito.io")
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if got.Region != "fleet/pi" {
		t.Fatalf("Region = %q, want fleet/pi", got.Region)
	}
	if got.Pool != rec.Pool || got.Channel != rec.Channel || got.CreatedBy != rec.CreatedBy || !got.CreatedAt.Equal(rec.CreatedAt) {
		t.Fatalf("SetRecordRegion touched more than Region: got %+v, want the rest unchanged from %+v", got, rec)
	}

	// A second repoint (e.g. clearing placement back to unconstrained) is not
	// a create-only conflict.
	if err := SetRecordRegion(ctx, s, "bad", "tito", "acme.go.tito.io", ""); err != nil {
		t.Fatalf("second SetRecordRegion: %v", err)
	}
	got, err = GetRecord(ctx, s, "bad", "tito", "acme.go.tito.io")
	if err != nil {
		t.Fatal(err)
	}
	if got.Region != "" {
		t.Fatalf("Region after clearing = %q, want empty", got.Region)
	}

	if err := SetRecordRegion(ctx, s, "bad", "tito", "missing.go.tito.io", "fleet/pi"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SetRecordRegion on a missing record: err = %v, want os.ErrNotExist", err)
	}
}

func TestManifestRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	m := Manifest{
		Schema: 1, App: "tito", Domain: "go.tito.io", Pool: "tito", Channel: "stable",
		Regions: []string{"ie"}, Seed: []string{"titogo", "seed"},
	}

	if err := PutManifest(ctx, s, "bad", "tito", m); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}

	got, err := GetManifest(ctx, s, "bad", "tito")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	if got.App != m.App || got.Domain != m.Domain || got.Pool != m.Pool ||
		got.Channel != m.Channel || len(got.Regions) != 1 || got.Regions[0] != "ie" ||
		len(got.Seed) != 2 {
		t.Errorf("GetManifest round trip mismatch: got %+v, want %+v", got, m)
	}

	// Update: PutManifest twice must succeed (CAS upsert, not create-only).
	m.Channel = "canary/x"
	if err := PutManifest(ctx, s, "bad", "tito", m); err != nil {
		t.Fatalf("second PutManifest (update): %v", err)
	}
	got, err = GetManifest(ctx, s, "bad", "tito")
	if err != nil {
		t.Fatalf("GetManifest after update: %v", err)
	}
	if got.Channel != "canary/x" {
		t.Errorf("GetManifest after update: Channel = %q, want canary/x", got.Channel)
	}

	// Absence.
	if _, err := GetManifest(ctx, s, "bad", "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GetManifest on absence: err = %v, want os.ErrNotExist", err)
	}

	// A newer-schema body is refused on Get.
	newer := []byte(`{"schema":2,"app":"tito","domain":"go.tito.io"}`)
	if _, err := s.Put(ctx, ManifestKey("bad", "future"), newer, ""); err != nil {
		t.Fatalf("seeding schema-2 manifest: %v", err)
	}
	if _, err := GetManifest(ctx, s, "bad", "future"); err == nil {
		t.Error("GetManifest on schema 2: want error, got nil")
	}
}

func TestListRecords(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())

	hosts := []string{"c.go.tito.io", "a.go.tito.io", "b.go.tito.io"}
	for _, h := range hosts {
		rec := Record{Schema: 1, Host: h, Slug: h[:1], App: "tito", Account: "bad", Channel: "stable", CreatedAt: time.Now().UTC()}
		if err := CreateRecord(ctx, s, rec); err != nil {
			t.Fatalf("CreateRecord(%s): %v", h, err)
		}
	}
	// The manifest sits at the app prefix, not under instances/ — must never
	// be mistaken for a record.
	m := Manifest{Schema: 1, App: "tito", Domain: "go.tito.io"}
	if err := PutManifest(ctx, s, "bad", "tito", m); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}

	recs, truncated, err := ListRecords(ctx, s, "bad", "tito", 10)
	if err != nil {
		t.Fatalf("ListRecords: %v", err)
	}
	if truncated {
		t.Error("ListRecords: truncated = true, want false")
	}
	if len(recs) != 3 {
		t.Fatalf("ListRecords: got %d records, want 3", len(recs))
	}
	for i, want := range []string{"a.go.tito.io", "b.go.tito.io", "c.go.tito.io"} {
		if recs[i].Host != want {
			t.Errorf("ListRecords[%d].Host = %q, want %q (not sorted)", i, recs[i].Host, want)
		}
	}

	recs, truncated, err = ListRecords(ctx, s, "bad", "tito", 2)
	if err != nil {
		t.Fatalf("ListRecords with max=2: %v", err)
	}
	if !truncated {
		t.Error("ListRecords with max=2: truncated = false, want true")
	}
	if len(recs) != 2 {
		t.Fatalf("ListRecords with max=2: got %d records, want 2", len(recs))
	}

	// A malformed record body is skipped, not fatal.
	badKey := RecordKey("bad", "tito", "z.go.tito.io")
	if _, err := s.Put(ctx, badKey, []byte("not json"), ""); err != nil {
		t.Fatalf("seeding malformed record: %v", err)
	}
	recs, _, err = ListRecords(ctx, s, "bad", "tito", 10)
	if err != nil {
		t.Fatalf("ListRecords with a malformed body: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("ListRecords with a malformed body: got %d records, want 3 (malformed skipped)", len(recs))
	}

	// max=0 and a negative max must both degrade to "list nothing", never
	// panic on the slice bound — a console handler hands this an
	// unvalidated int.
	for _, max := range []int{0, -1} {
		recs, truncated, err := ListRecords(ctx, s, "bad", "tito", max)
		if err != nil {
			t.Fatalf("ListRecords with max=%d: %v", max, err)
		}
		if len(recs) != 0 {
			t.Errorf("ListRecords with max=%d: got %d records, want 0", max, len(recs))
		}
		if !truncated {
			t.Errorf("ListRecords with max=%d: truncated = false, want true (keys exist)", max)
		}
	}
}

func TestGetRecord(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := Record{Schema: 1, Host: "acme.go.tito.io", Slug: "acme", App: "tito", Account: "bad", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}

	got, err := GetRecord(ctx, s, "bad", "tito", "acme.go.tito.io")
	if err != nil {
		t.Fatalf("GetRecord: %v", err)
	}
	if got.Host != rec.Host || got.App != rec.App || got.Account != rec.Account {
		t.Errorf("GetRecord = %+v, want %+v", got, rec)
	}

	if _, err := GetRecord(ctx, s, "bad", "tito", "missing.go.tito.io"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GetRecord on absence: err = %v, want os.ErrNotExist", err)
	}

	// A body that disagrees with its own key path is refused, not guessed at.
	body, _ := json.Marshal(Record{Schema: 1, Host: "other.go.tito.io", App: "tito", Account: "bad"})
	if _, err := s.Put(ctx, RecordKey("bad", "tito", "liar.go.tito.io"), body, ""); err != nil {
		t.Fatalf("seeding disagreeing record: %v", err)
	}
	if _, err := GetRecord(ctx, s, "bad", "tito", "liar.go.tito.io"); err == nil {
		t.Error("GetRecord on a disagreeing body: want error, got nil")
	}
}

func TestDeleteRecordIdempotent(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := Record{Schema: 1, Host: "acme.go.tito.io", App: "tito", Account: "bad", Channel: "stable"}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	if err := DeleteRecord(ctx, s, "bad", "tito", "acme.go.tito.io"); err != nil {
		t.Fatalf("DeleteRecord: %v", err)
	}
	if _, err := GetRecord(ctx, s, "bad", "tito", "acme.go.tito.io"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GetRecord after delete: err = %v, want os.ErrNotExist", err)
	}
	// Deleting again is not an error (Store's idempotent-delete contract).
	if err := DeleteRecord(ctx, s, "bad", "tito", "acme.go.tito.io"); err != nil {
		t.Errorf("second DeleteRecord: %v, want nil (idempotent)", err)
	}
}

func TestDefaults(t *testing.T) {
	if got := DefaultSocket("h"); got != "/run/carlos/h.sock" {
		t.Errorf("DefaultSocket(%q) = %q, want /run/carlos/h.sock", "h", got)
	}
	if got := DefaultDBPath("/data", "h"); got != "/data/h.db" {
		t.Errorf("DefaultDBPath(%q, %q) = %q, want /data/h.db", "/data", "h", got)
	}
	// CARLOS_DATA_DIR comes from an env var an operator types; a trailing
	// slash is the ordinary way to type a directory and must not produce
	// "/data//h.db" — a second path for the same database, which is how a
	// route and litestream's box-wide config come to disagree about which
	// file they are replicating.
	if got := DefaultDBPath("/data/", "h"); got != "/data/h.db" {
		t.Errorf("DefaultDBPath(%q, %q) = %q, want /data/h.db", "/data/", "h", got)
	}
}

// TestPutManifestIfMatch pins the guarded write's two properties: etag ""
// is CREATE-ONLY (a manifest landing between a caller's read-nothing and
// its write surfaces as the conflict it is, never an overwrite), and a
// stale etag — the caller's read racing somebody else's update — is refused
// the same way. This is what makes the console enable door's domain check
// honest: PutManifest's upsert re-reads inside and the last writer wins,
// which is exactly the wrong property when the write was authorized by
// what the FIRST read said.
func TestPutManifestIfMatch(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	m := Manifest{Schema: 1, App: "tito", Domain: "go.tito.io"}

	if err := PutManifestIfMatch(ctx, s, "bad", "tito", m, ""); err != nil {
		t.Fatalf("create-only put: %v", err)
	}
	if err := PutManifestIfMatch(ctx, s, "bad", "tito", m, ""); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("second create-only put: err = %v, want ErrCASConflict", err)
	}

	got, etag, err := GetManifestETag(ctx, s, "bad", "tito")
	if err != nil || etag == "" {
		t.Fatalf("GetManifestETag: %+v %q %v, want a manifest with an etag", got, etag, err)
	}
	got.Channel = "beta"
	if err := PutManifestIfMatch(ctx, s, "bad", "tito", *got, etag); err != nil {
		t.Fatalf("guarded update: %v", err)
	}
	// The first read's etag is now stale; a write still guarded by it must
	// lose, not overwrite the update that beat it.
	got.Channel = "edge"
	if err := PutManifestIfMatch(ctx, s, "bad", "tito", *got, etag); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("stale-etag put: err = %v, want ErrCASConflict", err)
	}
	final, err := GetManifest(ctx, s, "bad", "tito")
	if err != nil || final.Channel != "beta" {
		t.Fatalf("manifest after stale write = %+v %v, want the guarded update's beta", final, err)
	}
}
