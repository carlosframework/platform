package lease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/replicagen"
)

const (
	gsBucket = "data"
	gsLoc    = "instances/shop.example.com"
)

var (
	gsFrom = replicagen.Name(41) // the predecessor generation G
	gsTo   = replicagen.Name(42) // the generation the take starts
)

// ltxKey is the object key of an LTX file of generation gen under gsLoc,
// as litestream's S3 client writes it.
func ltxKey(gen string, level int, min, max uint64) string {
	return fmt.Sprintf("%s%04x/%s", replicagen.Prefix(gsLoc, gen), level, ltx.FormatFilename(ltx.TXID(min), ltx.TXID(max)))
}

// genHead is a head.json naming gen as the current generation of a take
// that copied from an earlier generation.
func genHead(gen string) lease.Head {
	return lease.Head{V: 1, Generation: gen, StartTXID: 7, Predecessor: replicagen.Name(30)}
}

// countingStore counts every request a VersionedStore makes, can rewrite
// listed sizes, and can intercept copies. It wraps the store in a named
// field, not an embedded one, so every interface method is written out
// here and counted: a method added to VersionedStore breaks this build
// instead of passing through uncounted. It implements no optional
// interface (VersionRangeOpener, FilePutIfAbsent), so a caller probing
// for one falls back to a counted method.
type countingStore struct {
	vs          lease.VersionedStore
	mu          sync.Mutex
	lists       int
	copies      int
	other       int
	inFlight    int
	maxInFlight int
	sizes       map[string]int64                                          // key -> listed size override
	onCopy      func(ctx context.Context, key string, inFlight int) error // runs before the copy; an error fails it
}

func newCounting(vs lease.VersionedStore) *countingStore { return &countingStore{vs: vs} }

var _ lease.VersionedStore = (*countingStore)(nil)

func (c *countingStore) ListVersions(ctx context.Context, bucket, prefix string) ([]lease.ObjectVersion, error) {
	c.mu.Lock()
	c.lists++
	c.mu.Unlock()
	vs, err := c.vs.ListVersions(ctx, bucket, prefix)
	for i := range vs {
		if s, ok := c.sizes[vs[i].Key]; ok {
			vs[i].Size = s
		}
	}
	return vs, err
}

func (c *countingStore) CopyVersion(ctx context.Context, srcBucket, srcKey, srcVersionID, dstBucket, dstKey string, createOnly bool) (string, string, error) {
	c.mu.Lock()
	c.copies++
	c.inFlight++
	if c.inFlight > c.maxInFlight {
		c.maxInFlight = c.inFlight
	}
	n := c.inFlight
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.inFlight--
		c.mu.Unlock()
	}()
	if c.onCopy != nil {
		if err := c.onCopy(ctx, srcKey, n); err != nil {
			return "", "", err
		}
	}
	return c.vs.CopyVersion(ctx, srcBucket, srcKey, srcVersionID, dstBucket, dstKey, createOnly)
}

func (c *countingStore) count(p *int) {
	c.mu.Lock()
	*p++
	c.mu.Unlock()
}

func (c *countingStore) OpenVersion(ctx context.Context, bucket, key, versionID string) (io.ReadCloser, error) {
	c.count(&c.other)
	return c.vs.OpenVersion(ctx, bucket, key, versionID)
}

func (c *countingStore) GetVersion(ctx context.Context, bucket, key, versionID string) ([]byte, error) {
	c.count(&c.other)
	return c.vs.GetVersion(ctx, bucket, key, versionID)
}

func (c *countingStore) DeleteVersion(ctx context.Context, bucket, key, versionID string) error {
	c.count(&c.other)
	return c.vs.DeleteVersion(ctx, bucket, key, versionID)
}

func (c *countingStore) PutIfAbsent(ctx context.Context, bucket, key string, body []byte) (string, error) {
	c.count(&c.other)
	return c.vs.PutIfAbsent(ctx, bucket, key, body)
}

func (c *countingStore) snapshot() (lists, copies, other int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lists, c.copies, c.other
}

func newGenBucket() *leasetest.VersionedBucket {
	m := leasetest.NewVersionedBucket()
	m.AddBucket(gsBucket)
	return m
}

type ltxSpec struct {
	level    int
	min, max uint64
}

