package release

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestPutIfNoneMatchConflict(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, "a/b.json", []byte("one"), ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	// A second create-only Put of an existing key must lose.
	if _, err := s.Put(ctx, "a/b.json", []byte("two"), ""); !errors.Is(err, ErrCASConflict) {
		t.Fatalf("create over existing: err = %v, want ErrCASConflict", err)
	}
	// The loser changed nothing.
	body, _, err := s.Get(ctx, "a/b.json")
	if err != nil || string(body) != "one" {
		t.Fatalf("Get = %q, %v; want %q", body, err, "one")
	}
}

func TestPutIfMatchStaleEtagFails(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	etag1, err := s.Put(ctx, "k", []byte("one"), "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	etag2, err := s.Put(ctx, "k", []byte("two"), etag1)
	if err != nil {
		t.Fatalf("CAS replace: %v", err)
	}
	if etag2 == etag1 {
		t.Fatalf("etag didn't change on replace")
	}
	// Replaying the old etag must lose.
	if _, err := s.Put(ctx, "k", []byte("three"), etag1); !errors.Is(err, ErrCASConflict) {
		t.Fatalf("stale etag: err = %v, want ErrCASConflict", err)
	}
	// And a CAS write against a key that doesn't exist must lose too.
	if _, err := s.Put(ctx, "missing", []byte("x"), etag1); !errors.Is(err, ErrCASConflict) {
		t.Fatalf("CAS on missing key: err = %v, want ErrCASConflict", err)
	}
	body, _, _ := s.Get(ctx, "k")
	if string(body) != "two" {
		t.Fatalf("Get = %q, want %q", body, "two")
	}
}

func TestGetNotFoundWrapsErrNotExist(t *testing.T) {
	s := NewDirStore(t.TempDir())
	if _, _, err := s.Get(context.Background(), "no/such/key"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist-wrapped", err)
	}
}

func TestListPrefix(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	for _, k := range []string{"apps/x/releases/v1/manifest.json", "apps/x/releases/v1/bin", "apps/x/channels/stable.json", "apps/y/one"} {
		if _, err := s.Put(ctx, k, []byte(k), ""); err != nil {
			t.Fatalf("put %s: %v", k, err)
		}
	}
	keys, err := s.List(ctx, "apps/x/releases/v1/")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := []string{"apps/x/releases/v1/bin", "apps/x/releases/v1/manifest.json"}
	if len(keys) != len(want) || keys[0] != want[0] || keys[1] != want[1] {
		t.Fatalf("List = %v, want %v", keys, want)
	}
	// An empty store (or unmatched prefix) lists empty, like an empty bucket.
	keys, err = s.List(ctx, "nothing/")
	if err != nil || len(keys) != 0 {
		t.Fatalf("List(nothing/) = %v, %v; want empty", keys, err)
	}
}

func TestDirStoreRejectsTraversal(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	for _, k := range []string{"../evil", "a/../../evil", "/abs", "a//b", ""} {
		if _, err := s.Put(ctx, k, []byte("x"), ""); err == nil {
			t.Fatalf("Put(%q) accepted a traversal key", k)
		}
	}
}

func TestDirStoreDelete(t *testing.T) {
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := s.Put(ctx, "metrics/boxes/b/raw/2026-08-01-10.json", []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "metrics/boxes/b/raw/2026-08-01-10.json"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := s.Get(ctx, "metrics/boxes/b/raw/2026-08-01-10.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get after Delete = %v, want ErrNotExist", err)
	}
	// Idempotent: deleting a key that isn't there is fine.
	if err := s.Delete(ctx, "metrics/boxes/b/raw/2026-08-01-10.json"); err != nil {
		t.Fatalf("second Delete: %v", err)
	}
}

// TestS3StoreLive exercises the production store against a real bucket —
// only when CARLOS_TEST_S3_BUCKET is set; the type otherwise just compiles.
func TestS3StoreLive(t *testing.T) {
	bucket := os.Getenv("CARLOS_TEST_S3_BUCKET")
	if bucket == "" {
		t.Skip("CARLOS_TEST_S3_BUCKET not set — skipping live S3Store test")
	}
	ctx := context.Background()
	s, err := NewS3Store(ctx, bucket)
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	key := fmt.Sprintf("carlos-release-test/%d/ptr.json", time.Now().UnixNano())

	if _, _, err := s.Get(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get missing: err = %v, want os.ErrNotExist-wrapped", err)
	}
	etag, err := s.Put(ctx, key, []byte("one"), "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.Put(ctx, key, []byte("two"), ""); !errors.Is(err, ErrCASConflict) {
		t.Fatalf("create over existing: err = %v, want ErrCASConflict", err)
	}
	body, gotEtag, err := s.Get(ctx, key)
	if err != nil || string(body) != "one" || gotEtag != etag {
		t.Fatalf("Get = %q, %q, %v; want %q, %q", body, gotEtag, err, "one", etag)
	}
	etag2, err := s.Put(ctx, key, []byte("two"), etag)
	if err != nil {
		t.Fatalf("CAS replace: %v", err)
	}
	if _, err := s.Put(ctx, key, []byte("three"), etag); !errors.Is(err, ErrCASConflict) {
		t.Fatalf("stale etag: err = %v, want ErrCASConflict", err)
	}
	_ = etag2
	keys, err := s.List(ctx, key)
	if err != nil || len(keys) != 1 || keys[0] != key {
		t.Fatalf("List = %v, %v; want [%s]", keys, err, key)
	}
}
