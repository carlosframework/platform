package console

import (
	"context"
	"fmt"
	"html"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/metrics"
)

// alertsPageFixture is an operator signed in to a console whose alert
// senders reach notifyFixture's recorders, with the confirmation limit on
// the same clock as the senders.
type alertsPageFixture struct {
	*notifyFixture
	c    *http.Client
	csrf string
}

func newAlertsPageFixture(t *testing.T) *alertsPageFixture {
	t.Helper()
	nf := newNotifyFixture(t)
	c := signInOperator(t, nf.consoleFixture)
	af := &alertsPageFixture{notifyFixture: nf, c: c, csrf: sessionToken(t, nf.consoleFixture, c)}
	nf.srv.limits.now = func() time.Time { return af.now }
	return af
}

// post sends an operator form with the session's CSRF token.
func (af *alertsPageFixture) post(t *testing.T, path string, kv ...string) (int, string) {
	t.Helper()
	v := url.Values{"csrf": {af.csrf}}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Add(kv[i], kv[i+1])
	}
	status, loc, _ := postForm(t, af.c, af.ts.URL+path, v)
	return status, loc
}

// page is /fleet/alerts as the operator sees it, flash included.
func (af *alertsPageFixture) page(t *testing.T, path string) string {
	t.Helper()
	status, _, body := get(t, af.c, af.ts.URL+path)
	if status != http.StatusOK {
		t.Fatalf("%s = %d: %s", path, status, body)
	}
	return body
}

// addAndFlash posts an add and returns the page it redirects to.
func (af *alertsPageFixture) addAndFlash(t *testing.T, kv ...string) string {
	t.Helper()
	status, loc := af.post(t, "/fleet/alerts/connectors", kv...)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/fleet/alerts") {
		t.Fatalf("add %v = %d %q", kv, status, loc)
	}
	return af.page(t, "/fleet/alerts")
}

func (af *alertsPageFixture) fleetConnectors(t *testing.T) []alertConnector {
	t.Helper()
	cs, err := af.st.AlertConnectors(alertScopeFleet)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

const testSlackURL = "https://hooks.slack.com/services/T0SECRET/B0SECRET/xoxSecretPathTail"

var confirmLinkRE = regexp.MustCompile(`/alerts/confirm/([A-Za-z0-9_-]+)`)

func TestFleetAlertsNotOperator404(t *testing.T) {
	af := newAlertsPageFixture(t)
	out := newBrowser(t)
	_, _, ghost := get(t, out, af.ts.URL+"/this-route-does-not-exist")
	notOperator := signInPaul(t, af.consoleFixture)
	if err := af.st.SetOperator("paul@keymail.dev", false); err != nil {
		t.Fatal(err)
	}
	csrf := sessionToken(t, af.consoleFixture, notOperator)
	gets := []string{"/fleet/alerts", "/fleet/alerts/history", "/fleet/alerts/history?incident=1"}
	posts := []string{"/fleet/alerts/connectors", "/fleet/alerts/connectors/1/test", "/fleet/alerts/connectors/1/delete",
		"/fleet/alerts/connectors/1/confirm-link", "/fleet/alerts/rules/box_silent", copyAppsPath, copyAppsDelete}
	for who, c := range map[string]*http.Client{"signed out": out, "not an operator": notOperator} {
		for _, p := range gets {
			if st, _, body := get(t, c, af.ts.URL+p); st != http.StatusNotFound || body != ghost {
				t.Errorf("GET %s %s = %d %q, want the missing-route 404", p, who, st, body)
			}
		}
		for _, p := range posts {
			v := url.Values{"csrf": {csrf}, "kind": {"email"}, "name": {"x"}, "target": {"x@example.com"}, "threshold": {"30"}}
			if st, _, body := postForm(t, c, af.ts.URL+p, v); st != http.StatusNotFound || body != ghost {
				t.Errorf("POST %s %s = %d %q, want the missing-route 404", p, who, st, body)
			}
		}
	}
	if len(af.fleetConnectors(t)) != 0 {
		t.Fatal("a refused request added a connector")
	}
	// A wrong method answers what an unknown route does, even to an
	// operator: the POST doors do not announce themselves.
	if err := af.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	for _, p := range posts {
		if st, _, body := get(t, af.c, af.ts.URL+p); st != http.StatusNotFound || body != ghost {
			t.Errorf("GET %s as an operator = %d %q, want the missing-route 404", p, st, body)
		}
	}
}

func TestFleetAlertsAddSlackSendsTestWithConfirm(t *testing.T) {
	af := newAlertsPageFixture(t)
	body := af.addAndFlash(t, "kind", "slack", "name", "ops channel", "target", testSlackURL)
	if !strings.Contains(body, alertPageCopy["conn.added.slack"]) {
		t.Errorf("no added notice on the page")
	}
	cs := af.fleetConnectors(t)
	if len(cs) != 1 || cs[0].Kind != alertConnectorSlack || cs[0].Confirmed || cs[0].Name != "ops channel" {
		t.Fatalf("connectors = %+v", cs)
	}
	if !strings.Contains(body, alertPageCopy["conn.status.unconfirmed"]) {
		t.Error("the new connector does not read as waiting for confirmation")
	}
	// The stored target is sealed: what it opens to is the URL typed.
	sealed, plain, err := af.st.AlertConnectorTarget(cs[0].ID)
	if err != nil || plain != "" {
		t.Fatalf("target: plain %q err %v", plain, err)
	}
	if p, err := af.seal.Open(sealed); err != nil || string(p) != testSlackURL {
		t.Fatalf("sealed target opens to %q (%v)", p, err)
	}
	if got := af.outbox(t, cs[0].ID); len(got) != 1 || got[0].kind != "verify" {
		t.Fatalf("outbox = %+v, want one verify row", got)
	}
	af.drain(t)
	reqs := af.hook.requests()
	if len(reqs) != 1 {
		t.Fatalf("Slack got %d posts, want the test", len(reqs))
	}
	m := confirmLinkRE.FindStringSubmatch(string(reqs[0].body))
	if m == nil {
		t.Fatalf("the Slack test carries no confirm link: %s", reqs[0].body)
	}
	if af.connector(t, cs[0].ID).Confirmed {
		t.Fatal("sending the test confirmed the connector")
	}
	door := newBrowser(t)
	if st, _, _ := postForm(t, door, af.ts.URL+"/alerts/confirm/"+m[1], url.Values{}); st != http.StatusOK {
		t.Fatalf("confirm POST = %d", st)
	}
	if !af.connector(t, cs[0].ID).Confirmed {
		t.Fatal("the confirm link did not confirm the connector")
	}
	// One use.
	if _, err := af.st.PeekAlertToken(m[1], alertTokenConfirm, af.now); err != errAlertTokenUsed {
		t.Fatalf("the confirm token after use: %v", err)
	}
}

func TestFleetAlertsAddSlackRefusesNonSlackHost(t *testing.T) {
	af := newAlertsPageFixture(t)
	for _, target := range []string{"https://example.com/services/T/B/x", "https://hooks.slack.com.example.com/x",
		"http://hooks.slack.com/services/x", "https://hooks.slack.com:8443/services/x"} {
		body := af.addAndFlash(t, "kind", "slack", "name", "ops", "target", target)
		if !strings.Contains(body, `rst-tone="negative"`) {
			t.Errorf("%s: no error on the page", target)
		}
		if strings.Contains(body, target) {
			t.Errorf("%s: the refused URL is echoed back", target)
		}
	}
	body := af.addAndFlash(t, "kind", "slack", "name", "ops", "target", "https://example.com/services/T/B/x")
	if !strings.Contains(body, alertCopy["url.slack"]) {
		t.Errorf("the refusal does not say why")
	}
	if cs := af.fleetConnectors(t); len(cs) != 0 {
		t.Fatalf("a refused URL was stored: %+v", cs)
	}
	af.drain(t)
	if n := len(af.hook.requests()); n != 0 {
		t.Fatalf("%d sends after a refused add", n)
	}
}

func TestFleetAlertsSecretNeverRendered(t *testing.T) {
	af := newAlertsPageFixture(t)
	af.addAndFlash(t, "kind", "slack", "name", "ops channel", "target", testSlackURL)
	af.hook.setStatus(http.StatusInternalServerError)
	af.addAndFlash(t, "kind", "webhook", "name", "pager", "target", "https://hooks.example.net/in/WebhookSecretTail")
	for _, path := range []string{"/fleet/alerts", "/fleet/alerts/history"} {
		body := af.page(t, path)
		for _, secret := range []string{"T0SECRET", "B0SECRET", "xoxSecretPathTail", "/services/", "WebhookSecret", "/in/"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s renders %q", path, secret)
			}
		}
	}
	body := af.page(t, "/fleet/alerts")
	for _, want := range []string{"hooks.slack.com, ends in Tail", "hooks.example.net, ends in Tail"} {
		if !strings.Contains(body, want) {
			t.Errorf("/fleet/alerts lacks the hint %q", want)
		}
	}
}

