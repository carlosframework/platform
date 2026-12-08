package console

// Plan 4 Task 2: an app's inference identity dies with the app. The purge
// and the reap delete its inference_apps row in their own transactions; a
// rename or a move to another account is refused while the identity is
// held; two guard scans pin the app-row writes that could change or end an
// identity; CARLOS_INFERENCE is a minted var.

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/svcrole"
)

// inferenceHeldCases is the {enabled, phase} table: an identity is held
// while it is enabled or its last operation has not finished.
var inferenceHeldCases = []struct {
	enabled int
	phase   string
	held    bool
}{
	{1, inferencePhaseDone, true},
	{1, inferencePhasePublish, true},
	{1, inferencePhaseConfig, true},
	{0, inferencePhaseConfig, true},
	{0, inferencePhasePublish, true},
	{0, inferencePhaseDone, false},
}

// inferenceFault makes the next statement matching the trigger fail inside
// whatever transaction runs it, so a test can show that statement's
// transaction rolled back as one. The returned func drops the trigger.
func inferenceFault(t *testing.T, s *Store, trigger string) func() {
	t.Helper()
	if _, err := s.db.Exec(`CREATE TRIGGER inference_fault ` + trigger + ` BEGIN SELECT RAISE(ABORT, 'injected fault'); END`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := s.db.Exec(`DROP TRIGGER inference_fault`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPurgeForgetsInferenceIdentity(t *testing.T) {
	s := openTestStore(t)
	a := inferenceTestAccount(t, s)
	b := inferenceTestAccount(t, s)
	now := time.Unix(1_700_000_000, 0)
	for _, k := range []struct {
		acct *Account
		app  string
	}{{a, "shop"}, {a, "keep"}, {b, "shop"}} {
		if ok, err := s.CreateAppIn(k.acct.ID, k.app, "owner@example.com", now); err != nil || !ok {
			t.Fatalf("CreateAppIn(%s) = %v, %v", k.app, ok, err)
		}
		inferenceInsertApp(t, s, inferenceAppLifetime(t, s, k.acct.ID, k.app), k.acct.ID, k.app, 1, inferencePhaseDone, "[]")
	}
	old := inferenceAppLifetime(t, s, a.ID, "shop")
	bystanders := inferenceRowBytes(t, s, `SELECT * FROM inference_apps WHERE lifetime <> ? ORDER BY lifetime`, old)
	if err := s.TrashAppRow(a.ID, "shop", now); err != nil {
		t.Fatal(err)
	}
	if n := inferenceCount(t, s, `SELECT COUNT(*) FROM inference_apps WHERE lifetime = ?`, old); n != 1 {
		t.Fatalf("a trashed app's row = %d, want it kept until the purge", n)
	}

	// The DELETE is in the purge's own transaction: a fault on it rolls the
	// apps row back too.
	drop := inferenceFault(t, s, `AFTER DELETE ON inference_apps`)
	if err := s.PurgeAppRow(a.ID, "shop"); err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("PurgeAppRow with a fault on the inference delete = %v, want the fault", err)
	}
	drop()
	if n := inferenceCount(t, s, `SELECT COUNT(*) FROM apps WHERE account_id = ? AND app = ?`, a.ID, "shop"); n != 1 {
		t.Fatalf("apps rows after the failed purge = %d, want the trashed row still there", n)
	}
	if n := inferenceCount(t, s, `SELECT COUNT(*) FROM inference_apps WHERE lifetime = ?`, old); n != 1 {
		t.Fatalf("inference rows after the failed purge = %d, want 1", n)
	}

	if err := s.PurgeAppRow(a.ID, "shop"); err != nil {
		t.Fatal(err)
	}
	if n := inferenceCount(t, s, `SELECT COUNT(*) FROM inference_apps WHERE lifetime = ? OR (account_id = ? AND app = ?)`, old, a.ID, "shop"); n != 0 {
		t.Fatalf("inference rows after the purge = %d, want 0", n)
	}
	if got := inferenceRowBytes(t, s, `SELECT * FROM inference_apps WHERE lifetime <> ? ORDER BY lifetime`, old); got != bystanders {
		t.Fatalf("the purge touched other rows:\n got %s\nwant %s", got, bystanders)
	}

	// A same-name app created next is a new lifetime with no identity.
	if ok, err := s.CreateAppIn(a.ID, "shop", "owner@example.com", now); err != nil || !ok {
		t.Fatalf("CreateAppIn(shop) again = %v, %v", ok, err)
	}
	row, lifetime, err := s.inferenceAppByName(context.Background(), a.ID, "shop")
	if err != nil || row != nil || lifetime == "" || lifetime == old {
		t.Fatalf("inferenceAppByName(new shop) = %+v, %q, %v; want no row under a new lifetime", row, lifetime, err)
	}
	if n := inferenceCount(t, s, `SELECT COUNT(*) FROM inference_apps WHERE account_id = ? AND app = ?`, a.ID, "shop"); n != 0 {
		t.Fatalf("rows naming the new shop = %d, want 0", n)
	}
}

func TestReapAccountForgetsInference(t *testing.T) {
	s := openTestStore(t)
	a := inferenceTestAccount(t, s)
	b := inferenceTestAccount(t, s)
	now := time.Unix(1_700_000_000, 0)
	for _, k := range []struct {
		acct  *Account
		app   string
		phase string
	}{{a, "one", inferencePhaseDone}, {a, "two", inferencePhasePublish}, {b, "one", inferencePhaseDone}} {
		if ok, err := s.CreateAppIn(k.acct.ID, k.app, "owner@example.com", now); err != nil || !ok {
			t.Fatalf("CreateAppIn(%s) = %v, %v", k.app, ok, err)
		}
		inferenceInsertApp(t, s, inferenceAppLifetime(t, s, k.acct.ID, k.app), k.acct.ID, k.app, 1, k.phase, "[]")
	}
	// Money history: the account's currency and a credit.
	if _, err := inferenceCreditOnce(t, s, a, 5_000_000, "eur"); err != nil {
		t.Fatal(err)
	}
	other := inferenceRowBytes(t, s, `SELECT * FROM inference_apps WHERE account_id = ?`, b.ID)
	money := inferenceRowBytes(t, s, `SELECT * FROM inference_credits`) + inferenceRowBytes(t, s, `SELECT * FROM inference_accounts`)

	// A fault on the tombstone, after the inference delete, rolls the
	// delete back with the rest.
	drop := inferenceFault(t, s, fmt.Sprintf(`BEFORE UPDATE OF deleted_at ON accounts WHEN NEW.id = %d`, a.ID))
	if err := s.ReapAccount(a.ID, now); err == nil || !strings.Contains(err.Error(), "injected fault") {
		t.Fatalf("ReapAccount with a fault = %v, want the fault", err)
	}
	drop()
	if n := inferenceCount(t, s, `SELECT COUNT(*) FROM inference_apps WHERE account_id = ?`, a.ID); n != 2 {
		t.Fatalf("inference rows after the failed reap = %d, want both still there", n)
	}
	if n := inferenceCount(t, s, `SELECT COUNT(*) FROM apps WHERE account_id = ?`, a.ID); n != 2 {
		t.Fatalf("apps rows after the failed reap = %d, want both still there", n)
	}

	if err := s.ReapAccount(a.ID, now); err != nil {
		t.Fatal(err)
	}
	if n := inferenceCount(t, s, `SELECT COUNT(*) FROM inference_apps WHERE account_id = ?`, a.ID); n != 0 {
		t.Fatalf("inference rows after the reap = %d, want 0", n)
	}
	if got := inferenceRowBytes(t, s, `SELECT * FROM inference_apps WHERE account_id = ?`, b.ID); got != other {
		t.Fatalf("the reap touched another account's row:\n got %s\nwant %s", got, other)
	}
	if got := inferenceRowBytes(t, s, `SELECT * FROM inference_credits`) + inferenceRowBytes(t, s, `SELECT * FROM inference_accounts`); got != money {
		t.Fatalf("the reap touched money history:\n got %s\nwant %s", got, money)
	}
}

// inferenceIdentitySnapshot is every row a refused rename or move must leave
// as it was.
func inferenceIdentitySnapshot(t *testing.T, s *Store) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT * FROM apps ORDER BY account_id, app`,
		`SELECT * FROM audit ORDER BY id`,
		`SELECT * FROM cli_tokens ORDER BY token_hash`,
		`SELECT * FROM inference_apps ORDER BY lifetime`,
	} {
		b.WriteString(q + "\n" + inferenceRowBytes(t, s, q))
	}
	return b.String()
}

// inferenceIdentityApp is one store with an account (and a second one, the
// move's destination) and app alpha carrying an audit row, a service
// principal and an inference row in the given state.
func inferenceIdentityApp(t *testing.T, enabled int, phase string) (*Store, *Account, *Account) {
	t.Helper()
	s := openTestStore(t)
	now := time.Unix(1_700_000_000, 0)
	from := mustAccount(t, s, "idsrc")
	to := mustAccount(t, s, "iddst")
	if ok, err := s.CreateAppIn(from.ID, "alpha", serviceMinter, now); err != nil || !ok {
		t.Fatalf("CreateAppIn = %v, %v", ok, err)
	}
	if err := s.RecordEvent(from.ID, "alpha", serviceMinter, "create", "created app alpha", now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NewServicePrincipal(from.ID, "hub", "alpha", svcrole.Publish, serviceMinter, now); err != nil {
		t.Fatal(err)
	}
	inferenceInsertApp(t, s, inferenceAppLifetime(t, s, from.ID, "alpha"), from.ID, "alpha", enabled, phase, "[]")
	return s, from, to
}

func TestRenameRefusedWhileInferenceHeld(t *testing.T) {
	verbs := []struct {
		name string
		do   func(s *Store, acct int64) error
	}{
		{"RenameAppIn", func(s *Store, acct int64) error { return s.RenameAppIn(acct, "alpha", "beta") }},
		{"UndoRenameAppIn", func(s *Store, acct int64) error { return s.UndoRenameAppIn(acct, "alpha", "beta") }},
	}
	for _, v := range verbs {
		for _, c := range inferenceHeldCases {
			t.Run(fmt.Sprintf("%s/enabled=%d,%s", v.name, c.enabled, c.phase), func(t *testing.T) {
				s, from, _ := inferenceIdentityApp(t, c.enabled, c.phase)
				before := inferenceIdentitySnapshot(t, s)
				err := v.do(s, from.ID)
				if !c.held {
					if err != nil {
						t.Fatalf("%s = %v, want the rename to land", v.name, err)
					}
					if has, err := s.HasAppIn(from.ID, "beta"); err != nil || !has {
						t.Fatalf("HasAppIn(beta) = %v, %v", has, err)
					}
					return
				}
				if !errors.Is(err, errInferenceEnabled) {
					t.Fatalf("%s = %v, want errInferenceEnabled", v.name, err)
				}
				if after := inferenceIdentitySnapshot(t, s); after != before {
					t.Fatalf("a refused rename wrote:\nbefore %s\nafter  %s", before, after)
				}
			})
		}
	}
}

func TestMoveRefusedWhileInferenceHeld(t *testing.T) {
	verbs := []struct {
		name string
		do   func(s *Store, from, to int64) error
	}{
		{"MoveAppChecked", func(s *Store, from, to int64) error { return s.MoveAppChecked("alpha", from, to, nil) }},
		{"MoveApp", func(s *Store, from, to int64) error { return s.MoveApp("alpha", from, to) }},
	}
	for _, v := range verbs {
		for _, c := range inferenceHeldCases {
			t.Run(fmt.Sprintf("%s/enabled=%d,%s", v.name, c.enabled, c.phase), func(t *testing.T) {
				s, from, to := inferenceIdentityApp(t, c.enabled, c.phase)
				before := inferenceIdentitySnapshot(t, s)
				err := v.do(s, from.ID, to.ID)
				if !c.held {
					if err != nil {
						t.Fatalf("%s = %v, want the move to land", v.name, err)
					}
					if has, err := s.HasAppIn(to.ID, "alpha"); err != nil || !has {
						t.Fatalf("HasAppIn(dest, alpha) = %v, %v", has, err)
					}
					return
				}
				if !errors.Is(err, errInferenceEnabled) {
					t.Fatalf("%s = %v, want errInferenceEnabled", v.name, err)
				}
				if after := inferenceIdentitySnapshot(t, s); after != before {
					t.Fatalf("a refused move wrote:\nbefore %s\nafter  %s", before, after)
				}
			})
		}
	}
	// Preflight F11: moveApp moves a trashed row, so the held check finds
	// the row with no deleted_at filter.
	t.Run("a trashed enabled app", func(t *testing.T) {
		s, from, to := inferenceIdentityApp(t, 1, inferencePhaseDone)
		if err := s.TrashAppRow(from.ID, "alpha", time.Unix(1_700_000_100, 0)); err != nil {
			t.Fatal(err)
		}
		before := inferenceIdentitySnapshot(t, s)
		if err := s.MoveApp("alpha", from.ID, to.ID); !errors.Is(err, errInferenceEnabled) {
			t.Fatalf("MoveApp(trashed, enabled) = %v, want errInferenceEnabled", err)
		}
		if after := inferenceIdentitySnapshot(t, s); after != before {
			t.Fatalf("a refused move wrote:\nbefore %s\nafter  %s", before, after)
		}
	})
	t.Run("a trashed disabled app moves", func(t *testing.T) {
		s, from, to := inferenceIdentityApp(t, 0, inferencePhaseDone)
		if err := s.TrashAppRow(from.ID, "alpha", time.Unix(1_700_000_100, 0)); err != nil {
			t.Fatal(err)
		}
		if err := s.MoveApp("alpha", from.ID, to.ID); err != nil {
			t.Fatalf("MoveApp(trashed, disabled) = %v, want the move to land", err)
		}
	})
}

func TestRenameAdviceNamesInference(t *testing.T) {
	wrapped := fmt.Errorf("rename: %w", errInferenceEnabled)
	if got := renameAdvice(wrapped, "beta"); got != inferenceRenamePage {
		t.Fatalf("renameAdvice = %q, want c.rename_page", got)
	}
	if got := moveAdvice(wrapped, "Second"); got != inferenceMovePage {
		t.Fatalf("moveAdvice = %q, want c.move_page", got)
	}

	t.Run("the rename page", func(t *testing.T) {
		fx := newConsoleFixture(t)
		freshApp(t, fx, "sprout")
		inferenceInsertApp(t, fx.st, inferenceAppLifetime(t, fx.st, OpsAccountID, "sprout"), OpsAccountID, "sprout", 1, inferencePhaseDone, "[]")
		c := signInPaul(t, fx)
		csrf := sessionToken(t, fx, c)
		status, loc, body := postForm(t, c, fx.u("/apps/sprout/rename"),
			url.Values{"csrf": {csrf}, "to": {"sapling"}, "confirmed": {"1"}})
		if status != http.StatusSeeOther || loc != fx.path("/apps/sprout/settings") {
			t.Fatalf("rename = %d -> %q, want the flash redirect:\n%s", status, loc, body)
		}
		if _, _, page := get(t, c, fx.ts.URL+loc); !strings.Contains(page, html.EscapeString(inferenceRenamePage)) {
			t.Fatalf("the rename page does not show c.rename_page:\n%s", page)
		}
		if has, err := fx.st.HasAppIn(OpsAccountID, "sapling"); err != nil || has {
			t.Fatalf("HasAppIn(sapling) = %v, %v, want no rename", has, err)
		}
	})

	t.Run("the move page", func(t *testing.T) {
		fx := newConsoleFixture(t)
		const destID = 4545
		if err := fx.st.CreateAccount(destID, "cinf", "Second", "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		stampKassRoutes(t, fx, "cinf")
		inferenceInsertApp(t, fx.st, inferenceAppLifetime(t, fx.st, OpsAccountID, "kass"), OpsAccountID, "kass", 0, inferencePhasePublish, "[]")
		c := signInPaul(t, fx)
		csrf := sessionToken(t, fx, c)
		status, loc, _ := postForm(t, c, fx.u("/apps/kass/move"), url.Values{"csrf": {csrf}, "confirmed": {"1"}})
		if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
			t.Fatalf("confirmed move = %d -> %q, want the passkey", status, loc)
		}
		status, loc, body := completeStepUp(t, fx, c, loc)
		if status != http.StatusSeeOther || loc != fx.path("/apps/kass/settings") {
			t.Fatalf("resumed move = %d -> %q, want the flash redirect:\n%s", status, loc, body)
		}
		_, _, page := get(t, c, fx.ts.URL+loc)
		if !strings.Contains(page, html.EscapeString(inferenceMovePage)) || !strings.Contains(page, "Could not move the record") {
			t.Fatalf("the move page does not show c.move_page after its opening:\n%s", page)
		}
		if has, err := fx.st.HasAppIn(destID, "kass"); err != nil || has {
			t.Fatalf("HasAppIn(dest, kass) = %v, %v, want no move", has, err)
		}
	})
}

// sqlSite is one SQL string in this package's non-test source, named by
// file and top-level declaration (declUnit).
type sqlSite struct {
	site string
	sql  string
	decl ast.Decl
}

// consoleSQLSites reads every string a non-test file of this package builds
// from literals (sqlStringsIn), as TestEveryAppInsertMintsALifetime does.
func consoleSQLSites(t *testing.T) []sqlSite {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []sqlSite
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			for _, lit := range sqlStringsIn(decl) {
				out = append(out, sqlSite{site: name + ":" + declUnit(decl), sql: lit, decl: decl})
			}
		}
	}
	return out
}

func TestNoOtherIdentityWrite(t *testing.T) {
	update := regexp.MustCompile(`(?is)\bUPDATE\s+(?:OR\s+\w+\s+)?apps\s+SET\b(.*?)(?:\bWHERE\b|$)`)
	identity := regexp.MustCompile(`(?i)(?:^|[\s,(])(app|account_id)\s*=`)
	updates := 0
	var writes []string
	for _, s := range consoleSQLSites(t) {
		for _, m := range update.FindAllStringSubmatch(s.sql, -1) {
			updates++
			if identity.MatchString(m[1]) {
				writes = append(writes, s.site)
			}
		}
	}
	// A floor, so a scan that silently matched nothing cannot pass.
	if updates < 20 {
		t.Fatalf("found %d UPDATE apps SET statements, want at least 20: the scan is broken", updates)
	}
	sort.Strings(writes)
	want := []string{"store.go:moveApp", "store.go:renameAppIn"}
	if strings.Join(writes, " ") != strings.Join(want, " ") {
		t.Fatalf("UPDATE apps SET writing app or account_id in %v, want exactly %v: a new identity change must refuse "+
			"while inferenceIdentityHeldTx holds, inside its transaction, as renameAppIn and moveApp do", writes, want)
	}
}

// inferenceOrphanDeletes are the apps DELETEs that neither call forgetAppTx
// nor run in ReapAccount, each with its reason. The app's inference_apps
// row outlives the delete as an orphan: the projection's join never signs
// it (Task 4) and inferenceDeleteOrphansContext deletes it. A site listed
// here with no apps DELETE fails, so the list cannot go stale.
var inferenceOrphanDeletes = map[string]string{
	"claim_app_identity.go:PurgeClaimAppRow":      "the host-claim purge: inference is off on a host-claim console (carried ruling R16), so no row is written there",
	"demo_expiry.go:finishDemoPurge":              "an expired demo's row is already trashed (deleted_at != 0), so the projection's live join has stopped signing it",
	"demo_claim_transfer.go:finishDemoClaimAbort": "an aborted demo claim deletes the target row it reserved (demo_claim_op); the lifetime is gone, so the join cannot sign it",
}

func TestEveryAppsDeleteIsCovered(t *testing.T) {
	del := regexp.MustCompile(`(?is)\bDELETE\s+FROM\s+apps\b`)
	forgetDel := regexp.MustCompile(`(?is)\bDELETE\s+FROM\s+inference_apps\s+WHERE\s+account_id\s*=\s*\?\s+AND\s+app\s*=\s*\?`)
	reapDel := regexp.MustCompile(`(?is)\bDELETE\s+FROM\s+inference_apps\s+WHERE\s+account_id\s*=\s*\?\s*$`)
	callsForget := func(d ast.Decl) bool {
		found := false
		ast.Inspect(d, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && callName(c) == "forgetAppTx" {
				found = true
			}
			return !found
		})
		return found
	}
	sites := consoleSQLSites(t)
	seen := map[string]bool{}
	forgetters := 0
	for _, s := range sites {
		switch {
		case s.site == "store.go:forgetAppTx" && forgetDel.MatchString(s.sql):
			seen["forget"] = true
		case s.site == "store.go:ReapAccount" && reapDel.MatchString(s.sql):
			seen["reap"] = true
		}
		if !del.MatchString(s.sql) {
			continue
		}
		switch {
		case s.site == "store.go:ReapAccount":
			seen[s.site] = true
		case inferenceOrphanDeletes[s.site] != "":
			seen[s.site] = true
		case callsForget(s.decl):
			forgetters++
		default:
			t.Errorf("%s deletes an apps row outside forgetAppTx and ReapAccount: call forgetAppTx in the same transaction, "+
				"or list it in inferenceOrphanDeletes with a reason (its inference_apps row is then an orphan, which "+
				"inferenceDeleteOrphansContext deletes and the projection never signs)", s.site)
		}
	}
	if !seen["forget"] {
		t.Error("forgetAppTx does not delete inference_apps WHERE account_id = ? AND app = ?")
	}
	if !seen["reap"] {
		t.Error("ReapAccount does not delete inference_apps WHERE account_id = ?")
	}
	if !seen["store.go:ReapAccount"] {
		t.Error("ReapAccount deletes no apps rows: the scan is broken")
	}
	// PurgeAppRow and deleteLinkedAppRow.
	if forgetters < 2 {
		t.Errorf("found %d apps DELETEs in forgetAppTx callers, want at least 2: the scan is broken", forgetters)
	}
	for site := range inferenceOrphanDeletes {
		if !seen[site] {
			t.Errorf("inferenceOrphanDeletes lists %s, which deletes no apps row: drop it", site)
		}
	}
}

func TestInferenceVarIsMinted(t *testing.T) {
	fx, token, _ := fsmShop(t, "code-inf-minted", true)
	ctx := context.Background()
	minted, err := fx.srv.mintedVarNames(ctx, fx.sqid, "shop", nil)
	if err != nil || !minted[inferenceVar] {
		t.Fatalf("mintedVarNames = %v, %v; want %s in it", minted, err, inferenceVar)
	}
	managed, err := fx.srv.platformManagedKeys(ctx, fx.sqid, "shop", "")
	if err != nil || !managed[inferenceVar] {
		t.Fatalf("platformManagedKeys = %v, %v; want %s in it", managed, err, inferenceVar)
	}

	// Sealed to the deployment key, as Task 5's enable writes it. The relay
	// credential beside it is re-sealed by the relay reconcile and is not
	// listed; the inference key cannot be sealed again, so it is.
	deploy := fx.srv.expectedSecretsFP()
	fskSetSecrets(t, fx, map[string]appconfig.Var{
		inferenceVar: fskSeal(t, fx, deploy),
		relayVar:     fskSeal(t, fx, deploy),
	})
	stale, err := fx.srv.staleForTarget(ctx, &Account{ID: OpsAccountID, Sqid: fx.sqid}, "shop", "fleet/home")
	if err != nil || strings.Join(stale, ",") != inferenceVar {
		t.Fatalf("staleForTarget(fleet/home) = %v, %v; want [%s]", stale, err, inferenceVar)
	}
	status, body := fsmPlace(t, fx, token, "fleet/home")
	want := fsmRefusal(inferenceVar) + ". " + fmt.Sprintf(inferencePlaceStale, "shop")
	if status != http.StatusConflict || body["error"] != want {
		t.Fatalf("place = %d %v, want 409 %q", status, body, want)
	}
	if got := fsmPlacement(t, fx); got != "" {
		t.Fatalf("placement after the refusal = %q, want unchanged", got)
	}
	// Without the inference key the refusal carries no inference sentence.
	if got := staleSealedRefusal("shop", []string{"API_KEY"}); strings.Contains(got, inferenceVar) {
		t.Fatalf("staleSealedRefusal(API_KEY) = %q, want no inference sentence", got)
	}
}
