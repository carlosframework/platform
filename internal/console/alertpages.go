package console

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/carlosframework/platform/internal/alerting"
)

// alertPageCopy is every word of the Alerts pages and the token doors: the
// copy deck's groups 14 to 18 (docs/superpowers/notes/copy-fleet-alerts-1.md)
// with the Luna rows applied, approved by delegation. A key marked derived
// was written for Task 10 in the same voice and is in the deck. Change the
// deck first.
var alertPageCopy = map[string]string{
	// 14. The page and its connectors.
	"page.intro":   "Where fleet alerts go, which rules send them, and what has fired.",
	"page.history": "History",
	// derived (Task 10): the page could not read its own tables.
	"page.err": "Alerts could not be read.",

	"conn.heading":            "Connectors",
	"conn.help":               "A connector is where alerts are sent. Add Slack, an email address or a webhook.",
	"conn.empty":              "No connectors. Alerts are recorded but sent nowhere. Add one to receive them.",
	"conn.col.name":           "Name",
	"conn.col.kind":           "Kind",
	"conn.col.target":         "Sent to",
	"conn.col.status":         "Status",
	"kind.slack":              "Slack",
	"kind.email":              "Email",
	"kind.webhook":            "Webhook",
	"conn.target.secret":      "%s, ends in %s",
	"conn.status.on":          "On",
	"conn.status.unconfirmed": "Waiting for confirmation",
	"conn.status.suspended":   "Suspended since %s. Send a test to turn it back on.",
	"conn.status.reentry":     "Enter the URL again",
	// derived (R-37): a connector turned off from its unsubscribe link. A
	// test no longer turns it back on, so the second sentence is gone.
	"conn.status.unsubscribed": "The recipient turned these alerts off on %s.",
	"conn.owner":               "Added for %s",
	"conn.btn.test":            "Send test",
	// derived (R-37): an unconfirmed email's way to ask again, and what the
	// page says once it is queued (conn.added.email without "Added.").
	"conn.btn.confirmlink":      "Send a new confirm link",
	"conn.confirmlink.sent":     "A confirm link is on its way to %s. Nothing else is sent there until it is clicked.",
	"conn.btn.delete":           "Delete",
	"conn.delete.confirm":       "Delete %s? Alerts stop going to this connector.",
	"conn.add.heading":          "Add a connector",
	"conn.add.name":             "Name",
	"conn.add.name.help":        "It appears in alerts and on this page. For example, ops channel.",
	"conn.add.slack":            "Slack webhook URL",
	"conn.add.slack.help":       "An incoming-webhook URL from Slack, starting with https://hooks.slack.com/. It is stored encrypted and is not shown again.",
	"conn.add.webhook":          "Webhook URL",
	"conn.add.webhook.help":     "An HTTPS URL on port 443. It is stored encrypted and is not shown again. Each alert is sent as signed JSON, and the receiver must answer with a 2xx status.",
	"conn.add.email":            "Email address",
	"conn.add.email.help":       "We send a confirm link first. Nothing else goes to the address until it is clicked.",
	"conn.btn.add":              "Add connector",
	"conn.added.slack":          "Added. We sent a test message with a confirm link to Slack. Open the link to turn this connector on.",
	"conn.added.webhook":        "Added. The signed test was sent and the webhook answered, so this connector is on.",
	"conn.added.webhook.failed": "Added, but the test did not get through (%s). Fix the connector, then send a test.",
	"conn.added.email":          "Added. A confirm link is on its way to %s. Nothing else is sent there until it is clicked.",
	"conn.tested":               "Test sent to %s.",
	"conn.test.unconfirmed":     "This address is not confirmed yet. Open the confirm link we sent to %s.",
	"conn.test.limit":           "At most 10 tests an hour for one connector. Try again later.",
	"conn.test.reentry":         "Enter this connector's URL again before testing it.",
	"conn.deleted":              "Deleted %s.",
	"conn.err.name":             "Give the connector a name.",
	"conn.err.email":            "Enter a valid email address.",
	"conn.err.kind":             "Choose Slack, email or webhook.",
	"conn.err.confirmlimit":     "Too many confirmation emails. The limit is 5 an hour and 20 a day. Try again later.",
	// derived (Task 10): a write on the page that failed on our side.
	"conn.err.failed":  "That did not work. Try again in a few minutes.",
	"conn.key.heading": "Webhook signing key",
	"conn.key.help":    "Each webhook alert carries a Carlos-Signature header. Receivers can check it with this public key. It is also served as plain text at %s.",
	"conn.key.label":   "Public key (Ed25519, base64)",

	// 15. Rules.
	"rules.heading":                    "Rules",
	"rules.help":                       "Each rule watches one thing across the fleet. Pick where its messages go, or leave it on all confirmed connectors.",
	"rules.col.level":                  "Level",
	"rules.col.when":                   "Fires when",
	"rules.col.threshold":              "Threshold",
	"rules.col.sendto":                 "Sent to",
	"rules.col.noise":                  "Last 30 days",
	"rules.col.state":                  "State",
	"rules.level.incident":             "Incident",
	"rules.level.warning":              "Warning",
	"rules.level.help":                 "Incident means something is broken now. Warning means something will break, or is degraded.",
	"rules.when.disk_eta":              "A box's disk is on course to fill within the threshold, and has been for 2 hours.",
	"rules.when.disk":                  "A box's disk use is over the threshold.",
	"rules.when.mem":                   "A box's memory use is over the threshold for 10 minutes.",
	"rules.when.cpu":                   "A box's processor use is over the threshold for 15 minutes.",
	"rules.when.lag":                   "A box's mail relay is behind by more than the threshold.",
	"rules.when.geoip":                 "A box's location database is old, expiring, not loading or failing to update.",
	"rules.when.engine_silent":         "The alert engine has not run for 10 minutes. Only the console box reports this.",
	"rules.when.restarts":              "A platform service on a box restarts more than 3 times in 10 minutes. Each service is its own alert.",
	"rules.when.box_silent":            "A box has not reported for longer than the threshold.",
	"rules.when.service_down":          "A platform service is reported down.",
	"rules.when.cert_expiring":         "A served host's certificate expires within the threshold.",
	"rules.when.alert_delivery_broken": "A box has no place to send its own alerts.",
	"rules.when.seal_key":              "The console cannot open the key for Slack and webhook connectors, or a connector needs its URL entered again.",
	"rules.when.mailer_unarmed":        "A server hosts an app switched to mail submission and its mailer isn't working.",
	"rules.when.demo_sandbox":          "A demo box runs a sandbox other than the intended one, or can't confirm which it runs.",
	"rules.th.disk":                    "Default: 90 percent. Each box can set CARLOS_ALERT_DISK_PCT in its host.env.",
	"rules.th.mem":                     "Default: 90 percent. Each box can set CARLOS_ALERT_MEM_PCT in its host.env.",
	"rules.th.cpu":                     "Default: 95 percent. Each box can set CARLOS_ALERT_CPU_PCT in its host.env.",
	"rules.th.disk_eta":                "Default 72 hours. Each box can set CARLOS_ALERT_DISK_ETA_HOURS in its host.env.",
	"rules.th.lag":                     "Fixed at 900 seconds. Not configurable.",
	"rules.th.geoip":                   "Fixed. Not configurable.",
	"rules.th.engine_silent":           "Fixed at 10 minutes. Not configurable.",
	"rules.th.restarts":                "Fixed at more than 3 restarts in 10 minutes. Not configurable.",
	"rules.th.readonly":                "Set on each box, not here.",
	"rules.th.none":                    "No threshold.",
	"rules.th.box_silent":              "Silent after (minutes)",
	"rules.th.cert_expiring":           "Warn when a certificate expires within (days)",
	"rules.th.save":                    "Save",
	"rules.th.err":                     "Enter a whole number from %d to %d.",
	"rules.sendto.all":                 "All confirmed connectors",
	"rules.sendto.help":                "Pick connectors, or leave all unticked to send to every confirmed connector.",
	"rules.state.on":                   "On",
	"rules.state.off":                  "Off",
	"rules.state.offhelp":              "A rule that is off still records incidents in History but sends nothing.",
	"rules.noise":                      "Fired %d times. It cleared within 10 minutes %d times.",
	"rules.saved.rule":                 "Saved.",
	// derived (Task 10): a ticked connector was deleted before the save.
	"rules.err.connector": "A connector you picked no longer exists. Reload the page and try again.",

	// 16. History.
	"hist.heading":         "History",
	"hist.intro":           "The last 200 incidents, newest first.",
	"hist.empty":           "No incidents yet. History starts when the first alert fires on this console.",
	"hist.col.rule":        "Rule",
	"hist.col.affected":    "Affected",
	"hist.col.level":       "Level",
	"hist.col.opened":      "Opened",
	"hist.col.state":       "State",
	"hist.state.open":      "Open for %s",
	"hist.state.flapping":  "Open, fired and cleared 3 times in the last hour",
	"hist.state.cleared":   "Cleared after %s",
	"hist.state.gone":      "No further reports after %s",
	"hist.state.duplicate": "Closed as a duplicate",
	"hist.affected.many":   "%d affected members: %s",
	"hist.limit":           "Older incidents are not shown.",
	"hist.back":            "Back to Alerts",

	// 17. The public doors.
	"door.title":           "CARLOS alerts",
	"door.scanner":         "Opening this link does nothing by itself. Press the button to go ahead.",
	"door.confirm.heading": "Confirm alerts to %s",
	"door.confirm.body":    "Press Confirm to start receiving CARLOS alerts here. Until then, nothing is sent.",
	"door.confirm.btn":     "Confirm",
	"door.confirm.done":    "Confirmed. Alerts now go to %s.",
	"door.confirm.used":    "This link has been used already. Alerts to %s are on.",
	// derived (R-35): confirmed, but the connector is still turned off.
	"door.confirm.paused": "Confirmed. Alerts to %s are paused. An operator can turn them back on.",
	// derived (Task 10): confirming failed; the link is left as it was.
	"door.confirm.failed": "Confirming did not work. Ask an operator to send a new link from the Alerts page.",
	"door.unsub.heading":  "Stop alerts to %s",
	"door.unsub.body":     "This turns off this connector. Nothing more is sent to it. Other connectors are not changed. An operator can add it again from the Alerts page.",
	"door.unsub.btn":      "Stop alerts",
	"door.unsub.done":     "Stopped. Nothing more will be sent to %s.",
	"door.snooze.heading": "Snooze %s on %s",
	"door.snooze.choose":  "How long should this stay quiet?",
	// derived (Task 10, ruling R-28): door.snooze.body without its length,
	// for the page that offers all three.
	"door.snooze.body":  "Counted from now. Using the link again starts the time from that moment. It does not add to it. The incident still shows in History.",
	"door.snooze.1h":    "1 hour",
	"door.snooze.1d":    "1 day",
	"door.snooze.1w":    "1 week",
	"door.snooze.btn":   "Snooze for %s",
	"door.snooze.done":  "Snoozed until %s.",
	"door.err.invalid":  "This link is not valid. It may be mistyped or cut off.",
	"door.err.expired":  "This link has expired. Ask an operator to send a new one from the Alerts page.",
	"door.err.action":   "This link cannot be used on this page.",
	"door.err.duration": "That length is not offered. Choose 1 hour, 1 day or 1 week.",
	"door.err.gone":     "The connector for this link no longer exists.",
	// derived (Task 10): an unsubscribe or snooze that failed on our side.
	"door.err.failed": "That did not work. Try the link again in a few minutes.",

	// The restore drill's rules (member backups slice 2a, second copy
	// review, approved 2026-11-11).
	"rules.when.verify_failed":     "A nightly restore test of an instance's copy fails. Each instance is its own alert.",
	"rules.th.verify_failed":       "Fixed at one failed test. Not configurable.",
	"rules.when.verify_unverified": "A restore test can't run for an instance three nights in a row. Each instance is its own alert.",
	"rules.th.verify_unverified":   "Fixed at 3 nights in a row. Not configurable.",
	"rules.when.verify_coverage":   "An instance on a box hasn't had a restore test for more than 7 days.",
	"rules.th.verify_coverage":     "Fixed at 7 days. Not configurable.",

	// The backhaul refusal rule (#1535); its words are alerting's.
	"rules.when.backhaul_shed": alerting.BackhaulShedWhen,
	"rules.th.backhaul_shed":   alerting.BackhaulShedThreshold,
}

