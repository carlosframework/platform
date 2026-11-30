package main_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/release"
)

// `console member` is the box-side membership tool, and it exists because
// there was none. Authorization is "member of the account AND the account has
// the app", so a membership is access to EVERY app in the account — on the
// flagship, a backfilled membership handed someone who held one grant for a
// toy app the right to promote and roll back kass, keymail and the console
// itself. Removing it took hand-edited SQL, because grant/revoke only ever
// spoke the pre-accounts language. This verb is the missing half.
func TestMemberVerb(t *testing.T) {
	bin := buildConsole(t)
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)

	// Two accounts: ops with two owners (so one can be removed), and a
	// single-owner account to prove the last-owner guard.
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.CreateAccount(console.OpsAccountID, "bab", "ops", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(42, "cdef", "Kass", "solo@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// -list shows who is in an account and with what role.
	out, err := run("member", "-list", "bab")
	if err != nil {
		t.Fatalf("member -list: %v\n%s", err, out)
	}
	if !strings.Contains(out, "paul@keymail.dev") || !strings.Contains(out, "owner") {
		t.Errorf("member -list does not show the owner: %s", out)
	}

	// -add defaults to member: the safe role. An owner is a deliberate flag.
	if out, err := run("member", "-add", "dev@keymail.dev", "bab"); err != nil {
		t.Fatalf("member -add: %v\n%s", err, out)
	} else if !strings.Contains(out, "member") {
		t.Errorf("member -add does not report the role it used: %s", out)
	}
	if role := roleOf(t, dbPath, console.OpsAccountID, "dev@keymail.dev"); role != console.RoleMember {
		t.Fatalf("role after -add = %q, want member", role)
	}

	// Idempotent, and it SAYS so — an operator repeating a command must be
	// able to tell "already done" from "just done".
	out, err = run("member", "-add", "dev@keymail.dev", "bab")
	if err != nil {
		t.Fatalf("re-adding must be a no-op: %v\n%s", err, out)
	}
	if !strings.Contains(out, "already") {
		t.Errorf("re-add output does not say it was already done: %s", out)
	}

	// Adding an existing member with a different role RE-ROLES them, and says
	// that is what happened rather than silently doing nothing.
	out, err = run("member", "-add", "dev@keymail.dev", "bab", "-role", "owner")
	if err != nil {
		t.Fatalf("re-role: %v\n%s", err, out)
	}
	if !strings.Contains(out, "owner") || strings.Contains(out, "already") {
		t.Errorf("re-role output does not report the change: %s", out)
	}
	if role := roleOf(t, dbPath, console.OpsAccountID, "dev@keymail.dev"); role != console.RoleOwner {
		t.Fatalf("role after re-role = %q, want owner", role)
	}

	// The removal the flagship needed and did not have.
	if out, err := run("member", "-remove", "dev@keymail.dev", "bab"); err != nil {
		t.Fatalf("member -remove: %v\n%s", err, out)
	}
	if role := roleOf(t, dbPath, console.OpsAccountID, "dev@keymail.dev"); role != "" {
		t.Fatalf("role after -remove = %q, want none", role)
	}

	// Removing a non-member is a no-op that says so, not an error: the
	// operator's intent ("they must not be in this account") is satisfied.
	out, err = run("member", "-remove", "dev@keymail.dev", "bab")
	if err != nil {
		t.Fatalf("removing a non-member must not fail: %v\n%s", err, out)
	}
	if !strings.Contains(out, "not a member") {
		t.Errorf("no-op removal does not say why: %s", out)
	}
}

// An account with nobody who can administer it is unrecoverable: no one left
// to invite, rename or delete. The store guard already refuses it; the verb's
// job is to surface that refusal instead of swallowing it.
func TestMemberVerbRefusesToStrandAnAccount(t *testing.T) {
	bin := buildConsole(t)
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)

	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(42, "cdef", "Kass", "solo@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()

	out, err := run("member", "-remove", "solo@keymail.dev", "cdef")
	if err == nil {
		t.Errorf("removing the last owner succeeded: %s", out)
	}
	if !strings.Contains(out, "last owner") {
		t.Errorf("refusal does not explain itself: %s", out)
	}
	out, err = run("member", "-add", "solo@keymail.dev", "cdef", "-role", "member")
	if err == nil {
		t.Errorf("demoting the last owner succeeded: %s", out)
	}
	if !strings.Contains(out, "last owner") {
		t.Errorf("demotion refusal does not explain itself: %s", out)
	}
	if role := roleOf(t, dbPath, 42, "solo@keymail.dev"); role != console.RoleOwner {
		t.Errorf("the last owner survived as %q, want owner", role)
	}
}

// Addresses are case-insensitive identities, but the memberships primary key
// is literal text with no COLLATE NOCASE — so an unnormalized address here
// writes a row nobody's session can ever match, while the verb cheerfully
// reports success. That is the worst failure available to a tool whose entire
// job is repairing authorization: the operator walks away believing access was
// restored.
func TestMemberVerbNormalizesTheAddress(t *testing.T) {
	bin := buildConsole(t)
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)

	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(console.OpsAccountID, "bab", "ops", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()

	if out, err := run("member", "-add", "  James@Keymail.dev ", "bab", "-role", "owner"); err != nil {
		t.Fatalf("member -add: %v\n%s", err, out)
	}
	// The address the real session presents is the lowercase one.
	if role := roleOf(t, dbPath, console.OpsAccountID, "james@keymail.dev"); role != console.RoleOwner {
		t.Fatalf("role for the lowercase address = %q, want owner — the row is unreachable", role)
	}
	// And it is ONE row, not two: the mixed-case form resolves to the same
	// membership, so re-adding it is the no-op it looks like.
	out, err := run("member", "-add", "JAMES@keymail.dev", "bab", "-role", "owner")
	if err != nil {
		t.Fatalf("re-add in another case: %v\n%s", err, out)
	}
	if !strings.Contains(out, "already") {
		t.Errorf("a case variant created a second membership: %s", out)
	}
	if out, _ := run("member", "-list", "bab"); strings.Contains(out, "James@Keymail.dev") ||
		strings.Contains(out, "JAMES@keymail.dev") {
		t.Errorf("member list shows an unnormalized address: %s", out)
	}
	// Removal takes the address exactly as stored (H4-M11): the row the
	// verb wrote is james@keymail.dev, so that is the one it removes. A typed
	// variant names a different principal and removes nothing.
	if out, err := run("member", "-remove", "James@Keymail.dev", "bab"); err != nil {
		t.Fatalf("member -remove (variant): %v\n%s", err, out)
	}
	if role := roleOf(t, dbPath, console.OpsAccountID, "james@keymail.dev"); role != console.RoleOwner {
		t.Errorf("role after a case-variant removal = %q, want owner untouched", role)
	}
	if out, err := run("member", "-remove", "james@keymail.dev", "bab"); err != nil {
		t.Fatalf("member -remove: %v\n%s", err, out)
	}
	if role := roleOf(t, dbPath, console.OpsAccountID, "james@keymail.dev"); role != "" {
		t.Errorf("role after removal = %q, want none", role)
	}
}

// The second way an unnormalized address breaks things: a case-typo'd
// duplicate would count as a second owner, so the last-owner guard would let
// the only owner anybody can sign in as be removed while reporting that
// another remains. Normalizing collapses the duplicate and the invariant holds.
func TestMemberVerbCaseVariantCannotFakeASecondOwner(t *testing.T) {
	bin := buildConsole(t)
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)

	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(42, "cdef", "Kass", "solo@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()

	if out, err := run("member", "-add", "Solo@Keymail.dev", "cdef", "-role", "owner"); err != nil {
		t.Fatalf("member -add: %v\n%s", err, out)
	}
	members := membersOf(t, dbPath, 42)
	if len(members) != 1 {
		t.Fatalf("account has %d members, want 1 — a case variant became a second owner: %+v",
			len(members), members)
	}
	out, err := run("member", "-remove", "solo@keymail.dev", "cdef")
	if err == nil {
		t.Fatalf("removed the only functionally reachable owner: %s", out)
	}
	if !strings.Contains(out, "last owner") {
		t.Errorf("refusal does not explain itself: %s", out)
	}
}

// A typo must name what it looked for, not just fail. These commands get run
// at 2am against a production box.
func TestMemberVerbRejectsBadArguments(t *testing.T) {
	bin := buildConsole(t)
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)

	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(console.OpsAccountID, "bab", "ops", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()

	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"unknown account", []string{"member", "-add", "dev@keymail.dev", "nosuch"},
			[]string{"nosuch", "accounts/nosuch/account.json", "carlos accounts create"}},
		{"malformed address", []string{"member", "-add", "dev", "bab"},
			[]string{"dev", "@"}},
		// H4-M11: a Kelvin-sign address is refused, never lower-cased into
		// the ASCII identity kim@keymail.dev.
		{"non-ASCII address", []string{"member", "-add", "\u212aim@keymail.dev", "bab"},
			[]string{"not a keymail address"}},
		{"unknown role", []string{"member", "-add", "dev@keymail.dev", "bab", "-role", "admin"},
			[]string{"admin", "owner", "member"}},
		{"no mode", []string{"member", "dev@keymail.dev", "bab"},
			[]string{"-add", "-remove", "-list"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := run(tc.args...)
			if err == nil {
				t.Fatalf("%v succeeded: %s", tc.args, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("error does not mention %q: %s", want, out)
				}
			}
		})
	}
}

