package console

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// The incident step's tests are scripted timelines: stepSim plays the part
// of Task 8's pass, feeding each step's changed incidents back in as the
// next step's open set and keeping the flap history the way
// AlertStepInputs and CommitAlertStep do.

type stepSim struct {
	t            *testing.T
	now          time.Time
	open         []alertIncident
	history      []alertFire // the last hour, as AlertStepInputs keeps it
	fireCount    int
	nextID       int64
	snoozedUntil map[alertKey]time.Time
	emits        []simEmit // what Slack and a webhook are owed
	emailed      []simEmit // the updates email is owed
}

type simEmit struct {
	at time.Time
	alertEmit
}

func newStepSim(t *testing.T) *stepSim {
	return &stepSim{t: t, nextID: 1, snoozedUntil: map[alertKey]time.Time{}}
}

func diskKey(subject string) alertKey { return alertKey{"fleet", "disk_eta", subject} }

func firing(subject string) alertSignal {
	return alertSignal{Key: diskKey(subject), Level: "warning", Firing: true}
}

func quiet(subject string) alertSignal {
	return alertSignal{Key: diskKey(subject), Level: "warning"}
}

func gone(subject string) alertSignal {
	return alertSignal{Key: diskKey(subject), Level: "warning", Gone: true}
}

func (s *stepSim) snoozed(k alertKey) bool { return s.now.Before(s.snoozedUntil[k]) }

// recentFires is the flap history inside the last hour, as AlertStepInputs
// returns it.
func (s *stepSim) recentFires(now time.Time) map[alertKey][]time.Time {
	out := map[alertKey][]time.Time{}
	for _, f := range s.history {
		if !f.At.Before(now.Add(-alertFlapWindow)) {
			out[f.Key] = append(out[f.Key], f.At)
		}
	}
	return out
}

// step runs one pass at now and commits it: new incidents get ids, changed
// ones replace their old row, closed ones leave the open set. emits leaves
// out what only email is owed, which emailed keeps.
func (s *stepSim) step(now time.Time, sigs ...alertSignal) (changed []alertIncident, emits []alertEmit) {
	s.t.Helper()
	s.now = now
	changed, fires, emits := stepIncidents(s.open, s.recentFires(now), sigs, s.snoozed, now)
	for _, e := range emits {
		if e.Incident.ID == 0 {
			s.t.Fatalf("%v: %s emit for an unsaved incident (R-10)", now.Sub(alertT0), e.Kind)
		}
		if e.Kind == alertKindUpdate && !e.NoEmail {
			s.emailed = append(s.emailed, simEmit{now, e})
		}
		if !e.EmailOnly {
			s.emits = append(s.emits, simEmit{now, e})
		}
	}
	emits = slices.DeleteFunc(emits, func(e alertEmit) bool { return e.EmailOnly })
	s.fireCount += len(fires)
	s.history = slices.DeleteFunc(append(s.history, fires...), func(f alertFire) bool {
		return f.At.Before(now.Add(-alertFlapWindow))
	})
	s.open = mergeChanged(s.open, changed, &s.nextID)
	return changed, emits
}

// mergeChanged is what CommitAlertStep and the next AlertStepInputs do to
// the open set: insert ID 0 incidents with fresh ids, update the rest, and
// drop any that closed.
func mergeChanged(open, changed []alertIncident, nextID *int64) []alertIncident {
	out := slices.Clone(open)
	for _, c := range changed {
		if c.ID == 0 {
			c.ID = *nextID
			*nextID++
			out = append(out, c)
			continue
		}
		i := slices.IndexFunc(out, func(o alertIncident) bool { return o.ID == c.ID })
		if i < 0 {
			panic("changed incident not open")
		}
		out[i] = c
	}
	return slices.DeleteFunc(out, func(o alertIncident) bool { return !o.ClosedAt.IsZero() })
}

// run steps once a minute from minute `from` up to, not including, minute
// `to`, with the signals state gives for each minute.
func (s *stepSim) run(from, to int, state func(m int) []alertSignal) {
	s.t.Helper()
	for m := from; m < to; m++ {
		s.step(alertT0.Add(time.Duration(m)*time.Minute), state(m)...)
	}
}

func minute(m int) time.Time { return alertT0.Add(time.Duration(m) * time.Minute) }

// emitsAre checks every emit so far by minute, kind and members, and
// emailedAre every update owed to email.
func (s *stepSim) emitsAre(want ...simWant) { s.t.Helper(); s.are(s.emits, want) }

func (s *stepSim) emailedAre(want ...simWant) { s.t.Helper(); s.are(s.emailed, want) }

