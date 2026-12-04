package console

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

// cliWarnings GETs an account-scoped CLI door and returns its plan warning
// header values.
func cliWarnings(t *testing.T, fx *consoleFixture, token string, accept bool) []string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fx.ts.URL+"/api/cli/apps/bab/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if accept {
		req.Header.Set(planWarningsAccept, "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET list = %d", resp.StatusCode)
	}
	return resp.Header.Values(planWarningHeader)
}

func TestCLIWarningHeaderUnderAPlan(t *testing.T) {
	fx := newConsoleFixture(t)
	overRow(t, fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cli-warn")
	got := cliWarnings(t, fx, token, true)
	if len(got) != 1 || !strings.HasPrefix(got[0], "this account is over its plan: 1.5 GB of 1 GB object storage") {
		t.Fatalf("warning header = %q", got)
	}
}

func TestCLIWarningNoticeNeedsTheDeclaration(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := overRow(t, fx)
	token := cliToken(t, fx, "paul@keymail.dev", "code-cli-decl")
	if got := cliWarnings(t, fx, token, false); len(got) != 0 {
		t.Fatalf("warning sent to a CLI that does not print it: %q", got)
	}
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatal("notice recorded for a CLI that does not print warnings")
	}
	cliWarnings(t, fx, token, true)
	if st, _ := capRow(t, fx, acct, capStorage); st.NoticeAt.IsZero() {
		t.Fatal("an owner's declaring CLI recorded no notice")
	}
}

func TestCLIWarningServiceEarnsNoNotice(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := overRow(t, fx)
	token := serviceToken(t, fx.st, acct.ID, "ci", "", svcrole.Publish)
	if got := cliWarnings(t, fx, token, true); len(got) != 1 {
		t.Fatalf("service saw %q, want the warning", got)
	}
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatal("a service credential recorded notice")
	}
}

func TestCLIWarningWithoutACatalogUnchanged(t *testing.T) {
	fx := newConsoleFixture(t)
	overRow(t, fx)
	fx.srv.cfg.PlanCatalog = nil
	token := cliToken(t, fx, "paul@keymail.dev", "code-cli-off")
	if got := cliWarnings(t, fx, token, true); len(got) != 0 {
		t.Fatalf("warning with plans off: %q", got)
	}
}

// App-scoped doors carry the warnings too: they resolve through
// apiAccountAppSaying, not apiPrincipalAccount.
func TestCLIWarningOnAppScopedDoors(t *testing.T) {
	fx := newConsoleFixture(t)
	overRow(t, fx)
	shipVersion(t, fx, "kass", "v9")
	token := cliToken(t, fx, "paul@keymail.dev", "code-cli-app")
	req, _ := http.NewRequest(http.MethodGet, fx.ts.URL+"/api/cli/apps/bab/kass/channels", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(planWarningsAccept, "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Values(planWarningHeader); resp.StatusCode != http.StatusOK || len(got) != 1 {
		t.Fatalf("app door = %d, warnings %q", resp.StatusCode, got)
	}
}

func TestCLIWarningSaysStorageWritesDenied(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx) // the fixture account is ops
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	st := evaluateCap(nil, capStorage, 3_000_000_000, 1_000_000_000, time.Now().Add(-time.Hour))
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-cli-stage")
	got := cliWarnings(t, fx, token, true)
	if len(got) != 1 || !strings.HasPrefix(got[0], "new uploads to this account's storage are refused") {
		t.Fatalf("warning = %q", got)
	}
}

func TestCLIWarningSaysLapseOff(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := lapsedOps(t, fx)
	turnOffOne(t, fx, acct, "blog", "blog-1.example.com")
	token := cliToken(t, fx, "paul@keymail.dev", "code-cli-lapse")
	got := cliWarnings(t, fx, token, true)
	if len(got) != 1 || !strings.HasPrefix(got[0], "turned off because this account's plan no longer covers them: 5 of 3 apps and instances") {
		t.Fatalf("warning = %q", got)
	}
}

// H4-M11 (the same family as the step-up fix): whether a CLI's request
// counts as the OWNER receiving notice compares the principal's address with
// the owner's exactly, never with a fold. A member whose address only
// case-folds to the owner's is a different identity and earns no notice.
func TestCLIWarningFoldEquivalentMemberEarnsNoNotice(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := overRow(t, fx)
	const lookalike = "PAUL@keymail.dev" // the owner is paul@keymail.dev
	if err := fx.st.AddMember(acct.ID, lookalike, RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Keymail sign-in now refuses this address (identity.go); a legacy
	// principal keeps isOwner's own exact comparison under test.
	token := legacyCLIToken(t, fx, lookalike)
	if got := cliWarnings(t, fx, token, true); len(got) != 1 {
		t.Fatalf("member saw %q, want the warning", got)
	}
	if st, _ := capRow(t, fx, acct, capStorage); !st.NoticeAt.IsZero() {
		t.Fatalf("a member whose address folds to the owner's (%s) recorded owner notice", lookalike)
	}
}
