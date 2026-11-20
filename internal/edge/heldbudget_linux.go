package edge

import "syscall"

// heldBoxLimits reads the box's memory and this process's open-file limit
// for heldPerBox, once, when the package starts. By then the syscall package
// has raised the soft limit to just under the hard one. Either is 0 when it
// cannot be read.
func heldBoxLimits() (memBytes, nofile uint64) {
	var si syscall.Sysinfo_t
	if syscall.Sysinfo(&si) == nil {
		memBytes = uint64(si.Totalram) * uint64(si.Unit)
	}
	var rl syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &rl) == nil {
		nofile = rl.Cur
	}
	return memBytes, nofile
}