func (s *stepSim) are(emits []simEmit, want []simWant) {
	s.t.Helper()
	got := make([]simWant, len(emits))
	for i, e := range emits {
		got[i] = simWant{int(e.at.Sub(alertT0) / time.Minute), e.Kind, e.Incident.Members}
	}
	if len(got) != len(want) {
		s.t.Fatalf("emits = %v, want %v", got, want)
	}
	for i := range want {
		if got[i].minute != want[i].minute || got[i].kind != want[i].kind || !slices.Equal(got[i].members, want[i].members) {
			s.t.Fatalf("emits = %v, want %v", got, want)
		}
	}
}

type simWant struct {
	minute  int
	kind    string
	members []string
}

func TestStepGroupsStaggeredFiveBoxes(t *testing.T) {
	sim := newStepSim(t)
	boxes := []string{"b1", "b2", "b3", "b4", "b5"}
	sim.run(0, 30, func(m int) []alertSignal {
		var sigs []alertSignal
		for i, b := range boxes {
			if m >= i {
				sigs = append(sigs, firing(b))
			} else {
				sigs = append(sigs, quiet(b))
			}
		}
		return sigs
	})
	sim.emitsAre(simWant{5, "fire", boxes})
	if len(sim.open) != 1 || !sim.open[0].Notified || !sim.open[0].NotifyAt.Equal(minute(5)) {
		t.Fatalf("open = %+v, want one notified incident with NotifyAt at minute 5", sim.open)
	}
	if sim.fireCount != 5 {
		t.Fatalf("fires = %d, want one per box", sim.fireCount)
	}
}

func TestStepFireClearInsideWindowSilent(t *testing.T) {
	// Clearing at minute 5 is the step the fire would have gone out in: it
	// closes first, so nothing is sent.
	for _, clearAt := range []int{1, 3, 5} {
		sim := newStepSim(t)
		sim.run(0, 30, func(m int) []alertSignal {
			if m < clearAt {
				return []alertSignal{firing("b1")}
			}
			return []alertSignal{quiet("b1")}
		})
		sim.emitsAre()
		if len(sim.open) != 0 {
			t.Fatalf("clear at %d: open = %+v, want none", clearAt, sim.open)
		}
	}
}

func TestStepOneFireOneClear(t *testing.T) {
	// Two boxes that clear at different times: one fire, one clear, and
	// every step in between changes nothing.
	sim := newStepSim(t)
	var closed alertIncident
	for m := 0; m < 180; m++ {
		sigs := []alertSignal{firing("b1"), firing("b2")}
		if m >= 30 {
			sigs[0] = quiet("b1")
		}
		if m >= 60 {
			sigs[1] = quiet("b2")
		}
		changed, _ := sim.step(minute(m), sigs...)
		idle := m != 0 && m != 5 && m != 30 && m != 60
		if idle && len(changed) != 0 {
			t.Fatalf("minute %d: changed = %+v, want nothing", m, changed)
		}
		if m == 60 {
			if len(changed) != 1 {
				t.Fatalf("minute 60: changed = %+v, want the close", changed)
			}
			closed = changed[0]
		}
	}
	sim.emitsAre(simWant{5, "fire", []string{"b1", "b2"}}, simWant{60, "clear", []string{"b2"}})
	if !closed.ClosedAt.Equal(minute(60)) || closed.CloseReason != alertCloseCleared {
		t.Fatalf("closed = %+v, want closed at minute 60 as %q", closed, alertCloseCleared)
	}
}

func TestStepLateMemberUpdateHourly(t *testing.T) {
	// b2 joins inside the first 30 minutes: silent. b3 at 35 is the first
	// update; b4 at 50 is inside that hour: silent. b5 at 96 is the next,
	// and b6 at 100 is silent again.
	joins := map[string]int{"b1": 0, "b2": 10, "b3": 35, "b4": 50, "b5": 96, "b6": 100}
	order := []string{"b1", "b2", "b3", "b4", "b5", "b6"}
	sim := newStepSim(t)
	sim.run(0, 120, func(m int) []alertSignal {
		var sigs []alertSignal
		for _, b := range order {
			if m >= joins[b] {
				sigs = append(sigs, firing(b))
			}
		}
		return sigs
	})
	sim.emitsAre(
		simWant{5, "fire", []string{"b1"}},
		simWant{35, "update", order[:3]},
		simWant{96, "update", order[:5]},
	)
	if j := sim.emits[1].Joined; !slices.Equal(j, []string{"b3"}) {
		t.Fatalf("first update Joined = %v, want [b3]", j)
	}
	if j := sim.emits[2].Joined; !slices.Equal(j, []string{"b5"}) {
		t.Fatalf("second update Joined = %v, want [b5]", j)
	}
	if sim.emits[0].Joined != nil {
		t.Fatalf("fire Joined = %v, want none", sim.emits[0].Joined)
	}
}

