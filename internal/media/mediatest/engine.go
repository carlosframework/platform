// Package mediatest holds fakes of media.Engine and media.Grants for the
// job table's tests and its simulation.
package mediatest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// RunOutcome is how the fake answers one Run.
type RunOutcome int

const (
	// RunOK creates a PENDING task and answers its ARN.
	RunOK RunOutcome = iota
	// RunRejectedRetryable creates nothing and answers a retryable
	// *media.Rejected.
	RunRejectedRetryable
	// RunRejectedFinal creates nothing and answers a final *media.Rejected.
	RunRejectedFinal
	// RunAmbiguousCreated creates the task and answers a transport error.
	RunAmbiguousCreated
	// RunAmbiguousNotCreated creates nothing and answers a transport error.
	RunAmbiguousNotCreated
	// RunAmbiguousCreatedLate answers a transport error with nothing
	// created yet; the task is created Lag.Create after the call, as when
	// ECS finishes a request after its client gave up.
	RunAmbiguousCreatedLate
)

func (o RunOutcome) String() string {
	switch o {
	case RunOK:
		return "ok"
	case RunRejectedRetryable:
		return "rejected-retryable"
	case RunRejectedFinal:
		return "rejected-final"
	case RunAmbiguousCreated:
		return "ambiguous-created"
	case RunAmbiguousNotCreated:
		return "ambiguous-not-created"
	case RunAmbiguousCreatedLate:
		return "ambiguous-created-late"
	}
	return fmt.Sprintf("outcome(%d)", int(o))
}

// ErrTransport is the error an ambiguous Run answers.
var ErrTransport = errors.New("mediatest: transport error")

type fakeTask struct {
	t       media.Task
	req     media.RunRequest
	bound   time.Time // set at Start: when the deadline container has ended the task at the latest
	visible time.Time // ListByStartedBy finds the task only from then on
}

// Lag is how ECS's eventual consistency shows the tasks of later Runs.
type Lag struct {
	// Create is how long after a RunAmbiguousCreatedLate call its task is
	// created.
	Create time.Duration
	// Hidden is how long after its creation a task is absent from
	// ListByStartedBy (ECS's lists). Describe by ARN is not delayed.
	Hidden time.Duration
}

// lateTask is a task an ambiguous Run will create at at.
type lateTask struct {
	req    media.RunRequest
	at     time.Time
	hidden time.Duration
}

// FakeEngine is an in-memory media.Engine, safe for concurrent use.
//
// ListByStartedBy answers as ECS's lists eventually do: a task is absent
// from it until its creation plus the Lag.Hidden in force at its Run, or
// until Hide's instant, while Tasks shows every task created. A task of a
// RunAmbiguousCreatedLate Run is created once the clock reaches the call
// plus Lag.Create.
//
// Tasks stay PENDING until Start, then run until Finish, DeadlineFires,
// FailStart or Stop. Once the clock (Now) passes a running task's bound,
// start + DeadlineSleep(start, deadline, grant expiry) + StopGrace, the
// deadline container has ended it: the fake stops it at the bound with
// deadline exit 0 and codec exit 137, and a later Finish is a no-op
// (plan 2 pre-flight F18).
type FakeEngine struct {
	Now func() time.Time

	mu        sync.Mutex
	seq       int
	tasks     map[string]*fakeTask
	order     []string
	script    []RunOutcome
	requests  map[string][]media.RunRequest
	execOrder []string
	misconfig map[media.ClassKey]string
	revision  map[media.ClassKey]int
	lag       Lag
	late      []lateTask
}

// NewFakeEngine is a FakeEngine on the clock now.
func NewFakeEngine(now func() time.Time) *FakeEngine {
	return &FakeEngine{Now: now}
}

func (f *FakeEngine) init() {
	if f.tasks == nil {
		f.tasks = map[string]*fakeTask{}
		f.requests = map[string][]media.RunRequest{}
		f.misconfig = map[media.ClassKey]string{}
		f.revision = map[media.ClassKey]int{}
	}
}

func (f *FakeEngine) now() time.Time {
	if f.Now == nil {
		return time.Time{}
	}
	return f.Now()
}

// settle creates every late task whose instant the clock has reached and
// ends every running task whose bound the clock has passed. The caller
// holds mu.
func (f *FakeEngine) settle() {
	f.init()
	now := f.now()
	kept := f.late[:0]
	for _, l := range f.late {
		if now.Before(l.at) {
			kept = append(kept, l)
			continue
		}
		f.create(l.req, l.at, l.hidden)
	}
	f.late = kept
	for _, arn := range f.order {
		ft := f.tasks[arn]
		if ft == nil || ft.t.Stopped || ft.t.StartedAt.IsZero() {
			continue
		}
		if !now.Before(ft.bound) {
			f.deadlineFires(ft, ft.bound)
		}
	}
}

