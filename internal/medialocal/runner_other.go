//go:build !linux

package medialocal

import (
	"errors"
	"os"
	"os/exec"
)

// signal stands in for unix.Signal where the runner does not run.
type signal int

const (
	sigTerm signal = 15
	sigKill signal = 9
)

// startCodec refuses: the runner relies on Linux process groups and
// waitid, so Run answers a *media.Rejected and nothing else is reached.
func startCodec(*exec.Cmd) error {
	return errors.New("the local media runner runs only on Linux")
}

func signalCodec(int, signal) {}

func waitExited(int) {}

func exitCode(ps *os.ProcessState) int { return ps.ExitCode() }
