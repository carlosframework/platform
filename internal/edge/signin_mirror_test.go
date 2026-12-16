package edge

// The edge's revocation-list mirror and its refresh worker (#852, plan Task
// 7; spec docs/superpowers/specs/2026-12-07-signin-gate-design.md §6.3).
// Timing tests run in a synctest bubble, so the 2 s, 4 s and 30 s figures
// are fake time and every GET's latency is a timer, not a wait.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"
)

// mirrorStore is an in-memory release.Store for the mirror. A GET captures
// the object as it is when the GET starts (S3 reads after a write see it),
// then takes delay to complete; hold, when set, blocks list GETs until it
// is closed. It counts list and serial GETs.
type mirrorStore struct {
	mu         sync.Mutex
	objs       map[string][]byte
	delay      time.Duration
	hold       chan struct{}
	failSerial bool
	listGets   int
	serialGets int
	served     int64 // bytes handed out, by Get or read from an Open
}

func newMirrorStore() *mirrorStore { return &mirrorStore{objs: map[string][]byte{}} }

func (s *mirrorStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.get(ctx, key)
	s.mu.Lock()
	s.served += int64(len(body))
	s.mu.Unlock()
	return body, etag, err
}

// Open is Get as a stream, counting only the bytes read from it.
func (s *mirrorStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	body, etag, err := s.get(ctx, key)
	if err != nil {
		return nil, "", err
	}
	return io.NopCloser(&servedReader{r: bytes.NewReader(body), s: s}), etag, nil
}

// servedReader counts what is read through it into s.served.
type servedReader struct {
	r io.Reader
	s *mirrorStore
}

func (c *servedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.s.mu.Lock()
	c.s.served += int64(n)
	c.s.mu.Unlock()
	return n, err
}

func (s *mirrorStore) get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	body, ok := s.objs[key]
	hold, delay := s.hold, s.delay
	isSerial := key == release.SerialKey
	if isSerial {
		s.serialGets++
	} else {
		s.listGets++
	}
	fail := isSerial && s.failSerial
	s.mu.Unlock()
	if !isSerial && hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	if fail {
		return nil, "", errors.New("store down")
	}
	if !ok {
		return nil, "", os.ErrNotExist
	}
	return body, "etag", nil
}

func (s *mirrorStore) Put(_ context.Context, key string, body []byte, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objs[key] = append([]byte(nil), body...)
	return "etag", nil
}

func (s *mirrorStore) List(context.Context, string) ([]string, error)     { return nil, nil }
func (s *mirrorStore) ListDirs(context.Context, string) ([]string, error) { return nil, nil }
func (s *mirrorStore) Delete(_ context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.objs, key)
	return nil
}

func (s *mirrorStore) counts() (lists, serials int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listGets, s.serialGets
}

func (s *mirrorStore) setSerial(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objs[release.SerialKey] = []byte(fmt.Sprintf(`{"serial":%d}`, n))
}

// putList signs and stores sqid's list at revision rev, signed at signed.
func putList(t *testing.T, s release.Store, root ed25519.PrivateKey, sqid string, rev uint64, signed time.Time, entries ...signin.Entry) {
	t.Helper()
	wire := signList(t, root, sqid, rev, signed, entries...)
	if _, err := s.Put(context.Background(), signin.ListKey(sqid), wire, ""); err != nil {
		t.Fatal(err)
	}
}

