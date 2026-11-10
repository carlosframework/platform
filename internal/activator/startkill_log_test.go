package activator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
)

// #861: a start the activator refuses after root was asked ends in a kill
// of the unit, and until now nothing in the journal said why: on Tito's
// staging box (#854) the only trace was systemd's "SIGKILL ... on client
// request" once a minute. These tests hold the two lines that now explain
// it: the kill site's, and the failed wake's.

// startKillLog captures the standard logger's output safely, since the
// activator's own goroutines may log while a test reads.
type startKillLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *startKillLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *startKillLog) lines(substr string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(l.buf.String(), "\n") {
		if strings.Contains(line, substr) {
			out = append(out, line)
		}
	}
	return out
}

func captureLogLocked(t *testing.T) *startKillLog {
	t.Helper()
	l := &startKillLog{}
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(l)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	return l
}

// mismatchRootfsCtl answers a rootfs start with another host's unit, the
// shape of an identity check that refuses root's answer (#854's
// EXEC-SANDBOX-MISMATCH).
type mismatchRootfsCtl struct{ *fakeControl }

func (c mismatchRootfsCtl) StartRootfs(ctx context.Context, host string, gen uint64, max int64, img instancectl.StagedImage) (instancectl.StartResponse, error) {
	got, err := c.fakeControl.StartRootfs(ctx, host, gen, max, img)
	got.Unit = instancectl.RootfsGenUnitName("other.example.com", gen)
	return got, err
}

func TestARefusedRootfsGenerationStartSaysWhyBeforeItsKill(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(b *ExecBackend, ctl *fakeControl)
		want string
	}{
		{"identity mismatch", func(b *ExecBackend, ctl *fakeControl) { b.Control = mismatchRootfsCtl{ctl} }, "EXEC-SANDBOX-MISMATCH"},
		{"no invocation", func(_ *ExecBackend, ctl *fakeControl) { ctl.inv = "" }, "exited"},
		{"start error", func(_ *ExecBackend, ctl *fakeControl) {
			ctl.startErr = errors.New("instance control /start: 502: bus timeout")
		}, "bus timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogLocked(t)
			b, ctl := newRootfsBackend(t)
			b.GenContainment = true
			b.CgroupEvents = func(string, string) (bool, bool, error) { return false, false, nil }
			tc.set(b, ctl)
			rt := rootfsRoute(b)
			// The reason is in the journal before the kill is asked for.
			loggedFirst := false
			prevHook := ctl.stopHook
			ctl.stopHook = func(host string, role instancectl.Role) {
				loggedFirst = len(logs.lines("killing it")) == 1
				if prevHook != nil {
					prevHook(host, role)
				}
			}
			if _, _, err := b.StartGen(context.Background(), rt, 4, true); err == nil {
				t.Fatal("started")
			}
			ctl.mustHaveCallPrefix(t, "stop-rootfs "+rt.Host+" role=run gen=4 worker= kill=true")
			unit := instancectl.RootfsGenUnitName(rt.Host, 4)
			got := logs.lines("killing it")
			if len(got) != 1 || !strings.Contains(got[0], unit) || !strings.Contains(got[0], tc.want) {
				t.Errorf("kill-site lines = %q, want one naming %s and %q", got, unit, tc.want)
			}
			if !loggedFirst {
				t.Error("the kill was asked for before its reason was logged")
			}
		})
	}
}

func TestARefusedBinaryGenerationStartSaysWhyBeforeItsKill(t *testing.T) {
	logs := captureLogLocked(t)
	ctl := &fakeControl{}
	b, rt, _, _ := genStartFixture(t, ctl)
	if _, _, err := b.StartGen(context.Background(), rt, 7, false); err == nil {
		t.Fatal("a start with no invocation succeeded")
	}
	got := logs.lines("killing it")
	if len(got) != 1 || !strings.Contains(got[0], instancectl.GenUnitName(rt.Host, 7)) || !strings.Contains(got[0], "exited") {
		t.Errorf("kill-site lines = %q", got)
	}
}