func (f *FakeEngine) deadlineFires(ft *fakeTask, at time.Time) {
	if at.After(ft.bound) {
		at = ft.bound
	}
	if at.Before(ft.t.StartedAt) {
		at = ft.t.StartedAt
	}
	d, c := media.DeadlineExitReached, 137
	ft.t.Stopped, ft.t.StoppedAt = true, at
	ft.t.DeadlineExit, ft.t.CodecExit = &d, &c
	ft.t.StopCode = "EssentialContainerExited"
}

// create makes a PENDING task for req at at, absent from the lists for
// hidden. The caller holds mu.
func (f *FakeEngine) create(req media.RunRequest, at time.Time, hidden time.Duration) string {
	f.seq++
	arn := fmt.Sprintf("arn:aws:ecs:test:task/media/%06d", f.seq)
	f.tasks[arn] = &fakeTask{t: media.Task{ARN: arn, StartedBy: req.Execution}, req: req, visible: at.Add(hidden)}
	f.order = append(f.order, arn)
	return arn
}

// SetLag sets the lags of the tasks of later Runs.
func (f *FakeEngine) SetLag(l Lag) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.lag = l
}

// Hide keeps the task of arn out of ListByStartedBy until until, as a
// status change ECS's lists have not caught up with yet.
func (f *FakeEngine) Hide(arn string, until time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	ft := f.tasks[arn]
	if ft == nil {
		return fmt.Errorf("mediatest: hide %s: %w", arn, media.ErrNotFound)
	}
	if until.After(ft.visible) {
		ft.visible = until
	}
	return nil
}

// Hidden reports whether execution has a task ListByStartedBy does not
// show yet, or one an ambiguous Run has still to create: the oracle a
// list's answer is checked against.
func (f *FakeEngine) Hidden(execution string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	for _, l := range f.late {
		if l.req.Execution == execution {
			return true
		}
	}
	now := f.now()
	for _, ft := range f.tasks {
		if ft.t.StartedBy == execution && now.Before(ft.visible) {
			return true
		}
	}
	return false
}

// Script queues the answers of the next Runs, in order. With the queue
// empty, Run answers RunOK.
func (f *FakeEngine) Script(outcomes ...RunOutcome) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.script = append(f.script, outcomes...)
}

// Run records the request and answers the next scripted outcome.
func (f *FakeEngine) Run(ctx context.Context, req media.RunRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	if _, seen := f.requests[req.Execution]; !seen {
		f.execOrder = append(f.execOrder, req.Execution)
	}
	f.requests[req.Execution] = append(f.requests[req.Execution], req)
	out := RunOK
	if len(f.script) > 0 {
		out, f.script = f.script[0], f.script[1:]
	}
	switch out {
	case RunRejectedRetryable:
		return "", &media.Rejected{Retryable: true, Reason: "no capacity"}
	case RunRejectedFinal:
		return "", &media.Rejected{Reason: "invalid request"}
	case RunAmbiguousNotCreated:
		return "", ErrTransport
	case RunAmbiguousCreatedLate:
		f.late = append(f.late, lateTask{req: req, at: f.now().Add(f.lag.Create), hidden: f.lag.Hidden})
		return "", ErrTransport
	}
	arn := f.create(req, f.now(), f.lag.Hidden)
	if out == RunAmbiguousCreated {
		return "", ErrTransport
	}
	return arn, nil
}

// Describe answers the tasks it still has records of.
func (f *FakeEngine) Describe(ctx context.Context, arns []string) ([]media.Task, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	var found []media.Task
	var missing []string
	for _, arn := range arns {
		if ft := f.tasks[arn]; ft != nil {
			found = append(found, copyTask(ft.t))
		} else {
			missing = append(missing, arn)
		}
	}
	return found, missing, nil
}

// ListByStartedBy answers the task started for execution, if its record
// remains and the lists show it yet.
func (f *FakeEngine) ListByStartedBy(ctx context.Context, execution string) (media.Task, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	now := f.now()
	for i := len(f.order) - 1; i >= 0; i-- {
		if ft := f.tasks[f.order[i]]; ft != nil && ft.t.StartedBy == execution && !now.Before(ft.visible) {
			return copyTask(ft.t), true, nil
		}
	}
	return media.Task{}, false, nil
}

// Stop stops a task at once: a PENDING one with no start time, a running
// one with both containers exiting 143. A stopped task is left as it is.
func (f *FakeEngine) Stop(ctx context.Context, arn, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	ft := f.tasks[arn]
	if ft == nil {
		return fmt.Errorf("mediatest: stop %s: %w", arn, media.ErrNotFound)
	}
	if ft.t.Stopped {
		return nil
	}
	ft.t.Stopped, ft.t.StoppedAt, ft.t.StopCode = true, f.now(), "UserInitiated"
	if !ft.t.StartedAt.IsZero() {
		c, d := 143, media.DeadlineExitStopped
		ft.t.CodecExit, ft.t.DeadlineExit = &c, &d
	}
	return nil
}

