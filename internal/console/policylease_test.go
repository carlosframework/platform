package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
)

// fakePolicyLease is a PolicyLease whose health the test sets.
type fakePolicyLease struct {
	mu       sync.Mutex
	err      error
	safe     time.Time
	safeErr  error
	lost     chan struct{}
	releases int
	// onRelease, when set, runs at the start of Release.
	onRelease func()
}

func newFakePolicyLease() *fakePolicyLease {
	return &fakePolicyLease{safe: time.Now().Add(10 * time.Minute), lost: make(chan struct{})}
}

func (f *fakePolicyLease) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *fakePolicyLease) Release(context.Context) error {
	f.mu.Lock()
	hook := f.onRelease
	f.releases++
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

func (f *fakePolicyLease) setOnRelease(hook func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onRelease = hook
}

func (f *fakePolicyLease) Lost() <-chan struct{} { return f.lost }

func (f *fakePolicyLease) SafeUntil() (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.safe, f.safeErr
}

func (f *fakePolicyLease) set(err error, safe time.Time, safeErr error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err, f.safe, f.safeErr = err, safe, safeErr
}

func (f *fakePolicyLease) released() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.releases
}

type policyLeaseCall struct {
	bucket, prefix string
	ttl            time.Duration
}

// fakePolicyLeaser records its calls and hands out a fresh fake lease per
// call, or fails with err when it is set. With entered set, a call signals it
// and then blocks until its context ends, and still returns a lease: the
// worst case, an acquisition that won just as it was cancelled.
type fakePolicyLeaser struct {
	mu      sync.Mutex
	calls   []policyLeaseCall
	leases  []*fakePolicyLease
	err     error
	entered chan struct{}
}

func (f *fakePolicyLeaser) leaser(ctx context.Context, bucket, prefix string, ttl time.Duration) (PolicyLease, error) {
	f.mu.Lock()
	f.calls = append(f.calls, policyLeaseCall{bucket, prefix, ttl})
	err, entered := f.err, f.entered
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if entered != nil {
		close(entered)
		<-ctx.Done()
	}
	l := newFakePolicyLease()
	f.mu.Lock()
	f.leases = append(f.leases, l)
	f.mu.Unlock()
	return l, nil
}

func (f *fakePolicyLeaser) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakePolicyLeaser) lease(i int) *fakePolicyLease {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leases[i]
}

// policyLogRecorder captures the writer's log lines so the expected ones
// are asserted on rather than printed.
type policyLogRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *policyLogRecorder) logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

func (r *policyLogRecorder) has(t *testing.T, sub string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.lines {
		if strings.Contains(l, sub) {
			return
		}
	}
	t.Errorf("no log line contains %q; got %q", sub, r.lines)
}

func policyLeaseServer(f *fakePolicyLeaser) (*Server, *policyLogRecorder) {
	rec := &policyLogRecorder{}
	return &Server{cfg: Config{Bucket: "deploy", PolicyLease: f.leaser}, policyLog: rec.logf}, rec
}

func wantPolicyRefusal(t *testing.T, ref *doorRefusal, msg string) {
	t.Helper()
	if ref == nil {
		t.Fatalf("no refusal, want 503 %q", msg)
	}
	if ref.Status != http.StatusServiceUnavailable || ref.Msg != msg {
		t.Fatalf("refusal %d %q, want 503 %q", ref.Status, ref.Msg, msg)
	}
}

func TestPolicyWriterIsSoleWithoutABucket(t *testing.T) {
	t.Parallel()
	f := &fakePolicyLeaser{}
	s := &Server{cfg: Config{PolicyLease: f.leaser}}
	h, ref := s.policyWriter(context.Background())
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	if h.n != 1 || !h.sole || h.lease != nil {
		t.Fatalf("holding %+v, want {1 true nil}", h)
	}
	if f.callCount() != 0 {
		t.Fatalf("the leaser was called %d times on a directory deployment", f.callCount())
	}
	if !s.policyHeld() {
		t.Fatal("policyHeld false on a sole console")
	}
}

