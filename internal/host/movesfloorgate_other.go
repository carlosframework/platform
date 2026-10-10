//go:build !linux

package host

// The floor gate runs as root on a Linux box only (the system units). Off
// Linux it refuses, which the units read as a mismatch: fail closed, like
// openBeneath.
func floorAllowsPrev(floorPath, verdictPath string, floorOwners, verdictOwners []uint32) error {
	return errSystemUnsupported
}
