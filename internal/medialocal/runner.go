// Package medialocal runs media conversion executions as local
// processes: media.Engine without any cloud API (spec §8, plan 3
// Task 13).
//
// Each execution is one process, `<binary> codec`, in a fresh 0700
// scratch directory of its own under the runner's scratch root, in its
// own process group, with only the environment the codec needs. The
// runner's own timer stands in for the deadline container: at
// media.DeadlineSleep it sends SIGTERM to the codec and its process
// group and, Grace later, SIGKILL to both. When the codec ends for any
// reason, whatever is left of its process group is killed, as a
// container's processes die with it, and the codec is reaped. The codec
// gets SIGKILL from the kernel if the runner dies first (Pdeathsig, on a
// thread held from its start to its reap).
//
// # Test-only, and what it does not contain
//
// This is a test harness, not a production engine, and
// TestMedialocalIsTestOnly fails any non-test package that imports it.
// It contains the codec itself: the codec cannot leave the signals by
// moving to another process group, and cannot outlive the runner. It
// does not contain the codec's descendants the way a container does. A
// descendant that leaves the codec's process group or session (setpgid
// into another group, setsid) is not signalled by Stop, the deadline or
// Close, and one alive when the runner dies is not killed. Production
// containment is not this package's: on AWS the ECS task ends every
// process of the task, and a deployment without AWS runs the engine
// image as a one-shot container under systemd, whose cgroup ends the
// whole tree at RuntimeMaxSec (spec §8). This runner is that shape, for
// tests of the codec and the job table.
package medialocal

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediahandler"
)

// codecPath is the codec's PATH: the image's, never the runner's.
const codecPath = "PATH=/usr/local/bin:/usr/bin:/bin"

// The stop codes Describe reports, ECS's names for the same ends.
const (
	// StopEssentialExited: the codec exited, or the timer ended it (the
	// deadline container is essential too).
	StopEssentialExited = "EssentialContainerExited"
	// StopUserInitiated: Stop ended it.
	StopUserInitiated = "UserInitiated"
)

// waitDelay bounds cmd.Wait's copy of the codec's output once the codec
// has exited: a descendant still holding the pipe cannot hold the
// reaper.
const waitDelay = 5 * time.Second

// Runner is a media.Engine on local processes.
type Runner struct {
	// Binary is the carlos-media binary; ScratchRoot holds one scratch
	// directory per execution. Both are absolute paths.
	Binary, ScratchRoot string
	// Env is appended to every codec's environment ahead of the
	// runner's own variables, which win. Tests only.
	Env []string
	// Grace is the time from the SIGTERM to the SIGKILL; zero is
	// media.StopGrace.
	Grace time.Duration
	// Log receives the codec's stdout and stderr; nil discards them.
	Log io.Writer

	mu     sync.Mutex
	tasks  map[string]*task // by ARN
	byExec map[string]*task
	closed bool
}

// task is one execution's process and what Describe reports of it.
type task struct {
	arn, execution, scratch string
	cmd                     *exec.Cmd
	startedAt               time.Time

	stopOnce, killOnce sync.Once
	stop, kill         chan struct{} // closed by Stop, by Close
	done               chan struct{} // closed once stopped and reaped

	// Under Runner.mu.
	stopped                 bool
	stoppedAt               time.Time
	stopCode                string
	codecExit, deadlineExit *int
	scratchRemoved          bool
}

// New is a runner of binary with scratch directories under scratchRoot.
func New(binary, scratchRoot string) *Runner {
	return &Runner{Binary: binary, ScratchRoot: scratchRoot}
}

var _ media.Engine = (*Runner)(nil)

func (r *Runner) grace() time.Duration {
	if r.Grace > 0 {
		return r.Grace
	}
	return media.StopGrace
}

// arnOf is an execution's task ARN.
func arnOf(execution string) string { return "medialocal:task/" + execution }

