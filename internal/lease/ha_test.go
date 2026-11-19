package lease_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
)

var ctx = context.Background()

// leaseBody is a lock.json body as the leaser writes it.
func leaseBody(owner string, expires time.Time) []byte {
	b, _ := json.Marshal(litestream.Lease{Generation: 9, ExpiresAt: expires, Owner: owner})
	return b
}

// delayPutAck makes the next PUT land at once and its answer arrive d
// later: the acknowledgement comes past the safe deadline.
func delayPutAck(t *testing.T, fx *leasetest.LockFixture, d time.Duration) {
	t.Helper()
	var once sync.Once
	fx.AfterWrite(func(m, _ string) {
		if m == http.MethodPut {
			once.Do(func() { time.Sleep(d) })
		}
	})
}

// haBox is a fresh process on box a (i-a) with an obligation store, the
// directory it returns.
func haBox(t *testing.T) string {
	t.Helper()
	lease.ResetForTest()
	t.Cleanup(lease.ResetForTest)
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	dir := t.TempDir()
	if err := lease.SetObligationDir(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func dirFiles(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func writes(fx *leasetest.LockFixture) []string {
	return slices.DeleteFunc(fx.Requests(), func(s string) bool { return !strings.HasPrefix(s, "PUT") && !strings.HasPrefix(s, "DELETE") })
}

func TestMarkerReadAsFreeByOldReaders(t *testing.T) {
	body, _ := hafresh.MarkerBody(7, hafresh.Marker{V: 1, Box: "a", IID: "i-a", TXID: 12, Clean: true})
	var l litestream.Lease
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&l); err != nil || !l.IsExpired() {
		t.Fatal(err)
	}
	if lease.LockHeldForTest(l.ExpiresAt, time.Now()) || !lease.LeaseFreeForTest(l.ExpiresAt, time.Now()) {
		t.Fatal("read as held")
	}
}

// r2.12: a wake over a marker is one GET and one conditional PUT, and the
// handle's View is the marker it classified, not the lock it wrote.
func TestAcquireHAMarkerCostsOneGetOnePut(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	body, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true})
	fx.PutLock("instances/h", body)
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
	if err != nil || !h.HA() {
		t.Fatal(err)
	}
	defer h.Release(ctx)
	if r := fx.Requests(); !slices.Equal(r, []string{"GET instances/h/lock.json", "PUT instances/h/lock.json"}) {
		t.Fatalf("%v", r)
	}
	v := h.View()
	if v.Absent || v.Lock.Release == nil || v.Lock.Release.Box != "b" || v.Lock.Generation != 3 || v.ETag == "" {
		t.Fatalf("View is not the classified marker: %+v", v)
	}
	now, _ := hafresh.DecodeLock(fx.LockBody("instances/h"), "")
	if o, ok := hafresh.ParseOwner(now.Lock.Owner); !ok || !o.HA || o.IID != "i-a" || now.Lock.Generation != 4 || now.Lock.Release != nil {
		t.Fatalf("taken lock %+v", now.Lock)
	}
}

// The first wake's budget: 1 GET (404), 1 LIST (max-keys 1), 1 PUT.
func TestAcquireHAFirstWakeCostsOneGetOneListOnePut(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release(ctx)
	if r := fx.Requests(); !slices.Equal(r, []string{"GET instances/h/lock.json", "LIST instances/h/", "PUT instances/h/lock.json"}) {
		t.Fatalf("%v", r)
	}
	if !h.View().Absent {
		t.Fatalf("View %+v", h.View())
	}
	if o, ok := hafresh.ParseOwner(fx.LockOwner("instances/h")); !ok || !o.HA {
		t.Fatalf("owner %q", fx.LockOwner("instances/h"))
	}
}

// r2.6: a lost condition re-reads and reclassifies; it never writes over
// what it did not classify.
func TestAcquireHAReclassifiesOnConflict(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	body, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true})
	fx.PutLock("instances/h", body)
	fx.BeforeWrite(func(m, k string) {
		fx.PutLock("instances/h", leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "c", IID: "i-c"}, 1, true), time.Now().Add(time.Hour)))
	})
	_, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
	var held *lease.HeldError
	if !errors.As(err, &held) || !strings.Contains(held.Owner, "ref=c") {
		t.Fatalf("did not reclassify: %v", err)
	}
	if r := fx.Requests(); !slices.Equal(r, []string{"GET instances/h/lock.json", "PUT instances/h/lock.json", "GET instances/h/lock.json"}) {
		t.Fatalf("%v", r)
	}
}

