// internal/domainclaim/domainclaim_test.go
package domainclaim

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestCreateIsCreateOnly(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	c := Claim{Schema: 1, Host: "www.example.com", Account: "bdj", App: "story", CreatedAt: time.Unix(1755000000, 0).UTC(), CreatedBy: "cli:paul@keymail.dev"}
	if err := Create(ctx, s, c); err != nil {
		t.Fatalf("first create: %v", err)
	}
	err := Create(ctx, s, Claim{Schema: 1, Host: "www.example.com", Account: "bab", App: "other", CreatedAt: time.Unix(1755000001, 0).UTC()})
	if !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("second create: got %v, want ErrCASConflict", err)
	}
}

func TestGetRoundTripsAndKeyShape(t *testing.T) {
	if got := Key("www.example.com"); got != "domains/www.example.com.json" {
		t.Fatalf("Key = %q", got)
	}
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	in := Claim{Schema: 1, Host: "example.com", Account: "bdj", App: "story", Route: "story.bdj.oncarlos.com", CreatedAt: time.Unix(1755000000, 0).UTC(), CreatedBy: "cli:paul@keymail.dev"}
	if err := Create(ctx, s, in); err != nil {
		t.Fatal(err)
	}
	out, etag, err := Get(ctx, s, "example.com")
	if err != nil || etag == "" {
		t.Fatalf("Get: %v etag=%q", err, etag)
	}
	if out != in {
		t.Fatalf("round trip: got %+v want %+v", out, in)
	}

	// Verify JSON schema: assert that the on-disk bytes have exactly the expected keys
	// to catch typos in struct tags (e.g. "account" → "accnt" or "created_by" → "createdby").
	rawBody, _, err := s.Get(ctx, Key("example.com"))
	if err != nil {
		t.Fatalf("raw Get: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(rawBody, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	gotKeys := make([]string, 0, len(m))
	for k := range m {
		gotKeys = append(gotKeys, k)
	}
	sort.Strings(gotKeys)
	wantKeys := []string{"account", "app", "created_at", "created_by", "host", "route", "schema"}
	if !equal(gotKeys, wantKeys) {
		t.Fatalf("JSON keys: got %v, want %v", gotKeys, wantKeys)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestListForAppFiltersOtherOwners(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	for _, c := range []Claim{
		{Schema: 1, Host: "a.example.com", Account: "bdj", App: "story", CreatedAt: time.Unix(1755000000, 0).UTC()},
		{Schema: 1, Host: "b.example.com", Account: "bdj", App: "blog", CreatedAt: time.Unix(1755000000, 0).UTC()},
		{Schema: 1, Host: "c.example.com", Account: "bab", App: "story", CreatedAt: time.Unix(1755000000, 0).UTC()},
	} {
		if err := Create(ctx, s, c); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ListForApp(ctx, s, "bdj", "story")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Host != "a.example.com" {
		t.Fatalf("ListForApp = %+v, want exactly a.example.com", got)
	}
}

func TestDeleteIsIdempotent(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := Delete(ctx, s, "never-existed.example.com"); err != nil {
		t.Fatalf("delete of absent claim: %v", err)
	}
}
