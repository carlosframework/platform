package lease_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
)

// A one-shot checkpoint (ReplicateWithLease: sync, then Close) writes its
// L0 sync and the lease, and nothing else. Litestream's compaction and
// snapshot monitors each run one pass at store.Open, and Close cancels a
// pass still in flight; S3 can apply that request after Close returns, so
// it landed while the moves pass mirrored the prefix ("final mirror round:
// 1 object(s) changed at the source during the copy") and after the lease
// was released. The fixture holds every level listing until the first L0
// upload has landed, so a monitor pass, if one runs, finds an L0 to
// compact or snapshot and uploads it.
func TestCheckpointReplicatorWritesOnlyL0AndTheLease(t *testing.T) {
	bucket := leasetest.NewVersionedBucket()
	bucket.AddBucket("data")
	inner, _ := leasetest.NewS3Server(bucket)
	var (
		mu     sync.Mutex
		puts   []string
		l0Once sync.Once
	)
	l0 := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/data/")
		if p := r.URL.Query().Get("prefix"); r.Method == http.MethodGet && strings.Contains(p, "/000") && !strings.Contains(p, "/0000/") {
			select {
			case <-l0:
			case <-time.After(2 * time.Second):
			}
		}
		inner.ServeHTTP(w, r)
		if r.Method == http.MethodPut {
			mu.Lock()
			puts = append(puts, key)
			mu.Unlock()
			if strings.Contains(key, "/0000/") {
				l0Once.Do(func() { close(l0) })
			}
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)

	dbPath := filepath.Join(t.TempDir(), "h.example.com.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 20 {
		if _, err := db.Exec(`INSERT INTO t (body) VALUES (?)`, fmt.Sprintf("row-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	rep, err := lease.ReplicateWithLease(ctx, dbPath, "data", "instances/h.example.com", "test-region")
	if err != nil {
		t.Fatal(err)
	}
	// The store as built: no monitor at all. The uploads below are the
	// behaviour; this is the deterministic half, since a monitor's Open
	// pass can find the database not yet ready and retry only a second
	// later, after Close.
	if compaction, l0 := lease.StoreMonitorsForTest(rep); compaction || l0 != 0 {
		t.Errorf("a one-shot store starts monitors: compaction %v, L0 retention check every %s", compaction, l0)
	}
	if err := rep.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	// Leave the monitors' Open passes, which wait for the L0, time to run.
	time.Sleep(300 * time.Millisecond)
	if err := rep.Close(ctx); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	sawL0 := false
	for _, k := range puts {
		switch rel := strings.TrimPrefix(k, "instances/h.example.com/"); {
		case rel == "lock.json":
		case strings.HasPrefix(rel, "0000/"):
			sawL0 = true
		default:
			t.Errorf("the checkpoint wrote %s; a one-shot replicator writes only L0 files and the lease", k)
		}
	}
	if !sawL0 {
		t.Fatalf("no L0 upload among %v", puts)
	}
}
