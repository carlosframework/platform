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
	raw, err := st.NewServicePrincipalWithScopeContext(context.Background(), accountID, name, app, svcrole.Team, nil, nil, scope, "paul@example.test", time.Now())
	if err != nil {
		t.Fatalf("NewServicePrincipalWithScope(%q): %v", name, err)
	}
	return raw
}