func TestStepUpdateAfterLateFireWaits(t *testing.T) {
	// A fire held back by a snooze until 25 h starts its own quiet half
	// hour (R-19): b2 joining a minute later is folded in silently, and b3
	// joining 31 minutes after the fire is the first update.
	const fire = 25 * 60
	sim := newStepSim(t)
	sim.snoozedUntil[diskKey("b1")] = minute(fire)
	sim.run(0, fire+120, func(m int) []alertSignal {
		sigs := []alertSignal{firing("b1")}
		if m > fire {
			sigs = append(sigs, firing("b2"))
		}
		if m >= fire+31 {
			sigs = append(sigs, firing("b3"))
		}
		return sigs
	})
	sim.emitsAre(simWant{fire, "fire", []string{"b1"}}, simWant{fire + 31, "update", []string{"b1", "b2", "b3"}})
}

func TestStepFlappingAcrossIncidents(t *testing.T) {
	// b1 fires at minutes 0, 2 and 4, each fire cleared a minute later, so
	// the first two incidents close silently inside their 5 minutes. The
	// third fire is the third in an hour: that incident is flapping and is
	// held open through b1's clears and a later fire, and through b2
	// joining and leaving. It closes an hour after the last firing signal.
	firesAt := map[int]bool{0: true, 2: true, 4: true, 10: true}
	sim := newStepSim(t)
	for m := 0; m < 120; m++ {
		b1, b2 := quiet("b1"), quiet("b2")
		if firesAt[m] {
			b1 = firing("b1")
		}
		if m == 20 {
			b2 = firing("b2")
		}
		changed, _ := sim.step(minute(m), b1, b2)
		if m == 4 && (len(changed) != 1 || changed[0].ID != 0 || !changed[0].Flapping) {
			t.Fatalf("minute 4: changed = %+v, want a new incident marked flapping", changed)
		}
		if m < 4 && slices.ContainsFunc(changed, func(in alertIncident) bool { return in.Flapping }) {
			t.Fatalf("minute %d: flapping before the third fire: %+v", m, changed)
		}
	}
	sim.emitsAre(simWant{9, "fire", []string{"b1"}}, simWant{81, "clear", []string{"b2"}})
	for _, e := range sim.emits {
		if !e.Incident.Flapping || e.Incident.ID != 3 {
			t.Fatalf("emit %+v, want incident 3 marked flapping", e)
		}
	}
	if r := sim.emits[1].Incident.CloseReason; r != alertCloseCleared {
		t.Fatalf("close reason = %q, want %q", r, alertCloseCleared)
	}
	if sim.fireCount != 5 {
		t.Fatalf("fires = %d, want b1 four times and b2 once", sim.fireCount)
	}
}

func TestStepFlappingHeldOneHour(t *testing.T) {
	// The hold ends exactly an hour after the incident went quiet, not
	// before.
	sim := newStepSim(t)
	sim.run(0, 65, func(m int) []alertSignal {
		if m == 0 || m == 2 || m == 4 {
			return []alertSignal{firing("b1")}
		}
		return []alertSignal{quiet("b1")}
	})
	if len(sim.open) != 1 || !sim.open[0].Flapping {
		t.Fatalf("open at minute 64 = %+v, want the flapping incident", sim.open)
	}
	if !sim.open[0].LastSeenAt.Equal(minute(5)) {
		t.Fatalf("LastSeenAt = %v, want minute 5, when it went quiet", sim.open[0].LastSeenAt.Sub(alertT0))
	}
	changed, emits := sim.step(minute(65), quiet("b1"))
	if len(changed) != 1 || !changed[0].ClosedAt.Equal(minute(65)) || len(emits) != 1 || emits[0].Kind != "clear" {
		t.Fatalf("minute 65: changed %+v, emits %+v, want the close and its clear", changed, emits)
	}
}