func signList(t *testing.T, root ed25519.PrivateKey, sqid string, rev uint64, signed time.Time, entries ...signin.Entry) []byte {
	t.Helper()
	wire, err := signin.SignList(root, signin.List{V: 1, Account: sqid, Revision: rev, Entries: entries,
		SignedAt: signed.Unix(), ValidUntil: signed.Add(signin.ListLifetime).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// mirrorAccounts is n valid account sqids.
func mirrorAccounts(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("acct%c%c", 'a'+i/26, 'a'+i%26)
	}
	return out
}

// mirrorClock is a settable clock.
type mirrorClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *mirrorClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *mirrorClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// mirrorRound runs one round on m now, as the worker would.
func mirrorRound(m *SigninMirror) { m.round(context.Background()) }

func TestSigninMirrorAdmitsNobodyWithoutCurrentList(t *testing.T) {
	pub, root, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	t0 := time.Unix(1_800_000_000, 0)
	clock := &mirrorClock{now: t0}
	st := newMirrorStore()
	m := NewSigninMirror(st, pub, clock.Now, func() []string { return []string{sgAcct} })
	iat := t0.Add(-time.Minute)
	logs := captureLog(t)

	// Never read by this process: nobody, even with a good list in the
	// bucket.
	putList(t, st, root, sgAcct, 1, t0)
	if m.Admits(sgAcct, sgSub, iat) {
		t.Fatal("admitted before the first read")
	}
	mirrorRound(m)
	if !m.Admits(sgAcct, sgSub, iat) {
		t.Fatal("a current list did not admit")
	}
	if m.Admits("zzzzzz", sgSub, iat) {
		t.Fatal("an account with no list admitted")
	}
	var nilMirror *SigninMirror
	if nilMirror.Admits(sgAcct, sgSub, iat) {
		t.Fatal("a nil mirror admitted")
	}

	cases := map[string]func(){
		"absent": func() { _ = st.Delete(context.Background(), signin.ListKey(sgAcct)) },
		"garbage": func() {
			_, _ = st.Put(context.Background(), signin.ListKey(sgAcct), []byte(`{"payload":"x","sig":"y"}`), "")
		},
		"another key": func() { putList(t, st, other, sgAcct, 9, t0) },
		"another account": func() {
			_, _ = st.Put(context.Background(), signin.ListKey(sgAcct), signList(t, root, "zzzzzz", 9, t0), "")
		},
		"expired": func() { clock.set(t0.Add(signin.ListLifetime)) },
	}
	for name, breakIt := range cases {
		clock.set(t0)
		putList(t, st, root, sgAcct, 1, t0)
		mirrorRound(m)
		if !m.Admits(sgAcct, sgSub, iat) {
			t.Fatalf("%s: precondition: the good list did not admit", name)
		}
		breakIt()
		mirrorRound(m)
		if m.Admits(sgAcct, sgSub, iat) {
			t.Errorf("%s: admitted", name)
		}
	}
	if !strings.Contains(logs.String(), "edge: sign-in apps of "+sgAcct+" closed: no current member list") {
		t.Errorf("no closure line logged:\n%s", logs)
	}
	clock.set(t0)
	putList(t, st, root, sgAcct, 1, t0)
	mirrorRound(m)
	if !strings.Contains(logs.String(), "edge: sign-in apps of "+sgAcct+" open again") {
		t.Errorf("no reopen line logged:\n%s", logs)
	}

	// A store error keeps the list held (it lapses on its own valid_until);
	// the list's own entries void a pass issued at or before them.
	putList(t, st, root, sgAcct, 2, t0, signin.Entry{Sub: sgSub, At: iat.Unix()}, signin.Entry{Sub: strings.Repeat("b", 64), At: iat.Unix() - 1})
	mirrorRound(m)
	if m.Admits(sgAcct, sgSub, iat) || m.Admits(sgAcct, sgSub, iat.Add(-time.Second)) {
		t.Error("a removed subject was admitted")
	}
	if !m.Admits(sgAcct, sgSub, iat.Add(time.Second)) || !m.Admits(sgAcct, strings.Repeat("b", 64), iat) {
		t.Error("a pass issued after its removal was refused")
	}
	putList(t, st, root, sgAcct, 3, t0, signin.Entry{All: true, At: iat.Unix()})
	mirrorRound(m)
	if m.Admits(sgAcct, strings.Repeat("c", 64), iat) || !m.Admits(sgAcct, sgSub, iat.Add(time.Second)) {
		t.Error("the account-wide cutoff was not applied")
	}
}

// TestSigninMirrorSkew pins §6.3's window on the edge's clock: admit only
// while now + 5 min < valid_until and signed_at < now + 5 min.
func TestSigninMirrorSkew(t *testing.T) {
	pub, root, _ := ed25519.GenerateKey(nil)
	s := time.Unix(1_800_000_000, 0)
	clock := &mirrorClock{now: s}
	st := newMirrorStore()
	m := NewSigninMirror(st, pub, clock.Now, func() []string { return []string{sgAcct} })
	putList(t, st, root, sgAcct, 1, s)
	mirrorRound(m)
	iat := s.Add(-time.Hour)
	for _, c := range []struct {
		at   time.Duration
		want bool
	}{
		{-5*time.Minute + time.Second, true}, // a console 5 min ahead, less a second
		{-5 * time.Minute, false},            // signed_at = now + 5 min
		{0, true},
		{5*time.Minute - time.Second, true},
		{5 * time.Minute, false}, // now + 5 min = valid_until
		{9 * time.Minute, false},
	} {
		clock.set(s.Add(c.at))
		if got := m.Admits(sgAcct, sgSub, iat); got != c.want {
			t.Errorf("at signed_at%+v: admits %v, want %v", c.at, got, c.want)
		}
	}

	// A fresh list already outside the window on this clock is a clock
	// failure, and logged.
	logs := captureLog(t)
	clock.set(s.Add(6 * time.Minute))
	putList(t, st, root, sgAcct, 2, s)
	mirrorRound(m)
	if !strings.Contains(logs.String(), "edge: the sign-in list for "+sgAcct+" is outside its time window. check this box's clock") {
		t.Errorf("no window line:\n%s", logs)
	}
}

// TestSigninMirrorRevisionOrder: a revision below the highest seen is
// ignored and the newer kept; an equal one refreshes.
func TestSigninMirrorRevisionOrder(t *testing.T) {
	pub, root, _ := ed25519.GenerateKey(nil)
	s := time.Unix(1_800_000_000, 0)
	clock := &mirrorClock{now: s}
	st := newMirrorStore()
	m := NewSigninMirror(st, pub, clock.Now, func() []string { return []string{sgAcct} })
	iat := s.Add(-time.Hour)
	removed := signin.Entry{Sub: sgSub, At: iat.Unix()}

	putList(t, st, root, sgAcct, 5, s, removed)
	mirrorRound(m)
	// An older revision, without the removal: ignored.
	putList(t, st, root, sgAcct, 4, s.Add(time.Minute))
	mirrorRound(m)
	if m.Admits(sgAcct, sgSub, iat) {
		t.Fatal("an older revision replaced the newer one")
	}
	// The newer one is still held until its own limit.
	clock.set(s.Add(5*time.Minute - time.Second))
	if m.Admits(sgAcct, sgSub, iat) || !m.Admits(sgAcct, strings.Repeat("b", 64), iat) {
		t.Fatal("the newer list was not kept")
	}
	// The same revision, re-signed later: refreshes the window.
	putList(t, st, root, sgAcct, 5, s.Add(3*time.Minute), removed)
	mirrorRound(m)
	clock.set(s.Add(7 * time.Minute))
	if !m.Admits(sgAcct, strings.Repeat("b", 64), iat) {
		t.Fatal("an equal revision did not refresh")
	}
	// A higher revision replaces it.
	putList(t, st, root, sgAcct, 6, s.Add(3*time.Minute))
	mirrorRound(m)
	if !m.Admits(sgAcct, sgSub, iat) {
		t.Fatal("a higher revision was not taken")
	}
	// A revision far below, after the object was lost and recreated:
	// ignored.
	putList(t, st, root, sgAcct, 1, s.Add(4*time.Minute), removed)
	mirrorRound(m)
	if !m.Admits(sgAcct, sgSub, iat) {
		t.Fatal("revision went backwards")
	}
}

// runMirror starts m's worker in the bubble; the returned func stops it
// and waits for it.
func runMirror(m *SigninMirror) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

// TestSigninMirrorFirstGetBound is §6.1's edge half: with N = 32 accounts,
// every GET taking g = 1 s and no serial trigger (a renewal bumps none),
// the edge's first GET of a list PUT at E completes by E + 30 s + 8 s,
// whatever E's phase against the backstop and the rounds.
func TestSigninMirrorFirstGetBound(t *testing.T) {
	pub, root, _ := ed25519.GenerateKey(nil)
	accts := mirrorAccounts(32)
	for _, phase := range []time.Duration{0, 500 * time.Millisecond, 1500 * time.Millisecond, 4 * time.Second,
		7900 * time.Millisecond, 8 * time.Second, 15 * time.Second, 22 * time.Second, 29 * time.Second, 29900 * time.Millisecond} {
		for _, target := range []string{accts[0], accts[31]} {
			synctest.Test(t, func(t *testing.T) {
				st := newMirrorStore()
				st.delay = time.Second
				st.setSerial(7)
				start := time.Now()
				for _, a := range accts {
					putList(t, st, root, a, 1, start)
				}
				m := NewSigninMirror(st, pub, time.Now, func() []string { return accts })
				var mu sync.Mutex
				var first time.Time
				m.OnGet(func(g SigninGet) {
					mu.Lock()
					defer mu.Unlock()
					if g.Account == target && g.Revision == 2 && first.IsZero() {
						first = g.At
					}
				})
				stop := runMirror(m)
				defer stop()
				<-time.After(95*time.Second + phase)
				e := time.Now()
				putList(t, st, root, target, 2, e)
				<-time.After(60 * time.Second)
				mu.Lock()
				defer mu.Unlock()
				if first.IsZero() || first.Sub(e) > 38*time.Second {
					t.Errorf("phase %v, %s: first GET of the new list completed %v after its PUT, want <= 38s", phase, target, first.Sub(e))
				}
			})
		}
	}
}

// TestSigninMirrorCoalescesDuringRound: any number of serial triggers and
// the backstop during a round start exactly one more round after it.
func TestSigninMirrorCoalescesDuringRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pub, root, _ := ed25519.GenerateKey(nil)
		st := newMirrorStore()
		st.setSerial(1)
		putList(t, st, root, sgAcct, 1, time.Now())
		hold := make(chan struct{})
		st.hold = hold
		m := NewSigninMirror(st, pub, time.Now, func() []string { return []string{sgAcct} })
		m.backstop = 5 * time.Second // inside one 10 s read
		m.ObserveSerial(1)
		stop := runMirror(m)
		defer stop()
		synctest.Wait() // the cold-start round is in its GET
		if lists, _ := st.counts(); lists != 1 {
			t.Fatalf("cold start made %d list GETs, want 1", lists)
		}
		for _, n := range []int64{2, 3, 4} {
			m.ObserveSerial(n)
		}
		<-time.After(6 * time.Second) // the backstop fires too, mid-round
		st.mu.Lock()
		st.hold = nil
		st.mu.Unlock()
		close(hold)
		synctest.Wait()
		if lists, _ := st.counts(); lists != 2 {
			t.Fatalf("%d list GETs after the round, want 2 (one coalesced round)", lists)
		}
		<-time.After(3 * time.Second) // before the next backstop
		if lists, _ := st.counts(); lists != 2 {
			t.Fatalf("%d list GETs, want 2", lists)
		}
	})
}