// putLTX writes one object per spec into generation gen, body "<key>".
func putLTX(m *leasetest.VersionedBucket, gen string, files ...ltxSpec) {
	for _, f := range files {
		k := ltxKey(gen, f.level, f.min, f.max)
		m.Put(gsBucket, k, []byte("body of "+k))
	}
}

func planPositions(p lease.StartPlan) []string {
	var out []string
	for _, f := range p.Files {
		out = append(out, fmt.Sprintf("L%d[%d..%d]", f.Level, f.Min, f.Max))
	}
	return out
}

func wantPlan(t *testing.T, p lease.StartPlan, from string, T uint64, positions ...string) {
	t.Helper()
	if p.From != from || p.T != T || p.Empty {
		t.Fatalf("plan From=%q T=%d Empty=%v, want From=%q T=%d", p.From, p.T, p.Empty, from, T)
	}
	if got := strings.Join(planPositions(p), " "); got != strings.Join(positions, " ") {
		t.Fatalf("plan files %s, want %s", got, strings.Join(positions, " "))
	}
}

func wantRefusal(t *testing.T, err error, reason string) {
	t.Helper()
	var r *lease.StartRefusal
	if !errors.As(err, &r) {
		t.Fatalf("err = %v, want a *StartRefusal %q", err, reason)
	}
	if r.Reason != reason {
		t.Fatalf("refusal reason %q, want %q (err %v)", r.Reason, reason, err)
	}
}

// A snapshot that ran ahead of the uploaded L0 is not copied: the plan
// ends at the newest L0 from the older snapshot (spec §4 step 4).
func TestPlanStartSkipsSnapshotAboveL0(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 9}, ltxSpec{9, 1, 12}, ltxSpec{0, 10, 10})
	cs := newCounting(m)
	p, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantPlan(t, p, gsFrom, 10, "L9[1..9]", "L0[10..10]")
	for _, f := range p.Files {
		if f.Key != ltxKey(gsFrom, f.Level, f.Min, f.Max) || f.VersionID != m.LatestID(gsBucket, f.Key) || f.Size == 0 {
			t.Fatalf("planned file %+v does not name the listed current version", f)
		}
	}
}

// A drain release leaves one snapshot and one L0 at the same TXID; both
// are copied, by exact version, under the new generation.
func TestPlanStartDrainRelease(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 20}, ltxSpec{0, 20, 20})
	cs := newCounting(m)
	ctx := context.Background()
	p, err := lease.PlanStart(ctx, cs, gsBucket, gsLoc, genHead(gsFrom), true, 20)
	if err != nil {
		t.Fatal(err)
	}
	wantPlan(t, p, gsFrom, 20, "L9[1..20]", "L0[20..20]")
	if err := lease.CopyStart(ctx, cs, gsBucket, gsLoc, p, gsTo); err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Files {
		got, ok := m.Current(gsBucket, ltxKey(gsTo, f.Level, f.Min, f.Max))
		if !ok || string(got) != "body of "+f.Key {
			t.Fatalf("copy of %s = %q, %v", f.Key, got, ok)
		}
	}
	if lists, copies, other := cs.snapshot(); lists != 1 || copies != 2 || other != 0 {
		t.Fatalf("requests: %d lists, %d copies, %d other; want 1, 2, 0", lists, copies, other)
	}
}

// The root generation's LTX files sit directly under the location, next
// to lock.json, head.json, files/ and the g- subtrees, none of which is a
// root LTX file. Only current versions count.
func TestPlanStartRootSkipsEverythingButItsLTX(t *testing.T) {
	m := newGenBucket()
	putLTX(m, replicagen.Root, ltxSpec{9, 1, 5}, ltxSpec{0, 6, 6}, ltxSpec{0, 7, 7})
	m.Put(gsBucket, ltxKey(replicagen.Root, 0, 7, 7), []byte("rewritten")) // the current version wins
	putLTX(m, replicagen.Root, ltxSpec{0, 8, 8})
	m.BareDelete(gsBucket, ltxKey(replicagen.Root, 0, 8, 8)) // deleted: not current
	putLTX(m, gsFrom, ltxSpec{9, 1, 30}, ltxSpec{0, 31, 31}) // another generation's tree
	for _, k := range []string{"lock.json", "head.json", "files/0/a.bin", "0000/notltx.txt", "zzzz/0000000000000009-0000000000000009.ltx",
		"000a/0000000000000001-0000000000000009.ltx", "0000/sub/0000000000000009-0000000000000009.ltx"} {
		m.Put(gsBucket, gsLoc+"/"+k, []byte("x"))
	}
	p, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, lease.Head{}, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantPlan(t, p, replicagen.Root, 7, "L9[1..5]", "L0[6..6]", "L0[7..7]")
	if k := ltxKey(replicagen.Root, 0, 7, 7); p.Files[2].VersionID != m.LatestID(gsBucket, k) {
		t.Fatalf("planned %s@%s, want the current version %s", k, p.Files[2].VersionID, m.LatestID(gsBucket, k))
	}
}

