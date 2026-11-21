package activator

// Fleet box restart (plan 2026-11-21-fleet-restart-wake, Task 1): the
// replica record observation's refusal (replicas.ErrFenced, bare or
// wrapped) is a refusal to every classifier, as the activator's own
// ErrFenced is. An always-on instance it refuses is tried again on the
// next resident tick with no backoff, and the refusal is journalled once
// per change of its text, never as a failed wake.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
)

// Every classifier reads a replica fence, bare or wrapped, as it reads the
// activator's own ErrFenced.
func TestReplicaFenceClassifiedAsTheActivatorsFence(t *testing.T) {
	for _, err := range []error{replicas.ErrFenced, fmt.Errorf("replica record: %w", replicas.ErrFenced)} {
		if got, want := residentFailure(err), residentFailure(ErrFenced); got != want || got {
			t.Errorf("residentFailure(%v) = %v, want %v", err, got, want)
		}
		if got, want := verdictOf(err), verdictOf(ErrFenced); got != want {
			t.Errorf("verdictOf(%v) = %v, want %v", err, got, want)
		}
		if got, want := classifyStep(context.TODO(), err), classifyStep(context.TODO(), ErrFenced); got != want {
			t.Errorf("classifyStep(%v) = %v, want %v", err, got, want)
		}
		for _, open := range []bool{false, true} {
			if got, want := classifyRelease(err, open), classifyRelease(ErrFenced, open); got != want {
				t.Errorf("classifyRelease(%v, %v) = %v, want %v", err, open, got, want)
			}
		}
		if journalledWakeFailure(err) {
			t.Errorf("%v is journalled as a failed wake", err)
		}
		if !replicaFenceRefusal(err) {
			t.Errorf("%v is not a replica fence refusal", err)
		}
	}
	if replicaFenceRefusal(ErrFenced) || replicaFenceRefusal(errors.New("store unreachable")) {
		t.Error("a replica fence refusal matched an error that is not one")
	}
}

// An always-on instance whose launch is refused with replicas.ErrFenced
// three times (twice bare, once wrapped) is tried on every resident tick
// with no backoff growth; the tick after the refusal stops starts it. A
// request meanwhile is answered as under a fence, not with the resident
// backoff. The refusal is journalled once, never as "wake failed", and the
// member gets no failed-wake event for it.
func TestResidentReplicaFenceRefusalRetriesEveryTick(t *testing.T) {
	host := "shop.example.com"
	rt := residentRoute(host)
	a, b, clk, _, sink, _ := residentService(t, time.Hour, rt)
	logs := captureLog(t)
	refusals := []error{replicas.ErrFenced, fmt.Errorf("replica record: %w", replicas.ErrFenced), replicas.ErrFenced}
	for i, refusal := range refusals {
		b.mu.Lock()
		b.acquireErr = refusal
		b.mu.Unlock()
		acquires := b.acquireCount()
		tickSettled(t, a)
		if b.acquireCount() != acquires+1 {
			t.Fatalf("tick %d: acquires %d, want %d: the tick did not try the start", i+1, b.acquireCount(), acquires+1)
		}
		if a.hasEntry(host) || b.startCount() != 0 {
			t.Fatalf("tick %d: started under a refusal", i+1)
		}
		st, _ := a.residentOf(host)
		if st.failures != 0 {
			t.Fatalf("tick %d: %d failures counted for a refusal", i+1, st.failures)
		}
		if d := retryIn(a, clk, host); d > 0 {
			t.Fatalf("tick %d: retry held back %s by a refusal", i+1, d)
		}
		if i == 0 {
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/", nil), rt, okHandler())
			if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "restarting") {
				t.Fatalf("request under a refusal: %d %q, want the fence's 503", rec.Code, rec.Body.String())
			}
			if st, _ := a.residentOf(host); st.failures != 0 || retryIn(a, clk, host) > 0 {
				t.Fatalf("a request's refused wake started a backoff: %+v", st)
			}
		}
		clk.advance(residentPoll)
	}
	b.mu.Lock()
	b.acquireErr = nil
	b.mu.Unlock()
	startResident(t, a, host)
	if b.startCount() != 1 {
		t.Fatalf("starts = %d, want 1", b.startCount())
	}
	if st, _ := a.residentOf(host); st.failures != 0 {
		t.Fatalf("state %+v after the start, want no failures", st)
	}
	out := logs.String()
	if strings.Contains(out, "wake failed") {
		t.Fatalf("a refusal was journalled as a failed wake:\n%s", out)
	}
	// Bare and wrapped differ in text, so each change is said once: the
	// bare text, the wrapped text, the bare text again.
	if n := strings.Count(out, "not started, refused: "+replicas.ErrFenced.Error()); n != 2 {
		t.Fatalf("bare refusal said %d times, want 2:\n%s", n, out)
	}
	if n := strings.Count(out, "not started, refused: replica record: "); n != 1 {
		t.Fatalf("wrapped refusal said %d times, want 1:\n%s", n, out)
	}
	for _, msg := range sink.msgs() {
		if strings.Contains(msg, replicas.ErrFenced.Error()) {
			t.Fatalf("member event for a refusal: %q", msg)
		}
	}
}