// The operator Alerts pages (fleet alerts spec §5, plan 1 Task 10):
// /fleet/alerts, the fleet's connectors, its rules and the webhook signing
// key, and /fleet/alerts/history, the incidents. Every request goes through
// operatorOnly, and every write is a POST carrying the session's CSRF token,
// registered without a method so a wrong method answers the same 404 as an
// unknown route (as the economics doors, server.go).
//
// And the public token doors the messages link to: /alerts/confirm,
// /alerts/unsubscribe and /alerts/snooze. The token in the path is the only
// credential; there is no session and no CSRF token. A GET only shows a
// page with a button, and only the POST acts, so a mail scanner that opens
// every link changes nothing. /alerts/signing-key serves the webhook
// public key as bare text (ruling R-30).

const (
	// alertHistoryLimit is how many incidents History shows.
	alertHistoryLimit = 200
	// alertNoiseWindow and alertQuickClear are each rule's noise count: how
	// often it fired, and cleared again within ten minutes, in the last 30
	// days (spec §6.6).
	alertNoiseWindow = 30 * 24 * time.Hour
	alertQuickClear  = 10 * time.Minute
)

// alertRuleOrder is the Rules section, top to bottom: the box rules, then
// the console's. It names every rule in alertRuleLevels
// (TestAlertRuleOrderCoversEveryRule).
var alertRuleOrder = []string{"disk_eta", "disk", "mem", "cpu", "lag", "geoip", "engine_silent", "restarts",
	"verify_failed", "verify_unverified", "verify_coverage", "backhaul_shed",
	"box_silent", "service_down", "cert_expiring", "alert_delivery_broken", "mailer_unarmed", "demo_sandbox", "seal_key"}

