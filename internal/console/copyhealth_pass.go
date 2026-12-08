package console

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The copy unhealthy rule in the engine pass (app alerts addendum §3, §5.1).
// heartbeatSignals records what the root heartbeats say about copies
// (copyEvidence); every pass with a root listing read or a copy incident
// open, after the step's inputs are read, copyStep reads the rule's
// settings, the live apps and the copy listings and makes the rule's
// signals (copySignals). Admission is decided in one place,
// copyAdmitted (ruling P2-B), before any signal is made: a copy whose app
// is off or gone gets no health signal, and a member of one gets an
// administrative gone. Every verdict goes through copySignal.

// copyFieldsSince is the first release whose hubs write the copy fields
// (§3.1). A hub that lists copies without them on a release below it is
// named on the Rules page as needing a newer one. copyDiagOf compares it
// with a hub's release as a version, never as a string.
const copyFieldsSince = "v0.55.0"

// copyDiagNamed bounds how many hubs, and how many copies seen by more than
// one hub, each of the diagnostics' lists names, so a fleet-wide roll does
// not list every hub.
const copyDiagNamed = 10

// copyDiag is what the Rules page says about the copy rule's evidence, from
// the last heartbeat pass whose root listing was read: the fresh hubs on an
// older release (OldHubs), the ones whose heartbeat dropped the copy fields
// to fit, marked or by release (DroppedHubs), and the copies more than one fresh hub lists, as
// labels (MultiHub). Every list is sorted and holds at most copyDiagNamed.
type copyDiag struct {
	OldHubs, DroppedHubs []string
	MultiHub             []string
	At                   time.Time
}

// copyDiagNow is the last published diagnostics; the zero value before the
// first heartbeat pass after a start.
func (s *Server) copyDiagNow() copyDiag {
	if d := s.copyDiag.Load(); d != nil {
		return *d
	}
	return copyDiag{}
}

// copyEvidence records the pass's copy evidence: copyReporters over the
// root listing's labels and every decoded root heartbeat, before any row
// filter. A nil listed is a root listing not read: copyRead stays false and
// copySignals judges nothing.
func (g *alertSignals) copyEvidence(listed map[string]bool, decoded []status.Box, now time.Time) {
	g.copyHubs, g.copyListers, g.copyReadings = copyReporters(listed, decoded, now)
	g.copyRead = listed != nil
}

// copyDiagOf is the diagnostics of one heartbeat pass: decoded is every
// root heartbeat read, listers copyReporters' count of fresh listers per
// copy, since copyFieldsSince. A stale heartbeat says nothing about now and
// is left out. A hub that lists copies with no sample time is old on a
// release below since, and dropped on one at or above it (Fable branch R1
// P3-1): such a hub writes the sample time whenever it has copies to list,
// so its heartbeat lost it to fit, in the last size tier, which carries no
// marker. A release that does not parse is left unclassified.
func copyDiagOf(decoded []status.Box, listers map[copyID]copyListers, since string, now time.Time) copyDiag {
	d := copyDiag{At: now}
	floor, floorOK := release.ParseSemVer(strings.TrimPrefix(since, "v"))
	for _, b := range decoded {
		m := b.Metrics
		if m == nil || status.BoxStale(b, now, status.SnapshotPeriod) {
			continue
		}
		switch {
		case m.CopyFieldsDropped:
			d.DroppedHubs = append(d.DroppedHubs, b.Label)
		case len(m.ReplicaCopies) > 0 && m.ReplicaCopiesSampledAt == nil && floorOK:
			v, ok := release.ParseSemVer(strings.TrimPrefix(m.Release, "v"))
			switch {
			case !ok:
			case v.Compare(floor) < 0:
				d.OldHubs = append(d.OldHubs, b.Label)
			default:
				d.DroppedHubs = append(d.DroppedHubs, b.Label)
			}
		}
	}
	for id, l := range listers {
		if label := copyMemberLabel(copyMember(id)); l.Count > 1 && !slices.Contains(d.MultiHub, label) {
			d.MultiHub = append(d.MultiHub, label)
		}
	}
	slices.Sort(d.OldHubs)
	slices.Sort(d.DroppedHubs)
	slices.Sort(d.MultiHub)
	d.OldHubs = d.OldHubs[:min(len(d.OldHubs), copyDiagNamed)]
	d.DroppedHubs = d.DroppedHubs[:min(len(d.DroppedHubs), copyDiagNamed)]
	d.MultiHub = d.MultiHub[:min(len(d.MultiHub), copyDiagNamed)]
	return d
}

