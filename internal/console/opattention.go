package console

import (
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/status"
)

// The dashboard callout's alert items (operator dashboard release 1, Task
// 2): one item per open incident, in the rule's own words. The strings are
// the approved deck's dash.alert.* entries
// (docs/superpowers/plans/2026-12-12-operator-dashboard-r1-copy.json).
const (
	// dash.alert.since: after an alert's title; %s is the age, as the operator pages write it ("5m ago").
	dashAlertSince = "started %s"
	// dash.alert.more: after the first three affected boxes, hosts or copies.
	dashAlertMore = "and %d more"
	// dash.alert.reason: restore test not running; %s is the reason's approved label (alerting.VerifyReasons).
	dashAlertReason = "Reason: %s."
	// dash.alert.account: in the Affected list; %s is the account name.
	dashAlertAccount = "account %s"
	// dash.alert.app: in the Affected list; %s is the app name.
	dashAlertApp = "app %s"
)

// The callout's unchecked-check words (deck dash.unchecked.*).
const (
	// dash.unchecked.one: callout heading when the only items are checks that could not run.
	dashUncheckedOne = "Nothing wrong found, but 1 check couldn't run"
	// dash.unchecked.many: as above, two or more; %d is the count.
	dashUncheckedMany = "Nothing wrong found, but %d checks couldn't run"
	// dash.unchecked.alerts: callout item.
	dashUncheckedAlerts = "The alert checks haven't run since the console started."
	// dash.unchecked.store: callout item, store operators only.
	dashUncheckedStore = "Could not read the storage queue."
)

// dashAlertShown is how many affected members an item names.
const dashAlertShown = 3

// attentionRef is one name in an item's Affected list; an empty Href is
// plain text.
type attentionRef struct{ Label, Href string }

// attentionAlert is one open incident as the callout shows it.
type attentionAlert struct {
	IncidentID   int64
	Title        string // alertRuleTitle(rule)
	Since        string // dashAlertSince, filled
	Affected     []attentionRef
	More         string // dashAlertMore, filled; "" when none
	Reason       string // dashAlertReason, filled; verify_unverified only
	WhatToDo     string // the rule's what_to_do; "" for a rule this console has no words for
	IncidentHref string
	BackupsHref  string // the restore-test rules only
}

// alertIncidentHref is where one incident is read on the history page.
func alertIncidentHref(id int64) string {
	return fmt.Sprintf("/fleet/alerts/history?incident=%d#incident-%d", id, id)
}

// alertBoxMember is whether the members of rule's incidents are boxes.
func alertBoxMember(rule string) bool {
	switch alertRuleKind(rule) {
	case "box_silent", "alert_delivery_broken", "mailer_unarmed", demoSandboxRule:
		return true
	default:
		return alertBoxRule(rule)
	}
}

// alertsNotSaid is alerts without the members the callout already has an
// item of its own for, about the same thing: a box_silent member whose row
// in boxes is Silent, and a service_down member f lists as down
// (attentionItems). The rest stay. The engine judges both by its own rule
// and reading (box_silent's threshold is an operator's setting), so it can
// hold open what the callout does not see.
func alertsNotSaid(alerts []FiringAlert, boxes []dashBox, f *status.Fleet) []FiringAlert {
	return slices.DeleteFunc(slices.Clone(alerts), func(a FiringAlert) bool {
		switch alertRuleKind(a.Rule) {
		case "box_silent":
			return slices.ContainsFunc(boxes, func(b dashBox) bool { return b.Label == a.Box && b.Silent() })
		case "service_down":
			return slices.Contains(dashDownServices(f), a.Box)
		}
		return false
	})
}

// alertVerifyRule is whether rule is one of the restore test's.
func alertVerifyRule(rule string) bool { return strings.HasPrefix(alertRuleKind(rule), "verify_") }

// alertHostRule is whether rule's subject is an instance's host.
func alertHostRule(rule string) bool {
	return alertVerifyRule(rule) || alertRuleKind(rule) == metrics.CrashCopyRule
}