func TestStepFlappingSurvivesGone(t *testing.T) {
	// b1 flaps and goes quiet; b2, firing alone, then goes gone. b1 fired
	// inside the hour, so the hold goes on and b1's next fire, 25 minutes
	// later, wakes the same incident instead of opening a new one.
	sim := newStepSim(t)
	sim.run(0, 120, func(m int) []alertSignal {
		b1 := quiet("b1")
		if m == 0 || m == 2 || m == 4 || m == 35 {
			b1 = firing("b1")
		}
		b2 := quiet("b2")
		switch {
		case m >= 10:
			b2 = gone("b2")
		case m >= 6:
			b2 = firing("b2")
		}
		return []alertSignal{b1, b2}
	})
	sim.emitsAre(simWant{9, "fire", []string{"b2"}}, simWant{96, "clear", []string{"b1"}})
	for _, e := range sim.emits {
		if e.Incident.ID != 3 {
			t.Fatalf("emit %+v, want both from incident 3", e)
		}
	}
	if r := sim.emits[1].Incident.CloseReason; r != alertCloseCleared {
		t.Fatalf("close reason = %q, want %q", r, alertCloseCleared)
	}
}

// Ruling R-39, the whole-branch review's timeline: A flaps, then fires for
// over an hour beside B. A stops while B still fires, so A leaves the
// incident; a minute later B goes gone. Nothing of A's last hour of fires
// is left to reconstruct the hold from, yet A has been clear for a minute
// only: the incident holds for an hour from when its last member left,
// and B, gone, is simply dropped.
func TestStepFlappingHoldSurvivesGoneAfterLongFire(t *testing.T) {
	sim := newStepSim(t)
	sim.run(0, 142, func(m int) []alertSignal {
		a := quiet("a")
		if m == 0 || m == 2 || (m >= 4 && m < 80 && m != 5) {
			a = firing("a")
		}
		b := quiet("b")
		switch {
		case m >= 81:
			b = gone("b")
		case m >= 10:
			b = firing("b")
		}
		if m == 140 && (len(sim.open) != 1 || !sim.open[0].quiet()) {
			t.Fatalf("minute 140: open %+v, want the incident still in its quiet hold", sim.open)
		}
		return []alertSignal{a, b}
	})
	sim.emitsAre(simWant{9, "fire", []string{"a"}}, simWant{141, "clear", nil})
	if len(sim.open) != 0 {
		t.Fatalf("open at minute 141: %+v, want it closed an hour after B left", sim.open)
	}
}

func TestStepDuplicateOpenClosed(t *testing.T) {
	sim := newStepSim(t)
	a := alertIncident{ID: 1, Scope: "fleet", Rule: "disk_eta", Level: "warning",
		OpenedAt: minute(0), NotifyAt: minute(5), Members: []string{"b1"}, Notified: true,
		LastReminderAt: minute(5), LastUpdateAt: minute(5)}
	b := a
	b.ID, b.Members = 2, []string{"b2"}
	sim.open, sim.nextID = []alertIncident{a, b}, 3
	changed, emits := sim.step(minute(10), firing("b1"), firing("b2"))
	if len(emits) != 0 || len(changed) != 2 {
		t.Fatalf("changed %+v, emits %+v, want both rows and no emit", changed, emits)
	}
	if c := changed[1]; c.ID != 2 || c.CloseReason != alertCloseDuplicate || !c.ClosedAt.Equal(minute(10)) {
		t.Fatalf("extra = %+v, want incident 2 closed as %q", c, alertCloseDuplicate)
	}
	if c := changed[0]; c.ID != 1 || !slices.Equal(c.Members, []string{"b1", "b2"}) {
		t.Fatalf("kept = %+v, want incident 1 taking b2", c)
	}
}

func TestStepDailyReminder(t *testing.T) {
	// Each reminder is 24 h after the last message. b2 joining a minute
	// after the first reminder is silent: the reminder reset the update
	// clock too. Email, which gets no reminder, is told of b2 at once.
	sim := newStepSim(t)
	const day = 24 * 60
	sim.run(0, 2*day+60, func(m int) []alertSignal {
		switch {
		case m >= 2*day+30:
			return []alertSignal{quiet("b1"), quiet("b2")}
		case m >= day+6:
			return []alertSignal{firing("b1"), firing("b2")}
		default:
			return []alertSignal{firing("b1")}
		}
	})
	both := []string{"b1", "b2"}
	sim.emitsAre(
		simWant{5, "fire", []string{"b1"}},
		simWant{day + 5, "reminder", []string{"b1"}},
		simWant{2*day + 5, "reminder", both},
		simWant{2*day + 30, "clear", both},
	)
	sim.emailedAre(simWant{day + 6, "update", both})
}