// TestSigninMirrorOwnSerialRead: the worker reads the serial itself once 4 s
// pass with no observation, and only while the box has a sign-in target;
// observations under 4 s apart keep it from reading at all.
func TestSigninMirrorOwnSerialRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pub, root, _ := ed25519.GenerateKey(nil)
		st := newMirrorStore()
		st.setSerial(3)
		putList(t, st, root, sgAcct, 1, time.Now())
		m := NewSigninMirror(st, pub, time.Now, func() []string { return []string{sgAcct} })
		m.ObserveSerial(3)
		stop := runMirror(m)
		defer stop()
		for range 20 { // a tick every 3 s
			<-time.After(3 * time.Second)
			m.ObserveSerial(3)
		}
		synctest.Wait()
		if _, serials := st.counts(); serials != 0 {
			t.Fatalf("worker read the serial %d times while ticks observed it under 4 s apart", serials)
		}
		lists, _ := st.counts()
		// The ticks stop (a long full pass): the worker reads at +4 s and
		// every 4 s, and a move it reads starts a round.
		<-time.After(3999 * time.Millisecond)
		if _, serials := st.counts(); serials != 0 {
			t.Fatalf("read before 4 s: %d", serials)
		}
		<-time.After(2 * time.Millisecond)
		synctest.Wait()
		if _, serials := st.counts(); serials != 1 {
			t.Fatalf("worker serial reads at 4 s = %d, want 1", serials)
		}
		st.setSerial(4)
		<-time.After(4 * time.Second)
		synctest.Wait()
		if l, serials := st.counts(); serials != 2 || l != lists+1 {
			t.Fatalf("after a moved serial: %d serial reads, %d list GETs (want 2, %d)", serials, l, lists+1)
		}
		// A failed read is retried 4 s later, not at once.
		st.mu.Lock()
		st.failSerial = true
		st.mu.Unlock()
		<-time.After(4 * time.Second)
		synctest.Wait()
		<-time.After(3 * time.Second)
		synctest.Wait()
		if _, serials := st.counts(); serials != 3 {
			t.Fatalf("serial reads after a failure = %d, want 3", serials)
		}
	})

	// No sign-in target on the box: no serial read, ever.
	synctest.Test(t, func(t *testing.T) {
		pub, _, _ := ed25519.GenerateKey(nil)
		st := newMirrorStore()
		m := NewSigninMirror(st, pub, time.Now, func() []string { return nil })
		stop := runMirror(m)
		defer stop()
		<-time.After(5 * time.Minute)
		if lists, serials := st.counts(); lists != 0 || serials != 0 {
			t.Fatalf("a box with no sign-in target made %d list and %d serial GETs", lists, serials)
		}
	})
}