func TestFleetAlertsRepeatedTestOnUnconfirmedEmailRefused(t *testing.T) {
	af := newAlertsPageFixture(t)
	body := af.addAndFlash(t, "kind", "email", "name", "on call", "target", "Oncall@Example.com")
	if !strings.Contains(body, "A confirm link is on its way to oncall@example.com.") {
		t.Errorf("no added notice naming the address")
	}
	cs := af.fleetConnectors(t)
	if len(cs) != 1 || cs[0].Confirmed || cs[0].Kind != alertConnectorEmail {
		t.Fatalf("connectors = %+v", cs)
	}
	if _, plain, err := af.st.AlertConnectorTarget(cs[0].ID); err != nil || plain != "oncall@example.com" {
		t.Fatalf("stored address %q (%v)", plain, err)
	}
	if got := af.outbox(t, cs[0].ID); len(got) != 1 || got[0].kind != "verify" {
		t.Fatalf("outbox = %+v, want the confirmation", got)
	}
	for i := 0; i < 2; i++ {
		status, _ := af.post(t, "/fleet/alerts/connectors/"+itoa(cs[0].ID)+"/test")
		if status != http.StatusSeeOther {
			t.Fatalf("test = %d", status)
		}
		body = af.page(t, "/fleet/alerts")
		if !strings.Contains(body, "This address is not confirmed yet. Open the confirm link we sent to oncall@example.com.") {
			t.Errorf("try %d: the test was not refused in words", i)
		}
	}
	if got := af.outbox(t, cs[0].ID); len(got) != 1 {
		t.Fatalf("outbox = %+v: a refused test queued something", got)
	}
	if n := len(af.mail.sentCopy()); n != 0 {
		t.Fatalf("%d emails sent to an unconfirmed address by a test", n)
	}
}

func TestFleetAlertsBoxRuleThresholdReadOnly(t *testing.T) {
	af := newAlertsPageFixture(t)
	body := af.page(t, "/fleet/alerts")
	disk := ruleSection(t, body, "disk")
	if !strings.Contains(disk, "CARLOS_ALERT_DISK_PCT") || !strings.Contains(disk, alertPageCopy["rules.th.readonly"]) {
		t.Errorf("the disk rule does not name its host.env variable read-only:\n%s", disk)
	}
	if strings.Contains(disk, `name="threshold"`) {
		t.Errorf("the disk rule has a threshold control:\n%s", disk)
	}
	if !strings.Contains(ruleSection(t, body, "box_silent"), `name="threshold"`) {
		t.Error("box_silent has no threshold control")
	}
	// A threshold posted for a box rule is not kept.
	if st, _ := af.post(t, "/fleet/alerts/rules/disk", "enabled", "on", "threshold", "50"); st != http.StatusSeeOther {
		t.Fatalf("disk rule save = %d", st)
	}
	settings, err := af.st.AlertRuleSettings(alertScopeFleet)
	if err != nil {
		t.Fatal(err)
	}
	if st := settings["disk"]; !st.Enabled || st.Threshold != nil {
		t.Fatalf("disk settings = %+v, want on with no threshold", st)
	}
	// box_silent: whole minutes from 5 to 1440 (ruling R-29).
	for _, bad := range []string{"4", "1441", "2.5", "x", "-10"} {
		af.post(t, "/fleet/alerts/rules/box_silent", "enabled", "on", "threshold", bad)
		if body := af.page(t, "/fleet/alerts"); !strings.Contains(body, "Enter a whole number from 5 to 1440.") {
			t.Errorf("threshold %q not refused in words", bad)
		}
	}
	settings, _ = af.st.AlertRuleSettings(alertScopeFleet)
	if _, set := settings["box_silent"]; set {
		t.Fatalf("a refused threshold was stored: %+v", settings["box_silent"])
	}
	af.post(t, "/fleet/alerts/rules/box_silent", "enabled", "on", "threshold", "30")
	settings, _ = af.st.AlertRuleSettings(alertScopeFleet)
	if th := settings["box_silent"].Threshold; th == nil || *th != 30 {
		t.Fatalf("box_silent threshold = %v, want 30", th)
	}
	if st, _ := af.post(t, "/fleet/alerts/rules/no_such_rule", "enabled", "on"); st != http.StatusNotFound {
		t.Fatalf("an unknown rule = %d, want 404", st)
	}
}

// ruleSection is the page's markup for one rule, from its anchor to the
// next rule's.
func ruleSection(t *testing.T, body, rule string) string {
	t.Helper()
	i := strings.Index(body, `id="rule-`+rule+`"`)
	if i < 0 {
		t.Fatalf("no rule-%s on the page", rule)
	}
	rest := body[i+1:]
	if j := strings.Index(rest, `id="rule-`); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// doorTokens mints one of each token for connector c, and a snooze for
// disk on box-1.
func doorTokens(t *testing.T, af *alertsPageFixture, c int64) (confirm, unsub, snooze string) {
	t.Helper()
	var err error
	if confirm, err = af.st.NewAlertToken(alertToken{Action: alertTokenConfirm, Scope: alertScopeFleet, ConnectorID: c,
		ExpiresAt: af.now.Add(alertConfirmLinkTTL)}); err != nil {
		t.Fatal(err)
	}
	if unsub, err = af.st.NewAlertToken(alertToken{Action: alertTokenUnsubscribe, Scope: alertScopeFleet, ConnectorID: c}); err != nil {
		t.Fatal(err)
	}
	if snooze, err = af.st.NewAlertToken(alertToken{Action: alertTokenSnooze, Scope: alertScopeFleet, Rule: "disk", Subject: "box-1",
		ExpiresAt: af.now.Add(alertSnoozeLinkTTL)}); err != nil {
		t.Fatal(err)
	}
	return confirm, unsub, snooze
}

func (af *alertsPageFixture) snoozeUntil(t *testing.T) (time.Time, bool) {
	t.Helper()
	var until int64
	err := af.st.db.QueryRow(`SELECT until FROM alert_snoozes WHERE scope = 'fleet' AND rule = 'disk' AND subject = 'box-1'`).Scan(&until)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(until, 0).UTC(), true
}

func TestAlertDoorGetDoesNotAct(t *testing.T) {
	af := newAlertsPageFixture(t)
	id := af.addEmail(t, alertScopeFleet, "a@example.com", "", false)
	confirm, unsub, snooze := doorTokens(t, af, id)
	door := newBrowser(t)
	for _, p := range []string{"/alerts/confirm/" + confirm, "/alerts/unsubscribe/" + unsub, "/alerts/snooze/" + snooze,
		"/alerts/snooze/" + snooze + "?for=1h"} {
		status, _, body := get(t, door, af.ts.URL+p)
		if status != http.StatusOK || !strings.Contains(body, `method="post"`) || !strings.Contains(body, alertPageCopy["door.scanner"]) {
			t.Errorf("GET %s = %d, want a page with a button: %s", p, status, body)
		}
	}
	if c := af.connector(t, id); c.Confirmed || c.Suspended {
		t.Fatalf("a GET acted on the connector: %+v", c)
	}
	if _, ok := af.snoozeUntil(t); ok {
		t.Fatal("a GET snoozed")
	}
	// The POSTs act, and the confirm link was not spent by its GET.
	for _, p := range []string{"/alerts/confirm/" + confirm, "/alerts/unsubscribe/" + unsub} {
		if st, _, body := postForm(t, door, af.ts.URL+p, url.Values{}); st != http.StatusOK {
			t.Fatalf("POST %s = %d %s", p, st, body)
		}
	}
	c := af.connector(t, id)
	if c.Confirmed || !c.Suspended || !c.Unsubscribed {
		t.Fatalf("after the POSTs the connector is %+v, want turned off and asking for consent again (R-37)", c)
	}
	// Unsubscribing turns the connector off, keeps it, and is idempotent.
	if st, _, body := postForm(t, door, af.ts.URL+"/alerts/unsubscribe/"+unsub, url.Values{}); st != http.StatusOK ||
		!strings.Contains(body, "Stopped. Nothing more will be sent to a@example.com.") {
		t.Fatalf("a second unsubscribe = %d %s", st, body)
	}
	var n int
	if err := af.st.db.QueryRow(`SELECT COUNT(*) FROM alert_meta WHERE k = ?`, alertUnsubscribedMarker(id)).Scan(&n); err != nil || n != 1 {
		t.Fatalf("unsubscribe recorded %d times (%v)", n, err)
	}
}

func TestAlertDoorWrongActionRefused(t *testing.T) {
	af := newAlertsPageFixture(t)
	id := af.addEmail(t, alertScopeFleet, "a@example.com", "", false)
	confirm, unsub, snooze := doorTokens(t, af, id)
	door := newBrowser(t)
	for _, c := range []struct{ path, tok string }{
		{"/alerts/confirm/", unsub}, {"/alerts/confirm/", snooze},
		{"/alerts/unsubscribe/", confirm}, {"/alerts/unsubscribe/", snooze},
		{"/alerts/snooze/", confirm}, {"/alerts/snooze/", unsub},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			var status int
			var body string
			if method == http.MethodGet {
				status, _, body = get(t, door, af.ts.URL+c.path+c.tok)
			} else {
				status, _, body = postForm(t, door, af.ts.URL+c.path+c.tok, url.Values{"for": {"1h"}})
			}
			if status != http.StatusBadRequest || !strings.Contains(body, alertPageCopy["door.err.action"]) {
				t.Errorf("%s %s<%s token> = %d, want refused", method, c.path, c.tok[:4], status)
			}
		}
	}
	if st, _, body := postForm(t, door, af.ts.URL+"/alerts/confirm/not-a-token", url.Values{}); st != http.StatusNotFound ||
		!strings.Contains(body, alertPageCopy["door.err.invalid"]) {
		t.Errorf("an unknown token = %d", st)
	}
	if c := af.connector(t, id); c.Confirmed || c.Suspended {
		t.Fatalf("a refused token acted: %+v", c)
	}
	if _, ok := af.snoozeUntil(t); ok {
		t.Fatal("a refused token snoozed")
	}
	// The right links still work: a refusal spent nothing.
	if _, err := af.st.PeekAlertToken(confirm, alertTokenConfirm, af.now); err != nil {
		t.Fatalf("the confirm token after the refusals: %v", err)
	}
	// An expired confirm link says so.
	af.now = af.now.Add(alertConfirmLinkTTL)
	if st, _, body := postForm(t, door, af.ts.URL+"/alerts/confirm/"+confirm, url.Values{}); st != http.StatusGone ||
		!strings.Contains(body, alertPageCopy["door.err.expired"]) {
		t.Errorf("an expired confirm = %d %s", st, body)
	}
}

