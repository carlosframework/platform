package activator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// CmdRunDirName is the directory under an instance's own data directory
// that holds each run's --file uploads (run spec §5.2 step 3).
const CmdRunDirName = ".carlos-run"

// cmdErrSocket is the stderr listener's name; stdout's is the role's.
const cmdErrSocket = "cmd-err"

// cmdDrainBound is how long a stream may take to reach EOF once its unit
// has stopped.
const cmdDrainBound = 5 * time.Second

// ErrCmdNotNested: the instance is not on the nested layout, so a command
// would run with the agent's reach (run spec §5.2 step 1, refused "flat").
var ErrCmdNotNested = errors.New("activator: the instance is not on the nested layout")

// CmdSpec is one run's launch, as the box's run pass hands it over, or one
// interactive session's (TTY set, rootfs apps Plan 6 Task 8).
type CmdSpec struct {
	// RunID is the run's id, or the session's (CARLOS_SESSION_ID): one
	// plain path element either way.
	RunID string
	// Args is exactly what followed `--`; the binary is the host's live link.
	Args []string
	// Process is a declared process to run instead of Args: "" or
	// release.ProcessConsole (carlos console), for a session on a rootfs
	// row alone. Exactly one of Process and Args is set for a session; a
	// run never sets Process. StartCmd refuses both or neither
	// (errCmdLaunchShape), and Process on a binary row (errBinaryProcess),
	// before anything is listened on or written. The choice travels as
	// this field and is never inferred from the argv (rev 2, Astra R1
	// P1-2).
	Process string
	// TTY, when set, makes this a session: the command runs in the tty
	// unit on a pty whose master the unit hands back (CmdUnit.Terminal).
	// RunDir is unused and Stdout and Stderr must be nil.
	TTY *TTYSpec
	// Incarnation is the instance lifetime a session's authorization names
	// (the record's Incarnation, which the row's lifetime pair carries;
	// rootfs apps Plan 6 Task 12 fix round 1). RunCmd refuses a session
	// with ErrCmdIncarnation, under a.mu at admission and again at its last
	// check, unless the awake entry's row has exactly this lifetime; 0, a
	// record and row with no lifetime fields, is a value like any other
	// (fix round 2). A run does not set it and is not checked: its pass
	// reads the record again under the hold (Prepare).
	Incarnation uint64
	// RunDir is CARLOS_RUN_DIR: <instance dir>/.carlos-run/<RunID>, made and
	// filled by the caller.
	RunDir string
	// Stdout and Stderr receive the unit's two streams, byte for byte.
	Stdout, Stderr io.Writer
	// Prepare runs after the run is attached to the awake entry and before
	// the unit starts (Service.RunCmd); an error ends the run before launch.
	Prepare func(ctx context.Context) error
	// Recheck, when set, is the run's launch eligibility checked again
	// after RunCmd has waited for a swap's switch (re-review 5): Prepare's
	// last check is that old by then. An error ends the run before launch,
	// as Prepare's does.
	Recheck func(ctx context.Context) error
	// AfterSettled, when set, is called exactly once, after the proof that
	// no unit of this run can be running, and never while a lock is held
	// (rootfs apps Plan 6 Task 7a, INV-2): the caller's files
	// (CARLOS_RUN_DIR) go then, never before. RunCmd calls it before it
	// returns on every path that starts no unit (each refusal, an abandon,
	// a start that returned no unit). Otherwise the settle that first
	// proves the unit gone calls it, after that proof is published (the
	// run's own Stop, the instance's stop, the sweep's retry, the
	// lease-loss stop), in the settle's own goroutine:
	// a Stop returns once termination is proven and does not wait for it
	// (fix round 2). It is never called while the proof is missing: an
	// agent that exits first leaves the files to the next agent's boot
	// pass, which runs after the startup sweep. It must not call the run's
	// Stop or the Service's Shutdown: a stop or shutdown may be waiting on
	// the run it is called for.
	AfterSettled func()
	// OnSuperseded, when set, is called at most once, with no lock held and
	// on its own goroutine, when an overlap swap switches the instance to a
	// newer generation while this run or session still runs the one it
	// was admitted against (#2090). The command is not stopped: it keeps
	// its build (kept) until it ends, and the instance serves live from
	// then on. kept equals live after a restart or a config change: the
	// instance has new processes on the same build, and the command keeps
	// the processes' settings it started with. Neither is ever empty. It
	// must not call the run's Stop or the Service's Shutdown.
	OnSuperseded func(kept, live string)

	// serving is the serving generation's staged build, set by RunCmd at its
	// last awake check when that generation names one, generations on or
	// off (zero-downtime spec §7.5 and settings ruling R-EXEC-SIDECAR: what
	// runs beside an instance is its serving artifact). Nil runs the live
	// link; a rootfs row's run refuses without one (startRootfsRun).
	// Callers cannot set it.
	serving *instancectl.StagedExe
	// genEnv is the file environment the run's generation launched with,
	// from its handle (unitProc.LaunchEnv), set by RunCmd with serving
	// (merge ruling M3). The run's variables are composed over it, never
	// over the delivered files, which may hold a config revision that
	// generation never activated. StartCmd refuses a run without one.
	// Callers cannot set it.
	genEnv map[string]string
	// genKeyLayer is the layer genEnv's CARLOS_INSTANCE_KEY came from, from
	// the same handle (unitProc.LaunchKeyLayer), for the replica gate.
	// Callers cannot set it.
	genKeyLayer instancekey.Layer
}

