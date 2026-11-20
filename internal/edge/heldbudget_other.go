//go:build !linux

package edge

// heldBoxLimits is unknown off Linux, where no box runs: heldPerBox then
// gives heldPerHost.
func heldBoxLimits() (memBytes, nofile uint64) { return 0, 0 }
