package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// deletableFixture signs an owner in and gives them a SECOND account — one that
// is not ops, holds no apps, and therefore can actually be deleted. Minted
// through the bucket and materialized, which is how every real account arrives.
func deletableFixture(t *testing.T) (*consoleFixture, *http.Client, string, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	c := newBrowser(t)
	signUp(t, fx, c, "code-delete")
	_, sqid, err := domains.MintAccount(context.Background(), fx.rel, "Testco", "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n, err := MaterializeAccounts(context.Background(), fx.rel, fx.st); err != nil || n != 1 {
		t.Fatalf("materialize = %d %v, want 1", n, err)
	}
	return fx, c, sessionToken(t, fx, c), sqid
}

// A deleted account stays deleted across a console restart.
//
// This is the failure the tombstone exists for: account identity lives in the
// bucket, and every console start materializes it back, so a deletion that only
// emptied the console's own tables was undone by the next deploy — silently,
// and complete with the owner membership the manifest names.
func TestDeletedAccountDoesNotComeBack(t *testing.T) {
	fx, c, csrf, sqid := deletableFixture(t)
	ctx := context.Background()

	status, _, body := postGated(t, fx, c, fx.ts.URL+"/a/"+sqid+"/delete",
		url.Values{"csrf": {csrf}, "confirm": {"Testco"}})
	if status != http.StatusSeeOther {
		t.Fatalf("delete = %d:\n%s", status, body)
	}
	if a, _ := fx.st.AccountBySqid(sqid); a != nil {
		t.Fatal("the account survived its own deletion")
	}
	// Invisible, but not forgotten: the console must remember the tombstone
	// (see DeleteAccount) or the next materialize pass could be tricked into
	// re-birthing it.
	if a, deleted, err := fx.st.AccountAnyBySqid(sqid); err != nil || a == nil || !deleted {
		t.Fatalf("AccountAnyBySqid after delete = %+v %v %v, want a marked row", a, deleted, err)
	}

	// The next console start. Nothing may bring it back.
	if n, err := MaterializeAccounts(ctx, fx.rel, fx.st); err != nil || n != 0 {
		t.Fatalf("materialize after deletion = %d %v, want 0", n, err)
	}
	if a, _ := fx.st.AccountBySqid(sqid); a != nil {
		t.Fatal("the deleted account was materialized back out of the bucket")
	}
	// And no membership was resurrected with it — the manifest's owner field is
	// cleared by the tombstone precisely so a consumer that has never heard of
	// deleted_at cannot hand the account back to a former owner.
	m := readManifest(t, fx.rel, sqid)
	if !m.Deleted() {
		t.Fatal("the manifest was not tombstoned")
	}
	if m.Owner != "" {
		t.Fatalf("tombstone kept owner %q", m.Owner)
	}
}

// The id a deleted account held is never handed to another account. Sqids ride
// in hostnames and in Certificate Transparency; reissuing one would give a new
// account a name the world already associates with somebody else.
func TestTombstonedAccountKeepsItsIDSpent(t *testing.T) {
	fx, c, csrf, sqid := deletableFixture(t)
	ctx := context.Background()
	before, err := domains.NextAccountID(ctx, fx.rel)
	if err != nil {
		t.Fatal(err)
	}

	if status, _, body := postGated(t, fx, c, fx.ts.URL+"/a/"+sqid+"/delete",
		url.Values{"csrf": {csrf}, "confirm": {"Testco"}}); status != http.StatusSeeOther {
		t.Fatalf("delete = %d:\n%s", status, body)
	}

	after, err := domains.NextAccountID(ctx, fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("next account id moved from %d to %d after a deletion — the retired id is being reused", before, after)
	}
	_, next, err := domains.MintAccount(ctx, fx.rel, "Nextco", "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if next == sqid {
		t.Fatalf("a new account was minted onto the retired sqid %q", sqid)
	}
}

// A bucket that cannot be written is a deletion that does not happen. Refusing
// is the only honest answer: a console-only deletion looks like it worked and
// then undoes itself.
func TestDeletionRefusedWhenTheBucketIsUnreachable(t *testing.T) {
	fx, c, csrf, sqid := deletableFixture(t)
	fx.srv.cfg.Releases = nil

	status, _, body := postGated(t, fx, c, fx.ts.URL+"/a/"+sqid+"/delete",
		url.Values{"csrf": {csrf}, "confirm": {"Testco"}})
	if status != http.StatusSeeOther {
		t.Fatalf("delete = %d:\n%s", status, body)
	}
	if a, _ := fx.st.AccountBySqid(sqid); a == nil {
		t.Fatal("the account was deleted locally even though the bucket could not be told")
	}
}

func readManifest(t *testing.T, s release.Store, sqid string) domains.AccountManifest {
	t.Helper()
	body, _, err := s.Get(context.Background(), AccountManifestKey(sqid))
	if err != nil {
		t.Fatal(err)
	}
	var m domains.AccountManifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}
