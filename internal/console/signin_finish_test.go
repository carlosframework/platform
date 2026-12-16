package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/signin"

	"golang.org/x/crypto/bcrypt"
)

// The converge and the finisher (#852, spec §5.2, §7; plan Task 13), after a
// real set or clear.

func useFinishStage(t *testing.T, f func(app, stage string) error) {
	t.Helper()
	signinFinishStage = f
	t.Cleanup(func() { signinFinishStage = nil })
}

func (fx *signinSetFx) finishOn(srv *Server) error {
	return srv.signinFinish(context.Background(), signinApp{fx.acctID, fx.app})
}

func (fx *signinSetFx) finish() error { return fx.finishOn(fx.srv) }

func (fx *signinSetFx) set(t *testing.T) {
	t.Helper()
	if code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok); code != 200 {
		t.Fatalf("set = %d %+v", code, a)
	}
}

func (fx *signinSetFx) clear(t *testing.T) {
	t.Helper()
	if code, _, a := fx.door(t, http.MethodDelete, fx.app, fx.ownerTok); code != 200 {
		t.Fatalf("clear = %d %+v", code, a)
	}
}

// issuable reads the one issuable predicate for the app.
func (fx *signinSetFx) issuable(t *testing.T) bool {
	t.Helper()
	return signinCount(t, fx.st, `SELECT COUNT(*) FROM signin_gates WHERE account_id = ? AND app = ? AND `+signinIssuableSQL, fx.acctID, fx.app) == 1
}

func (fx *signinSetFx) protected(t *testing.T) bool {
	t.Helper()
	p, err := fx.st.signinProtectedByID(context.Background(), fx.acctID, fx.app)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// on sets the gate and finishes it.
func (fx *signinSetFx) on(t *testing.T) {
	t.Helper()
	fx.set(t)
	if err := fx.finish(); err != nil {
		t.Fatalf("finish on: %v", err)
	}
	if !fx.issuable(t) {
		t.Fatalf("the finished gate is %v", fx.gateRow(t, fx.app))
	}
}

// TestSigninFinishOn: a finished on. The record carries the row's gate and a
// password hash of nothing anyone was told; the account's first list is in
// the bucket before the gate is issuable; the change scope is past the clock
// and the serial moved before done_gen; and the gate that was on throughout
// was never absent from the record.
func TestSigninFinishOn(t *testing.T) {
	fx := newSigninSetFx(t)
	old := fx.stored(t).Gate
	fx.set(t)
	if fx.issuable(t) || !fx.protected(t) {
		t.Fatal("a set that has not finished is issuable, or not protected")
	}
	if rec := fx.stored(t); rec.SignIn != nil {
		t.Fatal("set wrote the record itself")
	}
	if _, ok := signinObject(t, fx.rel, fx.pub, fx.acct); ok {
		t.Fatal("fixture: the account has a list already")
	}
	floor := uint64(fx.clock.Now().UnixNano())
	serial := signinSerialOf(t, fx.rel)
	var order []string
	useFinishStage(t, func(_, stage string) error {
		order = append(order, stage)
		if stage == "commit" {
			return nil // the transaction has the one connection
		}
		if fx.issuable(t) {
			t.Errorf("issuable before %s", stage)
		}
		_, listed := signinObject(t, fx.rel, fx.pub, fx.acct)
		switch stage {
		case "index", "serial", "readback", "finish":
			if !listed {
				t.Errorf("no list in the bucket at %s", stage)
			}
		}
		if stage == "finish" {
			if g := fx.scopeGen(t); g < floor {
				t.Errorf("the change scope is %d at the finish, below the clock's %d", g, floor)
			}
			if signinSerialOf(t, fx.rel) == serial {
				t.Error("the serial has not moved at the finish")
			}
		}
		return nil
	})
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"converge", "publish", "index", "serial", "readback", "finish", "commit"}; !slices.Equal(order, want) {
		t.Fatalf("stages %q, want %q", order, want)
	}
	row, rec := fx.gateRow(t, fx.app), fx.stored(t)
	if row["done_gen"] != int64(1) || row["announce_pending"] != int64(0) || row["cause"] != "" || !fx.issuable(t) {
		t.Fatalf("the finished row is %v", row)
	}
	if rec.SignIn == nil || rec.SignIn.Console != signinConsoleOrigin || rec.SignIn.Gen != 1 || rec.SignIn.GID != row["gid"] {
		t.Fatalf("the record's gate is %+v, the row %v", rec.SignIn, row)
	}
	if rec.Gate == "" || rec.Gate == old || rec.GateSince != 0 {
		t.Fatalf("the record's hash %q (old %q), gate_since %d", rec.Gate, old, rec.GateSince)
	}
	if bcrypt.CompareHashAndPassword([]byte(rec.Gate), []byte(signinTestPassword)) == nil {
		t.Fatal("the old password still matches the record")
	}
	// Finished: another run does nothing.
	order = nil
	if err := fx.finish(); err != nil || len(order) != 0 {
		t.Fatalf("a run of a finished row = %v, stages %q", err, order)
	}
}

