package console

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/alerting"
)

// The alert engine (fleet alerts spec §4, §6): one pass a minute, as the
// alert watcher it replaces ran. A pass reads the signals (alertsignals.go),
// steps the incidents through the noise rules (alertengine.go), commits each
// change with the messages it owes in one transaction (alertstore.go), then
// drains the outbox (alertnotify.go). It also feeds the dashboard's view of
// what is firing, and writes the beat the console box's agent watches
// (spec §8).
//
// The first pass of a process opens the connector seal, tries it on every
// sealed target and marks the ones it cannot open (ruling R-38), and, once
// per database, migrates the watcher's delivery history (alert_seen) so nobody
// is told twice, or not told a clear they are owed. Every pass seeds each
// operator not yet seeded an email connector, so an operator made later is
// reached within a minute (ruling R-20); each address is seeded once ever,
// so one whose connector was deleted does not get it back (ruling R-24).
//
// One console per deployment runs it (spec §5.2): on a host-claim console,
// which may be one of several, the worker is off. It says so in the log and
// returns before any read or write, so the job drops off the operator
// pages' list, as the other workers that are off there do.
//
// The watcher's per-recipient keymail helpers stay in alertwatch.go.

const (
	// alertEngineInterval is the pass cadence.
	alertEngineInterval = time.Minute
	// alertHeartbeatEvery is how many passes apart the heartbeat signals are
	// read: every 5 minutes, as the boxes write them (spec §9). After a run
	// with a failed read they are read on every pass until all of them read
	// (alertEngineState.heartbeatOwed).
	alertHeartbeatEvery = 5
	// alertUnreachableEvery is how often operators no connector reaches are
	// named in the job status (Review Focus 4).
	alertUnreachableEvery = 24 * time.Hour
	// alertSealSubject is seal_key's one subject.
	alertSealSubject = "console"
)

// alertPrefix is the bucket prefix the agent publishes AlertState under
// (metrics.AlertKey).
const alertPrefix = "alerts/boxes/"

// errAlertEngineRefused is what a pass answers on a host-claim console. The
// worker never runs one there; this guards a pass called some other way.
var errAlertEngineRefused = errors.New("refused: host-claim console")

// alertEngineState is what the engine keeps between passes, in memory: a
// restart starts it afresh, and the database carries everything that must
// survive one.
type alertEngineState struct {
	reads engineReads
	// started is set once the first-run work (seal, seeding, cutover) is
	// done; passes counts passes since, for the heartbeat cadence.
	started bool
	passes  int
	// heartbeatOwed is set when the last heartbeat run had a failed read: the
	// next pass runs it again, whatever the cadence, so the job stays failed
	// until every source reads.
	heartbeatOwed bool
	// sealErr is why the seal key could not be used, for every pass after.
	// sealChecked is set once every sealed target has been tried with the
	// key in use (ruling R-38).
	sealErr     error
	sealChecked bool
	// since is each box rule firing on the dashboard, since when.
	since map[alertKey]time.Time
	// unreachableAt is when operators were last checked for a usable
	// connector, and unreachable who that check found none reaches.
	unreachableAt time.Time
	unreachable   []string
}

