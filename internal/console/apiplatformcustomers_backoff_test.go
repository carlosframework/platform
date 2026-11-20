package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// manifestScanCounter counts the bucket calls a pending mint's finish makes
// to find a free id: lists of accounts/ and reads of account manifests.
type manifestScanCounter struct {
	release.Store
	mu          sync.Mutex
	lists, gets int
}

func (s *manifestScanCounter) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, "accounts/") {
		s.mu.Lock()
		s.lists++
		s.mu.Unlock()
	}
	return s.Store.List(ctx, prefix)
}

func (s *manifestScanCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	if _, ok := domains.AccountManifestSqid(key); ok {
		s.mu.Lock()
		s.gets++
		s.mu.Unlock()
	}
	return s.Store.Get(ctx, key)
}

// take answers the calls counted since the last take, and starts again.
func (s *manifestScanCounter) take() (lists, gets int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lists, gets = s.lists, s.gets
	s.lists, s.gets = 0, 0
	return lists, gets
}

// heldBackoffWorld is a platform with one accepted promise (ref 4812) that
// is held because this console holds the id the bucket gives it with no
// manifest for it, a counting bucket under the console, a fake clock on
// the backoff and a captured log.
type heldBackoffWorld struct {
	fx    *consoleFixture
	acct  *Account
	tok   string
	next  int64
	scans *manifestScanCounter
	clock atomic.Int64
	logs  *lockedLog
}

