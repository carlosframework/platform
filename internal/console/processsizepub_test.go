package console

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

// The matrix test's fixed points. Every start state is at revision 5 (none
// at 0: it is no row), an event's revision is 7, an incident was detected
// at psT0 and the event happens at psT1.
var (
	psT0 = time.Unix(1_800_000_000, 0)
	psT1 = psT0.Add(time.Hour)
)

// psRows is the matrix's eight rows: the seven states, with removed split
// into the unconfirmed removal ("removed?") and the confirmed one.
var psRows = []string{"none", "owed", "published", "dropped", "repair-pending", "repaired", "removed?", "removed"}

// psRowStart is a representative state of each row.
func psRowStart(row string) psPublication {
	switch row {
	case "none":
		return psPublication{}
	case "owed":
		return psPublication{State: psStateOwed, Revision: 5}
	case "published":
		return psPublication{State: psStatePublished, Revision: 5, ConfirmedAt: psT0}
	case "dropped":
		return psPublication{State: psStateDropped, Revision: 5, DetectedAt: psT0, Missing: []string{"sidekiq"}}
	case "repair-pending":
		return psPublication{State: psStateRepairPending, Revision: 5, DetectedAt: psT0, Missing: []string{"sidekiq"}}
	case "repaired":
		return psPublication{State: psStateRepaired, Revision: 5, DetectedAt: psT0, ConfirmedAt: psT0, Missing: []string{"sidekiq"}}
	case "removed?":
		return psPublication{State: psStateRemoved, Revision: 5, DetectedAt: psT0, Removed: []string{"sidekiq=12g"}}
	case "removed":
		return psPublication{State: psStateRemoved, Revision: 5, DetectedAt: psT0, ConfirmedAt: psT0, Removed: []string{"sidekiq=12g"}}
	}
	panic("no such row " + row)
}

// psRowOf is the matrix row p is in.
func psRowOf(p psPublication) string {
	switch {
	case p.State == psStateNone:
		return "none"
	case p.State == psStateRemoved && p.ConfirmedAt.IsZero():
		return "removed?"
	}
	return string(p.State)
}

// psMatrixEvent is the event of kind the matrix test sends.
func psMatrixEvent(kind psEventKind) psEvent {
	ev := psEvent{Kind: kind, Now: psT1}
	switch kind {
	case psRecorded, psPublished, psRepairStarted:
		ev.Revision = 7
	case psSeenBucketDiffers, psSeenRecordedMissing:
		ev.Missing = []string{"mail-jobs"}
	case psSeenRecordedExtra:
		ev.Extra = []string{"mail-jobs=8g"}
	}
	return ev
}

