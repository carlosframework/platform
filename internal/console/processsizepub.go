package console

import (
	"slices"
	"time"
)

// The publication state of an app's process sizes (#1743, spec §6.2, ruling
// 7). The console keeps, per app lifetime, one state for the process sizes
// it has published in the signed app policy, and nextProcessSizePublication
// is the only place that decides a change of it. The door, the re-sign and
// the policy GET each turn what they did or saw into a psEvent, apply it
// here, and store the result by compare-and-set (processsizes_store.go).
//
// The function is pure and total: every state has a defined result for
// every event, and the result depends on nothing but its two arguments.

// psState is a publication state. The unconfirmed removal has no name of
// its own: it is psStateRemoved with a zero ConfirmedAt.
type psState string

const (
	// psStateNone: nothing is known. It is stored as no row.
	psStateNone psState = ""
	// psStateOwed: a revision this console recorded is not confirmed
	// published. A bucket that differs is then a publication still owed,
	// never a drop.
	psStateOwed psState = "owed"
	// psStatePublished: the object was put and the console's row was marked
	// synced.
	psStatePublished psState = "published"
	// psStateDropped: after a confirmed publication, the bucket or the
	// recorded policy lacks a wanted entry: an older console wrote.
	psStateDropped psState = "dropped"
	// psStateRepairPending: a repair is recorded and not confirmed.
	psStateRepairPending psState = "repair-pending"
	// psStateRepaired: the repair is confirmed; the detection time is the
	// drop's.
	psStateRepaired psState = "repaired"
	// psStateRemoved: the recorded policy carried sizes the table lacks, and
	// the table is the authority, so they are removed from the policy.
	psStateRemoved psState = "removed"
)

// psStates is every state, in the matrix's order.
var psStates = []psState{psStateNone, psStateOwed, psStatePublished, psStateDropped, psStateRepairPending, psStateRepaired, psStateRemoved}

func (s psState) valid() bool { return slices.Contains(psStates, s) }

// psPublication is one app lifetime's publication state.
type psPublication struct {
	State psState
	// Revision is the policy revision the state is about: the one recorded,
	// published or being repaired.
	Revision uint64
	// DetectedAt is when the drop or removal now shown was first seen. It is
	// zero in none, owed and published.
	DetectedAt time.Time
	// ConfirmedAt is when the publication was confirmed. It is zero in every
	// state that is not confirmed, so psStateRemoved with a zero ConfirmedAt
	// is the unconfirmed removal.
	ConfirmedAt time.Time
	// Missing names the wanted workers a policy was seen without; Removed
	// names the entries (worker=size) a policy carried and the table did
	// not. Both are sorted, and both belong to the incident DetectedAt dates.
	Missing, Removed []string
	// Absent: the app has no policy object in the bucket. Only owed has it.
	Absent bool
}

// unconfirmedRemoval reports the matrix's "removed?" row.
func (p psPublication) unconfirmedRemoval() bool {
	return p.State == psStateRemoved && p.ConfirmedAt.IsZero()
}

// open reports an incident that is not settled: a drop or a removal seen
// and not yet confirmed repaired. An open incident keeps its detection time
// and its lists whatever is seen next; a settled one does not, so a drop
// found after a confirmed repair is dated when it was found.
func (p psPublication) open() bool {
	return p.State == psStateDropped || p.State == psStateRepairPending || p.unconfirmedRemoval()
}

// psEventKind is what happened or was seen.
type psEventKind string

const (
	// psRecorded: the console recorded revision Revision, carrying the
	// table's set, and has not published it yet.
	psRecorded psEventKind = "recorded"
	// psPublished: revision Revision, carrying the table's set, was put and
	// the console's row was marked synced.
	psPublished psEventKind = "published"
	// psPublishFailed: a publication, or its synced mark, failed.
	psPublishFailed psEventKind = "publish-failed"
	// psRepairStarted: a repair at revision Revision is about to be
	// published: the recorded revision again, or a new one.
	psRepairStarted psEventKind = "repair-started"
	// psSeenMatch: the table, the recorded policy and the bucket's verified
	// policy carry the same set.
	psSeenMatch psEventKind = "seen-match"
	// psSeenBucketDiffers: the recorded policy carries the table's set and
	// the bucket's does not.
	psSeenBucketDiffers psEventKind = "seen-bucket-differs"
	// psSeenRecordedMissing: the recorded policy lacks a wanted entry.
	psSeenRecordedMissing psEventKind = "seen-recorded-missing"
	// psSeenRecordedExtra: the recorded policy carries an entry the table
	// lacks. It wins over psSeenRecordedMissing when both are true.
	psSeenRecordedExtra psEventKind = "seen-recorded-extra"
	// psSeenAbsent: the bucket has no policy object for the app.
	psSeenAbsent psEventKind = "seen-absent"
)

