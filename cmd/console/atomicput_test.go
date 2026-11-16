package main

import (
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The store openStore hands the console for an S3 deployment reports an
// atomic conditional write, so the config door accepts if_version there
// (config receipts spec §4.5); the local directory store does not. This is
// the production shape: TimeS3Store swaps the client in place rather than
// wrapping the store, and this test fails if either step starts hiding the
// capability.
func TestOpenStoreAtomicConditionalPut(t *testing.T) {
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "b")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Setenv("AWS_ACCESS_KEY_ID", "x")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "y")
	t.Setenv("AWS_REGION", "us-east-1")
	if s := openStore(nil); !release.HasAtomicConditionalPut(s) {
		t.Fatalf("openStore over a bucket = %T, want a store with an atomic conditional write", s)
	}

	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	if s := openStore(nil); release.HasAtomicConditionalPut(s) {
		t.Fatalf("openStore over a directory = %T, want no atomic conditional write", s)
	}
}