// psWantMatrix is the transition matrix, cell for cell as the task brief
// and spec §6.2 give it. A cell is the next state and, after " / ", the
// action: RR psRepublishRecorded, RN psRepublishNext, MA psMarkAbsent. "="
// is the same state; "(N)", "(M)" and "(R)" mean the state takes the
// event's revision; ", absent" sets the absent flag.
var psWantMatrix = map[string]map[psEventKind]string{
	"none": {
		psRecorded: "owed(N)", psPublished: "=", psPublishFailed: "=", psRepairStarted: "=", psSeenMatch: "=",
		psSeenBucketDiffers: "dropped / RR", psSeenRecordedMissing: "dropped / RN", psSeenRecordedExtra: "removed? / RN", psSeenAbsent: "owed, absent / MA",
	},
	"owed": {
		psRecorded: "owed(N)", psPublished: "published(M)", psPublishFailed: "=", psRepairStarted: "=", psSeenMatch: "published",
		psSeenBucketDiffers: "= / RR", psSeenRecordedMissing: "dropped / RN", psSeenRecordedExtra: "removed? / RN", psSeenAbsent: "owed, absent / MA",
	},
	"published": {
		psRecorded: "owed(N)", psPublished: "=", psPublishFailed: "=", psRepairStarted: "=", psSeenMatch: "=",
		psSeenBucketDiffers: "dropped / RR", psSeenRecordedMissing: "dropped / RN", psSeenRecordedExtra: "removed? / RN", psSeenAbsent: "owed, absent / MA",
	},
	"dropped": {
		psRecorded: "repair-pending(N)", psPublished: "repaired(M)", psPublishFailed: "=", psRepairStarted: "repair-pending(R)", psSeenMatch: "repaired",
		psSeenBucketDiffers: "= / RR", psSeenRecordedMissing: "= / RN", psSeenRecordedExtra: "removed? / RN", psSeenAbsent: "owed, absent / MA",
	},
	"repair-pending": {
		psRecorded: "repair-pending(N)", psPublished: "repaired(M)", psPublishFailed: "=", psRepairStarted: "repair-pending(R)", psSeenMatch: "repaired",
		psSeenBucketDiffers: "= / RR", psSeenRecordedMissing: "= / RN", psSeenRecordedExtra: "removed? / RN", psSeenAbsent: "owed, absent / MA",
	},
	"repaired": {
		psRecorded: "owed(N)", psPublished: "=", psPublishFailed: "=", psRepairStarted: "=", psSeenMatch: "=",
		psSeenBucketDiffers: "dropped / RR", psSeenRecordedMissing: "dropped / RN", psSeenRecordedExtra: "removed? / RN", psSeenAbsent: "owed, absent / MA",
	},
	"removed?": {
		psRecorded: "removed?(N)", psPublished: "removed(M)", psPublishFailed: "=", psRepairStarted: "removed?(R)", psSeenMatch: "removed",
		psSeenBucketDiffers: "= / RR", psSeenRecordedMissing: "= / RN", psSeenRecordedExtra: "= / RN", psSeenAbsent: "owed, absent / MA",
	},
	"removed": {
		psRecorded: "owed(N)", psPublished: "=", psPublishFailed: "=", psRepairStarted: "=", psSeenMatch: "=",
		psSeenBucketDiffers: "dropped / RR", psSeenRecordedMissing: "dropped / RN", psSeenRecordedExtra: "removed? / RN", psSeenAbsent: "owed, absent / MA",
	},
}

// psWantDetected is the detection time after each cell: "-" none, "keep"
// the start state's, "now" the event's. An open incident (dropped,
// repair-pending, removed?) keeps its time through everything but an
// absent object; a settled one (repaired, removed) keeps it until a new
// incident, which is dated anew, or a recorded revision, which goes to owed.
var psWantDetected = map[string]map[psEventKind]string{
	"none": {
		psRecorded: "-", psPublished: "-", psPublishFailed: "-", psRepairStarted: "-", psSeenMatch: "-",
		psSeenBucketDiffers: "now", psSeenRecordedMissing: "now", psSeenRecordedExtra: "now", psSeenAbsent: "-",
	},
	"owed": {
		psRecorded: "-", psPublished: "-", psPublishFailed: "-", psRepairStarted: "-", psSeenMatch: "-",
		psSeenBucketDiffers: "-", psSeenRecordedMissing: "now", psSeenRecordedExtra: "now", psSeenAbsent: "-",
	},
	"published": {
		psRecorded: "-", psPublished: "-", psPublishFailed: "-", psRepairStarted: "-", psSeenMatch: "-",
		psSeenBucketDiffers: "now", psSeenRecordedMissing: "now", psSeenRecordedExtra: "now", psSeenAbsent: "-",
	},
	"dropped": {
		psRecorded: "keep", psPublished: "keep", psPublishFailed: "keep", psRepairStarted: "keep", psSeenMatch: "keep",
		psSeenBucketDiffers: "keep", psSeenRecordedMissing: "keep", psSeenRecordedExtra: "keep", psSeenAbsent: "-",
	},
	"repair-pending": {
		psRecorded: "keep", psPublished: "keep", psPublishFailed: "keep", psRepairStarted: "keep", psSeenMatch: "keep",
		psSeenBucketDiffers: "keep", psSeenRecordedMissing: "keep", psSeenRecordedExtra: "keep", psSeenAbsent: "-",
	},
	"repaired": {
		psRecorded: "-", psPublished: "keep", psPublishFailed: "keep", psRepairStarted: "keep", psSeenMatch: "keep",
		psSeenBucketDiffers: "now", psSeenRecordedMissing: "now", psSeenRecordedExtra: "now", psSeenAbsent: "-",
	},
	"removed?": {
		psRecorded: "keep", psPublished: "keep", psPublishFailed: "keep", psRepairStarted: "keep", psSeenMatch: "keep",
		psSeenBucketDiffers: "keep", psSeenRecordedMissing: "keep", psSeenRecordedExtra: "keep", psSeenAbsent: "-",
	},
	"removed": {
		psRecorded: "-", psPublished: "keep", psPublishFailed: "keep", psRepairStarted: "keep", psSeenMatch: "keep",
		psSeenBucketDiffers: "now", psSeenRecordedMissing: "now", psSeenRecordedExtra: "now", psSeenAbsent: "-",
	},
}

