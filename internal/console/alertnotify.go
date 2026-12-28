package console

// Alert messages and the outbox drain (fleet alerts spec §5.1, §5.3, §6).
// The engine writes what a message says into alert_outbox (an alertNote
// with no links, ruling R-2); this file turns each due row into a Slack
// post, a signed webhook or an email, adding its links as it goes, and
// records how the send went.
//
// Before each send the connector is read again, because a queued row can
// outlive the reason it was queued: the connector may have been deleted,
// suspended or left needing re-entry, its owner may no longer be an
// operator, or it may never have been confirmed. Only a verify row (the
// email confirm link, the Slack test with its link, the signed webhook
// test) reaches an unconfirmed connector (R2 #7).
//
// Links are minted per delivery, so a token exists only for a message that
// is actually sent: a snooze bound to the incident's (scope, rule,
// subject) for 30 days, an unsubscribe bound to the connector with no
// expiry, and on a verify row a confirm link for 7 days instead.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/metrics"
)

const (
	// alertDrainBatch is the most sends one drain pass makes, and the rows
	// it reads at a time.
	alertDrainBatch = 50
	// An email send's whole budget, and Keymail's share of it (deliver).
	alertEmailTimeout   = 20 * time.Second
	alertKeymailShare   = 12 * time.Second
	alertSnoozeLinkTTL  = 30 * 24 * time.Hour
	alertConfirmLinkTTL = 7 * 24 * time.Hour
	// alertPassBudget bounds one drain pass. A send in flight finishes.
	alertPassBudget = 60 * time.Second
	// alertHoldRecheck is how long a held row waits before it is looked at
	// again (ruling R-14).
	alertHoldRecheck = 5 * time.Minute
	// alertTestsPerHour is each connector's test sends in an hour (spec
	// §5.3).
	alertTestsPerHour = 10
)

// alertNote is one message: what the engine stores as body_json, plus the
// links and delivery id the sender adds. ConfirmURL is set only on a verify
// row to an unconfirmed connector, in place of the snooze and unsubscribe
// links.
type alertNote struct {
	Scope          string    `json:"scope"`
	Rule           string    `json:"rule"`
	Level          string    `json:"level"`
	Kind           string    `json:"kind"`
	Subject        string    `json:"subject"`
	What           string    `json:"what"`
	HowLong        string    `json:"how_long"`
	WhatToDo       string    `json:"what_to_do"`
	IncidentURL    string    `json:"incident_url,omitempty"`
	SnoozeURL      string    `json:"snooze_url,omitempty"`
	UnsubscribeURL string    `json:"unsubscribe_url,omitempty"`
	ConfirmURL     string    `json:"confirm_url,omitempty"`
	Members        []string  `json:"members"`
	At             time.Time `json:"at"`
	DeliveryID     string    `json:"delivery_id,omitempty"`
	// Joined is an update's newly affected members, which What also names
	// (update.what), so Slack can cut that list alone and keep the rest of
	// the line (renderSlack). Empty on every other note, and on an update
	// queued before it was stored.
	Joined []string `json:"joined,omitempty"`
	// Digest is a digest's alerts (alertdigest.go), and is set on no other
	// kind.
	Digest []alertDigestItem `json:"digest,omitempty"`
}