// alertThresholdBounds are the editable thresholds' whole-number bounds:
// box_silent in minutes, cert_expiring in days (ruling R-29).
var alertThresholdBounds = map[string][2]int{"box_silent": {5, 1440}, "cert_expiring": {1, 60}}

// alertBoxEnvRules are the box rules whose threshold each box sets in its
// host.env, shown read-only with the variable's name (spec §5.2).
var alertBoxEnvRules = map[string]bool{"disk_eta": true, "disk": true, "mem": true, "cpu": true}

// alertSnoozeLengths are the only snoozes a link offers (ruling R-28).
var alertSnoozeLengths = []struct {
	For string
	D   time.Duration
}{{"1h", time.Hour}, {"1d", 24 * time.Hour}, {"1w", 7 * 24 * time.Hour}}

// alertText is the template func for alertPageCopy. A key with no copy
// fails the render rather than show nothing.
func alertText(key string) (string, error) {
	if s, ok := alertPageCopy[key]; ok {
		return s, nil
	}
	return "", fmt.Errorf("alert page copy %q", key)
}

// alertPageTime is a time as the operator pages show one.
func alertPageTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// alertSpan is how long something lasted: minutes under an hour, then
// hours, then days.
func alertSpan(d time.Duration) string {
	if d < time.Hour {
		return alertUnits(max(int(d/time.Minute), 1), "minute")
	}
	return alertAge(d)
}

// alertConnectorName is what the pages and doors call c: its name, else
// what it sends to, else its kind.
func alertConnectorName(c alertConnector) string {
	switch {
	case c.Name != "":
		return c.Name
	case c.TargetHint != "":
		return c.TargetHint
	}
	return alertPageCopy["kind."+c.Kind]
}

// alertURLHint is what a Slack or webhook connector's page shows of the URL
// typed: the host and the last four characters (spec §5.1). Never more:
// the path is the secret.
func alertURLHint(host, raw string) string {
	r := []rune(raw)
	return fmt.Sprintf(alertPageCopy["conn.target.secret"], host, string(r[max(len(r)-4, 0):]))
}

// ---- views -------------------------------------------------------------------

type alertsView struct {
	Connectors []alertConnectorView
	Kinds      []alertKindForm
	Rules      []alertRuleView
	// KeyHelp names the signing-key URL; PublicKey is the key.
	KeyHelp, PublicKey string
}

type alertConnectorView struct {
	ID                                                 int64
	Name, Owner, Kind, Target, Status, Tone, DeleteAsk string
	// ConfirmLink offers "Send a new confirm link": an email connector
	// waiting for confirmation, or turned off by its recipient (ruling
	// R-37).
	ConfirmLink bool
}

// alertKindForm is one kind's add form: one form per kind, so each has its
// own label and help without a script.
type alertKindForm struct{ Kind, Heading, Label, Help, InputType string }

type alertRuleView struct {
	Rule, Title, Level, When, SendTo, Noise string
	// Threshold is a read-only threshold's text, and BoxEnv adds that each
	// box sets it. Editable rules have a whole-number field instead.
	Threshold                  string
	BoxEnv, Editable           bool
	ThresholdLabel             string
	ThresholdValue             int
	ThresholdMin, ThresholdMax int
	Enabled                    bool
	Connectors                 []alertRuleConnectorView
}

type alertRuleConnectorView struct {
	ID      int64
	Label   string
	Checked bool
}

type alertHistoryView struct {
	Rows []alertHistoryRow
	// Full is a page with older incidents than it shows.
	Full bool
}

type alertHistoryRow struct {
	ID                                   int64
	Rule, Affected, Level, Opened, State string
}

// alertDoorView is one door's page: a heading, what pressing the button
// does and the buttons, or what was done, or why the link was refused.
type alertDoorView struct {
	Heading, Body, Note, Action string
	Buttons                     []alertDoorButton
	Done, Error                 string
}

type alertDoorButton struct{ Label, For string }

// ---- the Alerts page -----------------------------------------------------------

func (s *Server) handleFleetAlerts(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	v, err := s.alertsView()
	if err != nil {
		log.Printf("console: alerts page: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Unavailable", alertPageCopy["page.err"])
		return
	}
	p := s.opPage(addr, raw, "alerts")
	p.Flash, p.FlashErr = s.takeFlash(w, r)
	p.Alerts = v
	s.render(w, http.StatusOK, "ops_alerts", p)
}