// A compacted file reaching T ends the plan; the L0 ending at T is still
// copied, so Litestream's replica position starts at T.
func TestPlanStartAddsTheL0EndingAtT(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 4}, ltxSpec{1, 5, 8}, ltxSpec{0, 5, 5}, ltxSpec{0, 6, 6}, ltxSpec{0, 7, 7}, ltxSpec{0, 8, 8})
	p, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, genHead(gsFrom), true, 8)
	if err != nil {
		t.Fatal(err)
	}
	wantPlan(t, p, gsFrom, 8, "L9[1..4]", "L1[5..8]", "L0[8..8]")
}

func TestPlanStartRefusesNoL0(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 5}, ltxSpec{1, 6, 9})
	cs := newCounting(m)
	_, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	wantRefusal(t, err, "no_l0")
	if _, copies, _ := cs.snapshot(); copies != 0 {
		t.Fatalf("%d copies on a refusal", copies)
	}
}

// A gap at L0 below T that no snapshot or compaction covers: no plan over
// files at most T reaches T.
func TestPlanStartRefusesNoPlanToL0(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{0, 1, 3}, ltxSpec{0, 8, 9}, ltxSpec{9, 1, 10}) // the L9 is above T
	cs := newCounting(m)
	_, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	wantRefusal(t, err, "no_plan_to_l0")
	if _, copies, _ := cs.snapshot(); copies != 0 {
		t.Fatalf("%d copies on a refusal", copies)
	}
}

func TestPlanStartRefusesCleanMarkerAboveL0(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 20}, ltxSpec{0, 20, 20})
	cs := newCounting(m)
	_, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, genHead(gsFrom), true, 21)
	wantRefusal(t, err, "clean_marker_above_l0")
	if _, copies, _ := cs.snapshot(); copies != 0 {
		t.Fatalf("%d copies on a refusal", copies)
	}
}

// The size comes from the listing: no planned file over 5 GiB is copied,
// and no copy starts at all.
func TestPlanStartRefusesFileOver5GiB(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 20}, ltxSpec{0, 20, 20})
	cs := newCounting(m)
	cs.sizes = map[string]int64{ltxKey(gsFrom, 9, 1, 20): 5<<30 + 1}
	_, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	wantRefusal(t, err, "file_over_5gib")
	cs.sizes = map[string]int64{ltxKey(gsFrom, 9, 1, 20): 5 << 30} // exactly the limit copies
	if _, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, genHead(gsFrom), true, 0); err != nil {
		t.Fatalf("a file of exactly 5 GiB: %v", err)
	}
	if _, copies, _ := cs.snapshot(); copies != 0 {
		t.Fatalf("%d copies", copies)
	}
}

// A listing that fails part-way fails the take with an error, never a
// refusal and never a plan over what it got.
func TestPlanStartFailsOnAFailedPage(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 20}, ltxSpec{0, 20, 20}, ltxSpec{0, 21, 21})
	m.PageSize, m.FailListAfterPages = 2, 1
	cs := newCounting(m)
	_, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	var r *lease.StartRefusal
	if err == nil || errors.As(err, &r) {
		t.Fatalf("err = %v, want a listing error that is not a refusal", err)
	}
	if _, copies, _ := cs.snapshot(); copies != 0 {
		t.Fatalf("%d copies", copies)
	}
}