// alertCopy is every word the senders put around a note's own text. These
// are the approved words of the copy review (docs/superpowers/notes/
// copy-fleet-alerts-1.md, applied in Task 9): change them there first.
// Headlines take the rule's display name, then the subject. Every string is
// rendered with exactly its own arguments (see alertEmitNote), so a verb
// added to or removed from one is a change to its caller.
var alertCopy = map[string]string{
	"head.fire":      "%[1]s on %[2]s",
	"head.clear":     "Cleared: %[1]s on %[2]s",
	"head.update":    "More affected: %[1]s on %[2]s",
	"head.reminder":  "Still open: %[1]s on %[2]s",
	"head.suspended": "Alerts to %[2]s have stopped",
	"head.verify":    "Check alerts reach %[2]s",

	// The daily digest (alertdigest.go). digest.state is an alert's level and
	// how long it has been open.
	"head.digest.one":  "1 alert open on %s",
	"head.digest.many": "%d alerts open on %s",
	"digest.what":      "These alerts are still open on %s. This email comes once a day while there are any.",
	"digest.state":     "%s, open for %s",
	"link.digest":      "See all alerts",

	// The same headlines when every member is snoozed and none is left to
	// name: the approved line without its subject clause (ruling R-31).
	"head.fire.none":     "%[1]s",
	"head.clear.none":    "Cleared: %[1]s",
	"head.update.none":   "More affected: %[1]s",
	"head.reminder.none": "Still open: %[1]s",

	"email.subject": "[carlos] %s",

	"label.what":       "What is wrong",
	"label.how_long":   alerting.LabelHowLong,
	"label.what_to_do": alerting.LabelWhatToDo,
	"label.members":    "Affected",

	"link.incident":    "See the incident",
	"link.snooze":      "Snooze this alert",
	"link.confirm":     "Confirm alerts here",
	"link.unsubscribe": "Stop all alerts to this connector",
	// A Slack connector is a channel, so its footer says so.
	"footer.unsubscribe.slack": "Stop alerts to this channel",

	"suspended.what":       "Sending to %s has failed for 24 hours, so alerts no longer go there.",
	"suspended.how_long":   "Until it is fixed, every alert meant for it is missed.",
	"suspended.what_to_do": "Check it on the Alerts page, then send a test. A test that gets through turns it back on.",

	"test.what":               "This is a test alert from %s.",
	"test.how_long":           "Nothing is wrong. There is no rush.",
	"test.how_long.confirm":   "The confirm link works for 7 days.",
	"test.what_to_do":         "Nothing. Real alerts will arrive here like this one.",
	"test.what_to_do.confirm": "Open the confirm link. Until then, no alerts come here.",
	"test.what_to_do.webhook": "Answer with any 2xx status. The first one confirms this webhook.",

	// The engine's messages (alertwatch.go, alertEmitNote). Each rule's
	// what takes the subject; "what.value" follows it when the pass has a
	// reading. A rule with no entry of its own uses rule.default. A
	// ".none" what is the same line for a message with no subject left to
	// name (ruling R-31); subject.none stays as the webhook's subject field.
	"subject.none":    "the fleet",
	"what.value":      alerting.ReadingFormat,
	"update.what":     "Now also affected: %s.",
	"reminder.what":   "This has been open for %s.",
	"clear.what":      "%[1]s has cleared on %[2]s.",
	"clear.what.gone": "No further reports of %[1]s on %[2]s.",

	"clear.what.none":      "%[1]s has cleared.",
	"clear.what.gone.none": "No further reports of %[1]s.",

	"clear.how_long":        "Nothing is wrong now.",
	"clear.how_long.gone":   "No new change has been reported. The incident may have stopped, or what reported it may have gone.",
	"clear.what_to_do":      "Nothing.",
	"clear.what_to_do.gone": "Check why the report stopped, including whether the box or service was replaced.",

	"rule.default.what":       "%s needs attention.",
	"rule.default.what.none":  "Something needs attention.",
	"rule.default.how_long":   "There is no time estimate.",
	"rule.default.what_to_do": "Open the Alerts page and check it.",

	"rule.disk_eta.title":      alerting.BoxRuleText["disk_eta"].Title,
	"rule.disk_eta.what":       "The disk on %s is filling up.",
	"rule.disk_eta.what.none":  "The disk is filling up.",
	"rule.disk_eta.how_long":   alerting.BoxRuleText["disk_eta"].HowLong,
	"rule.disk_eta.what_to_do": alerting.BoxRuleText["disk_eta"].WhatToDo,

	"rule.disk.title":      alerting.BoxRuleText["disk"].Title,
	"rule.disk.what":       "The disk on %s is nearly full.",
	"rule.disk.what.none":  "The disk is nearly full.",
	"rule.disk.how_long":   alerting.BoxRuleText["disk"].HowLong,
	"rule.disk.what_to_do": alerting.BoxRuleText["disk"].WhatToDo,

	"rule.mem.title":      alerting.BoxRuleText["mem"].Title,
	"rule.mem.what":       "Memory on %s is running high.",
	"rule.mem.what.none":  "Memory is running high.",
	"rule.mem.how_long":   alerting.BoxRuleText["mem"].HowLong,
	"rule.mem.what_to_do": alerting.BoxRuleText["mem"].WhatToDo,

	"rule.cpu.title":      alerting.BoxRuleText["cpu"].Title,
	"rule.cpu.what":       "The processor on %s has been busy for a while.",
	"rule.cpu.what.none":  "The processor has been busy for a while.",
	"rule.cpu.how_long":   alerting.BoxRuleText["cpu"].HowLong,
	"rule.cpu.what_to_do": alerting.BoxRuleText["cpu"].WhatToDo,

	"rule.lag.title":      alerting.BoxRuleText["lag"].Title,
	"rule.lag.what":       "Mail relay on %s is falling behind.",
	"rule.lag.what.none":  "Mail relay is falling behind.",
	"rule.lag.how_long":   alerting.BoxRuleText["lag"].HowLong,
	"rule.lag.what_to_do": alerting.BoxRuleText["lag"].WhatToDo,

	"rule.geoip.title":      alerting.BoxRuleText["geoip"].Title,
	"rule.geoip.what":       "The location database on %s needs attention.",
	"rule.geoip.what.none":  "The location database needs attention.",
	"rule.geoip.how_long":   alerting.BoxRuleText["geoip"].HowLong,
	"rule.geoip.what_to_do": alerting.BoxRuleText["geoip"].WhatToDo,

	"rule.engine_silent.title":      alerting.BoxRuleText["engine_silent"].Title,
	"rule.engine_silent.what":       "The alert engine on %s has gone quiet.",
	"rule.engine_silent.what.none":  "The alert engine has gone quiet.",
	"rule.engine_silent.how_long":   alerting.BoxRuleText["engine_silent"].HowLong,
	"rule.engine_silent.what_to_do": alerting.BoxRuleText["engine_silent"].WhatToDo,

	// restarts is per unit ("restarts@<unit>"): the title names the unit
	// (alertRuleTitle), so the what names only the box.
	"rule.restarts.title":      alerting.BoxRuleText["restarts"].Title,
	"rule.restarts.what":       "A platform service on %s has restarted repeatedly.",
	"rule.restarts.what.none":  "A platform service has restarted repeatedly.",
	"rule.restarts.how_long":   alerting.BoxRuleText["restarts"].HowLong,
	"rule.restarts.what_to_do": alerting.BoxRuleText["restarts"].WhatToDo,

	// The restore drill's rules (member backups slice 2a). verify_failed
	// and verify_unverified are per host: the title names the host, the
	// what names the box. verify_unverified's what line ends with its
	// reason's label after a colon (alertEmitNote).
	"rule.verify_failed.title":      alerting.BoxRuleText["verify_failed"].Title,
	"rule.verify_failed.what":       "A restore test of an instance's copy failed on %s.",
	"rule.verify_failed.what.none":  "A restore test of an instance's copy failed.",
	"rule.verify_failed.how_long":   alerting.BoxRuleText["verify_failed"].HowLong,
	"rule.verify_failed.what_to_do": alerting.BoxRuleText["verify_failed"].WhatToDo,

	"rule.verify_unverified.title":      alerting.BoxRuleText["verify_unverified"].Title,
	"rule.verify_unverified.what":       "%s couldn't test an instance's copy three nights in a row.",
	"rule.verify_unverified.what.none":  "An instance's copy couldn't be tested three nights in a row.",
	"rule.verify_unverified.how_long":   alerting.BoxRuleText["verify_unverified"].HowLong,
	"rule.verify_unverified.what_to_do": alerting.BoxRuleText["verify_unverified"].WhatToDo,

	"rule.verify_snapshot.title":      alerting.BoxRuleText["verify_snapshot"].Title,
	"rule.verify_snapshot.what":       "An instance on %s has no full copy from the two days before its newest change.",
	"rule.verify_snapshot.what.none":  "An instance has no full copy from the two days before its newest change.",
	"rule.verify_snapshot.how_long":   alerting.BoxRuleText["verify_snapshot"].HowLong,
	"rule.verify_snapshot.what_to_do": alerting.BoxRuleText["verify_snapshot"].WhatToDo,

	"rule.verify_coverage.title":      alerting.BoxRuleText["verify_coverage"].Title,
	"rule.verify_coverage.what":       "Some instances on %s haven't had a restore test for more than 7 days.",
	"rule.verify_coverage.what.none":  "Some instances haven't had a restore test for more than 7 days.",
	"rule.verify_coverage.how_long":   alerting.BoxRuleText["verify_coverage"].HowLong,
	"rule.verify_coverage.what_to_do": alerting.BoxRuleText["verify_coverage"].WhatToDo,

	// A crash's database copy (#2176), per host: every line is alerting's.
	"rule.ha_crash_copy.title":      alerting.CrashCopyTitle,
	"rule.ha_crash_copy.what":       alerting.CrashCopyWhat,
	"rule.ha_crash_copy.what.none":  alerting.CrashCopyWhatNone,
	"rule.ha_crash_copy.how_long":   alerting.CrashCopyHowLong,
	"rule.ha_crash_copy.what_to_do": alerting.CrashCopyWhatToDo,

	// The backhaul refusal rule (#1535): every line is alerting's.
	"rule.backhaul_shed.title":      alerting.BackhaulShedTitle,
	"rule.backhaul_shed.what":       alerting.BackhaulShedWhat,
	"rule.backhaul_shed.what.none":  alerting.BackhaulShedWhatNone,
	"rule.backhaul_shed.how_long":   alerting.BackhaulShedHowLong,
	"rule.backhaul_shed.what_to_do": alerting.BackhaulShedWhatToDo,

	"rule.box_silent.title":      "Box silent",
	"rule.box_silent.what":       "%s has stopped reporting.",
	"rule.box_silent.what.none":  "A box has stopped reporting.",
	"rule.box_silent.how_long":   "If it is down, every app on it is down too.",
	"rule.box_silent.what_to_do": "Check that the box is running and can reach the bucket.",

	"rule.service_down.title":      "Service down",
	"rule.service_down.what":       "The %s service is down.",
	"rule.service_down.what.none":  "A service is down.",
	"rule.service_down.how_long":   "What relies on it fails until it is back.",
	"rule.service_down.what_to_do": "Open the fleet page, find the service and read its status.",

	"rule.cert_expiring.title":      "Certificate expiring",
	"rule.cert_expiring.what":       "The certificate for %s expires soon.",
	"rule.cert_expiring.what.none":  "A certificate expires soon.",
	"rule.cert_expiring.how_long":   "Visitors see a browser warning once it expires. The days left are in the last reading.",
	"rule.cert_expiring.what_to_do": "Find out why it has not renewed. Start with the box that serves the host.",

	"rule.alert_delivery_broken.title":      "Alert delivery broken",
	"rule.alert_delivery_broken.what":       "%s has nowhere to send its own alerts.",
	"rule.alert_delivery_broken.what.none":  "A box has nowhere to send its own alerts.",
	"rule.alert_delivery_broken.how_long":   "That box's own alerts reach nobody. If the console stops as well, nobody hears about it.",
	"rule.alert_delivery_broken.what_to_do": "Set CARLOS_ALERT_WEBHOOK or CARLOS_ALERT_SNS_TOPIC_ARN in its host.env, then restart the agent.",

	// Approved by Paul's copy review 2026-12-28 (managed box billing, slice 3).
	"rule.managed_boxes_unpaid.title":      "Unpaid boxes still running",
	"rule.managed_boxes_unpaid.what":       "The account stopped paying for %s and its 7 days are over.",
	"rule.managed_boxes_unpaid.what.none":  "An account stopped paying for its managed boxes and its 7 days are over.",
	"rule.managed_boxes_unpaid.how_long":   "Until an owner pays for them or removes them, we pay for these boxes. The console never stops them itself.",
	"rule.managed_boxes_unpaid.what_to_do": "Follow \"When nobody pays for an account's boxes\" in the managed fleets runbook.",
	"rule.managed_boxes_over.title":        "More boxes than paid for",
	"rule.managed_boxes_over.what":         "The account has more boxes of this size than it pays for: %s.",
	"rule.managed_boxes_over.what.none":    "An account has more managed boxes than it pays for.",
	"rule.managed_boxes_over.how_long":     "The boxes keep running. The account can't create more of that size until it pays for enough of them.",
	"rule.managed_boxes_over.what_to_do":   "Follow \"An account has more boxes than it pays for\" in the managed fleets runbook.",

	// Draft, pending Paul's copy review (platform mail submission plan,
	// Task 6 step 0): not yet in an approved record. So is
	// rules.when.mailer_unarmed in alertpages.go.
	"rule.console_backup.title":      "Console database not copied",
	"rule.console_backup.what":       "The %s has stopped copying its own database to the bucket.",
	"rule.console_backup.what.none":  "The console has stopped copying its own database to the bucket.",
	"rule.console_backup.how_long":   "Until it's fixed, losing the console's server loses every account and app change since the last copy.",
	"rule.console_backup.what_to_do": "Open Backups to see the reason. If the copy belongs to another console, the console's log says how to choose between them.",

	"rule.mailer_unarmed.title":      "Mailer not armed",
	"rule.mailer_unarmed.what":       "%s hosts an app that sends mail through its mailer, and the mailer isn't working: it has no key, can't load it, is missing its regions, or AWS refuses the key.",
	"rule.mailer_unarmed.what.none":  "A server hosting an app that sends mail through its mailer has a mailer that isn't working: no key, a key it can't load, missing regions, or a key AWS refuses.",
	"rule.mailer_unarmed.how_long":   "That app's mail fails on this server until its mailer works.",
	"rule.mailer_unarmed.what_to_do": "Check the server's mailer: its key file, its regions and its log. The mailer runbook's arming step says how.",

	// Approved by Paul's copy review 2026-11-28 (gVisor flagship plan, slice 2.3). So is
	// rules.when.demo_sandbox in alertpages.go.
	"rule.demo_sandbox.title":      "Demo sandbox mismatch",
	"rule.demo_sandbox.what":       "%s can't confirm it runs demos in the intended sandbox. It runs another one, its sandbox is unset or blocked, or its report is missing or out of date.",
	"rule.demo_sandbox.what.none":  "A demo box can't confirm it runs demos in the intended sandbox. It runs another one, its sandbox is unset or blocked, or its report is missing or out of date.",
	"rule.demo_sandbox.how_long":   "Until it is fixed, that box may run demos outside the intended sandbox, or run none.",
	"rule.demo_sandbox.what_to_do": "Read the box's exec-sandbox line in carlos status --layout. Set CARLOS_EXEC_SANDBOX in its host.env to match, or change the intent with carlos system demos sandbox-intent.",

	// Approved copy (Paul, copy review 2026-12-08): docs/superpowers/notes/copy-app-alerts-1.md. Change it there first.
	"rule.copy_unhealthy.title":      "Copies not running",
	"rule.copy_unhealthy.what":       "App copies on %s have stopped running.",
	"rule.copy_unhealthy.what.none":  "App copies have stopped running.",
	"rule.copy_unhealthy.how_long":   "Each app still serves from its other copies, with less room to spare. If those stop too, the app is down.",
	"rule.copy_unhealthy.what_to_do": "Open the app's page to see which copy stopped, then check the box it runs on.",

	"rule.seal_key.title":      "Connector key",
	"rule.seal_key.what":       "Slack and webhook connectors cannot send because the %s cannot open the key that protects their addresses.",
	"rule.seal_key.what.none":  "Slack and webhook connectors cannot send because the key that protects their addresses cannot be opened.",
	"rule.seal_key.how_long":   "Slack and webhook alerts are not sent until it is fixed. Email still works.",
	"rule.seal_key.what_to_do": "Put alert-connectors.key back beside console.db and restart the console. If it is lost, enter each Slack and webhook connector again on the Alerts page.",

	// The job-status note while the seal key cannot be used. The key's own
	// error is a diagnostic and stays in the journal (ruling R-31).
	"jobnote.seal": "Slack and webhook connectors are held.",

	// A failed test send: the sentence, then why in the reason's words.
	"test.failed":             "The test did not get through: %s.",
	"errAlertTestUnconfirmed": "This email address is not confirmed yet. Open the confirm link before testing it.",
	"errAlertTestLimit":       "At most 10 tests per hour for one connector. Try again later.",
	"errAlertTestReentry":     "Enter this connector's URL again before testing it.",

	"sendErr.refused": "The address resolves to a private or reserved network.",
	"sendErr.timeout": "The address did not respond in time.",
	"sendErr.connect": "The connection could not be made.",
	"sendErr.tls":     "The secure connection failed.",
	"sendErr.status":  "The address returned HTTP status %d.",
	"sendErr.invalid": "The stored URL is no longer valid.",
	"sendErr.email":   "Email delivery failed.",

	"hold.needs_reentry": "The connector needs its URL entered again.",
	"hold.suspended":     "The connector is suspended.",
	"hold.unconfirmed":   "The connector is not confirmed.",
	"hold.no_seal_key":   "The connector key is missing.",
	"hold.seal":          "The connector key could not open the stored address.",

	"url.kind":     "Connector kind %q has no URL.",
	"url.parse":    "The URL does not parse.",
	"url.scheme":   "The URL must start with https://.",
	"url.userinfo": "The URL must not include a user name or password.",
	"url.port":     "The URL must use port 443.",
	"url.host":     "The URL has no host.",
	"url.ip":       "The URL must name a host, not an IP address.",
	"url.slack":    "A Slack URL must be on hooks.slack.com.",
}