func TestSigninMirrorAlertsPast32Accounts(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	st := newMirrorStore()
	n := 32
	m := NewSigninMirror(st, pub, time.Now, func() []string { return mirrorAccounts(n) })
	// The page is TestSigninMirrorAccountCapAlerts'; here only the line.
	m.page = func(context.Context, string, string, string) error { return nil }
	logs := captureLog(t)
	const line = "edge: this box serves sign-in apps for %d accounts. removals reach it within seconds only up to 32"
	mirrorRound(m)
	if strings.Contains(logs.String(), "removals reach it within seconds") {
		t.Fatalf("alert at 32 accounts:\n%s", logs)
	}
	n = 33
	mirrorRound(m)
	mirrorRound(m)
	if got := strings.Count(logs.String(), fmt.Sprintf(line, 33)); got != 1 {
		t.Fatalf("alert lines for 33 accounts = %d, want 1:\n%s", got, logs)
	}
	n = 40
	mirrorRound(m)
	if !strings.Contains(logs.String(), fmt.Sprintf(line, 40)) {
		t.Fatalf("no alert for 40 accounts:\n%s", logs)
	}
	if lists, _ := st.counts(); lists != 32+33+33+40 {
		t.Fatalf("rounds read %d lists; every account is still read past the cap", lists)
	}
}

