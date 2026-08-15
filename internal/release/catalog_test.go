package release

// The instance-type catalog (2026-08-13 private-instances spec, Task 6): a
// root-signed deployment-level price list. Tested here, in the order they'd
// hurt if lost: missing is the default (nil, nil); a set catalog round-trips;
// a scoped key's wrapper is refused even with a valid root grant; a tampered
// payload is refused; a lost CAS race surfaces ErrCASConflict; SetAt bumps
// strictly on a same-second rewrite; row validation refuses an empty field,
// a non-positive HourlyUSD/RootGB, and a duplicate (provider, region,
// instance_type) triple.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func testCatalogRow() CatalogRow {
	return CatalogRow{
		Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large",
		Arch: "arm64", HourlyUSD: 0.0816, AMI: "ami-0123456789abcdef0", RootGB: 40,
	}
}

func TestCatalogDefaultIsMissing(t *testing.T) {
	s := NewDirStore(t.TempDir())
	_, pub := testKeys(t)
	c, err := ReadCatalog(context.Background(), s, pub)
	if err != nil || c != nil {
		t.Fatalf("ReadCatalog on empty store = %v, %v; want nil, nil (the default: no catalog configured)", c, err)
	}
}

func TestCatalogRoundTrips(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	in := &Catalog{Schema: 1, Rows: []CatalogRow{testCatalogRow()}}
	if err := SetCatalog(ctx, s, priv, in, "paul@keymail.dev"); err != nil {
		t.Fatalf("SetCatalog: %v", err)
	}
	out, err := ReadCatalog(ctx, s, pub)
	if err != nil {
		t.Fatalf("ReadCatalog: %v", err)
	}
	if out == nil || len(out.Rows) != 1 || out.Rows[0] != testCatalogRow() || out.Actor != "paul@keymail.dev" || out.SetAt.IsZero() {
		t.Fatalf("catalog = %+v, want the one row, actor recorded, set_at stamped", out)
	}

	// Replace over the existing object — the CAS path.
	second := testCatalogRow()
	second.Region = "us-east-1"
	if err := SetCatalog(ctx, s, priv, &Catalog{Schema: 1, Rows: []CatalogRow{second}}, "paul@keymail.dev"); err != nil {
		t.Fatalf("SetCatalog replace: %v", err)
	}
	if out, err = ReadCatalog(ctx, s, pub); err != nil || out == nil || len(out.Rows) != 1 || out.Rows[0].Region != "us-east-1" {
		t.Fatalf("catalog after replace = %+v, %v", out, err)
	}
}

func TestCatalogKeyIsDeploymentLevel(t *testing.T) {
	if CatalogKey != "economics/catalog.json" {
		t.Fatalf("CatalogKey = %q", CatalogKey)
	}
}

// A scoped key must not be able to set prices: a wrapper carrying ANY grant
// is refused before signature checking, and a wrapper signed by a key other
// than the root fails signature checking. Together: root only.
func TestCatalogRefusesScopedAndForeignKeys(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)

	// A validly-shaped catalog payload signed by a DIFFERENT key.
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(Catalog{Schema: 1, Rows: []CatalogRow{testCatalogRow()}, SetAt: timeNowTestHelper()})
	b64 := base64.StdEncoding.EncodeToString(payload)
	wrapper, _ := json.Marshal(signedWrapper{
		Payload: b64,
		Sig:     base64.StdEncoding.EncodeToString(ed25519.Sign(otherPriv, []byte(b64))),
	})
	if _, err := s.Put(ctx, CatalogKey, wrapper, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCatalog(ctx, s, pub); err == nil {
		t.Fatal("a catalog signed by a non-root key verified")
	}

	// A wrapper WITH a grant is refused outright — even a grant the root
	// really signed. Mint a real scoped key and have it sign the catalog.
	seed, grantB64, err := MintKeyGrant(priv, "builder", []string{RungEdge}, maxGrantTTL)
	if err != nil {
		t.Fatal(err)
	}
	scopedKey, err := ParseSigningKey(seed, "test")
	if err != nil {
		t.Fatal(err)
	}
	sg, err := parseGrantBlob(grantB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	_, etag, err := s.Get(ctx, CatalogKey)
	if err != nil {
		t.Fatal(err)
	}
	wrapper, _ = json.Marshal(signedWrapper{
		Payload: b64,
		Sig:     base64.StdEncoding.EncodeToString(ed25519.Sign(scopedKey, []byte(b64))),
		Grant:   sg,
	})
	if _, err := s.Put(ctx, CatalogKey, wrapper, etag); err != nil {
		t.Fatal(err)
	}
	_, err = ReadCatalog(ctx, s, pub)
	if err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("a grant-bearing catalog wrapper verified (err=%v), want a root-only refusal", err)
	}
}