func TestPolicyWriterRefusesWithoutALeaser(t *testing.T) {
	t.Parallel()
	s := &Server{cfg: Config{Bucket: "deploy"}}
	_, ref := s.policyWriter(context.Background())
	wantPolicyRefusal(t, ref, policyLeaseMissingMsg)
	if s.policyHeld() {
		t.Fatal("policyHeld true without a leaser")
	}
}

func TestPolicyWriterAcquiresLazilyAndKeepsTheHolding(t *testing.T) {
	t.Parallel()
	f := &fakePolicyLeaser{}
	s, rec := policyLeaseServer(f)
	if f.callCount() != 0 || s.policyHeld() {
		t.Fatalf("a new server: %d calls, held %v", f.callCount(), s.policyHeld())
	}

	h, ref := s.policyWriter(context.Background())
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	want := policyLeaseCall{"deploy", "control/app-policy-lease", lease.LeaseTTL}
	if f.callCount() != 1 || f.calls[0] != want {
		t.Fatalf("calls %+v, want [%+v]", f.calls, want)
	}
	if h.n != 1 || h.sole || h.lease != PolicyLease(f.lease(0)) {
		t.Fatalf("holding %+v", h)
	}
	if !s.policyHeld() {
		t.Fatal("policyHeld false while held")
	}

	h, ref = s.policyWriter(context.Background())
	if ref != nil || h.n != 1 || f.callCount() != 1 {
		t.Fatalf("second call: holding %+v, refusal %+v, %d calls", h, ref, f.callCount())
	}

	f.lease(0).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
	if s.policyHeld() {
		t.Fatal("policyHeld true once Err is set")
	}
	h, ref = s.policyWriter(context.Background())
	if ref != nil {
		t.Fatalf("refused after a lost renewal: %+v", ref)
	}
	if got := f.lease(0).released(); got != 1 {
		t.Fatalf("the lost lease was released %d times, want 1", got)
	}
	if f.callCount() != 2 || h.n != 2 || h.lease != PolicyLease(f.lease(1)) {
		t.Fatalf("after loss: %d calls, holding %+v", f.callCount(), h)
	}
	if !s.policyHeld() {
		t.Fatal("policyHeld false on the fresh holding")
	}
	rec.has(t, "console: policy writer lease lost: renewal lost")
}

func TestPolicyWriterNamesTheHolder(t *testing.T) {
	t.Parallel()
	t1 := time.Date(2026, 10, 25, 14, 30, 0, 0, time.FixedZone("x", 3600))
	f := &fakePolicyLeaser{err: fmt.Errorf("acquire lease: %w", &lease.HeldError{Owner: "console-b:4242", ExpiresAt: t1})}
	s, rec := policyLeaseServer(f)
	_, ref := s.policyWriter(context.Background())
	if ref == nil || ref.Status != http.StatusServiceUnavailable {
		t.Fatalf("refusal %+v, want 503", ref)
	}
	if !strings.Contains(ref.Msg, "another console (console-b:4242)") || !strings.Contains(ref.Msg, t1.UTC().Format(time.RFC3339)) {
		t.Fatalf("refusal %q does not name the holder and its expiry", ref.Msg)
	}
	if ref.Msg != fmt.Sprintf(policyLeaseHeldMsg, "console-b:4242", "2026-10-25T13:30:00Z") {
		t.Fatalf("refusal %q", ref.Msg)
	}
	if s.policyHeld() {
		t.Fatal("policyHeld true after a refused acquire")
	}

	f.mu.Lock()
	f.err = errors.New("dial tcp: no route to host")
	f.mu.Unlock()
	_, ref = s.policyWriter(context.Background())
	wantPolicyRefusal(t, ref, policyLeaseUnavailableMsg)
	rec.has(t, "console: policy writer lease: dial tcp: no route to host")
}