func TestAlertDoorSnoozeInvalidDuration(t *testing.T) {
	af := newAlertsPageFixture(t)
	_, _, snooze := doorTokens(t, af, af.addEmail(t, alertScopeFleet, "a@example.com", "", true))
	door := newBrowser(t)
	for _, d := range []string{"", "2h", "1h1", "60m", "1W", "-1h", "168h"} {
		status, _, body := postForm(t, door, af.ts.URL+"/alerts/snooze/"+snooze, url.Values{"for": {d}})
		if status != http.StatusBadRequest || !strings.Contains(body, alertPageCopy["door.err.duration"]) {
			t.Errorf("for=%q = %d, want refused", d, status)
		}
	}
	// A for in the query is no different.
	if st, _, _ := postForm(t, door, af.ts.URL+"/alerts/snooze/"+snooze+"?for=2h", url.Values{}); st != http.StatusBadRequest {
		t.Errorf("?for=2h = %d", st)
	}
	if _, ok := af.snoozeUntil(t); ok {
		t.Fatal("a refused length snoozed")
	}
}

func TestAlertDoorSnoozeNotCumulative(t *testing.T) {
	af := newAlertsPageFixture(t)
	_, _, snooze := doorTokens(t, af, af.addEmail(t, alertScopeFleet, "a@example.com", "", true))
	door := newBrowser(t)
	use := func(d string) time.Time {
		t.Helper()
		if st, _, body := postForm(t, door, af.ts.URL+"/alerts/snooze/"+snooze, url.Values{"for": {d}}); st != http.StatusOK {
			t.Fatalf("for=%s = %d %s", d, st, body)
		}
		until, ok := af.snoozeUntil(t)
		if !ok {
			t.Fatalf("for=%s snoozed nothing", d)
		}
		return until
	}
	if got, want := use("1w"), af.now.Add(7*24*time.Hour); !got.Equal(want) {
		t.Fatalf("1w: until %v, want %v", got, want)
	}
	// A shorter length later replaces it: from now, never added on.
	af.now = af.now.Add(time.Hour)
	if got, want := use("1h"), af.now.Add(time.Hour); !got.Equal(want) {
		t.Fatalf("1h after 1w: until %v, want %v", got, want)
	}
	if got, want := use("1d"), af.now.Add(24*time.Hour); !got.Equal(want) {
		t.Fatalf("1d: until %v, want %v", got, want)
	}
	if got, want := use("1d"), af.now.Add(24*time.Hour); !got.Equal(want) {
		t.Fatalf("1d twice: until %v, want %v", got, want)
	}
}

func TestAlertsConfirmRateLimit(t *testing.T) {
	af := newAlertsPageFixture(t)
	limit := alertPageCopy["conn.err.confirmlimit"]
	for i := 0; i < 4; i++ {
		if body := af.addAndFlash(t, "kind", "email", "name", "e", "target", "e"+itoa(int64(i))+"@example.com"); strings.Contains(body, limit) {
			t.Fatalf("email %d refused", i)
		}
	}
	// A Slack connector's test carries a confirm link, so it counts too.
	af.addAndFlash(t, "kind", "slack", "name", "ops", "target", testSlackURL)
	if n := len(af.fleetConnectors(t)); n != 5 {
		t.Fatalf("%d connectors after five confirmations", n)
	}
	if body := af.addAndFlash(t, "kind", "email", "name", "e", "target", "six@example.com"); !strings.Contains(body, limit) {
		t.Fatal("a sixth confirmation in the hour was not refused")
	}
	if n := len(af.fleetConnectors(t)); n != 5 {
		t.Fatalf("a refused add stored a connector: %d", n)
	}
	var slack int64
	for _, c := range af.fleetConnectors(t) {
		if c.Kind == alertConnectorSlack {
			slack = c.ID
		}
	}
	af.post(t, "/fleet/alerts/connectors/"+itoa(slack)+"/test")
	if body := af.page(t, "/fleet/alerts"); !strings.Contains(body, limit) {
		t.Fatal("a test to an unconfirmed Slack connector over the limit was not refused")
	}
	af.drain(t)
	if n := len(af.hook.requests()); n != 1 {
		t.Fatalf("Slack got %d posts, want only the one queued when it was added", n)
	}
	// An hour on, five more; twenty in the day is the end of it.
	for hour := 1; hour < 4; hour++ {
		af.now = af.now.Add(time.Hour + time.Second)
		for i := 0; i < 5; i++ {
			if body := af.addAndFlash(t, "kind", "email", "name", "e", "target", "h"+itoa(int64(hour*10+i))+"@example.com"); strings.Contains(body, limit) {
				t.Fatalf("hour %d email %d refused", hour, i)
			}
		}
	}
	af.now = af.now.Add(time.Hour + time.Second)
	if body := af.addAndFlash(t, "kind", "email", "name", "e", "target", "late@example.com"); !strings.Contains(body, limit) {
		t.Fatal("a twenty-first confirmation in a day was not refused")
	}
	if n := len(af.fleetConnectors(t)); n != 20 {
		t.Fatalf("%d connectors, want 20", n)
	}
}