// At most three rounds: a lock that changes under every write ends the
// acquire with an error after three reads and three writes.
func TestAcquireHAGivesUpAfterThreeRounds(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	gen := int64(3)
	marker := func() []byte {
		gen++
		b, _ := hafresh.MarkerBody(gen, hafresh.Marker{V: 1, Box: "b", IID: "i-b"})
		return b
	}
	fx.PutLock("instances/h", marker())
	fx.BeforeWrite(func(m, k string) { fx.PutLock("instances/h", marker()) })
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}); err == nil {
		t.Fatal("acquired a lock that never held still")
	}
	want := slices.Repeat([]string{"GET instances/h/lock.json", "PUT instances/h/lock.json"}, 3)
	if r := fx.Requests(); !slices.Equal(r, want) {
		t.Fatalf("%v", r)
	}
}

func TestAcquireHAFirstWakeRefusesLeftovers(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	fx.PutObject("instances/h/files/0/manifest.json", []byte(`{}`))
	_, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
	var r *lease.RefusedError
	if !errors.As(err, &r) || r.Reason != lease.ReasonLeftoverData || slices.ContainsFunc(fx.Requests(), func(s string) bool { return strings.HasPrefix(s, "PUT") }) {
		t.Fatal(err)
	}
}

// Every refusal and every hold writes nothing.
func TestAcquireHARefusesWithoutWriting(t *testing.T) {
	haBox(t)
	other := hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 9, true)
	mine := hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"}, 9, true)
	empty := func(ok bool) hafresh.Proofs {
		return hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }, SameBoxEmpty: func() (bool, error) { return ok, nil }}
	}
	for _, c := range []struct {
		name   string
		body   []byte
		p      hafresh.Proofs
		reason string // "" for a HeldError
	}{
		{"legacy lock", leaseBody("ip-10-0-0-1:77", time.Now().Add(-time.Hour)), empty(true), hafresh.ReasonLeftoverLock},
		{"other box expired", leaseBody(other, time.Now().Add(-time.Hour)), empty(true), hafresh.ReasonOtherExpired},
		{"own box unproven", leaseBody(mine, time.Now().Add(-time.Hour)), empty(false), hafresh.ReasonSameBoxUnsure},
		{"held", leaseBody(other, time.Now().Add(time.Hour)), empty(true), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := leasetest.NewLockFixture(t)
			fx.PutLock("instances/h", c.body)
			_, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, c.p)
			var r *lease.RefusedError
			var held *lease.HeldError
			switch {
			case c.reason == "" && !errors.As(err, &held):
				t.Fatalf("want held: %v", err)
			case c.reason != "" && (!errors.As(err, &r) || r.Reason != c.reason):
				t.Fatalf("want refused %q: %v", c.reason, err)
			}
			if w := writes(fx); len(w) != 0 || !bytes.Equal(fx.LockBody("instances/h"), c.body) {
				t.Fatalf("wrote %v", w)
			}
		})
	}
	// With the proof, this box's own expired lock is taken.
	fx := leasetest.NewLockFixture(t)
	fx.PutLock("instances/h", leaseBody(mine, time.Now().Add(-time.Hour)))
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, empty(true))
	if err != nil {
		t.Fatal(err)
	}
	h.Release(ctx)
}

// No self, no HA acquire: the owner would not name the box.
func TestAcquireHARefusesWithoutSelf(t *testing.T) {
	lease.ResetForTest()
	t.Cleanup(lease.ResetForTest)
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	fx := leasetest.NewLockFixture(t)
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}); !errors.Is(err, lease.ErrNoSelf) || len(fx.Requests()) != 0 {
		t.Fatal(err)
	}
}