// An empty first generation whose box died before its first upload starts
// another empty generation instead of refusing (spec §4 step 0).
func TestPlanStartEmptyFirstGeneration(t *testing.T) {
	m := newGenBucket()
	m.Put(gsBucket, gsLoc+"/lock.json", []byte("{}"))
	m.Put(gsBucket, gsLoc+"/head.json", []byte("{}"))
	first := lease.Head{V: 1, Generation: gsFrom}
	cs := newCounting(m)
	ctx := context.Background()
	p, err := lease.PlanStart(ctx, cs, gsBucket, gsLoc, first, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Empty || p.From != gsFrom || p.T != 0 || len(p.Files) != 0 {
		t.Fatalf("plan = %+v, want an empty start from %s", p, gsFrom)
	}
	if err := lease.CopyStart(ctx, cs, gsBucket, gsLoc, p, gsTo); err != nil {
		t.Fatal(err)
	}
	if _, copies, _ := cs.snapshot(); copies != 0 {
		t.Fatalf("%d copies for an empty start", copies)
	}

	// Not a first generation, or holding LTX files: never Empty.
	for name, h := range map[string]lease.Head{
		"start_txid":  {V: 1, Generation: gsFrom, StartTXID: 3},
		"predecessor": {V: 1, Generation: gsFrom, Predecessor: replicagen.Root},
	} {
		if _, err := lease.PlanStart(ctx, m, gsBucket, gsLoc, h, true, 0); err == nil {
			t.Fatalf("%s: an empty generation that is not a first one did not refuse", name)
		} else {
			wantRefusal(t, err, "no_l0")
		}
	}
	putLTX(m, gsFrom, ltxSpec{9, 1, 5})
	_, err = lease.PlanStart(ctx, m, gsBucket, gsLoc, first, true, 0)
	wantRefusal(t, err, "no_l0")
}

func TestPlanStartRefusesAnInvalidHeadGeneration(t *testing.T) {
	m := newGenBucket()
	for _, gen := range []string{"g-42", replicagen.Root, "", "g-00000000000000000041/x"} {
		h := lease.Head{V: 1, Generation: gen}
		if _, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, h, true, 0); err == nil {
			t.Fatalf("head generation %q planned", gen)
		}
	}
}

// requestLog records each request's method, path and copy source.
type requestLog struct {
	mu   sync.Mutex
	reqs []string
}

func (l *requestLog) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.reqs = append(l.reqs, r.Method+" "+r.URL.RequestURI()+" src="+r.Header.Get("x-amz-copy-source"))
		l.mu.Unlock()
		h.ServeHTTP(w, r)
	})
}

// G3: a write into G after the listing never changes the new generation.
// The source is overwritten between the listing and the copy, over the S3
// wire, and every CopyObject names the listed version.
func TestCopyStartIsImmuneToALaterOverwrite(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 20}, ltxSpec{0, 20, 20})
	handler, _ := leasetest.NewS3Server(m, gsBucket)
	var log requestLog
	srv := httptest.NewServer(log.wrap(handler))
	t.Cleanup(srv.Close)
	st := lease.NewVersionedS3WithClients(map[string]*awss3.Client{gsBucket: wireClient(t, srv.URL)})
	ctx := context.Background()

	p, err := lease.PlanStart(ctx, st, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantPlan(t, p, gsFrom, 20, "L9[1..20]", "L0[20..20]")
	listed := map[string][]byte{}
	for _, f := range p.Files {
		body, _ := m.Current(gsBucket, f.Key)
		listed[f.Key] = body
		m.Put(gsBucket, f.Key, []byte("a late write into G")) // after the listing, before the copy
	}
	if err := lease.CopyStart(ctx, st, gsBucket, gsLoc, p, gsTo); err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Files {
		got, ok := m.Current(gsBucket, ltxKey(gsTo, f.Level, f.Min, f.Max))
		if !ok || string(got) != string(listed[f.Key]) {
			t.Fatalf("g-N copy of %s = %q, want the listed version's %q", f.Key, got, listed[f.Key])
		}
	}
	want := map[string]string{} // bucket/key -> listed version id
	for _, f := range p.Files {
		want[gsBucket+"/"+f.Key] = f.VersionID
	}
	copies := 0
	for _, r := range log.reqs {
		_, src, _ := strings.Cut(r, " src=")
		if src == "" {
			continue
		}
		copies++
		path, rawQ, _ := strings.Cut(strings.TrimPrefix(src, "/"), "?")
		key, _ := url.PathUnescape(path)
		q, _ := url.ParseQuery(rawQ)
		if id, ok := want[key]; !ok || q.Get("versionId") != id {
			t.Fatalf("CopyObject %q does not name a listed version id", r)
		}
		delete(want, key)
	}
	if copies != len(p.Files) {
		t.Fatalf("%d CopyObject requests, want %d; log %v", copies, len(p.Files), log.reqs)
	}
}