// The signature binds the exact base64 payload STRING, not the decoded JSON
// meaning — a payload that is decoded, edited, and re-encoded (even leaving
// the original Sig in place) must fail verification. Pinned directly
// against the field an attacker would actually want to flip: the price.
func TestCatalogRefusesTamperedPayload(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	if err := SetCatalog(ctx, s, priv, &Catalog{Schema: 1, Rows: []CatalogRow{testCatalogRow()}}, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	raw, etag, err := s.Get(ctx, CatalogKey)
	if err != nil {
		t.Fatal(err)
	}
	var sw signedWrapper
	if err := json.Unmarshal(raw, &sw); err != nil {
		t.Fatal(err)
	}
	payload, err := base64.StdEncoding.DecodeString(sw.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var c Catalog
	if err := json.Unmarshal(payload, &c); err != nil {
		t.Fatal(err)
	}
	c.Rows[0].HourlyUSD = 0.0001 // the field an attacker would want to flip
	tampered, err := json.Marshal(&c)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the ORIGINAL Sig — it covers the ORIGINAL payload string.
	sw.Payload = base64.StdEncoding.EncodeToString(tampered)
	wrapper, err := json.Marshal(sw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, CatalogKey, wrapper, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCatalog(ctx, s, pub); err == nil {
		t.Fatal("a tampered payload (re-encoded, original sig) verified")
	}
}

// racingCatalogPutStore lands a different writer's value at CatalogKey just
// before forwarding the caller's Put, which then loses CAS against the
// etag the caller read — two operators editing the price list at once.
type racingCatalogPutStore struct {
	Store
	done bool
}

func (r *racingCatalogPutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == CatalogKey && !r.done {
		r.done = true
		other := []byte(`{"payload":"e30=","sig":"AA=="}`) // opaque; only needs to occupy the key
		if _, err := r.Store.Put(ctx, key, other, ifMatch); err != nil {
			return "", err
		}
	}
	return r.Store.Put(ctx, key, body, ifMatch)
}

func TestSetCatalogSurfacesCASConflict(t *testing.T) {
	inner := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, _ := testKeys(t)
	if err := SetCatalog(ctx, inner, priv, &Catalog{Schema: 1, Rows: []CatalogRow{testCatalogRow()}}, "paul@keymail.dev"); err != nil {
		t.Fatalf("seed SetCatalog: %v", err)
	}
	racing := &racingCatalogPutStore{Store: inner}
	err := SetCatalog(ctx, racing, priv, &Catalog{Schema: 1, Rows: []CatalogRow{testCatalogRow()}}, "paul@keymail.dev")
	if !errors.Is(err, ErrCASConflict) {
		t.Fatalf("SetCatalog on a lost CAS race = %v, want ErrCASConflict", err)
	}
	if !racing.done {
		t.Fatal("the racing writer never ran — this test proved nothing")
	}
}

// A single before/after pair is vacuous if the two calls happen to straddle
// a second boundary (it would pass with or without the bump) — see
// TestSetProductionMonotonicSetAtOnRapidFlip's identical reasoning. Looping
// several rapid rewrites and requiring EVERY consecutive pair to be
// strictly increasing removes that escape.
func TestSetCatalogMonotonicSetAtOnRapidRewrite(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)

	var prev time.Time
	for i := 0; i < 3; i++ {
		row := testCatalogRow()
		row.RootGB = 40 + i
		if err := SetCatalog(ctx, s, priv, &Catalog{Schema: 1, Rows: []CatalogRow{row}}, "paul@keymail.dev"); err != nil {
			t.Fatalf("SetCatalog rewrite %d: %v", i, err)
		}
		c, err := ReadCatalog(ctx, s, pub)
		if err != nil || c == nil {
			t.Fatalf("ReadCatalog after rewrite %d: %v, %v", i, c, err)
		}
		if i > 0 && !c.SetAt.After(prev) {
			t.Fatalf("rewrite %d's set_at %v not strictly after rewrite %d's %v (same-second collision not bumped)",
				i, c.SetAt, i-1, prev)
		}
		prev = c.SetAt
	}
}

func TestSetCatalogRefusesInvalidRows(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, _ := testKeys(t)

	cases := []struct {
		name string
		rows []CatalogRow
	}{
		{"empty field", []CatalogRow{{Provider: "aws", Region: "", InstanceType: "m7g.large", Arch: "arm64", HourlyUSD: 0.08, AMI: "ami-1", RootGB: 40}}},
		{"zero hourly", []CatalogRow{{Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large", Arch: "arm64", HourlyUSD: 0, AMI: "ami-1", RootGB: 40}}},
		{"negative hourly", []CatalogRow{{Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large", Arch: "arm64", HourlyUSD: -1, AMI: "ami-1", RootGB: 40}}},
		{"zero root_gb", []CatalogRow{{Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large", Arch: "arm64", HourlyUSD: 0.08, AMI: "ami-1", RootGB: 0}}},
		{"duplicate triple", []CatalogRow{
			{Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large", Arch: "arm64", HourlyUSD: 0.08, AMI: "ami-1", RootGB: 40},
			{Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large", Arch: "arm64", HourlyUSD: 0.09, AMI: "ami-2", RootGB: 80},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := SetCatalog(ctx, s, priv, &Catalog{Schema: 1, Rows: tc.rows}, "paul@keymail.dev"); err == nil {
				t.Fatalf("SetCatalog with %s succeeded, want a refusal", tc.name)
			}
			if _, _, err := s.Get(ctx, CatalogKey); err == nil {
				t.Fatal("a refused SetCatalog wrote the catalog object anyway")
			}
		})
	}
}

// alwaysFailGetStore fails every Get unconditionally — used to prove
// SetCatalog validates rows BEFORE it ever touches the store (review
// finding, Task 6 follow-up): if validation ran after the Get, an invalid
// row on a broken store would come back as this store's generic read
// error, masking the actual problem (the row) behind an unrelated one (the
// store).
type alwaysFailGetStore struct {
	Store
	err error
}

func (a *alwaysFailGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	return nil, "", a.err
}

func TestSetCatalogValidatesRowsBeforeTouchingStore(t *testing.T) {
	ctx := context.Background()
	priv, _ := testKeys(t)
	s := &alwaysFailGetStore{err: errors.New("bucket on fire")}
	err := SetCatalog(ctx, s, priv, &Catalog{Schema: 1, Rows: []CatalogRow{
		{Provider: "aws", Region: "eu-west-1", InstanceType: "m7g.large", Arch: "arm64", HourlyUSD: 0, AMI: "ami-1", RootGB: 40},
	}}, "paul@keymail.dev")
	if err == nil {
		t.Fatal("SetCatalog with an invalid row on a broken store succeeded, want a refusal")
	}
	if strings.Contains(err.Error(), "bucket on fire") {
		t.Fatalf("SetCatalog error = %v, want the ROW validation error, not the store's — the store must never be touched before rows are validated", err)
	}
	if !strings.Contains(err.Error(), "hourly_usd") {
		t.Fatalf("SetCatalog error = %v, want it to name the actual row problem (hourly_usd)", err)
	}
}

// An empty rows list is a legitimate catalog (nothing for sale yet, not an
// error) — the zero value round-trips like anything else.
func TestSetCatalogAllowsEmptyRows(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	if err := SetCatalog(ctx, s, priv, &Catalog{Schema: 1}, "paul@keymail.dev"); err != nil {
		t.Fatalf("SetCatalog with no rows: %v", err)
	}
	c, err := ReadCatalog(ctx, s, pub)
	if err != nil || c == nil || len(c.Rows) != 0 {
		t.Fatalf("catalog = %+v, %v, want zero rows, no error", c, err)
	}
}