// A lock with no owner still names its expiry, and never reads
// "another console ()".
func TestPolicyWriterHolderWithNoOwner(t *testing.T) {
	t.Parallel()
	t1 := time.Date(2026, 10, 25, 14, 30, 0, 0, time.FixedZone("x", 3600))
	for _, owner := range []string{"", "  "} {
		f := &fakePolicyLeaser{err: fmt.Errorf("acquire lease: %w", &lease.HeldError{Owner: owner, ExpiresAt: t1})}
		s, _ := policyLeaseServer(f)
		_, ref := s.policyWriter(context.Background())
		if ref == nil || ref.Status != http.StatusServiceUnavailable {
			t.Fatalf("owner %q: refusal %+v, want 503", owner, ref)
		}
		if want := fmt.Sprintf(policyLeaseHeldNoOwnerMsg, "2026-10-25T13:30:00Z"); ref.Msg != want {
			t.Fatalf("owner %q: refusal %q, want %q", owner, ref.Msg, want)
		}
		if strings.Contains(ref.Msg, "()") {
			t.Fatalf("owner %q: refusal %q names an empty owner", owner, ref.Msg)
		}
	}
}

func TestReleasePolicyWriterEndsTheHolding(t *testing.T) {
	t.Parallel()
	f := &fakePolicyLeaser{}
	s, _ := policyLeaseServer(f)
	if _, ref := s.policyWriter(context.Background()); ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	s.ReleasePolicyWriter(context.Background())
	if got := f.lease(0).released(); got != 1 {
		t.Fatalf("released %d times, want 1", got)
	}
	if s.policyHeld() {
		t.Fatal("policyHeld true after ReleasePolicyWriter")
	}
	s.ReleasePolicyWriter(context.Background())
	if got := f.lease(0).released(); got != 1 {
		t.Fatalf("a second ReleasePolicyWriter released again: %d", got)
	}

	// Nothing held: nothing to release, and the console still stops.
	idle := &fakePolicyLeaser{}
	is, _ := policyLeaseServer(idle)
	is.ReleasePolicyWriter(context.Background())
	_, ref := is.policyWriter(context.Background())
	wantPolicyRefusal(t, ref, policyLeaseUnavailableMsg)
	if idle.callCount() != 0 {
		t.Fatalf("a stopped console called the leaser %d times", idle.callCount())
	}
}

