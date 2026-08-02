package console

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// The manifest is where account identity LEAVES the console: the registry on
// every box materializes exactly what this writes, and never assigns anything
// of its own.
func TestWriteAccountManifestRoundTrips(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := WriteAccountManifest(ctx, s, 42, "cdef", "Kass", time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, "accounts/cdef/account.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		ID        int64  `json:"id"`
		Sqid      string `json:"sqid"`
		Name      string `json:"name"`
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != 42 || m.Sqid != "cdef" || m.Name != "Kass" || m.CreatedAt == "" {
		t.Errorf("manifest = %+v", m)
	}
	// Overwrite-safe: a rename must land, not lose to the CAS gate.
	if err := WriteAccountManifest(ctx, s, 42, "cdef", "Kassidy", time.Unix(1700000000, 0)); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	body, _, _ = s.Get(ctx, "accounts/cdef/account.json")
	json.Unmarshal(body, &m)
	if m.Name != "Kassidy" {
		t.Errorf("rewrite lost the rename: %+v", m)
	}
}

// The sqid a minted account carries must be the frozen encoder over its id —
// nothing else, ever, or a platform domain stops resolving to its account.
func TestMintedSqidIsTheFrozenEncoding(t *testing.T) {
	for i := 0; i < 50; i++ {
		id := NewAccountID()
		if got := domains.Sqid(id); got != domains.Sqid(id) || got == "" {
			t.Fatalf("Sqid(%d) unstable/empty: %q", id, got)
		}
	}
	if got := domains.Sqid(1); got != release.OpsAccount {
		t.Fatalf("ops sqid = %q, want %q — the frozen encoding moved", got, release.OpsAccount)
	}
}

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

// A per-app grant was never deployment-wide authority. ops contains console,
// platform-site and status, so backfilling every grant holder as an OWNER of
// it would hand whoever once shipped one app the right to invite people into
// the account that runs the platform itself. App-grant holders land as
// members; the operator flag — which IS deployment-wide authority — is what
// makes an owner.
func TestBackfillGrantsAreMembersOperatorsAreOwners(t *testing.T) {
	st := openTestStore(t)
	if err := st.Grant("dev@keymail.dev", "kass"); err != nil {
		t.Fatal(err)
	}
	if err := st.Grant("ops@keymail.dev", "console"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetOperator("ops@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	if err := st.BackfillOpsMemberships(time.Now()); err != nil {
		t.Fatal(err)
	}
	if role, _ := st.Role(OpsAccountID, "dev@keymail.dev"); role != RoleMember {
		t.Errorf("app-grant holder role = %q, want member", role)
	}
	if role, _ := st.Role(OpsAccountID, "ops@keymail.dev"); role != RoleOwner {
		t.Errorf("operator role = %q, want owner", role)
	}
	// Both still have their apps — the demotion is of authority, not access.
	apps, _ := st.AppsIn(OpsAccountID)
	if len(apps) != 2 {
		t.Errorf("AppsIn(ops) = %v, want both apps claimed", apps)
	}
	// Idempotent, and it must not DEMOTE an owner on a later run.
	if err := st.BackfillOpsMemberships(time.Now()); err != nil {
		t.Fatal(err)
	}
	if role, _ := st.Role(OpsAccountID, "ops@keymail.dev"); role != RoleOwner {
		t.Errorf("second backfill demoted the operator to %q", role)
	}
}

// ops must never end up with nobody who can administer it. With grants but no
// operator, the earliest grant holder is promoted — loudly, because it is a
// fallback, not the rule.
func TestBackfillPromotesAnOwnerWhenThereWouldBeNone(t *testing.T) {
	st := openTestStore(t)
	base := time.Unix(1700000000, 0)
	if err := st.GrantAt("second@keymail.dev", "b", base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantAt("first@keymail.dev", "a", base); err != nil {
		t.Fatal(err)
	}
	if err := st.BackfillOpsMemberships(time.Now()); err != nil {
		t.Fatal(err)
	}
	if role, _ := st.Role(OpsAccountID, "first@keymail.dev"); role != RoleOwner {
		t.Errorf("earliest grant holder role = %q, want owner (nobody else could administer ops)", role)
	}
	if role, _ := st.Role(OpsAccountID, "second@keymail.dev"); role != RoleMember {
		t.Errorf("later grant holder role = %q, want member", role)
	}
}

// A deployment with no grants at all and no operator gets an ops account with
// no members — which is correct: there is nobody to make an owner, and
// inventing one would be worse than an empty account the first operator
// claims.
func TestBackfillLeavesOpsEmptyWhenThereIsNobody(t *testing.T) {
	st := openTestStore(t)
	if err := st.BackfillOpsMemberships(time.Now()); err != nil {
		t.Fatal(err)
	}
	members, err := st.Members(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 0 {
		t.Errorf("Members(ops) = %+v, want none", members)
	}
}

// The console half of `carlos accounts migrate`: the app→account row moves,
// and re-running is a no-op rather than an error — an operator who is not
// sure whether the move landed must be able to just run it again.
func TestMoveAppBetweenAccounts(t *testing.T) {
	st := openTestStore(t)
	now := time.Now()
	if err := st.CreateAccount(OpsAccountID, opsSqid, "ops", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(42, "cdef", "Kass", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAppIn(OpsAccountID, "kass", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}

	if got, err := st.AppAccounts("kass"); err != nil || len(got) != 1 || got[0] != OpsAccountID {
		t.Fatalf("AppAccounts = %v %v, want [1]", got, err)
	}
	if err := st.MoveApp("kass", OpsAccountID, 42); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.AppAccounts("kass"); len(got) != 1 || got[0] != 42 {
		t.Fatalf("after move AppAccounts = %v, want [42]", got)
	}
	if apps, _ := st.AppsIn(OpsAccountID); len(apps) != 0 {
		t.Errorf("app still in the source account: %v", apps)
	}
	// Idempotent: the row is already where it was asked to go.
	if err := st.MoveApp("kass", OpsAccountID, 42); err != nil {
		t.Fatalf("re-running the move must be a no-op: %v", err)
	}
	if got, _ := st.AppAccounts("kass"); len(got) != 1 || got[0] != 42 {
		t.Fatalf("re-run changed things: %v", got)
	}
	// Moving onto a name the destination already holds is refused, not
	// silently merged: two different apps would become one row.
	if _, err := st.CreateAppIn(OpsAccountID, "kass", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := st.MoveApp("kass", OpsAccountID, 42); err == nil {
		t.Error("moving onto an existing name must fail")
	}
	if got, _ := st.AppAccounts("kass"); len(got) != 2 {
		t.Errorf("refused move lost a row: %v", got)
	}
	// The app's other rows are untouched by a move of one of them.
	if got, err := st.AppAccounts("nosuchapp"); err != nil || len(got) != 0 {
		t.Errorf("AppAccounts(absent) = %v %v, want empty nil", got, err)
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