// alertAttentionItems is one item per open incident in alerts, in incident
// order. A box in boxes (the Boxes rows) links to its row; any other is
// plain text. The restore-test rules name their subject host in the rule
// (verify_failed@<app>.<sqid>.<apps domain>), which stands for the box in
// the Affected list as the account and the app; an account that is not
// found leaves that name out, and a rule with no host, or one that does not
// read that way, names the box.
func (s *Server) alertAttentionItems(alerts []FiringAlert, boxes []dashBox, now time.Time) []attentionItem {
	var order []int64
	groups := map[int64][]FiringAlert{}
	for _, a := range alerts {
		if _, ok := groups[a.IncidentID]; !ok {
			order = append(order, a.IncidentID)
		}
		groups[a.IncidentID] = append(groups[a.IncidentID], a)
	}
	slices.Sort(order)
	items := make([]attentionItem, 0, len(order))
	for _, id := range order {
		items = append(items, attentionItem{Alert: s.alertAttention(groups[id], boxes, now)})
	}
	return items
}

func (s *Server) alertAttention(group []FiringAlert, boxes []dashBox, now time.Time) *attentionAlert {
	rule, since := group[0].Rule, group[0].Since
	members := make([]string, 0, len(group))
	for _, a := range group {
		if a.Since.Before(since) {
			since = a.Since
		}
		members = append(members, a.Box)
	}
	sort.Strings(members)
	out := &attentionAlert{
		IncidentID:   group[0].IncidentID,
		Title:        alertRuleTitle(rule),
		Since:        fmt.Sprintf(dashAlertSince, humanAge(now.Sub(since))+" ago"),
		IncidentHref: alertIncidentHref(group[0].IncidentID),
	}
	if _, ok := alertCopy["rule."+alertRuleKind(rule)+".what_to_do"]; ok {
		out.WhatToDo = alertRuleCopy(rule, "what_to_do")
	}
	var refs []attentionRef
	if alertHostRule(rule) {
		refs = s.verifyRefs(rule)
	}
	if alertVerifyRule(rule) {
		out.BackupsHref = "/fleet/backups"
		if alertRuleKind(rule) == "verify_unverified" {
			for _, a := range group {
				if !a.HasValue {
					continue
				}
				if label, ok := alerting.VerifyReasonLabel(a.Value); ok {
					out.Reason = fmt.Sprintf(dashAlertReason, label)
				}
				break
			}
		}
	}
	if len(refs) == 0 {
		for _, label := range copyMemberLabels(rule, members) {
			ref := attentionRef{Label: label}
			if alertBoxMember(rule) && slices.ContainsFunc(boxes, func(b dashBox) bool { return b.Label == label }) {
				ref.Href = "/fleet/boxes#box-" + label
			}
			refs = append(refs, ref)
		}
	}
	if len(refs) > dashAlertShown {
		out.More = fmt.Sprintf(dashAlertMore, len(refs)-dashAlertShown)
		refs = refs[:dashAlertShown]
	}
	out.Affected = refs
	return out
}

// verifyHost is the app and the account sqid a restore-test rule's subject
// host names: <app>.<sqid>.<apps domain>. ok is false for a rule with no
// host, or one whose host does not read that way.
func (s *Server) verifyHost(rule string) (app, sqid string, ok bool) {
	_, host := metrics.SplitRule(rule)
	domain := strings.TrimSpace(s.cfg.AppsDomain)
	rest, ok := strings.CutSuffix(host, "."+domain)
	if !ok || domain == "" {
		return "", "", false
	}
	app, _, _ = strings.Cut(rest, ".")
	sqid = rest[strings.LastIndex(rest, ".")+1:]
	if app == "" || sqid == "" || app == rest {
		return "", "", false
	}
	return app, sqid, true
}

// verifyRefs is the account and the app a restore-test rule's subject host
// names (verifyHost).
func (s *Server) verifyRefs(rule string) []attentionRef {
	app, sqid, ok := s.verifyHost(rule)
	if !ok {
		return nil
	}
	var refs []attentionRef
	acct, err := s.store.OperatorAccountBySqid(sqid)
	if err != nil {
		log.Printf("console: dashboard alert account %q: %v", sqid, err)
	} else if acct != nil {
		refs = append(refs, attentionRef{Label: fmt.Sprintf(dashAlertAccount, acct.Name), Href: opAccountHref(acct.Sqid)})
	}
	return append(refs, attentionRef{Label: fmt.Sprintf(dashAlertApp, app), Href: opAppHref(sqid, app)})
}
