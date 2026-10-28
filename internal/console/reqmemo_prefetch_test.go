package console

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// edgesFaultStore is the console's release store with a fault on the edges
// files' listing, armed only while a test asks: panic panics there, stall
// waits there until the read's context ends.
type edgesFaultStore struct {
	release.Store
	panic, stall atomic.Bool
}

func (s *edgesFaultStore) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == edgesFilePrefix {
		if s.panic.Load() {
			panic("injected: the edges listing panicked")
		}
		if s.stall.Load() {
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	return s.Store.List(ctx, prefix)
}

func edgesFaultFixture(t *testing.T) (*consoleFixture, *edgesFaultStore) {
	t.Helper()
	faults := &edgesFaultStore{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		faults.Store = s
		return faults
	}})
	return fx, faults
}

// TestInstanceCreatePrefetchPanicWritesNothing: when the live edges read
// that instance create starts early (prefetchLiveEdges) panics, the create
// fails as it did when the door made that read itself, and no record is
// written. A recovered panic must never read as "no edges files", which
// for a named region skips the placement gate (Astra, console-slow-writes
// round 1, P1).
func TestInstanceCreatePrefetchPanicWritesNothing(t *testing.T) {
	perfCaptureLogs(t)
	fx, faults := edgesFaultFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-prefetch-panic")
	m := titoManifest()
	m.Regions = []string{"ie", "uk"}
	enableInstances(t, fx, "titogo", m)

	faults.panic.Store(true)
	req, err := http.NewRequest(http.MethodPost, instancesURL(fx, "bab", "titogo"), strings.NewReader(`{"host":"acme.go.tito.io","region":"uk"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode/100 == 2 {
			t.Fatalf("create = %d with the edges read panicking, want a failed request", resp.StatusCode)
		}
	}
	faults.panic.Store(false)
	rec, err := provision.GetRecord(context.Background(), fx.rel, release.OpsAccount, "titogo", "acme.go.tito.io")
	if err == nil && rec != nil {
		t.Fatalf("a record was written for acme.go.tito.io although the edges read panicked: %+v", rec)
	}
}

// TestMemoWaiterHonoursItsDeadline: a reader waiting on a memoized load that
// will not finish returns when its own context ends, and the prefetch's
// stop cancels that load and returns (Astra, console-slow-writes round 1,
// P1: a stalled prefetch held instance create past its deadline).
func TestMemoWaiterHonoursItsDeadline(t *testing.T) {
	fx, faults := edgesFaultFixture(t)
	faults.stall.Store(true)
	memo := withWriteMemo(context.Background())
	stop := fx.srv.prefetchLiveEdges(memo) // the load: no deadline of its own
	// Let the prefetch become the loader, so the read below waits on it.
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(memo, 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := fx.srv.liveEdges(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("liveEdges = %v, want the waiter's own deadline", err)
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Fatalf("the waiter returned after %v, want about its 100 ms deadline", waited)
	}
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not return: the stalled prefetch outlived its cancel")
	}
}

// TestMemoPanicReachesEveryReader: a load that panicked panics again for a
// reader that waited on it and for one that asks after it finished.
func TestMemoPanicReachesEveryReader(t *testing.T) {
	ctx := withWriteMemo(context.Background())
	unblock := make(chan struct{})
	loaderDone := make(chan any, 1)
	go func() {
		defer func() { loaderDone <- recover() }()
		memoize(ctx, "edges", func() (int, error) {
			<-unblock
			panic("boom")
		})
	}()
	time.Sleep(20 * time.Millisecond)
	waiter := make(chan any, 1)
	go func() {
		defer func() { waiter <- recover() }()
		memoize(ctx, "edges", func() (int, error) { return 1, nil })
	}()
	time.Sleep(20 * time.Millisecond)
	close(unblock)
	if v := <-loaderDone; v != "boom" {
		t.Errorf("loader recovered %v, want boom", v)
	}
	if v := <-waiter; v != "boom" {
		t.Errorf("waiting reader recovered %v, want boom", v)
	}
	func() {
		defer func() {
			if v := recover(); v != "boom" {
				t.Errorf("later reader recovered %v, want boom", v)
			}
		}()
		memoize(ctx, "edges", func() (int, error) { return 1, nil })
	}()
}
