package console

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every rule the console knows, one per-subject rule as a box reports it,
// and one rule it does not know (a newer box's).
func alertCopyRules() []string {
	return append(slices.Sorted(maps.Keys(alertRuleLevels)), "restarts@carlos-litestream.service", "rule_from_a_newer_box")
}

// noFormatDebris fails on what a mismatched Sprintf leaves in text a person
// reads, and on a verb that was never filled.
func noFormatDebris(t *testing.T, what, text string) {
	t.Helper()
	for _, bad := range []string{"%!", "%[", "%s", "%d", "%q", "%v", "MISSING", "EXTRA"} {
		if strings.Contains(text, bad) {
			t.Errorf("%s has %q in it: %s", what, bad, text)
		}
	}
}

// TestAlertEmitNoteHasNoFormatErrors renders every message the engine can
// emit, for every rule and kind, named and subjectless, through every
// renderer. A string given arguments it has no verb for, or too few, shows
// up as "%!(EXTRA" or "%!s(MISSING)" in what a person reads.
func TestAlertEmitNoteHasNoFormatErrors(t *testing.T) {
	now := alertT0.Add(72 * time.Hour)
	sig := newAlertSignals()
	for _, rule := range alertCopyRules() {
		for _, box := range []string{"box-1", "box-2"} {
			sig.add(alertSignal{Key: alertKey{alertScopeFleet, rule, box}, Level: alertRuleLevel(rule), Firing: true, Value: 3, At: now})
		}
	}
	kinds := []struct {
		kind    string
		closeAs string
		flap    bool
	}{
		{kind: alertKindFire}, {kind: alertKindUpdate}, {kind: alertKindReminder},
		{kind: alertKindClear, closeAs: alertCloseCleared},
		{kind: alertKindClear, closeAs: alertCloseGone},
		{kind: alertKindClear, closeAs: alertCloseCleared, flap: true},
	}
	// The copy rule's members are keys (account/app/host), which every
	// sender shows as labels (alertDisplayNote).
	copyRule, copyKeys := copyUnhealthyKind+"@r10r/b1", []string{"tst/shop/shop.example.com", "tst/blog/blog.example.com"}
	for _, rule := range append(alertCopyRules(), copyRule) {
		subjects := [][]string{nil, {"box-1"}, {"box-1", "box-2"}}
		if rule == copyRule {
			subjects = [][]string{nil, copyKeys[:1], copyKeys}
		}
		for _, k := range kinds {
			for _, members := range subjects {
				name := rule + "/" + k.kind + "/" + k.closeAs + "/" + strings.Join(members, ",")
				in := alertIncident{Scope: alertScopeFleet, Rule: rule, Level: alertRuleLevel(rule), Members: members,
					OpenedAt: now.Add(-50 * time.Hour), CloseReason: k.closeAs, Flapping: k.flap}
				n := alertDisplayNote(alertEmitNote(alertEmit{Incident: in, Kind: k.kind, Joined: members}, sig, now))
				for field, text := range map[string]string{"what": n.What, "how_long": n.HowLong, "what_to_do": n.WhatToDo,
					"headline": alertHeadline(n), "subject": n.Subject} {
					if text == "" {
						t.Errorf("%s: %s is empty", name, field)
					}
					noFormatDebris(t, name+" "+field, text)
				}
				subject, body := renderEmail(n)
				noFormatDebris(t, name+" email subject", subject)
				noFormatDebris(t, name+" email body", body)
				noFormatDebris(t, name+" slack", string(renderSlack(n)))
				noFormatDebris(t, name+" webhook", string(renderWebhook(n)))
				if rule == copyRule {
					for _, key := range copyKeys {
						for _, text := range []string{subject, body, string(renderSlack(n)), string(renderWebhook(n))} {
							if strings.Contains(text, key) {
								t.Errorf("%s shows the key %s: %s", name, key, text)
							}
						}
					}
				}
			}
		}
	}
	// The notes that are not the engine's: a test, a confirmation and the
	// suspended notice.
	for _, c := range []alertConnector{
		{Kind: alertConnectorSlack, Name: "ops", Confirmed: true}, {Kind: alertConnectorSlack, Name: "ops"},
		{Kind: alertConnectorEmail, Name: "me"}, {Kind: alertConnectorWebhook, Name: "hook"},
	} {
		n := alertTestNote(c, "console", now)
		noFormatDebris(t, "test note headline", alertHeadline(n))
		noFormatDebris(t, "test note what", n.What)
		subject, body := renderEmail(n)
		noFormatDebris(t, "test note email subject", subject)
		noFormatDebris(t, "test note email", body)
	}
	for _, key := range slices.Sorted(maps.Keys(alertCopy)) {
		switch key {
		case "suspended.what", "test.what", "update.what", "reminder.what", "digest.what", "digest.state", "test.failed", "sendErr.status", "url.kind":
		default:
			if strings.Contains(alertCopy[key], "%") && !strings.HasPrefix(key, "head.") && !strings.HasPrefix(key, "clear.what") &&
				!strings.HasPrefix(key, "rule.") && key != "what.value" && key != "email.subject" {
				t.Errorf("copy %q has a verb no caller fills: %s", key, alertCopy[key])
			}
		}
	}
}

