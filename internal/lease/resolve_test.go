package lease_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/replicagen"
)

const (
	rvBucket = "data"
	rvLoc    = "instances/shop.example.com"
	rvRegion = "us-east-1"
)

// rvFixture is a data bucket behind leasetest's S3, reached the way
// production reaches it (CARLOS_S3_ENDPOINT), with every request logged.
type rvFixture struct {
	m    *leasetest.VersionedBucket
	mu   sync.Mutex
	reqs []string // "METHOD key"
	// wrote, when set, is the time inside every file (litestream's metadata).
	wrote time.Time
}

func newRVFixture(t *testing.T) *rvFixture {
	t.Helper()
	fx := &rvFixture{m: leasetest.NewVersionedBucket()}
	fx.m.AddBucket(rvBucket)
	handler, _ := leasetest.NewS3Server(fx.m)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/"+rvBucket), "/")
		if key == "" {
			key = "?prefix=" + r.URL.Query().Get("prefix")
		}
		fx.mu.Lock()
		fx.reqs = append(fx.reqs, r.Method+" "+key)
		wrote := fx.wrote
		fx.mu.Unlock()
		if r.Method == http.MethodHead && !wrote.IsZero() {
			w.Header().Set("x-amz-meta-litestream-timestamp", wrote.UTC().Format(time.RFC3339Nano))
			return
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

func (fx *rvFixture) requests() []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return append([]string(nil), fx.reqs...)
}

// replica writes a real litestream replica of batches*10 rows into gen.
func (fx *rvFixture) replica(t *testing.T, loc, gen string, batches int) {
	t.Helper()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, batches)
	if _, err := fx.m.PutFileReplica(rvBucket, replicagen.Prefix(loc, gen), dir); err != nil {
		t.Fatal(err)
	}
}

// file writes one LTX key (a stand-in body: listing only) into gen.
func (fx *rvFixture) file(loc, gen string, level int, min, max uint64) {
	key := fmt.Sprintf("%s%04x/%s", replicagen.Prefix(loc, gen), level, ltx.FormatFilename(ltx.TXID(min), ltx.TXID(max)))
	fx.m.Put(rvBucket, key, []byte("ltx "+key))
}

func (fx *rvFixture) head(t *testing.T, loc string, h lease.Head) {
	t.Helper()
	if h.History == nil {
		h.History = []lease.HeadHistory{}
	}
	body, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Put(rvBucket, loc+"/head.json", body)
}

