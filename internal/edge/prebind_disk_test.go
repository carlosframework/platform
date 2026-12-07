package edge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/release"
)

// #1734: the cert mirror and the door start once the edge serves.

// D2: the cert mirror's background loop polls at once, not after a tick.
func TestCertMirrorLoopFromStartPollsAtOnce(t *testing.T) {
	old := certMirrorInterval
	certMirrorInterval = time.Hour
	t.Cleanup(func() { certMirrorInterval = old })
	inner := release.NewDirStore(t.TempDir())
	putBucket(t, inner, "example.com", hostCertPEM(t, "example.com", time.Now().Add(24*time.Hour)))
	held := newHeldStore(inner)
	m := newCertMirror(held, nil)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { m.runFromStart(stop); close(done) }()
	defer func() { close(stop); <-done }()
	awaitClosed(t, held.first(), "the first pass (at once, not after an hour's tick)")
	held.release()
	// The pass that just started lands the cert; Refresh waits behind it
	// (refreshMu) and lands the same, so after it the snapshot has it.
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.certificate("example.com", false) == nil {
		t.Fatal("the first pass did not land the cert")
	}
}

// doorEdge is an edge with a deployment store, a release key and a door at
// a fresh socket path, its address found by lookup.
func doorEdge(t *testing.T, lookup func() string) (*Edge, string) {
	t.Helper()
	fx := newDoorKeyFixture(t)
	e, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.staticStore, e.staticPub = release.NewDirStore(t.TempDir()), fx.pub
	path := filepath.Join(shortSockDir(t), "edge-local.sock")
	WithEdgeDoorLookup(path, lookup)(e)
	e.doorBackoff = func(int) time.Duration { return 0 }
	t.Cleanup(func() {
		if e.closeDoor != nil {
			e.closeDoor()
		}
	})
	return e, path
}

// Must-answer 3 (D5): the door's address is looked up only once the edge
// serves; a lookup that fails is asked again, and the door arms, once, when
// it answers. One failed lookup never leaves the door shut for the life of
// the process.
func TestDoorArmsOnceAfterALookupFailsThenSucceeds(t *testing.T) {
	buf := captureLog(t)
	var lookups atomic.Int32
	e, path := doorEdge(t, func() string {
		if lookups.Add(1) == 1 {
			return ""
		}
		return doorTestAddr
	})
	done := e.armDoorAfterServing()
	if n := lookups.Load(); n != 0 {
		t.Fatalf("the door's address was looked up %d time(s) before the edge served", n)
	}
	e.servingStarted()
	<-done
	if n := lookups.Load(); n != 2 {
		t.Fatalf("%d lookup(s), want a failed one and the one that answered", n)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("no door socket after the lookup answered: %v", err)
	}
	if n := strings.Count(buf.String(), "edge-local door open on "+path); n != 1 {
		t.Fatalf("door opened %d time(s), want once:\n%s", n, buf.String())
	}
	if e.doorAddr != doorTestAddr {
		t.Fatalf("door presents %q", e.doorAddr)
	}
}

// D5: a lookup that keeps failing stops when the shutdown begins, and the
// door never opens.
func TestDoorLookupStopsAtShutdown(t *testing.T) {
	asked := make(chan struct{}, 1)
	e, path := doorEdge(t, func() string {
		select {
		case asked <- struct{}{}:
		default:
		}
		return ""
	})
	e.doorBackoff = func(int) time.Duration { return time.Hour }
	done := e.armDoorAfterServing()
	e.servingStarted()
	<-asked
	e.beginShutdown()
	<-done
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a door opened after the shutdown began: %v", err)
	}
	if e.closeDoor != nil {
		t.Fatal("a door closer was installed after the shutdown began")
	}
}

