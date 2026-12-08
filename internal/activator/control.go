package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/systemd"
)

// Control is what the exec backend needs from the root instance-control
// channel (design §5.3). instancectl.Client is the production
// implementation; tests use a fake.
type Control interface {
	Start(ctx context.Context, host string, role instancectl.Role, memoryMax int64) (instancectl.StartResponse, error)
	Seed(ctx context.Context, host string, memoryMax int64) (instancectl.SeedResponse, error)
	// Cmd starts host's cmd unit and returns its invocation; CmdStatus
	// long-polls it (run spec §5.4).
	Cmd(ctx context.Context, host string, memoryMax int64) (instancectl.StartResponse, error)
	CmdStatus(ctx context.Context, host, invocation string) (instancectl.CmdStatus, error)
	Stop(ctx context.Context, host string, role instancectl.Role) error
	Reset(ctx context.Context, host string, role instancectl.Role) error
	Sweep(ctx context.Context) (instancectl.SweepResponse, error)
	Ready(ctx context.Context) error
}

var _ Control = (*instancectl.Client)(nil)

// GenControl is the generation half of the instance-control channel
// (zero-downtime spec §7.6): the carlos-instance-gen@<id>:<n> template's
// start, stop and reset, and the host slice's parent limit (§7.3). It is a
// separate interface so a Control without it (a fake, an older client)
// still satisfies Control. The backend asks for it only while
// GenContainment is on.
type GenControl interface {
	StartGen(ctx context.Context, host string, n uint64, memoryMax int64) (instancectl.StartResponse, error)
	StartGenExe(ctx context.Context, host string, n uint64, memoryMax int64, x instancectl.StagedExe) (instancectl.StartResponse, error)
	StartSidecarExe(ctx context.Context, host string, memoryMax int64, x instancectl.StagedExe) (instancectl.StartResponse, error)
	StopGen(ctx context.Context, host string, n uint64, kill bool) error
	ResetGen(ctx context.Context, host string, n uint64) error
	Parent(ctx context.Context, host string, memoryMax int64) error
}

var _ GenControl = (*instancectl.Client)(nil)

// SizeControl is root's live size verb (#329, spec §5.4 rev 10): POST
// /size sets host's slice to a size's CPU and IO shares and reads the
// slice back; it never changes memory. It is separate from GenControl, as
// StagedExeControl is, so a channel without it (a fake, an older client)
// still satisfies GenControl, and no call through genControl() can reach a
// size verb (Astra plan R8-2).
type SizeControl interface {
	Size(ctx context.Context, host, size string) (instancectl.SizeReadBack, error)
}

var _ SizeControl = (*instancectl.Client)(nil)

// RootfsControl is the rootfs half of the instance-control channel (rootfs
// apps plan 2): every verb names the staged image, and root resolves what
// runs from the image's own staged manifest. A Control without it refuses
// every rootfs start (errNoRootfsControl), never a binary start instead.
type RootfsControl interface {
	StartRootfs(ctx context.Context, host string, gen uint64, memoryMax int64, img instancectl.StagedImage) (instancectl.StartResponse, error)
	StartRootfsWorker(ctx context.Context, host, name string, memoryMax int64, img instancectl.StagedImage) (instancectl.StartResponse, error)
	// StopRootfs stops one rootfs unit; kill (a generation, or a one-shot
	// cmd or tty unit) kills it outright, as GenControl.StopGen's does.
	StopRootfs(ctx context.Context, host string, role instancectl.Role, gen uint64, worker string, kill bool) error
	CmdRootfs(ctx context.Context, host string, memoryMax int64, img instancectl.StagedImage) (instancectl.StartResponse, error)
	// CmdStatusRootfs long-polls the rootfs cmd unit, as CmdStatus does the
	// binary one.
	CmdStatusRootfs(ctx context.Context, host, invocation string) (instancectl.CmdStatus, error)
	ReadyRootfs(ctx context.Context) error
}

var _ RootfsControl = (*instancectl.Client)(nil)

// WorkerSliceControl is the process sizes half of the rootfs channel
// (#1743, spec §6.3): the capability a control service advertises, and the
// worker start that carries a size. It is apart from RootfsControl, as
// SizeControl is from GenControl, so a Control without it (a fake, an
// older client) is still a RootfsControl; one that lacks it has no worker
// slices, and a worker with a size starts in the copy's slice (pre-flight
// C5).
type WorkerSliceControl interface {
	RootfsWorkerSlices(ctx context.Context) (bool, error)
	StartRootfsWorkerSized(ctx context.Context, host, name string, memoryMax, workerMemoryMax int64, img instancectl.StagedImage) (instancectl.StartResponse, error)
}

var _ WorkerSliceControl = (*instancectl.Client)(nil)

// TTYControl is the session half of the instance-control channel (rootfs
// apps Plan 6, PF-6): the tty unit's start, with or without the serving
// build named, and its long-poll, on a binary row (TTY, TTYExe,
// TTYStatus), and the rootfs tty unit's (TTYRootfs, TTYStatusRootfs). It
// is separate from Control so a Control without it (a fake, an older
// client) still satisfies Control; StartCmd asks for it only for a
// session, and refuses one without it (ErrNoTTY) before anything is
// listened on or started. Rootfs code never names the binary three
// (rootfsBinaryVerbs).
type TTYControl interface {
	TTY(ctx context.Context, host string, memoryMax int64) (instancectl.StartResponse, error)
	TTYExe(ctx context.Context, host string, memoryMax int64, x instancectl.StagedExe) (instancectl.StartResponse, error)
	TTYStatus(ctx context.Context, host, invocation string) (instancectl.CmdStatus, error)
	TTYRootfs(ctx context.Context, host string, memoryMax int64, img instancectl.StagedImage) (instancectl.StartResponse, error)
	TTYStatusRootfs(ctx context.Context, host, invocation string) (instancectl.CmdStatus, error)
}