// listed is every LTX file c lists, as "L<level>[min..max]".
func listed(t *testing.T, c litestream.ReplicaClient) []string {
	t.Helper()
	var out []string
	for level := 0; level <= litestream.SnapshotLevel; level++ {
		itr, err := c.LTXFiles(context.Background(), level, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		for itr.Next() {
			f := itr.Item()
			out = append(out, fmt.Sprintf("L%d[%d..%d]", f.Level, f.MinTXID, f.MaxTXID))
		}
		if err := itr.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func newestTXID(t *testing.T, c litestream.ReplicaClient) uint64 {
	t.Helper()
	p, err := dbdoor.PlanFrom(context.Background(), c, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return p.TXID
}

func TestResolveReplicaNoHeadIsRoot(t *testing.T) {
	fx := newRVFixture(t)
	fx.replica(t, rvLoc, replicagen.Root, 2)
	fx.file(rvLoc, replicagen.Name(9), 0, 99, 99) // a stray generation no head names

	r, err := lease.ResolveReplica(context.Background(), rvBucket, rvLoc, rvRegion)
	if err != nil {
		t.Fatal(err)
	}
	if r.Generation != replicagen.Root || r.HeadFound {
		t.Fatalf("resolved %q found=%v, want the root and no head", r.Generation, r.HeadFound)
	}
	got := listed(t, r.Client)
	if len(got) == 0 {
		t.Fatal("the root client lists nothing")
	}
	for _, f := range got {
		if strings.Contains(f, "[99..99]") {
			t.Fatalf("the root client listed a generation's file: %v", got)
		}
	}
}

func TestResolveReplicaFollowsHead(t *testing.T) {
	fx := newRVFixture(t)
	gen := replicagen.Name(42)
	fx.replica(t, rvLoc, replicagen.Root, 1)
	fx.replica(t, rvLoc, gen, 3)
	at := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: gen, StartTXID: 1, Predecessor: replicagen.Root,
		CreatedBy: lease.HeadCreator{LockGeneration: 42, Box: "box-a", At: at}})

	ctx := context.Background()
	r, err := lease.ResolveReplica(ctx, rvBucket, rvLoc, rvRegion)
	if err != nil {
		t.Fatal(err)
	}
	if r.Generation != gen || !r.HeadFound || r.Head.Generation != gen || !r.Head.CreatedBy.At.Equal(at) {
		t.Fatalf("resolved %q found=%v head=%+v, want %s from head.json", r.Generation, r.HeadFound, r.Head, gen)
	}
	root, err := lease.BindReplica(ctx, rvBucket, rvLoc, rvRegion, replicagen.Root)
	if err != nil {
		t.Fatal(err)
	}
	// The generation's replica has three batches, the root's one: the
	// resolved client plans the generation's newest position.
	if got, rootGot := newestTXID(t, r.Client), newestTXID(t, root.Client); got <= rootGot {
		t.Fatalf("resolved client ends at %d, the root at %d; want the generation's later position", got, rootGot)
	}

	// Exactly one head read per resolution, and only head.json and the
	// generation's own prefix are ever asked for.
	heads := 0
	for _, req := range fx.requests() {
		if req == "GET "+rvLoc+"/head.json" {
			heads++
		}
	}
	if heads != 1 {
		t.Fatalf("%d head.json reads for one resolution and one bind; requests %v", heads, fx.requests())
	}

	// A head that does not decode is an error, never the root.
	fx.m.Put(rvBucket, rvLoc+"/head.json", []byte(`{"v":1,"generation":"g-42"}`))
	if _, err := lease.ResolveReplica(ctx, rvBucket, rvLoc, rvRegion); err == nil {
		t.Fatal("an invalid head.json resolved")
	}
}

func TestBindReplicaReadsNoHeadAndRefusesBadNames(t *testing.T) {
	fx := newRVFixture(t)
	gen := replicagen.Name(7)
	fx.file(rvLoc, gen, 0, 5, 5)
	ctx := context.Background()
	r, err := lease.BindReplica(ctx, rvBucket, rvLoc, rvRegion, gen)
	if err != nil {
		t.Fatal(err)
	}
	if r.Generation != gen || r.HeadFound {
		t.Fatalf("bound %q found=%v", r.Generation, r.HeadFound)
	}
	if got := listed(t, r.Client); len(got) != 1 || got[0] != "L0[5..5]" {
		t.Fatalf("bound client lists %v", got)
	}
	for _, req := range fx.requests() {
		if strings.HasSuffix(req, "head.json") {
			t.Fatalf("a bind read head.json: %v", fx.requests())
		}
	}
	for _, bad := range []string{"", "g-7", "../x", "g-00000000000000000007/", "@root/"} {
		if _, err := lease.BindReplica(ctx, rvBucket, rvLoc, rvRegion, bad); err == nil {
			t.Errorf("BindReplica(%q) bound", bad)
		}
	}
}

func TestResolveReplicaIsReadOnly(t *testing.T) {
	fx := newRVFixture(t)
	gen := replicagen.Name(3)
	fx.file(rvLoc, gen, 0, 1, 1)
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: gen})
	ctx := context.Background()
	for name, resolve := range map[string]func() (lease.Resolved, error){
		"generation": func() (lease.Resolved, error) { return lease.ResolveReplica(ctx, rvBucket, rvLoc, rvRegion) },
		"root": func() (lease.Resolved, error) {
			return lease.BindReplica(ctx, rvBucket, rvLoc, rvRegion, replicagen.Root)
		},
	} {
		r, err := resolve()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Client.WriteLTXFile(ctx, 0, 2, 2, bytes.NewReader([]byte("x"))); !errors.Is(err, lease.ErrReadOnlyReplica) {
			t.Errorf("%s: WriteLTXFile = %v, want ErrReadOnlyReplica", name, err)
		}
		if err := r.Client.DeleteLTXFiles(ctx, []*ltx.FileInfo{{Level: 0, MinTXID: 1, MaxTXID: 1}}); !errors.Is(err, lease.ErrReadOnlyReplica) {
			t.Errorf("%s: DeleteLTXFiles = %v, want ErrReadOnlyReplica", name, err)
		}
		if err := r.Client.DeleteAll(ctx); !errors.Is(err, lease.ErrReadOnlyReplica) {
			t.Errorf("%s: DeleteAll = %v, want ErrReadOnlyReplica", name, err)
		}
	}
	for _, req := range fx.requests() {
		if !strings.HasPrefix(req, "GET ") {
			t.Fatalf("a read-only client sent %q", req)
		}
	}
}

