//go:build linux

package activator

import "os"

// memAvailable is the box's available memory: /proc/meminfo MemAvailable,
// in bytes (#892 S2, the fleet-size overlap reservation).
func memAvailable() (int64, error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	return parseMemAvailable(b)
}
