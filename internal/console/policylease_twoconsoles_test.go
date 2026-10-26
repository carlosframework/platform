package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/release"
)

// Ruling 10's witnesses: two consoles, each with its own database, over one
// deployment bucket, with the production leaser and the production
// policyAttempt checks. Only the TTL is the test's (Astra plan R4-3): at 30 s
// internal/lease's margin is lease.RenewMargin and it renews every 10 s, so a
// live holding's SafeUntil is never less than 15 s ahead, above
// policyAttemptWindow; a lapse is the next renewal failing (within 10 s) and
// the lock's ExpiresAt passing (at most 30 s after the last renewal), so 45 s
// covers it with RenewMargin and 10 s to spare.
const (
	policyWitnessTTL    = 30 * time.Second
	policyLapseDeadline = 45 * time.Second
)

const policyLeaseLockKey = appPolicyLeasePrefix + "/lock.json"

// twoConsoles is the witnesses' world: one versioned bucket "deploy" behind
// an S3 server, and consoles A and B over it with the same release key.
// Each console's policy lines go to its policyFx's logs (the server's seam);
// internal/lease and the console's start log through the process logger,
// which procLog captures for the test (these tests are not parallel).
type twoConsoles struct {
	bucket   *leasetest.VersionedBucket
	failLock atomic.Bool
	a, b     *policyFx
	procLog  *policyLogRecorder
}

// policyLogWriter is a log.Logger output that records each line.
type policyLogWriter struct{ r *policyLogRecorder }