// alertsView reads the fleet's connectors, rule settings and noise, and the
// signing key (made on first use, as the first webhook would).
func (s *Server) alertsView() (*alertsView, error) {
	conns, err := s.store.AlertConnectors(alertScopeFleet)
	if err != nil {
		return nil, err
	}
	settings, err := s.store.AlertRuleSettings(alertScopeFleet)
	if err != nil {
		return nil, err
	}
	noise, err := s.store.AlertRuleNoise(alertScopeFleet, s.alertClockNow().Add(-alertNoiseWindow), alertQuickClear)
	if err != nil {
		return nil, err
	}
	unsubscribed, err := s.store.AlertUnsubscribes()
	if err != nil {
		return nil, err
	}
	key, err := s.store.AlertSigningKey()
	if err != nil {
		return nil, err
	}
	v := &alertsView{
		KeyHelp:   fmt.Sprintf(alertPageCopy["conn.key.help"], s.cfg.Origin+"/alerts/signing-key"),
		PublicKey: alertPublicKey(key),
	}
	for _, c := range conns {
		v.Connectors = append(v.Connectors, alertConnectorRow(c, unsubscribed[c.ID]))
	}
	for _, k := range []struct{ kind, input string }{
		{alertConnectorSlack, "url"}, {alertConnectorEmail, "email"}, {alertConnectorWebhook, "url"},
	} {
		v.Kinds = append(v.Kinds, alertKindForm{Kind: k.kind, Heading: alertPageCopy["kind."+k.kind],
			Label: alertPageCopy["conn.add."+k.kind], Help: alertPageCopy["conn.add."+k.kind+".help"], InputType: k.input})
	}
	// A per-subject rule's incidents ("restarts@<unit>") count towards its
	// kind's row: the kind is what an operator sets.
	byKind := map[string]alertNoise{}
	for rule, n := range noise {
		k := byKind[alertRuleKind(rule)]
		k.Fired, k.QuickClears = k.Fired+n.Fired, k.QuickClears+n.QuickClears
		byKind[alertRuleKind(rule)] = k
	}
	for _, rule := range alertRuleOrder {
		v.Rules = append(v.Rules, alertRuleRow(rule, settings, conns, byKind[rule]))
	}
	return v, nil
}

// alertConnectorRow is c's row. unsubscribedAt is when its recipient turned
// it off from an unsubscribe link, zero when they did not: a suspension
// they asked for says so, not that sending failed (ruling R-35).
func alertConnectorRow(c alertConnector, unsubscribedAt time.Time) alertConnectorView {
	name := alertConnectorName(c)
	v := alertConnectorView{ID: c.ID, Name: name, Kind: alertPageCopy["kind."+c.Kind], Target: c.TargetHint,
		DeleteAsk: fmt.Sprintf(alertPageCopy["conn.delete.confirm"], name), ConfirmLink: alertConfirmLinkable(c)}
	if c.OwnerAddress != "" {
		v.Owner = fmt.Sprintf(alertPageCopy["conn.owner"], c.OwnerAddress)
	}
	switch {
	case c.NeedsReentry:
		v.Status, v.Tone = alertPageCopy["conn.status.reentry"], "negative"
	case c.Suspended && !unsubscribedAt.IsZero():
		v.Status, v.Tone = fmt.Sprintf(alertPageCopy["conn.status.unsubscribed"], alertPageTime(unsubscribedAt)), "negative"
	case c.Suspended:
		v.Status, v.Tone = fmt.Sprintf(alertPageCopy["conn.status.suspended"], alertPageTime(c.SuspendedAt)), "negative"
	case !c.Confirmed:
		v.Status, v.Tone = alertPageCopy["conn.status.unconfirmed"], "neutral"
	default:
		v.Status, v.Tone = alertPageCopy["conn.status.on"], "positive"
	}
	return v
}

func alertRuleRow(rule string, settings map[string]alertRuleSetting, conns []alertConnector, noise alertNoise) alertRuleView {
	st, set := settings[rule]
	v := alertRuleView{Rule: rule, Title: alertRuleTitle(rule), Level: alertPageCopy["rules.level."+alertRuleLevel(rule)],
		When: alertPageCopy["rules.when."+rule], Enabled: !set || st.Enabled,
		Noise: fmt.Sprintf(alertPageCopy["rules.noise"], noise.Fired, noise.QuickClears)}
	if b, ok := alertThresholdBounds[rule]; ok {
		v.Editable, v.ThresholdLabel = true, alertPageCopy["rules.th."+rule]
		v.ThresholdValue, v.ThresholdMin, v.ThresholdMax = int(alertThreshold(settings, rule)), b[0], b[1]
	} else if th, ok := alertPageCopy["rules.th."+rule]; ok {
		v.Threshold, v.BoxEnv = th, alertBoxEnvRules[rule]
	} else {
		v.Threshold = alertPageCopy["rules.th.none"]
	}
	var to []string
	for _, c := range conns {
		picked := slices.Contains(st.ConnectorIDs, c.ID)
		if picked {
			to = append(to, alertConnectorName(c))
		}
		v.Connectors = append(v.Connectors, alertRuleConnectorView{ID: c.ID, Label: alertConnectorName(c), Checked: picked})
	}
	v.SendTo = alertPageCopy["rules.sendto.all"]
	if len(to) > 0 {
		v.SendTo = strings.Join(to, ", ")
	}
	return v
}

// ---- the operator writes -------------------------------------------------------

// alertOperatorForm admits an operator's POST to one of the Alerts page's
// doors: the method first, so a GET is the unknown route's 404 to anyone,
// then operatorOnly, then the form and its CSRF token.
func (s *Server) alertOperatorForm(w http.ResponseWriter, r *http.Request) (addr string, ok bool) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return "", false
	}
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return "", false
	}
	if !s.storeFormCSRF(w, r, raw) {
		return "", false
	}
	return addr, true
}

// alertsBack sends the operator back to the Alerts page at anchor, with
// msg as its notice (kind "ok" or "err").
func (s *Server) alertsBack(w http.ResponseWriter, r *http.Request, anchor, kind, msg string) {
	s.setFlash(w, kind, msg)
	http.Redirect(w, r, "/fleet/alerts#"+anchor, http.StatusSeeOther)
}