// TestSigninStandaloneEdgeHasMirror: edge.New plus EnableStatic, with no
// agent, gives a running mirror that admission reads, on the edge's clock
// seam (pre-flight F1); an edge without static serving has none.
func TestSigninStandaloneEdgeHasMirror(t *testing.T) {
	s := newSigninScene(t, meshTestStore(t), "box-1")
	pub := s.root.Public().(ed25519.PublicKey)
	if s.e.SigninMirror() != nil {
		t.Fatal("a mirror before EnableStatic")
	}
	// Ahead of the host clock: the pass, the list and the edge all on it.
	ahead := time.Now().Add(65 * time.Minute)
	s.e.SetSigninClock(func() time.Time { return time.Now().Add(65 * time.Minute) })
	putList(t, s.store, s.root, sgAcct, 1, ahead)
	s.e.EnableStatic(s.store, pub, "")
	t.Cleanup(s.e.stopSigninMirror)
	m := s.e.SigninMirror()
	if m == nil || s.e.currentSigninLists() != signinLists(m) {
		t.Fatal("EnableStatic did not build and install the mirror")
	}
	read := make(chan SigninGet, 8)
	m.OnGet(func(g SigninGet) {
		select {
		case read <- g:
		default:
		}
	})
	// Nothing is read before the edge serves (#1734).
	m.ObserveSerial(-2)
	select {
	case g := <-read:
		t.Fatalf("a read before the edge served: %+v", g)
	case <-time.After(50 * time.Millisecond):
	}
	s.e.MarkServing()
	s.e.MarkServing()   // again is nothing
	m.ObserveSerial(-1) // a trigger: one round, whatever the cold start did
	select {
	case g := <-read:
		if g.Account != sgAcct || g.Revision != 1 {
			t.Fatalf("read %+v", g)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the mirror read nothing")
	}
	pass := passCookie(mintPass(t, s.root, ahead, nil))
	if rec := signinServe(s.e, http.MethodGet, sgHost, "/", pass); rec.Code != http.StatusOK {
		t.Fatalf("a valid pass on the edge's clock = %d", rec.Code)
	}
	// On the host clock, the same pass is from the future and the list not
	// yet signed: nobody.
	s.e.SetSigninClock(nil)
	if rec := signinServe(s.e, http.MethodGet, sgHost, "/", pass); rec.Code != http.StatusUnauthorized {
		t.Fatalf("on the host clock = %d, want 401", rec.Code)
	}

	// Without EnableStatic there is no mirror, and nobody is admitted.
	e2, err := New(openReg(t), &fakeActivator{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e2.probers.Stop)
	if e2.SigninMirror() != nil || e2.currentSigninLists() != nil {
		t.Fatal("an edge without static serving has a mirror")
	}
}

// TestSigninMirrorLogsLapseBetweenReads: a list that reaches its admission
// limit between two GETs refused requests until the next one, so that GET
// logs the closure as well as the reopening.
func TestSigninMirrorLogsLapseBetweenReads(t *testing.T) {
	pub, root, _ := ed25519.GenerateKey(nil)
	start := time.Unix(1_800_000_000, 0)
	clock := &mirrorClock{now: start}
	st := newMirrorStore()
	putList(t, st, root, "bah", 1, start)
	m := NewSigninMirror(st, pub, clock.Now, func() []string { return []string{"bah"} })
	logs := captureLog(t)
	const closed, open = "edge: sign-in apps of bah closed: no current member list", "edge: sign-in apps of bah open again"
	mirrorRound(m)
	clock.set(start.Add(4 * time.Minute))
	putList(t, st, root, "bah", 2, start.Add(3*time.Minute))
	mirrorRound(m)
	if strings.Contains(logs.String(), "sign-in apps of bah") {
		t.Fatalf("a list renewed in time logged a transition:\n%s", logs)
	}
	clock.set(start.Add(9 * time.Minute)) // list 2 lapsed at +8 min
	if m.Admits("bah", strings.Repeat("ab", 32), start) {
		t.Fatal("a lapsed list admits")
	}
	putList(t, st, root, "bah", 3, start.Add(9*time.Minute))
	mirrorRound(m)
	out := logs.String()
	if strings.Count(out, closed) != 1 || strings.Count(out, open) != 1 || strings.Index(out, closed) > strings.Index(out, open) {
		t.Fatalf("want one closure, then one reopening:\n%s", out)
	}
}

// TestSigninMirrorAdmitCostFlat: a remaining member's request costs the same
// after thousands of removals as after one (spec §3.7, map lookups). The
// fastest of many batches is compared, so a busy machine slows both sides;
// a walk over the list is hundreds of times past the bound.
func TestSigninMirrorAdmitCostFlat(t *testing.T) {
	pub, root, _ := ed25519.GenerateKey(nil)
	s := time.Unix(1_800_000_000, 0)
	clock := &mirrorClock{now: s}
	fastest := func(removed int) time.Duration {
		st := newMirrorStore()
		m := NewSigninMirror(st, pub, clock.Now, func() []string { return []string{sgAcct} })
		entries := make([]signin.Entry, removed)
		for i := range entries {
			entries[i] = signin.Entry{Sub: fmt.Sprintf("%064x", i), At: s.Unix()}
		}
		putList(t, st, root, sgAcct, 1, s, entries...)
		mirrorRound(m)
		iat := s.Add(-time.Hour)
		if m.Admits(sgAcct, fmt.Sprintf("%064x", removed-1), iat) {
			t.Fatalf("%d removals: a removed member is admitted", removed)
		}
		best := time.Hour
		for range 50 {
			start := time.Now()
			for range 200 {
				if !m.Admits(sgAcct, sgSub, iat) {
					t.Fatalf("%d removals: a remaining member is refused", removed)
				}
			}
			best = min(best, time.Since(start))
		}
		return best
	}
	one, many := fastest(1), fastest(5000)
	if many > 20*one {
		t.Fatalf("200 admissions take %v with 5000 removals on the list and %v with one", many, one)
	}
}

// signinLifeEdge is an edge holding the sign-in target sgHost whose mirror
// is built over a counting store but not started: its one OnServing func is
// the mirror's start, which a test runs itself.
func signinLifeEdge(t *testing.T) (*Edge, *countingStore, func()) {
	t.Helper()
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: sgHost, Kind: "instance", Addr: "127.0.0.1:1", Status: "ready", Account: sgAcct, App: sgApp}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetGate(sgHost, "$2a$10$abcdefghijklmnopqrstuuabcdefghijklmnopqrstuvwxyzabcde", sgCol); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, &fakeActivator{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	cs := newCountingStore(meshTestStore(t))
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	e.servingMu.Lock()
	before := len(e.onServing)
	e.servingMu.Unlock()
	e.startSigninMirror(cs, pub)
	e.servingMu.Lock()
	fns := append([]func(){}, e.onServing[before:]...)
	e.servingMu.Unlock()
	if len(fns) != 1 {
		t.Fatalf("the mirror registered %d start funcs, want 1", len(fns))
	}
	return e, cs, fns[0]
}

func (c *countingStore) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.gets {
		n += v
	}
	return n
}

// TestSigninMirrorStopBeforeStart (Task 14 review round 2, finding B): a
// mirror stopped before the edge's serving callback starts it never begins
// work: the start returns at once, with no store read; a second stop is
// harmless.
func TestSigninMirrorStopBeforeStart(t *testing.T) {
	e, cs, start := signinLifeEdge(t)
	e.StopSigninMirror()
	start()
	if n := cs.total(); n != 0 {
		t.Fatalf("a stopped mirror read the store %d times", n)
	}
	e.StopSigninMirror()
}

// TestSigninMirrorStopDuringStart: stop racing the start never returns while
// the worker can still begin, or is still running: no store read happens
// after StopSigninMirror returns. Run it under -race.
func TestSigninMirrorStopDuringStart(t *testing.T) {
	for i := range 50 {
		e, cs, start := signinLifeEdge(t)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); start() }()
		e.StopSigninMirror()
		after := cs.total()
		wg.Wait()
		if n := cs.total(); n != after {
			t.Fatalf("round %d: %d store reads after the stop returned", i, n-after)
		}
		e.StopSigninMirror()
	}
}