// TestSigninRepeatedSet: a set of a gate already on, finished or not, and a
// clear of one already off or never on, answer its state with 200, write
// nothing, restart no wait and move no generation; so also while the console
// is still starting.
func TestSigninRepeatedSet(t *testing.T) {
	fx := newSigninSetFx(t)
	if code, _, a := fx.door(t, http.MethodDelete, fx.app, fx.ownerTok); code != 200 || a.State != "off" || a.Pending || fx.gateRow(t, fx.app) != nil {
		t.Fatalf("clear with no row = %d %+v, row %v", code, a, fx.gateRow(t, fx.app))
	}
	touched := false
	useTouchHook(t, func(int) { touched = true })
	repeat := func(what, method string, srvURL string, want signinGateAnswerJSON) {
		t.Helper()
		bucket, row := wholeBucket(t, fx.rel), fx.gateRow(t, fx.app)
		code, _, body := rawReq(t, method, srvURL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/signin-gate", fx.ownerTok, "")
		wantBody := `{"cause":"` + want.Cause + `","pending":` + map[bool]string{true: "true", false: "false"}[want.Pending] + `,"state":"` + want.State + `"}`
		if code != 200 || !sameJSON(t, body, wantBody) {
			t.Errorf("%s = %d %s, want %s", what, code, body, wantBody)
		}
		wantSameBucket(t, what, bucket, wholeBucket(t, fx.rel))
		if got := fx.gateRow(t, fx.app); !sameRow(got, row) {
			t.Errorf("%s changed the row: %v, was %v", what, got, row)
		}
		if touched {
			t.Errorf("%s touched the record", what)
		}
	}
	fx.set(t)
	repeat("set while on and pending", http.MethodPut, fx.ts.URL, signinGateAnswerJSON{State: "on", Pending: true})
	fx.sql(t, `UPDATE signin_gates SET cause = 'why'`)
	repeat("set while on with a cause", http.MethodPut, fx.ts.URL, signinGateAnswerJSON{State: "on", Pending: true, Cause: "why"})
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	if fx.stored(t).GateSince != 0 {
		t.Fatal("fixture: the converge kept gate_since")
	}
	repeat("set while on and finished", http.MethodPut, fx.ts.URL, signinGateAnswerJSON{State: "on"})

	// A second console over the same database, still starting.
	starting := fx.second(t, fx.srv.cfg.Releases)
	if starting.srv.lifetimesOn() {
		t.Fatal("fixture: the second console is already on")
	}
	repeat("set while the console starts", http.MethodPut, starting.ts.URL, signinGateAnswerJSON{State: "on"})

	fx.clear(t)
	repeat("clear while off and pending", http.MethodDelete, fx.ts.URL, signinGateAnswerJSON{State: "off", Pending: true})
	repeat("clear while the console starts", http.MethodDelete, starting.ts.URL, signinGateAnswerJSON{State: "off", Pending: true})
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	repeat("clear while off and finished", http.MethodDelete, fx.ts.URL, signinGateAnswerJSON{State: "off"})
}

func sameRow(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if a[k] != b[k] {
			return false
		}
	}
	return true
}

func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// second is another console process over fx's database and keys, on store,
// under the same public origin, not yet switched to the lifetimes mode.
func (fx *signinSetFx) second(t *testing.T, store release.Store) *consoleFixture {
	t.Helper()
	return reopenSigninConsole(t, fx.signinFx, store, false, func(c *Config) { c.Origin = signinConsoleOrigin })
}

