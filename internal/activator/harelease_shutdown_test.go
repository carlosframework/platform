package activator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
)

type shutdownReleaseCall struct {
	at, deadline time.Time
	marker       hafresh.Marker
}

type shutdownRep struct {
	Rep
	haRep
	finish func(context.Context) (uint64, error)
	marker func(context.Context, hafresh.Marker) error
}

func (r *shutdownRep) Finish(ctx context.Context) (uint64, error) { return r.finish(ctx) }
func (r *shutdownRep) ReleaseMarker(ctx context.Context, m hafresh.Marker) error {
	return r.marker(ctx, m)
}

func shutdownCall(ctx context.Context) shutdownReleaseCall {
	d, _ := ctx.Deadline()
	return shutdownReleaseCall{at: time.Now(), deadline: d}
}

func shutdownFixture(t *testing.T) (*haSvc, *actEntry, chan shutdownReleaseCall, chan shutdownReleaseCall, chan shutdownReleaseCall) {
	t.Helper()
	s, e := haServiceEntry(t, "shutdown.example.com")
	s.a.stopFiles(e)
	files, finish, marker := make(chan shutdownReleaseCall, 1), make(chan shutdownReleaseCall, 1), make(chan shutdownReleaseCall, 1)
	original := e.rep
	hr := original.(haRep)
	stage := e.files.stageEscrow
	e.files.stageEscrow = func(ctx context.Context, p *hostfiles.Publisher, reads []escrowRead) error {
		files <- shutdownCall(ctx)
		return stage(ctx, p, reads)
	}
	e.rep = &shutdownRep{Rep: original, haRep: hr,
		finish: func(ctx context.Context) (uint64, error) { finish <- shutdownCall(ctx); return hr.Finish(ctx) },
		marker: func(ctx context.Context, m hafresh.Marker) error {
			call := shutdownCall(ctx)
			call.marker = m
			err := hr.ReleaseMarker(ctx, m)
			marker <- call
			return err
		},
	}
	t.Cleanup(func() {
		if ab, ok := original.(interface{ Abandon(context.Context) }); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			ab.Abandon(ctx)
		}
	})
	return s, e, files, finish, marker
}

func awaitShutdownCall(t *testing.T, ch <-chan shutdownReleaseCall) shutdownReleaseCall {
	t.Helper()
	select {
	case c := <-ch:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("release step did not run")
		return shutdownReleaseCall{}
	}
}

func TestHAShutdownFinalDeadlineReservesMarker(t *testing.T) {
	s, e, _, finish, marker := shutdownFixture(t)
	final := make(chan shutdownReleaseCall, 1)
	abort := make(chan struct{})
	e.files.stageEscrow = func(ctx context.Context, _ *hostfiles.Publisher, _ []escrowRead) error {
		final <- shutdownCall(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-abort:
			return errors.New("test cleanup")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	deadline, _ := ctx.Deadline()
	done := make(chan struct{})
	goTracked(func() { s.a.Shutdown(ctx); close(done) })
	t.Cleanup(func() { close(abort); cancel(); <-done; <-e.stopped })
	f := awaitShutdownCall(t, final)
	if remaining := f.deadline.Sub(f.at); remaining < 500*time.Millisecond || remaining > time.Second {
		t.Fatalf("Final budget = %s, want floor-clamped 1s", remaining)
	}
	awaitShutdownCall(t, finish)
	m := awaitShutdownCall(t, marker)
	<-done
	if m.marker.Clean || !m.at.Before(deadline) || ctx.Err() != nil {
		t.Fatalf("marker = %+v, shutdown error = %v", m, ctx.Err())
	}
	if v := s.lockView(t); v.Lock.Release == nil || v.Lock.Release.Clean {
		t.Fatalf("want stored UNCLEAN marker: %+v", v.Lock.Release)
	}
}

func TestHAShutdownStuckFinishWritesNoMarker(t *testing.T) {
	logs := captureLog(t)
	s, e, _, _, marker := shutdownFixture(t)
	entered, unblock := make(chan struct{}), make(chan struct{})
	r := e.rep.(*shutdownRep)
	finish := r.finish
	r.finish = func(ctx context.Context) (uint64, error) { close(entered); <-unblock; return finish(ctx) }
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	deadline, _ := ctx.Deadline()
	done := make(chan struct{})
	goTracked(func() { s.a.Shutdown(ctx); close(done) })
	t.Cleanup(func() { close(unblock); cancel(); <-done; <-e.stopped })
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("Finish did not start")
	}
	select {
	case <-done:
	case <-time.After(time.Until(deadline.Add(2 * time.Second))):
		t.Fatal("Shutdown blocked on Finish")
	}
	if time.Now().After(deadline.Add(2 * time.Second)) {
		t.Fatal("Shutdown exceeded deadline")
	}
	select {
	case <-marker:
		t.Fatal("marker written while Finish blocked")
	default:
	}
	select {
	case <-e.stopped:
		t.Fatal("stopped closed while Finish blocked")
	default:
	}
	if v := s.lockView(t); v.Lock.Release != nil {
		t.Fatal("marker in store while Finish blocked")
	}
	if !strings.Contains(logs.String(), "activator: shutdown: shutdown.example.com: HA lease not released (stopping); it frees at expiry") {
		t.Fatalf("missing unresolved HA log: %s", logs.String())
	}
}

func TestHAShutdownHealthyBudgets(t *testing.T) {
	s, _, files, finish, marker := shutdownFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	s.a.Shutdown(ctx)
	calls := []shutdownReleaseCall{awaitShutdownCall(t, files), awaitShutdownCall(t, finish), awaitShutdownCall(t, marker)}
	cutoffs := []time.Time{deadline.Add(-40 * time.Second), deadline.Add(-10 * time.Second), deadline}
	caps := []time.Duration{2 * time.Minute, 30 * time.Second, 10 * time.Second}
	for i, c := range calls {
		if c.deadline.After(cutoffs[i]) || c.deadline.Sub(c.at) > caps[i] {
			t.Errorf("step %d deadline %s exceeds cutoff %s or cap %s", i, c.deadline, cutoffs[i], caps[i])
		}
	}
	if !calls[2].marker.Clean {
		t.Fatal("healthy shutdown marker unclean")
	}
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("want stored CLEAN marker: %+v", v.Lock.Release)
	}
}