// A failed wake reaches the journal: at once the first time, then at most
// once a minute per host with a count of the failures in between, and at
// once again after a wake that worked. A routine refusal (a fence) is not
// a failure and writes nothing.
func TestAFailedWakeIsLoggedAndRateLimited(t *testing.T) {
	logs := captureLogLocked(t)
	a, b, clk, reg := testActivator(t, time.Minute)
	defer reg.Close()
	const host = "shop.example.com"
	wakeOnce := func() { _, _ = a.beginRequest(context.Background(), testRoute(host)) }
	failed := func() []string { return logs.lines("activator: " + host + ": wake failed") }

	b.mu.Lock()
	b.startErr = errors.New("start unit: boom")
	b.mu.Unlock()
	for range 3 {
		wakeOnce()
	}
	if got := failed(); len(got) != 1 || !strings.Contains(got[0], "boom") {
		t.Fatalf("after three failures in one minute: %q, want one line with the reason", got)
	}

	clk.advance(wakeFailureLogEvery + time.Second)
	wakeOnce()
	got := failed()
	if len(got) != 2 || !strings.Contains(got[1], "2 more since") {
		t.Fatalf("a minute later: %q, want a second line counting the 2 unlogged failures", got)
	}

	b.mu.Lock()
	b.startErr = nil
	b.mu.Unlock()
	wakeOnce()
	waitFor(t, "the wake to finish", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		e := a.entries[host]
		return e != nil && e.state == actAwake
	})
	a.mu.Lock()
	if e := a.entries[host]; e != nil {
		a.beginStopLocked(e, StopIdle)
	}
	a.mu.Unlock()
	waitFor(t, "the stop to finish", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.entries[host] == nil
	})
	b.mu.Lock()
	b.startErr = errors.New("start unit: boom again")
	b.mu.Unlock()
	wakeOnce()
	if got := failed(); len(got) != 3 || !strings.Contains(got[2], "boom again") || strings.Contains(got[2], "more since") {
		t.Fatalf("after a good wake: %q, want a third line at once, with no carried count", got)
	}

	const fenced = "fenced.example.com"
	b.mu.Lock()
	b.startErr = fmt.Errorf("start: %w", ErrFenced)
	b.mu.Unlock()
	_, _ = a.beginRequest(context.Background(), testRoute(fenced))
	if got := logs.lines("activator: " + fenced + ": wake failed"); len(got) != 0 {
		t.Errorf("a fence refusal was logged as a failed wake: %q", got)
	}
}

// Another holder's lease and config this box cannot provide are routine
// on an HA box, and a binary row's errors carry them unmarked: neither is
// a failed wake in the journal (Astra R1 1). A plain start error is.
func TestRoutineOwnershipRefusalsAreNotJournalledAsFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"lease held", fmt.Errorf("wake: %w", &errLeaseHeld{holder: "box-2", retryAfter: time.Second}), false},
		{"config refused", fmt.Errorf("wake: %w", &errConfigRefused{err: errors.New("no key")}), false},
		{"fenced", fmt.Errorf("start: %w", ErrFenced), false},
		{"duty deferred", ErrDutyDeferred, false},
		{"start failure", errors.New("start unit: boom"), true},
	} {
		if got := journalledWakeFailure(tc.err); got != tc.want {
			t.Errorf("%s: journalledWakeFailure = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A host's note does not outlive wakeFailureForget: a host that failed and
// never woke again (deleted, say) is dropped on the next failure anywhere
// (Astra R1 2).
func TestWakeFailureNotesExpire(t *testing.T) {
	_ = captureLogLocked(t)
	a, _, clk, reg := testActivator(t, time.Minute)
	defer reg.Close()
	a.logWakeFailure("gone.example.com", errors.New("boom"))
	clk.advance(wakeFailureForget)
	a.logWakeFailure("other.example.com", errors.New("boom"))
	a.wakeFailMu.Lock()
	defer a.wakeFailMu.Unlock()
	if _, ok := a.wakeFailLogged["gone.example.com"]; ok || len(a.wakeFailLogged) != 1 {
		t.Errorf("notes = %v, want only other.example.com", a.wakeFailLogged)
	}
}

// A malformed seed or worker argv fails the wake, and that error reaches
// the journal: it names the column's size, never its value, which can
// carry a credential (Astra R1 3).
func TestMalformedArgvErrorsDoNotQuoteTheirValue(t *testing.T) {
	const secret = "tok_SECRET_123"
	rt := testRoute("shop.example.com")
	rt.Seed = `["seed","--token=` + secret
	if _, err := seedArgv(rt, "/tmp/x.db"); err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "parse seed argv") {
		t.Errorf("seedArgv error = %v, want a failure that does not quote the value", err)
	}
	b := testExecBackend(t)
	w := testWorkerRoute("worker.example.com")
	w.Args = `["run","--token=` + secret
	if _, _, err := b.StartWorkerStaged(context.Background(), w, nil, nil); err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "no runnable argv") {
		t.Errorf("StartWorkerStaged error = %v, want a failure that does not quote the value", err)
	}
}