// TestSigninSetModes (§4 items 10 and 14's admission): set is a mutating
// lifetimes unit, so it is refused while legacy units drain, and answers 409
// on a console in the mode before lifetimes.
func TestSigninSetModes(t *testing.T) {
	fx := newSigninSetFx(t)
	b := fx.second(t, fx.srv.cfg.Releases)
	set := func() (int, string) {
		code, _, body := rawReq(t, http.MethodPut, b.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/signin-gate", fx.ownerTok, "")
		return code, body
	}
	if code, body := set(); code != 503 || !(strings.Contains(body, msgLifetimesDraining) || strings.Contains(body, msgLifetimesStarting)) {
		t.Fatalf("set while legacy work drains (%s) = %d %s", b.srv.cutover.current(), code, body)
	}
	if err := fx.rel.Delete(context.Background(), lifetimesCutoverKey); err != nil {
		t.Fatal(err)
	}
	b = fx.second(t, fx.srv.cfg.Releases)
	b.srv.lifetimesWatchOnce(context.Background())
	if b.srv.cutover.current() != cutoverBefore {
		t.Fatalf("fixture: the console is %s", b.srv.cutover.current())
	}
	if code, body := set(); code != 409 || !strings.Contains(body, claimSigninUnsupportedMsg) {
		t.Fatalf("set in the mode before = %d %s", code, body)
	}
	if fx.gateRow(t, fx.app) != nil {
		t.Fatal("a refused set left a row")
	}
}

// TestSigninFinishOff: a finished off. Both fields go in one write, the row
// stays protected until done_gen moves, and then it is neither.
func TestSigninFinishOff(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.on(t)
	fx.clear(t)
	if !fx.protected(t) || fx.issuable(t) {
		t.Fatal("a clear that has not finished is unprotected, or issuable")
	}
	useFinishStage(t, func(_, stage string) error {
		if stage != "commit" && !fx.protected(t) { // it has the one connection
			t.Errorf("unprotected before %s", stage)
		}
		if stage == "index" && fx.stored(t).SignIn != nil {
			t.Error("announced before the record was cleared")
		}
		return nil
	})
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	if rec := fx.stored(t); rec.SignIn != nil || rec.Gate != "" {
		t.Fatalf("the cleared record still has %+v %q", rec.SignIn, rec.Gate)
	}
	if fx.protected(t) || fx.gateRow(t, fx.app)["done_gen"] != int64(2) {
		t.Fatalf("the finished clear is %v", fx.gateRow(t, fx.app))
	}
}

// TestSigninClearKeepsAMembersPassword: a gate cleared before its converge
// ran never reached the record, and the member's own password stays.
func TestSigninClearKeepsAMembersPassword(t *testing.T) {
	fx := newSigninSetFx(t)
	before := fx.stored(t)
	fx.set(t)
	fx.clear(t)
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	after := fx.stored(t)
	if after.Gate != before.Gate || after.SignIn != nil || fx.protected(t) {
		t.Fatalf("after the clear: gate %q (was %q), signin %+v, protected %v", after.Gate, before.Gate, after.SignIn, fx.protected(t))
	}
	// Its wait was never broken either: the pair is the touch's.
	if after.GateSince != before.GateSince || after.GateIndexGen != before.GateIndexGen {
		t.Fatal("the clear restarted the wait")
	}
}

// TestSigninClearNeedsAnOwnerAtCommit: someone demoted between the door's
// check and the hold does not turn the gate off.
func TestSigninClearNeedsAnOwnerAtCommit(t *testing.T) {
	fx := newSigninSetFx(t)
	setSigninGate(t, fx.st, fx.acctID, fx.app, "on", 1, 1)
	_, ref := fx.srv.signinClear(context.Background(), &Account{ID: fx.acctID, Sqid: fx.acct}, fx.app, fx.member)
	if ref == nil || ref.Status != 403 || ref.Msg != "only an account owner can turn off a sign-in gate" {
		t.Fatalf("a member's clear past the door = %+v", ref)
	}
	if row := fx.gateRow(t, fx.app); row["state"] != "on" || row["gen"] != int64(1) {
		t.Fatalf("the row is %v", row)
	}
}

// TestSigninNewerGenWins: a clear that commits while the on's run is between
// its converge and its finish. The old run finishes nothing, and the next
// clears the record.
func TestSigninNewerGenWins(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.set(t)
	useFinishStage(t, func(_, stage string) error {
		if stage == "finish" {
			signinFinishStage = nil
			fx.clear(t)
		}
		return nil
	})
	if err := fx.finish(); !errors.Is(err, errSigninFinishLater) {
		t.Fatalf("the overtaken run = %v", err)
	}
	if row := fx.gateRow(t, fx.app); row["state"] != "off" || row["done_gen"] != int64(0) || !fx.protected(t) {
		t.Fatalf("after the overtaken run the row is %v", row)
	}
	if fx.stored(t).SignIn == nil {
		t.Fatal("fixture: the on never converged")
	}
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	if fx.stored(t).SignIn != nil || fx.protected(t) {
		t.Fatal("the clear did not finish")
	}
}

// TestSigninFinishOwnGenerationOnly: a row whose generation moved with
// nothing else to tell it by (the key-loss reset leaves announce_pending as
// it was) is not finished by the older generation's run.
func TestSigninFinishOwnGenerationOnly(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.set(t)
	useFinishStage(t, func(_, stage string) error {
		if stage == "finish" {
			fx.sql(t, `UPDATE signin_gates SET gen = gen + 1, gid = ?`, strings.Repeat("b", 32))
		}
		return nil
	})
	if err := fx.finish(); !errors.Is(err, errSigninFinishLater) {
		t.Fatalf("the older run = %v", err)
	}
	if row := fx.gateRow(t, fx.app); row["gen"] != int64(2) || row["done_gen"] != int64(0) || fx.issuable(t) {
		t.Fatalf("the older run finished generation 2: %v", row)
	}
	useFinishStage(t, nil)
	if err := fx.finish(); err != nil || fx.stored(t).SignIn.Gen != 2 {
		t.Fatalf("the next run = %v, %+v", err, fx.stored(t).SignIn)
	}
}

// TestSigninCrashMidConverge: a run that stops at any stage leaves the row
// protected and not issuable, and the next run finishes it. For on and off.
func TestSigninCrashMidConverge(t *testing.T) {
	fx := newSigninSetFx(t)
	crash := errors.New("crash")
	run := func(state string, stages ...string) {
		t.Helper()
		for _, at := range stages {
			useFinishStage(t, func(_, stage string) error {
				if stage == at {
					return crash
				}
				return nil
			})
			if err := fx.finish(); !errors.Is(err, crash) {
				t.Fatalf("%s stopped at %s = %v", state, at, err)
			}
			if !fx.protected(t) || fx.issuable(t) {
				t.Fatalf("%s stopped at %s: %v", state, at, fx.gateRow(t, fx.app))
			}
		}
		useFinishStage(t, nil)
		if err := fx.finish(); err != nil {
			t.Fatalf("%s resumed: %v", state, err)
		}
	}
	fx.set(t)
	run("on", "converge", "publish", "index", "serial", "readback", "finish", "commit")
	if !fx.issuable(t) {
		t.Fatal("the resumed on is not issuable")
	}
	fx.clear(t)
	run("off", "converge", "marker", "index", "serial", "readback", "finish", "commit")
	if fx.protected(t) || fx.stored(t).SignIn != nil {
		t.Fatal("the resumed off did not finish")
	}
}

// TestSigninBumpPastFailureKeepsPending: a change index that cannot be
// bumped, and a serial that cannot, each keep announce_pending and the row
// unfinished; a list that cannot be published keeps the gate from issuing.
func TestSigninBumpPastFailureKeepsPending(t *testing.T) {
	fx := newSigninSetFx(t)
	store := &signinFlakyStore{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = store
	fx.set(t)
	for _, key := range []string{signin.ListKey(fx.acct), release.ChangeIndexKey, release.SerialKey} {
		store.setFail(func(k string) error {
			if k == key {
				return errors.New("store down")
			}
			return nil
		})
		if err := fx.finish(); err == nil || errors.Is(err, errSigninFinishLater) {
			t.Fatalf("finish with %s refused = %v", key, err)
		}
		if row := fx.gateRow(t, fx.app); row["announce_pending"] != int64(1) || row["done_gen"] != int64(0) || row["cause"] != "" || fx.issuable(t) {
			t.Fatalf("with %s refused the row is %v", key, row)
		}
	}
	store.setFail(nil)
	if err := fx.finish(); err != nil || !fx.issuable(t) {
		t.Fatalf("the next run = %v, %v", err, fx.gateRow(t, fx.app))
	}
}

// TestSigninFinisherStartingNoCause: on a console still starting the run
// waits: no cause and no write; a wrong mode sets a cause and writes nothing;
// a run that passes clears it. The worker runs it again once the lifetimes
// gate turns on.
func TestSigninFinisherStartingNoCause(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.set(t)
	b := fx.second(t, fx.srv.cfg.Releases)
	bucket := wholeBucket(t, fx.rel)
	if err := fx.finishOn(b.srv); !errors.Is(err, errSigninFinishLater) {
		t.Fatalf("a run while starting = %v", err)
	}
	if row := fx.gateRow(t, fx.app); row["cause"] != "" || row["done_gen"] != int64(0) {
		t.Fatalf("a run while starting left %v", row)
	}
	wantSameBucket(t, "a run while starting", bucket, wholeBucket(t, fx.rel))

	shorten(t, &signinFinishModePoll, 20*time.Millisecond)
	passes := useSigninPasses(t, "SigninFinish")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.srv.RunClaimWorker(ctx, "SigninFinish") }()
	defer func() { cancel(); <-done }()
	signinAwait(t, passes, "the worker's first sweep")
	turnLifetimesOn(t, b.srv, fx.clock)
	signinAfterPass(t, passes, "the gate to finish", func() bool { return fx.issuable(t) })
}

// useSigninPasses is signalled after each pass of the named worker.
func useSigninPasses(t *testing.T, worker string) chan struct{} {
	t.Helper()
	ch := make(chan struct{}, 64)
	old := signinSweptHook
	signinSweptHook = func(name string) {
		if name == worker {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	t.Cleanup(func() { signinSweptHook = old })
	return ch
}

// TestSigninPassingRunClearsCause: a cause set in another mode, and one set
// by pending work, each close issuance until a run passes, which clears it.
func TestSigninPassingRunClearsCause(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	fx.set(t)
	marker, _, err := fx.rel.Get(ctx, lifetimesCutoverKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.rel.Delete(ctx, lifetimesCutoverKey); err != nil {
		t.Fatal(err)
	}
	b := fx.second(t, fx.srv.cfg.Releases)
	b.srv.lifetimesWatchOnce(ctx)
	bucket := wholeBucket(t, fx.rel)
	if err := fx.finishOn(b.srv); !errors.Is(err, errSigninWrongMode) {
		t.Fatalf("a run in another mode = %v", err)
	}
	if row := fx.gateRow(t, fx.app); row["cause"] != "the console is running in a mode that cannot hold a sign-in gate" || !fx.protected(t) || fx.issuable(t) {
		t.Fatalf("in another mode the row is %v", row)
	}
	wantSameBucket(t, "a run in another mode", bucket, wholeBucket(t, fx.rel))
	fx.put(t, lifetimesCutoverKey, string(marker))

	if err := fx.st.BeginMigration(Migration{OpID: "mi", Account: fx.acct, App: fx.app, Host: "x." + fx.appsDomain}); err != nil {
		t.Fatal(err)
	}
	if err := fx.finish(); err == nil {
		t.Fatal("a run beside pending work passed")
	}
	if row := fx.gateRow(t, fx.app); row["cause"] != signinPendingWorkMsg || row["done_gen"] != int64(0) {
		t.Fatalf("beside pending work the row is %v", row)
	}
	fx.sql(t, `DELETE FROM record_migrations`)
	if err := fx.finish(); err != nil || !fx.issuable(t) || fx.gateRow(t, fx.app)["cause"] != "" {
		t.Fatalf("the passing run = %v, %v", err, fx.gateRow(t, fx.app))
	}
}

// TestSigninFinishedGateOtherMode (§4.4, §10): a gate that had finished, on a
// console restarted in the mode before lifetimes. The start-up sweep gives it
// a cause and writes nothing to the bucket; back in the lifetimes mode the
// next run clears it and the gate issues again.
func TestSigninFinishedGateOtherMode(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	fx.on(t)
	marker, _, err := fx.rel.Get(ctx, lifetimesCutoverKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.rel.Delete(ctx, lifetimesCutoverKey); err != nil {
		t.Fatal(err)
	}
	b := fx.second(t, fx.srv.cfg.Releases)
	b.srv.lifetimesWatchOnce(ctx)
	bucket := wholeBucket(t, fx.rel)
	passes := useSigninPasses(t, "SigninFinish")
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); b.srv.RunClaimWorker(wctx, "SigninFinish") }()
	signinAfterPass(t, passes, "the cause", func() bool { return fx.gateRow(t, fx.app)["cause"] == signinCauseMode })
	cancel()
	<-done
	if fx.issuable(t) || !fx.protected(t) {
		t.Fatalf("the row is %v", fx.gateRow(t, fx.app))
	}
	wantSameBucket(t, "the sweep in another mode", bucket, wholeBucket(t, fx.rel))
	fx.put(t, lifetimesCutoverKey, string(marker))
	if err := fx.finish(); err != nil || !fx.issuable(t) {
		t.Fatalf("back in the lifetimes mode = %v, %v", err, fx.gateRow(t, fx.app))
	}
}

// TestSigninFinishRecordCause: an on whose record is gone, or can no longer
// carry a gate, says so; nothing is written or created in its place.
func TestSigninFinishRecordCause(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.set(t)
	undo := fx.rawRecord(t, func(m map[string]any) { m["fleet_box"] = "b" })
	if err := fx.finish(); !errors.Is(err, errSigninConvergeRecord) {
		t.Fatalf("a record that cannot carry the gate = %v", err)
	}
	if row := fx.gateRow(t, fx.app); row["cause"] != "the app's instance could not be switched over. an operator should check the console's log" {
		t.Fatalf("the row is %v", row)
	}
	undo()
	if err := fx.finish(); err != nil || !fx.issuable(t) {
		t.Fatalf("repaired = %v, %v", err, fx.gateRow(t, fx.app))
	}
}

// TestSigninRestartOntoDirStoreZeroWrites: an on, and an off, still finishing
// when the console restarts onto a store with no atomic conditional write.
// The start-up run and every later one write nothing at all to it and set the
// cause; the row stays protected and issues nothing. Back on the atomic
// store the next run finishes and clears the cause.
func TestSigninRestartOntoDirStoreZeroWrites(t *testing.T) {
	fx := newSigninSetFx(t)
	run := func(state string) {
		t.Helper()
		rec := &signinRecStore{Store: fx.rel} // carries no atomic mark
		b := fx.second(t, rec)
		turnLifetimesOn(t, b.srv, fx.clock)
		rec.mu.Lock()
		rec.ops = nil
		rec.mu.Unlock()
		bucket := wholeBucket(t, fx.rel)
		passes := useSigninPasses(t, "SigninFinish")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); b.srv.RunClaimWorker(ctx, "SigninFinish") }()
		signinAfterPass(t, passes, "the start-up run", func() bool { return fx.gateRow(t, fx.app)["cause"] == signinStoreMsg })
		b.srv.wakeSigninFinish(fx.acctID, fx.app)
		signinAwait(t, passes, "a later run")
		cancel()
		<-done
		h, unhold := b.srv.holdSigninShape()
		if _, wrote, err := b.srv.convergeSigninGate(onCtx(t, b.srv), h, fx.acctID, fx.app); !errors.Is(err, errSigninStoreNotAtomic) || wrote {
			t.Errorf("%s: the converge called alone = %v, wrote %v", state, err, wrote)
		}
		unhold()
		wantSameBucket(t, state+" on the other store", bucket, wholeBucket(t, fx.rel))
		for _, op := range rec.ops {
			if !strings.HasPrefix(op, "GET ") {
				t.Errorf("%s: %s", state, op)
			}
		}
		if !fx.protected(t) || fx.issuable(t) {
			t.Errorf("%s: the row is %v", state, fx.gateRow(t, fx.app))
		}
		if err := fx.finish(); err != nil || fx.gateRow(t, fx.app)["cause"] != "" {
			t.Fatalf("%s back on the atomic store = %v, %v", state, err, fx.gateRow(t, fx.app))
		}
	}
	fx.set(t)
	run("on")
	fx.clear(t)
	run("off")
}

// TestSigninFinisherAlertAfter10m: a row unfinished for over ten minutes is
// logged and paged, once an hour, and not once it has finished.
func TestSigninFinisherAlertAfter10m(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	pages := 0
	alerting.Arm(&alerting.Sinks{WebhookURL: "http://unused", Post: func(_ string, b []byte) error {
		if bytes.Contains(b, []byte("sign-in gate for bah/shop still switching after ")) {
			pages++
		}
		return nil
	}})
	t.Cleanup(func() { alerting.Arm(nil) })
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	fx.set(t)
	sweep := func(want int, what string) {
		t.Helper()
		if _, err := fx.srv.signinFinishSweep(ctx); err != nil {
			t.Fatal(err)
		}
		if pages != want {
			t.Fatalf("%s: %d pages, want %d", what, pages, want)
		}
	}
	sweep(0, "at once")
	fx.clock.Advance(10 * time.Minute)
	sweep(0, "at ten minutes")
	fx.clock.Advance(time.Minute)
	sweep(1, "at eleven")
	if want := "sign-in gate for bah/shop still switching after 11m0s"; !strings.Contains(logs.String(), want) {
		t.Fatalf("log %q, want %q", logs.String(), want)
	}
	fx.clock.Advance(5 * time.Minute)
	sweep(1, "five minutes later")
	fx.clock.Advance(time.Hour)
	sweep(2, "an hour later")
	if err := fx.finish(); err != nil {
		t.Fatal(err)
	}
	fx.clock.Advance(2 * time.Hour)
	sweep(2, "finished")
}

// TestSigninRenewalReopensDroppedSignin: a record rewritten by a binary that
// dropped signin. The next renewal puts the gate behind, so it issues
// nothing, and the finisher writes the record again.
func TestSigninRenewalReopensDroppedSignin(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.on(t)
	r := newSigninRenewer(fx.srv)
	renew := func() {
		t.Helper()
		accts, err := fx.st.signinRenewAccounts(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		r.refreshed(accts)
		r.mu.Lock()
		st := r.state[fx.acctID]
		st.due = signinWallNow()
		r.begin(context.Background(), st)
		r.mu.Unlock()
		r.wg.Wait()
	}
	renew()
	if !fx.issuable(t) {
		t.Fatal("a renewal reopened a gate whose record carries it")
	}
	fx.rawRecord(t, func(m map[string]any) { delete(m, "signin") })
	renew()
	if row := fx.gateRow(t, fx.app); row["done_gen"] != int64(0) || row["gen"] != int64(1) || fx.issuable(t) || !fx.protected(t) {
		t.Fatalf("after the renewal the row is %v", row)
	}
	if woken := fx.srv.signin.finish.take(); !slices.Contains(woken, signinApp{fx.acctID, fx.app}) {
		t.Fatalf("the finisher was not woken: %v", woken)
	}
	if err := fx.finish(); err != nil || !fx.issuable(t) || fx.stored(t).SignIn == nil {
		t.Fatalf("the finisher = %v, %v", err, fx.gateRow(t, fx.app))
	}
}

// TestSigninOffRemovesStaleTrashMarker (ruling of 2026-12-14): a trash marker
// older than the cooloff, written straight to the bucket while the gate was
// on. Turning the gate off removes it before the row stops being protected,
// so the hourly sweep that follows leaves the app alone. A marker that cannot
// be removed keeps the clear pending.
func TestSigninOffRemovesStaleTrashMarker(t *testing.T) {
	fx := newSigninSetFx(t)
	fx.on(t)
	ctx := context.Background()
	now := time.Now()
	if err := release.TrashApp(ctx, fx.rel, fx.acct, fx.app, "headless", now.Add(-release.TrashCooloff-time.Hour)); err != nil {
		t.Fatal(err)
	}
	fx.clear(t)
	store := &signinUndeletable{Store: fx.srv.cfg.Releases, refuse: true}
	fx.srv.cfg.Releases = store
	if err := fx.finish(); err == nil {
		t.Fatal("a clear whose marker could not be removed finished")
	}
	if !fx.protected(t) {
		t.Fatalf("with the marker still there the row is %v", fx.gateRow(t, fx.app))
	}
	fx.srv.trashSweep(onCtx(t, fx.srv), now)
	if has, err := fx.st.HasAppIn(fx.acctID, fx.app); err != nil || !has {
		t.Fatalf("the sweep took a protected app: %v %v", has, err)
	}
	store.refuse = false
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	useFinishStage(t, func(_, stage string) error {
		if stage == "finish" {
			if tomb, err := release.AppTombstoneExists(ctx, fx.rel, fx.acct, fx.app); err != nil || tomb {
				t.Errorf("the marker is still there at the finish: %v %v", tomb, err)
			}
		}
		return nil
	})
	if err := fx.finish(); err != nil || fx.protected(t) {
		t.Fatalf("the next run = %v, protected %v", err, fx.protected(t))
	}
	if !strings.Contains(logs.String(), "removed a trash marker") {
		t.Errorf("the removal was not logged: %s", logs.String())
	}
	before := wholeBucket(t, fx.rel)
	fx.srv.trashSweep(onCtx(t, fx.srv), now.Add(trashSweepEvery))
	wantSameBucket(t, "the hourly sweep after the gate went off", before, wholeBucket(t, fx.rel))
	if life, err := fx.st.AppLife(fx.acctID, fx.app); err != nil || life == nil || life.Trashed() {
		t.Fatalf("the app after the sweep: %+v %v", life, err)
	}
}

// signinUndeletable is an atomic store whose deletes fail while refuse is set.
type signinUndeletable struct {
	release.Store
	refuse bool
}

func (*signinUndeletable) AtomicConditionalPut() {}

func (s *signinUndeletable) Delete(ctx context.Context, key string) error {
	if s.refuse {
		return errors.New("store down")
	}
	return s.Store.Delete(ctx, key)
}

// TestSigninKeyLossOrdering (§5.2, "The secret, and key loss"): a finished
// gate, then a restart with the keys gone. The gate issues nothing from the
// first moment; its finisher is refused until the drain has stamped and
// published the cutoff; and what it then finishes is a new gid, with every
// old pass voided by the list that went out first.
func TestSigninKeyLossOrdering(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	fx.on(t)
	oldGID := fx.gateRow(t, fx.app)["gid"]
	alice := signinSubOf(t, fx.st, fx.acct, fx.member)
	iat := fx.clock.Now()
	fx.advance(t, time.Minute)
	if !signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, alice, iat) {
		t.Fatal("fixture: the old pass is not admitted")
	}
	fx.sql(t, `DELETE FROM signin_secret`)
	if err := fx.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	row := fx.gateRow(t, fx.app)
	if fx.issuable(t) || !fx.protected(t) || row["gid"] == oldGID || row["gen"] != int64(2) {
		t.Fatalf("after the keys were lost the row is %v", row)
	}
	if err := fx.finish(); !errors.Is(err, errSigninUnstamped) || fx.issuable(t) {
		t.Fatalf("the finisher before the drain = %v", err)
	}
	if err := fx.srv.signinDrainAccount(ctx, fx.acctID); err != nil {
		t.Fatal(err)
	}
	if signinEdgeAdmits(t, fx.rel, fx.pub, fx.clock.Now, fx.acct, alice, iat) {
		t.Fatal("an old pass is admitted after the cutoff went out")
	}
	if fx.issuable(t) {
		t.Fatal("issuable before the finisher ran")
	}
	if err := fx.finish(); err != nil || !fx.issuable(t) {
		t.Fatalf("the finisher after the drain = %v, %v", err, fx.gateRow(t, fx.app))
	}
	if rec := fx.stored(t); rec.SignIn == nil || rec.SignIn.GID != row["gid"] || rec.SignIn.Gen != 2 {
		t.Fatalf("the record carries %+v", rec.SignIn)
	}
	if l, _ := signinObject(t, fx.rel, fx.pub, fx.acct); !l.Cutoffs().Voids(alice, iat.Unix()) {
		t.Fatal("the finisher's list dropped the cutoff")
	}
}

// TestSigninFinishWorkerAfterDoor: the worker runs a row at once after the
// door that changed it, with no sweep between.
func TestSigninFinishWorkerAfterDoor(t *testing.T) {
	fx := newSigninSetFx(t)
	passes := useSigninPasses(t, "SigninFinish")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); fx.srv.RunClaimWorker(ctx, "SigninFinish") }()
	defer func() { cancel(); <-done }()
	signinAwait(t, passes, "the start-up sweep")
	fx.set(t)
	signinAfterPass(t, passes, "the set to finish", func() bool { return fx.issuable(t) })
	fx.clear(t)
	signinAfterPass(t, passes, "the clear to finish", func() bool { return !fx.protected(t) })
}

