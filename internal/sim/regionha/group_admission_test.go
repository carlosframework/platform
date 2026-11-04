package regionha

import (
	"context"
	"errors"
	"math/rand"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/groupadmission"
	"github.com/carlosframework/platform/internal/lbhealth"
)

// The receipt and attempt fields survive process replacement. They model the
// Task 3 journal, not an extra authority source for root or lease takeover.
type groupMember struct {
	state                            *groupadmission.State
	health                           *lbhealth.State
	phase                            string
	deadline                         time.Time
	inServiceAt                      time.Time
	receipt, unknown, failed         bool
	attempts, returns                int
	firstDirect                      bool
	maintenance                      string
	writes                           int
	desired, minimum, maximum, total int
}

func (w *world) groupBoot(b *box) {
	b.Group = &groupMember{state: &groupadmission.State{}, health: &lbhealth.State{}, phase: "Pending:Wait", deadline: w.now().Add(900 * time.Second), desired: len(w.boxes), minimum: len(w.boxes), maximum: len(w.boxes), total: len(w.boxes)}
	w.event("group-boot")
}
func (w *world) groupFacts(b *box) {
	g := b.Group
	g.state.Observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, RolePublished: true, TerminationStarted: true})
	g.health.SetHosting(true)
	g.health.MapLoaded()
	g.health.KeyLoaded()
	g.health.CertsLoaded()
	w.groupBeat(b)
}
func (w *world) groupBeat(b *box) {
	g := b.Group
	g.health.EdgeBeat(w.now())
	g.health.RefreshAttempted(w.now())
	at := w.now()
	g.health.SetActivator(func() time.Time { return at })
}
func (w *world) groupHealthy(b *box) bool {
	return b.Agent == agentUp && len(b.Group.health.Failing(w.now())) == 0
}

type groupCompletion func(context.Context, groupadmission.Launch) error

func (f groupCompletion) Complete(c context.Context, l groupadmission.Launch) error { return f(c, l) }

func (w *world) groupAdmit(b *box, outcome string) {
	g := b.Group
	if g.failed || g.unknown || !w.now().Before(g.deadline) && !g.receipt {
		return
	}
	complete := groupCompletion(func(context.Context, groupadmission.Launch) error {
		if !w.groupHealthy(b) {
			w.fail("A1", "completion while local health failed")
		}
		if g.receipt {
			return nil
		}
		if g.attempts == 4 {
			return errors.New("exhausted")
		}
		g.attempts++
		switch outcome {
		case "rejected":
			w.event("group-hook-rejected")
			return errors.New("rejected")
		case "lost":
			g.unknown = true
			g.phase = "InService"
			g.inServiceAt = w.now()
			w.event("group-response-lost")
			return errors.New("unknown")
		}
		g.receipt = true
		g.phase = "InService"
		g.inServiceAt = w.now()
		w.event("group-hook-completed")
		return nil
	})
	_ = g.state.Admit(context.Background(), &groupadmission.Launch{Group: "group", Hook: "launch", Instance: b.Self.IID}, complete, func() bool { return !on("group-failed-health-completion") || w.groupHealthy(b) })
	if g.state.Admitted() {
		w.event("group-admitted")
	}
}
func (w *world) groupAllowed(b *box) bool { return b.Group == nil || b.Group.state.Admitted() }

// Maintenance has fixed total/max membership and a separate return action.
// No drain is modeled: entry requires no local work, then an explicit operator
// Standby/deregistration readback before mutation and a fresh process check.
func (w *world) groupStandby(b *box) bool {
	g := b.Group
	if g == nil || !g.state.Admitted() || g.phase != "InService" || len(b.Entries) != 0 {
		return false
	}
	peerReady := false
	for _, peer := range w.boxes {
		if peer != b && peer.Group != nil && peer.Group.state.Admitted() && w.groupHealthy(peer) {
			peerReady = true
		}
		if peer != b && peer.Group != nil && peer.Group.maintenance != "" {
			return false
		}
	}
	if !peerReady {
		return false
	}
	g.minimum--
	g.desired--
	g.writes += 2
	g.phase = "Standby"
	g.maintenance = "mutation"
	g.state.Close()
	g.state = &groupadmission.State{}
	g.health = &lbhealth.State{}
	b.PID = w.newPID()
	w.event("group-maintenance-mutation")
	return true
}
func (w *world) groupReturn(b *box, pending, lose bool) {
	g := b.Group
	if g.maintenance == "mutation" {
		if !g.state.Admitted() || !w.groupHealthy(b) {
			return
		}
		g.maintenance = "verify"
	}
	if g.maintenance == "verify" {
		g.desired++
		g.writes++
		g.maintenance = "return"
		g.phase = "InService"
		if pending {
			g.phase = "Pending:Wait"
		}
		if lose {
			w.event("group-exit-response-lost")
			return
		}
	}
	if g.maintenance != "return" {
		return
	}
	if !g.state.Admitted() || !w.groupHealthy(b) {
		g.maintenance = "failed"
		w.event("group-return-failed")
		return
	}
	if g.phase == "Pending:Wait" {
		// Receipt only suppresses the ORIGINAL box completion. Task 7 owns this.
		g.returns++
		g.phase = "InService"
		w.event("group-return-continue")
	} else {
		w.event("group-return-no-hook")
	}
	g.minimum++
	g.writes++
	g.maintenance = "revoked"
	if g.total != len(w.boxes) || g.maximum != g.total || g.minimum != g.total || g.desired != g.total || g.writes != 4 {
		w.fail("T1", "maintenance changed membership or replayed a write")
	}
}