// Spec §6.2: a time inside an earlier generation's tenure binds that
// generation alone (its client lists a late file its holder wrote after
// the successor's copy; whether a point-in-time restore uses it is the
// CreatedAt rule, TestPointInTimeRestoreAcrossABoundary); a time at or
// after the current generation's creation binds the current one; a time
// before every kept generation is refused.
func TestResolveReplicaAtAcrossABoundary(t *testing.T) {
	fx := newRVFixture(t)
	g1, g2 := replicagen.Name(1), replicagen.Name(2)
	t1 := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	fx.file(rvLoc, g1, 9, 1, 10)
	fx.file(rvLoc, g1, 0, 11, 11)
	fx.file(rvLoc, g2, 9, 1, 10) // g-2's copy ends at g-1's L0 TXID 11
	fx.file(rvLoc, g2, 0, 11, 11)
	fx.file(rvLoc, g2, 0, 12, 12)
	fx.file(rvLoc, g1, 0, 12, 12) // g-1's holder, late, after g-2's copy
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: g2, StartTXID: 11, Predecessor: g1,
		CreatedBy: lease.HeadCreator{LockGeneration: 2, At: t2},
		History:   []lease.HeadHistory{{Generation: g1, StartTXID: 0, CreatedAt: t1, EndedAt: t2}}})
	ctx := context.Background()

	inG1, err := lease.ResolveReplicaAt(ctx, rvBucket, rvLoc, rvRegion, t2.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if inG1.Generation != g1 || !inG1.HeadFound {
		t.Fatalf("at inside g-1's tenure resolved %q", inG1.Generation)
	}
	if got := strings.Join(listed(t, inG1.Client), " "); got != "L0[11..11] L0[12..12] L9[1..10]" {
		t.Fatalf("g-1 lists %s, want its own files and the late L0", got)
	}
	if r, err := lease.ResolveReplicaAt(ctx, rvBucket, rvLoc, rvRegion, t1); err != nil || r.Generation != g1 {
		t.Fatalf("at g-1's creation resolved %q, %v", r.Generation, err)
	}
	for name, at := range map[string]time.Time{"at the switch": t2, "after it": t2.Add(time.Hour), "zero (current)": {}} {
		r, err := lease.ResolveReplicaAt(ctx, rvBucket, rvLoc, rvRegion, at)
		if err != nil || r.Generation != g2 {
			t.Fatalf("%s: resolved %q, %v; want %s", name, r.Generation, err, g2)
		}
		if got := strings.Join(listed(t, r.Client), " "); got != "L0[11..11] L0[12..12] L9[1..10]" {
			t.Fatalf("%s: g-2 lists %s", name, got)
		}
	}
	_, err = lease.ResolveReplicaAt(ctx, rvBucket, rvLoc, rvRegion, t1.Add(-time.Second))
	var before *lease.BeforeHistoryError
	if !errors.Is(err, lease.ErrBeforeHistory) || !errors.As(err, &before) || !before.Oldest.Equal(t1) {
		t.Fatalf("before every generation = %v, want ErrBeforeHistory naming %s", err, t1)
	}

	// A gap between an entry's end and the current generation's creation
	// is refused, not guessed (and is not "before history").
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: g2, Predecessor: g1,
		CreatedBy: lease.HeadCreator{LockGeneration: 2, At: t2},
		History:   []lease.HeadHistory{{Generation: g1, CreatedAt: t1, EndedAt: t2.Add(-time.Hour)}}})
	if _, err := lease.ResolveReplicaAt(ctx, rvBucket, rvLoc, rvRegion, t2.Add(-time.Minute)); err == nil || errors.Is(err, lease.ErrBeforeHistory) {
		t.Fatalf("a time in a gap = %v, want a refusal that is not ErrBeforeHistory", err)
	}

	// No head: the root, whatever the time.
	other := "instances/other.example.com"
	fx.file(other, replicagen.Root, 0, 1, 1)
	if r, err := lease.ResolveReplicaAt(ctx, rvBucket, other, rvRegion, t1); err != nil || r.Generation != replicagen.Root || r.HeadFound {
		t.Fatalf("no head at a time resolved %q found=%v, %v", r.Generation, r.HeadFound, err)
	}
}