// Astra plan R3-1. Fails if any check is dropped.
func TestPolicyAttemptBindsToTheSameLiveHolding(t *testing.T) {
	t.Parallel()
	bg := context.Background()

	// Sole: the caller's context, untouched.
	sole := &Server{}
	sh, _ := sole.policyWriter(bg)
	actx, cancel, ref := sole.policyAttempt(bg, sh)
	if ref != nil || actx != bg {
		t.Fatalf("sole: ctx %v, refusal %+v", actx, ref)
	}
	if _, ok := actx.Deadline(); ok {
		t.Fatal("sole: a deadline was set")
	}
	cancel()

	f := &fakePolicyLeaser{}
	s, rec := policyLeaseServer(f)
	attempt := func(h policyHolding) (context.Context, *doorRefusal) {
		t.Helper()
		actx, cancel, ref := s.policyAttempt(bg, h)
		t.Cleanup(cancel)
		return actx, ref
	}
	wantWindow := func(actx context.Context, before time.Time) {
		t.Helper()
		dl, ok := actx.Deadline()
		if !ok {
			t.Fatal("no deadline on the attempt context")
		}
		if dl.Before(before.Add(policyAttemptWindow)) || dl.After(time.Now().Add(policyAttemptWindow)) {
			t.Fatalf("deadline %v is not policyAttemptWindow from now (%v)", dl, before)
		}
	}

	h1, ref := s.policyWriter(bg)
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	l1 := f.lease(0)

	// Healthy, safe 10 minutes out: the window bounds the attempt.
	before := time.Now()
	actx, ref = attempt(h1)
	if ref != nil {
		t.Fatalf("healthy holding refused: %+v", ref)
	}
	wantWindow(actx, before)

	// Safe 30 minutes out: still the window, never longer.
	l1.set(nil, time.Now().Add(30*time.Minute), nil)
	before = time.Now()
	actx, ref = attempt(h1)
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	wantWindow(actx, before)

	// Safe inside the window: refused, and the holding ends.
	l1.set(nil, time.Now().Add(8*time.Second), nil)
	_, ref = attempt(h1)
	wantPolicyRefusal(t, ref, policyLeaseLostMsg)
	if l1.released() != 1 || s.policyHeld() {
		t.Fatalf("a refused holding did not end: released %d, held %v", l1.released(), s.policyHeld())
	}

	// SafeUntil failing: refused.
	h2, ref := s.policyWriter(bg)
	if ref != nil || h2.n != 2 {
		t.Fatalf("holding %+v, refusal %+v", h2, ref)
	}
	l2 := f.lease(1)
	l2.set(nil, time.Now().Add(10*time.Minute), errors.New("lease spent"))
	_, ref = attempt(h2)
	wantPolicyRefusal(t, ref, policyLeaseLostMsg)

	// Err set: refused.
	h3, ref := s.policyWriter(bg)
	if ref != nil || h3.n != 3 {
		t.Fatalf("holding %+v, refusal %+v", h3, ref)
	}
	l3 := f.lease(2)
	l3.set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
	_, ref = attempt(h3)
	wantPolicyRefusal(t, ref, policyLeaseLostMsg)

	// A later holding does not revive an earlier one, even one whose lease
	// looks healthy again.
	h4, ref := s.policyWriter(bg)
	if ref != nil || h4.n != 4 {
		t.Fatalf("holding %+v, refusal %+v", h4, ref)
	}
	l3.set(nil, time.Now().Add(10*time.Minute), nil)
	if _, ref = attempt(h3); ref == nil {
		t.Fatal("an earlier holding was accepted after a later one began")
	}
	wantPolicyRefusal(t, ref, policyLeaseLostMsg)
	if _, ref = attempt(h1); ref == nil {
		t.Fatal("holding 1 was accepted while holding 4 is current")
	}
	actx, ref = attempt(h4)
	if ref != nil {
		t.Fatalf("the live holding was refused: %+v", ref)
	}

	// The lease's Lost channel closing ends the attempt at once.
	select {
	case <-actx.Done():
		t.Fatal("the attempt context ended before the lease was lost")
	default:
	}
	close(f.lease(3).lost)
	select {
	case <-actx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the attempt context outlived the lease's Lost")
	}
	// And a lease already lost refuses the next attempt outright.
	_, ref = attempt(h4)
	wantPolicyRefusal(t, ref, policyLeaseLostMsg)
	for _, why := range []string{"lost: safe until", "lost: lease spent", "lost: renewal lost", "lost: the lease reported lost"} {
		rec.has(t, "console: policy writer lease "+why)
	}
}

// Review fix round 1, item 1: ending a holding cancels every attempt issued
// under it before its lease is released, on each path that ends one. The
// real lease's Lost does not close on an explicit release, so without this an
// attempt could still be writing after another console took the lock.
func TestPolicyHoldingEndCancelsItsAttemptsFirst(t *testing.T) {
	t.Parallel()
	bg := context.Background()
	f := &fakePolicyLeaser{}
	s, _ := policyLeaseServer(f)

	// wantCancelledAtRelease arms l so that its Release records whether each
	// of the attempt contexts had already ended.
	wantCancelledAtRelease := func(l *fakePolicyLease, ctxs ...context.Context) func() {
		var mu sync.Mutex
		var live []int
		called := false
		l.setOnRelease(func() {
			mu.Lock()
			defer mu.Unlock()
			called = true
			for i, c := range ctxs {
				if c.Err() == nil {
					live = append(live, i)
				}
			}
		})
		return func() {
			t.Helper()
			mu.Lock()
			defer mu.Unlock()
			if !called {
				t.Fatal("the lease was not released")
			}
			if len(live) > 0 {
				t.Fatalf("attempts %v were still live when the lease was released", live)
			}
		}
	}
	attempt := func(h policyHolding) context.Context {
		t.Helper()
		actx, cancel, ref := s.policyAttempt(bg, h)
		if ref != nil {
			t.Fatalf("refused: %+v", ref)
		}
		t.Cleanup(cancel)
		return actx
	}

	// The safe window running short ends the holding from another attempt.
	h1, _ := s.policyWriter(bg)
	a, b := attempt(h1), attempt(h1)
	check := wantCancelledAtRelease(f.lease(0), a, b)
	f.lease(0).set(nil, time.Now().Add(8*time.Second), nil)
	if _, _, ref := s.policyAttempt(bg, h1); ref == nil {
		t.Fatal("a short safe window was accepted")
	}
	check()

	// A lost renewal ends it from policyWriter.
	h2, _ := s.policyWriter(bg)
	c := attempt(h2)
	check = wantCancelledAtRelease(f.lease(1), c)
	f.lease(1).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
	if h3, ref := s.policyWriter(bg); ref != nil || h3.n != 3 {
		t.Fatalf("holding %+v, refusal %+v", h3, ref)
	}
	check()

	// The stand-down ends it from ReleasePolicyWriter.
	h3, _ := s.policyWriter(bg)
	d := attempt(h3)
	check = wantCancelledAtRelease(f.lease(2), d)
	s.ReleasePolicyWriter(bg)
	check()
	if !errors.Is(d.Err(), context.Canceled) {
		t.Fatalf("attempt context: %v, want canceled", d.Err())
	}
}