// TestSigninMirrorRefusesOversizedListUnbuffered: a list object over
// signin.MaxListBytes is refused having read at most MaxListBytes+1 bytes of
// it (never buffered whole first), and drops the list held before, so the
// account's sign-in apps admit nobody.
func TestSigninMirrorRefusesOversizedListUnbuffered(t *testing.T) {
	pub, root, _ := ed25519.GenerateKey(nil)
	now := time.Now()
	st := newMirrorStore()
	m := NewSigninMirror(st, pub, time.Now, func() []string { return []string{sgAcct} })
	putList(t, st, root, sgAcct, 1, now)
	mirrorRound(m)
	if !m.Admits(sgAcct, sgSub, now.Add(-time.Minute)) {
		t.Fatal("precondition: the signed list admits")
	}
	big := append(signList(t, root, sgAcct, 2, now), bytes.Repeat([]byte(" "), 3*signin.MaxListBytes)...)
	if _, err := st.Put(context.Background(), signin.ListKey(sgAcct), big, ""); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	st.served = 0
	st.mu.Unlock()
	mirrorRound(m)
	st.mu.Lock()
	served := st.served
	st.mu.Unlock()
	if served > signin.MaxListBytes+1 {
		t.Errorf("the mirror took %d bytes of a %d-byte object; at most %d", served, len(big), signin.MaxListBytes+1)
	}
	if m.Admits(sgAcct, sgSub, now.Add(-time.Minute)) {
		t.Error("an oversized list left the account's apps open")
	}
}

