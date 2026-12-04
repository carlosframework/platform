package console

// claim_invariant_probes_nonapp_test.go is the probe table for every entry
// that mutates deployment, account or person state (never app state): each has
// a valid request, the world it needs, and an effect witness read from the
// world. See claim_invariant_probes_test.go for what a probe has to prove.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/hostactors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
	"github.com/carlosframework/platform/internal/economics"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/infraview"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/telemetry"
)

// claimProbes is every read, nonApp and worker probe, merged. A key in two
// tables is a mistake the first run reports.
var claimProbes = func() map[string]claimProbe {
	out := map[string]claimProbe{}
	for _, table := range []map[string]claimProbe{claimNonAppProbes, claimReadProbes, claimWorkerProbes, claimHomeLinkReadProbes, claimHomeLinkNonAppProbes} {
		for key, p := range table {
			if _, dup := out[key]; dup {
				panic("duplicate claim probe: " + key)
			}
			out[key] = p
		}
	}
	return out
}()

const claimBillMonth = "2026-08"

// claimInviteWorld is a pending invitation to kim@keymail.dev into bab, its
// token kept in vars.
func claimInviteWorld(t *testing.T, cx *claimCase) {
	t.Helper()
	tok, err := cx.st.CreateInvite(OpsAccountID, "kim@keymail.dev", claimFxOwner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cx.vars["invite"] = tok
}

// claimMemberWorld is kim@keymail.dev as a member of bab.
func claimMemberWorld(t *testing.T, cx *claimCase) {
	t.Helper()
	if err := cx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// claimInventorySeam gives the infra pass an inventory to take, the seam
// production fills with the AWS provider (resolveInventory).
func claimInventorySeam(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.srv.inventory = func(context.Context) (infraview.Inventory, error) {
		return infraview.Inventory{Provider: "aws", Account: "123456789012", TakenAt: time.Now().UTC(), Resources: []infraview.Resource{}}, nil
	}
}

// claimDeviceLogin is one device-code login waiting for a human, its codes in
// vars.
func claimDeviceLogin(t *testing.T, cx *claimCase) {
	t.Helper()
	userCode, deviceCode, err := cx.st.NewCLIAuth("census terminal", "192.0.2.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cx.vars["usercode"], cx.vars["devicecode"] = userCode, deviceCode
}

func claimSigninProbe() claimProbe {
	var c *http.Client
	return claimProbe{
		do: func(t *testing.T, cx *claimCase) claimReply {
			c = newBrowser(t)
			return cx.pageReplyAs(t, c, "/auth/signin")
		},
		status: http.StatusSeeOther, loc: claimKeymailLoc + "/oauth/authorize",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.cookieOf(c, authCookie) == "" {
				return "the sign-in flow's state cookie was not set"
			}
			return ""
		},
	}
}

func claimCallbackProbe() claimProbe {
	var c *http.Client
	return claimProbe{
		do: func(t *testing.T, cx *claimCase) claimReply {
			c = newBrowser(t)
			return cx.signInReply(t, c, "code-claim-callback-probe")
		},
		status: http.StatusSeeOther, loc: "/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if !cx.signedInAs(c, claimFxOwner) {
				return "no live session for " + claimFxOwner + " came out of the callback"
			}
			// The front page's GET is where the session lands.
			if status, loc, _ := get(t, c, cx.ts.URL+"/"); status != http.StatusFound || !strings.HasPrefix(loc, "/a/") {
				return fmt.Sprintf("the landing after the callback = %d -> %q, want 302 into an account", status, loc)
			}
			return ""
		},
	}
}

func claimConfirmProbe() claimProbe {
	// Retired (spec 11): the old Apps-inbox link only explains itself now,
	// even for a token the old table still holds.
	var c *http.Client
	return claimProbe{
		setup: func(t *testing.T, cx *claimCase) {
			raw, err := cx.st.CreateConfirmation(claimFxOwner, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			cx.vars["confirm"] = raw
		},
		do: func(t *testing.T, cx *claimCase) claimReply {
			c = newBrowser(t)
			return cx.pageReplyAs(t, c, "/auth/confirm?token=<confirm>")
		},
		body: []string{esc(copyText("link.expired"))},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.signedInAs(c, claimFxOwner) {
				return "the retired confirmation link opened a session"
			}
			return ""
		},
	}
}

