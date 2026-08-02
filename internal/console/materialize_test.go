package console

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// The bucket is the control plane, and the console is not the only minter:
// `carlos accounts create` writes accounts/<sqid>/account.json and a registry
// row without ever opening the console database. Before this, the console
// simply did not know such an account existed — so `console member -add` would
// refuse a sqid that demonstrably exists, on the very box that created it.
func TestMaterializeAccountsFromTheBucket(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()
	created := time.Unix(1700000000, 0).UTC()

	const kassID, blogID = int64(793481920157), int64(42)
	for _, a := range []struct {
		id   int64
		name string
	}{{kassID, "Kass"}, {blogID, "Blog"}} {
		if err := WriteAccountManifest(ctx, rel, a.id, domains.Sqid(a.id), a.name, created); err != nil {
			t.Fatal(err)
		}
	}

	n, err := MaterializeAccounts(ctx, rel, st)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("materialized %d accounts, want 2", n)
	}
	acct, err := st.AccountBySqid(domains.Sqid(kassID))
	if err != nil || acct == nil {
		t.Fatalf("AccountBySqid(Kass) = %v %v, want the materialized account", acct, err)
	}
	// The id in the manifest is taken as GIVEN. Minting a new one here would
	// re-home every platform domain the account owns.
	if acct.ID != kassID {
		t.Errorf("materialized id = %d, want the manifest's %d", acct.ID, kassID)
	}
	if acct.Name != "Kass" || !acct.CreatedAt.Equal(created) {
		t.Errorf("materialized account = %+v, want Kass created %v", acct, created)
	}

	// Idempotent: a second pass finds nothing new, which is what makes it safe
	// to run on every console start and before every membership operation.
	if n, err := MaterializeAccounts(ctx, rel, st); err != nil || n != 0 {
		t.Errorf("second pass materialized %d (%v), want 0", n, err)
	}
}