// Run starts the execution's codec. As ECS with the execution as its
// client token, a second Run of the same execution answers the first
// one's task. A codec that cannot start is a *media.Rejected: no task.
func (r *Runner) Run(ctx context.Context, req media.RunRequest) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if req.Execution == "" || len(req.Payload) == 0 {
		return "", &media.Rejected{Reason: "the run request has no execution or no payload"}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return "", &media.Rejected{Reason: "the local runner is closed"}
	}
	if t := r.byExec[req.Execution]; t != nil {
		return t.arn, nil
	}
	if r.tasks == nil {
		r.tasks, r.byExec = map[string]*task{}, map[string]*task{}
	}
	scratch, err := newScratch(r.ScratchRoot)
	if err != nil {
		return "", &media.Rejected{Retryable: true, Reason: "no scratch directory: " + err.Error()}
	}
	cmd := &exec.Cmd{
		Path:      r.Binary,
		Args:      []string{r.Binary, media.CodecCommand},
		Dir:       scratch,
		Env:       codecEnv(r.Env, req, scratch),
		Stdout:    r.Log,
		Stderr:    r.Log,
		WaitDelay: waitDelay,
	}
	t := &task{
		arn: arnOf(req.Execution), execution: req.Execution, scratch: scratch, cmd: cmd,
		stop: make(chan struct{}), kill: make(chan struct{}), done: make(chan struct{}),
	}
	started := make(chan error, 1)
	go r.supervise(t, req, started)
	if err := <-started; err != nil {
		os.RemoveAll(scratch)
		return "", &media.Rejected{Reason: "the codec did not start: " + err.Error()}
	}
	// watch's end takes r.mu, which this holds: the task is in the maps
	// before it can be described stopped.
	r.tasks[t.arn], r.byExec[t.execution] = t, t
	return t.arn, nil
}

// supervise starts the codec and watches it on one OS thread, held from
// the start to the reap. The kernel sends the codec's parent-death
// signal when the thread that started it exits, not the process (Go
// ends a thread when a goroutine locked to it returns), so the codec is
// started from a thread nothing else can end: it then gets SIGKILL only
// when the runner's process dies. started answers the start.
func (r *Runner) supervise(t *task, req media.RunRequest, started chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := startCodec(t.cmd); err != nil {
		started <- err
		return
	}
	t.startedAt = time.Now()
	sleep := media.DeadlineSleep(t.startedAt, time.Duration(req.DeadlineS)*time.Second, req.GrantExpiry)
	started <- nil
	r.watch(t, sleep)
}

