package console

// §3a at the console (team-scoped credentials; tests §8.17, §8.18, §8.19):
// the walks mint an owned environment its own mail credential and relay
// identity and never a value shared with the owner's instances; scan and
// mail-events write nothing there; release reaps; revoking the team
// credential does not; and a source scan pins every Apply caller.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// platformWorld is the ops account's titogo with every platform feature on:
// mail declared, granted and enabled through the walk against a verified
// platform domain, the relay enabled and armed, the callback signer and
// the mail-events push target set, and one owned environment `team`
// (scope alta). priv opens every envelope.
type platformWorld struct {
	fx    *consoleFixture
	owner string
	priv  string
	pub   string
}

func newPlatformWorld(t *testing.T, code string) *platformWorld {
	t.Helper()
	fx, _ := storeFixture(t, code)
	owner := cliToken(t, fx, "paul@keymail.dev", code+"-owner")
	priv := armRelay(t, fx)
	ctx := context.Background()
	now := time.Now()
	enableInstances(t, fx, "titogo", titoManifest())
	fx.srv.cfg.MailProvisioner = mail.NewMemProvisioner("1")
	fx.srv.cfg.MailDeployment = mail.Deployment{Region: "eu-west-1", PlatformSuffix: "oncarlos.com", SNSTopicARN: "arn:aws:sns:eu-west-1:1:carlos-mail"}
	fx.srv.cfg.CallbackSigner = callbackTestSigner(t, "webhook-master", "")
	fx.srv.cfg.AppsDomain = "oncarlos.com"
	p := fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner)
	if _, err := mail.Declare(ctx, fx.rel, "bab", "titogo", "TITO_SMTP", "noreply@titogo.bab.oncarlos.com", "owner@example.test", now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mail.EnsureDomain(ctx, fx.rel, p, dnsrec.NewMemWriter(), fx.srv.cfg.MailDeployment, "bab", "titogo", "titogo.bab.oncarlos.com", now); err != nil {
		t.Fatal(err)
	}
	p.SetIdentityStatus("eu-west-1", "titogo.bab.oncarlos.com", mail.Status{DKIM: "SUCCESS", MailFrom: "SUCCESS", Sending: "SUCCESS"})
	if _, err := mail.VerifyDomain(ctx, fx.rel, p, fx.srv.cfg.MailDeployment, "bab", "titogo.bab.oncarlos.com", "eu-west-1", now); err != nil {
		t.Fatal(err)
	}
	if _, err := mail.ApplyGrant(ctx, fx.rel, "bab", "titogo", []string{"titogo.bab.oncarlos.com"}, 50, "tier:free", "tier", now); err != nil {
		t.Fatal(err)
	}
	pub, err := appconfig.ParsePublicKey(fx.srv.cfg.SecretsPub, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mail.Enable(ctx, fx.rel, p, consoleTestSealer(pub, "bab", "titogo"), fx.srv.cfg.MailDeployment, "bab", "titogo", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.relayEnable(ctx, fx.account(t), "titogo", nil, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, fx.rel, "bab", "titogo", "team", "alta",
		map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	return &platformWorld{fx: fx, owner: owner, priv: priv, pub: fx.srv.cfg.SecretsPub}
}

func (w *platformWorld) vars(t *testing.T, env string) map[string]appconfig.Var {
	t.Helper()
	ctx := context.Background()
	if env == "" {
		return appVars(t, w.fx, "titogo")
	}
	m, err := appconfig.LoadEnvironment(ctx, w.fx.rel, "bab", "titogo", env)
	if err != nil {
		t.Fatal(err)
	}
	return m.Vars
}

// TestOwnedEnvironmentReceivesItsOwnPlatformCredentials is §8.17 for mail
// and the relay through the console's hook: the owned bundle gets a mail
// credential and a relay identity, each a value the default bundle does
// not hold, under keys the walks own; and the plaintexts differ too.
func TestOwnedEnvironmentReceivesItsOwnPlatformCredentials(t *testing.T) {
	w := newPlatformWorld(t, "code-team-creds")
	ctx := context.Background()
	w.fx.srv.mintOwnedEnvironmentCredentials(ctx, w.fx.account(t), "titogo", "team")
	def, env := w.vars(t, ""), w.vars(t, "team")
	for _, k := range []string{"TITO_SMTP_USER", "TITO_SMTP_PASS", relayVar} {
		if _, ok := env[k]; !ok {
			t.Fatalf("the owned environment has no %s: %v", k, env)
		}
	}
	assertNoSharedValues(t, def, env, []string{"TITO_SMTP_HOST", "TITO_SMTP_PORT", "TITO_SMTP_FROM"})
	if openSecret(t, w.priv, def["TITO_SMTP_PASS"]) == openSecret(t, w.priv, env["TITO_SMTP_PASS"]) {
		t.Fatal("the environment's SMTP password is the app's")
	}
	if openSecret(t, w.priv, def[relayVar]) == openSecret(t, w.priv, env[relayVar]) {
		t.Fatal("the environment's relay config is the app's")
	}
	rec := relayRecord(t, w.fx, "titogo")
	issue := rec.Environments["team"]
	if issue == nil || issue.Incarnation == rec.Incarnation || issue.IssuedDigest == "" {
		t.Fatalf("relay record environments = %+v", rec.Environments)
	}
	a := relayAuthority(t, w.fx)
	if x, ok := a.LookupIncarnation("bab", "titogo", issue.Incarnation); !ok || x.Environment != "team" {
		t.Fatalf("the aggregate does not carry the environment's identity: %+v", a.Apps)
	}
	if x, ok := a.Lookup("bab", "titogo"); !ok || x.Incarnation != rec.Incarnation {
		t.Fatalf("the app's own entry moved: %+v", a.Apps)
	}
	mrec, _, _ := mail.Get(ctx, w.fx.rel, "bab", "titogo")
	ep := mrec.Environments["team"]
	if ep == nil || ep.IAMUser == mrec.Provisioned.IAMUser || ep.KeyID == mrec.Provisioned.KeyID {
		t.Fatalf("mail record environments = %+v", mrec.Environments)
	}
	// The owned bundle is still owned, still schema 2, and the team's own
	// key is still there.
	m, _, _, _ := appconfig.GetEnvironment(ctx, w.fx.rel, "bab", "titogo", "team")
	if !m.Owned() || m.Schema != 2 || m.Vars["TEAM_ONLY"].Value != "1" {
		t.Fatalf("after the walks: %+v", m)
	}
	// Repeating the hook mints nothing new.
	w.fx.srv.mintOwnedEnvironmentCredentials(ctx, w.fx.account(t), "titogo", "team")
	if again := w.vars(t, "team"); again["TITO_SMTP_USER"].Value != env["TITO_SMTP_USER"].Value || again[relayVar].Envelope != env[relayVar].Envelope {
		t.Fatal("a repeat of the hook re-minted")
	}
}

// assertNoSharedValues is §8.17's rule: no key the walks wrote into the
// owned bundle has a value or envelope that also exists in the default
// bundle, except the public coordinates named in sameByDesign (the SMTP
// host, port and From address are the app's, per §3a's table).
func assertNoSharedValues(t *testing.T, def, env map[string]appconfig.Var, sameByDesign []string) {
	t.Helper()
	allowed := map[string]bool{}
	for _, k := range sameByDesign {
		allowed[k] = true
	}
	defValues := map[string]string{}
	for k, v := range def {
		if v.Value != "" {
			defValues["value:"+v.Value] = k
		}
		if v.Envelope != "" {
			defValues["envelope:"+v.Envelope] = k
		}
	}
	for k, v := range env {
		if allowed[k] || k == "TEAM_ONLY" {
			continue
		}
		if from, ok := defValues["value:"+v.Value]; ok && v.Value != "" {
			t.Errorf("owned %s holds the default bundle's %s value", k, from)
		}
		if from, ok := defValues["envelope:"+v.Envelope]; ok && v.Envelope != "" {
			t.Errorf("owned %s holds the default bundle's %s envelope", k, from)
		}
	}
}

// TestScanAndMailEventsDeliverNothingToAnOwnedEnvironment is §8.17's other
// half, and the objstore walk: the scan callback secret and the mail-events
// key land in the default bundle only, and the store walk's coordinates
// for the owned environment's own store are its own.
func TestScanAndMailEventsDeliverNothingToAnOwnedEnvironment(t *testing.T) {
	w := newPlatformWorld(t, "code-team-nodeliver")
	ctx := context.Background()
	acct := w.fx.account(t)
	pub, _ := appconfig.ParsePublicKey(w.pub, "test")
	// Scan: the callback secret for the app store.
	if _, err := objstore.PutIn(ctx, w.fx.rel, "bab", "titogo", "", &objstore.Record{
		Declared: &objstore.Declared{EnvPrefix: "TITO_S3", At: time.Now(), By: "m"},
		Scanning: &objstore.ScanBlock{Enabled: &objstore.ScanEnabled{}, WebhookGen: 1},
	}, ""); err != nil {
		t.Fatal(err)
	}
	srec, _, _ := objstore.Get(ctx, w.fx.rel, "bab", "titogo")
	if _, err := w.fx.srv.deliverCallbackRevision(ctx, consoleTestSealer(pub, "bab", "titogo"), "bab", "titogo", srec, 1); err != nil {
		t.Fatal(err)
	}
	// Mail events: the verifying key, through the door.
	w.fx.srv.mailPushTarget = func(string, string, string) string { return "https://titogo.bab.oncarlos.com/events" }
	if status, _, out := rawReq(t, http.MethodPut, w.fx.ts.URL+"/api/cli/apps/bab/titogo/email/events/push", w.owner, `{"path":"/events"}`); status != http.StatusOK {
		t.Fatalf("email events push set = %d %s", status, out)
	}
	// Store: the owned environment's own store.
	if _, err := objstore.PutIn(ctx, w.fx.rel, "bab", "titogo", "team", &objstore.Record{Declared: &objstore.Declared{EnvPrefix: "TEAM_S3", At: time.Now(), By: "m"}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := objstore.GrantIn(ctx, w.fx.rel, objstore.NewMemProvisioner("eu-west-1"), objstore.Deployment{Backend: "aws", Region: "eu-west-1", BucketPrefix: "carlos-store-tito-"}, consoleTestSealer(pub, "bab", "titogo"), "bab", "titogo", "team", "op", objstore.GrantSourceOperator, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	def, env := w.vars(t, ""), w.vars(t, "team")
	for _, k := range []string{"TITO_S3_SCAN_CALLBACK_SECRET", MailEventsKeyEnv} {
		if _, ok := def[k]; !ok {
			t.Errorf("the default bundle has no %s: the walk did not run", k)
		}
		if _, ok := env[k]; ok {
			t.Errorf("the owned environment received %s", k)
		}
	}
	if env["TEAM_S3_BUCKET"].Value == "" || env["TEAM_S3_SECRET_KEY"].Envelope == "" {
		t.Errorf("the owned environment's store coordinates did not land: %v", env)
	}
	assertNoSharedValues(t, def, env, []string{"TITO_SMTP_HOST", "TITO_SMTP_PORT", "TITO_SMTP_FROM", "TEAM_S3_REGION"})
	_ = acct
}

// TestReleaseReapsAndRevokingTheCredentialDoesNot is §8.19: releasing an
// owned environment deletes its mail keys and user, takes the five out of
// the bundle, and withdraws its relay identity; revoking the team service
// credential leaves all of it in place.
func TestReleaseReapsAndRevokingTheCredentialDoesNot(t *testing.T) {
	w := newPlatformWorld(t, "code-team-reap")
	ctx := context.Background()
	w.fx.srv.mintOwnedEnvironmentCredentials(ctx, w.fx.account(t), "titogo", "team")
	p := w.fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner)
	mrec, _, _ := mail.Get(ctx, w.fx.rel, "bab", "titogo")
	user := mrec.Environments["team"].IAMUser
	teamTok := teamToken(t, w.fx.st, OpsAccountID, "alta-titogo", "titogo", "alta")
	if status, out := getJSON(t, w.fx.ts.URL+"/api/cli/apps/bab/titogo/config?environment=team", teamTok); status != http.StatusOK {
		t.Fatalf("team reads = %d %v", status, out)
	}
	// Revoke the credential: the environment keeps everything.
	if err := w.fx.st.RevokeServicePrincipal(OpsAccountID, "alta-titogo", time.Now()); err != nil {
		t.Fatal(err)
	}
	if u := p.Users[user]; u == nil || u.Deleted || len(u.Keys) != 1 {
		t.Fatalf("revoking the credential touched the environment's mail user: %+v", u)
	}
	if _, ok := w.vars(t, "team")[relayVar]; !ok {
		t.Fatal("revoking the credential withdrew the relay identity")
	}
	// Release: everything minted for the environment goes.
	if status, _, out := rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/environments/team/release", w.owner, ""); status != http.StatusOK {
		t.Fatalf("release = %d %s", status, out)
	}
	if u := p.Users[user]; u != nil && !u.Deleted {
		t.Fatalf("release left the environment's mail user: %+v", u)
	}
	mrec, _, _ = mail.Get(ctx, w.fx.rel, "bab", "titogo")
	if mrec.Environments != nil {
		t.Fatalf("mail record still names the environment: %+v", mrec.Environments)
	}
	env := w.vars(t, "team")
	for _, k := range []string{"TITO_SMTP_USER", "TITO_SMTP_PASS", relayVar} {
		if _, ok := env[k]; ok {
			t.Errorf("release left %s in the environment", k)
		}
	}
	if env["TEAM_ONLY"].Value != "1" {
		t.Error("release took the team's own key")
	}
	rrec := relayRecord(t, w.fx, "titogo")
	if rrec.Environments != nil {
		t.Fatalf("relay record still names the environment: %+v", rrec.Environments)
	}
	for _, x := range relayAuthority(t, w.fx).Apps {
		if x.Environment == "team" {
			t.Fatal("the aggregate still carries the released environment")
		}
	}
	// The app's own credentials are untouched.
	if u := p.Users[mrec.Provisioned.IAMUser]; u == nil || u.Deleted {
		t.Fatal("release touched the app's mail user")
	}
	if _, ok := w.vars(t, "")[relayVar]; !ok {
		t.Fatal("release took the app's relay config")
	}
	// Disabling the relay for the app reaps an environment's identity too.
	if err := appconfig.SetEnvironmentOwner(ctx, w.fx.rel, "bab", "titogo", "team", "alta", nil); err != nil {
		t.Fatal(err)
	}
	w.fx.srv.mintOwnedEnvironmentCredentials(ctx, w.fx.account(t), "titogo", "team")
	if _, ok := w.vars(t, "team")[relayVar]; !ok {
		t.Fatal("re-adopt did not re-issue")
	}
	if _, err := w.fx.srv.relayDisable(ctx, w.fx.account(t), "titogo", "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.vars(t, "team")[relayVar]; ok {
		t.Fatal("disabling the app's relay left the environment's identity")
	}
	// And tearing the app's mail down deletes the environment's user.
	mrec, _, _ = mail.Get(ctx, w.fx.rel, "bab", "titogo")
	user = mrec.Environments["team"].IAMUser
	if err := mail.Teardown(ctx, w.fx.rel, p, dnsrec.NewMemWriter(), w.fx.srv.cfg.MailDeployment, "bab", "titogo"); err != nil {
		t.Fatal(err)
	}
	if u := p.Users[user]; u != nil && !u.Deleted {
		t.Fatal("mail teardown left the environment's user")
	}
}

// TestScanRefusesAStoreBoundToAnOwnedEnvironment pins §3a's scan row: a
// store record naming an owned environment is refused by the scan doors'
// record read, and the app store (which no scope can own) passes.
func TestScanRefusesAStoreBoundToAnOwnedEnvironment(t *testing.T) {
	fx, _ := storeFixture(t, "code-team-scan")
	ctx := context.Background()
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, fx.rel, "bab", "titogo", "team", "alta",
		map[string]appconfig.Var{"X": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if ref := fx.srv.scanOwnedEnvironmentRefusal(ctx, "bab", "titogo", &objstore.Record{Environment: "team"}); ref == nil || ref.Status != http.StatusConflict || !strings.Contains(ref.Msg, "alta") {
		t.Fatalf("owned environment store = %v, want 409 naming the scope", ref)
	}
	if ref := fx.srv.scanOwnedEnvironmentRefusal(ctx, "bab", "titogo", &objstore.Record{Environment: "plain"}); ref != nil {
		t.Fatalf("unowned environment store = %v", ref)
	}
	if ref := fx.srv.scanOwnedEnvironmentRefusal(ctx, "bab", "titogo", &objstore.Record{}); ref != nil {
		t.Fatalf("app store = %v", ref)
	}
	// The scan doors read the app store and nothing else: pinned in the
	// source, so a door that starts naming an environment meets this.
	src := scanCLISource(t)
	fd := src.funcs["scanRecord"]
	if fd == nil {
		t.Fatal("scanRecord not found")
	}
	if !callsSelector(fd.Body, "Get") || callsSelector(fd.Body, "GetIn") || !callsSelector(fd.Body, "scanOwnedEnvironmentRefusal") {
		t.Error("scanRecord no longer reads the app store through objstore.Get with the owned-environment refusal")
	}
}

// TestApplyCallersAreTheKnownWalks is §8.18: every appconfig.Apply,
// ApplyEnvironment and ApplyEnvironmentOwned caller (and every other bundle
// writer named in the switch below, the conditional ApplyIf and
// ApplyEnvironmentOwnedIf of #522 included) outside
// internal/console and internal/appconfig is one of the two walks, and
// the console's own callers are exactly the files pinned here, so a new
// writer into bundles cannot appear unreviewed.
func TestApplyCallersAreTheKnownWalks(t *testing.T) {
	root := repoRoot(t)
	callers := map[string]map[string]bool{} // file -> function names called
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "appconfig" {
				return true
			}
			switch sel.Sel.Name {
			case "Apply", "ApplyEnvironment", "ApplyAtVersion", "ApplyEnvironmentOwned", "SetEnv", "SetSecret", "SaveEnvironment", "SetEnvironmentOwner", "ForkEnvironment", "ApplyInstance",
				// #522's conditional writers: the same bundles, the same CAS,
				// with a version precondition and a receipt.
				"ApplyIf", "ApplyEnvironmentOwnedIf":
				if callers[rel] == nil {
					callers[rel] = map[string]bool{}
				}
				callers[rel][sel.Sel.Name] = true
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Outside the console and appconfig: the two walks, each with its
	// disposition under §3a.
	want := map[string]string{
		"internal/mail/walk.go":       "ApplyEnvironment", // writeSMTPEnvIn: the SMTP five, per owned environment
		"internal/mail/submission.go": "ApplyIf",          // DeliverMailFromIn, SwitchOn, SwitchOff: <stem>_MAIL_FROM in place of the five (default bundle and owned environments); applyBundle also serves unsetSMTPEnvIn (walk_environment.go), which only takes mail's own names out, on reap and undeclare
		"internal/objstore/walk.go":   "ApplyEnvironment", // writeEnv/unsetDelivered: per-environment store coordinates
	}
	for file, calls := range callers {
		if strings.HasPrefix(file, "internal/console/") || strings.HasPrefix(file, "internal/appconfig/") {
			continue
		}
		if _, ok := want[file]; !ok {
			t.Errorf("%s calls appconfig %v: a new writer into config bundles; give it a disposition under §3a and pin it here", file, keysOf(calls))
		}
	}
	for file, call := range want {
		if !callers[file][call] {
			t.Errorf("%s no longer calls appconfig.%s; the pin is stale", file, call)
		}
	}
	// The console's own callers, by name: relay identities, the mail
	// events key and the image key (default bundle only), the scan callback secret (default
	// bundle only), the inference credential (default bundle only), the
	// config doors, and the ownership doors.
	consoleWant := []string{
		"internal/console/apiconfig.go",     // the config doors through ApplyIf, a team's through ApplyEnvironmentOwnedIf
		"internal/console/apienv.go",        // adopt, release and fork
		"internal/console/apiimages.go",     // CARLOS_IMAGE_KEY, default bundle only (edge image resize spec §5)
		"internal/console/apimail.go",       // CARLOS_MAIL_EVENTS_KEY, default bundle only
		"internal/console/apiscan.go",       // the scan callback secret's removal, default bundle only
		"internal/console/configwrite.go",   // writeConfig, the config write every config door shares
		"internal/console/inference_ops.go", // CARLOS_INFERENCE, default bundle only (inference spec §2.1)
		"internal/console/relayenv.go",      // CARLOS_RELAY per owned environment
		"internal/console/relayops.go",      // CARLOS_RELAY for the app
		"internal/console/scankeysync.go",   // the scan callback secret, default bundle only
	}
	var consoleGot []string
	for file := range callers {
		if strings.HasPrefix(file, "internal/console/") {
			consoleGot = append(consoleGot, file)
		}
	}
	sort.Strings(consoleGot)
	if strings.Join(consoleGot, "\n") != strings.Join(consoleWant, "\n") {
		t.Errorf("console callers of appconfig writers =\n%s\nwant\n%s", strings.Join(consoleGot, "\n"), strings.Join(consoleWant, "\n"))
	}
	// The default-bundle-only callers write through Apply and never
	// ApplyEnvironment, ApplyEnvironmentOwned, ApplyAtVersion or ApplyIf
	// (which take an environment) or ApplyEnvironmentOwnedIf: the scan
	// secret, the mail-events key and CARLOS_INFERENCE are not delivered to
	// an owned environment.
	for _, file := range []string{"internal/console/apimail.go", "internal/console/scankeysync.go", "internal/console/apiscan.go", "internal/console/inference_ops.go", "internal/console/apiimages.go"} {
		if callers[file]["ApplyEnvironment"] || callers[file]["ApplyEnvironmentOwned"] || callers[file]["ApplyAtVersion"] ||
			callers[file]["ApplyIf"] || callers[file]["ApplyEnvironmentOwnedIf"] {
			t.Errorf("%s writes a named environment; §3a delivers its value to the default bundle only", file)
		}
	}
}

// repoRoot walks up from the test's directory to the module root.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

var _ = release.OpsAccount