func groupAdmissionWitness(t *testing.T, w *world) {
	b := w.boxes[0]
	w.groupBoot(b)
	w.wake(b, w.hosts[0], wakeOpts{}, nil)
	w.check()
}
func groupHealthWitness(t *testing.T, w *world) {
	b := w.boxes[0]
	w.groupBoot(b)
	w.groupFacts(b)
	b.Group.health.SetActivator(nil)
	w.groupAdmit(b, "")
}
func TestGroupAdmissionModel(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *world)
	}{{"pre-admission-service", groupAdmissionWitness}, {"failed-health-completion", groupHealthWitness}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWitness()
			tc.run(t, w)
			if len(w.violations) > 0 {
				t.Fatal(w.violations)
			}
		})
	}
}

func runGroupScenario(parent *world, seed int64) {
	w := newWorldN(seed, rand.New(rand.NewSource(seed)), 2+int(seed%4), []string{"group-host"})
	w.scripted = true
	a, b := w.boxes[0], w.boxes[1]
	w.groupBoot(a)
	w.groupBoot(b)
	// Deliver to the existing duty model before admission; Started is not
	// permission to import, deliver or acknowledge.
	d := newDutyWorld(w, seed)
	d.chaos = false
	if len(d.boxes) < 3 {
		d.addBox(2)
	}
	d.boxes[1].admission = a.Group.state
	d.terminate(0)
	for i := 0; i < 5; i++ {
		d.tick()
	}
	s := d.boxes[1].scans[0]
	if s != nil || d.boxes[1].receipts != 2 {
		w.fail("I6", "closed member imported or acknowledged departure")
	}
	w.event("group-pre-admission-departure")
	// Shuffle startup facts; no partial prefix can serve or complete.
	facts := []groupadmission.Facts{{EnvLoaded: true}, {Reconciled: true}, {RolePublished: true}, {TerminationStarted: true}}
	for _, i := range w.rng.Perm(len(facts)) {
		a.Group.state.Observe(facts[i])
		w.groupAdmit(a, "")
		w.wake(a, w.hosts[0], wakeOpts{}, nil)
		w.advance(1)
	}
	w.groupFacts(a)
	outcome := ""
	switch seed % 4 {
	case 0:
		outcome = "lost"
	case 1:
		outcome = "rejected"
	}
	for i := 0; i < 4; i++ {
		w.groupAdmit(a, outcome)
	}
	if outcome != "" {
		attempts := a.Group.attempts
		// New process retains ambiguous/exhausted journal state.
		a.Group.state = &groupadmission.State{}
		d.boxes[1].admission = a.Group.state
		w.groupFacts(a)
		w.groupAdmit(a, outcome)
		if a.Group.attempts != attempts {
			w.fail("A1", "restart reset hook attempt journal")
		}
		if a.Group.state.Admitted() {
			w.fail("A1", "failed boot admitted")
		}
		for i := 0; i < 5; i++ {
			d.tick()
		}
		if d.boxes[1].receipts < 3 || d.boxes[1].scans[0] != nil {
			w.fail("I6", "closed redelivery gained duty authority")
		}
		w.event("group-closed-redelivery")
		w.advance(16)
		w.groupProviderStep(a)
		if !w.isTerminated(a) {
			w.fail("A1", "failed boot was not replaced after deadline/health grace")
		}
		d.terminate(1)
	} else {
		// First actual service is direct, before any NLB observation. A hang
		// doesn't grant takeover; confirmation still waits out the existing lease.
		w.wake(a, w.hosts[0], wakeOpts{}, nil)
		if a.Entries[w.hosts[0]] == nil {
			w.fail("I5", "admitted direct service did not start")
		}
		a.Group.firstDirect = true
		w.event("group-first-direct-service")
		w.hang(a, ttlTicks+10)
		w.groupFacts(b)
		w.groupAdmit(b, "")
		w.advance(3)
		w.groupProviderStep(a)
		if !w.isTerminated(a) {
			w.fail("I5", "hung first service was not replaced after health grace")
		}
		if w.wake(b, w.hosts[0], wakeOpts{}, nil) == "served" {
			w.fail("I3", "termination skipped remaining lease")
		}
		w.advance(ttlTicks + 12)
		w.groupBeat(b)
		w.wake(b, w.hosts[0], wakeOpts{}, nil)
		if b.Entries[w.hosts[0]] == nil {
			w.fail("I5", "first-service hang did not recover after lease and confirmation")
		}
		w.event("group-first-direct-hang-recovered")
	}
	// Existing I6 model finishes the retained journal, using real CanAdopt,
	// DecideDuty and CanCompleteDeparture. A failed recipient does not ack it.
	// Every surviving group recipient either admitted above or retains its
	// closed gate. The other eligible fixed recipient can finish a failed boot's work.
	for i := 0; i < 260; i++ {
		d.tick()
	}
	d.checkDelivered()
	// Separate idle same-iid transaction; no simulated drain completion.
	m := newWorldN(seed, rand.New(rand.NewSource(seed)), 2, []string{"maintenance"})
	m.scripted = true
	member := m.boxes[0]
	m.groupBoot(m.boxes[1])
	m.groupFacts(m.boxes[1])
	m.groupAdmit(m.boxes[1], "")
	m.groupBoot(member)
	m.groupFacts(member)
	m.groupAdmit(member, "")
	if !m.groupStandby(member) {
		m.fail("T1", "could not enter maintenance")
	}
	m.advance(16)
	m.groupProviderStep(member)
	if member.Group.phase != "Standby" {
		m.fail("T1", "unready timeout left Standby")
	}
	m.groupFacts(member)
	m.groupAdmit(member, "")
	pending := seed%2 == 0
	m.groupReturn(member, pending, true)
	m.groupBeat(member)
	m.groupReturn(member, pending, false)
	if member.Group.attempts != 1 || member.Group.returns != map[bool]int{false: 0, true: 1}[pending] {
		m.fail("T1", "original receipt suppressed return or repeated boot completion")
	}
	for _, x := range []*world{w, m} {
		for k, v := range x.events {
			parent.events[k] += v
		}
		for _, v := range x.violations {
			parent.violations = append(parent.violations, v)
		}
		parent.trace = append(parent.trace, x.trace...)
	}
}