// psWantCell reads one cell of psWantMatrix against its start state and
// event.
func psWantCell(t *testing.T, cell string, start psPublication, ev psEvent) (row string, rev uint64, absent bool, actions []psAction) {
	t.Helper()
	state, action, hasAction := strings.Cut(cell, " / ")
	if hasAction {
		a, ok := map[string]psAction{"RR": psRepublishRecorded, "RN": psRepublishNext, "MA": psMarkAbsent}[action]
		if !ok {
			t.Fatalf("cell %q: no such action", cell)
		}
		actions = []psAction{a}
	}
	state, absent = strings.CutSuffix(state, ", absent")
	rev = start.Revision
	for _, suffix := range []string{"(N)", "(M)", "(R)"} {
		if s, ok := strings.CutSuffix(state, suffix); ok {
			state, rev = s, ev.Revision
		}
	}
	if state == "=" {
		state = psRowOf(start)
	}
	if !slices.Contains(psRows, state) {
		t.Fatalf("cell %q: no such state", cell)
	}
	return state, rev, absent, actions
}

// The matrix is total: every state against every event kind, 72 cells, each
// with its state, revision, detection time and actions (spec §6.2, ruling
// 7). A missing cell fails, and so does a state or an event kind the
// function knows and the matrix does not.
func TestNextProcessSizePublicationIsTotal(t *testing.T) {
	if len(psRows) != 8 || len(psEventKinds) != 9 {
		t.Fatalf("%d rows by %d event kinds, want 8 by 9", len(psRows), len(psEventKinds))
	}
	// The eight rows are the function's seven states, removed twice.
	var states []psState
	for _, row := range psRows {
		if s := psRowStart(row).State; !slices.Contains(states, s) {
			states = append(states, s)
		}
	}
	if !slices.Equal(states, psStates) {
		t.Fatalf("the rows cover %q, the function knows %q", states, psStates)
	}
	cells := 0
	for _, m := range []map[string]map[psEventKind]string{psWantMatrix, psWantDetected} {
		if len(m) != len(psRows) {
			t.Fatalf("a matrix literal has %d rows, want %d", len(m), len(psRows))
		}
	}
	for _, row := range psRows {
		for _, kind := range psEventKinds {
			cell, ok := psWantMatrix[row][kind]
			detected, okDetected := psWantDetected[row][kind]
			if !ok || !okDetected {
				t.Errorf("%s x %s: no cell", row, kind)
				continue
			}
			cells++
			start, ev := psRowStart(row), psMatrixEvent(kind)
			if got := psRowOf(start); got != row {
				t.Fatalf("the start state of row %s is in row %s", row, got)
			}
			wantRow, wantRev, wantAbsent, wantActions := psWantCell(t, cell, start, ev)
			wantDetected := map[string]time.Time{"-": {}, "keep": start.DetectedAt, "now": ev.Now}[detected]
			if detected == "keep" && start.DetectedAt.IsZero() {
				t.Fatalf("%s x %s: keeps a detection time the row does not have", row, kind)
			}

			before := psClone(start)
			got, actions := nextProcessSizePublication(start, ev)
			if !psEqual(start, before) {
				t.Errorf("%s x %s: the function changed its argument: %+v", row, kind, start)
			}
			if psRowOf(got) != wantRow || got.Revision != wantRev || got.Absent != wantAbsent {
				t.Errorf("%s x %s = %s(%d) absent %v, want %s(%d) absent %v [%s]",
					row, kind, psRowOf(got), got.Revision, got.Absent, wantRow, wantRev, wantAbsent, cell)
			}
			if !got.DetectedAt.Equal(wantDetected) {
				t.Errorf("%s x %s: detected %v, want %v (%s)", row, kind, got.DetectedAt, wantDetected, detected)
			}
			if !slices.Equal(actions, wantActions) {
				t.Errorf("%s x %s: actions %q, want %q", row, kind, actions, wantActions)
			}
			// "=" with no revision is the state untouched, lists and times
			// included, unless the observation found an object or an entry.
			if cell == "=" && !psEqual(got, start) {
				t.Errorf("%s x %s: an unchanged cell changed the state: %+v, want %+v", row, kind, got, start)
			}
			psCheckInvariants(t, row+" x "+string(kind), got)
		}
	}
	if cells != 72 {
		t.Fatalf("%d cells checked, want 72", cells)
	}
}

