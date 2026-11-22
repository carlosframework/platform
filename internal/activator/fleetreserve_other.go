//go:build !linux

package activator

import "errors"

// memAvailable has no /proc/meminfo off Linux: a fleet-size overlap is
// refused, as an unreadable read is on Linux.
func memAvailable() (int64, error) {
	return 0, errors.New("available memory is read from /proc/meminfo, which this platform has not")
}