// alertPathConnector is the fleet connector the path's {id} names; false
// (after a 404) for an id that is malformed, gone or another scope's.
func (s *Server) alertPathConnector(w http.ResponseWriter, r *http.Request) (alertConnector, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return alertConnector{}, false
	}
	c, err := s.store.AlertConnector(id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && c.Scope != alertScopeFleet) {
		http.NotFound(w, r)
		return alertConnector{}, false
	}
	if err != nil {
		log.Printf("console: alert connector %d: %v", id, err)
		s.alertsBack(w, r, "connectors", "err", alertPageCopy["conn.err.failed"])
		return alertConnector{}, false
	}
	return c, true
}

// handleAlertConnectorAdd adds a Slack, email or webhook connector to the
// fleet (spec §5.1). Slack and email are stored unconfirmed with their
// confirmation queued in the same transaction, both counted against the
// scope's confirmation limit (spec §5.3); the drain sends it within a
// minute. A webhook is sent its signed test at once, and an answer of 2xx
// confirms it. A URL is checked (validConnectorURL) and sealed before it is
// stored, and nothing about it but the host and its last four characters is
// ever shown again; a refused URL is never echoed back.
func (s *Server) handleAlertConnectorAdd(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.alertOperatorForm(w, r)
	if !ok {
		return
	}
	fail := func(msg string) { s.alertsBack(w, r, "connectors", "err", msg) }
	kind, name, target := r.PostFormValue("kind"), strings.TrimSpace(r.PostFormValue("name")), strings.TrimSpace(r.PostFormValue("target"))
	switch kind {
	case alertConnectorSlack, alertConnectorEmail, alertConnectorWebhook:
	default:
		fail(alertPageCopy["conn.err.kind"])
		return
	}
	if name == "" || strings.ContainsFunc(name, unicode.IsControl) {
		fail(alertPageCopy["conn.err.name"])
		return
	}
	now := s.alertClockNow()
	c := alertConnector{Scope: alertScopeFleet, Kind: kind, Name: name, CreatedBy: addr}
	var sealed []byte
	var plain string
	if kind == alertConnectorEmail {
		a, ok := canonicalAddress(target)
		if !ok {
			fail(alertPageCopy["conn.err.email"])
			return
		}
		c.TargetHint, plain = a, a
	} else {
		u, err := validConnectorURL(kind, target)
		if err != nil {
			fail(err.Error()) // names the rule broken, never the URL
			return
		}
		seal := s.alertSeal.Load()
		if seal == nil {
			fail(alertCopy["hold.no_seal_key"])
			return
		}
		if sealed, err = seal.Seal([]byte(target)); err != nil {
			log.Printf("console: alert connector add: seal: %v", err)
			fail(alertPageCopy["conn.err.failed"])
			return
		}
		c.TargetHint = alertURLHint(u.Hostname(), target)
	}
	if kind == alertConnectorWebhook {
		id, err := s.store.AddAlertConnector(c, sealed, "")
		if err != nil {
			log.Printf("console: alert connector add: %v", err)
			fail(alertPageCopy["conn.err.failed"])
			return
		}
		log.Printf("console: %s added webhook alert connector %d", addr, id)
		var f alertTestFailure
		switch err := s.sendTestAlert(r.Context(), alertScopeFleet, id); {
		case err == nil:
			s.alertsBack(w, r, "connectors", "ok", alertPageCopy["conn.added.webhook"])
		case errors.As(err, &f):
			fail(fmt.Sprintf(alertPageCopy["conn.added.webhook.failed"], f.Reason()))
		default:
			// The console's own trouble (its signing key, its database): the
			// connector is there, unconfirmed, for a test from its row.
			log.Printf("console: alert connector %d: first test: %v", id, err)
			fail(alertPageCopy["conn.err.failed"])
		}
		return
	}
	// Slack and email: a confirmation, limited per scope.
	verify, err := json.Marshal(alertTestNote(c, s.consoleName(), now))
	if err != nil {
		log.Printf("console: alert connector add: %v", err)
		fail(alertPageCopy["conn.err.failed"])
		return
	}
	if !s.limits.alertConfirmSend(alertScopeFleet) {
		fail(alertPageCopy["conn.err.confirmlimit"])
		return
	}
	id, err := s.store.AddAlertConnectorVerify(c, sealed, plain, verify, now)
	if err != nil {
		log.Printf("console: alert connector add: %v", err)
		fail(alertPageCopy["conn.err.failed"])
		return
	}
	log.Printf("console: %s added %s alert connector %d", addr, kind, id)
	msg := alertPageCopy["conn.added.slack"]
	if kind == alertConnectorEmail {
		msg = fmt.Sprintf(alertPageCopy["conn.added.email"], plain)
	}
	s.alertsBack(w, r, "connectors", "ok", msg)
}

// handleAlertConnectorTest sends connector {id} a test now (sendTestAlert).
// An unconfirmed Slack connector's test carries a confirm link, so it
// counts against the scope's confirmation limit first.
func (s *Server) handleAlertConnectorTest(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.alertOperatorForm(w, r); !ok {
		return
	}
	c, ok := s.alertPathConnector(w, r)
	if !ok {
		return
	}
	anchor := fmt.Sprintf("connector-%d", c.ID)
	if c.Kind == alertConnectorSlack && !c.Confirmed && !c.NeedsReentry && !s.limits.alertConfirmSend(c.Scope) {
		s.alertsBack(w, r, anchor, "err", alertPageCopy["conn.err.confirmlimit"])
		return
	}
	err := s.sendTestAlert(r.Context(), alertScopeFleet, c.ID)
	var f alertTestFailure
	switch {
	case err == nil:
		s.alertsBack(w, r, anchor, "ok", fmt.Sprintf(alertPageCopy["conn.tested"], alertConnectorName(c)))
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r) // deleted since, or its owner is no operator now
	case errors.Is(err, errAlertTestUnconfirmed):
		s.alertsBack(w, r, anchor, "err", fmt.Sprintf(alertPageCopy["conn.test.unconfirmed"], c.TargetHint))
	case errors.Is(err, errAlertTestLimit):
		s.alertsBack(w, r, anchor, "err", alertPageCopy["conn.test.limit"])
	case errors.Is(err, errAlertTestReentry):
		s.alertsBack(w, r, anchor, "err", alertPageCopy["conn.test.reentry"])
	case errors.As(err, &f):
		s.alertsBack(w, r, anchor, "err", f.Error())
	default:
		log.Printf("console: alert connector %d: test: %v", c.ID, err)
		s.alertsBack(w, r, anchor, "err", alertPageCopy["conn.err.failed"])
	}
}

