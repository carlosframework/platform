package host

// fastTick feeds the edge's sign-in mirror (#852, plan Task 7; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §6.3). Named
// …Loop so the host race job runs them. Each runs in a synctest bubble:
// the 3 s ticks, the 4 s gap, the 45 s held tick and each 1 s GET are fake
// time.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// mirrorCountStore is the mirror's view of the fixture's store: it counts
// the mirror's serial and list GETs, and each takes delay.
type mirrorCountStore struct {
	release.Store
	delay   time.Duration
	mu      sync.Mutex
	serials int
	lists   int
}

func (s *mirrorCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	if key == release.SerialKey {
		s.serials++
	} else {
		s.lists++
	}
	s.mu.Unlock()
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return s.Store.Get(ctx, key)
}

// Open is Get as a stream (the mirror's list read streams, bounded:
// release.GetLimited), counted and delayed the same.
func (s *mirrorCountStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	body, etag, err := s.Get(ctx, key)
	if err != nil {
		return nil, "", err
	}
	return io.NopCloser(bytes.NewReader(body)), etag, nil
}

func (s *mirrorCountStore) counts() (serials, lists int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serials, s.lists
}

// serialDownStore fails every serial read and passes the rest through.
type serialDownStore struct{ release.Store }

func (s serialDownStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == release.SerialKey {
		return nil, "", errors.New("store down")
	}
	return s.Store.Get(ctx, key)
}

