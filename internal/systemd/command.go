// Package systemd runs systemctl and journalctl. Every call in the root
// binary goes through Command (TestSystemctlCallsAreBounded), and the verbs
// fall in two classes:
//
//   - A query (show, is-active, is-enabled, list-units, cat, and every
//     journalctl call) only reads systemd's state. It runs under the
//     caller's context and QueryTimeout, whichever ends first: a systemd
//     that stalls (a PID 1 waiting on a child that never execs, a D-Bus
//     that never answers) must fail a pass, not hold it, and the host
//     agent's loops ask while holding reconcileMu or configSyncMu. At the
//     bound the process is killed and the error is a *TimeoutError naming
//     the verb and the units.
//   - A mutation (start, stop, restart, try-restart, reload, daemon-reload,
//     reset-failed, enable, set-property, kill, and any verb not listed as
//     a query) gets NO deadline of its own: it runs under the caller's
//     context alone, exactly as exec.CommandContext did before this
//     package. Killing systemctl does not cancel the job it queued, so a
//     timed-out restart is an unknown outcome: the unit may be running the
//     new build or still stopping the old one. Every caller today reads a
//     mutation's error as "it did not happen" (adoption rolls back and
//     starts the old build, which is a no-op over a new process that did
//     come up), so bounding mutations needs a way to reconcile the job's
//     outcome first. That is follow-up work with its own spec (amadan
//     discussion #1214), and so is reading a query that failed until a
//     deadline as an unknown outcome rather than a failure: host's settle
//     check still calls that "not up", because its recovery replaces the
//     process, where a rollback with a plain start would leave a new
//     process running under the old link.
//
// When the caller's own context ends a call, the error is os/exec's,
// unchanged. Every other result (output, exit status, *exec.ExitError with
// its Stderr) is exactly what exec.Cmd gives.
//
// The constructor is called Command on purpose: the root-read census
// (internal/provision) counts a call by that name as running a command,
// so each caller keeps its own site there, as it had with exec.Command.
package systemd

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// QueryTimeout bounds a verb that only reads (show, is-active, list-units,
// cat, ...) and every journalctl call. systemctl's own D-Bus method calls
// give up after 25 s (sd-bus's default), so a systemd that answers late
// still gets systemctl's own error first; this bound is for a systemctl
// that hangs past that. It also matches the settle check's default window
// (CARLOS_UNIT_SETTLE, 30 s), so one stuck query costs a settle no more
// than its whole window.
const QueryTimeout = 30 * time.Second

// killWait is a query's exec.Cmd.WaitDelay: how long after the kill the
// call waits for the process's output pipes to close (a child that
// inherited them) before closing them itself. A second, as the group
// maintenance verbs' own MainPID read used before this package. A mutation
// sets none, as before.
const killWait = time.Second

// Program is the program a Command runs.
type Program int

const (
	// Systemctl is systemctl, looked up on PATH as exec.Command does.
	Systemctl Program = iota
	// SystemctlAbsolute is /usr/bin/systemctl, for a caller that runs with
	// a fixed environment and no PATH lookup.
	SystemctlAbsolute
	// Journalctl is journalctl, looked up on PATH. Every verb of it is a
	// query.
	Journalctl
)

// programPaths names each Program. Only this package names them (the
// guard test); a test may point one at a fake.
var programPaths = map[Program]string{
	Systemctl:         "systemctl",
	SystemctlAbsolute: "/usr/bin/systemctl",
	Journalctl:        "journalctl",
}

// Cmd is one systemctl or journalctl run. Its exported fields may be set
// before it runs; it runs once.
type Cmd struct {
	// Env and Dir are exec.Cmd's: nil and "" inherit the caller's.
	Env []string
	Dir string

	program Program
	args    []string
}

// Command returns the Cmd running program with args.
func Command(program Program, args ...string) *Cmd {
	return &Cmd{program: program, args: args}
}

// Output runs the command and returns its stdout, as exec.Cmd.Output: an
// *exec.ExitError carries stderr.
func (c *Cmd) Output(ctx context.Context) ([]byte, error) {
	return c.run(ctx, func(cmd *exec.Cmd) ([]byte, error) { return cmd.Output() })
}

// CombinedOutput runs the command and returns stdout and stderr together,
// as exec.Cmd.CombinedOutput.
func (c *Cmd) CombinedOutput(ctx context.Context) ([]byte, error) {
	return c.run(ctx, func(cmd *exec.Cmd) ([]byte, error) { return cmd.CombinedOutput() })
}

// Run runs the command with stdout and stderr going to the given writers
// (nil discards, as exec.Cmd does).
func (c *Cmd) Run(ctx context.Context, stdout, stderr io.Writer) error {
	_, err := c.run(ctx, func(cmd *exec.Cmd) ([]byte, error) {
		cmd.Stdout, cmd.Stderr = stdout, stderr
		return nil, cmd.Run()
	})
	return err
}

