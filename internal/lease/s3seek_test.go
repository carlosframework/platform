package lease_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3fake"
)

// #1781: on S3 a seek starts the listing on the server (StartAfter), so
// the files from the seek cost one page however many sit below it.
func TestS3SeekListsFromTheSeek(t *testing.T) {
	root := t.TempDir()
	const prefix = "instances/h"
	const below, above = 2500, 101
	for i := 1; i <= below+above; i++ {
		name := filepath.Join(root, prefix, "0000", ltx.FormatFilename(ltx.TXID(i), ltx.TXID(i)))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var lists atomic.Int64
	fake := s3fake.New(release.NewDirStore(root))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			lists.Add(1)
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	client, err := lease.NewReplicaClientForTest("data", prefix, "test-region")
	if err != nil {
		t.Fatal(err)
	}
	for _, seek := range []ltx.TXID{below + 1, 0} {
		lists.Store(0)
		itr, err := client.LTXFiles(ctx, 0, seek, false)
		if err != nil {
			t.Fatal(err)
		}
		var got []ltx.TXID
		for itr.Next() {
			got = append(got, itr.Item().MinTXID)
		}
		if err := itr.Close(); err != nil {
			t.Fatal(err)
		}
		from := max(seek, 1)
		if want := below + above - int(from) + 1; len(got) != want || got[0] != from {
			t.Fatalf("seek %d: %d files from %v, want %d from %d", seek, len(got), first(got), want, from)
		}
		if seek > 0 && lists.Load() != 1 {
			t.Fatalf("seek %d: %d LIST requests, want 1", seek, lists.Load())
		}
	}
}

func first(ids []ltx.TXID) string {
	if len(ids) == 0 {
		return "none"
	}
	return fmt.Sprint(ids[0])
}