// TestSigninMirrorAccountCapAlerts: past 32 accounts the box logs and
// raises an alert (spec §6.3) on the operator paging path (alerting.Page,
// warning, the approved line as subject and body), once per new count.
func TestSigninMirrorAccountCapAlerts(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	var n atomic.Int64
	m := NewSigninMirror(newMirrorStore(), pub, time.Now, func() []string { return mirrorAccounts(int(n.Load())) })
	type page struct{ level, subject, body string }
	pages := make(chan page, 8)
	m.page = func(_ context.Context, level, subject, body string) error {
		pages <- page{level, subject, body}
		return nil
	}
	next := func(want string) {
		t.Helper()
		mirrorRound(m)
		select {
		case p := <-pages:
			if want == "" {
				t.Fatalf("an unexpected page: %+v", p)
			}
			if p.level != alerting.LevelWarning || p.subject != want || p.body != want {
				t.Fatalf("page %+v, want warning %q", p, want)
			}
		case <-time.After(2 * time.Second):
			if want != "" {
				t.Fatalf("no page for %q", want)
			}
		}
	}
	line := func(k int) string {
		return fmt.Sprintf("edge: this box serves sign-in apps for %d accounts. removals reach it within seconds only up to 32", k)
	}
	n.Store(32)
	next("")
	n.Store(33)
	next(line(33))
	next("") // the same count again: no second page
	n.Store(34)
	next(line(34))
}