// psCheckInvariants holds what is true of every state the function returns.
func psCheckInvariants(t *testing.T, name string, p psPublication) {
	t.Helper()
	confirmed := p.State == psStatePublished || p.State == psStateRepaired || psRowOf(p) == "removed"
	if confirmed == p.ConfirmedAt.IsZero() {
		t.Errorf("%s: %s with confirmation time %v", name, psRowOf(p), p.ConfirmedAt)
	}
	incident := p.State == psStateDropped || p.State == psStateRepairPending || p.State == psStateRepaired || p.State == psStateRemoved
	if incident == p.DetectedAt.IsZero() {
		t.Errorf("%s: %s with detection time %v", name, psRowOf(p), p.DetectedAt)
	}
	if !incident && (len(p.Missing) != 0 || len(p.Removed) != 0) {
		t.Errorf("%s: %s names entries: missing %q, removed %q", name, psRowOf(p), p.Missing, p.Removed)
	}
	if p.Absent && p.State != psStateOwed {
		t.Errorf("%s: %s is absent; only owed can be", name, psRowOf(p))
	}
	if !slices.IsSorted(p.Missing) || !slices.IsSorted(p.Removed) {
		t.Errorf("%s: unsorted lists: missing %q, removed %q", name, p.Missing, p.Removed)
	}
}

func psClone(p psPublication) psPublication {
	p.Missing, p.Removed = slices.Clone(p.Missing), slices.Clone(p.Removed)
	return p
}

func psEqual(a, b psPublication) bool {
	return a.State == b.State && a.Revision == b.Revision && a.Absent == b.Absent &&
		a.DetectedAt.Equal(b.DetectedAt) && a.ConfirmedAt.Equal(b.ConfirmedAt) &&
		slices.Equal(a.Missing, b.Missing) && slices.Equal(a.Removed, b.Removed)
}