// A plan of k files costs one listing page and k copies, nothing else.
func TestCopyStartCountsRequests(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 10}, ltxSpec{1, 11, 14}, ltxSpec{0, 11, 11}, ltxSpec{0, 12, 12},
		ltxSpec{0, 13, 13}, ltxSpec{0, 14, 14}, ltxSpec{0, 15, 15}, ltxSpec{0, 16, 16})
	cs := newCounting(m)
	ctx := context.Background()
	p, err := lease.PlanStart(ctx, cs, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantPlan(t, p, gsFrom, 16, "L9[1..10]", "L1[11..14]", "L0[15..15]", "L0[16..16]")
	if err := lease.CopyStart(ctx, cs, gsBucket, gsLoc, p, gsTo); err != nil {
		t.Fatal(err)
	}
	if lists, copies, other := cs.snapshot(); lists != 1 || copies != len(p.Files) || other != 0 {
		t.Fatalf("requests: %d lists, %d copies, %d other; want 1, %d, 0", lists, copies, other, len(p.Files))
	}
}

// manyFiles is a plan of n files: one snapshot and n-1 L0 files.
func manyFiles(t *testing.T, m *leasetest.VersionedBucket, n int) lease.StartPlan {
	t.Helper()
	putLTX(m, gsFrom, ltxSpec{9, 1, 1})
	for i := 2; i <= n; i++ {
		putLTX(m, gsFrom, ltxSpec{0, uint64(i), uint64(i)})
	}
	p, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	if err != nil || len(p.Files) != n {
		t.Fatalf("plan of %d files: %d, %v", n, len(p.Files), err)
	}
	return p
}

// In a synctest bubble: once eight copies wait at the gate, synctest.Wait
// returns only when every goroutine is blocked, so a ninth copy, if one
// could start, has started by then.
func TestCopyStartRunsAtMostEightCopies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newGenBucket()
		p := manyFiles(t, m, 20)
		cs := newCounting(m)
		full := make(chan struct{})
		gate := make(chan struct{})
		var once sync.Once
		cs.onCopy = func(ctx context.Context, key string, inFlight int) error {
			if inFlight >= 8 {
				once.Do(func() { close(full) })
			}
			<-gate
			return nil
		}
		done := make(chan error, 1)
		go func() { done <- lease.CopyStart(context.Background(), cs, gsBucket, gsLoc, p, gsTo) }()
		<-full
		synctest.Wait()
		if _, copies, _ := cs.snapshot(); copies != 8 {
			t.Errorf("%d copies started with eight waiting, want 8", copies)
		}
		close(gate)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if _, copies, _ := cs.snapshot(); copies != 20 || cs.maxInFlight != 8 {
			t.Fatalf("%d copies, at most %d at once; want 20, 8", copies, cs.maxInFlight)
		}
	})
}

func TestCopyStartReturnsTheFirstErrorAndCancelsTheRest(t *testing.T) {
	m := newGenBucket()
	p := manyFiles(t, m, 20)
	cs := newCounting(m)
	boom := errors.New("injected copy failure")
	first := p.Files[0].Key
	cs.onCopy = func(ctx context.Context, key string, _ int) error {
		if key == first {
			return boom
		}
		<-ctx.Done() // every other copy waits until the failure cancels it
		return ctx.Err()
	}
	err := lease.CopyStart(context.Background(), cs, gsBucket, gsLoc, p, gsTo)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the injected failure", err)
	}
	if _, copies, _ := cs.snapshot(); copies > 8 {
		t.Fatalf("%d copies started after the first failure cancelled the rest", copies)
	}
}

func TestCopyStartRefusesABadDestination(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 20}, ltxSpec{0, 20, 20})
	p, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	cs := newCounting(m)
	for _, to := range []string{replicagen.Root, "g-42", "", gsFrom} {
		if err := lease.CopyStart(context.Background(), cs, gsBucket, gsLoc, p, to); err == nil {
			t.Fatalf("copied into %q", to)
		}
	}
	if _, copies, _ := cs.snapshot(); copies != 0 {
		t.Fatalf("%d copies", copies)
	}
}

