package lease_test

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// The take (spec 2026-11-12 region HA storage generations, §4 steps 0-5)
// and the generation writer (§5.1), over the versioned S3 fake through
// the real clients: the lock, head.json, the copies and Litestream's own.

var (
	selfA = hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"}
	selfB = hafresh.Self{Ref: "b", IID: "i-b", Account: "111122223333", Region: "eu-west-1"}
)

// sentReq is one write request that reached the server: a PUT (a copy
// included), a DELETE, or one object of a POST ?delete.
type sentReq struct{ phase, method, key string }

// rawReq is one request the proxy served, of any method: the method
// (COPY for a PUT with x-amz-copy-source), key, raw query and status.
type rawReq struct {
	phase, method, key, query string
	status                    int
}

// genFixture is a versioned bucket behind a recording proxy. hook, when
// set, sees every request before the server does and may hold it; the
// func it returns, if any, runs once the server has answered, with the
// answer's status.
type genFixture struct {
	m                   *leasetest.VersionedBucket
	bucket, loc, region string
	st                  release.Store
	vs                  lease.VersionedStore

	mu    sync.Mutex
	sent  []sentReq
	raw   []rawReq
	phase string
	hook  func(r *http.Request, keys []string) (done func(status int))
}

// newGenFixture builds the fixture; each configure runs on the bucket
// before the server starts.
func newGenFixture(t *testing.T, configure ...func(*leasetest.VersionedBucket)) *genFixture {
	t.Helper()
	fx := &genFixture{m: leasetest.NewVersionedBucket(), bucket: "data", loc: "instances/w.example.com", region: "test-region"}
	fx.m.AddBucket(fx.bucket)
	for _, c := range configure {
		c(fx.m)
	}
	inner, _ := leasetest.NewS3Server(fx.m)
	// Match region-host's data-bucket version grants (#478) on the wire,
	// including the operator and retirement requests using this fixture.
	ltxSource := regexp.MustCompile(`^data/instances/[^/]+/(g-[0-9]{20}/)?[0-9a-f]{4}/[0-9a-f]{16}-[0-9a-f]{16}\.ltx$`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Has("versions") {
			if prefix := q.Get("prefix"); !strings.HasPrefix(prefix, "instances/") || !strings.HasSuffix(prefix, "/") || prefix == "instances/" {
				t.Errorf("version listing outside instances/*/: %q", prefix)
			}
		}
		if src := r.Header.Get("x-amz-copy-source"); src != "" {
			u, err := url.Parse(src)
			if err != nil || !ltxSource.MatchString(u.Path) || u.Query().Get("versionId") == "" {
				t.Errorf("expected a versioned replica LTX copy source, got %q", src)
			}
		}
		key, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/"+fx.bucket+"/"))
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return // the body never arrived: nothing to apply
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				keys := deleteObjectKeys(body)
				fx.record(r, keys)
				fx.serve(w, r, inner, keys)
				return
			}
		}
		fx.record(r, []string{key})
		fx.serve(w, r, inner, []string{key})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	var err error
	if fx.st, err = lease.NewFilesStore(ctx, fx.bucket, fx.region); err != nil {
		t.Fatal(err)
	}
	if fx.vs, err = lease.NewVersionedS3(ctx, map[string]string{fx.bucket: fx.region}); err != nil {
		t.Fatal(err)
	}
	return fx
}

func (fx *genFixture) record(r *http.Request, keys []string) {
	method := r.Method
	switch method {
	case http.MethodGet, http.MethodHead:
		return
	case http.MethodPost:
		method = http.MethodDelete
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	for _, k := range keys {
		fx.sent = append(fx.sent, sentReq{phase: fx.phase, method: method, key: k})
	}
}

// statusWriter remembers the status a handler answered with.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (fx *genFixture) serve(w http.ResponseWriter, r *http.Request, inner http.Handler, keys []string) {
	fx.mu.Lock()
	hook, phase := fx.hook, fx.phase
	fx.mu.Unlock()
	var done func(int)
	if hook != nil {
		done = hook(r, keys)
	}
	sw := &statusWriter{ResponseWriter: w}
	inner.ServeHTTP(sw, r)
	if sw.status == 0 {
		sw.status = http.StatusOK
	}
	method := r.Method
	if method == http.MethodPut && r.Header.Get("x-amz-copy-source") != "" {
		method = "COPY"
	}
	key, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/"+fx.bucket))
	fx.mu.Lock()
	fx.raw = append(fx.raw, rawReq{phase: phase, method: method, key: strings.TrimPrefix(key, "/"), query: r.URL.RawQuery, status: sw.status})
	fx.mu.Unlock()
	if done != nil {
		done(sw.status)
	}
}

// requests is every request served in phase, in the order answered, as
// "METHOD key?query" (the query only when there is one).
func (fx *genFixture) requests(phase string) []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	var out []string
	for _, r := range fx.raw {
		if r.phase != phase {
			continue
		}
		s := r.method + " " + r.key
		if r.query != "" {
			s += "?" + r.query
		}
		out = append(out, s)
	}
	return out
}

func (fx *genFixture) setHook(h func(r *http.Request, keys []string) (done func(status int))) {
	fx.mu.Lock()
	fx.hook = h
	fx.mu.Unlock()
}

func (fx *genFixture) setPhase(p string) {
	fx.mu.Lock()
	fx.phase = p
	fx.mu.Unlock()
}