func (c *Cmd) run(ctx context.Context, do func(*exec.Cmd) ([]byte, error)) ([]byte, error) {
	path, ok := programPaths[c.program]
	if !ok {
		return nil, fmt.Errorf("systemd: unknown program %d", c.program)
	}
	setup := func(cmd *exec.Cmd) ([]byte, error) {
		cmd.Env, cmd.Dir = c.Env, c.Dir
		return do(cmd)
	}
	bound := c.bound()
	if bound == 0 {
		// A mutation: the caller's context alone, as before (see the
		// package comment).
		return setup(exec.CommandContext(ctx, path, c.args...))
	}
	return bounded(ctx, path, c.args, bound, setup, c.describe)
}

// bound is the deadline this command's class gets: QueryTimeout for a
// query, 0 (none of its own) for a mutation.
func (c *Cmd) bound() time.Duration {
	if c.query() {
		return QueryTimeout
	}
	return 0
}

// query reports whether the command is in the query class: journalctl, or
// a systemctl verb in queryVerbs. Everything else is a mutation.
func (c *Cmd) query() bool {
	verb, _ := describe(c.args)
	return c.program == Journalctl || queryVerbs[verb]
}

// describe names the command for a TimeoutError.
func (c *Cmd) describe() (program, verb string, units []string) {
	if c.program == Journalctl {
		return "journalctl", "", journalUnits(c.args)
	}
	verb, units = describe(c.args)
	return "systemctl", verb, units
}

// bounded runs a query's path under parent and the bound, killing it when
// either ends, and turns a kill at the bound into a *TimeoutError. When parent
// ended first (the caller's own deadline or cancel), the error is os/exec's,
// unchanged: a caller deadline earlier than the bound ends parent before
// the context derived from it, so parent's state tells the two apart.
func bounded(parent context.Context, path string, args []string, bound time.Duration, do func(*exec.Cmd) ([]byte, error), name func() (string, string, []string)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.WaitDelay = killWait
	out, err := do(cmd)
	if err == nil || ctx.Err() == nil || parent.Err() != nil {
		return out, err
	}
	program, verb, units := name()
	return out, &TimeoutError{Program: program, Verb: verb, Units: units, After: bound, Err: err}
}

// TimeoutError is a query that did not finish within QueryTimeout and was
// killed. It is temporary: the next pass asks again, and an unanswered
// question is not a verdict on a build (release's adopt reads Temporary
// before it poisons a version).
type TimeoutError struct {
	Program string   // "systemctl" or "journalctl"
	Verb    string   // systemctl's verb; "" for journalctl
	Units   []string // the units, patterns or assignments the call named
	After   time.Duration
	Err     error // os/exec's error after the kill
}

func (e *TimeoutError) Error() string {
	name := e.Program
	if e.Verb != "" {
		name += " " + e.Verb
	}
	if len(e.Units) > 0 {
		if e.Program == "journalctl" {
			name += " -u"
		}
		name += " " + strings.Join(e.Units, " ")
	}
	return fmt.Sprintf("%s: no answer within %s; killed", name, e.After)
}

// Unwrap is context.DeadlineExceeded, so errors.Is sees a timeout. The
// killed process's *exec.ExitError is not exposed: its exit status is the
// kill's, not an answer a caller should read.
func (e *TimeoutError) Unwrap() error   { return context.DeadlineExceeded }
func (e *TimeoutError) Timeout() bool   { return true }
func (e *TimeoutError) Temporary() bool { return true }

// queryVerbs only read systemd's state: the query class. Every other verb
// is a mutation.
var queryVerbs = map[string]bool{
	"show": true, "status": true, "cat": true, "help": true,
	"is-active": true, "is-enabled": true, "is-failed": true, "is-system-running": true,
	"list-units": true, "list-unit-files": true, "list-jobs": true, "list-timers": true,
	"list-sockets": true, "list-dependencies": true, "list-automounts": true, "list-paths": true,
	"get-default": true, "show-environment": true,
}

// valueFlags are systemctl's options that take their value as the next
// argument; the value is neither the verb nor a unit.
var valueFlags = map[string]bool{
	"-p": true, "--property": true, "-t": true, "--type": true, "--state": true,
	"-s": true, "--signal": true, "--kill-whom": true, "--kill-value": true,
	"-H": true, "--host": true, "-M": true, "--machine": true,
	"-n": true, "--lines": true, "-o": true, "--output": true,
	"--job-mode": true, "--root": true, "--image": true, "--what": true,
	"--timestamp": true, "--message": true, "--preset-mode": true, "--drop-in": true, "--when": true,
}

// describe splits systemctl's arguments into its verb (the first that is
// not an option) and the rest that are not options: the units, patterns or
// assignments the verb acts on.
func describe(args []string) (verb string, units []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			if valueFlags[a] {
				i++
			}
			continue
		}
		if verb == "" {
			verb = a
			continue
		}
		units = append(units, a)
	}
	return verb, units
}

// journalUnits is the units a journalctl call reads (-u X, -uX, --unit X,
// --unit=X).
func journalUnits(args []string) []string {
	var units []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case (a == "-u" || a == "--unit") && i+1 < len(args):
			units = append(units, args[i+1])
			i++
		case strings.HasPrefix(a, "--unit="):
			units = append(units, strings.TrimPrefix(a, "--unit="))
		case strings.HasPrefix(a, "-u") && len(a) > 2:
			units = append(units, a[2:])
		}
	}
	return units
}
