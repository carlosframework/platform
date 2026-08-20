package host

// What is testable here without a live S3 is the GATING — who contends, who
// runs duties, and how the box behaves when it loses or never wins. The lock
// semantics themselves (a second claimant gets a *lease.HeldError; a dark
// holder cannot reclaim after failover) belong to internal/lease and are
// covered there against a real S3-compatible store — internal/lease's own
// fake (endpoint_test.go's newFakeS3) answers every GET with NoSuchKey, so it
// proves where the traffic goes and nothing about contention. This file
// deliberately invents no second fake S3: the election transport is injected
// as a seam instead.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// ---- helpers ---------------------------------------------------------------

// lockedBuffer is an io.Writer safe for the election goroutine and the test
// body to touch at once — log output is the assertion in the "stays quiet"
// tests, so it has to be read while the loop is still running.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// captureRacyLog redirects the standard logger for one test, through a
// mutexed buffer: unlike this package's other captureLog, the writer here is
// shared with a live election goroutine.
func captureRacyLog(t *testing.T) *lockedBuffer {
	t.Helper()
	buf := &lockedBuffer{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return buf
}

// quietLog silences the standard logger for a test that doesn't assert on it.
func quietLog(t *testing.T) {
	t.Helper()
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
}

// fakeLease stands in for *lease.Held: renewal health is a func the test
// flips, and releases are counted.
type fakeLease struct {
	mu       sync.Mutex
	err      error
	released int
}

func (f *fakeLease) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *fakeLease) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakeLease) Release(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released++
	return nil
}

func (f *fakeLease) releases() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.released
}

type acquireCall struct{ bucket, prefix, region string }

// acquirer records every acquisition attempt and answers from a per-attempt
// func, so a test can script "contended, contended, won".
type acquirer struct {
	mu     sync.Mutex
	calls  []acquireCall
	answer func(n int) (heldLease, error)
}

func (a *acquirer) acquire(_ context.Context, bucket, prefix, region string) (heldLease, error) {
	a.mu.Lock()
	a.calls = append(a.calls, acquireCall{bucket, prefix, region})
	n := len(a.calls)
	answer := a.answer
	a.mu.Unlock()
	return answer(n)
}

func (a *acquirer) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.calls)
}

func (a *acquirer) first() acquireCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls[0]
}

// contended is what a losing contender sees, wrapped exactly as
// lease.Acquire wraps it.
func contended() error {
	return fmt.Errorf("acquire lease: %w", &lease.HeldError{Owner: "other-box", ExpiresAt: time.Now().Add(time.Minute)})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// runElection starts hk.run in the background with fast timings and returns a
// stop func that cancels it and waits for the loop to exit.
func runElection(t *testing.T, hk *housekeeper) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hk.run(ctx)
	}()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("election loop did not exit after cancel")
		}
	}
	t.Cleanup(stop)
	return stop
}

func fastHousekeeper(getenv func(string) string, a *acquirer) *housekeeper {
	hk := newHousekeeper(getenv, a.acquire)
	hk.retry = time.Millisecond
	hk.poll = time.Millisecond
	return hk
}

// ---- duty gating -----------------------------------------------------------

func TestRunHousekeeperDutiesRunsEachDutyOncePerTickWhenHeld(t *testing.T) {
	quietLog(t)
	a, b := 0, 0
	runHousekeeperDuties(context.Background(), func() bool { return true },
		housekeeperDuty{"a", func(context.Context) error { a++; return nil }},
		housekeeperDuty{"b", func(context.Context) error { b++; return nil }},
	)
	if a != 1 || b != 1 {
		t.Fatalf("duty runs = (%d, %d), want (1, 1)", a, b)
	}
}

func TestRunHousekeeperDutiesSkipsQuietlyWhenNotHeld(t *testing.T) {
	buf := captureRacyLog(t)
	ran := 0
	runHousekeeperDuties(context.Background(), func() bool { return false },
		housekeeperDuty{"retention pass", func(context.Context) error { ran++; return nil }},
	)
	if ran != 0 {
		t.Fatalf("duty ran %d times on a non-holder, want 0", ran)
	}
	// Not holding the lease is the NORMAL state on every box but one, every
	// tick, forever: a log line here would bury the log.
	if out := buf.String(); out != "" {
		t.Fatalf("non-holder logged %q, want silence", out)
	}
}

