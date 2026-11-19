package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/replicagen"
)

const (
	rsBucket = "data"
	rsLoc    = "hib/shop.example.com"
)

// rsFixture is the data bucket behind leasetest's S3, reached as
// production reaches it, counting head.json reads.
type rsFixture struct {
	m     *leasetest.VersionedBucket
	mu    sync.Mutex
	heads int
}

func newRSFixture(t *testing.T) *rsFixture {
	t.Helper()
	fx := &rsFixture{m: leasetest.NewVersionedBucket()}
	fx.m.AddBucket(rsBucket)
	handler, _ := leasetest.NewS3Server(fx.m)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/head.json") {
			fx.mu.Lock()
			fx.heads++
			fx.mu.Unlock()
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	return fx
}

// replica writes a real replica of batches*10 rows into gen and returns
// the newest position a plan of it reaches.
func (fx *rsFixture) replica(t *testing.T, gen string, batches int) uint64 {
	t.Helper()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, batches)
	if _, err := fx.m.PutFileReplica(rsBucket, replicagen.Prefix(rsLoc, gen), dir); err != nil {
		t.Fatal(err)
	}
	p, err := dbdoor.PlanFrom(context.Background(), lsfile.NewReplicaClient(dir), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return p.TXID
}

func (fx *rsFixture) head(t *testing.T, gen string) {
	t.Helper()
	body, err := json.Marshal(lease.Head{V: 1, Generation: gen, StartTXID: 1, Predecessor: replicagen.Root,
		CreatedBy: lease.HeadCreator{LockGeneration: 42, At: time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)},
		History:   []lease.HeadHistory{}})
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Put(rsBucket, rsLoc+"/head.json", body)
}

func (fx *rsFixture) headReads() int {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.heads
}

// The restore drill reads through the resolver (spec §6.1): on a host with
// head.json it plans and restores the current generation, never the root
// its predecessor left. The production opener and restore run against
// leasetest's S3.
func TestDrillResolvesHead(t *testing.T) {
	fx := newRSFixture(t)
	gen := replicagen.Name(42)
	root := fx.replica(t, replicagen.Root, 1)
	want := fx.replica(t, gen, 3)
	if root >= want {
		t.Fatalf("fixture: root ends at %d, the generation at %d", root, want)
	}
	fx.head(t, gen)
	swap(t, &verifyAt, lease.VerifyReaderAt)
	d := Drill{Cfg: &activator.Config{Bucket: rsBucket, Region: "us-east-1"}}
	res := d.restore(context.Background(), rsLoc, t.TempDir())
	if res.kind != restoreClean || res.plan.TXID != want {
		t.Fatalf("drill restore %v at %d (%v), want clean at the generation's %d", res.kind, res.plan.TXID, res.err, want)
	}
	if n := fx.headReads(); n != 1 {
		t.Fatalf("%d head.json reads for one restore, want 1", n)
	}
}

// G4 across a re-plan: the first restore attempt finds its planned
// position compacted away, and head.json switches to g-2 before the
// re-plan. The re-plan still reads g-1, the generation the drill resolved,
// and head.json is read once.
func TestDrillRetryKeepsTheGeneration(t *testing.T) {
	fx := newRSFixture(t)
	g1, g2 := replicagen.Name(1), replicagen.Name(2)
	want := fx.replica(t, g1, 2)
	if other := fx.replica(t, g2, 3); other == want {
		t.Fatalf("fixture: both generations end at %d", want)
	}
	fx.head(t, g1)
	calls := 0
	swap(t, &verifyAt, func(ctx context.Context, rd lease.ReplicaReader, prefix, dir string, txid uint64) (uint32, error) {
		calls++
		if calls == 1 {
			fx.head(t, g2) // the take moved head on
			return 0, os.ErrNotExist
		}
		return lease.VerifyReaderAt(ctx, rd, prefix, dir, txid)
	})
	d := Drill{Cfg: &activator.Config{Bucket: rsBucket, Region: "us-east-1"}}
	res := d.restore(context.Background(), rsLoc, t.TempDir())
	if res.kind != restoreClean || res.plan.TXID != want || calls != 2 {
		t.Fatalf("drill restore %v at %d after %d attempts (%v), want clean at g-1's %d after 2", res.kind, res.plan.TXID, calls, res.err, want)
	}
	if n := fx.headReads(); n != 1 {
		t.Fatalf("%d head.json reads, want 1 for the whole restore", n)
	}
}
