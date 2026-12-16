package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// What a sign-in gate must survive besides its own doors (#852, Task 13's
// review): lost keys on a trashed app, a removed member's request, another
// apps domain, records nobody vouches for, slow reads and panics.

// ---- lost keys, and trash markers ------------------------------------------------

// TestSigninKeyLossLeavesATrashedAppInTheTrash: a gate turned off and
// finished, the app then trashed at its door, the keys lost and the console
// restarted. The start-up reset, the finisher and the sweeps leave the row,
// the marker and the trashed app as they are.
func TestSigninKeyLossLeavesATrashedAppInTheTrash(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	fx.on(t)
	fx.clear(t)
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	if code, _, body := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/delete", fx.ownerTok, `{}`); code != 200 {
		t.Fatalf("trash = %d %s", code, body)
	}
	marker, _, err := fx.rel.Get(ctx, release.AppTombstoneKey(fx.acct, fx.app))
	if err != nil {
		t.Fatal(err)
	}
	row := fx.gateRow(t, fx.app)

	fx.sql(t, `DELETE FROM signin_secret`)
	b := fx.second(t, fx.srv.cfg.Releases)
	if err := b.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := signinKeys(t, b.st); len(s) != 32 {
		t.Fatal("the start made no new keys")
	}
	turnLifetimesOn(t, b.srv, fx.clock)
	passes := useSigninPasses(t, "SigninFinish")
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); b.srv.RunClaimWorker(wctx, "SigninFinish") }()
	signinAwait(t, passes, "the start-up sweep")
	cancel()
	<-done
	if err := fx.finishOn(b.srv); err != nil {
		t.Fatalf("a run of the finished row = %v", err)
	}
	jctx, now := onCtx(t, b.srv), time.Now()
	b.srv.settleSweep(jctx, []AppRow{{AccountID: fx.acctID, Sqid: fx.acct, App: fx.app, Deleted: true}}, now, always(true))
	b.srv.trashSweep(jctx, now)

	if got := fx.gateRow(t, fx.app); !sameRow(got, row) {
		t.Errorf("the finished off row moved: %v, was %v", got, row)
	}
	if got, _, err := fx.rel.Get(ctx, release.AppTombstoneKey(fx.acct, fx.app)); err != nil || !bytes.Equal(got, marker) {
		t.Fatalf("the owner's trash marker is %s, %v; was %s", got, err, marker)
	}
	if retired, err := release.TrashRetired(ctx, fx.rel, fx.pub, fx.acct, fx.app); err != nil || !retired {
		t.Fatalf("the boxes would serve the app: retired %v, %v", retired, err)
	}
	if life, err := b.st.AppLife(fx.acctID, fx.app); err != nil || life == nil || !life.Trashed() {
		t.Fatalf("the app's row is %+v, %v, want it in the trash", life, err)
	}
}