// alertConfirmLinkable reports whether c is offered "Send a new confirm
// link": an unconfirmed email connector, including one its recipient
// unsubscribed. Slack's test carries its own confirm link, and a webhook
// is confirmed by answering.
func alertConfirmLinkable(c alertConnector) bool {
	return c.Kind == alertConnectorEmail && !c.Confirmed
}

// handleAlertConnectorConfirmLink queues connector {id} a new confirm link,
// through the add flow's path: a verify row the drain sends with a fresh
// one-use link, counted against the scope's confirmation limit (spec
// §5.3). For a connector its recipient unsubscribed it is the only way
// back (ruling R-37); for one whose first link expired, the new link the
// confirm door's refusal points to. Any other connector has no such
// action: 404.
func (s *Server) handleAlertConnectorConfirmLink(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.alertOperatorForm(w, r)
	if !ok {
		return
	}
	c, ok := s.alertPathConnector(w, r)
	if !ok {
		return
	}
	if !alertConfirmLinkable(c) {
		http.NotFound(w, r)
		return
	}
	anchor := fmt.Sprintf("connector-%d", c.ID)
	now := s.alertClockNow()
	verify, err := json.Marshal(alertTestNote(c, s.consoleName(), now))
	if err != nil {
		log.Printf("console: alert connector %d: confirm link: %v", c.ID, err)
		s.alertsBack(w, r, anchor, "err", alertPageCopy["conn.err.failed"])
		return
	}
	if !s.limits.alertConfirmSend(c.Scope) {
		s.alertsBack(w, r, anchor, "err", alertPageCopy["conn.err.confirmlimit"])
		return
	}
	if err := s.store.CommitAlertStep(nil, nil, []alertOutboxRow{{ConnectorID: c.ID, Kind: "verify", Body: verify, NextAt: now}}); err != nil {
		log.Printf("console: alert connector %d: confirm link: %v", c.ID, err)
		s.alertsBack(w, r, anchor, "err", alertPageCopy["conn.err.failed"])
		return
	}
	log.Printf("console: %s queued a new confirm link for alert connector %d", addr, c.ID)
	s.alertsBack(w, r, anchor, "ok", fmt.Sprintf(alertPageCopy["conn.confirmlink.sent"], c.TargetHint))
}

// handleAlertConnectorDelete deletes connector {id} with its queued rows and
// links. A seeded operator's connector stays deleted (ruling R-24).
func (s *Server) handleAlertConnectorDelete(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.alertOperatorForm(w, r)
	if !ok {
		return
	}
	c, ok := s.alertPathConnector(w, r)
	if !ok {
		return
	}
	switch err := s.store.DeleteAlertConnector(alertScopeFleet, c.ID); {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case err != nil:
		log.Printf("console: alert connector %d: delete: %v", c.ID, err)
		s.alertsBack(w, r, "connectors", "err", alertPageCopy["conn.err.failed"])
	default:
		log.Printf("console: %s deleted alert connector %d", addr, c.ID)
		s.alertsBack(w, r, "connectors", "ok", fmt.Sprintf(alertPageCopy["conn.deleted"], alertConnectorName(c)))
	}
}

// handleAlertRuleSave sets rule {rule}'s state, connectors and, for the
// console's own rules, threshold. A box rule's threshold is each box's
// host.env setting (spec §5.2): one posted for it is not kept.
func (s *Server) handleAlertRuleSave(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.alertOperatorForm(w, r); !ok {
		return
	}
	rule := r.PathValue("rule")
	if _, known := alertRuleLevels[rule]; !known {
		http.NotFound(w, r)
		return
	}
	anchor := "rule-" + rule
	fail := func(msg string) { s.alertsBack(w, r, anchor, "err", msg) }
	st := alertRuleSetting{Enabled: r.PostFormValue("enabled") == "on"}
	settings, err := s.store.AlertRuleSettings(alertScopeFleet)
	if err != nil {
		log.Printf("console: alert rule %s: %v", rule, err)
		fail(alertPageCopy["conn.err.failed"])
		return
	}
	conns, err := s.store.AlertConnectors(alertScopeFleet)
	if err != nil {
		log.Printf("console: alert rule %s: %v", rule, err)
		fail(alertPageCopy["conn.err.failed"])
		return
	}
	for _, v := range r.PostForm["connector"] {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || !slices.ContainsFunc(conns, func(c alertConnector) bool { return c.ID == id }) {
			fail(alertPageCopy["rules.err.connector"])
			return
		}
		st.ConnectorIDs = append(st.ConnectorIDs, id)
	}
	if b, ok := alertThresholdBounds[rule]; ok {
		// No threshold in the form keeps the one stored (ruling R-35).
		st.Threshold = settings[rule].Threshold
		if raw := strings.TrimSpace(r.PostFormValue("threshold")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < b[0] || n > b[1] {
				fail(fmt.Sprintf(alertPageCopy["rules.th.err"], b[0], b[1]))
				return
			}
			th := float64(n)
			st.Threshold = &th
		}
	}
	if err := s.store.SetAlertRule(alertScopeFleet, rule, st); err != nil {
		log.Printf("console: alert rule %s: %v", rule, err)
		fail(alertPageCopy["conn.err.failed"])
		return
	}
	s.alertsBack(w, r, anchor, "ok", alertPageCopy["rules.saved.rule"])
}

// ---- History -------------------------------------------------------------------