// alertRuleTitle is rule's display name. A rule this console has no name for
// (a newer box's) keeps its ID, which is honest and never empty. A
// per-subject rule ("restarts@<unit>") is its kind's name with the subject
// after it, so every line that names the rule names the unit too.
func alertRuleTitle(rule string) string {
	kind, subject := metrics.SplitRule(rule)
	t, ok := alertCopy["rule."+kind+".title"]
	switch {
	case !ok:
		return rule
	case subject != "":
		return t + " (" + subject + ")"
	}
	return t
}

// alertHeadline is n's one line. A message with no member to name uses the
// ".none" variant of its headline, which takes the rule alone; every other
// headline takes the rule and the subject.
func alertHeadline(n alertNote) string {
	if n.Kind == alertKindDigest {
		if len(n.Digest) == 1 {
			return fmt.Sprintf(alertCopy["head.digest.one"], n.Subject)
		}
		return fmt.Sprintf(alertCopy["head.digest.many"], len(n.Digest), n.Subject)
	}
	key := "head." + n.Kind
	if _, ok := alertCopy[key]; !ok {
		key = "head.fire"
	}
	// A copy incident is a box's: its headline is the rule's own name on
	// the box, whichever copies it lists (they are under Affected).
	if kind := alertRuleKind(n.Rule); kind == copyUnhealthyKind && copyRuleBox(n.Rule) != "" {
		return fmt.Sprintf(alertCopy[key], alertRuleTitle(kind), copyRuleBox(n.Rule))
	}
	if none, ok := alertCopy[key+".none"]; ok && len(n.Members) == 0 {
		return fmt.Sprintf(none, alertRuleTitle(n.Rule))
	}
	return fmt.Sprintf(alertCopy[key], alertRuleTitle(n.Rule), n.Subject)
}