// TTYSpec is a session's terminal: its TERM and its first window size.
type TTYSpec struct {
	Term       string
	Cols, Rows uint16
}

// errCmdLaunchShape: a command names both a declared process and an argv,
// or neither, or a process a session cannot run, or a run names a process,
// or a session carries a run's directory or streams. Refused before
// anything is listened on or written.
var errCmdLaunchShape = errors.New("activator: a command names either a declared process or an argv, exactly one")

// errBinaryProcess: a binary row declares no processes, so a session on
// one cannot name the console.
var errBinaryProcess = errors.New("activator: a binary row runs no declared process")

// ErrNoTTY: this box cannot open a session: a platform with no pty
// (pty_other.go), a control channel without the session verbs
// (TTYControl), or a pty that could not be opened.
var ErrNoTTY = errors.New("activator: this box cannot open terminal sessions")

// TTYSocketName is a session's handoff socket's name among the logs
// sockets: /run/carlos/logs/<id>.tty.sock, the tty templates'
// StandardInput=file:.
const TTYSocketName = "tty"

// Terminal is a session's terminal, the pty master the agent kept.
type Terminal interface {
	io.Reader // the pty master; reads EIO once the tenant's side has closed
	io.Writer
	Resize(cols, rows uint16) error // TIOCSWINSZ on the master: the kernel sends SIGWINCH to the foreground group
	Hangup() error                  // closes the master alone: SIGHUP to the tenant's session; the handoff stays until the settle
}

// TTYStartFailed reports whether a session's unit, whose poll answered st,
// ended without ever taking its terminal: its invocation is done or gone
// and the pty never went to a root peer. The box reports that session as
// runs.InterruptedStartFailed. A run (no terminal) is never one.
func TTYStartFailed(t Terminal, st instancectl.CmdStatus) bool {
	pt, ok := t.(*ptyTerminal)
	if !ok || pt == nil {
		return false
	}
	return (st.State == instancectl.CmdDone || st.State == instancectl.CmdGone) && !pt.handed()
}

// errNoGenEnv: the run's generation kept no launch environment, so the run
// would have to read the delivered files, which may differ from what the
// instance is serving with. It is refused instead (merge ruling M3).
var errNoGenEnv = errors.New("activator: the serving generation kept no launch environment for a run")

// cmdExeStarter is the cmd start with the executable named (Client.CmdExe).
// A separate interface, like GenControl, so a Control without it still
// satisfies Control; StartCmd asks for it only when a run names a build.
type cmdExeStarter interface {
	CmdExe(ctx context.Context, host string, memoryMax int64, x instancectl.StagedExe) (instancectl.StartResponse, error)
}

var _ cmdExeStarter = (*instancectl.Client)(nil)

// errNoCmdExe: a run names its serving generation's build and the control
// channel cannot carry it. The run is refused rather than run on the live
// link, which after a fallback names a build the instance is not serving.
// A rootfs row's command always names its image, so a rootfs run with no
// serving build to name is refused with it too (startRootfsRun).
var errNoCmdExe = errors.New("activator: the instance-control client cannot name a run's build")