// Review fix round 2: a caller ending its own attempt while the holding
// ends. The attempt's cancel is paused between its two steps (cancel and
// unregister) by a seam; the holding ends during the pause. Whichever order
// the steps run in, the lease must not be released while the attempt is
// live: with unregister first, termination would find nothing to cancel.
func TestPolicyAttemptCancelRacingTheHoldingEnd(t *testing.T) {
	t.Parallel()
	bg := context.Background()
	f := &fakePolicyLeaser{}
	s, _ := policyLeaseServer(f)
	paused, resume := make(chan struct{}), make(chan struct{})
	s.policyAttemptEnding = func() {
		close(paused)
		<-resume
	}

	h, _ := s.policyWriter(bg)
	actx, cancel, ref := s.policyAttempt(bg, h)
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	liveAtRelease := make(chan bool, 1)
	f.lease(0).setOnRelease(func() { liveAtRelease <- actx.Err() == nil })

	ended := make(chan struct{})
	go func() {
		cancel()
		close(ended)
	}()
	<-paused
	s.ReleasePolicyWriter(bg)
	close(resume)
	<-ended

	select {
	case live := <-liveAtRelease:
		if live {
			t.Fatal("the lease was released while the attempt was live")
		}
	default:
		t.Fatal("the stand-down did not release the lease")
	}
}

// Review fix round 1, item 2: a stand-down while an acquisition is in flight
// cancels it, waits for it, and releases the lease it won anyway before
// returning; and nothing acquires afterwards. The leaser blocks until its
// context ends, so the order is fixed without sleeps.
func TestReleasePolicyWriterStopsAnAcquisitionInFlight(t *testing.T) {
	t.Parallel()
	bg := context.Background()
	f := &fakePolicyLeaser{entered: make(chan struct{})}
	s, rec := policyLeaseServer(f)

	type result struct {
		h   policyHolding
		ref *doorRefusal
	}
	res := make(chan result, 1)
	go func() {
		h, ref := s.policyWriter(bg)
		res <- result{h, ref}
	}()
	<-f.entered
	s.ReleasePolicyWriter(bg)

	if got := f.lease(0).released(); got != 1 {
		t.Fatalf("the lease won during the stand-down was released %d times before it returned, want 1", got)
	}
	r := <-res
	wantPolicyRefusal(t, r.ref, policyLeaseUnavailableMsg)
	if s.policyHeld() {
		t.Fatal("policyHeld true after the stand-down")
	}
	rec.has(t, "acquired while stopping")

	_, ref := s.policyWriter(bg)
	wantPolicyRefusal(t, ref, policyLeaseUnavailableMsg)
	if f.callCount() != 1 {
		t.Fatalf("the leaser was called %d times; a stopping console must not acquire", f.callCount())
	}
}