func TestRunHousekeeperDutiesLogsOneDutysErrorAndRunsTheRest(t *testing.T) {
	buf := captureRacyLog(t)
	later := 0
	runHousekeeperDuties(context.Background(), func() bool { return true },
		housekeeperDuty{"retention pass", func(context.Context) error { return errors.New("boom") }},
		housekeeperDuty{"later duty", func(context.Context) error { later++; return nil }},
	)
	if later != 1 {
		t.Fatalf("later duty ran %d times, want 1 — one duty's error must not stop the next", later)
	}
	out := buf.String()
	if !strings.Contains(out, "retention pass") || !strings.Contains(out, "boom") {
		t.Fatalf("log = %q, want the failing duty's name and error", out)
	}
}

// ---- who contends ----------------------------------------------------------

func TestHousekeeperFleetBoxNeverAttemptsAcquisition(t *testing.T) {
	quietLog(t)
	a := &acquirer{answer: func(int) (heldLease, error) { return &fakeLease{}, nil }}
	hk := fastHousekeeper(envFunc(map[string]string{
		"CARLOS_FLEET":             "acme",
		"CARLOS_DEPLOYMENT_BUCKET": "dep-bucket",
	}), a)

	// run returns immediately on a fleet box — nothing to loop over.
	hk.run(context.Background())

	if a.count() != 0 {
		t.Fatalf("fleet box attempted acquisition %d times, want 0", a.count())
	}
	if hk.held() {
		t.Fatal("fleet box reports holding the housekeeper lease")
	}
}

func TestHousekeeperWithNoDeploymentStoreNeverHolds(t *testing.T) {
	quietLog(t)
	a := &acquirer{answer: func(int) (heldLease, error) { return &fakeLease{}, nil }}
	hk := fastHousekeeper(envFunc(map[string]string{}), a)

	hk.run(context.Background())

	if a.count() != 0 {
		t.Fatalf("storeless box attempted acquisition %d times, want 0", a.count())
	}
	if hk.held() {
		t.Fatal("storeless box reports holding the housekeeper lease")
	}
}

func TestHousekeeperDirDeploymentIsItsOwnHousekeeper(t *testing.T) {
	quietLog(t)
	a := &acquirer{answer: func(int) (heldLease, error) { return &fakeLease{}, nil }}
	hk := fastHousekeeper(envFunc(map[string]string{"CARLOS_DEPLOYMENT_DIR": t.TempDir()}), a)

	hk.run(context.Background())

	if a.count() != 0 {
		t.Fatalf("dir deployment attempted acquisition %d times, want 0 — there is no bucket to elect in", a.count())
	}
	if !hk.held() {
		t.Fatal("dir deployment does not hold: a directory-backed deployment is one box by construction and must keep pruning")
	}
}

// ---- the election ----------------------------------------------------------

func TestHousekeeperAcquiresTheDeploymentLeaseAndHolds(t *testing.T) {
	quietLog(t)
	a := &acquirer{answer: func(int) (heldLease, error) { return &fakeLease{}, nil }}
	hk := fastHousekeeper(envFunc(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "dep-bucket"}), a)
	runElection(t, hk)

	waitFor(t, "the lease to be held", hk.held)

	got := a.first()
	want := acquireCall{bucket: "dep-bucket", prefix: housekeeperLeasePrefix, region: ""}
	if got != want {
		t.Fatalf("acquire call = %+v, want %+v", got, want)
	}
	if housekeeperLeasePrefix != "control/housekeeper-lease" {
		t.Fatalf("lease prefix = %q, want control/housekeeper-lease (lock.json lands under it)", housekeeperLeasePrefix)
	}
}