// CheckRevision answers *media.Misconfigured for a class Misconfigure
// marked.
func (f *FakeEngine) CheckRevision(ctx context.Context, class media.ClassKey) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	if check := f.misconfig[class]; check != "" {
		return &media.Misconfigured{Revision: f.revisionARN(class), Check: check}
	}
	return nil
}

func (f *FakeEngine) revisionARN(class media.ClassKey) string {
	return fmt.Sprintf("arn:aws:ecs:test:task-definition/media-%s-%s:%d", class.Preset, class.Class, f.revision[class]+1)
}

// Misconfigure gives class a new task definition revision that fails
// check; an empty check gives it a new revision that passes again.
func (f *FakeEngine) Misconfigure(class media.ClassKey, check string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	f.revision[class]++
	f.misconfig[class] = check
}

// Start moves a PENDING task to running at at, and arms its deadline.
func (f *FakeEngine) Start(arn string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	ft := f.tasks[arn]
	if ft == nil || ft.t.Stopped || !ft.t.StartedAt.IsZero() {
		return fmt.Errorf("mediatest: %s is not pending", arn)
	}
	ft.t.StartedAt = at
	sleep := media.DeadlineSleep(at, time.Duration(ft.req.DeadlineS)*time.Second, ft.req.GrantExpiry)
	if sleep < 0 {
		sleep = 0
	}
	ft.bound = at.Add(sleep + media.StopGrace)
	f.settle()
	return nil
}

// Finish stops a running task when codec exits with codecExit at at (no
// later than its bound). A task already stopped is left as it is.
func (f *FakeEngine) Finish(arn string, at time.Time, codecExit int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	ft := f.tasks[arn]
	if ft == nil || ft.t.StartedAt.IsZero() && !ft.t.Stopped {
		return fmt.Errorf("mediatest: %s is not running", arn)
	}
	if ft.t.Stopped {
		return nil
	}
	if !at.Before(ft.bound) {
		f.deadlineFires(ft, ft.bound)
		return nil
	}
	if at.Before(ft.t.StartedAt) {
		at = ft.t.StartedAt
	}
	c, d := codecExit, media.DeadlineExitStopped
	ft.t.Stopped, ft.t.StoppedAt = true, at
	ft.t.CodecExit, ft.t.DeadlineExit = &c, &d
	ft.t.StopCode = "EssentialContainerExited"
	return nil
}

// DeadlineFires stops a running task as its deadline container does: at
// at (no later than its bound), deadline exit 0, codec 137.
func (f *FakeEngine) DeadlineFires(arn string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	ft := f.tasks[arn]
	if ft == nil || ft.t.StartedAt.IsZero() && !ft.t.Stopped {
		return fmt.Errorf("mediatest: %s is not running", arn)
	}
	if ft.t.Stopped {
		return nil
	}
	f.deadlineFires(ft, at)
	return nil
}

// FailStart stops a PENDING task at at with no start time.
func (f *FakeEngine) FailStart(arn string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	ft := f.tasks[arn]
	if ft == nil || ft.t.Stopped || !ft.t.StartedAt.IsZero() {
		return fmt.Errorf("mediatest: %s is not pending", arn)
	}
	ft.t.Stopped, ft.t.StoppedAt, ft.t.StopCode = true, at, "TaskFailedToStart"
	return nil
}

// Expire drops a stopped task's record, as ECS does after its retention.
func (f *FakeEngine) Expire(arn string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	ft := f.tasks[arn]
	if ft == nil || !ft.t.Stopped {
		return fmt.Errorf("mediatest: %s is not a stopped task", arn)
	}
	delete(f.tasks, arn)
	return nil
}

// Requests are every Run request made for execution, in order.
func (f *FakeEngine) Requests(execution string) []media.RunRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	return append([]media.RunRequest(nil), f.requests[execution]...)
}

// Tasks are every task record the fake still has, in creation order,
// hidden from the lists or not.
func (f *FakeEngine) Tasks() []media.Task {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()
	var out []media.Task
	for _, arn := range f.order {
		if ft := f.tasks[arn]; ft != nil {
			out = append(out, copyTask(ft.t))
		}
	}
	return out
}

// Executions are every execution Run was called for, in the order of
// their first Run.
func (f *FakeEngine) Executions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.init()
	return append([]string(nil), f.execOrder...)
}

func copyTask(t media.Task) media.Task {
	if t.CodecExit != nil {
		c := *t.CodecExit
		t.CodecExit = &c
	}
	if t.DeadlineExit != nil {
		d := *t.DeadlineExit
		t.DeadlineExit = &d
	}
	return t
}