func init() {
	allRules = append(allRules, "group-pre-admission-service", "group-failed-health-completion")
	witnesses = append(witnesses, witness{rule: "group-pre-admission-service", needs: "group-pre-admission-service", want: "A1", run: groupAdmissionWitness}, witness{rule: "group-failed-health-completion", needs: "group-failed-health-completion", want: "A1", run: groupHealthWitness})
}
func TestGroupSimulationScenarios(t *testing.T) {
	events := map[string]int{}
	for seed := int64(1); seed <= 16; seed++ {
		w := newWitness()
		runGroupScenario(w, seed)
		for k, v := range w.events {
			events[k] += v
		}
		if len(w.violations) > 0 {
			t.Errorf("seed %d: %v", seed, w.violations)
		}
	}
	for _, event := range []string{"group-boot", "group-pre-admission-departure", "group-closed-receive", "group-closed-redelivery", "group-hook-rejected", "group-response-lost", "group-default-abandon", "group-admitted", "group-first-direct-service", "group-first-direct-hang-recovered", "group-unhealthy-replacement", "group-maintenance-mutation", "group-return-no-hook", "group-return-continue", "group-exit-response-lost"} {
		if events[event] == 0 {
			t.Errorf("scenario never reached %s", event)
		}
	}
}

// Provider timing is model time, not a claim about measured AWS replacement.
// Lost success is already InService: replacement follows failed health, not
// a fictitious default ABANDON of a completed hook. S3 is never an input.
func (w *world) groupProviderStep(b *box) {
	g := b.Group
	if g.phase == "Standby" || w.isTerminated(b) {
		return
	}
	if g.phase == "Pending:Wait" && !w.now().Before(g.deadline) {
		g.failed = true
		w.terminate(b)
		w.event("group-default-abandon")
		return
	}
	if g.phase == "InService" && w.now().Sub(g.inServiceAt) >= 80*time.Second && (!g.state.Admitted() || !w.groupHealthy(b)) {
		g.failed = true
		w.terminate(b)
		w.event("group-unhealthy-replacement")
	}
}