// TestSigninFinishRetriesSoon: a run that stopped for something that passes,
// the shape lock held by another door or a removal not stamped yet, is run
// again after signinFinishRetryAfter with no sweep and no wake.
func TestSigninFinishRetriesSoon(t *testing.T) {
	fx := newSigninSetFx(t)
	shorten(t, &signinFinishEvery, time.Hour)
	shorten(t, &signinFinishModePoll, 10*time.Millisecond)
	shorten(t, &signinFinishRetryAfter, 100*time.Millisecond)
	passes := useSigninPasses(t, "SigninFinish")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); fx.srv.RunClaimWorker(ctx, "SigninFinish") }()
	defer func() { cancel(); <-done }()
	signinAwait(t, passes, "the start-up sweep")

	// A door holds the shape lock as the first run comes to its finish.
	blocked := make(chan func(), 1)
	var once sync.Once
	useFinishStage(t, func(_, stage string) error {
		if stage == "finish" {
			once.Do(func() {
				_, unhold := fx.srv.holdSigninShape()
				blocked <- unhold
			})
		}
		return nil
	})
	fx.set(t)
	unhold := signinAwait(t, blocked, "the door to take the lock")
	signinAwait(t, passes, "the blocked run")
	if fx.issuable(t) {
		t.Fatal("the gate finished while a door held the shape lock")
	}
	unhold()
	signinAfterPass(t, passes, "the retry after the lock", func() bool { return fx.issuable(t) })
	fx.clear(t)
	signinAfterPass(t, passes, "the clear to finish", func() bool { return !fx.protected(t) })

	// A removal the drain has not stamped yet.
	fx.sql(t, `INSERT INTO signin_revocations (account_id, sqid, subject, removed_at) VALUES (?, ?, ?, 1)`, fx.acctID, fx.acct, strings.Repeat("ab", 32))
	fx.sql(t, `UPDATE signin_gates SET state = 'on', gen = gen + 1, gid = ?, announce_pending = 1`, strings.Repeat("cd", 16))
	fx.srv.wakeSigninFinish(fx.acctID, fx.app)
	signinAwait(t, passes, "the run before the stamp")
	if fx.issuable(t) {
		t.Fatal("the gate finished with a removal unstamped")
	}
	fx.sql(t, `UPDATE signin_revocations SET at = 1`)
	signinAfterPass(t, passes, "the retry after the stamp", func() bool { return fx.issuable(t) })
}

