package console

import (
	"context"
	"database/sql"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Set's locks, deadlines and races (#852, spec §4 "How set runs", §4.3, §8
// "Two-sided lock"; plan Task 13), through the real doors.

// useSetStage installs signinSetStage for the test.
func useSetStage(t *testing.T, f func(stage string)) {
	t.Helper()
	signinSetStage = f
	t.Cleanup(func() { signinSetStage = nil })
}

// shorten sets a bound for the test.
func shorten(t *testing.T, v *time.Duration, d time.Duration) {
	t.Helper()
	old := *v
	*v = d
	t.Cleanup(func() { *v = old })
}

type setAnswer struct {
	code int
	a    signinGateAnswerJSON
	hdr  http.Header
}

// setAsync is the owner's set in the background.
func (fx *signinSetFx) setAsync(t *testing.T) <-chan setAnswer {
	t.Helper()
	out := make(chan setAnswer, 1)
	go func() {
		code, hdr, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
		out <- setAnswer{code, a, hdr}
	}()
	return out
}

// signinAwait fails the test when ch gives nothing in time.
func signinAwait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// wantDeadline checks a set that ran out of time: 503 with the reviewed
// sentence, no row, both locks free, and a door of another account's app
// still answering.
func (fx *signinSetFx) wantDeadline(t *testing.T, got setAnswer) {
	t.Helper()
	if got.code != 503 || got.a.Error != "the console could not finish the checks in time. try again" {
		t.Errorf("set past its deadline = %d %q", got.code, got.a.Error)
	}
	if row := fx.gateRow(t, fx.app); row != nil {
		t.Errorf("a set past its deadline committed %v", row)
	}
	st := fx.srv.signinShape()
	if !st.floorMu.TryLock() {
		t.Error("the floor lock is still held")
	} else {
		st.floorMu.Unlock()
	}
	if !st.shapeMu.TryLock() {
		t.Error("the shape lock is still held")
	} else {
		st.shapeMu.Unlock()
	}
}

// slowSigninStore is the console's atomic store, waiting at gate before each
// read while armed.
type slowSigninStore struct {
	release.Store
	slow atomic.Pointer[func(ctx context.Context, key string) error]
}

func (s *slowSigninStore) AtomicConditionalPut() {}

func (s *slowSigninStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, s.Store, key, etag)
}

func (s *slowSigninStore) wait(ctx context.Context, key string) error {
	if f := s.slow.Load(); f != nil {
		return (*f)(ctx, key)
	}
	return nil
}

