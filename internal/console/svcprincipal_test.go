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
	if err := s.RevokeServicePrincipal(acct.ID, "hub", now); err != nil {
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
	if err := s.RevokeServicePrincipal(acct.ID, "", now); err == nil {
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
	if err := s.RevokeAccountToken(other.ID, id, now); err == nil {
		t.Fatal("a different account revoked this one's token")
	}
	if _, ok := s.CLIPrincipal(app, now); !ok {
		t.Fatal("token stopped working after a refused cross-account revoke")
	}
	if err := s.RevokeAccountToken(acct.ID, id, now); err != nil {
		t.Fatalf("RevokeAccountToken: %v", err)
	}
	if _, ok := s.CLIPrincipal(app, now); ok {
		t.Error("token still resolves after RevokeAccountToken")
	}
}

// TestNewServicePrincipalRejectsEmptyName: ” is not a name a caller chose —
// it is the default every legacy kind='app' row already carries — and both
// RotateServicePrincipal and RevokeServicePrincipal refuse to match it, so a
// kind='service' row minted with name=” would be unaddressable except by
// RevokeAccountToken's raw id. The store refuses it at the door instead.
func TestNewServicePrincipalRejectsEmptyName(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	if _, err := s.NewServicePrincipal(acct.ID, "", "", svcrole.Publish, "paul@example.test", now); err == nil {
		t.Fatal("NewServicePrincipal(name=\"\") succeeded; want a refusal")
	}
}

// TestServiceKindNeverExpiresAndIsService is C8's missing test: a
// kind='service' row must report NeverExpires() == true (expires_at is 0 by
// design) and IsService() == true — otherwise templates/settings.html would
// render every service credential as expiring 1 Jan 1970, the exact failure
// C8 exists to prevent.
func TestServiceKindNeverExpiresAndIsService(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	if _, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now); err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	toks, err := s.ServicePrincipals(acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(toks) != 1 {
		t.Fatalf("ServicePrincipals = %d rows, want 1", len(toks))
	}
	tok := toks[0]
	if !tok.IsService() {
		t.Error("IsService() = false for a kind='service' row")
	}
	if tok.IsApp() {
		t.Error("IsApp() = true for a kind='service' row")
	}
	if !tok.NeverExpires() {
		t.Error("NeverExpires() = false for a service principal; would render as expiring 1 Jan 1970")
	}
}

// TestCLITokenAddressRefusesRevokedUserRow exercises a state the Go API
// cannot otherwise produce (RevokeCLIToken deletes rather than soft-revokes
// a user row): same raw-SQL technique as
// TestUnparseableRoleRefusesRatherThanFallingThrough, proving the
// revoked_at != 0 branch in CLITokenAddress is live code, not dead code.
func TestCLITokenAddressRefusesRevokedUserRow(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	raw := mintUserToken(t, s, "paul@example.test", now)
	if _, err := s.db.Exec(`UPDATE cli_tokens SET revoked_at = ? WHERE token_hash = ?`, now.Unix(), hashToken(raw)); err != nil {
		t.Fatal(err)
	}
	if addr, ok := s.CLITokenAddress(raw, now); ok {
		t.Errorf("CLITokenAddress(revoked user row) = %q,true; want \"\",false", addr)
	}
}

// TestRevokedNameIsFreeForAFreshMint: RevokeServicePrincipal tombstones the
// row rather than deleting it (Risk A), and the unique index
// (cli_tokens_service_name) is scoped to live rows — a revoked `hub` must
// not permanently squat the name.
func TestRevokedNameIsFreeForAFreshMint(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	if _, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Publish, "paul@example.test", now); err != nil {
		t.Fatalf("first mint: %v", err)
	}
	if err := s.RevokeServicePrincipal(acct.ID, "hub", now); err != nil {
		t.Fatalf("RevokeServicePrincipal: %v", err)
	}
	if _, err := s.NewServicePrincipal(acct.ID, "hub", "", svcrole.Operate, "paul@example.test", now); err != nil {
		t.Fatalf("re-mint after revoke: %v", err)
	}
}

// TestRenameAppMovesServicePrincipalToo is F1's authority bug, made
// concrete: an app-scoped service principal that does not follow a rename
// becomes an orphaned credential a LATER app of the same (freed) name
// inherits — authority nobody minted it for.
func TestRenameAppMovesServicePrincipalToo(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	acct := mustAccount(t, s, "amadan")
	if _, err := s.CreateAppIn(acct.ID, "titogo", "paul@example.test", now); err != nil {
		t.Fatalf("CreateAppIn: %v", err)
	}
	raw, err := s.NewServicePrincipal(acct.ID, "hub", "titogo", svcrole.Publish, "paul@example.test", now)
	if err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	if err := s.RenameAppIn(acct.ID, "titogo", "tito"); err != nil {
		t.Fatalf("RenameAppIn: %v", err)
	}
	// The freed name is claimable again — by a brand new app nobody minted a
	// credential for.
	if _, err := s.CreateAppIn(acct.ID, "titogo", "paul@example.test", now); err != nil {
		t.Fatalf("CreateAppIn (fresh titogo): %v", err)
	}
	p, ok := s.CLIPrincipal(raw, now)
	if !ok {
		t.Fatal("CLIPrincipal(hub) = !ok after rename; want ok")
	}
	if p.App != "tito" {
		t.Errorf("App = %q after rename; want the RENAMED app (tito) — not the freed name a new, different app now holds", p.App)
	}
}

// TestMoveAppMovesServicePrincipalToo is the MoveApp twin of the rename
// guard fix: an app-scoped service principal must follow its app across
// accounts, the same way a legacy app-kind token already does.
func TestMoveAppMovesServicePrincipalToo(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	from := mustAccount(t, s, "amadan")
	to := mustAccount(t, s, "other")
	if _, err := s.CreateAppIn(from.ID, "titogo", "paul@example.test", now); err != nil {
		t.Fatalf("CreateAppIn: %v", err)
	}
	raw, err := s.NewServicePrincipal(from.ID, "hub", "titogo", svcrole.Publish, "paul@example.test", now)
	if err != nil {
		t.Fatalf("NewServicePrincipal: %v", err)
	}
	if err := s.MoveApp("titogo", from.ID, to.ID); err != nil {
		t.Fatalf("MoveApp: %v", err)
	}
	p, ok := s.CLIPrincipal(raw, now)
	if !ok {
		t.Fatal("CLIPrincipal(hub) = !ok after move; want ok")
	}
	if p.AccountID != to.ID {
		t.Errorf("AccountID = %d after move; want %d (the destination account)", p.AccountID, to.ID)
	}
}
