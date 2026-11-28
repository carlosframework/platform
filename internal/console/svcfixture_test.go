package console

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// serviceToken mints a service principal and returns its bearer — the
// service-principal counterpart of cliToken, and deliberately the same
// shape, so a test reads the same whichever kind of caller it is exercising.
// Tasks 4-8 use this; do not invent a second one.
func serviceToken(t *testing.T, st *Store, accountID int64, name, app string, role svcrole.Role) string {
	t.Helper()
	if role == svcrole.Team {
		// A team credential carries a scope by construction; the fixture
		// scope is "alta", which teamToken takes a caller's choice of.
		return teamToken(t, st, accountID, name, app, "alta")
	}
	defer mintAsOwner(t, st, accountID, "paul@example.test")()
	raw, err := st.NewServicePrincipal(accountID, name, app, role, "paul@example.test", time.Now())
	if err != nil {
		t.Fatalf("NewServicePrincipal(%q): %v", name, err)
	}
	return raw
}

// teamToken mints a team credential bound to app with scope, and returns
// its bearer: serviceToken for the one role that takes a scope.
func teamToken(t *testing.T, st *Store, accountID int64, name, app, scope string) string {
	t.Helper()
	defer mintAsOwner(t, st, accountID, "paul@example.test")()
	raw, err := st.NewServicePrincipalWithScopeContext(context.Background(), accountID, name, app, svcrole.Team, nil, nil, scope, "paul@example.test", time.Now())
	if err != nil {
		t.Fatalf("NewServicePrincipalWithScope(%q): %v", name, err)
	}
	return raw
}

// ownerMintsServices makes serviceToken's and teamToken's minter an owner
// of the ops account: every owner gate holds a service credential to its
// minter's current role (review round 1), so a test that drives an
// owner-only door with a fixture credential needs an owner to have minted
// it. A service is never a platform operator, whatever its minter is.
func ownerMintsServices(t *testing.T, fx *consoleFixture) {
	t.Helper()
	makeOwner(t, fx, "paul@example.test")
}

// mustMintingOwner makes address an owner of accountID when it holds no
// membership there, and reports whether it did: a service credential mint
// re-reads its minter's role and refuses anyone but an owner (security
// hunt H4-M1, review round 2). A member is left a member, so a test that
// mints as one meets the refusal.
func mustMintingOwner(t *testing.T, s *Store, accountID int64, address string) bool {
	t.Helper()
	if role, err := s.Role(accountID, address); err != nil {
		t.Fatal(err)
	} else if role != "" {
		return false
	}
	if err := s.AddMember(accountID, address, RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	return true
}

// mintAsOwner is mustMintingOwner for one mint: the returned func, run
// after the mint, deletes the membership row it added (by hand, so nothing
// is revoked), leaving the world's members as the test made them. A test
// that drives an owner gate with the credential makes its minter an owner
// itself (ownerMintsServices).
func mintAsOwner(t *testing.T, s *Store, accountID int64, address string) func() {
	t.Helper()
	if !mustMintingOwner(t, s, accountID, address) {
		return func() {}
	}
	return func() {
		if _, err := s.db.Exec(`DELETE FROM memberships WHERE account_id = ? AND address = ?`, accountID, address); err != nil {
			t.Fatal(err)
		}
	}
}
