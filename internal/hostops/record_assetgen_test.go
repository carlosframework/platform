package hostops

import (
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// TestPrepareInstanceMintsAssetGen: the claim path's create writes the body
// PrepareInstance returns, so a record prepared without an asset generation
// gets one there, and one that carries a generation keeps it.
func TestPrepareInstanceMintsAssetGen(t *testing.T) {
	now := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	base := provision.Record{Schema: 1, Account: "abc", App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "stable", Region: "ie"}
	decode := func(r Record) provision.Record {
		t.Helper()
		var rec provision.Record
		if err := json.Unmarshal(r.Body, &rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	r, err := PrepareInstance(base, now, "ie")
	if err != nil {
		t.Fatal(err)
	}
	if got := decode(r).AssetGen; !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(got) {
		t.Fatalf("prepared AssetGen = %q, want 16 lowercase hex", got)
	}
	kept := base
	kept.AssetGen = "0123456789abcdef"
	r, err = PrepareInstance(kept, now, "ie")
	if err != nil {
		t.Fatal(err)
	}
	if got := decode(r).AssetGen; got != "0123456789abcdef" {
		t.Fatalf("prepared AssetGen = %q, want the record's own", got)
	}
}
