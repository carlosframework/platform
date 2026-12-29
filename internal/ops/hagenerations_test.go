package ops

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/replicagen"
)

// `carlos ops ha-generations` (Task 14) against leasetest's versioned S3,
// reached as production reaches it (CARLOS_S3_ENDPOINT), with the store's
// clock fixed so every time it prints is known.

const (
	hgHost = "shop.example.com"
	hgLoc  = "hib/" + hgHost
)

var hgNow = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

// hgFixture is a refused host: g-5 and g-7, head.json naming g-7 with g-5
// in its history, a clean generations marker recording a TXID above g-7's
// newest L0 (every take refuses: clean_marker_above_l0), and an abandoned
// g-9.
type hgFixture struct {
	m       *leasetest.VersionedBucket
	g5, g7  string
	t5, t7  uint64
	head    lease.Head
	marker  hafresh.Marker
	tmp     string
	mu      sync.Mutex
	reqs    int
	writes  []string // "METHOD key" of every PUT, POST and DELETE
	beforeW func(r *http.Request, key string)
}

func newHGFixture(t *testing.T) *hgFixture {
	t.Helper()
	fx := &hgFixture{m: leasetest.NewVersionedBucket(), g5: replicagen.Name(5), g7: replicagen.Name(7), tmp: t.TempDir()}
	fx.m.AddBucket(rsBucket)
	fx.m.Date = func() time.Time { return hgNow }
	handler, _ := leasetest.NewS3Server(fx.m)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/"+rsBucket+"/")
		fx.mu.Lock()
		fx.reqs++
		hook := fx.beforeW
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			fx.writes = append(fx.writes, r.Method+" "+key)
		}
		fx.mu.Unlock()
		if hook != nil && r.Method == http.MethodPut {
			hook(r, key)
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

	fx.t5 = fx.replica(t, fx.g5, 2)
	fx.t7 = fx.replica(t, fx.g7, 4)
	if fx.t5 >= fx.t7 {
		t.Fatalf("fixture: g-5 ends at %d, g-7 at %d", fx.t5, fx.t7)
	}
	fx.head = lease.Head{V: 1, Generation: fx.g7, StartTXID: fx.t5, Predecessor: fx.g5,
		CreatedBy: lease.HeadCreator{LockGeneration: 7, Box: "box-b", IID: "i-b", Lifetime: "L2", At: time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)},
		History:   []lease.HeadHistory{{Generation: fx.g5, StartTXID: 0, CreatedAt: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC), EndedAt: time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)}}}
	fx.put(t, "head.json", fx.head)
	fx.marker = hafresh.Marker{V: 1, Box: "box-b", IID: "i-b", Lifetime: "L2", TXID: fx.t7 + 50, FilesGen: "1:aa",
		At: time.Date(2026, 11, 18, 11, 0, 0, 0, time.UTC), Clean: true, Gen: true}
	body, err := hafresh.MarkerBody(7, fx.marker)
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Put(rsBucket, hgLoc+"/lock.json", body)
	// An abandoned prefix head.json never named (a lost switch's), whose
	// only L0 file is damaged.
	fx.m.Put(rsBucket, replicagen.Prefix(hgLoc, replicagen.Name(9))+"0000/0000000000000001-0000000000000003.ltx", []byte("not an ltx file"))
	return fx
}

// replica writes a real replica of batches*10 rows into gen and returns
// its newest L0 TXID.
func (fx *hgFixture) replica(t *testing.T, gen string, batches int) uint64 {
	t.Helper()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, batches)
	if _, err := fx.m.PutFileReplica(rsBucket, replicagen.Prefix(hgLoc, gen), dir); err != nil {
		t.Fatal(err)
	}
	p, err := dbdoor.PlanFrom(context.Background(), lsfile.NewReplicaClient(dir), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return p.TXID
}

func (fx *hgFixture) put(t *testing.T, name string, v any) {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Put(rsBucket, hgLoc+"/"+name, body)
}

func (fx *hgFixture) current(t *testing.T, name string) []byte {
	t.Helper()
	b, ok := fx.m.Current(rsBucket, hgLoc+"/"+name)
	if !ok {
		t.Fatalf("no %s", name)
	}
	return b
}