func (s *slowSigninStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := s.wait(ctx, key); err != nil {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}

func (s *slowSigninStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := s.wait(ctx, prefix); err != nil {
		return nil, err
	}
	return s.Store.List(ctx, prefix)
}

func (s *slowSigninStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	if err := s.wait(ctx, prefix); err != nil {
		return nil, err
	}
	return s.Store.(release.ModLister).ListMod(ctx, prefix)
}

func (fx *signinSetFx) slowStore() *slowSigninStore {
	st := &slowSigninStore{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = st
	return st
}

// hang makes every read wait for its context to end.
func (s *slowSigninStore) hang() {
	f := func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }
	s.slow.Store(&f)
}

// otherDoor calls a door of another account, which takes the shape lock
// shared, and answers once it is done.
func (fx *signinSetFx) otherDoor(t *testing.T) <-chan int {
	t.Helper()
	out := make(chan int, 1)
	go func() {
		h, unhold := fx.srv.holdSigninShape()
		ref := fx.srv.refuseIfSigninProtected(context.Background(), h, &Account{ID: 9, Sqid: domains.Sqid(9)}, "x")
		unhold()
		if ref != nil {
			out <- ref.Status
			return
		}
		out <- 200
	}()
	return out
}

// TestSigninWholeHold: store reads that hang during the hold, and during the
// floor reads, end set at each one's own deadline with nothing committed and
// both locks released; a door of another account waits no longer than the
// hold.
func TestSigninWholeHold(t *testing.T) {
	fx := newSigninSetFx(t)
	st := fx.slowStore()
	fx.put(t, domains.ClaimKey("a.example.com"), `{"schema":1,"host":"a.example.com","account":"kqm","app":"x"}`)
	shorten(t, &signinSetHoldWithin, 300*time.Millisecond)
	var door <-chan int
	var held time.Time
	useSetStage(t, func(stage string) {
		if stage == "hold" {
			st.hang()
			held = time.Now()
			door = fx.otherDoor(t)
		}
	})
	got := signinAwait(t, fx.setAsync(t), "set")
	if d := time.Since(held); d > 5*time.Second {
		t.Errorf("the hold lasted %v", d)
	}
	st.slow.Store(nil)
	if code := signinAwait(t, door, "the other account's door"); code != 200 {
		t.Errorf("the other account's door = %d", code)
	}
	fx.wantDeadline(t, got)

	// The floor reads.
	shorten(t, &signinSetWithin, 2*time.Second)
	useSetStage(t, func(stage string) {
		if stage == "reads" {
			st.hang()
		}
	})
	got = signinAwait(t, fx.setAsync(t), "set")
	st.slow.Store(nil)
	fx.wantDeadline(t, got)

	useSetStage(t, nil)
	signinSetWithin = 20 * time.Second
	signinSetHoldWithin = 8 * time.Second
	if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 {
		t.Fatalf("the retry = %d %+v", code, a)
	}
}

// TestSigninSharedClaimCacheContention: a page's claim read hanging inside
// the console's shared claim cache does not touch set, which has its own.
func TestSigninSharedClaimCacheContention(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.put(t, domains.ClaimKey("a.example.com"), `{"schema":1,"host":"a.example.com","account":"kqm","app":"x"}`)
	slow := &slowSigninStore{Store: fx.srv.cfg.Releases}
	reading, done := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	var once sync.Once
	f := func(ctx context.Context, key string) error {
		if strings.HasSuffix(key, ".json") { // the body, read with the mutex held
			once.Do(func() { close(reading) })
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	slow.slow.Store(&f)
	go func() { defer close(done); _, _ = fx.srv.claims.List(ctx, slow) }()
	defer func() { cancel(); <-done }()
	signinAwait(t, reading, "the page's claim read")
	if got := signinAwait(t, fx.setAsync(t), "set"); got.code != 200 {
		t.Fatalf("set beside a hung page = %d %+v", got.code, got.a)
	}
}

// TestSigninHoldConnectionOccupied: the console's one SQL connection is
// someone else's when the hold reaches its transaction: the hold ends at its
// deadline, and a door of another account completes once the connection is
// free.
func TestSigninHoldConnectionOccupied(t *testing.T) {
	fx := newSigninSetFx(t)
	shorten(t, &signinSetHoldWithin, 300*time.Millisecond)
	var free func()
	useSetStage(t, func(stage string) {
		if stage == "tx" {
			free = holdSigninConn(t, fx.st)
		}
	})
	got := signinAwait(t, fx.setAsync(t), "set")
	door := fx.otherDoor(t)
	free()
	if code := signinAwait(t, door, "the other account's door"); code != 200 {
		t.Errorf("the other account's door = %d", code)
	}
	fx.wantDeadline(t, got)
}

// TestSigninHoldDeadlineRollsBack: the deadline passes between the last check
// and the commit: the write is rolled back, and a retry succeeds.
func TestSigninHoldDeadlineRollsBack(t *testing.T) {
	fx := newSigninSetFx(t)
	shorten(t, &signinSetHoldWithin, 500*time.Millisecond)
	reached := false
	useSetStage(t, func(stage string) {
		if stage == "commit" {
			reached = true
			<-time.After(700 * time.Millisecond)
		}
	})
	got := signinAwait(t, fx.setAsync(t), "set")
	if !reached {
		t.Fatal("set never reached its commit")
	}
	fx.wantDeadline(t, got)
	useSetStage(t, nil)
	signinSetHoldWithin = 8 * time.Second
	if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 {
		t.Fatalf("the retry = %d %+v", code, a)
	}
}

// TestSigninHoldWriteLockFromOtherConn: another process holds SQLite's write
// lock while set's write waits for it: the hold ends within its deadline and
// SQLite's 5-second busy wait, and nothing is committed.
func TestSigninHoldWriteLockFromOtherConn(t *testing.T) {
	fx := newSigninSetFx(t)
	shorten(t, &signinSetHoldWithin, 500*time.Millisecond)
	other, err := sql.Open("sqlite", fx.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var held time.Time
	useSetStage(t, func(stage string) {
		if stage == "tx" {
			if _, err := conn.ExecContext(context.Background(), `BEGIN IMMEDIATE`); err != nil {
				t.Error(err)
			}
			held = time.Now()
		}
	})
	got := signinAwait(t, fx.setAsync(t), "set")
	if d := time.Since(held); d > signinSetHoldWithin+6*time.Second {
		t.Errorf("the hold lasted %v", d)
	}
	if _, err := conn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	fx.wantDeadline(t, got)
}

// TestSigninRecordChangesUnderSet: the record rewritten after the floor was
// judged for it. Once: set starts again and commits for the new one. Every
// time: 503, and no gate was ever committed for a record nobody judged.
func TestSigninRecordChangesUnderSet(t *testing.T) {
	fx := newSigninSetFx(t)
	n, times := 0, 2
	useSetStage(t, func(stage string) {
		if stage == "judged" && n < times {
			n++
			fx.rewrite(t, func(r *provision.Record) { r.Steering = []string{"latency", ""}[n%2] })
		}
	})
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 503 || a.Error != "the app changed while the gate was being set; try again" || n != 2 || fx.gateRow(t, fx.app) != nil {
		t.Fatalf("set with a record that keeps changing = %d %q after %d changes, row %v", code, a.Error, n, fx.gateRow(t, fx.app))
	}
	n, times = 0, 1
	if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 || n != 1 {
		t.Fatalf("set with one change = %d %+v", code, a)
	}
}

// TestSigninStepThreeItem9Fails409: the wait breaks between step 1 and the
// hold. Set answers step 1's message, writes no row and makes no touch; the
// next set touches.
func TestSigninStepThreeItem9Fails409(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(fx *signinSetFx)
		want string // prefix
	}{
		{"a removal noted", func(fx *signinSetFx) { fx.srv.noteRecordDeletion(fx.acct, fx.app, time.Now()) },
			"a record of this app was removed, or the console started, moments ago; try again in 32 seconds"},
		{"another host's retirement settled", func(fx *signinSetFx) {
			fx.sql(t, `INSERT INTO record_retirements (op_id, kind, account, app, host, incarnation, state, created_at, settled_at)
VALUES ('r', 'normal', ?, ?, 'two.oncarlos.com', 1, 'committed', 1, ?)`, fx.acct, fx.app, fx.clock.Now().Add(-time.Minute).Unix())
		}, "a record of this app was removed since the wait began, so the wait has started again. try again after "},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := newSigninSetFx(t)
			before := fx.stored(t)
			useSetStage(t, func(stage string) {
				if stage == "judged" {
					c.do(fx)
				}
			})
			touched := false
			useTouchHook(t, func(int) { touched = true })
			code, hdr, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
			if code != 409 || !strings.HasPrefix(a.Error, c.want) || fx.gateRow(t, fx.app) != nil {
				t.Fatalf("set = %d %q, row %v", code, a.Error, fx.gateRow(t, fx.app))
			}
			if strings.Contains(c.want, "32 seconds") != (hdr.Get("Retry-After") == "32") {
				t.Errorf("Retry-After %q", hdr.Get("Retry-After"))
			}
			if after := fx.stored(t); touched || after.GateSince != before.GateSince {
				t.Fatal("the hold's refusal touched the record")
			}
		})
	}
}

// TestSigninHoldRechecks: what a door of the console can no longer change
// under the hold, but could between step 1 and it: pending work, an expiry,
// an earlier change, a claim and a demo mark each refuse in the hold alone.
func TestSigninHoldRechecks(t *testing.T) {
	fx := newSigninSetFx(t)
	for _, c := range []struct {
		name, want string
		do, undo   func()
	}{
		{"pending work", signinPendingWorkMsg, func() {
			if err := fx.st.BeginAllocation(Allocation{OpID: "al", Account: fx.acct, App: fx.app, Host: "two." + fx.appsDomain, Incarnation: 1}); err != nil {
				t.Error(err)
			}
		}, func() { fx.sql(t, `DELETE FROM host_allocations WHERE op_id = 'al'`) }},
		{"an expiry", signinTemporaryMsg, func() { fx.sql(t, `UPDATE apps SET expires_at = 99999999999`) },
			func() { fx.sql(t, `UPDATE apps SET expires_at = 0`) }},
		{"an earlier change", signinFinishingMsg, func() { putSigninGate(t, fx.st, fx.acctID, fx.app, "off", 2, 1, "g") },
			func() { fx.sql(t, `DELETE FROM signin_gates`) }},
	} {
		useSetStage(t, func(stage string) {
			if stage == "judged" {
				c.do()
			}
		})
		code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
		if code != 409 || a.Error != c.want {
			t.Errorf("%s = %d %q, want 409 %q", c.name, code, a.Error, c.want)
		}
		if row := fx.gateRow(t, fx.app); row != nil && row["state"] == "on" {
			t.Errorf("%s: committed %v", c.name, row)
		}
		c.undo()
	}
	var undo func()
	useSetStage(t, func(stage string) {
		if stage == "judged" {
			undo = fx.put(t, domains.ClaimKey("late.example.com"), `{"schema":1,"host":"late.example.com","account":"`+fx.acct+`","app":"`+fx.app+`"}`)
		}
	})
	if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 409 || a.Error != signinDomainsMsg {
		t.Errorf("a late claim = %d %q", code, a.Error)
	}
	undo()
}

// TestSigninFloorLockInterleavings: a downgrade and a set at once, in both
// orders, through the production publication and the real door. Whichever
// takes the floor lock first, the other sees it: never a committed gate with
// a channel below the floor.
func TestSigninFloorLockInterleavings(t *testing.T) {
	setup := func(t *testing.T) *signinSetFx {
		fx := newSigninSetFx(t)
		fcPublish(t, fx.consoleFixture, "stable", "v0.61.1")
		fcPublish(t, fx.consoleFixture, "stable", "v0.63.0")
		return fx
	}
	pointer := func(t *testing.T, fx *signinSetFx) string {
		p, _, err := release.GetSystemPointer(t.Context(), fx.rel, fx.pub, "router", "stable")
		if err != nil {
			t.Fatal(err)
		}
		return p.Current.Version
	}
	t.Run("the downgrade is judged first", func(t *testing.T) {
		fx := setup(t)
		judged, goOn := make(chan struct{}), make(chan struct{})
		fx.srv.fleetFloorHooks.locked = func() { close(judged); <-goOn }
		moved := make(chan error, 1)
		go func() {
			_, err := fx.srv.rollbackHostUpdate(context.Background(), "router", "stable", "operator", true, true, true)
			moved <- err
		}()
		signinAwait(t, judged, "the downgrade's judgement")
		set := fx.setAsync(t)
		select { // set waits for the floor lock the publication holds
		case got := <-set:
			t.Fatalf("set finished inside the publication's hold: %+v", got)
		case <-time.After(300 * time.Millisecond):
		}
		close(goOn)
		if err := signinAwait(t, moved, "the downgrade"); err != nil {
			t.Fatalf("the downgrade = %v", err)
		}
		if got := signinAwait(t, set, "set"); got.code != 409 || got.a.Error != sfChannelMsg("stable", "v0.61.1") {
			t.Fatalf("set after it = %d %q", got.code, got.a.Error)
		}
	})
	t.Run("set reads the floor first", func(t *testing.T) {
		fx := setup(t)
		moved := make(chan error, 1)
		at := make(chan struct{})
		fx.srv.fleetFloorHooks.beforeLock = func() { close(at) }
		useSetStage(t, func(stage string) {
			if stage != "judged" {
				return
			}
			go func() {
				_, err := fx.srv.promoteHostUpdate(context.Background(), fcRelease("v0.60.0"), "router", "stable", release.SystemPromoteOptions{})
				moved <- err
			}()
			signinAwait(t, at, "the downgrade at the floor locks")
			select { // it waits for set's floor lock
			case err := <-moved:
				t.Errorf("the downgrade finished inside set's hold: %v", err)
			case <-time.After(300 * time.Millisecond):
			}
		})
		if got := signinAwait(t, fx.setAsync(t), "set"); got.code != 200 {
			t.Fatalf("set = %d %+v", got.code, got.a)
		}
		if err := signinAwait(t, moved, "the downgrade"); err == nil || !strings.Contains(err.Error(), "clear every sign-in gate first") {
			t.Fatalf("the downgrade after set = %v, want the judge's refusal", err)
		}
		if v := pointer(t, fx); v != "v0.63.0" {
			t.Fatalf("stable is on %s with a gate committed", v)
		}
	})
}

// ---- contention ----------------------------------------------------------------

// TestSigninBusyWithinBound: a door holding the shape lock shared (as a long
// import, or the record deletes just after a console start, do). Set, clear
// and the finisher each answer within their bound and change nothing, and a
// second door still gets in. No door ever fails because of them.
func TestSigninBusyWithinBound(t *testing.T) {
	fx := newSigninSetFx(t)
	_, unhold := fx.srv.holdSigninShape()
	start := time.Now()
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 503 || a.Error != signinBusyMsg || time.Since(start) > signinExclusiveWithin+3*time.Second {
		t.Errorf("set = %d %q after %v", code, a.Error, time.Since(start))
	}
	if code := signinAwait(t, fx.otherDoor(t), "a second door"); code != 200 {
		t.Errorf("a second door = %d", code)
	}
	setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 1, 1)
	start = time.Now()
	code, _, a = fx.door(t, http.MethodDelete, fx.app, fx.ownerTok)
	if code != 503 || a.Error != signinBusyMsg || time.Since(start) > signinExclusiveWithin+3*time.Second {
		t.Errorf("clear = %d %q after %v", code, a.Error, time.Since(start))
	}
	if row := fx.gateRow(t, fx.app); row["state"] != "on" || row["gen"] != int64(1) {
		t.Errorf("a busy clear changed the row: %v", row)
	}
	if err := fx.srv.signinFinishHold(onCtx(t, fx.srv), signinGate{AccountID: fx.acctID, App: fx.app, State: "on", Gen: 1}, fx.acct); err != errSigninFinishLater {
		t.Errorf("the finish = %v, want later", err)
	}
	unhold()
	if code, _, a := fx.door(t, http.MethodDelete, fx.app, fx.ownerTok); code != 200 {
		t.Errorf("clear once free = %d %+v", code, a)
	}
}