func (w policyLogWriter) Write(p []byte) (int, error) {
	w.r.logf("%s", strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

// count is how many recorded lines contain sub.
func (r *policyLogRecorder) count(sub string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, l := range r.lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

func newTwoConsoles(t *testing.T) *twoConsoles {
	t.Helper()
	if policyWitnessTTL < 3*lease.RenewMargin {
		t.Fatalf("policyWitnessTTL %s is below 3*lease.RenewMargin: the margin would be TTL/10", policyWitnessTTL)
	}
	if policyWitnessTTL-policyWitnessTTL/3-lease.RenewMargin < policyAttemptWindow {
		t.Fatalf("policyWitnessTTL %s leaves a live holding less than policyAttemptWindow %s", policyWitnessTTL, policyAttemptWindow)
	}
	w := &twoConsoles{bucket: leasetest.NewVersionedBucket(), procLog: &policyLogRecorder{}}
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(policyLogWriter{w.procLog})
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	w.bucket.AddBucket("deploy")
	// Set once, before the server serves: the server reads it under the
	// bucket's own lock, and the test flips failLock.
	w.bucket.FailOn = func(op, key string) error {
		if op == "put" && key == policyLeaseLockKey && w.failLock.Load() {
			return errors.New("test: the lock key refuses puts")
		}
		return nil
	}
	handler, _ := leasetest.NewS3Server(w.bucket)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	for k, v := range map[string]string{"AWS_ACCESS_KEY_ID": "test-key", "AWS_SECRET_ACCESS_KEY": "test-secret",
		"AWS_SESSION_TOKEN": "", "AWS_REGION": "eu-west-1", "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_CONFIG_FILE": "/nonexistent", "AWS_SHARED_CREDENTIALS_FILE": "/nonexistent", "CARLOS_S3_ENDPOINT": srv.URL} {
		t.Setenv(k, v)
	}
	console := func() *consoleFixture {
		rel, err := release.NewS3Store(context.Background(), "deploy")
		if err != nil {
			t.Fatal(err)
		}
		rel.EnableChangeIndex()
		fx := newConsoleFixtureOn(t, true, rel)
		fx.srv.cfg.Bucket = "deploy"
		fx.srv.cfg.PolicyLease = ProductionPolicyLeaser
		fx.srv.cfg.PolicyLeaseTTL = policyWitnessTTL
		return fx
	}
	a, b := console(), console()
	b.srv.cfg.Key, b.srv.cfg.ReleasePub, b.priv, b.pub = a.priv, a.pub, a.priv, a.pub
	w.a, w.b = newPolicyFxFrom(t, a, "code-two-a"), newPolicyFxFrom(t, b, "code-two-b")
	t.Cleanup(func() {
		w.a.srv.ReleasePolicyWriter(context.Background())
		w.b.srv.ReleasePolicyWriter(context.Background())
	})
	return w
}

// lock is the writer lease's lock object as the bucket holds it now.
func (w *twoConsoles) lock(t *testing.T) (owner string, expires time.Time, ok bool) {
	t.Helper()
	body, ok := w.bucket.Current("deploy", policyLeaseLockKey)
	if !ok {
		return "", time.Time{}, false
	}
	var l struct {
		Owner     string    `json:"owner"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &l); err != nil {
		t.Fatalf("lock %q: %v", body, err)
	}
	return l.Owner, l.ExpiresAt, true
}

func (w *twoConsoles) heldMsg(t *testing.T) string {
	t.Helper()
	owner, expires, ok := w.lock(t)
	if !ok {
		t.Fatal("no lock object")
	}
	return fmt.Sprintf(policyLeaseHeldMsg, owner, expires.UTC().Format(time.RFC3339))
}

// putHeld is a PUT that another console's lease refuses: 503 naming the
// lock's owner and expiry (read on both sides of the request, since the
// holder renews meanwhile).
func (w *twoConsoles) putHeld(t *testing.T, fx *policyFx, body string, hdr map[string]string) {
	t.Helper()
	before := w.heldMsg(t)
	st, _, out := fx.put(t, "shop", body, hdr)
	after := w.heldMsg(t)
	if st != http.StatusServiceUnavailable {
		t.Fatalf("PUT %s = %d %s, want 503 naming the holder", body, st, out)
	}
	if got := errorOf(t, out); got != before && got != after {
		t.Fatalf("PUT %s refused with %q, want %q", body, got, after)
	}
}

// lapse makes fx's lease lapse: renewals of the lock fail until fx no
// longer holds it and the lock's expiry has passed.
func (w *twoConsoles) lapse(t *testing.T, fx *policyFx) {
	t.Helper()
	w.failLock.Store(true)
	defer w.failLock.Store(false)
	deadline := time.Now().Add(policyLapseDeadline)
	for {
		if !fx.srv.policyHeld() {
			if _, expires, ok := w.lock(t); !ok || time.Now().After(expires) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the lease did not lapse within %s", policyLapseDeadline)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// restartPolicyWriter is a console process restarted over the same
// database: ReleasePolicyWriter stops a writer for good, as a shutdown
// does, and a new process starts with no holding marks and no listing.
func restartPolicyWriter(s *Server) {
	s.policyStateMu.Lock()
	s.policyStopping = false
	s.policyListedN = 0
	s.policyDiscovered = nil
	s.policyStateMu.Unlock()
	s.policySyncedMu.Lock()
	s.policySynced = nil
	s.policySyncedMu.Unlock()
}

func (fx *policyFx) bucketBytes(t *testing.T) []byte {
	t.Helper()
	b, _, err := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, "shop"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Ruling 10's witness. Not parallel: it sets the S3 endpoint and the AWS
// variables.
func TestPolicyWriterLeaseIsOneConsolePerBucket(t *testing.T) {
	w := newTwoConsoles(t)
	A, B := w.a, w.b

	// 1. B writes, then stands down gracefully.
	r := B.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	if r.Policy.Revision != 1 {
		t.Fatalf("B's first write = %+v", r.Policy)
	}
	B.srv.ReleasePolicyWriter(context.Background())
	restartPolicyWriter(B.srv)

	// 2. A takes the free lease and builds on B's revision 1.
	g := A.get(t, "shop")
	if !slices.Equal(g.Policy.EgressAllow, []string{"10.0.5.20"}) {
		t.Fatalf("A's GET = %+v", g.Policy)
	}
	r = A.mustPut(t, "shop", `{"egress_allow":[]}`, policyIfMatch(g.ETag))
	if r.Policy.Revision != 2 || len(r.Policy.EgressAllow) != 0 {
		t.Fatalf("A's write = %+v", r.Policy)
	}

	// 3. B is refused, naming A's lock, and changes nothing.
	obj, row, events := B.bucketBytes(t), B.row(t, "shop"), len(B.policyEvents(t, "shop"))
	w.putHeld(t, B, `{"default_size":"small"}`, policyIfMatch(r.ETag))
	if !bytes.Equal(B.bucketBytes(t), obj) {
		t.Fatal("B's refused PUT changed the object")
	}
	if got := B.row(t, "shop"); got.Revision != row.Revision || !bytes.Equal(got.Wire, row.Wire) || got.SyncedETag != row.SyncedETag {
		t.Fatalf("B's refused PUT changed its row: revision %d etag %q, was revision %d etag %q",
			got.Revision, got.SyncedETag, row.Revision, row.SyncedETag)
	}
	if n := len(B.policyEvents(t, "shop")); n != events {
		t.Fatalf("B's refused PUT wrote an event: %d, was %d", n, events)
	}

	// 4. B's re-sign is refused too: nothing signed.
	B.srv.resignAppPolicies(context.Background())
	if !bytes.Equal(B.bucketBytes(t), obj) {
		t.Fatal("B's refused re-sign changed the object")
	}
	B.logs.has(t, "console: app policies: not re-signing; another console (")

	// 5. A's lease lapses.
	w.lapse(t, A)

	// 6. B builds on the bucket's revision 2, not its own stale table.
	g = B.get(t, "shop")
	if len(g.Policy.EgressAllow) != 0 || g.Policy.Revision != 2 {
		t.Fatalf("B's GET after the lapse = %+v", g.Policy)
	}
	r = B.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(g.ETag))
	stored, wire, etag := storedPolicy(t, B.rel, B.pub, B.sqid, "shop")
	if stored.Revision != 3 || len(stored.EgressAllow) != 0 || stored.DefaultSize != "small" || r.ETag != etag {
		t.Fatalf("B's write stored %+v", stored)
	}
	if row := B.row(t, "shop"); row.Revision != 3 || !bytes.Equal(row.Wire, wire) || row.SyncedETag != etag {
		t.Fatalf("B's row %+v", row)
	}

	// 7. A is refused, naming B's lock; A's re-sign signs nothing.
	w.putHeld(t, A, `{"default_size":"large"}`, policyIfMatch(etag))
	A.srv.resignAppPolicies(context.Background())
	if !bytes.Equal(A.bucketBytes(t), wire) {
		t.Fatal("A's refused re-sign changed the object")
	}
	A.logs.has(t, "console: policy writer lease lost: ")
	A.logs.has(t, "console: app policies: not re-signing; another console (")
	// B, A, then B again after A's lapse.
	if n := w.procLog.count("lease: " + appPolicyLeasePrefix + ": acquired in"); n != 3 {
		t.Errorf("%d lease acquisitions logged, want 3: %q", n, w.procLog.lines)
	}
}

// Astra plan R3-1: a writer paused inside a write must not overwrite the
// next writer's revoke. Not parallel, as above.
func TestALapsedWriterCannotOverwriteTheNextWritersRevoke(t *testing.T) {
	w := newTwoConsoles(t)
	A, B := w.a, w.b

	// 1. A grants.
	r1 := A.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	rowA, eventsA := A.row(t, "shop"), len(A.policyEvents(t, "shop"))

	// 2. A pauses inside a write, its base read.
	enteredA, releaseA := make(chan struct{}), make(chan struct{})
	var pausedA atomic.Bool
	A.srv.policyAfterBase = func(string, string) {
		if pausedA.CompareAndSwap(false, true) {
			close(enteredA)
			<-releaseA
		}
	}
	type answer struct {
		status int
		out    string
	}
	doneA := make(chan answer, 1)
	go func() {
		st, _, out := policyReq(t, A.consoleFixture, http.MethodPut, "shop", A.owner, `{"default_size":"small"}`, policyIfMatch(r1.ETag))
		doneA <- answer{st, out}
	}()
	<-enteredA

	// 3. A's lease lapses.
	w.lapse(t, A)

	// 4. B revokes.
	g := B.get(t, "shop")
	if !slices.Equal(g.Policy.EgressAllow, []string{"10.0.5.20"}) {
		t.Fatalf("B's GET = %+v", g.Policy)
	}
	rB := B.mustPut(t, "shop", `{"egress_allow":[]}`, policyIfMatch(g.ETag))
	if rB.Policy.Revision != 2 {
		t.Fatalf("B's revoke = %+v", rB.Policy)
	}
	wB := B.bucketBytes(t)

	// 5. A resumes: refused, and the revoke stands byte for byte.
	close(releaseA)
	a := <-doneA
	if a.status != http.StatusServiceUnavailable || errorOf(t, a.out) != policyLeaseLostMsg {
		t.Fatalf("A's paused PUT = %d %s, want 503 %q", a.status, a.out, policyLeaseLostMsg)
	}
	if !bytes.Equal(A.bucketBytes(t), wB) {
		t.Fatal("A's lapsed write replaced B's revoke")
	}
	// Refused before anything was audited, signed or recorded: the bucket's
	// compare-and-swap alone would also keep wB, but only after A had
	// recorded its own revision 2.
	if got := A.row(t, "shop"); got.Revision != rowA.Revision || !bytes.Equal(got.Wire, rowA.Wire) {
		t.Fatalf("A's refused write changed its row: revision %d pending %v, was revision %d", got.Revision, got.Pending, rowA.Revision)
	}
	if n := len(A.policyEvents(t, "shop")); n != eventsA {
		t.Fatalf("A's refused write audited a change: %d events, was %d", n, eventsA)
	}

	// 6. B's re-sign pauses after its base read; B's lease lapses; A writes.
	enteredB, releaseB := make(chan struct{}), make(chan struct{})
	var pausedB atomic.Bool
	B.srv.policyAfterBase = func(string, string) {
		if pausedB.CompareAndSwap(false, true) {
			close(enteredB)
			<-releaseB
		}
	}
	rowB := B.row(t, "shop")
	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		B.srv.resignAppPolicies(context.Background())
	}()
	<-enteredB
	w.lapse(t, B)
	g = A.get(t, "shop")
	rA := A.mustPut(t, "shop", `{"default_size":"large"}`, policyIfMatch(g.ETag))
	stored, wA, _ := storedPolicy(t, A.rel, A.pub, A.sqid, "shop")
	if rA.Policy.Revision != 3 || stored.Revision != 3 || len(stored.EgressAllow) != 0 || stored.DefaultSize != "large" {
		t.Fatalf("A's write stored %+v", stored)
	}

	// 7. B resumes: its pass signs and writes nothing.
	close(releaseB)
	<-doneB
	if !bytes.Equal(B.bucketBytes(t), wA) {
		t.Fatal("B's lapsed re-sign replaced A's write")
	}
	if got := B.row(t, "shop"); got.Revision != rowB.Revision || !bytes.Equal(got.Wire, rowB.Wire) || got.Pending != rowB.Pending {
		t.Fatalf("B's lapsed re-sign signed and recorded: revision %d pending %v, was revision %d pending %v",
			got.Revision, got.Pending, rowB.Revision, rowB.Pending)
	}
	B.logs.has(t, "console: app policies: stopped re-signing at bab/shop; the writer lease was lost")
	A.logs.has(t, "console: policy writer lease lost: ")
	B.logs.has(t, "console: policy writer lease lost: ")
	// A, B, then A again after B's lapse.
	if n := w.procLog.count("lease: " + appPolicyLeasePrefix + ": acquired in"); n != 3 {
		t.Errorf("%d lease acquisitions logged, want 3: %q", n, w.procLog.lines)
	}
}
