package console

// The incident step (fleet alerts spec §6). stepIncidents is pure: from
// the open incidents, the last hour of fires and one pass's signals it
// works out which incidents changed, which keys newly fired and which
// messages are owed. The engine pass commits all three in one transaction
// (§6.1), so a step replayed after a restart finds nothing left to do.
//
// An incident is one (scope, rule). Its Members are the subjects firing
// now, in the order they joined. A subject leaves when it reports not
// firing or gone, and the incident closes when the last one leaves; the
// closed row keeps the members it had going into that step, so the clear
// and the history say what cleared. A key with no signal in a pass keeps
// its state, because some sources report only every 5th pass.
//
// A flapping incident (§6.7) does not close when its last member leaves,
// whether it stopped firing or went gone (ruling R-39). It goes quiet: it
// keeps the members that left and are not gone, and LastSeenAt records
// when (alertIncident.quiet). A firing signal wakes it with just the
// subjects firing now; an hour quiet closes it. The hold is that recorded
// time, never worked out again from the fire history, so no way of leaving
// can shorten it.
//
// The message clocks: a fire or reminder sets LastReminderAt, an update or
// reminder sets LastUpdateAt. A reminder is due 24 hours after the later
// of the two, the last message of any kind. An update waits 30 minutes
// after the last fire or reminder (§6.2's quiet half hour, counted from a
// late fire too) and an hour after the last update (ruling R-19).
//
// Email has an update clock of its own (LastEmailUpdateAt), for the rules
// emailed at once: it never carries a reminder, so a reminder cannot stand
// in for an update there. A member joining on the pass a reminder is due, or
// in the hour after it, sends an update to email alone.

import (
	"slices"
	"time"
)

// alertSignal is one source's state for one key in one pass. Gone means the
// source vanished: a member leaves, and an incident it was the last member
// of closes with alertCloseGone. Admin, on a gone, is an administrative
// removal (app alerts addendum §5.1: the member's app switched off or no
// longer there): a pass whose admin gone leaves an incident no member,
// firing or retained, closes it at once, flap hold or not.
type alertSignal struct {
	Key    alertKey
	Level  string
	Firing bool
	Value  float64
	At     time.Time
	Gone   bool
	Admin  bool
}

// alertEmit is one message owed for an incident. Incident is the incident
// as committed, except that Members leaves out snoozed subjects. Joined,
// on an update only, is the subjects whose joining sent it. So are
// EmailOnly, one that only email is owed, and NoEmail, one email is not: its
// rule waits for the digest, or email had its own update less than an hour
// ago.
type alertEmit struct {
	Incident  alertIncident
	Kind      string
	Joined    []string
	EmailOnly bool
	NoEmail   bool
}

// Message kinds, as alert_outbox.kind.
const (
	alertKindFire     = "fire"
	alertKindClear    = "clear"
	alertKindUpdate   = "update"
	alertKindReminder = "reminder"
)

// Close reasons. A gone close's clear says "no further reports" rather
// than "resolved" (§6.8).
// A duplicate is a second open incident for one (scope, rule), which the
// step never makes; it is closed silently.
const (
	alertCloseCleared   = "cleared"
	alertCloseGone      = "box gone"
	alertCloseDuplicate = "duplicate"
)

const (
	// alertNotifyDelay is how long an incident gathers members before its
	// first message (§6.2).
	alertNotifyDelay = 5 * time.Minute
	// A member joining an incident younger than alertUpdateQuiet is
	// silent; after that, at most one update per alertUpdateEvery (§6.2).
	alertUpdateQuiet = 30 * time.Minute
	alertUpdateEvery = time.Hour
	// alertReminderEvery is the daily reminder (§6.1).
	alertReminderEvery = 24 * time.Hour
	// alertFlapFires fires of one key inside alertFlapWindow mark its
	// incident flapping, held open until quiet for alertFlapHold (§6.7).
	alertFlapFires = 3
	alertFlapHold  = time.Hour
)