// TestSigninNoDeadlockConvergeSetDoor: the converge for one app, a set for
// another and a door for the first, all at once, all end, and the shape lock
// is always taken first.
func TestSigninNoDeadlockConvergeSetDoor(t *testing.T) {
	fx := newSigninSetFx(t)
	sfOtherApp(t, fx.signinFx, 100, "", true)
	w := watchSigninLocks(t)
	var wg sync.WaitGroup
	done := make(chan struct{})
	for range 4 {
		wg.Add(3)
		go func() { defer wg.Done(); _ = fx.srv.signinFinish(context.Background(), signinApp{100, "app"}) }()
		go func() { defer wg.Done(); fx.door(t, http.MethodPut, fx.app, fx.ownerTok) }()
		go func() {
			defer wg.Done()
			rawReq(t, http.MethodPatch, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/instances/"+fx.host, fx.ownerTok, `{"steering":"latency"}`)
		}()
	}
	go func() { wg.Wait(); close(done) }()
	signinAwait(t, done, "the converge, the sets and the doors")
	w.check(t)
}

// TestSigninImportBodySetSucceeds: a door whose body is only half sent holds
// nothing (the import upload's own order is TestSigninImportBodyHoldsNothing's),
// so a set through its own door succeeds meanwhile; the door, judging
// protection once the body is read, then refuses.
func TestSigninImportBodySetSucceeds(t *testing.T) {
	fx := newSigninSetFx(t)
	body, send := io.Pipe()
	req, err := http.NewRequest(http.MethodPatch, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/instances/"+fx.host, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+fx.ownerTok)
	req.Header.Set("Content-Type", "application/json")
	type reply struct {
		code int
		body string
	}
	door := make(chan reply, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			door <- reply{body: err.Error()}
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		door <- reply{res.StatusCode, string(b)}
	}()
	if _, err := io.WriteString(send, `{"addrs":`); err != nil {
		t.Fatal(err)
	}
	if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 {
		t.Fatalf("a set while another door reads its body = %d %+v", code, a)
	}
	if _, err := io.WriteString(send, `["127.0.0.1:9"]}`); err != nil {
		t.Fatal(err)
	}
	send.Close()
	if r := signinAwait(t, door, "the half-sent door"); r.code != 409 || !strings.Contains(r.body, signinDoorProtectedMsg) {
		t.Fatalf("the door whose body was read = %d %s", r.code, r.body)
	}
}

// TestSigninExclusiveOnlyTryLock (source): nothing in the package waits for
// the shape lock's exclusive side.
func TestSigninExclusiveOnlyTryLock(t *testing.T) {
	_, files := consoleSourceFiles(t)
	tries := 0
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.SelectorExpr); ok && x.Sel.Name == "shapeMu" {
				switch sel.Sel.Name {
				case "Lock":
					t.Error("shapeMu.Lock: the exclusive side never queues (spec §4.3)")
				case "TryLock":
					tries++
				}
			}
			return true
		})
	}
	if tries != 1 {
		t.Errorf("shapeMu.TryLock at %d sites, want trySigninShapeExclusive's alone", tries)
	}
}

