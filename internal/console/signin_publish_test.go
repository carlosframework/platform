package console

// The sign-in revocation list's publisher, drain and renewal (#852, plan
// Task 12; spec docs/superpowers/specs/2026-12-07-signin-gate-design.md
// §6.1, §6.2, §22 item 5). The edge side is Task 7's exported mirror
// (edge.NewSigninMirror). Tests that need the console's own fixture run on
// the lifetimes clock (fx.advance); the renewal's timing tests run in a
// synctest bubble, where every wait is fake time.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// ---- shared helpers ----------------------------------------------------------

// insertSigninGate writes a protected signin_gates row (on, finished) in SQL.
func insertSigninGate(t *testing.T, st *Store, acct int64, app string) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO signin_gates (account_id, app, host, state, gen, gid, done_gen, set_by, set_at)
VALUES (?, ?, ?, 'on', 1, 'gid-1', 1, 'paul@keymail.dev', 0)`, acct, app, signinTestHost(acct, app)); err != nil {
		t.Fatal(err)
	}
}

// signinObject reads and verifies sqid's list in store.
func signinObject(t *testing.T, store release.Store, pub ed25519.PublicKey, sqid string) (signin.List, bool) {
	t.Helper()
	wire, _, err := store.Get(context.Background(), signin.ListKey(sqid))
	if errors.Is(err, os.ErrNotExist) {
		return signin.List{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	l, err := signin.OpenList(pub, wire, sqid)
	if err != nil {
		t.Fatalf("the list in the bucket does not verify: %v", err)
	}
	return l, true
}

// signinListRow is the account's signin_lists row.
func signinListRow(t *testing.T, st *Store, acct int64) (rev, publishedAt int64, ok bool) {
	t.Helper()
	err := st.db.QueryRow(`SELECT revision, published_at FROM signin_lists WHERE account_id = ?`, acct).Scan(&rev, &publishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return rev, publishedAt, true
}

// signinQueueRow is one signin_revocations row as the drain sees it.
type signinQueueRow struct {
	ID       int64
	Subject  string
	All      bool
	At       sql.NullInt64
	Attempts int64
	NextAt   int64
	Done     sql.NullInt64
}

func signinQueue(t *testing.T, st *Store, acct int64) []signinQueueRow {
	t.Helper()
	rows, err := st.db.Query(`SELECT id, subject, all_members, at, attempts, next_at, done_at FROM signin_revocations
WHERE account_id = ? ORDER BY id`, acct)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []signinQueueRow
	for rows.Next() {
		var r signinQueueRow
		if err := rows.Scan(&r.ID, &r.Subject, &r.All, &r.At, &r.Attempts, &r.NextAt, &r.Done); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func signinSerialOf(t *testing.T, store release.Store) int64 {
	t.Helper()
	doc, _, err := release.ReadSerial(context.Background(), store)
	if err != nil {
		t.Fatal(err)
	}
	return doc.Serial
}

// signinSubOf is address's subject in sqid under the console's key.
func signinSubOf(t *testing.T, st *Store, sqid, address string) string {
	t.Helper()
	key, _ := signinKeys(t, st)
	sub, err := signin.Subject(key, sqid, address)
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

// signinEdgeAdmits starts Task 7's mirror as a freshly started edge would
// (its cold-start round reads the list before any admission), judging on
// clock, and answers whether it admits sub's pass issued at iat.
func signinEdgeAdmits(t *testing.T, store release.Store, pub ed25519.PublicKey, clock func() time.Time, sqid, sub string, iat time.Time) bool {
	t.Helper()
	m := edge.NewSigninMirror(store, pub, clock, func() []string { return []string{sqid} })
	read := make(chan struct{}, 1)
	m.OnGet(func(g edge.SigninGet) {
		if g.Account == sqid {
			select {
			case read <- struct{}{}:
			default:
			}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); m.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-read:
	case <-time.After(20 * time.Second):
		t.Fatal("the edge mirror never read the list")
	}
	return m.Admits(sqid, sub, iat)
}

// signinFlakyStore wraps the console's atomic store: it records every key
// written and fails the writes fail names.
type signinFlakyStore struct {
	release.Store
	mu   sync.Mutex
	fail func(key string) error
	puts []string
}

func (f *signinFlakyStore) AtomicConditionalPut() {}

func (f *signinFlakyStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	f.mu.Lock()
	f.puts = append(f.puts, key)
	fail := f.fail
	f.mu.Unlock()
	if fail != nil {
		if err := fail(key); err != nil {
			return "", err
		}
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}

func (f *signinFlakyStore) setFail(fail func(key string) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = fail
}

// signinRecStore records every call under control/ (no atomic mark of its
// own: it sits under the claim boundary).
type signinRecStore struct {
	release.Store
	mu  sync.Mutex
	ops []string
}

func (r *signinRecStore) note(op, key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ops = append(r.ops, op+" "+key)
}

func (r *signinRecStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	r.note("GET", key)
	return r.Store.Get(ctx, key)
}

func (r *signinRecStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	r.note("PUT", key)
	return r.Store.Put(ctx, key, body, ifMatch)
}

func (r *signinRecStore) Delete(ctx context.Context, key string) error {
	r.note("DELETE", key)
	return r.Store.Delete(ctx, key)
}

func (r *signinRecStore) touched(prefix string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, op := range r.ops {
		if _, key, _ := strings.Cut(op, " "); strings.HasPrefix(key, prefix) {
			out = append(out, op)
		}
	}
	return out
}

// useSigninStage installs the publish stage hook for the test.
func useSigninStage(t *testing.T, f func(ctx context.Context, sqid, stage string) error) {
	t.Helper()
	old := signinPublishStage
	signinPublishStage = f
	t.Cleanup(func() { signinPublishStage = old })
}

// reopenSigninConsole is a second console process over fx's database and
// its atomic store, configured as tweak says.
func reopenSigninConsole(t *testing.T, fx *signinFx, store release.Store, gated bool, tweak func(*Config)) *consoleFixture {
	t.Helper()
	return newConsoleFixtureWith(t, consoleFixtureOptions{
		Releases: store,
		Reopen:   &consoleReopen{Path: fx.dbPath, Gated: gated},
		Tweak: func(c *Config) {
			c.Key, c.ReleasePub, c.Registry = fx.priv, fx.pub, fx.regPath
			c.ReservePlatformDomains, c.AppsDomain = true, fx.appsDomain
			if tweak != nil {
				tweak(c)
			}
		},
	})
}

// useSigninDrainPasses is signalled after each pass of the drain worker.
// Called before the worker starts.
func useSigninDrainPasses(t *testing.T) <-chan struct{} {
	t.Helper()
	ch := make(chan struct{}, 1)
	old := signinSweptHook
	signinSweptHook = func(name string) {
		if name == "SigninDrain" {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	t.Cleanup(func() { signinSweptHook = old })
	return ch
}

// signinAfterPass waits until cond holds after a drain pass.
func signinAfterPass(t *testing.T, passes <-chan struct{}, what string, cond func() bool) {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case <-passes:
			if cond() {
				return
			}
		case <-timeout:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// signinBubbleWait moves a synctest bubble's fake clock on by d. Only for
// tests inside a bubble: it takes no real time.
func signinBubbleWait(d time.Duration) { <-time.After(d) }

// ---- the publisher -------------------------------------------------------------

func TestSigninPublishRefusedWhileUnstamped(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	// A committed removal the drain has not stamped yet.
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	fx.srv.signin.takeWoken()
	for _, by := range []signinCaller{signinByRenewal, signinByGateOn} {
		_, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, by)
		if !errors.Is(err, errSigninUnstamped) {
			t.Fatalf("publish by %v with an unstamped removal = %v, want errSigninUnstamped", by, err)
		}
	}
	if _, _, ok := signinListRow(t, fx.st, fx.acctID); ok {
		t.Error("a refused publish reserved a revision")
	}
	if _, ok := signinObject(t, fx.rel, fx.pub, fx.acct); ok {
		t.Error("a refused publish wrote a list")
	}
	if q := signinQueue(t, fx.st, fx.acctID); len(q) != 1 || q[0].At.Valid {
		t.Errorf("queue %+v: a refused publish stamped the removal (stamping is the drain's)", q)
	}
	if woken := fx.srv.signin.takeWoken(); !slices.Contains(woken, fx.acctID) {
		t.Errorf("the refusal woke the drain for %v, want account %d", woken, fx.acctID)
	}
}

func TestSigninPublishReservesBeforePut(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	key := signin.ListKey(fx.acct)

	// A publisher that stops after its reservation, before its PUT.
	stopped := errors.New("the publisher stopped")
	useSigninStage(t, func(_ context.Context, _, stage string) error {
		if stage == "put" {
			return stopped
		}
		return nil
	})
	if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal); !errors.Is(err, stopped) {
		t.Fatalf("publish = %v, want the stop", err)
	}
	if rev, _, ok := signinListRow(t, fx.st, fx.acctID); !ok || rev != 1 {
		t.Fatalf("revision reserved before the PUT = %d (%v), want 1", rev, ok)
	}
	if _, ok := signinObject(t, fx.rel, fx.pub, fx.acct); ok {
		t.Fatal("a list was written past the stop")
	}
	signinPublishStage = nil
	res, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal)
	if err != nil || res.Revision != 2 {
		t.Fatalf("the next publish = %+v %v, want revision 2 above the reserved 1", res, err)
	}

	// The object deleted under an edge that saw revision 2: the next
	// publish writes above it from signin_lists, and the edge accepts it.
	if err := fx.rel.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	res, err = fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal)
	if err != nil || res.Revision != 3 {
		t.Fatalf("after the delete = %+v %v, want revision 3", res, err)
	}
	if l, ok := signinObject(t, fx.rel, fx.pub, fx.acct); !ok || l.Revision != 3 {
		t.Fatalf("the bucket holds %+v", l)
	}
	owner := signinSubOf(t, fx.st, fx.acct, fx.owner)
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, fx.clock.Now().Add(-time.Minute)) {
		t.Fatal("the edge refuses the list written above the deleted one")
	}

	// A lost CAS reserves a new revision: a gap.
	var once sync.Once
	useSigninStage(t, func(_ context.Context, _, stage string) error {
		if stage == "put" {
			once.Do(func() {
				_, etag, err := fx.rel.Get(ctx, key)
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := fx.rel.Put(ctx, key, []byte("not a list"), etag); err != nil {
					t.Error(err)
				}
			})
		}
		return nil
	})
	res, err = fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal)
	if err != nil || res.Revision != 5 {
		t.Fatalf("after a lost CAS = %+v %v, want revision 5 (4 reserved and lost)", res, err)
	}
	if l, ok := signinObject(t, fx.rel, fx.pub, fx.acct); !ok || l.Revision != 5 {
		t.Fatalf("the unverifiable object was not overwritten: %+v", l)
	}
}

func TestSigninDelayedRenewalLosesToDrain(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal); err != nil {
		t.Fatal(err)
	}
	other := reopenSigninConsole(t, fx, fx.srv.cfg.Releases, false, nil)

	paused, resume := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	useSigninStage(t, func(_ context.Context, _, stage string) error {
		// Only the first PUT (the renewal's) waits; a sync.Once would hold
		// the drain's PUT too, until the first returned.
		if stage == "put" && first.CompareAndSwap(false, true) {
			close(paused)
			<-resume
		}
		return nil
	})
	type result struct {
		res signinPublished
		err error
	}
	renewed := make(chan result, 1)
	go func() {
		res, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal)
		renewed <- result{res, err}
	}()
	<-paused
	// Meanwhile alice is removed and another process's drain publishes.
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	if err := other.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatalf("the drain: %v", err)
	}
	drained, _ := signinObject(t, fx.rel, fx.pub, fx.acct)
	close(resume)
	r := <-renewed
	if r.err != nil {
		t.Fatalf("the delayed renewal: %v", r.err)
	}
	if r.res.Revision <= drained.Revision {
		t.Fatalf("the delayed renewal wrote revision %d, not above the drain's %d", r.res.Revision, drained.Revision)
	}
	l, _ := signinObject(t, fx.rel, fx.pub, fx.acct)
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	if l.Revision != r.res.Revision || !l.Cutoffs().Voids(alice, fx.clock.Now().Unix()-1) {
		t.Fatalf("the renewal's retry %+v does not include the removal", l)
	}
}

func TestSigninPublishRebuildsFromSQL(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	if q := signinQueue(t, fx.st, fx.acctID); len(q) != 1 || !q[0].Done.Valid {
		t.Fatalf("queue %+v, want alice's row done", q)
	}
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	stranger := strings.Repeat("ab", 32)
	// A validly signed object carrying an entry SQL does not hold: the next
	// publish rebuilds from SQL alone, and keeps the done row.
	key := signin.ListKey(fx.acct)
	now := fx.clock.Now()
	wire, err := signin.SignList(fx.priv, signin.List{V: 1, Account: fx.acct, Revision: 50,
		Entries:  []signin.Entry{{Sub: stranger, At: now.Unix()}},
		SignedAt: now.Unix(), ValidUntil: now.Add(signin.ListLifetime).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	_, etag, _ := fx.rel.Get(ctx, key)
	if _, err := fx.rel.Put(ctx, key, wire, etag); err != nil {
		t.Fatal(err)
	}
	// One row too old to keep, one just inside the window.
	old := now.Add(-signinRevocationKeep - time.Minute).Unix()
	recent := now.Add(-signinRevocationKeep + time.Minute).Unix()
	bob, carol := strings.Repeat("0b", 32), strings.Repeat("0c", 32)
	for _, r := range []struct {
		sub string
		at  int64
	}{{bob, old}, {carol, recent}} {
		if _, err := fx.st.db.Exec(`INSERT INTO signin_revocations (account_id, sqid, subject, removed_at, at, done_at)