// No head.json and no root LTX file, with no g-* subtree: a replica that
// never uploaded. The start is Empty from the root (a fresh boot, as an
// empty replica boots fresh today), unless a clean marker records a TXID.
func TestPlanStartHeadAbsentEmptyRootStartsFresh(t *testing.T) {
	m := newGenBucket()
	for _, k := range []string{"lock.json", "files/0/manifest.json", "0000/notltx.txt", "generations/x", "generations/zz/wal/00000001_00000000.wal.lz4"} {
		m.Put(gsBucket, gsLoc+"/"+k, []byte("x"))
	}
	cs := newCounting(m)
	ctx := context.Background()
	p, err := lease.PlanStart(ctx, cs, gsBucket, gsLoc, lease.Head{}, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Empty || p.From != replicagen.Root || p.T != 0 || len(p.Files) != 0 {
		t.Fatalf("plan = %+v, want an empty start from the root", p)
	}
	if lists, copies, other := cs.snapshot(); lists != 1 || copies != 0 || other != 0 {
		t.Fatalf("requests: %d lists, %d copies, %d other; want one list", lists, copies, other)
	}
	_, err = lease.PlanStart(ctx, m, gsBucket, gsLoc, lease.Head{}, false, 9)
	wantRefusal(t, err, "clean_marker_above_l0")
	// A root with no L0 but other LTX files is not empty: refused as before.
	putLTX(m, replicagen.Root, ltxSpec{9, 1, 5})
	_, err = lease.PlanStart(ctx, m, gsBucket, gsLoc, lease.Head{}, false, 0)
	wantRefusal(t, err, "no_l0")
}

// No head.json and no root LTX file, but litestream v0.3 backup files at
// the root (a snapshot or a WAL segment under generations/<id>/): the
// location held a backup that an empty successor generation cannot prove
// absent (#2053). Refused, nothing copied. The unrelated objects above,
// "generations/x" among them, still start fresh.
func TestPlanStartRefusesAnEmptyStartOverAV3Backup(t *testing.T) {
	for name, key := range map[string]string{
		"a v0.3 WAL segment": "generations/0123456789abcdef/wal/00000001_00000000.wal.lz4",
		"a v0.3 snapshot":    "generations/0123456789abcdef/snapshots/00000001.snapshot.lz4",
	} {
		t.Run(name, func(t *testing.T) {
			m := newGenBucket()
			m.Put(gsBucket, gsLoc+"/lock.json", []byte("x"))
			m.Put(gsBucket, gsLoc+"/"+key, []byte("x"))
			cs := newCounting(m)
			_, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, lease.Head{}, false, 0)
			wantRefusal(t, err, "v03_backup")
			if lists, copies, other := cs.snapshot(); lists != 1 || copies != 0 || other != 0 {
				t.Fatalf("requests: %d lists, %d copies, %d other; want one list", lists, copies, other)
			}
		})
	}
}