// psEventKinds is every event kind, in the matrix's order.
var psEventKinds = []psEventKind{psRecorded, psPublished, psPublishFailed, psRepairStarted, psSeenMatch,
	psSeenBucketDiffers, psSeenRecordedMissing, psSeenRecordedExtra, psSeenAbsent}

// psEvent is one event. Revision belongs to psRecorded, psPublished and
// psRepairStarted. Missing (worker names) and Extra (worker=size) belong to
// the three observations that differ. WantedEmpty belongs to psSeenAbsent.
// Now is the time of the event; every caller sets it, because it dates a
// detection and a confirmation.
type psEvent struct {
	Kind           psEventKind
	Revision       uint64
	Missing, Extra []string
	WantedEmpty    bool
	Now            time.Time
}

// psAction is what the caller owes after an event.
type psAction string

const (
	// psRepublishRecorded: publish the recorded revision again. No new
	// revision and no audit row.
	psRepublishRecorded psAction = "republish-recorded"
	// psRepublishNext: sign the table's set at the next revision, with an
	// audit row.
	psRepublishNext psAction = "republish-next"
	// psMarkAbsent: today's confirmed absence. The object is never created.
	psMarkAbsent psAction = "mark-absent"
)

// nextProcessSizePublication is the state after ev, and what the caller
// owes. It is the whole rule (spec §6.2):
//
//	state            Recorded(N)        Published(M)  PublishFailed  RepairStarted(R)   SeenMatch
//	none             owed(N)            =             =              =                  =
//	owed             owed(N)            published(M)  =              =                  published
//	published        owed(N)            =             =              =                  =
//	dropped          repair-pending(N)  repaired(M)   =              repair-pending(R)  repaired
//	repair-pending   repair-pending(N)  repaired(M)   =              repair-pending(R)  repaired
//	repaired         owed(N)            =             =              =                  =
//	removed?         removed?(N)        removed(M)    =              removed?(R)        removed
//	removed          owed(N)            =             =              =                  =
//
//	state            SeenBucketDiffers  SeenRecordedMissing  SeenRecordedExtra  SeenAbsent
//	none             dropped / RR       dropped / RN         removed? / RN      owed, absent / MA
//	owed             = / RR             dropped / RN         removed? / RN      owed, absent / MA
//	published        dropped / RR       dropped / RN         removed? / RN      owed, absent / MA
//	dropped          = / RR             = / RN               removed? / RN      owed, absent / MA
//	repair-pending   = / RR             = / RN               removed? / RN      owed, absent / MA
//	repaired         dropped / RR       dropped / RN         removed? / RN      owed, absent / MA
//	removed?         = / RR             = / RN               = / RN             owed, absent / MA
//	removed          dropped / RR       dropped / RN         removed? / RN      owed, absent / MA
//
// "removed?" is the unconfirmed removal, "=" is the same state, RR is
// psRepublishRecorded, RN is psRepublishNext and MA is psMarkAbsent.
//
// The rules the fields follow:
//
//   - Published(M) moves a state only when M is at least its revision.
//   - SeenAbsent with nothing wanted changes nothing, and still answers MA.
//   - The detection time is set on entering dropped or removed? from a state
//     with no open incident, and is kept, with the lists, until the
//     incident's confirmation is itself replaced: by a new drop or removal,
//     which is dated anew, or by a recorded revision, which goes to owed.
//   - An observation of an open incident adds what it saw to the lists and
//     never takes an entry away.
//   - The confirmation time is set on entering published, repaired and
//     removed, and is zero everywhere else. An event with a zero Now cannot
//     confirm a removal: it stays removed?.
//   - Absent is set by SeenAbsent and cleared by a publication and by every
//     observation that found an object.
//
// A state or an event kind this build does not know changes nothing and
// asks for nothing.
func nextProcessSizePublication(st psPublication, ev psEvent) (psPublication, []psAction) {
	if !st.State.valid() {
		return st, nil
	}
	switch ev.Kind {
	case psRecorded:
		if st.open() {
			next := st
			next.Revision = ev.Revision
			if st.State == psStateDropped {
				next.State = psStateRepairPending
			}
			return next, nil
		}
		return psPublication{State: psStateOwed, Revision: ev.Revision, Absent: st.Absent}, nil
	case psPublished:
		if ev.Revision < st.Revision {
			return st, nil
		}
		return st.confirmed(ev.Revision, ev.Now), nil
	case psSeenMatch:
		return st.confirmed(st.Revision, ev.Now), nil
	case psRepairStarted:
		if !st.open() {
			return st, nil
		}
		next := st
		next.Revision = ev.Revision
		if st.State == psStateDropped {
			next.State = psStateRepairPending
		}
		return next, nil
	case psSeenBucketDiffers:
		if st.State == psStateOwed {
			next := st
			next.Absent = false
			return next, []psAction{psRepublishRecorded}
		}
		return st.incident(psStateDropped, ev), []psAction{psRepublishRecorded}
	case psSeenRecordedMissing:
		return st.incident(psStateDropped, ev), []psAction{psRepublishNext}
	case psSeenRecordedExtra:
		return st.incident(psStateRemoved, ev), []psAction{psRepublishNext}
	case psSeenAbsent:
		if ev.WantedEmpty {
			return st, []psAction{psMarkAbsent}
		}
		return psPublication{State: psStateOwed, Revision: st.Revision, Absent: true}, []psAction{psMarkAbsent}
	}
	// psPublishFailed, and any kind this build does not know.
	return st, nil
}

