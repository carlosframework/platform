//go:build linux

package instanceexec

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"golang.org/x/sys/unix"
)

func gvisorInit(argv0 string, argv, env []string) error {
	// gVisor supplies a private abstract namespace; the supervisor stays intact.
	return runInit(argv0, argv, env, func() error { return nil })
}

func writeExitRecordOwned(runDir string, role instancectl.Role, inst string, env func(string) string, now time.Time, uid, gid int) error {
	if uid < 0 || gid < 0 {
		return fmt.Errorf("instance-exit: invalid record owner")
	}
	return writeExitRecordAs(runDir, role, inst, env, now, func(f *os.File) error {
		return unix.Fchown(int(f.Fd()), uid, gid)
	})
}

func writeGVisorExitRecord(c exitCommand, env func(string) string, now time.Time) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("instance-exit: gVisor host hook requires root")
	}
	u, err := user.Lookup("carlos")
	if err != nil {
		return err
	}
	uid, uerr := strconv.Atoi(u.Uid)
	gid, gerr := strconv.Atoi(u.Gid)
	if uerr != nil || gerr != nil || uid <= 0 || gid <= 0 {
		return fmt.Errorf("instance-exit: invalid carlos identity")
	}
	return writeExitRecordOwned(c.runDir, c.role, c.inst, env, now, uid, gid)
}

func gvisorProbeChecks() instancectl.ProbeReport { return runGVisorProbeChecks() }