func (fx *hgFixture) counts() (reqs int, writes []string) {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.reqs, append([]string(nil), fx.writes...)
}

func (fx *hgFixture) reset() {
	fx.mu.Lock()
	fx.reqs, fx.writes = 0, nil
	fx.mu.Unlock()
}

// run is `carlos ops ha-generations args...` as the carlos user.
func (fx *hgFixture) run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return fx.runAs(t, false, args...)
}

func (fx *hgFixture) runAs(t *testing.T, root bool, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	if len(args) == 0 || !slices.Contains(haGenSubs, args[0]) {
		// The command tree's fallback: no subcommand, or one it does not
		// name.
		code := haGenFallback(&out, &out, args)
		return code, out.String()
	}
	r := haGenRun{Root: root, Cfg: &activator.Config{Bucket: rsBucket, Region: "us-east-1", Prefix: "hib"}, TmpDir: fx.tmp, Out: &out, Err: &out}
	code := r.run(context.Background(), args[0], args[1:])
	return code, out.String()
}

func (fx *hgFixture) noScratch(t *testing.T) {
	t.Helper()
	left, err := os.ReadDir(fx.tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("scratch left behind: %v", left)
	}
}

// list prints head.json with its history, every generation with its newest
// L0 and whether head.json names it, and the lock, and writes nothing.
func TestHAGenerationsList(t *testing.T) {
	fx := newHGFixture(t)
	code, out := fx.run(t, "list", hgHost)
	want := fmt.Sprintf(`shop.example.com (s3://data/hib/shop.example.com)
head.json: %[1]s, start_txid %[3]d, created by box-b (iid i-b, lifetime L2, lock generation 7) at 2026-11-18T10:00:00Z
  history: %[2]s, start_txid 0, created 2026-11-17T09:00:00Z, ended 2026-11-18T10:00:00Z
generations:
  %[2]s: last usable transaction %[3]d (in history)
  %[1]s: last usable transaction %[4]d (head.json names it)
  %[6]s: last usable transaction 3 (never current)
lock.json: released by box-b at lock generation 7 (generations marker): clean, txid %[5]d, the transaction the next wake must reach (bound %[5]d)
`, fx.g7, fx.g5, fx.t5, fx.t7, fx.t7+50, replicagen.Name(9))
	if code != 0 || out != want {
		t.Fatalf("list exit %d:\n%s\nwant:\n%s", code, out, want)
	}
	if _, w := fx.counts(); len(w) != 0 {
		t.Fatalf("list wrote %v", w)
	}

	var h lease.Head
	if err := json.Unmarshal(fx.current(t, "head.json"), &h); err != nil {
		t.Fatal(err)
	}
	h.History[0].LeftOut = fx.t5 + 9
	fx.put(t, "head.json", h)
	if _, out = fx.run(t, "list", hgHost); !strings.Contains(out, fmt.Sprintf("ended 2026-11-18T10:00:00Z, the next start left out what it held up to transaction %d\n", fx.t5+9)) {
		t.Fatalf("list does not say what a start left out:\n%s", out)
	}
}

// verify restores the generation at its newest L0, checks it, prints the
// TXID and the result, and leaves no scratch behind; a damaged generation
// fails it.
func TestHAGenerationsVerify(t *testing.T) {
	fx := newHGFixture(t)
	code, out := fx.run(t, "verify", hgHost, "--gen", fx.g5)
	if want := fmt.Sprintf("%s: restored to transaction %d; the integrity check passed.\n", fx.g5, fx.t5); code != 0 || out != want {
		t.Fatalf("verify exit %d: %q, want %q", code, out, want)
	}
	fx.noScratch(t)
	g9 := replicagen.Name(9)
	fx.m.Put(rsBucket, replicagen.Prefix(hgLoc, g9)+"0000/0000000000000001-0000000000000003.ltx", []byte("not an ltx file"))
	code, out = fx.run(t, "verify", hgHost, "--gen", g9)
	if code != 1 || !strings.HasPrefix(out, g9+": verify failed: ") {
		t.Fatalf("verify of a damaged generation: exit %d: %q", code, out)
	}
	// #1764 round 3 (Astra): a stored object shorter than an LTX header
	// is refused from the listing's size, before any read: retrying the
	// same object cannot help, so it is damage and names the recovery.
	if want := fmt.Sprintf(verifyDamagedText, g9, hgHost); !strings.HasSuffix(out, want) {
		t.Fatalf("verify of a short stored object: %q, want the recovery line", out)
	}
	fx.noScratch(t)
	// A folder with no L0 file is damage: the failure names the recovery.
	g11 := replicagen.Name(11)
	fx.m.Put(rsBucket, replicagen.Prefix(hgLoc, g11)+"0001/0000000000000001-0000000000000003.ltx", []byte("an L1 file only"))
	code, out = fx.run(t, "verify", hgHost, "--gen", g11)
	if want := fmt.Sprintf(verifyDamagedText, g11, hgHost); code != 1 || !strings.HasSuffix(out, want) {
		t.Fatalf("verify of a folder with no L0: exit %d: %q, want the recovery line", code, out)
	}
	fx.noScratch(t)
	if _, w := fx.counts(); len(w) != 0 {
		t.Fatalf("verify wrote %v", w)
	}
}