// newScratch makes a fresh 0700 directory under root, with tmp in it
// (the codec's TMPDIR).
func newScratch(root string) (string, error) {
	dir, err := os.MkdirTemp(root, "exec-")
	if err != nil {
		return "", err
	}
	// MkdirTemp makes it 0700 less the umask; say so whatever the umask.
	if err := os.Chmod(dir, 0o700); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	if err := os.Mkdir(filepath.Join(dir, "tmp"), 0o700); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// codecEnv is the codec's whole environment: extra (tests only), then
// the payload, the progress transfer when there is one, PATH, the scratch
// and TMPDIR in it. Nothing of the runner's own environment is passed on,
// and where extra names one of these, exec keeps the last value, the
// runner's.
func codecEnv(extra []string, req media.RunRequest, scratch string) []string {
	env := append([]string(nil), extra...)
	if req.Progress != "" {
		env = append(env, media.ProgressEnv+"="+req.Progress)
	}
	return append(env,
		media.PayloadEnv+"="+string(req.Payload),
		codecPath,
		mediahandler.ScratchEnv+"="+scratch,
		"TMPDIR="+filepath.Join(scratch, "tmp"),
	)
}

// watch is the task's deadline container and its end: the timer, Stop
// or Close end the codec; however it ends, the rest of its process
// group is killed, the codec reaped and the task described stopped.
// Every signal is sent from here, to the codec and to its group, before
// the reap, so neither id can have been reused.
func (r *Runner) watch(t *task, sleep time.Duration) {
	exited := make(chan struct{})
	pid := t.cmd.Process.Pid
	go func() {
		waitExited(pid)
		close(exited)
	}()
	timer := time.NewTimer(max(sleep, 0))
	defer timer.Stop()
	deadlineExit, stopCode := media.DeadlineExitStopped, StopEssentialExited
	select {
	case <-exited:
	case <-timer.C:
		deadlineExit = media.DeadlineExitReached
		r.end(t, exited)
	case <-t.stop:
		stopCode = StopUserInitiated
		r.end(t, exited)
	case <-t.kill:
		stopCode = StopUserInitiated
		signalCodec(pid, sigKill)
		<-exited
	}
	signalCodec(pid, sigKill)
	_ = t.cmd.Wait() // the exit is read from ProcessState
	code := exitCode(t.cmd.ProcessState)
	r.mu.Lock()
	t.stopped, t.stoppedAt, t.stopCode = true, time.Now(), stopCode
	t.codecExit, t.deadlineExit = &code, &deadlineExit
	r.mu.Unlock()
	close(t.done)
}

// end is SIGTERM to the codec and its process group, then SIGKILL after
// the grace (at once on Close), and the codec's exit.
func (r *Runner) end(t *task, exited <-chan struct{}) {
	pid := t.cmd.Process.Pid
	signalCodec(pid, sigTerm)
	grace := time.NewTimer(r.grace())
	defer grace.Stop()
	select {
	case <-exited:
		return
	case <-grace.C:
	case <-t.kill:
	}
	signalCodec(pid, sigKill)
	<-exited
}

// describe is what Describe reports of t, under r.mu.
func (t *task) describe() media.Task {
	return media.Task{
		ARN: t.arn, StartedBy: t.execution, StopCode: t.stopCode, Stopped: t.stopped,
		StartedAt: t.startedAt, StoppedAt: t.stoppedAt,
		CodecExit: t.codecExit, DeadlineExit: t.deadlineExit,
	}
}

// removeScratch removes a stopped task's scratch once, under r.mu.
func (t *task) removeScratch() error {
	if !t.stopped || t.scratchRemoved {
		return nil
	}
	if err := os.RemoveAll(t.scratch); err != nil {
		return err
	}
	t.scratchRemoved = true
	return nil
}

// Describe reports each task it knows and names the rest missing. A task
// described stopped has its scratch directory removed.
func (r *Runner) Describe(ctx context.Context, arns []string) ([]media.Task, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []media.Task
	var missing []string
	var errs []error
	for _, arn := range arns {
		t := r.tasks[arn]
		if t == nil {
			missing = append(missing, arn)
			continue
		}
		errs = append(errs, t.removeScratch())
		found = append(found, t.describe())
	}
	if err := errors.Join(errs...); err != nil {
		return nil, nil, err
	}
	return found, missing, nil
}

// ListByStartedBy answers the execution's task, described as Describe
// does.
func (r *Runner) ListByStartedBy(ctx context.Context, execution string) (media.Task, bool, error) {
	if err := ctx.Err(); err != nil {
		return media.Task{}, false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.byExec[execution]
	if t == nil {
		return media.Task{}, false, nil
	}
	if err := t.removeScratch(); err != nil {
		return media.Task{}, false, err
	}
	return t.describe(), true, nil
}

// Stop ends the task as the timer does, without waiting for it: SIGTERM,
// then SIGKILL after the grace. A task it does not know, or one already
// stopped, is success, as for ECS.
func (r *Runner) Stop(ctx context.Context, arn, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	t := r.tasks[arn]
	r.mu.Unlock()
	if t != nil {
		t.stopOnce.Do(func() { close(t.stop) })
	}
	return nil
}

// CheckRevision has no task definition to check: the runner runs the
// binary it was given.
func (r *Runner) CheckRevision(context.Context, media.ClassKey) error { return nil }

// Wait blocks until the task is stopped and its codec reaped, or ctx
// ends.
func (r *Runner) Wait(ctx context.Context, arn string) error {
	r.mu.Lock()
	t := r.tasks[arn]
	r.mu.Unlock()
	if t == nil {
		return errors.New("medialocal: no such task")
	}
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close kills every task still running (SIGKILL to the codec and its process group, no
// grace), waits for each to be reaped and removes every scratch
// directory. Run refuses afterwards.
func (r *Runner) Close() error {
	r.mu.Lock()
	r.closed = true
	var ts []*task
	for _, t := range r.tasks {
		ts = append(ts, t)
	}
	r.mu.Unlock()
	sort.Slice(ts, func(i, j int) bool { return ts[i].arn < ts[j].arn })
	for _, t := range ts {
		t.killOnce.Do(func() { close(t.kill) })
	}
	for _, t := range ts {
		<-t.done
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var errs []error
	for _, t := range ts {
		errs = append(errs, t.removeScratch())
	}
	return errors.Join(errs...)
}