// CmdUnit is a started cmd unit, or a session's tty unit.
type CmdUnit interface {
	Invocation() string
	// Poll long-polls the invocation, at most about 30 seconds.
	Poll(ctx context.Context) (instancectl.CmdStatus, error)
	// StopAndSettle stops the unit (SIGTERM, then SIGKILL after 20 s),
	// proves its cgroup empty and reads both streams to their end, or, for
	// a session, closes its terminal. It is safe to call more than once:
	// once a call has succeeded, later ones return nil at once, and a call
	// after a failure tries again (merge ruling M1).
	StopAndSettle(ctx context.Context) error
	// Terminal is a session's terminal; nil for a run.
	Terminal() Terminal
}

// CmdBackend is the backend capability Service.RunCmd needs. StartCmd may
// return a unit together with an error: the start failed after the unit
// may have begun, and the unit must still be stopped and settled.
type CmdBackend interface {
	StartCmd(ctx context.Context, rt registry.Route, spec CmdSpec) (CmdUnit, error)
}

var _ CmdBackend = (*ExecBackend)(nil)

// cmdVars is a run's environment over fileEnv, the file environment its
// generation launched with (run spec §4, codex 7; merge ruling M3). That
// environment carries CARLOS_INSTANCE_KEY and CARLOS_ADMIN_TOKEN through:
// the command runs as the instance, on the instance's sealed data, with
// the key the serving generation holds and never one of its own. Over it:
// the control-channel variables stripped as seedVars strips them
// (CARLOS_MAIL and CARLOS_PUSH among them: a one-shot has no control
// socket, so it cannot submit mail or push, and must not be told it can),
// CARLOS_REGION set or removed from the backend's region as agentOwnedVars
// does, CARLOS_HOST from the row, and the three run variables.
func (b *ExecBackend) cmdVars(rt registry.Route, fileEnv map[string]string, dbPath, runID, runDir string) map[string]string {
	v := withoutVars(fileEnv, "CARLOS_CONTROL_SOCKET", "CARLOS_PURGE", "CARLOS_MAIL", "CARLOS_PUSH")
	if b.Region != "" {
		v = withVar(v, "CARLOS_REGION", b.Region)
	} else {
		v = withoutVars(v, "CARLOS_REGION")
	}
	v = withVar(v, "CARLOS_HOST", rt.Host)
	v = withVar(v, "CARLOS_DB", dbPath)
	v = withVar(v, "CARLOS_RUN_ID", runID)
	return storageVars(rt, withVar(v, "CARLOS_RUN_DIR", runDir))
}

// ttyVars is a session's environment over fileEnv: cmdVars without a
// run's id and directory, with TERM and CARLOS_SESSION_ID (the session's
// id) set over the file's.
func (b *ExecBackend) ttyVars(rt registry.Route, fileEnv map[string]string, dbPath, sessionID, term string) map[string]string {
	v := withoutVars(b.cmdVars(rt, fileEnv, dbPath, "", ""), "CARLOS_RUN_ID", "CARLOS_RUN_DIR")
	v = withVar(v, "TERM", term)
	return withVar(v, "CARLOS_SESSION_ID", sessionID)
}

// checkCmdRunDir refuses a run id that is not one plain path element and a
// run directory other than <instance dir>/.carlos-run/<RunID>. The run
// directory is deleted after the run, so it must never name anything
// outside the instance's own .carlos-run. It does no disk work.
func checkCmdRunDir(dataDir string, spec CmdSpec) error {
	if err := checkCmdID(spec.RunID); err != nil {
		return err
	}
	root := filepath.Join(dataDir, CmdRunDirName)
	if want := filepath.Join(root, spec.RunID); spec.RunDir != want || filepath.Dir(spec.RunDir) != root {
		return fmt.Errorf("run directory %q is not %q", spec.RunDir, want)
	}
	return nil
}