// An HA owner names the whole box: a reference alone, or everything but
// the region, is refused before any request.
func TestAcquireHARefusesWithoutInstanceID(t *testing.T) {
	for _, self := range []hafresh.Self{
		{Ref: "a"},
		{Ref: "a", IID: "i-a"},
		{Ref: "a", IID: "i-a", Account: "111122223333"},
		{Ref: "a", IID: "i-a", Region: "eu-west-1"},
	} {
		lease.ResetForTest()
		lease.SetSelf(self)
		if err := lease.SetObligationDir(t.TempDir()); err != nil {
			t.Fatal(err)
		}
		fx := leasetest.NewLockFixture(t)
		if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}); !errors.Is(err, lease.ErrNoSelf) || len(fx.Requests()) != 0 {
			t.Fatalf("%+v: %v after %v", self, err, fx.Requests())
		}
	}
	lease.ResetForTest()
}

// r2.1: the PUT lands, its answer arrives past the safe deadline. The
// acquire fails and leaves the lock an unclean marker, never deleted.
func TestAcquireHALateAckWritesUncleanMarker(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	delayPutAck(t, fx, 4*time.Second)
	if _, err := lease.AcquireHATTL(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, 3*time.Second); err == nil {
		t.Fatal("late ack accepted")
	}
	v, _ := hafresh.DecodeLock(fx.LockBody("instances/h"), "")
	if v.Absent || v.Lock.Release == nil || v.Lock.Release.Clean || v.Lock.Release.Box != "a" {
		t.Fatalf("HA lock not left as an unclean marker: %+v", v)
	}
	if slices.ContainsFunc(fx.Requests(), func(s string) bool { return strings.HasPrefix(s, "DELETE") }) {
		t.Fatal("HA lock deleted")
	}
}

// r3.1: the legacy path refuses an HA-format lock, a marker or another
// box's expired HA owner, and writes nothing.
func TestLegacyAcquireRefusesHALock(t *testing.T) {
	expired := leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 9, true), time.Now().Add(-time.Hour))
	marker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true})
	for _, body := range [][]byte{expired, marker} {
		fx := leasetest.NewLockFixture(t)
		fx.PutLock("instances/h", body)
		_, err := lease.Acquire(ctx, fx.Bucket, "instances/h", "")
		var ha *lease.HALockError
		if !errors.As(err, &ha) || !bytes.Equal(fx.LockBody("instances/h"), body) {
			t.Fatalf("legacy path took an HA lock: %v", err)
		}
		if w := writes(fx); !slices.Equal(w, []string{"PUT instances/h/lock.json"}) { // the create-only write, refused
			t.Fatalf("writes %v", w)
		}
	}
}

// Slice 0 (storage generations spec §9): the legacy path refuses a lock
// carrying a carlos_ field it does not know, even under a legacy owner
// that has expired (which it would otherwise take), and writes nothing.
func TestLegacyAcquireRefusesUnknownField(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal(leaseBody("ip-10-0-0-1:77", time.Now().Add(-time.Hour)), &m); err != nil {
		t.Fatal(err)
	}
	// carlos_generation is this binary's own (storage generations, refused
	// as HA-format: TestLegacyAcquireRefusesGenerationsLocks); a field
	// after it is still refused as unknown.
	m["carlos_future"] = "g-00000000000000000009"
	body, _ := json.Marshal(m)
	fx := leasetest.NewLockFixture(t)
	fx.PutLock("instances/h", body)
	_, err := lease.Acquire(ctx, fx.Bucket, "instances/h", "")
	var ha *lease.HALockError
	if !errors.As(err, &ha) || !slices.Equal(ha.View.Unknown, []string{"carlos_future"}) {
		t.Fatalf("legacy path took a lock with an unknown field: %v", err)
	}
	if !bytes.Equal(fx.LockBody("instances/h"), body) {
		t.Fatalf("the lock was rewritten: %s", fx.LockBody("instances/h"))
	}
	if w := writes(fx); !slices.Equal(w, []string{"PUT instances/h/lock.json"}) { // the create-only write, refused
		t.Fatalf("writes %v", w)
	}
}