// claimEmailChallengeWorld is a sign-in challenge for the case's owner in a
// browser's sign-in flow, the flow token, link token and code kept in vars.
func claimEmailChallengeWorld(t *testing.T, cx *claimCase) {
	t.Helper()
	flow, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	link, code, _, err := cx.st.CreateEmailChallenge(t.Context(), EmailChallenge{Purpose: ChallengeSignIn, Address: claimFxOwner, FlowHash: hashToken(flow)}, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	cx.vars["flow"], cx.vars["link"], cx.vars["code"] = flow, link, code
}

// claimBrowserWithCookie is a fresh browser already holding one console
// cookie.
func claimBrowserWithCookie(t *testing.T, cx *claimCase, name, value string) *http.Client {
	t.Helper()
	c := newBrowser(t)
	u, err := url.Parse(cx.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	c.Jar.SetCookies(u, []*http.Cookie{{Name: name, Value: value, Path: "/"}})
	return c
}

func claimEmailLinkPageProbe() claimProbe {
	var c *http.Client
	return claimProbe{
		setup: claimEmailChallengeWorld,
		do: func(t *testing.T, cx *claimCase) claimReply {
			c = newBrowser(t)
			return cx.pageReplyAs(t, c, "/auth/email/link?t=<link>")
		},
		body: []string{esc(copyText("link.title", "address", claimFxOwner)), `name="t" value="<link>"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			nonce := cx.cookieOf(c, linkConfirmCookie)
			if nonce == "" || !strings.Contains(r.Body, `name="nonce" value="`+nonce+`"`) {
				return "the confirm page set no nonce cookie matching its form"
			}
			if _, ok := cx.st.PeekEmailLink(cx.vars["link"], time.Now()); !ok {
				return "the GET spent the link"
			}
			return ""
		},
	}
}

func claimEmailCodeProbe() claimProbe {
	var c *http.Client
	return claimProbe{
		setup: claimEmailChallengeWorld,
		do: func(t *testing.T, cx *claimCase) claimReply {
			c = claimBrowserWithCookie(t, cx, flowCookie, cx.vars["flow"])
			status, loc, body := postForm(t, c, cx.ts.URL+"/auth/email/code", url.Values{"code": {cx.vars["code"]}})
			return cx.browserReply(c, status, loc, body)
		},
		status: http.StatusSeeOther, loc: "/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if !cx.signedInAs(c, claimFxOwner) {
				return "the emailed code opened no session"
			}
			// The front page's GET is where the session lands.
			if status, loc, _ := get(t, c, cx.ts.URL+"/"); status != http.StatusFound || !strings.HasPrefix(loc, "/a/") {
				return fmt.Sprintf("the landing after the code = %d -> %q, want 302 into an account", status, loc)
			}
			if _, ok := cx.st.LiveEmailChallenge(ChallengeSignIn, hashToken(cx.vars["flow"]), time.Now()); ok {
				return "the challenge is still standing after its code was used"
			}
			return ""
		},
	}
}

func claimContinueProbe() claimProbe {
	// An address Keymail's lookup does not know: the email door, which
	// records a challenge and answers with the check page.
	const addr = "probe@example.com"
	return claimProbe{
		setup: func(t *testing.T, cx *claimCase) {
			cx.srv.consoleMail = &fakeConsoleMail{ready: true}
		},
		do: func(t *testing.T, cx *claimCase) claimReply {
			status, loc, body := postForm(t, newBrowser(t), cx.ts.URL+"/auth/continue", url.Values{"address": {addr}})
			return claimReply{Status: status, Loc: loc, Body: body}
		},
		body: []string{esc(copyText("check.sent", "address", addr))},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.sqlCount(t, `SELECT COUNT(*) FROM email_challenges WHERE address = ?`, addr) == 0 {
				return "no sign-in challenge was recorded for " + addr
			}
			return ""
		},
	}
}

func claimAcceptInviteProbe() claimProbe {
	return claimProbe{
		setup: claimInviteWorld,
		do: func(t *testing.T, cx *claimCase) claimReply {
			// The invitation is kim's: the request is kim's own signed-in
			// browser accepting it.
			cx.setUser("kim@keymail.dev")
			c := newBrowser(t)
			signUp(t, cx.consoleFixture, c, "code-claim-kim-invite")
			return cx.formReplyAs(t, c, sessionToken(t, cx.consoleFixture, c), "/invite/<invite>")
		},
		status: http.StatusSeeOther, loc: "/a/bab/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			role, err := cx.st.Role(OpsAccountID, "kim@keymail.dev")
			if err != nil {
				return err.Error()
			}
			if role != RoleMember {
				return "kim@keymail.dev holds role " + `"` + role + `"` + " in bab, want a member"
			}
			return ""
		},
	}
}

// claimAlertDoorPost is a POST to an alert link's door from a browser with
// no session, as a person pressing the page's button sends it.
func claimAlertDoorPost(path string, kv ...string) func(*testing.T, *claimCase) claimReply {
	return func(t *testing.T, cx *claimCase) claimReply {
		t.Helper()
		c := newBrowser(t)
		v := url.Values{}
		for i := 0; i+1 < len(kv); i += 2 {
			v.Add(kv[i], kv[i+1])
		}
		status, loc, body := postForm(t, c, cx.ts.URL+cx.expand(path), v)
		return cx.browserReply(c, status, loc, body)
	}
}

// claimAlertConnector reads fleet alert connector <alertconn>.
func (cx *claimCase) claimAlertConnector(t *testing.T) (alertConnector, error) {
	t.Helper()
	id, err := strconv.ParseInt(cx.vars["alertconn"], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return cx.st.AlertConnector(id)
}

// claimAlertSigningKeyMade is the signing key's effect witness: its keys row.
func claimAlertSigningKeyMade(t *testing.T, cx *claimCase, _ claimReply) string {
	if cx.sqlCount(t, `SELECT COUNT(*) FROM keys WHERE name = 'alert-sign'`) != 1 {
		return "no alert signing key in keys"
	}
	return ""
}

var claimNonAppProbes = map[string]claimProbe{
	// ---- fleet alerts (alertpages.go) ----
	"route GET /fleet/alerts": {do: claimPageReply("/fleet/alerts"), body: []string{"<h1>Alerts</h1>", "Public key (Ed25519, base64)"},
		effect: claimAlertSigningKeyMade},
	"route GET /alerts/signing-key": {
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.pageReplyAs(t, newBrowser(t), "/alerts/signing-key")
		},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if msg := claimAlertSigningKeyMade(t, cx, r); msg != "" {
				return msg
			}
			key, err := cx.st.AlertSigningKey()
			if err != nil || r.Body != alertPublicKey(key)+"\n" {
				return fmt.Sprintf("served %q, not the signing key's public half (%v)", r.Body, err)
			}
			return ""
		},
	},
	"route /fleet/alerts/connectors": {
		do:     claimFormReply("/fleet/alerts/connectors", "kind", "email", "name", "census", "target", "census@example.com"),
		status: http.StatusSeeOther, loc: "/fleet/alerts",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.sqlCount(t, `SELECT COUNT(*) FROM alert_connectors WHERE scope = 'fleet' AND kind = 'email' AND target_plain = 'census@example.com' AND confirmed_at = 0`) != 1 {
				return "no unconfirmed census@example.com connector"
			}
			if cx.sqlCount(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'verify' AND sent_at IS NULL`) != 1 {
				return "no confirmation queued"
			}
			return ""
		},
	},
	"route /fleet/alerts/connectors/{id}/test": {
		// A confirmed email connector, suspended: a test that gets through
		// (to a mailer standing in for Keymail) turns it back on.
		setup: func(t *testing.T, cx *claimCase) {
			claimWorldAlertLinks(t, cx)
			cx.srv.consoleMail, cx.srv.sendFederated = &fakeConsoleMail{ready: true}, nil
			if _, err := cx.st.db.Exec(`UPDATE alert_connectors SET confirmed_at = 1, suspended_at = 1 WHERE id = ?`, cx.vars["alertconn"]); err != nil {
				t.Fatal(err)
			}
		},
		do:     claimFormReply("/fleet/alerts/connectors/<alertconn>/test"),
		status: http.StatusSeeOther, loc: "/fleet/alerts",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if c, err := cx.claimAlertConnector(t); err != nil || c.Suspended {
				return fmt.Sprintf("the connector is still suspended (%v)", err)
			}
			if n := len(cx.srv.consoleMail.(*fakeConsoleMail).sentCopy()); n != 1 {
				return fmt.Sprintf("%d test emails sent, want 1", n)
			}
			return ""
		},
	},
	"route /fleet/alerts/connectors/{id}/confirm-link": {
		// The census connector is an unconfirmed email: a new confirm link
		// is one verify row queued for the drain.
		setup:  claimWorldAlertLinks,
		do:     claimFormReply("/fleet/alerts/connectors/<alertconn>/confirm-link"),
		status: http.StatusSeeOther, loc: "/fleet/alerts",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.sqlCount(t, `SELECT COUNT(*) FROM alert_outbox WHERE connector_id = ? AND kind = 'verify' AND sent_at IS NULL`,
				cx.vars["alertconn"]) != 1 {
				return "no confirm link queued"
			}
			return ""
		},
	},
	"route /fleet/alerts/connectors/{id}/delete": {
		setup:  claimWorldAlertLinks,
		do:     claimFormReply("/fleet/alerts/connectors/<alertconn>/delete"),
		status: http.StatusSeeOther, loc: "/fleet/alerts",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if _, err := cx.claimAlertConnector(t); !errors.Is(err, sql.ErrNoRows) {
				return fmt.Sprintf("the connector is still there (%v)", err)
			}
			if cx.sqlCount(t, `SELECT COUNT(*) FROM alert_tokens WHERE connector_id = ?`, cx.vars["alertconn"]) != 0 {
				return "its links outlived it"
			}
			return ""
		},
	},
	"route /fleet/alerts/rules/{rule}": {
		do:     claimFormReply("/fleet/alerts/rules/box_silent", "enabled", "on", "threshold", "30"),
		status: http.StatusSeeOther, loc: "/fleet/alerts",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.sqlCount(t, `SELECT COUNT(*) FROM alert_rules WHERE scope = 'fleet' AND rule = 'box_silent' AND enabled = 1 AND threshold = 30`) != 1 {
				return "box_silent is not on at 30 minutes"
			}
			return ""
		},
	},
	// ---- legal documents and the letterhead (oplegal.go) ----
	"route /fleet/legal/publish": {
		// The terms' baseline, fetched from a site the legal client trusts.
		setup: func(t *testing.T, cx *claimCase) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("census terms"))
			}))
			t.Cleanup(srv.Close)
			cx.srv.legalHTTP = legalTestClient(srv)
			cx.vars["legalsite"] = srv.URL
		},
		do: claimFormReply("/fleet/legal/publish", "kind", "terms", "version", "census", "url", "<legalsite>/terms/",
			"summary", "census", "effective", "2026-01-01"),
		status: http.StatusSeeOther, loc: "/fleet/legal",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.sqlCount(t, `SELECT COUNT(*) FROM legal_documents WHERE kind = 'terms' AND version = 'census' AND needs_notice = 0`) != 1 {
				return "no census terms baseline"
			}
			return ""
		},
	},
	"route /fleet/legal/letterhead": {
		do: claimFormReply("/fleet/legal/letterhead", "entity", "Shop Limited", "office", "1 Main Street", "number", "123",
			"signatory", "For Shop Limited", "privacy", "privacy@example.com"),
		status: http.StatusSeeOther, loc: "/fleet/legal",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.sqlCount(t, `SELECT COUNT(*) FROM letterhead WHERE entity = 'Shop Limited'`) != 1 {
				return "no census letterhead"
			}
			return ""
		},
	},
	"route POST /alerts/confirm/{token}": {
		setup: claimWorldAlertLinks,
		do:    claimAlertDoorPost("/alerts/confirm/<alertconfirm>"),
		body:  []string{"Confirmed. Alerts now go to census."},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if c, err := cx.claimAlertConnector(t); err != nil || !c.Confirmed {
				return fmt.Sprintf("the connector is not confirmed (%v)", err)
			}
			if cx.sqlCount(t, `SELECT COUNT(*) FROM alert_tokens WHERE action = 'confirm' AND used_at IS NOT NULL`) != 1 {
				return "the confirm link was not spent"
			}
			return ""
		},
	},
	"route POST /alerts/unsubscribe/{token}": {
		setup: claimWorldAlertLinks,
		do:    claimAlertDoorPost("/alerts/unsubscribe/<alertunsub>"),
		body:  []string{"Stopped. Nothing more will be sent to census."},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if c, err := cx.claimAlertConnector(t); err != nil || !c.Suspended {
				return fmt.Sprintf("the connector is not turned off (%v)", err)
			}
			return ""
		},
	},
	"route POST /alerts/snooze/{token}": {
		setup: claimWorldAlertLinks,
		do:    claimAlertDoorPost("/alerts/snooze/<alertsnooze>", "for", "1h"),
		body:  []string{"Snoozed until "},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if on, err := cx.st.Snoozed(alertScopeFleet, "disk", "box-1", time.Now()); err != nil || !on {
				return fmt.Sprintf("disk on box-1 is not snoozed (%v)", err)
			}
			return ""
		},
	},

	// ---- operator economics ----
	"route /api/economics/bill": {
		do:   claimAPIReply(http.MethodPost, "/api/economics/bill", `{"month":"`+claimBillMonth+`","total_usd":123.45,"services":{"AmazonEC2":55}}`),
		body: []string{`"month":"` + claimBillMonth + `"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var b economics.Bill
			if !cx.bucketJSON(economics.BillKey(claimBillMonth), &b) {
				return "no bill object for " + claimBillMonth
			}
			if b.TotalUSD != 123.45 || b.Source != economics.SourceManual || b.Services["AmazonEC2"] != 55 {
				return "the stored bill is not the one sent"
			}
			return ""
		},
	},
	"route /fleet/economics/bill": {
		do:     claimFormReply("/fleet/economics/bill", "month", claimBillMonth, "total", "123.45", "lines", "AmazonEC2=55"),
		status: http.StatusSeeOther, loc: "/fleet/economics",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var b economics.Bill
			if !cx.bucketJSON(economics.BillKey(claimBillMonth), &b) || b.TotalUSD != 123.45 || b.Services["AmazonEC2"] != 55 {
				return "no manual bill for " + claimBillMonth + " with the submitted lines"
			}
			return ""
		},
	},
	"route /fleet/economics/scenarios": {
		do: func(t *testing.T, cx *claimCase) claimReply {
			raw, err := json.Marshal(economics.DefaultScenario())
			if err != nil {
				t.Fatal(err)
			}
			return cx.formReply(t, "/fleet/economics/scenarios", "name", "census", "scenario", string(raw), "activate", "1")
		},
		status: http.StatusSeeOther, loc: "/fleet/economics",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var sc economics.Scenario
			if !cx.bucketJSON(economics.ScenarioKey("census"), &sc) || sc.Name != "census" {
				return "no scenario named census was saved"
			}
			var active economics.Active
			if !cx.bucketJSON(economics.ActiveKey, &active) || active.Name != "census" {
				return "the saved scenario was not made active"
			}
			return ""
		},
	},
	"route /fleet/billing/sync": {
		setup:  claimBillingWorld,
		do:     claimFormReply("/fleet/billing/sync"),
		status: http.StatusSeeOther, loc: "/fleet/billing",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			deadline := time.Now().Add(30 * time.Second)
			for cx.srv.billingSync.now().Running && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if n := cx.srv.billingSync.now(); n.Running || n.Finished.IsZero() {
				return "no billing sync ran"
			}
			if cx.srv.billingSync.storedCosts() == nil {
				return "the sync stored no cost inputs"
			}
			return ""
		},
	},
	"route /fleet/economics/tier": {
		do:     claimFormReply("/fleet/economics/tier", "account", "bab", "tier", "pool"),
		status: http.StatusSeeOther, loc: "/fleet/economics/accounts",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			tiers, err := cx.st.AccountTiers()
			if err != nil {
				return err.Error()
			}
			if tiers["bab"] != "pool" {
				return `bab's tier is "` + tiers["bab"] + `", want pool`
			}
			return ""
		},
	},
	"route /fleet/architecture/refresh": {
		setup:  claimInventorySeam,
		do:     claimFormReply("/fleet/architecture/refresh"),
		status: http.StatusSeeOther, loc: "/fleet/architecture",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if r.Flash != "ok" {
				return "the refresh did not say it refreshed: " + r.Note
			}
			var inv infraview.Inventory
			if !cx.bucketJSON(infraview.InventoryKey, &inv) || inv.Provider != "aws" {
				return "no inventory snapshot was stored"
			}
			return ""
		},
	},

	// ---- sign-in and session ----
	"route GET /auth/signin":      claimSigninProbe(),
	"route GET /auth/callback":    claimCallbackProbe(),
	"route GET /auth/confirm":     claimConfirmProbe(),
	"route POST /auth/continue":   claimContinueProbe(),
	"route GET /auth/email/link":  claimEmailLinkPageProbe(),
	"route POST /auth/email/code": claimEmailCodeProbe(),
	"route POST /auth/signout": {
		do:     claimFormReply("/auth/signout"),
		status: http.StatusSeeOther, loc: "/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			// "/" is also where a signed-out request is bounced, so the proof is
			// the session itself: it was live and is gone.
			if _, ok := cx.st.SessionAddress(context.Background(), cx.csrf, time.Now()); ok {
				return "the session is still live after sign-out"
			}
			return ""
		},
	},
	"route POST /accounts/new": {
		do:     claimFormReply("/accounts/new", "name", "census-acct"),
		status: http.StatusSeeOther, loc: "/a/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if !cx.accountNamed(t, claimFxOwner, "census-acct") {
				return "the owner has no account named census-acct"
			}
			return ""
		},
	},
	"route POST /invite/{token}": claimAcceptInviteProbe(),

	// ---- the CLI's own login ----
	"route POST /auth/cli/start": {
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.apiReplyAs(t, "", http.MethodPost, "/auth/cli/start", `{"label":"census terminal"}`)
		},
		body: []string{`"user_code"`, `"device_code"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var out struct {
				UserCode string `json:"user_code"`
			}
			if json.Unmarshal([]byte(r.Body), &out) != nil || out.UserCode == "" {
				return "the answer carries no user code"
			}
			if req, err := cx.st.CLIAuthByUserCode(out.UserCode, time.Now()); err != nil || req == nil {
				return "no login is waiting on the code it answered"
			}
			return ""
		},
	},
	"route POST /auth/cli/approve": {
		setup: claimDeviceLogin,
		do:    claimFormReply("/auth/cli/approve", "code", "<usercode>", "action", "approve"),
		body:  []string{"<h1>Approved</h1>"},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			status, token, addr, err := cx.st.PollCLIAuth(cx.vars["devicecode"], time.Now())
			if err != nil {
				return err.Error()
			}
			if status != CLIAuthApproved || token == "" || addr != claimFxOwner {
				return "the login was not approved for " + claimFxOwner + " (" + status + ")"
			}
			return ""
		},
	},
	"route POST /auth/cli/poll": {
		setup: func(t *testing.T, cx *claimCase) {
			claimDeviceLogin(t, cx)
			if err := cx.st.ApproveCLIAuth(cx.vars["usercode"], claimFxOwner, time.Now()); err != nil {
				t.Fatal(err)
			}
		},
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.apiReplyAs(t, "", http.MethodPost, "/auth/cli/poll", `{"device_code":"<devicecode>"}`)
		},
		body: []string{`"status":"approved"`, `"token"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var out struct {
				Token string `json:"token"`
			}
			if json.Unmarshal([]byte(r.Body), &out) != nil || out.Token == "" {
				return "the answer carries no token"
			}
			if addr, ok := cx.st.CLITokenAddress(out.Token, time.Now()); !ok || addr != claimFxOwner {
				return "the token the poll handed out does not act as " + claimFxOwner
			}
			return ""
		},
	},
	"route POST /api/link/rotate": {
		setup: func(t *testing.T, cx *claimCase) { cx.vars["linktoken"], cx.vars["linkid"] = claimMintLink(t, cx) },
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.apiReplyAs(t, cx.vars["linktoken"], http.MethodPost, "/api/link/rotate", "")
		},
		body: []string{`"token"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var out struct{ Token string }
			if err := json.Unmarshal([]byte(r.Body), &out); err != nil || out.Token == "" {
				return "no token in the answer"
			}
			if _, ok := cx.st.CLIPrincipal(cx.vars["linktoken"], time.Now()); ok {
				return "the old link token still resolves"
			}
			return claimLinkChannelIs(t, cx, hashToken(out.Token))
		},
	},
	"route DELETE /api/cli/links/{account}/{id}": {
		setup:  func(t *testing.T, cx *claimCase) { cx.vars["linktoken"], cx.vars["linkid"] = claimMintLink(t, cx) },
		do:     claimAPIReply(http.MethodDelete, "/api/cli/links/bab/<linkid>", ""),
		status: http.StatusNoContent,
		effect: claimLinkUnlinked,
	},
	"route POST /a/{sqid}/links/{id}/unlink": {
		setup:  func(t *testing.T, cx *claimCase) { cx.vars["linktoken"], cx.vars["linkid"] = claimMintLink(t, cx) },
		do:     claimFormReply("/a/bab/links/<linkid>/unlink", "confirmed", "1"),
		status: http.StatusSeeOther, loc: "/a/bab/fleet",
		effect: claimLinkUnlinked,
	},
	"route DELETE /api/link": {
		setup: func(t *testing.T, cx *claimCase) { cx.vars["linktoken"], cx.vars["linkid"] = claimMintLink(t, cx) },
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.apiReplyAs(t, cx.vars["linktoken"], http.MethodDelete, "/api/link", "")
		},
		status: http.StatusNoContent,
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if _, ok := cx.st.CLIPrincipal(cx.vars["linktoken"], time.Now()); ok {
				return "the link token still resolves after unlink"
			}
			return claimLinkChannelIs(t, cx, "")
		},
	},
	"route POST /auth/cli/revoke": {
		setup: func(t *testing.T, cx *claimCase) {
			// A second terminal of the owner's: the request revokes ITSELF.
			cx.vars["terminal"] = mintUserToken(t, cx.st, claimFxOwner, time.Now())
		},
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.apiReplyAs(t, cx.vars["terminal"], http.MethodPost, "/auth/cli/revoke", `{}`)
		},
		body: []string{`"revoked":true`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if _, ok := cx.st.CLITokenAddress(cx.vars["terminal"], time.Now()); ok {
				return "the terminal's token still acts after its own revoke"
			}
			if _, ok := cx.st.CLITokenAddress(cx.bearer, time.Now()); !ok {
				return "the revoke took the owner's other terminal with it"
			}
			return ""
		},
	},
	"route POST /auth/cli/accounts": {
		do:   claimAPIReply(http.MethodPost, "/auth/cli/accounts", `{"name":"census-cli-acct"}`),
		body: []string{`"sqid"`, `"census-cli-acct"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if !cx.accountNamed(t, claimFxOwner, "census-cli-acct") {
				return "the owner has no account named census-cli-acct"
			}
			return ""
		},
	},

	// ---- account settings and membership ----
	"route POST /a/{sqid}/analytics/setting": {
		do:     claimFormReply("/a/bab/analytics/setting", "count", "edge", "door", "on"),
		status: http.StatusSeeOther, loc: "/a/bab/settings",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			st, _, err := telemetry.Read(context.Background(), cx.rel, telemetry.AccountKey("bab"))
			if err != nil {
				return err.Error()
			}
			if st.Analytics == nil || st.Analytics.Count != "edge" || st.Analytics.Door != "on" {
				return "the account's analytics default was not set to edge and on"
			}
			return ""
		},
	},
	"route POST /a/{sqid}/apps/{app}/star": {
		do:     claimFormReply("/a/bab/apps/kass/star", "starred", "true"),
		status: http.StatusSeeOther, loc: "/a/bab/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			l, err := cx.st.AppLife(OpsAccountID, "kass")
			if err != nil || l == nil {
				return fmt.Sprintf("read kass: %v", err)
			}
			stars, err := cx.st.StarredLifetimes(context.Background(), OpsAccountID, claimFxOwner)
			if err != nil {
				return err.Error()
			}
			if !stars[l.Lifetime] {
				return "kass was not starred for the owner"
			}
			return ""
		},
	},
	"route POST /a/{sqid}/getting-started/hide": claimGettingStartedProbe("hide", nil, gsHidden, true),
	"route POST /a/{sqid}/getting-started/skip": claimGettingStartedProbe("skip", []string{"step", "secrets"}, gsSecretsSkip, true),
	"route POST /a/{sqid}/getting-started/done": claimGettingStartedProbe("done", []string{"step", "domain"}, gsDomainDone, true),
	"route POST /a/{sqid}/getting-started/show": claimGettingStartedProbe("show", nil, gsHidden, false),
	"route POST /a/{sqid}/errors/level": {
		do:     claimFormReply("/a/bab/errors/level", "level", "warn"),
		status: http.StatusSeeOther, loc: "/a/bab/settings",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			st, _, err := telemetry.Read(context.Background(), cx.rel, telemetry.AccountKey("bab"))
			if err != nil {
				return err.Error()
			}
			if st.Errors == nil || st.Errors.LogLevel != "warn" {
				return "the account's error log level was not set to warn"
			}
			return ""
		},
	},
	"route POST /a/{sqid}/invite": {
		do:     claimFormReply("/a/bab/invite", "address", "kim@keymail.dev"),
		status: http.StatusSeeOther, loc: "/a/bab/team",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			pending, err := cx.st.PendingInvites(OpsAccountID)
			if err != nil {
				return err.Error()
			}
			for _, inv := range pending {
				if inv.Address == "kim@keymail.dev" {
					return ""
				}
			}
			return "no invitation to kim@keymail.dev is pending"
		},
	},
	"route POST /a/{sqid}/invite/revoke": {
		setup:  claimInviteWorld,
		do:     claimFormReply("/a/bab/invite/revoke", "token", "<invite>"),
		status: http.StatusSeeOther, loc: "/a/bab/team",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			pending, err := cx.st.PendingInvites(OpsAccountID)
			if err != nil {
				return err.Error()
			}
			for _, inv := range pending {
				if inv.Token == cx.vars["invite"] {
					return "the invitation is still pending"
				}
			}
			if r.Flash != "ok" {
				return "the revoke did not say it revoked: " + r.Note
			}
			return ""
		},
	},
	"route POST /a/{sqid}/members/remove": {
		setup:  claimMemberWorld,
		do:     claimFormReply("/a/bab/members/remove", "address", "kim@keymail.dev"),
		status: http.StatusSeeOther, loc: "/a/bab/team",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			role, err := cx.st.Role(OpsAccountID, "kim@keymail.dev")
			if err != nil {
				return err.Error()
			}
			if role != "" {
				return `kim@keymail.dev still holds role "` + role + `"`
			}
			return ""
		},
	},
	"route POST /a/{sqid}/members/role": {
		setup:  claimMemberWorld,
		do:     claimFormReply("/a/bab/members/role", "address", "kim@keymail.dev", "role", RoleOwner),
		status: http.StatusSeeOther, loc: "/a/bab/team",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			role, err := cx.st.Role(OpsAccountID, "kim@keymail.dev")
			if err != nil {
				return err.Error()
			}
			if role != RoleOwner {
				return `kim@keymail.dev is "` + role + `", want owner`
			}
			return ""
		},
	},
	"route POST /a/{sqid}/members/transfer": {
		setup:  claimMemberWorld,
		do:     claimFormReply("/a/bab/members/transfer", "address", "kim@keymail.dev"),
		status: http.StatusSeeOther, loc: "/a/bab/team",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			kim, err := cx.st.Role(OpsAccountID, "kim@keymail.dev")
			if err != nil {
				return err.Error()
			}
			me, err := cx.st.Role(OpsAccountID, claimFxOwner)
			if err != nil {
				return err.Error()
			}
			if kim != RoleOwner || me != RoleMember {
				return `ownership did not move: kim is "` + kim + `", the previous owner "` + me + `"`
			}
			return ""
		},
	},
	"route POST /a/{sqid}/delete": {
		setup:  func(t *testing.T, cx *claimCase) { cx.vars["doomed"] = cx.mintedAccount(t, "census-doomed") },
		do:     claimFormReply("/a/<doomed>/delete", "confirm", "census-doomed"),
		status: http.StatusSeeOther, loc: "/a/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			acct, err := cx.st.AccountBySqid(cx.vars["doomed"])
			if err != nil {
				return err.Error()
			}
			if acct != nil {
				return "the account is still live"
			}
			return ""
		},
	},
	"route POST /a/{sqid}/dpa/accept": {
		// A published agreement and a letterhead, the form bound to both.
		setup: func(t *testing.T, cx *claimCase) {
			body := "<p>census</p>"
			eff := time.Now().Add(-time.Hour)
			doc, err := cx.st.PublishLegalDocument(t.Context(), LegalDocument{Kind: "dpa", Version: "census", URL: "https://example.com/dpa/census/",
				Body: body, SHA256: "census-digest", Summary: "census", PublishedAt: eff, EffectiveAt: &eff, PublishedBy: claimFxOwner})
			if err != nil {
				t.Fatal(err)
			}
			lh, err := cx.st.SetLetterhead(t.Context(), Letterhead{Entity: "Example Hosting Limited", RegisteredOffice: "1 Main Street",
				CompanyNumber: "1", Signatory: "For Example Hosting Limited", PrivacyAddress: "privacy@example.com",
				CreatedBy: claimFxOwner, CreatedAt: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			cx.vars["dpadoc"], cx.vars["dpalh"] = strconv.FormatInt(doc, 10), strconv.FormatInt(lh, 10)
		},
		do: claimFormReply("/a/bab/dpa/accept", "document_id", "<dpadoc>", "sha256", "census-digest", "letterhead_id", "<dpalh>",
			"legal_name", "Shop Limited", "address", "1 Main Street", "country", "IE", "signer_name", "Ada", "signer_role", "Director"),
		status: http.StatusSeeOther, loc: "/a/bab/settings",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.sqlCount(t, `SELECT COUNT(*) FROM dpa_acceptances WHERE legal_name = 'Shop Limited' AND ended_at IS NULL AND accepted_by = ?`, claimFxOwner) != 1 {
				return "no acceptance by the owner was recorded"
			}
			return ""
		},
	},
	"route POST /a/{sqid}/store/apply": {
		do:     claimFormReply("/a/bab/store/apply", "note", "census"),
		status: http.StatusSeeOther, loc: "/a/bab/settings",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if e := cx.entitlement(t); e == nil || e.Applied == nil || e.Applied.By != claimFxOwner {
				return "no storage application by the owner was recorded"
			}
			return ""
		},
	},

	// ---- fleets (registry) ----
	"route POST /a/{sqid}/fleets/{fleet}/detach": {
		setup:  func(t *testing.T, cx *claimCase) { cx.fleetBoxWorld(t) },
		do:     claimFormReply("/a/bab/fleets/pi/detach", "label", "pi-1"),
		status: http.StatusSeeOther, loc: "/a/bab/fleets/pi",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if b, ok := cx.fleetBox(t, "pi", "pi-1"); !ok || b.Status != "detached" {
				return "the box is not detached in the registry"
			}
			return ""
		},
	},
	"route POST /a/{sqid}/fleets/{fleet}/rotate": {
		setup: func(t *testing.T, cx *claimCase) { cx.fleetBoxWorld(t) },
		do:    claimFormReply("/a/bab/fleets/pi/rotate", "label", "pi-1"),
		body:  []string{"pi-1"},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if b, ok := cx.fleetBox(t, "pi", "pi-1"); !ok || b.TokenHash == "" || b.TokenHash == cx.vars["boxhash"] {
				return "the box's token hash did not change"
			}
			return ""
		},
	},
	"route POST /a/{sqid}/fleets/{fleet}/tags": {
		setup:  func(t *testing.T, cx *claimCase) { cx.fleetBoxWorld(t) },
		do:     claimFormReply("/a/bab/fleets/pi/tags", "label", "pi-1", "tags", "office,free"),
		status: http.StatusSeeOther, loc: "/a/bab/fleets/pi",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if b, ok := cx.fleetBox(t, "pi", "pi-1"); !ok || b.Tags != "office,free" {
				return "the box is not tagged office,free"
			}
			return ""
		},
	},
	"route POST /api/cli/fleets/{account}/new": {
		do:   claimAPIReply(http.MethodPost, "/api/cli/fleets/bab/new", `{"name":"pi","bucket":"pi-fleet-data"}`),
		body: []string{`"fleet"`, `"pi-fleet-data"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if !cx.fleetNamed(t, "pi") {
				return "the registry has no fleet pi"
			}
			return ""
		},
	},
	"route POST /api/cli/fleets/{account}/{fleet}/boxes": {
		setup: func(t *testing.T, cx *claimCase) { cx.fleet(t) },
		do:    claimAPIReply(http.MethodPost, "/api/cli/fleets/bab/pi/boxes", `{"label":"pi-1"}`),
		body:  []string{`"token"`, `"pi-1"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if b, ok := cx.fleetBox(t, "pi", "pi-1"); !ok || b.Status != "active" {
				return "the registry has no active box pi-1 in fleet pi"
			}
			return ""
		},
	},
	"route POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/detach": {
		setup: func(t *testing.T, cx *claimCase) { cx.fleetBoxWorld(t) },
		do:    claimAPIReply(http.MethodPost, "/api/cli/fleets/bab/pi/boxes/pi-1/detach", `{}`),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if b, ok := cx.fleetBox(t, "pi", "pi-1"); !ok || b.Status != "detached" {
				return "the box is not detached in the registry"
			}
			return ""
		},
	},
	"route POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/rotate": {
		setup: func(t *testing.T, cx *claimCase) { cx.fleetBoxWorld(t) },
		do:    claimAPIReply(http.MethodPost, "/api/cli/fleets/bab/pi/boxes/pi-1/rotate", `{}`),
		body:  []string{`"token"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if b, ok := cx.fleetBox(t, "pi", "pi-1"); !ok || b.TokenHash == "" || b.TokenHash == cx.vars["boxhash"] {
				return "the box's token hash did not change"
			}
			return ""
		},
	},
	"route POST /api/cli/fleets/{account}/{fleet}/boxes/{label}/tags": {
		setup: func(t *testing.T, cx *claimCase) { cx.fleetBoxWorld(t) },
		do:    claimAPIReply(http.MethodPost, "/api/cli/fleets/bab/pi/boxes/pi-1/tags", `{"tags":"office,free"}`),
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if b, ok := cx.fleetBox(t, "pi", "pi-1"); !ok || b.Tags != "office,free" {
				return "the box is not tagged office,free"
			}
			return ""
		},
	},
	"route PUT /api/cli/fleets/{account}/{fleet}/secrets-key": {
		setup: func(t *testing.T, cx *claimCase) {
			cx.fleet(t)
			_, pub, err := appconfig.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			fp, err := appconfig.PublicFingerprint(pub)
			if err != nil {
				t.Fatal(err)
			}
			cx.vars["fleetpub"], cx.vars["fleetfp"] = pub, fp
		},
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.apiReply(t, http.MethodPut, "/api/cli/fleets/bab/pi/secrets-key", `{"pubkey":"`+cx.vars["fleetpub"]+`"}`)
		},
		body: []string{`"fingerprint"`, `"pi"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			f, ok := cx.fleetRow(t, "pi")
			if !ok || f.SecretsKeyFP != cx.vars["fleetfp"] {
				return "the registry row of fleet pi has no secrets key"
			}
			body, _, err := cx.rel.Get(context.Background(), release.FleetOwnerKey(f.Account, "pi"))
			if err != nil {
				return "fleet pi has no owner record: " + err.Error()
			}
			var rec release.FleetOwner
			if json.Unmarshal(body, &rec) != nil || len(rec.SecretsKeyFPs) != 1 || rec.SecretsKeyFPs[0] != cx.vars["fleetfp"] {
				return "fleet pi's owner record does not list the key"
			}
			return ""
		},
	},

	// ---- object-storage entitlements ----
	"route POST /api/cli/accounts/{account}/store/apply": {
		do:   claimAPIReply(http.MethodPost, "/api/cli/accounts/bab/store/apply", `{"note":"census"}`),
		body: []string{`"entitlement"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if e := cx.entitlement(t); e == nil || e.Applied == nil || e.Applied.Note != "census" {
				return "no storage application with the note was recorded"
			}
			return ""
		},
	},
	"route POST /billing/webhook": {
		setup:  claimBillingWorld,
		do:     claimBillingWebhookReply,
		status: http.StatusNoContent,
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			return claimBillingPlanIs(t, cx, "personal")
		},
	},
	"route POST /a/{sqid}/billing/confirm": {
		setup:  claimBillingWorld,
		do:     claimFormReply("/a/bab/billing/confirm"),
		status: http.StatusSeeOther, loc: "/a/bab/billing",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			return claimBillingPlanIs(t, cx, "personal")
		},
	},
	"route POST /a/{sqid}/billing/portal": {
		setup:  claimBillingWorld,
		do:     claimFormReply("/a/bab/billing/portal"),
		status: http.StatusSeeOther, loc: "https://billing.example.test/portal/cus_claim/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			fake := cx.srv.billing.cfg.Provider.(*billingtest.Fake)
			fake.Lock()
			opened := fake.CallsBy["PortalURL"]
			fake.Unlock()
			if opened != 1 {
				return fmt.Sprintf("the portal was opened %d times, want 1", opened)
			}
			return ""
		},
	},
	"route POST /a/{sqid}/billing/checkout": {
		setup:  claimCheckoutWorld,
		do:     claimFormReply("/a/bab/billing/checkout", "plan", "personal", "currency", "usd"),
		status: http.StatusSeeOther, loc: "https://checkout.example.test/c/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			return claimCheckoutIntentIs(cx, intentOpen)
		},
	},
	"route GET /a/{sqid}/billing/continue": {
		setup:  claimOpenIntentWorld,
		do:     claimPageReply("/a/bab/billing/continue"),
		status: http.StatusSeeOther, loc: "https://checkout.example.test/c/cs_claim",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			fake := cx.srv.billing.cfg.Provider.(*billingtest.Fake)
			fake.Lock()
			reads := fake.CallsBy["Checkout"]
			fake.Unlock()
			if reads != 1 {
				return fmt.Sprintf("continue made %d session reads, want 1", reads)
			}
			return claimCheckoutIntentIs(cx, intentOpen)
		},
	},
	"route GET /a/{sqid}/billing/done": {
		setup: func(t *testing.T, cx *claimCase) {
			claimOpenIntentWorld(t, cx)
			if _, err := cx.srv.billing.cfg.Provider.(*billingtest.Fake).CompleteCheckout("cs_claim"); err != nil {
				t.Fatal(err)
			}
		},
		do:     claimPageReply("/a/bab/billing/done?session=cs_claim"),
		status: http.StatusSeeOther, loc: "/a/bab/billing",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if msg := claimCheckoutIntentIs(cx, intentCompleted); msg != "" {
				return msg
			}
			return claimBillingPlanIs(t, cx, "personal")
		},
	},
	"route POST /a/{sqid}/billing/change": {
		setup:  claimChangeWorld,
		do:     claimFormReply("/a/bab/billing/change", "pack", "apps", "quantity", "1"),
		status: http.StatusSeeOther, loc: "/a/bab/billing",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			fake := cx.srv.billing.cfg.Provider.(*billingtest.Fake)
			fake.Lock()
			var q int64
			for _, it := range fake.Subs["sub_claim"].Items {
				if it.PriceID == testPriceID("example-v1/pack/apps/usd") {
					q = it.Quantity
				}
			}
			fake.Unlock()
			if q != 1 {
				return fmt.Sprintf("bab's apps pack is at %d at the provider, want 1", q)
			}
			return claimBillingPlanIs(t, cx, "personal")
		},
	},
	"route POST /a/{sqid}/billing/renewal": {
		setup:  claimBillingWorld,
		do:     claimFormReply("/a/bab/billing/renewal", "renewal", "stop"),
		status: http.StatusSeeOther, loc: "/a/bab/billing",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			fake := cx.srv.billing.cfg.Provider.(*billingtest.Fake)
			fake.Lock()
			stopped := fake.Subs["sub_claim"].CancelAtPeriodEnd
			fake.Unlock()
			if !stopped {
				return "bab's subscription still renews at the provider"
			}
			return claimBillingPlanIs(t, cx, "personal")
		},
	},
	"route POST /api/cli/billing/house": {
		setup: claimBillingWorld,
		do:    claimAPIReply(http.MethodPost, "/api/cli/billing/house", `{"account":"bab","on":true,"note":"census"}`),
		body:  []string{`"house":true`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			acct, err := cx.srv.store.AccountBySqid("bab")
			if err != nil || acct == nil {
				t.Fatalf("bab: %v", err)
			}
			if house, err := cx.srv.store.BillingHouse(acct.ID); err != nil || !house {
				return "bab is not marked as a house account"
			}
			return ""
		},
	},
	"route POST /api/cli/billing/problems/{id}/close": {
		setup: claimBillingProblemWorld,
		do: func(t *testing.T, cx *claimCase) claimReply {
			open, err := cx.srv.store.BillingProblems(false)
			if err != nil || len(open) != 1 {
				t.Fatalf("open problems: %v %v", open, err)
			}
			return cx.apiReply(t, http.MethodPost, fmt.Sprintf("/api/cli/billing/problems/%d/close", open[0].ID), `{"note":"census"}`)
		},
		body: []string{`"note":"census"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if open, err := cx.srv.store.BillingProblems(false); err != nil || len(open) != 0 {
				return "the billing problem is still open"
			}
			return ""
		},
	},
	"route POST /api/cli/accounts/{account}/plan": {
		setup: func(t *testing.T, cx *claimCase) { cx.srv.cfg.PlanCatalog = examplePlanCatalog(t) },
		do:    claimAPIReply(http.MethodPost, "/api/cli/accounts/bab/plan", `{"plan":"personal","reason":"census"}`),
		body:  []string{`"plan":"personal"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			var rec plans.Record
			if !cx.bucketJSON(plans.LimitsKey("bab"), &rec) || rec.Plan != "personal" {
				return "the personal plan was not published for bab"
			}
			return ""
		},
	},
	"route POST /api/cli/accounts/{account}/store/approve": {
		setup: func(t *testing.T, cx *claimCase) {
			cx.mustAPI(t, http.MethodPost, "/api/cli/accounts/bab/store/apply", `{"note":"census"}`, http.StatusOK)
		},
		do:   claimAPIReply(http.MethodPost, "/api/cli/accounts/bab/store/approve", `{}`),
		body: []string{`"entitlement"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if e := cx.entitlement(t); e == nil || !e.Approved() {
				return "the storage entitlement is not approved"
			}
			return ""
		},
	},
	"route POST /api/cli/accounts/{account}/store/decline": {
		setup: func(t *testing.T, cx *claimCase) {
			cx.mustAPI(t, http.MethodPost, "/api/cli/accounts/bab/store/apply", `{"note":"census"}`, http.StatusOK)
		},
		do:   claimAPIReply(http.MethodPost, "/api/cli/accounts/bab/store/decline", `{"reason":"census decline"}`),
		body: []string{`"entitlement"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if e := cx.entitlement(t); e == nil || e.Decision == nil || e.Decision.Approved || e.Decision.Reason != "census decline" {
				return "the storage entitlement is not declined with the reason"
			}
			return ""
		},
	},
	"route POST /fleet/store/{account}/{decision}": {
		setup: func(t *testing.T, cx *claimCase) {
			cx.mustAPI(t, http.MethodPost, "/api/cli/accounts/bab/store/apply", `{"note":"census"}`, http.StatusOK)
		},
		do:     claimFormReply("/fleet/store/bab/decline", "reason", "census decline"),
		status: http.StatusSeeOther, loc: "/fleet/store",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if e := cx.entitlement(t); e == nil || e.Decision == nil || e.Decision.Approved {
				return "the storage entitlement is not declined"
			}
			return ""
		},
	},

	// ---- the platform system doors ----
	"route PUT /api/cli/accounts/{account}/platform": {
		setup: func(t *testing.T, cx *claimCase) { cx.secondAccount(t) },
		do:    claimAPIReply(http.MethodPut, "/api/cli/accounts/"+claimSecondSqid+"/platform", `{"max_customers":5,"reason":"census"}`),
		body:  []string{`"state":"active"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if g, err := cx.st.PlatformGrant(context.Background(), 2); err != nil || g == nil ||
				g.State != PlatformGrantActive || g.MaxCustomers != 5 || g.Reason != "census" {
				return fmt.Sprintf("the second account has no census grant: %+v %v", g, err)
			}
			return ""
		},
	},
	"route POST /api/cli/accounts/{account}/platform/revoke": {
		setup: claimPlatformGranted,
		do:    claimAPIReply(http.MethodPost, "/api/cli/accounts/"+claimSecondSqid+"/platform/revoke", `{"reason":"census"}`),
		body:  []string{`"state":"revoked"`, `"credentials_ended":0`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if g, err := cx.st.PlatformGrant(context.Background(), 2); err != nil || g == nil ||
				g.State != PlatformGrantRevoked || g.Generation != 2 || g.RevokeReason != "census" {
				return fmt.Sprintf("the second account's grant is not revoked: %+v %v", g, err)
			}
			return ""
		},
	},
	"route POST /api/cli/platform/{account}/customers": {
		setup: func(t *testing.T, cx *claimCase) {
			claimPlatformGranted(t, cx)
			// The bucket knows the second account, so the mint takes the
			// next free id rather than the platform's own.
			if err := WriteAccountManifest(context.Background(), cx.srv.cfg.Releases, 2, claimSecondSqid, "second", time.Now()); err != nil {
				t.Fatal(err)
			}
		},
		do:     claimAPIReply(http.MethodPost, "/api/cli/platform/"+claimSecondSqid+"/customers", `{"name":"census","ref":"census"}`),
		status: http.StatusCreated,
		body:   []string{`"created":true`, `"ref":"census"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			ctx := context.Background()
			c, err := cx.st.LinkedCustomerByRef(ctx, claimSecondSqid, "census")
			if err != nil || c == nil || c.Name != "census" {
				return fmt.Sprintf("the second account has no census customer: %+v %v", c, err)
			}
			if p, err := cx.st.PendingPlatformMints(ctx, claimSecondSqid); err != nil || len(p) != 0 {
				return fmt.Sprintf("the census create left pending mints %+v %v", p, err)
			}
			return ""
		},
	},
	"route PATCH /api/cli/platform/{account}/customers/{customer}": {
		setup: func(t *testing.T, cx *claimCase) {
			claimPlatformCustomer(t, cx)
			// The customer's manifest, which a rename rewrites first.
			if err := WriteAccountManifest(context.Background(), cx.srv.cfg.Releases, 40, claimCustomerSqid, "census", time.Now()); err != nil {
				t.Fatal(err)
			}
		},
		do:   claimAPIReply(http.MethodPatch, "/api/cli/platform/"+claimSecondSqid+"/customers/"+claimCustomerSqid, `{"name":"census-2"}`),
		body: []string{`"name":"census-2"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			c, err := cx.st.LinkedCustomer(context.Background(), claimSecondSqid, claimCustomerSqid)
			if err != nil || c == nil || c.Name != "census-2" {
				return fmt.Sprintf("the census customer was not renamed: %+v %v", c, err)
			}
			return ""
		},
	},
	"route PUT /api/cli/system/managed-fleets": {
		do:   claimAPIReply(http.MethodPut, "/api/cli/system/managed-fleets", `{"enabled":false,"ceiling":3}`),
		body: []string{`"ceiling":3`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			raw, _, err := cx.rel.Get(context.Background(), managedConfigKey)
			if err != nil {
				return "configuration missing"
			}
			c, err := decodeManagedConfig(raw)
			if err != nil || c.Ceiling != 3 || c.Enabled {
				return "configuration differs"
			}
			return ""
		},
	},
	"route POST /api/cli/system/antivirus": {
		do:   claimAPIReply(http.MethodPost, "/api/cli/system/antivirus", `{"enabled":true}`),
		body: []string{`"enabled":true`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			av, _, err := release.GetAntivirus(context.Background(), cx.rel)
			if err != nil || av == nil || !av.Enabled || av.By != claimFxOwner {
				return "the deployment's scanning switch is not on, set by the owner"
			}
			return ""
		},
	},
	"route POST /api/cli/system/layout": {
		do:   claimAPIReply(http.MethodPost, "/api/cli/system/layout", `{"mode":"flat"}`),
		body: []string{`"mode":"flat"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			log, found, err := release.LoadLayoutIntents(context.Background(), cx.rel)
			if err != nil || !found || len(log.Requests) == 0 || log.Requests[len(log.Requests)-1].Mode != release.LayoutModeFlat {
				return "no flat layout intent was recorded"
			}
			return ""
		},
	},
	"route POST /api/cli/system/pointer-digests": {
		do:   claimAPIReply(http.MethodPost, "/api/cli/system/pointer-digests", `{"on":true,"accounts":["bab"]}`),
		body: []string{`"account":"bab","on":true`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			m, err := release.ReadDigestMarker(context.Background(), cx.rel, cx.pub, "bab")
			if err != nil || m == nil || m.By != claimFxOwner {
				return "bab's pointer digest marker is not on, written by the owner"
			}
			return ""
		},
	},
	"route POST /api/cli/system/seeds-floor": {
		do:   claimAPIReply(http.MethodPost, "/api/cli/system/seeds-floor", `{"min_release":"v0.27.0"}`),
		body: []string{`"min_release":"v0.27.0"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			f, err := seeds.ReadFloor(context.Background(), cx.rel)
			if err != nil || f == nil || f.MinRelease != "v0.27.0" {
				return "no seeds floor at v0.27.0 was published"
			}
			return ""
		},
	},
	"route PUT /api/cli/system/upload": {
		do:   func(t *testing.T, cx *claimCase) claimReply { return cx.systemUploadReply(t, "66587fa") },
		body: []string{`"upload"`, `"size"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			handle := claimReplyField(t, r.Body, "upload")
			cx.srv.systemMu.Lock()
			up, ok := cx.srv.systemUploads[handle]
			cx.srv.systemMu.Unlock()
			if !ok || up.version != "66587fa" || up.platform != "linux-arm64" {
				return "the console holds no parked build under the handle it answered"
			}
			return ""
		},
	},
	"route POST /api/cli/system/update": {
		setup: func(t *testing.T, cx *claimCase) {
			cx.stageSystemCandidate(t, "66587fa")
			up := cx.systemUploadReply(t, "66587fa")
			if up.Status != http.StatusOK {
				t.Fatalf("stage upload: %s", up)
			}
			cx.vars["upload"] = claimReplyField(t, up.Body, "upload")
		},
		do:   claimAPIReply(http.MethodPost, "/api/cli/system/update", `{"channel":"canary","upload":"<upload>"}`),
		body: []string{`"job"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			job := cx.systemJob(t, claimReplyField(t, r.Body, "job"))
			if job["error"] != "" {
				return "the update job failed"
			}
			if got := cx.systemVersion("canary"); got != "66587fa" {
				return `the canary pointer names "` + got + `", want 66587fa`
			}
			return ""
		},
	},
	"route POST /api/cli/system/activation/cancel": {
		setup: func(t *testing.T, cx *claimCase) {
			ctx := context.Background()
			cx.systemRelease(t, "canary", "66587fa")
			current, _, err := release.GetSystemPointer(ctx, cx.rel, cx.pub, "router", "canary")
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := release.PrepareSystemPromotion(ctx, cx.rel, release.RootSigner(cx.priv), "router", "canary", current.Current, release.SystemPromoteOptions{}, "claim-cancel-probe")
			if err != nil {
				t.Fatal(err)
			}
			d := cx.claimFixtureDirectory()
			o, err := d.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			h := hostactors.Reservation{ID: prepared.ID, Publication: &prepared, RequestSHA256: strings.Repeat("a", 64), UpdateMode: "promote", FloorSHA256: o.Roster.FloorSHA256, Actors: map[string]string{}, Releases: map[string]hostactors.Report{}}
			for ref, box := range o.Roster.Boxes {
				h.Actors["box:"+ref] = box.Enrollment
				h.Releases["box:"+ref] = hostactors.Report{Enrollment: box.Enrollment}
				break
			}
			next := hostactors.Clone(o.Roster)
			next.Activations[h.ID] = h
			raw, err := release.SignRootEnvelope(release.RootSigner(cx.priv), next)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = cx.rel.Put(ctx, hostactors.Key, raw, o.ETag); err != nil {
				t.Fatal(err)
			}
			raw, err = json.Marshal(prepared)
			if err != nil {
				t.Fatal(err)
			}
			cx.vars["cancel-publication"] = string(raw)
		},
		do:   claimAPIReply(http.MethodPost, "/api/cli/system/activation/cancel", `{"channel":"canary","activation":"claim-cancel-probe"}`),
		body: []string{`"activation":"claim-cancel-probe"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			ctx := context.Background()
			o, err := cx.claimFixtureDirectory().Read(ctx)
			if err != nil {
				return "cannot read roster after cancellation"
			}
			if _, ok := o.Roster.Activations["claim-cancel-probe"]; ok {
				return "activation remains held"
			}
			var p release.SystemPublication
			if err = json.Unmarshal([]byte(cx.vars["cancel-publication"]), &p); err != nil {
				t.Fatal(err)
			}
			if _, err = release.PublishSystemPublication(ctx, cx.rel, cx.pub, p); !errors.Is(err, release.ErrCASConflict) {
				return "cancelled publication was not fenced"
			}
			if cx.systemVersion("canary") != "66587fa" {
				return "cancellation changed the running version"
			}
			return ""
		},
	},
	// The hold doors. Holds are refused on a deployment with activation
	// reservations (#1442 round 3), which the claim world is, so each
	// probe first takes this world's reservation objects away, then holds
	// (or releases) a reporting platform box on canary.
	"route POST /api/cli/system/hold": {
		setup: func(t *testing.T, cx *claimCase) { cx.holdWorld(t, false) },
		do:    claimAPIReply(http.MethodPost, "/api/cli/system/hold", `{"channel":"canary","boxes":["claim-plat"]}`),
		body:  []string{`"box":"claim-plat"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			p, _, err := release.GetSystemPointer(context.Background(), cx.rel, cx.pub, "router", "canary")
			if err != nil {
				return "cannot read the canary pointer"
			}
			if _, ok := p.HoldFor("", "claim-plat"); !ok {
				return "the canary pointer does not hold claim-plat"
			}
			return ""
		},
	},
	"route POST /api/cli/system/hold/release": {
		setup: func(t *testing.T, cx *claimCase) { cx.holdWorld(t, true) },
		do:    claimAPIReply(http.MethodPost, "/api/cli/system/hold/release", `{"channel":"canary","box":"claim-plat"}`),
		body:  []string{`"box":"claim-plat"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			p, _, err := release.GetSystemPointer(context.Background(), cx.rel, cx.pub, "router", "canary")
			if err != nil {
				return "cannot read the canary pointer"
			}
			if _, ok := p.HoldFor("", "claim-plat"); ok {
				return "the canary pointer still holds claim-plat"
			}
			return ""
		},
	},
	"route POST /api/cli/system/rollback": {
		setup: func(t *testing.T, cx *claimCase) {
			cx.systemRelease(t, "canary", "66587fa")
			cx.systemRelease(t, "canary", "77698ab")
			if got := cx.systemVersion("canary"); got != "77698ab" {
				t.Fatalf("stage rollback: canary names %q, want 77698ab", got)
			}
		},
		do:   claimAPIReply(http.MethodPost, "/api/cli/system/rollback", `{"channel":"canary"}`),
		body: []string{`"version":"66587fa"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if got := cx.systemVersion("canary"); got != "66587fa" {
				return `the canary pointer names "` + got + `", want the first build 66587fa`
			}
			return ""
		},
	},
	"route PUT /api/cli/system/geoip": {
		serial: "withFixtureProbes swaps the package variable geoipProbeAddrs",
		setup:  func(t *testing.T, cx *claimCase) { claimMustRunAlone(t, "geoip probe"); withFixtureProbes(t) },
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.apiReply(t, http.MethodPut, "/api/cli/system/geoip", string(fixture(t, "GeoIP2-City-Test.mmdb")))
		},
		status: http.StatusAccepted, body: []string{`"job"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			// The publish is a job: the 202 only says it was accepted.
			for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				raw, _, err := cx.rel.Get(context.Background(), geoip.PointerKey)
				if err != nil {
					continue
				}
				if ptr, err := geoip.ParsePointer(raw); err == nil && ptr.DatabaseType == "GeoIP2-City" && cx.bucketHas(ptr.Key) {
					return ""
				}
			}
			return "the geoip pointer never named the uploaded database"
		},
	},
	"route DELETE /api/cli/system/geoip": {
		serial: "withFixtureProbes swaps the package variable geoipProbeAddrs",
		setup: func(t *testing.T, cx *claimCase) {
			claimMustRunAlone(t, "geoip probe")
			withFixtureProbes(t)
			if _, err := cx.srv.geoip.Publish(context.Background(), strings.NewReader(string(fixture(t, "GeoIP2-City-Test.mmdb"))), geoipPublishOpts{Origin: "manual"}); err != nil {
				t.Fatalf("stage a published geoip database: %v", err)
			}
			if !cx.bucketHas(geoip.PointerKey) {
				t.Fatal("stage a published geoip database: no pointer")
			}
		},
		do:   claimAPIReply(http.MethodDelete, "/api/cli/system/geoip", ""),
		body: []string{`"off":true`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if cx.bucketHas(geoip.PointerKey) {
				return "the geoip pointer is still published"
			}
			keys, err := cx.rel.List(context.Background(), geoip.Prefix)
			if err != nil {
				return err.Error()
			}
			for _, k := range keys {
				if strings.HasSuffix(k, ".mmdb") {
					return "the blob " + k + " survived turning geoip off"
				}
			}
			return ""
		},
	},
}

// claimBillingWorld switches billing on with a Fake provider, binds bab to
// customer cus_claim, gives it an active Personal subscription the sync
// pass will find, and marks billing ready.
func claimBillingWorld(t *testing.T, cx *claimCase) {
	t.Helper()
	fake := enableBilling(t, cx.srv)
	acct, err := cx.srv.store.AccountBySqid("bab")
	if err != nil || acct == nil {
		t.Fatalf("bab: %v", err)
	}
	if err := cx.srv.store.SetBillingCustomer(acct.ID, "cus_claim", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := cx.srv.store.PutBillingState(billingAccount{AccountID: acct.ID, Subscription: "sub_claim", State: billing.StatePending, PaidPacks: map[string]int{}}); err != nil {
		t.Fatal(err)
	}
	fake.Subs["sub_claim"] = testPersonalSub("sub_claim", "cus_claim", "bab", "active", nil)
	cx.srv.billing.ready.Store(true)
}

// claimChangeWorld is claimBillingWorld with two apps packs on sub_claim, so
// a reduction to one is a change with no charge and no step-up.
func claimChangeWorld(t *testing.T, cx *claimCase) {
	t.Helper()
	claimBillingWorld(t, cx)
	fake := cx.srv.billing.cfg.Provider.(*billingtest.Fake)
	fake.Lock()
	fake.Subs["sub_claim"] = testPersonalSub("sub_claim", "cus_claim", "bab", "active", map[string]int64{"apps": 2})
	fake.Unlock()
}

// claimCheckoutWorld switches billing on with a Fake provider and binds bab
// to customer cus_claim, with no subscription: a first purchase.
func claimCheckoutWorld(t *testing.T, cx *claimCase) {
	t.Helper()
	enableBilling(t, cx.srv)
	acct, err := cx.srv.store.AccountBySqid("bab")
	if err != nil || acct == nil {
		t.Fatalf("bab: %v", err)
	}
	if err := cx.srv.store.SetBillingCustomer(acct.ID, "cus_claim", time.Now()); err != nil {
		t.Fatal(err)
	}
	cx.srv.billing.ready.Store(true)
}

// claimOpenIntentWorld is claimCheckoutWorld with an open Checkout intent
// for Personal whose session cs_claim the provider has open.
func claimOpenIntentWorld(t *testing.T, cx *claimCase) {
	t.Helper()
	claimCheckoutWorld(t, cx)
	acct, _ := cx.srv.store.AccountBySqid("bab")
	fake := cx.srv.billing.cfg.Provider.(*billingtest.Fake)
	fake.Lock()
	expires := fake.ProviderClock.Add(checkoutLifetime)
	fake.Unlock()
	req := billing.CheckoutRequest{Customer: "cus_claim", AccountSqid: "bab", IntentID: "ci_claim", Book: cx.srv.billing.cfg.Book.Version,
		Currency: "usd", Items: []billing.CheckoutItem{{PriceID: testPriceID("example-v1/personal/usd"), Quantity: 1}}, ExpiresAt: expires,
		IdempotencyKey: "checkout:ci_claim"}
	fake.AddSession(&billingtest.Session{CheckoutInfo: billing.CheckoutInfo{ID: "cs_claim", Customer: "cus_claim", IntentID: "ci_claim",
		State: billing.CheckoutOpen, ExpiresAt: expires}, Request: req})
	p, err := fake.PrepareCheckout(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := cx.srv.store.PutCheckoutIntent(checkoutIntent{AccountID: acct.ID, ID: "ci_claim", Session: "cs_claim",
		URL: "https://checkout.example.test/c/cs_claim", Book: req.Book, Plan: "personal", Currency: "usd", Prepared: p,
		State: intentOpen, CreatedAt: time.Now(), ExpiresAt: expires, FirstSentAt: expires.Add(-checkoutLifetime)}); err != nil {
		t.Fatal(err)
	}
}

// claimCheckoutIntentIs reports "" when bab's Checkout intent is in state.
func claimCheckoutIntentIs(cx *claimCase, state string) string {
	acct, err := cx.srv.store.AccountBySqid("bab")
	if err != nil || acct == nil {
		return "no bab account"
	}
	ci, err := cx.srv.store.CheckoutIntent(acct.ID)
	if err != nil || ci == nil || ci.State != state {
		return fmt.Sprintf("bab's Checkout intent is not %s: %+v %v", state, ci, err)
	}
	return ""
}

// claimBillingWebhookReply delivers a signed Fake event for sub_claim.
func claimBillingWebhookReply(t *testing.T, cx *claimCase) claimReply {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, cx.ts.URL+"/billing/webhook",
		strings.NewReader(`{"id":"evt_claim","kind":"subscription","object":"sub_claim","live":false}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Fake-Signature", "ok")
	resp, err := cx.ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return claimReply{Status: resp.StatusCode}
}