// `carlos accounts create` mints an account into the BUCKET and the registry
// and never opens the console database. Before materialization, `console
// member -add` refused that sqid — on the same box that had just created it.
func TestMemberVerbAdministersABucketOnlyAccount(t *testing.T) {
	bin := buildConsole(t)
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "console.db")
	bucket := filepath.Join(tmp, "bucket")
	run := runner(t, bin, "CONSOLE_DB="+dbPath, "CARLOS_DEPLOYMENT_DIR="+bucket)

	// Exactly what `carlos accounts create` leaves behind: a manifest, and
	// nothing at all in the console's database.
	const id = int64(42)
	sqid := domains.Sqid(id)
	rel := release.NewDirStore(bucket)
	if err := console.WriteAccountManifest(t.Context(), rel, id, sqid, "Kass", time.Now()); err != nil {
		t.Fatal(err)
	}

	out, err := run("member", "-add", "paul@keymail.dev", sqid, "-role", "owner")
	if err != nil {
		t.Fatalf("member -add on a bucket-only account: %v\n%s", err, out)
	}
	if role := roleOf(t, dbPath, id, "paul@keymail.dev"); role != console.RoleOwner {
		t.Fatalf("role = %q, want owner", role)
	}
	// The id came from the manifest, not from a fresh mint: an invented id
	// would put the account at a different sqid and re-home everything it owns.
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	acct, err := st.AccountBySqid(sqid)
	if err != nil || acct == nil || acct.ID != id || acct.Name != "Kass" {
		t.Fatalf("materialized account = %+v (%v), want id %d named Kass", acct, err, id)
	}
}