// The same refusal repeated is said once, and a start in between makes the
// next one said again.
func TestResidentReplicaFenceRefusalSaidOncePerChange(t *testing.T) {
	host := "shop.example.com"
	a, b, clk, _, _, _ := residentService(t, time.Hour, residentRoute(host))
	logs := captureLog(t)
	refuse := func(n int) {
		t.Helper()
		b.mu.Lock()
		b.acquireErr = replicas.ErrFenced
		b.mu.Unlock()
		for i := 0; i < n; i++ {
			tickSettled(t, a)
			clk.advance(residentPoll)
		}
	}
	refuse(4)
	if n := strings.Count(logs.String(), "not started, refused: "); n != 1 {
		t.Fatalf("four identical refusals said %d times, want 1:\n%s", n, logs.String())
	}
	b.mu.Lock()
	b.acquireErr = nil
	b.mu.Unlock()
	startResident(t, a, host)
	crashResident(t, a, b, host)
	clk.advance(residentBackoff(1, 0))
	refuse(1)
	if n := strings.Count(logs.String(), "not started, refused: "); n != 2 {
		t.Fatalf("a refusal after a start said %d times in all, want 2:\n%s", n, logs.String())
	}
}

// A genuine failure still backs off as before: an unclassified launch
// error (a store outage at the lease) counts, 1 s then 2 s, and no start
// is tried inside the backoff.
func TestResidentGenuineLaunchFailureStillBacksOff(t *testing.T) {
	host := "shop.example.com"
	a, b, clk, _, _, _ := residentService(t, time.Hour, residentRoute(host))
	captureLog(t)
	b.mu.Lock()
	b.acquireErr = errors.New("store unreachable")
	b.mu.Unlock()
	for i, want := range []time.Duration{time.Second, 2 * time.Second} {
		tickSettled(t, a)
		if st, _ := a.residentOf(host); st.failures != i+1 {
			t.Fatalf("failure %d: counted %d", i+1, st.failures)
		}
		if got := retryIn(a, clk, host); got != want {
			t.Fatalf("failure %d: retry in %s, want %s", i+1, got, want)
		}
		acquires := b.acquireCount()
		clk.advance(want - time.Nanosecond)
		tickSettled(t, a)
		if b.acquireCount() != acquires {
			t.Fatalf("failure %d: a start inside the backoff", i+1)
		}
		clk.advance(time.Nanosecond)
	}
}

// A wait for the instance's shared secrets that wraps a replica fence (the
// console refused the coordinator outright, escrow_authority.go) keeps its
// member event: it is not a replica fence refusal, so noteHeldWake tells
// the caller to report it, and the member reads the wait's own words
// (review round 1 P2-2). It is still no failure of the build.
func TestSecretsWaitWrappingAReplicaFenceKeepsItsMemberEvent(t *testing.T) {
	err := fmt.Errorf("%w: %w", errStatelessSecretsWaiting, replicas.ErrFenced)
	if replicaFenceRefusal(err) {
		t.Fatal("a secrets wait is read as a replica fence refusal")
	}
	if residentFailure(err) {
		t.Fatal("a secrets wait counts as a failure")
	}
	a := &Service{now: time.Now}
	logs := captureLog(t)
	for i := 0; i < 2; i++ {
		if !a.noteHeldWake("shop.example.com", err) {
			t.Fatalf("wake %d: the caller is told not to report a secrets wait", i+1)
		}
	}
	if strings.Contains(logs.String(), "not started, refused") {
		t.Fatalf("a secrets wait was journalled as a replica fence refusal:\n%s", logs.String())
	}
	if got := memberSafeWakeReason(err); got != errStatelessSecretsWaiting.Error() {
		t.Fatalf("member event %q, want the secrets wait's words", got)
	}
}