// Email's updates pass over the reminder: a member joining on its pass is
// emailed, and after that email keeps to one an hour as the others do.
func TestStepEmailUpdatesPassOverTheReminder(t *testing.T) {
	const r = 24*60 + 5 // the reminder
	sim := newStepSim(t)
	sim.run(0, r+200, func(m int) []alertSignal {
		sigs := []alertSignal{firing("b1")}
		for i, at := range []int{r, r + 30, r + 59, r + 65, r + 130} {
			if m >= at {
				sigs = append(sigs, firing(fmt.Sprintf("b%d", i+2)))
			}
		}
		return sigs
	})
	upTo := func(n int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("b%d", i+1))
		}
		return out
	}
	sim.emitsAre(
		simWant{5, "fire", upTo(1)},
		simWant{r, "reminder", upTo(2)},
		simWant{r + 65, "update", upTo(5)},
		simWant{r + 130, "update", upTo(6)},
	)
	sim.emailedAre(
		simWant{r, "update", upTo(2)},
		simWant{r + 65, "update", upTo(5)},
		simWant{r + 130, "update", upTo(6)},
	)

	// Email's own update holds back the next from email alone.
	sim = newStepSim(t)
	sim.run(0, r+100, func(m int) []alertSignal {
		sigs := []alertSignal{firing("b1")}
		for i, at := range []int{r + 40, r + 60} {
			if m >= at {
				sigs = append(sigs, firing(fmt.Sprintf("b%d", i+2)))
			}
		}
		return sigs
	})
	sim.emitsAre(simWant{5, "fire", upTo(1)}, simWant{r, "reminder", upTo(1)}, simWant{r + 60, "update", upTo(3)})
	sim.emailedAre(simWant{r + 40, "update", upTo(2)})
}

// A clock set days ahead and put right does not hold email's updates back
// until it catches up. Each step reads what the last one stored, so a restart
// changes nothing.
func TestStepEmailUpdateAfterTheClockIsPutBack(t *testing.T) {
	const r, ahead = 24*60 + 5, 9 * 24 * 60
	sim := newStepSim(t)
	sim.run(0, r, func(int) []alertSignal { return []alertSignal{firing("b1")} })
	sim.step(minute(ahead), firing("b1"), firing("b2"))
	sim.step(minute(r), firing("b1"), firing("b2"))
	sim.step(minute(r+1), firing("b1"), firing("b2"), firing("b3"))
	sim.step(minute(r+2), firing("b1"), firing("b2"), firing("b3"), firing("b4"))
	sim.emailedAre(simWant{ahead, "update", []string{"b1", "b2"}}, simWant{r + 1, "update", []string{"b1", "b2", "b3"}})
}

// A rule email hears of only in the digest is owed no update of its own.
func TestStepNoEmailUpdateForTheRest(t *testing.T) {
	sim := newStepSim(t)
	mem := func(b string) alertSignal {
		return alertSignal{Key: alertKey{"fleet", "mem", b}, Level: "warning", Firing: true}
	}
	sim.run(0, 24*60+30, func(m int) []alertSignal {
		if m < 24*60+5 {
			return []alertSignal{mem("b1")}
		}
		return []alertSignal{mem("b1"), mem("b2")}
	})
	sim.emailedAre()
}

func TestStepGoneCloses(t *testing.T) {
	t.Run("last member gone", func(t *testing.T) {
		sim := newStepSim(t)
		sim.run(0, 30, func(m int) []alertSignal {
			switch {
			case m < 10:
				return []alertSignal{firing("b1"), firing("b2")}
			case m < 20:
				return []alertSignal{firing("b1"), gone("b2")}
			default:
				return []alertSignal{gone("b1"), gone("b2")}
			}
		})
		sim.emitsAre(simWant{5, "fire", []string{"b1", "b2"}}, simWant{20, "clear", []string{"b1"}})
		if r := sim.emits[1].Incident.CloseReason; r != alertCloseGone {
			t.Fatalf("close reason = %q, want %q", r, alertCloseGone)
		}
		if len(sim.open) != 0 {
			t.Fatalf("open = %+v", sim.open)
		}
	})
	t.Run("gone before notify is silent", func(t *testing.T) {
		sim := newStepSim(t)
		sim.run(0, 30, func(m int) []alertSignal {
			if m < 2 {
				return []alertSignal{firing("b1")}
			}
			return []alertSignal{gone("b1")}
		})
		sim.emitsAre()
		if len(sim.open) != 0 {
			t.Fatalf("open = %+v", sim.open)
		}
	})
	t.Run("gone does not end a flapping hold", func(t *testing.T) {
		// Ruling R-39: b1 went quiet at minute 5, so the hold runs to
		// minute 65; going gone at 12 drops it from the members and
		// shortens nothing.
		sim := newStepSim(t)
		sim.run(0, 66, func(m int) []alertSignal {
			if m == 64 && len(sim.open) != 1 {
				t.Fatalf("minute 64: open %+v, want the hold", sim.open)
			}
			switch {
			case m == 0 || m == 2 || m == 4:
				return []alertSignal{firing("b1")}
			case m < 12:
				return []alertSignal{quiet("b1")}
			default:
				return []alertSignal{gone("b1")}
			}
		})
		sim.emitsAre(simWant{9, "fire", []string{"b1"}}, simWant{65, "clear", nil})
		if len(sim.open) != 0 {
			t.Fatalf("open = %+v", sim.open)
		}
	})
}

