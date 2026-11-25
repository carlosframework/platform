// Package instanceexec holds the three programs that run INSIDE an isolated
// instance's namespace, as carlos, launched by the template units of the
// isolated-exec design: the trampoline (instance-exec, §6.2), the advisory
// exit-record writer (instance-exit, §6.5) and the readiness probe
// (instance-probe, §8.5). None of them is for operators; each is an
// ExecStart= or ExecStopPost= of a unit.
package instanceexec

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
)

// LiveDir is where the adoption pass keeps each host's live symlink; the
// trampoline execs nothing that is not directly under it.
const LiveDir = "/opt/carlos/live"

var errSymlinkOrEscape = errors.New("instance-exec: launch file refused")

// dataDir is the agent's own resolver (host/agent.go), repeated here because
// this program runs in a namespace where only the instance's directory is
// bound, and it must agree with the agent on where that directory is.
func dataDir() string {
	if d := os.Getenv("CARLOS_DATA_DIR"); d != "" {
		return d
	}
	return "/data"
}

// RunExec is `carlos instance-exec [--rootfs] <role> <iid>`; the tty role
// takes its terminal over stdin (tty_linux.go).
func RunExec(args []string) {
	c, err := parseExecArgs(args)
	if errors.Is(err, errUsage) {
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
	if c.rootfs {
		err = rootfsStart(ScopeNetlinkRoute, func() error {
			return execRootfsLaunch(dataDir(), instancectl.RootfsLaunchPath, c.role, c.inst, c.launcher())
		})
	} else {
		err = execLaunch(dataDir(), c.role, c.inst, c.launcher())
	}
	if err != nil {
		log.Fatalf("instance-exec: %v", err)
	}
}

// rootfsStart runs scope, then launch: a rootfs tenant starts only with
// netlink narrowed to NETLINK_ROUTE (#1419), and a scope that cannot be
// installed refuses the start rather than run the tenant with every
// netlink protocol the unit's AF_NETLINK would allow.
func rootfsStart(scope, launch func() error) error {
	if err := scope(); err != nil {
		return refused("netlink scope: %v", err)
	}
	return launch()
}

// errUsage is a command line of the wrong shape; the usage is printed.
var errUsage = errors.New("usage")

// execCommand is instance-exec's command line.
type execCommand struct {
	sandbox execsandbox.Effective
	role    instancectl.Role
	inst    string
	rootfs  bool   // --rootfs: a rootfs template, the two-file launch
	claim   string // --claim-reservation: the binary run's claim launch
}

// launcher is the command line's launch. The tenant is scoped (#178, see
// ScopeAbstractUnix) and runs under the trampoline as its init (#126, see
// init_linux.go). A tty takes its terminal from the agent first
// (tty_linux.go); a binary run with a claim reservation is checked at the
// claim boundary first (claimexec_linux.go). parseExecArgs refuses the
// claim launch for anything but a binary run.
func (c execCommand) launcher() func(argv0 string, argv, env []string) error {
	switch {
	case c.sandbox == execsandbox.EffectiveGVisor:
		return gvisorLauncher(gvisorInit, os.Getenv)
	case c.role == instancectl.RoleTTY:
		return ttyLaunch
	case c.claim != "":
		return func(argv0 string, argv, env []string) error { return scopedClaimInit(argv0, argv, env, c.claim) }
	}
	return scopedInit
}

// parseExecArgs is RunExec's flag and role parsing; its refusals carry
// the program's name. worker is taken only with --rootfs (rootfs apps
// preflight 1.1), and --rootfs never with --claim-reservation: a rootfs
// unit's command is root's launch file and nothing else.
func parseExecArgs(args []string) (execCommand, error) {
	fs := flag.NewFlagSet("instance-exec", flag.ExitOnError)
	fs.Usage = cliflag.Usage(fs, "usage: carlos instance-exec [--rootfs] <run|seed|sidecar|cmd|worker|tty> <instance-id>")
	claim := fs.String("claim-reservation", "", "root launch reservation")
	rootfs := fs.Bool("rootfs", false, "rootfs launch: root's launch file names the command")
	// Every rootfs launch is scoped whether or not the flag is given; the
	// rootfs units pass it so that a carlos from before #1419, which does
	// not know it, refuses to start instead of running a tenant unscoped
	// under the units' AF_NETLINK.
	netlinkScope := fs.Bool("netlink-scope", false, "rootfs launch: scope netlink to NETLINK_ROUTE (always on with --rootfs)")
	sandbox := fs.String("sandbox", "", "guest sandbox mode")
	_ = fs.Parse(args)
	if fs.NArg() != 2 {
		fs.Usage()
		return execCommand{}, errUsage
	}
	role, ok := instancectl.ParseRole(fs.Arg(0))
	switch {
	case !ok:
		return execCommand{}, fmt.Errorf("instance-exec: role %q is not run, seed, sidecar or cmd", fs.Arg(0))
	case role == instancectl.RoleWorker && !*rootfs:
		return execCommand{}, fmt.Errorf("instance-exec: role %q is not run, seed, sidecar or cmd (worker needs --rootfs)", fs.Arg(0))
	case *netlinkScope && !*rootfs:
		return execCommand{}, errors.New("instance-exec: --netlink-scope needs --rootfs")
	}
	c := execCommand{role: role, inst: fs.Arg(1), rootfs: *rootfs, claim: *claim}
	var err error
	c.sandbox, err = guestSandbox(*sandbox, c.rootfs, c.claim, c.role, c.inst)
	if err != nil {
		return execCommand{}, fmt.Errorf("instance-exec: %w", err)
	}
	if c.claim != "" {
		if c.rootfs || c.claim != instancectl.ClaimExecSnapshot || role != instancectl.RoleRun || strings.Contains(c.inst, ":") {
			return execCommand{}, errors.New("instance-exec: claim boundary refused")
		}
	}
	return c, nil
}

// execLaunch reads launch.<role>.json from the instance directory through
// instancefs (never through a symlink), validates it, and launches. It
// returns only on refusal; a successful launch exits with the tenant.
//
// The validation is defence in depth: the agent wrote the file, but the
// directory is the instance's own, so the instance can rewrite it. What
// the checks guarantee is that whatever is executed is directly under
// LiveDir (the platform's live links, root-written) and named for the host
// in the file. The file's host must also match the instance the unit was
// started for, so a rewritten file can execute only what the tenant could
// execute anyway: its own binary with an argv and env it chose.
func execLaunch(dataDir string, role instancectl.Role, inst string, execFn func(argv0 string, argv, env []string) error) error {
	iid, launchName, err := launchTarget(role, inst)
	if err != nil {
		return err
	}
	dir := filepath.Join(dataDir, "instances", iid)
	raw, err := instancefs.ReadBeneath(dir, launchName)
	if err != nil {
		if errors.Is(err, instancefs.ErrSymlink) || errors.Is(err, instancefs.ErrEscapes) {
			return fmt.Errorf("%w: %w", errSymlinkOrEscape, err)
		}
		return err
	}
	var l instancectl.Launch
	if err := json.Unmarshal(raw, &l); err != nil {
		return fmt.Errorf("launch file: %v", err)
	}
	if l.Schema != instancectl.LaunchSchema {
		return fmt.Errorf("launch file schema %d is not %d", l.Schema, instancectl.LaunchSchema)
	}
	if !provision.ValidHostShape(l.Host) {
		return fmt.Errorf("launch file host %q is not a host", l.Host)
	}
	if provision.InstanceID(l.Host) != iid {
		return fmt.Errorf("launch file host %q is not instance %s", l.Host, iid)
	}
	if len(l.Argv) == 0 {
		return errors.New("launch file has no argv")
	}
	argv0 := l.Argv[0]
	if !filepath.IsAbs(argv0) || filepath.Clean(argv0) != argv0 || filepath.Dir(argv0) != LiveDir {
		return fmt.Errorf("argv[0] %q is not directly under %s", argv0, LiveDir)
	}
	if filepath.Base(argv0) != l.Host {
		return fmt.Errorf("argv[0] %q is not the live link of host %s", argv0, l.Host)
	}
	for _, kv := range l.Env {
		if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
			return fmt.Errorf("launch file env entry %q is not KEY=value", kv)
		}
	}
	return execFn(argv0, l.Argv, l.Env)
}