// The three rules that live in an event's fields and not in its kind
// (pre-flight ruling C20), each against every row.
func TestNextProcessSizePublicationFieldRules(t *testing.T) {
	for _, row := range psRows {
		start := psRowStart(row)

		// SeenAbsent with nothing wanted: the state is untouched, and the
		// answer is still today's confirmed absence.
		got, actions := nextProcessSizePublication(start, psEvent{Kind: psSeenAbsent, WantedEmpty: true, Now: psT1})
		if !psEqual(got, start) || !slices.Equal(actions, []psAction{psMarkAbsent}) {
			t.Errorf("%s x SeenAbsent, nothing wanted = %+v %q, want the state unchanged and mark-absent", row, got, actions)
		}

		// Published(M) below the state's revision moves nothing: a late
		// confirmation of a revision that was overtaken.
		got, actions = nextProcessSizePublication(start, psEvent{Kind: psPublished, Revision: 4, Now: psT1})
		if !psEqual(got, start) || actions != nil {
			t.Errorf("%s x Published(4) below revision 5 = %+v %q, want no change", row, got, actions)
		}
		// At the state's own revision it moves exactly as the matrix says.
		got, _ = nextProcessSizePublication(start, psEvent{Kind: psPublished, Revision: start.Revision, Now: psT1})
		wantRow, _, _, _ := psWantCell(t, psWantMatrix[row][psPublished], start, psEvent{Revision: start.Revision})
		if psRowOf(got) != wantRow || got.Revision != start.Revision {
			t.Errorf("%s x Published at its own revision = %s(%d), want %s(%d)", row, psRowOf(got), got.Revision, wantRow, start.Revision)
		}

		// Extra together with Missing is one SeenRecordedExtra: a removal,
		// one republish, and both lists kept.
		got, actions = nextProcessSizePublication(start, psEvent{Kind: psSeenRecordedExtra,
			Missing: []string{"mail-jobs"}, Extra: []string{"zeta=4g", "alpha=8g"}, Now: psT1})
		if psRowOf(got) != "removed?" || !slices.Equal(actions, []psAction{psRepublishNext}) {
			t.Errorf("%s x SeenRecordedExtra with missing = %s %q, want removed? and one republish-next", row, psRowOf(got), actions)
		}
		wantMissing, wantRemoved := []string{"mail-jobs"}, []string{"alpha=8g", "zeta=4g"}
		if start.open() {
			// An open incident keeps what it already named.
			wantMissing = psMerge(start.Missing, wantMissing)
			wantRemoved = psMerge(start.Removed, wantRemoved)
		}
		if !slices.Equal(got.Missing, wantMissing) || !slices.Equal(got.Removed, wantRemoved) {
			t.Errorf("%s x SeenRecordedExtra with missing: missing %q removed %q, want %q and %q", row, got.Missing, got.Removed, wantMissing, wantRemoved)
		}
	}
}

// A state or an event kind this build does not know changes nothing and
// asks for nothing, and an event with no time cannot confirm a removal.
func TestNextProcessSizePublicationUnknowns(t *testing.T) {
	for _, row := range psRows {
		start := psRowStart(row)
		got, actions := nextProcessSizePublication(start, psEvent{Kind: "seen-something-new", Revision: 9, Now: psT1})
		if !psEqual(got, start) || actions != nil {
			t.Errorf("%s x an unknown kind = %+v %q", row, got, actions)
		}
	}
	odd := psPublication{State: "half-published", Revision: 5}
	for _, kind := range psEventKinds {
		got, actions := nextProcessSizePublication(odd, psMatrixEvent(kind))
		if !psEqual(got, odd) || actions != nil {
			t.Errorf("an unknown state x %s = %+v %q", kind, got, actions)
		}
	}
	got, _ := nextProcessSizePublication(psRowStart("removed?"), psEvent{Kind: psSeenMatch})
	if psRowOf(got) != "removed?" {
		t.Errorf("a match with no time confirmed the removal: %+v", got)
	}
}

// psStep is one event of a sequence and everything expected after it.
type psStep struct {
	ev       psEvent
	row      string
	rev      uint64
	actions  []psAction
	detected time.Time
	absent   bool
	missing  []string
	removed  []string
}