// handleFleetAlertHistory is the fleet's last alertHistoryLimit incidents,
// each at #incident-<id>, where a message's incident link lands.
func (s *Server) handleFleetAlertHistory(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	// One more than is shown, so "older incidents are not shown" is said
	// only when one is (ruling R-35).
	ins, err := s.store.RecentAlertIncidents(alertScopeFleet, alertHistoryLimit+1)
	if err != nil {
		log.Printf("console: alert history: %v", err)
		s.renderMessage(w, r, http.StatusInternalServerError, "Unavailable", alertPageCopy["page.err"])
		return
	}
	now := s.alertClockNow()
	v := &alertHistoryView{Full: len(ins) > alertHistoryLimit}
	ins = ins[:min(len(ins), alertHistoryLimit)]
	for _, in := range ins {
		v.Rows = append(v.Rows, alertHistoryRowOf(in, now))
	}
	p := s.opPage(addr, raw, "alerts")
	p.Title = alertPageCopy["hist.heading"]
	p.AlertHistory = v
	s.render(w, http.StatusOK, "ops_alerts_history", p)
}

func alertHistoryRowOf(in alertIncident, now time.Time) alertHistoryRow {
	row := alertHistoryRow{ID: in.ID, Rule: alertRuleTitle(in.Rule), Level: alertPageCopy["rules.level."+in.Level],
		Opened: alertPageTime(in.OpenedAt)}
	switch len(in.Members) {
	case 0:
	case 1:
		row.Affected = in.Members[0]
	default:
		row.Affected = fmt.Sprintf(alertPageCopy["hist.affected.many"], len(in.Members), strings.Join(in.Members, ", "))
	}
	lasted := in.ClosedAt.Sub(in.OpenedAt)
	switch {
	case in.ClosedAt.IsZero() && in.Flapping:
		row.State = alertPageCopy["hist.state.flapping"]
	case in.ClosedAt.IsZero():
		row.State = fmt.Sprintf(alertPageCopy["hist.state.open"], alertSpan(now.Sub(in.OpenedAt)))
	case in.CloseReason == alertCloseDuplicate:
		row.State = alertPageCopy["hist.state.duplicate"]
	case in.CloseReason == alertCloseGone:
		row.State = fmt.Sprintf(alertPageCopy["hist.state.gone"], alertSpan(lasted))
	default:
		row.State = fmt.Sprintf(alertPageCopy["hist.state.cleared"], alertSpan(lasted))
	}
	return row
}

// ---- the public doors ----------------------------------------------------------

// renderAlertDoor renders a door's page. The token is in the page's own
// URL, so no Referer carries it anywhere.
func (s *Server) renderAlertDoor(w http.ResponseWriter, status int, v alertDoorView) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.render(w, status, "alert_door", page{Title: alertPageCopy["door.title"], AlertDoor: &v})
}

// alertDoorRefused renders why a token was refused: unknown, for another
// door, expired, or its connector gone. Anything else is a failure of the
// console's own, said as failed.
func (s *Server) alertDoorRefused(w http.ResponseWriter, door string, err error, failed string) {
	status, key := http.StatusInternalServerError, ""
	switch {
	case errors.Is(err, errAlertTokenExpired):
		status, key = http.StatusGone, "door.err.expired"
	case errors.Is(err, errAlertTokenAction):
		status, key = http.StatusBadRequest, "door.err.action"
	case errors.Is(err, errAlertTokenInvalid):
		status, key = http.StatusNotFound, "door.err.invalid"
	case errors.Is(err, sql.ErrNoRows):
		status, key = http.StatusNotFound, "door.err.gone"
	default:
		log.Printf("console: alert %s door: %v", door, err)
		key = failed
	}
	s.renderAlertDoor(w, status, alertDoorView{Error: alertPageCopy[key]})
}

// alertDoorMaxForm is the most of a door POST's body read: its form is one
// short field at most.
const alertDoorMaxForm = 4 << 10

// alertDoorForm reads a public door POST's form before anything acts on it
// (ruling R-35): at most alertDoorMaxForm bytes, URL-encoded only. A
// multipart body is refused unread; r.FormValue would parse one, files and
// all, so the doors read r.Form after this and never FormValue. false
// means the refusal is written.
func (s *Server) alertDoorForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, alertDoorMaxForm)
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/") {
		s.renderAlertDoor(w, http.StatusUnsupportedMediaType, alertDoorView{Error: alertPageCopy["door.err.failed"]})
		return false
	}
	if err := r.ParseForm(); err != nil {
		status := http.StatusBadRequest
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			status = http.StatusRequestEntityTooLarge
		}
		s.renderAlertDoor(w, status, alertDoorView{Error: alertPageCopy["door.err.failed"]})
		return false
	}
	return true
}

// alertDoorConnector is the connector token t is bound to; sql.ErrNoRows
// when it is gone or not in the token's scope.
func (s *Server) alertDoorConnector(t alertToken) (alertConnector, error) {
	c, err := s.store.AlertConnector(t.ConnectorID)
	if err == nil && c.Scope != t.Scope {
		return alertConnector{}, sql.ErrNoRows
	}
	return c, err
}

// handleAlertConfirmPage is a confirm link's page: whose alerts, and a
// button. Opening it confirms nothing and spends nothing.
func (s *Server) handleAlertConfirmPage(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("token")
	t, err := s.store.PeekAlertToken(raw, alertTokenConfirm, s.alertClockNow())
	if errors.Is(err, errAlertTokenUsed) {
		s.alertConfirmUsed(w, t)
		return
	}
	var c alertConnector
	if err == nil {
		c, err = s.alertDoorConnector(t)
	}
	if err != nil {
		s.alertDoorRefused(w, "confirm", err, "door.confirm.failed")
		return
	}
	s.renderAlertDoor(w, http.StatusOK, alertDoorView{
		Heading: fmt.Sprintf(alertPageCopy["door.confirm.heading"], alertConnectorName(c)),
		Body:    alertPageCopy["door.confirm.body"],
		Action:  "/alerts/confirm/" + url.PathEscape(raw),
		Buttons: []alertDoorButton{{Label: alertPageCopy["door.confirm.btn"]}},
	})
}