var _ TTYControl = (*instancectl.Client)(nil)

// StagedExeControl is the original templates' half of naming an
// executable (settings spec §4.2): the run unit at generation 0 and the
// seed unit, started on a staged build root validates and binds in place
// of the live link. A cold wake runs the build it recorded through it,
// with generations on or off. It is separate from Control and GenControl
// so a Control without it (a fake, an older client) still satisfies both;
// the backend asks for it only when it has a file to name, and refuses
// the start without it (stagedExeControl), never binding the link instead.
type StagedExeControl interface {
	StartExe(ctx context.Context, host string, role instancectl.Role, memoryMax int64, x instancectl.StagedExe) (instancectl.StartResponse, error)
	SeedExe(ctx context.Context, host string, memoryMax int64, x instancectl.StagedExe) (instancectl.SeedResponse, error)
}

var _ StagedExeControl = (*instancectl.Client)(nil)

// UnitState answers `systemctl show -p ActiveState,InvocationID <unit>`,
// which needs no privilege. An unloaded unit answers inactive with an
// empty invocation.
type UnitState func(ctx context.Context, unit string) (active, invocation string, err error)

func systemctlUnitState(ctx context.Context, unit string) (string, string, error) {
	out, err := systemd.Command(systemd.Systemctl, "show", "-p", "ActiveState,InvocationID", unit).Output(ctx)
	if err != nil {
		return "", "", unitStateError(err)
	}
	var active, inv string
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			switch k {
			case "ActiveState":
				active = strings.TrimSpace(v)
			case "InvocationID":
				inv = strings.TrimSpace(v)
			}
		}
	}
	return active, inv, nil
}

// UnitsListed answers `systemctl list-units --all --plain --no-legend
// --no-pager <glob>`: the units systemd holds in memory, read-only.
type UnitsListed func(ctx context.Context, glob string) (string, error)

func systemctlUnitsListed(ctx context.Context, glob string) (string, error) {
	out, err := systemd.Command(systemd.Systemctl, "list-units", "--all", "--plain", "--no-legend", "--no-pager", glob).Output(ctx)
	if err != nil {
		return "", unitStateError(err)
	}
	return string(out), nil
}

// UnitMainExit answers `systemctl show -p
// InvocationID,ExecMainCode,ExecMainStatus,SuccessExitStatus <unit>`, which
// needs no privilege: how systemd recorded the end of the unit's main
// process, the invocation it belongs to, and the unit's own clean-exit
// policy as systemd loaded it from the template the platform ships.
type UnitMainExit func(ctx context.Context, unit string) (MainExit, error)

// MainExit is one `systemctl show` of a unit's main process's end. Code is
// a number (0 none recorded, 1 exited, 2 killed, 3 dumped), Status the exit
// code or the signal's number, SuccessExitStatus the unit's
// SuccessExitStatus= as systemctl prints it: exit codes, then signal names.
type MainExit struct {
	Invocation, Code, Status, SuccessExitStatus string
}

func systemctlUnitMainExit(ctx context.Context, unit string) (MainExit, error) {
	out, err := systemd.Command(systemd.Systemctl, "show", "-p", "InvocationID,ExecMainCode,ExecMainStatus,SuccessExitStatus", unit).Output(ctx)
	if err != nil {
		return MainExit{}, unitStateError(err)
	}
	var m MainExit
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			switch v = strings.TrimSpace(v); k {
			case "InvocationID":
				m.Invocation = v
			case "ExecMainCode":
				m.Code = v
			case "ExecMainStatus":
				m.Status = v
			case "SuccessExitStatus":
				m.SuccessExitStatus = v
			}
		}
	}
	return m, nil
}

// CgroupEvents reads the unit's cgroup.events under the host slice. cgroup
// v2 files are world-readable, so the agent reads them as carlos, as the
// sampler does. An absent directory is the unit's cgroup already removed.
type CgroupEvents func(slice, unit string) (exists, populated bool, err error)

// ControlGroupOf answers `systemctl show -p ControlGroup --value <unit>`,
// which needs no privilege: the cgroup systemd holds for the unit, "" once
// it has released it (the group was empty and removed).
type ControlGroupOf func(ctx context.Context, unit string) (string, error)

func systemctlControlGroup(ctx context.Context, unit string) (string, error) {
	out, err := systemd.Command(systemd.Systemctl, "show", "-p", "ControlGroup", "--value", unit).Output(ctx)
	if err != nil {
		return "", unitStateError(err)
	}
	return strings.TrimSpace(string(out)), nil
}

func cgroupEventsUnder(root string) CgroupEvents {
	return func(slice, unit string) (bool, bool, error) {
		return readCgroupEvents(filepath.Join(root, "carlos.slice", "carlos-instances.slice", slice, unit, "cgroup.events"))
	}
}

// readCgroupEvents reads one cgroup.events file: absent is the cgroup
// removed, and a read error is unknown (reported as populated).
func readCgroupEvents(path string) (exists, populated bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return true, true, err
	}
	return true, !strings.Contains(string(b), "populated 0"), nil
}

// unitStateError is a failed systemctl read's error with systemctl's own
// stderr appended, cut to 200 bytes: "exit status 1" alone could not tell
// a lost D-Bus at shutdown from a missing unit (#451). An error that is
// not an exit is returned unchanged.
func unitStateError(err error) error {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return err
	}
	msg := strings.TrimSpace(string(ee.Stderr))
	if msg == "" {
		return err
	}
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return fmt.Errorf("%w: %s", err, msg)
}