const mirrorSub = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func putMirrorList(t *testing.T, s release.Store, root ed25519.PrivateKey, sqid string, rev uint64, entries ...signin.Entry) {
	t.Helper()
	now := time.Now()
	wire, err := signin.SignList(root, signin.List{V: 1, Account: sqid, Revision: rev, Entries: entries,
		SignedAt: now.Unix(), ValidUntil: now.Add(signin.ListLifetime).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	_, etag, _ := s.Get(context.Background(), signin.ListKey(sqid))
	if _, err := s.Put(context.Background(), signin.ListKey(sqid), wire, etag); err != nil {
		t.Fatal(err)
	}
}

func startMirror(m *edge.SigninMirror) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

// TestFastTickSigninMirrorLoop: a tick's successful serial read is an
// observation, so the mirror reads no serial of its own while ticks come
// under 4 s apart, and a move the tick reads starts a round; a held serial
// and a failed read are not observations, so the mirror's own read fires
// after 4 s.
func TestFastTickSigninMirrorLoop(t *testing.T) {
	f := newFastFixture(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		const acct = "kqzvbmt"
		putMirrorList(t, f.store, f.priv, acct, 1)
		cs := &mirrorCountStore{Store: f.store}
		m := edge.NewSigninMirror(cs, f.pub, time.Now, func() []string { return []string{acct} })
		d := f.deps(nil)
		d.signinMirror = func() *edge.SigninMirror { return m }
		tick := func() { fastTick(ctx, d, time.Now()) }

		tick() // seeds, and observes
		stop := startMirror(m)
		defer stop()
		for range 10 {
			<-time.After(3 * time.Second)
			tick()
		}
		synctest.Wait()
		if serials, _ := cs.counts(); serials != 0 {
			t.Fatalf("the mirror read the serial %d times while ticks read it 3 s apart", serials)
		}
		_, lists := cs.counts()
		if err := release.BumpSerial(ctx, f.store, time.Now()); err != nil {
			t.Fatal(err)
		}
		<-time.After(3 * time.Second)
		tick()
		synctest.Wait()
		if serials, l := cs.counts(); serials != 0 || l != lists+1 {
			t.Fatalf("a move the tick read: %d mirror serial reads, %d list GETs (want 0, %d)", serials, l, lists+1)
		}

		// Held: the tick reads nothing, so the mirror reads at +4 s, +8 s.
		hold := make(chan struct{})
		d.serialAfter = hold
		for range 3 {
			<-time.After(3 * time.Second)
			tick()
		}
		synctest.Wait()
		if serials, _ := cs.counts(); serials != 2 {
			t.Fatalf("mirror serial reads under a held serial = %d, want 2", serials)
		}
		close(hold)
		<-time.After(time.Second)
		tick() // the hold opens: an observation again
		synctest.Wait()
		base, _ := cs.counts()
		<-time.After(3 * time.Second)
		tick()
		synctest.Wait()
		if serials, _ := cs.counts(); serials != base {
			t.Fatalf("mirror read the serial after the hold opened")
		}

		// Failed: the tick's read fails, so the mirror reads at +4 s, +8 s.
		d.store = serialDownStore{f.store}
		for range 3 {
			<-time.After(3 * time.Second)
			tick()
		}
		synctest.Wait()
		if serials, _ := cs.counts(); serials != base+2 {
			t.Fatalf("mirror serial reads under failed tick reads = %d, want %d", serials-base, 2)
		}
	})
}

// TestFastTickSigninRemovalLatencyLoop is spec §6.3's latency on a busy
// agent (pre-flight F16): N = 32 accounts, each GET 1 s, the removed
// account last in the read order, the tick held for 45 s by its work after
// the serial read (a full pass, and a sweep or scoped pass after it) or
// before it. A removal published 19 s into the hold is refused within
// 4 s + g + 2·ceil(N/4)·g = 21 s.
func TestFastTickSigninRemovalLatencyLoop(t *testing.T) {
	for _, where := range []string{"after the read", "before the read"} {
		t.Run(where, func(t *testing.T) {
			f := newFastFixture(t)
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				var accts []string
				for i := range 32 {
					accts = append(accts, fmt.Sprintf("acct%c%c", 'a'+i/26, 'a'+i%26))
				}
				removed := accts[31]
				iat := time.Now().Add(-time.Minute)
				for _, a := range accts {
					putMirrorList(t, f.store, f.priv, a, 1)
				}
				cs := &mirrorCountStore{Store: f.store, delay: time.Second}
				m := edge.NewSigninMirror(cs, f.pub, time.Now, func() []string { return accts })
				d := f.deps(nil)
				d.signinMirror = func() *edge.SigninMirror { return m }
				var holding bool
				work := func() { <-time.After(45 * time.Second) }
				if where == "after the read" {
					d.fullPass = func(context.Context) { work() }
				} else {
					d.restartGain = func(context.Context, time.Time) {
						if holding {
							work()
						}
					}
				}
				tick := func() { fastTick(ctx, d, time.Now()) }
				tick()
				stop := startMirror(m)
				defer stop()
				// 17 ticks: the hold starts at 51 s and the removal lands at
				// 70 s, after the backstop's 60 s round has read the removed
				// account (last, at about 67 s) and 27 s before its 90 s round
				// would: only the mirror's own serial read can be in time.
				for range 17 {
					<-time.After(3 * time.Second)
					tick()
				}
				if !m.Admits(removed, mirrorSub, iat) {
					t.Fatal("precondition: the member is not admitted")
				}
				// The tick goes into its long work.
				holding = true
				if err := release.BumpSerial(ctx, f.store, time.Now()); err != nil {
					t.Fatal(err)
				}
				ticked := make(chan struct{})
				go func() { tick(); close(ticked) }()
				<-time.After(19 * time.Second)
				putMirrorList(t, f.store, f.priv, removed, 2, signin.Entry{Sub: mirrorSub, At: time.Now().Unix()})
				if err := release.BumpSerial(ctx, f.store, time.Now()); err != nil {
					t.Fatal(err)
				}
				e := time.Now()
				for m.Admits(removed, mirrorSub, iat) && time.Since(e) < time.Minute {
					<-time.After(100 * time.Millisecond)
				}
				got := time.Since(e)
				t.Logf("removal refused %v after its publish", got)
				if got > 21*time.Second {
					t.Fatalf("removal refused %v after its publish, want <= 21s", got)
				}
				<-ticked
			})
		})
	}
}