// stepIncidents runs one pass of the noise rules. changed holds only the
// incidents whose stored fields moved (new ones with ID 0), fires the keys
// that went from not firing to firing, and emits the messages owed. An
// incident opened in this step has no ID yet and is never emitted (ruling
// R-10): its first message comes at NotifyAt, after it is committed.
func stepIncidents(open []alertIncident, recentFires map[alertKey][]time.Time, signals []alertSignal, snoozed func(alertKey) bool, now time.Time) (changed []alertIncident, fires []alertFire, emits []alertEmit) {
	st := incidentStep{latest: map[alertKey]alertSignal{}, recentFires: recentFires, snoozed: snoozed, now: now}
	// One signal per key: the last one wins, except that gone sticks, and
	// is administrative if any of its gones is. Keys are grouped by (scope,
	// rule) in the order they first appear.
	var order []alertGroup
	keysOf := map[alertGroup][]alertKey{}
	for _, sg := range signals {
		g := alertGroup{sg.Key.Scope, sg.Key.Rule}
		prev, seen := st.latest[sg.Key]
		if !seen {
			if len(keysOf[g]) == 0 {
				order = append(order, g)
			}
			keysOf[g] = append(keysOf[g], sg.Key)
		}
		switch {
		case !seen || !prev.Gone:
			st.latest[sg.Key] = sg
		case sg.Gone && sg.Admin && !prev.Admin:
			prev.Admin = true
			st.latest[sg.Key] = prev
		}
	}

	seen := map[alertGroup]bool{}
	for _, in := range open {
		g := alertGroup{in.Scope, in.Rule}
		if seen[g] {
			// One open incident per (scope, rule): the first one stepped
			// takes the signals, and the extra one is closed.
			in.ClosedAt, in.CloseReason = now, alertCloseDuplicate
			changed = append(changed, in)
			continue
		}
		seen[g] = true
		out, f, e := st.advance(in, keysOf[g])
		fires = append(fires, f...)
		emits = append(emits, e...)
		if !sameAlertIncident(in, out) {
			changed = append(changed, out)
		}
	}
	for _, g := range order {
		if seen[g] {
			continue
		}
		var in alertIncident
		for _, k := range keysOf[g] {
			sg := st.latest[k]
			if !sg.Firing || sg.Gone {
				continue
			}
			if in.Members == nil {
				in = alertIncident{Scope: g.scope, Rule: g.rule, Level: sg.Level, OpenedAt: now, NotifyAt: now.Add(alertNotifyDelay)}
			}
			in.Members = append(in.Members, k.Subject)
			fires = append(fires, alertFire{Key: k, At: now})
			in.Flapping = in.Flapping || st.flaps(k)
		}
		if in.Members != nil {
			changed = append(changed, in)
		}
	}
	return changed, fires, emits
}

type alertGroup struct{ scope, rule string }

// incidentStep is one pass's inputs, shared by every incident it steps.
type incidentStep struct {
	latest      map[alertKey]alertSignal
	recentFires map[alertKey][]time.Time
	snoozed     func(alertKey) bool
	now         time.Time
}

// recent counts k's fires inside the flap window before this pass.
func (st incidentStep) recent(k alertKey) int {
	n := 0
	for _, at := range st.recentFires[k] {
		if !at.Before(st.now.Add(-alertFlapWindow)) {
			n++
		}
	}
	return n
}

// flaps reports whether a fire of k in this pass is its third inside the
// window.
func (st incidentStep) flaps(k alertKey) bool { return st.recent(k)+1 >= alertFlapFires }

