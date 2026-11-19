//go:build linux

package main

import sysunix "golang.org/x/sys/unix"

// notDumpable clears the process's dumpable flag (prctl
// PR_SET_DUMPABLE 0; ledger ruling, plan 3 Task 7 fix 1). The kernel
// then makes /proc/<pid>/environ, mem and the rest owned by root and
// refuses ptrace by the same user, so a compromised ffmpeg running as
// the codec's own user cannot read the payload (its presigned
// transfers) from the handler's environment or memory. The flag is not
// inherited across exec: the children the handler starts stay dumpable,
// so the handler can still read their /proc entries and kill them.
func notDumpable() error {
	return sysunix.Prctl(sysunix.PR_SET_DUMPABLE, 0, 0, 0, 0)
}