func psRun(t *testing.T, start psPublication, steps []psStep) psPublication {
	t.Helper()
	st := start
	for i, step := range steps {
		var actions []psAction
		st, actions = nextProcessSizePublication(st, step.ev)
		if psRowOf(st) != step.row || st.Revision != step.rev || st.Absent != step.absent {
			t.Fatalf("step %d (%s): %s(%d) absent %v, want %s(%d) absent %v", i, step.ev.Kind, psRowOf(st), st.Revision, st.Absent, step.row, step.rev, step.absent)
		}
		if !slices.Equal(actions, step.actions) {
			t.Fatalf("step %d (%s): actions %q, want %q", i, step.ev.Kind, actions, step.actions)
		}
		if !st.DetectedAt.Equal(step.detected) {
			t.Fatalf("step %d (%s): detected %v, want %v", i, step.ev.Kind, st.DetectedAt, step.detected)
		}
		if !slices.Equal(st.Missing, step.missing) || !slices.Equal(st.Removed, step.removed) {
			t.Fatalf("step %d (%s): missing %q removed %q, want %q and %q", i, step.ev.Kind, st.Missing, st.Removed, step.missing, step.removed)
		}
		psCheckInvariants(t, "step "+string(step.ev.Kind), st)
	}
	return st
}

// The sequences the door, the re-sign and the GET produce between them,
// each with every intermediate state and action.
func TestProcessSizePublicationSequences(t *testing.T) {
	at := func(n int) time.Time { return psT0.Add(time.Duration(n) * time.Minute) }
	published5 := psPublication{State: psStatePublished, Revision: 5, ConfirmedAt: psT0}
	sidekiq, sidekiq12g := []string{"sidekiq"}, []string{"sidekiq=12g"}
	rr, rn, ma := []psAction{psRepublishRecorded}, []psAction{psRepublishNext}, []psAction{psMarkAbsent}

	t.Run("an ordinary publish fails and the re-sign publishes it", func(t *testing.T) {
		// Never dropped, and no detection time at any step.
		end := psRun(t, published5, []psStep{
			{ev: psEvent{Kind: psRecorded, Revision: 6, Now: at(1)}, row: "owed", rev: 6},
			{ev: psEvent{Kind: psPublishFailed, Now: at(2)}, row: "owed", rev: 6},
			{ev: psEvent{Kind: psSeenBucketDiffers, Missing: sidekiq, Now: at(3)}, row: "owed", rev: 6, actions: rr},
			{ev: psEvent{Kind: psPublished, Revision: 6, Now: at(4)}, row: "published", rev: 6},
		})
		if !end.ConfirmedAt.Equal(at(4)) {
			t.Fatalf("confirmed at %v, want %v", end.ConfirmedAt, at(4))
		}
	})

	t.Run("a repair loses its swap, then an ordinary PUT at N+1", func(t *testing.T) {
		psRun(t, published5, []psStep{
			{ev: psEvent{Kind: psSeenRecordedMissing, Missing: sidekiq, Now: at(1)}, row: "dropped", rev: 5, actions: rn, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psRepairStarted, Revision: 6, Now: at(2)}, row: "repair-pending", rev: 6, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psPublishFailed, Now: at(3)}, row: "repair-pending", rev: 6, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psRecorded, Revision: 7, Now: at(4)}, row: "repair-pending", rev: 7, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psPublished, Revision: 7, Now: at(5)}, row: "repaired", rev: 7, detected: at(1), missing: sidekiq},
		})
	})

	t.Run("a bucket-only drop is repaired at the recorded revision", func(t *testing.T) {
		psRun(t, published5, []psStep{
			{ev: psEvent{Kind: psSeenBucketDiffers, Missing: sidekiq, Now: at(1)}, row: "dropped", rev: 5, actions: rr, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psRepairStarted, Revision: 5, Now: at(2)}, row: "repair-pending", rev: 5, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psPublished, Revision: 5, Now: at(3)}, row: "repaired", rev: 5, detected: at(1), missing: sidekiq},
		})
	})

	t.Run("a bucket-only repair fails once", func(t *testing.T) {
		psRun(t, published5, []psStep{
			{ev: psEvent{Kind: psSeenBucketDiffers, Missing: sidekiq, Now: at(1)}, row: "dropped", rev: 5, actions: rr, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psRepairStarted, Revision: 5, Now: at(2)}, row: "repair-pending", rev: 5, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psPublishFailed, Now: at(3)}, row: "repair-pending", rev: 5, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psSeenBucketDiffers, Missing: sidekiq, Now: at(4)}, row: "repair-pending", rev: 5, actions: rr, detected: at(1), missing: sidekiq},
			{ev: psEvent{Kind: psPublished, Revision: 5, Now: at(5)}, row: "repaired", rev: 5, detected: at(1), missing: sidekiq},
		})
	})

	t.Run("a publish landed and its state write did not", func(t *testing.T) {
		psRun(t, psPublication{State: psStateOwed, Revision: 6}, []psStep{
			{ev: psEvent{Kind: psSeenMatch, Now: at(1)}, row: "published", rev: 6},
		})
		psRun(t, psPublication{State: psStateRepairPending, Revision: 6, DetectedAt: at(0), Missing: sidekiq}, []psStep{
			{ev: psEvent{Kind: psSeenMatch, Now: at(1)}, row: "repaired", rev: 6, detected: at(0), missing: sidekiq},
		})
	})

	t.Run("a restored console database", func(t *testing.T) {
		// The table is empty and there is no publication row; the recorded
		// policy still carries sidekiq=12g.
		end := psRun(t, psPublication{}, []psStep{
			{ev: psEvent{Kind: psSeenRecordedExtra, Extra: sidekiq12g, Now: at(1)}, row: "removed?", rev: 0, actions: rn, detected: at(1), removed: sidekiq12g},
			{ev: psEvent{Kind: psRepairStarted, Revision: 6, Now: at(2)}, row: "removed?", rev: 6, detected: at(1), removed: sidekiq12g},
			{ev: psEvent{Kind: psPublished, Revision: 6, Now: at(3)}, row: "removed", rev: 6, detected: at(1), removed: sidekiq12g},
		})
		if v := end.view(); v == nil || v.State != "removed" || !slices.Equal(v.Removed, sidekiq12g) || v.Revision != 6 {
			t.Fatalf("the removal's view = %+v, want removed at 6 naming %q", v, sidekiq12g)
		}
		// A later drop from removed is a drop of its own, dated when seen.
		psRun(t, end, []psStep{
			{ev: psEvent{Kind: psSeenBucketDiffers, Missing: []string{"mail-jobs"}, Now: at(9)}, row: "dropped", rev: 6, actions: rr, detected: at(9), missing: []string{"mail-jobs"}},
		})
	})

	t.Run("a failed first publication with no object", func(t *testing.T) {
		psRun(t, psPublication{}, []psStep{
			{ev: psEvent{Kind: psRecorded, Revision: 1, Now: at(1)}, row: "owed", rev: 1},
			{ev: psEvent{Kind: psPublishFailed, Now: at(2)}, row: "owed", rev: 1},
			{ev: psEvent{Kind: psSeenAbsent, Now: at(3)}, row: "owed", rev: 1, actions: ma, absent: true},
			{ev: psEvent{Kind: psSeenAbsent, Now: at(4)}, row: "owed", rev: 1, actions: ma, absent: true},
			{ev: psEvent{Kind: psRecorded, Revision: 2, Now: at(5)}, row: "owed", rev: 2, absent: true},
			{ev: psEvent{Kind: psPublished, Revision: 2, Now: at(6)}, row: "published", rev: 2},
		})
	})

	t.Run("a second drop after a repair is dated when it is seen", func(t *testing.T) {
		repaired := psPublication{State: psStateRepaired, Revision: 6, DetectedAt: at(1), ConfirmedAt: at(2), Missing: sidekiq}
		// With an ordinary write between the two drops.
		psRun(t, repaired, []psStep{
			{ev: psEvent{Kind: psRecorded, Revision: 7, Now: at(3)}, row: "owed", rev: 7},
			{ev: psEvent{Kind: psPublished, Revision: 7, Now: at(4)}, row: "published", rev: 7},
			{ev: psEvent{Kind: psSeenRecordedMissing, Missing: []string{"mail-jobs"}, Now: at(50)}, row: "dropped", rev: 7, actions: rn, detected: at(50), missing: []string{"mail-jobs"}},
		})
		// And with none.
		psRun(t, repaired, []psStep{
			{ev: psEvent{Kind: psSeenRecordedMissing, Missing: []string{"mail-jobs"}, Now: at(50)}, row: "dropped", rev: 6, actions: rn, detected: at(50), missing: []string{"mail-jobs"}},
		})
	})
}