// TestSigninFinishRetryOnlyPassing: only a run that may pass on its own asks
// for an early retry; a cause, another mode's or the app's own, does not, and
// waits for the sweep. A row has one retry, taken once, and any run of the
// row stands in for it.
func TestSigninFinishRetryOnlyPassing(t *testing.T) {
	fx := newSigninSetFx(t)
	a := signinApp{fx.acctID, fx.app}
	run := func(what string, want bool) {
		t.Helper()
		if got := fx.srv.signinFinishRun(context.Background(), a); got != want {
			t.Errorf("%s: retried early %v, want %v; the row is %v", what, got, want, fx.gateRow(t, fx.app))
		}
	}
	fx.set(t)
	if err := fx.st.BeginMigration(Migration{OpID: "mi", Account: fx.acct, App: fx.app, Host: "x." + fx.appsDomain}); err != nil {
		t.Fatal(err)
	}
	run("pending work, a cause", false)
	run("the same cause again", false)
	fx.sql(t, `DELETE FROM record_migrations`)
	_, unhold := fx.srv.holdSigninShape()
	useFinishStage(t, func(_, stage string) error {
		if stage == "readback" {
			return errors.New("the bucket did not answer")
		}
		return nil
	})
	run("a failed read", true)
	useFinishStage(t, nil)
	run("the shape lock held", true)
	unhold()
	run("a run that passes", false)
	run("a finished row", false)

	f := &signinFinisher{s: fx.srv, slots: make(chan struct{}, 1), busy: map[signinApp]bool{}, retry: map[signinApp]time.Time{}}
	now := time.Now()
	f.retry[a] = now.Add(time.Second)
	if got := f.due(now); len(got) != 0 {
		t.Errorf("due early: %v", got)
	}
	if got := f.due(now.Add(time.Second)); !slices.Equal(got, []signinApp{a}) || len(f.due(now.Add(time.Hour))) != 0 {
		t.Errorf("due = %v, and then again", got)
	}
	f.retry[a] = now
	f.start(context.Background(), a, true)
	f.wg.Wait()
	if len(f.retry) != 0 {
		t.Errorf("a run of the row left its retry: %v", f.retry)
	}
}