// A message with every member snoozed names no subject and no fleet.
// A copy rule with no box in its name clears by its members' labels,
// never their raw keys.
func TestAlertEmitNoteCopyClearNamesLabels(t *testing.T) {
	keys := []string{"tst/shop/shop.example.com", "tst/blog/blog.example.com"}
	in := alertIncident{Scope: alertScopeFleet, Rule: copyUnhealthyKind, Level: alertRuleLevel(copyUnhealthyKind), Members: keys, CloseReason: alertCloseCleared}
	n := alertEmitNote(alertEmit{Incident: in, Kind: alertKindClear}, newAlertSignals(), alertT0)
	for _, k := range keys {
		if strings.Contains(n.What, k) {
			t.Errorf("clear line names the key %q: %q", k, n.What)
		}
	}
	if !strings.Contains(n.What, "tst/shop (shop.example.com), tst/blog (blog.example.com)") {
		t.Errorf("clear line = %q, want the members' labels", n.What)
	}
	if !slices.Equal(n.Members, keys) {
		t.Errorf("Members = %v, want the keys kept", n.Members)
	}
}

func TestAlertEmitNoteWithoutMembersNamesNoSubject(t *testing.T) {
	now := alertT0
	for _, rule := range alertCopyRules() {
		for _, kind := range []string{alertKindFire, alertKindUpdate, alertKindReminder, alertKindClear} {
			in := alertIncident{Scope: alertScopeFleet, Rule: rule, Level: alertRuleLevel(rule), OpenedAt: now.Add(-48 * time.Hour)}
			n := alertEmitNote(alertEmit{Incident: in, Kind: kind}, newAlertSignals(), now)
			for field, text := range map[string]string{"what": n.What, "headline": alertHeadline(n)} {
				if strings.Contains(text, "the fleet") || strings.Contains(text, " on .") || strings.HasSuffix(text, " on ") {
					t.Errorf("%s/%s %s names no one but reads %q", rule, kind, field, text)
				}
			}
		}
	}
	in := alertIncident{Scope: alertScopeFleet, Rule: "disk", Level: "incident", CloseReason: alertCloseCleared}
	n := alertEmitNote(alertEmit{Incident: in, Kind: alertKindClear}, newAlertSignals(), now)
	if n.What != "Disk nearly full has cleared." || alertHeadline(n) != "Cleared: Disk nearly full" {
		t.Errorf("subjectless clear = %q / %q", n.What, alertHeadline(n))
	}
	in.Rule = "mem"
	n = alertEmitNote(alertEmit{Incident: in, Kind: alertKindFire}, newAlertSignals(), now)
	if n.What != "Memory is running high." || alertHeadline(n) != "High memory use" {
		t.Errorf("subjectless fire = %q / %q", n.What, alertHeadline(n))
	}
}

// A rule's display name opens a sentence in capitals and sits inside one in
// lower case; a box name is never changed (ruling R-32).
func TestAlertRuleNameCaseByPosition(t *testing.T) {
	now := alertT0
	for _, c := range []struct {
		rule, box, gone, wantWhat string
		members                   []string
	}{
		{"box_silent", "Box-9", alertCloseGone, "No further reports of box silent on Box-9.", []string{"Box-9"}},
		{"cpu", "box-1", alertCloseGone, "No further reports of high CPU use on box-1.", []string{"box-1"}},
		{"cpu", "", alertCloseGone, "No further reports of high CPU use.", nil},
		{"disk", "Box-9", alertCloseCleared, "Disk nearly full has cleared on Box-9.", []string{"Box-9"}},
		{"disk", "", alertCloseCleared, "Disk nearly full has cleared.", nil},
		{"rule_from_a_newer_box", "box-1", alertCloseGone, "No further reports of rule_from_a_newer_box on box-1.", []string{"box-1"}},
	} {
		in := alertIncident{Scope: alertScopeFleet, Rule: c.rule, Level: "incident", Members: c.members, CloseReason: c.gone}
		if n := alertEmitNote(alertEmit{Incident: in, Kind: alertKindClear}, newAlertSignals(), now); n.What != c.wantWhat {
			t.Errorf("%s/%s/%s: what = %q, want %q", c.rule, c.box, c.gone, n.What, c.wantWhat)
		}
	}
	// A headline puts the name after a label or first, so it keeps its capital.
	n := alertNote{Kind: alertKindClear, Rule: "box_silent", Subject: "box-9", Members: []string{"box-9"}}
	if got := alertHeadline(n); got != "Cleared: Box silent on box-9" {
		t.Errorf("headline = %q", got)
	}
}