// advance applies the pass's signals for in's (scope, rule) to in, then
// works out what it is owed.
func (st incidentStep) advance(in alertIncident, keys []alertKey) (out alertIncident, fires []alertFire, emits []alertEmit) {
	now := st.now
	out = in
	quiet := in.quiet()
	firingNow := in.firingMembers()
	kept := slices.Clone(in.Members) // members not gone, for a quiet hold
	var joined []string
	anyGone, anyAdmin := false, false
	for _, k := range keys {
		sg := st.latest[k]
		switch {
		case sg.Gone:
			member := slices.Contains(in.Members, k.Subject)
			anyGone = anyGone || member
			anyAdmin = anyAdmin || (member && sg.Admin)
			firingNow = slices.DeleteFunc(firingNow, func(m string) bool { return m == k.Subject })
			kept = slices.DeleteFunc(kept, func(m string) bool { return m == k.Subject })
		case sg.Firing:
			if !slices.Contains(firingNow, k.Subject) {
				firingNow = append(firingNow, k.Subject)
				joined = append(joined, k.Subject)
				fires = append(fires, alertFire{Key: k, At: now})
				out.Flapping = out.Flapping || st.flaps(k)
			}
		default:
			firingNow = slices.DeleteFunc(firingNow, func(m string) bool { return m == k.Subject })
		}
	}
	if len(firingNow) == 0 && !quiet {
		out.LastSeenAt = now // the last member left in this pass
	}
	closing := false
	switch {
	case len(firingNow) > 0:
		out.Members = firingNow
		out.LastSeenAt = time.Time{}
	case out.Flapping && !(anyAdmin && len(kept) == 0):
		// Held, even with every member gone (ruling R-39): gone members
		// are dropped, and the hour runs from LastSeenAt. An administrative
		// gone that leaves no member is not held (addendum §5.1): the
		// incident closes now.
		out.Members = kept
		closing = !now.Before(out.LastSeenAt.Add(alertFlapHold))
	default:
		closing = true
	}
	if closing {
		out.Members = slices.Clone(in.Members)
		out.ClosedAt = now
		out.CloseReason = alertCloseCleared
		if anyGone {
			out.CloseReason = alertCloseGone
		}
	}

	if in.ID == 0 {
		return out, fires, nil // not committed yet (R-10)
	}
	// visible leaves out snoozed subjects (§6.5): a snoozed key is still
	// tracked, but nothing is sent about it.
	visible := func(subjects []string) []string {
		return slices.DeleteFunc(slices.Clone(subjects), func(s string) bool {
			return st.snoozed(alertKey{in.Scope, in.Rule, s})
		})
	}
	send := func(e alertEmit, members []string) {
		e.Incident = out
		e.Incident.Members = members
		emits = append(emits, e)
	}
	emit := func(kind string, members []string) { send(alertEmit{Kind: kind}, members) }
	since := func(last time.Time, every time.Duration) bool {
		return last.IsZero() || !now.Before(last.Add(every))
	}
	// A join late enough to be news. Email's clock passes over a reminder,
	// which is the last message when both clocks were set together, and over
	// a time still to come, which a clock since put back left.
	newly := !out.Flapping && len(visible(joined)) > 0 && !now.Before(out.OpenedAt.Add(alertUpdateQuiet))
	reminded := !out.LastReminderAt.IsZero() && out.LastReminderAt.Equal(out.LastUpdateAt)
	emailDue := newly && alertEmailNow(alertEmit{Incident: out, Kind: alertKindUpdate}) &&
		(reminded || out.LastReminderAt.After(now) || since(out.LastReminderAt, alertUpdateQuiet)) &&
		(out.LastEmailUpdateAt.After(now) || since(out.LastEmailUpdateAt, alertUpdateEvery))
	switch {
	case closing:
		// One closed before its first message sends nothing (§6.2). Once
		// told, the clear always goes: a snooze only drops names from it.
		if in.Notified {
			emit(alertKindClear, visible(out.Members))
		}
	case !out.Notified:
		// Not notified past NotifyAt means every member was snoozed: the
		// fire goes out once one isn't.
		if v := visible(out.Members); !now.Before(out.NotifyAt) && len(v) > 0 {
			out.Notified = true
			out.LastReminderAt = now
			emit(alertKindFire, v)
		}
	case !now.Before(out.OpenedAt.Add(alertReminderEvery)) && since(out.LastReminderAt, alertReminderEvery) &&
		since(out.LastUpdateAt, alertReminderEvery) && len(visible(out.Members)) > 0:
		// The reminder lists every member, so it stands in for an update.
		out.LastReminderAt, out.LastUpdateAt = now, now
		emit(alertKindReminder, visible(out.Members))
		if emailDue {
			out.LastEmailUpdateAt = now
			send(alertEmit{Kind: alertKindUpdate, Joined: visible(joined), EmailOnly: true}, visible(out.Members))
		}
	case newly && since(out.LastReminderAt, alertUpdateQuiet) && since(out.LastUpdateAt, alertUpdateEvery):
		out.LastUpdateAt = now
		if emailDue {
			out.LastEmailUpdateAt = now
		}
		send(alertEmit{Kind: alertKindUpdate, Joined: visible(joined), NoEmail: !emailDue}, visible(out.Members))
	case emailDue:
		out.LastEmailUpdateAt = now
		send(alertEmit{Kind: alertKindUpdate, Joined: visible(joined), EmailOnly: true}, visible(out.Members))
	}
	return out, fires, emits
}

// sameAlertIncident reports whether a and b would store the same row.
func sameAlertIncident(a, b alertIncident) bool {
	return a.ID == b.ID && a.Scope == b.Scope && a.Rule == b.Rule && a.Level == b.Level &&
		a.OpenedAt.Equal(b.OpenedAt) && a.NotifyAt.Equal(b.NotifyAt) && a.LastSeenAt.Equal(b.LastSeenAt) &&
		a.ClosedAt.Equal(b.ClosedAt) && a.CloseReason == b.CloseReason && slices.Equal(a.Members, b.Members) &&
		a.Flapping == b.Flapping && a.Notified == b.Notified &&
		a.LastReminderAt.Equal(b.LastReminderAt) && a.LastUpdateAt.Equal(b.LastUpdateAt) &&
		a.LastEmailUpdateAt.Equal(b.LastEmailUpdateAt)
}