// A manifest whose sqid disagrees with its id is corruption, not a new
// account: materializing it would put an account at a domain that stops
// resolving the moment anything recomputes the sqid. Skipped loudly, never
// guessed at — the same rule internal/domains applies to the same objects.
func TestMaterializeSkipsManifestsThatDisagreeWithThemselves(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()

	// sqid in the path and body agree with each other but not with Sqid(id).
	if _, err := rel.Put(ctx, "accounts/wrong/account.json",
		[]byte(`{"id":42,"sqid":"wrong","name":"Impostor"}`), ""); err != nil {
		t.Fatal(err)
	}
	// Body sqid disagrees with the path.
	if _, err := rel.Put(ctx, "accounts/"+domains.Sqid(43)+"/account.json",
		[]byte(`{"id":43,"sqid":"elsewhere","name":"Mislabelled"}`), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := rel.Put(ctx, "accounts/broken/account.json", []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := rel.Put(ctx, "accounts/empty/account.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	// One good manifest alongside: a bad neighbour must not stop the pass.
	if err := WriteAccountManifest(ctx, rel, 42, domains.Sqid(42), "Blog", time.Now()); err != nil {
		t.Fatal(err)
	}

	n, err := MaterializeAccounts(ctx, rel, st)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("materialized %d, want only the well-formed manifest", n)
	}
	for _, sqid := range []string{"wrong", "elsewhere", "broken", "empty", domains.Sqid(43)} {
		if a, _ := st.AccountBySqid(sqid); a != nil {
			t.Errorf("materialized %q from a manifest that disagrees with itself: %+v", sqid, a)
		}
	}
	if a, _ := st.AccountBySqid(domains.Sqid(42)); a == nil {
		t.Error("the well-formed manifest was not materialized")
	}
}

// Materialization is INSERT-only. An account the console already knows keeps
// its row: the console is where names are edited, the manifest is written
// once, and letting a stale manifest name win would rename accounts behind
// the operator's back. Above all it must never reassign an id.
func TestMaterializeNeverRewritesAKnownAccount(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()
	now := time.Unix(1700000000, 0).UTC()

	if err := st.CreateAccount(42, domains.Sqid(42), "Current name", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := WriteAccountManifest(ctx, rel, 42, domains.Sqid(42), "Stale name", now); err != nil {
		t.Fatal(err)
	}
	if n, err := MaterializeAccounts(ctx, rel, st); err != nil || n != 0 {
		t.Fatalf("materialized %d (%v) for an account the console already had", n, err)
	}
	acct, _ := st.AccountBySqid(domains.Sqid(42))
	if acct == nil || acct.Name != "Current name" || acct.ID != 42 {
		t.Errorf("known account was rewritten: %+v", acct)
	}
	// And its membership survives — materialization touches memberships never.
	if role, _ := st.Role(42, "paul@keymail.dev"); role != RoleOwner {
		t.Errorf("owner role after materialize = %q, want owner", role)
	}
}

// FOUND IN PRODUCTION: `carlos accounts create` recorded an owner NOWHERE, so
// the accounts kass and keymail were migrated into had no members — and
// membership IS authorization, so the operator could not reach either of them
// in the console at all. The account existed, the apps were in it, and the only
// door was a `console member -add … -role owner` that nothing told anybody to
// run.
//
// The fix keeps the boundary the carlos binary is held to (it must never open
// this database): `create` names the owner in the BUCKET manifest, and this
// pass — the console's own reader of that manifest — turns it into the owner
// membership. Same object, same reader, on every box.
func TestMaterializeGivesANewAccountTheManifestOwner(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()

	// Exactly what `carlos accounts create -name Kass -owner paul@keymail.dev`
	// leaves behind, minted through the same allocator.
	id, sqid, err := domains.MintAccount(ctx, rel, "Kass", "paul@keymail.dev", time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := MaterializeAccounts(ctx, rel, st); err != nil || n != 1 {
		t.Fatalf("materialized %d (%v), want 1", n, err)
	}
	if role, _ := st.Role(id, "paul@keymail.dev"); role != RoleOwner {
		t.Errorf("owner role after materialize = %q, want owner — the account is unreachable without it", role)
	}
	// And it lands where the console looks it up from: the switcher.
	accts, err := st.AccountsFor("paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if len(accts) != 1 || accts[0].Sqid != sqid || accts[0].Role != RoleOwner {
		t.Errorf("AccountsFor(owner) = %+v, want the new account as owner", accts)
	}
	// Idempotent: the account is known and owned, so a second pass does nothing.
	if n, err := MaterializeAccounts(ctx, rel, st); err != nil || n != 0 {
		t.Errorf("second pass materialized %d (%v), want 0", n, err)
	}
}

// The upgrade path, and the one the flagship is actually in: the account was
// materialized by a console that had no idea manifests could name an owner, so
// the row exists and nobody owns it. The catch-up must reach it — otherwise the
// fix only helps accounts created after the deploy, and the two that prompted
// it stay unreachable.
func TestMaterializeAdoptsTheOwnerOfAnAccountItAlreadyKnows(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()
	now := time.Unix(1700000000, 0)

	id, sqid, err := domains.MintAccount(ctx, rel, "Keymail", "paul@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	// Materialized by the old code: a row, no members.
	if _, err := st.EnsureAccount(id, sqid, "Keymail", now); err != nil {
		t.Fatal(err)
	}

	// Nothing NEW is materialized — the count is accounts, not memberships —
	// but the vacancy is filled.
	if n, err := MaterializeAccounts(ctx, rel, st); err != nil || n != 0 {
		t.Fatalf("materialized %d (%v), want 0 new accounts", n, err)
	}
	if role, _ := st.Role(id, "paul@keymail.dev"); role != RoleOwner {
		t.Errorf("role = %q, want owner — an already-materialized ownerless account was left stranded", role)
	}
}

// The manifest is written ONCE and read on every start, so it must never be a
// standing grant. An account that has an owner is administered by the console;
// re-reading the object must not demote them, replace them, or add the
// manifest's address alongside them.
func TestMaterializeNeverReplacesAnExistingOwner(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()
	now := time.Unix(1700000000, 0)

	id, sqid, err := domains.MintAccount(ctx, rel, "Kass", "original@keymail.dev", now)
	if err != nil {
		t.Fatal(err)
	}
	// Ownership was transferred in the console after creation.
	if err := st.CreateAccount(id, sqid, "Kass", "successor@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := MaterializeAccounts(ctx, rel, st); err != nil {
		t.Fatal(err)
	}
	if role, _ := st.Role(id, "successor@keymail.dev"); role != RoleOwner {
		t.Errorf("the console's owner became %q after a materialize pass", role)
	}
	if role, _ := st.Role(id, "original@keymail.dev"); role != "" {
		t.Errorf("the manifest re-granted %q to the address it named at creation — "+
			"a write-once object must not be a standing grant", role)
	}
}

// An owner address the sign-in form would refuse is a membership nobody can
// ever claim. Skipped loudly, and the ACCOUNT still materializes: the identity
// is sound even when the owner field is not, and refusing the whole manifest
// would make one bad address hide an account from the console entirely.
func TestMaterializeSkipsAnUnusableManifestOwner(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()

	sqid := domains.Sqid(42)
	if _, err := rel.Put(ctx, domains.AccountManifestKey(sqid),
		[]byte(`{"id":42,"sqid":"`+sqid+`","name":"Kass","owner":"not-an-address"}`), ""); err != nil {
		t.Fatal(err)
	}
	if n, err := MaterializeAccounts(ctx, rel, st); err != nil || n != 1 {
		t.Fatalf("materialized %d (%v), want the account itself", n, err)
	}
	if members, _ := st.Members(42); len(members) != 0 {
		t.Errorf("Members = %+v, want nobody — an address keymail cannot authenticate is not an owner", members)
	}
}

// An old manifest — written before the field existed — has no owner and stays
// ownerless. Additive means the pre-owner world is unchanged.
func TestMaterializeLeavesAnOwnerlessManifestOwnerless(t *testing.T) {
	st := openTestStore(t)
	rel := release.NewDirStore(t.TempDir())
	ctx := t.Context()
	if err := WriteAccountManifest(ctx, rel, 42, domains.Sqid(42), "Legacy", time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	if n, err := MaterializeAccounts(ctx, rel, st); err != nil || n != 1 {
		t.Fatalf("materialized %d (%v), want 1", n, err)
	}
	if members, _ := st.Members(42); len(members) != 0 {
		t.Errorf("Members = %+v, want nobody — inventing an owner is minting authority from nothing", members)
	}
}

// A deployment with no bucket configured at all still has to work: this is
// best-effort catch-up, not a precondition.
func TestMaterializeWithNoStoreIsANoOp(t *testing.T) {
	st := openTestStore(t)
	if n, err := MaterializeAccounts(t.Context(), nil, st); err != nil || n != 0 {
		t.Errorf("MaterializeAccounts(nil store) = %d %v, want 0 nil", n, err)
	}
}