func TestHANormalReleaseBudgetsUnchanged(t *testing.T) {
	s, e, files, finish, marker := shutdownFixture(t)
	s.unit.stopped()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.a.releaseHAClean(ctx, e); err != nil {
		t.Fatal(err)
	}
	calls := []shutdownReleaseCall{awaitShutdownCall(t, files), awaitShutdownCall(t, finish), awaitShutdownCall(t, marker)}
	caps := []time.Duration{2 * time.Minute, 30 * time.Second, 10 * time.Second}
	for i, c := range calls {
		if budget := c.deadline.Sub(c.at); budget > caps[i] || budget < caps[i]-time.Second {
			t.Errorf("step %d budget %s, want %s", i, budget, caps[i])
		}
	}
	if !calls[2].marker.Clean {
		t.Fatal("cancelled caller prevented clean release")
	}
}

func TestHAShutdownJoinsMarker(t *testing.T) {
	logs := captureLog(t)
	s, e, _, _, marker := shutdownFixture(t)
	entered, unblock := make(chan struct{}), make(chan struct{})
	r := e.rep.(*shutdownRep)
	publish := r.marker
	r.marker = func(ctx context.Context, m hafresh.Marker) error { close(entered); <-unblock; return publish(ctx, m) }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	goTracked(func() { s.a.Shutdown(ctx); close(done) })
	t.Cleanup(func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
		<-done
		<-e.stopped
	})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("marker did not start")
	}
	select {
	case <-e.stopped:
		t.Fatal("stopped closed with marker in flight")
	default:
	}
	select {
	case <-done:
		t.Fatal("Shutdown returned with marker in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(unblock)
	awaitShutdownCall(t, marker)
	<-done
	if strings.Contains(logs.String(), "HA lease not released") {
		t.Fatalf("released host logged as unreleased: %s", logs.String())
	}
}

func TestHAShutdownCancelledContextKeepsReleaseBudget(t *testing.T) {
	s, e, files, finish, marker := shutdownFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	deadline, _ := ctx.Deadline()
	cancel()
	s.a.mu.Lock()
	s.a.shuttingDown, s.a.shutdownCtx = true, ctx
	s.a.mu.Unlock()
	s.unit.stopped()
	if err := s.a.releaseHAClean(ctx, e); err != nil {
		t.Fatal(err)
	}
	f := awaitShutdownCall(t, files)
	sync := awaitShutdownCall(t, finish)
	m := awaitShutdownCall(t, marker)
	if f.deadline.Sub(f.at) > time.Second || sync.deadline.After(deadline.Add(-10*time.Second)) || m.deadline.After(deadline) {
		t.Fatalf("release budgets exceeded: %+v %+v %+v", f, sync, m)
	}
	if !m.marker.Clean {
		t.Fatal("cancellation killed release")
	}
}

func TestHAShutdownLogsFailedMarkerAfterEntryRemoved(t *testing.T) {
	logs := captureLog(t)
	s, e, _, _, _ := shutdownFixture(t)
	e.rep.(*shutdownRep).marker = func(context.Context, hafresh.Marker) error { return errors.New("test marker failure") }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.a.Shutdown(ctx)
	if s.a.entryCount() != 0 {
		t.Fatal("stop did not finish")
	}
	if !strings.Contains(logs.String(), "activator: shutdown: shutdown.example.com: HA lease not released (stopping); it frees at expiry") {
		t.Fatalf("failed marker not logged: %s", logs.String())
	}
}
