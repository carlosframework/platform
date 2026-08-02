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

// A deployment with no bucket configured at all still has to work: this is
// best-effort catch-up, not a precondition.
func TestMaterializeWithNoStoreIsANoOp(t *testing.T) {
	st := openTestStore(t)
	if n, err := MaterializeAccounts(t.Context(), nil, st); err != nil || n != 0 {
		t.Errorf("MaterializeAccounts(nil store) = %d %v, want 0 nil", n, err)
	}
}