// TestSigninHoldTxShapeGuard (source, pre-flight ruling F23): set's, clear's
// and the finish's hold functions take the transaction and can reach no
// store, server or database handle, and pass their context to every
// statement; so do the functions they call in these files.
func TestSigninHoldTxShapeGuard(t *testing.T) {
	_, files := consoleSourceFiles(t)
	decls := map[string]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
				decls[fd.Name.Name] = fd
			}
		}
	}
	var check func(name string)
	seen := map[string]bool{}
	check = func(name string) {
		fd := decls[name]
		if seen[name] || fd == nil || fd.Body == nil {
			return
		}
		seen[name] = true
		ast.Inspect(fd, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.StarExpr:
				if id, ok := n.X.(*ast.Ident); ok && (id.Name == "Store" || id.Name == "Server") {
					t.Errorf("%s names *%s", name, id.Name)
				}
			case *ast.SelectorExpr:
				switch n.Sel.Name {
				case "Query", "QueryRow", "Exec", "Prepare":
					t.Errorf("%s calls %s without a context", name, n.Sel.Name)
				}
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok {
					check(id.Name)
				}
			}
			return true
		})
	}
	for _, name := range []string{"signinSetHoldTx", "signinClearHoldTx", "signinFinishHoldTx"} {
		fd := decls[name]
		if fd == nil {
			t.Fatalf("%s is gone, or has a receiver", name)
		}
		tx := false
		for _, p := range fd.Type.Params.List {
			if st, ok := p.Type.(*ast.StarExpr); ok {
				if sel, ok := st.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Tx" {
					tx = true
				}
			}
		}
		if !tx {
			t.Errorf("%s takes no *sql.Tx", name)
		}
		check(name)
	}
	if !seen["signinPendingWork"] || !seen["signinMoveGateTx"] {
		t.Errorf("the guard did not follow the hold functions' own calls: %v", seen)
	}
}