// keys is every key written in phase (any phase when ""), in order and
// once each; putsOnly leaves deletes out.
func (fx *genFixture) keys(phase string, putsOnly bool) []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	var out []string
	for _, s := range fx.sent {
		if (phase == "" || s.phase == phase) && (!putsOnly || s.method == http.MethodPut) && !slices.Contains(out, s.key) {
			out = append(out, s.key)
		}
	}
	return out
}

// deletes is every key a DELETE or POST ?delete named in phase (any
// phase when "").
func (fx *genFixture) deletes(phase string) []string {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	var out []string
	for _, s := range fx.sent {
		if s.method == http.MethodDelete && (phase == "" || s.phase == phase) {
			out = append(out, s.key)
		}
	}
	return out
}

func deleteObjectKeys(body []byte) []string {
	var d struct {
		Objects []struct{ Key string } `xml:"Object"`
	}
	if err := xml.Unmarshal(body, &d); err != nil {
		return []string{"?delete (unreadable)"}
	}
	var out []string
	for _, o := range d.Objects {
		out = append(out, o.Key)
	}
	return out
}

// isControlKey reports a lock.json or head.json key: not replica data.
func isControlKey(keys []string) bool {
	for _, k := range keys {
		if strings.HasSuffix(k, "/lock.json") || strings.HasSuffix(k, "/head.json") {
			return true
		}
	}
	return false
}

