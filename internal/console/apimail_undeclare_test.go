package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
)

func undeclareEmail(t *testing.T, fx *consoleFixture, token, app string) (int, map[string]any) {
	t.Helper()
	status, _, body := rawReq(t, http.MethodDelete, emailURL(fx, app), token, "")
	out := map[string]any{}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("undeclare reply %q: %v", body, err)
	}
	return status, out
}

func undeclareError(out map[string]any) string { msg, _ := out["error"].(string); return msg }

// TestAPIEmailUndeclareThenEnableUnderAnotherPrefix is #1895 end to end:
// comercio's case, an app delivered under a prefix that can't be used.
func TestAPIEmailUndeclareThenEnableUnderAnotherPrefix(t *testing.T) {
	fx, fake, _, token := emailArmed(t, "code-email-undeclare")
	ctx, app, domain := context.Background(), "titogo", "titogo.bab.oncarlos.com"
	provisionEmail(t, fx, fake, token, app, domain, "hello@"+domain)
	// As delivered before the console refused such a prefix.
	rec, etag, err := mail.Get(ctx, fx.rel, release.OpsAccount, app)
	if err != nil {
		t.Fatal(err)
	}
	rec.Declared.EnvPrefix = "TITOGO"
	if _, err := mail.Put(ctx, fx.rel, release.OpsAccount, app, rec, etag); err != nil {
		t.Fatal(err)
	}
	enableEmail(t, fx, token, app)
	before := serial(t, fx)

	status, out := postJSON(t, emailURL(fx, app), map[string]any{"env_prefix": "TITOGO_SMTP", "from": "hello@" + domain}, token)
	if status != http.StatusConflict || !strings.Contains(undeclareError(out), "carlos email undeclare --app titogo") {
		t.Fatalf("another prefix while delivered = %d %v, want 409 naming undeclare", status, out)
	}
	if status, out = undeclareEmail(t, fx, token, app); status != http.StatusOK || len(strList(t, out, "removed_vars")) != 5 {
		t.Fatalf("undeclare = %d %v", status, out)
	}
	if serial(t, fx) == before {
		t.Error("the serial did not move, so no box reads the emptied bundle")
	}
	if m, _ := appconfig.Get(ctx, fx.rel, release.OpsAccount, app); m.Vars["TITOGO_PASS"].Kind != "" || m.Vars["TITOGO_USER"].Value != "" {
		t.Errorf("bundle still holds the credential: %v", m.Vars)
	}
	if status, out = getJSON(t, emailURL(fx, app), token); status != http.StatusNotFound || out["default_host"] != domain {
		t.Fatalf("status = %d %v, want the not-declared 404 with the default host", status, out)
	}
	if status, out = undeclareEmail(t, fx, token, app); status != http.StatusNotFound {
		t.Fatalf("a second undeclare = %d %v, want 404", status, out)
	}

	if status, out = postJSON(t, emailURL(fx, app), map[string]any{"env_prefix": "TITOGO", "from": "hello@" + domain}, token); status != http.StatusBadRequest || !strings.Contains(undeclareError(out), "TITOGO_SMTP") {
		t.Fatalf("declare the bad prefix again = %d %v, want 400 naming a good one", status, out)
	}
	if status, out = postJSON(t, emailURL(fx, app), map[string]any{"env_prefix": "TITOGO_SMTP", "from": "hello@" + domain}, token); status != http.StatusOK {
		t.Fatalf("declare TITOGO_SMTP = %d %v", status, out)
	}
	if out = enableEmail(t, fx, token, app); out["active"] != true || len(strList(t, out, "missing_vars")) != 0 {
		t.Fatalf("enable under TITOGO_SMTP = %v", out)
	}
}

func TestAPIEmailUndeclareNamesWhatIsInTheWay(t *testing.T) {
	fx, fake, _, token := emailArmed(t, "code-email-undeclare-refused")
	app, domain := "titogo", "titogo.bab.oncarlos.com"
	provisionEmail(t, fx, fake, token, app, domain, "hello@"+domain)
	if status, out := postJSON(t, emailURL(fx, app)+"/credentials", map[string]any{"name": "laptop"}, token); status != http.StatusOK {
		t.Fatalf("credentials create = %d %v", status, out)
	}
	if status, out := undeclareEmail(t, fx, token, app); status != http.StatusConflict ||
		!strings.Contains(undeclareError(out), "(laptop)") || !strings.Contains(undeclareError(out), "carlos email credentials revoke --app titogo") {
		t.Fatalf("undeclare with a standalone = %d %v", status, out)
	}
	if rec := emailRecord(t, fx, app); rec.Declared == nil || rec.Provisioned == nil {
		t.Fatalf("a refused undeclare changed the record: %+v", rec)
	}

	// A user from before the app was renamed is refused, not reported as a
	// walk that stopped part-way.
	ctx := context.Background()
	rec, etag, err := mail.Get(ctx, fx.rel, release.OpsAccount, app)
	if err != nil {
		t.Fatal(err)
	}
	rec.Standalone = nil
	rec.Provisioned.IAMUser = mail.UserName(release.OpsAccount, "old-name")
	if _, err := mail.Put(ctx, fx.rel, release.OpsAccount, app, rec, etag); err != nil {
		t.Fatal(err)
	}
	if status, out := undeclareEmail(t, fx, token, app); status != http.StatusConflict || !strings.Contains(undeclareError(out), "different name") {
		t.Fatalf("undeclare with a user under an old name = %d %v", status, out)
	}
}

