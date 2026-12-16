package console

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"
)

// Set's one deadline covers its waits as well as its bucket calls (#852,
// spec §4, rulings R16 and R17; branch review P2 #3): a concurrent
// publication holding signinFloorMu, an app operation holding the app lock
// through the touch, and an occupied SQL connection under the flags read
// each end at the deadline instead of keeping set waiting.

// awaitSet waits for a set a little past its shortened deadline; on a set
// still waiting it frees what the test holds and fails.
func awaitSet(t *testing.T, ch <-chan setAnswer, free func()) setAnswer {
	t.Helper()
	select {
	case got := <-ch:
		free()
		return got
	case <-time.After(signinSetWithin + 5*time.Second):
		free()
		<-ch
		t.Fatalf("set was still waiting %v after its deadline", 5*time.Second)
		panic("unreachable")
	}
}

func TestSigninSetDeadlineCoversTheFloorLock(t *testing.T) {
	fx := newSigninSetFx(t)
	shorten(t, &signinSetWithin, 2*time.Second)
	st := fx.srv.signinShape()

	// Step 3's floor hold, with a publication holding the lock.
	st.floorMu.Lock()
	fx.wantDeadline(t, awaitSet(t, fx.setAsync(t), st.floorMu.Unlock))

	// The early judgement's floor hold (the wait still to start).
	undo := fx.rawRecord(t, func(m map[string]any) { delete(m, "gate_since"); delete(m, "gate_index_gen") })
	defer undo()
	st.floorMu.Lock()
	fx.wantDeadline(t, awaitSet(t, fx.setAsync(t), st.floorMu.Unlock))
}

func TestSigninSetDeadlineCoversTheTouchAppLock(t *testing.T) {
	fx := newSigninSetFx(t)
	shorten(t, &signinSetWithin, 2*time.Second)
	undo := fx.rawRecord(t, func(m map[string]any) { delete(m, "gate_since"); delete(m, "gate_index_gen") })
	defer undo()
	unlock := fx.srv.lockApp(fx.acct, fx.app)
	fx.wantDeadline(t, awaitSet(t, fx.setAsync(t), unlock))
	fx.wantLocksFree(t, "a touch past the deadline")
}

func TestSigninSetDeadlineCoversTheFlagsRead(t *testing.T) {
	fx := newSigninSetFx(t)
	acct, err := fx.st.AccountBySqid(fx.acct)
	if err != nil || acct == nil {
		t.Fatalf("account: %v", err)
	}
	// The store's one connection, taken by someone else.
	tx, err := fx.st.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan *signinRefusal, 1)
	go func() {
		_, ref := fx.srv.signinSetCheck(ctx, acct, fx.app)
		done <- ref
	}()
	select {
	case ref := <-done:
		tx.Rollback()
		if ref == nil || ref.Status != 503 {
			t.Fatalf("the checks with no connection = %+v, want a 503", ref)
		}
	case <-time.After(7 * time.Second):
		tx.Rollback()
		<-done
		t.Fatal("the checks were still waiting for a connection after their deadline")
	}
}

func TestSigninSetDeadlineCoversTheTouchShapeLock(t *testing.T) {
	fx := newSigninSetFx(t)
	shorten(t, &signinSetWithin, 2*time.Second)
	undo := fx.rawRecord(t, func(m map[string]any) { delete(m, "gate_since"); delete(m, "gate_index_gen") })
	defer undo()
	// An exclusive holder (a finisher or another set) keeps the touch's
	// shared hold waiting.
	_, release, ok := fx.srv.trySigninShapeExclusive()
	if !ok {
		t.Fatal("fixture: the shape lock is busy")
	}
	fx.wantDeadline(t, awaitSet(t, fx.setAsync(t), release))
	fx.wantLocksFree(t, "a touch's shape wait past the deadline")
}

func TestSigninSetDeadlineCoversTheDemoClaimLookup(t *testing.T) {
	fx := newSigninSetFx(t)
	shorten(t, &signinSetWithin, 2*time.Second)
	undo := fx.rawRecord(t, func(m map[string]any) { delete(m, "gate_since"); delete(m, "gate_index_gen") })
	defer undo()
	// The moment the touch holds the app lock, before its demo-claim
	// check reads the account, someone else takes the store's one
	// connection.
	var once sync.Once
	var tx *sql.Tx
	taken := make(chan struct{})
	key := fx.acct + "/" + fx.app
	hook := func(kind, k, event string) {
		if kind == "app" && k == key && event == lockHeld {
			once.Do(func() {
				var err error
				if tx, err = fx.st.db.BeginTx(context.Background(), nil); err != nil {
					t.Error(err)
				}
				close(taken)
			})
		}
	}
	old := lifetimeLockHook.Swap(&hook)
	defer lifetimeLockHook.Store(old)
	free := func() {
		lifetimeLockHook.Store(old)
		select {
		case <-taken:
			if tx != nil {
				tx.Rollback()
			}
		default:
		}
	}
	got := awaitSet(t, fx.setAsync(t), free)
	select {
	case <-taken:
	default:
		t.Fatal("fixture: the touch never held the app lock")
	}
	fx.wantDeadline(t, got)
}