// moduleGoFiles is every non-test Go file of the module, parsed.
func moduleGoFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*ast.File{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); p != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = f
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// callSites is where the module's own code calls a function or method named
// name, as "<file> <enclosing function>".
func callSites(files map[string]*ast.File, name string) []string {
	var out []string
	for p, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fd, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				got := ""
				switch fn := c.Fun.(type) {
				case *ast.SelectorExpr:
					got = fn.Sel.Name
				case *ast.Ident:
					got = fn.Name
				}
				if got == name {
					out = append(out, p+" "+fd.Name.Name)
				}
				return true
			})
		}
	}
	return out
}

// TestSigninBumpPastCallers and TestSigninConvergeOneCallSite (source):
// the floored bump belongs to the touch and the finisher alone, whose
// evidence argument counts on nobody else raising a scope (spec §4.2); the
// write that may change a sign-in gate has one caller, and so does what
// makes it.
func TestSigninBumpPastCallers(t *testing.T) {
	got := callSites(moduleGoFiles(t), "BumpChangeIndexPast")
	want := map[string]bool{"internal/console/signin_touch.go signinTouchOnce": true, "internal/console/signin_finish.go signinFinishAnnounce": true}
	if len(got) != len(want) {
		t.Errorf("BumpChangeIndexPast is called at %q", got)
	}
	for _, c := range got {
		if !want[c] {
			t.Errorf("BumpChangeIndexPast is called at %s", c)
		}
	}
}