func (fx *genFixture) acquire(t *testing.T, ttl time.Duration) *lease.Held {
	t.Helper()
	h, err := lease.AcquireHAOptsForTest(ctx, fx.bucket, fx.loc, fx.region, hafresh.Marker{V: 1, Lifetime: "L1"}, eligibleProofs(), ttl, genOn)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (fx *genFixture) head(t *testing.T) (lease.Head, string, bool) {
	t.Helper()
	h, etag, found, err := lease.ReadHead(ctx, fx.st, fx.loc)
	if err != nil {
		t.Fatal(err)
	}
	return h, etag, found
}

// current is every key under prefix that holds a current object.
func (fx *genFixture) current(t *testing.T, prefix string) []string {
	t.Helper()
	vs, err := fx.m.ListVersions(ctx, fx.bucket, prefix)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, v := range vs {
		if v.IsLatest && !v.DeleteMarker {
			out = append(out, v.Key)
		}
	}
	return out
}

// seed is a first holder on box a: a first wake into an empty generation,
// rows replicated into it, released clean (a successor takes at once). It
// returns the generation and the clean marker's TXID.
func (fx *genFixture) seed(t *testing.T, ttl time.Duration, rows int) (string, uint64) {
	t.Helper()
	return fx.seedSyncs(t, ttl, rows, 0)
}

// seedSyncs is seed with syncs more rows written after replication
// starts, each synced on its own: one more L0 file (one more version) each.
func (fx *genFixture) seedSyncs(t *testing.T, ttl time.Duration, rows, syncs int) (string, uint64) {
	t.Helper()
	h := fx.acquire(t, ttl)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{First: true, Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "seed.db")
	witnessExec(t, path, `PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`)
	for i := range rows {
		witnessExec(t, path, fmt.Sprintf(`INSERT INTO t (body) VALUES ('row-%d')`, i))
	}
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range syncs {
		witnessExec(t, path, fmt.Sprintf(`INSERT INTO t (body) VALUES ('sync-%d')`, i))
		if err := r.SyncAndWait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	txid, err := r.Finish(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: txid, FilesGen: "1:aa", At: time.Now().UTC().Truncate(time.Second), Clean: true}
	if err := r.ReleaseMarker(ctx, m); err != nil {
		t.Fatal(err)
	}
	return replicagen.Name(h.LockGeneration()), txid
}

// requireUnder fails for any key outside gen's prefix or with an empty
// path segment.
func requireUnder(t *testing.T, fx *genFixture, keys []string, gen string) {
	t.Helper()
	if len(keys) == 0 {
		t.Fatal("no keys to check")
	}
	for _, k := range keys {
		if !strings.HasPrefix(k, replicagen.Prefix(fx.loc, gen)) || strings.Contains(k, "//") {
			t.Errorf("%s: outside %s", k, replicagen.Prefix(fx.loc, gen))
		}
	}
}

// §4 step 0: a first wake creates head.json for an empty g-N, create-only,
// and boots fresh; the holder then writes only under g-N, at the keys
// Litestream's own client writes (g-N/0000/..., never g-N//).
func TestFirstWakeCreatesEmptyGeneration(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	h := fx.acquire(t, time.Minute)
	gen := replicagen.Name(h.LockGeneration())
	if h.GenName() != gen {
		t.Fatalf("fixture: lock generation %q, want %q", h.GenName(), gen)
	}
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{First: true, Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatal(err)
	}
	if !tk.Empty || tk.Generation != gen || tk.Predecessor != "" || tk.StartTXID != 0 {
		t.Fatalf("take %+v: want empty %s from nothing", tk, gen)
	}
	head, _, found := fx.head(t)
	if !found || head.Generation != gen || head.StartTXID != 0 || head.Predecessor != "" || len(head.History) != 0 ||
		head.CreatedBy.LockGeneration != h.LockGeneration() || head.CreatedBy.Box != "a" || head.CreatedBy.IID != "i-a" || head.CreatedBy.Lifetime != "L1" || head.CreatedBy.At.IsZero() {
		t.Fatalf("head %+v (found %v)", head, found)
	}
	fx.setPhase("switch")
	if err := tk.Switch(ctx); err != nil {
		t.Fatalf("switch of a first wake: %v", err)
	}
	if r := fx.requests("switch"); len(r) != 0 {
		t.Fatalf("the first wake's switch made requests: %v", r)
	}
	fx.setPhase("")
	path := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.RestoreTake(ctx, path, tk); err != nil || ok {
		t.Fatalf("restore of an empty generation: %v %v, want nothing restored", ok, err)
	}
	witnessExec(t, path, `PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`, `INSERT INTO t (body) VALUES ('row-0')`)
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var replica []string
	for _, k := range fx.keys("", false) {
		if !isControlKey([]string{k}) {
			replica = append(replica, k)
		}
	}
	requireUnder(t, fx, replica, gen)
	if !slices.ContainsFunc(replica, func(k string) bool { return strings.HasPrefix(k, replicagen.Prefix(fx.loc, gen)+"0000/") }) {
		t.Fatalf("no L0 write at %s0000/: %v", replicagen.Prefix(fx.loc, gen), replica)
	}
}

// §4 step 0 and §12: a box that dies before its first upload leaves an
// empty current generation; the next take starts another empty one
// instead of refusing, and so does the one after it.
func TestEmptyGenerationNextTakeStartsAfresh(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	h := fx.acquire(t, time.Minute)
	first, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{First: true, Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Release(ctx); err != nil { // dies before its first upload
		t.Fatal(err)
	}
	prev := first.Generation
	for i := range 2 {
		h := fx.acquire(t, time.Minute)
		tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L2"})
		if err != nil {
			t.Fatalf("take %d after an empty generation: %v", i, err)
		}
		gen := replicagen.Name(h.LockGeneration())
		if !tk.Empty || tk.Generation != gen || tk.Predecessor != "" || tk.StartTXID != 0 {
			t.Fatalf("take %d: %+v, want an empty %s", i, tk, gen)
		}
		path := filepath.Join(t.TempDir(), "w.example.com.db")
		if ok, err := lease.RestoreTake(ctx, path, tk); err != nil || ok {
			t.Fatalf("take %d restore: %v %v, want nothing restored", i, ok, err)
		}
		if err := tk.Switch(ctx); err != nil {
			t.Fatal(err)
		}
		head, _, _ := fx.head(t)
		if head.Generation != gen || head.Predecessor != "" || head.StartTXID != 0 || len(head.History) == 0 || head.History[0].Generation != prev {
			t.Fatalf("take %d head %+v: want empty %s after %s", i, head, gen, prev)
		}
		if got := fx.current(t, replicagen.Prefix(fx.loc, gen)); len(got) != 0 {
			t.Fatalf("take %d copied into an empty generation: %v", i, got)
		}
		if err := h.Release(ctx); err != nil {
			t.Fatal(err)
		}
		prev = gen
	}
}

// heldSwitch makes the next head.json PUT of phase "a" reach the server
// and wait there until release is called; arrived closes once it has.
func heldSwitch(fx *genFixture) (arrived <-chan struct{}, release func()) {
	in, out := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.setHook(func(r *http.Request, keys []string) func(int) {
		if r.Method != http.MethodPut || len(keys) != 1 || !strings.HasSuffix(keys[0], "/head.json") {
			return nil
		}
		fx.mu.Lock()
		phase := fx.phase
		fx.mu.Unlock()
		if phase != "a" {
			return nil
		}
		held := false
		once.Do(func() { held = true; close(in) })
		if held {
			<-out
		}
		return nil
	})
	return in, sync.OnceFunc(func() { close(out) })
}

// raceTakes is two takes from the same predecessor: A's (lock generation
// 2) switch PUT is in flight when it releases, and B (generation 3)
// takes over. lateFirst lets A's PUT land before B reads head.json.
func raceTakes(t *testing.T, lateFirst bool) (fx *genFixture, seedGen string, aTake, bTake *lease.Take, aErr error, bHeld *lease.Held) {
	t.Helper()
	const ttl = time.Minute
	haBox(t)
	fx = newGenFixture(t)
	seedGen, txid := fx.seed(t, ttl, 10)

	fx.setPhase("a")
	aHeld := fx.acquire(t, ttl)
	aTake, err := aHeld.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{CleanTXID: txid, Self: selfA, Lifetime: "L2"})
	if err != nil {
		t.Fatal(err)
	}
	if aTake.Predecessor != seedGen {
		t.Fatalf("A's take from %q, want %q", aTake.Predecessor, seedGen)
	}
	arrived, release := heldSwitch(fx)
	t.Cleanup(release)
	done := make(chan error, 1)
	go func() { done <- aTake.Switch(ctx) }()
	<-arrived
	if err := aHeld.Release(ctx); err != nil { // it never replicated: settled
		t.Fatal(err)
	}
	if lateFirst {
		release()
		aErr = <-done
	}

	boxB()
	fx.setPhase("b")
	bHeld = fx.acquire(t, ttl)
	bTake, err = bHeld.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L3"})
	if err != nil {
		t.Fatalf("B's take: %v", err)
	}
	if !lateFirst {
		release()
		aErr = <-done
	}
	return fx, seedGen, aTake, bTake, aErr, bHeld
}

// §4 step 5: two takes switch from the same ETag; the second gets 412,
// returns ErrHeadMoved, and deletes nothing: head names the first, and
// the loser's generation stays, unreferenced, for §8 to retire.
func TestTakeHeadRaceSecondSwitchGets412(t *testing.T) {
	fx, _, aTake, bTake, aErr, _ := raceTakes(t, false)
	if aErr != nil {
		t.Fatalf("A's switch, in flight first: %v", aErr)
	}
	copied := fx.current(t, replicagen.Prefix(fx.loc, bTake.Generation))
	if len(copied) == 0 {
		t.Fatal("fixture: B copied nothing")
	}
	headBefore, _, _ := fx.head(t)
	err := bTake.Switch(ctx)
	if !errors.Is(err, lease.ErrHeadMoved) {
		t.Fatalf("B's switch: %v, want ErrHeadMoved", err)
	}
	head, _, _ := fx.head(t)
	if head.Generation != aTake.Generation || head.CreatedBy != headBefore.CreatedBy {
		t.Fatalf("head names %s, want the first switch's %s", head.Generation, aTake.Generation)
	}
	if got := fx.current(t, replicagen.Prefix(fx.loc, bTake.Generation)); !slices.Equal(got, copied) {
		t.Fatalf("the loser's generation changed: %v, was %v", got, copied)
	}
	if d := append(fx.deletes("a"), fx.deletes("b")...); len(d) != 0 {
		t.Fatalf("a take deleted: %v", d)
	}
	if err := bTake.Switch(ctx); !errors.Is(err, lease.ErrHeadMoved) {
		t.Fatalf("B's second switch: %v, want ErrHeadMoved again", err)
	}
}

// §4: a late switch PUT from a holder that lost its lock lands before the
// successor reads head.json: the successor copies from that generation
// (its switch was real) and switches after it, with history intact.
func TestTakeLateSwitchBeforeSuccessorRead(t *testing.T) {
	fx, seedGen, aTake, bTake, aErr, _ := raceTakes(t, true)
	if aErr != nil {
		t.Fatalf("A's late switch: %v", aErr)
	}
	if bTake.Predecessor != aTake.Generation || bTake.StartTXID != aTake.StartTXID {
		t.Fatalf("B's take from %s at %d, want A's %s at %d", bTake.Predecessor, bTake.StartTXID, aTake.Generation, aTake.StartTXID)
	}
	for _, k := range fx.keys("b", true) {
		if isControlKey([]string{k}) {
			continue
		}
		if !strings.HasPrefix(k, replicagen.Prefix(fx.loc, bTake.Generation)) {
			t.Errorf("B wrote %s outside its generation", k)
		}
	}
	path := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.RestoreTake(ctx, path, bTake); err != nil || !ok {
		t.Fatalf("B restore: %v %v", ok, err)
	}
	if n := witnessCount(t, path, `body LIKE 'row-%'`); n != 10 {
		t.Fatalf("B restored %d rows, want 10", n)
	}
	if err := bTake.Switch(ctx); err != nil {
		t.Fatalf("B's switch: %v", err)
	}
	head, _, _ := fx.head(t)
	if head.Generation != bTake.Generation || head.Predecessor != aTake.Generation || head.StartTXID != bTake.StartTXID {
		t.Fatalf("head %+v: want %s after %s", head, bTake.Generation, aTake.Generation)
	}
	if len(head.History) != 2 || head.History[0].Generation != aTake.Generation || head.History[1].Generation != seedGen ||
		!head.History[0].EndedAt.Equal(head.CreatedBy.At) || head.History[0].StartTXID != aTake.StartTXID {
		t.Fatalf("history %+v: want %s ending at %s, then %s", head.History, aTake.Generation, head.CreatedBy.At, seedGen)
	}
}

// §4 step 5: the switch is written only with the lease healthy. A
// poisoned handle and a lost renewal both refuse, and head.json is left
// as it was.
func TestSwitchRefusesUnhealthyLease(t *testing.T) {
	for name, spoil := range map[string]func(h *lease.Held){
		"poisoned": func(h *lease.Held) { lease.PoisonForTest(h, errors.New("checkpoint failed")) },
		"lost":     lease.LoseHeldLeaseForTest,
	} {
		t.Run(name, func(t *testing.T) {
			haBox(t)
			fx := newGenFixture(t)
			fx.seed(t, time.Minute, 3)
			h := fx.acquire(t, time.Minute)
			tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L2"})
			if err != nil {
				t.Fatal(err)
			}
			body, _ := fx.m.Current(fx.bucket, fx.loc+"/head.json")
			spoil(h)
			if err := tk.Switch(ctx); err == nil {
				t.Fatal("switch on an unhealthy lease succeeded")
			}
			if after, _ := fx.m.Current(fx.bucket, fx.loc+"/head.json"); !bytes.Equal(after, body) {
				t.Fatalf("head.json changed: %s", after)
			}
		})
	}
}

// Before its switch a take's holder never replicates (it would write the
// root, or a generation head.json does not name); after it, Replicate
// writes only under g-N.
func TestReplicateBeforeSwitchRefuses(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	fx.seed(t, time.Minute, 3)
	fx.setPhase("take")
	h := fx.acquire(t, time.Minute)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L2"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.RestoreTake(ctx, path, tk); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	if _, err := h.Replicate(ctx, path, 0); !errors.Is(err, lease.ErrGenerationNotSwitched) {
		t.Fatalf("Replicate before the switch: %v, want ErrGenerationNotSwitched", err)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatalf("Replicate after the switch: %v", err)
	}
	witnessExec(t, path, `INSERT INTO t (body) VALUES ('after')`)
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var replica []string
	for _, k := range fx.keys("take", false) {
		if !isControlKey([]string{k}) {
			replica = append(replica, k)
		}
	}
	requireUnder(t, fx, replica, tk.Generation)
}

// §5.1: after Replicate returns (the Held is spent; the writer checks the
// renewer it carries), a write, a compaction, Litestream's L0 retention
// and the final sync all go to g-N and nowhere else. Retention is on: the
// expired L0 objects are gone (a delete marker is current).
func TestGenerationWriterRunsRetention(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	fx.seed(t, time.Minute, 3)
	fx.setPhase("take")
	h := fx.acquire(t, time.Minute)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L2"})
	if err != nil {
		t.Fatal(err)
	}
	var copies []string
	for _, k := range fx.keys("take", true) {
		if !isControlKey([]string{k}) {
			copies = append(copies, k)
		}
	}
	requireUnder(t, fx, copies, tk.Generation)
	path := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.RestoreTake(ctx, path, tk); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !lease.RetentionEnabledForTest(r) {
		t.Fatal("the generation writer's store has retention off")
	}
	if err := h.Err(); !errors.Is(err, lease.ErrSpent) {
		t.Fatalf("fixture: the Held after Replicate: %v, want spent", err)
	}
	awaitOpenPasses()
	for i := range 3 {
		witnessExec(t, path, fmt.Sprintf(`INSERT INTO t (body) VALUES ('w-%d')`, i))
		if err := r.SyncAndWait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := lease.CompactForTest(r, 1); err != nil {
		t.Fatalf("compaction: %v", err)
	}
	if err := lease.EnforceL0RetentionForTest(r); err != nil {
		t.Fatalf("L0 retention: %v", err)
	}
	deleted := fx.deletes("take")
	if len(deleted) == 0 {
		t.Fatal("L0 retention deleted nothing")
	}
	requireUnder(t, fx, deleted, tk.Generation)
	for _, k := range deleted {
		if _, ok := fx.m.Current(fx.bucket, k); ok {
			t.Errorf("%s: retention's delete left it current", k)
		}
		// Snapshot retention may run in the same window: Replicate's
		// first sync (replicate before start, #1290) readies the store
		// before the snapshot level's first pass, which now runs here
		// rather than a second later. Its deletes are inside the
		// generation too.
		g := replicagen.Prefix(fx.loc, tk.Generation)
		if !strings.HasPrefix(k, g+"0000/") && !strings.HasPrefix(k, g+"0009/") {
			t.Errorf("%s: L0 retention deleted outside L0", k)
		}
	}
	witnessExec(t, path, `INSERT INTO t (body) VALUES ('final')`)
	if _, err := r.Finish(ctx); err != nil {
		t.Fatalf("final sync: %v", err)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var replica []string
	for _, k := range fx.keys("take", false) {
		if !isControlKey([]string{k}) {
			replica = append(replica, k)
		}
	}
	requireUnder(t, fx, replica, tk.Generation)
	if !slices.ContainsFunc(replica, func(k string) bool { return strings.HasPrefix(k, replicagen.Prefix(fx.loc, tk.Generation)+"0001/") }) {
		t.Fatalf("no compaction write at %s0001/: %v", replicagen.Prefix(fx.loc, tk.Generation), replica)
	}
	c := filepath.Join(t.TempDir(), "c.db")
	if ok, err := lease.Restore(ctx, c, fx.bucket, fx.loc, fx.region); err != nil || !ok {
		t.Fatalf("restore through head.json: %v %v", ok, err)
	}
	if n := witnessCount(t, c, `body = 'final'`); n != 1 {
		t.Fatalf("restore holds the final row %d times, want 1", n)
	}
}

// §5.1: once the lease is lost the writer refuses: nothing more reaches
// the bucket.
func TestGenerationWriterRefusesOnceTheLeaseIsLost(t *testing.T) {
	haBox(t)
	t.Cleanup(lease.SetShutdownSyncTimeoutForTest(0)) // the abandon's final sync is refused: no retries
	fx := newGenFixture(t)
	h := fx.acquire(t, time.Minute)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{First: true, Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "w.example.com.db")
	witnessExec(t, path, `PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`, `INSERT INTO t (body) VALUES ('row-0')`)
	r, err := h.Replicate(ctx, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	awaitOpenPasses()
	lost := errors.New("renewal: AccessDenied")
	lease.LoseLeaseForTest(r, lost)
	fx.setPhase("lost")
	witnessExec(t, path, `INSERT INTO t (body) VALUES ('after')`)
	if err := r.SyncAndWait(ctx); !errors.Is(err, lost) {
		t.Fatalf("a sync after the lease was lost: %v, want the writer's refusal (%v)", err, lost)
	}
	if err := lease.CompactForTest(r, 1); !errors.Is(err, lost) {
		t.Fatalf("a compaction after the lease was lost: %v, want the writer's refusal (%v)", err, lost)
	}
	r.Abandon(ctx)
	for _, k := range fx.keys("lost", false) {
		if !isControlKey([]string{k}) {
			t.Errorf("written after the lease was lost: %s", k)
		}
	}
	_ = tk
}

// A generations lock never replicates to the root: without a take, or
// before its take switched, Replicate and Checkpoint refuse with
// ErrGenerationNotSwitched, nothing is written, and the release is
// settled (the successor takes at once). That holds for a lock that is in
// generations mode by stickiness too (the switch off over a generations
// marker).
func TestGenerationsLockNeverReplicatesToTheRoot(t *testing.T) {
	for name, opts := range map[string]lease.AcquireOptions{"switch on": genOn, "sticky, switch off": {}} {
		t.Run(name, func(t *testing.T) {
			haBox(t)
			fx := newGenFixture(t)
			if name != "switch on" {
				h := fx.acquire(t, time.Minute) // a generations lock, released settled
				if err := h.Release(ctx); err != nil {
					t.Fatal(err)
				}
			}
			fx.setPhase("held")
			h, err := lease.AcquireHAOptsForTest(ctx, fx.bucket, fx.loc, fx.region, hafresh.Marker{V: 1, Lifetime: "L1"}, eligibleProofs(), time.Minute, opts)
			if err != nil {
				t.Fatal(err)
			}
			if h.GenName() == "" {
				t.Fatal("fixture: not a generations lock")
			}
			path := filepath.Join(t.TempDir(), "w.example.com.db")
			witnessExec(t, path, `PRAGMA journal_mode=WAL`, `CREATE TABLE t (id INTEGER PRIMARY KEY, body TEXT)`, `INSERT INTO t (body) VALUES ('x')`)
			if _, err := h.Replicate(ctx, path, 0); !errors.Is(err, lease.ErrGenerationNotSwitched) {
				t.Fatalf("Replicate without a take: %v, want ErrGenerationNotSwitched", err)
			}
			if _, err := h.Checkpoint(ctx, path); !errors.Is(err, lease.ErrGenerationNotSwitched) {
				t.Fatalf("Checkpoint without a take: %v, want ErrGenerationNotSwitched", err)
			}
			for _, k := range fx.keys("held", false) {
				if !strings.HasSuffix(k, "/lock.json") {
					t.Errorf("written: %s", k)
				}
			}
			if err := h.Release(ctx); err != nil {
				t.Fatal(err)
			}
			body, _ := fx.m.Current(fx.bucket, fx.loc+"/lock.json")
			if v, err := hafresh.DecodeLock(body, ""); err != nil || v.Lock.Release == nil || !v.Lock.Release.Settled {
				t.Fatalf("release after the refusals: %+v %v, want settled", v.Lock.Release, err)
			}
		})
	}
}

// A take over a location with no head.json and an empty root (a replica
// that never uploaded, under a lock that is not a first wake) starts an
// empty generation and switches create-only, instead of refusing.
func TestTakeOverAnEmptyRootStartsFresh(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	h := fx.acquire(t, time.Minute)
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L1"})
	if err != nil {
		t.Fatalf("take over an empty root: %v", err)
	}
	if !tk.Empty || tk.Predecessor != "" || tk.StartTXID != 0 {
		t.Fatalf("take %+v: want an empty start", tk)
	}
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	head, _, found := fx.head(t)
	if !found || head.Generation != tk.Generation || head.Predecessor != "" || head.StartTXID != 0 ||
		len(head.History) != 1 || head.History[0].Generation != replicagen.Root {
		t.Fatalf("head %+v: want an empty %s after the root", head, tk.Generation)
	}
}

// The take's request budget (common rules): one GET of head.json, the
// ListObjectVersions pages of G, one CopyObject per planned file and one
// PUT of head.json; nothing else. A repeated Switch makes no request, and
// a take given the head it already read (HeadRead) reads none.
func TestTakeRequestBudget(t *testing.T) {
	const pageSize = 2
	haBox(t)
	fx := newGenFixture(t, func(m *leasetest.VersionedBucket) { m.PageSize = pageSize })
	seedGen, txid := fx.seedSyncs(t, time.Hour, 10, 4)
	headKey := fx.loc + "/head.json"
	headGet, headPut := "GET "+headKey+"?x-id=GetObject", "PUT "+headKey+"?x-id=PutObject"

	// budget checks one take's requests: the head GET when wantHeadGet,
	// then every listing page of from, then one COPY per object the copy
	// left under to, and nothing else.
	budget := func(t *testing.T, phase, from, to string, wantHeadGet bool) {
		t.Helper()
		reqs := fx.requests(phase)
		var gets, lists, copies, other []string
		for _, r := range reqs {
			switch {
			case r == headGet:
				gets = append(gets, r)
			case strings.HasPrefix(r, "GET ?") && strings.Contains(r, "versions"):
				lists = append(lists, r)
			case strings.HasPrefix(r, "COPY "+replicagen.Prefix(fx.loc, to)):
				copies = append(copies, r)
			default:
				other = append(other, r)
			}
		}
		if want := map[bool]int{true: 1, false: 0}[wantHeadGet]; len(gets) != want {
			t.Errorf("%d head.json GETs, want %d: %v", len(gets), want, reqs)
		}
		if wantHeadGet && (len(reqs) == 0 || reqs[0] != headGet) {
			t.Errorf("the take did not start with the head read: %v", reqs)
		}
		versions, err := fx.m.ListVersions(ctx, fx.bucket, replicagen.Prefix(fx.loc, from))
		if err != nil {
			t.Fatal(err)
		}
		if want := (len(versions) + pageSize - 1) / pageSize; len(lists) != want || want < 2 {
			t.Errorf("%d listing pages over %d versions, want %d (and at least 2): %v", len(lists), len(versions), want, lists)
		}
		planned := fx.current(t, replicagen.Prefix(fx.loc, to))
		if len(copies) != len(planned) || len(planned) == 0 {
			t.Errorf("%d copies for %d planned files: %v", len(copies), len(planned), copies)
		}
		if len(other) != 0 {
			t.Errorf("requests outside the budget: %v", other)
		}
	}
	switchBudget := func(t *testing.T, tk *lease.Take, phase string) {
		t.Helper()
		fx.setPhase(phase)
		if err := tk.Switch(ctx); err != nil {
			t.Fatal(err)
		}
		if r := fx.requests(phase); !slices.Equal(r, []string{headPut}) {
			t.Errorf("switch requests %v, want one head.json PUT", r)
		}
		fx.setPhase(phase + "-again")
		if err := tk.Switch(ctx); err != nil {
			t.Fatal(err)
		}
		if r := fx.requests(phase + "-again"); len(r) != 0 {
			t.Errorf("a repeated switch made requests: %v", r)
		}
	}

	h := fx.acquire(t, time.Hour)
	fx.setPhase("take")
	tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{CleanTXID: txid, Self: selfA, Lifetime: "L2"})
	if err != nil {
		t.Fatal(err)
	}
	budget(t, "take", seedGen, tk.Generation, true)
	switchBudget(t, tk, "switch")
	fx.setPhase("")
	if err := h.Release(ctx); err != nil { // never replicated: settled
		t.Fatal(err)
	}

	// A take given the head its caller read: no head GET, and its switch
	// is conditional on that read's ETag.
	head, etag, found := fx.head(t)
	h2 := fx.acquire(t, time.Hour)
	fx.setPhase("take2")
	tk2, err := h2.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L3", HeadRead: true, Head: head, HeadETag: etag, HeadFound: found})
	if err != nil {
		t.Fatal(err)
	}
	if tk2.Predecessor != tk.Generation {
		t.Fatalf("the second take copied from %s, want %s", tk2.Predecessor, tk.Generation)
	}
	budget(t, "take2", tk.Generation, tk2.Generation, false)
	switchBudget(t, tk2, "switch2")
	if got, _, _ := fx.head(t); got.Generation != tk2.Generation {
		t.Fatalf("head names %s, want %s", got.Generation, tk2.Generation)
	}
}

// lockView is the stored lock, decoded.
// clockAhead is a clock running ahead of time.Now by what set last gave
// it: a test moves past an expiry or a marker's opening instead of
// waiting for it.
type clockAhead struct{ by atomic.Int64 }

func (c *clockAhead) now() time.Time      { return time.Now().Add(time.Duration(c.by.Load())) }
func (c *clockAhead) set(d time.Duration) { c.by.Store(int64(d)) }

// boxClockAhead makes the box's clock (boxNow: the acquire table's now
// and a release marker's At) a clockAhead, for t.
func boxClockAhead(t *testing.T) *clockAhead {
	t.Helper()
	c := &clockAhead{}
	t.Cleanup(lease.SetBoxNowForTest(c.now))
	return c
}

func (fx *genFixture) lockView(t *testing.T) hafresh.View {
	t.Helper()
	body, ok := fx.m.Current(fx.bucket, fx.loc+"/lock.json")
	if !ok {
		t.Fatal("no lock.json")
	}
	v, err := hafresh.DecodeLock(body, `"e"`)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A release of a generations lock whose take never switched carries the
// bound that take enforced forward as the marker's min_txid, so a
// truncated replica (a clean marker at TXID T+50, a plan only to T) is
// refused by every later take, whether the take refused, never started,
// or the caller passed no bound at all. A switched take's release
// carries nothing.
func TestPreSwitchReleaseCarriesTheTakeBound(t *testing.T) {
	haBox(t)
	t.Run("truncated", func(t *testing.T) {
		fx := newGenFixture(t)
		_, txid := fx.seed(t, time.Minute, 3)
		v := fx.lockView(t)
		m := *v.Lock.Release
		m.TXID = txid + 50 // the replica's newest L0 is txid: truncated
		body, err := hafresh.MarkerBody(v.Lock.Generation, m)
		if err != nil {
			t.Fatal(err)
		}
		fx.m.Put(fx.bucket, fx.loc+"/lock.json", body)
		want := txid + 50
		refuses := func(i int) {
			t.Helper()
			h := fx.acquire(t, time.Minute)
			// No bound passed in: the lease applies the acquired marker's.
			_, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L1"})
			var sr *lease.StartRefusal
			if !errors.As(err, &sr) || sr.Reason != lease.RefuseCleanMarkerAboveL0 {
				t.Fatalf("take %d: %v, want clean_marker_above_l0", i, err)
			}
			if err := h.Release(ctx); err != nil {
				t.Fatal(err)
			}
			if r := fx.lockView(t).Lock.Release; r == nil || r.Clean || !r.Settled || !r.Gen || r.TXID != 0 || r.MinTXID != want || r.TakeBound() != want {
				t.Fatalf("release after take %d: %+v, want settled with min_txid %d", i, r, want)
			}
		}
		refuses(1)
		refuses(2)
		// A failure before any take (the wake gave the lease back first).
		h := fx.acquire(t, time.Minute)
		if err := h.Release(ctx); err != nil {
			t.Fatal(err)
		}
		if r := fx.lockView(t).Lock.Release; r == nil || r.MinTXID != want {
			t.Fatalf("release with no take: %+v, want min_txid %d", r, want)
		}
		refuses(3)
		if got := fx.current(t, fx.loc+"/g-"); len(got) == 0 {
			t.Fatal("the seed's generation is gone")
		}
	})
	t.Run("switched", func(t *testing.T) {
		fx := newGenFixture(t)
		_, txid := fx.seed(t, time.Minute, 3)
		h := fx.acquire(t, time.Minute)
		tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L1"})
		if err != nil || tk.Bound != txid {
			t.Fatalf("take %+v %v, want bound %d", tk, err, txid)
		}
		// Copied, not switched: the release keeps the clean marker's bound.
		if err := h.Release(ctx); err != nil {
			t.Fatal(err)
		}
		if r := fx.lockView(t).Lock.Release; r == nil || r.MinTXID != txid {
			t.Fatalf("release before the switch: %+v, want min_txid %d", r, txid)
		}
		h = fx.acquire(t, time.Minute)
		if tk, err = h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L1"}); err != nil || tk.Bound != txid {
			t.Fatalf("take over the carried bound %+v %v", tk, err)
		}
		if err := tk.Switch(ctx); err != nil {
			t.Fatal(err)
		}
		if err := h.Release(ctx); err != nil {
			t.Fatal(err)
		}
		if r := fx.lockView(t).Lock.Release; r == nil || r.MinTXID != 0 {
			t.Fatalf("release after the switch: %+v, want no min_txid", r)
		}
	})
}

// Task 11b: a held generations lock carries its take's bound
// (carlos_min_txid), so a holder dying after its acquire and before its
// switch does not drop the bound a clean release set. Its renewals keep
// the field; the first renewal after its switch leaves it out.
func TestHeldLockCarriesTheTakeBound(t *testing.T) {
	haBox(t)
	const ttl = 1500 * time.Millisecond // renewals every 500ms
	renewed := func(t *testing.T, fx *genFixture, after hafresh.View) hafresh.View {
		t.Helper()
		wrote := make(chan struct{}, 1)
		fx.setHook(func(r *http.Request, keys []string) func(int) {
			if r.Method != http.MethodPut || !slices.Contains(keys, fx.loc+"/lock.json") {
				return nil
			}
			return func(int) {
				select {
				case wrote <- struct{}{}:
				default:
				}
			}
		})
		defer fx.setHook(nil)
		timeout := time.After(5 * time.Second)
		for {
			if v := fx.lockView(t); v.Lock.ExpiresAt.After(after.Lock.ExpiresAt) {
				return v
			}
			select {
			case <-wrote:
			case <-timeout:
				t.Fatal("no renewal within 5s")
			}
		}
	}
	t.Run("crash-before-switch", func(t *testing.T) {
		box := boxClockAhead(t)
		fx := newGenFixture(t)
		_, txid := fx.seed(t, time.Minute, 3)
		v := fx.lockView(t)
		m := *v.Lock.Release
		m.TXID = txid + 50 // the replica's newest L0 is txid: truncated
		body, err := hafresh.MarkerBody(v.Lock.Generation, m)
		if err != nil {
			t.Fatal(err)
		}
		fx.m.Put(fx.bucket, fx.loc+"/lock.json", body)
		want := txid + 50
		for crash := 1; crash <= 2; crash++ {
			// The acquire writes the bound into the held lock, and a
			// renewal writes it again.
			h := fx.acquire(t, ttl)
			held := fx.lockView(t)
			if held.Lock.Release != nil || held.Lock.GenName == "" || held.Lock.MinTXID != want {
				t.Fatalf("acquire %d wrote %+v, want a held generations lock with carlos_min_txid %d", crash, held.Lock, want)
			}
			if again := renewed(t, fx, held); again.Lock.MinTXID != want || again.Lock.GenName != held.Lock.GenName {
				t.Fatalf("renewal %d wrote %+v, want carlos_min_txid %d kept", crash, again.Lock, want)
			}
			// The box dies before its take: no switch, no release.
			lease.AbandonHeldForTest(h)
			// The box's clock moves past the dead holder's expiry.
			box.set(time.Until(fx.lockView(t).Lock.ExpiresAt) + 50*time.Millisecond)
		}
		// The next take, over the expired held lock (same box, emptiness
		// proof), passes no bound: the lease reads it from the held lock.
		h := fx.acquire(t, time.Minute)
		if got := fx.lockView(t).Lock.MinTXID; got != want {
			t.Fatalf("the take over the dead holder's lock wrote carlos_min_txid %d, want %d", got, want)
		}
		_, err = h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L1"})
		var sr *lease.StartRefusal
		if !errors.As(err, &sr) || sr.Reason != lease.RefuseCleanMarkerAboveL0 {
			t.Fatalf("a take over the dead holder's lock: %v, want clean_marker_above_l0", err)
		}
		if err := h.Release(ctx); err != nil {
			t.Fatal(err)
		}
		if r := fx.lockView(t).Lock.Release; r == nil || !r.Settled || r.MinTXID != want {
			t.Fatalf("release after the refusal: %+v, want settled with min_txid %d", r, want)
		}
	})
	t.Run("switch-clears", func(t *testing.T) {
		fx := newGenFixture(t)
		_, txid := fx.seed(t, time.Minute, 3)
		h := fx.acquire(t, ttl)
		held := fx.lockView(t)
		if held.Lock.MinTXID != txid {
			t.Fatalf("acquire wrote %+v, want carlos_min_txid %d", held.Lock, txid)
		}
		tk, err := h.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfA, Lifetime: "L1"})
		if err != nil {
			t.Fatal(err)
		}
		if err := tk.Switch(ctx); err != nil {
			t.Fatal(err)
		}
		after := renewed(t, fx, fx.lockView(t))
		if after.Lock.MinTXID != 0 || after.Lock.GenName != held.Lock.GenName {
			t.Fatalf("the renewal after the switch wrote %+v, want carlos_generation kept and no carlos_min_txid", after.Lock)
		}
		if err := h.Release(ctx); err != nil {
			t.Fatal(err)
		}
	})
}