// D5: a door that has its address only once the shutdown has begun is
// closed at once, never installed.
func TestDoorArmedDuringShutdownIsClosed(t *testing.T) {
	var e *Edge
	e, path := doorEdge(t, func() string {
		e.beginShutdown()
		return doorTestAddr
	})
	done := e.armDoorAfterServing()
	e.servingStarted()
	<-done
	if e.closeDoor != nil {
		t.Fatal("a door was installed after the shutdown began")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the door socket outlived a shutdown that began while it armed: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 0 {
		t.Fatalf("staging left behind: %v", left)
	}
}

// R9: once the shutdown begins the cert mirror loop starts no other pass,
// and a store read that returns late publishes nothing.
func TestCertMirrorLoopStopsWithoutPublishingALateRead(t *testing.T) {
	inner := release.NewDirStore(t.TempDir())
	putBucket(t, inner, "example.com", hostCertPEM(t, "example.com", time.Now().Add(24*time.Hour)))
	held := newHeldStore(inner)
	m := newCertMirror(held, nil)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { m.runFromStart(stop); close(done) }()
	awaitClosed(t, held.first(), "the first pass")
	close(stop)
	held.release()
	awaitClosed(t, done, "the loop to end")
	if m.certificate("example.com", false) != nil {
		t.Fatal("a read that returned after the shutdown began was published")
	}
}

// awaitClosed fails the test when ch is not closed within a test deadline.
func awaitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// R16: the shutdown signal itself is checked at publication, not only the
// context's cause: a pass whose deadline expired first, then the shutdown
// began, then the context-blind store call returned, publishes nothing. The
// deadline expires only once the held read is observed (expirePass), and
// every exit releases the store, stops the loop and joins it.
func TestCertMirrorPassAfterDeadlineThenShutdownPublishesNothing(t *testing.T) {
	expire := make(chan context.CancelCauseFunc, 1)
	old := certMirrorPassContext
	certMirrorPassContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancelCause(context.Background())
		select {
		case expire <- cancel:
		default:
		}
		return ctx, func() { cancel(context.Canceled) }
	}
	t.Cleanup(func() { certMirrorPassContext = old })
	inner := release.NewDirStore(t.TempDir())
	putBucket(t, inner, "example.com", hostCertPEM(t, "example.com", time.Now().Add(24*time.Hour)))
	held := newHeldStore(inner)
	// The listing is served and the object read held: the late read is the
	// one that reaches publication.
	held.pass = func(op, _ string) bool { return op == "list" }
	ctxs := make(chan context.Context, 16)
	held.seen = func(ctx context.Context) {
		select {
		case ctxs <- ctx:
		default:
		}
	}
	m := newCertMirror(held, nil)
	stop := make(chan struct{})
	var stopOnce sync.Once
	done := make(chan struct{})
	go func() { m.runFromStart(stop); close(done) }()
	defer func() {
		held.release()
		stopOnce.Do(func() { close(stop) })
		awaitClosed(t, done, "the loop to end")
	}()
	var ctx context.Context
	select {
	case ctx = <-ctxs:
	case <-time.After(30 * time.Second):
		t.Fatal("the first pass never read the store")
	}
	(<-expire)(context.DeadlineExceeded) // the deadline, after the read is held
	awaitClosed(t, ctx.Done(), "the pass's deadline")
	if !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		t.Fatalf("the pass ended for %v, not its deadline", context.Cause(ctx))
	}
	stopOnce.Do(func() { close(stop) })
	held.release()
	awaitClosed(t, done, "the loop to end")
	if m.certificate("example.com", false) != nil {
		t.Fatal("a read that returned after the shutdown began was published")
	}
}

// etagHeldStore holds the first Get of key (the ETag read inside putCAS),
// hands its context to seen, and counts every Put.
type etagHeldStore struct {
	release.Store
	key  string
	n    atomic.Int32
	seen chan context.Context
	gate chan struct{}
	puts atomic.Int32
}

func (s *etagHeldStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key && s.n.Add(1) == 1 {
		s.seen <- ctx
		<-s.gate
	}
	return s.Store.Get(ctx, key)
}

func (s *etagHeldStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.puts.Add(1)
	return s.Store.Put(ctx, key, body, ifMatch)
}

// Astra r3: backfill's write is a CAS: an ETag read, then the Put. A held
// ETag read whose deadline expires, then the shutdown, then the read's
// return, makes no Put at all.
func TestCertBackfillCASPublishesNothingWhenTheETagReadReturnsAfterShutdown(t *testing.T) {
	inner := release.NewDirStore(t.TempDir())
	s := &etagHeldStore{Store: inner, key: certKey("a.example.com"), seen: make(chan context.Context, 1), gate: make(chan struct{})}
	local := autocert.DirCache(t.TempDir())
	putLocal(t, local, "a.example.com", hostCertPEM(t, "a.example.com", time.Now().Add(time.Hour)))
	m := newCertMirror(s, local)
	m.mayBackfill = func() bool { return true }
	m.issuing = func() bool { return true }
	m.allowed = func(string) bool { return true }
	base, expire := context.WithCancelCause(context.Background())
	stop := make(chan struct{})
	ctx, cancel := untilStop(base, stop)
	defer cancel()
	done := make(chan struct{})
	go func() { m.backfill(ctx); close(done) }()
	var released sync.Once
	release := func() { released.Do(func() { close(s.gate) }) }
	defer func() { release(); awaitClosed(t, done, "backfill to return") }()
	var held context.Context
	select {
	case held = <-s.seen:
	case <-time.After(30 * time.Second):
		t.Fatal("backfill never read the ETag")
	}
	expire(context.DeadlineExceeded)
	awaitClosed(t, held.Done(), "the ETag read's deadline")
	close(stop)
	release()
	awaitClosed(t, done, "backfill to return")
	if n := s.puts.Load(); n != 0 {
		t.Fatalf("%d Put(s) after the shutdown began", n)
	}
}

// R16: backfill publishes nothing once the shutdown has begun.
func TestCertBackfillPublishesNothingAfterShutdown(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	local := autocert.DirCache(t.TempDir())
	putLocal(t, local, "a.example.com", hostCertPEM(t, "a.example.com", time.Now().Add(time.Hour)))
	m := newCertMirror(s, local)
	m.mayBackfill = func() bool { return true }
	m.issuing = func() bool { return true }
	m.allowed = func(string) bool { return true }
	stop := make(chan struct{})
	close(stop)
	ctx, cancel := untilStop(context.Background(), stop)
	defer cancel()
	m.backfill(ctx)
	if _, ok := bucketHas(t, s, "a.example.com"); ok {
		t.Fatal("backfill published after the shutdown began")
	}
}