func TestAlertsSigningKeyServed(t *testing.T) {
	af := newAlertsPageFixture(t)
	res, err := newBrowser(t).Get(af.ts.URL + "/alerts/signing-key")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b := new(strings.Builder)
	if _, err := io.Copy(b, res.Body); err != nil {
		t.Fatal(err)
	}
	key, err := af.st.AlertSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	want := alertPublicKey(key) + "\n"
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") || b.String() != want {
		t.Fatalf("signing key = %d %q %q, want 200 text/plain %q", res.StatusCode, res.Header.Get("Content-Type"), b.String(), want)
	}
	if body := html.UnescapeString(af.page(t, "/fleet/alerts")); !strings.Contains(body, alertPublicKey(key)) ||
		!strings.Contains(body, af.srv.cfg.Origin+"/alerts/signing-key") {
		t.Error("the Alerts page does not show the key and where it is served")
	}
}

func TestAlertRuleOrderCoversEveryRule(t *testing.T) {
	got := slices.Sorted(slices.Values(alertRuleOrder))
	want := slices.Sorted(maps.Keys(alertRuleLevels))
	if !slices.Equal(got, want) {
		t.Fatalf("alertRuleOrder = %v, want every rule in alertRuleLevels %v", got, want)
	}
	for _, rule := range alertRuleOrder {
		if _, ok := alertPageCopy["rules.when."+rule]; !ok {
			t.Errorf("%s has no rules.when copy", rule)
		}
	}
}

// The page copy keeps the voice: no em or en dashes, and no number then a
// percent sign (TestAppPageOwnerMetricsBoundary reads one as a reading).
func TestAlertPageCopyVoice(t *testing.T) {
	digitPct := regexp.MustCompile(`[0-9]%`)
	for key, s := range alertPageCopy {
		if strings.ContainsAny(s, "—–") || digitPct.MatchString(s) {
			t.Errorf("%s: %q", key, s)
		}
	}
}

func TestFleetAlertsHistoryAnchors(t *testing.T) {
	af := newAlertsPageFixture(t)
	now := af.now
	open := alertIncident{Scope: alertScopeFleet, Rule: "disk", Level: "incident", OpenedAt: now.Add(-90 * time.Minute),
		NotifyAt: now, Members: []string{"box-1", "box-2"}}
	cleared := alertIncident{Scope: alertScopeFleet, Rule: "box_silent", Level: "incident", OpenedAt: now.Add(-3 * time.Hour),
		NotifyAt: now, ClosedAt: now.Add(-150 * time.Minute), CloseReason: alertCloseCleared, Members: []string{"box-3"}}
	gone := alertIncident{Scope: alertScopeFleet, Rule: "cpu", Level: "warning", OpenedAt: now.Add(-50 * time.Hour),
		NotifyAt: now, ClosedAt: now.Add(-2 * time.Hour), CloseReason: alertCloseGone, Members: []string{"box-4"}}
	if err := af.st.CommitAlertStep([]alertIncident{cleared, gone, open}, nil, nil); err != nil {
		t.Fatal(err)
	}
	body := af.page(t, "/fleet/alerts/history")
	for _, want := range []string{
		`id="incident-1"`, `id="incident-2"`, `id="incident-3"`,
		"Cleared after 30 minutes", "No further reports after 2 days", "Open for 1 hour",
		"2 affected members: box-1, box-2",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("history lacks %q", want)
		}
	}
	// Newest first.
	if strings.Index(body, `id="incident-3"`) > strings.Index(body, `id="incident-1"`) {
		t.Error("history is not newest first")
	}
}