func TestSigninConvergeOneCallSite(t *testing.T) {
	files := moduleGoFiles(t)
	for name, want := range map[string]string{
		"WithSigninConverge": "internal/console/signin_converge.go convergeSigninOnce",
		"convergeSigninOnce": "internal/console/signin_converge.go convergeSigninGate",
		"convergeSigninGate": "internal/console/signin_finish.go signinFinishConverge",
	} {
		if got := callSites(files, name); fmt.Sprint(got) != fmt.Sprint([]string{want}) {
			t.Errorf("%s is called at %q, want %q alone", name, got, want)
		}
	}
}

// TestSigninIndexLostAfterStepOne: the change index lost after step 1 judged
// the wait and before the floor reads. Set commits nothing: it starts again,
// and step 1 then touches and says why the wait restarted.
func TestSigninIndexLostAfterStepOne(t *testing.T) {
	fx := newSigninSetFx(t)
	lost := false
	useSetStage(t, func(stage string) {
		if stage == "reads" && !lost {
			lost = true
			if err := fx.rel.Delete(context.Background(), release.ChangeIndexKey); err != nil {
				t.Error(err)
			}
		}
	})
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 409 || !strings.HasPrefix(a.Error, "the boxes' change index was reset since the wait began") || fx.gateRow(t, fx.app) != nil {
		t.Fatalf("set with the index lost under it = %d %q, row %v", code, a.Error, fx.gateRow(t, fx.app))
	}
	if since := fx.stored(t).GateSince; since != signinCeilSecond(fx.clock.Now()).Unix() {
		t.Fatalf("gate_since %d: the wait did not start again", since)
	}
}