func TestStepSnoozeSuppresses(t *testing.T) {
	t.Run("snoozed fire waits, clear still goes", func(t *testing.T) {
		sim := newStepSim(t)
		sim.snoozedUntil[diskKey("b1")] = minute(30)
		sim.run(0, 30, func(int) []alertSignal { return []alertSignal{firing("b1")} })
		sim.emitsAre()
		if len(sim.open) != 1 || sim.open[0].Notified {
			t.Fatalf("open = %+v, want one tracked, unnotified incident", sim.open)
		}
		sim.run(30, 40, func(int) []alertSignal { return []alertSignal{firing("b1")} })
		sim.emitsAre(simWant{30, "fire", []string{"b1"}})
		// Snoozed again after the fire: the clear is still sent, naming
		// nobody.
		sim.snoozedUntil[diskKey("b1")] = minute(24 * 60)
		sim.run(40, 60, func(m int) []alertSignal {
			if m < 50 {
				return []alertSignal{firing("b1")}
			}
			return []alertSignal{quiet("b1")}
		})
		sim.emitsAre(simWant{30, "fire", []string{"b1"}}, simWant{50, "clear", nil})
	})
	t.Run("a snoozed last member keeps the clear", func(t *testing.T) {
		// fire [b1 b2], snooze b1, b2 clears, b1 clears: one clear.
		sim := newStepSim(t)
		sim.run(0, 60, func(m int) []alertSignal {
			if m == 10 {
				sim.snoozedUntil[diskKey("b1")] = minute(24 * 60)
			}
			b1, b2 := firing("b1"), firing("b2")
			if m >= 20 {
				b2 = quiet("b2")
			}
			if m >= 30 {
				b1 = quiet("b1")
			}
			return []alertSignal{b1, b2}
		})
		sim.emitsAre(simWant{5, "fire", []string{"b1", "b2"}}, simWant{30, "clear", nil})
	})
	t.Run("a snoozed member is left out", func(t *testing.T) {
		sim := newStepSim(t)
		sim.snoozedUntil[diskKey("b1")] = minute(24 * 60)
		sim.run(0, 60, func(m int) []alertSignal {
			if m < 40 {
				return []alertSignal{firing("b1")}
			}
			return []alertSignal{firing("b1"), firing("b2")}
		})
		// b1 alone is never sent; b2 joining makes the first message.
		sim.emitsAre(simWant{40, "fire", []string{"b2"}})
		if got := sim.open[0].Members; !slices.Equal(got, []string{"b1", "b2"}) {
			t.Fatalf("members = %v, want both still tracked", got)
		}
	})
	t.Run("a late fire starts the reminder clock", func(t *testing.T) {
		// Snoozed past a day: the fire at 30 h is not followed by a
		// reminder until 24 h after it.
		sim := newStepSim(t)
		sim.snoozedUntil[diskKey("b1")] = minute(30 * 60)
		sim.run(0, 55*60, func(int) []alertSignal { return []alertSignal{firing("b1")} })
		sim.emitsAre(simWant{30 * 60, "fire", []string{"b1"}}, simWant{54 * 60, "reminder", []string{"b1"}})
	})
}