// launchTarget is the trampoline's split of the unit's instance string
// (zero-downtime spec §7.6): "<iid>" for the three original templates,
// "<iid>:<n>" for the generation templates (binary and rootfs), whose
// launch file is keyed by generation, and "<iid>:<name>" for a rootfs
// worker, keyed by its name. Only a run unit has generations and only a
// worker unit has a name.
func launchTarget(role instancectl.Role, inst string) (iid, name string, err error) {
	if role == instancectl.RoleWorker {
		iid, w, err := splitWorker(inst)
		if err != nil {
			return "", "", err
		}
		return iid, instancectl.WorkerLaunchFileName(w), nil
	}
	if !strings.Contains(inst, ":") {
		return inst, instancectl.LaunchFileName(role), nil
	}
	iid, n, err := splitGeneration(role, inst)
	if err != nil {
		return "", "", err
	}
	return iid, instancectl.GenLaunchFileName(n), nil
}

// recordTarget is launchTarget for the exit record.
func recordTarget(role instancectl.Role, inst, invocation string) (iid, name string, err error) {
	if role == instancectl.RoleWorker {
		iid, w, err := splitWorker(inst)
		if err != nil {
			return "", "", err
		}
		return iid, instancectl.WorkerExitRecordName(w, invocation), nil
	}
	if !strings.Contains(inst, ":") {
		return inst, instancectl.ExitRecordName(role, invocation), nil
	}
	iid, n, err := splitGeneration(role, inst)
	if err != nil {
		return "", "", err
	}
	return iid, instancectl.GenExitRecordName(n, invocation), nil
}

func splitGeneration(role instancectl.Role, inst string) (string, uint64, error) {
	if role != instancectl.RoleRun {
		return "", 0, fmt.Errorf("instance %q: only a run unit has generations", inst)
	}
	iid, n, ok := instancectl.ParseGenInstance(inst)
	if !ok {
		return "", 0, fmt.Errorf("instance %q is not <instance-id>:<generation>", inst)
	}
	return iid, n, nil
}

// splitWorker is a worker unit's "<iid>:<name>"; a worker has no other
// instance string.
func splitWorker(inst string) (string, string, error) {
	iid, name, ok := instancectl.ParseWorkerInstance(inst)
	if !ok {
		return "", "", fmt.Errorf("instance %q is not <instance-id>:<worker>", inst)
	}
	return iid, name, nil
}