// claimBillingPlanIs reports "" when bab's plan row says plan, written by
// billing.
func claimBillingPlanIs(t *testing.T, cx *claimCase, plan string) string {
	acct, err := cx.srv.store.AccountBySqid("bab")
	if err != nil || acct == nil {
		return "no bab account"
	}
	row, err := cx.srv.store.AccountPlan(acct.ID)
	if err != nil || row == nil || row.Plan != plan || row.Source != PlanSourceBilling {
		return fmt.Sprintf("bab's plan row is not %s from billing: %+v", plan, row)
	}
	return ""
}

// claimBillingProblemWorld is claimBillingWorld with an open problem on a
// subscription the provider says has ended, so it can be closed.
func claimBillingProblemWorld(t *testing.T, cx *claimCase) {
	t.Helper()
	claimBillingWorld(t, cx)
	acct, err := cx.srv.store.AccountBySqid("bab")
	if err != nil || acct == nil {
		t.Fatalf("bab: %v", err)
	}
	fake := cx.srv.billing.cfg.Provider.(*billingtest.Fake)
	fake.Subs["sub_old"] = testPersonalSub("sub_old", "cus_claim", "bab", "canceled", nil)
	if _, err := cx.srv.store.OpenBillingProblem(acct.ID, "sub_old", problemUnrecognised, "census", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// claimGettingStartedProbe drives one Getting started preference POST as the
// owner. want says whether mark must be present afterwards; Show (want
// false) is staged with mark already set, so its effect is the deletion.
func claimGettingStartedProbe(action string, kv []string, mark gsMark, want bool) claimProbe {
	form := append([]string{}, kv...)
	return claimProbe{
		setup: func(t *testing.T, cx *claimCase) {
			if want {
				return
			}
			if err := cx.st.SetGettingStartedMark(OpsAccountID, claimFxOwner, mark, time.Now()); err != nil {
				t.Fatal(err)
			}
		},
		do:     claimFormReply("/a/bab/getting-started/"+action, form...),
		status: http.StatusSeeOther, loc: "/a/bab/",
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			marks, err := cx.st.GettingStartedMarks(context.Background(), OpsAccountID, claimFxOwner)
			if err != nil {
				return err.Error()
			}
			if marks[mark] != want {
				return fmt.Sprintf("getting started %s: the owner's %s mark is %v, want %v", action, mark, marks[mark], want)
			}
			return ""
		},
	}
}

// claimPlatformCustomer stages the second account as a platform with one
// customer account, ref census, for the platform doors' read probes.
func claimPlatformCustomer(t *testing.T, cx *claimCase) {
	t.Helper()
	claimPlatformGranted(t, cx)
	if err := cx.st.CreateLinkedAccount(context.Background(), NewLinkedAccount{ID: 40, Sqid: claimCustomerSqid,
		Name: "census", Platform: claimSecondSqid, Ref: "census", MintID: strings.Repeat("c0", 16),
		By: claimFxOwner}, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// claimPlatformCustomerBab links bab, which holds titogo, to the granted
// second account as its customer, for the per-customer credential door.
func claimPlatformCustomerBab(t *testing.T, cx *claimCase) {
	t.Helper()
	claimPlatformGranted(t, cx)
	if _, err := cx.st.db.ExecContext(context.Background(), `UPDATE accounts SET platform = ?, platform_ref = 'census'
 WHERE sqid = 'bab'`, claimSecondSqid); err != nil {
		t.Fatal(err)
	}
}

// claimPlatformGranted stages the second account with an active platform
// grant, for the grant door's read and revoke probes.
func claimPlatformGranted(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.secondAccount(t)
	if err := cx.st.PutPlatformGrant(context.Background(), PlatformGrant{AccountID: 2, MaxCustomers: 5,
		Reason: "census", GrantedBy: claimFxOwner}, time.Now()); err != nil {
		t.Fatal(err)
	}
}