func TestStepRestartNoDuplicate(t *testing.T) {
	// A console that commits a step and restarts runs the step again at the
	// same minute with the same signals. Every replay finds nothing to do.
	sim := newStepSim(t)
	state := func(m int) []alertSignal {
		sigs := []alertSignal{firing("b1"), quiet("b2"), quiet("b3")}
		if m >= 2 {
			sigs[1] = firing("b2")
		}
		if m >= 70 {
			sigs[2] = firing("b3")
		}
		if m >= 100 {
			sigs[1] = gone("b2")
		}
		if m >= 1600 {
			sigs[0], sigs[2] = quiet("b1"), quiet("b3")
		}
		return sigs
	}
	for m := 0; m < 1700; m++ {
		sigs := state(m)
		sim.step(minute(m), sigs...)
		changed, fires, emits := stepIncidents(sim.open, sim.recentFires(minute(m)), sigs, sim.snoozed, minute(m))
		if len(changed) != 0 || len(fires) != 0 || len(emits) != 0 {
			t.Fatalf("minute %d replay: changed %+v, fires %+v, emits %+v", m, changed, fires, emits)
		}
	}
	sim.emitsAre(
		simWant{5, "fire", []string{"b1", "b2"}},
		simWant{70, "update", []string{"b1", "b2", "b3"}},
		simWant{70 + 24*60, "reminder", []string{"b1", "b3"}},
		simWant{1600, "clear", []string{"b1", "b3"}},
	)
}

func TestStepDoesNotModifyOpen(t *testing.T) {
	in := alertIncident{ID: 7, Scope: "fleet", Rule: "disk_eta", Level: "warning",
		OpenedAt: minute(0), NotifyAt: minute(5), Members: []string{"b1", "b2"}}
	open := []alertIncident{in}
	stepIncidents(open, nil, []alertSignal{quiet("b1"), firing("b3")}, func(alertKey) bool { return false }, minute(6))
	if !slices.Equal(open[0].Members, []string{"b1", "b2"}) || open[0].Notified {
		t.Fatalf("open changed under the step: %+v", open[0])
	}
}

