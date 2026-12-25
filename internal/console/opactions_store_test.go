package console

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func personAct(address string) OperatorAction {
	return OperatorAction{Kind: actionPerson, Address: address, Reason: "r", By: modOwner}
}

func openAct(t *testing.T, st *Store, a OperatorAction, now time.Time) int64 {
	t.Helper()
	id, err := st.OpenAction(context.Background(), a, nil, 0, now)
	if err != nil {
		t.Fatalf("open %+v: %v", a, err)
	}
	return id
}

// TestOperatorActionStore: one open action per target, an app's beside its
// account's, and a new one once the first is undone.
func TestOperatorActionStore(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx, st, now := context.Background(), fx.st, time.Now().Truncate(time.Second)
	acct := planAccount(t, fx, 501)
	other := planAccount(t, fx, 502)
	whole := OperatorAction{Kind: actionAccount, AccountID: acct.ID, Account: acct.Sqid, Reason: "r", Evidence: "e", By: modOwner}
	app := whole
	app.Kind, app.App = actionApp, "shop"

	first := openAct(t, st, whole, now)
	appID := openAct(t, st, app, now)
	openAct(t, st, OperatorAction{Kind: actionApp, AccountID: other.ID, Account: other.Sqid, App: "shop", Reason: "r", By: modOwner}, now)
	_, err := st.OpenAction(ctx, whole, nil, 0, now)
	var open *ActionOpenError
	if !errors.As(err, &open) || open.ID != first {
		t.Fatalf("second suspension = %v, want ActionOpenError naming %d", err, first)
	}
	got, err := st.OpenActionsFor(ctx, acct.ID)
	if err != nil || len(got) != 2 || got[0].ID != first || got[1].ID != appID || got[1].App != "shop" || got[0].Evidence != "e" || !got[0].At.Equal(now) {
		t.Fatalf("open actions = %+v, %v", got, err)
	}

	if err := st.UndoAction(ctx, first, "bea@example.com", "mistake", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := st.UndoAction(ctx, first, "bea@example.com", "again", now.Add(time.Hour)); !errors.Is(err, ErrActionUndone) {
		t.Errorf("a second undo = %v, want ErrActionUndone", err)
	}
	a, err := st.OperatorActionByID(ctx, first)
	if err != nil || a == nil || a.UndoneBy != "bea@example.com" || a.UndoneReason != "mistake" || !a.UndoneAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("undone action = %+v, %v", a, err)
	}
	if got, _ := st.OpenActionsFor(ctx, acct.ID); len(got) != 1 || got[0].ID != appID {
		t.Errorf("after the account is restored, open = %+v, want the app's alone", got)
	}
	if again := openAct(t, st, whole, now); again == first {
		t.Error("a new suspension reused the undone row")
	}
	if a, err := st.OperatorActionByID(ctx, 9999); a != nil || err != nil {
		t.Errorf("an unknown id = %+v, %v, want nil, nil", a, err)
	}
}

// TestOperatorActionLimit: every moderator's actions of all kinds count over
// 24 hours, restored ones too; a person's neither count nor are limited.
func TestOperatorActionLimit(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx, st, now := context.Background(), fx.st, time.Now().Truncate(time.Second)
	byAgent := func(a OperatorAction, cred string) OperatorAction { a.Credential = cred; return a }
	open := func(a OperatorAction, at time.Time) (int64, error) { return st.OpenAction(ctx, a, nil, 2, at) }

	for _, who := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		openAct(t, st, personAct(who), now)
	}
	id, err := open(byAgent(personAct("d@example.com"), "cred-1"), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UndoAction(ctx, id, modOwner, "r", now); err != nil {
		t.Fatal(err)
	}
	if _, err := open(byAgent(OperatorAction{Kind: actionApp, AccountID: 501, Account: "x", App: "shop", Reason: "r", By: modOwner}, "cred-2"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := open(byAgent(personAct("e@example.com"), "cred-1"), now.Add(24*time.Hour-time.Second)); !errors.Is(err, ErrActionLimit) {
		t.Errorf("a third in 24 hours = %v, want ErrActionLimit", err)
	}
	if _, err := open(byAgent(personAct("e@example.com"), "cred-1"), now.Add(24*time.Hour+time.Second)); err != nil {
		t.Errorf("after 24 hours = %v, want allowed", err)
	}
	if _, err := st.OpenAction(ctx, byAgent(personAct("f@example.com"), "cred-1"), nil, 0, now.Add(72*time.Hour)); !errors.Is(err, ErrActionLimit) {
		t.Errorf("limit 0 = %v, want ErrActionLimit", err)
	}

	later := now.Add(100 * time.Hour)
	var ok atomic.Int64
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			_, err := open(byAgent(personAct(string(rune('g'+i))+"@example.com"), "cred-1"), later)
			switch {
			case err == nil:
				ok.Add(1)
			case !errors.Is(err, ErrActionLimit):
				t.Errorf("concurrent open: %v", err)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 2 {
		t.Errorf("ten at once opened %d, want 2", ok.Load())
	}
}

// TestOperatorActionMailIsOneCommit: the action and its emails are written
// together or not at all.
func TestOperatorActionMailIsOneCommit(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx, st, now := context.Background(), fx.st, time.Now()
	rows := []operatorMailRow{{Kind: opMailOps, To: modOwner, State: opMailQueued}}
	id, err := st.OpenAction(ctx, personAct("a@example.com"), rows, 0, now)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.db.QueryRow(`SELECT count(*) FROM operator_mail WHERE action_id = ? AND address = ? AND state = 'queued'`, id, modOwner).Scan(&n); err != nil || n != 1 {
		t.Fatalf("queued rows = %d, %v, want 1", n, err)
	}
	if _, err := st.db.Exec(`DROP TABLE operator_mail`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenAction(ctx, personAct("b@example.com"), rows, 0, now); err == nil {
		t.Fatal("an action whose email could not be queued was opened")
	}
	if err := st.db.QueryRow(`SELECT count(*) FROM operator_actions WHERE target = 'b@example.com'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows left = %d, %v, want none", n, err)
	}
}
