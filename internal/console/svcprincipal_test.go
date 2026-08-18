package console

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// mustAccount mints a fresh account for a test, using the same constructor
// the console itself calls (Store.CreateAccount) and the package's own
// testAccountID for a collision-free id.
func mustAccount(t *testing.T, s *Store, name string) *Account {
	t.Helper()
	id := testAccountID()
	if err := s.CreateAccount(id, name, name, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatalf("CreateAccount(%q): %v", name, err)
	}
	return &Account{ID: id, Sqid: name, Name: name}
}

// TestCLIPrincipalLegacyAppTokenIsInstanceRole is the migration guarantee:
// a row written before this change must read back with IDENTICAL authority.
func TestCLIPrincipalLegacyAppTokenIsInstanceRole(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "legacy")
	raw, err := s.NewAppToken(acct.ID, "titogo", "paul@example.test", "router", now)
	if err != nil {
		t.Fatalf("NewAppToken: %v", err)
	}
	p, ok := s.CLIPrincipal(raw, now)
	if !ok {
		t.Fatal("CLIPrincipal(app token) = !ok; want ok")
	}
	if p.Kind != PrincipalService {
		t.Errorf("Kind = %v; want PrincipalService", p.Kind)
	}
	if p.Role != svcrole.Instance {
		t.Errorf("Role = %q; want %q", p.Role, svcrole.Instance)
	}
	if p.AccountID != acct.ID || p.App != "titogo" {
		t.Errorf("scope = %d/%q; want %d/%q", p.AccountID, p.App, acct.ID, "titogo")
	}
	// The minter is a recorded fact, never the owner.
	if p.Address != "paul@example.test" {
		t.Errorf("Address = %q; want the minter", p.Address)
	}
}

func TestCLIPrincipalUserToken(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	raw := mintUserToken(t, s, "paul@example.test", now)
	p, ok := s.CLIPrincipal(raw, now)
	if !ok {
		t.Fatal("CLIPrincipal(user token) = !ok; want ok")
	}
	if p.Kind != PrincipalUser {
		t.Errorf("Kind = %v; want PrincipalUser", p.Kind)
	}
	if p.Address != "paul@example.test" {
		t.Errorf("Address = %q", p.Address)
	}
	// A person carries no role and no scope. Anything else here would let a
	// role check read a person as a service with authority.
	if p.Role != "" || p.AccountID != 0 || p.App != "" || p.Name != "" {
		t.Errorf("person carries scope/role: %+v", p)
	}
}

func TestCLIPrincipalServiceToken(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	raw, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now)
	if err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	p, ok := s.CLIPrincipal(raw, now)
	if !ok {
		t.Fatal("CLIPrincipal(service token) = !ok; want ok")
	}
	if p.Kind != PrincipalService || p.Role != svcrole.Publish || p.Name != "hub" {
		t.Errorf("got %+v", p)
	}
	if p.AccountID != acct.ID {
		t.Errorf("AccountID = %d; want %d", p.AccountID, acct.ID)
	}
	if p.App != "" {
		t.Errorf("App = %q; want account-scoped (empty)", p.App)
	}
}

// TestServiceTokenIsNotAPerson is the containment property read from the
// other side: the person door must not answer for a service credential, and
// its refusal must be the one a fabricated token gets.
func TestServiceTokenIsNotAPerson(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	raw, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now)
	if err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	if addr, ok := s.CLITokenAddress(raw, now); ok {
		t.Errorf("CLITokenAddress(service token) = %q,true; want \"\",false", addr)
	}
}

func TestRevokedServicePrincipalStopsResolving(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	raw, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now)
	if err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	if err := s.RevokeServicePrincipal(acct.ID, "hub"); err != nil {
		t.Fatalf("RevokeServicePrincipal: %v", err)
	}
	if _, ok := s.CLIPrincipal(raw, now); ok {
		t.Error("CLIPrincipal(revoked) = ok; want !ok")
	}
}

// TestRotateKeepsTheNameAndKillsTheOldSecret is why `name` exists as a column
// separate from the token hash: rate-limit keys and audit rows stay
// continuous across a secret change, and the old secret stops working in the
// same call.
func TestRotateKeepsTheNameAndKillsTheOldSecret(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	old, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now)
	if err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	fresh, err := s.RotateServicePrincipal(acct.ID, "hub", now)
	if err != nil {
		t.Fatalf("RotateServicePrincipal: %v", err)
	}
	if fresh == old {
		t.Fatal("rotate returned the same secret")
	}
	if _, ok := s.CLIPrincipal(old, now); ok {
		t.Error("old secret still resolves after rotate")
	}
	p, ok := s.CLIPrincipal(fresh, now)
	if !ok {
		t.Fatal("fresh secret does not resolve")
	}
	if p.Name != "hub" || p.Role != svcrole.Publish {
		t.Errorf("rotate changed identity: %+v", p)
	}
}

