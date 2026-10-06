//go:build !linux

package layout

// syscallNofollow and syscallNonblock are no-ops off Linux, so the package
// builds on darwin and windows (the agent itself only ever runs on Linux;
// this keeps cross-compiled builds of the rest of the binary working). No
// golang.org/x/sys/unix import here: that package does not build for
// windows, and this file must.
const (
	syscallNofollow = 0
	syscallNonblock = 0
)