// TestAPIEmailUndeclareWaitsForTheAccountLock: every door that delivers an
// email credential holds the account lock from the key choice through the
// delivery, and undeclare's safety is that it holds it too.
func TestAPIEmailUndeclareWaitsForTheAccountLock(t *testing.T) {
	fx, fake, _, token := emailArmed(t, "code-email-undeclare-lock")
	app, domain := "titogo", "titogo.bab.oncarlos.com"
	provisionEmail(t, fx, fake, token, app, domain, "hello@"+domain)
	release := fx.srv.lockAccount(fx.sqid)
	done := make(chan int, 1)
	go func() {
		status, _, _ := rawReq(t, http.MethodDelete, emailURL(fx, app), token, "")
		done <- status
	}()
	select {
	case status := <-done:
		release()
		t.Fatalf("undeclare answered %d while a delivery held the account lock", status)
	case <-time.After(200 * time.Millisecond):
	}
	if rec := emailRecord(t, fx, app); rec.Declared == nil {
		t.Error("undeclare wrote while a delivery held the account lock")
	}
	release()
	if status := <-done; status != http.StatusOK {
		t.Fatalf("undeclare = %d once the lock was free", status)
	}
}

// TestAStaleCapPauseOnAnUndeclaredAppBlocksNothing: undeclare keeps a pause
// on a sender with nothing to send through, and SetSenderPaused refuses
// such a sender. The status read that `carlos email enable` starts with
// must not fail on it, and once the app is enabled the day roll lifts it.
func TestAStaleCapPauseOnAnUndeclaredAppBlocksNothing(t *testing.T) {
	fx, fake, _, token := emailArmed(t, "code-email-undeclare-cap")
	ctx, app, domain := context.Background(), "titogo", "titogo.bab.oncarlos.com"
	provisionEmail(t, fx, fake, token, app, domain, "hello@"+domain)
	if _, err := mail.SetPaused(ctx, fx.rel, fake, release.OpsAccount, app, true, mail.PauseKindCap, time.Now().AddDate(0, 0, -1)); err != nil {
		t.Fatal(err)
	}
	if status, out := undeclareEmail(t, fx, token, app); status != http.StatusOK {
		t.Fatalf("undeclare = %d %v", status, out)
	}
	declareEmail(t, fx, token, app, "hello@"+domain)
	if status, out := getJSON(t, emailURL(fx, app), token); status != http.StatusOK {
		t.Fatalf("status between declare and enable = %d %v", status, out)
	}
	if sn, _, _ := mail.GetSender(ctx, fx.rel, release.OpsAccount, app, mail.SenderAppID); sn.Pause == nil || sn.Pause.Kind != mailwire.PauseKindCap {
		t.Errorf("pause = %+v, want it kept until there is something to resume", sn.Pause)
	}
	enableEmail(t, fx, token, app)
	if status, out := getJSON(t, emailURL(fx, app), token); status != http.StatusOK || out["active"] != true {
		t.Fatalf("status after enable = %d %v, want yesterday's cap pause lifted", status, out)
	}
}

// TestAPIEmailEnableRefusesAnOldUndeliveredPrefix: declared before the
// declare door refused such a prefix, and enabled through the API, which
// does not declare again first.
func TestAPIEmailEnableRefusesAnOldUndeliveredPrefix(t *testing.T) {
	fx, fake, _, token := emailArmed(t, "code-email-old-prefix")
	ctx, app, domain := context.Background(), "titogo", "titogo.bab.oncarlos.com"
	declareEmail(t, fx, token, app, "hello@"+domain)
	fake.StatusOnEnsure = mail.Status{DKIM: "SUCCESS", MailFrom: "SUCCESS", Sending: "SUCCESS"}
	ensureEmailDomain(t, fx, token, app, domain)
	verifyEmailDomain(t, fx, token, app, domain)
	rec, etag, err := mail.Get(ctx, fx.rel, release.OpsAccount, app)
	if err != nil {
		t.Fatal(err)
	}
	rec.Declared.EnvPrefix = "TITOGO"
	if _, err := mail.Put(ctx, fx.rel, release.OpsAccount, app, rec, etag); err != nil {
		t.Fatal(err)
	}
	if status, out := postJSON(t, emailURL(fx, app)+"/enable", map[string]any{}, token); status != http.StatusConflict || !strings.Contains(undeclareError(out), "TITOGO_SMTP") {
		t.Fatalf("enable = %d %v, want 409 naming a prefix that works", status, out)
	}
	if len(fake.Users) != 0 {
		t.Errorf("the refused enable made %v", fake.Users)
	}
}