// alertListsMembers is whether a message lists n's members under
// Affected: when it has more than one, or any at all on a copy incident,
// whose headline names the box and not a copy.
func alertListsMembers(n alertNote) bool {
	return len(n.Members) > 1 || (len(n.Members) > 0 && alertRuleKind(n.Rule) == copyUnhealthyKind)
}

// alertDisplayNote is n as people read it: a copy rule's note names its
// subject and members by label (copyMemberLabel) where it stores their keys.
// Every other note is returned as it is.
func alertDisplayNote(n alertNote) alertNote {
	if alertRuleKind(n.Rule) != copyUnhealthyKind {
		return n
	}
	n.Subject = copyMemberLabel(n.Subject)
	n.Members = copyMemberLabels(n.Rule, n.Members)
	n.Joined = copyMemberLabels(n.Rule, n.Joined)
	return n
}

// alertSlackEscaper escapes what Slack reads as markup: without it a
// subject holding "<!channel>" would ping the whole channel.
var alertSlackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// renderSlack is n as an incoming-webhook body: blocks, with the headline
// as the plain text fallback (spec §5.1).
func renderSlack(n alertNote) []byte {
	esc := alertSlackEscaper.Replace
	head := esc(alertHeadline(n))
	var lines []slackLine
	line := func(label, v string, list bool) {
		if v != "" {
			lines = append(lines, slackLine{text: "*" + esc(alertCopy[label]) + ":* " + esc(v), list: list})
		}
	}
	// An update's what line opens with its joined list: that sentence is a
	// list, and the rest of the line is not.
	if sentence, rest, ok := alertJoinedSentence(n); ok {
		line("label.what", sentence, true)
		if rest != "" {
			lines = append(lines, slackLine{text: esc(rest), cont: true})
		}
	} else {
		line("label.what", n.What, false)
	}
	line("label.how_long", n.HowLong, false)
	line("label.what_to_do", n.WhatToDo, false)
	if alertListsMembers(n) {
		line("label.members", strings.Join(n.Members, ", "), true)
	}
	var links []string
	for _, l := range alertNoteLinks(n) {
		label := l.label
		if label == "link.unsubscribe" {
			label = "footer.unsubscribe.slack"
		}
		links = append(links, "<"+l.url+"|"+esc(alertCopy[label])+">")
	}
	type text struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	type block struct {
		Type     string `json:"type"`
		Text     *text  `json:"text,omitempty"`
		Elements []text `json:"elements,omitempty"`
	}
	blocks := []block{{Type: "section", Text: &text{"mrkdwn", "*" + head + "*"}}}
	room := slackMaxBlocks - 1
	if len(links) > 0 {
		room--
	}
	for _, sec := range slackLayout(lines, slackSectionMax, room) {
		blocks = append(blocks, block{Type: "section", Text: &text{"mrkdwn", sec}})
	}
	if len(links) > 0 {
		blocks = append(blocks, block{Type: "context", Elements: []text{{"mrkdwn", strings.Join(links, "  ·  ")}}})
	}
	b, _ := json.Marshal(struct {
		Text   string  `json:"text"`
		Blocks []block `json:"blocks"`
	}{head, blocks})
	return b
}

// Slack's limits on one message: a section's text is at most 3,000
// characters and a message at most 50 blocks. A section is kept under
// 2,900 bytes, which is never more characters than that.
const (
	slackSectionMax = 2900
	slackMaxBlocks  = 50
)

// slackLine is one escaped line of a Slack message. A list line (an
// Affected list, an update's joined list) may be cut short when the message
// is full; any other may not. A cont line carries on the line before it,
// after a space, when nothing is cut.
type slackLine struct {
	text       string
	list, cont bool
}

// alertJoinedSentence splits an update's what line into the sentence that
// names its joined members and the rest. ok is false for any other note,
// and for one whose what line does not open with that sentence.
func alertJoinedSentence(n alertNote) (sentence, rest string, ok bool) {
	if n.Kind != alertKindUpdate || len(n.Joined) == 0 {
		return "", "", false
	}
	sentence = fmt.Sprintf(alertCopy["update.what"], strings.Join(n.Joined, ", "))
	after, found := strings.CutPrefix(n.What, sentence)
	if !found {
		return "", "", false
	}
	return sentence, strings.TrimPrefix(after, " "), true
}

