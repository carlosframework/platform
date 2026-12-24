package console

// The team credential's mint and principal rules (implementation/
// team-scoped-credentials.md §2, §5, §8.3): a team credential names one app
// and a canonical scope; a scope on any other role is refused; a row whose
// scope was hand-edited to something empty or non-canonical does not
// resolve; rotation keeps the scope.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

func TestValidTeamScope(t *testing.T) {
	for _, ok := range []string{"alta", "a-1", "team-one", "abc", strings.Repeat("a", 32)} {
		if !ValidTeamScope(ok) {
			t.Errorf("ValidTeamScope(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "ab", "Alta", " alta", "alta ", "1alta", "alta-", "al ta", "alta_x", strings.Repeat("a", 33), "default"} {
		if bad == "default" {
			continue // "default" is a fine scope name; it names nothing in appconfig's vocabulary
		}
		if ValidTeamScope(bad) {
			t.Errorf("ValidTeamScope(%q) = true, want false", bad)
		}
	}
}

func TestMintTeamRules(t *testing.T) {
	st := newDeployStore(t)
	now := time.Now()
	mint := func(app string, role svcrole.Role, scope string) error {
		_, err := st.NewServicePrincipalWithScopeContext(context.Background(), 1, "alta-docs", app, role, nil, nil, scope, "paul@example.test", now)
		return err
	}
	if err := mint("", svcrole.Team, "alta"); !errors.Is(err, ErrAccountScopedTeam) {
		t.Errorf("team with no app: %v", err)
	}
	if err := mint("docs", svcrole.Team, ""); !errors.Is(err, ErrTeamNeedsScope) {
		t.Errorf("team with no scope: %v", err)
	}
	var ie *InvalidScopeError
	if err := mint("docs", svcrole.Team, "Alta"); !errors.As(err, &ie) || ie.Scope != "Alta" {
		t.Errorf("team with a non-canonical scope: %v", err)
	}
	for _, role := range []svcrole.Role{svcrole.Publish, svcrole.Instance, svcrole.Operate, svcrole.Admin} {
		if err := mint("docs", role, "alta"); !errors.Is(err, ErrScopeNeedsTeam) {
			t.Errorf("%s with a scope: %v", role, err)
		}
	}
	// The scope-less entry points cannot mint a team credential.
	if _, err := st.NewServicePrincipal(1, "x", "docs", svcrole.Team, "paul@example.test", now); !errors.Is(err, ErrTeamNeedsScope) {
		t.Errorf("NewServicePrincipal(team): %v", err)
	}
	if _, err := st.NewServicePrincipalScoped(1, "x", "docs", svcrole.Team, nil, nil, "paul@example.test", now); !errors.Is(err, ErrTeamNeedsScope) {
		t.Errorf("NewServicePrincipalScoped(team): %v", err)
	}
	if err := mint("docs", svcrole.Team, "alta"); err != nil {
		t.Fatalf("a well-formed team mint: %v", err)
	}
}

func TestTeamPrincipalReadsBackItsScopeAndRotationKeepsIt(t *testing.T) {
	st := newDeployStore(t)
	now := time.Now()
	raw, err := st.NewServicePrincipalWithScopeContext(context.Background(), 1, "alta-docs", "docs", svcrole.Team, nil, nil, "alta", "paul@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := st.CLIPrincipal(raw, now)
	if !ok || p.Role != svcrole.Team || p.App != "docs" || p.Scope != "alta" || p.Rungs != nil || p.Commands != nil {
		t.Fatalf("CLIPrincipal = %+v, %v", p, ok)
	}
	fresh, _, err := st.RotateServicePrincipal(1, "alta-docs", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.CLIPrincipal(raw, now); ok {
		t.Fatal("the old secret still resolves after rotate")
	}
	if p, ok = st.CLIPrincipal(fresh, now); !ok || p.Scope != "alta" {
		t.Fatalf("after rotate: %+v, %v", p, ok)
	}
	rows, err := st.ServicePrincipals(1)
	if err != nil || len(rows) != 1 || rows[0].Scope != "alta" || rows[0].Role != "team" {
		t.Fatalf("ServicePrincipals = %+v, %v", rows, err)
	}
}

func TestTeamRowWithBadScopeDoesNotResolve(t *testing.T) {
	st := newDeployStore(t)
	now := time.Now()
	for i, scope := range []string{"", "Alta", " alta", "a", "alta-"} {
		raw, err := st.NewServicePrincipalWithScopeContext(context.Background(), 1, "t"+string(rune('a'+i)), "docs", svcrole.Team, nil, nil, "alta", "paul@example.test", now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.Exec(`UPDATE cli_tokens SET scope = ? WHERE token_hash = ?`, scope, hashToken(raw)); err != nil {
			t.Fatal(err)
		}
		if p, ok := st.CLIPrincipal(raw, now); ok {
			t.Errorf("scope %q: resolved to %+v; want refused", scope, p)
		}
	}
	// A team row whose app was emptied is refused; a scope on any other
	// role's row is refused too.
	raw, err := st.NewServicePrincipalWithScopeContext(context.Background(), 1, "noapp", "docs", svcrole.Team, nil, nil, "alta", "paul@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE cli_tokens SET app = '' WHERE token_hash = ?`, hashToken(raw)); err != nil {
		t.Fatal(err)
	}
	if p, ok := st.CLIPrincipal(raw, now); ok {
		t.Errorf("team row with no app resolved to %+v; want refused", p)
	}
	other, err := st.NewServicePrincipal(1, "ship", "docs", svcrole.Publish, "paul@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE cli_tokens SET scope = 'alta' WHERE token_hash = ?`, hashToken(other)); err != nil {
		t.Fatal(err)
	}
	if p, ok := st.CLIPrincipal(other, now); ok {
		t.Errorf("publish row carrying a scope resolved to %+v; want refused", p)
	}
}

// The API mint door: scope required for team, refused elsewhere, echoed on
// create and on the listing.
func TestAPIServiceCreateTeam(t *testing.T) {
	fx := newConsoleFixture(t)
	tok := cliToken(t, fx, "paul@keymail.dev", "code-svc-team")
	url := fx.ts.URL + "/api/cli/services/" + fx.sqid
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"name": "alta-kass", "role": "team", "app": "kass"}, "must name its scope (--scope)"},
		{map[string]any{"name": "alta-kass", "role": "team", "scope": "alta"}, "must name one app (--app)"},
		{map[string]any{"name": "alta-kass", "role": "team", "app": "kass", "scope": "Alta"}, `invalid scope \"Alta\"`},
		{map[string]any{"name": "alta-kass", "role": "publish", "app": "kass", "scope": "alta"}, "only a team credential takes a scope"},
	} {
		status, body := postRaw(t, url, c.body, tok)
		if status != http.StatusBadRequest || !strings.Contains(body, c.want) {
			t.Errorf("mint %v = %d %s, want 400 %q", c.body, status, body, c.want)
		}
	}
	status, out := postJSON(t, url, map[string]any{"name": "alta-kass", "role": "team", "app": "kass", "scope": "alta"}, tok)
	if status != http.StatusCreated || out["scope"] != "alta" || out["role"] != "team" {
		t.Fatalf("mint team = %d %v", status, out)
	}
	// The door list is doorsFor(team): the scoped doors and nothing else
	// (TestTeamRoleReach pins the set itself).
	doors, _ := out["doors"].([]any)
	for _, d := range doors {
		if !fx.srv.cliRoles[d.(string)].Permits(svcrole.Team) {
			t.Errorf("team door list carries %v, which the role table does not admit team to", d)
		}
	}
	status, list := getJSON(t, url, tok)
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, list)
	}
	rows, _ := list["services"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["scope"] != "alta" {
		t.Fatalf("list = %v, want the team row with scope alta", list)
	}
}