// checkCmdID refuses an id that is not one plain path element.
func checkCmdID(id string) error {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id || strings.ContainsAny(id, `/\`) {
		return fmt.Errorf("run id %q is not a single path element", id)
	}
	return nil
}

// checkCmdLaunch is StartCmd's shape check, before anything is listened
// on or written: a run names no process (its run directory is
// checkCmdRunDir's); a session has an id, no run directory and no streams,
// and exactly one of a declared process, the console alone, and an argv;
// and a binary row runs no declared process.
func checkCmdLaunch(rt registry.Route, spec CmdSpec) error {
	if spec.TTY == nil {
		if spec.Process != "" {
			return fmt.Errorf("%w: a run names process %q", errCmdLaunchShape, spec.Process)
		}
		return nil
	}
	if err := checkCmdID(spec.RunID); err != nil {
		return err
	}
	if spec.RunDir != "" || spec.Stdout != nil || spec.Stderr != nil {
		return fmt.Errorf("%w: a session has no run directory and no streams", errCmdLaunchShape)
	}
	if (spec.Process == "") == (len(spec.Args) == 0) {
		return errCmdLaunchShape
	}
	if spec.Process != "" && spec.Process != release.ProcessConsole {
		return fmt.Errorf("%w: a session runs process %q, not %q", errCmdLaunchShape, spec.Process, release.ProcessConsole)
	}
	if spec.Process != "" && !rt.Rootfs() {
		return errBinaryProcess
	}
	return nil
}

// ttyControl is the control channel's session half, or ErrNoTTY: a
// platform with no pty, or a channel without the session verbs.
func (b *ExecBackend) ttyControl() (TTYControl, error) {
	if !ttyCapable {
		return nil, ErrNoTTY
	}
	tc, ok := b.Control.(TTYControl)
	if !ok {
		return nil, ErrNoTTY
	}
	return tc, nil
}

// oneShotIO is a one-shot unit's agent-side I/O: a run's (or a release's)
// two stream listeners, or a session's terminal and its handoff.
type oneShotIO struct {
	out, errs *cmdStream
	term      *ptyTerminal
}

// listenOneShot opens role's I/O for host: the stdout and stderr listeners
// for a cmd, or the pty and its handoff socket (TTYSocketName) for a tty,
// whose spec tty must then be.
func (b *ExecBackend) listenOneShot(host string, role instancectl.Role, stdout, stderr io.Writer, tty *TTYSpec) (oneShotIO, error) {
	switch {
	case role == instancectl.RoleTTY && tty != nil:
		term, err := openTTY(b.logSocketNamed(host, TTYSocketName), tty.Cols, tty.Rows)
		if err != nil {
			return oneShotIO{}, fmt.Errorf("terminal for %s: %w", host, err)
		}
		return oneShotIO{term: term}, nil
	case role == instancectl.RoleCmd && tty == nil:
	default:
		return oneShotIO{}, fmt.Errorf("%s: role %s with a terminal %t is no one-shot's I/O", host, role, tty != nil)
	}
	out, err := listenCmdStream(b.logSocketNamed(host, string(instancectl.RoleCmd)), stdout)
	if err != nil {
		return oneShotIO{}, fmt.Errorf("stdout listener for %s: %w", host, err)
	}
	errs, err := listenCmdStream(b.logSocketNamed(host, cmdErrSocket), stderr)
	if err != nil {
		out.Close()
		return oneShotIO{}, fmt.Errorf("stderr listener for %s: %w", host, err)
	}
	return oneShotIO{out: out, errs: errs}, nil
}

// close closes everything o holds, for a start that failed before the
// unit could have begun.
func (o oneShotIO) close() {
	if o.out != nil {
		o.out.Close()
	}
	if o.errs != nil {
		o.errs.Close()
	}
	if o.term != nil {
		o.term.close()
	}
}

// settle is o's end once its unit is proven gone: both streams read to
// their end, or the terminal's handoff and master closed.
func (o oneShotIO) settle() error {
	if o.term != nil {
		return o.term.close()
	}
	return errors.Join(o.out.Drain(cmdDrainBound), o.errs.Drain(cmdDrainBound))
}

func (b *ExecBackend) cmdLayout(rt registry.Route) (Layout, string) {
	if b.layoutFn != nil {
		return b.layoutFn(rt)
	}
	return b.Layout(rt)
}

// StartCmd starts one run's cmd unit (run spec §5.4), or one session's tty
// unit (spec.TTY, rootfs apps Plan 6 Task 8): the layout check, the run
// directory's or the session's shape (checkCmdLaunch), the session verbs
// for a session (ErrNoTTY without them), the nested gate, the live link,
// the instance's directories, the environment its generation launched
// with (spec.genEnv, merge ruling M3), the two stream listeners or the
// session's pty and its handoff socket, launch.cmd.json or
// launch.tty.json, then POST /cmd or /tty. It returns once the unit has an
// invocation. The environment is never logged. A failure after the POST
// was sent returns a unit with the error: the unit may be running, and the
// caller must stop and settle it.
//
// A run or a session that names its serving generation's staged build
// (spec.serving) has root mount that build instead of the live link, and
// needs no live link of its own. The argv is the same
// /opt/carlos/live/<host> inside the namespace either way.
//
// A rootfs row leaves the binary path after these checks, before the
// nested gate, for startRootfsRun (backend_rootfs.go): its command runs in
// the serving generation's image.
func (b *ExecBackend) StartCmd(ctx context.Context, rt registry.Route, spec CmdSpec) (CmdUnit, error) {
	role := instancectl.RoleCmd
	if spec.TTY != nil {
		role = instancectl.RoleTTY
	}
	if err := b.sandboxLaunch(rt, string(role), 0, true); err != nil {
		return nil, err
	}
	ctx = b.admissionContext(ctx, rt)
	if err := b.tenantStartRefusal(rt); err != nil {
		return nil, err
	}
	if l, why := b.cmdLayout(rt); l != LayoutNested {
		return nil, fmt.Errorf("%w: %s is %s (%s)", ErrCmdNotNested, rt.Host, l, why)
	}
	if spec.TTY == nil {
		if err := checkCmdRunDir(b.pathsFor(rt).dataDir, spec); err != nil {
			return nil, fmt.Errorf("%s: %w", rt.Host, err)
		}
	}
	if err := checkCmdLaunch(rt, spec); err != nil {
		return nil, fmt.Errorf("%s: %w", rt.Host, err)
	}
	var tc TTYControl
	if spec.TTY != nil {
		var err error
		if tc, err = b.ttyControl(); err != nil {
			return nil, fmt.Errorf("%s: %w", rt.Host, err)
		}
	}
	if rt.Rootfs() {
		return b.startRootfsRun(ctx, rt, spec)
	}
	if err := b.nestedGate(rt); err != nil {
		return nil, err
	}
	var exeStart cmdExeStarter
	if spec.serving != nil && tc == nil {
		cs, ok := b.Control.(cmdExeStarter)
		if !ok {
			return nil, fmt.Errorf("%s: %w", rt.Host, errNoCmdExe)
		}
		exeStart = cs
	} else if spec.serving == nil {
		if err := b.ensureLiveLink(ctx, rt.Host); err != nil {
			return nil, err
		}
	}
	if spec.genEnv == nil {
		return nil, fmt.Errorf("%s: %w", rt.Host, errNoGenEnv)
	}
	// A run's command is a launch like any other (instance-key rulings 26
	// to 29): on a replica it starts only with its home's key, checked on
	// the environment it is about to be given and the layer that key came
	// from. A command has no control socket (cmdVars strips it), so a
	// replica's command with no key is refused, as a seed or a worker is:
	// an app on the instance-key helper would otherwise mint its own key
	// over the home's data. Nothing is laid out or started before this. A
	// session is gated the same way.
	if err := b.replicaKeyGate(rt, spec.genEnv, spec.genKeyLayer, false); err != nil {
		return nil, err
	}
	p, _, _, _, err := b.prepare(rt, role)
	if err != nil {
		return nil, err
	}
	ios, err := b.listenOneShot(rt.Host, role, spec.Stdout, spec.Stderr, spec.TTY)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (CmdUnit, error) {
		ios.close()
		return nil, err
	}
	argv := append([]string{b.liveLink(rt.Host)}, spec.Args...)
	vars := b.cmdVars(rt, spec.genEnv, p.dbPath, spec.RunID, spec.RunDir)
	if spec.TTY != nil {
		vars = b.ttyVars(rt, spec.genEnv, p.dbPath, spec.RunID, spec.TTY.Term)
	}
	if err := b.writeLaunch(p, role, rt.Host, argv, childEnv(vars)); err != nil {
		return fail(err)
	}
	if rt.FleetBoxes != "" {
		if err := runExecGate(ctx); err != nil {
			return fail(err)
		}
	}
	if err := askTenantAdmission(ctx); err != nil {
		return fail(err)
	}
	memMax := b.tier(rt).MemoryMax
	var inv instancectl.StartResponse
	switch {
	case tc != nil && spec.serving != nil:
		inv, err = tc.TTYExe(ctx, rt.Host, memMax, *spec.serving)
	case tc != nil:
		inv, err = tc.TTY(ctx, rt.Host, memMax)
	case exeStart != nil:
		inv, err = exeStart.CmdExe(ctx, rt.Host, memMax, *spec.serving)
	default:
		inv, err = b.Control.Cmd(ctx, rt.Host, memMax)
	}
	if err == nil {
		err = instancectl.ValidateStartIdentity(inv, b.SandboxEffective, rt.Host, role, 0, false, "")
	}
	if errors.Is(err, instancectl.ErrMintFenced) {
		return fail(launchRefused{ErrFenced})
	}
	if err != nil {
		// The request may have reached systemd before it failed (a timeout,
		// a lost response, a 502 mid-roll), so the unit may be running.
		// Hand back a unit whose StopAndSettle stops the host's role and
		// waits for its cgroup; it needs no invocation.
		return &cmdUnit{b: b, rt: rt, role: role, io: ios}, fmt.Errorf("%s: start %s unit: %w", rt.Host, role, err)
	}
	what := "run"
	if spec.TTY != nil {
		what = "session"
	}
	log.Printf("activator: %s: started %s for %s %s", rt.Host, instancectl.UnitName(role, rt.Host), what, spec.RunID)
	return &cmdUnit{b: b, rt: rt, role: role, inv: inv.InvocationID, unit: inv.Unit, io: ios}, nil
}

// cmdUnit is a started one-shot unit of role: a run's cmd unit, or a
// session's tty unit, on either kind of row.
type cmdUnit struct {
	b      *ExecBackend
	rt     registry.Route
	role   instancectl.Role // RoleCmd or RoleTTY
	inv    string
	unit   string
	io     oneShotIO
	mu     sync.Mutex // serialises StopAndSettle's attempts
	proven bool       // an attempt succeeded; under mu
}

func (u *cmdUnit) Invocation() string { return u.inv }

// Terminal is the session's terminal, nil for a run.
func (u *cmdUnit) Terminal() Terminal {
	if u.io.term == nil {
		return nil
	}
	return u.io.term
}

// Poll long-polls the unit the command runs as, of the unit's own role: a
// rootfs row's rootfs cmd or tty unit, a binary row's cmd or tty unit. A
// rootfs row whose control channel has no rootfs half cannot have started
// a command, and gets that error, never a poll of the binary unit; a
// session whose channel has no session verbs gets ErrNoTTY, never a poll
// of the cmd unit.
func (u *cmdUnit) Poll(ctx context.Context) (instancectl.CmdStatus, error) {
	switch u.role {
	case instancectl.RoleCmd:
		if u.unit != "" && instancectl.IsRootfsUnit(u.unit) || u.unit == "" && u.rt.Rootfs() {
			rc, err := u.b.rootfsControl()
			if err != nil {
				return instancectl.CmdStatus{}, fmt.Errorf("%s: %w", u.rt.Host, err)
			}
			return rc.CmdStatusRootfs(ctx, u.rt.Host, u.inv)
		}
		return u.b.Control.CmdStatus(ctx, u.rt.Host, u.inv)
	case instancectl.RoleTTY:
		tc, err := u.b.ttyControl()
		if err != nil {
			return instancectl.CmdStatus{}, fmt.Errorf("%s: %w", u.rt.Host, err)
		}
		if u.unit != "" && instancectl.IsRootfsUnit(u.unit) || u.unit == "" && u.rt.Rootfs() {
			return tc.TTYStatusRootfs(ctx, u.rt.Host, u.inv)
		}
		return tc.TTYStatus(ctx, u.rt.Host, u.inv)
	}
	return instancectl.CmdStatus{}, fmt.Errorf("%s: role %q is no one-shot unit", u.rt.Host, u.role)
}

// StopAndSettle is one attempt at the proof: the unit's role stopped
// (through the rootfs verb for a rootfs row, stopRole), then the cgroup of
// the unit that ran waited empty, then both streams read to their end, or
// a session's handoff and master closed. The streams are drained, and the
// master closed, only once the unit is proven gone, so a unit that
// outlives a failed attempt keeps its output flowing to the next one and
// its terminal open.
func (u *cmdUnit) StopAndSettle(ctx context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.proven {
		return nil
	}
	if !instancectl.OneShot(u.role) {
		return fmt.Errorf("%s: role %q is no one-shot unit", u.rt.Host, u.role)
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), instancectl.DeadlineControl)
	rt := u.rt
	if u.unit != "" {
		rt.Runtime = ""
		if instancectl.IsRootfsUnit(u.unit) {
			rt.Runtime = registry.RuntimeRootfsV1
		}
	}
	stopErr := u.b.stopRole(sctx, rt, u.role, 0)
	cancel()
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), actStopTimeout)
	var emptyErr error
	if u.unit != "" {
		emptyErr = u.b.waitUnitCgroupEmpty(wctx, rt, u.unit)
	} else {
		emptyErr = u.b.waitRoleCgroupEmpty(wctx, u.rt, u.role)
	}
	wcancel()
	if err := errors.Join(stopErr, emptyErr); err != nil {
		return err
	}
	if err := u.io.settle(); err != nil {
		return err
	}
	u.proven = true
	return nil
}

// cmdStream is the agent's end of one cmd stream (run spec §5.5): the
// unit's StandardOutput=file: or StandardError=file: connects once, at
// exec, and every byte is copied to w unchanged until EOF. Nothing goes to
// the journal or the app log. One connection is taken; a second is closed
// unread.
type cmdStream struct {
	ln       net.Listener
	w        io.Writer
	accepted atomic.Bool
	closed   atomic.Bool
	mu       sync.Mutex
	conn     net.Conn
	copied   chan struct{}
	looped   chan struct{} // closed when the accept loop has returned
	wg       sync.WaitGroup
}

func listenCmdStream(path string, w io.Writer) (*cmdStream, error) {
	if w == nil {
		w = io.Discard
	}
	ln, err := edge.SecureUnixListen(path)
	if err != nil {
		return nil, err
	}
	s := &cmdStream{ln: ln, w: w, copied: make(chan struct{}), looped: make(chan struct{})}
	go s.accept()
	return s, nil
}

func (s *cmdStream) accept() {
	defer close(s.looped)
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.take(c)
	}
}

// take starts copying c if it is the stream's first connection, and closes
// it unread otherwise.
func (s *cmdStream) take(c net.Conn) {
	if s.accepted.Swap(true) {
		c.Close()
		return
	}
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		c.Close()
		return
	}
	s.conn = c
	s.wg.Add(1)
	s.mu.Unlock()
	go s.copy(c)
}

func (s *cmdStream) copy(c net.Conn) {
	defer s.wg.Done()
	defer close(s.copied)
	defer c.Close()
	_, _ = io.Copy(s.w, c)
	// A writer that splits lines (a release's, releaseStream) is told the
	// stream has ended, so a last line with no newline still reaches it.
	// A run's writers have no such method and are as they were.
	if e, ok := s.w.(streamEnder); ok {
		e.endStream()
	}
}

// streamEnder is a cmd stream's writer that wants to know its stream has
// ended (releaseStream).
type streamEnder interface{ endStream() }

// cmdAcceptGrace is how long Drain waits for a connection still queued in
// the listener's backlog. A var so tests can shrink it.
var cmdAcceptGrace = time.Second

// Drain waits up to bound for the stream to reach EOF (its unit has
// stopped, so every writer has closed), then closes the listener. The unit
// connected at exec, so the connection may still be queued in the backlog
// when the accept loop has not yet run: Drain stops the loop and takes any
// queued connection itself, so the command's last bytes are never dropped.
// A stream that never connected has nothing to drain.
func (s *cmdStream) Drain(bound time.Duration) error {
	if dl, ok := s.ln.(interface{ SetDeadline(time.Time) error }); ok {
		_ = dl.SetDeadline(time.Now())
		<-s.looped
		if !s.accepted.Load() {
			_ = dl.SetDeadline(time.Now().Add(cmdAcceptGrace))
			if c, err := s.ln.Accept(); err == nil {
				s.take(c)
			}
		}
	}
	var err error
	if s.accepted.Load() {
		select {
		case <-s.copied:
		case <-time.After(bound):
			err = fmt.Errorf("a cmd stream did not reach its end within %s", bound)
		}
	}
	s.Close()
	return err
}

func (s *cmdStream) Close() error {
	if s.closed.Swap(true) {
		return nil
	}
	err := s.ln.Close()
	s.mu.Lock()
	if s.conn != nil {
		s.conn.Close()
	}
	s.mu.Unlock()
	<-s.looped
	s.wg.Wait()
	return err
}