// slackLayout is lines as at most room section texts of at most limit
// bytes. As a whole message they are packed by slackSections. When that
// takes more than room sections, the lines that are not lists keep every
// section they need, and the lists share what is left, in order, each cut
// after its last piece that fits: what is wrong, how long and what to do
// always survive, and the message's incident link leads to the whole list
// (Astra branch R2 P2-2).
func slackLayout(lines []slackLine, limit, room int) []string {
	var whole []string
	for _, l := range lines {
		if l.cont && len(whole) > 0 {
			whole[len(whole)-1] += " " + l.text
			continue
		}
		whole = append(whole, l.text)
	}
	if out := slackSections(whole, limit); len(out) <= room {
		return out
	}
	pieces := make([][]string, len(lines))
	allow := room
	for i, l := range lines {
		pieces[i] = slackPieces(l.text, limit)
		if !l.list {
			allow -= len(pieces[i])
		}
	}
	// keep is the message with at most allow list pieces, and whether it
	// cut any.
	keep := func(allow int) (out []string, cut bool) {
		var kept []string
		for i, l := range lines {
			p := pieces[i]
			if l.list {
				n := min(len(p), max(allow, 0))
				cut = cut || n < len(p)
				p, allow = p[:n], allow-n
			}
			kept = append(kept, p...)
		}
		return slackSections(kept, limit), cut
	}
	// Short lines share sections, so the lists may have more room than
	// the count above leaves them: take it a piece at a time.
	out, cut := keep(allow)
	for cut {
		more, moreCut := keep(allow + 1)
		if len(more) > room {
			break
		}
		out, cut, allow = more, moreCut, allow+1
	}
	return out[:min(len(out), room)]
}