// confirmed is p once a publication carrying the table's set is known to
// be in the bucket, at revision rev: owed is published, a drop is repaired
// and an unconfirmed removal is confirmed. Every other state is settled
// already and is returned as it is.
func (p psPublication) confirmed(rev uint64, now time.Time) psPublication {
	switch {
	case p.State == psStateOwed:
		return psPublication{State: psStatePublished, Revision: rev, ConfirmedAt: now}
	case p.State == psStateDropped || p.State == psStateRepairPending:
		p.State = psStateRepaired
	case p.unconfirmedRemoval():
	default:
		return p
	}
	p.Revision, p.ConfirmedAt, p.Absent = rev, now, false
	return p
}

// incident is p after an observation that differs: a drop (to is
// psStateDropped) or a removal (psStateRemoved). An open incident keeps its
// state, except that a removal seen during a drop makes it a removal; it
// keeps its detection time and gains the observation's entries. Any other
// state starts a new incident at ev.Now.
func (p psPublication) incident(to psState, ev psEvent) psPublication {
	if !p.open() {
		return psPublication{State: to, Revision: p.Revision, DetectedAt: ev.Now,
			Missing: psMerge(nil, ev.Missing), Removed: psMerge(nil, ev.Extra)}
	}
	if to == psStateRemoved {
		p.State = psStateRemoved
	}
	p.ConfirmedAt, p.Absent = time.Time{}, false
	p.Missing, p.Removed = psMerge(p.Missing, ev.Missing), psMerge(p.Removed, ev.Extra)
	return p
}

// psSame reports whether a and b are the same stored state: every field as
// the store keeps it, times to the second. A caller that would write a
// state equal to the one it read writes nothing.
func psSame(a, b psPublication) bool {
	return a.State == b.State && a.Revision == b.Revision && a.Absent == b.Absent &&
		psUnix(a.DetectedAt) == psUnix(b.DetectedAt) && psUnix(a.ConfirmedAt) == psUnix(b.ConfirmedAt) &&
		slices.Equal(a.Missing, b.Missing) && slices.Equal(a.Removed, b.Removed)
}

// psMerge is the sorted union of a and b in a slice of its own, nil when
// both are empty.
func psMerge(a, b []string) []string {
	if len(a)+len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	out = append(append(out, a...), b...)
	slices.Sort(out)
	return slices.Compact(out)
}

// processSizePublicationView is the publication state on the wire: the
// policy GET's reply and the status reply.
type processSizePublicationView struct {
	State      string    `json:"state"`
	Revision   uint64    `json:"revision,omitempty"`
	DetectedAt time.Time `json:"detected_at,omitzero"`
	// Confirmed: the repair or the removal is known to be in the bucket.
	// It is what tells a removal that is published ("removed", confirmed)
	// from one that is only decided ("removed", not confirmed).
	Confirmed bool     `json:"confirmed,omitempty"`
	Missing   []string `json:"missing,omitempty"`
	Removed   []string `json:"removed,omitempty"`
	Absent    bool     `json:"absent,omitempty"`
}

// view is p for the wire, its time in UTC. Nothing known and a confirmed
// publication are the plain case and have no view.
func (p psPublication) view() *processSizePublicationView {
	if p.State == psStateNone || p.State == psStatePublished {
		return nil
	}
	return &processSizePublicationView{State: string(p.State), Revision: p.Revision, DetectedAt: p.DetectedAt.UTC(), Confirmed: !p.ConfirmedAt.IsZero(),
		Missing: slices.Clone(p.Missing), Removed: slices.Clone(p.Removed), Absent: p.Absent}
}

// processSizePublicationRow is one app's publication state in the status
// layout reply: the app, by its account's sqid, and its view.
type processSizePublicationRow struct {
	Account string `json:"account"`
	App     string `json:"app"`
	processSizePublicationView
}
