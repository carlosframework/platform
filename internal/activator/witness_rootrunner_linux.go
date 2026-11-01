//go:build linux && rootrunner

package activator

// The root runner's seam into a command's start (rootfs apps Plan 6 Task
// 15). Built only with the rootrunner tag, so never into the platform
// binary.
//
// StartCmd runs only what RunCmd admitted: the serving generation's staged
// build and the environment it launched with come from the awake entry.
// A witness on the runner cannot have an awake entry, because a wake needs
// the hibernate bucket's lease and the runner reaches no bucket. So the
// witness hands StartCmd those two values, set exactly as RunCmd sets
// them, and everything after that is StartCmd's own path.

import (
	"context"
	"fmt"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/registry"
)

// StartCmdServing is StartCmd with serving and genEnv as RunCmd sets them
// from the generation it admitted the command against.
func (b *ExecBackend) StartCmdServing(ctx context.Context, rt registry.Route, spec CmdSpec, serving *instancectl.StagedExe, genEnv map[string]string) (CmdUnit, error) {
	spec.serving, spec.genEnv, spec.genKeyLayer = serving, genEnv, instancekey.LayerNone
	return b.StartCmd(ctx, rt, spec)
}

// TerminalPTN is a session terminal's pty number: TIOCGPTN on the master
// the agent kept.
func TerminalPTN(t Terminal) (int, error) {
	pt, ok := t.(*ptyTerminal)
	if !ok || pt == nil {
		return 0, fmt.Errorf("terminal %T is not a pty", t)
	}
	raw, err := pt.master.SyscallConn()
	if err != nil {
		return 0, err
	}
	var n int
	var ioctlErr error
	if err := raw.Control(func(fd uintptr) { n, ioctlErr = unix.IoctlGetInt(int(fd), unix.TIOCGPTN) }); err != nil {
		return 0, err
	}
	return n, ioctlErr
}