VALUES (?, ?, ?, ?, ?, ?)`, fx.acctID, fx.acct, r.sub, r.at, r.at, r.at); err != nil {
			t.Fatal(err)
		}
	}
	// A CAS retry reads again: a row stamped between the lost CAS and the
	// retry is in the retry's snapshot.
	dave := strings.Repeat("0d", 32)
	var once sync.Once
	useSigninStage(t, func(_ context.Context, _, stage string) error {
		if stage == "put" {
			once.Do(func() {
				_, etag, _ := fx.rel.Get(ctx, key)
				if _, err := fx.rel.Put(ctx, key, []byte("{}"), etag); err != nil {
					t.Error(err)
				}
				if _, err := fx.st.db.Exec(`INSERT INTO signin_revocations (account_id, sqid, subject, removed_at, at)
VALUES (?, ?, ?, ?, ?)`, fx.acctID, fx.acct, dave, now.Unix(), now.Unix()); err != nil {
					t.Error(err)
				}
			})
		}
		return nil
	})
	res, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal)
	if err != nil {
		t.Fatal(err)
	}
	l, _ := signinObject(t, fx.rel, fx.pub, fx.acct)
	if l.Revision != res.Revision || l.Revision <= 50 {
		t.Fatalf("revision %d (result %d), want above the bucket's 50", l.Revision, res.Revision)
	}
	var subs []string
	for _, e := range l.Entries {
		subs = append(subs, e.Sub)
	}
	slices.Sort(subs)
	want := []string{alice, carol, dave}
	slices.Sort(want)
	if !slices.Equal(subs, want) {
		t.Fatalf("entries %v, want alice (done), carol (inside the window) and dave (the retry's read); not the bucket's stranger, not bob", subs)
	}
	for _, r := range signinQueue(t, fx.st, fx.acctID) {
		if r.Subject == bob {
			t.Error("the publish kept a row older than 12 h + 5 min")
		}
	}
}

// ---- the drain ------------------------------------------------------------------

func TestSigninDrainStampsReadsPublishesBumps(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	serial := signinSerialOf(t, fx.rel)
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	removed := signinQueue(t, fx.st, fx.acctID)[0]
	stampAt := fx.advance(t, 2*time.Second)
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	q := signinQueue(t, fx.st, fx.acctID)
	if len(q) != 1 || q[0].ID != removed.ID || !q[0].At.Valid || q[0].At.Int64 != stampAt.Unix() || !q[0].Done.Valid {
		t.Fatalf("queue %+v, want the row stamped at %d (the drain's clock) and done", q, stampAt.Unix())
	}
	l, ok := signinObject(t, fx.rel, fx.pub, fx.acct)
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	if !ok || l.Revision != 1 || l.SignedAt != stampAt.Unix() || l.ValidUntil != stampAt.Add(10*time.Minute).Unix() ||
		len(l.Entries) != 1 || l.Entries[0].Sub != alice || l.Entries[0].At != stampAt.Unix() {
		t.Fatalf("the list %+v, want revision 1 with alice's entry at %d", l, stampAt.Unix())
	}
	if rev, pub, _ := signinListRow(t, fx.st, fx.acctID); rev != 1 || pub != stampAt.Unix() {
		t.Fatalf("signin_lists %d/%d", rev, pub)
	}
	if got := signinSerialOf(t, fx.rel); got != serial+1 {
		t.Fatalf("serial %d, want one bump from %d", got, serial)
	}
	owner := signinSubOf(t, fx.st, fx.acct, fx.owner)
	iat := stampAt.Add(-time.Minute)
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, alice, iat) {
		t.Error("the edge admits the removed member")
	}
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Error("the edge refuses the owner")
	}
}

func TestSigninDrainKeepsRowOnFailedCASOrBump(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		failKey   func(string) bool
		failErr   error
		published bool
	}{
		{"cas", func(k string) bool { return strings.HasPrefix(k, signin.ListPrefix) }, release.ErrCASConflict, false},
		{"bump", func(k string) bool { return k == release.SerialKey }, errors.New("serial write refused"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var flaky *signinFlakyStore
			fx := newSigninFx(t, signinFxOpts{Tweak: func(c *Config) {
				flaky = &signinFlakyStore{Store: c.Releases}
				c.Releases = flaky
			}})
			insertSigninGate(t, fx.st, fx.acctID, fx.app)
			if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
				t.Fatal(err)
			}
			flaky.setFail(func(k string) error {
				if tc.failKey(k) {
					return tc.failErr
				}
				return nil
			})
			first := fx.clock.Now()
			if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err == nil {
				t.Fatal("the drain reported success")
			}
			q := signinQueue(t, fx.st, fx.acctID)
			if len(q) != 1 || q[0].Done.Valid || q[0].Attempts != 1 || q[0].NextAt <= first.Unix() {
				t.Fatalf("queue %+v, want the row open with one attempt and a later next_at", q)
			}
			if !q[0].At.Valid {
				t.Fatalf("the row is not stamped: the stamp commits with the read")
			}
			if _, ok := signinObject(t, fx.rel, fx.pub, fx.acct); ok != tc.published {
				t.Fatalf("a list in the bucket: %v, want %v", ok, tc.published)
			}
			// The retry stamps and reads again, publishes and bumps: done.
			flaky.setFail(nil)
			fx.advance(t, time.Minute)
			if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
				t.Fatal(err)
			}
			if q := signinQueue(t, fx.st, fx.acctID); !q[0].Done.Valid {
				t.Fatalf("queue %+v after a good retry, want done", q)
			}
		})
	}
}

func TestSigninDrainImmediateAfterRemoval(t *testing.T) {
	old := signinDrainScanEvery
	signinDrainScanEvery = time.Hour // only the wake can run it in time
	passes := useSigninDrainPasses(t)
	t.Cleanup(func() { signinDrainScanEvery = old })
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); fx.srv.RunClaimWorker(ctx, "SigninDrain") }()
	defer func() { cancel(); <-stopped }()

	fx.setUser(fx.owner)
	c := signInPaul(t, fx.consoleFixture)
	status, _, body := postGated(t, fx.consoleFixture, c, fx.ts.URL+"/a/"+fx.acct+"/members/remove",
		map[string][]string{"csrf": {sessionToken(t, fx.consoleFixture, c)}, "address": {fx.member}})
	if status != 303 {
		t.Fatalf("remove = %d %s", status, body)
	}
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	signinAfterPass(t, passes, "the drain to publish the removal", func() bool {
		l, ok := signinObject(t, fx.rel, fx.pub, fx.acct)
		q := signinQueue(t, fx.st, fx.acctID)
		return ok && l.Cutoffs().Voids(alice, 0) && len(q) == 1 && q[0].Done.Valid
	})
}

func TestSigninDrainPicksUpOtherProcessRemoval(t *testing.T) {
	old := signinDrainScanEvery
	signinDrainScanEvery = 50 * time.Millisecond
	passes := useSigninDrainPasses(t)
	t.Cleanup(func() { signinDrainScanEvery = old })
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); fx.srv.RunClaimWorker(ctx, "SigninDrain") }()
	defer func() { cancel(); <-stopped }()

	// cmd/console member: another process, the same database, no wake.
	other, err := Open(fx.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	signinAfterPass(t, passes, "the scan to pick up the removal", func() bool {
		l, ok := signinObject(t, fx.rel, fx.pub, fx.acct)
		q := signinQueue(t, fx.st, fx.acctID)
		return ok && l.Cutoffs().Voids(alice, 0) && len(q) == 1 && q[0].Done.Valid
	})
}

func TestSigninDrainPausedAcrossRenewal(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	owner := signinSubOf(t, fx.st, fx.acct, fx.owner)
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	iat := fx.clock.Now().Add(-time.Minute)
	res, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal)
	if err != nil {
		t.Fatal(err)
	}
	// The drain is paused (not running) across a committed removal.
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	fx.advance(t, 3*time.Minute)
	if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal); !errors.Is(err, errSigninUnstamped) {
		t.Fatalf("a renewal across the unstamped removal = %v, want refused", err)
	}
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("before its admission limit the list stopped admitting")
	}
	// The list stops admitting at its admission limit: the app closes.
	fx.clock.Advance(res.SignedAt.Add(signin.MaxClockSkew).Sub(fx.clock.Now()))
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the edge still admits at the list's admission limit")
	}
	// The drain resumes: it stamps, publishes, and the app opens again.
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the app did not open again after the drain published")
	}
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, alice, iat) {
		t.Fatal("the removed member is admitted")
	}
}

func TestSigninReapCutoffPublished(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal); err != nil {
		t.Fatal(err)
	}
	owner := signinSubOf(t, fx.st, fx.acct, fx.owner)
	iat := fx.clock.Now()
	at := fx.advance(t, time.Second)
	if err := fx.st.ReapAccount(fx.acctID, at); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	l, ok := signinObject(t, fx.rel, fx.pub, fx.acct)
	if !ok || l.Revision != 2 || !l.Cutoffs().Voids(owner, iat.Unix()) {
		t.Fatalf("after the reap the list is %+v, want revision 2 with the account-wide cutoff", l)
	}
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the edge admits a pass from before the reap")
	}
	// Not renewed: no protected row is left.
	accts, err := fx.st.signinRenewAccounts(ctx)
	if err != nil || len(accts) != 0 {
		t.Fatalf("renewal accounts after the reap %+v %v, want none", accts, err)
	}
}

// ---- store and mode -----------------------------------------------------------

func TestSigninPublishNothingOnDirStore(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{DirStore: true})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	serial := signinSerialOf(t, fx.rel)
	for _, by := range []signinCaller{signinByDrain, signinByRenewal, signinByGateOn} {
		if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, by); !errors.Is(err, errSigninStoreNotAtomic) {
			t.Fatalf("publish by %v on a DirStore = %v, want errSigninStoreNotAtomic", by, err)
		}
	}
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); !errors.Is(err, errSigninStoreNotAtomic) {
		t.Fatalf("the drain on a DirStore = %v", err)
	}
	var logs bytes.Buffer
	restore := captureLogTo(&logs)
	for _, name := range []string{"SigninRenew", "SigninDrain"} {
		done := make(chan struct{})
		go func() { defer close(done); fx.srv.RunClaimWorker(context.Background(), name) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			restore()
			t.Fatalf("%s runs on a store without atomic conditional writes", name)
		}
	}
	restore()
	if !strings.Contains(logs.String(), "atomic") {
		t.Errorf("the workers logged %q, want the store named once", logs.String())
	}
	if _, _, ok := signinListRow(t, fx.st, fx.acctID); ok {
		t.Error("an SQL reserve on a DirStore")
	}
	if _, ok := signinObject(t, fx.rel, fx.pub, fx.acct); ok {
		t.Error("a list written to a DirStore")
	}
	if got := signinSerialOf(t, fx.rel); got != serial {
		t.Errorf("serial %d, want %d: no sign-in bump on a DirStore", got, serial)
	}
	if q := signinQueue(t, fx.st, fx.acctID); len(q) != 1 || q[0].Done.Valid {
		t.Errorf("queue %+v, want the removal kept open", q)
	}
}

// useSigninRenewEvents records the renewal scheduler's test events.
func useSigninRenewEvents(t *testing.T) <-chan string {
	t.Helper()
	ch := make(chan string, 64)
	old := signinRenewEvent
	signinRenewEvent = func(e string) {
		select {
		case ch <- e:
		default:
		}
	}
	t.Cleanup(func() { signinRenewEvent = old })
	return ch
}

func waitSigninEvent(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case e := <-ch:
			if e == want {
				return
			}
		case <-timeout:
			t.Fatalf("no renewal event %q", want)
		}
	}
}

func TestSigninWrongModeBefore(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	owner := signinSubOf(t, fx.st, fx.acct, fx.owner)
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	iat := fx.clock.Now().Add(-time.Minute)
	if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal); err != nil {
		t.Fatal(err)
	}
	store := fx.srv.cfg.Releases
	serial := signinSerialOf(t, fx.rel)
	events := useSigninRenewEvents(t)

	// The cutover marker removed, and the console restarted: state before.
	if err := fx.rel.Delete(ctx, lifetimesCutoverKey); err != nil {
		t.Fatal(err)
	}
	b := reopenSigninConsole(t, fx, store, false, nil)
	b.srv.lifetimesWatchOnce(ctx)
	if b.srv.cutover.current() != cutoverBefore {
		t.Fatalf("the restarted console is %s, want before", b.srv.cutover.current())
	}
	rev, _, _ := signinListRow(t, fx.st, fx.acctID)
	for _, by := range []signinCaller{signinByRenewal, signinByGateOn} {
		if _, err := b.srv.publishSigninList(ctx, fx.acctID, fx.acct, by); !errors.Is(err, errSigninWrongMode) {
			t.Fatalf("publish by %v in state before = %v, want errSigninWrongMode", by, err)
		}
	}
	wctx, wcancel := context.WithCancel(ctx)
	wdone := make(chan struct{})
	go func() { defer close(wdone); b.srv.RunClaimWorker(wctx, "SigninRenew") }()
	waitSigninEvent(t, events, "wrong-mode")
	wcancel()
	<-wdone
	if r, _, _ := signinListRow(t, fx.st, fx.acctID); r != rev {
		t.Fatalf("revision %d after the wrong-mode start, want %d: nothing reserved", r, rev)
	}
	if got := signinSerialOf(t, fx.rel); got != serial {
		t.Fatal("the wrong-mode start bumped the serial")
	}

	// A removal is still published by the drain, and refused at once.
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	if err := b.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatalf("the drain in state before: %v", err)
	}
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, alice, iat) {
		t.Fatal("the removed member is admitted")
	}
	last, _ := signinObject(t, fx.rel, fx.pub, fx.acct)
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the owner is refused before the admission limit")
	}
	// The existing pass lapses at the admission limit.
	fx.clock.Advance(time.Unix(last.SignedAt, 0).Add(signin.MaxClockSkew).Sub(fx.clock.Now()))
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the owner's pass outlives the list's admission limit")
	}

	// A restart back into the lifetimes mode reopens it.
	c := reopenSigninConsole(t, fx, store, false, nil)
	turnLifetimesOn(t, c.srv, fx.clock)
	rctx, rcancel := context.WithCancel(ctx)
	rdone := make(chan struct{})
	go func() { defer close(rdone); c.srv.RunClaimWorker(rctx, "SigninRenew") }()
	waitSigninEvent(t, events, "startup-done")
	rcancel()
	<-rdone
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the restart back did not reopen the app")
	}
}

func TestSigninClaimsConsoleFailsClosed(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	owner := signinSubOf(t, fx.st, fx.acct, fx.owner)
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	iat := fx.clock.Now().Add(-time.Minute)
	res, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal)
	if err != nil {
		t.Fatal(err)
	}
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the pass is not admitted to begin with")
	}

	// The same database, bucket and keys reopened as a claims console, with
	// a recorder under its claim boundary.
	claimActorWorld(t, fx.rel, fx.priv, fx.pub)
	versions := leasetest.NewVersionedBucket()
	versions.AddBucket(claimFxBucket)
	rec := &signinRecStore{Store: fx.rel}
	cl := reopenSigninConsole(t, fx, rec, true, func(c *Config) {
		c.HostClaim, c.HostConsoleID, c.Bucket, c.DBVersions = true, claimFxConsole, claimFxBucket, versions
	})
	if release.HasAtomicConditionalPut(cl.srv.cfg.Releases) {
		t.Fatal("the claims console's store promises atomic conditional puts")
	}
	serialPuts := len(rec.touched(release.SerialKey))
	for name, label := range map[string]string{
		"SigninDrain": "Member removals to boxes", // copy id jobs.signin_drain
		"SigninRenew": "Member list renewal",      // copy id jobs.signin_renew
	} {
		var logs strings.Builder
		restore := captureLogTo(&logs)
		done := make(chan struct{})
		go func() { defer close(done); cl.srv.RunClaimWorker(ctx, name) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			restore()
			t.Fatalf("%s did not return at once on a claims console", name)
		}
		restore()
		if want := "console: " + label + ": " + claimSigninUnsupportedMsg; !strings.Contains(logs.String(), want) {
			t.Errorf("%s logged %q, want %q", name, logs.String(), want)
		}
	}
	// A member removed meanwhile is not published: no publish is attempted.
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	cl.srv.wakeSigninDrain(fx.acctID)
	if err := cl.srv.signinDrainAccount(ctx, fx.acctID); err == nil {
		t.Fatal("the claims console's drain reported a publish")
	}
	if _, err := cl.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByDrain); err == nil {
		t.Fatal("the claims console published")
	}
	if ops := rec.touched("control/signin/"); len(ops) != 0 {
		t.Fatalf("the claims console touched the lists: %v", ops)
	}
	if n := len(rec.touched(release.SerialKey)); n != serialPuts {
		t.Fatal("the claims console bumped the serial for sign-in")
	}
	// The edge keeps admitting until the last list's admission limit, then
	// refuses: within 10 minutes of the last publish.
	limit := res.SignedAt.Add(signin.MaxClockSkew)
	fx.clock.Advance(limit.Add(-time.Second).Sub(fx.clock.Now()))
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the pass stopped before the list's admission limit")
	}
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, alice, iat) {
		t.Fatal("the removal reached the edge from a claims console")
	}
	fx.clock.Advance(time.Second)
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("the pass is admitted at the admission limit")
	}
	if limit.Sub(res.SignedAt) > 10*time.Minute {
		t.Fatal("closed later than 10 minutes after the last publish")
	}
}

func TestSigninNoUnstampedPublishAfterKeyLoss(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	owner := signinSubOf(t, fx.st, fx.acct, fx.owner)
	iat := fx.clock.Now().Add(-time.Minute)
	if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByRenewal); err != nil {
		t.Fatal(err)
	}
	rev, _, _ := signinListRow(t, fx.st, fx.acctID)
	// The key is lost; the start-up transaction queues an account-wide
	// cutoff, unstamped.
	if _, err := fx.st.db.Exec(`DELETE FROM signin_secret`); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	fx.advance(t, time.Second)
	for _, by := range []signinCaller{signinByRenewal, signinByGateOn} {
		if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, by); !errors.Is(err, errSigninUnstamped) {
			t.Fatalf("publish by %v after key loss = %v, want refused until the drain stamps", by, err)
		}
	}
	if r, _, _ := signinListRow(t, fx.st, fx.acctID); r != rev {
		t.Fatal("a refused publish reserved a revision")
	}
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	l, _ := signinObject(t, fx.rel, fx.pub, fx.acct)
	if !l.Cutoffs().Voids(owner, iat.Unix()) {
		t.Fatalf("the list %+v does not carry the account-wide cutoff", l)
	}
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, owner, iat) {
		t.Fatal("a pass minted under the lost key is admitted")
	}
}

// ---- the renewal, on fake time ------------------------------------------------

// signinMemStore is an atomic in-memory deployment store for the renewal's
// bubble. A GET captures the object when it starts (S3 reads after a write
// see it) and completes getDelay later; a list PUT lands putDelay after it
// starts. It records each list PUT that landed.
type signinMemStore struct {
	mu       sync.Mutex
	objs     map[string][]byte
	tags     map[string]string
	n        int
	getDelay time.Duration
	putDelay time.Duration
	bumpRead time.Duration // how long a serial GET takes
	panicAt  int           // the serial PUT that panics, from 1; 0 none
	bumpPuts int
	pub      ed25519.PublicKey
	landed   []signinLanded
	serials  int
}

type signinLanded struct {
	Sqid     string
	Revision uint64
	SignedAt time.Time
	At       time.Time
}

func newSigninMemStore(pub ed25519.PublicKey) *signinMemStore {
	return &signinMemStore{objs: map[string][]byte{}, tags: map[string]string{}, pub: pub}
}

func (m *signinMemStore) AtomicConditionalPut() {}

func signinSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *signinMemStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	m.mu.Lock()
	body, ok := m.objs[key]
	tag := m.tags[key]
	delay := m.getDelay
	if key == release.SerialKey {
		delay = m.bumpRead
	}
	m.mu.Unlock()
	if strings.HasPrefix(key, signin.ListPrefix) || key == release.SerialKey {
		if err := signinSleep(ctx, delay); err != nil {
			return nil, "", err
		}
	}
	if !ok {
		return nil, "", os.ErrNotExist
	}
	return body, tag, nil
}

func (m *signinMemStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	isList := strings.HasPrefix(key, signin.ListPrefix)
	if isList {
		m.mu.Lock()
		delay := m.putDelay
		m.mu.Unlock()
		if err := signinSleep(ctx, delay); err != nil {
			return "", err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if key == release.SerialKey {
		if m.bumpPuts++; m.bumpPuts == m.panicAt {
			panic("a serial PUT panicked")
		}
	}
	cur, ok := m.tags[key]
	if (ifMatch == "" && ok) || (ifMatch != "" && ifMatch != cur) {
		return "", release.ErrCASConflict
	}
	m.n++
	tag := fmt.Sprintf(`"v%d"`, m.n)
	m.objs[key], m.tags[key] = append([]byte(nil), body...), tag
	if key == release.SerialKey {
		m.serials++
	}
	if isList {
		sqid := strings.TrimSuffix(strings.TrimPrefix(key, signin.ListPrefix), ".json")
		if l, err := signin.OpenList(m.pub, body, sqid); err == nil {
			m.landed = append(m.landed, signinLanded{Sqid: sqid, Revision: l.Revision, SignedAt: time.Unix(l.SignedAt, 0), At: time.Now()})
		}
	}
	return tag, nil
}

func (m *signinMemStore) List(context.Context, string) ([]string, error)     { return nil, nil }
func (m *signinMemStore) ListDirs(context.Context, string) ([]string, error) { return nil, nil }
func (m *signinMemStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, key)
	delete(m.tags, key)
	return nil
}

func (m *signinMemStore) lists(sqid string) []signinLanded {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []signinLanded
	for _, l := range m.landed {
		if l.Sqid == sqid {
			out = append(out, l)
		}
	}
	return out
}

func (m *signinMemStore) serialPuts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.serials
}

// signinRenewWorld is a console in a synctest bubble: lifetimesNow is the
// bubble's clock, the store is a signinMemStore, and accounts named in
// gated have a protected gate row. Built and used inside the bubble.
type signinRenewWorld struct {
	st    *Store
	store *signinMemStore
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
	path  string
}

func newSigninRenewWorld(t *testing.T, gated map[int64]string) *signinRenewWorld {
	t.Helper()
	old := lifetimesNow
	lifetimesNow = time.Now
	t.Cleanup(func() { lifetimesNow = old })
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	w := &signinRenewWorld{store: newSigninMemStore(pub), priv: priv, pub: pub, path: t.TempDir() + "/console.db"}
	w.st = w.open(t)
	// A cutover marker: each console starts draining, "still starting",
	// which is not another mode, so the renewal runs (spec §6.1 step 0).
	marker := fmt.Sprintf(`{"at":%q,"by":"paul@keymail.dev"}`, time.Now().UTC().Format(time.RFC3339))
	if _, err := w.store.Put(context.Background(), lifetimesCutoverKey, []byte(marker), ""); err != nil {
		t.Fatal(err)
	}
	// The keys first: made after the gates, they would read as a lost key.
	if err := w.st.InitSigninSecret(context.Background()); err != nil {
		t.Fatal(err)
	}
	for id, sqid := range gated {
		if err := w.st.CreateAccount(id, sqid, sqid, signinFxOwner, time.Now()); err != nil {
			t.Fatal(err)
		}
		insertSigninGate(t, w.st, id, "app")
	}
	return w
}

func (w *signinRenewWorld) open(t *testing.T) *Store {
	t.Helper()
	st, err := Open(w.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// console starts a console process over the world: a fresh Server (no
// memory shared with an earlier one) running the renewal until the
// returned stop is called.
func (w *signinRenewWorld) console(t *testing.T) (srv *Server, stop func()) {
	t.Helper()
	return w.consoleWithStage(t, nil)
}

// Install the hook with its server before the renewal goroutine starts.
func (w *signinRenewWorld) consoleWithStage(t *testing.T, hook func(*Server, context.Context, string, string) error) (srv *Server, stop func()) {
	t.Helper()
	srv, err := NewServer(Config{Releases: w.store, Key: w.priv, ReleasePub: w.pub}, w.open(t))
	if err != nil {
		t.Fatal(err)
	}
	if hook != nil {
		useSigninStage(t, func(ctx context.Context, sqid, stage string) error {
			return hook(srv, ctx, sqid, stage)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); srv.StartSigninRenew(ctx) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop) // a test that fails early still ends the bubble's goroutines
	return srv, stop
}

// drainer starts a console process running only the drain worker.
func (w *signinRenewWorld) drainer(t *testing.T) *Server {
	t.Helper()
	srv, err := NewServer(Config{Releases: w.store, Key: w.priv, ReleasePub: w.pub}, w.open(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); srv.StartSigninDrain(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return srv
}

// remove adds and removes a member of the account, as another process does.
func (w *signinRenewWorld) remove(t *testing.T, acct int64, address string) {
	t.Helper()
	if err := w.st.AddMember(acct, address, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := w.st.RemoveMember(acct, address); err != nil {
		t.Fatal(err)
	}
}

// holdSigninConn takes st's one SQL connection until release is called.
func holdSigninConn(t *testing.T, st *Store) (release func()) {
	t.Helper()
	c, err := st.rawPool.Conn(context.Background())
	if err != nil {
		t.Error(err)
		return func() {}
	}
	return func() { _ = c.Close() }
}

// signinEdgeWatch runs Task 7's mirror over the world's store for the
// accounts accts (the watched one last, so it comes last in every round),
// started at start, and checks the invariant every second (on the half
// second, between events): the edge admits exactly while it holds a list
// with now + 5 min < valid_until. It records the completion of the first
// GET of each new revision of the watched account.
type signinEdgeWatch struct {
	t        *testing.T
	m        *edge.SigninMirror
	store    *signinMemStore
	sqid     string
	mu       sync.Mutex
	high     uint64
	held     uint64
	first    map[uint64]time.Time
	opened   bool // admitted at some sample
	openedAt time.Time
	closed   bool // refused at a sample after it first admitted
	reopened bool // admitted at a sample after it closed
	samples  int
}

func startSigninEdgeWatch(t *testing.T, w *signinRenewWorld, accts []string, start time.Duration, until time.Time) *signinEdgeWatch {
	t.Helper()
	sqid := accts[len(accts)-1]
	e := &signinEdgeWatch{t: t, store: w.store, sqid: sqid, first: map[uint64]time.Time{}}
	e.m = edge.NewSigninMirror(w.store, w.pub, time.Now, func() []string { return accts })
	e.m.OnGet(func(g edge.SigninGet) {
		if g.Account != sqid {
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		switch {
		case g.Revision == 0:
			e.held = 0
		case g.Revision >= e.high:
			if g.Revision > e.high {
				e.first[g.Revision] = g.At
				e.high = g.Revision
			}
			e.held = g.Revision
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		signinBubbleWait(start)
		e.m.Run(ctx)
	}()
	go func() {
		tick := time.Until(time.Now().Truncate(time.Second).Add(1500 * time.Millisecond))
		for {
			if signinSleep(ctx, tick) != nil || !time.Now().Before(until) {
				return
			}
			e.sample()
			tick = time.Second
		}
	}()
	return e
}

func (e *signinEdgeWatch) signedAt(rev uint64) (time.Time, bool) {
	for _, l := range e.store.lists(e.sqid) {
		if l.Revision == rev {
			return l.SignedAt, true
		}
	}
	return time.Time{}, false
}

func (e *signinEdgeWatch) sample() {
	now := time.Now()
	e.mu.Lock()
	held := e.held
	e.mu.Unlock()
	want := false
	if held != 0 {
		s, ok := e.signedAt(held)
		want = ok && now.Before(s.Add(signin.MaxClockSkew))
	}
	got := e.m.Admits(e.sqid, strings.Repeat("ee", 32), time.Unix(946684800, 0))
	if got != want {
		e.t.Errorf("at %v the edge admits %v, but it holds revision %d (want %v)", now.Format(time.TimeOnly), got, held, want)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.samples++
	if got {
		e.reopened = e.reopened || e.closed
		if !e.opened {
			e.opened, e.openedAt = true, now
		}
	} else if e.opened {
		e.closed = true
	}
}

// slack is, for each new revision after the first, the time between the
// completion of the edge's first GET of it and the admission limit of the
// list it replaced (signed_at + 5 min), and how long after its PUT landed
// that first GET completed.
func (e *signinEdgeWatch) slack() (measured, behind []time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var revs []uint64
	for r := range e.first {
		revs = append(revs, r)
	}
	slices.Sort(revs)
	lists := e.store.lists(e.sqid)
	landed := func(rev uint64) (signinLanded, bool) {
		for _, l := range lists {
			if l.Revision == rev {
				return l, true
			}
		}
		return signinLanded{}, false
	}
	for i := 1; i < len(revs); i++ {
		prev, ok1 := landed(revs[i-1])
		cur, ok2 := landed(revs[i])
		if !ok1 || !ok2 {
			continue
		}
		limit := prev.SignedAt.Add(signin.MaxClockSkew)
		measured = append(measured, limit.Sub(e.first[revs[i]]))
		behind = append(behind, e.first[revs[i]].Sub(cur.At))
	}
	return measured, behind
}

// signinRenewScenario injects fails consecutive failures into the renewal
// attempts after the first scheduled one (attempt 0 is the start-up
// renewal, attempt 1 the first scheduled one), at stage. Each failure
// takes its whole 10-second deadline unless quick.
type signinRenewScenario struct {
	stage string
	fails int
	quick bool
}

// signinRenewRun is one run of a scenario for 560 s of fake time. With
// edgeStart >= 0 an edge watches from then. It answers the store's landed
// lists for the watched account and the edge (nil without one).
func signinRenewRun(t *testing.T, sc signinRenewScenario, edgeStart time.Duration) ([]signinLanded, *signinEdgeWatch) {
	const sqid = "bah"
	accts := mirrorSqids(31)
	accts = append(accts, sqid)
	w := newSigninRenewWorld(t, map[int64]string{7: sqid})
	// A healthy attempt takes all but a millisecond of its 10 s deadline.
	w.store.getDelay, w.store.putDelay = time.Second, 9*time.Second-time.Millisecond
	start := time.Now()
	end := start.Add(560 * time.Second)
	var mu sync.Mutex
	attempt := -1
	hook := func(srv *Server, ctx context.Context, s, stage string) error {
		mu.Lock()
		if stage == "slot" {
			attempt++
		}
		n := attempt
		mu.Unlock()
		if sc.fails == 0 || stage != sc.stage || n < 2 || n >= 2+sc.fails {
			return nil
		}
		if sc.quick {
			return errors.New("injected quick failure")
		}
		if stage == "mutex" {
			// A drain holds the account's publication mutex past the
			// attempt's deadline.
			slot := srv.signin.pubSlot(7)
			slot <- struct{}{}
			go func() {
				signinBubbleWait(signinRenewDeadline + time.Second)
				<-slot
			}()
			return nil
		}
		if stage == "reserve" || stage == "published" {
			// The console's one SQL connection is held past the deadline,
			// so the stage's own statement waits for it.
			release := holdSigninConn(t, srv.store)
			go func() {
				signinBubbleWait(signinRenewDeadline + time.Second)
				release()
			}()
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}
	var e *signinEdgeWatch
	if edgeStart >= 0 {
		e = startSigninEdgeWatch(t, w, accts, edgeStart, end)
	}
	_, stop := w.consoleWithStage(t, hook)
	signinBubbleWait(time.Until(end))
	stop()
	synctest.Wait()
	return w.store.lists(sqid), e
}

// mirrorSqids is n valid account sqids that are not bah.
func mirrorSqids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("acct%c%c", 'a'+i/26, 'a'+i%26)
	}
	return out
}

// signinLogBuf is a log sink safe for the bubble's goroutines.
type signinLogBuf struct {
	mu    sync.Mutex
	b     strings.Builder
	lines []signinLogLine
}

type signinLogLine struct {
	at   time.Time
	text string
}

// transitions counts the edge's own closure and reopening lines for sqid
// logged after after.
func (l *signinLogBuf) transitions(sqid string, after time.Time) (closed, reopened int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, ln := range l.lines {
		if after.IsZero() || !ln.at.After(after) {
			continue
		}
		if strings.Contains(ln.text, "edge: sign-in apps of "+sqid+" closed: no current member list") {
			closed++
		}
		if strings.Contains(ln.text, "edge: sign-in apps of "+sqid+" open again") {
			reopened++
		}
	}
	return closed, reopened
}

func (l *signinLogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, signinLogLine{time.Now(), string(p)})
	return l.b.Write(p)
}

func (l *signinLogBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestSigninRenewalAcceptance(t *testing.T) {
	// The §6.1 slack figures for zero, one and two consecutive failures.
	figures := []time.Duration{62 * time.Second, 37 * time.Second, 12 * time.Second}
	var cases []signinRenewScenario
	cases = append(cases, signinRenewScenario{})
	for _, stage := range []string{"slot", "mutex", "get", "reserve", "put", "published"} {
		for fails := 1; fails <= 3; fails++ {
			cases = append(cases, signinRenewScenario{stage: stage, fails: fails})
		}
	}
	cases = append(cases, signinRenewScenario{stage: "get", fails: 3, quick: true})
	for _, sc := range cases {
		name := fmt.Sprintf("%s/%d", sc.stage, sc.fails)
		if sc.quick {
			name += "/quick"
		}
		t.Run(name, func(t *testing.T) {
			// Pass 1, the console alone: when does the first successful
			// renewal after the failures land? Pass 2 phases the edge's
			// backstop so the watched account's GET starts just before it,
			// the worst case for that list.
			var landed []signinLanded
			synctest.Test(t, func(t *testing.T) {
				landed, _ = signinRenewRun(t, sc, -1)
			})
			// Attempt 0 is the start-up renewal and attempt 1 the first
			// scheduled one; the first list after the failures (or, after
			// a failure past its PUT, the first failed attempt's) is the
			// third to land.
			idx := 1
			if sc.fails > 0 {
				idx = 2
			}
			if idx >= len(landed) {
				t.Fatalf("pass 1 landed %d lists, want more than %d", len(landed), idx)
			}
			epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) // a bubble's clock starts here
			e := landed[idx].At.Sub(epoch)
			edgeStart := (e - 7*time.Second - time.Millisecond) % (30 * time.Second)
			logs := &signinLogBuf{}
			synctest.Test(t, func(t *testing.T) {
				restore := captureLogTo(logs)
				defer restore()
				lists, watch := signinRenewRun(t, sc, edgeStart)
				if len(lists) < 3 {
					t.Fatalf("only %d lists landed", len(lists))
				}
				measured, behind := watch.slack()
				if len(measured) == 0 {
					t.Fatal("the edge read no new revision")
				}
				// §6.1: on a healthy store the edge's first GET of a new
				// list completes within 38 s of its PUT.
				for i, b := range behind {
					if b < 0 || b > 38*time.Second {
						t.Errorf("new revision %d: first GET %v after its PUT, want within 38s", i+1, b)
					}
				}
				closed, reopened := logs.transitions("bah", watch.openedAt)
				if watch.closed != (closed > 0) || watch.reopened != (reopened > 0) {
					t.Errorf("the edge closed %v and reopened %v, but logged %d closures and %d reopenings:\n%s",
						watch.closed, watch.reopened, closed, reopened, logs)
				}
				switch {
				case sc.quick:
					// Only the invariant (checked at every sample).
				case sc.fails < 3:
					// Against the list the edge held when it first read
					// the new one (a list a failed attempt put after its
					// PUT landed may be skipped by the edge, and counts
					// as nothing).
					f := sc.fails
					for i := range measured {
						if measured[i] < figures[f] {
							t.Errorf("new revision %d: slack %v, want at least %v", i+1, measured[i], figures[f])
						}
					}
					if watch.closed {
						t.Error("the edge stopped admitting")
					}
				case sc.stage == "published":
					// Each failed attempt's PUT landed: the edge reads a
					// newer list every time and never closes.
					for i := range measured {
						if measured[i] <= 0 {
							t.Errorf("new revision %d read %v after the admission limit", i+1, -measured[i])
						}
					}
					if watch.closed {
						t.Error("the edge stopped admitting")
					}
				default:
					if !watch.closed {
						t.Error("three full-deadline failures, and the edge never stopped admitting")
					}
					if !watch.reopened {
						t.Error("the edge did not admit again when the next success was read")
					}
				}
			})
		})
	}
}

func TestSigninRenewalBookkeepingFailureRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		accts := append(mirrorSqids(3), "bah")
		w := newSigninRenewWorld(t, map[int64]string{7: "bah"})
		w.store.getDelay = time.Second
		start := time.Now()
		var mu sync.Mutex
		attempt := -1
		failedAt := time.Time{}
		hook := func(srv *Server, ctx context.Context, _, stage string) error {
			mu.Lock()
			if stage == "slot" {
				attempt++
			}
			n := attempt
			mu.Unlock()
			if n == 1 && stage == "published" {
				// The console's one SQL connection is held from just after
				// the PUT past the attempt's deadline.
				release := holdSigninConn(t, srv.store)
				deadline, _ := ctx.Deadline()
				mu.Lock()
				failedAt = deadline
				mu.Unlock()
				go func() {
					signinBubbleWait(time.Until(deadline.Add(time.Second)))
					release()
				}()
			}
			return nil
		}
		end := start.Add(300 * time.Second)
		e := startSigninEdgeWatch(t, w, accts, 0, end)
		_, stop := w.consoleWithStage(t, hook)
		signinBubbleWait(200 * time.Second)
		// The failed attempt's list is valid on the edge, published_at did
		// not advance, and the retry has not yet come.
		lists := w.store.lists("bah")
		if len(lists) != 2 {
			t.Fatalf("%d lists by 200 s, want the start-up one and the failed attempt's", len(lists))
		}
		_, published, _ := signinListRow(t, w.st, 7)
		if published != lists[0].At.Unix() {
			t.Fatalf("published_at %d, want the start-up list's %d: not advanced by the failed bookkeeping", published, lists[0].At.Unix())
		}
		signinBubbleWait(time.Until(end))
		stop()
		lists = w.store.lists("bah")
		mu.Lock()
		retryDue := failedAt.Add(signinRenewRetry)
		mu.Unlock()
		if len(lists) < 3 || lists[2].Revision <= lists[1].Revision || lists[2].SignedAt.Before(retryDue) ||
			lists[2].SignedAt.After(retryDue.Add(2*time.Second)) {
			t.Fatalf("lists %+v, want a higher revision signed about 15 s after the attempt failed at %v", lists, failedAt)
		}
		if e.closed {
			t.Error("the edge stopped admitting")
		}
	})
}

func TestSigninRenewalRestartPublishesAndBumpsOnce(t *testing.T) {
	t.Run("protected", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w := newSigninRenewWorld(t, map[int64]string{7: "bah"})
			w.store.getDelay = time.Second
			e := startSigninEdgeWatch(t, w, append(mirrorSqids(3), "bah"), 0, time.Now().Add(600*time.Second))
			_, stop := w.console(t)
			// Just before the renewal was due, the console restarts.
			signinBubbleWait(178 * time.Second)
			if n := w.store.serialPuts(); n != 1 {
				t.Errorf("%d serial bumps after the first start, want 1", n)
			}
			stop()
			before := len(w.store.lists("bah"))
			_, stop = w.console(t)
			signinBubbleWait(5 * time.Second)
			lists := w.store.lists("bah")
			if len(lists) != before+1 {
				t.Fatalf("%d lists after the restart, want one more than %d: the start publishes at once", len(lists), before)
			}
			if n := w.store.serialPuts(); n != 2 {
				t.Errorf("%d serial bumps after the restart, want 2: once per start", n)
			}
			// The next renewal is scheduled from the start-up publish.
			restarted := lists[len(lists)-1]
			_, published, _ := signinListRow(t, w.st, 7)
			signinBubbleWait(time.Until(time.Unix(published, 0).Add(signinRenewEvery).Add(5 * time.Second)))
			lists = w.store.lists("bah")
			next := lists[len(lists)-1]
			if next.Revision <= restarted.Revision || next.SignedAt.Before(time.Unix(published, 0).Add(signinRenewEvery)) {
				t.Fatalf("lists %+v, want a renewal 3 minutes after published_at %d", lists, published)
			}
			signinBubbleWait(time.Until(time.Unix(published, 0).Add(4 * time.Minute)))
			stop()
			if !e.opened || e.closed {
				t.Errorf("the edge opened %v, closed %v: want admitting throughout", e.opened, e.closed)
			}
		})
	})
	t.Run("no protected row", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			w := newSigninRenewWorld(t, nil)
			_, stop := w.console(t)
			synctest.Wait()
			signinBubbleWait(time.Minute)
			stop()
			if n := w.store.serialPuts(); n != 0 {
				t.Errorf("%d serial bumps with no protected row, want none", n)
			}
		})
	})
}

func TestSigninRenewalHungAccountIsolated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newSigninRenewWorld(t, map[int64]string{7: "bah", 8: "bag"})
		useSigninStage(t, func(ctx context.Context, sqid, stage string) error {
			if sqid == "bag" && stage == "get" {
				<-ctx.Done() // every store call of bag's hangs
				return ctx.Err()
			}
			return nil
		})
		start := time.Now()
		_, stop := w.console(t)
		signinBubbleWait(400 * time.Second)
		stop()
		if got := w.store.lists("bag"); len(got) != 0 {
			t.Fatalf("the hung account published %+v", got)
		}
		lists := w.store.lists("bah")
		if len(lists) < 3 {
			t.Fatalf("bah published %d lists in 400 s, want the start-up one and two renewals", len(lists))
		}
		if lists[0].At.Sub(start) > time.Second {
			t.Errorf("bah's start-up list landed at +%v, held up by the hung account", lists[0].At.Sub(start))
		}
		for i := 1; i < len(lists); i++ {
			if gap := lists[i].At.Sub(lists[i-1].At); gap != signinRenewEvery {
				t.Errorf("bah's renewal %d came %v after the last, want %v", i, gap, signinRenewEvery)
			}
		}
	})
}

// signinClockTime is the Time a console's time.Now gives when its wall clock
// reads wall and its monotonic clock mono: a Time with both readings, set
// independently. A real step of the wall clock leaves the monotonic one
// alone, so the two disagree; Time.Add moves both, so no test built on it
// can show code that compares the monotonic readings by mistake. The
// package time has no call that makes such a Time (and inside a synctest
// bubble time.Now carries no monotonic reading at all), so this writes the
// fields of time.Time as its source documents them.
func signinClockTime(wall time.Time, mono time.Duration) time.Time {
	var out time.Time
	f := (*struct {
		wall uint64
		ext  int64
		loc  *time.Location
	})(unsafe.Pointer(&out))
	since1885 := wall.Unix() - time.Date(1885, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	f.wall = 1<<63 | uint64(since1885)<<30 | uint64(wall.Nanosecond())
	f.ext = int64(mono)
	return out
}

// useSigninSteppableClock makes lifetimesNow a clock with both readings, as
// time.Now is in production, over the bubble's time. The returned value is
// how far its wall clock has been set back.
func useSigninSteppableClock(t *testing.T) *atomic.Int64 {
	t.Helper()
	// What a step looks like: an hour back by wall, a second on by
	// monotonic, and Go orders the two by the monotonic reading.
	at := time.Now()
	a, b := signinClockTime(at, time.Minute), signinClockTime(at.Add(-time.Hour), time.Minute+time.Second)
	if b.Sub(a) != time.Second || !b.After(a) || b.Round(0).Sub(a.Round(0)) != -time.Hour || !a.Round(0).Equal(at) {
		t.Fatalf("signinClockTime no longer matches time.Time: %v by monotonic, %v by wall", b.Sub(a), b.Round(0).Sub(a.Round(0)))
	}
	back := new(atomic.Int64)
	lifetimesNow = func() time.Time { // newSigninRenewWorld restores it
		now := time.Now()
		return signinClockTime(now.Add(-time.Duration(back.Load())), time.Minute+now.Sub(at))
	}
	return back
}

// TestSigninRenewalSurvivesClockStepBack: the console's wall clock is set
// back an hour. The last publish, or a pending retry, is then an hour ahead
// and no reason to wait: the account is renewed at once.
func TestSigninRenewalSurvivesClockStepBack(t *testing.T) {
	for _, retrying := range []bool{false, true} {
		t.Run(fmt.Sprintf("retrying=%v", retrying), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newSigninRenewWorld(t, map[int64]string{7: "bah"})
				back := useSigninSteppableClock(t)
				var failed atomic.Bool
				useSigninStage(t, func(_ context.Context, _, stage string) error {
					if retrying && stage == "get" && failed.CompareAndSwap(false, true) {
						return errors.New("the store is down")
					}
					return nil
				})
				_, stop := w.console(t)
				defer stop()
				signinBubbleWait(time.Second)
				before := len(w.store.lists("bah"))
				back.Store(int64(time.Hour))
				signinBubbleWait(2 * signinRenewPoll)
				if n := len(w.store.lists("bah")); n != before+1 {
					t.Fatalf("%d lists after the clock stepped back, want %d: renewed once, at once", n, before+1)
				}
				if _, published, _ := signinListRow(t, w.st, 7); published > lifetimesNow().Unix() {
					t.Fatalf("published_at %d is still in the future", published)
				}
			})
		})
	}
}

// TestSigninDrainSurvivesClockStepBack: a retry time from before the clock
// was set back does not hold a removal for an hour.
func TestSigninDrainSurvivesClockStepBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newSigninRenewWorld(t, map[int64]string{7: "bah"})
		back := useSigninSteppableClock(t)
		var failed atomic.Bool
		useSigninStage(t, func(_ context.Context, _, stage string) error {
			if stage == "get" && failed.CompareAndSwap(false, true) {
				return errors.New("the store is down")
			}
			return nil
		})
		w.remove(t, 7, "bob@keymail.dev")
		w.drainer(t)
		signinBubbleWait(time.Second)
		if q := signinQueue(t, w.st, 7); len(q) != 1 || q[0].Attempts != 1 {
			t.Fatalf("queue %+v, want one failed attempt", q)
		}
		back.Store(int64(time.Hour))
		signinBubbleWait(signinDrainScanEvery + time.Second)
		if !w.drained(t, 7) {
			t.Fatalf("queue %+v: the removal waits for a retry time an hour ahead", signinQueue(t, w.st, 7))
		}
	})
}

// TestSigninDrainStampsUngatedAccount: an account with neither a protected
// gate nor a list has its removal stamped and kept, and nothing published;
// its first snapshot, at gate-on, includes it.
func TestSigninDrainStampsUngatedAccount(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	serial := signinSerialOf(t, fx.rel)
	if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	if q := signinQueue(t, fx.st, fx.acctID); len(q) != 1 || !q[0].At.Valid || q[0].Done.Valid {
		t.Fatalf("queue %+v, want the row stamped and kept open", q)
	}
	if _, ok := signinObject(t, fx.rel, fx.pub, fx.acct); ok || signinSerialOf(t, fx.rel) != serial {
		t.Fatal("an account with no gate and no list was published or announced")
	}
	if due, err := fx.st.signinDueAccounts(ctx, fx.clock.Now()); err != nil || len(due) != 0 {
		t.Fatalf("due %v %v, want none: the scan must not spin on a stamped row it cannot publish", due, err)
	}
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	if _, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, signinByGateOn); err != nil {
		t.Fatal(err)
	}
	if l, ok := signinObject(t, fx.rel, fx.pub, fx.acct); !ok || !l.Cutoffs().Voids(signinSubOf(t, fx.st, fx.acct, fx.member), 0) {
		t.Fatalf("the first snapshot %+v misses the removal", l)
	}
}

// ---- Astra review, fix round 1 --------------------------------------------------

// TestSigninDrainBumpNeverMarksAnotherRemoval (Critical 1): while the bump
// is in flight the sweep deletes the snapshotted row and a new removal is
// queued. The new row was in no published snapshot, so it stays open.
func TestSigninDrainBumpNeverMarksAnotherRemoval(t *testing.T) {
	for _, stamped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stamped=%v", stamped), func(t *testing.T) {
			ctx := context.Background()
			var flaky *signinFlakyStore
			fx := newSigninFx(t, signinFxOpts{Tweak: func(c *Config) {
				flaky = &signinFlakyStore{Store: c.Releases}
				c.Releases = flaky
			}})
			insertSigninGate(t, fx.st, fx.acctID, fx.app)
			if err := fx.st.AddMember(fx.acctID, "bob@keymail.dev", RoleMember, fx.clock.Now()); err != nil {
				t.Fatal(err)
			}
			if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			flaky.setFail(func(k string) error {
				if k == release.SerialKey {
					once.Do(func() {
						if n, err := fx.st.sweepSigninRevocations(ctx, fx.clock.Now().Add(signinRevocationKeep+time.Minute)); err != nil || n != 1 {
							t.Errorf("the sweep deleted %d rows: %v, want the snapshotted one", n, err)
						}
						if err := fx.st.RemoveMember(fx.acctID, "bob@keymail.dev"); err != nil {
							t.Error(err)
						}
						if stamped {
							if err := fx.st.signinStampOnly(ctx, fx.acctID); err != nil {
								t.Error(err)
							}
						}
					})
				}
				return nil
			})
			if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
				t.Fatal(err)
			}
			q := signinQueue(t, fx.st, fx.acctID)
			if len(q) != 1 || q[0].Subject != signinSubOf(t, fx.st, fx.acct, "bob@keymail.dev") || q[0].Done.Valid || q[0].At.Valid != stamped {
				t.Fatalf("queue %+v, want bob's removal open: no snapshot included it", q)
			}
		})
	}
}

// TestSigninDrainFreshRemovalNoBackoff (Critical 3): a removal another
// process commits while an attempt is failing had no attempt of its own, so
// it inherits neither its count nor its backoff, and is due at once.
func TestSigninDrainFreshRemovalNoBackoff(t *testing.T) {
	ctx := context.Background()
	for _, failKey := range []string{release.SerialKey, signin.ListKey("bah")} {
		t.Run(failKey, func(t *testing.T) {
			var flaky *signinFlakyStore
			fx := newSigninFx(t, signinFxOpts{Tweak: func(c *Config) {
				flaky = &signinFlakyStore{Store: c.Releases}
				c.Releases = flaky
			}})
			insertSigninGate(t, fx.st, fx.acctID, fx.app)
			if err := fx.st.AddMember(fx.acctID, "bob@keymail.dev", RoleMember, fx.clock.Now()); err != nil {
				t.Fatal(err)
			}
			if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
				t.Fatal(err)
			}
			if _, err := fx.st.db.Exec(`UPDATE signin_revocations SET attempts = 6`); err != nil {
				t.Fatal(err)
			}
			other, err := Open(fx.dbPath) // cmd/console member: no wake
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			var once sync.Once
			flaky.setFail(func(k string) error {
				if k != failKey {
					return nil
				}
				once.Do(func() {
					if err := other.RemoveMember(fx.acctID, "bob@keymail.dev"); err != nil {
						t.Error(err)
					}
				})
				return errors.New("the store is down")
			})
			if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err == nil {
				t.Fatal("the drain reported success")
			}
			q := signinQueue(t, fx.st, fx.acctID)
			now := fx.clock.Now().Unix()
			if len(q) != 2 || q[0].Attempts != 7 || q[0].NextAt != now+60 {
				t.Fatalf("queue %+v, want alice's row on attempt 7 and due in 60 s", q)
			}
			if q[1].Attempts != 0 || q[1].NextAt > now {
				t.Fatalf("bob's row %+v inherited the failed attempt's backoff", q[1])
			}
			if due, err := fx.st.signinDueAccounts(ctx, fx.clock.Now().Add(5*time.Second)); err != nil || !slices.Contains(due, fx.acctID) {
				t.Fatalf("the next 5 s scan finds %v %v, want the account", due, err)
			}
		})
	}
}

// TestSigninDrainLargeBacklogCompletes (Important 7): more open rows than
// SQLite binds parameters, of one subject, complete in one drain.
func TestSigninDrainLargeBacklogCompletes(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{})
	insertSigninGate(t, fx.st, fx.acctID, fx.app)
	if _, err := fx.st.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 33000)
INSERT INTO signin_revocations (account_id, sqid, subject, removed_at) SELECT ?, ?, ?, 1 FROM n`,
		fx.acctID, fx.acct, strings.Repeat("0a", 32)); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	var open int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM signin_revocations WHERE done_at IS NULL`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("%d rows still open (%v) after a published and announced snapshot", open, err)
	}
}

// drained reports whether every queued row of the account is done.
func (w *signinRenewWorld) drained(t *testing.T, acct int64) bool {
	t.Helper()
	q := signinQueue(t, w.st, acct)
	for _, r := range q {
		if !r.Done.Valid {
			return false
		}
	}
	return len(q) > 0
}

// TestSigninDrainHungAccountsIsolated (Critical 2): several accounts whose
// store calls hang do not delay a healthy one, whether its removal is woken
// in this process or found by the scan; and no account ever has two drains
// at once, however often it is woken.
func TestSigninDrainHungAccountsIsolated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gated := map[int64]string{7: "bah", 8: "bag"}
		hung := map[string]bool{}
		for i, sqid := range mirrorSqids(6) {
			gated[int64(100+i)], hung[sqid] = sqid, true
		}
		w := newSigninRenewWorld(t, gated)
		var mu sync.Mutex
		in, worst := map[string]int{}, 0
		useSigninStage(t, func(ctx context.Context, sqid, stage string) error {
			if stage != "mutex" || !hung[sqid] {
				return nil
			}
			mu.Lock()
			in[sqid]++
			worst = max(worst, in[sqid])
			mu.Unlock()
			<-ctx.Done()
			mu.Lock()
			in[sqid]--
			mu.Unlock()
			return ctx.Err()
		})
		for i := range 6 {
			w.remove(t, int64(100+i), "eve@keymail.dev")
		}
		srv := w.drainer(t)
		signinBubbleWait(time.Second) // the six are in flight, and hang
		w.remove(t, 7, "bob@keymail.dev")
		srv.wakeSigninDrain(7)
		for range 3 {
			srv.wakeSigninDrain(100)
		}
		signinBubbleWait(time.Second)
		if !w.drained(t, 7) {
			t.Error("a healthy account's woken removal waits for hung accounts")
		}
		w.remove(t, 8, "bob@keymail.dev") // another process: no wake
		signinBubbleWait(signinDrainScanEvery + time.Second)
		if !w.drained(t, 8) {
			t.Error("a healthy account's removal waits past the 5 s scan for hung accounts")
		}
		signinBubbleWait(2 * time.Minute)
		mu.Lock()
		defer mu.Unlock()
		if worst != 1 {
			t.Errorf("an account had %d drains at once, want 1", worst)
		}
	})
}

// TestSigninRenewalDeadlineCountsHeldDatabase (Important 4): the console's
// one SQL connection is held across an account's due time. Its attempt is
// still due then, fails at due + 10 s, and is retried 15 s later.
func TestSigninRenewalDeadlineCountsHeldDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newSigninRenewWorld(t, map[int64]string{7: "bah"})
		start := time.Now()
		var mu sync.Mutex
		var due []time.Duration
		useSigninStage(t, func(_ context.Context, _, stage string) error {
			if stage == "slot" {
				mu.Lock()
				due = append(due, time.Since(start))
				mu.Unlock()
			}
			return nil
		})
		srv, stop := w.console(t)
		defer stop()
		signinBubbleWait(170 * time.Second)
		release := holdSigninConn(t, srv.store)
		signinBubbleWait(30 * time.Second) // past due (180 s) and its deadline (190 s)
		release()
		signinBubbleWait(20 * time.Second)
		mu.Lock()
		defer mu.Unlock()
		want := []time.Duration{0, signinRenewEvery, signinRenewEvery + signinRenewDeadline + signinRenewRetry}
		if !slices.Equal(due, want) {
			t.Fatalf("attempts at %v, want %v", due, want)
		}
		if lists := w.store.lists("bah"); len(lists) != 2 || lists[1].At.Sub(start) != want[2] {
			t.Fatalf("lists %+v, want the second at +%v", lists, want[2])
		}
	})
}

// TestSigninPublishRechecksMode (Important 5): the console enters the state
// before while a renewal or gate-on waits for the account's publication
// lock, or between its reserve and its PUT, or before a CAS retry. Nothing
// is written after that.
func TestSigninPublishRechecksMode(t *testing.T) {
	for _, by := range []signinCaller{signinByRenewal, signinByGateOn} {
		for _, at := range []string{"queued", "put", "cas retry"} {
			t.Run(by.String()+"/"+at, func(t *testing.T) {
				var flaky *signinFlakyStore
				fx := newSigninFx(t, signinFxOpts{Tweak: func(c *Config) {
					flaky = &signinFlakyStore{Store: c.Releases}
					c.Releases = flaky
				}})
				ctx := context.Background()
				insertSigninGate(t, fx.st, fx.acctID, fx.app)
				g := fx.srv.cutover
				g.mu.Lock()
				g.state, g.markerSeen = cutoverUnknown, false
				g.mu.Unlock()
				toBefore := func() { g.observe(nil, nil, fx.clock.Now()) } // the watcher reads: no marker
				if at == "cas retry" {
					flaky.setFail(func(string) error { toBefore(); return release.ErrCASConflict })
				}
				slot := fx.srv.signin.pubSlot(fx.acctID)
				waiting := make(chan struct{})
				useSigninStage(t, func(_ context.Context, _, stage string) error {
					switch {
					case at == "queued" && stage == "mutex":
						slot <- struct{}{} // a drain holds it
						close(waiting)
					case at == "put" && stage == "put":
						toBefore()
					case at == "queued" && stage == "get":
						t.Error("the publish went on past the lock in the state before")
					}
					return nil
				})
				errc := make(chan error, 1)
				go func() {
					_, err := fx.srv.publishSigninList(ctx, fx.acctID, fx.acct, by)
					errc <- err
				}()
				if at == "queued" {
					<-waiting
					toBefore()
					<-slot
				}
				if err := <-errc; !errors.Is(err, errSigninWrongMode) {
					t.Fatalf("publish = %v, want errSigninWrongMode", err)
				}
				if l, ok := signinObject(t, fx.rel, fx.pub, fx.acct); ok {
					t.Fatalf("a list %+v was written in the state before", l)
				}
				want := int64(1) // reserved before the console entered it
				if at == "queued" {
					want = 0
				}
				if rev, _, _ := signinListRow(t, fx.st, fx.acctID); rev != want {
					t.Fatalf("revision %d, want %d: none reserved in the state before", rev, want)
				}
			})
		}
	}
}

// TestSigninDrainBoundFullOfHungAccounts states the drain's worst case: with
// every place taken by a hung account, a healthy one waits for the first to
// run out of time, 10 s, and no longer.
func TestSigninDrainBoundFullOfHungAccounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gated := map[int64]string{7: "bah"}
		for i, sqid := range mirrorSqids(signinDrainParallel) {
			gated[int64(100+i)] = sqid
		}
		w := newSigninRenewWorld(t, gated)
		useSigninStage(t, func(ctx context.Context, sqid, stage string) error {
			if stage != "get" || sqid == "bah" {
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		})
		for i := range signinDrainParallel {
			w.remove(t, int64(100+i), "eve@keymail.dev")
		}
		srv := w.drainer(t)
		signinBubbleWait(time.Second)
		w.remove(t, 7, "bob@keymail.dev")
		srv.wakeSigninDrain(7)
		signinBubbleWait(signinPublishBudget - 2*time.Second)
		if w.drained(t, 7) {
			t.Error("more than signinDrainParallel accounts drain at once")
		}
		signinBubbleWait(2 * time.Second)
		if !w.drained(t, 7) {
			t.Error("the healthy account did not drain once a place was free")
		}
	})
}

// TestSigninDrainManyAccountsShareBumps: 32 accounts drained at once all
// finish within seconds. Bumps of their own would race for the one serial
// object, and most would fail and back off.
func TestSigninDrainManyAccountsShareBumps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gated := map[int64]string{}
		for i, sqid := range mirrorSqids(32) {
			gated[int64(100+i)] = sqid
		}
		w := newSigninRenewWorld(t, gated)
		w.store.bumpRead = 100 * time.Millisecond
		for id := range gated {
			w.remove(t, id, "eve@keymail.dev")
		}
		w.drainer(t)
		signinBubbleWait(time.Second)
		for id, sqid := range gated {
			if !w.drained(t, id) {
				t.Errorf("%s is not drained after a second: %+v", sqid, signinQueue(t, w.st, id))
			}
		}
		if n := w.store.serialPuts(); n == 0 || n > 8 {
			t.Errorf("%d serial bumps for 32 drains at once, want a few shared ones", n)
		}
	})
}

// TestSigninBumpSharesOnlyLaterBumps: a caller that arrives while a bump is
// in flight waits for the next: the one in flight may have been read before
// its list was written. And one caller's failure does not fail another.
func TestSigninBumpSharesOnlyLaterBumps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newSigninRenewWorld(t, nil)
		w.store.bumpRead = time.Second
		srv, err := NewServer(Config{Releases: w.store, Key: w.priv, ReleasePub: w.pub}, w.st)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		short, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		defer cancel()
		var wg sync.WaitGroup
		call := func(after time.Duration, ctx context.Context, wantErr bool, want time.Duration) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				signinBubbleWait(after)
				err := srv.signinBump(ctx)
				if at := time.Since(start); (err != nil) != wantErr || at != want {
					t.Errorf("the call at +%v returned %v at +%v, want error %v at +%v", after, err, at, wantErr, want)
				}
			}()
		}
		call(0, context.Background(), false, time.Second)
		// Joins the next bump first and leads it, but runs out of time.
		call(400*time.Millisecond, short, true, 1200*time.Millisecond)
		call(500*time.Millisecond, context.Background(), false, 2200*time.Millisecond)
		wg.Wait()
	})
}

// TestSigninRenewalDeadlineFromDueTime: an attempt dispatched late still ends
// 10 s after it was due, not 10 s after it was started. One whose whole
// deadline passed before it was dispatched has failed, and is counted and
// logged as any failure is; a new attempt, with a deadline of its own,
// starts at once.
func TestSigninRenewalDeadlineFromDueTime(t *testing.T) {
	for _, c := range []struct {
		late, want time.Duration
		missed     bool
	}{
		{0, signinRenewDeadline, false},
		{4 * time.Second, signinRenewDeadline - 4*time.Second, false},
		{signinRenewDeadline, signinRenewDeadline, true},
		{11 * time.Second, signinRenewDeadline, true},
	} {
		t.Run(c.late.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newSigninRenewWorld(t, map[int64]string{7: "bah"})
				srv, err := NewServer(Config{Releases: w.store, Key: w.priv, ReleasePub: w.pub}, w.st)
				if err != nil {
					t.Fatal(err)
				}
				logs := &signinLogBuf{}
				restore := captureLogTo(logs)
				defer restore()
				published := time.Now().Add(-signinRenewEvery - c.late)
				r := newSigninRenewer(srv)
				r.started, r.read = true, true
				// Two failures before this one, so a missed attempt is the third.
				r.state[7] = &signinRenewState{id: 7, sqid: "bah", protected: true, fails: 2, due: published.Add(signinRenewEvery)}
				var left time.Duration
				var fails int
				var jobErr string
				useSigninStage(t, func(ctx context.Context, _, stage string) error {
					if stage == "slot" {
						deadline, _ := ctx.Deadline()
						left = time.Until(deadline)
						r.mu.Lock()
						fails = r.state[7].fails
						r.mu.Unlock()
						for _, j := range srv.jobs.Snapshot() {
							if j.Name == "SigninRenew" {
								jobErr = j.Err
							}
						}
					}
					return nil
				})
				for range 2 { // the second begins the attempt after a missed one
					r.pass(context.Background())
					r.wg.Wait()
				}
				if left != c.want {
					t.Errorf("the attempt has %v, want %v", left, c.want)
				}
				wantFails, wantLines := 2, 0
				if c.missed {
					wantFails, wantLines = 3, 1
				}
				if fails != wantFails || (jobErr != "") != c.missed {
					t.Errorf("%d failures and job error %q when the attempt started, want %d and missed %v", fails, jobErr, wantFails, c.missed)
				}
				if n := strings.Count(logs.String(), "console: sign-in list renewal for bah failed: "); n != wantLines {
					t.Errorf("%d failure lines, want %d:\n%s", n, wantLines, logs)
				}
				if n := strings.Count(logs.String(), "console: sign-in list for bah not renewed 3 times in a row"); n != wantLines {
					t.Errorf("%d third-failure lines, want %d", n, wantLines)
				}
				if len(w.store.lists("bah")) != 1 {
					t.Error("the attempt that started did not publish")
				}
			})
		})
	}
}

// TestSigninRenewalNotOwedIsNoFailure: time when no renewal was owed counts
// no failure, however old the account's last publish: the console was down
// and starts up, it was in another record-lifecycle mode, or the account
// had no protected gate. Each is followed by a renewal within a poll.
func TestSigninRenewalNotOwedIsNoFailure(t *testing.T) {
	for _, why := range []string{"starting up", "wrong mode", "no gate"} {
		t.Run(why, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logs := &signinLogBuf{}
				restore := captureLogTo(logs)
				defer restore()
				w := newSigninRenewWorld(t, map[int64]string{7: "bah"})
				srv, stop := w.console(t)
				signinBubbleWait(time.Second)
				setMode := func(m cutoverState) {
					srv.cutover.mu.Lock()
					srv.cutover.state = m
					srv.cutover.mu.Unlock()
				}
				setGate := func(state string) {
					// Finished: the gate has no record here, so a renewal
					// has put done_gen behind (signinReopenDropped).
					if _, err := w.st.db.Exec(`UPDATE signin_gates SET state = ?, done_gen = gen`, state); err != nil {
						t.Fatal(err)
					}
				}
				away := func() { stop() }
				back := func() { _, _ = w.console(t) }
				switch why {
				case "wrong mode":
					away, back = func() { setMode(cutoverBefore) }, func() { setMode(cutoverDraining) }
				case "no gate":
					away, back = func() { setGate("off") }, func() { setGate("on") }
				}
				away()
				signinBubbleWait(10 * time.Minute)
				before := len(w.store.lists("bah"))
				back()
				signinBubbleWait(signinRenewPoll + time.Second)
				if n := len(w.store.lists("bah")); before != 1 || n != 2 {
					t.Errorf("%d lists before and %d after, want 1 and 2", before, n)
				}
				if strings.Contains(logs.String(), "renewal for bah failed") {
					t.Errorf("a failure was logged for time no renewal was owed:\n%s", logs)
				}
			})
		})
	}
}

// TestSigninBumpPanicReleasesLeadership (C): the bump three callers share
// panics. Its leader's panic goes on to its job runner; the two waiting get
// an error at once; and the next bump works.
func TestSigninBumpPanicReleasesLeadership(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newSigninRenewWorld(t, nil)
		w.store.bumpRead = time.Second
		w.store.panicAt = 2
		srv, err := NewServer(Config{Releases: w.store, Key: w.priv, ReleasePub: w.pub}, w.st)
		if err != nil {
			t.Fatal(err)
		}
		bump := func() error { return runRecovered(context.Background(), "SigninDrain", srv.signinBump) }
		first := make(chan error, 1)
		go func() { first <- bump() }()
		synctest.Wait()
		// These three join the next bump, which one of them leads.
		start := time.Now()
		shared := make(chan error, 3)
		for range 3 {
			go func() { shared <- bump() }()
		}
		if err := <-first; err != nil {
			t.Fatalf("the first bump: %v", err)
		}
		panics := 0
		for range 3 {
			err := <-shared
			switch {
			case err == nil:
				t.Error("a caller of the panicked bump was told it succeeded")
			case strings.HasPrefix(err.Error(), "panic: "):
				panics++
			}
		}
		if took := time.Since(start); panics != 1 || took != 2*time.Second {
			t.Errorf("%d panics reached a job runner after %v, want 1 after 2s: nobody waits out a deadline", panics, took)
		}
		if err := bump(); err != nil {
			t.Errorf("the bump after the panic: %v", err)
		}
	})
}