// StartAlertEngine runs alertEnginePass now and then every minute until ctx
// is done. Started from cmd/console's serve(), never from NewServer, so no
// test server grows a goroutine or sends anything. On a host-claim console
// it is off: it logs that and returns without a run.
func (s *Server) StartAlertEngine(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Printf("console: alert engine: off on a host-claim console; one console per deployment runs it (fleet alerts spec §5.2)")
		return
	}
	t := time.NewTicker(alertEngineInterval)
	defer t.Stop()
	for {
		if err := s.jobs.Run(ctx, "StartAlertEngine", s.alertEnginePass); err != nil {
			log.Printf("console: alert engine: %v", err)
		}
		if err := s.demoAlertPass(ctx); err != nil {
			log.Printf(demoAlertPassLog, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// alertEnginePass is one pass: signals, the step and its commit, the
// dashboard's view, the drain, and the beat. It returns an error only for a
// failure that makes the pass meaningless (listing alerts/boxes/, reading
// or committing the step, the drain's own); one source's trouble is logged
// and fails the run (jobFailed). A pass cut short by shutdown records no
// failure.
//
// The drain runs whatever the step did: rows already queued are owed even
// when this pass cannot read its signals. The beat is written only after a
// step that committed, so an engine that cannot step trips engine_silent
// on its box (spec §8).
func (s *Server) alertEnginePass(ctx context.Context) error {
	if s.cfg.HostClaim {
		return errAlertEngineRefused // StartAlertEngine never gets here
	}
	if s.cfg.Releases == nil {
		return nil
	}
	now := s.alertClockNow()
	open, sig, stepErr := s.alertEngineStep(ctx, now)
	if stepErr == nil {
		s.feedAlertsNow(open, sig, now)
	}
	var drainErr error
	if ctx.Err() == nil {
		drainErr = s.alertDrainOutbox(ctx)
	}
	if ctx.Err() != nil {
		return nil
	}
	if stepErr != nil {
		if drainErr != nil {
			log.Printf("console: alert engine: drain: %v", drainErr)
			jobFailed(ctx, fmt.Errorf("drain: %w", drainErr))
		}
		return stepErr
	}
	s.noteUnreachableOperators(ctx, now)
	s.writeAlertEngineBeat(ctx, now)
	return drainErr
}

// alertEngineStep reads the signals and commits one step: the incident
// changes, the fires and the outbox rows they owe, and the copy listings
// the copy rule moved, in one transaction (spec §6.1). open is the
// incidents open after it.
func (s *Server) alertEngineStep(ctx context.Context, now time.Time) (open []alertIncident, sig *alertSignals, err error) {
	e := &s.alertEngine
	sig = newAlertSignals()
	boxes, err := s.boxAlertSignals(ctx, sig)
	if err != nil {
		return nil, nil, err
	}
	if !e.started {
		s.openAlertSeal()
		if err := s.alertCutover(boxes, sig, now); err != nil {
			return nil, nil, fmt.Errorf("alert cutover: %w", err)
		}
		e.started = true
	} else if err := s.seedOperatorConnectors(now); err != nil {
		log.Printf("console: alert engine: seed operator connectors: %v", err)
		jobFailed(ctx, fmt.Errorf("seed operator connectors: %w", err))
	}
	if !e.sealChecked {
		if err := s.checkSealedTargets(); err != nil {
			log.Printf("console: alert engine: check sealed connectors: %v", err)
			jobFailed(ctx, fmt.Errorf("check sealed connectors: %w", err))
		} else {
			e.sealChecked = true
		}
	}
	settings, err := s.store.AlertRuleSettings(alertScopeFleet)
	if err != nil {
		return nil, nil, fmt.Errorf("alert rules: %w", err)
	}
	conns, err := s.store.AlertConnectors(alertScopeFleet)
	if err != nil {
		return nil, nil, fmt.Errorf("alert connectors: %w", err)
	}
	// A digest is made of one whole reading: a value only a heartbeat pass
	// has, such as a certificate's days left, is in no other message email
	// gets.
	digestDay, sendDigest := s.alertDigestDue(ctx, now)
	if sendDigest || e.heartbeatOwed || e.passes%alertHeartbeatEvery == 0 {
		e.heartbeatOwed = jobPart(ctx, func(ctx context.Context) { s.heartbeatSignals(ctx, settings, now, sig) }) != nil
	}
	e.passes++
	// seal_key fires while the key cannot be used or any connector needs
	// re-entering, and clears otherwise (Review Focus 5). The key itself is
	// not the job failing: the pass works around it, and seal_key is what
	// alerts, so the job status carries it as a note (ruling R-21).
	if e.sealErr != nil {
		jobNoteOn(ctx, alertCopy["jobnote.seal"])
	}
	reentry := slices.ContainsFunc(conns, func(c alertConnector) bool { return c.NeedsReentry })
	sig.add(alertSignal{Key: alertKey{alertScopeFleet, "seal_key", alertSealSubject}, Level: alertRuleLevel("seal_key"),
		Firing: e.sealErr != nil || reentry, At: now})
	sig.cover("seal_key", nil)
	s.consoleBackupSignal(sig, now)
	s.managedBoxSignals(ctx, sig, now)

	inOpen, recent, err := s.store.AlertStepInputs(now)
	if err != nil {
		return nil, nil, fmt.Errorf("alert step inputs: %w", err)
	}
	cs := s.copyStep(ctx, sig, inOpen, settings, now)
	stepOpen, signals := cs.stepInputs(inOpen, sig.withGone(inOpen, now))
	changed, fires, emits := stepIncidents(stepOpen, recent, signals, s.alertSnoozed(ctx, now), now)
	rows := alertEmitRows(ctx, cs.owed(emits), settings, conns, sig, now)
	// A held pass leaves the copy incidents out of the digest too: which of
	// them an operator has since switched off could not be read.
	if sendDigest {
		digestOpen, _ := cs.stepInputs(openAfterStep(inOpen, changed), nil)
		digests, ok := s.alertDigest(ctx, digestOpen, settings, conns, sig, now)
		if !ok {
			digestDay = ""
		}
		rows = append(rows, digests...)
	}
	cs.extras.DigestDay = digestDay
	if err := s.store.CommitAlertStepWith(ctx, changed, fires, rows, cs.extras); err != nil {
		return nil, nil, fmt.Errorf("commit alert step: %w", err)
	}
	return openAfterStep(inOpen, changed), sig, nil
}

// openAlertSeal opens the connector seal on the first pass (spec §5.1). A
// key that cannot be used leaves every sealed connector held (the drain's
// "no seal key"), fires seal_key and notes it in the job status on every
// pass. A seal already open (a test's) or no key path (tests) is left as it
// is. Whether the key was made just now is not trusted to say what it can
// open: checkSealedTargets tries every target with it.
func (s *Server) openAlertSeal() {
	e := &s.alertEngine
	if s.alertSeal.Load() != nil || s.cfg.AlertSealKeyPath == "" {
		return
	}
	seal, created, err := openConnectorSeal(s.cfg.AlertSealKeyPath)
	if err != nil {
		log.Printf("console: alert engine: %v; Slack and webhook connectors are held", err)
		e.sealErr = err
		return
	}
	if created {
		log.Printf("console: alert engine: made a new seal key; Slack and webhook connectors sealed before it need re-entering")
	}
	s.alertSeal.Store(seal)
}

// checkSealedTargets tries the key in use on every sealed target not yet
// marked, and marks each one it cannot open as needing re-entry (ruling
// R-38), so seal_key fires and the page says so. It runs on each process's
// first pass, whether or not the key was just made: a process that made
// the key and stopped before marking leaves the next one a key that looks
// old. With no key in use there is nothing to try; seal_key already fires
// for that (sealErr).
func (s *Server) checkSealedTargets() error {
	seal := s.alertSeal.Load()
	if seal == nil {
		return nil
	}
	targets, err := s.store.SealedAlertTargets()
	if err != nil {
		return err
	}
	n := 0
	for id, sealed := range targets {
		if _, err := seal.Open(sealed); err == nil {
			continue
		}
		marked, err := s.store.MarkConnectorNeedsReentry(id)
		if err != nil {
			return err
		}
		if marked {
			n++
		}
	}
	if n > 0 {
		log.Printf("console: alert engine: the seal key cannot open %d Slack and webhook connectors; they need re-entering", n)
	}
	return nil
}

// seedOperatorConnectors gives every operator not yet seeded their email
// connector (rulings R-20, R-24). An operator made since the last pass is
// reached from this one.
func (s *Server) seedOperatorConnectors(now time.Time) error {
	ops, err := s.store.Operators()
	if err != nil {
		return fmt.Errorf("operators: %w", err)
	}
	return s.store.SeedOperatorAlertConnectors(ops, now)
}

// alertSnoozed is the step's snooze check at now. A failed read is logged,
// fails the run and counts as not snoozed: a message too many beats one
// missed.
func (s *Server) alertSnoozed(ctx context.Context, now time.Time) func(alertKey) bool {
	return func(k alertKey) bool {
		on, err := s.store.Snoozed(k.Scope, k.Rule, k.Subject, now)
		if err != nil {
			log.Printf("console: alert engine: snooze %s/%s/%s: %v", k.Scope, k.Rule, k.Subject, err)
			jobFailed(ctx, fmt.Errorf("snooze %s/%s/%s: %w", k.Scope, k.Rule, k.Subject, err))
			return false
		}
		return on
	}
}

// openAfterStep is the incidents open once changed is committed.
func openAfterStep(open, changed []alertIncident) []alertIncident {
	byID := map[int64]alertIncident{}
	for _, in := range changed {
		if in.ID != 0 {
			byID[in.ID] = in
		}
	}
	var out []alertIncident
	wasOpen := map[int64]bool{}
	for _, in := range open {
		wasOpen[in.ID] = true
		if c, ok := byID[in.ID]; ok {
			in = c
		}
		if in.ClosedAt.IsZero() {
			out = append(out, in)
		}
	}
	for _, in := range changed {
		// An incident the step inserted: no ID before the commit, its own after.
		if !wasOpen[in.ID] && in.ClosedAt.IsZero() {
			out = append(out, in)
		}
	}
	return out
}

// alertEmitRows is the outbox rows the step's emits owe: one per connector
// the rule reaches. An emit for an incident not yet stored is a bug the
// step promises never to make (ruling R-10); it is logged and skipped
// rather than queued against incident 0. A disabled rule queues nothing,
// though its incidents still track, except the copy rule: its members were
// each admitted when their signal was made (addendum §5.1), so its emits
// are all queued, and its fleet row only chooses the connectors. A fire for
// an app switched on under a fleet row that is off goes out, and so does
// the clear owed when the whole rule is switched off. An email connector gets
// only what is urgent (alertEmailNow); the rest reaches it in the digest.
func alertEmitRows(ctx context.Context, emits []alertEmit, settings map[string]alertRuleSetting, conns []alertConnector, sig *alertSignals, now time.Time) []alertOutboxRow {
	var rows []alertOutboxRow
	for _, em := range emits {
		in := em.Incident
		if in.ID == 0 {
			err := fmt.Errorf("a %s for %s/%s has no incident id, so it is not queued", em.Kind, in.Scope, in.Rule)
			log.Printf("console: alert engine: %v", err)
			jobFailed(ctx, err)
			continue
		}
		if in.Scope != alertScopeFleet {
			continue // account connectors are a later plan
		}
		if alertRuleSilent(settings, in.Rule) {
			continue
		}
		st := settings[alertRuleKind(in.Rule)]
		body, err := json.Marshal(alertEmitNote(em, sig, now))
		if err != nil {
			log.Printf("console: alert engine: encode a %s for %s: %v", em.Kind, in.Rule, err)
			jobFailed(ctx, fmt.Errorf("encode a %s for %s: %w", em.Kind, in.Rule, err))
			continue
		}
		for _, id := range alertRuleConnectors(st, alertEmitConnectors(em, conns)) {
			rows = append(rows, alertOutboxRow{IncidentID: in.ID, ConnectorID: id, Kind: em.Kind, Body: body, NextAt: now})
		}
	}
	return rows
}

// alertRuleSilent is whether rule is switched off and so sends nothing. The
// copy rule never is here (alertEmitRows).
func alertRuleSilent(settings map[string]alertRuleSetting, rule string) bool {
	kind := alertRuleKind(rule)
	st, set := settings[kind]
	return set && !st.Enabled && !alertRulesAdmittedAtSignal[kind]
}

// alertRuleConnectors is who a rule's messages go to: its subscribed
// connectors, or, with none, every connector in the scope. Only confirmed
// ones: an unconfirmed connector receives nothing but its confirmation
// (spec §5.3), and one confirmed later starts with the next message rather
// than a backlog. A suspended one, or one needing re-entry, is queued and
// held by the drain until it works again.
func alertRuleConnectors(st alertRuleSetting, conns []alertConnector) []int64 {
	var out []int64
	for _, c := range conns {
		if !c.Confirmed || (len(st.ConnectorIDs) > 0 && !slices.Contains(st.ConnectorIDs, c.ID)) {
			continue
		}
		out = append(out, c.ID)
	}
	return out
}

// alertValued are the rules whose value means something in a message.
var alertValued = map[string]bool{
	"disk": true, "mem": true, "cpu": true, "lag": true, "geoip": true, "disk_eta": true, "box_silent": true, "cert_expiring": true,
	"restarts": true, "backhaul_shed": true,
}

// alertEmitNote is what one emit says, stored without links (ruling R-2).
// The members are the emit's, which leave out snoozed subjects; the subject
// is the first of them. A clear for a member that went (a close reason of
// "box gone") or a flapping incident says "no further reports", not that
// it cleared.
//
// With no member left to name (every one snoozed) each line is its ".none"
// variant, which takes no subject (ruling R-31). Every string is rendered
// with exactly the arguments it has verbs for, so no line can print a
// "%!(EXTRA" or "%!s(MISSING)" (TestAlertEmitNoteHasNoFormatErrors).
func alertEmitNote(em alertEmit, sig *alertSignals, now time.Time) alertNote {
	in := em.Incident
	n := alertNote{Scope: in.Scope, Rule: in.Rule, Level: in.Level, Kind: em.Kind, Subject: alertCopy["subject.none"],
		Members: slices.Clone(in.Members), At: now}
	named := len(in.Members) > 0
	if named {
		n.Subject = in.Members[0]
	}
	// A copy rule's note keeps its member keys in Members and Subject (the
	// snooze link is minted from them). Every line naming the rule and a
	// subject names the kind's own title and the box, the rule's subject,
	// members or not (alertHeadline does the same); the members are named by
	// label, and listed under Affected.
	joined := copyMemberLabels(in.Rule, em.Joined)
	title, subjects, box := alertRuleTitle(in.Rule), strings.Join(copyMemberLabels(in.Rule, in.Members), ", "), ""
	if alertRuleKind(in.Rule) == copyUnhealthyKind {
		box = copyRuleBox(in.Rule)
	}
	if box != "" {
		title, subjects, named = alertRuleTitle(alertRuleKind(in.Rule)), box, true
	}
	if em.Kind == alertKindClear {
		gone := ""
		if in.CloseReason == alertCloseGone || in.Flapping {
			gone = ".gone"
		}
		// "has cleared" opens its sentence; "no further reports of" does
		// not, so there the name goes in lower case (ruling R-32).
		if gone != "" {
			title = alertMidSentence(title)
		}
		if named {
			n.What = fmt.Sprintf(alertCopy["clear.what"+gone], title, subjects)
		} else {
			n.What = fmt.Sprintf(alertCopy["clear.what"+gone+".none"], title)
		}
		n.HowLong, n.WhatToDo = alertCopy["clear.how_long"+gone], alertCopy["clear.what_to_do"+gone]
		return n
	}
	switch {
	case box != "":
		n.What = fmt.Sprintf(alertRuleCopy(in.Rule, "what"), box)
	case named && alertRuleKind(in.Rule) != copyUnhealthyKind:
		n.What = fmt.Sprintf(alertRuleCopy(in.Rule, "what"), n.Subject)
	default:
		n.What = alertRuleCopy(in.Rule, "what.none")
	}
	if v, ok := sig.value(alertKey{in.Scope, in.Rule, n.Subject}); ok && alertValued[alertRuleKind(in.Rule)] && named {
		n.What += " " + fmt.Sprintf(alertCopy["what.value"], alertValueText(in.Rule, v))
	}
	// verify_unverified's value is its reason: the what line ends with the
	// reason's label after a colon, in place of its full stop. A reason this
	// console has no label for (a newer box's) leaves the line as it is.
	if v, ok := sig.value(alertKey{in.Scope, in.Rule, n.Subject}); ok && alertRuleKind(in.Rule) == "verify_unverified" && named {
		if label, ok := alerting.VerifyReasonLabel(v); ok {
			n.What = strings.TrimSuffix(n.What, ".") + ": " + label + "."
		}
	}
	switch {
	case em.Kind == alertKindUpdate && len(em.Joined) > 0:
		n.What = fmt.Sprintf(alertCopy["update.what"], strings.Join(joined, ", ")) + " " + n.What
		n.Joined = slices.Clone(em.Joined) // keys, as Members: alertDisplayNote labels both
	case em.Kind == alertKindReminder && !in.OpenedAt.IsZero():
		n.What = fmt.Sprintf(alertCopy["reminder.what"], alertAge(now.Sub(in.OpenedAt))) + " " + n.What
	}
	n.HowLong, n.WhatToDo = alertRuleCopy(in.Rule, "how_long"), alertRuleCopy(in.Rule, "what_to_do")
	return n
}

// alertMidSentence is a rule's display name placed inside a sentence: its
// first letter in lower case. Only ever a rule's name; a box, host or
// service name is a subject and is never touched (ruling R-32).
func alertMidSentence(title string) string {
	if title == "" {
		return title
	}
	r, size := utf8.DecodeRuneInString(title)
	return string(unicode.ToLower(r)) + title[size:]
}

// alertAge is how long an incident has been open, in whole days, or in
// hours for the first day (a reminder is never sent before 24 hours, but the
// word must not be wrong for a clock that is a little early).
func alertAge(d time.Duration) string {
	if days := int(d / (24 * time.Hour)); days >= 1 {
		return alertUnits(days, "day")
	}
	return alertUnits(max(int(d/time.Hour), 1), "hour")
}

func alertUnits(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}

// alertRuleCopy is rule's line part (its kind's, for a per-subject rule),
// or the default rule's.
func alertRuleCopy(rule, part string) string {
	if s, ok := alertCopy["rule."+alertRuleKind(rule)+"."+part]; ok {
		return s
	}
	return alertCopy["rule.default."+part]
}

// ---- the cutover -------------------------------------------------------------

// alertCutover migrates the watcher's delivery history once per database,
// in one transaction with the operators' seeded connectors (R2 #6). After
// it has run, a start only seeds, idempotently.
//
// For each box rule that someone was last told is firing (alert_seen):
//
//   - Still firing: an incident opens already notified, and each operator
//     who was not told gets a fire, to their own connector only.
//   - Not firing, or no longer reported: each operator who was told gets a
//     clear, and no incident opens.
//
// A rule firing with no such history is left to the ordinary path: grouped,
// sent at notify_at, to every connector, Slack included (R3 #3). A box
// whose object could not be read this pass is left alone, to the ordinary
// path too.
func (s *Server) alertCutover(boxes boxAlerts, sig *alertSignals, now time.Time) error {
	ops, err := s.store.Operators()
	if err != nil {
		return fmt.Errorf("operators: %w", err)
	}
	ran, err := s.store.AlertCutover(func(tx *sql.Tx) error {
		conns, err := seedOperatorAlertConnectors(tx, ops, now)
		if err != nil {
			return err
		}
		seen, err := alertSeenFiring(tx)
		if err != nil {
			return err
		}
		opened, clears, err := planAlertCutover(boxes, seen, ops, conns, sig, now)
		if err != nil {
			return err
		}
		for _, ci := range opened {
			id, err := insertAlertIncidentTx(tx, ci.in)
			if err != nil {
				return err
			}
			for _, r := range ci.fires {
				r.IncidentID = id
				if err := insertAlertOutbox(context.Background(), tx, r); err != nil {
					return err
				}
			}
		}
		for _, r := range clears {
			if err := insertAlertOutbox(context.Background(), tx, r); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if ran {
		log.Printf("console: alert engine: took over from the alert watcher's history")
		return nil
	}
	return s.store.SeedOperatorAlertConnectors(ops, now)
}

// cutoverIncident is one incident the cutover opens, with the fires owed to
// the operators who were not told.
type cutoverIncident struct {
	in    alertIncident
	fires []alertOutboxRow
}

// planAlertCutover works out the cutover from the box states read this pass
// and the watcher's history. seen is alert_seen's firing rows; conns each
// operator's seeded connector. Migrated incidents open with LastSeenAt zero
// (ruling R-17), notified, and their fire counted as now.
func planAlertCutover(boxes boxAlerts, seen map[[2]string][]string, ops []string, conns map[string]int64, sig *alertSignals, now time.Time) (opened []cutoverIncident, clears []alertOutboxRow, err error) {
	byRule := map[string]int{}
	keys := slices.Collect(maps.Keys(seen))
	slices.SortFunc(keys, func(a, b [2]string) int { return strings.Compare(a[0]+"\x00"+a[1], b[0]+"\x00"+b[1]) })
	for _, k := range keys {
		box, rule := k[0], k[1]
		if !alertBoxRule(rule) {
			continue // a console rule's: the console makes its signals (copy health from the root heartbeats)
		}
		var told []string
		for _, addr := range seen[k] {
			if _, op := conns[addr]; op {
				told = append(told, addr)
			}
		}
		if len(told) == 0 || boxes.unread[box] {
			continue
		}
		level := alertRuleLevel(rule)
		member := alertIncident{Scope: alertScopeFleet, Rule: rule, Level: level, Members: []string{box}}
		st, listed := boxes.states[box]
		rs, has := st.Rules[rule]
		if listed && has && rs.Firing {
			i, ok := byRule[rule]
			if !ok {
				i = len(opened)
				byRule[rule] = i
				opened = append(opened, cutoverIncident{in: alertIncident{Scope: alertScopeFleet, Rule: rule, Level: level,
					OpenedAt: now, NotifyAt: now.Add(alertNotifyDelay), Notified: true, LastReminderAt: now}})
			}
			opened[i].in.Members = append(opened[i].in.Members, box)
			body, err := json.Marshal(alertEmitNote(alertEmit{Incident: member, Kind: alertKindFire}, sig, now))
			if err != nil {
				return nil, nil, fmt.Errorf("encode a fire for %s on %s: %w", rule, box, err)
			}
			for _, op := range ops {
				if id, ok := conns[op]; ok && !slices.Contains(told, op) {
					opened[i].fires = append(opened[i].fires, alertOutboxRow{ConnectorID: id, Kind: alertKindFire, Body: body, NextAt: now})
				}
			}
			continue
		}
		member.CloseReason = alertCloseCleared
		if !listed || !has {
			member.CloseReason = alertCloseGone
		}
		body, err := json.Marshal(alertEmitNote(alertEmit{Incident: member, Kind: alertKindClear}, sig, now))
		if err != nil {
			return nil, nil, fmt.Errorf("encode a clear for %s on %s: %w", rule, box, err)
		}
		for _, op := range told {
			clears = append(clears, alertOutboxRow{ConnectorID: conns[op], Kind: alertKindClear, Body: body, NextAt: now})
		}
	}
	return opened, clears, nil
}

// ---- after the step ----------------------------------------------------------

// feedAlertsNow rebuilds the dashboard's view (opdashboard.go) from the open
// fleet incidents' firing members, console rules included: a quiet flapping
// incident shows nothing. Since is the box's FiredAt, else the since it
// already had, else when the incident opened (kept across a restart), else
// now.
func (s *Server) feedAlertsNow(open []alertIncident, sig *alertSignals, now time.Time) {
	e := &s.alertEngine
	since := map[alertKey]time.Time{}
	var firing []FiringAlert
	for _, in := range open {
		if in.Scope != alertScopeFleet {
			continue
		}
		for _, box := range in.firingMembers() {
			k := alertKey{in.Scope, in.Rule, box}
			at := sig.firedAt[k]
			if at.IsZero() {
				at = e.since[k]
			}
			if at.IsZero() {
				at = in.OpenedAt
			}
			if at.IsZero() {
				at = now
			}
			since[k] = at
			v, has := sig.value(k)
			firing = append(firing, FiringAlert{Box: box, Rule: in.Rule, Since: at,
				IncidentID: in.ID, Level: in.Level, Value: v, HasValue: has})
		}
	}
	e.since = since
	s.alertsNow.set(firing)
}

// noteUnreachableOperators names the operators no usable connector of
// their own reaches (none at all, or one suspended or needing re-entry) in
// a job-status note (Review Focus 4). Not a failure (ruling R-26): the
// engine works around it, as with an unusable seal key. With everyone
// reachable it checks once a day; once a check finds someone, it checks
// and names them on every pass until a check finds them reachable, so the
// job status says so the whole time.
func (s *Server) noteUnreachableOperators(ctx context.Context, now time.Time) {
	e := &s.alertEngine
	if len(e.unreachable) == 0 && !e.unreachableAt.IsZero() && now.Sub(e.unreachableAt) < alertUnreachableEvery {
		return
	}
	ops, err := s.store.Operators()
	if err != nil {
		log.Printf("console: alert engine: operators: %v", err)
		jobFailed(ctx, fmt.Errorf("operators: %w", err))
		return
	}
	conns, err := s.store.AlertConnectors(alertScopeFleet)
	if err != nil {
		log.Printf("console: alert engine: alert connectors: %v", err)
		jobFailed(ctx, fmt.Errorf("alert connectors: %w", err))
		return
	}
	var missing []string
	for _, op := range ops {
		if !slices.ContainsFunc(conns, func(c alertConnector) bool {
			return c.OwnerAddress == op && c.Confirmed && !c.Suspended && !c.NeedsReentry
		}) {
			missing = append(missing, op)
		}
	}
	if len(e.unreachable) == 0 || len(missing) == 0 {
		e.unreachableAt = now // a daily check, or the one that cleared it
	}
	note := ""
	if len(missing) > 0 {
		note = "no usable alert connector reaches " + strings.Join(missing, ", ")
	}
	if !slices.Equal(missing, e.unreachable) && note != "" {
		log.Printf("console: alert engine: %s", note) // once per change, not every pass
	}
	e.unreachable = missing
	jobNoteOn(ctx, note)
}

// writeAlertEngineBeat replaces the beat file the console box's agent
// watches (spec §8) at the end of each pass that got through: a temp file
// beside it, renamed over it, so the agent never reads half a beat.
func (s *Server) writeAlertEngineBeat(ctx context.Context, now time.Time) {
	path := s.cfg.AlertEngineBeatPath
	if path == "" {
		return
	}
	if err := writeAlertBeatFile(path, now); err != nil {
		log.Printf("console: alert engine: beat %s: %v", path, err)
		jobFailed(ctx, fmt.Errorf("beat %s: %w", path, err))
	}
}

func writeAlertBeatFile(path string, now time.Time) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".alert-engine.beat-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.WriteString(now.UTC().Format(time.RFC3339) + "\n")
	if werr == nil {
		werr = f.Chmod(0o644)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}

// alertValueText renders one rule's transition value in that rule's own
// unit. Every rule internal/metrics evaluates carries a fraction EXCEPT lag,
// which is keymail relay seconds (see metrics.Rules.LagSecs), and the
// forecast and the engine's own rules, which carry hours, minutes and days.
// So a single
// percent formatter for all of them turns the first lag alert to fire into
// "92000%". Used by both operator-facing surfaces: the dashboard's alerts
// table and the alert mail below.
//
// An unknown rule name (a future rule this console has not been taught) is
// rendered as a bare number rather than being given someone else's unit: a
// unitless figure is honest, a wrong unit is not. A per-subject rule
// ("restarts@<unit>") has its kind's unit.
func alertValueText(rule string, value float64) string {
	switch alertRuleKind(rule) {
	case "disk", "mem", "cpu":
		return fmt.Sprintf("%.0f%%", value*100)
	case "lag":
		return fmt.Sprintf("%.0fs", value)
	case "geoip":
		// A reason code, not a measurement (geoip spec §10.4).
		return geoipReasonText(int(value))
	case "disk_eta":
		return fmt.Sprintf("%.0f hours to full", value)
	case "box_silent":
		return fmt.Sprintf("%.0f minutes since its last report", value)
	case "cert_expiring":
		return fmt.Sprintf("%.0f days left", value)
	case "restarts":
		return fmt.Sprintf("%d restarts in 10 minutes", int(value))
	case "backhaul_shed":
		return fmt.Sprintf(alerting.BackhaulShedValue, int(value))
	case "ha_crash_copy":
		if value == 1 {
			return alerting.CrashCopyValueOne
		}
		return fmt.Sprintf(alerting.CrashCopyValue, int(value))
	case "verify_unverified":
		// A reason, not a measurement (alerting.VerifyReasons).
		if label, ok := alerting.VerifyReasonLabel(value); ok {
			return label
		}
		return strconv.FormatFloat(value, 'g', -1, 64)
	default:
		return strconv.FormatFloat(value, 'g', -1, 64)
	}
}

// geoipReasonText names a geoip rule reason code (geoip spec §10.4).
func geoipReasonText(code int) string {
	switch code {
	case 1:
		return "database over 45 days old"
	case 2:
		return "GeoLite2 database expires within 9 days"
	case 3:
		return "database expired and removed"
	case 4:
		return "published database not loaded for over an hour"
	case 5:
		return "feed failing"
	}
	return "geoip reason " + strconv.Itoa(code)
}