func newHeldBackoffWorld(t *testing.T) *heldBackoffWorld {
	t.Helper()
	w := &heldBackoffWorld{scans: &manifestScanCounter{}, logs: &lockedLog{}}
	w.fx = newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(r release.Store) release.Store {
		w.scans.Store = r
		return w.scans
	}})
	w.clock.Store(time.Unix(1_800_000_000, 0).UnixNano())
	w.fx.srv.platformClock = func() time.Time { return time.Unix(0, w.clock.Load()) }
	w.acct = planAccount(t, w.fx, 501)
	grantPlatformAccount(t, w.fx, w.acct.Sqid, 5)
	w.tok = platformToken(t, w.fx, w.acct.ID, "cms")
	next, err := domains.NextAccountID(context.Background(), w.fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	w.next = next
	// The promise is accepted, and its first finish fails before writing.
	w.fx.srv.platformMintStep = failStep("mint", true)
	status, out, _ := createCustomer(t, w.fx.ts.URL, w.acct.Sqid, w.tok, map[string]any{"name": "shop", "ref": "4812"})
	wantPlatformError(t, "create with a failed mint", status, out, http.StatusBadGateway, "create.failed")
	// Then this console gives its id to another account with no manifest.
	if err := w.fx.st.CreateAccount(next, domains.Sqid(next), "other", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	w.scans.take()
	prev := log.Writer()
	log.SetOutput(w.logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	return w
}

func (w *heldBackoffWorld) advance(d time.Duration) { w.clock.Add(int64(d)) }

// heldLines counts the operator's held line in the log so far.
func (w *heldBackoffWorld) heldLines() int {
	return strings.Count(w.logs.String(), " held for account ")
}

// listAsync makes one platform read request on its own goroutine, and
// answers its status (or its transport error) on the channel.
func (w *heldBackoffWorld) listAsync() <-chan error {
	done := make(chan error, 1)
	go func() {
		status, _, raw, err := callJSON(http.MethodGet, platformCustomersURL(w.fx.ts.URL, w.acct.Sqid), w.tok, nil)
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("list = %d %s", status, raw)
		}
		done <- err
	}()
	return done
}

// wantListed fails unless an async list answered 200.
func wantListed(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// logLines counts every line logged so far.
func (w *heldBackoffWorld) logLines() int {
	return strings.Count(w.logs.String(), "\n")
}

// ownRefCreates makes n creates for the held ref, each refused.
func (w *heldBackoffWorld) ownRefCreates(t *testing.T, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		status, out, _ := createCustomer(t, w.fx.ts.URL, w.acct.Sqid, w.tok, map[string]any{"name": "shop", "ref": "4812"})
		wantPlatformError(t, "create for the held ref", status, out, http.StatusBadGateway, "create.failed")
	}
}

// backoffEntries is how many held promises the server is backing off.
func (w *heldBackoffWorld) backoffEntries() int {
	w.fx.srv.mintBackoffMu.Lock()
	defer w.fx.srv.mintBackoffMu.Unlock()
	return len(w.fx.srv.mintBackoff)
}

// list is one platform read request, which runs the gate.
func (w *heldBackoffWorld) list(t *testing.T) map[string]any {
	t.Helper()
	status, out, raw := getPlatform(t, platformCustomersURL(w.fx.ts.URL, w.acct.Sqid), w.tok)
	if status != http.StatusOK {
		t.Fatalf("list = %d %s, want the read door to go on past the held promise", status, raw)
	}
	return out
}

// wantScans fails unless the bucket calls since the last take are a scan
// (scanned) or none at all.
func (w *heldBackoffWorld) wantScans(t *testing.T, what string, scanned bool) {
	t.Helper()
	lists, gets := w.scans.take()
	if scanned && lists == 0 {
		t.Fatalf("%s: no manifest list, want the held promise tried again", what)
	}
	if !scanned && (lists != 0 || gets != 0) {
		t.Fatalf("%s: %d manifest lists and %d reads, want none inside the backoff window", what, lists, gets)
	}
}

// TestHeldPromiseBacksOffItsScanAndLogLine: a promise found held is not
// tried again for platformMintHeldRetry. Within that window the platform's
// requests make no manifest list or read and log nothing more, the promise
// still counts against capacity, and a create for its own ref is still
// refused. After the window one request tries it again, logs again and
// backs off again.
func TestHeldPromiseBacksOffItsScanAndLogLine(t *testing.T) {
	w := newHeldBackoffWorld(t)
	out := w.list(t)
	w.wantScans(t, "the first request", true)
	if n := w.heldLines(); n != 1 {
		t.Fatalf("held lines after the first request = %d, want 1:\n%s", n, w.logs)
	}
	if out["count"] != float64(1) {
		t.Fatalf("list count = %v, want the held promise counted", out["count"])
	}

	for i := 0; i < 5; i++ {
		w.advance(time.Minute - time.Second)
		if out := w.list(t); out["count"] != float64(1) {
			t.Fatalf("list count = %v inside the window, want the held promise counted", out["count"])
		}
	}
	w.wantScans(t, "five requests inside the window", false)
	if n := w.heldLines(); n != 1 {
		t.Fatalf("held lines inside the window = %d, want still 1:\n%s", n, w.logs)
	}
	if n := linkedCount(t, w.fx.st, w.acct.Sqid); n != 1 {
		t.Fatalf("LinkedCustomerCount = %d, want 1: the held promise keeps its slot", n)
	}

	// A create for the held ref is refused at once, without a rescan, and
	// adds no log line at all, however often it is retried.
	before := w.logLines()
	w.ownRefCreates(t, 3)
	w.wantScans(t, "the own-ref creates", false)
	if n := w.logLines() - before; n != 0 {
		t.Fatalf("own-ref creates inside the window logged %d lines, want none:\n%s", n, w.logs)
	}
	wantHeldPromise(t, w.fx, w.acct.Sqid, "4812", 1)

	// After the window one request tries again, logs and backs off again.
	w.advance(time.Minute)
	w.list(t)
	w.wantScans(t, "the first request after the window", true)
	if n := w.heldLines(); n != 2 {
		t.Fatalf("held lines after the window = %d, want 2:\n%s", n, w.logs)
	}
	w.list(t)
	w.list(t)
	w.wantScans(t, "requests after the retry", false)
	if n := w.heldLines(); n != 2 {
		t.Fatalf("held lines after the retry = %d, want still 2:\n%s", n, w.logs)
	}
	wantHeldPromise(t, w.fx, w.acct.Sqid, "4812", 1)

	// A window later, the first create for the held ref tries it: the held
	// line and the create's refusal, once each. Its retries log nothing.
	w.advance(platformMintHeldRetry)
	before = w.logLines()
	w.ownRefCreates(t, 1)
	w.wantScans(t, "the first own-ref create after the window", true)
	if n := w.logLines() - before; n != 2 || w.heldLines() != 3 ||
		!strings.Contains(w.logs.String(), `create customer for ref "4812" refused`) {
		t.Fatalf("the first own-ref create after the window logged %d lines, want the held line and the refusal:\n%s", n, w.logs)
	}
	before = w.logLines()
	w.ownRefCreates(t, 3)
	w.wantScans(t, "own-ref creates after the retry", false)
	if n := w.logLines() - before; n != 0 {
		t.Fatalf("own-ref creates after the retry logged %d lines, want none:\n%s", n, w.logs)
	}
	wantHeldPromise(t, w.fx, w.acct.Sqid, "4812", 1)
}

// TestHeldPromiseBackoffSurvivesAStalePrune is Astra's finding on the
// follow-ups: a request that read no pending mints must not prune with
// that list after a concurrent request has held a new promise. The first
// request is paused just as it prunes, and a second promise is reserved and
// held by another request. Prunes run under the platform lifecycle lock, so
// with the first request paused there the second waits for it; were the
// prune outside the lock, the second would hold its promise first and the
// stale prune would erase that backoff. Either way the entry must survive,
// and the next request must neither scan nor log.
func TestHeldPromiseBackoffSurvivesAStalePrune(t *testing.T) {
	w := newHeldBackoffWorld(t)
	ctx := context.Background()
	w.list(t)
	// The operator removes the first promise: nothing is pending, and its
	// entry is left for the next request's prune.
	if _, err := w.fx.st.db.ExecContext(ctx, `DELETE FROM platform_pending_mints WHERE platform = ?`, w.acct.Sqid); err != nil {
		t.Fatal(err)
	}
	w.scans.take()

	paused, resume := make(chan struct{}), make(chan struct{})
	// Only the first prune pauses; a later one (the second request's) goes
	// straight through.
	var pausedOnce atomic.Bool
	w.fx.srv.mintPruneEnter = func() {
		if pausedOnce.CompareAndSwap(false, true) {
			close(paused)
			<-resume
		}
	}
	first := w.listAsync()
	<-paused

	// A second promise, held for the same reason as the first.
	mintID := strings.Repeat("ef", 16)
	if err := w.fx.st.ReservePlatformMint(ctx, PendingMint{MintID: mintID, Platform: w.acct.Sqid, Ref: "4900", Name: "cafe",
		By: "service:" + w.acct.Sqid + "/cms", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if w.fx.srv.platformLocks.held(w.acct.Sqid) {
		// The paused prune holds the lock: the request holding the new
		// promise waits for it, so resume first.
		second := w.listAsync()
		close(resume)
		wantListed(t, "the paused request", <-first)
		wantListed(t, "the request holding the new promise", <-second)
	} else {
		w.list(t)
		close(resume)
		wantListed(t, "the paused request", <-first)
	}

	w.fx.srv.mintBackoffMu.Lock()
	_, ok := w.fx.srv.mintBackoff[mintID]
	w.fx.srv.mintBackoffMu.Unlock()
	if !ok {
		t.Fatalf("the new held promise's backoff entry is gone, want it kept")
	}
	w.scans.take()
	before := w.logLines()
	w.list(t)
	w.wantScans(t, "the request after the prune", false)
	if n := w.logLines() - before; n != 0 {
		t.Fatalf("the request after the prune logged %d lines, want none:\n%s", n, w.logs)
	}
}

// TestHeldPromiseFinishesAfterRepairOnceTheWindowEnds: an operator restores
// the missing manifest. A request inside the window still leaves the
// promise alone; the first one after it finishes the create, and clears
// its backoff.
func TestHeldPromiseFinishesAfterRepairOnceTheWindowEnds(t *testing.T) {
	w := newHeldBackoffWorld(t)
	w.list(t)
	w.wantScans(t, "the first request", true)

	other, err := w.fx.st.AccountBySqid(domains.Sqid(w.next))
	if err != nil || other == nil {
		t.Fatalf("the other account %+v %v", other, err)
	}
	if err := WriteAccountManifest(context.Background(), w.fx.rel, other.ID, other.Sqid, other.Name, other.CreatedAt); err != nil {
		t.Fatal(err)
	}

	w.advance(time.Minute)
	w.list(t)
	w.wantScans(t, "a request inside the window after the repair", false)
	if p := pendingMints(t, w.fx.st, w.acct.Sqid); len(p) != 1 {
		t.Fatalf("pending mints %+v inside the window, want the promise left alone", p)
	}

	w.advance(platformMintHeldRetry)
	if out := w.list(t); len(customersIn(t, out)) != 1 || out["count"] != float64(1) {
		t.Fatalf("list after the window = %v, want the repaired create finished", out)
	}
	w.wantScans(t, "the first request after the window", true)
	if p := pendingMints(t, w.fx.st, w.acct.Sqid); len(p) != 0 {
		t.Fatalf("pending mints %+v, want the repaired promise finished", p)
	}
	if n := w.heldLines(); n != 1 {
		t.Fatalf("held lines = %d, want only the first:\n%s", n, w.logs)
	}
	if n := w.backoffEntries(); n != 0 {
		t.Fatalf("backoff entries after the finish = %d, want none", n)
	}
	status, out, raw := createCustomer(t, w.fx.ts.URL, w.acct.Sqid, w.tok, map[string]any{"name": "shop", "ref": "4812"})
	if status != http.StatusOK || out["created"] != false {
		t.Fatalf("create 4812 after the repair = %d %s, want the finished customer", status, raw)
	}
}

// TestHeldPromiseRemovedByAnOperatorDropsItsBackoff: the backoff holds an
// entry only while its promise is pending. Once an operator removes the
// promise, the platform's next request drops the entry, inside the window.
func TestHeldPromiseRemovedByAnOperatorDropsItsBackoff(t *testing.T) {
	w := newHeldBackoffWorld(t)
	w.list(t)
	if n := w.backoffEntries(); n != 1 {
		t.Fatalf("backoff entries after the held finish = %d, want 1", n)
	}
	if _, err := w.fx.st.db.ExecContext(context.Background(), `DELETE FROM platform_pending_mints WHERE platform = ?`, w.acct.Sqid); err != nil {
		t.Fatal(err)
	}
	if out := w.list(t); out["count"] != float64(0) {
		t.Fatalf("list count = %v, want the removed promise gone", out["count"])
	}
	if n := w.backoffEntries(); n != 0 {
		t.Fatalf("backoff entries after the promise was removed = %d, want none", n)
	}
}