func TestHousekeeperLosingTheElectionIsQuietAndKeepsTrying(t *testing.T) {
	buf := captureRacyLog(t)
	a := &acquirer{answer: func(int) (heldLease, error) { return nil, contended() }}
	hk := fastHousekeeper(envFunc(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "dep-bucket"}), a)
	// The arming line is not what this test is about; drop everything logged
	// before the loop starts contending.
	runElection(t, hk)

	waitFor(t, "several acquisition attempts", func() bool { return a.count() >= 3 })

	if hk.held() {
		t.Fatal("a losing contender reports holding the lease")
	}
	// Contention is normal on every tick a box doesn't win: an error loop
	// here would be a line every retry, forever, on N-1 boxes.
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.Contains(line, "lease acquire") {
			t.Fatalf("contention logged as a failure: %q", line)
		}
	}
}

func TestHousekeeperLogsARealAcquireFailure(t *testing.T) {
	buf := captureRacyLog(t)
	a := &acquirer{answer: func(int) (heldLease, error) { return nil, errors.New("no credentials") }}
	hk := fastHousekeeper(envFunc(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "dep-bucket"}), a)
	runElection(t, hk)

	waitFor(t, "the failure to be logged", func() bool { return strings.Contains(buf.String(), "no credentials") })

	if hk.held() {
		t.Fatal("a box that could not acquire reports holding the lease")
	}
}

func TestHousekeeperStandsDownWhenRenewalFails(t *testing.T) {
	quietLog(t)
	first := &fakeLease{}
	third := &fakeLease{}
	// The takeover, scripted: this box holds, loses renewal, and finds the
	// lock already taken by whoever won it after expiry — for as long as the
	// test says so. That middle state is what makes "stood down" observable
	// at all: if a lease were waiting on the very next attempt, the box would
	// be holding again within a retry and a housekeeper that never cleared
	// its flag would look identical to one that did.
	var freed atomic.Bool
	a := &acquirer{answer: func(n int) (heldLease, error) {
		switch {
		case n == 1:
			return first, nil
		case !freed.Load():
			return nil, contended()
		default:
			return third, nil
		}
	}}
	hk := fastHousekeeper(envFunc(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "dep-bucket"}), a)
	runElection(t, hk)

	waitFor(t, "the first lease to be held", hk.held)

	// Renewal fails: leadership is lost, so this box must stop reporting
	// itself as the housekeeper — a stale holder still running duties (or,
	// from Part 2, still issuing certs) against a lease another box now owns
	// is the whole reason this check exists.
	first.fail(errors.New("renew: precondition failed"))
	waitFor(t, "the stand-down", func() bool { return !hk.held() })
	waitFor(t, "a fresh acquisition attempt", func() bool { return a.count() > 1 })

	// A lost lease is NOT released: our etag is stale, and the TTL is what
	// hands it over.
	if first.releases() != 0 {
		t.Fatalf("released a lost lease %d times, want 0", first.releases())
	}

	// And it recovers on its own once the lock frees up again.
	freed.Store(true)
	waitFor(t, "the lease to be won back", hk.held)
	if third.releases() != 0 {
		t.Fatalf("released the recovered lease %d times, want 0 while still holding it", third.releases())
	}
}

func TestHousekeeperReleasesTheLeaseOnShutdown(t *testing.T) {
	quietLog(t)
	held := &fakeLease{}
	a := &acquirer{answer: func(int) (heldLease, error) { return held, nil }}
	hk := fastHousekeeper(envFunc(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "dep-bucket"}), a)
	stop := runElection(t, hk)

	waitFor(t, "the lease to be held", hk.held)
	stop()

	if hk.held() {
		t.Fatal("still reports holding the lease after shutdown")
	}
	if held.releases() != 1 {
		t.Fatalf("releases = %d, want 1 — a graceful stand-down hands the lease over immediately", held.releases())
	}
}

// ---- the process-wide flag -------------------------------------------------

func TestHousekeeperHeldIsFalseBeforeAnyElectionIsArmed(t *testing.T) {
	if housekeeperHeld() {
		t.Fatal("housekeeperHeld() is true with no housekeeper armed")
	}
}