// Seed placement (spec §6.1): a host with head.json has a replica,
// whatever its generation holds; without one, the root decides.
func TestHasReplicaSeesAGenerationsHost(t *testing.T) {
	fx := newRVFixture(t)
	ctx := context.Background()
	cases := []struct {
		name string
		set  func(loc string)
		want bool
	}{
		{"empty first generation", func(loc string) {
			fx.head(t, loc, lease.Head{V: 1, Generation: replicagen.Name(1)})
		}, true},
		{"unexpectedly empty later generation", func(loc string) {
			fx.head(t, loc, lease.Head{V: 1, Generation: replicagen.Name(5), StartTXID: 40, Predecessor: replicagen.Name(4)})
		}, true},
		{"generation with data, empty root", func(loc string) {
			fx.file(loc, replicagen.Name(6), 9, 1, 40)
			fx.head(t, loc, lease.Head{V: 1, Generation: replicagen.Name(6), StartTXID: 40, Predecessor: replicagen.Root})
		}, true},
		{"no head, empty root", func(string) {}, false},
		{"no head, stray generation files only", func(loc string) { fx.file(loc, replicagen.Name(8), 0, 1, 1) }, false},
		{"no head, root snapshot", func(loc string) { fx.file(loc, replicagen.Root, 9, 1, 7) }, true},
	}
	for i, c := range cases {
		loc := fmt.Sprintf("instances/h%d.example.com", i)
		c.set(loc)
		got, err := lease.HasReplica(ctx, rvBucket, loc, rvRegion)
		if err != nil || got != c.want {
			t.Errorf("%s: HasReplica = %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

func rowCount(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The wake restore reads the generation head.json names; a host without
// one restores from the root, as today.
func TestRestoreFollowsHead(t *testing.T) {
	fx := newRVFixture(t)
	gen := replicagen.Name(42)
	fx.replica(t, rvLoc, replicagen.Root, 1) // 10 rows: the predecessor
	fx.replica(t, rvLoc, gen, 3)             // 30 rows: the current generation
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: gen, StartTXID: 1, Predecessor: replicagen.Root})
	plain := "instances/plain.example.com"
	fx.replica(t, plain, replicagen.Root, 2)
	ctx := context.Background()

	out := filepath.Join(t.TempDir(), "ha", "shop.db")
	restored, err := lease.Restore(ctx, out, rvBucket, rvLoc, rvRegion)
	if err != nil || !restored {
		t.Fatalf("restore = %v, %v", restored, err)
	}
	if n := rowCount(t, out); n != 30 {
		t.Fatalf("restored %d rows, want the generation's 30", n)
	}
	out = filepath.Join(t.TempDir(), "plain", "plain.db")
	restored, err = lease.Restore(ctx, out, rvBucket, plain, rvRegion)
	if err != nil || !restored {
		t.Fatalf("root restore = %v, %v", restored, err)
	}
	if n := rowCount(t, out); n != 20 {
		t.Fatalf("root restore has %d rows, want 20", n)
	}
	for _, req := range fx.requests() {
		if !strings.HasPrefix(req, "GET ") {
			t.Fatalf("a restore sent %q", req)
		}
	}
}

// rows is t's bodies in insertion order.
func rows(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	q, err := db.Query("SELECT body FROM t ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	var out []string
	for q.Next() {
		var b string
		if err := q.Scan(&b); err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

// replicaFiles is dir's file replica as level/name pairs ("<level>/<name>").
func replicaFiles(t *testing.T, dir string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	levels, err := os.ReadDir(filepath.Join(dir, "ltx"))
	if err != nil {
		t.Fatal(err)
	}
	for _, lv := range levels {
		files, err := os.ReadDir(filepath.Join(dir, "ltx", lv.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			out[lv.Name()+"/"+f.Name()] = true
		}
	}
	return out
}

// putReplicaFile uploads one file of dir's file replica into gen, in the
// S3 layout, and returns the LastModified the bucket gave it.
func (fx *rvFixture) putReplicaFile(t *testing.T, dir, gen, levelName string) time.Time {
	t.Helper()
	lv, name, _ := strings.Cut(levelName, "/")
	level, err := strconv.Atoi(lv)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "ltx", lv, name))
	if err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("%s%04x/%s", replicagen.Prefix(rvLoc, gen), level, name)
	fx.m.Put(rvBucket, key, body)
	vs, err := fx.m.ListVersions(context.Background(), rvBucket, key)
	if err != nil || len(vs) == 0 {
		t.Fatalf("list %s: %v", key, err)
	}
	return vs[0].LastModified
}

// restoreAt is a point-in-time read as the box's db read runs it: plan
// through the resolver-bound client at at (dbdoor.PlanFrom, the listing's
// CreatedAt being S3's LastModified), then restore exactly the planned
// TXID through the same client.
func restoreAt(t *testing.T, r lease.Resolved, at time.Time) []string {
	t.Helper()
	ctx := context.Background()
	plan, err := dbdoor.PlanFrom(ctx, r.Client, at)
	if err != nil {
		t.Fatalf("plan %s at %s: %v", r.Generation, at, err)
	}
	out := filepath.Join(t.TempDir(), "pitr.db")
	if err := dbdoor.RestoreLocal(ctx, r.Client, out, plan.TXID); err != nil {
		t.Fatalf("restore %s to %d: %v", r.Generation, plan.TXID, err)
	}
	return rows(t, out)
}

// A real witness of §6.2 through the resolver: g-1 holds "one", g-2 holds
// "one" and "two". A read at a time inside g-1's tenure restores exactly
// g-1's rows, and one after g-2's creation restores g-2's. The ruling
// (8a3d302 via the controller, Task 6 R1 finding 1) keeps today's
// CreatedAt rule, S3's LastModified: g-1's holder's late file, uploaded
// after g-1's ended_at, is NOT in a read at a time inside g-1's tenure,
// though g-1's bound client lists it and a newest read of g-1 has it.
func TestPointInTimeRestoreAcrossABoundary(t *testing.T) {
	fx := newRVFixture(t)
	g1, g2 := replicagen.Name(1), replicagen.Name(2)
	src := filepath.Join(t.TempDir(), "src.db")
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT); INSERT INTO t (body) VALUES ('one')`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dbdoortest.Sync(t, src, dir)
	first := replicaFiles(t, dir)

	// g-1: the holder's files for "one".
	var g1Created, g1Last time.Time
	for f := range first {
		lm := fx.putReplicaFile(t, dir, g1, f)
		if g1Created.IsZero() || lm.Before(g1Created) {
			g1Created = lm
		}
		if lm.After(g1Last) {
			g1Last = lm
		}
	}
	if _, err := db.Exec(`INSERT INTO t (body) VALUES ('two')`); err != nil {
		t.Fatal(err)
	}
	dbdoortest.Sync(t, src, dir)
	all := replicaFiles(t, dir)
	if len(all) <= len(first) {
		t.Fatalf("fixture: the second sync wrote no file (%d, %d)", len(first), len(all))
	}
	// g-2: self-contained, "one" and "two".
	var g2Last time.Time
	for f := range all {
		if lm := fx.putReplicaFile(t, dir, g2, f); lm.After(g2Last) {
			g2Last = lm
		}
	}
	switchAt := g2Last.Add(500 * time.Millisecond) // g-2 current; g-1 ended
	// Late: g-1's holder uploads "two" into g-1 after g-1 ended.
	for f := range all {
		if !first[f] {
			if lm := fx.putReplicaFile(t, dir, g1, f); !lm.After(switchAt) {
				t.Fatalf("fixture: the late file's LastModified %s is not after g-1's end %s", lm, switchAt)
			}
		}
	}
	ctx := context.Background()
	copied, err := lease.BindReplica(ctx, rvBucket, rvLoc, rvRegion, g2)
	if err != nil {
		t.Fatal(err)
	}
	g2Start := newestTXID(t, copied.Client)
	// g-2's own holder writes on, after the switch.
	if _, err := db.Exec(`INSERT INTO t (body) VALUES ('three')`); err != nil {
		t.Fatal(err)
	}
	dbdoortest.Sync(t, src, dir)
	for f := range replicaFiles(t, dir) {
		if !all[f] {
			fx.putReplicaFile(t, dir, g2, f)
		}
	}
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: g2, StartTXID: g2Start, Predecessor: g1,
		CreatedBy: lease.HeadCreator{LockGeneration: 2, At: switchAt},
		History:   []lease.HeadHistory{{Generation: g1, CreatedAt: g1Created.Add(-time.Second), EndedAt: switchAt}}})

	// After "one" landed (an --at rounds down to its second, and a file
	// counts only from the next one) and before g-1 ended.
	inG1 := g1Last.Add(1500 * time.Millisecond)
	if !inG1.Before(switchAt) {
		t.Fatalf("fixture: %s is not inside g-1's tenure (ends %s)", inG1, switchAt)
	}
	r1, err := lease.ResolveReplicaAt(ctx, rvBucket, rvLoc, rvRegion, inG1)
	if err != nil || r1.Generation != g1 {
		t.Fatalf("at %s resolved %q, %v; want g-1", inG1, r1.Generation, err)
	}
	if got := restoreAt(t, r1, inG1); strings.Join(got, ",") != "one" {
		t.Fatalf("a read inside g-1's tenure restored %v, want g-1's [one] without the late file", got)
	}
	// The late file is in g-1 and readable: a newest read of g-1 has it.
	if got := restoreAt(t, r1, time.Time{}); strings.Join(got, ",") != "one,two" {
		t.Fatalf("a newest read of g-1 restored %v, want [one two] (the late file)", got)
	}
	// RestoreAt goes by when the store received a file too, whatever time
	// is inside it: the late one was written while g-1 was current.
	fx.mu.Lock()
	fx.wrote = g1Created
	fx.mu.Unlock()
	out := filepath.Join(t.TempDir(), "at.db")
	if ok, _, err := lease.RestoreAt(ctx, out, rvBucket, rvLoc, rvRegion, inG1); err != nil || !ok {
		t.Fatalf("RestoreAt = %v, %v", ok, err)
	}
	if got := rows(t, out); strings.Join(got, ",") != "one" {
		t.Fatalf("RestoreAt inside g-1's tenure restored %v, want [one] without the late file", got)
	}

	after := switchAt.Add(time.Minute)
	r2, err := lease.ResolveReplicaAt(ctx, rvBucket, rvLoc, rvRegion, after)
	if err != nil || r2.Generation != g2 {
		t.Fatalf("at %s resolved %q, %v; want g-2", after, r2.Generation, err)
	}
	if got := restoreAt(t, r2, after); strings.Join(got, ",") != "one,two,three" {
		t.Fatalf("a read after g-2's creation restored %v, want g-2's [one two three]", got)
	}
	// g-2 has its copy from the moment it is current. The store dates the
	// copied files, in whole seconds, no earlier than the second of the switch.
	for _, at := range []time.Time{switchAt, switchAt.Add(200 * time.Millisecond)} {
		r, err := lease.ResolveReplicaAt(ctx, rvBucket, rvLoc, rvRegion, at)
		if err != nil || r.Generation != g2 {
			t.Fatalf("at %s resolved %q, %v; want g-2", at, r.Generation, err)
		}
		if got := restoreAt(t, r, at); strings.Join(got, ",") != "one,two" {
			t.Fatalf("a read in the second of the switch restored %v, want g-2's copy, [one two]", got)
		}
		out := filepath.Join(t.TempDir(), "switch.db")
		if ok, _, err := lease.RestoreAt(ctx, out, rvBucket, rvLoc, rvRegion, at); err != nil || !ok {
			t.Fatalf("RestoreAt in the second of the switch = %v, %v", ok, err)
		}
		if got := rows(t, out); strings.Join(got, ",") != "one,two" {
			t.Fatalf("RestoreAt in the second of the switch restored %v, want [one two]", got)
		}
	}
}

// RestoreRoot restores the root layout without reading head.json: the
// restore of a non-generations HA wake that has already read head.json and
// found none, so that wake reads it once (storage generations request
// budget). Given a stray head.json, it still reads the root: the caller's
// own head read is what rules a generations host out.
func TestRestoreRootReadsNoHead(t *testing.T) {
	fx := newRVFixture(t)
	fx.replica(t, rvLoc, replicagen.Root, 2) // 20 rows in the root
	gen := replicagen.Name(42)
	fx.replica(t, rvLoc, gen, 3)
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: gen, StartTXID: 1, Predecessor: replicagen.Root})
	out := filepath.Join(t.TempDir(), "ha", "shop.db")
	stuck := errors.New("the box's copy can't be moved")
	if restored, err := lease.RestoreRoot(context.Background(), out, rvBucket, rvLoc, rvRegion, func() error { return stuck }); restored || !errors.Is(err, stuck) {
		t.Fatalf("restored beside the box's own copy: %v, %v", restored, err)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a database was written: %v", err)
	}
	before := len(fx.requests())
	restored, err := lease.RestoreRoot(context.Background(), out, rvBucket, rvLoc, rvRegion, func() error { return nil })
	if err != nil || !restored {
		t.Fatalf("restore = %v, %v", restored, err)
	}
	if n := rowCount(t, out); n != 20 {
		t.Fatalf("restored %d rows, want the root's 20", n)
	}
	for _, req := range fx.requests()[before:] {
		if strings.HasSuffix(req, "head.json") || strings.Contains(req, "/"+gen+"/") {
			t.Fatalf("RestoreRoot sent %q", req)
		}
	}
}

// A generation holding only a file a restore can't begin with is damaged, not
// empty: the reader still lists it.
func TestAMalformedSnapshotIsDamageNotAbsence(t *testing.T) {
	fx := newRVFixture(t)
	gen := replicagen.Name(4)
	fx.file(rvLoc, gen, 9, 2, 12)
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: gen})
	ctx := context.Background()
	r, err := lease.ResolveReplica(ctx, rvBucket, rvLoc, rvRegion)
	if err != nil {
		t.Fatal(err)
	}
	if has, err := lease.HasReplicaFiles(ctx, r.Client); err != nil || !has {
		t.Fatalf("has files = %v, %v; want true", has, err)
	}
}

// Once a host has generations, a read at a time while the root was current
// goes by the store's times too: a file its last holder uploaded late is not
// part of it, whatever time is inside the file.
func TestAReadOfTheOldRootLeavesOutALateFile(t *testing.T) {
	fx := newRVFixture(t)
	src := filepath.Join(t.TempDir(), "src.db")
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT); INSERT INTO t (body) VALUES ('one')`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	dbdoortest.Sync(t, src, dir)
	first := replicaFiles(t, dir)
	var last time.Time
	for f := range first {
		if lm := fx.putReplicaFile(t, dir, replicagen.Root, f); lm.After(last) {
			last = lm
		}
	}
	at := last.Add(1500 * time.Millisecond)
	switchAt := at.Add(time.Second)
	if _, err := db.Exec(`INSERT INTO t (body) VALUES ('two')`); err != nil {
		t.Fatal(err)
	}
	dbdoortest.Sync(t, src, dir)
	fx.m.Advance(time.Minute)
	for f := range replicaFiles(t, dir) {
		if !first[f] {
			fx.putReplicaFile(t, dir, replicagen.Root, f)
		}
	}
	fx.head(t, rvLoc, lease.Head{V: 1, Generation: replicagen.Name(1), Predecessor: replicagen.Root,
		CreatedBy: lease.HeadCreator{LockGeneration: 1, At: switchAt},
		History:   []lease.HeadHistory{{Generation: replicagen.Root, EndedAt: switchAt}}})
	fx.mu.Lock()
	fx.wrote = last.Add(-time.Second) // inside every file, the late one too
	fx.mu.Unlock()
	out := filepath.Join(t.TempDir(), "at.db")
	if ok, _, err := lease.RestoreAt(context.Background(), out, rvBucket, rvLoc, rvRegion, at); err != nil || !ok {
		t.Fatalf("RestoreAt = %v, %v", ok, err)
	}
	if got := rows(t, out); strings.Join(got, ",") != "one" {
		t.Fatalf("a read of the root at %s restored %v, want [one] without the late file", at, got)
	}
}