func membersOf(t *testing.T, dbPath string, accountID int64) []console.Account {
	t.Helper()
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	members, err := st.Members(accountID)
	if err != nil {
		t.Fatal(err)
	}
	return members
}

func roleOf(t *testing.T, dbPath string, accountID int64, address string) string {
	t.Helper()
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	role, err := st.Role(accountID, address)
	if err != nil {
		t.Fatal(err)
	}
	return role
}

// A box-side removal on a Teams account removes the person and moves
// nothing on the plan row: no plan's limits follow its people (#1033), so
// there is no revision to republish and no lapse.
func TestCLIMembershipTransition(t *testing.T) {
	bin := buildConsole(t)
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "console.db")
	catalog, err := filepath.Abs("../../internal/plans/testdata/example-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	run := runner(t, bin, "CONSOLE_DB="+dbPath, "CARLOS_PLAN_CATALOG="+catalog)

	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := st.CreateAccount(42, "cdef", "Kass", "solo@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 13; i++ {
		if err := st.AddMember(42, fmt.Sprintf("m%d@keymail.dev", i), console.RoleMember, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SetAccountPlan(42, "community", nil, console.PlanSourceOperator, nil, "r", "ops@example.com", now); err != nil {
		t.Fatal(err)
	}
	before, err := st.AccountPlan(42)
	if err != nil || before == nil {
		t.Fatalf("plan row: %+v, %v", before, err)
	}
	st.Close()

	if out, err := run("member", "-remove", "m0@keymail.dev", "cdef"); err != nil {
		t.Fatalf("member -remove: %v\n%s", err, out)
	}
	st, err = console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	after, err := st.AccountPlan(42)
	if err != nil || after == nil {
		t.Fatalf("plan row: %+v, %v", after, err)
	}
	if after.Revision != before.Revision {
		t.Fatalf("revision %d -> %d, want unchanged", before.Revision, after.Revision)
	}
	if !after.LapseSince.IsZero() {
		t.Fatal("14 -> 13 people on Teams started a lapse")
	}
	if n, err := st.MemberCount(42); err != nil || n != 13 {
		t.Fatalf("members = %d, %v; want 13", n, err)
	}
}

// `console member` loads no catalog and takes no lock, yet it materializes
// accounts. A manifest a CLI mint published after the console's start,
// created before the launch sponsorship's cutoff, still arrives with its
// sponsored row: the rule is in the database (internal/console
// plansponsor.go), and the verb's insert applies it (Astra R2 finding 1).
func TestMemberVerbMaterializesALateAccountSponsored(t *testing.T) {
	bin := buildConsole(t)
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "console.db")
	bucket := filepath.Join(tmp, "bucket")
	run := runner(t, bin, "CONSOLE_DB="+dbPath, "CARLOS_DEPLOYMENT_DIR="+bucket, "CARLOS_PLAN_CATALOG=")

	// The console's start: the catalog's rule recorded on the database.
	cutoff := time.Now().Add(-time.Hour).Truncate(time.Second)
	b, err := os.ReadFile("../../internal/plans/testdata/example-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := plans.ParseCatalog([]byte(strings.Replace(string(b), `"default_plan": "free",`,
		`"default_plan": "free", "sponsor_accounts_before": "`+cutoff.UTC().Format(time.RFC3339)+`",`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := console.SettleLaunchSponsorship(st, cat, time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// Then a manifest created before the cutoff lands in the bucket.
	const id = int64(42)
	sqid := domains.Sqid(id)
	if err := console.WriteAccountManifest(t.Context(), release.NewDirStore(bucket), id, sqid, "Late", cutoff.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if out, err := run("member", "-add", "paul@keymail.dev", sqid, "-role", "owner"); err != nil {
		t.Fatalf("member -add: %v\n%s", err, out)
	}
	st, err = console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	row, err := st.AccountPlan(id)
	if err != nil || row == nil || row.Source != console.PlanSourceSponsored || row.Sponsored == nil {
		t.Fatalf("the late account's plan row = %+v, %v; want the launch sponsorship", row, err)
	}
}

// H4-M11: `console grant -operator` grants the identity contract's canonical
// form (console.CanonicalIdentity): a mixed-case entry is the lower-case
// Keymail identity, and a fold twin is refused without touching anybody.
func TestGrantOperatorIsCanonical(t *testing.T) {
	bin := buildConsole(t)
	dbPath := filepath.Join(t.TempDir(), "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)
	if out, err := run("grant", "-operator", " Kim@Keymail.dev "); err != nil {
		t.Fatalf("grant -operator: %v\n%s", err, out)
	}
	if out, err := run("grant", "-operator", "\u212aen@keymail.dev"); err == nil {
		t.Fatalf("a Kelvin-sign operator grant succeeded: %s", out)
	}
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for addr, want := range map[string]bool{"kim@keymail.dev": true, "Kim@Keymail.dev": false, "ken@keymail.dev": false} {
		if got, _ := st.IsOperator(addr); got != want {
			t.Errorf("IsOperator(%s) = %v, want %v", addr, got, want)
		}
	}
}

// H4-M11 round 2: revoke acts on the EXACT stored row it names, never on a
// canonicalised twin. Legacy rows (mixed case, non-ASCII) are revoked as
// themselves, the twin is untouched, and a revoke that matches nothing
// refuses rather than reporting success.
func TestRevokeActsOnTheExactStoredRow(t *testing.T) {
	bin := buildConsole(t)
	dbPath := filepath.Join(t.TempDir(), "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"Sam@keymail.dev", "sam@keymail.dev", "ſue@keymail.dev"} {
		if err := st.SetOperator(a, true); err != nil {
			t.Fatal(err)
		}
		if err := st.Grant(a, "titogo"); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	for _, legacy := range []string{"Sam@keymail.dev", "ſue@keymail.dev"} {
		if out, err := run("revoke", "-operator", legacy); err != nil {
			t.Fatalf("revoke -operator %s: %v\n%s", legacy, err, out)
		}
		if out, err := run("revoke", legacy, "titogo"); err != nil {
			t.Fatalf("revoke %s titogo: %v\n%s", legacy, err, out)
		}
	}
	// Nothing left to revoke for Sam@: refused, not a silent success.
	if out, err := run("revoke", "-operator", "Sam@keymail.dev"); err == nil || !strings.Contains(out, "nothing was revoked") {
		t.Errorf("second revoke -operator Sam@ = %v:\n%s", err, out)
	}
	if out, err := run("revoke", "Sam@keymail.dev", "titogo"); err == nil || !strings.Contains(out, "nothing was revoked") {
		t.Errorf("second app revoke Sam@ = %v:\n%s", err, out)
	}

	st, err = console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for addr, want := range map[string]bool{"Sam@keymail.dev": false, "ſue@keymail.dev": false, "sam@keymail.dev": true} {
		if got, _ := st.IsOperator(addr); got != want {
			t.Errorf("IsOperator(%s) = %v, want %v", addr, got, want)
		}
		apps, _ := st.AppsFor(addr)
		if got := len(apps) == 1; got != want {
			t.Errorf("AppsFor(%s) = %v, want held=%v", addr, apps, want)
		}
	}
}

// member -remove always takes the exact supplied address, so a legacy Sam@
// membership is removed as itself, and REPEATING the command (now that Sam@
// is gone) still never reaches the canonical sam@.
func TestMemberRemoveTakesTheExactLegacyRow(t *testing.T) {
	bin := buildConsole(t)
	dbPath := filepath.Join(t.TempDir(), "console.db")
	run := runner(t, bin, "CONSOLE_DB="+dbPath)
	st, err := console.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(console.OpsAccountID, "bab", "ops", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{"Sam@keymail.dev", "sam@keymail.dev", "ſue@keymail.dev"} {
		if err := st.AddMember(console.OpsAccountID, a, console.RoleMember, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	for _, legacy := range []string{"Sam@keymail.dev", "ſue@keymail.dev", "Sam@keymail.dev", "ſue@keymail.dev"} {
		if out, err := run("member", "-remove", legacy, "bab"); err != nil {
			t.Fatalf("member -remove %s: %v\n%s", legacy, err, out)
		}
	}
	for addr, want := range map[string]string{"Sam@keymail.dev": "", "ſue@keymail.dev": "", "sam@keymail.dev": console.RoleMember} {
		if got := roleOf(t, dbPath, console.OpsAccountID, addr); got != want {
			t.Errorf("role of %s = %q, want %q", addr, got, want)
		}
	}
}