// TestNameIsUniquePerAccountAmongLiveRows — the name is the handle every
// other surface addresses, so two live rows sharing one would make rotate and
// revoke ambiguous.
func TestNameIsUniquePerAccountAmongLiveRows(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	if _, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now); err != nil {
		t.Fatalf("first mint: %v", err)
	}
	if _, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Operate, "paul@example.test", now); err == nil {
		t.Fatal("second mint with the same name succeeded; want ErrServiceNameTaken")
	}
	// A different account may hold the same name: the namespace is per
	// account, like an app name, not global like a fleet name.
	other := mustAccount(t, s, "other")
	if _, err := s.NewServicePrincipal(other.ID, "hub", "", svcrole.Publish, "paul@example.test", now); err != nil {
		t.Errorf("same name in another account: %v", err)
	}
}

// TestUnparseableRoleRefusesRatherThanFallingThrough: a kind='service' row
// whose role name this binary does not know must refuse outright, never
// resolve as a role-less service a gate might treat as anything.
func TestUnparseableRoleRefusesRatherThanFallingThrough(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	raw, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now)
	if err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE cli_tokens SET role = 'made-up-role' WHERE token_hash = ?`, hashToken(raw)); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.CLIPrincipal(raw, now); ok {
		t.Error("CLIPrincipal(unparseable role) = ok; want !ok")
	}
}

// TestServicePrincipalsListsBothKinds: the account's listing must show
// legacy kind='app' rows too, normalized to the instance role, or absorbing
// them into the new model would make them invisible to their own owner.
func TestServicePrincipalsListsBothKinds(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	if _, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now); err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	if _, err := s.NewAppToken(acct.ID, "titogo", "paul@example.test", "router", now); err != nil {
		t.Fatalf("NewAppToken: %v", err)
	}
	toks, err := s.ServicePrincipals(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(toks) != 2 {
		t.Fatalf("ServicePrincipals = %d rows, want 2", len(toks))
	}
	var svc, app *CLIToken
	for i := range toks {
		switch toks[i].Kind {
		case cliKindApp:
			app = &toks[i]
		case cliKindService:
			svc = &toks[i]
		}
	}
	if svc == nil || app == nil {
		t.Fatalf("ServicePrincipals = %+v, want one row of each kind", toks)
	}
	if svc.Name != "hub" || svc.Role != string(svcrole.Publish) {
		t.Errorf("service row = %+v", svc)
	}
	if app.Role != string(svcrole.Instance) {
		t.Errorf("legacy app row Role = %q; want normalized to %q", app.Role, svcrole.Instance)
	}
}

// TestRotateAndRevokeIgnoreLegacyNamelessRows: a legacy kind='app' row's name
// is ”, and RotateServicePrincipal/RevokeServicePrincipal must never treat
// that empty string as a name to match — that would let one call rotate or
// revoke an unrelated, unnamed credential.
func TestRotateAndRevokeIgnoreLegacyNamelessRows(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	app, err := s.NewAppToken(acct.ID, "titogo", "paul@example.test", "router", now)
	if err != nil {
		t.Fatalf("NewAppToken: %v", err)
	}
	if _, err := s.RotateServicePrincipal(acct.ID, "", now); err == nil {
		t.Fatal("RotateServicePrincipal(\"\") succeeded against a legacy row; want a refusal")
	}
	if err := s.RevokeServicePrincipal(acct.ID, ""); err == nil {
		t.Fatal("RevokeServicePrincipal(\"\") succeeded against a legacy row; want a refusal")
	}
	// The legacy app token must still work: neither call touched it.
	if _, ok := s.CLIPrincipal(app, now); !ok {
		t.Error("legacy app token stopped resolving after a no-op rotate/revoke by empty name")
	}
}

// TestRevokeAccountTokenScopesByAccountNotAddress: the only handle a legacy
// nameless row has is its listing id, and the account (not the minting
// address) must be able to use it.
func TestRevokeAccountTokenScopesByAccountNotAddress(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	other := mustAccount(t, s, "other")
	app, err := s.NewAppToken(acct.ID, "titogo", "paul@example.test", "router", now)
	if err != nil {
		t.Fatalf("NewAppToken: %v", err)
	}
	id := hashToken(app)
	if err := s.RevokeAccountToken(other.ID, id); err == nil {
		t.Fatal("a different account revoked this one's token")
	}
	if _, ok := s.CLIPrincipal(app, now); !ok {
		t.Fatal("token stopped working after a refused cross-account revoke")
	}
	if err := s.RevokeAccountToken(acct.ID, id); err != nil {
		t.Fatalf("RevokeAccountToken: %v", err)
	}
	if _, ok := s.CLIPrincipal(app, now); ok {
		t.Error("token still resolves after RevokeAccountToken")
	}
}