// No head.json and no root LTX file, but a g-* subtree under the location
// (current objects, or only old versions or delete markers): head.json is
// missing from a generations host. Refused, nothing copied.
func TestPlanStartRefusesHeadMissing(t *testing.T) {
	for name, seed := range map[string]func(m *leasetest.VersionedBucket){
		"a current generation": func(m *leasetest.VersionedBucket) {
			putLTX(m, gsFrom, ltxSpec{9, 1, 30}, ltxSpec{0, 31, 31})
		},
		"a deleted generation": func(m *leasetest.VersionedBucket) {
			putLTX(m, gsFrom, ltxSpec{0, 1, 1})
			m.BareDelete(gsBucket, ltxKey(gsFrom, 0, 1, 1))
		},
		"a stray object in a g- directory": func(m *leasetest.VersionedBucket) {
			m.Put(gsBucket, gsLoc+"/g-x/anything", []byte("x"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newGenBucket()
			m.Put(gsBucket, gsLoc+"/lock.json", []byte("{}"))
			seed(m)
			cs := newCounting(m)
			_, err := lease.PlanStart(context.Background(), cs, gsBucket, gsLoc, lease.Head{}, false, 0)
			wantRefusal(t, err, "head_missing")
			if _, copies, _ := cs.snapshot(); copies != 0 {
				t.Fatalf("%d copies on a refusal", copies)
			}
		})
	}
	// With root LTX files the root is planned as before, g- subtrees or not
	// (TestPlanStartRootSkipsEverythingButItsLTX).
}

// ltxAt is a file of min to max with every page, that its box made at made.
func ltxAt(t *testing.T, min, max uint64, made time.Time) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc, err := ltx.NewEncoder(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodeHeader(ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: 4096, Commit: 1,
		MinTXID: ltx.TXID(min), MaxTXID: ltx.TXID(max), Timestamp: made.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := enc.EncodePage(ltx.PageHeader{Pgno: 1}, make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The first start in generations copies from the root, where any number of
// boxes wrote. A lost box's snapshot can hide the next one's uploads there,
// and nothing judges what the new generation holds later, so nothing is
// copied. A generation has one writer, and is not read.
func TestPlanStartRefusesHiddenFilesAtTheRoot(t *testing.T) {
	day := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	type file struct {
		ltxSpec
		made time.Duration // after day
	}
	lost := []file{{ltxSpec{0, 1, 40}, 0}, {ltxSpec{9, 1, 50}, time.Hour}}
	next := append(slices.Clone(lost), file{ltxSpec{0, 41, 50}, 2 * time.Hour}, file{ltxSpec{0, 51, 51}, 2*time.Hour + 1})
	own := append(slices.Clone(lost), file{ltxSpec{0, 41, 50}, time.Hour - time.Minute}, file{ltxSpec{0, 51, 51}, 2 * time.Hour})
	for _, tc := range []struct {
		name  string
		gen   string
		files []file
		spoil string // a key whose body is no backup file
		fails bool   // the store
		want  string
		opens int

		leftOut uint64
	}{
		{name: "the next box's uploads are under the lost box's snapshot", files: next, want: lease.RefuseHiddenFiles, opens: 2},
		{name: "the snapshot's own box uploaded them late", files: own, opens: 2},
		{name: "a file under it can't be read as one", files: next, spoil: ltxKey(replicagen.Root, 0, 41, 50), want: lease.RefuseHiddenFiles, opens: 2},
		{name: "the store doesn't answer", files: next, fails: true, want: "error", opens: 1},
		// It isn't read, and what it holds above the end is said to be left out.
		{name: "a start below the snapshot", files: append(slices.Clone(lost), file{ltxSpec{0, 41, 45}, 2 * time.Hour}), leftOut: 50},
		{name: "a generation", gen: gsFrom, files: next},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.gen == "" {
				tc.gen = replicagen.Root
			}
			m := newGenBucket()
			for _, f := range tc.files {
				k := ltxKey(tc.gen, f.level, f.min, f.max)
				body := ltxAt(t, f.min, f.max, day.Add(f.made))
				if k == tc.spoil {
					body = make([]byte, 4096)
				}
				m.Put(gsBucket, k, body)
			}
			vs := &openCounter{VersionedStore: m, fails: tc.fails}
			head, found := lease.Head{}, false
			if tc.gen != replicagen.Root {
				head, found = genHead(tc.gen), true
			}
			p, err := lease.PlanStart(t.Context(), vs, gsBucket, gsLoc, head, found, 0)
			var r *lease.StartRefusal
			switch {
			case tc.want == "error":
				if err == nil || errors.As(err, &r) || errors.Is(err, lease.ErrNoRestorableBackup) {
					t.Errorf("err = %v, want one that asks again", err)
				}
			case tc.want != "":
				wantRefusal(t, err, tc.want)
				if !errors.Is(err, lease.ErrNoRestorableBackup) || len(p.Files) > 0 {
					t.Errorf("%v, with %d files planned", err, len(p.Files))
				}
			case err != nil:
				t.Error(err)
			}
			if p.LeftOut != tc.leftOut {
				t.Errorf("left out up to %d, want %d", p.LeftOut, tc.leftOut)
			}
			if vs.opens != tc.opens {
				t.Errorf("%d files opened, want %d", vs.opens, tc.opens)
			}
		})
	}
}

// openCounter counts the exact versions opened.
type openCounter struct {
	lease.VersionedStore
	mu    sync.Mutex
	opens int
	fails bool
}

func (c *openCounter) OpenVersion(ctx context.Context, bucket, key, id string) (io.ReadCloser, error) {
	c.mu.Lock()
	c.opens++
	c.mu.Unlock()
	if id == "" {
		return nil, errors.New("opened without a version")
	}
	if c.fails {
		return nil, errors.New("503")
	}
	return c.VersionedStore.OpenVersion(ctx, bucket, key, id)
}