// A door's POST reads at most a short URL-encoded form: a large body or a
// multipart one is refused before the token is touched (ruling R-35).
func TestAlertDoorRefusesLargeOrMultipartBody(t *testing.T) {
	af := newAlertsPageFixture(t)
	id := af.addEmail(t, alertScopeFleet, "a@example.com", "", false)
	confirm, _, snooze := doorTokens(t, af, id)
	door := newBrowser(t)
	post := func(path, ctype string, body io.Reader) int {
		t.Helper()
		res, err := door.Post(af.ts.URL+path, ctype, body)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	big := "for=1h&pad=" + strings.Repeat("x", 8<<10)
	if st := post("/alerts/snooze/"+snooze, "application/x-www-form-urlencoded", strings.NewReader(big)); st != http.StatusRequestEntityTooLarge {
		t.Errorf("a large snooze body = %d, want 413", st)
	}
	if st := post("/alerts/confirm/"+confirm, "application/x-www-form-urlencoded", strings.NewReader(big)); st != http.StatusRequestEntityTooLarge {
		t.Errorf("a large confirm body = %d, want 413", st)
	}
	var mp strings.Builder
	w := multipart.NewWriter(&mp)
	if err := w.WriteField("for", "1h"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if st := post("/alerts/snooze/"+snooze, w.FormDataContentType(), strings.NewReader(mp.String())); st != http.StatusUnsupportedMediaType {
		t.Errorf("a multipart snooze = %d, want 415", st)
	}
	if _, ok := af.snoozeUntil(t); ok {
		t.Fatal("a refused body snoozed")
	}
	if c := af.connector(t, id); c.Confirmed {
		t.Fatal("a refused body confirmed")
	}
	// A short form still works.
	if st, _, _ := postForm(t, door, af.ts.URL+"/alerts/snooze/"+snooze, url.Values{"for": {"1h"}}); st != http.StatusOK {
		t.Fatalf("a plain snooze = %d", st)
	}
}

// unsubscribeDoor turns connector id off from its unsubscribe link, as its
// recipient would.
func (af *alertsPageFixture) unsubscribeDoor(t *testing.T, id int64) {
	t.Helper()
	unsub, err := af.st.NewAlertToken(alertToken{Action: alertTokenUnsubscribe, Scope: alertScopeFleet, ConnectorID: id})
	if err != nil {
		t.Fatal(err)
	}
	if st, _, body := postForm(t, newBrowser(t), af.ts.URL+"/alerts/unsubscribe/"+unsub, url.Values{}); st != http.StatusOK {
		t.Fatalf("unsubscribe = %d %s", st, body)
	}
}

// stillUnsubscribed fails unless connector id is off, unconfirmed and
// carries its unsubscribed marker.
func (af *alertsPageFixture) stillUnsubscribed(t *testing.T, id int64, after string) {
	t.Helper()
	if c := af.connector(t, id); !c.Suspended || c.Confirmed || !c.Unsubscribed {
		t.Fatalf("after %s the connector is %+v, want still turned off by its recipient", after, c)
	}
}

// Ruling R-37: an email its recipient turned off says so, a test is
// refused as for any unconfirmed address, and the way back is a new
// confirm link, which only the recipient opening turns it back on.
func TestFleetAlertsUnsubscribedEmailOnlyConfirmResumes(t *testing.T) {
	af := newAlertsPageFixture(t)
	af.addAndFlash(t, "kind", "email", "name", "on call", "target", "a@example.com")
	id := af.fleetConnectors(t)[0].ID
	af.drain(t)
	first := alertLinks(af.mail.sentCopy()[0])["confirm"]
	if len(first) != 1 {
		t.Fatal("the added address got no confirm link")
	}
	if st, _, _ := postForm(t, newBrowser(t), af.ts.URL+"/alerts/confirm/"+first[0], url.Values{}); st != http.StatusOK {
		t.Fatalf("first confirm = %d", st)
	}
	before := len(af.mail.sentCopy()) // the first confirm link
	af.unsubscribeDoor(t, id)
	af.stillUnsubscribed(t, id, "the unsubscribe")
	body := af.page(t, "/fleet/alerts")
	if want := "The recipient turned these alerts off on " + alertPageTime(af.now) + "."; !strings.Contains(body, want) ||
		strings.Contains(body, "Suspended since") || strings.Contains(body, "Send a test to turn them back on") {
		t.Fatalf("the row does not say the recipient turned it off, or offers a test as the way back:\n%s", body)
	}
	if !strings.Contains(body, `action="/fleet/alerts/connectors/`+itoa(id)+`/confirm-link"`) ||
		!strings.Contains(body, "Send a new confirm link") {
		t.Fatalf("no Send a new confirm link on the row:\n%s", body)
	}

	// A test is refused, sends nothing and changes nothing.
	if st, _ := af.post(t, "/fleet/alerts/connectors/"+itoa(id)+"/test"); st != http.StatusSeeOther {
		t.Fatalf("test = %d", st)
	}
	if body := af.page(t, "/fleet/alerts"); !strings.Contains(body, "This address is not confirmed yet.") {
		t.Fatalf("the test was not refused in words:\n%s", body)
	}
	if n := len(af.mail.sentCopy()) - before; n != 0 {
		t.Fatalf("%d emails sent by a test to an unsubscribed address", n)
	}
	af.stillUnsubscribed(t, id, "a test")

	// An alert queued for it is held, not sent.
	af.queue(t, id, 0, "fire", fireNote())
	af.drain(t)
	if n := len(af.mail.sentCopy()) - before; n != 0 {
		t.Fatalf("%d emails sent to an unsubscribed address by the drain", n)
	}

	// A new confirm link goes out, and the connector stays off until it is
	// opened.
	if st, _ := af.post(t, "/fleet/alerts/connectors/"+itoa(id)+"/confirm-link"); st != http.StatusSeeOther {
		t.Fatalf("confirm-link = %d", st)
	}
	if body := af.page(t, "/fleet/alerts"); !strings.Contains(body, "A confirm link is on its way to a@example.com.") {
		t.Fatalf("no notice for the new link:\n%s", body)
	}
	af.drain(t)
	mails := af.mail.sentCopy()[before:]
	if len(mails) != 1 {
		t.Fatalf("emails %v, want the confirm link alone", mails)
	}
	links := alertLinks(mails[0])
	if len(links["confirm"]) != 1 || len(links["unsubscribe"]) != 0 || len(links["snooze"]) != 0 {
		t.Fatalf("the email carries %v, want one confirm link and nothing else", links)
	}
	af.stillUnsubscribed(t, id, "the confirm link was sent")

	st, _, body := postForm(t, newBrowser(t), af.ts.URL+"/alerts/confirm/"+links["confirm"][0], url.Values{})
	if st != http.StatusOK || !strings.Contains(body, "Confirmed. Alerts now go to on call.") {
		t.Fatalf("confirm = %d %s", st, body)
	}
	if c := af.connector(t, id); !c.Confirmed || c.Suspended || c.Unsubscribed {
		t.Fatalf("after the recipient confirmed: %+v, want on", c)
	}
	if body := af.page(t, "/fleet/alerts"); strings.Contains(body, "The recipient turned these alerts off") ||
		strings.Contains(body, "/confirm-link") {
		t.Fatal("the row still says the recipient turned it off, or offers a confirm link")
	}
	// The held alert goes now.
	af.now = af.now.Add(alertHoldRecheck)
	af.drain(t)
	if n := len(af.mail.sentCopy()) - before; n != 2 {
		t.Fatalf("%d emails after the resume, want the held fire too", n)
	}
}

// Ruling R-37: a Slack channel's recipient turned it off. A test still
// posts, carrying a confirm link, but turns nothing back on; the link
// does.
func TestFleetAlertsUnsubscribedSlackTestCannotResubscribe(t *testing.T) {
	af := newAlertsPageFixture(t)
	id := af.addHook(t, alertConnectorSlack, testSlackURL, true)
	af.unsubscribeDoor(t, id)
	if st, _ := af.post(t, "/fleet/alerts/connectors/"+itoa(id)+"/test"); st != http.StatusSeeOther {
		t.Fatalf("test = %d", st)
	}
	reqs := af.hook.requests()
	if len(reqs) != 1 {
		t.Fatalf("Slack got %d posts, want the test", len(reqs))
	}
	links := alertLinks(string(reqs[0].body))
	if len(links["confirm"]) != 1 || len(links["unsubscribe"]) != 0 {
		t.Fatalf("the test carries %v, want a confirm link only", links)
	}
	af.stillUnsubscribed(t, id, "a test that got through")
	if body := af.page(t, "/fleet/alerts"); strings.Contains(body, `/connectors/`+itoa(id)+`/confirm-link`) {
		t.Fatal("a Slack row offers Send a new confirm link; its test carries one")
	}
	// Alerts stay held.
	af.queue(t, id, 0, "fire", fireNote())
	af.drain(t)
	if n := len(af.hook.requests()); n != 1 {
		t.Fatalf("%d Slack posts, want the alert held", n)
	}
	if st, _, body := postForm(t, newBrowser(t), af.ts.URL+"/alerts/confirm/"+links["confirm"][0], url.Values{}); st != http.StatusOK ||
		!strings.Contains(body, "Alerts now go to") {
		t.Fatalf("confirm = %d %s", st, body)
	}
	if c := af.connector(t, id); !c.Confirmed || c.Suspended || c.Unsubscribed {
		t.Fatalf("after the confirm link: %+v, want on", c)
	}
}

// Ruling R-37: unsubscribing drops the connector's unused confirm links,
// so one sent before cannot undo it; a connector suspended for failing,
// confirmed, keeps the "paused" answer (R-35).
func TestAlertDoorConfirmWhilePaused(t *testing.T) {
	af := newAlertsPageFixture(t)
	id := af.addEmail(t, alertScopeFleet, "a@example.com", "", false)
	confirm, unsub, _ := doorTokens(t, af, id)
	door := newBrowser(t)
	postForm(t, door, af.ts.URL+"/alerts/unsubscribe/"+unsub, url.Values{})
	if st, _, body := postForm(t, door, af.ts.URL+"/alerts/confirm/"+confirm, url.Values{}); st != http.StatusNotFound ||
		!strings.Contains(body, alertPageCopy["door.err.invalid"]) {
		t.Fatalf("a confirm link from before the unsubscribe = %d %s, want refused", st, body)
	}
	af.stillUnsubscribed(t, id, "an old confirm link")

	slack := af.addHook(t, alertConnectorSlack, testSlackURL, true)
	old, err := af.st.NewAlertToken(alertToken{Action: alertTokenConfirm, Scope: alertScopeFleet, ConnectorID: slack,
		ExpiresAt: af.now.Add(alertConfirmLinkTTL)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := af.st.SetConnectorHealth(slack, false, af.now); err != nil {
		t.Fatal(err)
	}
	if now, err := af.st.SetConnectorHealth(slack, false, af.now.Add(alertSuspendAfter)); err != nil || !now {
		t.Fatalf("suspend: %v, %v", now, err)
	}
	st, _, body := postForm(t, door, af.ts.URL+"/alerts/confirm/"+old, url.Values{})
	if st != http.StatusOK || !strings.Contains(body, "Confirmed. Alerts to slack are paused. An operator can turn them back on.") ||
		strings.Contains(body, "Alerts now go to") {
		t.Fatalf("confirm while suspended for failing = %d %s", st, body)
	}
	if c := af.connector(t, slack); !c.Confirmed || !c.Suspended {
		t.Fatalf("connector = %+v, want confirmed and still suspended", c)
	}
	// A test that gets through still lifts a suspension for failing.
	if st, _ := af.post(t, "/fleet/alerts/connectors/"+itoa(slack)+"/test"); st != http.StatusSeeOther {
		t.Fatalf("test = %d", st)
	}
	if c := af.connector(t, slack); c.Suspended {
		t.Fatal("a test that got through left a failing-suspended connector off (R-11)")
	}
}

// The confirm link a page sends is limited with the add flow's: 5 an hour
// for the scope. A connector that is not an unconfirmed email has no such
// action.
func TestFleetAlertsConfirmLinkLimitedAndOnlyForUnconfirmedEmail(t *testing.T) {
	af := newAlertsPageFixture(t)
	id := af.addEmail(t, alertScopeFleet, "a@example.com", "", false)
	for i := range 5 {
		if st, _ := af.post(t, "/fleet/alerts/connectors/"+itoa(id)+"/confirm-link"); st != http.StatusSeeOther {
			t.Fatalf("confirm-link %d = %d", i, st)
		}
	}
	af.post(t, "/fleet/alerts/connectors/"+itoa(id)+"/confirm-link")
	if body := af.page(t, "/fleet/alerts"); !strings.Contains(body, alertPageCopy["conn.err.confirmlimit"]) {
		t.Fatalf("a sixth link in the hour was not refused:\n%s", body)
	}
	if got := af.outbox(t, id); len(got) != 5 {
		t.Fatalf("outbox = %+v, want 5 verify rows", got)
	}
	confirmed := af.addEmail(t, alertScopeFleet, "b@example.com", "", true)
	slack := af.addHook(t, alertConnectorSlack, testSlackURL, false)
	for _, c := range []int64{confirmed, slack} {
		if st, _ := af.post(t, "/fleet/alerts/connectors/"+itoa(c)+"/confirm-link"); st != http.StatusNotFound {
			t.Errorf("confirm-link on connector %d = %d, want 404", c, st)
		}
		if got := af.outbox(t, c); len(got) != 0 {
			t.Errorf("connector %d outbox = %+v", c, got)
		}
	}
}

// A rule saved without a threshold keeps the one stored (ruling R-35).
func TestFleetAlertsRuleSaveKeepsThreshold(t *testing.T) {
	af := newAlertsPageFixture(t)
	threshold := func() *float64 {
		t.Helper()
		settings, err := af.st.AlertRuleSettings(alertScopeFleet)
		if err != nil {
			t.Fatal(err)
		}
		return settings["cert_expiring"].Threshold
	}
	af.post(t, "/fleet/alerts/rules/cert_expiring", "enabled", "on", "threshold", "30")
	af.post(t, "/fleet/alerts/rules/cert_expiring", "enabled", "on")
	if th := threshold(); th == nil || *th != 30 {
		t.Fatalf("no threshold field: %v, want 30 kept", th)
	}
	af.post(t, "/fleet/alerts/rules/cert_expiring", "threshold", " ")
	settings, _ := af.st.AlertRuleSettings(alertScopeFleet)
	if th := settings["cert_expiring"].Threshold; th == nil || *th != 30 || settings["cert_expiring"].Enabled {
		t.Fatalf("empty threshold, rule off: %+v, want off with 30 kept", settings["cert_expiring"])
	}
}

// "Older incidents are not shown" only when one is hidden (ruling R-35).
func TestFleetAlertsHistoryLimitOnlyWhenHidden(t *testing.T) {
	af := newAlertsPageFixture(t)
	add := func(n int) {
		t.Helper()
		ins := make([]alertIncident, n)
		for i := range ins {
			ins[i] = alertIncident{Scope: alertScopeFleet, Rule: "disk", Level: "incident", OpenedAt: af.now, NotifyAt: af.now,
				ClosedAt: af.now, CloseReason: alertCloseCleared, Members: []string{"box-1"}}
		}
		if err := af.st.CommitAlertStep(ins, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	add(alertHistoryLimit)
	body := af.page(t, "/fleet/alerts/history")
	if strings.Contains(body, alertPageCopy["hist.limit"]) || strings.Count(body, `id="incident-`) != alertHistoryLimit {
		t.Fatalf("exactly %d incidents: limit note shown or rows missing", alertHistoryLimit)
	}
	add(1)
	body = af.page(t, "/fleet/alerts/history")
	if !strings.Contains(body, alertPageCopy["hist.limit"]) || strings.Count(body, `id="incident-`) != alertHistoryLimit ||
		strings.Contains(body, `id="incident-1"`) {
		t.Fatalf("%d incidents: want the note, %d rows, the oldest hidden", alertHistoryLimit+1, alertHistoryLimit)
	}
}

// Astra branch R2 P2-3: a message's incident link names its incident, and
// History shows it after 200 newer ones, behind the operator gate (see
// TestFleetAlertsNotOperator404). An unknown id, another scope's or one
// that does not parse shows the page as it is, with no error.
func TestFleetAlertHistoryShowsLinkedIncident(t *testing.T) {
	af := newAlertsPageFixture(t)
	commit := func(ins ...alertIncident) {
		t.Helper()
		if err := af.st.CommitAlertStep(ins, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	old := alertIncident{Scope: alertScopeFleet, Rule: copyUnhealthyKind + "@r10r/b1", Level: alertRuleLevel(copyUnhealthyKind),
		OpenedAt: af.now, NotifyAt: af.now, Members: []string{opsSqid + "/shop/shop.example.com"}}
	commit(old)
	foreign := old
	foreign.Scope = "account:acct7"
	commit(foreign)
	newer := make([]alertIncident, alertHistoryLimit)
	for i := range newer {
		newer[i] = alertIncident{Scope: alertScopeFleet, Rule: "disk", Level: "incident", OpenedAt: af.now, NotifyAt: af.now,
			ClosedAt: af.now, CloseReason: alertCloseCleared, Members: []string{"box-1"}}
	}
	commit(newer...)

	link := "/fleet/alerts/history?incident=1#incident-1"
	body := af.page(t, link)
	if !strings.Contains(body, `id="incident-1"`) || !strings.Contains(body, opsSqid+"/shop (shop.example.com)") ||
		strings.Count(body, `id="incident-`) != alertHistoryLimit+1 {
		t.Fatalf("the linked incident 1 is not shown after the %d newer ones", alertHistoryLimit)
	}
	plain := af.page(t, "/fleet/alerts/history")
	if strings.Contains(plain, `id="incident-1"`) || strings.Count(plain, `id="incident-`) != alertHistoryLimit {
		t.Fatal("the page without the link shows the old incident")
	}
	for _, q := range []string{"?incident=999999", "?incident=2", "?incident=x", "?incident=-1", fmt.Sprintf("?incident=%d", alertHistoryLimit+2)} {
		body := af.page(t, "/fleet/alerts/history"+q)
		if body != plain {
			t.Errorf("%s: the page differs from the plain one", q)
		}
	}
}

// The restore drill's four box rules have a place in the Rules section,
// after restarts, and their levels: a failed restore test and a full copy that
// is too old are incidents, like restarts; a test that is not running or is
// behind is a warning, like disk_eta and geoip.
func TestAlertRuleOrderCoversVerify(t *testing.T) {
	i := slices.Index(alertRuleOrder, "restarts")
	want := []string{"verify_failed", "verify_unverified", "verify_snapshot", "verify_coverage"}
	if i < 0 || len(alertRuleOrder) < i+5 || !slices.Equal(alertRuleOrder[i+1:i+5], want) {
		t.Fatalf("alertRuleOrder = %v, want %v after restarts", alertRuleOrder, want)
	}
	for rule, level := range map[string]string{
		"verify_failed": alerting.LevelIncident, "verify_snapshot": alerting.LevelIncident,
		"verify_unverified": alerting.LevelWarning, "verify_coverage": alerting.LevelWarning,
	} {
		if alertRuleLevels[rule] != level {
			t.Errorf("%s level = %q, want %q", rule, alertRuleLevels[rule], level)
		}
		if alertRuleLevel(rule+"@shop") != level {
			t.Errorf("%s@shop level = %q, want the kind's", rule, alertRuleLevel(rule+"@shop"))
		}
	}
	for rule, want := range map[string][2]string{
		"verify_failed": {"A nightly restore test of an instance's copy fails. Each instance is its own alert.",
			"Fixed at one failed test. Not configurable."},
		"verify_unverified": {"A restore test can't run for an instance three nights in a row. Each instance is its own alert.",
			"Fixed at 3 nights in a row. Not configurable."},
		"verify_snapshot": {"An instance's newest full copy is more than two days older than its newest change. Each instance is its own alert.",
			"Fixed at two days. Not configurable."},
		"verify_coverage": {"An instance on a box hasn't had a restore test for more than 7 days.",
			"Fixed at 7 days. Not configurable."},
	} {
		v := alertRuleRow(rule, nil, nil, alertNoise{})
		if v.When != want[0] || v.Threshold != want[1] || v.Editable || v.BoxEnv {
			t.Errorf("%s row: when %q, threshold %q (editable %v, box env %v), want %q, %q", rule, v.When, v.Threshold, v.Editable, v.BoxEnv, want[0], want[1])
		}
	}
}

// The backhaul refusal rule (#1535) is a box rule the console knows: a
// warning, after the restore drill's rules, with its words from alerting and
// its value read as a count. The Rules page's number is the box's default.
func TestAlertRuleBackhaulShed(t *testing.T) {
	const rule = "backhaul_shed"
	if rule != metrics.BackhaulShedRule {
		t.Fatalf("rule ID %q, the box publishes %q", rule, metrics.BackhaulShedRule)
	}
	if i := slices.Index(alertRuleOrder, "verify_coverage"); i < 0 || i+1 >= len(alertRuleOrder) || alertRuleOrder[i+1] != rule {
		t.Fatalf("alertRuleOrder = %v, want %s after verify_coverage", alertRuleOrder, rule)
	}
	if alertRuleLevel(rule) != alerting.LevelWarning {
		t.Fatalf("level = %q, want a warning", alertRuleLevel(rule))
	}
	v := alertRuleRow(rule, nil, nil, alertNoise{})
	if v.When != alerting.BackhaulShedWhen || v.Threshold != alerting.BackhaulShedThreshold || v.Editable || v.BoxEnv {
		t.Fatalf("row: when %q, threshold %q (editable %v, box env %v)", v.When, v.Threshold, v.Editable, v.BoxEnv)
	}
	if n := metrics.DefaultRules().BackhaulShedCount; !strings.Contains(alerting.BackhaulShedWhen, "more than 10 ") || n != 10 {
		t.Fatalf("the page says more than 10, the box fires above %v", n)
	}
	if q := metrics.DefaultRules().BackhaulShedQuiet; !strings.Contains(alerting.BackhaulShedThreshold, "three minutes") || q != 3*time.Minute {
		t.Fatalf("the page says three minutes, the box clears after %v", q)
	}
	if got := alertRuleTitle(rule); got != alerting.BackhaulShedTitle {
		t.Fatalf("title = %q", got)
	}
	if got := alertValueText(rule, 37); got != "37 forwarded requests refused in a minute" {
		t.Fatalf("value = %q", got)
	}
	if !alertValued[rule] {
		t.Fatal("the value is not shown in a message")
	}
	for _, s := range []string{alerting.BackhaulShedTitle, alerting.BackhaulShedHowLong, alerting.BackhaulShedWhatToDo,
		alerting.BackhaulShedWhat, alerting.BackhaulShedWhatNone, alerting.BackhaulShedWhen, alerting.BackhaulShedThreshold, alerting.BackhaulShedValue} {
		if strings.ContainsAny(s, "—–") {
			t.Errorf("dash in %q", s)
		}
	}
}

// ---- the copy unhealthy rule's card (app alerts addendum §5, §8) ----------------

const (
	copyAppsPath   = "/fleet/alerts/rules/" + copyUnhealthyKind + "/apps"
	copyAppsDelete = copyAppsPath + "/delete"
)

// copyCard is the copy rule's card as the operator sees it, unescaped, and
// the page's flash with it.
func (af *alertsPageFixture) copyCard(t *testing.T) string {
	t.Helper()
	return html.UnescapeString(ruleSection(t, af.page(t, "/fleet/alerts"), copyUnhealthyKind))
}

// copyFlash posts a per-app form and returns the page it lands on, which
// must be the Alerts page at the rule's per-app section.
func (af *alertsPageFixture) copyFlash(t *testing.T, path string, kv ...string) string {
	t.Helper()
	st, loc := af.post(t, path, kv...)
	if st != http.StatusSeeOther || loc != "/fleet/alerts#apps-"+copyUnhealthyKind {
		t.Fatalf("POST %s %v = %d %q, want back to the per-app section", path, kv, st, loc)
	}
	return html.UnescapeString(af.page(t, "/fleet/alerts"))
}

func (af *alertsPageFixture) copyAppRules(t *testing.T) map[[2]string]appRuleSetting {
	t.Helper()
	got, err := af.st.AppRuleSettings(context.Background(), alertScopeFleet, copyUnhealthyKind)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The card with no settings: the rule off with no settings row, the
// off-by-default note under it, the per-app section and its form, no
// per-app rows and no notes.
func TestFleetAlertsCopyCardDefaults(t *testing.T) {
	af := newAlertsPageFixture(t)
	card := af.copyCard(t)
	for _, want := range []string{
		alertPageCopy["rules.off_default.copy_unhealthy"],
		"<dd>" + alertPageCopy["rules.state.off"] + "</dd>",
		alertPageCopy["rules.apps.heading"], alertPageCopy["rules.apps.help"],
		alertPageCopy["rules.apps.account"], alertPageCopy["rules.apps.app"],
		alertPageCopy["rules.apps.on"], alertPageCopy["rules.apps.off"], alertPageCopy["rules.apps.save"],
		`id="apps-` + copyUnhealthyKind + `"`, `action="` + copyAppsPath + `"`,
		`name="account"`, `name="app"`, `name="state" value="on" checked`, `name="state" value="off"`,
		`min="3" max="60"`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("the copy card has no %q:\n%s", want, card)
		}
	}
	for _, not := range []string{`action="` + copyAppsDelete + `"`, alertPageCopy["rules.apps.remove"], `rst-badge`} {
		if strings.Contains(card, not) {
			t.Errorf("the copy card with no settings shows %q:\n%s", not, card)
		}
	}
	if settings, err := af.st.AlertRuleSettings(alertScopeFleet); err != nil || len(settings) != 0 {
		t.Fatalf("settings = %+v, %v; want no rule row", settings, err)
	}
	// The note is there only while the rule is off: on hides it, off with
	// a row shows it again.
	af.post(t, "/fleet/alerts/rules/"+copyUnhealthyKind, "enabled", "on", "threshold", "5")
	if card := af.copyCard(t); strings.Contains(card, alertPageCopy["rules.off_default.copy_unhealthy"]) {
		t.Errorf("the off-by-default note shows with the rule on:\n%s", card)
	}
	af.post(t, "/fleet/alerts/rules/"+copyUnhealthyKind, "threshold", "5")
	if card := af.copyCard(t); !strings.Contains(card, alertPageCopy["rules.off_default.copy_unhealthy"]) {
		t.Errorf("no off-by-default note with the rule's row off:\n%s", card)
	}
	// Only the copy rule starts off, so only it has the note.
	if strings.Contains(html.UnescapeString(ruleSection(t, af.page(t, "/fleet/alerts"), "box_silent")), alertPageCopy["rules.off_default.copy_unhealthy"]) {
		t.Error("box_silent carries the copy rule's off-by-default note")
	}
}

// A per-app setting round-trips: on with its own threshold, on at the
// rule's, and off each save and show their row; a threshold outside 3 to
// 60 and an app that does not exist are refused in words and store
// nothing; Remove puts the app back on the rule's own setting.
func TestFleetAlertsCopyAppSettings(t *testing.T) {
	af := newAlertsPageFixture(t)
	for _, app := range []string{"shop", "blog", "docs"} {
		if _, err := af.st.CreateApp(app, "test", af.now); err != nil {
			t.Fatal(err)
		}
	}
	label := func(app string) string { return opsSqid + "/" + app }
	rangeErr := fmt.Sprintf(alertPageCopy["rules.th.err"], 3, 60)
	for _, bad := range []string{"2", "61", "2.5", "x", "-5"} {
		if body := af.copyFlash(t, copyAppsPath, "account", opsSqid, "app", "shop", "state", "on", "threshold", bad); !strings.Contains(body, rangeErr) {
			t.Errorf("threshold %q not refused with the range", bad)
		}
	}
	for _, c := range [][2]string{{opsSqid, "nosuch"}, {"zzzzz", "shop"}} {
		want := fmt.Sprintf(alertPageCopy["rules.apps.err.unknown"], c[0], c[1])
		if body := af.copyFlash(t, copyAppsPath, "account", c[0], "app", c[1], "state", "on", "threshold", "10"); !strings.Contains(body, want) {
			t.Errorf("%s/%s not refused as unknown (%q)", c[0], c[1], want)
		}
	}
	// An empty account or app is not a form this page sends (both are
	// required): refused before any lookup.
	for _, c := range [][2]string{{"", "shop"}, {opsSqid, " "}, {"", ""}} {
		if st, _ := af.post(t, copyAppsPath, "account", c[0], "app", c[1], "state", "on"); st != http.StatusBadRequest {
			t.Errorf("account %q app %q = %d, want 400", c[0], c[1], st)
		}
	}
	if got := af.copyAppRules(t); len(got) != 0 {
		t.Fatalf("a refused form stored %+v", got)
	}

	saves := []struct {
		app   string
		kv    []string
		want  appRuleSetting
		row   string
		label string
	}{
		{"shop", []string{"state", "on", "threshold", " 15 "}, appRuleSetting{Enabled: true, Threshold: new(15.0)},
			fmt.Sprintf(alertPageCopy["rules.apps.row.minutes"], label("shop"), 15), "on with its own threshold"},
		{"blog", []string{"state", "on", "threshold", ""}, appRuleSetting{Enabled: true},
			fmt.Sprintf(alertPageCopy["rules.apps.row.on"], label("blog")), "on at the rule's threshold"},
		{"docs", []string{"state", "off", "threshold", "20"}, appRuleSetting{},
			fmt.Sprintf(alertPageCopy["rules.apps.row.off"], label("docs")), "off"},
	}
	for _, c := range saves {
		body := af.copyFlash(t, copyAppsPath, append([]string{"account", " " + opsSqid + " ", "app", c.app}, c.kv...)...)
		if want := fmt.Sprintf(alertPageCopy["rules.apps.saved"], label(c.app)); !strings.Contains(body, want) {
			t.Errorf("%s: no %q", c.label, want)
		}
		got, ok := af.copyAppRules(t)[[2]string{opsSqid, c.app}]
		if !ok || got.Enabled != c.want.Enabled || (got.Threshold == nil) != (c.want.Threshold == nil) ||
			(got.Threshold != nil && *got.Threshold != *c.want.Threshold) {
			t.Fatalf("%s: stored %+v (%v), want %+v", c.label, got, ok, c.want)
		}
	}
	card := af.copyCard(t)
	for _, c := range saves {
		if !strings.Contains(card, c.row) {
			t.Errorf("%s: the card has no row %q:\n%s", c.label, c.row, card)
		}
	}
	if !strings.Contains(card, `action="`+copyAppsDelete+`"`) || !strings.Contains(card, alertPageCopy["rules.apps.remove"]) {
		t.Errorf("the rows have no Remove:\n%s", card)
	}
	// Saving again replaces the app's row.
	af.copyFlash(t, copyAppsPath, "account", opsSqid, "app", "shop", "state", "on", "threshold", "30")
	if got := af.copyAppRules(t)[[2]string{opsSqid, "shop"}]; got.Threshold == nil || *got.Threshold != 30 {
		t.Fatalf("shop after a second save = %+v, want 30", got)
	}

	// Remove: the row goes and shop follows the rule again, at whatever
	// the rule says.
	af.post(t, "/fleet/alerts/rules/"+copyUnhealthyKind, "enabled", "on", "threshold", "8")
	scope, err := af.st.AlertRuleSettings(alertScopeFleet)
	if err != nil {
		t.Fatal(err)
	}
	live := map[[2]string]bool{{opsSqid, "shop"}: true}
	if on, n := copyAdmitted(copyUnhealthyKind, opsSqid, "shop", scope, af.copyAppRules(t), live); !on || n != 30 {
		t.Fatalf("before Remove: on %v at %v, want shop's own 30", on, n)
	}
	body := af.copyFlash(t, copyAppsDelete, "account", opsSqid, "app", "shop")
	if want := fmt.Sprintf(alertPageCopy["rules.apps.removed"], label("shop")); !strings.Contains(body, want) {
		t.Errorf("no %q after Remove", want)
	}
	if _, ok := af.copyAppRules(t)[[2]string{opsSqid, "shop"}]; ok {
		t.Fatal("Remove left shop's row")
	}
	if on, n := copyAdmitted(copyUnhealthyKind, opsSqid, "shop", scope, af.copyAppRules(t), live); !on || n != 8 {
		t.Fatalf("after Remove: on %v at %v, want the rule's own 8", on, n)
	}
	if card := af.copyCard(t); strings.Contains(card, label("shop")+":") {
		t.Errorf("the removed row still shows:\n%s", card)
	}

	// A form whose state is neither on nor off is not read as either.
	if st, _ := af.post(t, copyAppsPath, "account", opsSqid, "app", "blog", "state", "maybe"); st != http.StatusBadRequest {
		t.Fatalf("state maybe = %d, want 400", st)
	}
	if got := af.copyAppRules(t)[[2]string{opsSqid, "blog"}]; !got.Enabled {
		t.Fatalf("a refused state changed blog: %+v", got)
	}
}

// Each note under the rule renders only while its copyDiag list has
// something in it, naming what is in it.
func TestFleetAlertsCopyNotes(t *testing.T) {
	af := newAlertsPageFixture(t)
	notes := map[string]string{"old": alertPageCopy["rules.copy.note.old"], "size": alertPageCopy["rules.copy.note.size"],
		"multihub": alertPageCopy["rules.copy.note.multihub"]}
	stem := func(note string) string { return strings.Split(note, "%s")[0] }
	for _, c := range []struct {
		name string
		diag copyDiag
		want map[string]string
	}{
		{"none", copyDiag{}, nil},
		{"old", copyDiag{OldHubs: []string{"box-1", "box-2"}}, map[string]string{"old": "box-1, box-2"}},
		{"size", copyDiag{DroppedHubs: []string{"box-3"}}, map[string]string{"size": "box-3"}},
		{"multihub", copyDiag{MultiHub: []string{passLabel("shop"), passLabel("blog")}},
			map[string]string{"multihub": passLabel("shop") + ", " + passLabel("blog")}},
		{"all", copyDiag{OldHubs: []string{"box-1"}, DroppedHubs: []string{"box-3"}, MultiHub: []string{passLabel("shop")}},
			map[string]string{"old": "box-1", "size": "box-3", "multihub": passLabel("shop")}},
		{"escaped", copyDiag{OldHubs: []string{"<i>box</i>"}}, map[string]string{"old": "<i>box</i>"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := c.diag
			af.srv.copyDiag.Store(&d)
			card := af.copyCard(t)
			for key, note := range notes {
				list, want := c.want[key]
				switch {
				case want && !strings.Contains(card, fmt.Sprintf(note, list)):
					t.Errorf("no %s note naming %q:\n%s", key, list, card)
				case !want && strings.Contains(card, stem(note)):
					t.Errorf("the %s note shows with an empty list:\n%s", key, card)
				}
			}
			if raw := ruleSection(t, af.page(t, "/fleet/alerts"), copyUnhealthyKind); strings.Contains(raw, "<i>") {
				t.Errorf("a hub label is rendered as markup:\n%s", raw)
			}
			if got := strings.Count(card, `rst-badge="warning"`); got != len(c.want) {
				t.Errorf("%d warning badges, want %d", got, len(c.want))
			}
		})
	}
}

// The per-app forms are operator POSTs with the session's CSRF token: a
// missing or wrong token is refused and nothing is stored or removed.
func TestFleetAlertsCopyAppFormsNeedCSRF(t *testing.T) {
	af := newAlertsPageFixture(t)
	if _, err := af.st.CreateApp("shop", "test", af.now); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{copyAppsPath, copyAppsDelete} {
		for _, token := range []string{"", "not-the-token"} {
			v := url.Values{"account": {opsSqid}, "app": {"shop"}, "state": {"on"}, "threshold": {"10"}}
			if token != "" {
				v.Set("csrf", token)
			}
			if st, _, _ := postForm(t, af.c, af.ts.URL+path, v); st != http.StatusForbidden {
				t.Errorf("POST %s with csrf %q = %d, want 403", path, token, st)
			}
		}
	}
	if got := af.copyAppRules(t); len(got) != 0 {
		t.Fatalf("a form without its token stored %+v", got)
	}
	af.copyFlash(t, copyAppsPath, "account", opsSqid, "app", "shop", "state", "off")
	v := url.Values{"account": {opsSqid}, "app": {"shop"}, "csrf": {"not-the-token"}}
	if st, _, _ := postForm(t, af.c, af.ts.URL+copyAppsDelete, v); st != http.StatusForbidden {
		t.Fatalf("delete with a wrong token = %d, want 403", st)
	}
	if _, ok := af.copyAppRules(t)[[2]string{opsSqid, "shop"}]; !ok {
		t.Fatal("a delete without its token removed shop's row")
	}
}

// The per-app doors are not registered on a host-claim console, where the
// claim gate refuses every alert_app_rules write, and the card leaves the
// per-app section out there.
func TestFleetAlertsCopyAppsOffOnHostClaim(t *testing.T) {
	for _, p := range []string{copyAppsPath, copyAppsDelete} {
		i := slices.IndexFunc(routeDecls, func(d routeDecl) bool { return d.Pattern == p })
		if i < 0 {
			t.Fatalf("%s is not declared", p)
		}
		if d := routeDecls[i]; d.Gate != gateNoHostClaim || d.Kind != kindPlain {
			t.Errorf("%s: gate %v kind %v, want a methodless browser door with gateNoHostClaim", p, d.Gate, d.Kind)
		}
	}
	af := newAlertsPageFixture(t)
	af.srv.cfg.HostClaim = true
	v, err := af.srv.alertsView(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range v.Rules {
		if r.Apps != nil {
			t.Fatalf("%s offers per-app settings on a host-claim console", r.Rule)
		}
	}
}