// TestStepInvariantsRandom (ruling R-18) runs 500 seeded three-day
// timelines over three boxes that fire, clear and go gone at random, with
// passes that miss a box and snoozes that come and go, and checks the
// noise rules' invariants after every step: (f) and (i) are the R-19
// update clocks.
func TestStepInvariantsRandom(t *testing.T) {
	const seeds, steps = 500, 3 * 24 * 60
	subjects := []string{"b1", "b2", "b3"}
	for seed := range seeds {
		if err := runStepInvariants(t, uint64(seed), steps, subjects); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

func runStepInvariants(t *testing.T, seed uint64, steps int, subjects []string) error {
	rng := rand.New(rand.NewPCG(seed, 0))
	// Each seed picks how often a box changes state, from steady to
	// flapping hard.
	flip := []float64{0.002, 0.02, 0.2}[seed%3]
	const (
		off = iota
		on
		vanished
	)
	state := map[string]int{}
	sim := newStepSim(t)
	notified := map[int64]bool{}
	lastMsg := map[int64]time.Time{}
	lastReminder := map[int64]time.Time{}
	lastUpdate := map[int64]time.Time{}
	// The R-19 clocks: the last fire or reminder, the last update or
	// reminder.
	lastFireOrReminder := map[int64]time.Time{}
	lastUpdateOrReminder := map[int64]time.Time{}
	cleared := map[int64]bool{}
	// Email's own: its last update and the fire.
	lastEmailed, firedAt := map[int64]time.Time{}, map[int64]time.Time{}
	// lastFiring is the last pass with a firing signal for the group: a
	// flapping incident closes only an hour after it (ruling R-39).
	var lastFiring time.Time

	for m := range steps {
		now := minute(m)
		var sigs []alertSignal
		for _, b := range subjects {
			switch {
			case state[b] == vanished:
				if rng.Float64() < 0.01 {
					state[b] = off
				}
			case rng.Float64() < 0.0005:
				state[b] = vanished
			case rng.Float64() < flip:
				state[b] ^= 1
			}
			if rng.Float64() < 0.002 {
				sim.snoozedUntil[diskKey(b)] = now.Add(time.Duration(rng.IntN(36*60)) * time.Minute)
			}
			if rng.Float64() < 0.2 {
				continue // this pass has no report for b
			}
			switch state[b] {
			case on:
				sigs = append(sigs, firing(b))
			case off:
				sigs = append(sigs, quiet(b))
			default:
				sigs = append(sigs, gone(b))
			}
		}

		before, emailed := slices.Clone(sim.open), len(sim.emailed)
		changed, emits := sim.step(now, sigs...) // (h) is checked in step
		// (k) email is owed an update for a visible join exactly when the
		// incident is told, not flapping, half an hour past opening and its
		// fire, and an hour past its last, whatever reminders went.
		for _, was := range before {
			i := slices.IndexFunc(sim.open, func(in alertIncident) bool { return in.ID == was.ID })
			if i < 0 {
				continue // closed
			}
			in, joined := sim.open[i], false
			for _, m := range in.firingMembers() {
				joined = joined || (!slices.Contains(was.firingMembers(), m) && !sim.snoozed(diskKey(m)))
			}
			last, has := lastEmailed[in.ID]
			want := joined && was.Notified && !in.Flapping && now.Sub(in.OpenedAt) >= alertUpdateQuiet &&
				now.Sub(firedAt[in.ID]) >= alertUpdateQuiet && (!has || now.Sub(last) >= alertUpdateEvery)
			if got := len(sim.emailed) > emailed; got != want {
				return fmt.Errorf("minute %d: email owed an update = %v, want %v", m, got, want)
			}
			if want {
				lastEmailed[in.ID] = now
			}
		}
		if slices.ContainsFunc(sigs, func(sg alertSignal) bool { return sg.Firing && !sg.Gone }) {
			lastFiring = now
		}

		// (a) one open incident per (scope, rule).
		if len(sim.open) > 1 {
			return fmt.Errorf("minute %d: %d open incidents", m, len(sim.open))
		}
		clears := map[int64]int{}
		for _, e := range emits {
			id := e.Incident.ID
			switch e.Kind {
			case alertKindFire:
				if notified[id] { // (b)
					return fmt.Errorf("minute %d: second fire for incident %d", m, id)
				}
				if now.Before(e.Incident.NotifyAt) { // (d)
					return fmt.Errorf("minute %d: fire for incident %d before NotifyAt", m, id)
				}
				notified[id], firedAt[id] = true, now
				lastFireOrReminder[id] = now
			case alertKindReminder:
				if !notified[id] || now.Sub(lastMsg[id]) < alertReminderEvery { // (e)
					return fmt.Errorf("minute %d: reminder for incident %d %v after its last message", m, id, now.Sub(lastMsg[id]))
				}
				if r, ok := lastReminder[id]; ok && now.Sub(r) < alertReminderEvery {
					return fmt.Errorf("minute %d: reminders for incident %d %v apart", m, id, now.Sub(r))
				}
				lastReminder[id] = now
				lastFireOrReminder[id], lastUpdateOrReminder[id] = now, now
			case alertKindUpdate:
				if !notified[id] {
					return fmt.Errorf("minute %d: update for unannounced incident %d", m, id)
				}
				if u, ok := lastUpdate[id]; ok && now.Sub(u) < alertUpdateEvery { // (f)
					return fmt.Errorf("minute %d: updates for incident %d %v apart", m, id, now.Sub(u))
				}
				if u, ok := lastUpdateOrReminder[id]; ok && now.Sub(u) < alertUpdateEvery { // (f)
					return fmt.Errorf("minute %d: update for incident %d %v after its last update or reminder", m, id, now.Sub(u))
				}
				if f, ok := lastFireOrReminder[id]; ok && now.Sub(f) < alertUpdateQuiet { // (i)
					return fmt.Errorf("minute %d: update for incident %d %v after its last fire or reminder", m, id, now.Sub(f))
				}
				lastUpdate[id] = now
				lastUpdateOrReminder[id] = now
			case alertKindClear:
				clears[id]++
			}
			lastMsg[id] = now
		}
		// (c) a notified incident that closes sends exactly one clear, and
		// nothing else sends one.
		closing := map[int64]bool{}
		for _, c := range changed {
			if c.ID == 0 || c.ClosedAt.IsZero() {
				continue
			}
			closing[c.ID] = true
			// (j) a flapping incident closes only after an hour with no
			// firing signal for its (scope, rule), however its members left.
			if c.Flapping && c.CloseReason != alertCloseDuplicate && now.Sub(lastFiring) < alertFlapHold {
				return fmt.Errorf("minute %d: flapping incident %d closed %v after the last firing signal", m, c.ID, now.Sub(lastFiring))
			}
			want := 0
			if notified[c.ID] {
				want = 1
			}
			if clears[c.ID] != want || cleared[c.ID] {
				return fmt.Errorf("minute %d: incident %d closed (notified %v) with %d clears", m, c.ID, notified[c.ID], clears[c.ID])
			}
			cleared[c.ID] = true
		}
		for id := range clears {
			if !closing[id] {
				return fmt.Errorf("minute %d: clear for incident %d, which did not close", m, id)
			}
		}
		// (g) the same pass run again on what it committed is idle.
		c2, f2, e2 := stepIncidents(sim.open, sim.recentFires(now), sigs, sim.snoozed, now)
		if len(c2) != 0 || len(f2) != 0 || len(e2) != 0 {
			return fmt.Errorf("minute %d replay: changed %+v, fires %+v, emits %+v", m, c2, f2, e2)
		}
	}
	return nil
}
