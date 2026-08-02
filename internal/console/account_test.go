package console

import (
	"testing"
	"time"
)

// Account ids are minted by the CONSOLE (not the registry, not the bucket
// listing order) so that identity survives a registry rebuild. Randomness is
// load-bearing twice over: it stops two boxes materializing different ids for
// the same account, and it makes sqids non-enumerable — you cannot walk
// bab, bac, bad to discover who else is on a deployment.
func TestNewAccountIDIsRandomAndNeverReserved(t *testing.T) {
	seen := map[int64]bool{}
	for i := 0; i < 200; i++ {
		id := NewAccountID()
		if id <= 1 {
			t.Fatalf("id %d collides with ops/zero", id)
		}
		if id > 1<<40 {
			t.Fatalf("id %d exceeds 40 bits", id)
		}
		if seen[id] {
			t.Fatalf("repeat within 200 draws: %d", id)
		}
		seen[id] = true
	}
}

func TestCreateAccountMakesOwner(t *testing.T) {
	st := openTestStore(t)
	if err := st.CreateAccount(42, "cdef", "Kass", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	role, _ := st.Role(42, "paul@keymail.dev")
	if role != "owner" {
		t.Errorf("creator role = %q, want owner", role)
	}
	if role, _ := st.Role(42, "someone@keymail.dev"); role != "" {
		t.Errorf("non-member role = %q, want empty", role)
	}
	accts, err := st.AccountsFor("paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(accts) != 1 || accts[0].Sqid != "cdef" || accts[0].Role != "owner" || accts[0].Name != "Kass" {
		t.Errorf("AccountsFor = %+v", accts)
	}
	if accts, _ := st.AccountsFor("someone@keymail.dev"); len(accts) != 0 {
		t.Errorf("a non-member sees accounts: %+v", accts)
	}
}

// Every account has at least one owner, always: the last one cannot be
// removed (transfer first). Otherwise an account becomes unadministrable —
// nobody left who can invite, rename, or delete it.
func TestLastOwnerCannotBeRemoved(t *testing.T) {
	st := openTestStore(t)
	if err := st.CreateAccount(42, "cdef", "Kass", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveMember(42, "paul@keymail.dev"); err == nil {
		t.Fatal("removing the last owner must fail")
	}
	// A member is not a second owner: demoting the only owner is the same
	// hole by another name.
	if err := st.AddMember(42, "kim@keymail.dev", "member", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveMember(42, "paul@keymail.dev"); err == nil {
		t.Fatal("a member does not make the owner removable")
	}
	if err := st.AddMember(42, "sam@keymail.dev", "owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveMember(42, "paul@keymail.dev"); err != nil {
		t.Fatalf("removable once a second owner exists: %v", err)
	}
}

func TestLastOwnerCannotBeDemoted(t *testing.T) {
	st := openTestStore(t)
	if err := st.CreateAccount(42, "cdef", "Kass", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMember(42, "paul@keymail.dev", "member", time.Now()); err == nil {
		t.Fatal("demoting the last owner must fail")
	}
	if role, _ := st.Role(42, "paul@keymail.dev"); role != "owner" {
		t.Errorf("refused demotion still changed the role: %q", role)
	}
}

func TestInviteSingleUseAndExpiring(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	if err := st.CreateAccount(42, "cdef", "Kass", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	tok, err := st.CreateInvite(42, "sam@keymail.dev", "paul@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AcceptInvite(tok, "wrong@keymail.dev", now); err == nil {
		t.Error("an invite must only be acceptable by its addressee")
	}
	if _, err := st.AcceptInvite(tok, "sam@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if role, _ := st.Role(42, "sam@keymail.dev"); role != "member" {
		t.Errorf("accepted invite role = %q, want member", role)
	}
	if _, err := st.AcceptInvite(tok, "sam@keymail.dev", now); err == nil {
		t.Error("invite must be single-use")
	}
	tok2, _ := st.CreateInvite(42, "kim@keymail.dev", "paul@keymail.dev", now)
	if _, err := st.AcceptInvite(tok2, "kim@keymail.dev", now.Add(8*24*time.Hour)); err == nil {
		t.Error("invite must expire after 7 days")
	}
}

func TestInvitesListedAndRevocable(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	if err := st.CreateAccount(42, "cdef", "Kass", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	tok, _ := st.CreateInvite(42, "sam@keymail.dev", "paul@keymail.dev", now)
	pending, err := st.PendingInvites(42)
	if err != nil || len(pending) != 1 || pending[0].Address != "sam@keymail.dev" {
		t.Fatalf("PendingInvites = %+v %v", pending, err)
	}
	if err := st.RevokeInvite(tok); err != nil {
		t.Fatal(err)
	}
	if pending, _ := st.PendingInvites(42); len(pending) != 0 {
		t.Errorf("revoked invite still pending: %+v", pending)
	}
	if _, err := st.AcceptInvite(tok, "sam@keymail.dev", now); err == nil {
		t.Error("a revoked invite must not be acceptable")
	}
}

func TestLastAccountRoundTrips(t *testing.T) {
	st := openTestStore(t)
	if err := st.CreateAccount(42, "cdef", "Kass", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	// No history yet is 0, not an error.
	if got, err := st.LastAccount("paul@keymail.dev"); err != nil || got != 0 {
		t.Fatalf("LastAccount before any visit = %d, %v; want 0, nil", got, err)
	}
	if err := st.SetLastAccount("paul@keymail.dev", 42); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.LastAccount("paul@keymail.dev"); got != 42 {
		t.Errorf("LastAccount = %d, want 42", got)
	}
	// It works for an address that has never signed in (the invite case).
	if err := st.SetLastAccount("newcomer@keymail.dev", 42); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.LastAccount("newcomer@keymail.dev"); got != 42 {
		t.Errorf("LastAccount(newcomer) = %d, want 42", got)
	}
}

// Account names are deliberately not unique — identity is the sqid — and
// AccountsFor must order deterministically (creation order) so "your first
// membership" is a stable answer.
func TestAccountsForOrdersByCreation(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	if err := st.CreateAccount(7, "cdef", "Blog", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(9, "cdeg", "Blog", "paul@keymail.dev", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	accts, _ := st.AccountsFor("paul@keymail.dev")
	if len(accts) != 2 || accts[0].Sqid != "cdef" || accts[1].Sqid != "cdeg" {
		t.Fatalf("AccountsFor = %+v, want cdef then cdeg", accts)
	}
}

func TestAccountBySqidAndAppOwnership(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	if err := st.CreateAccount(42, "cdef", "Kass", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	a, err := st.AccountBySqid("cdef")
	if err != nil || a == nil || a.ID != 42 || a.Name != "Kass" {
		t.Fatalf("AccountBySqid = %+v %v", a, err)
	}
	if a, err := st.AccountBySqid("nosuch"); err != nil || a != nil {
		t.Fatalf("AccountBySqid(absent) = %+v %v, want nil nil", a, err)
	}
	// Apps belong to an account now; the same name may exist in two.
	if created, err := st.CreateAppIn(42, "blog", "paul@keymail.dev", now); err != nil || !created {
		t.Fatalf("CreateAppIn = %v %v", created, err)
	}
	if created, err := st.CreateAppIn(42, "blog", "paul@keymail.dev", now); err != nil || created {
		t.Fatalf("second CreateAppIn in the same account = %v %v, want false nil", created, err)
	}
	if err := st.CreateAccount(43, "cdeg", "Other", "sam@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if created, err := st.CreateAppIn(43, "blog", "sam@keymail.dev", now); err != nil || !created {
		t.Fatalf("same app name in another account must be free: %v %v", created, err)
	}
	apps, err := st.AppsIn(42)
	if err != nil || len(apps) != 1 || apps[0] != "blog" {
		t.Fatalf("AppsIn(42) = %v %v", apps, err)
	}
}
