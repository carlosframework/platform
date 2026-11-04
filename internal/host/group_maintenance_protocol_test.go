package host

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/groupadmission"
)

// Executable Task 7 contract, not an operator implementation. The provider and
// durable journal outlive the simulated operator process. No AWS client exists.
type maintenanceCloud struct {
	phase                                                           string
	iid, boot, process, transaction                                 string
	n, min, desired, max                                            int
	peer, healthy, admitted, published                              bool
	targets                                                         [2]string
	now, deadline                                                   time.Time
	hook, loseEnter, loseExit, loseComplete, dropAfterExit, apiDown bool
	rejected                                                        int
	notLanded                                                       int
	replacements, boxCompletions, operatorCompletions, reads        int
	writes                                                          []string
}
type maintenanceJournal struct {
	transaction, iid, boot, process, exitActivity string
	phase                                         string
	observed, nextAttempt                         time.Time
	attempts                                      int
	unknown, failed, alert, permit                bool
}
type fakeMaintenanceOperator struct {
	c *maintenanceCloud
	j *maintenanceJournal
}

func newMaintenanceTransaction() *fakeMaintenanceOperator {
	now := time.Unix(1000, 0)
	return &fakeMaintenanceOperator{c: &maintenanceCloud{phase: "InService", iid: "i-member", boot: "boot", process: "pid-1/start-1", n: 2, min: 2, desired: 2, max: 2, peer: true, healthy: true, admitted: true, published: true, targets: [2]string{"healthy", "healthy"}, now: now}, j: &maintenanceJournal{transaction: "tx-1"}}
}
func (o *fakeMaintenanceOperator) describe() error {
	o.c.reads += 4
	if o.c.apiDown {
		return errors.New("provider unavailable")
	}
	if o.c.iid != o.j.iid || o.c.n != o.c.max {
		return errors.New("membership changed")
	}
	return nil
}
func (o *fakeMaintenanceOperator) begin() error {
	c, j := o.c, o.j
	if c.n < 2 || !c.peer || !c.admitted || !c.healthy || (c.transaction != "" && c.transaction != j.transaction) {
		return errors.New("maintenance refused")
	}
	c.transaction = j.transaction
	if j.iid == "" {
		j.iid = c.iid
		j.boot = c.boot
		j.process = c.process
		j.phase = "lower-intent"
	}
	if err := o.describe(); err != nil {
		return err
	}
	if c.phase == "InService" {
		if c.desired != c.n || (c.min != c.n && c.min != c.n-1) {
			return errors.New("wrong topology")
		}
		if c.min == c.n {
			c.writes = append(c.writes, "lower-min")
			c.min = c.n - 1
		}
		if c.min != c.n-1 || c.desired != c.n || c.max != c.n {
			return errors.New("wrong topology")
		}
		j.phase = "enter-intent"
		c.writes = append(c.writes, "enter-decrement")
		c.phase = "Standby"
		c.desired--
		c.targets = [2]string{"unused", "unused"}
		if c.loseEnter {
			c.loseEnter = false
			return errors.New("lost enter response")
		}
	}
	if err := o.describe(); err != nil {
		return err
	}
	if c.phase != "Standby" || c.desired != c.n-1 || c.min != c.n-1 || c.max != c.n || c.targets != [2]string{"unused", "unused"} {
		return errors.New("standby not established")
	}
	j.phase = "mutation"
	j.permit = true
	return nil
}
func (o *fakeMaintenanceOperator) restart() error {
	if o.c.phase != "Standby" || !o.j.permit || o.j.phase != "mutation" {
		return errors.New("restart refused")
	}
	o.c.admitted = false
	o.c.published = false
	o.c.healthy = false
	o.c.process = "pid-2/start-2"
	o.j.process = o.c.process
	o.j.phase = "verify"
	return nil
}
func (o *fakeMaintenanceOperator) ready() bool {
	c, j := o.c, o.j
	return c.iid == j.iid && c.boot == j.boot && c.transaction == j.transaction && c.process == j.process && c.admitted && c.healthy && c.published
}
func (o *fakeMaintenanceOperator) observeReady() error {
	if !o.ready() {
		return errors.New("fresh process unready")
	}
	o.j.observed = o.c.now
	return nil
}
func (o *fakeMaintenanceOperator) returnMember() error {
	c, j := o.c, o.j
	if err := o.describe(); err != nil {
		if c.phase == "Pending:Wait" {
			j.failed = true
			j.alert = true
		}
		return err
	}
	if c.phase == "Standby" {
		if !o.ready() || c.now.Sub(j.observed) > 5*time.Second {
			return errors.New("fresh process unready")
		}
		j.phase = "return-intent"
		c.writes = append(c.writes, "exit")
		c.desired++
		c.phase = "InService"
		c.targets = [2]string{"healthy", "healthy"}
		j.exitActivity = "activity-1"
		if c.hook {
			c.phase = "Pending:Wait"
			c.deadline = c.now.Add(900 * time.Second)
			c.targets = [2]string{"initial", "initial"}
		}
		if c.dropAfterExit {
			c.admitted = false
		}
		if c.loseExit {
			c.loseExit = false
			return errors.New("lost exit response")
		}
	}
	if c.phase == "Pending:Wait" {
		if !o.ready() {
			j.failed = true
			j.alert = true
			return errors.New("failed return probe")
		}
		if j.exitActivity == "" {
			return errors.New("unknown exit activity")
		}
		// This journal is separate from the original launch receipt and survives
		// operator restart. Ambiguous outcomes require describe before retry.
		j.unknown = false
		for j.attempts < 4 && !j.failed {
			next := c.now
			if j.nextAttempt.After(next) {
				next = j.nextAttempt
			}
			if !next.Add(7 * time.Second).Before(c.deadline) {
				j.failed = true
				j.alert = true
				return errors.New("return deadline near")
			}
			c.now = next
			if !o.ready() {
				j.failed = true
				j.alert = true
				return errors.New("failed return probe")
			}
			j.attempts++
			j.unknown = true
			c.operatorCompletions++
			c.now = c.now.Add(2 * time.Second)
			if j.attempts < 4 {
				j.nextAttempt = c.now.Add(time.Duration(1<<uint(j.attempts-1)) * time.Second)
			}
			c.writes = append(c.writes, "continue")
			if c.rejected > 0 {
				c.rejected--
				j.unknown = false
				continue
			}
			if c.notLanded > 0 {
				c.notLanded--
				return errors.New("lost completion request")
			}
			c.phase = "InService"
			c.targets = [2]string{"healthy", "healthy"}
			if c.loseComplete {
				c.loseComplete = false
				return errors.New("lost completion response")
			}
			j.unknown = false
			break
		}
		if c.phase != "InService" {
			j.failed = true
			j.alert = true
			return errors.New("return attempts exhausted")
		}
	}
	if c.phase != "InService" || !o.ready() || c.desired != c.n || c.targets != [2]string{"healthy", "healthy"} {
		return errors.New("return not healthy")
	}
	if c.min != c.n {
		c.writes = append(c.writes, "restore-min")
		c.min = c.n
	}
	j.unknown = false
	j.permit = false
	j.phase = "revoked"
	c.transaction = ""
	return nil
}
func (o *fakeMaintenanceOperator) advance(d time.Duration) {
	c, j := o.c, o.j
	c.now = c.now.Add(d)
	if c.phase == "Standby" && d >= 15*time.Minute {
		j.alert = true
	}
	if c.phase == "Pending:Wait" && !c.now.Before(c.deadline) {
		c.phase = "Terminated"
		c.replacements++
		j.failed = true
	}
}
func finishLocal(o *fakeMaintenanceOperator) {
	o.c.admitted = true
	o.c.published = true
	o.c.healthy = true
}
func heldTransaction(t *testing.T) *fakeMaintenanceOperator {
	t.Helper()
	o := newMaintenanceTransaction()
	if err := o.begin(); err != nil {
		t.Fatal(err)
	}
	if err := o.restart(); err != nil {
		t.Fatal(err)
	}
	return o
}
func TestGroupSharedDependencyHealth(t *testing.T) {
	a := readyGroupAdmission(t)
	a.observe(groupadmission.Facts{TerminationStarted: true})
	a.tick(t.Context())
	if !a.state.Admitted() {
		t.Fatal("initial admission")
	}
	_ = a.applyRole(boxroles.Serve, false)
	a.observe(groupadmission.Facts{})
	a.tick(t.Context())
	if !a.state.Admitted() || len(a.health.Failing(time.Now())) != 0 {
		t.Fatal("shared S3/SSM error changed live health")
	}
	o := heldTransaction(t)
	o.c.apiDown = true
	o.advance(16 * time.Minute)
	if o.c.phase != "Standby" || o.c.replacements != 0 || !o.j.alert {
		t.Fatal("shared outage released maintenance", o.c.phase)
	}
	if err := o.returnMember(); err == nil {
		t.Fatal("operator ignored provider outage")
	}
}
func TestGroupMaintenanceCrashResume(t *testing.T) {
	for _, crash := range []string{"enter", "restart", "exit", "completion", "no-hook", "rejected"} {
		t.Run(crash, func(t *testing.T) {
			o := newMaintenanceTransaction()
			o.c.hook = crash != "no-hook"
			o.c.loseEnter = crash == "enter"
			err := o.begin()
			if err != nil && crash != "enter" {
				t.Fatal(err)
			}
			o = &fakeMaintenanceOperator{c: o.c, j: o.j}
			if err := o.begin(); err != nil {
				t.Fatal(err)
			}
			if err := o.restart(); err != nil {
				t.Fatal(err)
			}
			o.advance(16 * time.Minute)
			if o.c.phase != "Standby" || o.c.replacements != 0 || !o.j.permit {
				t.Fatal("crash lost hold", o.c.phase)
			}
			if o.c.admitted {
				t.Fatal("restarted process opened early")
			}
			o = &fakeMaintenanceOperator{c: o.c, j: o.j}
			finishLocal(o)
			if err := o.observeReady(); err != nil {
				t.Fatal(err)
			}
			o.c.loseExit = crash == "exit"
			o.c.loseComplete = crash == "completion"
			if crash == "rejected" {
				o.c.rejected = 3
			}
			_ = o.returnMember()
			o = &fakeMaintenanceOperator{c: o.c, j: o.j}
			_ = o.returnMember()
			if o.c.phase != "InService" || o.j.permit || o.c.min != 2 || o.c.desired != 2 || o.c.max != 2 || o.j.attempts > 4 {
				t.Fatalf("resume: %+v %+v", o.c, o.j)
			}
			exits := 0
			for _, w := range o.c.writes {
				if w == "exit" {
					exits++
				}
			}
			if exits != 1 {
				t.Fatal("ambiguous exit replayed", o.c.writes)
			}
		})
	}
}
func TestGroupStandbyExitPendingWait(t *testing.T) {
	// Real Task 3 receipt suppresses only the initial launch. Fresh admission is
	// still required after restarting, and no box completes the synthetic return.
	boxCalls := 0
	receipt := groupLaunchFixture(t, func(context.Context, groupadmission.Launch) error { boxCalls++; return nil })
	if err := receipt.Complete(t.Context(), receipt.binding.launch()); err != nil {
		t.Fatal(err)
	}
	a := readyGroupAdmission(t)
	a.launch = ptrLaunch(receipt.binding.launch())
	a.completer = receipt
	a.observe(groupadmission.Facts{TerminationStarted: true})
	a.tick(t.Context())
	if !a.state.Admitted() || boxCalls != 1 {
		t.Fatal("fresh admission/receipt")
	}
	o := heldTransaction(t)
	o.c.hook = true
	finishLocal(o)
	if err := o.observeReady(); err != nil {
		t.Fatal(err)
	}
	if err := o.returnMember(); err != nil {
		t.Fatal(err)
	}
	o.advance(901 * time.Second)
	if o.c.phase != "InService" || o.c.operatorCompletions != 1 || boxCalls != 1 || o.c.replacements != 0 {
		t.Fatalf("operator=%d box=%d phase=%s replacement=%d", o.c.operatorCompletions, boxCalls, o.c.phase, o.c.replacements)
	}
	t.Run("pre-exit-refusals", func(t *testing.T) {
		for _, fault := range []string{"admission", "publication", "process", "transaction", "boot", "iid", "stale"} {
			o := heldTransaction(t)
			finishLocal(o)
			_ = o.observeReady()
			switch fault {
			case "admission":
				o.c.admitted = false
			case "publication":
				o.c.published = false
			case "process":
				o.c.process = "other"
			case "transaction":
				o.c.transaction = "other"
			case "boot":
				o.c.boot = "other"
			case "iid":
				o.c.iid = "other"
			case "stale":
				o.c.now = o.c.now.Add(6 * time.Second)
			}
			if o.returnMember() == nil || o.c.phase != "Standby" || o.c.operatorCompletions != 0 {
				t.Fatal(fault)
			}
		}
	})
	t.Run("post-exit-admission-loss", func(t *testing.T) {
		o := heldTransaction(t)
		o.c.hook = true
		o.c.dropAfterExit = true
		finishLocal(o)
		_ = o.observeReady()
		if o.returnMember() == nil || !o.j.failed || !o.j.alert || o.c.operatorCompletions != 0 {
			t.Fatal("did not fail before deadline")
		}
		o.advance(901 * time.Second)
		if !o.j.failed || o.c.replacements != 1 || o.c.phase != "Terminated" {
			t.Fatal("default abandon reported as retention")
		}
	})
}
func ptrLaunch(l groupadmission.Launch) *groupadmission.Launch { return &l }
func TestGroupMaintenanceTransactionPreconditions(t *testing.T) {
	for _, fault := range []string{"single", "peer", "concurrent", "wrong-desired", "one-target"} {
		o := newMaintenanceTransaction()
		switch fault {
		case "single":
			o.c.n = 1
		case "peer":
			o.c.peer = false
		case "concurrent":
			o.c.transaction = "other"
		case "wrong-desired":
			o.c.desired = 3
		case "one-target":
			o.c.phase = "Standby"
			o.c.min = 1
			o.c.desired = 1
			o.c.targets = [2]string{"unused", "draining"}
		}
		if o.begin() == nil || o.j.permit {
			t.Fatal(fault)
		}
	}
	o := heldTransaction(t)
	finishLocal(o)
	_ = o.observeReady()
	if err := o.returnMember(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(o.c.writes, []string{"lower-min", "enter-decrement", "exit", "restore-min"}) {
		t.Fatal(o.c.writes)
	}
	if o.j.phase != "revoked" {
		t.Fatal(fmt.Sprint(o.j))
	}
}

func TestGroupStandbyReturnAttemptBudget(t *testing.T) {
	o := heldTransaction(t)
	o.c.hook = true
	o.c.rejected = 4
	finishLocal(o)
	_ = o.observeReady()
	start := o.c.now
	if o.returnMember() == nil || o.j.attempts != 4 || o.c.now.Sub(start) != 15*time.Second || !o.j.failed {
		t.Fatal("return retry budget", o.j, o.c.now.Sub(start))
	}
	o = &fakeMaintenanceOperator{c: o.c, j: o.j}
	_ = o.returnMember()
	if o.j.attempts != 4 || o.c.operatorCompletions != 4 {
		t.Fatal("resume reset completion attempts")
	}
}

func TestGroupStandbyReturnAmbiguousCompletion(t *testing.T) {
	for _, mode := range []string{"not-landed", "landed", "proceed", "exhausted", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			o := heldTransaction(t)
			o.c.hook = true
			finishLocal(o)
			_ = o.observeReady()
			if mode == "landed" || mode == "proceed" {
				o.c.loseComplete = true
			} else {
				o.c.notLanded = 1
			}
			if mode == "exhausted" {
				o.c.rejected = 3
			}
			if err := o.returnMember(); err == nil || !o.j.unknown {
				t.Fatal("fixture did not lose completion", err, o.j)
			}
			beforeAttempts, beforeReads := o.j.attempts, o.c.reads
			if mode == "proceed" {
				o.c.phase = "Pending:Proceed"
			}
			if mode == "deadline" {
				o.c.now = o.c.deadline.Add(-3 * time.Second)
			}
			o = &fakeMaintenanceOperator{c: o.c, j: o.j}
			err := o.returnMember()
			if o.c.reads <= beforeReads {
				t.Fatal("no phase readback before retry")
			}
			if mode == "exhausted" || mode == "deadline" {
				if err == nil || !o.j.failed || !o.j.alert || !o.c.now.Before(o.c.deadline) || o.j.attempts != beforeAttempts {
					t.Fatalf("no fail and alert before deadline: %v %+v %+v", err, o.j, o.c)
				}
			} else if mode == "proceed" {
				if err == nil || o.j.attempts != beforeAttempts {
					t.Fatal("blind retry while proceeding", err, o.j)
				}
				o.c.phase = "InService"
				if err := o.returnMember(); err != nil {
					t.Fatal(err)
				}
			} else {
				want := 1
				if mode == "not-landed" {
					want = 2
				}
				if err != nil || o.c.phase != "InService" || o.j.attempts != want || o.j.permit {
					t.Fatalf("resume failed: %v %+v %+v", err, o.j, o.c)
				}
				if mode == "not-landed" && o.c.now.Sub(o.j.observed) != 5*time.Second {
					t.Fatal("missing persisted retry backoff", o.c.now.Sub(o.j.observed))
				}
			}
			if o.c.replacements != 0 || o.c.boxCompletions != 0 {
				t.Fatal("replacement or box completion", o.c)
			}
			for _, w := range o.c.writes {
				if w == "abandon" {
					t.Fatal("sent abandon")
				}
			}
		})
	}
}