// A reminder says how long the incident has been open, in whole days.
func TestAlertReminderSaysHowLong(t *testing.T) {
	now := alertT0.Add(60 * time.Hour)
	in := alertIncident{Scope: alertScopeFleet, Rule: "disk", Level: "incident", Members: []string{"box-1"}, OpenedAt: alertT0}
	n := alertEmitNote(alertEmit{Incident: in, Kind: alertKindReminder}, newAlertSignals(), now)
	if want := "This has been open for 2 days. The disk on box-1 is nearly full."; n.What != want {
		t.Errorf("reminder what = %q, want %q", n.What, want)
	}
	if got := alertHeadline(n); got != "Still open: Disk nearly full on box-1" {
		t.Errorf("reminder headline = %q", got)
	}
	for d, want := range map[time.Duration]string{23 * time.Hour: "23 hours", 24 * time.Hour: "1 day", 49 * time.Hour: "2 days", 10 * time.Minute: "1 hour"} {
		if got := alertAge(d); got != want {
			t.Errorf("alertAge(%v) = %q, want %q", d, got, want)
		}
	}
}

// The footer of a Slack message names the channel; an email's names the
// connector.
func TestAlertUnsubscribeFooterByKind(t *testing.T) {
	n := alertNote{Kind: alertKindFire, Rule: "disk", Subject: "box-1", Members: []string{"box-1"}, What: "w",
		UnsubscribeURL: "https://example.com/u"}
	if got := string(renderSlack(n)); !strings.Contains(got, "Stop alerts to this channel") {
		t.Errorf("Slack footer: %s", got)
	}
	if _, body := renderEmail(n); !strings.Contains(body, "Stop all alerts to this connector: https://example.com/u") {
		t.Errorf("email footer: %s", body)
	}
}

// A failed test is told in the approved words, whatever the code stored,
// the reason after the colon in lower case (ruling R-33).
func TestAlertTestFailedWords(t *testing.T) {
	for code, want := range map[string]string{
		"refused":        "The test did not get through: the address resolves to a private or reserved network.",
		"timeout":        "The test did not get through: the address did not respond in time.",
		"connect":        "The test did not get through: the connection could not be made.",
		"tls":            "The test did not get through: the secure connection failed.",
		"status 503":     "The test did not get through: the address returned HTTP status 503.",
		"invalid":        "The test did not get through: the stored URL is no longer valid.",
		"needs re-entry": "The test did not get through: the connector needs its URL entered again.",
		"suspended":      "The test did not get through: the connector is suspended.",
		"unconfirmed":    "The test did not get through: the connector is not confirmed.",
		"no seal key":    "The test did not get through: the connector key is missing.",
		"seal":           "The test did not get through: the connector key could not open the stored address.",
		"email":          "The test did not get through: email delivery failed.",
	} {
		if got := alertTestFailed(code).Error(); got != want {
			t.Errorf("alertTestFailed(%q) = %q, want %q", code, got, want)
		}
	}
	for _, err := range []error{errAlertTestUnconfirmed, errAlertTestLimit, errAlertTestReentry} {
		if strings.Contains(err.Error(), "alert test:") || errors.Unwrap(err) != nil {
			t.Errorf("%q still carries its internal prefix", err)
		}
	}
}

// The URL errors name the rule broken, in the approved words, with no
// internal prefix.
func TestValidConnectorURLWords(t *testing.T) {
	for _, c := range []struct{ kind, raw, want string }{
		{alertConnectorEmail, "https://x.example/", `Connector kind "email" has no URL.`},
		{alertConnectorWebhook, "http://[::1", "The URL does not parse."},
		{alertConnectorWebhook, "http://example.com/", "The URL must start with https://."},
		{alertConnectorWebhook, "https://u:p@example.com/", "The URL must not include a user name or password."},
		{alertConnectorWebhook, "https://example.com:8443/", "The URL must use port 443."},
		{alertConnectorWebhook, "https:///path", "The URL has no host."},
		{alertConnectorWebhook, "https://10.0.0.1/", "The URL must name a host, not an IP address."},
		{alertConnectorSlack, "https://example.com/x", "A Slack URL must be on hooks.slack.com."},
	} {
		_, err := validConnectorURL(c.kind, c.raw)
		if err == nil || err.Error() != c.want {
			t.Errorf("validConnectorURL(%s, %s) = %v, want %q", c.kind, c.raw, err, c.want)
		}
	}
}