// slackSections is lines, already escaped, packed into section texts of at
// most limit bytes each. Lines share a section while they fit; a line
// longer than limit carries on over the next sections, broken after a comma
// where it can be (slackPieces).
func slackSections(lines []string, limit int) []string {
	var out []string
	cur := ""
	for _, l := range lines {
		if cur != "" && len(cur)+1+len(l) <= limit {
			cur += "\n" + l
			continue
		}
		if cur != "" {
			out = append(out, cur)
		}
		p := slackPieces(l, limit)
		out = append(out, p[:len(p)-1]...)
		cur = p[len(p)-1]
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// slackPieces is l cut by slackCut into pieces of at most limit bytes.
func slackPieces(l string, limit int) []string {
	var out []string
	for len(l) > limit {
		var piece string
		piece, l = slackCut(l, limit)
		out = append(out, piece)
	}
	return append(out, l)
}

// slackCut splits an escaped line longer than limit into a first piece of
// at most limit bytes and the rest: after the last ", " that fits, else at
// the last space, else at the last character boundary outside an escape
// ("&amp;") that fits.
func slackCut(l string, limit int) (piece, rest string) {
	head := l[:limit+1]
	if i := strings.LastIndex(head, ", "); i > 0 {
		return l[:i+1], l[i+2:]
	}
	if i := strings.LastIndex(head[:limit], " "); i > 0 {
		return l[:i], l[i+1:]
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(l[cut]) {
		cut--
	}
	if amp := strings.LastIndex(l[:cut], "&"); amp > 0 && !strings.Contains(l[amp:cut], ";") && cut-amp < 6 {
		cut = amp
	}
	return l[:cut], l[cut:]
}

type alertLink struct{ label, url string }

// alertNoteLinks is n's links in the order a message shows them, the
// unsubscribe link last.
func alertNoteLinks(n alertNote) []alertLink {
	var out []alertLink
	for _, l := range []alertLink{{"link.confirm", n.ConfirmURL}, {"link.incident", n.IncidentURL},
		{"link.snooze", n.SnoozeURL}, {"link.unsubscribe", n.UnsubscribeURL}} {
		if l.url != "" {
			out = append(out, l)
		}
	}
	return out
}

// renderWebhook is n as the versioned webhook body (spec §5.1, R2 #8). The
// receiver drops a repeat by delivery_id (spec §6.1).
func renderWebhook(n alertNote) []byte {
	members := n.Members
	if members == nil {
		members = []string{}
	}
	b, _ := json.Marshal(struct {
		V           int      `json:"v"`
		DeliveryID  string   `json:"delivery_id"`
		Scope       string   `json:"scope"`
		Rule        string   `json:"rule"`
		Level       string   `json:"level"`
		Kind        string   `json:"kind"`
		Subject     string   `json:"subject"`
		Members     []string `json:"members"`
		What        string   `json:"what"`
		HowLong     string   `json:"how_long"`
		WhatToDo    string   `json:"what_to_do"`
		At          string   `json:"at"`
		IncidentURL string   `json:"incident_url"`
		SnoozeURL   string   `json:"snooze_url"`
	}{1, n.DeliveryID, n.Scope, n.Rule, n.Level, n.Kind, n.Subject, members, n.What, n.HowLong, n.WhatToDo,
		n.At.UTC().Format(time.RFC3339), n.IncidentURL, n.SnoozeURL})
	return b
}

// alertHeaderLine keeps a subject to one line, whatever a rule or subject
// name holds.
var alertHeaderLine = strings.NewReplacer("\r", " ", "\n", " ")

// renderEmail is n as an email. Every alert's body ends with its
// unsubscribe link (spec §5.1); a confirmation, which has none, ends with
// its confirm link.
func renderEmail(n alertNote) (subject, body string) {
	if n.Kind == alertKindDigest {
		return renderDigest(n)
	}
	subject = alertHeaderLine.Replace(fmt.Sprintf(alertCopy["email.subject"], alertHeadline(n)))
	var b strings.Builder
	line := func(label, v string) {
		if v != "" {
			b.WriteString(alertCopy[label] + ": " + v + "\n")
		}
	}
	line("label.what", n.What)
	line("label.how_long", n.HowLong)
	line("label.what_to_do", n.WhatToDo)
	if alertListsMembers(n) {
		b.WriteString("\n")
		line("label.members", strings.Join(n.Members, ", "))
	}
	if links := alertNoteLinks(n); len(links) > 0 {
		b.WriteString("\n")
		for _, l := range links {
			if l.label == "link.unsubscribe" {
				b.WriteString("\n")
			}
			line(l.label, l.url)
		}
	}
	return subject, b.String()
}

// ---- the drain ---------------------------------------------------------------

func (s *Server) alertClockNow() time.Time {
	if s.alertClock != nil {
		return s.alertClock()
	}
	return time.Now()
}

// alertClient is the guarded client (alertdial.go), built on first use.
func (s *Server) alertClient() *http.Client {
	s.alertHTTPOnce.Do(func() {
		if s.alertHTTP == nil {
			s.alertHTTP = newAlertHTTPClient(refusedAddr)
		}
	})
	return s.alertHTTP
}

// alertDrainOutbox sends what is due, at most alertDrainBatch sends a pass
// and for at most alertPassBudget, reading the outbox alertDrainBatch rows
// at a time. Every row it reads leaves the due set (sent, backed off, held,
// deferred or dropped), so rows that cannot go never fill the head of the
// queue in front of one that can.
//
// One failed send per connector a pass: the connector's other due rows are
// deferred to the failed row's retry time unsent, so a dead endpoint costs
// one timeout a pass, not one per row. When ctx ends (the console shutting
// down) the drain stops and returns ctx's error, leaving the row in hand
// due and its connector's health untouched: shutdown is not a connector
// failing. When the budget runs out it stops and leaves the rest due.
func (s *Server) alertDrainOutbox(ctx context.Context) error {
	start := time.Now()
	budget := s.alertPassBudget
	if budget == 0 {
		budget = alertPassBudget
	}
	failed := map[int64]bool{}
	seen := map[int64]bool{}
	sends := 0
	for {
		rows, err := s.store.DueOutbox(s.alertClockNow(), alertDrainBatch)
		if err != nil {
			return err
		}
		fresh := false
		for _, r := range rows {
			if seen[r.ID] {
				continue
			}
			fresh, seen[r.ID] = true, true
			if err := ctx.Err(); err != nil {
				return err
			}
			if sends >= alertDrainBatch || time.Since(start) >= budget {
				return nil
			}
			if failed[r.ConnectorID] {
				continue // deferred with the failure
			}
			out, err := s.drainAlertRow(ctx, r)
			if err != nil {
				return err
			}
			switch out {
			case alertRowFailed:
				failed[r.ConnectorID] = true
				sends++
			case alertRowSent:
				sends++
			}
		}
		// A short read had everything that was due; a read with nothing new
		// is a row that did not leave the due set, which must not spin.
		if len(rows) < alertDrainBatch || !fresh {
			return nil
		}
	}
}

// alertIncidentKinds are the outbox kinds an incident's rule governs: a rule
// that is off sends none of them (ruling R-42).
var alertIncidentKinds = map[string]bool{alertKindFire: true, alertKindClear: true, alertKindUpdate: true, alertKindReminder: true}

// alertRowOutcome is what drainAlertRow did with a row.
type alertRowOutcome int

const (
	alertRowSkipped alertRowOutcome = iota // held, dropped, or not tried
	alertRowSent
	alertRowFailed
)

func (s *Server) drainAlertRow(ctx context.Context, r alertOutboxRow) (alertRowOutcome, error) {
	now := s.alertClockNow()
	c, err := s.store.AlertConnector(r.ConnectorID)
	if errors.Is(err, sql.ErrNoRows) {
		return alertRowSkipped, s.store.DropOutbox(r.ID) // nothing is owed to a deleted connector
	}
	if err != nil {
		return alertRowSkipped, err
	}
	if revoked, err := s.alertOwnerRevoked(c); err != nil || revoked {
		return alertRowSkipped, err // deleted with its rows
	}
	if alertIncidentKinds[r.Kind] && r.IncidentID != 0 {
		// The rule is read again here, not trusted from when the row was
		// queued (ruling R-42): one switched off since sends nothing.
		off, err := s.store.AlertIncidentRuleOff(r.IncidentID)
		if err != nil {
			return alertRowSkipped, err
		}
		if off {
			return alertRowSkipped, s.store.DropOutbox(r.ID)
		}
	}
	if hold := alertWithheld(c, r.Kind); hold != "" {
		return alertRowSkipped, s.holdAlertRows(c, hold, now)
	}
	var n alertNote
	if err := json.Unmarshal(r.Body, &n); err != nil {
		log.Printf("console: alert outbox row %d does not decode, dropping it: %v", r.ID, err)
		return alertRowSkipped, s.store.DropOutbox(r.ID)
	}
	// One scope's alert never reaches another scope's connector, whatever
	// queued it.
	if n.Scope != "" && n.Scope != c.Scope {
		log.Printf("console: alert outbox row %d is for scope %s but connector %d is in %s, dropping it", r.ID, n.Scope, c.ID, c.Scope)
		return alertRowSkipped, s.store.DropOutbox(r.ID)
	}
	n.Kind, n.DeliveryID = r.Kind, r.DeliveryID
	if n.At.IsZero() {
		n.At = now
	}
	if owed, err := s.alertRowOwed(c, r.Kind, &n, now); err != nil {
		return alertRowSkipped, err
	} else if !owed {
		return alertRowSkipped, s.store.DropOutbox(r.ID)
	}
	target, hold, err := s.alertTarget(c)
	if errors.Is(err, sql.ErrNoRows) {
		return alertRowSkipped, s.store.DropOutbox(r.ID) // deleted since it was read
	}
	if err != nil {
		return alertRowSkipped, err
	}
	if hold != "" {
		return alertRowSkipped, s.holdAlertRows(c, hold, now)
	}
	if err := s.addAlertLinks(c, r.IncidentID, &n, now); err != nil {
		return alertRowSkipped, err
	}
	cat, err := s.sendAlertNote(ctx, c, target, n, now)
	if err != nil {
		return alertRowSkipped, err
	}
	sent := cat == ""
	// A send cut short by shutdown is not the connector's failure. One that
	// completed is recorded, even if ctx ended just after.
	if !sent && ctx.Err() != nil {
		return alertRowSkipped, ctx.Err()
	}
	if !sent {
		log.Printf("console: alert %s to %s connector %d not sent: %s", r.Kind, c.Kind, c.ID, cat)
	}
	if err := s.store.FinishOutbox(r.ID, string(cat), sent, now); err != nil {
		return alertRowSkipped, err
	}
	if !sent {
		if err := s.store.DeferConnectorOutbox(c.ID, r.ID); err != nil {
			return alertRowFailed, err
		}
	}
	if sent && r.Kind == "verify" && c.Kind == alertConnectorWebhook && !c.Confirmed {
		if err := s.store.ConfirmAlertConnector(c.ID); err != nil {
			return alertRowSent, err
		}
	}
	out := alertRowSent
	if !sent {
		out = alertRowFailed
	}
	// Health is a confirmed connector's: a connector that never worked is
	// not suspended for failing its confirmation.
	if !c.Confirmed {
		return out, nil
	}
	suspendedNow, err := s.store.SetConnectorHealth(c.ID, sent, now)
	if err != nil {
		return out, err
	}
	if suspendedNow {
		if err := s.tellAlertSuspended(ctx, c, now); err != nil {
			log.Printf("console: alert connector %d suspended, and telling its owners failed: %v", c.ID, err)
		}
	}
	return out, nil
}

// holdAlertRows puts c's due rows that hold applies to aside for
// alertHoldRecheck (ruling R-14): not an attempt, nothing against the
// connector's health. An unconfirmed connector's verify rows are not held,
// nor an unsubscribed one's: its confirm link is its way back (ruling
// R-37).
func (s *Server) holdAlertRows(c alertConnector, hold string, now time.Time) error {
	verifyToo := hold != "unconfirmed" && !(hold == "suspended" && c.Unsubscribed)
	return s.store.HoldConnectorOutbox(c.ID, hold, verifyToo, now.Add(alertHoldRecheck))
}

// alertOwnerRevoked reports whether c is an operator's seeded connector
// whose owner is no longer an operator, deleting it and its queued rows
// when so (Review Focus 4). Their seeded marker goes with it (ruling
// R-26), so an operator granted again is seeded again.
func (s *Server) alertOwnerRevoked(c alertConnector) (bool, error) {
	if c.OwnerAddress == "" {
		return false, nil
	}
	op, err := s.store.IsOperator(c.OwnerAddress)
	if err != nil || op {
		return false, err
	}
	log.Printf("console: %s is no longer an operator, so their alert connector %d is deleted", c.OwnerAddress, c.ID)
	if err := s.store.DeleteRevokedOperatorConnector(c.Scope, c.ID, c.OwnerAddress); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return true, nil
}

// alertWithheld is why a row of kind may not go to c now, "" when it may.
// A withheld row is held (holdAlertRows), never counted as an attempt. A
// connector its recipient unsubscribed is unconfirmed and suspended, and
// takes only a verify row: the confirm link that can turn it back on
// (ruling R-37).
func alertWithheld(c alertConnector, kind string) string {
	switch {
	case c.NeedsReentry:
		return "needs re-entry"
	case c.Unsubscribed && !c.Confirmed && kind == "verify":
		return ""
	case c.Suspended:
		return "suspended"
	case !c.Confirmed && kind != "verify":
		return "unconfirmed"
	}
	return ""
}

// alertTarget is where c sends: its address, or its opened URL. hold says
// why there is none to use (no seal key yet, or one that cannot open it).
// A target the key in use cannot open is marked as needing re-entry there
// and then (ruling R-38): held in silence, it would read as On and fire
// nothing.
func (s *Server) alertTarget(c alertConnector) (target, hold string, err error) {
	sealed, plain, err := s.store.AlertConnectorTarget(c.ID)
	if err != nil {
		return "", "", err
	}
	if c.Kind == alertConnectorEmail {
		return plain, "", nil
	}
	seal := s.alertSeal.Load()
	if seal == nil {
		return "", "no seal key", nil
	}
	p, err := seal.Open(sealed)
	if err != nil {
		if _, err := s.store.MarkConnectorNeedsReentry(c.ID); err != nil {
			return "", "", err
		}
		log.Printf("console: alert connector %d: the seal key cannot open its URL; it needs re-entering", c.ID)
		return "", "seal", nil
	}
	return string(p), "", nil
}

// addAlertLinks mints n's links for this delivery to c. A verify note to an
// unconfirmed connector gets a confirm link and nothing else; a webhook
// gets no unsubscribe link, having nowhere to show it.
func (s *Server) addAlertLinks(c alertConnector, incidentID int64, n *alertNote, now time.Time) error {
	if n.Scope == "" {
		n.Scope = c.Scope
	}
	origin := s.cfg.Origin
	if n.Kind == "verify" && !c.Confirmed {
		if c.Kind == alertConnectorWebhook {
			return nil // a 2xx confirms it
		}
		raw, err := s.store.NewAlertToken(alertToken{Action: alertTokenConfirm, Scope: c.Scope, ConnectorID: c.ID,
			ExpiresAt: now.Add(alertConfirmLinkTTL)})
		if err != nil {
			return err
		}
		n.ConfirmURL = origin + "/alerts/confirm/" + url.PathEscape(raw)
		return nil
	}
	if n.Rule != "" && n.Kind != "verify" {
		raw, err := s.store.NewAlertToken(alertToken{Action: alertTokenSnooze, Scope: n.Scope, Rule: n.Rule,
			Subject: n.Subject, ExpiresAt: now.Add(alertSnoozeLinkTTL)})
		if err != nil {
			return err
		}
		n.SnoozeURL = origin + "/alerts/snooze/" + url.PathEscape(raw)
	}
	if c.Kind != alertConnectorWebhook {
		raw, err := s.store.NewAlertToken(alertToken{Action: alertTokenUnsubscribe, Scope: c.Scope, ConnectorID: c.ID})
		if err != nil {
			return err
		}
		n.UnsubscribeURL = origin + "/alerts/unsubscribe/" + url.PathEscape(raw)
	}
	if incidentID != 0 {
		// The query names the incident, so History shows it however many
		// incidents opened since; the fragment scrolls to it.
		n.IncidentURL = origin + alertIncidentHref(incidentID)
	}
	if n.Kind == alertKindDigest {
		n.IncidentURL = origin + "/fleet/alerts/history"
	}
	for i := range n.Digest {
		it := &n.Digest[i]
		raw, err := s.store.NewAlertToken(alertToken{Action: alertTokenSnooze, Scope: n.Scope, Rule: it.Rule,
			Subject: it.Subject, ExpiresAt: now.Add(alertSnoozeLinkTTL)})
		if err != nil {
			return err
		}
		it.SnoozeURL, it.IncidentURL = origin+"/alerts/snooze/"+url.PathEscape(raw), origin+alertIncidentHref(it.IncidentID)
	}
	return nil
}

// sendAlertNote renders n for c's kind and sends it to target. The sendErr
// is the outcome ("" sent); err is a failure of the console's own, such as
// reading the signing key, which says nothing about the connector. Every
// kind renders the note's display copy (alertDisplayNote), made here, after
// addAlertLinks minted the snooze link from the note's own subject.
func (s *Server) sendAlertNote(ctx context.Context, c alertConnector, target string, n alertNote, now time.Time) (sendErr, error) {
	n = alertDisplayNote(n)
	switch c.Kind {
	case alertConnectorEmail:
		subject, body := renderEmail(n)
		ectx, cancel := context.WithTimeout(ctx, alertEmailTimeout)
		defer cancel()
		if _, err := s.deliver(ectx, target, subject, body, alertKeymailShare); err != nil {
			return "email", nil // deliver logged why
		}
		return "", nil
	case alertConnectorSlack:
		return postAlert(ctx, s.alertClient(), c.Kind, target, renderSlack(n), nil), nil
	case alertConnectorWebhook:
		key, err := s.store.AlertSigningKey()
		if err != nil {
			return "", err
		}
		body := renderWebhook(n)
		return postAlert(ctx, s.alertClient(), c.Kind, target, body,
			map[string]string{"Carlos-Signature": signAlert(key, now, body)}), nil
	}
	return "invalid", nil
}

func alertConnectorLabel(c alertConnector) string {
	label := c.Name
	if label == "" {
		label = c.Kind
	}
	if c.TargetHint != "" {
		label += " (" + c.TargetHint + ")"
	}
	return label
}

// tellAlertSuspended tells c's scope, once, that c was suspended (spec
// §5.3): one suspended row to each of the scope's other connectors that can
// take it, or, when there are none, an email straight to the scope's
// owners.
func (s *Server) tellAlertSuspended(ctx context.Context, c alertConnector, now time.Time) error {
	label := alertConnectorLabel(c)
	n := alertNote{Scope: c.Scope, Level: alerting.LevelWarning, Kind: "suspended", Subject: label,
		What:     fmt.Sprintf(alertCopy["suspended.what"], label),
		HowLong:  alertCopy["suspended.how_long"],
		WhatToDo: alertCopy["suspended.what_to_do"],
		At:       now}
	body, err := json.Marshal(n)
	if err != nil {
		return err
	}
	others, err := s.store.AlertConnectors(c.Scope)
	if err != nil {
		return err
	}
	var rows []alertOutboxRow
	for _, o := range others {
		if o.ID != c.ID && alertWithheld(o, n.Kind) == "" {
			rows = append(rows, alertOutboxRow{ConnectorID: o.ID, Kind: n.Kind, Body: body, NextAt: now})
		}
	}
	if len(rows) > 0 {
		return s.store.CommitAlertStep(nil, nil, rows)
	}
	owners, err := s.alertScopeOwners(c.Scope)
	if err != nil {
		return err
	}
	if len(owners) == 0 {
		log.Printf("console: alert connector %d in %s suspended, and there is no other connector and no owner to tell", c.ID, c.Scope)
	}
	subject, text := renderEmail(n)
	for _, addr := range owners {
		ectx, cancel := context.WithTimeout(ctx, alertEmailTimeout)
		_, err := s.deliver(ectx, addr, subject, text, alertKeymailShare)
		cancel()
		if err != nil {
			log.Printf("console: alert connector %d suspended; telling %s failed", c.ID, addr)
		}
	}
	return nil
}

// alertScopeOwners is who owns scope: the operators for the fleet, the
// owners of the account otherwise.
func (s *Server) alertScopeOwners(scope string) ([]string, error) {
	if scope == "fleet" {
		return s.store.Operators()
	}
	sqid, ok := strings.CutPrefix(scope, "account:")
	if !ok {
		return nil, fmt.Errorf("alert scope %q has no owners", scope)
	}
	acct, err := s.store.AccountBySqid(sqid)
	if err != nil || acct == nil {
		return nil, err
	}
	members, err := s.store.Members(acct.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range members {
		if m.Role == RoleOwner {
			out = append(out, m.Name) // Members puts the address in Name
		}
	}
	return out, nil
}

// ---- test sends --------------------------------------------------------------

var (
	errAlertTestUnconfirmed = errors.New(alertCopy["errAlertTestUnconfirmed"])
	errAlertTestLimit       = errors.New(alertCopy["errAlertTestLimit"])
	errAlertTestReentry     = errors.New(alertCopy["errAlertTestReentry"])
)

// alertTestFailed is the error of a test that did not get through. why is a
// send category (sendErr) or a hold reason (alertWithheld, alertTarget); the
// stored values stay short codes, and the words are made here.
func alertTestFailed(why string) error { return alertTestFailure{why} }

// alertTestFailure is a test that did not get through, keeping why so a
// page can put the reason in a sentence of its own.
type alertTestFailure struct{ why string }

func (f alertTestFailure) Error() string { return fmt.Sprintf(alertCopy["test.failed"], f.Reason()) }

// Reason is why in the approved words, as it reads after a colon or inside
// brackets: lower case first, no full stop (ruling R-33).
func (f alertTestFailure) Reason() string {
	r := strings.TrimSuffix(alertWhyText(f.why), ".")
	if r == "" {
		return r
	}
	c, size := utf8.DecodeRuneInString(r)
	return string(unicode.ToLower(c)) + r[size:]
}

// alertHoldKeys maps a hold reason (alertWithheld, alertTarget) to its copy.
var alertHoldKeys = map[string]string{
	"needs re-entry": "hold.needs_reentry",
	"suspended":      "hold.suspended",
	"unconfirmed":    "hold.unconfirmed",
	"no seal key":    "hold.no_seal_key",
	"seal":           "hold.seal",
}

// alertWhyText is the approved words for a send category or hold reason. A
// code with none (a sender the deck has no row for) is shown as it is.
func alertWhyText(code string) string {
	if status, ok := strings.CutPrefix(code, "status "); ok {
		if n, err := strconv.Atoi(status); err == nil {
			return fmt.Sprintf(alertCopy["sendErr.status"], n)
		}
	}
	if key, ok := alertHoldKeys[code]; ok {
		return alertCopy[key]
	}
	if s, ok := alertCopy["sendErr."+code]; ok {
		return s
	}
	return code
}

// sendTestAlert sends connector id in scope a test now, outside the
// outbox. An unconfirmed email is refused: its confirmation is its only
// message (spec §5.3). An unconfirmed Slack's test carries a one-use
// confirm link; an unconfirmed webhook is confirmed by a 2xx answer. A test
// that gets through also lifts a suspension for failing (ruling R-11), but
// never an unsubscribe (ruling R-37): an unsubscribed connector is
// unconfirmed, so an email is refused, and a Slack channel's test carries
// the confirm link that alone turns it back on. sql.ErrNoRows: no such
// connector in scope.
func (s *Server) sendTestAlert(ctx context.Context, scope string, id int64) error {
	now := s.alertClockNow()
	c, err := s.store.AlertConnector(id)
	if err != nil {
		return err
	}
	// Scope first: a request from another scope must not get as far as
	// deleting anything.
	if c.Scope != scope {
		return sql.ErrNoRows
	}
	if revoked, err := s.alertOwnerRevoked(c); err != nil {
		return err
	} else if revoked {
		return sql.ErrNoRows
	}
	if c.Kind == alertConnectorEmail && !c.Confirmed {
		return errAlertTestUnconfirmed
	}
	if c.NeedsReentry {
		return errAlertTestReentry
	}
	if !s.alertTests.take(c.ID, now) {
		return errAlertTestLimit
	}
	target, hold, err := s.alertTarget(c)
	if err != nil {
		return err
	}
	if hold != "" {
		return alertTestFailed(hold)
	}
	n := alertTestNote(c, s.consoleName(), now)
	if n.DeliveryID, err = newAlertDeliveryID(); err != nil {
		return err
	}
	if err := s.addAlertLinks(c, 0, &n, now); err != nil {
		return err
	}
	cat, err := s.sendAlertNote(ctx, c, target, n, now)
	if err != nil {
		return err
	}
	if cat != "" {
		return alertTestFailed(string(cat))
	}
	if c.Kind == alertConnectorWebhook && !c.Confirmed {
		if err := s.store.ConfirmAlertConnector(c.ID); err != nil {
			return err
		}
	}
	return s.store.ResumeAlertConnector(c.ID)
}

// alertTestNote is the test message for c. Like every message it says what
// is wrong (nothing), how long you have and what to do.
func alertTestNote(c alertConnector, console string, now time.Time) alertNote {
	n := alertNote{Scope: c.Scope, Level: alerting.LevelWarning, Kind: "verify", Subject: alertConnectorLabel(c),
		What:     fmt.Sprintf(alertCopy["test.what"], console),
		HowLong:  alertCopy["test.how_long"],
		WhatToDo: alertCopy["test.what_to_do"],
		At:       now}
	switch {
	case c.Confirmed:
	case c.Kind == alertConnectorWebhook:
		n.WhatToDo = alertCopy["test.what_to_do.webhook"]
	default:
		n.HowLong, n.WhatToDo = alertCopy["test.how_long.confirm"], alertCopy["test.what_to_do.confirm"]
	}
	return n
}

// newAlertDeliveryID is a fresh delivery id, as insertAlertOutbox mints.
func newAlertDeliveryID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// alertTestWindow is each connector's test sends in the last hour. In
// memory, like the other send limits (emailsignin_limits.go): a restart
// forgets it.
type alertTestWindow struct {
	mu   sync.Mutex
	sent map[int64][]time.Time
}

// take records a test for connector id at now and reports true, or reports
// false without recording when id already has alertTestsPerHour in the hour
// before now.
func (w *alertTestWindow) take(id int64, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	cutoff := now.Add(-time.Hour)
	kept := w.sent[id][:0]
	for _, t := range w.sent[id] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= alertTestsPerHour {
		w.sent[id] = kept
		return false
	}
	if w.sent == nil {
		w.sent = map[int64][]time.Time{}
	}
	w.sent[id] = append(kept, now)
	return true
}