// The wire view: nothing for the plain cases, and only the fields a state
// has.
func TestProcessSizePublicationView(t *testing.T) {
	for _, p := range []psPublication{{}, {State: psStatePublished, Revision: 5, ConfirmedAt: psT0}} {
		if v := p.view(); v != nil {
			t.Errorf("%q has a view: %+v", p.State, v)
		}
	}
	for _, c := range []struct {
		p    psPublication
		want string
	}{
		{psPublication{State: psStateOwed, Revision: 3}, `{"state":"owed","revision":3}`},
		{psPublication{State: psStateOwed, Absent: true}, `{"state":"owed","absent":true}`},
		{psPublication{State: psStateDropped, Revision: 5, DetectedAt: psT0, Missing: []string{"sidekiq"}},
			`{"state":"dropped","revision":5,"detected_at":"2027-01-15T08:00:00Z","missing":["sidekiq"]}`},
		{psPublication{State: psStateRemoved, Revision: 6, DetectedAt: psT0, ConfirmedAt: psT1, Removed: []string{"sidekiq=12g"}},
			`{"state":"removed","revision":6,"detected_at":"2027-01-15T08:00:00Z","confirmed":true,"removed":["sidekiq=12g"]}`},
		// The unconfirmed removal is told apart by the missing "confirmed".
		{psPublication{State: psStateRemoved, Revision: 5, DetectedAt: psT0, Removed: []string{"sidekiq=12g"}},
			`{"state":"removed","revision":5,"detected_at":"2027-01-15T08:00:00Z","removed":["sidekiq=12g"]}`},
		{psPublication{State: psStateRepairPending, Revision: 6, DetectedAt: psT0, Missing: []string{"sidekiq"}},
			`{"state":"repair-pending","revision":6,"detected_at":"2027-01-15T08:00:00Z","missing":["sidekiq"]}`},
		{psPublication{State: psStateRepaired, Revision: 6, DetectedAt: psT0, ConfirmedAt: psT1, Missing: []string{"sidekiq"}},
			`{"state":"repaired","revision":6,"detected_at":"2027-01-15T08:00:00Z","confirmed":true,"missing":["sidekiq"]}`},
	} {
		b, err := json.Marshal(c.p.view())
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != c.want {
			t.Errorf("view of %+v =\n%s, want\n%s", c.p, b, c.want)
		}
	}
	// The view owns its lists.
	p := psPublication{State: psStateDropped, Revision: 5, DetectedAt: psT0, Missing: []string{"sidekiq"}}
	p.view().Missing[0] = "changed"
	if p.Missing[0] != "sidekiq" {
		t.Fatal("the view shares the state's list")
	}
}