// TestSigninRecordRefusalMaintenance: a record in maintenance is busy (§4
// item 2), whatever its projection says.
func TestSigninRecordRefusalMaintenance(t *testing.T) {
	fx := newSigninSetFx(t)
	rec := fx.stored(t)
	if ref := fx.srv.signinRecordRefusal(context.Background(), rec); ref != nil {
		t.Fatalf("the plain record = %+v", ref)
	}
	rec.Maintenance = []byte(`{}`)
	if ref := fx.srv.signinRecordRefusal(context.Background(), rec); ref == nil || ref.Status != 409 || ref.Msg != signinBusyRecordMsg {
		t.Fatalf("a record in maintenance = %+v", ref)
	}
}

// TestSigninSetReadsEachBounded: each read of set's step 2 has five seconds
// of its own inside the step's twenty (spec §4): the records, the channels,
// the boxes, the other gates' records and the claims.
func TestSigninSetReadsEachBounded(t *testing.T) {
	fx := newSigninSetFx(t)
	fcPublish(t, fx.consoleFixture, "stable", release.SigninGateFloor)
	sfOtherApp(t, fx.signinFx, 100, "", true)
	fx.put(t, domains.ClaimKey("a.example.com"), `{"schema":1,"host":"a.example.com","account":"kqm","app":"x"}`)
	st := fx.slowStore()
	var mu sync.Mutex
	var seen []string
	check := func(ctx context.Context, key string) error {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, key)
		if at, ok := ctx.Deadline(); !ok || time.Until(at) > 5*time.Second {
			t.Errorf("the read of %s has until %v, want 5 s at most", key, at)
		}
		return nil
	}
	st.slow.Store(&check)
	if _, ref := fx.srv.signinSetReads(onCtx(t, fx.srv), fx.acct, fx.app); ref != nil {
		t.Fatalf("the reads refused: %+v", ref)
	}
	channel := release.SystemPointerKey(release.SystemComponentRouter, "stable")
	other := domains.Sqid(100)
	for _, want := range []string{channel, strings.TrimSuffix(channel, "stable.json"), "control/edges/", "status/boxes/", domains.ClaimsPrefix,
		domains.ClaimKey("a.example.com"), provision.RecordKey(other, "app", "app."+other+"."+fx.appsDomain)} {
		if !slices.ContainsFunc(seen, func(k string) bool { return strings.HasPrefix(want, k) || strings.HasPrefix(k, want) }) {
			t.Errorf("nothing read %s; the reads were %q", want, seen)
		}
	}
}