// g8 is the generation a point over the fixture's lock copies into: the
// one after the lock's.
var g8 = replicagen.Name(8)

// expectedDocs are the three documents a point at g-5 writes, in order, as
// the dry run must print them, and the size of its copy.
func (fx *hgFixture) expectedDocs(t *testing.T) (fence, head, lock []byte, size string) {
	t.Helper()
	h := lease.Head{V: 1, Generation: g8, StartTXID: fx.t5, Predecessor: fx.g5,
		CreatedBy: lease.HeadCreator{LockGeneration: 8, Box: lease.PointCreator, At: hgNow, Writer: lease.WriterOneMoment},
		History:   []lease.HeadHistory{{Generation: fx.g7, StartTXID: fx.t5, CreatedAt: fx.head.CreatedBy.At, EndedAt: hgNow}, fx.head.History[0]}}
	head, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	m := fx.marker
	m.Clean, m.Settled, m.TXID, m.MinTXID = false, true, 0, fx.marker.TXID
	if fence, err = hafresh.MarkerBody(8, m); err != nil {
		t.Fatal(err)
	}
	m.MinTXID = fx.t5
	if lock, err = hafresh.MarkerBody(8, m); err != nil {
		t.Fatal(err)
	}
	vs, err := lease.NewVersionedS3(context.Background(), map[string]string{rsBucket: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := lease.PlanStart(context.Background(), vs, rsBucket, hgLoc, lease.Head{V: 1, Generation: fx.g5}, true, 0)
	if err != nil || len(p.Files) < 2 {
		t.Fatalf("fixture: plan of g-5 %+v: %v, want several files", p, err)
	}
	var n int64
	for _, f := range p.Files {
		n += f.Size
	}
	return fence, head, lock, fmt.Sprintf("%d files (%d bytes)", len(p.Files), n)
}

// pointWrites is a whole point's writes: the lock, the copy, head.json, the
// lock, from what the fixture counted.
func pointWrites(t *testing.T, w []string, to string) {
	t.Helper()
	lock, head, copied := "PUT "+hgLoc+"/lock.json", "PUT "+hgLoc+"/head.json", "PUT "+replicagen.Prefix(hgLoc, to)
	n := len(w)
	if n < 4 || w[0] != lock || w[n-2] != head || w[n-1] != lock {
		t.Fatalf("writes %v, want lock.json, the copy, head.json, lock.json", w)
	}
	for _, k := range w[1 : n-2] {
		if !strings.HasPrefix(k, copied) {
			t.Fatalf("writes %v, want only copies into %s between the first lock.json and head.json", w, to)
		}
	}
}

// etagOf is the ETag leasetest's S3 gives body: its MD5, quoted.
func etagOf(b []byte) string {
	return fmt.Sprintf(`"%x"`, md5.Sum(b))
}

// A point without --yes writes nothing (no PUT, POST or DELETE at all) and
// prints exactly the loss and what it would write, in order.
func TestHAGenerationsPointDryRun(t *testing.T) {
	fx := newHGFixture(t)
	headBefore, lockBefore := fx.current(t, "head.json"), fx.current(t, "lock.json")
	code, out := fx.run(t, "point", hgHost, "--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5))
	fence, head, lock, size := fx.expectedDocs(t)
	want := fmt.Sprintf(`Pointing shop.example.com at %[1]s keeps its data up to transaction %[2]d and permanently gives up everything written since %[1]s stopped being current at 2026-11-18T10:00:00Z (the old head, %[7]s, started at transaction %[2]d and reached %[3]d; the marker recorded %[4]d).
Dry run: nothing written. Run it again with --yes to do this, in this order.
1. Write lock.json, to reserve %[10]s, If-Match %[8]s:
%[11]s
2. Copy %[12]s from %[1]s to %[10]s.
3. Write head.json, with the time the copy is done, If-Match %[5]s:
%[6]s
4. Write lock.json, If-Match the lock.json from step 1:
%[9]s
`, fx.g5, fx.t5, fx.t7, fx.t7+50, etagOf(headBefore), head, fx.g7, etagOf(lockBefore), lock, g8, fence, size)
	if code != 0 || out != want {
		t.Fatalf("dry run exit %d:\n%s\nwant:\n%s", code, out, want)
	}
	if _, w := fx.counts(); len(w) != 0 {
		t.Fatalf("a dry run sent %d writes: %v", len(w), w)
	}
	fx.noScratch(t)
}

// point --yes writes exactly the documents the dry run printed, in that
// order, and says so.
func TestHAGenerationsPointYes(t *testing.T) {
	fx := newHGFixture(t)
	code, out := fx.run(t, "point", hgHost, "--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
	fence, head, lock, size := fx.expectedDocs(t)
	want := fmt.Sprintf(`Pointing shop.example.com at %[1]s keeps its data up to transaction %[2]d and permanently gives up everything written since %[1]s stopped being current at 2026-11-18T10:00:00Z (the old head, %[7]s, started at transaction %[2]d and reached %[3]d; the marker recorded %[4]d).
Wrote lock.json, to reserve %[8]s:
%[9]s
Copied %[10]s from %[1]s to %[8]s.
Wrote head.json:
%[5]s
Wrote lock.json:
%[6]s
`, fx.g5, fx.t5, fx.t7, fx.t7+50, head, lock, fx.g7, g8, fence, size)
	if code != 0 || out != want {
		t.Fatalf("point exit %d:\n%s\nwant:\n%s", code, out, want)
	}
	_, w := fx.counts()
	pointWrites(t, w, g8)
	if got := fx.current(t, "head.json"); !bytes.Equal(got, head) {
		t.Fatalf("head.json %s, want %s", got, head)
	}
	if got := fx.current(t, "lock.json"); !bytes.Equal(got, lock) {
		t.Fatalf("lock.json %s, want %s", got, lock)
	}

	// Again, at the generation head.json now names. The next one, g-9, is the
	// fixture's abandoned one: what it holds would be read as the copy's, so
	// the point stops there, and the one after it takes g-10. The sentence says what a point at head.json's own
	// generation gives up.
	code, out = fx.run(t, "point", hgHost, "--gen", g8, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
	if want := replicagen.Name(9) + " already holds files. head.json was not written"; code != 1 || !strings.Contains(out, want) || !bytes.Equal(fx.current(t, "head.json"), head) {
		t.Fatalf("a point into a generation that holds files: exit %d: %q, want %q", code, out, want)
	}
	fx.reset()
	code, out = fx.run(t, "point", hgHost, "--gen", g8, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
	if want := fmt.Sprintf("Pointing shop.example.com at %[1]s, the generation head.json names, keeps its data up to transaction %[2]d and permanently gives up every transaction after it (%[1]s started at transaction %[2]d and reached %[2]d; the marker recorded %[2]d).\n", g8, fx.t5); code != 0 || !strings.HasPrefix(out, want) {
		t.Fatalf("second point exit %d: %q, want %q...", code, out, want)
	}
	_, w = fx.counts()
	pointWrites(t, w, replicagen.Name(10))
}

// Every refusal exits 1, says why, and writes nothing.
func TestHAGenerationsPointRefusals(t *testing.T) {
	refused := func(t *testing.T, fx *hgFixture, want string, args ...string) {
		t.Helper()
		fx.reset()
		code, out := fx.run(t, append([]string{"point", hgHost}, args...)...)
		if code != 1 || out != want {
			t.Fatalf("exit %d: %q\nwant %q", code, out, want)
		}
		if _, w := fx.counts(); len(w) != 0 {
			t.Fatalf("a refused point wrote %v", w)
		}
		fx.noScratch(t)
	}
	t.Run("held", func(t *testing.T) {
		fx := newHGFixture(t)
		owner := hafresh.OwnerFor(hafresh.Self{Ref: "box-c", IID: "i-c", Account: "111122223333", Region: "eu-west-1"}, 4242, true)
		until := hgNow.Add(10 * time.Minute)
		fx.put(t, "lock.json", hafresh.Lock{Generation: 8, ExpiresAt: until, Owner: owner, GenName: replicagen.Name(8)})
		refused(t, fx, fmt.Sprintf("ha-generations point: refused: the lock is held by %s until 2026-11-19T12:10:00Z. Point only a host no box holds.\n", owner),
			"--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
	})
	t.Run("below", func(t *testing.T) {
		fx := newHGFixture(t)
		refused(t, fx, fmt.Sprintf("ha-generations point: refused: --accept-loss-after %d is not %s's last usable transaction, %d. A point keeps everything up to it, so pass --accept-loss-after %d.\n", fx.t5-1, fx.g5, fx.t5, fx.t5),
			"--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5-1), "--yes")
	})
	t.Run("above", func(t *testing.T) {
		fx := newHGFixture(t)
		refused(t, fx, fmt.Sprintf("ha-generations point: refused: --accept-loss-after %d is above %s's last usable transaction, %d.\n", fx.t5+1, fx.g5, fx.t5),
			"--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5+1), "--yes")
	})
	t.Run("absent", func(t *testing.T) {
		fx := newHGFixture(t)
		g9 := replicagen.Name(9)
		refused(t, fx, fmt.Sprintf("ha-generations point: refused: %s is neither the generation head.json names nor one in its history, so a point cannot use it: an earlier holder may still be deleting it.\n", g9),
			"--gen", g9, "--accept-loss-after", "3", "--yes")
	})
	t.Run("retired", func(t *testing.T) {
		fx := newHGFixture(t)
		g3 := replicagen.Name(3)
		fx.head.History = append(fx.head.History, lease.HeadHistory{Generation: g3, CreatedAt: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC), EndedAt: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)})
		fx.put(t, "head.json", fx.head)
		refused(t, fx, fmt.Sprintf("ha-generations point: refused: %s does not exist under s3://data/hib/shop.example.com.\n", g3),
			"--gen", g3, "--accept-loss-after", "3", "--yes")
	})
	t.Run("verify", func(t *testing.T) {
		fx := newHGFixture(t)
		g9 := replicagen.Name(9)
		fx.head.History = append(fx.head.History, lease.HeadHistory{Generation: g9, CreatedAt: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC), EndedAt: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)})
		fx.put(t, "head.json", fx.head)
		fx.reset()
		code, out := fx.run(t, "point", hgHost, "--gen", g9, "--accept-loss-after", "3", "--yes")
		if prefix := "ha-generations point: refused: " + g9 + " failed verify: "; code != 1 || !strings.HasPrefix(out, prefix) {
			t.Fatalf("exit %d: %q, want %q...", code, out, prefix)
		}
		if _, w := fx.counts(); len(w) != 0 {
			t.Fatalf("a refused point wrote %v", w)
		}
		fx.noScratch(t)
	})
}

// A lost condition: lock.json changed before the first write (nothing
// written); head.json changed before its write (what the host starts from
// has not changed); or lock.json changed after head.json was rewritten (the
// bound not set; the output says so and how to recover). A failed copy also
// leaves head.json alone.
func TestHAGenerationsPointConflicts(t *testing.T) {
	t.Run("head", func(t *testing.T) {
		fx := newHGFixture(t)
		moved := fx.head
		moved.StartTXID++
		fx.beforeW = func(r *http.Request, key string) {
			if key == hgLoc+"/head.json" {
				fx.put(t, "head.json", moved)
			}
		}
		code, out := fx.run(t, "point", hgHost, "--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
		if !strings.HasSuffix(out, "head.json changed after it was read, so it was not written. Run \"carlos ops ha-generations list shop.example.com\". If a box has started the host since, do not point again: that would give up its new writes. Otherwise point at "+fx.g5+".\n") || code != 1 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if _, w := fx.counts(); w[len(w)-1] != "PUT "+hgLoc+"/head.json" {
			t.Fatalf("writes %v, want none after the refused head.json", w)
		}
		if fence, _, _, _ := fx.expectedDocs(t); !bytes.Equal(fx.current(t, "lock.json"), fence) {
			t.Fatal("the lock's bound changed after head.json's conflict")
		}
	})
	t.Run("copy", func(t *testing.T) {
		fx := newHGFixture(t)
		headBefore := fx.current(t, "head.json")
		var once sync.Once // the copies are concurrent
		fx.beforeW = func(r *http.Request, key string) {
			if strings.HasPrefix(key, replicagen.Prefix(hgLoc, g8)) {
				once.Do(func() { fx.m.Put(rsBucket, key, []byte("something is there already")) })
			}
		}
		code, out := fx.run(t, "point", hgHost, "--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
		if want := fmt.Sprintf("ha-generations point: copying %s to %s failed: ", fx.g5, g8); code != 1 || !strings.Contains(out, want) || !strings.HasSuffix(out, "head.json was not written, so what the host starts from has not changed. Run \"carlos ops ha-generations list shop.example.com\". If a box has started the host since, do not point again: that would give up its new writes. Otherwise point at "+fx.g5+".\n") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if !bytes.Equal(fx.current(t, "head.json"), headBefore) {
			t.Fatal("head.json was written after a failed copy")
		}
	})
	t.Run("taken-during-the-copy", func(t *testing.T) {
		fx := newHGFixture(t)
		headBefore := fx.current(t, "head.json")
		var once sync.Once
		fx.beforeW = func(r *http.Request, key string) {
			if strings.HasPrefix(key, replicagen.Prefix(hgLoc, g8)) {
				once.Do(func() { fx.m.Put(rsBucket, hgLoc+"/lock.json", append(bytes.Clone(fx.current(t, "lock.json")), ' ')) })
			}
		}
		code, out := fx.run(t, "point", hgHost, "--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
		if want := "lock.json changed during the copy, so head.json was not written; a box may have taken the lock. "; code != 1 || !strings.Contains(out, want) || !bytes.Equal(fx.current(t, "head.json"), headBefore) {
			t.Fatalf("exit %d:\n%s\nwant %q and head.json as it was", code, out, want)
		}
	})
	t.Run("lock-first", func(t *testing.T) {
		fx := newHGFixture(t)
		lockBefore := fx.current(t, "lock.json")
		fx.beforeW = func(r *http.Request, key string) {
			fx.m.Put(rsBucket, hgLoc+"/lock.json", append(bytes.Clone(lockBefore), ' '))
		}
		code, out := fx.run(t, "point", hgHost, "--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
		if _, w := fx.counts(); code != 1 || len(w) != 1 || !strings.HasSuffix(out, "lock.json changed after it was read, so nothing was written; a box may have taken the lock. Run \"carlos ops ha-generations list shop.example.com\". If a box has started the host since, do not point again: that would give up its new writes. Otherwise point at "+fx.g5+".\n") {
			t.Fatalf("exit %d, writes %v:\n%s", code, w, out)
		}
	})
	t.Run("lock", func(t *testing.T) {
		fx := newHGFixture(t)
		fx.beforeW = func(r *http.Request, key string) {
			if key == hgLoc+"/head.json" {
				fx.m.Put(rsBucket, hgLoc+"/lock.json", append(bytes.Clone(fx.current(t, "lock.json")), ' '))
			}
		}
		code, out := fx.run(t, "point", hgHost, "--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
		_, head, _, _ := fx.expectedDocs(t)
		want := fmt.Sprintf("Wrote head.json:\n%s\nha-generations point: head.json now names %s, the copy of %s, but lock.json changed after the first write, so the last one was not made; a box may have taken the lock. Run \"carlos ops ha-generations list shop.example.com\". If a box has started the host since, do not point again: that would give up its new writes. Otherwise point at %[2]s.\n", head, g8, fx.g5)
		if code != 1 || !strings.HasSuffix(out, want) {
			t.Fatalf("exit %d:\n%s\nwant suffix:\n%s", code, out, want)
		}
		if got := fx.current(t, "head.json"); !bytes.Equal(got, head) {
			t.Fatalf("head.json %s, want the point's", got)
		}
	})
}

// The verb refuses root before it reads anything.
func TestHAGenerationsRefusesRoot(t *testing.T) {
	fx := newHGFixture(t)
	fx.reset()
	code, out := fx.runAs(t, true, "point", hgHost, "--gen", fx.g5, "--accept-loss-after", fmt.Sprint(fx.t5), "--yes")
	if want := "ha-generations: not run: refusing to run as root. Run it as the carlos user, like carlos-hibernate-verify.service.\n"; code != 1 || out != want {
		t.Fatalf("exit %d: %q, want %q", code, out, want)
	}
	if n, _ := fx.counts(); n != 0 {
		t.Fatalf("root made %d requests", n)
	}
}

// Usage mistakes exit 2 before any request.
func TestHAGenerationsUsage(t *testing.T) {
	fx := newHGFixture(t)
	fx.reset()
	for _, args := range [][]string{
		nil,
		{"undo", hgHost},
		{"list"},
		{"verify", hgHost},
		{"verify", hgHost, "--gen", "g-5"},
		{"point", hgHost, "--gen", replicagen.Name(5)},
		{"point", hgHost, "--accept-loss-after", "3"},
		{"list", hgHost, "other.example.com"},
	} {
		if code, out := fx.run(t, args...); code != 2 || !strings.Contains(out, "usage: carlos ops ha-generations") {
			t.Errorf("%q: exit %d: %q", args, code, out)
		}
	}
	if n, _ := fx.counts(); n != 0 {
		t.Fatalf("usage mistakes made %d requests", n)
	}
	if code, out := fx.run(t, "--help"); code != 0 || out != haGenUsage {
		t.Fatalf("--help: exit %d: %q", code, out)
	}
}

// The command tree routes each subcommand word to its own leaf; the
// branch with no word, or a word it does not name, is the fallback.
func TestHAGenerationsCommandTree(t *testing.T) {
	var n *clireg.Node
	for _, c := range Commands() {
		if c.Name == "ha-generations" {
			n = c
		}
	}
	if n == nil || n.Fallback == nil || n.Audience != clireg.BoxLocal {
		t.Fatalf("ops ha-generations node %+v", n)
	}
	var names []string
	for _, c := range n.Children {
		if c.Run == nil || c.Audience != clireg.BoxLocal {
			t.Errorf("%s: not a box-local leaf", c.Name)
		}
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"list", "verify", "point"}) {
		t.Fatalf("subcommands %v", names)
	}
}

// Whenever a box may have taken the host since, the advice never sends the
// operator straight to a second point: that would give up what the box wrote.
func TestHAGenerationsPointAdviceAllowsForAWakeSince(t *testing.T) {
	a := haGenArgs{host: hgHost, gen: "g-5"}
	const never = "do not point again: that would give up its new writes"
	if got := writeFailure(&lease.PointWriteError{Doc: "lock.json", Err: errors.New("reset")}, a, lease.PointResult{}); !strings.Contains(got, "whether it landed is unknown: reset") || !strings.Contains(got, never) {
		t.Errorf("a first write with no answer: %s", got)
	}
	if got := (haGenRun{}).refusal(&lease.PointRefusal{Reason: lease.PointLockChanged}, a, hgLoc); !strings.Contains(got, never) {
		t.Errorf("a lock that changed during verify: %s", got)
	}
	got := (haGenRun{}).refusal(&lease.PointRefusal{Reason: lease.PointNotReleased, Owner: "a box"}, a, hgLoc)
	for _, want := range []string{"If the host started, do not point it.", "If the lock now shows a release, point again.", "If the lock has not changed, the wake was refused before it took the lock"} {
		if !strings.Contains(got, want) {
			t.Errorf("an expired lock's refusal lacks %q: %s", want, got)
		}
	}
}