// r3.1 interleaving: the legacy take is conditional on the ETag it
// classified, and a lost condition is reclassified.
func TestLegacyTakeIsConditionalOnTheClassifiedETag(t *testing.T) {
	fx := leasetest.NewLockFixture(t)
	fx.PutLock("instances/h", leaseBody("ip-10-0-0-1:77", time.Now().Add(-time.Hour)))
	var once sync.Once // the create's PUT 412s; before the take's PUT, a born-HA box takes the key
	fx.BeforeWrite(func(m, k string) {
		if m == http.MethodPut && slices.Contains(fx.Requests(), "GET instances/h/lock.json") {
			once.Do(func() {
				fx.PutLock("instances/h", leaseBody(hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 9, true), time.Now().Add(-time.Second)))
			})
		}
	})
	_, err := lease.Acquire(ctx, fx.Bucket, "instances/h", "")
	var ha *lease.HALockError
	if !errors.As(err, &ha) {
		t.Fatalf("the 412 was not reclassified: %v", err)
	}
	if o, ok := hafresh.ParseOwner(fx.LockOwner("instances/h")); !ok || o.Ref != "b" {
		t.Fatalf("the HA lock was overwritten: %q", fx.LockOwner("instances/h"))
	}
}

// The legacy path is unchanged for legacy locks: an expired one is taken
// at the next generation, a live one is refused with its holder.
func TestLegacyTakeKeepsLegacyLocks(t *testing.T) {
	fx := leasetest.NewLockFixture(t)
	fx.PutLock("instances/h", leaseBody("ip-10-0-0-1:77", time.Now().Add(-time.Hour)))
	h, err := lease.Acquire(ctx, fx.Bucket, "instances/h", "")
	if err != nil {
		t.Fatal(err)
	}
	v, _ := hafresh.DecodeLock(fx.LockBody("instances/h"), "")
	if v.Lock.Generation != 10 || v.HAOn() {
		t.Fatalf("%+v", v)
	}
	if err := h.Release(ctx); err != nil || fx.LockBody("instances/h") != nil {
		t.Fatalf("legacy release: %v", err)
	}
	fx.PutLock("instances/h", leaseBody("ip-10-0-0-1:77", time.Now().Add(time.Hour)))
	_, err = lease.Acquire(ctx, fx.Bucket, "instances/h", "")
	var held *lease.HeldError
	if !errors.As(err, &held) || held.Owner != "ip-10-0-0-1:77" {
		t.Fatal(err)
	}
}

func TestHAAcquireRefusedWithoutObligationStore(t *testing.T) {
	lease.ResetForTest()
	t.Cleanup(lease.ResetForTest)
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	fx := leasetest.NewLockFixture(t)
	if _, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}); !errors.Is(err, lease.ErrNoObligationStore) || len(fx.Requests()) != 0 {
		t.Fatal(err)
	}
}

// r3.3, path 1: a late ack, then its marker PUT fails. The obligation is
// on disk before the error returns; a new process settles it before it
// reads the lock.
func TestAcquireCleanupObligationSurvivesRestart(t *testing.T) {
	haBox(t)
	dir := t.TempDir()
	if err := lease.SetObligationDir(dir); err != nil {
		t.Fatal(err)
	}
	fx := leasetest.NewLockFixture(t)
	delayPutAck(t, fx, 4*time.Second) // the acquire's PUT
	// The marker's PUT fails with an error the SDK does not retry.
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool { return bytes.Contains(b, []byte("carlos_release")) })
	_, err := lease.AcquireHATTL(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, 3*time.Second)
	var oe *lease.ObligationError
	if !errors.As(err, &oe) || len(dirFiles(t, dir)) != 1 {
		t.Fatalf("not persisted: %v", err)
	}
	lease.ResetForTest() // a new process
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	if err := lease.SetObligationDir(dir); err != nil || len(lease.PendingObligations()) != 1 {
		t.Fatalf("not loaded: %v", err)
	}
	h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release(ctx)
	if w := fx.Requests(); !slices.Equal(w[len(w)-3:], []string{"PUT instances/h/lock.json", "GET instances/h/lock.json", "PUT instances/h/lock.json"}) || len(dirFiles(t, dir)) != 0 {
		t.Fatalf("the marker was not settled before the read: %v", w)
	}
	if v := h.View(); v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("took over %+v, want the settled unclean marker", v)
	}
	if len(lease.PendingObligations()) != 0 {
		t.Fatal("still pending")
	}
}

