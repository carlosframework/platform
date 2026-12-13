package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// submissionWorld is newPlatformWorld (titogo in bab: mail declared under
// TITO_SMTP, enabled against a verified domain with a configuration set,
// and owned environment `team` with its own credential) plus one instance
// record, a declared build v2 and an undeclared v1.
type submissionWorld struct {
	*platformWorld
	host string
}

const submissionHost = "a.titogo.example.com"

func newSubmissionWorld(t *testing.T, code string) *submissionWorld {
	t.Helper()
	w := newPlatformWorld(t, code)
	ctx := context.Background()
	w.fx.srv.mintOwnedEnvironmentCredentials(ctx, w.fx.account(t), "titogo", "team")
	if err := provision.CreateRecord(ctx, w.fx.rel, provision.Record{Schema: 1, Host: submissionHost, Slug: "a", App: "titogo",
		Account: "bab", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct{ version, mail string }{{"v1", ""}, {"v2", "submit"}} {
		if err := release.Ship(ctx, w.fx.rel, "bab", release.Manifest{
			Schema: 1, App: "titogo", Version: v.version, Kind: "binary", BuiltAt: "2026-11-13T10:00:00Z", Mail: v.mail,
			Artifacts: map[string]release.Artifact{"linux-amd64": {File: "titogo"}},
		}, map[string][]byte{"linux-amd64": []byte("bin " + v.version)}); err != nil {
			t.Fatal(err)
		}
	}
	return &submissionWorld{platformWorld: w, host: submissionHost}
}

func (w *submissionWorld) promote(t *testing.T, version string) {
	t.Helper()
	if err := release.Promote(context.Background(), w.fx.rel, w.fx.priv, "bab", "titogo", "stable", version); err != nil {
		t.Fatal(err)
	}
}

// box writes a fresh box report naming the route at version, armed or not.
func (w *submissionWorld) box(t *testing.T, label, version string, armed bool) {
	t.Helper()
	b := status.CollectBox(nil, status.Probes{MachineID: label}, time.Now())
	b.Label = label
	b.Metrics = &status.BoxMetrics{RouteVersions: map[string]string{w.host: version}, MailerArmed: armed}
	if err := status.WriteBox(context.Background(), w.fx.rel, b); err != nil {
		t.Fatal(err)
	}
}

func (w *submissionWorld) submit(t *testing.T, on bool) (int, string) {
	t.Helper()
	status, _, out := rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/email/submission", w.owner, fmt.Sprintf(`{"on":%v}`, on))
	return status, out
}

func (w *submissionWorld) sender(t *testing.T) *mail.Sender {
	t.Helper()
	sn, _, err := mail.GetSender(context.Background(), w.fx.rel, "bab", "titogo", mail.SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	return sn
}

// Test 8.8: the switch's preconditions refuse, in order, each with its
// copy, before anything is written; all met, it switches, bumps the serial
// and requests the restart. A flat route is not a refusal (decision 7):
// nothing here looks at the layout.
func TestSubmissionDoorPreconditions(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-door")
	refused := func(name, want string) {
		t.Helper()
		status, out := w.submit(t, true)
		if status != http.StatusConflict || !strings.Contains(out, want) {
			t.Fatalf("%s: %d %s, want 409 containing %q", name, status, out, want)
		}
		if mail.Switched(w.sender(t)) {
			t.Fatalf("%s: the refusal switched the app", name)
		}
	}
	w.promote(t, "v2")
	refused("no box reports the route", "Can't confirm instance "+submissionHost)
	w.box(t, "box-1", "v1", true)
	refused("the route runs an undeclared build", "Instance "+submissionHost+" runs build v1")
	w.box(t, "box-1", "v2", true)
	w.promote(t, "v1")
	refused("the channel heads an undeclared build", "Channel stable points at build v1")
	w.promote(t, "v2")
	w.box(t, "box-1", "v2", false)
	refused("the box's mailer is not armed", "Server box-1 hosts this app")
	w.box(t, "box-1", "v2", true)

	// No event ingest on the deployment.
	dep := w.fx.srv.cfg.MailDeployment
	w.fx.srv.cfg.MailDeployment.SNSTopicARN = ""
	refused("no SES event destination", "no SES event destination")
	w.fx.srv.cfg.MailDeployment = dep

	// A sender that sends as a tenant, with nothing associated (the domain
	// walk associated both; take them off).
	dom, _, err := mail.GetDomain(context.Background(), w.fx.rel, "bab", "titogo.bab.oncarlos.com")
	if err != nil || dom == nil {
		t.Fatalf("domain: %v", err)
	}
	st := dom.Regions["eu-west-1"]
	csARN, _ := mail.ConfigSetARN(st.IdentityARN, st.ConfigSet)
	p := w.fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner)
	for _, arn := range []string{st.IdentityARN, csARN} {
		if err := p.DisassociateTenantResource(context.Background(), mail.TenantName("bab"), arn); err != nil {
			t.Fatal(err)
		}
	}
	setSenderField(t, w, func(raw map[string]any) { raw["tenant_arn"] = "arn:aws:ses:eu-west-1:1:tenant/carlos-bab/x" })
	refused("an unassociated tenant", "isn't associated with it")
	// Associated, identity and configuration set both, the tenant step passes
	// (the switch below runs with the tenant set).
	if err := p.AssociateTenantResource(context.Background(), mail.TenantName("bab"), st.IdentityARN); err != nil {
		t.Fatal(err)
	}
	refused("only the identity associated", csARN)
	if err := p.AssociateTenantResource(context.Background(), mail.TenantName("bab"), csARN); err != nil {
		t.Fatal(err)
	}

	// A prefix the transport cannot name.
	setSenderField(t, w, func(raw map[string]any) { raw["declared"].(map[string]any)["env_prefix"] = "TITO" })
	refused("a prefix not ending in _SMTP", "does not end in _SMTP")
	setSenderField(t, w, func(raw map[string]any) { raw["declared"].(map[string]any)["env_prefix"] = "TITO_SMTP" })

	serialBefore := readSerialForTest(t, w.fx)
	status, out := w.submit(t, true)
	if status != http.StatusOK {
		t.Fatalf("all preconditions met: %d %s", status, out)
	}
	var reply apiSubmissionReply
	if err := json.Unmarshal([]byte(out), &reply); err != nil || !reply.On || !reply.RestartRequested {
		t.Fatalf("reply %s: %v", out, err)
	}
	if !mail.Switched(w.sender(t)) {
		t.Fatal("the door answered 200 and the app is not switched")
	}
	if readSerialForTest(t, w.fx) == serialBefore {
		t.Fatal("the serial did not move")
	}
	if _, _, err := w.fx.rel.Get(context.Background(), release.RestartGenKey("bab", "titogo")); err != nil {
		t.Fatalf("no restart was requested: %v", err)
	}
}

// setSenderField edits the app sender record in place.
func setSenderField(t *testing.T, w *submissionWorld, edit func(map[string]any)) {
	t.Helper()
	ctx := context.Background()
	key := mailwire.SenderKey("bab", "titogo", mailwire.SenderAppID)
	body, etag, err := w.fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	edit(raw)
	out, _ := json.Marshal(raw)
	if _, err := w.fx.rel.Put(ctx, key, out, etag); err != nil {
		t.Fatal(err)
	}
}

// switchOn passes every precondition and switches through the door.
func (w *submissionWorld) switchOn(t *testing.T) {
	t.Helper()
	w.promote(t, "v2")
	w.box(t, "box-1", "v2", true)
	if status, out := w.submit(t, true); status != http.StatusOK {
		t.Fatalf("switch on: %d %s", status, out)
	}
}

// renderEnv is the env file a box would write for env ("" the default).
func (w *submissionWorld) renderEnv(t *testing.T, env string) string {
	t.Helper()
	ctx := context.Background()
	var (
		m   *appconfig.Manifest
		err error
	)
	if env == "" {
		m, err = appconfig.Get(ctx, w.fx.rel, "bab", "titogo")
	} else {
		m, err = appconfig.LoadEnvironment(ctx, w.fx.rel, "bab", "titogo", env)
	}
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(w.priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	out, err := appconfig.RenderEnv(m, appconfigtest.Keys(t, priv, nil), appconfig.Binding{Account: "bab", App: "titogo"})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// Test 8.1, golden: after the switch no rendered environment of the app
// holds a sending credential, and every one holds the From variable the
// submit transport reads, named TrimSuffix(prefix, "_SMTP") + "_MAIL_FROM"
// (TITO_MAIL_FROM, never TITO_SMTP_MAIL_FROM): the default bundle, an owned
// environment that existed at the flip, and one created after it through
// the real team door (round 1 P1-1).
func TestSwitchedAppRendersNoCredential(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-render")
	w.switchOn(t)
	team := teamToken(t, w.fx.st, OpsAccountID, "alta-titogo", "titogo", "alta")
	body := `{"environment":"crew","set":{"TEAM_ONLY":{"kind":"env","value":"1"}}}`
	if status, _, out := rawReq(t, http.MethodPut, w.fx.ts.URL+"/api/cli/apps/bab/titogo/config", team, body); status != http.StatusOK {
		t.Fatalf("team creates an environment after the flip: %d %s", status, out)
	}
	for _, env := range []string{"", "team", "crew"} {
		got := w.renderEnv(t, env)
		for _, line := range strings.Split(got, "\n") {
			if strings.HasPrefix(line, "TITO_SMTP_") || strings.HasPrefix(line, "AWS_") {
				t.Errorf("environment %q renders %q", env, line)
			}
		}
		if !strings.Contains(got, "TITO_MAIL_FROM=noreply@titogo.bab.oncarlos.com\n") {
			t.Errorf("environment %q has no TITO_MAIL_FROM:\n%s", env, got)
		}
		if strings.Contains(got, "TITO_SMTP_MAIL_FROM") {
			t.Errorf("environment %q names the From variable with the _SMTP suffix kept", env)
		}
	}
}

// Round 1 P1-1: while switched, an owned environment brought into being
// gets no IAM user, no key and no caller index entry, only the From
// variable; releasing it removes that, leaving none of the six names.
func TestMintOwnedEnvironmentWhileSwitched(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-mint")
	w.switchOn(t)
	ctx := context.Background()
	p := w.fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner)
	usersBefore := len(p.Users)
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, w.fx.rel, "bab", "titogo", "crew", "alta", map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.fx.srv.mintOwnedEnvironmentMail(ctx, w.fx.account(t), "titogo", "crew"); err != nil {
		t.Fatal(err)
	}
	if len(p.Users) != usersBefore {
		t.Fatalf("a switched app's new environment got an IAM user: %d -> %d", usersBefore, len(p.Users))
	}
	if who, _ := mail.GetCallerIndex(ctx, w.fx.rel, mail.EnvironmentUserName("bab", "titogo", "crew")); who != nil {
		t.Fatalf("a caller index entry was written: %+v", who)
	}
	vars := w.vars(t, "crew")
	if vars["TITO_MAIL_FROM"].Value != "noreply@titogo.bab.oncarlos.com" {
		t.Fatalf("crew vars %v", vars)
	}
	if err := w.fx.srv.reapOwnedEnvironmentCredentials(ctx, w.fx.account(t), "titogo", "crew"); err != nil {
		t.Fatal(err)
	}
	vars = w.vars(t, "crew")
	host, port, user, pass, from := mail.EnvNames("TITO_SMTP")
	for _, k := range []string{host, port, user, pass, from, "TITO_MAIL_FROM"} {
		if _, ok := vars[k]; ok {
			t.Errorf("after release crew still holds %s", k)
		}
	}
}

// Guard tests 17 and 19, the switched-app case: the owned environment that
// existed at the flip holds no mail credential once switched, and its
// release reaps nothing that is not there.
func TestSwitchedOwnedEnvironmentHoldsNoCredentialAndReleaseReapsNothing(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-guards")
	ctx := context.Background()
	p := w.fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner)
	mrec, _, _ := mail.Get(ctx, w.fx.rel, "bab", "titogo")
	envUser := mrec.Environments["team"].IAMUser
	w.switchOn(t)
	if u := p.Users[envUser]; u != nil && !u.Deleted {
		t.Fatalf("the switch left the environment's IAM user: %+v", u)
	}
	env := w.vars(t, "team")
	for _, k := range []string{"TITO_SMTP_USER", "TITO_SMTP_PASS", "TITO_SMTP_HOST", "TITO_SMTP_PORT", "TITO_SMTP_FROM"} {
		if _, ok := env[k]; ok {
			t.Errorf("the switched environment still holds %s", k)
		}
	}
	deleted := 0
	for _, u := range p.Users {
		if u.Deleted {
			deleted++
		}
	}
	if status, _, out := rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/environments/team/release", w.owner, ""); status != http.StatusOK {
		t.Fatalf("release = %d %s", status, out)
	}
	after := 0
	for _, u := range p.Users {
		if u.Deleted {
			after++
		}
	}
	if after != deleted {
		t.Fatalf("release reaped %d more users", after-deleted)
	}
	if _, ok := w.vars(t, "team")["TITO_MAIL_FROM"]; ok {
		t.Fatal("release left TITO_MAIL_FROM")
	}
	if u := p.Users[mrec.Provisioned.IAMUser]; u == nil || u.Deleted {
		t.Fatal("the app-level user is kept through the overlap week")
	}
}

// Switching off restores the credential everywhere and removes the From
// variable, through the door.
func TestSubmissionDoorSwitchOff(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-off")
	w.switchOn(t)
	if status, out := w.submit(t, false); status != http.StatusOK {
		t.Fatalf("switch off: %d %s", status, out)
	}
	if mail.Switched(w.sender(t)) {
		t.Fatal("still switched")
	}
	for _, env := range []string{"", "team"} {
		got := w.renderEnv(t, env)
		if !strings.Contains(got, "TITO_SMTP_USER=") || strings.Contains(got, "TITO_MAIL_FROM=") {
			t.Errorf("environment %q after switch-off:\n%s", env, got)
		}
	}
}

// readSerialForTest is control/serial's value.
func readSerialForTest(t *testing.T, fx *consoleFixture) int64 {
	t.Helper()
	doc, _, err := release.ReadSerial(context.Background(), fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	return doc.Serial
}

// Review P3: a caller-class send the console failed to record holds the
// reap. The gap is pending in memory (the reap's counts refuse), and once
// a write succeeds it is written as an "unrecorded" row the reap reads.
func TestMailCallerGapHoldsTheReap(t *testing.T) {
	fx := newConsoleFixture(t)
	st := fx.st
	ctx := context.Background()
	if _, err := st.CreateAppIn(OpsAccountID, "titogo", "bill@tito.io", time.Now().AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	var g mailCallerGapSet
	g.note(release.OpsAccount, "titogo", "2026-11-10")
	if !g.pending(release.OpsAccount, "titogo", "2026-11-06") || g.pending(release.OpsAccount, "titogo", "2026-11-11") || g.pending(release.OpsAccount, "other", "2026-11-01") {
		t.Fatal("pending does not follow the gap's app and day")
	}
	fail := func(context.Context, string, string, string, string) error { return fmt.Errorf("db down") }
	g.flush(ctx, fail)
	if !g.pending(release.OpsAccount, "titogo", "2026-11-06") {
		t.Fatal("a failed flush dropped the gap")
	}
	g.flush(ctx, st.RecordMailCallerSend)
	if g.pending(release.OpsAccount, "titogo", "2026-11-06") {
		t.Fatal("a successful flush kept the gap")
	}
	got, err := st.MailCallerSends(ctx, release.OpsAccount, "titogo", "2026-11-06")
	if err != nil || got[mail.CallerClassUnrecorded] != 1 {
		t.Fatalf("the gap was not written as an unrecorded row: %v %v", got, err)
	}

	// The reap's read: a gap the store still refuses holds it; once
	// written, the read answers, unrecorded row and all.
	fx.srv.mailCallerGaps.note(release.OpsAccount, "titogo", "2026-11-12")
	if _, err := fx.srv.mailCallerCounts(ctx, release.OpsAccount, "titogo", "2026-11-06", fail); err == nil {
		t.Fatal("the reap read counts past a gap not yet written")
	}
	got, err = fx.srv.mailCallerCounts(ctx, release.OpsAccount, "titogo", "2026-11-06", st.RecordMailCallerSend)
	if err != nil || got[mail.CallerClassUnrecorded] != 2 {
		t.Fatalf("after the write: %v %v, want two unrecorded days", got, err)
	}
}

// Review P3, three gates with no test before: the door's 409 for an app
// declared but not enabled, the From domain by the mailer's own rule (no
// configuration set; a record that does not list the app), and the serve
// gate's read of the switch, which fails closed.
func TestSubmissionDoorMoreRefusals(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-more")
	w.promote(t, "v2")
	w.box(t, "box-1", "v2", true)
	refused := func(name, want string) {
		t.Helper()
		status, out := w.submit(t, true)
		if status != http.StatusConflict || !strings.Contains(out, want) {
			t.Fatalf("%s: %d %s, want 409 containing %q", name, status, out, want)
		}
	}
	// Not enabled: declared, no provisioned block, not switched.
	var saved any
	setSenderField(t, w, func(raw map[string]any) { saved = raw["provisioned"]; delete(raw, "provisioned") })
	refused("declared but not enabled", "Email is not enabled for this app")
	setSenderField(t, w, func(raw map[string]any) { raw["provisioned"] = saved })

	// The From domain as the mailer reads it.
	ctx := context.Background()
	key := mailwire.DomainKey("bab", "titogo.bab.oncarlos.com")
	body, etag, err := w.fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(f func(map[string]any)) {
		t.Helper()
		var raw map[string]any
		_ = json.Unmarshal(body, &raw)
		f(raw)
		out, _ := json.Marshal(raw)
		if etag, err = w.fx.rel.Put(ctx, key, out, etag); err != nil {
			t.Fatal(err)
		}
	}
	edit(func(raw map[string]any) {
		raw["regions"].(map[string]any)["eu-west-1"].(map[string]any)["config_set"] = ""
	})
	refused("no configuration set", "has no configuration set in eu-west-1")
	edit(func(raw map[string]any) {
		r := raw["regions"].(map[string]any)["eu-west-1"].(map[string]any)
		r["config_set"], r["identity_arn"] = "carlos-titogo", "not-an-arn"
	})
	refused("an identity ARN no set can be named from", "Can't name the configuration set")
	edit(func(raw map[string]any) { raw["apps"] = []string{"sheets"} })
	refused("a domain record that does not list the app", "the platform's mailer would refuse it")
	edit(func(raw map[string]any) {
		raw["regions"].(map[string]any)["eu-west-1"].(map[string]any)["status"] = mail.StatusPending
	})
	refused("a domain not verified", "the platform's mailer would refuse it")
	edit(func(map[string]any) {})
	if status, out := w.submit(t, true); status != http.StatusOK {
		t.Fatalf("restored: %d %s", status, out)
	}

	// The serve gate's read of the switch fails closed: an unreadable
	// sender record is a 502, never "off". The judgement is made under the
	// app lock, which it refuses without (ruled 2026-11-14).
	judge := func(version string) *doorRefusal {
		defer w.fx.srv.lockApp("bab", "titogo")()
		return w.fx.srv.judgeServing(ctx, "bab", "titogo", servingChange{version: version})
	}
	if ref := w.fx.srv.judgeServing(ctx, "bab", "titogo", servingChange{version: "v2"}); ref == nil || ref.Status != http.StatusInternalServerError {
		t.Fatalf("judged without the app lock: %+v, want the 500 refusal", ref)
	}
	if ref := judge("v1"); ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("switched, undeclared v1: %+v", ref)
	}
	if ref := judge("v-missing"); ref == nil || ref.Status != http.StatusBadGateway {
		t.Fatalf("switched, unreadable manifest: %+v, want 502", ref)
	}
	sk := mailwire.SenderKey("bab", "titogo", mailwire.SenderAppID)
	_, setag, _ := w.fx.rel.Get(ctx, sk)
	if _, err := w.fx.rel.Put(ctx, sk, []byte("{not json"), setag); err != nil {
		t.Fatal(err)
	}
	if ref := judge("v2"); ref == nil || ref.Status != http.StatusBadGateway {
		t.Fatalf("unreadable sender: %+v, want 502", ref)
	}
}

// TestReapWaitsOnAnUnrecordedSend (Task 6 review P3): the console's reap
// reads the caller-class counts through the gap set, so a send the console
// could not count holds it, as an unrecorded day, until that day leaves
// the window; with no gap, the same app is reaped.
func TestReapWaitsOnAnUnrecordedSend(t *testing.T) {
	for _, gap := range []bool{true, false} {
		w := newSubmissionWorld(t, fmt.Sprintf("code-submission-reap-%v", gap))
		w.promote(t, "v2")
		w.box(t, "box-1", "v2", true)
		if status, out := w.submit(t, true); status != http.StatusOK {
			t.Fatalf("switch on: %d %s", status, out)
		}
		ctx := context.Background()
		now := time.Now().UTC().AddDate(0, 0, 8)
		if err := w.fx.st.RecordMailCallerSend(ctx, "bab", "titogo", now.AddDate(0, 0, -1).Format("2006-01-02"), mail.CallerClassMailer); err != nil {
			t.Fatal(err)
		}
		if gap {
			w.fx.srv.mailCallerGaps.note("bab", "titogo", now.AddDate(0, 0, -2).Format("2006-01-02"))
		}
		if err := w.fx.srv.reapSubmittedAppUsers(ctx, w.fx.account(t), now); err != nil {
			t.Fatalf("gap %v: reap: %v", gap, err)
		}
		sn, _, err := mail.GetSender(ctx, w.fx.rel, "bab", "titogo", mail.SenderAppID)
		if err != nil {
			t.Fatal(err)
		}
		if reaped := sn.Provisioned == nil; reaped == gap {
			t.Fatalf("gap %v: reaped %v", gap, reaped)
		}
	}
}

// Task 6 review P3: the mailer sends from any granted domain it accepts,
// not only the declared From's, so the door checks each one: its
// configuration set must be nameable and, for a tenant sender, associated
// with the tenant. A granted domain the mailer would refuse is not checked.
func TestSubmissionDoorChecksEveryGrantedDomain(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-granted")
	w.promote(t, "v2")
	w.box(t, "box-1", "v2", true)
	ctx := context.Background()
	refused := func(name, want string) {
		t.Helper()
		status, out := w.submit(t, true)
		if status != http.StatusConflict || !strings.Contains(out, want) {
			t.Fatalf("%s: %d %s, want 409 containing %q", name, status, out, want)
		}
	}
	const other = "news.example.com"
	putOther := func(identity, configSet, status string) {
		t.Helper()
		key := mailwire.DomainKey("bab", other)
		_, etag, _ := w.fx.rel.Get(ctx, key)
		body, _ := json.Marshal(mail.DomainRecord{Domain: other, Kind: mail.KindCustom, Apps: []string{"titogo"},
			Regions: map[string]*mail.RegionState{"eu-west-1": {IdentityARN: identity, ConfigSet: configSet, Status: status}}})
		if _, err := w.fx.rel.Put(ctx, key, body, etag); err != nil {
			t.Fatal(err)
		}
	}
	setSenderField(t, w, func(raw map[string]any) {
		g := raw["grant"].(map[string]any)
		g["domains"] = append(g["domains"].([]any), other)
	})
	// Not verified: the mailer refuses it, so the door does not look.
	putOther("not-an-arn", "carlos-news", mail.StatusPending)
	if status, out := w.submit(t, true); status != http.StatusOK {
		t.Fatalf("an unsendable granted domain: %d %s", status, out)
	}
	if status, out := w.submit(t, false); status != http.StatusOK {
		t.Fatalf("off: %d %s", status, out)
	}
	putOther("not-an-arn", "carlos-news", mail.StatusVerified)
	refused("a sendable granted domain with an unnameable set", "Can't name the configuration set of "+other)

	identity := "arn:aws:ses:eu-west-1:1:identity/" + other
	putOther(identity, "carlos-news", mail.StatusVerified)
	setSenderField(t, w, func(raw map[string]any) { raw["tenant_arn"] = "arn:aws:ses:eu-west-1:1:tenant/carlos-bab/x" })
	refused("a granted domain not associated with the tenant", identity)
	p := w.fx.srv.cfg.MailProvisioner.(*mail.MemProvisioner)
	csARN, _ := mail.ConfigSetARN(identity, "carlos-news")
	for _, arn := range []string{identity, csARN} {
		if err := p.AssociateTenantResource(ctx, mail.TenantName("bab"), arn); err != nil {
			t.Fatal(err)
		}
	}
	if status, out := w.submit(t, true); status != http.StatusOK {
		t.Fatalf("every granted domain associated: %d %s", status, out)
	}
}

// P2-4 (ruled 2026-11-14), the team config door: a team credential's
// config write that brings an owned environment into being while the app
// is switched, whose From cannot be delivered, answers 502 with the
// remedy, never 200; the environment it wrote has no From, and an instance
// cannot be created into it.
func TestTeamConfigDoorAnswersAFailedFrom(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-team-from")
	w.switchOn(t)
	faults := &simFaultStore{base: w.fx.srv.cfg.Releases, prefix: "apps/bab/titogo/"}
	w.fx.srv.cfg.Releases = faults
	// The new environment's first write makes it; the second is its From.
	faults.armMatching("environments/crew.json", 2)
	team := teamToken(t, w.fx.st, OpsAccountID, "alta-titogo", "titogo", "alta")
	body := `{"environment":"crew","set":{"TEAM_ONLY":{"kind":"env","value":"1"}}}`
	status, _, out := rawReq(t, http.MethodPut, w.fx.ts.URL+"/api/cli/apps/bab/titogo/config", team, body)
	if status != http.StatusBadGateway || !strings.Contains(out, "its From address couldn't be delivered") {
		t.Fatalf("team config create with the From's write failing: %d %s, want 502 naming the From", status, out)
	}
	if vars := w.vars(t, "crew"); vars["TITO_MAIL_FROM"].Value != "" {
		t.Fatalf("crew holds a From after its write failed: %v", vars)
	}
}

// Fable P2-5: the reap runs from the hourly pass whatever governs the
// account. With no plan catalog (as here) planGracePass measures nothing,
// and still reaps a switched app's app-level user after the week.
func TestReapRunsThroughTheGracePassWithoutACatalog(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-reap-pass")
	if w.fx.srv.cfg.PlanCatalog != nil {
		t.Fatal("the fixture has a plan catalog; this test needs none")
	}
	w.promote(t, "v2")
	w.box(t, "box-1", "v2", true)
	if status, out := w.submit(t, true); status != http.StatusOK {
		t.Fatalf("switch on: %d %s", status, out)
	}
	ctx := context.Background()
	now := time.Now().UTC().AddDate(0, 0, 8)
	if err := w.fx.st.RecordMailCallerSend(ctx, "bab", "titogo", now.AddDate(0, 0, -1).Format("2006-01-02"), mail.CallerClassMailer); err != nil {
		t.Fatal(err)
	}
	w.fx.srv.planGracePass(ctx, now)
	sn, _, err := mail.GetSender(ctx, w.fx.rel, "bab", "titogo", mail.SenderAppID)
	if err != nil {
		t.Fatal(err)
	}
	if sn.Provisioned != nil {
		t.Fatal("the grace pass with no catalog did not reap the app-level user")
	}
}

// Fable P2-6: during the overlap week a switched app's bundles hold the
// From and not the five, by design: the status reply reports no drift.
func TestEmailStatusSwitchedReportsNoDrift(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-status-drift")
	w.switchOn(t)
	if w.sender(t).Provisioned == nil {
		t.Fatal("the overlap week's app-level user is gone already")
	}
	status, _, out := rawReq(t, http.MethodGet, w.fx.ts.URL+"/api/cli/apps/bab/titogo/email", w.owner, "")
	if status != http.StatusOK {
		t.Fatalf("status: %d %s", status, out)
	}
	var reply struct {
		MissingVars []string `json:"missing_vars"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	if len(reply.MissingVars) != 0 {
		t.Fatalf("a switched app reports drift: %v", reply.MissingVars)
	}
}

// Fable P3: rotating a switched app's credential is a 409 that says why,
// not a 502.
func TestRotateRefusesASwitchedApp(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-rotate")
	w.switchOn(t)
	status, _, out := rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/email/rotate", w.owner, `{}`)
	if status != http.StatusConflict || !strings.Contains(out, "no SMTP credential to rotate") {
		t.Fatalf("rotate while switched: %d %s, want 409 naming the switch", status, out)
	}
}

// Mail submission follow-ups: <stem>_MAIL_FROM and CARLOS_MAIL are
// platform-managed, so adopt and fork leave a bundle's own copies out, and
// the platform's delivery still puts the switched app's From into the
// environment each door makes owned. The copies a person planted (a From
// that is not the app's, a transport the box decides) never reach a scope.
func TestSwitchedAdoptAndForkLeaveTheFromToThePlatform(t *testing.T) {
	w := newSubmissionWorld(t, "code-submission-adopt-from")
	w.switchOn(t)
	ctx := context.Background()
	const from = "noreply@titogo.bab.oncarlos.com"
	if err := appconfig.SaveEnvironment(ctx, w.fx.rel, "bab", "titogo", "loose", map[string]appconfig.Var{
		"OWN":            {Kind: "env", Value: "1"},
		"TITO_MAIL_FROM": {Kind: "env", Value: "someone@example.com"},
		mailTransportVar: {Kind: "env", Value: "submit"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// The owned environment the world made: its From is the platform's;
	// a CARLOS_MAIL written beside it directly is what a fork must drop.
	if _, err := appconfig.ApplyEnvironment(ctx, w.fx.rel, "bab", "titogo", "team",
		map[string]appconfig.Var{mailTransportVar: {Kind: "env", Value: "submit"}}, nil); err != nil {
		t.Fatal(err)
	}
	check := func(what, env, out string) {
		t.Helper()
		var res struct {
			Stripped []string `json:"stripped"`
		}
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("%s: %v %s", what, err, out)
		}
		stripped := strings.Join(res.Stripped, ",")
		if !strings.Contains(stripped, "TITO_MAIL_FROM") || !strings.Contains(stripped, mailTransportVar) {
			t.Errorf("%s left out %q, want TITO_MAIL_FROM and %s", what, stripped, mailTransportVar)
		}
		vars := w.vars(t, env)
		if got := vars["TITO_MAIL_FROM"].Value; got != from {
			t.Errorf("%s: %s holds TITO_MAIL_FROM %q, want the platform's %q", what, env, got, from)
		}
		if _, ok := vars[mailTransportVar]; ok {
			t.Errorf("%s: %s holds %s", what, env, mailTransportVar)
		}
	}
	status, _, out := rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/environments/loose/adopt", w.owner, `{"scope":"alta"}`)
	if status != http.StatusOK {
		t.Fatalf("adopt = %d %s", status, out)
	}
	check("adopt", "loose", out)
	if w.vars(t, "loose")["OWN"].Value != "1" {
		t.Error("adopt dropped the environment's own key")
	}
	status, _, out = rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/environments/fork", w.owner, `{"from":"team","to":"crew","scope":"alta"}`)
	if status != http.StatusOK {
		t.Fatalf("fork = %d %s", status, out)
	}
	check("fork", "crew", out)
}
