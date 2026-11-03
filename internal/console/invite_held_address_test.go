package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func addInviteHeldMethod(t *testing.T, st *Store, kind string, now time.Time) {
	t.Helper()
	if _, err := st.EnsureUser("person@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO sign_in_methods (kind, subject, address, added_at)
VALUES (?, ?, ?, ?)`, kind, "alias@example.test", "person@example.test", now.Unix()); err != nil {
		t.Fatal(err)
	}
}

func wantInviteRole(t *testing.T, st *Store, accountID int64, address, want string) {
	t.Helper()
	if role, err := st.Role(accountID, address); err != nil || role != want {
		t.Fatalf("Role(%d, %q) = %q, %v; want %q", accountID, address, role, err, want)
	}
}

func TestInviteAcceptedByHeldAddress(t *testing.T) {
	for _, kind := range []string{MethodEmail, MethodKeymail} {
		t.Run(kind, func(t *testing.T) {
			st := openTestStore(t)
			now := time.Now()
			addInviteHeldMethod(t, st, kind, now)
			if err := st.CreateAccount(42, "cdef", "A", "owner@example.test", now); err != nil {
				t.Fatal(err)
			}
			token, err := st.CreateInvite(42, "alias@example.test", "owner@example.test", now)
			if err != nil {
				t.Fatal(err)
			}
			if inv, err := st.PendingInviteFor(token, "person@example.test", now); err != nil || inv.AccountID != 42 || inv.Address != "alias@example.test" {
				t.Errorf("PendingInviteFor = %+v, %v", inv, err)
			}
			if id, err := st.AcceptInvite(token, "person@example.test", now); err != nil || id != 42 {
				t.Fatalf("AcceptInvite = %d, %v; want 42, nil", id, err)
			}
			wantInviteRole(t, st, 42, "person@example.test", RoleMember)
			wantInviteRole(t, st, 42, "alias@example.test", "")
			if _, err := st.PendingInviteFor(token, "person@example.test", now); err == nil {
				t.Error("accepted invite still available for confirmation")
			}
			if _, err := st.AcceptInvite(token, "person@example.test", now); err == nil {
				t.Error("accepted invite worked twice")
			}
		})
	}
}

func TestInviteRefusedForUnheldAddress(t *testing.T) {
	for _, tc := range []struct {
		name, kind, person string
		removed            bool
	}{
		{"stranger", MethodEmail, "stranger@example.test", false},
		{"provider", "google", "person@example.test", false},
		{"removed-email", MethodEmail, "person@example.test", true},
		{"removed-keymail", MethodKeymail, "person@example.test", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := openTestStore(t)
			now := time.Now()
			addInviteHeldMethod(t, st, tc.kind, now)
			if tc.removed {
				if _, err := st.db.Exec(`UPDATE sign_in_methods SET removed_at = ?`, now.Unix()); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.CreateAccount(42, "cdef", "A", "owner@example.test", now); err != nil {
				t.Fatal(err)
			}
			token, err := st.CreateInvite(42, "alias@example.test", "owner@example.test", now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.PendingInviteFor(token, tc.person, now); err == nil || err.Error() != "console: that invite cannot be used by "+tc.person {
				t.Errorf("PendingInviteFor refusal = %v", err)
			}
			if _, err := st.AcceptInvite(token, tc.person, now); err == nil {
				t.Error("unheld address accepted")
			}
			wantInviteRole(t, st, 42, tc.person, "")
			wantInviteRole(t, st, 42, "alias@example.test", "")
			if _, ok := st.PendingInviteAddress(token, now); !ok {
				t.Error("refused invite was consumed")
			}
		})
	}
}

func TestInviteHeldAddressRecheckedAtAccept(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	addInviteHeldMethod(t, st, MethodEmail, now)
	if err := st.CreateAccount(42, "cdef", "A", "owner@example.test", now); err != nil {
		t.Fatal(err)
	}
	token, err := st.CreateInvite(42, "alias@example.test", "owner@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PendingInviteFor(token, "person@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE sign_in_methods SET removed_at = ?`, now.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AcceptInvite(token, "person@example.test", now); err == nil {
		t.Error("accept trusted the earlier address check")
	}
	wantInviteRole(t, st, 42, "person@example.test", "")
	wantInviteRole(t, st, 42, "alias@example.test", "")
	if _, ok := st.PendingInviteAddress(token, now); !ok {
		t.Error("refused invite was consumed")
	}
}

func TestInviteHeldAddressEndToEnd(t *testing.T) {
	fx, mail := newEmailFixture(t, true)
	now := time.Now()
	addInviteHeldMethod(t, fx.st, MethodEmail, now)
	accountID := testAccountID()
	if err := fx.st.CreateAccount(accountID, "cdef", "A", "owner@example.test", now); err != nil {
		t.Fatal(err)
	}
	token, err := fx.st.CreateInvite(accountID, "alias@example.test", "owner@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	next := "/invite/" + token
	c := newBrowser(t)
	if status, _, body := get(t, c, fx.ts.URL+next); status != http.StatusOK || !strings.Contains(body, `value="alias@example.test"`) {
		t.Fatalf("signed-out invite = %d, missing alias prefill", status)
	}
	lookupAnswers(fx, "alias@example.test", http.StatusNotFound)
	code, _ := askSignin(t, fx, mail, c, "alias@example.test", next)
	if status, loc, _ := postCode(t, fx, c, code); status != http.StatusSeeOther || loc != next {
		t.Fatalf("sign-in = %d -> %q; want 303 -> %q", status, loc, next)
	}
	raw := emailSession(t, fx, c, "person@example.test")
	if status, _, body := get(t, c, fx.ts.URL+next); status != http.StatusOK || !strings.Contains(body, `action="`+next+`"`) {
		t.Fatalf("invite page = %d, missing confirm form", status)
	}
	wantInviteRole(t, fx.st, accountID, "person@example.test", "")
	if status, _, _ := postForm(t, c, fx.ts.URL+next, url.Values{}); status != http.StatusForbidden {
		t.Fatalf("accept without CSRF = %d; want 403", status)
	}
	wantInviteRole(t, fx.st, accountID, "person@example.test", "")
	if status, loc, _ := postForm(t, c, fx.ts.URL+next, url.Values{"csrf": {raw}}); status != http.StatusSeeOther || loc != "/a/cdef/" {
		t.Fatalf("accept = %d -> %q; want 303 -> /a/cdef/", status, loc)
	}
	wantInviteRole(t, fx.st, accountID, "person@example.test", RoleMember)
	wantInviteRole(t, fx.st, accountID, "alias@example.test", "")
	if id, err := fx.st.LastAccount("person@example.test"); err != nil || id != accountID {
		t.Fatalf("LastAccount = %d, %v; want %d", id, err, accountID)
	}
	if status, _, _ := get(t, c, fx.ts.URL+"/a/cdef/"); status != http.StatusOK {
		t.Fatalf("joined account = %d; want 200", status)
	}
}

func TestInviteSeatPathHeldAddress(t *testing.T) {
	o := newSeatsFixture(t, 10, 10)
	now := time.Now()
	addInviteHeldMethod(t, o.st, MethodEmail, now)
	token := o.authorisedInvite(t, "alias@example.test")
	out, err := o.srv.admitMember(context.Background(), o.acct, token, "person@example.test", now)
	if err != nil || out != admitJoined {
		t.Fatalf("admitMember = %v, %v; want joined", out, err)
	}
	wantInviteRole(t, o.st, o.acct.ID, "person@example.test", RoleMember)
	wantInviteRole(t, o.st, o.acct.ID, "alias@example.test", "")
	if o.members(t) != 11 || o.seatQty(t) != 11 {
		t.Fatalf("members %d seats %d; want 11 and 11", o.members(t), o.seatQty(t))
	}
	op := o.lastOp(t)
	if op.Kind != opSeat || op.State != opApplied || op.InviteToken != token || op.AuthorisedBy != token ||
		op.StartQuantity == nil || *op.StartQuantity != 10 || changeBodyOf(t, op.Prepared).Proration != billing.ProrateNow {
		t.Fatalf("seat op = %+v", op)
	}
	if a := o.authorisation(t, token); a == nil || a.ConsumedAt.IsZero() {
		t.Fatalf("authorisation not consumed: %+v", a)
	}
	if b := o.billingRow(t); b.PaidSeats != 11 || b.Seats != 11 {
		t.Fatalf("billing row seats %d paid %d; want 11 and 11", b.Seats, b.PaidSeats)
	}
	if o.pendingInvite(t, token) {
		t.Fatal("joined invite still pending")
	}
	o.reset()
	second := o.authorisedInvite(t, "alias@example.test")
	if out, err := o.srv.admitMember(context.Background(), o.acct, second, "person@example.test", now); err != nil || out != admitJoined {
		t.Fatalf("existing member accept = %v, %v; want joined", out, err)
	}
	if o.members(t) != 11 || o.seatQty(t) != 11 || o.counts()["Send"] != 0 {
		t.Fatalf("existing member changed seats: members %d seats %d calls %v", o.members(t), o.seatQty(t), o.counts())
	}
	if a := o.authorisation(t, second); a == nil || !a.ConsumedAt.IsZero() {
		t.Fatalf("existing member consumed a seat authorisation: %+v", a)
	}
}