// copyAdmitted is the one admission check (ruling P2-B): whether rule kind
// judges account/app's copies, and at what threshold n, in minutes. An app
// not in live (purged, unlinked, trashed, or its account reaped) is off.
// Otherwise the app's own row decides, else the scope's, else the kind's
// default (off for copy_unhealthy). n is the app's own threshold, else the
// scope's, else the kind's default.
func copyAdmitted(kind, account, app string, scope map[string]alertRuleSetting, perApp map[[2]string]appRuleSetting, live map[[2]string]bool) (on bool, n float64) {
	key := [2]string{account, app}
	own, hasOwn := perApp[key]
	n = alertThreshold(scope, kind)
	if hasOwn && own.Threshold != nil {
		n = *own.Threshold
	}
	switch {
	case !live[key]:
		return false, n
	case hasOwn:
		return own.Enabled, n
	}
	return alertRuleEnabled(scope, kind), n
}

// copyMemberApp is a member key's account and app (copyMember's first two
// parts).
func copyMemberApp(member string) (account, app string, ok bool) {
	parts := strings.Split(member, "/")
	if len(parts) != 3 || slices.Contains(parts, "") {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// copyRuleBox is the box a copy rule names, its subject: <box>, or
// <fleet>/<box>. "" for a rule with none.
func copyRuleBox(rule string) string {
	_, box, _ := strings.Cut(rule, "@")
	return box
}

// copyStepOut is what copyStep gives the pass: the listing changes to
// commit and whether the copy incidents are held this pass.
type copyStepOut struct {
	extras alertStepExtras
	// hold: a read failed, so every copy incident passes through the step
	// unchanged (Astra branch R1 P2-1): no fire, update, reminder or clear
	// is queued for it and its members stay. Rows already queued still
	// drain.
	hold bool
}

// copyStep makes the copy rule's signals for one pass, after the step's
// inputs (open) are read: it reads the live apps, the copy listings and the
// per-app settings, then runs copySignals. A read that fails is logged and fails the run,
// and the pass makes no copy signal at all and holds every copy incident
// as it is (copyStepOut.hold): an error never removes a member or sends a
// message. Every copy rule's members are kept from withGone either way.
//
// With no root listing read this pass and no copy incident open there is
// nothing to judge and no member to remove, so nothing is read.
func (s *Server) copyStep(ctx context.Context, sig *alertSignals, open []alertIncident, scope map[string]alertRuleSetting, now time.Time) copyStepOut {
	keepCopyMembers(sig, open)
	anyOpen := slices.ContainsFunc(open, func(in alertIncident) bool { return alertRuleKind(in.Rule) == copyUnhealthyKind })
	if !sig.copyRead && !anyOpen {
		return copyStepOut{}
	}
	live, err := s.store.LiveApps(ctx)
	if err != nil {
		alertReadFailed(ctx, fmt.Errorf("live apps for %s: %w", copyUnhealthyKind, err))
		return copyStepOut{hold: true}
	}
	listings, err := s.store.CopyListings(ctx)
	if err != nil {
		alertReadFailed(ctx, fmt.Errorf("copy listings: %w", err))
		return copyStepOut{hold: true}
	}
	perApp, err := s.store.AppRuleSettings(ctx, alertScopeFleet, copyUnhealthyKind)
	if err != nil {
		alertReadFailed(ctx, fmt.Errorf("per-app settings for %s: %w", copyUnhealthyKind, err))
		return copyStepOut{hold: true}
	}
	return copyStepOut{extras: s.copySignals(sig, open, listings, scope, perApp, live, now)}
}

// stepInputs is the open incidents and signals the step runs on. A held
// pass leaves every copy incident and copy signal out, so the step neither
// changes nor opens one.
func (c copyStepOut) stepInputs(open []alertIncident, signals []alertSignal) ([]alertIncident, []alertSignal) {
	if !c.hold {
		return open, signals
	}
	isCopy := func(rule string) bool { return alertRuleKind(rule) == copyUnhealthyKind }
	open = slices.DeleteFunc(slices.Clone(open), func(in alertIncident) bool { return isCopy(in.Rule) })
	signals = slices.DeleteFunc(slices.Clone(signals), func(sg alertSignal) bool { return isCopy(sg.Key.Rule) })
	return open, signals
}

// owed drops the clear of a copy incident that told nobody (addendum §5.1:
// the clear is sent if a fire was queued). Its fire time can pass with no
// connector to queue it for, a sole connector not yet confirmed, and the
// incident is marked notified all the same. Told is the incident's own
// record that a fire, update or reminder row was ever queued for it
// (insertAlertOutbox), so deleting a connector, and its unsent rows,
// cannot take back a clear that is owed.
func (c copyStepOut) owed(emits []alertEmit) []alertEmit {
	return slices.DeleteFunc(emits, func(em alertEmit) bool {
		return em.Kind == alertKindClear && alertRuleKind(em.Incident.Rule) == copyUnhealthyKind && !em.Incident.Told
	})
}

// keepCopyMembers marks every open copy rule keepMissing: only copySignal's
// gone, or an administrative one, removes a copy member, never withGone.
func keepCopyMembers(sig *alertSignals, open []alertIncident) {
	for _, in := range open {
		if alertRuleKind(in.Rule) == copyUnhealthyKind {
			sig.keepMissing[in.Rule] = true
		}
	}
}

// copySignals adds the copy rule's signals for one pass and returns the
// listing changes the step commits with them:
//
//   - every member of an open copy incident that copyAdmitted refuses gets
//     an administrative gone, on every pass;
//   - when the root listing was read (sig.copyRead), every copy listed, read
//     or a member goes through copySignal. A gone verdict drops the listing
//     whatever the app's setting, and is a gone signal for a member; firing
//     and not firing are signals only for an admitted copy;
//   - each copy exactly one fresh heartbeat lists moves its listing as
//     copyListingUpdate decides, whatever the app's setting.
//
// It reads nothing itself (copyStep does), so the simulation runs it as
// the pass does.
func (s *Server) copySignals(sig *alertSignals, open []alertIncident, listings map[copyID]copyListing, scope map[string]alertRuleSetting, perApp map[[2]string]appRuleSetting, live map[[2]string]bool, now time.Time) alertStepExtras {
	var extras alertStepExtras
	// copyStep marked these already; marked again so that copySignals is
	// whole on its own, as the simulation runs it.
	keepCopyMembers(sig, open)
	member, firing := map[alertKey]bool{}, map[alertKey]bool{}
	for _, in := range open {
		if in.Scope != alertScopeFleet || alertRuleKind(in.Rule) != copyUnhealthyKind {
			continue
		}
		for _, m := range in.firingMembers() {
			firing[alertKey{in.Scope, in.Rule, m}] = true
		}
		for _, m := range in.Members {
			k := alertKey{in.Scope, in.Rule, m}
			member[k] = true
			account, app, ok := copyMemberApp(m)
			if on, _ := copyAdmitted(copyUnhealthyKind, account, app, scope, perApp, live); !ok || !on {
				sig.add(alertSignal{Key: k, Level: in.Level, At: now, Gone: true, Admin: true})
			}
		}
	}
	if !sig.copyRead {
		return extras
	}
	seen := map[copyID]bool{}
	var ids []copyID
	for id := range listings {
		seen[id], ids = true, append(ids, id)
	}
	for id := range sig.copyListers {
		if !seen[id] {
			seen[id], ids = true, append(ids, id)
		}
	}
	// A member with no listing and no lister has nothing copySignal could
	// judge (rule 6): only admission can remove it, above.
	slices.SortFunc(ids, func(a, b copyID) int {
		return strings.Compare(copyRule(a)+"\x00"+copyMember(a), copyRule(b)+"\x00"+copyMember(b))
	})
	for _, id := range ids {
		rule := copyRule(id)
		k := alertKey{alertScopeFleet, rule, copyMember(id)}
		var listing *copyListing
		if l, ok := listings[id]; ok {
			listing = &l
		}
		var reading *copyReading
		if r, ok := sig.copyReadings[id]; ok {
			reading = &r
		}
		l := sig.copyListers[id]
		on, n := copyAdmitted(copyUnhealthyKind, id.Account, id.App, scope, perApp, live)
		switch copySignal(listing, firing[k], l.Count, reading, sig.copyHubs, time.Duration(n*float64(time.Minute))) {
		case copyGone:
			extras.DropListings = append(extras.DropListings, id)
			if member[k] {
				sig.add(alertSignal{Key: k, Level: alertRuleLevel(rule), At: now, Gone: true})
			}
			continue
		case copyFiring:
			if on {
				sig.add(alertSignal{Key: k, Level: alertRuleLevel(rule), Firing: true,
					Value: float64(reading.Copy.NotRunningFor) / 60, At: now})
			}
		case copyNotFiring:
			if on {
				sig.add(alertSignal{Key: k, Level: alertRuleLevel(rule), At: now})
			}
		}
		if next, changed := copyListingUpdate(listing, id, l, sig.copyHubs); changed {
			extras.Listings = append(extras.Listings, next)
		}
	}
	return extras
}

// copyMemberLabels is members as people read them on a copy rule's
// incident (copyMemberLabel), and members as they are on any other rule's.
func copyMemberLabels(rule string, members []string) []string {
	if alertRuleKind(rule) != copyUnhealthyKind || members == nil {
		return members
	}
	out := make([]string, len(members))
	for i, m := range members {
		out[i] = copyMemberLabel(m)
	}
	return out
}