// handleAlertConfirm spends a confirm link and confirms its connector, in
// one transaction (ConfirmAlertConnectorByToken): a failure leaves both as
// they were, and the page says to ask for a new link.
func (s *Server) handleAlertConfirm(w http.ResponseWriter, r *http.Request) {
	if !s.alertDoorForm(w, r) {
		return
	}
	raw := r.PathValue("token")
	now := s.alertClockNow()
	c, err := s.store.ConfirmAlertConnectorByToken(raw, now)
	if errors.Is(err, errAlertTokenUsed) {
		t, perr := s.store.PeekAlertToken(raw, alertTokenConfirm, now)
		if errors.Is(perr, errAlertTokenUsed) {
			s.alertConfirmUsed(w, t)
			return
		}
	}
	if err != nil {
		s.alertDoorRefused(w, "confirm", err, "door.confirm.failed")
		return
	}
	log.Printf("console: alert connector %d confirmed from its link", c.ID)
	done := "door.confirm.done"
	if c.Suspended {
		done = "door.confirm.paused" // confirmed, but nothing goes there until it is turned back on
	}
	s.renderAlertDoor(w, http.StatusOK, alertDoorView{Done: fmt.Sprintf(alertPageCopy[done], alertConnectorName(c))})
}

// alertConfirmUsed answers a confirm link already used: alerts there are
// on, when they are; otherwise the link is simply not valid any more.
func (s *Server) alertConfirmUsed(w http.ResponseWriter, t alertToken) {
	c, err := s.alertDoorConnector(t)
	if err != nil || !c.Confirmed || c.Suspended {
		s.alertDoorRefused(w, "confirm", errAlertTokenInvalid, "door.confirm.failed")
		return
	}
	s.renderAlertDoor(w, http.StatusOK, alertDoorView{Done: fmt.Sprintf(alertPageCopy["door.confirm.used"], alertConnectorName(c))})
}

// handleAlertUnsubscribePage is an unsubscribe link's page.
func (s *Server) handleAlertUnsubscribePage(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("token")
	t, err := s.store.PeekAlertToken(raw, alertTokenUnsubscribe, s.alertClockNow())
	var c alertConnector
	if err == nil {
		c, err = s.alertDoorConnector(t)
	}
	if err != nil {
		s.alertDoorRefused(w, "unsubscribe", err, "door.err.failed")
		return
	}
	s.renderAlertDoor(w, http.StatusOK, alertDoorView{
		Heading: fmt.Sprintf(alertPageCopy["door.unsub.heading"], alertConnectorName(c)),
		Body:    alertPageCopy["door.unsub.body"],
		Action:  "/alerts/unsubscribe/" + url.PathEscape(raw),
		Buttons: []alertDoorButton{{Label: alertPageCopy["door.unsub.btn"]}},
	})
}

// handleAlertUnsubscribe turns the link's connector off
// (UnsubscribeAlertConnector). Again is the same answer.
func (s *Server) handleAlertUnsubscribe(w http.ResponseWriter, r *http.Request) {
	if !s.alertDoorForm(w, r) {
		return
	}
	c, err := s.store.UnsubscribeAlertConnector(r.PathValue("token"), s.alertClockNow())
	if err != nil {
		s.alertDoorRefused(w, "unsubscribe", err, "door.err.failed")
		return
	}
	log.Printf("console: alert connector %d turned off from its unsubscribe link", c.ID)
	s.renderAlertDoor(w, http.StatusOK, alertDoorView{Done: fmt.Sprintf(alertPageCopy["door.unsub.done"], alertConnectorName(c))})
}

// handleAlertSnoozePage is a snooze link's page: the rule and subject, and
// one button per length (ruling R-28). A for in the link is not read here.
func (s *Server) handleAlertSnoozePage(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("token")
	t, err := s.store.PeekAlertToken(raw, alertTokenSnooze, s.alertClockNow())
	if err != nil {
		s.alertDoorRefused(w, "snooze", err, "door.err.failed")
		return
	}
	v := alertDoorView{
		Heading: fmt.Sprintf(alertPageCopy["door.snooze.heading"], alertMidSentence(alertRuleTitle(t.Rule)), t.Subject),
		Body:    alertPageCopy["door.snooze.choose"],
		Note:    alertPageCopy["door.snooze.body"],
		Action:  "/alerts/snooze/" + url.PathEscape(raw),
	}
	for _, l := range alertSnoozeLengths {
		v.Buttons = append(v.Buttons, alertDoorButton{
			Label: fmt.Sprintf(alertPageCopy["door.snooze.btn"], alertPageCopy["door.snooze."+l.For]), For: l.For})
	}
	s.renderAlertDoor(w, http.StatusOK, v)
}

// handleAlertSnooze snoozes the link's (scope, rule, subject) for one of
// the offered lengths, from now: a later use replaces the snooze and never
// adds to it (Store.Snooze). Any other length is refused.
func (s *Server) handleAlertSnooze(w http.ResponseWriter, r *http.Request) {
	if !s.alertDoorForm(w, r) {
		return
	}
	now := s.alertClockNow()
	t, err := s.store.UseAlertToken(r.PathValue("token"), alertTokenSnooze, now)
	if err != nil {
		s.alertDoorRefused(w, "snooze", err, "door.err.failed")
		return
	}
	var d time.Duration
	for _, l := range alertSnoozeLengths {
		if r.Form.Get("for") == l.For {
			d = l.D
		}
	}
	if d == 0 {
		s.renderAlertDoor(w, http.StatusBadRequest, alertDoorView{Error: alertPageCopy["door.err.duration"]})
		return
	}
	until := now.Add(d)
	if err := s.store.Snooze(t.Scope, t.Rule, t.Subject, until); err != nil {
		s.alertDoorRefused(w, "snooze", err, "door.err.failed")
		return
	}
	s.renderAlertDoor(w, http.StatusOK, alertDoorView{Done: fmt.Sprintf(alertPageCopy["door.snooze.done"], alertPageTime(until))})
}

// handleAlertSigningKey serves the webhook signing key's public half as one
// line of standard base64, for receivers to fetch (ruling R-30).
func (s *Server) handleAlertSigningKey(w http.ResponseWriter, r *http.Request) {
	key, err := s.store.AlertSigningKey()
	if err != nil {
		log.Printf("console: alert signing key: %v", err)
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, alertPublicKey(key)+"\n")
}
