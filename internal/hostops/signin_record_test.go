package hostops

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The sign-in write rule (spec §4.1) holds for hostops' record writer too:
// it reaches the store only through provision.WriteRecord.
func TestSigninRuleThroughHostops(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := provision.Record{
		Schema: 1, Host: "shop.bab.apps.example.com", Slug: "shop", App: "shop", Account: "bab",
		Region: "ie", Channel: "stable", CreatedAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
		Kind: "static", Gate: "$2a$04$abcdefghijklmnopqrstuuJ0bS8eJ5rW8c3yqk0pD0sYkqjv7n9yK",
		SignIn: &provision.SignInGate{Console: "https://console.example.com", Gen: 1, GID: "0123456789abcdef0123456789abcdef"},
	}
	key := provision.RecordKey(rec.Account, rec.App, rec.Host)
	seed, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, key, seed, ""); err != nil {
		t.Fatal(err)
	}
	_, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]func(*provision.Record){
		"addr":           func(r *provision.Record) { r.Kind = ""; r.Addr = "127.0.0.1:8080" },
		"fleet region":   func(r *provision.Record) { r.Region = "fleet/f1" },
		"dropped signin": func(r *provision.Record) { r.SignIn = nil },
	}
	for name, mut := range refused {
		next := rec
		mut(&next)
		body, _ := json.Marshal(next)
		if _, err := putSequencedRecord(ctx, s, key, body, etag); !errors.Is(err, provision.ErrSigninProtected) {
			t.Errorf("%s: err = %v, want ErrSigninProtected", name, err)
		}
	}
	tomb, err := provision.TombstoneBody(seed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := putSequencedRecord(ctx, s, key, tomb, etag); !errors.Is(err, provision.ErrSigninProtected) {
		t.Errorf("tombstone: err = %v, want ErrSigninProtected", err)
	}
	next := rec
	next.AssetGen = "0123456789abcdef"
	body, _ := json.Marshal(next)
	if _, err := putSequencedRecord(ctx, s, key, body, etag); err != nil {
		t.Fatalf("shape-keeping write: %v", err)
	}
	raw, _, _ := s.Get(ctx, key)
	got, err := provision.DecodeRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.SignInColumn() != rec.SignInColumn() || got.AssetGen != next.AssetGen {
		t.Errorf("after the write: %s", raw)
	}
}