// TestSigninMarkerWrittenWhileClearPends: a marker written straight to the
// bucket after the clear, before its finisher came to the markers, goes like
// an older one, and is logged. One written after that step stays: the app
// goes to the Trash once the clear has finished, with the whole cooloff left.
func TestSigninMarkerWrittenWhileClearPends(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	marked := func() bool {
		ok, err := release.AppTombstoneExists(ctx, fx.rel, fx.acct, fx.app)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	trash := func() {
		if err := release.TrashApp(ctx, fx.rel, fx.acct, fx.app, "headless", time.Now()); err != nil {
			t.Error(err)
		}
	}
	fx.on(t)
	fx.clear(t)
	trash()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	useFinishStage(t, func(_, stage string) error {
		if stage == "finish" {
			if marked() {
				t.Error("the marker written before its step is still there")
			}
			trash()
		}
		return nil
	})
	if err := fx.finish(); err != nil || fx.protected(t) {
		t.Fatalf("finish = %v, protected %v", err, fx.protected(t))
	}
	if !strings.Contains(logs.String(), `by "headless" while the gate was on`) {
		t.Errorf("the removal was not logged: %s", logs.String())
	}
	if !marked() {
		t.Fatal("a marker written after its step was removed")
	}
	// A later run of the finished row leaves it too, whatever made it run.
	useFinishStage(t, nil)
	fx.sql(t, `UPDATE signin_gates SET announce_pending = 1`)
	if err := fx.finish(); err != nil || !marked() {
		t.Fatalf("a later run = %v, marker there %v", err, marked())
	}
	jctx, now := onCtx(t, fx.srv), time.Now()
	fx.srv.settleSweep(jctx, []AppRow{{AccountID: fx.acctID, Sqid: fx.acct, App: fx.app}}, now, always(true))
	fx.srv.trashSweep(jctx, now)
	life, err := fx.st.AppLife(fx.acctID, fx.app)
	if err != nil || life == nil || !life.Trashed() {
		t.Fatalf("after the sweeps the app is %+v, %v, want it in the trash and not purged", life, err)
	}
}

// ---- a removed member's request ----------------------------------------------------

// TestSigninSetNeedsAMemberAtCommit: a member removed while their set reads
// the floor commits nothing, and is answered as someone who never was one.
func TestSigninSetNeedsAMemberAtCommit(t *testing.T) {
	fx := newSigninSetFx(t)
	c, csrf := fx.browser(t, fx.member)
	stranger := cliToken(t, fx.consoleFixture, "eve@keymail.dev", "code-signin-eve")
	wantCode, _, want := rawReq(t, http.MethodPut, fx.gateURL(fx.app), stranger, "")
	evesBrowser, evesCSRF := fx.browser(t, "eve@keymail.dev")
	formCode, _, formWant := fx.form(t, evesBrowser, "on", evesCSRF)
	useSetStage(t, func(stage string) {
		if stage == "judged" {
			if err := fx.st.RemoveMember(fx.acctID, fx.member); err != nil {
				t.Error(err)
			}
		}
	})
	code, _, body := rawReq(t, http.MethodPut, fx.gateURL(fx.app), fx.memberTok, "")
	if code != 404 || code != wantCode || body != want {
		t.Errorf("the removed member's set = %d %q, a stranger's %d %q", code, body, wantCode, want)
	}
	fx.wantState(t, "the removed member's set", "none")

	if err := fx.st.AddMember(fx.acctID, fx.member, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	code, _, body = fx.form(t, c, "on", csrf)
	if code != 404 || code != formCode || body != formWant {
		t.Errorf("the removed member's form = %d %q, a stranger's %d %q", code, body, formCode, formWant)
	}
	fx.wantState(t, "the removed member's form", "none")

	// Clear: no member gets the 404, as at its door.
	setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 1, 1)
	if _, ref := fx.srv.signinClear(context.Background(), &Account{ID: fx.acctID, Sqid: fx.acct}, fx.app, "eve@keymail.dev"); ref == nil || ref.Status != 404 {
		t.Errorf("a stranger's clear past the door = %+v", ref)
	}
	fx.wantState(t, "a stranger's clear", "on")
}

// ---- the stored host -----------------------------------------------------------------

// TestSigninGateKeepsItsHost: the console restarts under another apps domain
// with a gate on. Renewal, the doors' refusals and the cap still see the
// record the gate was set on; a clear takes the gate off that record and only
// then counts as finished; and a record gone from that host counts as cleared.
func TestSigninGateKeepsItsHost(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	fx.on(t)
	b := reopenSigninConsole(t, fx.signinFx, fx.srv.cfg.Releases, false, func(c *Config) {
		c.Origin, c.AppsDomain = signinConsoleOrigin, "elsewhere.example"
	})
	turnLifetimesOn(t, b.srv, fx.clock)

	if err := b.srv.signinReopenDropped(ctx, fx.acctID); err != nil || !fx.issuable(t) {
		t.Fatalf("the renewal's check under the new domain = %v, issuable %v", err, fx.issuable(t))
	}
	h, unhold := b.srv.holdSigninShape()
	for _, host := range []string{fx.host, strings.ToUpper(fx.host) + "."} {
		if ref := b.srv.refuseIfSigninTargetsProtected(ctx, h, []string{host}); ref == nil || ref.Status != 409 {
			t.Errorf("a path map to %s = %+v, want refused", host, ref)
		}
	}
	if ref := b.srv.refuseIfSigninTargetsProtected(ctx, h, []string{"other." + fx.acct + "." + fx.appsDomain}); ref != nil {
		t.Errorf("a path map to another app = %+v", ref)
	}
	unhold()
	rows, err := b.st.signinGates(ctx, signinProtectedSQL)
	if err != nil {
		t.Fatal(err)
	}
	if recs, err := b.srv.signinCapRecords(onCtx(t, b.srv), rows); err != nil || len(recs) != 1 || recs[0].Host != fx.host {
		t.Errorf("the cap's records under the new domain = %+v, %v", recs, err)
	}

	fx.clear(t)
	// The read-back looks at that record too: one that carries the gate
	// again by then is no finished clear.
	var signed map[string]any
	useFinishStage(t, func(_, stage string) error {
		if stage == "readback" {
			fx.rawRecord(t, func(m map[string]any) { m["signin"] = signed })
		}
		return nil
	})
	raw, _, err := fx.rel.Get(ctx, provision.RecordKey(fx.acct, fx.app, fx.host))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	signed = m["signin"].(map[string]any)
	if err := fx.finishOn(b.srv); err == nil || !fx.protected(t) {
		t.Fatalf("a clear whose record carries the gate again = %v, protected %v", err, fx.protected(t))
	}
	useFinishStage(t, nil)
	if err := fx.finishOn(b.srv); err != nil {
		t.Fatal(err)
	}
	if rec := fx.stored(t); rec.SignIn != nil || rec.Gate != "" {
		t.Fatalf("the clear finished with the record still carrying %+v", rec.SignIn)
	}
	if fx.protected(t) {
		t.Fatal("the clear did not finish")
	}

	// The record gone from its own host is as clear as it gets; one that
	// cannot be read there is not.
	setSigninGate(t, fx.st, fx.acctID, fx.app, "off", 5, 4)
	store := &signinFaultStore{Store: fx.srv.cfg.Releases}
	b.srv.cfg.Releases = store
	key := provision.RecordKey(fx.acct, fx.app, fx.host)
	store.get(func(k string) error {
		if k == key {
			return errors.New("store down")
		}
		return nil
	})
	if err := fx.finishOn(b.srv); err == nil || !fx.protected(t) {
		t.Fatalf("a clear whose record could not be read = %v, protected %v", err, fx.protected(t))
	}
	store.get(nil)
	if err := fx.rel.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := fx.finishOn(b.srv); err != nil || fx.protected(t) {
		t.Fatalf("a clear whose record is gone = %v, protected %v", err, fx.protected(t))
	}
}

// TestSigninSetStoresTheHost: set writes the host it judged, on a new row and
// over an old one's.
func TestSigninSetStoresTheHost(t *testing.T) {
	fx := newSigninSetFx(t)
	host := func() (h string) {
		if err := fx.st.db.QueryRow(`SELECT host FROM signin_gates`).Scan(&h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	fx.set(t)
	if h := host(); h != fx.host {
		t.Fatalf("a new gate's host is %q, want %q", h, fx.host)
	}
	fx.sql(t, `UPDATE signin_gates SET state = 'off', done_gen = gen, host = 'shop.bah.before.example'`)
	fx.set(t)
	if h := host(); h != fx.host {
		t.Fatalf("a gate set again keeps host %q, want %q", h, fx.host)
	}
}

// signinFaultStore is an atomic store whose Gets fail, or panic, as f says.
type signinFaultStore struct {
	release.Store
	f atomic.Pointer[func(key string) error]
}

func (*signinFaultStore) AtomicConditionalPut() {}

func (s *signinFaultStore) get(f func(key string) error) {
	if f == nil {
		s.f.Store(nil)
		return
	}
	s.f.Store(&f)
}

func (s *signinFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if f := s.f.Load(); f != nil {
		if err := (*f)(key); err != nil {
			return nil, "", err
		}
	}
	return s.Store.Get(ctx, key)
}

// ---- the renewal's record check ---------------------------------------------------------

// TestSigninRenewalChecksAreJudged: the record's bytes still carry the gate,
// but its host's slot has moved on and vouches for them no more. The
// renewal's check, on the worker's own context, sees what the finisher sees.
func TestSigninRenewalChecksAreJudged(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	fx.on(t)
	slot, etag := slotOf(t, fx.rel, fx.host)
	if slot == nil {
		t.Fatal("fixture: the host has no slot")
	}
	slot.Incarnation++
	raw, err := json.Marshal(slot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, provision.HostIncarnationKey(fx.host), raw, etag); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.signinReopenDropped(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	if fx.issuable(t) {
		t.Fatal("a gate whose record its slot does not vouch for is still issuable")
	}
}

// TestSigninRenewalCheckIsFair: six gated apps, the first three of whose
// records time out on every read. The last one lost its signin; it has its
// turn within as many passes as there are apps, each pass within its bound.
func TestSigninRenewalCheckIsFair(t *testing.T) {
	fx := newSigninSetFx(t)
	slow := map[string]bool{}
	for _, app := range []string{"aa", "ab", "ac", "za", "zb"} {
		sfOtherAppNamed(t, fx.signinFx, fx.acctID, app, "", true)
		slow[provision.RecordKey(fx.acct, app, signinTestHost(fx.acctID, app))] = app[0] == 'a'
	}
	// za, zb and shop have no signin in their records either; only shop is
	// a real gate, so the others' rows are taken out of the question.
	fx.sql(t, `DELETE FROM signin_gates WHERE app IN ('za', 'zb')`)
	fx.on(t)
	fx.rawRecord(t, func(m map[string]any) { delete(m, "signin") })
	st := fx.slowStore()
	hang := func(ctx context.Context, key string) error {
		if slow[key] {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	st.slow.Store(&hang)
	shorten(t, &signinTouchReadWithin, 100*time.Millisecond)
	shorten(t, &signinCheckWithin, 150*time.Millisecond)
	passes := 0
	for fx.issuable(t) {
		if passes++; passes > 4 {
			t.Fatal("the app behind the slow ones was never checked")
		}
		start := time.Now()
		_ = fx.srv.signinReopenDropped(context.Background(), fx.acctID)
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("a pass took %v", d)
		}
	}
	if passes < 2 {
		t.Fatal("fixture: the slow apps did not use up the first pass")
	}
}

// ---- panics -----------------------------------------------------------------------------

// wantLocksFree checks every lock a sign-in change takes.
func (fx *signinSetFx) wantLocksFree(t *testing.T, after string) {
	t.Helper()
	st := fx.srv.signinShape()
	for name, mu := range map[string]interface {
		TryLock() bool
		Unlock()
	}{"shape": &st.shapeMu, "floor": &st.floorMu} {
		if !mu.TryLock() {
			t.Fatalf("after %s the %s lock is still held", after, name)
		}
		mu.Unlock()
	}
	if fx.srv.appLocks.held(fx.acct + "/" + fx.app) {
		t.Fatalf("after %s the app lock is still held", after)
	}
	select {
	case st.pubSlot(fx.acctID) <- struct{}{}:
		<-st.pubSlot(fx.acctID)
	default:
		t.Fatalf("after %s the publication mutex is still held", after)
	}
}

// panicked runs f and reports whether it panicked, as the HTTP server and the
// job runner recover one.
func panicked(f func()) (p bool) {
	defer func() { p = recover() != nil }()
	f()
	return
}

// TestSigninPanicLeavesNoLock: a store call that panics in each part of a set
// and of a run. Every lock is free afterwards, and set, clear and the
// finisher go on to work.
func TestSigninPanicLeavesNoLock(t *testing.T) {
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	fx := newSigninSetFx(t)
	ctx := context.Background()
	store := &signinFaultStore{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = store
	acct := &Account{ID: fx.acctID, Sqid: fx.acct}
	key := provision.RecordKey(fx.acct, fx.app, fx.host)
	var once *sync.Once
	arm := func(match string) {
		once = &sync.Once{}
		store.get(func(k string) error {
			if strings.HasPrefix(k, match) {
				hit := false
				once.Do(func() { hit = true })
				if hit {
					panic("store bug at " + k)
				}
			}
			return nil
		})
	}
	set := func() { fx.srv.signinSet(ctx, acct, fx.app, fx.owner) }

	// Set's step 2, and its hold.
	for _, stage := range []string{"reads", "hold"} {
		useSetStage(t, func(s string) {
			if s == stage {
				arm(key)
			}
		})
		if !panicked(set) {
			t.Fatalf("fixture: no panic at %s", stage)
		}
		fx.wantLocksFree(t, "a panic at set's "+stage)
	}
	useSetStage(t, nil)
	store.get(nil)

	// Step 1 with the wait to be started: the early floor reads, the touch.
	undo := fx.rawRecord(t, func(m map[string]any) { delete(m, "gate_since"); delete(m, "gate_index_gen") })
	arm("status/")
	if !panicked(set) {
		t.Fatal("fixture: no panic at the early floor reads")
	}
	fx.wantLocksFree(t, "a panic at the early floor reads")
	store.get(nil)
	useTouchHook(t, func(step int) {
		if step == 2 {
			panic("store bug")
		}
	})
	if !panicked(set) {
		t.Fatal("fixture: no panic at the touch")
	}
	fx.wantLocksFree(t, "a panic at the touch")
	signinTouchHook = nil
	undo()

	// The finisher, at each stage, as its job runs it.
	fx.set(t)
	for _, c := range []struct{ stage, match string }{
		{"converge", key}, {"publish", "control/signin/"}, {"index", release.ChangeIndexKey}, {"serial", release.SerialKey}, {"readback", key},
	} {
		hit := false
		useFinishStage(t, func(_, stage string) error {
			if stage == c.stage {
				hit = true
				arm(c.match)
			}
			return nil
		})
		fx.srv.signinFinishRun(ctx, signinApp{fx.acctID, fx.app})
		store.get(nil)
		if !hit || fx.issuable(t) {
			t.Fatalf("fixture: the run did not stop at %s", c.stage)
		}
		fx.wantLocksFree(t, "a panic at the finisher's "+c.stage)
	}
	useFinishStage(t, nil)
	if err := fx.finish(); err != nil || !fx.issuable(t) {
		t.Fatalf("the finisher after the panics = %v, %v", err, fx.gateRow(t, fx.app))
	}
	fx.clear(t)
	if err := fx.finish(); err != nil || fx.protected(t) {
		t.Fatalf("the clear after the panics = %v", err)
	}

	// A door's check, and one item of the recovery pass.
	s := &Server{signin: newSigninState()} // no store: the read panics
	if !panicked(func() { s.signinDoorJSON(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), acct, "x") }) {
		t.Fatal("fixture: the door did not panic")
	}
	if !s.signin.shapeMu.TryLock() {
		t.Fatal("after a panic in a door's check the shape lock is still held")
	}
	if err := fx.st.BeginRetirement(Retirement{OpID: "re", Kind: retireNormal, Account: fx.acct, App: fx.app, Host: fx.host, Incarnation: 1}); err != nil {
		t.Fatal(err)
	}
	arm(key)
	if !panicked(func() { _ = fx.srv.recoverLifetimes(onCtx(t, fx.srv)) }) {
		t.Fatal("fixture: the recovery pass did not panic")
	}
	store.get(nil)
	fx.wantLocksFree(t, "a panic in the recovery pass")
}