// A pending obligation that still fails blocks its key's acquire: the
// *ObligationError comes back and the lock is not read.
func TestAcquireHAWithAFailingObligationReadsNothing(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	delayPutAck(t, fx, 2*time.Second)
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool { return bytes.Contains(b, []byte("carlos_release")) })
	if _, err := lease.AcquireHATTL(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}, time.Second); err == nil {
		t.Fatal("late ack accepted")
	}
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, func(_ string, b []byte) bool { return bytes.Contains(b, []byte("carlos_release")) })
	before := len(fx.Requests())
	_, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
	var oe *lease.ObligationError
	if !errors.As(err, &oe) {
		t.Fatal(err)
	}
	if r := fx.Requests()[before:]; !slices.Equal(r, []string{"PUT instances/h/lock.json"}) {
		t.Fatalf("%v", r)
	}
	if len(lease.PendingObligations()) != 1 {
		t.Fatal("the obligation was dropped")
	}
}

// lockedLog is the standard logger's output, for one test.
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func captureLog(t *testing.T) *lockedLog {
	t.Helper()
	l := &lockedLog{}
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(l)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return l
}

// The acquire's log names the rule that won the take: the decision of the
// round whose write landed, not the first round's.
func TestAcquireHALogsTheWinningRule(t *testing.T) {
	mine := hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"}, 9, true)
	other := hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 7, true)
	clean, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true})
	unclean, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b"})
	proofs := hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true },
		SameBoxEmpty:    func() (bool, error) { return true, nil },
		OwnerTerminated: func(iid string) (bool, error) { return iid == "i-b", nil },
	}
	for _, c := range []struct {
		name   string
		body   []byte // nil: no lock
		change []byte // the lock as the first write finds it, nil: unchanged
		word   string
	}{
		{"absent", nil, nil, "first wake"},
		{"clean marker", clean, nil, "clean marker"},
		{"unclean marker", unclean, nil, "unclean marker"},
		{"own expired", leaseBody(mine, time.Now().Add(-time.Hour)), nil, "same-box takeover"},
		{"terminated holder", leaseBody(other, time.Now().Add(-time.Hour)), nil, "holder terminated"},
		{"lost to a terminated holder", clean, leaseBody(other, time.Now().Add(-time.Hour)), "holder terminated"},
	} {
		t.Run(c.name, func(t *testing.T) {
			haBox(t)
			logs := captureLog(t)
			fx := leasetest.NewLockFixture(t)
			if c.body != nil {
				fx.PutLock("instances/h", c.body)
			}
			if c.change != nil {
				var once sync.Once
				fx.BeforeWrite(func(string, string) { once.Do(func() { fx.PutLock("instances/h", c.change) }) })
			}
			h, err := lease.AcquireHA(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1}, proofs)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Release(ctx)
			if want := "(" + c.word + ")"; !strings.Contains(logs.String(), "HA lease acquired in") || !strings.Contains(logs.String(), want) {
				t.Fatalf("the acquire's log does not say %s:\n%s", want, logs)
			}
		})
	}
}

func TestDepartureSharedLockReader(t *testing.T) {
	fx := leasetest.NewLockFixture(t)
	reader, err := lease.NewLockReader(ctx, "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 32; i++ {
		prefix := fmt.Sprintf("instances/shop%d", i)
		fx.PutLock(prefix, leaseBody("legacy:1", time.Now().Add(time.Hour)))
		if _, err = reader.ReadLock(ctx, fx.Bucket, prefix); err != nil {
			t.Fatal(err)
		}
	}
	if len(fx.Requests()) != 32 {
		t.Fatal(fx.Requests())
	}
	before := len(fx.Requests())
	if _, err = reader.ReadLock(ctx, fx.Bucket, "../escape"); err == nil {
		t.Fatal("unsafe key accepted")
	}
	if len(fx.Requests()) != before {
		t.Fatal("invalid key made request")
	}
}
